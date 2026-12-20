"""Private Party Line endpoint. Same production clock, no key or network socket."""
from contextlib import closing
import ctypes
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import socket
import threading
import time
import uuid

from . import cli, gpu, mux, pvp, release, sender, terminal
from .mux import require
from .worker import packets

NS = 1_000_000_000


def slots(host):
    return host.state / "preview" / "slots"


def change(host, lane, directory, remove):
    pvp.content_for(lane)
    folder = cli.create(slots(host))
    require(not remove or not directory)
    value = "-" if remove else ""
    if directory:
        path = Path(directory)
        require(path.is_absolute() and path.resolve() == path and path.is_relative_to(host.home))
        Sparse(path, lane)
        value = str(path)
    new = folder / ("." + uuid.uuid4().hex)
    cli.write(new, value.encode())
    new.replace(folder / lane)
    print(lane, "removed" if remove else "enabled")


def registered(host, lanes):
    folder = cli.private(slots(host))
    result = dict.fromkeys(lanes)
    for path in folder.iterdir():
        if path.name.startswith("."):
            continue
        lane = path.name
        try:
            pvp.content_for(lane)
            version = cli.stamp(path)
            text = path.read_text()
            require(cli.stamp(path) == version)
            if text == "-":
                result.pop(lane, None)
            elif text:
                require(Path(text).is_absolute() and Path(text).is_relative_to(host.home))
                result[lane] = Path(text)
            else:
                result[lane] = None
        except (OSError, ValueError, cli.Problem):
            result.pop(lane, None)
    return result


class Sparse:
    """Only single-picture private handoffs, never a public release."""
    def __init__(self, directory, lane):
        self.directory, self.lane = Path(directory), lane
        require(self.directory.resolve() == self.directory)
        info = cli.private(self.directory).lstat()
        self.identity = info.st_dev, info.st_ino
        self.control = self.directory / "preview.json"
        self.version = cli.stamp(self.control)
        data = json.loads(self.control.read_bytes(), object_pairs_hook=pvp.unique_fields)
        require(cli.stamp(self.control) == self.version and set(data) == {"take", "source", "until"}
                and data["source"] == lane and data["until"] == release.OWNER_STOP
                and re.fullmatch(r"[a-zA-Z0-9_-]{1,128}", data["take"]))
        self.take = data["take"]
        self.cache = {}

    def pin(self, start, end):
        require(type(start) is type(end) is int and 0 < start <= end < start + pvp.SECONDS * NS)
        item = pvp.Shot(end, end/NS, b"", start/NS, release.OWNER_STOP, muted=True)
        return cli.BoundShot(item.sequence, item.captured, b"", item.oldest, muted=True,
                             control=self.control, version=self.version, until=item.until,
                             directory=self.directory, identity=self.identity, original=item)

    def read(self, fd, stamp, av, planes):
        raw, _ = pvp._read(fd, f"{stamp}.json")
        seal = json.loads(raw, object_pairs_hook=pvp.unique_fields)
        require(seal["source"] == self.lane and seal["take"] == self.take
                and type(seal["captureUtcNs"]) is int and seal["captureUtcNs"] == stamp
                and seal["live"] is True and seal["recorded"] is False and seal["privacyCleared"] is True
                and seal["sceneCovered"] is True and seal["gameAudio"] is False
                and seal["audioSource"] == "muted")
        try:
            data, version = pvp._read(fd, f"{stamp}.jpg")
            codec = "mjpeg"
        except FileNotFoundError:
            data, version = pvp._read(fd, f"{stamp}.png")
            codec = "png"
        require(hashlib.sha256(data).hexdigest() == seal["sha256"])
        if stamp in self.cache:
            saved, frame = self.cache[stamp]
            require(saved == (raw, version))
            return frame
        decoder = av.CodecContext.create(codec, "r")
        decoder.thread_count = 1
        decoder.options = {"err_detect": "explode"}
        frame, = decoder.decode(av.Packet(data)) + decoder.decode(None)
        require(not frame.is_corrupt and (frame.width, frame.height) == (1280, 720))
        picture = planes(frame)
        self.cache[stamp] = ((raw, version), picture)
        return picture

    def picture(self, av, planes, cut):
        edge = time.time_ns() - mux.PROGRAM_DELAY_SECONDS * NS
        fd = os.open(self.directory, os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            pvp._directory(os.fstat(fd), self.identity)
            times = sorted(int(n[:-5]) for n in os.listdir(fd)
                           if re.fullmatch("[1-9][0-9]*[.]json", n)
                           and edge - pvp.SECONDS * NS < int(n[:-5]) <= edge)
            require(times)
            pin = self.pin(times[0], times[-1])
            require(pin.current(time.time()))
            self.cache = {t: self.cache[t] for t in times if t in self.cache}
            samples = [self.read(fd, t, av, planes) for t in times]
            require(pin.current(time.time()))
        finally:
            os.close(fd)
        # Sample and hold real images only within this program GOP. The
        # original readback timestamps remain distinct from output frame PTS.
        frames = []
        j = 0
        for i in range(mux.FRAMES):
            target = times[0] + i * mux.FRAME_MS * 1_000_000
            while j+1 < len(times) and times[j+1] <= target:
                j += 1
            frames.append(samples[j])
        return cut(pin, (), tuple(frames), b"", times[0])


class Local:
    """One private UNIX socket. A viewer joins at the next IDR, never from disk."""
    def __init__(self, listener):
        self.listener = listener
        self.clients = set()
        self.header = None
        self.waiting = set()

    def __call__(self, secret, check):
        require(secret is None)
        check()
        return self

    def close(self):
        for client in self.clients | self.waiting:
            client.close()
        self.clients.clear()
        self.waiting.clear()

    def put(self, data, *, begin, resume=None):
        if data.startswith(mux.HEADER):
            require(begin())
            self.header = data
            return True
        try:
            client, _ = self.listener.accept()
            client.setblocking(False)
            self.waiting.add(client)
        except BlockingIOError:
            pass
        # A continuous program cut may prepend two held AAC packets.
        # A new viewer needs its first picture without the prior sound.
        first = packets(data)[-1] if self.waiting else data
        idr = first[0] == mux.VIDEO and first[11:13] == b"\x17\x01"
        # Never buffer a slow viewer in the program path. It may reconnect
        # for the next cleared IDR without influencing any other viewer.
        if not begin():
            return False
        for client in tuple(self.clients | self.waiting):
            try:
                joining = client in self.waiting
                if joining:
                    if not idr:
                        continue
                    request = client.recv(8192, socket.MSG_PEEK)
                    if not request or not request.startswith(b"GET /program.flv HTTP/1."):
                        raise ConnectionError
                    if b"\r\n\r\n" not in request:
                        continue
                    client.recv(len(request))
                    client.sendall(b"HTTP/1.0 200 OK\r\nContent-Type: video/x-flv\r\n"
                                   b"Cache-Control: no-store\r\nConnection: close\r\n\r\n" + self.header)
                    self.waiting.remove(client)
                    self.clients.add(client)
                if resume and not resume():
                    raise ConnectionError
                client.sendall(first if joining else data)
            except OSError:
                self.clients.discard(client)
                self.waiting.discard(client)
                client.close()
        return True


def run(host, standby, lanes, dual):
    folder = cli.create(host.state / "preview")
    controls = cli.create(slots(host))
    marker = folder / "STOP"
    require(not os.path.lexists(marker))
    path = folder / "watch.sock"
    cancelled = threading.Event()
    for sig in (signal.SIGINT, signal.SIGHUP, signal.SIGTERM):
        signal.signal(sig, lambda *_: cancelled.set())
    paths = [marker, *host.stops()]
    initial = folder.lstat()
    def clear():
        return os.path.samestat(initial, cli.private(folder).lstat()) and terminal._clear(paths)

    def event(*args):
        print(f"{time.time():.3f}", *args, flush=True)

    window = sender.Window(None, None, clear, cancelled=cancelled.is_set, local_clear=clear,
                           control_version=lambda: (folder.lstat().st_ctime_ns, controls.lstat().st_ctime_ns),
                           private=True)
    program = gpu.Program(host, lanes, dual, event, private=True)
    with closing(socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)) as listener:
        listener.bind(os.fspath(path))
        identity = path.lstat()
        try:
            os.chmod(path, 0o600)
            listener.listen()
            listener.setblocking(False)
            fd = ctypes.CDLL(None).inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
            require(fd >= 0)
            try:
                window.stopped = terminal._stop_latch(fd, paths)
                window.check()
                program.prime(standby, None, window.check)
                sender.preview(standby, program, window, event, Local(listener))
            finally:
                os.close(fd)
        finally:
            program.cancel()
            if path.exists() and os.path.samestat(identity, path.lstat()):
                path.unlink()
