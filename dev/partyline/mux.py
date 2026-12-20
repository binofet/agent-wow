"""Splice already encoded, independently decodable 2 s GOPs on one FLV clock."""

from dataclasses import dataclass
from enum import Enum
import hashlib
import subprocess

HEADER = b"FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"
FRAME_MS = 50
FRAMES = 40
BLOCK_MS = FRAMES * FRAME_MS
# Joel's December 20 program delay, measured from the real capture clock.
# The separate maximum age is the original Party Line withdrawal rule.
PROGRAM_DELAY_SECONDS = 15
MAX_CAMERA_AGE_SECONDS = 70
VIDEO, AUDIO = 9, 8
STANDBY_SHA = "c4c2fa16c042d768e390470673452d7635011b376da13897e7a635151abe3e00"


def require(ok):
    if not ok:
        raise ValueError("invalid Party Line fragment")


class Cadence(Enum):
    STANDARD = 20
    HD30 = 30

    @property
    def frames(self):
        return self.value * BLOCK_MS // 1000

    def ms(self, index):
        # Never accumulate a rounded 33 ms tick. Every GOP is exactly 2 s.
        return (index * 1000 + self.value // 2) // self.value

    def source_index(self, index):
        # Both profiles consume verified 60-picture camera groups.
        return (index * 30 + self.value // 2) // self.value

    @property
    def tick(self):
        # Use the shorter video interval for stop and freshness guards.
        return (1000 // self.value) / 1000


def latest_eligible(origin, now):
    """Index of the last complete block whose newest frame is delayed."""
    return int((now - origin - PROGRAM_DELAY_SECONDS) // (BLOCK_MS // 1000)) - 1


def first_playable(origin, now):
    """First of the current positive pair. Zero is the original clock anchor."""
    return max(1, latest_eligible(origin, now) - 1)


def packet(kind, ms, data):
    require(0 < len(data) <= 1048561 and 0 <= ms < 2**32)
    stamp = ms.to_bytes(4, "big")
    return (bytes([kind]) + len(data).to_bytes(3, "big") + stamp[1:] + stamp[:1]
            + b"\0\0\0" + data + (len(data) + 11).to_bytes(4, "big"))


def tags(raw, *, flags=5):
    require(flags in (4, 5) and raw.startswith(HEADER[:4] + bytes([flags]) + HEADER[5:]))
    pos = len(HEADER)
    while pos < len(raw):
        head = raw[pos:pos+11]
        require(len(head) == 11 and head[0] in (VIDEO, AUDIO, 18) and not any(head[8:]))
        n = int.from_bytes(head[1:4], "big")
        pos += 11
        require(0 < n <= 1048561 and pos+n+4 <= len(raw))
        require(int.from_bytes(raw[pos+n:pos+n+4], "big") == n+11)
        ms = int.from_bytes(head[4:7], "big") + (head[7] << 24)
        yield head[0], ms, raw[pos:pos+n]
        pos += n+4


def idr(video):
    # AVC lengthSizeMinusOne == 3 in the approved sequence header.
    pos = 5
    picture = None
    while pos < len(video):
        n = int.from_bytes(video[pos:pos+4], "big")
        pos += 4
        require(n > 0 and pos+n <= len(video))
        kind = video[pos] & 31
        require(not video[pos] & 128 and kind in (1, 5, 6, 7, 8, 9, 12))
        if kind in (1, 5):
            require(n >= 2 and picture in (None, kind))
            picture = kind
        pos += n
    require(picture is not None)
    return picture == 5


def parse(raw, blocks, cadence=Cadence.STANDARD):
    require(len(raw) <= 3 << 20)
    config, videos, audio = {}, [], []
    origin = {}
    for kind, ms, body in tags(raw):
        if kind == 18:
            continue  # Discard metadata, including clip duration, title and encoder.
        require(len(body) >= 3)
        if kind == VIDEO:
            require(len(body) >= 5 and body[0] in (0x17, 0x27) and not any(body[2:5]))
            if body[1] == 2:
                require(len(body) == 5 and body[0] == 0x17)
                continue  # Do not send the end-of-sequence marker between clips.
        else:
            require(body[0] >> 4 == 10)
        if body[1] == 0:
            require(kind not in config and ms == 0)
            config[kind] = body
            continue
        require(body[1] == 1 and kind in config)
        first = origin.setdefault(kind, ms)
        require(0 <= first < 50)
        if kind == VIDEO:
            delta = ms - first - cadence.ms(len(videos))
            require(len(body) > 5 and abs(delta) <= (0 if cadence is Cadence.HD30 else 1))
            if cadence is Cadence.HD30:
                # Even a joined transition can contain at most three video
                # tags plus the adjacent AAC. Reserve space including framing.
                require(first == 0 and len(body) + 15 <= (1 << 18))
            key = idr(body)
            require(key == (body[0] == 0x17))
            if len(videos) % cadence.frames == 0:
                require(key)
            videos.append(body)
        else:
            if cadence is Cadence.HD30:
                require(first == 0 and len(body) + 15 <= 8192)
            require(abs(ms-first-audio_ms(len(audio))) <= 1)
            audio.append(body)
    require(len(videos) == cadence.frames*blocks and len(audio) in (375*blocks//4, (375*blocks+3)//4))
    return config, videos, audio


def audio_ms(index):
    # 1024 samples, 48 kHz. Round the absolute sample position; never sum
    # rounded per-packet durations or reset the fractional part on a cut.
    return (index * 1024 + 24) // 48


@dataclass(frozen=True)
class Block:
    video: tuple
    audio: tuple


class Splicer:
    def __init__(self, standby, mix=None):
        require(hashlib.sha256(standby).hexdigest() == STANDBY_SHA)
        # Always check the pinned artwork in its native 20 fps format.
        self.cadence = Cadence.STANDARD
        self.config, v, a = parse(standby, 4)
        self.header = HEADER + b"".join(packet(k, 0, self.config[k]) for k in (VIDEO, AUDIO))
        self.mix = mix
        self.silence = a[-1]
        self.loop = tuple(Block(tuple(v[i*FRAMES:(i+1)*FRAMES]), ())
                          for i in range(4))

    def program(self, raw):
        config, video, audio = parse(raw, 1, self.cadence)
        require(config == self.config)
        return Block(tuple(video), tuple(audio))

    def bed(self, ms):
        return self.mix.fallback(ms) if self.mix else self.silence

    def soundtrack(self, block, ms):
        if self.mix and block.audio:
            return self.mix.program(ms, block.audio)
        return block.audio

    def packets(self, block, position):
        """Start each connection at IDR zero, keep the same clock across every cut."""
        first = position * BLOCK_MS
        require(len(block.video) == self.cadence.frames)
        video = ((self.cadence.ms(position * self.cadence.frames + i), VIDEO, b)
                 for i, b in enumerate(block.video))
        # 93.75 AAC frames per GOP. Align to the outgoing stream phase. At
        # most one extra packet is omitted or filled with encoded silence.
        lo = (position * 375 + 3) // 4
        hi = ((position+1) * 375 + 3) // 4
        track = self.soundtrack(block, first)
        audio = ((audio_ms(i), AUDIO, track[i-lo] if i-lo < len(track)
                  else self.bed(audio_ms(i))) for i in range(lo, hi))
        for ms, k, body in sorted((*video, *audio), key=lambda tag: tag[0]):
            yield ms, packet(k, ms, body)

    def groups30(self, block, position):
        """Keep both AAC packets before each guard boundary uncommitted.

        A 33/34 ms interval has one or two AAC starts. If only one follows
        this picture, the *preceding* AAC also overlaps the next picture.
        Hold the intervening picture with the audio in FLV order, including
        at the end of a GOP. Two adjacent intervals always have >= 3 AAC
        starts, so a write holds at most two pictures plus one prior tail.
        """
        require(self.cadence is Cadence.HD30)
        packets = list(self.packets(block, position))
        # Check the delivered audio too, including a replacement program mix.
        require(all(len(tag) <= (8192 if tag[0] == AUDIO else 1 << 18)
                    for _, tag in packets))
        indices = [i for i, (_, tag) in enumerate(packets) if tag[0] == VIDEO]
        groups, first = [], 0
        for i, following in zip(indices, indices[1:] + [len(packets)]):
            require(following - i in (2, 3))
            if following - i == 3:
                groups.append(packets[first:i+1])
                first = i + 1
        tail = packets[first:]
        require([tag[0] for _, tag in tail] in ([AUDIO, AUDIO], [AUDIO, AUDIO, VIDEO, AUDIO]))
        return groups, tail

    def playout(self, block, position, tail, *, continuous):
        """Resolve the previous GOP's audio only once the next shot is known."""
        require(self.cadence is Cadence.STANDARD)
        # An AAC packet can straddle the picture cut and the decoder overlaps
        # one more packet. Hold both until the boundary (at most 43 ms). In
        # every phase both start AFTER the last video frame at 1950 ms.
        packets = list(self.packets(block, position))
        if not continuous or not block.audio:
            tail = [(ms, packet(AUDIO, ms, self.bed(ms))) for ms, _ in tail]
        if block.audio:
            require(all(raw[0] == AUDIO for _, raw in packets[-2:]))
            return tail + packets[:-2], packets[-2:]
        return tail + packets, []


def remux(ffmpeg, init, media):
    """Call from the isolated input path only. No network, decoding or re-encoding."""
    require(0 < len(init) <= 1 << 20 and 0 < len(media) <= 1450000)
    return subprocess.run([
        str(ffmpeg), "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-f", "mov", "-i", "pipe:0", "-map", "0:v:0", "-map", "0:a:0", "-map_metadata",
        "-1", "-c", "copy", "-avoid_negative_ts", "make_zero", "-f", "flv",
        "-flvflags", "no_duration_filesize", "pipe:1"
    ], input=init+media, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        check=True, timeout=3, close_fds=True).stdout
