"""Offline, single-owner program reel. No file, network or publisher access.

One instance per verified (match, map, generation, capture clock). Caller
checks those facts before EVERY call and closes on change, loss, withdrawal,
clock discontinuity or failed attestation. Never reopen a retired identity.
All times are nonnegative integer ms in that same trusted domain. No system
clock conversion. Give the current available set, excluding unknown angles.
A forward hole retires the reel. Feed complete approved
1280x720 planar YUV420p program blocks only. Drop audio and supply silence
throughout. Consume results once at their requested cut, rechecking authority
before use. None means no output (use truthful fallback for a missing cut).

Budgets supplied by owner. Payload excludes transient output and caller copies.
One angle token per retained block. Keep moment tombstones for the entire
match, refusing new highlights on saturation. Carry the same set across
generation changes within that match via the seen argument.
"""
from collections import OrderedDict

from .mux import BLOCK_MS, Cadence, PROGRAM_DELAY_SECONDS

Y = 1280 * 720
FRAME = Y * 3 // 2
DELAY = PROGRAM_DELAY_SECONDS * 1000
# White 5x7 glyphs on an opaque dark plate, scaled sixfold.
GLYPHS = (
    (30, 17, 17, 30, 20, 18, 17),
    (31, 16, 16, 30, 16, 16, 31),
    (30, 17, 17, 30, 16, 16, 16),
    (16, 16, 16, 16, 16, 16, 31),
    (14, 17, 17, 31, 17, 17, 17),
    (17, 17, 17, 10, 4, 4, 4),
)


def _label(data):
    out = bytearray(data)
    for offset in range(0, len(data), FRAME):
        for plane, stride, scale, value in (
                (offset, 1280, 1, 16), (offset + Y, 640, 2, 128),
                (offset + Y + Y // 4, 640, 2, 128)):
            width = 240 // scale
            for row in range(24 // scale, 90 // scale):
                pos = plane + row * stride + 24 // scale
                out[pos:pos + width] = bytes([value]) * width
        for i, glyph in enumerate(GLYPHS):
            for row, bits in enumerate(glyph):
                line = b''.join(bytes([235 if bits & mask else 16]) * 6
                                for mask in (16, 8, 4, 2, 1))
                for dy in range(6):
                    pos = offset + (36 + row * 6 + dy) * 1280 + 36 + i * 36
                    out[pos:pos + len(line)] = line
    return bytes(out)


def _time(x):
    return type(x) is int and 0 <= x < 2**63


def _token(x):
    return type(x) is str and 0 < len(x) <= 128 and x.isascii() and x.isprintable() and not x.isspace()


class Reel:
    def __init__(self, match, map_id, generation, clock, origin_ms, fps,
                 byte_budget, moment_budget, *, seen=None):
        if not (all(map(_token, (match, generation, clock))) and _time(map_id)
                and map_id in (489, 529, 30) and _time(origin_ms)
                and _time(fps) and _time(byte_budget) and _time(moment_budget)):
            raise ValueError("invalid reel")
        self.identity = match, map_id, generation, clock
        self.origin = origin_ms
        self.size = Cadence(fps).frames * FRAME
        self.capacity = byte_budget // self.size
        self.byte_budget = byte_budget
        self.limit = moment_budget
        self.seen = set() if seen is None else seen
        if (type(self.seen) is not set or len(self.seen) > self.limit
                or not all(map(_token, self.seen))):
            raise ValueError("invalid match ledger")
        self.blocks = OrderedDict()
        self.busy_until = 0
        self.last = self.cursor = self.now = -1
        self.closed = False

    def close(self):
        self.closed = True
        self.blocks.clear()

    def put(self, start_ms, angle, data, capture_end_ms=None):
        if self.closed:
            return False
        if not (_time(start_ms) and start_ms >= self.origin and (self.last < 0 or start_ms == self.last + BLOCK_MS)
                and (start_ms - self.origin) % BLOCK_MS == 0 and _token(angle)
                and type(data) is bytes and len(data) == self.size
                and (capture_end_ms is None or
                     (_time(capture_end_ms) and start_ms < capture_end_ms <= start_ms + BLOCK_MS))):
            self.close()
            return False
        self.last = start_ms
        if not self.capacity:
            return False
        if len(self.blocks) == self.capacity:
            self.blocks.popitem(last=False)
        self.blocks[start_ms] = angle, data, capture_end_ms or start_ms + BLOCK_MS
        return True

    def discard(self, start_ms):
        """Remove one expired block without resetting match or playout state."""
        self.blocks.pop(start_ms, None)

    @property
    def retained_bytes(self):
        """Conservative charge for payload and retained per-block metadata."""
        return sum(len(data) + 104 + len(str(start)) + len(angle)
                   for start, (angle, data, _) in self.blocks.items())

    def _edge(self, now, available):
        if self.closed:
            return None
        if not (_time(now) and now >= max(self.origin, self.now)
                and type(available) is set and available and all(map(_token, available))
                and all(angle in available for angle, _, _ in self.blocks.values())):
            self.close()
            return None
        self.now = now
        if now < self.busy_until:
            return None
        return self.origin + ((now - DELAY - self.origin) // BLOCK_MS - 1) * BLOCK_MS

    def replay(self, moment, event_ms, now_ms, available):
        edge = self._edge(now_ms, available)
        if edge is None or not _token(moment) or not _time(event_ms) or event_ms > now_ms:
            return None
        start = self.origin + (event_ms - self.origin) // BLOCK_MS * BLOCK_MS
        if (start > edge or start not in self.blocks or
                self.blocks[start][2] > now_ms - DELAY or moment in self.seen
                or len(self.seen) >= self.limit):
            return None
        data = _label(self.blocks[start][1])
        self.busy_until = now_ms + BLOCK_MS
        self.seen.add(moment)
        self.cursor = max(self.cursor, edge)
        return "REPLAY", start, data

    def live(self, now_ms, available):
        edge = self._edge(now_ms, available)
        if edge is None or edge <= self.cursor:
            return None
        self.cursor = edge
        if edge in self.blocks:
            self.busy_until = now_ms + BLOCK_MS
        if edge not in self.blocks:
            return None
        return "DELAYED LIVE", edge, self.blocks[edge][1]
        return None
