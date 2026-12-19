"""Supervise the blocking libavformat calls outside the long-lived sender."""
import os
from pathlib import Path
import select
import socket
import subprocess
import sys
import time


class Link:
    worker = Path(__file__).resolve().with_name("worker.py")

    def __init__(self, secret, check):
        self.check = check
        self.proc = None
        self.sock, other = socket.socketpair()
        try:
            with other:
                self.proc = subprocess.Popen(
                    [sys.executable, "-IB", str(self.worker), str(other.fileno())],
                    env={k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH") if k in os.environ},
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                    pass_fds=(other.fileno(),))
            self.sock.setblocking(False)
            deadline = time.monotonic()+6
            self.exchange((), b"P", deadline)
            self.exchange((bytes([len(secret)]), memoryview(secret)), b"K", deadline)
        except BaseException:
            self.close()
            raise

    def exchange(self, pieces, expected, deadline, *, begin=None, resume=None):
        def wait(writing):
            while True:
                self.check()
                left = deadline-time.monotonic()
                if left <= 0:
                    raise TimeoutError("no output worker progress")
                rx, tx, _ = select.select([] if writing else [self.sock],
                                          [self.sock] if writing else [], [], min(.1, left))
                if rx or tx:
                    return

        for piece in pieces:
            buf = memoryview(piece)
            while buf:
                wait(True)
                # The worker consumes only complete frames. After a short
                # write we can still abort, but cannot substitute another
                # packet or charge the same attempt twice.
                if begin is not None:
                    if not begin():
                        return False
                    begin = None
                elif resume is not None:
                    if not resume():
                        raise ConnectionAbortedError("incomplete cut withdrawn")
                else:
                    self.check()
                n = self.sock.send(buf)
                if n == 0:
                    raise BrokenPipeError
                buf = buf[n:]
        wait(False)
        if self.sock.recv(1) != expected:
            raise ConnectionResetError("output worker lost")
        return True

    def put(self, raw, *, begin, resume=None):
        # No intervening permission check between length and payload on
        # a normal write. Partial writes keep the original attempt charge.
        frame = len(raw).to_bytes(4, "big") + raw
        return self.exchange((frame,), b".", time.monotonic()+3, begin=begin, resume=resume)

    def close(self):
        self.sock.close()
        if self.proc is None:
            return
        try:
            self.proc.wait(timeout=.35)
        except subprocess.TimeoutExpired:
            # Never overlap connections, including a wedged open/flush/close.
            self.proc.kill()
            self.proc.wait(timeout=1)
