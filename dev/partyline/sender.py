"""Drive one approved broadcast. Input outages and output failures are independent."""
from collections import deque
from dataclasses import dataclass, field
import math
import re
import threading
import time

from .director import AudioGuard, Director, finish_cut
from .link import Link
from .music import Unavailable
from .mux import MAX_CAMERA_AGE_SECONDS, PROGRAM_DELAY_SECONDS
from .mux import AUDIO, BLOCK_MS, VIDEO, Block, Cadence, Splicer, packet

_TAG_TICK = .001  # Existing finite-session sampling rule. Never bounds ongoing YouTube.
_FLV_CLOCK_MS = 1 << 32
QUEUE_SECONDS = 5  # Existing maximum age of a queued picture at its first tag.
CONTROL_INTERVAL = .1  # Existing Window.wait sampling cadence.


def boot():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


class Ended(Exception):
    """A terminal owner, time or budget decision. Never retry it."""


class Window:
    def __init__(self, until, allowance, permitted, *, local_clear=lambda: True,
                 control_version=lambda: None, cancelled=lambda: False, stopped=lambda: False,
                 youtube_ongoing=False, private=False,
                 clock=boot, wall=time.time, sleep=time.sleep):
        if not callable(permitted) or type(youtube_ongoing) is not bool:
            raise ValueError("invalid broadcast authority")
        self.private = private
        if type(private) is not bool or (private and youtube_ongoing):
            raise ValueError("invalid preview mode")
        if private or youtube_ongoing:
            if until is not None or allowance is not None:
                raise ValueError("unexpected limits for ongoing YouTube session")
        elif (until is None or not math.isfinite(until) or until <= wall()
              or type(allowance) is not int or allowance <= 0):
            raise ValueError("invalid broadcast window")
        self.clock, self.wall, self.sleep = clock, wall, sleep
        self.deadline = None if private or youtube_ongoing else clock() + (until-wall())
        self.until, self.remaining, self.permitted = until, allowance, permitted
        self.attempted = 0
        self.local_clear = local_clear
        self.control_version = control_version
        self.cancelled = cancelled
        self.ended = False
        self.end_reason = None
        self.stopped = stopped
        self.tick = Cadence.STANDARD.tick
        self.control_interval = CONTROL_INTERVAL

    def end(self, reason):
        # Only fixed codes go to the receipt. In particular, never serialize
        # exception text, operator paths or the value returned by a callback.
        if not self.ended:
            self.end_reason = reason
        self.ended = True
        raise Ended from None

    def check(self, cost=0):
        self.charge(cost)

    def _check_time(self):
        if self.ended or (self.until is not None and
                          (self.wall() >= self.until or self.clock() >= self.deadline)):
            self.end("time_limit")
        # Signals can arrive during the last directory lookup or selection.
        # Read the latch without doing any more filesystem work.
        if self.cancelled():
            self.end("signal")

    def _check_local(self):
        if self.ended or self.local_clear() is not True:
            self.end("local_stop")
        self._check_time()

    def snapshot(self):
        try:
            return self.control_version()
        except Exception:
            # Missing control directories also make STOP unverifiable.
            self.end("control_unreadable")

    def cut_clear(self, hold, sampled, version):
        # Keep the original two-sample freshness rule for bounded shows.
        # A stable ongoing scan always returns on its first pass.
        for _ in range(2):
            start = self.clock()
            self.check()
            held = hold()
            self.check()
            if version != self.snapshot():
                self.check()  # Latch a STOP that raced the final lookup.
                return False
            now = self.clock()
            if held or now >= sampled + self.tick:
                return False
            if self.until is None or now < start + _TAG_TICK:
                return True
        return False

    def _scan(self, version):
        if self.until is not None:
            # Preserve the finite, metered launcher's original fail-closed
            # resample, including a zero-cost continuation of a short write.
            for _ in range(2):
                if self.permitted() is not True:
                    self.end("owner_revoked")
                start = self.clock()
                self._check_local()
                if self.clock() < start + _TAG_TICK:
                    break
            else:
                self.end("control_stale")
            return version is None or version == self.snapshot()

        # Bracket all local lookups with ownership checks. A successful
        # ongoing scan completes even under sustained scheduling delay.
        if self.permitted() is not True:
            self.end("owner_revoked")
        self._check_local()
        stable = version is None or version == self.snapshot()
        if not stable:
            self._check_local()
        if self.permitted() is not True:
            self.end("owner_revoked")
        if not stable:
            # A changed STANDBY control discards the cut without ending
            # the program. STOP is latched separately across all paths.
            return False
        return True

    def charge(self, cost, *, current=None, sampled=None, intact=None, queued_at=None, audible=None):
        try:
            pin = self.until is None or current is not None
            version = self.snapshot() if pin and not self.ended else None
            self._check_local()
            if (type(cost) is not int or cost < 0
                    or (self.remaining is not None and cost > self.remaining)):
                self.end("invalid_cost" if type(cost) is not int or cost < 0 else "byte_limit")
            stable = self._scan(version)
            if current is not None:
                if not stable:
                    return False
                # Even a nonblocking feed lock leaves filesystem reads for
                # the current shot and any prior AAC tail. Close the same
                # pinned scan AFTER both, including on a short write.
                ready = current()
                self._check_time()
                if not ready:
                    return False
                if not self._scan(version):
                    return False
            # Check after the last path lookup, including on plain
            # standby writes and zero-cost continuations.
            if self.stopped():
                self.end("stop_marker")
            if audible is not None and not audible():
                return False
            if current is not None:
                # Withdrawal can finish during the closing STOP scan or a
                # prior audio check. Inspect only already pinned state here.
                retained = intact is None or intact()
                now = self.clock()
                # A slow closing scan must not extend a camera decision.
                # Reject this cut and let the existing fallback take over.
                if (not retained
                        or (queued_at is not None and not 0 <= now - queued_at <= QUEUE_SECONDS)
                        or (sampled is not None and now >= sampled + self.tick)):
                    self._check_time()
                    return False
            self._check_time()
        except Exception:
            self.end("control_unreadable")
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
            self.sleep(min(left, self.control_interval))


@dataclass(frozen=True)
class Verified:
    sequence: int
    captured: float  # End of the block, for minimum delay.
    flv: bytes
    oldest: float | None = None
    muted: bool = field(default=False, kw_only=True)

    # A live owner can revoke a block even after its first picture.
    revocable = False

    def intact(self, now):
        return Verified.current(self, now)

    def current(self, now):
        # Legacy approved readers supply just the end of a fixed-length
        # block. A cut ledger can show that it actually took longer.
        start = self.captured - BLOCK_MS/1000 if self.oldest is None else self.oldest
        return PROGRAM_DELAY_SECONDS <= now - self.captured <= now - start < MAX_CAMERA_AGE_SECONDS


@dataclass(frozen=True)
class Selection:
    when: float
    item: Verified
    block: Block
    epoch: int
    continuous: bool
    lane: str | None = None


class Feed:
    """Mailbox for the already verified delayed release reader. Never block output."""
    def __init__(self, splicer, clock=boot, wall=time.time):
        self.splicer, self.clock, self.wall = splicer, clock, wall
        self.lock = threading.Lock()
        self.pending = deque(maxlen=3)
        self.high = -1
        self.stream = None
        self.positions = {}
        self.epoch = 0
        self.primed = False
        self.last_selected = -1
        self.last_muted = False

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
            stream = getattr(item, "stream", None)
            if stream != self.stream:
                # Take numbers start over. Remember each retired take's own
                # high-water mark in case the owner later republishes it.
                self.positions[self.stream] = self.high
                self.stream, self.high = stream, self.positions.get(stream, -1)
                self.pending.clear()
                self.primed = False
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

    def select(self, *, entering=False):
        with self.lock:
            if entering:
                self.primed = False
                while len(self.pending) > 2:
                    self.pending.popleft()
            now, wall = self.clock(), self.wall()
            while self.pending:
                # A stale second block cannot prime the first one either.
                if not all(0 <= now-when <= QUEUE_SECONDS and item.current(wall)
                           for when, item, _ in self.pending):
                    self.primed = False
                    self.pending.popleft()
                    continue
                # Two consecutive independently decodable GOPs before resuming.
                if not self.primed and len(self.pending) < 2:
                    return None
                when, item, block = self.pending.popleft()
                # A fast recovery can prime two new blocks before the next
                # cut. A queue overrun can also skip a block without a gap
                # in the received sequence. Neither continues the old audio.
                # A mute change on the same camera is also an audio cut.
                # Do not join the held AAC pair to the next picture or mix.
                continuous = (self.primed and item.sequence == self.last_selected + 1
                              and item.muted == self.last_muted)
                self.last_selected = item.sequence
                self.last_muted = item.muted
                self.primed = True
                return Selection(when, item, block, self.epoch, continuous)
            self.primed = False
            return None

    def still_current(self, selected, *, wait=True):
        return self._authorized(selected, wait, queued=True)

    def still_playing(self, selected, *, wait=True):
        # Five seconds is the queue limit at the first picture. A block that
        # started inside it still checks owner, clocks and epoch on every tag.
        return self._authorized(selected, wait, queued=False)

    def intact(self, selected, prior=None):
        # The output thread is the only selector. A new producer epoch
        # invalidates both picture and held audio even if already refilled.
        now = self.wall()
        return ((prior is None or prior.intact(now)) and selected.item.intact(now)
                and self.primed and selected.epoch == self.epoch)

    def _authorized(self, selected, wait, *, queued):
        # No control I/O under the producer lock. Once we have our final
        # local sample, contention must invalidate it, never delay its use.
        if not self.lock.acquire(blocking=wait):
            self.withdraw()
            return False
        try:
            if (self.primed and selected.epoch == self.epoch
                    and (not queued or 0 <= self.clock() - selected.when <= QUEUE_SECONDS)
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


def broadcast(secret, standby, reader, window, event, *, connect=Link, hold=lambda: False, mix=None):
    """Own exactly one in-memory session key. Reader never sees it.

    reader() returns an iterator of Verified, after all existing source, privacy,
    seal and release checks. Only the isolated worker touches the YouTube socket.
    """
    if window.private or not isinstance(secret, bytearray) or not re.fullmatch(rb"[A-Za-z0-9_-]{12,128}", secret):
        if isinstance(secret, bytearray):
            secret[:] = bytes(len(secret))
        raise ValueError("invalid terminal input")
    return _playout(secret, standby, reader, window, event, connect, hold, mix)


def preview(standby, reader, window, event, sink, *, hold):
    from .preview import Local
    if not window.private or not reader.private or type(sink) is not Local or not callable(hold):
        raise ValueError("expected a private program")
    return _playout(None, standby, reader, window, event, sink, hold, None)


def _playout(secret, standby, reader, window, event, connect, hold, mix):
    def report(*args):
        try:
            event(*args)
        except Exception:
            pass  # An unavailable status display cannot stop media.

    stop = threading.Event()
    workers = []
    try:
        if window.private != (secret is None) or getattr(reader, "private", False) != window.private:
            raise ValueError("wrong program destination")
        from .gpu import PROGRAM, Program, ProgramFeed
        program = isinstance(reader, Program)
        commentary = mix if mix is not None and hasattr(mix, "render") else None
        mux = reader.mux if program else Splicer(standby, mix)
        fast = mux.cadence is Cadence.HD30
        window.tick = mux.cadence.tick
        window.control_interval = window.tick if fast else CONTROL_INTERVAL
        window.check()
        if program:
            reader = {PROGRAM: reader}
        rotating = isinstance(reader, dict)
        if mix and not rotating:
            raise ValueError("program mix requires guarded cameras")
        inputs = reader if rotating else {None: reader}
        factory = ProgramFeed if program else Feed
        feeds = {name: factory(mux, window.clock, window.wall) for name in inputs}
        feed = Director(feeds) if rotating else feeds[None]
        # Bind queued media before selection or any worker wait. Only a
        # withdrawal can accept a new version. In particular a short send
        # must finish against the same version as the original attempt.
        version = window.snapshot()

        def discard():
            nonlocal version
            version = window.snapshot()
            feed.withdraw()

        def on_hold():
            try:
                if hold() is False:
                    return False
            except Exception:
                pass  # An unreadable standby control must also cut both tracks.
            discard()
            return True

        for name, source in inputs.items():
            if source is None:
                continue
            thread = threading.Thread(target=feeds[name].pump, args=(source, stop, report), daemon=True)
            thread.start()
            workers.append((thread, source))
        delay = 0.
        while True:
            link = None
            try:
                if mix:
                    mix.window = window
                    mix.prepare(0, mux.silence)
                window.check(65536)  # charge only an actual connection attempt
                link = connect(secret, window.check)
                link.put(mux.header, begin=lambda: window.charge(len(mux.header)))
                report("transport opened")
                if commentary:
                    commentary.connected(report)
                start = window.clock()
                if mix:
                    mix.start = start
                position, slate, previous = 0, 0, None
                tail = []  # Never carry unsent audio across connections.
                tail_source = None
                held_bed = []

                def send(ms, raw, selected=None, prior=None, *, playing=False):
                    if (mix and not fast and selected is None and raw[0] == AUDIO and mix.held(ms)
                            and (window.deadline is None or start + (position+1)*BLOCK_MS/1000 < window.deadline)):
                        # Standby and revoked cuts also have overlapping AAC.
                        # Resolve them with the next control sample, except
                        # for a known final block with no next picture.
                        held_bed.append(ms)
                        return True
                    target = start + ms/1000
                    if mix:
                        target = max(target, mix.local_ready)
                    window.wait(target)
                    if window.clock()-target > 2:
                        raise TimeoutError("connection fell behind")

                    def authorize(cost, audible=None):
                        if selected is None:
                            return window.charge(cost, audible=audible)
                        # Time the entire scan, including the first path in
                        # each control set and the wait for the feed lock.
                        sampled = window.clock()
                        window.check()
                        if on_hold():
                            return False

                        def ready():
                            if on_hold():
                                return False
                            window.check()
                            # Wait for the producer before the final scan.
                            # Never block on the producer after that scan.
                            check = feed.still_playing if playing else feed.still_current
                            current = check(selected)
                            if not window.cut_clear(on_hold, sampled, version):
                                discard()
                                return False
                            valid = (current and check(selected, wait=False)
                                     and (prior is None or prior.current(window.wall())))
                            if window.clock() >= sampled + window.tick:
                                discard()
                                return False
                            return valid

                        return window.charge(cost, current=ready, sampled=sampled, audible=audible,
                                             queued_at=None if playing else selected.when,
                                             intact=lambda: feeds[selected.lane].intact(selected, prior))

                    resume = (lambda: authorize(0)) if selected is not None else None

                    def put(frame):
                        return link.put(frame, begin=lambda: authorize(len(frame)), resume=resume)

                    if not commentary:
                        return put(raw)

                    raw, released, live, refused = commentary.render(
                        raw, selected, prior, max(ms, position * BLOCK_MS))
                    if live is None:
                        sent = put(raw)
                    else:
                        revoked = False

                        def audible():
                            nonlocal revoked
                            revoked = not live()
                            return not revoked

                        # A short write has already been charged. Recheck
                        # this exact press even on standby. On loss Link
                        # aborts the incomplete frame without substitution.
                        sent = link.put(raw, begin=lambda: authorize(len(raw), audible),
                                        resume=lambda: authorize(0, live))
                        if sent is False and revoked:
                            sent = put(released())
                    # Only a definitive refusal before byte one reaches
                    # this branch. A short or uncertain write raises.
                    if sent is False and refused is not None:
                        refused()
                    return sent

                def changed(cut):
                    nonlocal previous
                    name = (cut.lane or "program") if cut else "standby"
                    if program and cut:
                        name = "+".join(cut.item.lanes)
                        report("selected", name, "sequence", cut.item.sequence, "end_age_s",
                               round(window.wall() - cut.item.captured, 3), "oldest_age_s",
                               round(window.wall() - cut.item.oldest, 3),
                               "muted" if cut.item.muted else "game")
                    if name != previous:
                        if cut and cut.lane:
                            report("program", position, name)
                        else:
                            report(name, position)
                            if program and not window.private and cut is None:
                                report("fallback", "playing_guard")
                        previous = name

                def standby_video():
                    nonlocal slate
                    block = mux.loop[slate % len(mux.loop)]
                    slate += 1
                    return block.video

                def emit30(block, selected):
                    nonlocal tail, tail_source
                    try:
                        groups, pending = mux.groups30(block, position)
                    except Unavailable:
                        report("input unavailable", "camera audio")
                        return False

                    def safe(tags, replacement):
                        return [(t, packet(VIDEO, t, next(replacement)) if raw[0] == VIDEO
                                 else packet(AUDIO, t, mux.bed(t))) for t, raw in tags]

                    def clear_prefix():
                        # A discontinuity mutes the whole overlap. A deferred
                        # P picture still needs its old authority or a new IDR.
                        for t, raw in tail:
                            if raw[0] == AUDIO:
                                send(t, packet(AUDIO, t, mux.bed(t)))
                            elif tail_source is None:
                                send(t, raw)  # Already the resident loop.
                            elif not (selected and tail_source.epoch == selected.epoch
                                      and send(t, raw, selected, tail_source.item)):
                                send(t, packet(VIDEO, t, standby_video()[0]))

                    for index, group in enumerate(groups):
                        stamp = group[-1][0]
                        payload = b"".join(raw for _, raw in group)
                        committed = False
                        if tail:
                            if (selected and selected.continuous and tail_source
                                    and selected.epoch == tail_source.epoch and keep_tail
                                    and tail_source.item.current(window.wall())):
                                prefix = (mix.continuation(tail) if mix else
                                          b"".join(raw for _, raw in tail))
                                if len(prefix) + len(payload) <= 1 << 20:
                                    committed = send(stamp, prefix + payload, selected, tail_source.item)
                            if not committed:
                                clear_prefix()
                            tail, tail_source = [], None
                        if not committed and not send(stamp, payload, selected, playing=bool(index)):
                            if not index:
                                return False
                            # One GPU program feeds the director. No second
                            # lane is available to splice mid-GOP. Substitute
                            # the remaining ticks from the resident IDR and
                            # keep camera audio out of the next boundary too.
                            replacement = iter(standby_video())
                            for rest in groups[index:]:
                                for t, raw in safe(rest, replacement):
                                    send(t, raw)
                                    if raw[0] == VIDEO:
                                        changed(None)
                            tail, tail_source = safe(pending, replacement), None
                            return True
                        if not index:
                            changed(selected)
                    tail, tail_source = pending, selected
                    return True

                def emit(block, selected=None):
                    nonlocal tail, tail_source, previous, slate
                    if fast:
                        return emit30(block, selected)
                    # Prepare the safe prefix first. A continuous, still-current
                    # tail can replace it only in the same worker write as the
                    # first picture. No wait can separate those decisions.
                    try:
                        packets, next_tail = mux.playout(block, position, tail, continuous=False)
                    except Unavailable:
                        report("input unavailable", "camera audio")
                        return False
                    prefix = len(tail)
                    ms, picture = packets[prefix]
                    committed = False
                    if (prefix and selected and selected.continuous and keep_tail
                            and tail_source.item.current(window.wall())):
                        audio = mix.continuation(tail) if mix else b"".join(raw for _, raw in tail)
                        joined = audio + picture
                        if len(joined) <= 1 << 20:  # Respect the worker's existing limit.
                            committed = send(ms, joined, selected, tail_source.item)
                    if not committed:
                        if selected and not feed.still_current(selected):
                            return False
                        for t, silence in packets[:prefix]:
                            send(t, silence)
                        tail = []  # Never replay the prefix on a late fallback.
                        if not send(ms, picture, selected):
                            return False
                    if rotating:
                        changed(selected)
                    live = selected if selected and (mix or selected.item.revocable) else None
                    guarded = rotating and live is not None
                    # Pass the entire GOP through the guard. Its last two AAC
                    # tags stay unsent for the existing cross-GOP tail logic.
                    outgoing = packets + next_tail if guarded else packets
                    write_tag = AudioGuard(send, mux.bed) if guarded else send
                    for i in range(prefix+1, len(outgoing)):
                        t, raw = outgoing[i]
                        if write_tag(t, raw, live, playing=True):
                            continue
                        if rotating:
                            tail, tail_source = [], None
                            finish_cut(feed, selected, outgoing[i:], send,
                                       mux, standby_video, changed)
                            return True
                        # Start the loop at an IDR on the very next video
                        # timestamp. Mute every unsent AAC tag including the
                        # held pair, without resetting the connection clock.
                        discard()
                        tail, tail_source = [], None
                        fallback = iter(mux.loop[slate % len(mux.loop)].video)
                        slate += 1
                        previous = "standby"
                        report("standby", position)
                        for stamp, tag in packets[i:] + next_tail:
                            kind = tag[0]
                            body = next(fallback) if kind == VIDEO else mux.silence
                            send(stamp, packet(kind, stamp, body))
                        return True
                    tail = next_tail
                    tail_source = selected
                    return True

                while True:
                    # A fresh connection resets the 32-bit FLV timestamp,
                    # never the ongoing session's attempted-byte count.
                    if window.until is None and (position + 1)*BLOCK_MS > _FLV_CLOCK_MS:
                        break
                    window.wait(start + position*BLOCK_MS/1000)
                    if window.snapshot() != version:
                        discard()
                    held = on_hold()
                    selected = None if held or position == 0 else feed.select()
                    keep_tail = True
                    if mix and position:
                        game = selected.block.audio if selected else ()
                        previous_audio = (tail_source.block.audio if tail and tail_source and selected
                                          and selected.continuous else ())
                        keep_tail = mix.prepare(position, mux.silence, game, previous_audio)
                        window.check()
                        if not mix.ready:
                            report("input unavailable", "program audio")
                            discard()
                            selected = None
                        for stamp in held_bed:
                            send(stamp, packet(AUDIO, stamp, mux.bed(stamp)))
                        held_bed.clear()
                    skipped = set()
                    while selected:
                        if not rotating:
                            changed(selected)
                        if feed.still_current(selected) and emit(selected.block, selected):
                            break
                        selected = feed.alternate(selected, skipped) if rotating else None
                    else:
                        block = mux.loop[slate % len(mux.loop)]
                        slate += 1
                        if previous != "standby":
                            report("standby", position)
                            if program and not window.private:
                                reason = "global_hold" if held else feeds[PROGRAM].reason
                                report("fallback", "delivery_guard" if reason == "selected" else reason)
                            previous = "standby"
                        emit(block)
                    position += 1
                    if position >= 5:
                        delay = 0.
            except OSError as exc:
                report("transport lost", type(exc).__name__, delay)
            finally:
                if commentary:
                    commentary.disconnected()
                if link is not None:
                    link.close()
            discard()
            window.wait(window.clock()+delay)
            delay = min(5., max(.5, delay*2))
    except Ended:
        report("broadcast ended")
    finally:
        stop.set()
        if isinstance(secret, bytearray):
            secret[:] = bytes(len(secret))
        if mix:
            mix.close()
        for thread, source in workers:
            if hasattr(source, "cancel"):
                source.cancel()
        for thread, _ in workers:
            thread.join(timeout=1)
