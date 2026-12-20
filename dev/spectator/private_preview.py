"""Private, muted pictures from a single already-selected 720p scene recorder.

The owner starts this only for a cleared, fixed-layout copy with chat and event
forwarding off. No capture, viewer input, source connection or public release.
"""
import ctypes
from decimal import Decimal
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import select
import signal
import stat
import struct
import subprocess
import sys
import tempfile
import time


def require(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def owner(path, directory=False):
    s = path.lstat()
    expected = stat.S_IFDIR | 0o700 if directory else stat.S_IFREG | 0o600
    require(s.st_uid == os.getuid() and s.st_mode == expected, "not an owner-only file or directory")
    return s.st_dev, s.st_ino, s.st_mtime_ns


def read(path):
    owner(path)
    return json.loads(path.read_bytes())


def seal(path, data):
    pending = path.with_name("." + path.name)
    with pending.open("x") as stream:
        json.dump(data, stream)
    pending.rename(path)


def clock(path, status, first):
    """Keep the original sparse global PTS. Row numbers are never video slots."""
    count = status["firstUncoveredFrame"]
    require(status["firstFrameUtcNs"] == first and count > 0, "new clock origin")
    covered = {}
    previous = -1
    stamp = 0
    owner(path)
    with path.open("rb") as rows:
        for _ in range(count):
            line = rows.readline()
            require(line.endswith(b"\n"), "unconfirmed clock row")
            utc, pts, elapsed = map(int, line.split(b","))
            slot = (elapsed * 30 + 500_000_000) // 1_000_000_000
            require(slot > previous and utc > stamp and (previous >= 0 or (utc == first and elapsed == 0))
                    and slot == ((utc - first) * 30 + 500_000_000) // 1_000_000_000
                    and pts == (1000 * slot + 15) // 30, "changed readback clock")
            previous, stamp = slot, utc
            covered[pts] = utc
    require(stamp == status["viewerThroughUtcNs"] and previous == status["lastCoveredSlot"]
            and count + status["missedSlots"] == previous + 1, "coverage mismatch")
    return covered


class Changes:
    """End the take on any protected transition, even if later undone."""
    event = struct.Struct("iIII")

    def __init__(self, work, protected):
        libc = ctypes.CDLL(None, use_errno=True)
        self.fd = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
        require(self.fd >= 0, "inotify unavailable")
        self.names = {}
        # linux/inotify.h: ONLYDIR, DONT_FOLLOW, modifications, attributes,
        # write-close, renames, create/delete and loss of the directory itself.
        for path in [work / "recording-status.json", *protected]:
            wd = libc.inotify_add_watch(self.fd, os.fsencode(path.parent), 0x03000FCE)
            require(wd >= 0, "watch unavailable")
            names = self.names.setdefault(wd, set())
            if path in protected:
                names.add(os.fsencode(path.name))

    def check(self):
        while True:
            try:
                data = os.read(self.fd, 65536)
            except BlockingIOError:
                return
            require(data, "empty watch")
            offset = 0
            while offset < len(data):
                wd, mask, _, size = self.event.unpack_from(data, offset)
                offset += self.event.size
                name = data[offset:offset + size].rstrip(b"\0")
                offset += size
                # DELETE_SELF, MOVE_SELF, UNMOUNT, Q_OVERFLOW and IGNORED
                require(wd in self.names and not mask & 0xEC00 and name not in self.names[wd],
                        "owner control or graph changed")


def graph_identity(runtime):
    require(runtime.is_absolute() and runtime.resolve(strict=True) == runtime, "invalid graph runtime")
    identity = [owner(runtime, True)[:2]]
    for socket in (runtime / "pipewire-0", runtime / "pulse/native"):
        s = socket.lstat()
        require(stat.S_ISSOCK(s.st_mode) and s.st_uid == os.getuid(), "lost private graph")
        identity.append((s.st_dev, s.st_ino, s.st_ctime_ns))
    return identity


class Control:
    """Protect only the original private directory and exact control inode."""

    def __init__(self, output, source, take):
        self.dir = os.open(output, os.O_DIRECTORY | os.O_NOFOLLOW)
        self.pin = os.open(".preview.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL,
                           0o600, dir_fd=self.dir)
        with os.fdopen(os.dup(self.pin), "w") as stream:
            json.dump(dict(source=source, take=take, until="owner-stop"), stream)
        writer = os.pidfd_open(os.getpid())
        # This child owns no media or inputs. It also revokes after SIGKILL.
        child = os.fork()
        if child == 0:
            try:
                for sig in (signal.SIGINT, signal.SIGHUP, signal.SIGTERM):
                    signal.signal(sig, signal.SIG_IGN)
                select.select([writer], [], [])
            finally:
                try:
                    self.revoke()
                finally:
                    os._exit(0)
        os.close(writer)
        self.reaper = os.pidfd_open(child)

    def matches(self, name):
        try:
            current = os.stat(name, dir_fd=self.dir, follow_symlinks=False)
        except FileNotFoundError:
            return False
        return os.path.samestat(current, os.fstat(self.pin))

    def publish(self):
        require(self.matches(".preview.json"), "control changed")
        os.link(".preview.json", "preview.json", src_dir_fd=self.dir, dst_dir_fd=self.dir)
        os.unlink(".preview.json", dir_fd=self.dir)

    def revoke(self):
        if self.matches("preview.json"):
            os.unlink("preview.json", dir_fd=self.dir)


def watch_children(status):
    parent = status["launcherPid"]
    children = {int(p) for p in Path(f"/proc/{parent}/task/{parent}/children").read_text().split()}
    required = {status[key] for key in ("displayPid", "observerPid", "rendererPid", "encoderPid")}
    require(required <= children, "viewer custody changed")
    return [os.pidfd_open(pid) for pid in children | {parent}]


def extract(segment, scratch):
    # Native default layout only. Exclude the portrait and target, spectator
    # controls, map, chat and action bar. No crop, scaling, audio or resampling.
    boxes = ((0, 0, 458, 152), (1096, 0, 184, 194),
             (0, 468, 448, 252), (144, 650, 1000, 70))
    filters = ",".join(f"drawbox={x}:{y}:{w}:{h}:black:fill" for x, y, w, h in boxes)
    return subprocess.Popen([
        os.environ["WB_FFMPEG"], "-nostdin", "-n", "-v", "error", "-xerror", "-copyts",
        "-i", segment, "-map", "0:v:0", "-an", "-vf", filters, "-c:v", "mjpeg",
        "-q:v", "3", "-fps_mode:v", "passthrough", "-enc_time_base:v", "1:1000",
        "-frame_pts", "1", "-f", "image2", scratch / "%d.jpg",
    ], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def preview(directory, receivers):
    source = {"World": "WORLD", "West": "INSTANCE"}[directory.name]
    root = directory / "take"
    alias = directory.name.lower()
    work = root / ("view-" + alias)
    binding = receivers / (source + ".json")
    for path in (directory, root, work, receivers):
        owner(path, True)
    evidence = directory / "source.json"
    status = work / "recording-status.json"
    initial = read(status)
    runtime = Path(initial["audio"]["runtime"])
    graph = graph_identity(runtime)
    output = directory / "masked"
    output.mkdir(mode=0o700)  # Never adopt an existing take.
    changes = Changes(work, {directory / "WITHDRAWN", root / "STOP_RECORDING",
                             evidence, binding, work, root, output, runtime, runtime / "pipewire-0",
                             runtime / "pulse", runtime / "pulse/native"})
    original = read(evidence)
    pinned = owner(binding)
    require(original["alias"] == directory.name and
            pinned[1:] == (original["bindingInode"], original["bindingUpdated"]), "wrong binding")
    children = watch_children(initial)
    first = initial["firstFrameUtcNs"]
    closed = work / "closed-segments.csv"
    owner(closed)
    take = secrets.token_hex(16)
    control = Control(output, source, take)
    children.append(control.reaper)
    started = time.time_ns()
    last = started
    seen = None

    def guard():
        changes.check()
        require(os.path.samestat(output.lstat(), os.fstat(control.dir))
                and (last == started or control.matches("preview.json")), "lost preview control")
        require(not select.select(children, [], [], 0)[0], "recorder child exited")
        require(not os.path.lexists(directory / "WITHDRAWN") and not os.path.lexists(root / "STOP_RECORDING")
                and owner(binding) == pinned and read(evidence) == original, "clearance ended")
        current = read(status)
        require(current["phase"] == "recording" and current["observationOnly"] is True
                and current["desktopRecording"] is True and "uiProfile" not in current
                and current["privateEntry"] == {"login": "character_list", "selection": "confirmed"}
                and current["video"]["capturedViewport"] == {"width": 1280, "height": 720}
                and current["video"]["recordFps"] == 30 and current["video"]["trackReady"] is True
                and current["audio"]["mode"] == "game" and current["audio"]["trackReady"] is True
                and all(current[k] == initial[k] for k in ("launcherPid", "displayPid", "rendererPid",
                                                           "observerPid", "encoderPid", "window", "firstFrameUtcNs")),
                "recorder changed")
        require(Path(current["audio"]["runtime"]) == runtime and graph_identity(runtime) == graph,
                "graph identity changed")
        changes.check()
        return current

    def wait(extra=None):
        fds = [changes.fd, *children] + ([] if extra is None else [extra])
        select.select(fds, [], [])
        guard()

    try:
        guard()
        while True:
            wait()
            owner(closed)
            with closed.open("rb") as cuts:
                newest = next((line for line in reversed(cuts.readlines()) if line.endswith(b"\n")), None)
            if not newest or newest == seen:
                continue
            seen = newest
            name, start, end = newest.decode("ascii").strip().split(",")
            require(re.fullmatch(alias + r"-view-\d+\.mkv", name) and Decimal(end) > Decimal(start),
                    "unexpected closed cut")
            # This recorder uses 48 kHz AAC with a 1024-sample priming packet.
            # The muxer's initial shift is 21 ms. Segment PTS reset at its CSV start.
            offset = Decimal(start) * 1000 - round(1024 * 1000 / 48000)
            require(offset == int(offset), "non-millisecond cut")
            if first + int(offset) * 1_000_000 <= started:
                continue  # exclude the entire pre-clearance cut and all earlier material
            segment = work / name
            signature = owner(segment)
            with tempfile.TemporaryDirectory(dir=directory) as folder:
                scratch = Path(folder)
                decoder = extract(segment, scratch)
                try:
                    completion = os.pidfd_open(decoder.pid)
                    try:
                        while decoder.poll() is None:
                            wait(completion)
                    finally:
                        os.close(completion)
                    require(decoder.returncode == 0 and owner(segment) == signature, "picture extraction failed")
                finally:
                    if decoder.poll() is None:
                        control.revoke()
                        decoder.terminate()
                        decoder.wait()
                verified = clock(work / "frame-clock.csv", guard(), first)
                for jpg in sorted(scratch.glob("*.jpg"), key=lambda f: int(f.stem)):
                    utc = verified.get(int(offset) + int(jpg.stem))
                    if utc is None or utc <= last:
                        continue
                    owner(jpg)
                    image = jpg.read_bytes()
                    require(image.startswith(b"\xff\xd8") and image.endswith(b"\xff\xd9"), "partial picture")
                    digest = hashlib.sha256(image).hexdigest()
                    guard()
                    jpg.rename(output / f"{utc}.jpg")
                    guard()
                    seal(output / f"{utc}.json", dict(source=source, take=take, captureUtcNs=utc,
                         sha256=digest, privacyCleared=True, sceneCovered=True, live=True, recorded=False,
                         gameAudio=False, audioSource="muted"))
                    if last == started:
                        guard()
                        control.publish()
                    last = utc
                    guard()
    finally:
        control.revoke()


if __name__ == "__main__":
    os.umask(0o077)

    def stop(*_):
        raise SystemExit(1)

    for sig in (signal.SIGINT, signal.SIGHUP, signal.SIGTERM):
        signal.signal(sig, stop)
    preview(Path(sys.argv[1]), Path(sys.argv[2]))
