"""Optional program audio. The clock belongs to the output, never a camera."""
from dataclasses import dataclass
import math
import os
import subprocess

from .mux import AUDIO, BLOCK_MS, HEADER, audio_ms, packet, require, tags

SAMPLES = 1024  # AAC-LC at the pinned 48 kHz, mono
CONFIG = bytes.fromhex("af00118856e500")


@dataclass(frozen=True)
class Levels:
    music_db: float
    game_db: float
    mute_music: bool
    mute_game: bool

    def __post_init__(self):
        for db in (self.music_db, self.game_db):
            require(type(db) in (int, float) and math.isfinite(db) and db <= 0)
        require(type(self.mute_music) is bool and type(self.mute_game) is bool)

    @property
    def music(self):
        return 0 if self.mute_music else 10 ** (self.music_db / 20)

    @property
    def game(self):
        return 0 if self.mute_game else 10 ** (self.game_db / 20)

    @property
    def passthrough(self):
        return not self.music and self.game == 1


def loop(pcm, first, count):
    # Adapt Music.block from the earlier day/studio/bed.py. Use absolute
    # sample offsets so a failed cut or a mute cannot advance or pause it.
    start = first * 2 % len(pcm)
    size = count * 2
    piece = pcm[start:start+size]
    repeats, rest = divmod(size - len(piece), len(pcm))
    return piece + pcm * repeats + pcm[:rest]


class Unavailable(Exception):
    """A local codec failure withdraws a shot. It is never a link failure."""


class Encoder:
    """One isolated AAC span. Prime a camera encoder before the shot is known.

    The bed-only job can run a block ahead. The camera job waits on stdin
    for one selected AAC track. Neither can read paths, terminals or sockets.
    """
    def __init__(self, levels, bed=None):
        args = ["ffmpeg", "-nostdin", "-v", "error", "-xerror", "-filter_complex_threads", "1"]
        self.pcm = os.fdopen(os.memfd_create("program-audio"), "w+b")
        try:
            if bed is None:
                args += ["-protocol_whitelist", "pipe", "-f", "flv", "-i", "pipe:0"]
                filters = (f"[0:a]adelay={SAMPLES}S,volume={levels.game}[game];"
                           f"[1:a]volume={levels.music}[bed];"
                           "[bed][game]amix=inputs=2:duration=first:normalize=0[out]")
            else:
                self.write(bed)
                filters = f"[0:a]volume={levels.music}[out]"
            fd = self.pcm.fileno()
            args += ["-protocol_whitelist", "pipe", "-f", "s16le", "-ar", "48000", "-ac", "1",
                     "-i", f"pipe:{fd}", "-filter_complex", filters, "-map", "[out]",
                     "-map_metadata", "-1", "-threads", "1", "-c:a", "aac", "-aac_pns", "0",
                     "-aac_coder", "fast", "-b:a", "96k", "-f", "flv",
                     "-flvflags", "no_duration_filesize", "pipe:1"]
            self.job = subprocess.Popen(
                args, stdin=subprocess.PIPE if bed is None else subprocess.DEVNULL,
                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, pass_fds=(fd,),
                env={k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH") if k in os.environ})
        except BaseException:
            self.pcm.close()
            raise

    def write(self, bed):
        self.pcm.write(bed)
        self.pcm.seek(0)

    def finish(self, count, bed=None, game=()):
        with self.pcm, self.job:
            data = None
            if bed is not None:
                # Rebuild only the audio. Original metadata and video stay out.
                self.write(bed)
                data = (HEADER[:4] + b"\x04" + HEADER[5:] + packet(AUDIO, 0, CONFIG)
                        + b"".join(packet(AUDIO, audio_ms(i), body)
                                   for i, body in enumerate(game[:count])))
            raw = self.job.communicate(data)[0]
            require(self.job.returncode == 0)
        frames = [b for k, _, b in tags(HEADER + raw[len(HEADER):]) if k == AUDIO]
        # Strip config, AAC priming and one packet of PCM context on each
        # side. The next position never depends on the encoder's timestamps.
        require(len(frames) == count + 4 and frames[0] == CONFIG)
        return tuple(frames[3:-1])

    def close(self):
        # Closing the unused camera input gives the private child EOF.
        with self.pcm, self.job:
            pass


def index(ms):
    """First AAC start at or after an exact picture timestamp."""
    return (ms * 48 + SAMPLES - 1) // SAMPLES


class Mixer:
    def __init__(self, pcm, controls):
        require(len(pcm) > 0 and len(pcm) % 2 == 0)
        self.pcm = pcm
        self.controls = controls
        self.bed_job = self.game_job = None
        self.bed = {}
        self.levels = None
        self.ready = False

    def close_jobs(self):
        for job in (self.game_job, self.bed_job):
            if job is not None:
                job.close()
        self.game_job = self.bed_job = None

    def close(self):
        self.close_jobs()
        self.bed.clear()

    def samples(self, first, end):
        return loop(self.pcm, (first - 1) * SAMPLES, (end - first + 2) * SAMPLES)

    def prepare(self, position, silence):
        """Keep a camera-independent replacement for every outstanding tag."""
        if position == 0:
            self.close()
        start = position * BLOCK_MS
        first, self.end = index(start), index(start + BLOCK_MS)
        # The preceding picture may still be holding its two guard packets.
        self.bed = {k: v for k, v in self.bed.items() if k >= first - 2}
        try:
            levels = self.controls()
            changed = self.levels != levels
            if changed:
                self.close_jobs()
            self.levels = levels
            if levels.music:
                job = self.bed_job or Encoder(levels, self.samples(first, self.end))
                self.bed_job = None
                frames = job.finish(self.end - first)
                self.bed_job = Encoder(levels, self.samples(self.end, index(start + 2 * BLOCK_MS)))
            else:
                frames = (silence,) * (self.end - first)
            if levels.game and not levels.passthrough and self.game_job is None:
                self.game_job = Encoder(levels)
        except (OSError, ValueError, subprocess.SubprocessError):
            self.close_jobs()
            self.ready = False
            if not position:
                raise Unavailable("cannot prepare program audio") from None
            # Do not pass through raw camera audio on a mix failure. Keep
            # the original standby, clock and connection for this block.
            self.bed.update(dict.fromkeys(range(first, self.end), silence))
            return True
        self.ready = True
        self.bed.update(enumerate(frames, first))
        return changed

    def fallback(self, ms):
        # Invert the rounded FLV timestamp, not the presentation order.
        return self.bed[(ms * 48 + SAMPLES // 2) // SAMPLES]

    def program(self, ms, game):
        if self.levels.passthrough:
            return game
        first = index(ms)
        if not self.levels.game:
            return tuple(self.bed[i] for i in range(first, self.end))
        try:
            job, self.game_job = self.game_job, Encoder(self.levels)
            return job.finish(self.end - first, self.samples(first, self.end), game)
        except (OSError, ValueError, subprocess.SubprocessError):
            raise Unavailable("cannot mix camera audio") from None
