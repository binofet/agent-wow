"""Drive one approved broadcast. Input outages and output failures are independent."""
from collections import deque
from dataclasses import dataclass
import math
import re
import threading
import time

from .link import Link
from .mux import BLOCK_MS, Splicer

_FLV_CLOCK_MS = 1 << 32


def boot():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


class Ended(Exception):
    """A terminal owner, time or budget decision. Never retry it."""


class Window:
    def __init__(self, until, allowance, permitted, *, youtube_ongoing=False,
                 clock=boot, wall=time.time, sleep=time.sleep):
        if not callable(permitted) or type(youtube_ongoing) is not bool:
            raise ValueError("invalid broadcast authority")
        if youtube_ongoing:
            if until is not None or allowance is not None:
                raise ValueError("unexpected limits for ongoing YouTube session")
        elif (until is None or not math.isfinite(until) or until <= wall()
              or type(allowance) is not int or allowance <= 0):
            raise ValueError("invalid broadcast window")
        self.clock, self.wall, self.sleep = clock, wall, sleep
        self.deadline = None if youtube_ongoing else clock() + (until-wall())
        self.until, self.remaining, self.permitted = until, allowance, permitted
        self.attempted = 0
        self.ended = False

    def check(self, cost=0):
        try:
            if (self.ended or (self.until is not None and
                               (self.wall() >= self.until or self.clock() >= self.deadline))
                    or type(cost) is not int or cost < 0
                    or (self.remaining is not None and cost > self.remaining)
                    or self.permitted() is not True):
                raise Ended
        except Exception:
            self.ended = True
            raise Ended from None
        # Charge attempted bytes even if the following socket operation fails.
        self.attempted += cost
        if self.remaining is not None:
            self.remaining -= cost

    def wait(self, target):
        while True:
            self.check()
            left = target-self.clock()
            if left <= 0:
                return
            self.sleep(min(left, .1))


@dataclass(frozen=True)
class Verified:
    sequence: int
    captured: float
    flv: bytes


class Feed:
    """Mailbox for the already verified delayed release reader. Never block output."""
    def __init__(self, splicer, clock=boot, wall=time.time):
        self.splicer, self.clock, self.wall = splicer, clock, wall
        self.lock = threading.Lock()
        self.pending = deque(maxlen=3)
        self.high = -1
        self.epoch = 0
        self.primed = False

    def withdraw(self):
        with self.lock:
            self.epoch += 1
            self.pending.clear()
            self.primed = False

    def offer(self, item, epoch):
        if (type(item.sequence) is not int or item.sequence < 0
                or not 30 <= self.wall() - item.captured < 70):
            raise ValueError("invalid release position")
        block = self.splicer.program(item.flv)
        with self.lock:
            if epoch != self.epoch:
                return
            if item.sequence <= self.high:
                return  # A re-opened playlist may overlap the last one. Never replay it.
            if item.sequence != self.high+1 or (self.pending and self.clock()-self.pending[-1][0] > 4):
                self.pending.clear()
                self.primed = False
            self.high = item.sequence
            self.pending.append((self.clock(), item, block))

    def take(self):
        with self.lock:
            while self.pending:
                when, item, block = self.pending[0]
                if not (0 <= self.clock()-when <= 5 and 30 <= self.wall()-item.captured < 70):
                    self.primed = False
                    self.pending.popleft()
                    continue
                # Two consecutive independently decodable GOPs before resuming.
                if not self.primed and len(self.pending) < 2:
                    return None
                self.pending.popleft()
                self.primed = True
                return block
            self.primed = False
            return None

    def pump(self, reader, stop, event):
        retry = .4
        while not stop.is_set():
            epoch = self.epoch
            try:
                for item in reader():
                    if stop.is_set():
                        return
                    if self.epoch != epoch:
                        epoch = self.epoch
                        continue
                    self.offer(item, epoch)
                    retry = .4
            except Exception as exc:
                event("input unavailable", type(exc).__name__)
            finally:
                self.withdraw()
            stop.wait(retry)
            retry = min(4., retry*2)


def broadcast(secret, standby, reader, window, event, *, connect=Link, hold=lambda: False):
    """Own exactly one in-memory session key. Reader never sees it.

    reader() returns an iterator of Verified, after all existing source, privacy,
    seal and release checks. Only the isolated worker touches the YouTube socket.
    """
    def report(*args):
        try:
            event(*args)
        except Exception:
            pass  # An unavailable status display cannot stop media.

    stop = threading.Event()
    thread = None
    try:
        if not isinstance(secret, bytearray) or not re.fullmatch(rb"[A-Za-z0-9_-]{12,128}", secret):
            raise ValueError("invalid terminal input")
        mux = Splicer(standby)
        window.check()
        feed = Feed(mux, window.clock, window.wall)
        if reader is not None:
            thread = threading.Thread(target=feed.pump, args=(reader, stop, report), daemon=True)
            thread.start()
        delay = 0.
        while True:
            window.check(65536)  # reserve handshake traffic on every new connection
            link = None
            try:
                link = connect(secret, window.check)
                window.check(len(mux.header))
                link.put(mux.header)
                report("transport opened")
                start = window.clock()
                position, slate, previous = 0, 0, None
                while True:
                    # A fresh connection resets the 32-bit FLV timestamp,
                    # never the ongoing session's attempted-byte count.
                    if window.until is None and (position + 1)*BLOCK_MS > _FLV_CLOCK_MS:
                        break
                    window.wait(start + position*BLOCK_MS/1000)
                    try:
                        paused = hold() is not False
                    except Exception:
                        paused = True
                    if paused:
                        feed.withdraw()
                    block = None if paused or position == 0 else feed.take()
                    mode = "standby" if block is None else "program"
                    if block is None:
                        block = mux.loop[slate % len(mux.loop)]
                        slate += 1
                    if mode != previous:
                        report(mode, position)
                        previous = mode
                    for ms, raw in mux.packets(block, position):
                        target = start+ms/1000
                        window.wait(target)
                        if window.clock()-target > 2:
                            raise TimeoutError("connection fell behind")
                        window.check(len(raw))
                        link.put(raw)
                    position += 1
                    if position >= 5:
                        delay = 0.
            except OSError as exc:
                report("transport lost", type(exc).__name__, delay)
            finally:
                if link is not None:
                    link.close()
            feed.withdraw()
            window.wait(window.clock()+delay)
            delay = min(5., max(.5, delay*2))
    except Ended:
        report("broadcast ended")
    finally:
        stop.set()
        if isinstance(secret, bytearray):
            secret[:] = bytes(len(secret))
        if thread is not None and thread.is_alive():
            if hasattr(reader, "cancel"):
                reader.cancel()
            thread.join(timeout=1)
