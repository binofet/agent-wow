"""Read one authorized, delayed public program in a replaceable input process."""

import hashlib
import math
import os
from pathlib import Path
import select
import struct
import subprocess
import sys
import threading
import time

from .mux import FRAME_MS, FRAMES, remux, require
from .sender import Verified, boot

# This pipe goes only from the approved reader to the local sender. The
# release verifier supplies the capture clock, never the download clock.
_RECORD = struct.Struct("!QdI32s")
_MAX = 3 << 20
# Size bits outside the admitted range. Older readers fail closed.
_HAS_OLDEST = 1 << 31
_HAS_MUTE = 1 << 30  # One digest-covered byte after the oldest timestamp.
_OLDEST = struct.Struct("!d")

# Only an explicit owner decision can omit a scheduled camera stop. Missing,
# null, malformed and expired stops never become open ended.
OWNER_STOP = "owner-stop"


def covers(until, end):
    return until == OWNER_STOP or (type(until) is int and end <= until < 2**63)


def forward(released, prefix, cameras, ledger, confirm, ffmpeg, *, pipe=None):
    """Bridge an already authenticated Released.poll() and its cut ledger.

    The operator adapter pins the program, generation, origins and release
    checks. It can be restarted from the released edge without any key.
    """
    if pipe is None:
        pipe = sys.stdout.buffer
    require(prefix.endswith("/views/program/") and released.folder == prefix)
    init = released.init
    require(hashlib.sha256(init).hexdigest() == released.seal)
    previous = None
    while True:
        batch = released.poll()
        if not batch:
            time.sleep(.25)
            continue
        hashes, cuts = ledger()
        for index, keys, media in batch:
            require(type(index) is int and (previous is None or index == previous + 1))
            require(keys and all(k in cameras for k in keys))
            require(hashes[hashlib.sha256(media).hexdigest()] == index)
            rows = cuts[index]
            first = index * FRAMES
            require(rows[0]["frame"] == first and [r["chosen"] for r in rows] == keys)
            require(all(r["testSignal"] is None and r["generation"] == released.mix["generation"]
                        and r["bindings"] == released.mix["bindings"] for r in rows))
            # The first cut is the START of a two-second GOP. Delay even
            # the last frame, including any lag visible in later cut rows.
            require(all(type(r["frame"]) is int and first <= r["frame"] < first + FRAMES
                        and math.isfinite(r["time"]) for r in rows))
            captured = max(r["time"] + (first + FRAMES - r["frame"]) * FRAME_MS / 1000
                           for r in rows)
            oldest = min(r["time"] for r in rows)
            flv = remux(ffmpeg, init, media)
            require(0 < len(flv) <= _MAX)
            require(confirm() is True and released.folder == prefix)
            require(Verified(index, captured, flv, oldest).current(time.time()))
            payload = _OLDEST.pack(oldest) + flv
            pipe.write(_RECORD.pack(index, captured, len(flv) | _HAS_OLDEST,
                                    hashlib.sha256(payload).digest()))
            pipe.write(payload)
            pipe.flush()
            previous = index


def _read(fd, size, deadline, cancelled, active=lambda: True):
    data = bytearray()
    while len(data) < size:
        left = deadline - boot()
        if left <= 0 or cancelled.is_set() or not active():
            raise TimeoutError("release stalled")
        if not select.select([fd], [], [], min(.2, left))[0]:
            continue
        piece = os.read(fd, size-len(data))
        if not piece:
            raise EOFError("release stopped")
        data.extend(piece)
    return bytes(data)


class Reader:
    """A blocked site, decoder, or camera check can only cost the picture."""
    def __init__(self, adapter, digest, *, legacy_end_stamped=False):
        self.adapter = Path(adapter).resolve(strict=True)
        self.digest = digest
        # The former ledger adapter stamped the first frame. Only a pinned
        # operator adapter known to stamp the END can use the old layout.
        self.legacy_end_stamped = legacy_end_stamped is True
        self.cancelled = threading.Event()
        self.active = lambda: True  # Check withdrawal even while the decoder is blocked.

    def cancel(self):
        self.cancelled.set()

    def __call__(self):
        require(not self.cancelled.is_set())
        env = {k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH", "HOME") if k in os.environ}
        child = subprocess.Popen(
            [sys.executable, "-IB", str(Path(__file__).with_name("reader_worker.py")),
             str(self.adapter), self.digest], env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, close_fds=True)
        try:
            fd = child.stdout.fileno()
            while not self.cancelled.is_set():
                deadline = boot()+10
                header = _read(fd, _RECORD.size, deadline, self.cancelled, self.active)
                sequence, captured, size, digest = _RECORD.unpack(header)
                extra = _OLDEST.size if size & _HAS_OLDEST else 0
                has_mute = bool(size & _HAS_MUTE)
                require(extra or (self.legacy_end_stamped and not has_mute))
                if has_mute:
                    extra += 1
                size &= ~(_HAS_OLDEST | _HAS_MUTE)
                require(0 < size <= _MAX)
                data = _read(fd, size + extra, deadline, self.cancelled, self.active)
                require(hashlib.sha256(data).digest() == digest)
                oldest = _OLDEST.unpack_from(data)[0] if extra else None
                muted = data[_OLDEST.size] if has_mute else 0
                require(muted in (0, 1))
                yield Verified(sequence, captured, data[extra:], oldest, muted=bool(muted))
        finally:
            child.stdout.close()
            if child.poll() is None:
                child.kill()
            child.wait()
