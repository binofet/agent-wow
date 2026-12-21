"""Offline bridge from an approved single-view program to partyline.replay.Reel.

There is no capture or sender here. The owner supplies already verified public
gpu.Picture objects, one fresh empty Reel per binding, and an attestation
callback. For each pin the callback must return the *current*, continuously
covered (match, map_id, generation, clock, camera) or None. A roster, lane
name or the selector itself cannot attest a camera. Retire the bridge on any
clear, gap or loss, even between calls. Carry Reel's match ledger forward.

Use UTC milliseconds for cuts. Only a fixture may explicitly translate the
selector's synthetic UTC nanoseconds to relative fixture milliseconds. A cut
is silent and valid only for the requested time. None means use fallback.
"""
from dataclasses import replace
import subprocess

from partyline import gpu, mux

_LIVE = object()


def decode_program(flv, cadence):
    """Validate the original two-second packet clock before decoding. Never fill gaps."""
    mux.parse(flv, 1, cadence)
    result = subprocess.run([
        "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-f", "flv", "-i", "pipe:0", "-map", "0:v:0", "-an", "-fps_mode", "passthrough",
        "-pix_fmt", "yuv420p", "-f", "yuv4mpegpipe", "pipe:1",
    ], input=flv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True)
    header, _, data = result.stdout.partition(b"\n")
    mux.require(header.split()[:3] == [b"YUV4MPEG2", b"W1280", b"H720"])
    size = 1280 * 720 * 3 // 2
    marker = b"FRAME\n"
    stride = size + len(marker)
    mux.require(len(data) == cadence.frames * stride)
    frames = []
    for pos in range(0, len(data), stride):
        mux.require(data.startswith(marker, pos))
        frames.append(memoryview(data)[pos + len(marker):pos + stride])
    return b"".join(frames)


class ProgramReel:
    def __init__(self, reel, camera, cadence, attest, *, fixture_epoch_ns=None):
        clock = reel.identity[3]
        mux.require((clock == "utc_ms" and fixture_epoch_ns is None)
                    or (clock == "fixture" and type(fixture_epoch_ns) is int and fixture_epoch_ns > 0))
        mux.require(isinstance(cadence, mux.Cadence) and reel.origin % 1000 == 0
                    and not reel.closed and reel.last == -1 and reel.now == -1
                    and type(camera) is str and camera and callable(attest))
        self.reel, self.camera, self.cadence = reel, camera, cadence
        self.scope = (*reel.identity, camera)
        self.attest = attest
        self.epoch_ns = fixture_epoch_ns or 0
        self.now = -1
        self.guards = {}
        self.expected = None

    def close(self):
        self.guards.clear()
        self.expected = None
        self.reel.close()

    def _current(self, picture, now_ms):
        pin, = picture.pins
        return (self.attest(pin) == self.scope and picture.staged(now_ms / 1000)
                and self.reel.identity == self.scope[:4])

    def _advance(self, now_ms):
        if self.reel.closed or type(now_ms) is not int or now_ms < max(self.now, self.reel.origin):
            self.close()
            return False
        # Shot.staging includes normal camera age. Drop that media before
        # testing the still-eligible pins, without forgetting a withdrawal,
        # the next expected block, the live cursor or the match ledger.
        for start, picture in tuple(self.guards.items()):
            if not picture.controls.current():
                self.close()
                return False
            if now_ms - start >= mux.MAX_CAMERA_AGE_SECONDS * 1000:
                del self.guards[start]
                self.reel.blocks.pop(start)
            elif not self._current(picture, now_ms):
                self.close()
                return False
        self.now = now_ms
        return True

    def put(self, picture, now_ms):
        """Admit one public PVP block. A composite cannot prove the chosen angle."""
        try:
            mux.require(self._advance(now_ms) and isinstance(picture, gpu.Picture)
                        and picture.lanes == ("PVP",) and len(picture.pins) == 1
                        and isinstance(picture.controls, gpu.Coverage)
                        and len(picture.controls.epochs) == 1)
            pin, = picture.pins
            mux.require(type(picture.oldest) is int and type(picture.captured) is int
                        and type(pin.captured) is int and type(pin.sequence) is int
                        and pin.sequence == picture.sequence and pin.sequence >= 2
                        and pin.oldest == picture.oldest
                        and (picture.captured - picture.oldest) * 1000 == mux.BLOCK_MS
                        and pin.captured in (picture.captured, picture.captured + 1)
                        and self._current(picture, now_ms))
            binding = picture.stream, picture.controls, pin.version
            if self.expected is not None:
                mux.require(self.expected == (picture.oldest, picture.sequence, binding))
            start = picture.oldest * 1000
            pixels = decode_program(picture.flv, self.cadence)
            mux.require(self._advance(now_ms) and self._current(picture, now_ms)
                        and self.reel.put(start, self.camera, pixels))
            # Retain the revocation checks, never a second compressed archive.
            if len(self.guards) == self.reel.capacity:
                self.guards.pop(next(iter(self.guards)))
            self.guards[start] = replace(picture, flv=b"")
            self.expected = picture.captured, picture.sequence + 1, binding
            return True
        except Exception:
            self.close()
            raise

    def _ready(self, start, now_ms):
        picture = self.guards.get(start)
        if picture is None:
            return False
        # An aligned picture can take half of a later camera block. The
        # original pin end still governs release, even for the first frame.
        newest = max(p.captured for p in picture.pins)
        if now_ms < (newest + mux.PROGRAM_DELAY_SECONDS) * 1000:
            return False
        if not picture.current(now_ms / 1000):
            self.close()
            return False
        return True

    def cut(self, now_ms, *, choice=_LIVE):
        """Use a fresh director choice for replay. Omit choice for the delayed edge."""
        try:
            if not self._advance(now_ms):
                return None
            origin = self.reel.origin
            if choice is _LIVE:
                index = mux.latest_eligible(origin // 1000, now_ms // 1000)
            else:
                if (not isinstance(choice, dict) or choice.get("available") is not True
                        or choice.get("clock") != "utc_ns"
                        or type(choice.get("map_id")) is not int
                        or (choice.get("match"), choice["map_id"], choice.get("generation")) != self.scope[:3]
                        or choice.get("camera") != self.camera or type(choice.get("event_ns")) is not int
                        or choice["event_ns"] <= self.epoch_ns):
                    return None
                event_ms = (choice["event_ns"] - self.epoch_ns) // 1_000_000
                index = (event_ms - origin) // mux.BLOCK_MS
            start = origin + index * mux.BLOCK_MS
            if not self._ready(start, now_ms):
                return None
            if choice is _LIVE:
                cut = self.reel.live(now_ms, {self.camera})
            else:
                cut = self.reel.replay(choice.get("moment"), event_ms, now_ms, {self.camera})
            if not self._advance(now_ms) or cut is None:
                return None
            if cut[1] != start or not self._ready(start, now_ms):
                self.close()
                return None
            return cut
        except Exception:
            self.close()
            raise
