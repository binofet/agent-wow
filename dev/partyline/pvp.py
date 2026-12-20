"""Private, delayed camera input for a Party Line reader worker.

Each adapter pins one cleared take, its directory identity, sequence-zero UTC
and the source owner's stop in the adapter. No capture, playlist or new writer.
"""
from dataclasses import dataclass, field
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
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


def _probe(raw, *, covered=False, muted=False):
    # Inspect the original packet clock before fps conversion can fill gaps.
    fields = "stream=codec_name,width,height,time_base,sample_rate,channels:packet=stream_index,pts,size,flags"
    info = json.loads(subprocess.run([
        "ffprobe", "-v", "error", "-protocol_whitelist", "pipe", "-f", "matroska",
        "-show_entries", fields, "-of", "json", "pipe:0"
    ], input=raw, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True).stdout)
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
            require(p["pts"] == round(samples/48) and size > 0 and size % 4 == 0)
            samples += size // 4
    require(samples == 96000)
    # Lossy H.264 can introduce apparent motion in a perfectly frozen input.
    # Check the decoded source before sending it through the lossy encoder.
    pixels = subprocess.run([
        "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-threads", "3", "-filter_threads", "1", "-f", "matroska", "-i", "pipe:0",
        "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
        "-threads", "1", "-f", "rawvideo", "pipe:1"
    ], input=raw, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True).stdout
    size = 160 * 90
    require(len(pixels) == 60 * size and (covered or pixels != pixels[:size] * 60))
    if muted:
        # Check the original stereo samples, not just a cancelling downmix.
        pcm = subprocess.run([
            "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
            "-f", "matroska", "-i", "pipe:0", "-map", "0:a:0", "-c:a", "copy", "-f", "s16le", "pipe:1"
        ], input=raw, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True).stdout
        require(len(pcm) == 96000*4 and not any(pcm))


def encode(raw, *, covered=False, muted=False):
    _probe(raw, covered=covered, muted=muted)
    # Match the pinned slate's AVC and mono AAC configuration. Drop only
    # negative-time AAC encoder preroll. Never trim an extra presented packet.
    args = [
        "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-filter_threads", "2", "-threads", "3", "-f", "matroska", "-i", "pipe:0",
        "-map", "0:v:0", "-map", "0:a:0", "-map_metadata", "-1", "-vf", "fps=20,setsar=0",
        "-c:v", "libx264", "-preset", "superfast", "-tune", "zerolatency", "-threads", "3",
        "-crf", "21", "-maxrate", "1350k", "-bufsize", "1500k", "-pix_fmt", "yuv420p",
        "-profile:v", "main", "-level:v", "3.1", "-g", "40", "-sc_threshold", "0",
        "-flags", "+cgop", "-c:a", "aac", "-b:a", "96k", "-ar", "48000", "-ac", "1",
        "-bsf:a", r"noise=drop=lt(pts\,0)", "-f", "flv", "-flvflags", "no_duration_filesize", "pipe:1"
    ]
    flv = subprocess.run(args, input=raw, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                         check=True).stdout
    _, _, audio = mux.parse(flv, 1)
    # Decode both tracks from this independent GOP. The two local pipes
    # carry only pixels and PCM. Check the declared sound and motion policy.
    check = subprocess.run([
        "ffmpeg", "-nostdin", "-v", "quiet", "-xerror", "-protocol_whitelist", "pipe",
        "-threads", "3", "-filter_threads", "2", "-f", "flv", "-i", "pipe:0",
        "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
        "-threads", "1", "-f", "rawvideo", "pipe:1", "-map", "0:a:0", "-f", "s16le", "pipe:2"
    ], input=flv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
    size = 160 * 90
    require(len(check.stdout) == mux.FRAMES * size and (covered or check.stdout != check.stdout[:size] * mux.FRAMES))
    require(len(check.stderr) == len(audio) * 1024 * 2 and any(check.stderr) != muted)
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


def prepare(root, identity, take, origin, until, n, *, lane=None):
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
        flv = encode(raw, covered=True, muted=muted) if covered else encode(raw)
        item = Shot(n, end, flv, start, until, muted=muted)
        require(_version(os.stat(media, dir_fd=directory, follow_symlinks=False)) == media_version)
        require(_read(directory, name) == (manifest, version))
        require(root.resolve() == root)
        _directory(root.lstat(), identity)
        require(item.current(time.time()))
        return item
    finally:
        os.close(directory)


def serve(root, identity, take, origin, until, *, lane=None):
    """Run only inside the isolated release worker. Reopen at the eligible edge."""
    # Prime with the two latest eligible blocks. The sender owns the high
    # water mark across worker exits and requires two consecutive good GOPs.
    n = int((time.time() - origin - 30) // SECONDS) - 2
    out = sys.stdout.buffer
    while release.covers(until, time.time() + SECONDS):
        due = origin + (n + 1) * SECONDS + 30
        if not release.covers(until, due + SECONDS):
            return
        delay = due - time.time()
        if delay > 0:
            time.sleep(delay)
        item = prepare(root, identity, take, origin, until, n, lane=lane)
        flags = release._HAS_OLDEST
        metadata = release._OLDEST.pack(item.oldest)
        if lane is not None:
            flags |= release._HAS_MUTE
            metadata += bytes([item.muted])
        payload = metadata + item.flv
        out.write(release._RECORD.pack(n, item.captured, len(item.flv) | flags,
                                       hashlib.sha256(payload).digest()))
        out.write(payload)
        out.flush()
        n += 1
