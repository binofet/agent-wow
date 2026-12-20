"""Parent side of the keyless program. Only the normal launcher owns output."""
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import select
import signal
import struct
import subprocess
import sys
import threading
import time

from . import mux, pvp, release, sender
from .mux import require

# The existing release pipe media bound, plus a separate bounded JSON envelope.
RECORD = struct.Struct("!II32s")
PROGRAM = "PROGRAM"


@dataclass(frozen=True, kw_only=True)
class Picture(sender.Verified):
    """Every visible input can revoke the whole composite, including joined sound."""
    revocable = True
    pins: tuple
    lanes: tuple
    prepared: float
    controls: object = None

    @property
    def stream(self):
        return tuple((lane, pin.stream) for lane, pin in zip(self.lanes, self.pins))

    def current(self, now):
        return (all(p.current(now) for p in self.pins)
                and (self.controls is None or self.controls.current()))

    def intact(self, now):
        return (all(p.intact(now) for p in self.pins)
                and (self.controls is None or self.controls.intact()))


class ProgramFeed(sender.Feed):
    """The worker already decoded two consecutive sealed blocks on each lane.

    Its one program FIFO is *not* a camera. A switch does not require encoding
    a second GOP to prime it. Per-take positions survive cuts, holds and EOF.
    """
    def __init__(self, splicer, clock, wall):
        super().__init__(splicer, clock, wall)
        self.earliest = self.clock()
        self.previous = None

    def withdraw(self, rejected=None):
        super().withdraw(rejected)
        self.earliest = self.clock()
        self.previous = None

    def offer(self, item, epoch):
        if item is None:
            # No ready picture for the next cut. Let the current authorized
            # one finish. A real withdrawal also latches in its BoundShot.
            with self.lock:
                self.pending.clear()
            return
        block = self.splicer.program(item.flv)
        if not item.current(self.wall()):
            return
        with self.lock:
            if (epoch != self.epoch or item.prepared < self.earliest
                    or any(p.sequence <= self.positions.get(p.stream, 0) for p in item.pins)):
                return
            for p in item.pins:
                self.positions[p.stream] = p.sequence
            self.pending.clear()
            self.pending.append((item.prepared, item, block))

    def select(self, *, entering=False):
        with self.lock:
            prior = self.previous if self.primed and not entering else None
            self.primed = False
            self.previous = None
            if not self.pending:
                return None
            when, item, block = self.pending.pop()
            # Same queued-picture bound as Feed.select, including worker time.
            if not 0 <= self.clock() - when <= sender.QUEUE_SECONDS or not item.current(self.wall()):
                return None
            continuous = (prior is not None and prior.stream == item.stream
                          and prior.muted == item.muted and all(
                              p.sequence == last.sequence + 1 for p, last in zip(item.pins, prior.pins)))
            self.primed = True
            self.previous = item
            return sender.Selection(when, item, block, self.epoch, continuous)


class Program:
    """Own only the isolated compositor group, never a second transport."""
    def __init__(self, host, lanes, dual, event, *, private=False, cadence=mux.Cadence.STANDARD):
        require(isinstance(cadence, mux.Cadence) and (not private or cadence is mux.Cadence.STANDARD))
        self.cadence = cadence
        self.private = private
        self.host, self.lanes, self.dual, self.event = host, tuple(lanes), dual, event
        require(self.lanes and len(set(self.lanes)) == len(self.lanes))
        for lane in self.lanes:
            pvp.content_for(lane)
        self.lock = threading.Lock()
        self.child = self.mux = None
        self.cancelled = False
        self.cutoffs = {}
        self.status = None

    def _start(self):
        with self.lock:
            require(not self.cancelled and self.child is None)
            env = {k: os.environ[k] for k in ("HOME", "PATH", "LD_LIBRARY_PATH") if k in os.environ}
            self.child = subprocess.Popen(
                [sys.executable, "-IB", str(Path(__file__).with_name("gpu_worker.py")),
                 "dual" if self.dual else "single", "private" if self.private else "output",
                 str(self.cadence.value), *self.lanes],
                env=env, close_fds=True, start_new_session=True, stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE, stderr=None if self.private else subprocess.DEVNULL)

    def _close(self, cancel=False):
        with self.lock:
            self.cancelled |= cancel
            child, self.child = self.child, None
            if child is None:
                return
            # The session leader is our unreaped child. Only its private
            # program and owned codec belong to this process group.
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            finally:
                child.wait()
                child.stdout.close()

    def cancel(self):
        self._close(True)

    def _record(self, check=None):
        child = self.child
        require(child is not None)
        fd = child.stdout.fileno()

        def read(size):
            data = bytearray()
            while len(data) < size:
                # Use the existing sender control cadence even before opening
                # the key. No expiry on the owner's live input or startup.
                if check is not None:
                    check()
                    interval = (self.cadence.tick if self.cadence is mux.Cadence.HD30
                                else sender.CONTROL_INTERVAL)
                    if not select.select([fd], [], [], interval)[0]:
                        continue
                part = os.read(fd, size - len(data))
                if not part:
                    raise EOFError
                data.extend(part)
            return bytes(data)

        meta, size, digest = RECORD.unpack(read(RECORD.size))
        require(0 < meta <= release._MAX and size <= release._MAX)
        payload = read(meta + size)
        require(hashlib.sha256(payload).digest() == digest)
        return json.loads(payload[:meta], object_pairs_hook=pvp.unique_fields), bytes(payload[meta:])

    def _check_framing(self, blocks, check):
        # Before any connection, confirm the transport accepts the actual
        # resident tags. Four GOPs span all 375 AAC packets and every cut
        # phase. No camera, mixer or extra encoding is involved.
        from copy import copy
        from .worker import packets
        clock = copy(self.mux)
        clock.cadence, clock.mix = self.cadence, None
        held = []
        for position, block in enumerate(blocks):
            if check is not None:
                check()
            groups, tail = clock.groups30(block, position)
            for group in groups:
                tags = tuple(raw for _, raw in group)
                require(packets(b"".join(tags)) == tags)
            opening = groups[0]
            if held:
                tags = tuple(raw for _, raw in held + opening)
                require(packets(b"".join(tags)) == tags)
            for _, tag in tail:  # Muted discontinuities send individual tags.
                require(packets(tag) == (tag,))
            held = tail
        # Wrap on the *next* 8 s boundary, never reset timestamps at a join.
        opening, _ = clock.groups30(blocks[0], len(blocks))
        tags = tuple(raw for _, raw in held + opening[0])
        require(packets(b"".join(tags)) == tags)

    def _loop(self, check=None):
        # Reuse the original verified silent AAC. Pin the *actual* sequence
        # header and four new IDRs made from the hash-pinned resident artwork.
        blocks, config = [], None
        for i in range(4):
            meta, raw = self._record(check)
            require(meta == {"slate": i})
            headers, video, audio = mux.parse(raw, 1, self.cadence)
            require(headers[mux.AUDIO] == self.mux.config[mux.AUDIO]
                    and all(a == self.mux.silence for a in audio))
            require(config is None or config == headers)
            config = headers
            blocks.append(mux.Block(tuple(video), ()))
        if self.cadence is mux.Cadence.HD30:
            self._check_framing(blocks, check)
        return config, tuple(blocks)

    def _picture(self, check=None):
        from .cli import Camera, Problem
        meta, raw = self._record(check)
        rows, ready = meta["pins"], meta["ready"]
        require(type(rows) is list and len(rows) <= (2 if self.dual else 1)
                and type(ready) is list and all(isinstance(k, str) for k in ready))
        controls = None
        mapping = dict.fromkeys(self.lanes, (None, None))
        if self.private:
            from .preview import registered, Sparse, VisibleControls
            if rows:
                for row in rows:
                    pvp.content_for(row[0])
                controls = VisibleControls(self.host, {row[0]: row[-2] for row in rows})
            mapping = registered(self.host, self.lanes)
        status = tuple(k for k in mapping if k in ready)
        if self.status != status:
            self.status = status
            for lane in mapping:
                self.event(lane, "Pair ready" if lane in status else "Picture unavailable")
        if not rows:
            require(not raw)
            return None
        lanes, pins = [], []
        for lane, version, identity, seq, first_ns, registration, muted in rows:
            if lane not in mapping:
                return None
            directory, stamp = mapping[lane]
            if registration != (list(stamp) if stamp is not None else None):
                return None
            require(lane not in lanes and type(seq) is int
                    and seq >= 2 and type(muted) is bool)
            try:
                if first_ns is not None:
                    require(self.private and muted)
                    if directory is None:
                        return None
                    source = Sparse(directory, lane)
                    pin = source.pin(first_ns, seq)
                    if (tuple(version) != source.version or tuple(identity) != source.identity
                            or not pin.current(time.time())):
                        return None
                    lanes.append(lane)
                    pins.append(pin)
                    continue
                if directory is not None:
                    return None
                camera = Camera(self.host, lane)
                root, pair, _, origin, until = camera.args
                if tuple(version) != camera.version or tuple(identity) != pair:
                    return None
                key = lane, root, pair
                if key not in self.cutoffs:
                    self.cutoffs[key] = origin, pvp.Cutoff(until)
                first_origin, cutoff = self.cutoffs[key]
                require(first_origin == origin and cutoff.until == until)
                start = origin + seq * pvp.SECONDS
                pin = camera.bound(pvp.Shot(seq, start + pvp.SECONDS, b"", start, until,
                                            cutoff, muted=muted))
                if not pin.current(time.time()):
                    return None
            except (OSError, Problem, ValueError):
                return None
            lanes.append(lane)
            pins.append(pin)
        require(type(meta["prepared"]) in (float, int) and 0 < meta["prepared"] <= sender.boot())
        return Picture(pins[0].sequence, max(p.captured for p in pins), raw,
                       min(p.oldest for p in pins), pins=tuple(pins), lanes=tuple(lanes),
                       prepared=meta["prepared"], muted=pins[0].muted, controls=controls)

    def prime(self, standby, mix, check):
        self.mux = mux.Splicer(standby, mix)
        self._start()
        headers, loop = self._loop(check)
        self.mux.config, self.mux.loop = headers, loop
        self.mux.cadence = self.cadence
        self.mux.header = mux.HEADER + b"".join(mux.packet(k, 0, headers[k])
                                                 for k in (mux.VIDEO, mux.AUDIO))
        # The verified resident loop is sufficient for startup. Real inputs
        # join through _picture and ProgramFeed under the usual cut guards.

    def __call__(self):
        try:
            if self.child is None:
                self._start()
                config, _ = self._loop()
                require(config == self.mux.config)
            while True:
                yield self._picture()
        finally:
            self._close()
