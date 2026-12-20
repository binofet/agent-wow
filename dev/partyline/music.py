"""Optional program audio. The clock belongs to the output, never a camera."""
from concurrent.futures import Future, wait
from contextlib import ExitStack
from dataclasses import dataclass
from functools import partial
import math
import os
import subprocess
import threading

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


def submit(kind, call, clock):
    """One private operation. It has no reference to the output or its sink."""
    result = Future()

    def run():
        try:
            value = call()
        except (OSError, ValueError, subprocess.SubprocessError):
            value = None
        except Exception as exc:
            result.set_exception(exc)
            return
        result.set_result((clock(), value))

    threading.Thread(target=run, name=f"partyline-{kind}", daemon=True).start()
    return result


def discard(result):
    # A local launch may finish after STOP. Only its own child is disposable.
    if result.exception() is None:
        _, value = result.result()
        if hasattr(value, "close"):
            value.close()


class Mixer:
    def __init__(self, pcm, controls):
        require(len(pcm) > 0 and len(pcm) % 2 == 0)
        self.pcm = pcm
        self.controls = controls
        self.bed_job = self.game_job = self.spare = self.tail_job = None
        self.bed = {}
        self.levels = self.window = self.cue = self.clean_tail = None
        self.ready = False
        self.local_ready = 0.
        # A stuck read or process launch can outlive both a picture and a
        # connection. Never submit another of its kind until it returns.
        self.unfinished = {}

    def close(self):
        for job in (self.game_job, self.bed_job, self.spare, self.tail_job):
            if job is not None:
                job.close()
        self.game_job = self.bed_job = self.spare = self.tail_job = None
        self.cue = self.clean_tail = None
        self.bed.clear()
        self.local_ready = 0.

    def samples(self, first, end):
        return loop(self.pcm, (first - 1) * SAMPLES, (end - first + 2) * SAMPLES)

    def busy(self, kind):
        task = self.unfinished.get(kind)
        if task is None:
            return False
        if not task.done():
            return True
        del self.unfinished[kind]
        return False

    def work(self, stamp, calls):
        """Apply the same picture clock to control reads, setup and encoding."""
        if not calls:
            return {}
        if not self.window:  # Offline launcher diagnostic.
            return {kind: call() for kind, (call, _) in calls.items()}
        window = self.window
        before = window.clock()
        # The next picture needs its own authorization. Before connection
        # only STOP, owner and the existing output window apply.
        tick = window.tick
        due = None if stamp is None else self.start + stamp / 1000 + tick
        pending, results = {}, dict.fromkeys(calls)
        try:
            for kind, (call, encoder) in calls.items():
                if not self.busy(kind):
                    try:
                        task = submit(kind, call, window.clock)
                    except (OSError, RuntimeError):
                        pass  # Local thread creation failed. No handoff.
                    else:
                        pending[task] = kind, encoder
                        continue
                if encoder is not None:
                    encoder.close()
            remaining = set(pending)
            while remaining:
                window.check()
                now = window.clock()
                if due is not None and now >= due:
                    break
                _, remaining = wait(remaining, timeout=tick if due is None else min(tick, due-now))
            window.check()
            now = window.clock()
            if due is not None and now >= due and now > before:
                # Exclude only time spent here. A preceding blocked output
                # still owes its full lag, even if local work follows it.
                self.local_ready = max(self.local_ready, min(before, due-tick)) + (now-before)
            for task in list(pending):
                if task.done():
                    finished, answer = task.result()
                    if due is None or finished < due:
                        kind, _ = pending.pop(task)
                        results[kind] = answer
            return results
        finally:
            for task, (kind, encoder) in pending.items():
                if not task.done():
                    self.unfinished[kind] = task
                if encoder is not None:
                    encoder.cancel()
                task.add_done_callback(discard)

    def launch(self, stamp, levels, bed=None, *, camera=False):
        call = partial(Encoder, levels, bed, camera=camera)
        return self.work(stamp, {"launch": (call, None)})["launch"]

    def prepare(self, position, silence, game=(), previous=()):
        """Keep a camera-independent replacement for every outstanding tag."""
        if position == 0:
            self.close()
        start = position * BLOCK_MS
        stamp = start if position else None
        first, self.end = index(start), index(start + BLOCK_MS)
        count = self.end - first
        self.cue = self.clean_tail = None
        self.bed = {k: v for k, v in self.bed.items() if k >= first - 3}
        old = self.levels
        levels = self.work(stamp, {"controls": (self.controls, None)})["controls"]
        if levels is None:
            if not position:
                raise Unavailable("cannot read program audio controls")
            levels = Levels(0, 0, True, True)
        self.levels = levels
        if not levels.music:
            self.bed = dict.fromkeys(self.bed, silence)
        if self.bed_job and old.music != levels.music:
            stale, self.bed_job = self.bed_job, None
            self.work(stamp, {"close": (stale.close, stale)})

        # Keep every idle child owned by close() until all fallible setup
        # is done. STOP during another launch must not strand an encoder.
        camera_mix = game and levels.game and not levels.passthrough
        if levels.music and self.bed_job is None and self.spare is None and not self.busy("bed"):
            if position:
                # After a launch outage a cold encode can miss this picture.
                # Warm the spare alongside it so the next cut can recover.
                self.bed_job = self.launch(stamp, levels, self.samples(first, self.end))
            self.spare = self.launch(stamp, levels)
        if camera_mix and self.game_job is None and not self.busy("camera"):
            self.game_job = self.launch(stamp, levels, camera=True)
        calls = {}
        if levels.music and not self.busy("bed"):
            if self.bed_job:
                bed, self.bed_job = self.bed_job, None
                calls["bed"] = partial(bed.finish, count), bed
            elif self.spare:
                bed, self.spare = self.spare, None
                bed.levels = levels
                calls["bed"] = partial(bed.finish, count, self.samples(first, self.end)), bed
        if camera_mix and self.game_job:
            camera, self.game_job = self.game_job, None
            camera.levels = levels
            args = count, self.samples(first, self.end), game
            calls["camera"] = partial(camera.finish, *args), camera

        # The same camera may still be authorized through a music mute.
        # Reconstruct its contribution to the held audio packets. Never
        # substitute raw camera audio for a reduced or muted game bus.
        unmix = previous and old.music and not levels.music and old.game and levels.game
        if unmix:
            n = first - index(start - BLOCK_MS)
            if old.game == 1:
                self.clean_tail = (previous[:n] + (silence,) * (n-len(previous)))[-3:]
            elif self.tail_job:
                job, self.tail_job = self.tail_job, None
                job.levels = Levels(0, old.game_db, True, False)
                args = n, self.samples(first-n, first), previous
                calls["tail"] = partial(job.finish, *args), job

        results = self.work(stamp, calls)
        if camera_mix:
            self.cue = game, results.get("camera")
        if unmix and old.game != 1:
            self.clean_tail = (results.get("tail") or ())[-3:]
        frames = results.get("bed") if levels.music else (silence,) * count
        self.ready = frames is not None
        if not self.ready:
            if not position:
                raise Unavailable("cannot prepare program audio")
            # Never pass through raw camera audio on a mix failure.
            self.bed.update(dict.fromkeys(range(first, self.end), silence))
            return False
        self.bed.update(enumerate(frames, first))

        # Preparing the next block must not invalidate the current one.
        if levels.music:
            ahead = self.samples(self.end, index(start + 2 * BLOCK_MS))
            self.bed_job = self.launch(stamp, levels, ahead)
        if self.spare is None:
            self.spare = self.launch(stamp, levels)
        if self.game_job is None and not self.busy("camera"):
            self.game_job = self.launch(stamp, levels, camera=True)
        if self.tail_job is None and levels.music and 0 < levels.game < 1 and not self.busy("tail"):
            self.tail_job = self.launch(stamp, levels, camera=True)
        return bool(old and old.game and levels.game and self.clean_tail != ())

    def continuation(self, tail):
        if self.clean_tail is None:
            return b"".join(raw for _, raw in tail)
        # The 30 Hz overlap may also contain the preceding protected video.
        count = sum(raw[0] == AUDIO for _, raw in tail)
        require(0 < count <= len(self.clean_tail))
        audio = iter(self.clean_tail[-count:])
        return b"".join(packet(AUDIO, ms, next(audio)) if raw[0] == AUDIO else raw
                        for ms, raw in tail)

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
            if self.busy("camera"):
                raise Unavailable("camera encoder has not returned")
            job = self.game_job or self.launch(ms, self.levels, camera=True)
            self.game_job = None
            frames = None
            if job:
                job.levels = self.levels
                args = self.end - first, self.samples(first, self.end), game
                frames = self.work(ms, {"camera": (partial(job.finish, *args), job)})["camera"]
            if not self.busy("camera"):
                self.game_job = self.launch(ms, self.levels, camera=True)
        if frames is None:
            raise Unavailable("cannot mix camera audio")
        return frames
