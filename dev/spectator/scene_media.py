"""Private inputs to a single guarded camera. Nothing here grants a release.

Sample inside the display interval, while the original IDRs are arriving.
One unfinished read or render suppresses optional graphics, never the next
picture. Never carry a sample or its rendered pixels into another interval.
"""
from dataclasses import dataclass
from hashlib import sha256
import subprocess
import threading
import time

from partyline import mux

from .scene_blocks import BLOCK_NS, MUTE, NS, _checked, require


def _panel_expired(origin, sequence, now_ns):
    # Same exclusive upper bound as scene_receiver._seal, from block start.
    return now_ns >= (origin + mux.MAX_CAMERA_AGE_SECONDS) * NS + sequence * BLOCK_NS


def _audio_epoch(sample):
    evidence = sample.status.get("sceneAudio")
    if type(evidence) is dict and evidence.get("state") == "isolated":
        epoch = evidence.get("epoch")
        helper = evidence.get("helperPid")
        # The producer checks the peer while cutting. Keep the native
        # helper pinned after release too, while the next read can stall.
        if (type(epoch) is str and len(epoch) == 32
                and ("helperPid" not in evidence or type(helper) is int and helper > 1)):
            return epoch, helper
    return None


def _cut(sample, take, sequence, origin):
    from partyline.team_stats import Cut

    start = (origin + 2 * sequence) * NS
    source = "WarcraftBuddy" if sample.lane == "PVP" else "filtered_scene"
    return Cut(sample.lane, sample.map_id, sample.generation, take, sequence,
               start, start + BLOCK_NS, source, sample.view.body)


@dataclass(frozen=True, repr=False)
class _Graphic:
    observation: object
    through: int
    facts: dict
    background: bytes

    def covers(self, sample, take, sequence, origin, rows):
        from partyline import team_stats

        cut = _cut(sample, take, sequence, origin)
        panel = team_stats.compose(cut, self.observation)
        # Both the display interval AND the original captured pictures must
        # bracket the entire read. Held display slots never extend coverage.
        return (panel is not None and panel.facts == self.facts
                and rows[0][2] <= self.observation.at_ns <= self.through < rows[-1][3]
                and cut.covers(self.through))

    def paint(self, frame):
        """Copy the entire game into the empty 16:9 area of the trusted plate."""
        import av
        from partyline.team_stats import REGION

        x, top, _, height = REGION
        require((frame.width, frame.height) == (1280, 720), "changed source dimensions")
        game = frame.reformat(width=x, height=height, format="yuv420p", interpolation="LANCZOS")
        result = av.VideoFrame(1280, 720, "yuv420p")
        offset = 0
        for src, dst in zip(game.planes, result.planes):
            # PyAV may pad each line. Never include that padding as pixels.
            data = memoryview(dst).cast("B")
            pixels = memoryview(src).cast("B")
            size = dst.height * dst.width
            plate = memoryview(self.background)[offset:offset + size]
            offset += size
            y0 = top * dst.height // 720
            for y in range(dst.height):
                pos = y * dst.line_size
                data[pos:pos + dst.width] = plate[y * dst.width:(y + 1) * dst.width]
                if y0 <= y < y0 + src.height:
                    row = (y - y0) * src.line_size
                    data[pos:pos + src.width] = pixels[row:row + src.width]
        return result

    def matches(self, frame):
        """Check every decoded panel pixel, including the digits, on every IDR."""
        from PIL import Image, ImageChops
        from partyline.team_stats import REGION

        x, y, width, height = REGION
        if (frame.width, frame.height, frame.format.name) != (1280, 720, "yuv420p"):
            return False
        plane = frame.planes[0]
        expected = Image.frombytes("L", (width, height), self.background[y*1280+x:], "raw", "L", 1280)
        actual = Image.frombytes("L", (width, height), bytes(plane)[y*plane.line_size+x:],
                                 "raw", "L", plane.line_size)
        # QP 12 is lossy. Allow small luma error, well under the ink-to-card
        # contrast. A whole-panel average could miss even a replaced digit.
        return ImageChops.difference(actual, expected).getextrema()[1] <= 24


@dataclass(frozen=True, repr=False)
class Evidence:
    """Ephemeral owner evidence returned only by the stage's live check."""
    issuer: "Inputs"
    block: object
    map_id: int | None
    graphic: _Graphic | None
    sound: object

    def active(self):
        if type(self.issuer) is not Inputs:
            return False
        with self.issuer.lock:
            return self is self.issuer.receipt and not self.issuer.closed


class Inputs:
    def __init__(self, first, sound, lost):
        self.first = first
        self.pin = _checked(first)
        self.sound = sound
        self.lost = lost
        self.lock = threading.Lock()
        self.busy = self.closed = False
        self.pending = self.receipt = None
        self.discard = first.status.get("discardThroughSequence", 0)
        self.timeline = None
        self.requested = -1
        self.graphics = {}
        self.audio_attempted = False
        self.audio_take = self.audio_epoch = None

    def invalidate(self, *, close=False, discard=None):
        # No I/O or waits on a renderer, reader or the offer thread.
        with self.lock:
            self.closed |= close
            if discard is not None:
                self.discard = discard
            self.pending = self.timeline = self.receipt = None
            self.graphics.clear()
            # Disarm before waking the adapter's waiter. This adapter is
            # single-use, including when the next picture starts a new take.
            self.audio_attempted = True
            self.audio_take = self.audio_epoch = None
        if self.sound is not None:
            self.sound.invalidate()

    def watch(self, sample):
        # The independent status watcher must retire already queued sound
        # on replacement, even when the next read or offer never returns.
        # An unproven epoch cannot admit samples or veto a muted picture.
        with self.lock:
            if self.audio_epoch is not None:
                require(self.audio_take is not None and self.sound.revoked is False
                        and self.audio_epoch == _audio_epoch(sample),
                        "lost admitted renderer")

    def _watch_audio(self, adapter, take):
        # Only this dedicated thread waits. The adapter latches loss even
        # if it occurs before the thread starts. A failed wait also ends
        # qualification, never the independently cleared muted picture.
        try:
            adapter.wait_revoked()
        except Exception:
            pass  # Lose qualification without exposing private provider errors.
        with self.lock:
            if self.closed or self.sound is not adapter or self.audio_take != take:
                return
            self.audio_take = None
            admitted = self.audio_epoch is not None
        if admitted:
            self.lost(ValueError("lost admitted renderer"), audio_take=take)

    def _attach_audio(self, sample, take, origin):
        with self.lock:
            if self.closed or self.audio_attempted:
                return
            self.audio_attempted = True
            adapter = self.sound
        if (adapter is None or sample.view is None or sample.map_id is None
                or not callable(getattr(adapter, "wait_revoked", None))):
            return
        try:
            if adapter.attach(sample, take, origin) is not True:
                return
            with self.lock:
                if self.closed or adapter.revoked is not False:
                    return
                self.audio_take = take
            threading.Thread(target=self._watch_audio, args=(adapter, take),
                             name="filtered renderer loss", daemon=True).start()
        except Exception:
            # No trusted attachment or no waiter. Never retry this source.
            with self.lock:
                self.audio_take = None
            adapter.invalidate()

    def begin(self, sample, take, sequence, origin):
        if sequence == 0:
            self._attach_audio(sample, take, origin)
            if not self.first.allows_panel():
                return
            with self.lock:
                if (self.closed or self.timeline is not None
                        or self.discard != sample.status.get("discardThroughSequence", 0)):
                    return
                self.timeline = take, origin
                self.requested = -1
        self.sample_panel(sample)

    def sample_panel(self, sample):
        """Schedule from the checked recorder tail, independent of delivery."""
        with self.lock:
            if (self.closed or self.timeline is None
                    or self.discard != sample.status.get("discardThroughSequence", 0)):
                return
            take, origin = self.timeline
            tail = min(sample.through_ns, sample.status["lastFrameUtcBoundsNs"][1])
            # Prune even when a read or render stalls. Cancel only its
            # token. The worker still owns busy and must report a changed
            # identity on a late reply. Only the recorder schedules reads.
            now = max(tail, time.time_ns())
            for index in tuple(self.graphics):
                if _panel_expired(origin, index, now):
                    del self.graphics[index]
            if self.pending is not None and _panel_expired(origin, self.requested, now):
                self.pending = None
            sequence = (tail - origin * NS) // BLOCK_NS
            if self.busy or sequence <= self.requested or not sample.allows_panel():
                return
            self.requested = sequence
            token = self.pending = object()
            self.busy = True
        try:
            threading.Thread(target=self._prepare, args=(token, take, sequence, origin),
                             name="filtered camera statistics", daemon=True).start()
        except RuntimeError:
            with self.lock:
                self.pending = None
                self.busy = False

    def _wanted(self, token):
        with self.lock:
            return not self.closed and self.pending is token

    def _source_changed(self):
        # This is a stage-specific finish closure. Even a late reply after
        # discard concerns this same selected viewer, never its successor.
        with self.lock:
            if self.closed:
                return
        self.lost(ValueError("changed filtered source"))

    def _snapshot(self, token):
        """Validate each returned identity before another read or token check."""
        view = self.first.view
        expected = dict(sessionId=view.session, characterGuid=view.body, observationOnly=True)
        if self.first.bridge_pid is not None:
            expected["pid"] = self.first.bridge_pid

        def same_source():
            identity = view._read("session.describe")
            return (identity == expected and identity["observationOnly"] is True
                    and type(identity.get("pid")) is type(self.first.bridge_pid))

        if not same_source():
            self._source_changed()
            return None
        if not self._wanted(token):
            return None
        scene = view._read("buddy-world.snapshot")
        actor = scene.get("self") if type(scene) is dict else None
        if type(actor) is not dict:
            return None
        # Known map zero is omitted only by the filtered Go input.
        map_id = actor.get("mapId", 0 if self.first.lane != "PVP" else None)
        if (actor.get("guid") != view.body or actor.get("present") is not True
                or actor.get("mapKnown") is not True or type(map_id) is not int
                or map_id != self.first.map_id):
            self._source_changed()
            return None
        if not self._wanted(token):
            return None
        if not same_source():
            self._source_changed()
            return None
        if self._wanted(token):
            return view.scene_fields(scene, pve=self.first.lane in ("WORLD", "INSTANCE"))
        return None

    def _prepare(self, token, take, sequence, origin):
        graphic = None
        try:
            from partyline import team_stats

            # Use only the owner's already selected observation-only port.
            # This read cannot consume an event on the withdrawal descriptors.
            cut = _cut(self.first, take, sequence, origin)
            at = time.time_ns()
            if not cut.covers(at) or not self._wanted(token):
                return
            scene = self._snapshot(token)
            through = time.time_ns()
            if scene is None or not cut.covers(through) or through < at:
                return
            observation = team_stats.observe(cut, at, scene)
            del scene
            panel = team_stats.compose(cut, observation)
            if panel is None or not self._wanted(token):
                return
            # Only trusted constants and counts can reach the renderer. It
            # sees a blank frame, never the private input or an encoded take.
            vf = team_stats.reference(cut.lane, panel.facts)
            require(vf and vf == panel.vf and team_stats.REGION == (1024, 72, 256, 576),
                    "unverified statistics layout")
            background = subprocess.run([
                "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-filter_threads", "1",
                "-f", "lavfi", "-i", "color=size=1280x720", "-vf", vf, "-frames:v", "1",
                "-pix_fmt", "yuv420p", "-threads", "1", "-f", "rawvideo", "pipe:1"
            ], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                check=True).stdout
            require(len(background) == 1280 * 720 * 3 // 2, "incomplete reference")
            graphic = _Graphic(observation, through, panel.facts, background)
        except Exception:
            # Never expose private responses or renderer errors. The owner
            # and the recorder independently enforce the live viewer pin.
            return
        finally:
            with self.lock:
                if token is self.pending:
                    self.pending = None
                    if graphic is not None and not _panel_expired(origin, sequence, time.time_ns()):
                        self.graphics[sequence] = graphic
                self.busy = False

    def _can_cut(self, sample, take):
        with self.lock:
            return (self.audio_take is not None and self.audio_take == take and self.sound.revoked is False
                    and sample.map_id is not None and sample.view is not None and _audio_epoch(sample) is not None)

    def current(self, sound, sample, take, sequence, origin, rows):
        return (self._can_cut(sample, take) and sound is not None
                and type(sound.pcm) is bytes and len(sound.pcm) == len(MUTE)
                and sound.pcm != MUTE and sha256(sound.pcm).hexdigest() == sound.digest
                and self.sound.current(sound, sample, take, sequence, origin, rows) is True)

    def consume(self, sample, take, sequence, origin, rows):
        with self.lock:
            graphic = None
            if self.timeline == (take, origin):
                graphic = self.graphics.pop(sequence, None)
                # An older offer may return while a newer read is still
                # running. Only cancel work for an already consumed cut.
                if sequence >= self.requested:
                    self.requested = sequence
                    self.pending = None
        args = sample, take, sequence, origin, rows
        if graphic is not None and (_panel_expired(origin, sequence, time.time_ns())
                                    or not graphic.covers(*args)):
            graphic = None
        sound = None
        if self._can_cut(sample, take):
            sound = self.sound.cut(*args)
            if sound is not None and not self.current(sound, *args):
                sound = None
        return graphic, sound

    def issue(self, block, sample, graphic, sound):
        if sound is not None and not self.current(
                sound, sample, block.take, block.sequence, block.origin, block.rows):
            return False
        with self.lock:
            require(not self.closed, "lost scene input")
            if sound is not None:
                if self.audio_take != block.take or self.sound.revoked is not False:
                    return False
                epoch = _audio_epoch(sample)
                require(epoch is not None and self.audio_epoch in (None, epoch), "changed renderer")
                self.audio_epoch = epoch
            self.receipt = Evidence(self, block, self.first.map_id, graphic, sound)
            return True

    def release(self):
        with self.lock:
            self.receipt = None

    def check(self, block, sample):
        with self.lock:
            proof = self.receipt
        require(proof is not None and proof.block is block and _checked(sample) == self.pin
                and (block.generation, block.lane) == (sample.generation, sample.lane),
                "changed scene evidence")
        args = sample, block.take, block.sequence, block.origin, block.rows
        require(proof.graphic is None or proof.graphic.covers(*args), "changed panel evidence")
        require(proof.sound is None or self.current(proof.sound, *args), "lost sound evidence")
        return proof
