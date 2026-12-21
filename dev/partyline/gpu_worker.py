"""Keyless, one-clock Party Line production. No network input or output."""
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

    def valid(self):
        return self.pin.current(time.time())

    def row(self, lane):
        pin = self.pin
        return [lane, pin.version, pin.identity, pin.sequence,
                self.first_ns, self.registration, pin.muted]


def planes(frame):
    frame = frame.reformat(width=1280, height=720, format="yuv420p")
    require(all(p.line_size == p.width for p in frame.planes))
    return tuple(memoryview(p)[:p.line_size * p.height] for p in frame.planes)


class Lane:
    """One decoder per active source. Leave all delayed media compressed."""
    def __init__(self, host, lane, av, registration, cadence, *, private):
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
        threading.Thread(target=self.run, daemon=True).start()

    def read(self):
        directory, _ = self.registration
        if directory is not None:
            from partyline.preview import Sparse
            if self.sparse is None:
                self.sparse = Sparse(directory, self.lane)
            return self.sparse.picture(self.av, planes, Cut)
        camera = cli.Camera(self.host, self.lane)
        root, identity, _, origin, until = camera.args
        key = camera.args[:3]
        if key not in self.takes:
            self.takes[key] = origin, pvp.Cutoff(until)
        anchor, cutoff = self.takes[key]
        now = time.time()
        require(anchor == origin and cutoff.until == until and cutoff.allows(now))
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
            pictures = tuple(planes(frames[self.cadence.source_index(i)])
                             for i in range(self.cadence.frames))
            decoded.append((pictures, bytes(pcm)))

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
            started = sender.boot()
            delay = cli.CAMERA_SCAN
            try:
                self.ready = self.read()
                self.error = None
                # Charge a successful public read against the poll interval.
                # Do not sleep an extra 250 ms after a full camera decode.
                if not self.private:
                    delay = max(0, delay - (sender.boot() - started))
            except Exception as exc:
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
                self.inputs[lane] = Lane(self.host, lane, self.av, registration, self.cadence, private=self.private)

    def select(self, dual):
        self.refresh()
        order = list(self.inputs)
        available = {}
        for lane, source in self.inputs.items():
            cut = source.ready
            if cut and cut.pin.sequence > self.high.get(cut.pin.stream, 0) and cut.valid():
                # Keep the actual registration used to decode the cut, even
                # across a registry refresh while the encoder is working.
                available[lane] = replace(cut, registration=source.registration[1])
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
        return selected, list(available)


def strip(av, selected, ready):
    """Render trusted titles in a reserved strip. No producer text or cropped UI."""
    from PIL import Image, ImageDraw, ImageFont
    names = {"WORLD": "World PvE", "INSTANCE": "Dire Maul West", "PVP": "Battlegrounds"}
    image = Image.new("RGB", (1280, 36), "#0b1728")
    draw = ImageDraw.Draw(image)
    font = ImageFont.truetype("/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf", 15)
    primary = next(iter(selected), None)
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
        if key in selected:
            status = "Main view" if key == primary else "Second view"
            if key != primary or selected[key].pin.muted:
                status += "  /  Muted"
        else:
            status = "Ready" if key in ready else "Picture unavailable"
        x = 12 + i * width
        draw.ellipse((x, 14, x + 8, 22), fill="#54e0b4" if key in selected else "#899bb5")
        draw.text((x + 18, 9 if stacked else 18), title, font=font, fill="#edf5ff", anchor="lm")
        label = (x + 18, 26) if stacked else (x + 215, 18)
        draw.text(label, status, font=font, fill="#bad1ec", anchor="lm")
    frame = av.VideoFrame(1280, 36, "rgb24")
    frame.planes[0].update(image.tobytes())
    result = frame.reformat(format="yuv420p")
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
        if primary is None or primary.pin.muted:
            return None
        reply = Queue(maxsize=1)
        try:
            pins = tuple(c.pin for c in chosen.values())
            self.jobs.put_nowait((primary.pcm, pins, reply))
        except Full:
            return None  # No unbounded backlog or passing through raw audio.
        return reply

    def run(self, av, slate):
        while True:
            pcm, pins, reply = self.jobs.get()
            try:
                valid = all(pin.current(time.time()) for pin in pins)
                reply.put(soundtrack(av, pcm, slate) if valid else None)
            except Exception:
                reply.put(None)
            finally:
                del pcm, pins, reply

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


def duplicate(prior, selector):
    """One public tick without a newer sequence is not always a withdrawal.

    Only an unchanged, still-ready pair on every previously visible lane
    can leave the parent's one unconsumed item alone. A normal re-read of
    the same pair returns the identical pin. A new take, an error followed
    by reacquisition, or a new decoded block cannot pass this identity test.
    """
    if not prior:
        return False
    prepared, visible = prior
    if not 0 <= sender.boot() - prepared <= sender.QUEUE_SECONDS:
        return False
    try:
        for lane, pin, pair in visible:
            source = selector.inputs[lane]
            cut = source.ready
            if cut is None or cut.pin is not pin or not cut.valid():
                return False
            for block in pair:
                block.checked(pin.directory, pin.identity)
        return all(selector.inputs[lane].ready.pin is pin and pin.current(time.time())
                   for lane, pin, _ in visible)
    except (AttributeError, KeyError, OSError, ValueError):
        return False


def render(av, resident, dual, selector, pipe, pending, sound):
    try:
        # Initialize the four resident fallback GOPs on the same encoder,
        # before accepting any camera. Never send a capture as fallback.
        pos = 0
        edge = previous = None
        while True:
            if pos >= 4:
                if edge is not None:
                    time.sleep(max(0, edge - sender.boot()))
                # Keep the same two-second phase through normal scheduler jitter.
                # On an overrun select from the current edge, never catch up by replay.
                now = sender.boot()
                edge = now + pvp.SECONDS if edge is None or now >= edge + pvp.SECONDS else edge + pvp.SECONDS
                chosen, ready = selector.select(dual)
            else:
                chosen, ready = {}, []
            fallback = resident[pos % 4]
            panel = strip(av, chosen, ready)
            views = [c.frames for c in chosen.values()]
            while len(views) < (2 if dual else 1):
                views.append(fallback)
            idle = previous if not chosen and duplicate(previous, selector) else None
            prepared = sender.boot()
            previous = None
            if chosen and not selector.private:
                previous = prepared, tuple((k, c.pin, c.pair) for k, c in chosen.items())
            reply = sound.submit(chosen) if sound else None
            pending.put((prepared, chosen, ready, idle, reply))
            for i in range(selector.cadence.frames):
                for component in range(3):
                    for view in views:
                        pipe.write(view[i][component])
                    pipe.write(panel[component])
            pipe.flush()
            pos += 1
    finally:
        pipe.close()


def completed(stream, pending, sound):
    """Keep reading the one NVENC pipe during the previous independent decode."""
    def groups():
        for config, video in stream:
            prepared, chosen, ready, idle, reply = pending.get_nowait()
            audio = sound.receive(reply) if sound else None
            yield config, video, prepared, chosen, ready, idle, audio

    if sound is None:
        yield from groups()
        return

    # One slot, in order. Only the main thread verifies and sends. Keep
    # the render timestamp across both queues and discard on drain failure.
    finished = Queue(maxsize=1)
    failed = threading.Event()

    def drain():
        try:
            for group in groups():
                finished.put(group)
        finally:
            failed.set()
            finished.put(None)

    threading.Thread(target=drain, daemon=True).start()
    while True:
        group = finished.get()
        require(group is not None and not failed.is_set())
        yield group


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
    last_sent = None
    silence = [slate.silence] * 94
    proc = encoder(dual, cadence)
    try:
        threading.Thread(target=render, args=(av, resident, dual, selector, proc.stdin, pending, sound),
                         daemon=True).start()
        for pos, group in enumerate(completed(output(proc.stdout, cadence), pending, sound)):
            config, video, prepared, chosen, ready, idle, audio = group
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
            empty = dict(pins=[], ready=ready)
            prior, last_sent = last_sent, None
            if not primary:
                # This tick still went through the one continuous encoder.
                # Emit neither media nor a spurious revoke for one duplicate.
                # There is no replay, timer reset or second offer. A pending
                # picture is still checked by the parent on every delivery.
                if idle and prior == idle[0] and duplicate(idle, selector):
                    continue
                send(empty)
                continue
            if not all(c.valid() for c in chosen.values()) or (
                    sound and sender.boot() - prepared > sender.QUEUE_SECONDS):
                send(empty)
                continue
            muted = primary.pin.muted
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
                # A soundtrack failure must never gate a good picture. A bad
                # video still fails independent verification with silence.
                muted = True
                flv = fragment(slate, config, video, silence, cadence)
                checker.verify(flv, True, cadence)
            rows = [cut.row(lane) for lane, cut in chosen.items()]
            rows[0][-1] = muted
            if (all(c.valid() for c in chosen.values())
                    and (private or 0 <= sender.boot() - prepared <= sender.QUEUE_SECONDS)):
                send(dict(pins=rows, ready=ready, prepared=prepared), flv)
                last_sent = prepared
            else:
                send(empty)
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
