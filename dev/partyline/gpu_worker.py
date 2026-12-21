"""Keyless, one-clock Party Line production. No network input or output."""
from collections import deque
from concurrent.futures import ThreadPoolExecutor, TimeoutError as CheckTimeout
from dataclasses import dataclass, replace
from fractions import Fraction
import hashlib
from io import BytesIO
import json
import os
from pathlib import Path
from queue import Empty, Full, Queue
import subprocess
import sys
import threading
import time

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from partyline import cli, director, gpu, mux, pvp, release, sender
from partyline.mux import require


@dataclass(frozen=True)
class Cut:
    pin: object
    pair: tuple
    frames: tuple
    pcm: bytes
    first_ns: int | None = None
    registration: tuple | None = None
    revoked: object = None
    preceding: tuple | None = None
    end: int | None = None

    def aligned(self, end):
        """Present exactly [end-2, end), regardless of the camera's UTC phase."""
        if self.pin.captured == end:
            return replace(self, end=end, preceding=None)
        require(self.pin.captured == end + 1)
        # Both originals are already decoded and pinned together. Use the
        # same half of each for picture (including panel) and stereo PCM.
        frames, pcm, muted = self.preceding
        half = len(self.frames) // 2
        video = frames[-half:] + self.frames[:half]
        audio = pcm[len(pcm)//2:] + self.pcm[:len(self.pcm)//2]
        if muted or self.pin.muted:
            audio = bytes(len(audio))
        return replace(self, frames=video, pcm=audio, preceding=None, end=end)

    @property
    def muted(self):
        return self.pin.muted or (self.end is not None and not any(self.pcm))

    def valid(self):
        if self.revoked is None:
            return self.pin.current(time.time())
        return not self.revoked.is_set() and self.pin.staging(time.time())

    def row(self, lane):
        pin = self.pin
        return [lane, pin.version, pin.identity, pin.sequence,
                self.first_ns, self.registration, self.muted]


def planes(frame):
    frame = frame.reformat(width=1280, height=720, format="yuv420p", threads=1)
    require(all(p.line_size == p.width for p in frame.planes))
    return tuple(memoryview(p)[:p.line_size * p.height] for p in frame.planes)


class Playout:
    """A bounded ring of complete, decoded camera intervals, independent per lane.

    The owner's sealed files are the compressed delay store. Retain at most
    one delay window plus the cut being handed to the compositor in memory.
    A missing *next* commit is normal. A missing committed file is not.
    """
    CAPACITY = (mux.PROGRAM_DELAY_SECONDS + pvp.SECONDS - 1) // pvp.SECONDS + 1

    def __init__(self, lane, signal):
        self.lane = lane
        self.signal = signal
        self.lock = threading.Lock()
        self.queue = deque(maxlen=self.CAPACITY)
        self.binding = self.previous = self.decoded = None
        self.revoked = threading.Event()
        self.generation = 0
        self.reason = "unbound"

    def invalidate(self):
        # Signal the parent before changing generation or removing any cut.
        # Never wait for a renderer, verification result or stdout consumer.
        if not self.revoked.is_set():
            if self.signal is not None:
                try:
                    os.write(self.signal, b"x")
                except OSError:
                    # Even a saturated pipe must fail closed through POLLHUP.
                    os.close(self.signal)
                    self.signal = None
            self.revoked.set()
            self.generation += 1

    def clear(self, reason):
        with self.lock:
            if self.binding is not None:
                self.invalidate()
                self.revoked = threading.Event()
            self.binding = self.previous = self.decoded = None
            self.queue.clear()
            self.reason = reason
        self.lane.codec.decoder = None

    def fill(self):
        """Only the source thread reads files or mutates the decode chain."""
        lane = self.lane
        camera = cli.Camera(lane.host, lane.lane)
        root, identity, _, origin, until = camera.args
        binding = camera.version, camera.args
        if binding != self.binding or self.revoked.is_set():
            self.clear("priming")
            self.binding = binding
        cutoff = lane.cutoff(camera)
        now = time.time()
        require(cutoff.allows(now))
        # Start with the two positive positions at the playhead. Then
        # follow consecutive commits all the way to the capture edge.
        first = mux.first_playable(origin, now)
        if self.previous and self.previous.item.sequence + 1 < first:
            self.clear("overrun")
            self.binding = binding
        previous = self.previous
        n = previous.item.sequence + 1 if previous else first
        start = origin + n * pvp.SECONDS
        end = start + pvp.SECONDS
        if not release.covers(until, end + mux.PROGRAM_DELAY_SECONDS + pvp.SECONDS):
            # A later block that cannot fit does not withdraw earlier pairs.
            # Keep checking the original binding, stop and last commit.
            if previous:
                previous.check_files(root, identity)
            return False
        if end > now:
            return False
        path = Path(root)
        try:
            (path / f"{n:06d}.json").lstat()
        except FileNotFoundError:
            # A later commit beyond a hole means lost coverage, not jitter.
            if (path / f"{n+1:06d}.json").exists():
                raise ValueError("broken sequence")
            if previous:
                previous.check_files(root, identity)
            return False

        decoded = []

        def picture(raw, muted):
            frames, pcm = lane.codec.source(raw, muted)
            decoded.append((lane.pictures(frames), bytes(pcm), muted))

        block = pvp._convert(*camera.args, n, lane.lane, decode=picture, stage=True)
        block.check_files(root, identity)
        require(camera.active() and cutoff.allows(time.time()))
        if previous:
            previous.check_files(root, identity)
            pair = previous, block
            seals = tuple(ver[:3] for b in pair for ver in (b.manifest[1], b.media_version))
            frames, pcm, _ = decoded[0]
            # The previous second may be used when phases differ. The
            # complete newer block still governs minimum delay and stop.
            shot = pvp.Shot(n, end, b"", start-1, until, cutoff,
                            muted=block.item.muted or not any(pcm))
            pin = camera.bound(shot, seals=seals)
            cut = Cut(pin, pair, frames, pcm, revoked=self.revoked, preceding=self.decoded)
            require(cut.valid())
            with self.lock:
                require(not self.revoked.is_set())
                self.queue.append(cut)
                self.reason = "buffered"
        self.previous, self.decoded = block, decoded[0]
        return True

    def advance(self, edge):
        # Every lane advances on the same UTC edge, including invisible
        # cameras. Never take an old backlog when a camera comes on screen.
        with self.lock:
            while self.queue and self.queue[0].pin.captured <= edge - pvp.SECONDS:
                self.queue.popleft()
            depth = len(self.queue) * pvp.SECONDS
            if not self.queue:
                return None, 0, "waiting" if self.reason == "buffered" else self.reason
            cut = self.queue[0]
            if cut.pin.captured > edge:
                return None, depth, "filling"
            self.queue.popleft()
        if not cut.valid():
            self.revoke(cut)
            return None, 0, "withdrawn"
        # Origins are integer UTC seconds. The two possible newest sealed
        # ends are floor(edge) and floor(edge)-1. Both cover the latter.
        return cut.aligned(int(edge) - 1), depth, "ready"

    def revoke(self, cut):
        # The renderer may notice a failed pin before the decoder does.
        with self.lock:
            if cut.revoked is self.revoked and not self.revoked.is_set():
                self.invalidate()
                self.queue.clear()
                self.reason = "withdrawn"


class Lane:
    """One decoder per active source, no per-camera encoder."""
    def __init__(self, host, lane, av, registration, cadence, *, private, signal=None):
        self.private = private
        self.cadence = cadence
        self.host, self.lane, self.registration = host, lane, registration
        self.stop = threading.Event()
        self.codec = pvp._LiveCodec(av, self.stop)
        self.ready = None
        self.takes = {}
        self.last = None
        self.sparse = None
        self.av = av
        self.buffer = None if private else Playout(self, signal)
        threading.Thread(target=self.run, daemon=True).start()

    def pictures(self, frames):
        return tuple(planes(frames[self.cadence.source_index(i)])
                     for i in range(self.cadence.frames))

    def cutoff(self, camera):
        key = camera.args[:3]
        origin, until = camera.args[-2:]
        if key not in self.takes:
            self.takes[key] = origin, pvp.Cutoff(until)
        anchor, cutoff = self.takes[key]
        require(anchor == origin and cutoff.until == until and cutoff.allows(time.time()))
        return cutoff

    def read(self):
        directory, _ = self.registration
        if directory is not None:
            from partyline.preview import Sparse
            if self.sparse is None:
                self.sparse = Sparse(directory, self.lane)
            return self.sparse.picture(self.av, planes, Cut)
        camera = cli.Camera(self.host, self.lane)
        root, identity, _, origin, until = camera.args
        cutoff = self.cutoff(camera)
        now = time.time()
        n = mux.latest_eligible(origin, now)
        require(n >= 2)
        previous = self.ready
        if previous is not None and (previous.pin.version != camera.version
                                     or previous.pin.identity != identity or not previous.valid()):
            previous = self.ready = None
        if previous and previous.pin.sequence == n:
            for prepared in previous.pair:
                prepared.checked(root, identity)
            return previous
        if self.last != camera.args:
            self.codec.decoder = None
            self.last = camera.args
        start = origin + n * pvp.SECONDS
        pin = camera.bound(pvp.Shot(n, start + pvp.SECONDS, b"", start, until, cutoff))
        require(pin.current(now))
        first = (previous.pair[-1] if previous and previous.pin.sequence == n-1 else
                 pvp._convert(*camera.args, n-1, self.lane, decode=self.codec.source))
        decoded = []

        def picture(raw, muted):
            frames, pcm = self.codec.source(raw, muted)
            decoded.append((self.pictures(frames), bytes(pcm)))

        last = pvp._convert(*camera.args, n, self.lane, decode=picture)
        for prepared in (first, last):
            prepared.checked(root, identity)
        require(pin.current(time.time()))
        frames, pcm = decoded[0]
        pin = camera.bound(pvp.Shot(n, start + pvp.SECONDS, b"", start, until, cutoff,
                                    muted=last.item.muted or not any(pcm)))
        require(pin.current(time.time()))
        return Cut(pin, (first, last), frames, pcm)

    def run(self):
        while not self.stop.is_set():
            delay = cli.CAMERA_SCAN
            try:
                if self.buffer:
                    if self.buffer.fill():
                        delay = 0
                else:
                    self.ready = self.read()
                self.error = None
            except Exception as exc:
                if self.buffer:
                    self.buffer.clear("unbound" if isinstance(exc, FileNotFoundError)
                                      and self.buffer.binding is None else "withdrawn")
                if not isinstance(exc, FileNotFoundError) and getattr(self, "error", None) != type(exc):
                    self.error = type(exc)
                    print("Unavailable", self.lane, type(exc).__name__, threading.current_thread().name,
                          file=sys.stderr, flush=True)
                self.ready = None
                self.sparse = None
                self.codec.decoder = None
            self.stop.wait(delay)


class Selector:
    def __init__(self, host, av, lanes, private, cadence):
        self.cadence = cadence
        self.host, self.av, self.defaults, self.private = host, av, lanes, private
        self.inputs, self.high = {}, {}
        self.current = None
        self.played = 0
        self.edge = self.last_end = 0
        self.signals = {}
        if not private:
            fds = os.environ.pop("PARTYLINE_REVOKE_FDS").split(",")
            self.signals = dict(zip(lanes, map(int, fds), strict=True))
            for fd in self.signals.values():
                os.set_inheritable(fd, False)
        self.refresh()

    def refresh(self):
        mapping = dict.fromkeys(self.defaults, (None, None))
        if self.private:
            from partyline.preview import registered
            mapping = registered(self.host, self.defaults)
        for lane, source in list(self.inputs.items()):
            if lane not in mapping or mapping[lane] != source.registration:
                source.stop.set()
                del self.inputs[lane]
        for lane, registration in mapping.items():
            if lane not in self.inputs:
                self.inputs[lane] = Lane(self.host, lane, self.av, registration, self.cadence,
                                         private=self.private, signal=self.signals.get(lane))

    def select(self, dual):
        self.refresh()
        order = list(self.inputs)
        available = {}
        depths = {}
        # Allow one block of the original delay for GPU composition,
        # independent final verification and the FIFO to the live sender.
        # Only the parent can release media, at actual wall age >= 15 s.
        target = time.time() + pvp.SECONDS - mux.PROGRAM_DELAY_SECONDS
        # Normal scheduling jitter must not straddle a whole-second camera
        # boundary twice. Rejoin the actual edge after a real overrun.
        planned = self.edge + pvp.SECONDS
        self.edge = planned if abs(target - planned) < 1 else max(self.edge, target)
        for lane, source in self.inputs.items():
            if self.private:
                cut = source.ready
            else:
                cut, depth, reason = source.buffer.advance(self.edge)
                depths[lane] = (depth, reason)
                if cut and cut.end - pvp.SECONDS < self.last_end:
                    cut = None
                    depths[lane] = (depth, "passed")
            if cut and cut.pin.sequence > self.high.get(cut.pin.stream, 0):
                if cut.valid():
                    available[lane] = replace(cut, registration=source.registration[1])
                elif not self.private:
                    source.buffer.revoke(cut)
                    depths[lane] = (0, "withdrawn")
        if self.current in order:
            first = order.index(self.current) + int(self.played >= director.SHOT_SECONDS)
            order = order[first:] + order[:first]
        chosen = [k for k in order if k in available][:(2 if dual else 1)]
        selected = {k: available[k] for k in chosen}
        for cut in selected.values():
            self.high[cut.pin.stream] = cut.pin.sequence
        primary = next(iter(selected), None)
        self.played = (self.played if self.current == primary else 0) + pvp.SECONDS
        self.current = primary
        if selected and not self.private:
            self.last_end = selected[primary].end
        return selected, list(available), depths


def view_status(key, selected, ready):
    if key not in selected:
        return "Ready" if key in ready else "Picture unavailable"
    if key != next(iter(selected)):
        return "Second view  /  Muted"
    # An aligned cut may include a muted half from the preceding block.
    return "Main view  /  Muted" if selected[key].muted else "Main view"


def strip(av, selected, ready):
    """Render trusted titles in a reserved strip. No producer text or cropped UI."""
    from PIL import Image, ImageDraw, ImageFont
    names = {"WORLD": "World PvE", "INSTANCE": "Dire Maul West", "PVP": "Battlegrounds"}
    image = Image.new("RGB", (1280, 36), "#0b1728")
    draw = ImageDraw.Draw(image)
    font = ImageFont.truetype("/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf", 15)
    # Lead with the visible sources in screen order. A custom secondary
    # must never overwrite the primary or displace a team's status.
    slots = [*selected, *(key for key in names if key not in selected)]
    width = image.width // len(slots)
    stacked = len(slots) > len(names)
    for i, key in enumerate(slots):
        title = names.get(key, "Camera " + key)
        if draw.textlength(title, font=font) > width - 48:
            suffix = hashlib.sha256(key.encode()).hexdigest()[:8]
            title = key[:8] + "…" + suffix
        status = view_status(key, selected, ready)
        x = 12 + i * width
        draw.ellipse((x, 14, x + 8, 22), fill="#54e0b4" if key in selected else "#899bb5")
        draw.text((x + 18, 9 if stacked else 18), title, font=font, fill="#edf5ff", anchor="lm")
        label = (x + 18, 26) if stacked else (x + 215, 18)
        draw.text(label, status, font=font, fill="#bad1ec", anchor="lm")
    frame = av.VideoFrame(1280, 36, "rgb24")
    frame.planes[0].update(image.tobytes())
    result = frame.reformat(format="yuv420p", threads=1)
    return tuple(memoryview(p)[:p.width*p.height] for p in result.planes)


def encoder(dual, cadence):
    # Pack all surfaces for one instant in a single raw frame. The filter
    # graph cannot await an absent lane or read a second capture clock.
    height = 1476 if dual else 756
    graph = ["[0:v]split=4[a][b][bar][canvas]" if dual else "[0:v]split=3[a][bar][canvas]",
             "[canvas]crop=1280:720:0:0,drawbox=color=black:t=fill,hwupload[base]",
             f"[bar]crop=1280:36:0:{height-36},hwupload[title]"]
    if dual:
        graph += ["[a]crop=1280:720:0:0,hwupload,scale_cuda=640:360[first]",
                  "[base][first]overlay_cuda=x=0:y=162[left]",
                  "[b]crop=1280:720:0:720,hwupload,scale_cuda=640:360[right]",
                  "[left][right]overlay_cuda=x=640:y=162[picture]"]
    else:
        graph += ["[a]crop=1280:720:0:0,hwupload,scale_cuda=1216:684[first]",
                  "[base][first]overlay_cuda=x=32:y=0[picture]"]
    graph += ["[picture][title]overlay_cuda=x=0:y=684[out]"]
    # Bound the VBV below one worker message. Actual tag and fragment sizes
    # are checked separately for the slate and each camera before delivery.
    rate = (["-rc", "cbr", "-b:v", "8000k", "-minrate", "8000k", "-maxrate", "8000k",
             "-bufsize", "1600k"]
            if cadence is mux.Cadence.HD30 else
            ["-b:v", "1350k", "-maxrate", "1350k", "-bufsize", "1500k"])
    return subprocess.Popen([
        "ffmpeg", "-nostdin", "-nostats", "-v", "error", "-xerror",
        "-init_hw_device", "cuda=stage:0,primary_ctx=1", "-filter_hw_device", "stage",
        "-filter_complex_threads", "1", "-protocol_whitelist", "pipe", "-f", "rawvideo",
        "-pixel_format", "yuv420p", "-video_size", f"1280x{height}", "-framerate", str(cadence.value),
        "-threads", "1", "-i", "pipe:0", "-filter_complex", ";".join(graph),
        "-map", "[out]", "-an", "-c:v", "h264_nvenc", "-gpu", "0", "-preset", "p4",
        "-tune", "ull", "-zerolatency", "1", "-delay", "0", "-profile:v", "main",
        "-g", str(cadence.frames), "-forced-idr", "1", "-force_key_frames",
        f"expr:eq(mod(n,{cadence.frames}),0)",
        "-bf", "0", *rate,
        "-fps_mode", "passthrough", "-f", "flv", "-flvflags", "no_duration_filesize",
        "-flush_packets", "1", "pipe:1"
    ], stdin=subprocess.PIPE, stdout=subprocess.PIPE, close_fds=True)


def output(pipe, cadence):
    """Check every tag from the continuous, video-only FLV encoder."""
    head = pipe.read(len(mux.HEADER))
    require(head == mux.HEADER[:4] + b"\x01" + mux.HEADER[5:])
    config, count, group = None, 0, []
    while True:
        header = pipe.read(11)
        require(len(header) == 11 and not any(header[8:]))
        size = int.from_bytes(header[1:4], "big")
        require(0 < size <= 1048561)
        body, end = pipe.read(size), pipe.read(4)
        require(len(body) == size and end == (size+11).to_bytes(4, "big"))
        if header[0] == 18:
            continue
        ms = int.from_bytes(header[4:7], "big") + (header[7] << 24)
        require(header[0] == mux.VIDEO and len(body) > 5 and not any(body[2:5]))
        if body[1] == 0:
            require((not count and ms == 0) or config == body)
            config = body
            continue
        require(config and body[1] == 1 and ms == (cadence.ms(count) & 0x7fffffff))
        require(mux.idr(body) == (body[0] == 0x17) == (not group))
        group.append(body)
        count += 1
        if len(group) == cadence.frames:
            yield config, group
            group = []


def soundtrack(av, pcm, slate):
    # A new audio context at a cut prevents any other camera's PCM or AAC
    # history entering the mix. Only the visible primary may supply sound.
    buf = BytesIO()
    with av.open(buf, "w", format="flv", options={"flvflags": "no_duration_filesize"}) as dst:
        stream = dst.add_stream("aac", rate=48000, bit_rate=96000, time_base=Fraction(1, 48000))
        stream.codec_context.layout = "mono"
        stream.codec_context.thread_count = 1
        samples = av.AudioFrame("s16", "stereo", 96000)
        samples.sample_rate, samples.time_base, samples.pts = 48000, Fraction(1, 48000), 0
        samples.planes[0].update(pcm)
        for pkt in stream.encode(samples) + stream.encode(None):
            if pkt.pts >= 0:
                dst.mux(pkt)
    raw = buf.getvalue()
    require(raw[:len(mux.HEADER)] == mux.HEADER[:4] + b"\x04" + mux.HEADER[5:])
    frames = [body for kind, _, body in mux.tags(raw, flags=4) if kind == mux.AUDIO]
    require(len(frames) == 95 and frames[0] == slate.config[mux.AUDIO])
    return frames[1:]


def fragment(slate, config, video, audio, cadence):
    buf = bytearray(mux.HEADER)
    buf.extend(mux.packet(mux.VIDEO, 0, config))
    buf.extend(mux.packet(mux.AUDIO, 0, slate.config[mux.AUDIO]))
    packets = [(cadence.ms(i), mux.VIDEO, body) for i, body in enumerate(video)]
    packets.extend((mux.audio_ms(i), mux.AUDIO, body) for i, body in enumerate(audio))
    for ms, kind, body in sorted(packets, key=lambda t: t[0]):
        buf.extend(mux.packet(kind, ms, body))
    return bytes(buf)


def send(meta, media=b""):
    header = json.dumps(meta, separators=(",", ":")).encode()
    payload = header + media
    out = sys.stdout.buffer
    out.write(gpu.RECORD.pack(len(header), len(media), hashlib.sha256(payload).digest()))
    out.write(payload)
    out.flush()


class Sound:
    """Overlap the selected camera's single AAC pass with the NVENC pass."""
    def __init__(self, av, slate):
        self.jobs = Queue(maxsize=1)
        threading.Thread(target=self.run, args=(av, slate), daemon=True).start()

    def submit(self, chosen):
        primary = next(iter(chosen.values()), None)
        if primary is None or primary.muted:
            return None
        reply = Queue(maxsize=1)
        try:
            self.jobs.put_nowait((primary.pcm, tuple(chosen.values()), reply))
        except Full:
            return None  # No unbounded backlog or passing through raw audio.
        return reply

    def run(self, av, slate):
        while True:
            pcm, cuts, reply = self.jobs.get()
            try:
                valid = all(c.valid() for c in cuts)
                reply.put(soundtrack(av, pcm, slate) if valid else None)
            except Exception:
                reply.put(None)
            finally:
                del pcm, cuts, reply

    @staticmethod
    def receive(reply):
        if reply is None:
            return None
        # The completed video is the deadline. A late reply has no other
        # consumer and cannot delay this picture or supply a following one.
        try:
            return reply.get_nowait()
        except Empty:
            return None


def render(av, resident, dual, selector, pipe, pending, sound):
    try:
        # Initialize the four resident fallback GOPs on the same encoder,
        # before accepting any camera. Never send a capture as fallback.
        pos = 0
        edge = None
        while True:
            if pos >= 4:
                if edge is not None:
                    time.sleep(max(0, edge - sender.boot()))
                # Keep the same two-second phase through normal scheduler jitter.
                # On an overrun select from the current edge, never catch up by replay.
                now = sender.boot()
                edge = now + pvp.SECONDS if edge is None or now >= edge + pvp.SECONDS else edge + pvp.SECONDS
                chosen, ready, depths = selector.select(dual)
            else:
                chosen, ready, depths = {}, [], {}
            fallback = resident[pos % 4]
            panel = strip(av, chosen, ready)
            views = [c.frames for c in chosen.values()]
            while len(views) < (2 if dual else 1):
                views.append(fallback)
            prepared = sender.boot()
            reply = sound.submit(chosen) if sound else None
            pending.put((prepared, chosen, ready, depths, reply))
            for i in range(selector.cadence.frames):
                for component in range(3):
                    for view in views:
                        pipe.write(view[i][component])
                    pipe.write(panel[component])
            pipe.flush()
            pos += 1
    finally:
        pipe.close()


def checked(group, future, failed):
    """Bound head-of-line waiting by this composition's original first-tag age."""
    require(not failed.is_set())
    prepared = group[2]
    if future is None:
        result = None, "verification_busy"
    else:
        remaining = prepared + sender.QUEUE_SECONDS - sender.boot()
        try:
            result = future.result(timeout=max(0, remaining))
        except CheckTimeout:
            result = None, "verification_deadline"
        if not 0 <= sender.boot() - prepared <= sender.QUEUE_SECONDS:
            result = None, "verification_deadline"
    require(not failed.is_set())
    return result


def completed(stream, pending, sound, verify):
    """Keep reading the one NVENC pipe during the previous independent decode."""
    def groups():
        for config, video in stream:
            prepared, chosen, ready, depths, reply = pending.get_nowait()
            audio = sound.receive(reply) if sound else None
            yield config, video, prepared, chosen, ready, depths, audio

    if sound is None:
        for group in groups():
            yield group, verify(group)
        return

    # A full output decode can take longer than one tick. Admit at most
    # the current and next independent check. Only the sender thread can
    # consume them, in order, with the original preparation clock.
    finished = Queue(maxsize=1)
    failed = threading.Event()
    slots = threading.BoundedSemaphore(2)
    checks = ThreadPoolExecutor(max_workers=2, thread_name_prefix="PL-verify")

    def drain():
        try:
            for group in groups():
                if failed.is_set():
                    return
                future = None
                if slots.acquire(blocking=False):
                    future = checks.submit(verify, group)
                    # A timed-out decode can still be running. Retain its slot
                    # until it actually finishes, but never reuse its result.
                    future.add_done_callback(lambda _: slots.release())
                finished.put((group, future))
        finally:
            failed.set()
            finished.put(None)

    threading.Thread(target=drain, daemon=True).start()
    try:
        while True:
            work = finished.get()
            require(work is not None)
            group, future = work
            yield group, checked(group, future, failed)
    finally:
        failed.set()
        checks.shutdown(wait=False, cancel_futures=True)


def run(dual, lanes, private, cadence):
    require(not private or cadence is mux.Cadence.STANDARD)
    host = cli.Host(Path.home())
    av = pvp._reader_library()
    require(av is not None)
    raw = (cli.private(host.assets) / "recombobulating.flv").read_bytes()
    slate = mux.Splicer(raw)
    with av.open(BytesIO(raw), format="flv", options=pvp._INPUT) as src:
        source = src.streams.video[0]
        source.codec_context.thread_count = 1
        frames = tuple(planes(frame) for frame in src.decode(video=0))
    require(len(frames) == 4 * mux.FRAMES)
    # Only the pinned 20 fps artwork is rate-adapted. Leave all source
    # clocks alone, including every original 30 Hz camera presentation.
    artwork = tuple(frames[i * mux.FRAMES // cadence.frames]
                    for i in range(4 * cadence.frames))
    resident = tuple(artwork[i:i + cadence.frames]
                     for i in range(0, len(artwork), cadence.frames))
    selector = Selector(host, av, lanes, private, cadence)
    checker = pvp._LiveCodec(av, threading.Event())
    pending = Queue(maxsize=0 if private else 2)
    sound = None if private else Sound(av, slate)
    silence = [slate.silence] * 94

    def verify(group):
        config, video, prepared, chosen, _, _, audio = group
        primary = next(iter(chosen.values()), None)
        if not primary or not all(c.valid() for c in chosen.values()):
            return None, "revoked"
        if sound and sender.boot() - prepared > sender.QUEUE_SECONDS:
            return None, "verification_deadline"
        muted = primary.muted
        try:
            if sound:
                muted = audio is None
                if muted:
                    audio = silence
            else:
                audio = silence if muted else soundtrack(av, primary.pcm, slate)
            flv = fragment(slate, config, video, audio, cadence)
            checker.verify(flv, muted, cadence)
        except Exception:
            # Recheck the entire mux with silence. Never waive video checks.
            muted = True
            flv = fragment(slate, config, video, silence, cadence)
            try:
                checker.verify(flv, True, cadence)
            except Exception:
                if private:
                    raise
                return None, "verification_failed"
        return flv, muted

    proc = encoder(dual, cadence)
    try:
        threading.Thread(target=render, args=(av, resident, dual, selector, proc.stdin, pending, sound),
                         daemon=True).start()
        ordered = completed(output(proc.stdout, cadence), pending, sound, verify)
        for pos, (group, result) in enumerate(ordered):
            config, video, prepared, chosen, ready, depths, audio = group
            primary = next(iter(chosen.values()), None)
            if pos < 4:
                flv = fragment(slate, config, video, silence, cadence)
                if pos == 0:
                    with av.open(BytesIO(flv), format="flv", options=pvp._INPUT) as decoded:
                        v = decoded.streams.video[0].codec_context
                        print("NVENC program", v.width, v.height, file=sys.stderr, flush=True)
                checker.verify(flv, True, cadence)
                send({"slate": pos}, flv)
                continue
            meta = dict(pins=[], ready=ready)
            if not private:
                meta["buffers"] = depths
                meta["epochs"] = {k: lane.buffer.generation for k, lane in selector.inputs.items()}
            if not primary:
                send(meta)
                continue
            if not all(c.valid() for c in chosen.values()):
                if not private:
                    meta["gap"] = "revoked"
                send(meta)
                continue
            flv, state = result
            if flv is None or (not private and not 0 <= sender.boot() - prepared <= sender.QUEUE_SECONDS):
                if not private:
                    meta["gap"] = state if flv is None else "verification_deadline"
                send(meta)
                continue
            rows = [cut.row(lane) for lane, cut in chosen.items()]
            rows[0][-1] = state
            if not private:
                meta["end"] = primary.end
                meta["seals"] = [cut.pin.seals for cut in chosen.values()]
            send(dict(meta, pins=rows, prepared=prepared), flv)
    finally:
        proc.kill()
        proc.wait()


if __name__ == "__main__":
    try:
        run(sys.argv[1] == "dual", sys.argv[4:], sys.argv[2] == "private", mux.Cadence(int(sys.argv[3])))
    except Exception as exc:
        import traceback
        print("Compositor", type(exc).__name__,
              [(Path(f.filename).name, f.lineno) for f in traceback.extract_tb(exc.__traceback__)],
              file=sys.stderr, flush=True)
        sys.exit(1)
