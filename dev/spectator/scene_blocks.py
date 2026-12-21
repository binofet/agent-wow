"""Extract private, covered GPU blocks for one filtered camera.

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
import re
import secrets
import time

from .gpu_capture import verified_scene_ui
from .world_views import View
from partyline import pvp


MS = Fraction(1, 1000)
NS = 1_000_000_000
FPS = 30
PICTURES = 2 * FPS
BLOCK_NS = PICTURES * NS // FPS
SILENCE = bytes(1600 * 2 * 2)  # 48 kHz, 30 pictures/s, stereo s16le
MUTE = SILENCE * PICTURES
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
    # Optional, independently checked on every attestation. A West owner
    # must also confirm the wing. Map 429 is shared by all of Dire Maul.
    map_id: int | None = None
    west_verified: bool = False
    view: View | None = None
    bridge_pid: int | None = None
    team_stats: bool = True

    def allows_panel(self):
        # The selected view also pins sound when statistics are disabled.
        # The current PVP graphic and its reader label describe Warsong only.
        return (self.team_stats is True and self.view is not None and self.map_id is not None
                and (self.lane != "PVP" or self.map_id == 489))


@dataclass(frozen=True, repr=False)
class Block:
    """An owner-only candidate. Keep every original readback with its media."""
    lane: str
    generation: str
    take: str
    sequence: int
    origin: int  # Conservative whole-second delay anchor. Exact UTC stays in rows.
    rows: tuple  # display slot -> original (sequence, elapsed us, UTC lower/upper ns, slot)
    media: bytes
    manifest: bytes


def _block(sample, take, index, origin, clock, raw, *, graphic=None, sound=None):
    # Only the compact receiver fields leave the owner. In particular, keep
    # the process identity, private generation and capture ledger out of JSON.
    _checked(sample)
    require((graphic is None and sound is None) or (sample.map_id is not None and sample.view is not None),
            "missing confirmed view or map for media evidence")
    require(graphic is None or sample.allows_panel(), "unqualified statistics panel")
    start = origin + index * 2
    end = start + 2
    require(sample.until == "owner-stop" or type(sample.until) is int and end <= sample.until,
            "block crosses owner stop")
    require(len(clock) == PICTURES and end * NS <= sample.through_ns
            and any(row[3] >= start * NS for row in clock)
            and all(row[3] <= start * NS + i * NS // FPS for i, row in enumerate(clock)),
            "uncovered receiver interval")
    def utc(seconds):
        return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seconds))
    seal = dict(source=sample.lane, take=take, sequence=index, startUtc=utc(start), endUtc=utc(end),
                durationMs=2000, sha256=sha256(raw).hexdigest(), sceneCovered=True,
                privacyCleared=True, live=True, recorded=False, until=sample.until,
                panel=sample.lane if graphic is not None else "none",
                audioSource=sample.lane if sound is not None else "muted", gameAudio=sound is not None,
                audio=pvp.GAME_AUDIO if sound is not None else pvp.MUTED,
                gameUI=sample.status["video"]["captureHealth"]["gameUI"],
                content=pvp.content_for(sample.lane) if graphic is not None else ALIASES[sample.lane] + " camera")
    if graphic is not None:
        seal["statistics"] = graphic.facts
    require(pvp.scene_muted(seal, sample.lane, sample.until) is (sound is None), "invalid scene labels")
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


def _remux(stream, pictures, pcm=MUTE, graphic=None):
    """Keep the original IDRs unless a verified side panel is ready."""
    import av

    output = BytesIO()
    with av.open(output, "w", format="matroska") as dst:
        if graphic is None:
            video = dst.add_stream_from_template(stream)
        else:
            video = dst.add_stream("libx264", rate=FPS, width=1280, height=720, pix_fmt="yuv420p",
                                   options={"preset": "veryfast", "tune": "zerolatency", "qp": "12",
                                            "g": "1", "bf": "0", "threads": "3"})
            decoder = av.CodecContext.create("h264", "r")
            decoder.extradata = stream.codec_context.extradata
            decoder.options = {"err_detect": "explode"}
            decoder.thread_count = 1
            decoder.pkt_timebase = MS
            decoder.open()
        video.metadata.clear()
        audio = dst.add_stream("pcm_s16le", rate=48000)
        audio.layout = "stereo"
        for i, (pts, key, payload) in enumerate(pictures):
            packet = av.Packet(payload)
            packet.time_base = MS
            packet.pts = packet.dts = pts
            packet.is_keyframe = key
            if graphic is None:
                packet.stream = video
                dst.mux(packet)
            else:
                frame, = decoder.decode(packet)
                require(not frame.is_corrupt and frame.pts == pts, "lost source picture")
                composed = graphic.paint(frame)
                composed.pts, composed.time_base = i, Fraction(1, FPS)
                dst.mux(video.encode(composed))
            chunk = av.Packet(pcm[i * len(SILENCE):(i + 1) * len(SILENCE)])
            chunk.stream = audio
            chunk.time_base = MS
            chunk.pts = chunk.dts = pts
            chunk.is_keyframe = True
            dst.mux(chunk)
        if graphic is not None:
            require(not decoder.decode(None), "extra source picture")
            dst.mux(video.encode(None))
    raw = output.getvalue()
    _verify_media(raw, pcm, graphic, original=(stream, pictures))
    return raw


def _verify_media(raw, pcm, graphic, *, original=None):
    """Verify the closed bytes, including every IDR, display time and sample."""
    import av

    require(type(pcm) is bytes and len(pcm) == len(MUTE), "invalid PCM length")
    with av.open(BytesIO(raw), "r", format="matroska", options=pvp._INPUT) as src:
        v, a = src.streams
        length = _video(v)
        if original is not None and graphic is None:
            require(v.codec_context.extradata == original[0].codec_context.extradata, "changed AVC config")
        require(a.index == 1 and a.time_base == MS and a.codec_context.name == "pcm_s16le"
                and a.codec_context.channels == 2 and a.codec_context.sample_rate == 48000,
                "changed block format")
        if graphic is not None:
            v.codec_context.thread_count = 1
        counts = [0, 0]
        for packet in src.demux():
            if not packet.size:
                continue
            index = packet.stream.index
            i = counts[index]
            require(i < PICTURES and not packet.is_corrupt and packet.pts == round(i * 1000 / FPS),
                    "changed block clock")
            if index == 0:
                require(_idr(packet, length), "dependent delivery picture")
                if graphic is not None:
                    frame, = packet.decode()
                    require(frame.pts == packet.pts and not frame.is_corrupt and graphic.matches(frame),
                            "unverified team graphic")
                elif original is not None:
                    require(bytes(packet) == original[1][i][2], "changed AVC payload")
            else:
                require(bytes(packet) == pcm[i * len(SILENCE):(i + 1) * len(SILENCE)], "changed PCM")
            counts[index] += 1
        require(counts == [PICTURES, PICTURES], "incomplete block")
        if graphic is not None:
            require(not v.codec_context.decode(None), "extra panel picture")


def _withdraw_at(sample):
    """UTC ns of the first uncovered instant on this delivery.

    Both the owner's coverage and the last verified picture must advance
    within one receiver block. Neither a new status file nor a display slot
    advances those clocks. An existing owner stop can only shorten coverage.
    """
    tail = sample.status["lastFrameUtcBoundsNs"][1]
    end = min(sample.through_ns, tail) + BLOCK_NS
    return end if sample.until == "owner-stop" else min(end, sample.until * NS)


def _checked(sample):
    now = time.time_ns()
    require(isinstance(sample, Coverage) and sample.lane in ALIASES
            and type(sample.generation) is str and sample.generation.strip()
            and sample.observation_only is True and sample.privacy_cleared is True
            and (sample.until == "owner-stop" or type(sample.until) is int
                 and sample.until < 2**63 and now < sample.until * NS)
            and type(sample.through_ns) is int and 0 < sample.through_ns <= now,
            "lost owner coverage")
    if sample.map_id is not None:
        maps = {"WORLD": (0, 1, 530, 571), "INSTANCE": (429,), "PVP": (489, 529, 30)}
        require(type(sample.map_id) is int and sample.map_id in maps[sample.lane]
                and (sample.lane != "INSTANCE" or sample.west_verified is True), "unconfirmed camera map")
    if sample.view is not None:
        require(type(sample.view) is View, "unbound observation input")
        if sample.lane == "PVP":
            require(re.fullmatch(r"spc1-[0-9a-f]{32}", sample.view.session)
                    and sha256(sample.view.session.encode()).hexdigest() == sample.generation
                    and type(sample.bridge_pid) is int and sample.bridge_pid > 0, "wrong observer generation")
        else:
            require(re.fullmatch(r"aw-[0-9]+", sample.view.session) and sample.bridge_pid is None,
                    "wrong PvE filter")
    s = sample.status
    health = s["video"]["captureHealth"]
    require(s["phase"] == "recording" and s["kind"] == "observed-scene-spectator-gpu"
            and s["character"] == ALIASES[sample.lane] and s["source"] == "filtered_scene"
            and s["observationOnly"] is True and s.get("audio") == {"mode": "none"}
            and s["video"]["trackReady"] is True
            and s["privateEntry"] == {"login": "character_list", "selection": "confirmed"}
            and not {"error", "reason", "marker", "signal", "exitedChildren", "cleanup"} & s.keys()
            and s["video"]["viewport"] == {"width": 1280, "height": 720}
            and s["video"]["recordFps"] == FPS and "spool" not in s
            and verified_scene_ui(sample.lane, health)
            and health.get("rawCpuPixelTransfer") is False and health.get("presentationSurface") is False
            and type(s["window"]) is str and s["window"],
            "unqualified filtered recording")
    require(type(s["sceneThroughUtcNs"]) is int and sample.through_ns <= s["sceneThroughUtcNs"] <= now
            and type(s.get("discardThroughSequence", 0)) is int
            and 0 <= s.get("discardThroughSequence", 0) < s["lastCoveredSequence"],
            "lost verified GPU clock")
    bounds = tuple(s["firstFrameUtcBoundsNs"])
    require(len(bounds) == 2 and all(type(n) is int and n > 0 for n in bounds)
            and bounds[0] + 2_000 <= bounds[1] <= sample.through_ns, "invalid first readback")
    tail = tuple(s["lastFrameUtcBoundsNs"])
    require(len(tail) == 2 and all(type(n) is int and n > 0 for n in tail)
            and tail[1] - tail[0] == bounds[1] - bounds[0]
            and bounds[1] <= tail[1] <= s["sceneThroughUtcNs"], "invalid covered tail")
    require(all(type(s[k]) is int and s[k] > 0 for k in (
                "launcherPid", "rendererPid", "observerPid", "displayPid", "focusPid",
                "firstCoveredSequence", "lastCoveredSequence", "coveredFrames"))
            and s["lastCoveredSequence"] == s["firstCoveredSequence"] + s["coveredFrames"] - 1
            and type(health["frames"]) is int and type(s["missedSlots"]) is int and s["missedSlots"] >= 0
            and type(s["lastCoveredSlot"]) is int and s["lastCoveredSlot"] >= 0
            and 0 < s["coveredFrames"] <= s["lastCoveredSequence"] <= health["frames"],
            "inconsistent confirmed prefix")
    # through_ns and the tail are both bounded by sceneThroughUtcNs above.
    # A new owner attestation alone cannot revive an old viewer observation.
    require(time.time_ns() < _withdraw_at(sample), "stale scene coverage")
    return (sample.lane, sample.generation, sample.until, s["launcherPid"], s["rendererPid"], s["observerPid"],
            s["displayPid"], s["focusPid"], s["window"], sample.map_id, sample.view, sample.bridge_pid,
            s["firstCoveredSequence"], bounds)


class _Presentation:
    """Assign display slots only between two confirmed, advancing real frames.

    The original recorder clock is never quantized here. Use the latest IDR
    whose *upper* UTC bound has passed at a given display instant. Neither a
    missing receipt nor a repeated display slot can advance the capture count.
    """

    def __init__(self, row, payload):
        self.origin = (row[3] + NS - 1) // NS
        self.held = row, payload
        self.number = 0
        self.clock = []
        self.pictures = []

    def advance(self, row, payload, begin=None):
        held, avc = self.held
        self.held = row, payload
        require(held[3] < row[3] < held[3] + BLOCK_NS, "uncovered picture interval")
        # A frame that lands exactly on a boundary owns that slot. Do not
        # extrapolate even the last slot of a block beyond the next readback.
        elapsed = (row[3] - self.origin * NS) * FPS
        while True:
            # A sample past display slot 59 may still precede the end of
            # its interval. Keep the complete block private until bracketed.
            if len(self.clock) == PICTURES and self.number * NS <= elapsed:
                yield self.number // PICTURES - 1, self.clock, self.pictures
                self.clock, self.pictures = [], []
            if self.number * NS >= elapsed:
                return
            if not self.clock and begin is not None:
                begin(self.number // PICTURES, self.origin)
            self.clock.append(held)
            self.pictures.append((round(len(self.pictures) * 1000 / FPS), True, avc))
            self.number += 1


def extract(container, rows, *, observe, emit, withdraw, report_gap, inputs=None):
    """Consume one owner-controlled growing input. Never retry a failed emit.

    rows yields only confirmed CSV lines, starting at the first post-entry
    receipt. report_gap reports actual missed capture slots separately from
    delivery loss. A break in coverage also invalidates all queued blocks.
    Only emit receives a private candidate. No publication control is created.
    """
    take = presentation = None

    def retire(reason):
        nonlocal take, presentation
        presentation = None
        old, take = take, None  # Never replay an uncertain withdrawal on unwind.
        if old is not None:
            withdraw(old, reason)

    try:
        first = observe()
        pinned = _checked(first)
        first_sequence, bounds = pinned[-2:]
        through = first.through_ns
        reported = first.status["missedSlots"]
        last = discard = first.status["lastCoveredSequence"]
        boundary = first.status.get("discardThroughSequence", 0)
        started = time.time_ns()

        def check():
            nonlocal through, last, discard, boundary, started, reported
            current = observe()
            s = current.status
            stop = s.get("discardThroughSequence", 0)
            require(_checked(current) == pinned and current.through_ns >= through
                    and s["lastCoveredSequence"] >= last and stop >= boundary
                    and s["missedSlots"] >= reported,
                    "changed take or regressed coverage")
            through, last = current.through_ns, s["lastCoveredSequence"]
            reported = s["missedSlots"]
            if stop > boundary:
                retire("no new picture for a receiver block")
                boundary, discard, started = stop, last, time.time_ns()
                report_gap("delivery withdrawn", last, s["lastCoveredSlot"])
            return current

        stream, = container.streams
        length = _video(stream)
        packets = (packet for packet in container.demux(stream) if packet.size)
        # Count all pre-entry packets privately. Never decode or export them.
        for _ in range(first_sequence - 1):
            next(packets)
        first_pts = previous = None
        missed = 0

        def begin(index, origin):
            if inputs is not None:
                inputs.begin(sample, take, index, origin)

        for number, line in enumerate(rows, first_sequence):
            require(line.endswith(b"\n"), "partial confirmed row")
            row = tuple(map(int, line.split(b",")))
            seq, pts, low, high, slot = row
            packet = next(packets)
            sample = check()
            s = sample.status
            require(seq == number <= last and pts >= 0 and 0 < low <= high <= through
                    and not packet.is_corrupt and packet.time_base == MS
                    and packet.pts == packet.dts == (pts + 500) // 1000,
                    "packet outside confirmed coverage")
            if first_pts is None:
                first_pts = pts
            delta = pts - first_pts
            require((low, high) == (bounds[0] + delta * 1000, bounds[1] + delta * 1000)
                    and slot == (delta * FPS + 500_000) // 1_000_000, "changed readback clock")
            if previous is not None:
                require(pts > previous[1], "regressed frame time")
                lost = max(0, slot - previous[4] - 1)
                missed += lost
                if lost and seq > discard and low > started:
                    report_gap(f"missed {lost} capture slots", seq, slot)
            previous = row
            if seq == last:
                require(slot == s["lastCoveredSlot"] and missed == s["missedSlots"]
                        and (low, high) == tuple(s["lastFrameUtcBoundsNs"]), "changed final receipt")
            if seq <= discard or low <= started:
                continue
            require(_idr(packet, length), "dependent backend picture")
            if presentation is None:
                presentation = _Presentation(row, bytes(packet))
                take = secrets.token_hex(16)
                continue
            for index, clock, pictures in presentation.advance(row, bytes(packet), begin):
                sample = check()
                if presentation is None:
                    break
                origin = presentation.origin
                graphic = sound = None
                if inputs is not None:
                    graphic, sound = inputs.consume(sample, take, index, origin, tuple(clock))
                pcm = MUTE if sound is None else sound.pcm
                try:
                    raw = _remux(stream, pictures, pcm, graphic)
                except Exception:
                    if graphic is None:
                        raise
                    # A failed private composition has not committed anything.
                    # Keep the verified source IDRs and independent audio.
                    graphic = None
                    raw = _remux(stream, pictures, pcm)
                sample = check()
                if presentation is None:
                    break
                candidate = _block(sample, take, index, origin, clock, raw, graphic=graphic, sound=sound)
                if inputs is not None and not inputs.issue(candidate, sample, graphic, sound):
                    # The renderer was lost before admission. Nothing has
                    # been written or offered. Preserve the verified picture.
                    raw = _remux(stream, pictures, MUTE, graphic)
                    sample = check()
                    if presentation is None:
                        break
                    candidate = _block(sample, take, index, origin, clock, raw, graphic=graphic)
                    inputs.issue(candidate, sample, graphic, None)
                emit(candidate)
                check()
                if presentation is None:
                    break
    finally:
        retire("end of extraction")
