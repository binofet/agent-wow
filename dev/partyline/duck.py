"""Stateful music envelope for consecutive 48 kHz mono PCM16LE spans."""
import math
import struct
from itertools import repeat

from .mux import require


def _gain(db):
    require(type(db) in (int, float) and math.isfinite(db) and db <= 0)
    return 10 ** (db / 20)


def _sample(game, music, speech):
    # Keep game at its configured gain. Ease the sum toward the relevant
    # rail, leaving single sources and ordinary low-level mixes linear.
    total = game + music + speech
    if -28672 <= total <= 28672:
        return round(total)
    sign = 1 if total > 0 else -1
    peak = sign * total
    knee = max(28672, sign * game, sign * music, sign * speech)
    room = (32767 if sign == 1 else 32768) - knee
    if peak > knee:
        excess = peak - knee
        peak = knee + room * excess / (room + excess)
    return sign * round(peak)


class Duck:
    def __init__(self):
        self._scale = self._target = 1.0
        self._remaining = 0

    def mix(self, bed, game, voice, levels, voice_db, duck_db):
        """Only None releases talk. Never retain or fade out speech."""
        require(isinstance(bed, bytes) and len(bed) % 2 == 0)
        require(isinstance(game, bytes) and len(game) == len(bed))
        require(voice is None or (isinstance(voice, bytes) and len(voice) == len(bed)))
        speech_gain, held = _gain(voice_db), _gain(duck_db)
        music_gain, game_gain = levels.music, levels.game
        if not bed:
            return b""
        pcm = struct.Struct(f"<{len(bed) // 2}h")
        speech = repeat(0) if voice is None else pcm.unpack(voice)
        target = 1.0 if voice is None else held
        scale, remaining = self._scale, self._remaining
        if target != self._target:
            # Linear amplitude ramp from the last emitted scale, including
            # mid-ramp reversals. 10 ms attack and a gentler 100 ms return.
            remaining = 480 if target < scale else 4800
        out = []
        for b, g, v in zip(pcm.unpack(bed), pcm.unpack(game), speech):
            if remaining:
                scale = target if remaining == 1 else scale + (target - scale) / remaining
                remaining -= 1
            out.append(_sample(g * game_gain, b * music_gain * scale, v * speech_gain))
        result = pcm.pack(*out)
        self._scale, self._target, self._remaining = scale, target, remaining
        return result
