"""Extract private, covered GPU blocks for the World or West owner.

The owner pins one live demuxer at packet one and its matching confirmed CSV
iterator at row one. observe() must independently verify both pins, the filtered
source, selection, process and focus watches, clearance and all stops. Its
withdrawal path must also run on loss while either input is blocked. There is
no source discovery, playback, camera control or publication here.
"""
from dataclasses import dataclass
from fractions import Fraction
from hashlib import sha256
from io import BytesIO
import json
import secrets
import time


MS = Fraction(1, 1000)
NS = 1_000_000_000
PICTURES = 60
SILENCE = bytes(1600 * 2 * 2)  # 48 kHz, 30 pictures/s, stereo s16le
ALIASES = {"WORLD": "World", "INSTANCE": "West"}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


@dataclass(frozen=True, repr=False)
class Coverage:
    lane: str
    generation: str
    through_ns: int
    observation_only: bool
    privacy_cleared: bool
    until: int | str  # The owner's original stop, never a duration chosen here.
    status: dict


@dataclass(frozen=True, repr=False)
class Block:
    """An owner-only candidate. Keep every original readback with its media."""
    lane: str
    generation: str
    take: str
    sequence: int
    origin: int  # Conservative whole-second delay anchor. Exact UTC stays in rows.
    rows: tuple  # one-based sequence, elapsed us, UTC lower/upper ns, global slot
    media: bytes
    manifest: bytes


def _block(sample, take, index, origin, clock, raw):
    # Only the compact receiver fields leave the owner. In particular, keep
    # the process identity, private generation and capture ledger out of JSON.
    start = origin + index * 2
    end = start + 2
    require(sample.until == "owner-stop" or type(sample.until) is int and end <= sample.until,
            "block crosses owner stop")
    require((start - 1) * NS < clock[0][3] <= start * NS and clock[-1][3] <= end * NS,
            "conservative receiver clock changed")
    def utc(seconds):
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))
    seal = dict(source=sample.lane, take=take, sequence=index, startUtc=utc(start), endUtc=utc(end),
                durationMs=2000, sha256=sha256(raw).hexdigest(), sceneCovered=True,
                privacyCleared=True, live=True, recorded=False, panel="none", until=sample.until,
                audioSource="muted", gameAudio=False, audio="muted stereo 48000 Hz PCM",
                content=ALIASES[sample.lane] + " camera")
    return Block(sample.lane, sample.generation, take, index, origin, tuple(clock), raw,
                 json.dumps(seal).encode())


def _video(stream):
    codec = stream.codec_context
    require(stream.index == 0 and stream.type == "video" and codec.name == "h264"
            and (codec.width, codec.height) == (1280, 720) and stream.time_base == MS,
            "unexpected GPU stream or track clock")
    avcc = codec.extradata
    require(avcc and len(avcc) >= 7 and avcc[0] == 1, "missing AVC configuration")
    return (avcc[4] & 3) + 1


def _idr(packet, length):
    """Check the actual AVC slices, not just a container key flag."""
    raw = memoryview(packet).cast("B")
    pos = 0
    slices = set()
    while pos < len(raw):
        size = int.from_bytes(raw[pos:pos+length], "big")
        pos += length
        require(size and pos + size <= len(raw) and raw[pos] < 128, "invalid AVC unit")
        kind = raw[pos] & 31
        require(kind in (1, 5, 6, 7, 8, 9, 12), "unexpected AVC unit")
        if kind in (1, 5):
            slices.add(kind)
        pos += size
    require(slices == ({5} if packet.is_keyframe else {1}), "unverified AVC picture")
    return packet.is_keyframe


def _remux(stream, pictures):
    """Copy AVC access units, subtract only the cut origin and interleave silence."""
    import av

    output = BytesIO()
    with av.open(output, "w", format="matroska") as dst:
        video = dst.add_stream_from_template(stream)
        video.metadata.clear()
        audio = dst.add_stream("pcm_s16le", rate=48000)
        audio.layout = "stereo"
        for pts, key, payload in pictures:
            for track, data in ((video, payload), (audio, SILENCE)):
                packet = av.Packet(data)
                packet.stream = track
                packet.time_base = MS
                packet.pts = packet.dts = pts
                packet.is_keyframe = track is audio or key
                dst.mux(packet)
    raw = output.getvalue()

    # Check the closed container without a video decode or a second encode.
    with av.open(BytesIO(raw), "r", format="matroska") as src:
        v, a = src.streams
        _video(v)
        require(v.codec_context.extradata == stream.codec_context.extradata
                and a.index == 1 and a.time_base == MS and a.codec_context.name == "pcm_s16le"
                and a.codec_context.channels == 2 and a.codec_context.sample_rate == 48000,
                "changed block format")
        counts = [0, 0]
        for packet in src.demux():
            if not packet.size:
                continue
            index = packet.stream.index
            i = counts[index]
            require(i < PICTURES and not packet.is_corrupt and packet.pts == pictures[i][0],
                    "changed block clock")
            if index == 0:
                require((packet.is_keyframe, bytes(packet)) == pictures[i][1:], "changed AVC payload")
            else:
                require(bytes(packet) == SILENCE, "invalid muted audio")
            counts[index] += 1
        require(counts == [PICTURES, PICTURES], "incomplete block")
    return raw


def _checked(sample):
    now = time.time_ns()
    require(isinstance(sample, Coverage) and sample.lane in ALIASES
            and type(sample.generation) is str and sample.generation.strip()
            and sample.observation_only is True and sample.privacy_cleared is True
            and (sample.until == "owner-stop" or type(sample.until) is int
                 and sample.until < 2**63 and now < sample.until * NS)
            and type(sample.through_ns) is int and 0 < sample.through_ns <= now,
            "lost owner coverage")
    s = sample.status
    health = s["video"]["captureHealth"]
    require(s["phase"] == "recording" and s["kind"] == "observed-scene-spectator-gpu"
            and s["character"] == ALIASES[sample.lane] and s["source"] == "filtered_scene"
            and s["observationOnly"] is True and s["video"]["trackReady"] is True
            and s["privateEntry"] == {"login": "character_list", "selection": "confirmed"}
            and not {"error", "reason", "marker", "signal", "exitedChildren", "cleanup"} & s.keys()
            and health.get("preEncodeMask") == "filtered-720p-v1" and "error" not in health
            and health.get("rawCpuPixelTransfer") is False and health.get("presentationSurface") is False
            and type(s["window"]) is str and s["window"],
            "unqualified filtered recording")
    bounds = tuple(s["firstFrameUtcBoundsNs"])
    require(len(bounds) == 2 and all(type(n) is int and n > 0 for n in bounds)
            and bounds[0] + 2_000 <= bounds[1] <= sample.through_ns, "invalid first readback")
    require(all(type(s[k]) is int and s[k] > 0 for k in (
                "launcherPid", "rendererPid", "observerPid", "displayPid",
                "firstCoveredSequence", "lastCoveredSequence", "coveredFrames"))
            and s["lastCoveredSequence"] == s["firstCoveredSequence"] + s["coveredFrames"] - 1
            and type(health["frames"]) is int and type(s["missedSlots"]) is int and s["missedSlots"] >= 0
            and type(s["lastCoveredSlot"]) is int and s["lastCoveredSlot"] >= 0
            and 0 < s["coveredFrames"] <= s["lastCoveredSequence"] <= health["frames"],
            "inconsistent confirmed prefix")
    return (sample.lane, sample.generation, sample.until, s["launcherPid"], s["rendererPid"], s["observerPid"],
            s["displayPid"], s["window"], s["firstCoveredSequence"], bounds)


def extract(container, rows, *, observe, emit, withdraw, report_gap):
    """Consume a single owner-controlled stream. Never retry a failed emit.

    rows yields complete confirmed CSV lines on recorder events. A gap revokes
    the previous delivery, including queued blocks. Each new take starts at
    block zero, the clock anchor. Only blocks one and two can prime the
    receiver. withdraw(take, reason) may revoke only that pinned delivery.
    report_gap(reason, sequence, slot) receives no payload. A failed callback
    is terminal. Only emit receives covered bytes, never a release control.
    """
    take = None

    def retire(reason):
        nonlocal take
        old, take = take, None  # Do not repeat an uncertain withdrawal on unwind.
        if old is not None:
            withdraw(old, reason)

    try:
        first = observe()
        pinned = _checked(first)
        first_sequence, bounds = pinned[-2:]
        prior_through = first.through_ns
        prior_last = first.status["lastCoveredSequence"]
        discard_through = prior_last
        misses = first.status["missedSlots"]
        started = time.time_ns()

        def check():
            nonlocal prior_through, prior_last, misses, discard_through
            current = observe()
            require(_checked(current) == pinned and current.through_ns >= prior_through
                    and current.status["lastCoveredSequence"] >= prior_last, "changed take or coverage")
            prior_through = current.through_ns
            prior_last = current.status["lastCoveredSequence"]
            # The recorder may be ahead of demux. Retire queued output on
            # evidence of loss immediately, without waiting to reach that row.
            observed = current.status["missedSlots"]
            require(type(observed) is int and observed >= misses, "lost gap history")
            if observed > misses:
                gap("recorder reported loss", prior_last, current.status["lastCoveredSlot"])
                discard_through = prior_last
                misses = observed
            return current

        stream, = container.streams
        length = _video(stream)
        packets = (packet for packet in container.demux(stream) if packet.size)
        # Count all pre-entry packets privately. Never decode or export them.
        for _ in range(first_sequence - 1):
            next(packets)
        first_pts = previous = None
        pictures, clock = [], []
        pending = None
        index = origin = zero = None

        def gap(reason, seq, slot):
            nonlocal pending
            retire(reason)
            pending = None
            pictures.clear()
            clock.clear()
            report_gap(reason, seq, slot)

        def finish(covered):
            nonlocal pending, take, index, origin
            if pending is None:
                return
            times, payloads = pending
            # The last picture usually arrives one frame interval before
            # the block ends. Wait for verified coverage of that interval.
            if covered.through_ns < times[0][3] + 2 * NS:
                return
            raw = _remux(stream, payloads)
            covered = check()
            if pending is None:  # Loss while closing the container.
                return
            if take is None:
                take, index = secrets.token_hex(16), 0
                origin = (times[0][3] + NS - 1) // NS
            candidate = _block(covered, take, index, origin, times, raw)
            check()
            if pending is None:
                return
            pending = None
            emit(candidate)
            index += 1
            check()

        for number, line in enumerate(rows, first_sequence):
            require(line.endswith(b"\n"), "partial confirmed row")
            seq, pts, low, high, slot = map(int, line.split(b","))
            packet = next(packets)
            current = check()
            require(seq == number <= prior_last and pts >= 0 and 0 < low <= high <= prior_through
                    and not packet.is_corrupt and packet.time_base == MS
                    and packet.pts == packet.dts == (pts + 500) // 1000,
                    "packet outside confirmed coverage")
            if first_pts is None:
                first_pts = pts
            delta = pts - first_pts
            require((low, high) == (bounds[0] + delta * 1000, bounds[1] + delta * 1000)
                    and slot == (delta * 30 + 500_000) // 1_000_000, "changed readback clock")
            if seq == prior_last:
                require(slot == current.status["lastCoveredSlot"]
                        and (low, high) == tuple(current.status["lastFrameUtcBoundsNs"]),
                        "changed final receipt")
            if previous is not None:
                require(pts > previous[0], "regressed frame time")
                if seq > discard_through and low > started and slot != previous[1] + 1:
                    gap("capture gap", seq, slot)
            previous = pts, slot
            if seq <= discard_through or low <= started:
                continue
            key = _idr(packet, length)
            if not pictures and (take is not None or pending is not None) and (
                    not key or packet.pts != zero + 2000):
                gap("unmatched block boundary", seq, slot)
            finish(current)
            if seq <= discard_through:
                continue
            if not pictures and not key:
                continue
            if not pictures:
                zero = packet.pts
            relative = packet.pts - zero
            if relative != round(len(pictures) * 1000 / 30):
                # The receiver requires exact packet spacing. Never retime
                # an irregular packet or use it to complete the old cut.
                gap("receiver clock mismatch", seq, slot)
                if not key:
                    continue
                zero, relative = packet.pts, 0
            pictures.append((relative, key, bytes(packet)))
            clock.append((seq, pts, low, high, slot))
            if len(pictures) == PICTURES:
                require(pending is None, "unconfirmed preceding block")
                pending = clock, pictures
                pictures, clock = [], []
                finish(current)
    finally:
        retire("end of extraction")
