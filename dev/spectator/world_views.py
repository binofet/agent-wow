"""Local WORLD inputs. Read only filtered loopback inputs. No media publication."""

from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
import argparse
import http.client
import json
import os
from pathlib import Path
import stat
import time


def _unique(fields):
    result = dict(fields)
    if len(result) != len(fields):
        raise ValueError("ambiguous filtered input")
    return result


@dataclass(frozen=True, repr=False)
class View:
    port: int
    body: str
    session: str

    def __post_init__(self):
        if not (type(self.port) is int and 0 < self.port < 65536
                and isinstance(self.body, str) and self.body.isascii()
                and self.body.isdecimal() and not self.body.startswith("0")
                and int(self.body) < 1 << 48 and isinstance(self.session, str)
                and self.session.strip() == self.session and self.session not in ("", "auto")):
            raise ValueError("invalid filtered binding")

    def _read(self, method):
        connection = http.client.HTTPConnection("127.0.0.1", self.port)
        try:
            request = dict(jsonrpc="2.0", id=1, method=method, params={})
            connection.request("POST", "/rpc", json.dumps(request), {"Content-Type": "application/json"})
            response = connection.getresponse()
            if response.status != 200 or response.getheader("Cache-Control") != "no-store":
                raise ValueError("unavailable filtered input")
            # Same maxSnapshotBytes as cmd/observer-replay/live.go and SPC1.
            raw = response.read((1 << 20) + 1)
            if len(raw) > 1 << 20:
                raise ValueError("oversize filtered input")
            row = json.loads(raw, object_pairs_hook=_unique)
            if (set(row) != {"jsonrpc", "id", "result"} or row["jsonrpc"] != "2.0"
                    or type(row["id"]) is not int or row["id"] != 1):
                raise ValueError("filtered input ended")
            return row["result"]
        finally:
            connection.close()

    def verify(self):
        row = self._read("session.describe")
        if (row != dict(characterGuid=self.body, sessionId=self.session, observationOnly=True)
                or row["observationOnly"] is not True):
            raise ValueError("filtered identity lost")

    def scene(self):
        self.verify()
        scene = self._read("buddy-world.snapshot")
        self.verify()
        if (set(scene) - {"self", "nearbyPlayers", "nearbyCreatures"}
                or scene["self"]["guid"] != self.body
                or scene["self"].get("positionKnown") is not True):
            raise ValueError("unbound scene")
        return scene


def load_views(path):
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)) as stream:
        info = os.fstat(stream.fileno())
        if (info.st_uid != os.getuid() or not stat.S_ISREG(info.st_mode)
                or info.st_nlink != 1 or stat.S_IMODE(info.st_mode) != 0o600):
            raise ValueError("expected a private owner file")
        views = tuple(View(**row) for row in json.load(stream))
    if not 1 <= len(views) <= 5 or any(len({getattr(v, key) for v in views}) != len(views)
                              for key in ("port", "session", "body")):
        raise ValueError("expected one to five distinct filtered views")
    return views


@dataclass(frozen=True)
class Selection:
    view: int
    generation: int
    binding: View = field(repr=False)


class WorldSelector:
    """Single owner calls these methods serially on the capture thread.

    begin() chooses the ONLY producer to read before encoding each two-second
    block. Pass that selection back with each covered native picture. The caller
    owns the live viewer loss signal, encoder and immediate release revocation.
    No cached picture, automatic failover or independent audio selection.
    """

    def __init__(self, views, initial, withdraw):
        self._views = tuple(views)
        if not 1 <= len(self._views) <= 5 or not callable(withdraw):
            raise ValueError("invalid World selector")
        self._withdraw = withdraw
        self._selected = None
        self._generation = 0
        self._through = -1
        self._stopped = False
        self.request(initial)

    def request(self, view):
        if self._stopped or type(view) is not int or not 1 <= view <= len(self._views):
            raise ValueError("invalid World selection")
        self._next = view

    def stop(self):
        if not self._stopped:
            self._stopped = True
            self._selected = None
            self._withdraw()

    def begin(self):
        if self._stopped:
            raise RuntimeError("World take ended")
        try:
            if self._selected is not None and len(self._times) != 60:
                raise ValueError("incomplete World block")
            source = self._views[self._next - 1]
            source.verify()
            if self._selected is None or self._selected.view != self._next:
                self._generation += 1
            self._selected = Selection(self._next, self._generation, source)
            self._times = []
            return self._selected
        except Exception:
            self.stop()
            raise

    def picture(self, selection, binding, utc_ns, *, scene_covered, privacy_cleared):
        """Gate the encoder input. Return the selection fields on the last slot.

        Reject any missed slot rather than manufacturing a repeated frame.
        A complete clock is not evidence of a closed MKV or permission to publish.
        """
        try:
            if (self._stopped or selection is None or selection is not self._selected
                    or binding != selection.binding or scene_covered is not True
                    or privacy_cleared is not True or type(utc_ns) is not int
                    or not self._through < utc_ns <= time.time_ns() or utc_ns <= 0
                    or len(self._times) >= 60):
                raise ValueError("unverified World picture")
            if self._through == -1:
                self._origin = utc_ns
                self._slot = 0
            slot = ((utc_ns - self._origin) * 30 + 500_000_000) // 1_000_000_000
            if slot != self._slot:
                raise ValueError("World picture slot mismatch")
            self._slot += 1
            self._through = utc_ns
            self._times.append(utc_ns)
            if len(self._times) == 60:
                binding.verify()
                return dict(view=selection.view, generation=selection.generation,
                            readbacksUtcNs=list(self._times), missedSlots=0)
        except Exception:
            self.stop()
            raise


def check(views, initial):
    """Live source check only. Scene times must never stand in for picture times."""
    selected = WorldSelector(views, initial, lambda: None).begin()
    print(f"selected input {selected.view}, generation {selected.generation} (source check only)")
    with ThreadPoolExecutor(max_workers=len(views)) as pool:
        def sample(view):
            if view is None:
                return None
            try:
                return view.scene()
            except (OSError, http.client.HTTPException, KeyError, TypeError, ValueError):
                return None

        first = list(pool.map(sample, views))
        # Compare actual scenes one receiver block apart, without pacing the encoder.
        time.sleep(2)
        second = list(pool.map(sample, (v if a else None for v, a in zip(views, first))))
    healthy = 0
    for index, (a, b) in enumerate(zip(first, second), 1):
        if a is None or b is None:
            print(f"view {index}: unavailable")
            continue
        healthy += 1
        print(f"view {index}: two verified scenes, changed={a != b}")
    return healthy == len(views)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bindings", type=Path)
    parser.add_argument("--view", type=int, choices=range(1, 6), default=1)
    args = parser.parse_args()
    print("start", time.time_ns())
    ok = check(load_views(args.bindings), args.view)
    print("end", time.time_ns())
    raise SystemExit(0 if ok else 1)
