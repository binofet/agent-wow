"""Optional program audio. The clock belongs to the output, never a camera."""
from contextlib import ExitStack
from dataclasses import dataclass
import math
import os
import subprocess
import threading

from .mux import AUDIO, BLOCK_MS, FRAME_MS, HEADER, audio_ms, packet, require, tags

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
    """One isolated AAC span. Only the two anonymous inputs carry media.

    Encode the bed a block ahead. A warm encoder for gain changes and one
    for the next camera wait on the filter expression on stdin. Neither
    reads its media until the level snapshot and inputs have been fixed.
    """
    def __init__(self, levels, bed=None, *, camera=False):
        self.levels = levels
        args = ["ffmpeg", "-nostdin", "-v", "error", "-xerror", "-filter_complex_threads", "1"]
        with ExitStack() as files:
            def media():
                return files.enter_context(os.fdopen(os.memfd_create("program-audio"), "w+b"))

            self.pcm = media()
            self.audio = media() if camera else None
            if bed is None:
                # Read generated gains from stdin before opening either input.
                args += ["-filter_complex_script", "pipe:0"]
            else:
                self.write(bed)
                args += ["-filter_complex", self.filters()]
            args += ["-protocol_whitelist", "pipe", "-f", "s16le", "-ar", "48000", "-ac", "1",
                     "-i", f"pipe:{self.pcm.fileno()}"]
            if camera:
                args += ["-protocol_whitelist", "pipe", "-f", "flv", "-i", f"pipe:{self.audio.fileno()}"]
            args += ["-map", "[out]", "-map_metadata", "-1", "-threads", "1", "-c:a", "aac",
                     "-aac_pns", "0", "-aac_coder", "fast", "-b:a", "96k", "-f", "flv",
                     "-flvflags", "no_duration_filesize", "pipe:1"]
            self.job = subprocess.Popen(
                args, stdin=subprocess.PIPE if bed is None else subprocess.DEVNULL,
                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                pass_fds=tuple(f.fileno() for f in (self.pcm, self.audio) if f),
                env={k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH") if k in os.environ})
            self.files = files.pop_all()

    def filters(self):
        chain = f"[0:a]volume={self.levels.music}"
        if self.audio:
            chain += (f"[bed];[1:a]adelay={SAMPLES}S,volume={self.levels.game}[game];"
                      "[bed][game]amix=inputs=2:duration=first:normalize=0")
        # Leave 3 dB for overlapping AAC windows across independently
        # encoded cuts. A memoryless limiter cannot carry a peak across.
        return chain + ",asoftclip=type=tanh:threshold=0.7071[out]"

    def write(self, bed):
        self.pcm.write(bed)
        self.pcm.seek(0)

    def finish(self, count, bed=None, game=()):
        with self.files, self.job:
            if bed is not None:
                self.write(bed)
            if game:
                # Rebuild only the selected audio. No metadata or video.
                self.audio.write(HEADER[:4] + b"\x04" + HEADER[5:] + packet(AUDIO, 0, CONFIG))
                for i, body in enumerate(game[:count]):
                    self.audio.write(packet(AUDIO, audio_ms(i), body))
                self.audio.seek(0)
            raw = self.job.communicate(self.filters().encode() if bed is not None else None)[0]
            require(self.job.returncode == 0)
        frames = [b for k, _, b in tags(HEADER + raw[len(HEADER):]) if k == AUDIO]
        # Strip config, AAC priming and one packet of PCM context on each
        # side. The next position never depends on the encoder's timestamps.
        require(len(frames) == count + 4 and frames[0] == CONFIG)
        return tuple(frames[3:-1])

    def submit(self, clock, *args):
        """Only this job owns the pipes. A late completion has no output path."""
        done = threading.Event()
        self.result = None

        def encode():
            try:
                self.result = self.finish(*args)
            except (OSError, ValueError, subprocess.SubprocessError):
                pass
            finally:
                self.finished = clock()
                done.set()

        threading.Thread(target=encode, daemon=True).start()
        return done

    def cancel(self):
        # Only our private per-span child. Its submitting thread reaps it.
        if self.job.poll() is None:
            self.job.kill()

    def close(self):
        self.cancel()
        with self.files, self.job:
            pass


def index(ms):
    """First AAC start at or after an exact picture timestamp."""
    return (ms * 48 + SAMPLES - 1) // SAMPLES


def warm(levels, bed=None, *, camera=False):
    # A missing next encoder must never silence an already prepared bed.
    try:
        return Encoder(levels, bed, camera=camera)
    except (OSError, ValueError, subprocess.SubprocessError):
        return None


class Mixer:
    def __init__(self, pcm, controls):
        require(len(pcm) > 0 and len(pcm) % 2 == 0)
        self.pcm = pcm
        self.controls = controls
        self.bed_job = self.game_job = self.spare = None
        self.bed = {}
        self.levels = self.window = self.cue = None
        self.ready = False
        self.local_ready = 0.

    def close(self):
        for job in (self.game_job, self.bed_job, self.spare):
            if job is not None:
                job.close()
        self.game_job = self.bed_job = self.spare = None
        self.cue = None
        self.bed.clear()
        self.local_ready = 0.

    def samples(self, first, end):
        return loop(self.pcm, (first - 1) * SAMPLES, (end - first + 2) * SAMPLES)

    def render(self, stamp, requests):
        """Run independent encodes together, never block STOP on pipe I/O."""
        if not self.window:  # Offline launcher diagnostic.
            return [job.finish(*args) for job, args in requests]
        window = self.window
        before = window.clock()
        # The next picture needs its own authorization. Discard late work
        # then. Before connection, only owner and window checks apply.
        tick = FRAME_MS / 1000
        due = None if stamp is None else self.start + (stamp + FRAME_MS)/1000
        running = []
        try:
            for job, args in requests:
                running.append((job, job.submit(window.clock, *args)))
            for job, done in running:
                while not done.is_set():
                    window.check()
                    now = window.clock()
                    if due is not None and now >= due:
                        break
                    done.wait(tick if due is None else min(tick, due - now))
            window.check()
            now = window.clock()
            if due is not None and before < due <= now:
                # Only a local overrun moves the earliest possible handoff.
                # Neither FLV timestamps nor the transport lag budget change.
                self.local_ready = now
            return [job.result if done.is_set() and (due is None or job.finished < due)
                    else None for job, done in running]
        finally:
            for job, done in running:
                if not done.is_set():
                    job.cancel()

    def prepare(self, position, silence, game=()):
        """Keep a camera-independent replacement for every outstanding tag."""
        if position == 0:
            self.close()
        start = position * BLOCK_MS
        first, self.end = index(start), index(start + BLOCK_MS)
        count = self.end - first
        self.cue = None
        # Keep the guard pair until the new music mute has been sampled.
        self.bed = {k: v for k, v in self.bed.items() if k >= first - 2}
        try:
            levels = self.controls()
            changed = self.levels != levels
            if not levels.music:
                self.bed = dict.fromkeys(self.bed, silence)
            if self.bed_job and self.levels.music != levels.music:
                self.bed_job.close()
                self.bed_job = None
            self.levels = levels
            requests = []
            if levels.music:
                if self.bed_job:
                    requests.append((self.bed_job, (count,)))
                    self.bed_job = None
                else:
                    job, self.spare = self.spare or Encoder(levels), None
                    job.levels = levels
                    requests.append((job, (count, self.samples(first, self.end))))
            camera_mix = game and levels.game and not levels.passthrough
            if camera_mix:
                camera, self.game_job = self.game_job or warm(levels, camera=True), None
                if camera:
                    camera.levels = levels
                    requests.append((camera, (count, self.samples(first, self.end), game)))
            results = self.render(start if position else None, requests)
            if camera_mix:
                self.cue = game, results.pop() if camera else None
            frames = results[0] if levels.music else (silence,) * count
            if levels.music:
                self.bed_job = warm(levels, self.samples(self.end, index(start + 2 * BLOCK_MS)))
            if self.spare is None:
                self.spare = warm(levels)
            if self.game_job is None:
                self.game_job = warm(levels, camera=True)
        except (OSError, ValueError, subprocess.SubprocessError):
            frames = None
        self.ready = frames is not None
        if not self.ready:
            if not position:
                raise Unavailable("cannot prepare program audio")
            # Never pass through raw camera audio on a mix failure.
            self.bed.update(dict.fromkeys(range(first, self.end), silence))
            return True
        self.bed.update(enumerate(frames, first))
        return changed

    def fallback(self, ms):
        # Invert the rounded FLV timestamp, not the presentation order.
        return self.bed[(ms * 48 + SAMPLES // 2) // SAMPLES]

    def held(self, ms):
        return ms >= audio_ms(self.end - 2)

    def program(self, ms, game):
        if self.levels.passthrough:
            return game
        first = index(ms)
        if not self.levels.game:
            return tuple(self.bed[i] for i in range(first, self.end))
        if self.cue and self.cue[0] is game:
            frames = self.cue[1]
            self.cue = None
        else:  # Mid-block alternate. The bed is already at this timestamp.
            try:
                job = self.game_job or Encoder(self.levels, camera=True)
                self.game_job = warm(self.levels, camera=True)
                job.levels = self.levels
                args = self.end - first, self.samples(first, self.end), game
                frames, = self.render(ms, [(job, args)])
            except (OSError, ValueError, subprocess.SubprocessError):
                frames = None
        if frames is None:
            raise Unavailable("cannot mix camera audio")
        return frames
