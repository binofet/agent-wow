"""Private, delayed camera input for the existing Party Line reader worker.

The operator pins one cleared take, its directory identity, sequence-zero UTC
and the source owner's stop in the adapter. No capture, playlist or new writer.
"""
from dataclasses import dataclass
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


@dataclass(frozen=True)
class Shot(sender.Verified):
    until: float = 0

    def current(self, now):
        # A whole cut must fit before the source stop, even after queuing.
        return self.oldest is not None and now + SECONDS <= self.until and super().current(now)


class Reader(release.Reader):
    """The source stop withdraws gameplay only. Never extend it on reopen."""
    def __init__(self, adapter, digest, *, until):
        super().__init__(adapter, digest)
        self.until = until

    def __call__(self):
        if time.time() + SECONDS > self.until:
            return
        for item in super().__call__():
            shot = Shot(item.sequence, item.captured, item.flv, item.oldest, self.until)
            require(shot.current(time.time()))
            yield shot


def _read(directory, name):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
    with os.fdopen(fd, "rb") as file:
        s = os.fstat(fd)
        require(stat.S_ISREG(s.st_mode) and stat.S_IMODE(s.st_mode) == 0o600
                and s.st_uid == os.getuid() and s.st_nlink == 1)
        data = file.read()
        require(0 < len(data) == s.st_size and os.fstat(fd).st_ctime_ns == s.st_ctime_ns)
        return data


def _probe(raw):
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


def encode(raw):
    _probe(raw)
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
    # carry only pixels and PCM. Reject a frozen picture or silent downmix.
    check = subprocess.run([
        "ffmpeg", "-nostdin", "-v", "quiet", "-xerror", "-protocol_whitelist", "pipe",
        "-threads", "3", "-filter_threads", "2", "-f", "flv", "-i", "pipe:0",
        "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
        "-threads", "1", "-f", "rawvideo", "pipe:1", "-map", "0:a:0", "-f", "s16le", "pipe:2"
    ], input=flv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
    size = 160 * 90
    require(len(check.stdout) == mux.FRAMES * size and check.stdout != check.stdout[:size] * mux.FRAMES)
    require(len(check.stderr) == len(audio) * 1024 * 2 and any(check.stderr))
    return flv


def _utc(stamp):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(stamp))


def prepare(root, identity, take, origin, until, n):
    """Only the source owner's final JSON commits a closed two-second pair."""
    root = Path(root)
    start = origin + n * SECONDS
    end = start + SECONDS
    require(type(n) is int and n > 0 and type(origin) is int and root.resolve() == root
            and root.name == take and root.parent.name == "PVP")
    require(Shot(n, end, b"", start, until).current(time.time()))
    directory = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        s = os.fstat(directory)
        require((s.st_dev, s.st_ino) == tuple(identity) and s.st_uid == os.getuid()
                and stat.S_IMODE(s.st_mode) == 0o700)
        name = f"{n:06d}.json"
        manifest = _read(directory, name)
        m = json.loads(manifest)
        require(m["source"] == "PVP" and m["take"] == take and type(m["sequence"]) is int
                and m["sequence"] == n and m["startUtc"] == _utc(start) and m["endUtc"] == _utc(end)
                and m["durationMs"] == mux.BLOCK_MS and m["privacyCleared"] is True
                and m["gameAudio"] is True and m["recorded"] is False and m["live"] is True
                and m["audio"] == "game-only stereo 48000 Hz PCM" and m["content"] == "Warsong camera")
        raw = _read(directory, f"{n:06d}.mkv")
        require(hashlib.sha256(raw).hexdigest() == m["sha256"])
        item = Shot(n, end, encode(raw), start, until)
        require(os.path.samestat(s, root.lstat()) and _read(directory, name) == manifest)
        require(item.current(time.time()))
        return item
    finally:
        os.close(directory)


def serve(root, identity, take, origin, until):
    """Run only inside the isolated release worker. Reopen at the eligible edge."""
    # Prime with the two latest eligible blocks. The sender owns the high
    # water mark across worker exits and requires two consecutive good GOPs.
    n = int((time.time() - origin - 30) // SECONDS) - 2
    out = sys.stdout.buffer
    while time.time() + SECONDS <= until:
        due = origin + (n + 1) * SECONDS + 30
        if due + SECONDS > until:
            return
        delay = due - time.time()
        if delay > 0:
            time.sleep(delay)
        item = prepare(root, identity, take, origin, until, n)
        payload = release._OLDEST.pack(item.oldest) + item.flv
        out.write(release._RECORD.pack(n, item.captured, len(item.flv) | release._HAS_OLDEST,
                                       hashlib.sha256(payload).digest()))
        out.write(payload)
        out.flush()
        n += 1
