"""One push-to-talk control per public connection. No named audio endpoint."""
import os
from pathlib import Path
import socket
import struct
import subprocess
import sys
import time

from .mux import FRAME_MS

# One picture of mono 48 kHz PCM16. Never queue a second picture behind it.
SPAN = FRAME_MS * 48 * 2
STAMP = struct.Struct("!Q")
TICK_NS = FRAME_MS * 1_000_000


def now():
    return time.clock_gettime_ns(time.CLOCK_BOOTTIME)


class Gate:
    def __init__(self):
        self.sock = self.child = None
        self.clear()

    def clear(self):
        self.press = None
        self.last = 0
        self.pcm = b""
        self.lost = False

    def open(self, key):
        self.close()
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

    def stale(self):
        self.lost = True
        self.pcm = b""
        try:
            if self.sock.send(b"!") == 1:
                return
        except OSError:
            pass
        self.detach()

    def drain(self):
        """Consume through release/EOF before trusting any buffered samples."""
        if self.sock is None:
            return
        try:
            while True:
                data = self.sock.recv(SPAN + STAMP.size + 1)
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
                    self.pcm = (self.pcm + data[STAMP.size:])[-SPAN:]
                else:  # Includes EOF, malformed input and repeated starts.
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

    def take(self, size):
        self.drain()
        if not self.current(self.press):
            return None, None
        part, self.pcm = self.pcm[:size], self.pcm[size:]
        return self.press, part.ljust(size, b"\0")
