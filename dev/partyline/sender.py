"""Drive one approved broadcast. Input outages and output failures are independent."""
from collections import deque
from dataclasses import dataclass
import math
import re
import threading
import time

from .link import Link
from .mux import BLOCK_MS, FRAME_MS, Block, Splicer

_FLV_CLOCK_MS = 1 << 32
_TAG_TICK = .001  # FLV timestamps advance in milliseconds.


def boot():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


class Ended(Exception):
    """A terminal owner, time or budget decision. Never retry it."""


class Window:
    def __init__(self, until, allowance, permitted, *, local_clear=lambda: True,
                 control_version=lambda: None, youtube_ongoing=False,
                 clock=boot, wall=time.time, sleep=time.sleep):
        if not callable(permitted) or type(youtube_ongoing) is not bool:
            raise ValueError("invalid broadcast authority")
        if youtube_ongoing:
            if until is not None or allowance is not None:
                raise ValueError("unexpected limits for ongoing YouTube session")
        elif (type(until) not in (int, float) or not math.isfinite(until) or until <= wall()
              or type(allowance) is not int or allowance <= 0):
            raise ValueError("invalid broadcast window")
        self.clock, self.wall, self.sleep = clock, wall, sleep
        self.deadline = None if youtube_ongoing else clock() + (until-wall())
        self.until, self.remaining, self.permitted = until, allowance, permitted
        self.attempted = 0
        self.local_clear = local_clear
        self.control_version = control_version
        self.ended = False

    def check(self, cost=0, *, current=None):
        # Unlike a reversible program cut, a failed start cannot fall back
        # to slate or try a second time.
        if not self.charge(cost, current=current):
            self.ended = True
            raise Ended

    def _check_time(self):
        if self.ended or (self.until is not None and
                          (self.wall() >= self.until or self.clock() >= self.deadline)):
            raise Ended

    def _check_local(self):
        if self.ended or self.local_clear() is not True:
            raise Ended
        self._check_time()

    def cut_clear(self, hold, sampled, version):
        # Check both sides of the standby read after waiting for the feed.
        # Reject a change even if the marker is already gone. A delayed
        # scan also gets one fresh sample for unreadable paths and controls
        # outside the two directories. Neither sample attempts a write.
        for _ in range(2):
            start = self.clock()
            self.check()
            held = hold()
            self.check()
            if version != self.control_version():
                self.check()  # Latch a STOP that raced the final lookup.
                return False
            now = self.clock()
            if held or now >= sampled + FRAME_MS/1000:
                return False
            if now < start + _TAG_TICK:
                return True
        return False

    def charge(self, cost, *, current=None):
        try:
            self._check_local()
            if (type(cost) is not int or cost < 0
                    or (self.remaining is not None and cost > self.remaining)):
                raise Ended
            # STOP can arrive during the owner check. Conversely, a slow
            # local lookup can miss a revocation or an earlier STOP path.
            # Cover plain packets and continuations as well as new shots.
            for _ in range(2):
                if self.permitted() is not True:
                    raise Ended
                start = self.clock()
                self._check_local()
                if self.clock() < start + _TAG_TICK:
                    break
            # Either the owner check or the feed lock can block. Neither
            # can extend the window, even for a standby replacement.
            ready = current is None or current()
            self._check_time()
        except Exception:
            self.ended = True
            raise Ended from None
        if not ready:
            return False
        # Charge attempted bytes even if the following socket operation fails.
        self.attempted += cost
        if self.remaining is not None:
            self.remaining -= cost
        return True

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
    captured: float  # End of the block, for minimum delay.
    flv: bytes
    oldest: float | None = None

    def current(self, now):
        # Legacy approved readers supply just the end of a fixed-length
        # block. A cut ledger can show that it actually took longer.
        start = self.captured - BLOCK_MS/1000 if self.oldest is None else self.oldest
        return 30 <= now - self.captured <= now - start < 70


@dataclass(frozen=True)
class Selection:
    when: float
    item: Verified
    block: Block
    epoch: int
    continuous: bool


class Feed:
    """Mailbox for the already verified delayed release reader. Never block output."""
    def __init__(self, splicer, clock=boot, wall=time.time):
        self.splicer, self.clock, self.wall = splicer, clock, wall
        self.lock = threading.Lock()
        self.pending = deque(maxlen=3)
        self.high = -1
        self.epoch = 0
        self.primed = False
        self.last_selected = -1

    def withdraw(self, rejected=None):
        with self.lock:
            if type(rejected) is int:
                self.high = max(self.high, rejected)
            self.epoch += 1
            self.pending.clear()
            self.primed = False

    def offer(self, item, epoch):
        # Encoder priming can put an extra AAC packet in segment zero.
        if type(item.sequence) is not int or item.sequence <= 0 or not item.current(self.wall()):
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
        selected = self.select()
        return selected.block if selected else None

    def _trim_expired(self):
        # Both entry and playout need the same consecutive, current suffix.
        # A stale middle block also invalidates everything before it.
        now, wall = self.clock(), self.wall()
        while self.pending and not all(0 <= now-when <= 5 and item.current(wall)
                                       for when, item, _ in self.pending):
            self.primed = False
            self.pending.popleft()

    def ready(self, *, wait=True):
        """Check both verified GOPs without consuming either for the prompt."""
        if not self.lock.acquire(blocking=wait):
            return False
        try:
            self._trim_expired()
            return len(self.pending) >= 2
        finally:
            self.lock.release()

    def select(self):
        with self.lock:
            self._trim_expired()
            if self.pending:
                # Two consecutive independently decodable GOPs before resuming.
                if not self.primed and len(self.pending) < 2:
                    return None
                when, item, block = self.pending.popleft()
                # A fast recovery can prime two new blocks before the next
                # cut. A queue overrun can also skip a block without a gap
                # in the received sequence. Neither continues the old audio.
                continuous = self.primed and item.sequence == self.last_selected + 1
                self.last_selected = item.sequence
                self.primed = True
                return Selection(when, item, block, self.epoch, continuous)
            self.primed = False
            return None

    def still_current(self, selected, *, wait=True):
        # No control I/O under the producer lock. Once we have our final
        # local sample, contention must invalidate it, never delay its use.
        if not self.lock.acquire(blocking=wait):
            self.withdraw()
            return False
        try:
            if (self.primed and selected.epoch == self.epoch
                    and 0 <= self.clock() - selected.when <= 5
                    and selected.item.current(self.wall())):
                return True
            self.primed = False
            return False
        finally:
            self.lock.release()

    def pump(self, reader, stop, event):
        retry = .4
        while not stop.is_set():
            epoch = self.epoch
            failure = None
            try:
                for item in reader():
                    if stop.is_set():
                        return
                    if self.epoch != epoch:
                        epoch = self.epoch
                        continue
                    try:
                        self.offer(item, epoch)
                    except ValueError as exc:
                        # Skip a rejected fragment in this reader. Reopening
                        # the same playlist at a bad startup GOP can loop.
                        self.withdraw(item.sequence)
                        epoch = self.epoch
                        event("input unavailable", type(exc).__name__)
                        continue
                    retry = .4
            except Exception as exc:
                failure = type(exc).__name__
            finally:
                # Cut the queued picture and sound before telemetry can block.
                self.withdraw()
            if failure:
                event("input unavailable", failure)
            stop.wait(retry)
            retry = min(4., retry*2)


def broadcast(secret, standby, reader, window, event, *, connect=Link, hold=lambda: False,
              acquire=None):
    """Own exactly one in-memory session key. Reader never sees it.

    reader() returns an iterator of Verified, after all existing source, privacy,
    seal and release checks. Only the isolated worker touches the YouTube socket.
    """
    def report(*args):
        try:
            event(*args)
        except Exception:
            pass  # An unavailable status display cannot stop media.

    def validate():
        if not isinstance(secret, bytearray) or not re.fullmatch(rb"[A-Za-z0-9_-]{12,128}", secret):
            raise ValueError("invalid terminal input")

    stop = threading.Event()
    thread = None
    try:
        if acquire is None:
            validate()
        elif secret is not None or not callable(reader):
            raise ValueError("expected a release reader and no initial key")
        mux = Splicer(standby)
        window.check()
        feed = Feed(mux, window.clock, window.wall)

        def on_hold():
            try:
                if hold() is False:
                    return False
            except Exception:
                pass  # An unreadable standby control must also cut both tracks.
            feed.withdraw()
            return True

        if reader is not None:
            thread = threading.Thread(target=feed.pump, args=(reader, stop, report), daemon=True)
            thread.start()
        reserve = window.check
        if acquire is not None:
            # Use the same verified, expiring mailbox before and after entry.
            # Never probe and reopen the reader to replay the preview.
            while not feed.ready():
                window.check()
                if hold() is not False:
                    raise Ended
                window.sleep(.1)

            start_epoch = feed.epoch

            def check_start(cost=0):
                # Include the first permission read in the control scan. A
                # brief standby there can be gone by the time we get the feed.
                version = window.control_version()

                def current():
                    # Recheck permission after the feed wait. Never block
                    # on the producer again after the final grant read.
                    if hold() is not False or not feed.ready():
                        return False
                    if not window.cut_clear(hold, window.clock(), version):
                        return False
                    return feed.ready(wait=False) and feed.epoch == start_epoch

                window.check(cost, current=current)

            check_start()
            secret = acquire(check_start)
            validate()
            reserve = check_start
        delay = 0.
        while True:
            # Only the first reserve commits startup. A running session can
            # reconnect in silent standby and must keep its existing meter.
            reserve(65536)
            reserve = window.check
            link = None
            try:
                link = connect(secret, window.check)
                link.put(mux.header, begin=lambda: window.charge(len(mux.header)))
                report("transport opened")
                start = window.clock()
                position, slate, previous = 0, 0, None
                tail = []  # Never carry unsent audio across connections.
                tail_source = None

                def send(ms, raw, selected=None, prior=None):
                    target = start+ms/1000
                    window.wait(target)
                    if window.clock()-target > 2:
                        raise TimeoutError("connection fell behind")

                    if selected is None:
                        return link.put(raw, begin=lambda: window.charge(len(raw)))

                    def authorize(cost):
                        # Time the entire scan, including the first path in
                        # each control set and the wait for the feed lock.
                        sampled = window.clock()
                        window.check()
                        if on_hold():
                            return False

                        def ready():
                            version = window.control_version()
                            if on_hold():
                                return False
                            window.check()
                            # Wait for the producer before the final scan.
                            # Never block on the producer after that scan.
                            current = feed.still_current(selected)
                            if not window.cut_clear(on_hold, sampled, version):
                                feed.withdraw()
                                return False
                            valid = (current and feed.still_current(selected, wait=False)
                                     and (prior is None or prior.current(window.wall())))
                            if window.clock() >= sampled + FRAME_MS/1000:
                                feed.withdraw()
                                return False
                            return valid

                        return window.charge(cost, current=ready)

                    return link.put(raw, begin=lambda: authorize(len(raw)), resume=lambda: authorize(0))

                def emit(block, selected=None):
                    nonlocal tail, tail_source
                    # Prepare the safe prefix first. A continuous, still-current
                    # tail can replace it only in the same worker write as the
                    # first picture. No wait can separate those decisions.
                    packets, next_tail = mux.playout(block, position, tail, continuous=False)
                    prefix = len(tail)
                    ms, picture = packets[prefix]
                    committed = False
                    if prefix and selected and selected.continuous and tail_source.current(window.wall()):
                        joined = b"".join(raw for _, raw in tail) + picture
                        if len(joined) <= 1 << 20:  # Respect the worker's existing limit.
                            committed = send(ms, joined, selected, tail_source)
                    if not committed:
                        if selected and not feed.still_current(selected):
                            return False
                        for t, silence in packets[:prefix]:
                            send(t, silence)
                        tail = []  # Never replay the prefix on a late fallback.
                        if not send(ms, picture, selected):
                            return False
                    for t, raw in packets[prefix+1:]:
                        send(t, raw)
                    tail = next_tail
                    tail_source = selected.item if selected else None
                    return True

                while True:
                    # FLV timestamps are relative to one connection. Finish
                    # the last whole GOP that fits, then use the normal fresh
                    # connection path without resetting the session meter.
                    if window.until is None and (position + 1)*BLOCK_MS > _FLV_CLOCK_MS:
                        break
                    window.wait(start + position*BLOCK_MS/1000)
                    selected = None if on_hold() or position == 0 else feed.select()
                    if selected and previous != "program":
                        report("program", position)
                        previous = "program"
                    if not (selected and feed.still_current(selected) and emit(selected.block, selected)):
                        block = mux.loop[slate % len(mux.loop)]
                        slate += 1
                        if previous != "standby":
                            report("standby", position)
                            previous = "standby"
                        emit(block)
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
        if acquire is not None and not window.attempted:
            raise
        report("broadcast ended")
    finally:
        stop.set()
        if isinstance(secret, bytearray):
            secret[:] = bytes(len(secret))
        if thread is not None and thread.is_alive():
            if hasattr(reader, "cancel"):
                reader.cancel()
            thread.join(timeout=1)
