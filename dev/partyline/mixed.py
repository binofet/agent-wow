"""Cleared World and Dire Maul West takes for one rotating Party Line show.

The sole producer supplies the exact filtered scene generation and the
Laniakea private viewer that rendered it. No audio comes from the adapter.
Call check() on every ownership/coverage event, withdraw() on disconnect,
and leave the delivery context on exit, including failed recording exits.
"""
from contextlib import contextmanager, ExitStack
from dataclasses import dataclass
import fcntl
from pathlib import Path
import threading
import time

from . import warsong, world
from .mux import require

_ALIASES = {"WORLD": "World", "INSTANCE": "West"}


@dataclass(frozen=True)
class Take(world.Take):
    """One owner clearance, including its original stop and viewer identity."""
    until: int | str
    lane: str
    alias: str
    launcher_pid: int
    audio_runtime: Path | None  # Explicit None discards all sound for this take.
    overlay: bool = True

    def __post_init__(self):
        self._validate(ongoing=True)
        require(type(self.lane) is str and self.lane in _ALIASES
                and type(self.alias) is str and self.alias == _ALIASES[self.lane]
                and type(self.launcher_pid) is int and self.launcher_pid > 0
                and self.launcher_pid != self.encoder_pid
                and type(self.overlay) is bool)
        if self.audio_runtime is not None:
            require(isinstance(self.audio_runtime, Path) and self.audio_runtime.is_absolute())


@dataclass(frozen=True)
class Coverage:
    """Independent continuous coverage from the first picture, in media UTC.

    Each owner observation must carry its own binding. A recorder readiness
    flag, file timestamp or advancing scene cannot establish sound coverage.
    """
    scene: Take
    scene_through: float
    sound: Take | None
    sound_through: float | None
    status: dict  # Current private record_view observation, never serialized.
    observation_only: bool  # Owner verified the filtered launch and exact binding.


class Show:
    """Share only identity checks across the owner's concurrent deliveries."""
    def __init__(self, host):
        self.host = host
        self.lock = threading.Lock()
        self.active = set()
        self.generations = set()
        self.runtimes = set()

    @contextmanager
    def delivery(self, take, *, observe):
        """Accept world.Segment receipts for this lane alone. Never relabel."""
        require(type(take) is Take)
        with ExitStack() as stack:
            # Both viewers call their sink wb_game.monitor. Pin the private
            # graph itself, including against another open of the same graph.
            muted = take.audio_runtime is None
            if not muted:
                graph = warsong._pin(stack, take.audio_runtime)
                fcntl.flock(graph, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.lock:
                require(take.generation not in self.generations and take.audio_runtime not in self.runtimes)
                for other in self.active:
                    require(take.lane != other.lane and
                            {take.encoder_pid, take.launcher_pid}.isdisjoint({other.encoder_pid, other.launcher_pid}))
                self.active.add(take)
                self.generations.add(take.generation)
                if not muted:
                    self.runtimes.add(take.audio_runtime)
            stack.callback(self._release, take)

            def current():
                sample = observe()
                require(type(sample) is Coverage and sample.observation_only is True and sample.scene == take)
                status = sample.status
                # Older private recorders omit the marker. Independent launch
                # evidence is always required and cannot override a conflict.
                require(status["character"] == take.alias and status["desktopRecording"] is True
                        and type(status["launcherPid"]) is int and status["launcherPid"] == take.launcher_pid
                        and status.get("observationOnly", True) is True
                        and not {"uiProfile", "source", "signal", "signum", "marker"} & status.keys())
                if muted:
                    require(sample.sound is None and sample.sound_through is None)
                    return take, sample.scene_through, status
                now = time.time()
                require(sample.sound == take and all(type(t) in (int, float) and take.origin <= t <= now
                                                    for t in (sample.scene_through, sample.sound_through)))
                audio = status["audio"]
                require(audio["runtime"] == str(take.audio_runtime)
                        and audio["format"] == "aac/48000Hz/stereo" and "playback" not in audio)
                warsong._check(graph, take.audio_runtime)
                return take, min(sample.scene_through, sample.sound_through), status

            yield world._Producer(self.host, take, current, stack, rotation=take.lane,
                                  muted=muted, overlay=take.overlay)

    def _release(self, take):
        with self.lock:
            self.active.remove(take)
