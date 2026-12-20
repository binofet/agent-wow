"""Private, delayed camera input for a Party Line reader worker.

Each adapter pins one cleared take, its directory identity, sequence-zero UTC
and the source owner's stop in the adapter. No capture, playlist or new writer.
"""
from collections import deque
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import threading
import time

from . import mux, release, sender
from .mux import require

SECONDS = mux.BLOCK_MS // 1000
CONTENT = {"PVP": "Warsong camera", "WORLD": "World camera", "INSTANCE": "West camera"}
GAME_AUDIO = "game-only stereo 48000 Hz PCM"
MUTED = "muted stereo 48000 Hz PCM"


class Cutoff:
    """One stop for all worker restarts and queued shots in a take."""
    def __init__(self, until):
        self.until = until
        require(release.covers(until, 1))
        self.deadline = None if until == release.OWNER_STOP else sender.boot() + (until - time.time())
        self.stopped = False

    def allows(self, now):
        if self.deadline is not None and (now + SECONDS > self.until or sender.boot() + SECONDS > self.deadline):
            self.stopped = True
        return not self.stopped


@dataclass(frozen=True)
class Shot(sender.Verified):
    revocable = True
    until: int | str = 0
    cutoff: Cutoff | None = field(default=None, compare=False)

    def current(self, now):
        # A whole cut must fit before the source stop, even after queuing.
        return ((self.cutoff is None or self.cutoff.allows(now))
                and self.oldest is not None and release.covers(self.until, now + SECONDS) and super().current(now))


class Reader(release.Reader):
    """The source stop withdraws gameplay only. Never extend it on reopen."""
    def __init__(self, adapter, digest, *, until):
        super().__init__(adapter, digest)
        self.until = until
        self.cutoff = Cutoff(until)

    def __call__(self):
        if not self.cutoff.allows(time.time()):
            return
        for item in super().__call__():
            shot = Shot(item.sequence, item.captured, item.flv, item.oldest, self.until, self.cutoff,
                        muted=item.muted)
            require(shot.current(time.time()))
            yield shot


def unique_fields(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result)
        result[key] = value
    return result


def _version(s):
    require(stat.S_ISREG(s.st_mode) and stat.S_IMODE(s.st_mode) == 0o600
            and s.st_uid == os.getuid() and s.st_nlink == 1)
    return s.st_dev, s.st_ino, s.st_ctime_ns, s.st_mtime_ns, s.st_size


def _read(directory, name):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
    with os.fdopen(fd, "rb") as file:
        version = _version(os.fstat(fd))
        data = file.read()
        require(0 < len(data) == version[-1] and _version(os.fstat(fd)) == version)
        return data, version


def _directory(s, identity):
    # A live producer adds other files here. Its directory timestamps advance.
    require(stat.S_ISDIR(s.st_mode) and (s.st_dev, s.st_ino) == tuple(identity)
            and s.st_uid == os.getuid() and stat.S_IMODE(s.st_mode) == 0o700)


class _Conversions:
    """Own only this reader's media processes, including speculative work."""
    def __init__(self):
        self.closing = threading.Event()
        self.lock = threading.Lock()
        self.children = set()

    def run(self, args, data, *, stderr=subprocess.PIPE):
        # Serialize admission with cancellation, never the conversion itself.
        with self.lock:
            require(not self.closing.is_set())
            child = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=stderr)
            self.children.add(child)
        try:
            with child:
                try:
                    result = child.communicate(data)
                except BaseException:
                    child.kill()
                    raise
                require(child.returncode == 0)
                return result
        finally:
            with self.lock:
                self.children.remove(child)

    def cancel(self):
        with self.lock:
            self.closing.set()
            children = tuple(self.children)
        # No PID lookup or process group. Each Popen owns exactly one child.
        for child in children:
            child.kill()
        for child in children:
            child.wait()


def _probe(raw, *, muted, jobs):
    # Inspect the original packet clock before fps conversion can fill gaps.
    fields = ("stream=codec_name,width,height,pix_fmt,time_base,sample_rate,channels"
              ":packet=stream_index,pts,size,flags")
    hashes = ["-show_data_hash", "sha256"] if muted else []
    metadata, _ = jobs.run([
        "ffprobe", "-v", "error", "-protocol_whitelist", "pipe", "-f", "matroska",
        "-threads", "1", *hashes, "-show_entries", fields + (",data_hash" if muted else ""),
        "-of", "json", "pipe:0"
    ], raw, stderr=subprocess.DEVNULL)
    info = json.loads(metadata)
    video, audio = info["streams"]
    require(video["codec_name"] == "h264" and (video["width"], video["height"]) == (1280, 720)
            and audio["codec_name"] == "pcm_s16le" and audio["channels"] == 2
            and audio["sample_rate"] == "48000" and video["time_base"] == audio["time_base"] == "1/1000")
    v = [p for p in info["packets"] if p["stream_index"] == 0]
    require("K" in v[0]["flags"] and [p["pts"] for p in v] == [round(i*1000/30) for i in range(60)])
    samples = 0
    for p in info["packets"]:
        if p["stream_index"] == 1:
            size = int(p["size"])
            require(p["pts"] == round(samples/48) and 0 < size <= (96000-samples)*4 and size % 4 == 0)
            if muted:
                # Check the complete original PCM packet, including both
                # channels, without a separate demux or a cancelling downmix.
                require(p["data_hash"] == "SHA256:" + hashlib.sha256(bytes(size)).hexdigest())
            samples += size // 4
    require(samples == 96000)
    return video.get("pix_fmt")


def encode(raw, *, covered=False, muted=False, jobs=None):
    if jobs is None:
        jobs = _Conversions()
    fmt = _probe(raw, muted=muted, jobs=jobs)
    # Download the 8-bit 4:2:0 pictures from GPU 0 once. Both output maps
    # share that decode. The second sees *all* original frames, before fps
    # conversion or lossy encoding could fill a gap or manufacture motion.
    decoder = ["-threads", "3"]
    if fmt == "yuv420p" and Path("/dev/nvidia0").exists():
        decoder = ["-threads", "1", "-hwaccel", "cuda", "-hwaccel_device", "0",
                   "-hwaccel_output_format", "nv12"]
    # Keep x264 and mono AAC matched to the running slate. An NVENC header
    # cannot be substituted under an already open AVC sequence header.
    args = [
        "ffmpeg", "-nostdin", "-v", "quiet", "-xerror", "-protocol_whitelist", "pipe",
        "-filter_threads", "2", *decoder, "-f", "matroska", "-i", "pipe:0",
        "-map", "0:v:0", "-map", "0:a:0", "-map_metadata", "-1", "-vf", "fps=20,setsar=0",
        "-c:v", "libx264", "-preset", "superfast", "-tune", "zerolatency", "-threads", "3",
        "-crf", "21", "-maxrate", "1350k", "-bufsize", "1500k", "-pix_fmt", "yuv420p",
        "-profile:v", "main", "-level:v", "3.1", "-g", "40", "-sc_threshold", "0",
        "-flags", "+cgop", "-c:a", "aac", "-b:a", "96k", "-ar", "48000", "-ac", "1",
        "-bsf:a", r"noise=drop=lt(pts\,0)", "-f", "flv", "-flvflags", "no_duration_filesize", "pipe:1",
        "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
        "-threads", "1", "-f", "rawvideo", "pipe:2"
    ]
    flv, pixels = jobs.run(args, raw)
    size = 160 * 90
    require(len(pixels) == 60 * size and (covered or pixels != pixels[:size] * 60))
    _, _, audio = mux.parse(flv, 1)
    # Decode both tracks from this independent GOP. The two local pipes
    # carry only pixels and PCM. Check the declared sound and motion policy.
    pictures, sound = jobs.run([
        "ffmpeg", "-nostdin", "-v", "quiet", "-xerror", "-protocol_whitelist", "pipe",
        "-threads", "3", "-filter_threads", "2", "-f", "flv", "-i", "pipe:0",
        "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
        "-threads", "1", "-f", "rawvideo", "pipe:1", "-map", "0:a:0", "-f", "s16le", "pipe:2"
    ], flv)
    require(len(pictures) == mux.FRAMES * size and (covered or pictures != pictures[:size] * mux.FRAMES))
    require(len(sound) == len(audio) * 1024 * 2 and any(sound) != muted)
    return flv


def _utc(stamp):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(stamp))


def scene_muted(row, lane, until):
    """Validate a rotating producer's explicit coverage, stop, panel and sound."""
    require(lane in CONTENT and row["sceneCovered"] is True
            and type(row["until"]) is type(until) and row["until"] == until
            and row["panel"] in (lane, "none"))
    muted = row["audioSource"] == "muted"
    content = "PvP camera" if lane == "PVP" and row["panel"] == "none" else CONTENT[lane]
    require((muted or row["audioSource"] == lane) and row["gameAudio"] is (not muted)
            and row["audio"] == (MUTED if muted else GAME_AUDIO) and row["content"] == content)
    return muted


@dataclass(frozen=True)
class _Prepared:
    item: Shot
    manifest: tuple
    media_version: tuple

    def checked(self, root, identity):
        # Work may have completed out of order. Reopen the exact directory
        # and verify the original seals at the head of the delivery queue.
        root = Path(root)
        require(root.resolve() == root)
        directory = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            _directory(os.fstat(directory), identity)
            stem = f"{self.item.sequence:06d}"
            media = os.stat(stem + ".mkv", dir_fd=directory, follow_symlinks=False)
            require(_version(media) == self.media_version)
            require(_read(directory, stem + ".json") == self.manifest)
            _directory(root.lstat(), identity)
            require(self.item.current(time.time()))
            return self.item
        finally:
            os.close(directory)


def _convert(root, identity, take, origin, until, n, lane, jobs=None):
    """Only the source owner's final JSON commits a closed two-second pair."""
    # Only the original fixed Warsong adapter has no lane argument. Every
    # rotating input, including Warsong, needs the producer's panel/audio seal.
    slot = "PVP" if lane is None else lane
    require(slot in CONTENT)
    root = Path(root)
    start = origin + n * SECONDS
    end = start + SECONDS
    require(type(n) is int and n > 0 and type(origin) is int and root.resolve() == root
            and root.name == take and root.parent.name == slot)
    require(Shot(n, end, b"", start, until).current(time.time()))
    directory = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        _directory(os.fstat(directory), identity)
        name = f"{n:06d}.json"
        media = f"{n:06d}.mkv"
        manifest, version = _read(directory, name)
        m = json.loads(manifest, object_pairs_hook=unique_fields)
        require(m["source"] == slot and m["take"] == take and type(m["sequence"]) is int
                and m["sequence"] == n and m["startUtc"] == _utc(start) and m["endUtc"] == _utc(end)
                and m["durationMs"] == mux.BLOCK_MS and m["privacyCleared"] is True
                and m["recorded"] is False and m["live"] is True)
        covered = "sceneCovered" in m
        if covered:
            muted = scene_muted(m, lane, until)
        else:
            muted = False
            require(until != release.OWNER_STOP and "until" not in m and m["gameAudio"] is True
                    and m["audio"] == GAME_AUDIO and m["content"] == CONTENT[slot])
            if lane is not None or "panel" in m or "audioSource" in m:
                require(m.get("panel") == slot == m.get("audioSource"))
        raw, media_version = _read(directory, media)
        require(hashlib.sha256(raw).hexdigest() == m["sha256"])
        flv = encode(raw, covered=covered, muted=muted, jobs=jobs)
        item = Shot(n, end, flv, start, until, muted=muted)
        return _Prepared(item, (manifest, version), media_version)
    finally:
        os.close(directory)


def prepare(root, identity, take, origin, until, n, *, lane=None):
    return _convert(root, identity, take, origin, until, n, lane).checked(root, identity)


def serve(root, identity, take, origin, until, *, lane=None):
    """Only the ordered consumer writes to the isolated worker's pipe."""
    out = sys.stdout.buffer
    # One immutable adapter per worker. Pin the release before any parallel
    # work, in addition to the parent reader's independent withdrawal checks.
    camera = None
    if lane is not None:
        from .cli import Camera, Host
        camera = Camera(Host(Path.home()), lane)
        require(camera.args == (root, identity, take, origin, until))

    jobs = _Conversions()

    def convert(n, due):
        if jobs.closing.wait(max(0, due - time.time())):
            return
        pin = None
        if camera is not None:
            start = origin + n * SECONDS
            pin = camera.bound(Shot(n, start + SECONDS, b"", start, until))
            require(pin.current(time.time()))
        return _convert(root, identity, take, origin, until, n, lane, jobs), pin

    # The measured serial path took 9.56 s per 2 s block, hence five
    # concurrent positions. Never submit the whole take or skip a slow head.
    width = 5 if camera is not None else 1
    pending = deque()
    n = int((time.time() - origin - 30) // SECONDS) - 2
    with open(os.devnull, "wb") as sink, ThreadPoolExecutor(max_workers=width) as pool:
        try:
            while release.covers(until, time.time() + SECONDS):
                while len(pending) < width:
                    due = origin + (n + 1) * SECONDS + 30
                    if not release.covers(until, due + SECONDS):
                        break
                    pending.append(pool.submit(convert, n, due))
                    n += 1
                if not pending:
                    return
                prepared, pin = pending.popleft().result()
                item = prepared.checked(root, identity)
                require(pin is None or pin.current(time.time()))
                _send(out, item, lane)
        finally:
            # The parent can kill us on EOF, so reap our children first.
            # CPython's stdout wrapper leaves fd 1 open on close. Release
            # the actual pipe before joining any outstanding file reads.
            jobs.cancel()
            os.dup2(sink.fileno(), out.fileno(), inheritable=False)
            out.close()
            for future in pending:
                future.cancel()


def _send(out, item, lane):
    flags = release._HAS_OLDEST
    metadata = release._OLDEST.pack(item.oldest)
    if lane is not None:
        flags |= release._HAS_MUTE
        metadata += bytes([item.muted])
    payload = metadata + item.flv
    out.write(release._RECORD.pack(item.sequence, item.captured, len(item.flv) | flags,
                                   hashlib.sha256(payload).digest()))
    out.write(payload)
    out.flush()
