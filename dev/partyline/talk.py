"""One push-to-talk control per public connection. No named audio endpoint."""
import os
from pathlib import Path
import socket
import struct
import subprocess
import sys
import time

from .music import SAMPLES
from .mux import FRAME_MS

# One input message is at most one 20 Hz picture of mono 48 kHz PCM16.
SPAN = FRAME_MS * 48 * 2
# At 20 Hz the guard can owe two AAC frames. At 30 Hz groups30 holds
# two starts and sometimes a third across a deferred picture, even
# across a GOP join. The next AAC start is at or after the write's
# picture timestamp. audio_ms rounds by at most 1/3 ms in either
# direction. Budget the late bound here and the early one in LEAD.
ROUNDING = 16  # mono samples at 48 kHz
MAX_LAG = 3 * SAMPLES + ROUNDING
LEAD = SAMPLES + ROUNDING
# Match the maximum priming target, including one callback of phase.
# The control freshness check and release flush remain independent.
CAPACITY = SPAN + 2 * (MAX_LAG + LEAD)
STAMP = struct.Struct("!Q")
TICK_NS = FRAME_MS * 1_000_000


def now():
    return time.clock_gettime_ns(time.CLOCK_BOOTTIME)


class Gate:
    def __init__(self):
        self.sock = self.child = None
        self.failed = False
        self.pending_resets = 0
        self.clear()

    def clear(self):
        self.press = None
        self.last = 0
        self.pcm = b""
        self.lost = False
        self.primed = False

    def open(self, key):
        self.close()
        self.failed = False
        self.pending_resets = 0
        # The desktop never gets the sender's environment, key or output fd.
        runtime = f"/run/user/{os.getuid()}"
        env = dict(HOME=str(Path.home()), PATH="/usr/bin:/bin", XDG_RUNTIME_DIR=runtime,
                   GDK_BACKEND="wayland", DBUS_SESSION_BUS_ADDRESS="unix:path=" + runtime + "/bus",
                   WAYLAND_DISPLAY=os.getenv("WAYLAND_DISPLAY", "wayland-0"))
        self.sock, other = socket.socketpair(type=socket.SOCK_SEQPACKET)
        with other:
            self.sock.setblocking(False)
            self.child = subprocess.Popen(
                [sys.executable, "-IB", str(Path(__file__).with_name("talk_control.py")),
                 str(other.fileno()), key], env=env, pass_fds=(other.fileno(),),
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    def detach(self):
        self.clear()
        if self.sock is not None:
            self.sock.close()
            self.sock = None

    def close(self):
        self.detach()
        if self.child is not None:
            # Our private child, never a process discovered by name or PID file.
            if self.child.poll() is None:
                self.child.kill()
            self.child.wait()
            self.child = None

    def notify(self, code):
        if self.sock is None:
            return
        try:
            if self.sock.send(code) == 1:
                return
        except OSError:
            pass
        self.detach()

    def fault(self):
        self.clear()
        self.failed = True
        self.notify(b"F")

    def restored(self):
        self.drain()
        self.clear()
        self.failed = False
        # The panel echoes R only after disarming. Its socket is ordered,
        # so any frames in flight from the failed press precede that echo.
        self.pending_resets += 1
        self.notify(b"R")

    def stale(self):
        self.lost = True
        self.pcm = b""
        self.notify(b"!")

    def drain(self):
        """Consume through release/EOF before trusting any buffered samples."""
        if self.sock is None:
            return
        try:
            while True:
                data = self.sock.recv(SPAN + STAMP.size + 1)
                if not data:
                    self.detach()
                    return
                if self.pending_resets and data == b"R":
                    self.pending_resets -= 1
                    continue
                if self.failed or self.pending_resets:
                    continue
                if data == b"-":
                    self.clear()
                elif data == b"+" and self.press is None:
                    self.press = object()
                elif (self.press is not None and STAMP.size < len(data) <= SPAN + STAMP.size
                      and len(data) % 2 == 0):
                    if self.lost:
                        continue
                    stamp, = STAMP.unpack_from(data)
                    if not self.last <= stamp <= now():
                        raise ValueError
                    if self.last and stamp - self.last >= TICK_NS:
                        self.stale()
                        return
                    self.last = stamp
                    self.pcm = (self.pcm + data[STAMP.size:])[-CAPACITY:]
                else:  # Malformed input or repeated start.
                    raise ValueError
        except BlockingIOError:
            if not self.lost and self.last and now() - self.last >= TICK_NS:
                self.stale()
        except (ValueError, OSError):
            self.detach()

    def current(self, press):
        self.drain()
        return (press is not None and self.press is press and not self.lost and self.last
                and 0 <= now() - self.last < TICK_NS)

    def take(self, size, lag):
        self.drain()
        if not self.current(self.press):
            return None, None
        prefix = 0
        if not self.primed:
            # Align the first samples to this AAC/picture phase. Reserve
            # only the outstanding part of the input callback interval.
            # Put startup silence *before* speech, never between syllables.
            age = (now() - self.last) * 48000 // 1_000_000_000
            target = SPAN + 2 * (LEAD + lag - age)
            prefix = max(0, min(target, CAPACITY) - len(self.pcm))
            if prefix >= size:
                return self.press, bytes(size)
            self.primed = True
        count = size - prefix
        part, self.pcm = self.pcm[:count], self.pcm[count:]
        return self.press, bytes(prefix) + part.ljust(count, b"\0")
