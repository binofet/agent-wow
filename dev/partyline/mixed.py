"""Cleared World and Dire Maul West takes for one rotating Party Line show.

The owner supplies the filtered scene, private viewer and independent clearance
for each closed cut. Check on source/clock/stop events, withdraw immediately on
loss and leave the context on any exit. No audio comes from the adapter.
"""
from contextlib import contextmanager, ExitStack
from dataclasses import dataclass, replace
import fcntl
from pathlib import Path
import threading
import time

from . import pvp, release, warsong, world
from .mux import require

_ALIASES = {"WORLD": "World", "INSTANCE": "West"}
_NS = 1_000_000_000
_FPS = 30
_CUT = 8  # record_view.encode_video's observation-only segment_time
_FRAMES = _CUT * _FPS


@dataclass(frozen=True)
class Take(world.Take):
    """Owner clearance. origin is only the reader's conservative delay clock."""
    until: int | str
    lane: str
    alias: str
    launcher_pid: int
    audio_runtime: Path | None  # Explicit None discards all sound for this take.
    observer_pid: int
    renderer_pid: int
    first_frame_utc_ns: int  # Original readback of viewer frame ZERO across renewals.
    first_frame: int = 0  # Global presentation slot, never the CSV row number.
    overlay: bool = True

    @property
    def processes(self):
        return {self.encoder_pid, self.launcher_pid, self.observer_pid, self.renderer_pid}

    @property
    def start_ns(self):
        return self.first_frame_utc_ns + self.first_frame // _FPS * _NS

    def __post_init__(self):
        self._validate(ongoing=True)
        require(type(self.lane) is str and self.lane in _ALIASES
                and type(self.alias) is str and self.alias == _ALIASES[self.lane]
                and len(self.processes) == 4 and all(type(p) is int and p > 0 for p in self.processes)
                and type(self.first_frame_utc_ns) is int and self.first_frame_utc_ns > 0
                and type(self.first_frame) is int and self.first_frame >= 0 and self.first_frame % _FRAMES == 0
                and self.origin == (self.start_ns + _NS - 1) // _NS and type(self.overlay) is bool)
        if self.audio_runtime is not None:
            require(isinstance(self.audio_runtime, Path) and self.audio_runtime.is_absolute())


@dataclass(frozen=True)
class Coverage:
    """Independent continuous coverage from this take's first picture, in UTC ns."""
    scene: Take
    scene_through_ns: int
    sound: Take | None
    sound_through_ns: int | None
    status: dict  # Current private record_view observation, never serialized.
    observation_only: bool  # Owner verified the filtered launch and exact binding.


def _slot(ns):
    # Match the recorder's measured readback -> nearest presentation slot.
    return (ns * _FPS + _NS // 2) // _NS


@dataclass(frozen=True)
class FrameClock:
    """Confirmed real writes and the latest uninterrupted run of viewer slots."""
    origin_ns: int
    through_ns: int
    count: int
    first_slot: int
    last_slot: int
    missed: int
    reports_gaps: bool

    @classmethod
    def read(cls, status):
        origin = status.get("firstFrameUtcNs")
        through = status.get("viewerThroughUtcNs")
        count = status.get("firstUncoveredFrame")
        require(all(type(n) is int for n in (origin, through, count))
                and 0 < origin <= through <= time.time_ns() and count > 0)
        keys = ("firstContinuousSlot", "lastCoveredSlot", "missedSlots")
        reports_gaps = any(k in status for k in keys)
        if reports_gaps:
            first, last, missed = (status.get(k) for k in keys)
            require(all(type(n) is int for n in (first, last, missed)))
        else:
            # Older recorders stop on a miss. Never infer a gap from drift.
            first, last, missed = 0, count - 1, 0
        # Slot zero is always a real write. After a gap there must be
        # at least one real row before the current continuous range.
        require(0 <= first <= last and (first == missed == 0 or 0 < missed < first)
                and count + missed == last + 1 and _slot(through - origin) == last
                and (last != 0 or through == origin))
        return cls(origin, through, count, first, last, missed, reports_gaps)

    @property
    def first_cut(self):
        """First complete aligned cut in this range, in global slots, if any."""
        start = (self.first_slot + _FRAMES - 1) // _FRAMES * _FRAMES
        return start if start + _FRAMES <= self.last_slot + 1 else None

    def cut_rows(self, start):
        """Slice the original frame-clock rows. A slice alone cannot clear a cut."""
        earliest = self.first_cut
        require(type(start) is int and start % _FRAMES == 0 and earliest is not None and start >= earliest)
        # All cumulative misses precede every slot in this range.
        row = start - self.missed
        require(0 <= row and row + _FRAMES <= self.count)
        return slice(row, row + _FRAMES)


@dataclass(frozen=True)
class Segment:
    """Owner's digest and clearance plus the corresponding recorder CSV rows."""
    take: Take
    sha256: str
    masked: bool
    game_only: bool
    closed: str  # Complete closed-segments.csv line, including newline.
    frames: tuple[tuple[int, int, int], ...]  # readback UTC ns, global PTS ms, measured elapsed ns

    def clocks(self, first):
        require(type(self.frames) is tuple and len(self.frames) == _FRAMES)
        start = first // _FPS
        number = first // _FRAMES
        name = f"{self.take.alias.lower()}-view-{number:03d}.mkv"
        # The first AAC packet shifts both tracks by 21 ms. reset_timestamps
        # removes this offset on subsequent cuts. Without sound there is no shift.
        if self.closed == f"{name},{start}.000000,{start+_CUT}.000000\n":
            require(self.take.audio_runtime is None)
            zero = 0
        else:
            require(self.closed == f"{name},{start}.{'021' if first else '000'}000,{start+_CUT}.021000\n")
            zero = 0 if first else 21
        pts = []
        for i, row in enumerate(self.frames, first):
            require(type(row) is tuple and len(row) == 3 and all(type(v) is int for v in row))
            utc, stamp, elapsed = row
            require(_slot(elapsed) == _slot(utc - self.take.first_frame_utc_ns) == i
                    and stamp == (i * 1000 + _FPS // 2) // _FPS
                    and (i != 0 or (utc == self.take.first_frame_utc_ns and elapsed == 0)))
            pts.append(stamp - start * 1000 + zero)
        return tuple(pts)


class _RecorderClock:
    """All takes from a pinned viewer must agree on its latest confirmed frame."""
    def __init__(self):
        self.lock = threading.Lock()
        self.confirmed = None

    def confirm(self, clock):
        with self.lock:
            prior = self.confirmed
            if prior is not None:
                # A new gap ends this entire delivery, including queued takes.
                # Never accept a changed range or a downgrade to a dense clock.
                require(clock.reports_gaps == prior.reports_gaps and clock.origin_ns == prior.origin_ns
                        and clock.first_slot == prior.first_slot and clock.missed == prior.missed)
                if clock.count == prior.count:
                    require(clock.through_ns == prior.through_ns)
                else:
                    require(clock.count > prior.count and clock.through_ns > prior.through_ns)
            self.confirmed = clock


class _Producer(world._Producer):
    def __init__(self, host, take, observe, stack, graph, *, recorder=None, legacy=False):
        self.last = None
        self.recorder = recorder if recorder is not None else _RecorderClock()
        self.ends = None
        self.coverage_lock = threading.Lock()
        self.legacy = legacy

        def current():
            sample = observe()
            require(type(sample) is Coverage and sample.observation_only is True and sample.scene == take)
            status = sample.status
            require(status["character"] == take.alias and status["desktopRecording"] is True
                    and status.get("observationOnly") is True
                    and not {"uiProfile", "source", "signal", "signum", "marker"} & status.keys())
            for key, pid in (("launcherPid", take.launcher_pid), ("observerPid", take.observer_pid),
                             ("rendererPid", take.renderer_pid)):
                require(type(status.get(key)) is int and status[key] == pid)
            if graph is None:
                require(sample.sound is None and sample.sound_through_ns is None)
            else:
                require(sample.sound == take)
                audio = status["audio"]
                require(audio["runtime"] == str(take.audio_runtime)
                        and audio["format"] == "aac/48000Hz/stereo" and "playback" not in audio)
                warsong._check(graph, take.audio_runtime)
            return take, sample, status

        super().__init__(host, take, current, stack, rotation=take.lane,
                         muted=graph is None, overlay=take.overlay, staged=recorder is not None)

    def _covered(self, sample, now):
        take = self.take
        clock = FrameClock.read(sample.status)
        require(clock.origin_ns == take.first_frame_utc_ns
                and clock.first_slot <= take.first_frame <= clock.last_slot)
        ends = [sample.scene_through_ns]
        if not self.muted:
            ends.append(sample.sound_through_ns)
        now_ns = time.time_ns()
        require(all(type(t) is int and clock.origin_ns <= t <= now_ns for t in ends))
        with self.coverage_lock:
            if self.ends is not None:
                require(all(end >= old for end, old in zip(ends, self.ends)))
            if self.last is not None:
                stop, frames = self.last
                rows = clock.cut_rows(stop - _FRAMES)
                readback = frames[-1][0]
                end_ns = clock.origin_ns + stop // _FPS * _NS
                if clock.missed:
                    # A late first readback must not shorten owner coverage.
                    end_ns = max(end_ns, frames[0][0] + _CUT * _NS)
                require((clock.through_ns == readback if rows.stop == clock.count else clock.through_ns > readback)
                        and min(ends) >= end_ns)
            self.recorder.confirm(clock)
            self.ends = ends
        return True

    def _receive(self, segment, raw):
        require(type(segment) is Segment and segment.take == self.take)
        first = self.take.first_frame + self.sequence * pvp.SECONDS * _FPS
        pts = segment.clocks(first)
        self.last = first + _FRAMES, segment.frames
        receipt = world.Segment(self.take, self.through, self.through + _CUT, segment.sha256,
                                True, segment.masked, segment.game_only)
        starts = tuple(row[0] // _NS for row in segment.frames[::_FPS * pvp.SECONDS])
        if self.staged and self.sequence == 0:
            # e6091b04 sender.Verified.current rejects age >=70s. Block
            # zero cannot play. Bound the binding by the actual oldest
            # readback of block one, rounded down, even when we rounded
            # the delay clock up. This never ends the owner's commission.
            until = starts[1] + 70
            self.media_cutoff = pvp.Cutoff(until)
            if self.take.until != release.OWNER_STOP:
                until = min(until, self.take.until)
            self.binding["until"] = until
        super()._receive(receipt, raw, pts=pts, readbacks=starts, motion=self.legacy)


class Show:
    """Share only identity checks across the owner's concurrent deliveries."""
    def __init__(self, host):
        self.host = host
        self.lock = threading.Lock()
        self.active = set()
        self.generations = set()
        self.runtimes = set()

    @contextmanager
    def _viewer(self, take):
        require(type(take) is Take)
        with ExitStack() as stack:
            # Both viewers call their sink wb_game.monitor. Hold the graph
            # continuously across authorized renewals, never reopen it.
            graph = None
            if take.audio_runtime is not None:
                graph = warsong._pin(stack, take.audio_runtime)
                fcntl.flock(graph, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.lock:
                require(take.generation not in self.generations and take.audio_runtime not in self.runtimes)
                for other in self.active:
                    require(take.lane != other.lane and take.processes.isdisjoint(other.processes))
                self.active.add(take)
                self.generations.add(take.generation)
                if graph is not None:
                    self.runtimes.add(take.audio_runtime)
            try:
                yield graph
            finally:
                with self.lock:
                    self.active.remove(take)

    @contextmanager
    def delivery(self, take, *, observe):
        """Continuous aligned source for the current reader."""
        require(type(take) is Take and take.start_ns == take.origin * _NS)
        with self._viewer(take) as graph, ExitStack() as stack:
            yield _Producer(self.host, take, observe, stack, graph)

    @contextmanager
    def renewable(self, take, *, observe, legacy):
        """Pin a viewer across releases in one continuous range.

        On a gap, close the old delivery. Start a new take and generation
        with the original viewer zero and a complete aligned cut from the
        new range. Use FrameClock.cut_rows to select the original CSV rows.
        """
        require(type(take) is Take and type(legacy) is bool
                and (not legacy or (take.overlay and take.audio_runtime is not None)))
        with self._viewer(take) as graph:
            lane = _Lane(self, take, observe, graph, legacy)
            try:
                yield lane
            finally:
                lane.close()


class _Lane:
    """One writer. Prepare disjoint generations ahead of the reader's delay.

    Append consecutive cuts to a still-cleared take for continuous playout.
    Across disjoint takes, fall back between the first missing reader request
    and the successor's eligible pair. Never stretch a take to fill the gap.
    check() runs on owner events. A lost viewer retires the entire lane.
    """
    def __init__(self, show, take, observe, graph, legacy):
        self.show, self.first, self.observe = show, take, observe
        self.graph, self.legacy = graph, legacy
        self.stop = pvp.Cutoff(take.until)
        self.recorder = _RecorderClock()
        self.live = None
        self.spent = None  # A withdrawn tail still anchors the next capture.
        self.retired = False
        self.writing = threading.Lock()
        self.lock = threading.Lock()
        self.checking = 0
        self.publishing = False
        self.queue = []
        self._stage(take)

    def _stage(self, take, predecessor=None):
        def current():
            require(not self.retired and self.stop.allows(time.time()))
            sample = self.observe(take)
            require(not self.retired and self.stop.allows(time.time()))
            return sample

        # Opening the writer includes its first owner observation. Do not
        # hold the transition lock or expose a half-initialized writer.
        with ExitStack() as stack:
            writer = _Producer(self.show.host, take, current, stack, self.graph,
                               recorder=self.recorder, legacy=self.legacy)
            if predecessor is not None:
                self._validate()
            with self.lock:
                require(not self.retired and (self.queue[-1][0] if self.queue else None) is predecessor)
                self.queue.append((writer, stack.pop_all()))
            return writer

    def withdraw(self):
        # Never wait for a successor's encode, observation or directory lock.
        self.retired = True
        current = self.live
        if current is not None:
            current.withdraw()

    def close(self):
        try:
            self.withdraw()
        finally:
            with self.lock:
                queue, self.queue = self.queue, []
            with ExitStack() as stack:
                for _, resources in queue:
                    stack.callback(resources.close)

    def _validate(self):
        # Pin the open writers against retirement by a competing promotion.
        # A slow observation must never serialize a separate loss check.
        with self.lock:
            require(not self.retired)
            snapshot = tuple(self.queue)
            self.checking += 1
        try:
            for writer, _ in snapshot:
                # A spent release loses its binding, never its owner checks.
                # In particular, a stop or a failed observation at the age
                # boundary must still withdraw every queued generation.
                require(writer._source_allowed())
                # Publication can spend this writer during the observation.
                # Never hold the lane lock waiting for a handoff.
                with writer.lock:
                    if writer is not self.spent:
                        writer._check_binding()
            return snapshot
        except BaseException:
            self.withdraw()
            raise
        finally:
            with self.lock:
                self.checking -= 1

    @staticmethod
    def _latest(writer, now):
        # pvp.serve asks for n, n+1 after the existing 30 s minimum delay.
        return int((now - writer.take.origin - 30) // pvp.SECONDS) - 1

    def _spend(self, candidate):
        # Keep the viewer and the exact next frame, never the old control.
        if self.spent is None:
            with candidate.lock:
                self.spent = candidate
            candidate.withdraw()
            self.live = None

    def check(self):
        try:
            snapshot = self._validate()
            with self.lock:
                require(not self.retired)
                if self.checking or self.publishing or tuple(self.queue) != snapshot:
                    return
                while True:
                    now = time.time()
                    require(self.stop.allows(now))
                    candidate, resources = self.queue[0]
                    if candidate.fresh(now):
                        if len(self.queue) == 1 or self._latest(candidate, now) < candidate.sequence:
                            break
                    elif len(self.queue) == 1:
                        self._spend(candidate)
                        return
                    # Age or the first missing request ends only this
                    # release. Fall back until another pair is eligible.
                    self.queue.pop(0)
                    resources.close()
                    self.live = self.spent = None

                def ready(now):
                    # Recompute both requested shots after any delay. Zero
                    # cannot play and sequence is the first unsealed shot.
                    return (not candidate.writing.locked()
                            and 2 <= self._latest(candidate, now) < candidate.sequence)

                # An unpublished tail can still catch up with a contiguous
                # cut. Keep its capture position and wait for another event.
                if self.live is not None or not ready(now):
                    return
                self.live = candidate
                require(not self.retired)
                candidate.staged = False
                self.publishing = True
            try:
                if not candidate._publish(ready=ready):
                    with self.lock:
                        require(not self.retired and self.live is candidate)
                        now = time.time()
                        require(self.stop.allows(now))
                        if not candidate.fresh(now):
                            self._spend(candidate)
                        else:
                            # Only a missing pair before the first pin can
                            # leave the same take open for append.
                            require(candidate.handoff.published is None)
                            self.live = None
                            candidate.staged = True
            finally:
                with self.lock:
                    self.publishing = False
        except BaseException:
            self.withdraw()
            raise

    def receive(self, segment, raw):
        try:
            require(self.writing.acquire(blocking=False))
            try:
                require(type(segment) is Segment and type(segment.take) is Take)
                writer, _ = self._validate()[-1]
                take = segment.take
                if take != writer.take:
                    first = writer.take.first_frame + writer.sequence * pvp.SECONDS * _FPS
                    require(writer.sequence and take.name != writer.take.name and
                            take == replace(self.first, generation=take.generation, name=take.name,
                                            first_frame=first,
                                            origin=self.first.origin + (first-self.first.first_frame)//_FPS))
                    with self.show.lock:
                        require(take.generation not in self.show.generations)
                        self.show.generations.add(take.generation)
                    writer = self._stage(take, writer)
                require(writer is not self.spent)
                writer.receive(segment, raw)
                self.check()
            finally:
                self.writing.release()
        except BaseException:
            self.withdraw()
            raise
