"""Mix only the AAC tags about to leave the normal guarded public sender."""
from copy import copy
from fractions import Fraction

from . import music, mux, pvp, talk
from .duck import Duck
from .worker import packets

BYTES = music.SAMPLES * 2
ZERO = bytes(BYTES)


def encode(av, pcm):
    """One AAC overlap frame plus the new frames in this worker write."""
    codec = av.CodecContext.create("aac", "w")
    codec.sample_rate = 48000
    codec.layout = "mono"
    codec.format = "fltp"
    codec.time_base = Fraction(1, 48000)
    codec.bit_rate = 96000
    codec.thread_count = 1
    codec.options = {"aac_coder": "fast", "aac_pns": "0"}
    frame = av.AudioFrame("s16", "mono", len(pcm) // 2)
    frame.sample_rate, frame.time_base, frame.pts = 48000, codec.time_base, 0
    frame.planes[0].update(pcm)
    result = codec.encode(frame) + codec.encode(None)
    mux.require(codec.extradata == music.CONFIG[2:] and len(result) == len(pcm) // BYTES + 1)
    # Skip priming and discard the flush packet. Adjacent windows share the
    # same PCM instead of introducing a zero boundary at each video tick.
    return [b"\xaf\x01" + bytes(pkt) for pkt in result[1:-1]]


class Commentary(music.Mixer):
    def __init__(self, pcm, controls, key, voice_db, duck_db):
        super().__init__(pcm, controls)
        self.key, self.voice_db, self.duck_db = key, voice_db, duck_db
        self.gate = talk.Gate()
        self.av = pvp._reader_library()
        mux.require(self.av is not None)
        self.reset()

    def reset(self):
        self.source = self.decoder = self.press = None
        self.overlap = self.clean = self.bed_only = self.no_game = ZERO
        self.envelope = Duck()
        self.reserved = {}

    def connected(self, report):
        self.report = report
        self.failed = False
        try:
            self.gate.open(self.key)
            report("commentary", "muted")
        except OSError:
            self.gate.close()
            report("commentary", "control unavailable")

    def disconnected(self):
        self.gate.close()
        self.reset()

    def prepare(self, position, silence, game=(), previous=()):
        # Reuse the one private controls reader and the existing picture clock.
        # Keep camera AAC untouched in the splicer, including all held tails.
        self.silence = silence
        self.boundary = position * mux.BLOCK_MS
        self.end = music.index(self.boundary + mux.BLOCK_MS)
        old = self.levels
        stamp = position * mux.BLOCK_MS if position else None
        self.levels = self.work(stamp, {"controls": (self.controls, None)})["controls"]
        if self.levels is None:
            self.levels = music.Levels(0, 0, True, True)
        if old != self.levels:
            self.overlap = self.clean = self.bed_only = self.no_game = ZERO
        self.ready = True
        return bool(old and old.game and self.levels.game)

    def fallback(self, ms):
        return self.silence

    def program(self, ms, game):
        return game

    def game(self, source, tags):
        if source is None or not self.levels.game or source.muted:
            self.decoder = None
            return ZERO * len(tags)
        if self.decoder is None or source is not self.source:
            self.decoder = self.av.CodecContext.create("aac", "r")
            self.decoder.extradata = music.CONFIG[2:]
            self.decoder.thread_count = 1
        convert = self.av.AudioResampler(format="s16", layout="mono", rate=48000)
        pcm = []
        for tag in tags:
            mux.require(tag[11:13] == b"\xaf\x01")
            frame, = self.decoder.decode(self.av.Packet(tag[13:-4]))
            mux.require(frame.sample_rate == 48000 and frame.samples == music.SAMPLES
                        and frame.layout.name == "mono")
            mono, = convert.resample(frame)
            pcm.append(bytes(mono.planes[0])[:BYTES])
        return b"".join(pcm)

    def speech(self, stamps, lag):
        if not self.reserved:
            return self.gate.take(len(stamps) * BYTES, lag)
        # Refused audio is replaced one tag at a time, in order. At 30 Hz
        # the final tag of a refused join may be between two new pictures.
        # A new press cannot fill an old slot.
        mux.require(len(stamps) == 1 and stamps[0] == next(iter(self.reserved)))
        press, frame = self.reserved.pop(stamps[0])
        if press is not None and self.gate.current(press):
            return press, frame
        self.reserved = dict.fromkeys(self.reserved, (None, None))
        return None, None

    def render(self, raw, selected, prior, due_ms):
        """Propose a write with separate release and zero-byte refusal paths."""
        parts = packets(raw)
        tags = [tag for tag in parts if tag[0] == mux.AUDIO]
        if not tags:
            return raw, None, None, None
        stamps = [(tag[7] << 24) + int.from_bytes(tag[4:7], "big") for tag in tags]
        # At 30 Hz the worker can carry AAVAV or VAV. Never split the
        # guarded write or move a deferred picture across an AAC tag.
        current = selected.item if selected else None
        previous = sum(ms < self.boundary for ms in stamps) if prior is not None else 0
        source = prior if previous else current

        def replace(bodies):
            mux.require(len(bodies) == len(tags))
            audio = iter(mux.packet(mux.AUDIO, ms, body)
                         for ms, body in zip(stamps, bodies, strict=True))
            return b"".join(next(audio) if tag[0] == mux.AUDIO else tag for tag in parts)

        safe = replace([self.silence] * len(tags))
        try:
            first = (stamps[0] * 48 + music.SAMPLES // 2) // music.SAMPLES
            bed = music.loop(self.pcm, first * music.SAMPLES, len(tags) * music.SAMPLES)
            if previous:
                game = self.game(prior, tags[:previous])
                # The first AAC tag of the next GOP can share this write.
                # Decode it with its own context, never the prior camera's.
                self.decoder = None
                if previous < len(tags):
                    game += self.game(current, tags[previous:])
            else:
                game = self.game(current, tags)
            press, voice = self.speech(stamps, due_ms * 48 - first * music.SAMPLES)
            # The music may cross camera cuts. Game may cross a mic release,
            # but a prior press must never supply even the encoder overlap.
            clean = self.clean if self.source is source else self.bed_only
            overlap = clean
            if self.press is press:
                overlap = self.overlap if self.source is source else self.no_game
            before = copy(self.envelope)
            old_press, old_bed, old_voice = self.press, self.bed_only, self.no_game
            mix = self.envelope.mix(bed, game, voice, self.levels, self.voice_db, self.duck_db)
            zero = bytes(len(bed))
            bed_only = copy(before).mix(bed, zero, zero if press else None,
                                        self.levels, self.voice_db, self.duck_db)
            without_voice = (copy(before).mix(bed, game, zero, self.levels,
                                              self.voice_db, self.duck_db) if press else mix)
            independent = (copy(before).mix(bed, zero, voice, self.levels,
                                            self.voice_db, self.duck_db) if press else bed_only)
            proposal = replace(encode(self.av, overlap + mix))
            mux.require(len(proposal) <= 1 << 20)
            if self.failed:
                self.gate.restored()
                self.report("commentary", "music and game mixer restored", "mic muted")
                self.failed = False
            self.source, self.press = current, press
            self.overlap, self.bed_only = mix[-BYTES:], bed_only[-BYTES:]
            self.clean = without_voice[-BYTES:]
            self.no_game = independent[-BYTES:]
            if previous == len(tags):
                self.source = self.decoder = None
                self.overlap, self.clean = self.no_game, self.bed_only

            def refused():
                # The worker received no bytes. Undo only this proposal,
                # including a possible release substitution. Never rewind
                # the input FIFO or keep the rejected camera's decoder.
                self.source = self.decoder = None
                self.envelope = before
                self.clean = self.bed_only = old_bed
                held = press is not None and self.press is press and self.gate.current(press)
                keep = held and old_press is press
                self.press = press if keep else None
                self.overlap = self.no_game = old_voice if keep else old_bed
                self.reserved = {
                    ms: (press, voice[i * BYTES:(i + 1) * BYTES]) if held else (None, None)
                    for i, ms in enumerate(stamps)
                }

            if press is None:
                return proposal, None, None, refused

            def released():
                # No byte has left the sender. Render this same camera sample
                # once with the release envelope and no speech history.
                self.press = None
                self.reserved = dict.fromkeys(self.reserved, (None, None))
                self.envelope = copy(before)
                self.bed_only = copy(before).mix(bed, zero, None, self.levels,
                                                 self.voice_db, self.duck_db)[-BYTES:]
                regular = self.envelope.mix(bed, game, None, self.levels, self.voice_db, self.duck_db)
                self.no_game = self.bed_only
                self.clean = self.overlap = self.bed_only if previous == len(tags) else regular[-BYTES:]
                try:
                    result = replace(encode(self.av, clean + regular))
                    if len(result) <= 1 << 20:
                        return result
                except Exception:
                    pass
                return safe

            return proposal, released, lambda: self.gate.current(press), refused
        except Exception:
            # No raw game bypass on an audio failure. Never expose speech,
            # exception text or another camera. Video keeps its original guard.
            self.reset()
            if not self.failed:
                self.failed = True
                self.gate.fault()
                self.report("commentary", "mix unavailable")
            return safe, None, None, None
