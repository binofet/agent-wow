"""Synthetic FLV tag tests. No media files, decoders, subprocesses or sockets."""
from fractions import Fraction
from hashlib import sha256
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from partyline import mux


HEADER = bytes.fromhex("464c5601050000000900000000")
AVC = bytes.fromhex("1700000000014d401fffe10004674d401f01000268ef")
AAC = bytes.fromhex("af00118856e500")
END = bytes.fromhex("1702000000")
KEY = bytes.fromhex("1701000000")
INTER = bytes.fromhex("2701000000")
META = b"synthetic metadata to discard"


def tag(kind, ms, data):
    """Independent FLV fixture writer, including the noncontiguous timestamp."""
    return (bytes([kind]) + len(data).to_bytes(3, "big")
            + (ms & 0xffffff).to_bytes(3, "big") + bytes([ms >> 24]) + bytes(3)
            + data + (11 + len(data)).to_bytes(4, "big"))


def nal(data):
    return len(data).to_bytes(4, "big") + data


def video(i):
    # Include SEI before the IDR and two independently framed slices.
    marker = bytes([i])
    if i % 40 == 0:
        return KEY + nal(b"\x06\x80") + nal(b"\x65" + marker) + nal(b"\x65\x80")
    return INTER + nal(b"\x41" + marker)


def audio(i):
    return b"\xaf\x01" + i.to_bytes(2, "big")


def audio_time(i):
    return round(Fraction(i * 1024 * 1000, 48000))


def clip(frames=40, samples=94, video_start=0, audio_start=0):
    events = [(9, video_start + 50*i, video(i)) for i in range(frames)]
    events += [(8, audio_start + audio_time(i), audio(i)) for i in range(samples)]
    return (HEADER + tag(18, 0, META) + tag(9, 0, AVC) + tag(8, 0, AAC)
            + b"".join(tag(*t) for t in sorted(events, key=lambda t: t[1]))
            + tag(9, video_start + 50*(frames-1), END))


def change(raw, original, replacement):
    if raw.count(original) != 1:
        raise AssertionError("fixture tag must be unique")
    return raw.replace(original, replacement)


class Tags(unittest.TestCase):
    def test_extended_time_and_boundary(self):
        for ms in (0, 1, 0xffffff, 0x1000000, 0x7fffffff, 0xffffffff):
            with self.subTest(ms=ms):
                data = tag(8, ms, audio(2))
                self.assertEqual(mux.packet(8, ms, audio(2)), data)
                self.assertEqual(list(mux.tags(HEADER + data)), [(8, ms, audio(2))])
        for ms in (-1, 1 << 32):
            with self.assertRaises(ValueError):
                mux.packet(8, ms, audio(2))
        for payload in (b"", bytes(1048562)):
            with self.assertRaises(ValueError):
                mux.packet(9, 0, payload)

    def test_malformed_metadata_envelope(self):
        data = tag(18, 0, META)
        for malformed in (data, HEADER[:-1], HEADER + data[:10], HEADER + data[:-1],
                          HEADER + data[:-4] + bytes(4), HEADER + tag(18, 0, b""),
                          HEADER + tag(17, 0, META), HEADER + data[:10] + b"\1" + data[11:],
                          HEADER + tag(18, 0, bytes(1048562))):
            with self.subTest(length=len(malformed)), self.assertRaises(ValueError):
                list(mux.tags(malformed))

    def test_limit_applies_to_input_clip_only(self):
        # A continuous output can grow beyond the per-clip admission limit.
        metadata = tag(18, 0, bytes(768 * 1024))
        large = HEADER + metadata * 4 + clip()[len(HEADER):]
        self.assertGreater(len(large), 3 << 20)
        self.assertEqual(sum(k == 18 for k, _, _ in mux.tags(large)), 5)
        with self.assertRaises(ValueError):
            mux.parse(large, 1)


class Splice(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.standby = clip(160, 375)
        cls.program = clip()
        cls.digest = sha256(cls.standby).hexdigest()
        with patch.object(mux, "STANDBY_SHA", cls.digest):
            cls.splice = mux.Splicer(cls.standby)

    def test_digest_rejects_even_ignored_metadata_changes(self):
        other = change(self.standby, META, META.upper())
        with patch.object(mux, "STANDBY_SHA", self.digest):
            with self.assertRaises(ValueError):
                mux.Splicer(other)

    def test_header_once_no_metadata_or_sequence_end(self):
        self.assertEqual(self.splice.header, HEADER + tag(9, 0, AVC) + tag(8, 0, AAC))
        self.assertEqual(len(self.splice.loop), 4)
        mixed = [self.splice.loop[0], self.splice.program(self.program),
                 self.splice.loop[1], self.splice.program(clip(samples=93))]
        raw = self.splice.header + b"".join(packet for i, block in enumerate(mixed)
                                          for _, packet in self.splice.packets(block, i))
        tags = list(mux.tags(raw))
        self.assertEqual(len(tags), 2 + 160 + 375)
        self.assertTrue(all(k in (8, 9) and data[1] == 1 for k, _, data in tags[2:]))
        config, pictures, sounds = mux.parse(raw, 4)
        self.assertEqual(config, {8: AAC, 9: AVC})
        self.assertEqual(pictures, [b for block in mixed for b in block.video])
        self.assertEqual(sounds, [audio(374)]*94 + [audio(i) for i in range(94)]
                         + [audio(374)]*94 + [audio(i) for i in range(93)])

    def test_different_or_missing_decoder_config(self):
        for kind, body in ((8, AAC), (9, AVC)):
            before = tag(kind, 0, body)
            for after in (b"", before*2, tag(kind, 1, body), tag(kind, 0, body[:-1] + b"\xff")):
                with self.subTest(kind=kind, size=len(after)), self.assertRaises(ValueError):
                    self.splice.program(change(self.program, before, after))

    def test_one_gop_admission(self):
        for args in (dict(samples=92), dict(samples=95), dict(frames=39), dict(frames=41),
                     dict(video_start=50), dict(audio_start=50)):
            with self.subTest(args=args), self.assertRaises(ValueError):
                self.splice.program(clip(**args))
        for args in (dict(samples=93, video_start=21), dict(samples=94, audio_start=16)):
            result = self.splice.program(clip(**args))
            self.assertEqual(result.video, tuple(video(i) for i in range(40)))
            self.assertEqual(result.audio, tuple(audio(i) for i in range(args["samples"])))

    def test_rejects_bad_timing_or_frame_type(self):
        for kind, stamp, before, replacement in (
                (8, 21, audio(1), tag(8, 24, audio(1))),
                (8, 21, audio(1), tag(8, 21, b"\x2f\x01a")),
                (8, 21, audio(1), tag(8, 21, b"\xaf\x01")),
                (9, 50, video(1), tag(9, 47, video(1))),
                (9, 50, video(1), tag(9, 50, INTER[:4] + b"\1" + nal(b"\x41\x80"))),
                (9, 50, video(1), tag(9, 50, b"\x22" + video(1)[1:])),
                (9, 50, video(1), tag(9, 50, INTER))):
            with self.subTest(kind=kind, replacement=replacement), self.assertRaises(ValueError):
                self.splice.program(change(self.program, tag(kind, stamp, before), replacement))

    def test_each_gop_needs_a_real_idr(self):
        for i in (0, 40, 80, 120):
            for bad in (INTER + nal(b"\x65\x80"), KEY + nal(b"\x41\x80"), KEY + nal(b"\x06\x80"),
                        KEY + nal(b""), KEY + b"\x00\x00\x00\x02\x65", video(i) + b"\x01",
                        video(i) + bytes(4), video(i) + nal(b"\x41\x80")[:-1]):
                with self.subTest(frame=i, bad=bad), self.assertRaises(ValueError):
                    raw = change(self.standby, tag(9, 50*i, video(i)), tag(9, 50*i, bad))
                    mux.parse(raw, 4)

    def test_inter_frames_require_complete_lengths_and_correct_flags(self):
        for bad in (INTER + b"\x00", INTER + nal(b""), INTER + nal(b"\x41\x80")[:-1],
                    INTER + nal(b"\x65\x80"), KEY + nal(b"\x41\x80")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                self.splice.program(change(self.program, tag(9, 50, video(1)), tag(9, 50, bad)))

    def test_nal_headers_and_metadata_cannot_stand_in_for_pictures(self):
        # A valid AVC length prefix alone does not make an access unit a frame.
        for i, malformed in ((1, INTER + nal(b"\x06\x80")),
                             (1, INTER + nal(b"\x41")),
                             (1, INTER + nal(b"\xc1\x80")),
                             (0, KEY + nal(b"\x65")),
                             (0, KEY + nal(b"\xe5\x80")),
                             (0, video(0) + nal(b"\x86\x80"))):
            with self.subTest(frame=i, body=malformed), self.assertRaises(ValueError):
                self.splice.program(change(self.program, tag(9, 50*i, video(i)),
                                           tag(9, 50*i, malformed)))

    def test_only_canonical_sequence_end_is_discarded(self):
        for marker in (END + b"unexpected", b"\x27" + END[1:]):
            with self.subTest(marker=marker), self.assertRaises(ValueError):
                self.splice.program(change(self.program, tag(9, 1950, END), tag(9, 1950, marker)))

    def test_global_audio_phase_93_or_94_without_replay(self):
        for count in (93, 94):
            block = self.splice.program(clip(samples=count))
            for pos, need in enumerate((94, 94, 94, 93)):
                raw = HEADER + b"".join(b for _, b in self.splice.packets(block, pos))
                sounds = [data for kind, _, data in mux.tags(raw) if kind == 8]
                expected = list(block.audio[:need]) + [audio(374)] * max(0, need-count)
                self.assertEqual(sounds, expected)

    def test_unplanned_cuts_silence_decoder_overlap_in_all_four_phases(self):
        for count in (93, 94):
            block = self.splice.program(clip(samples=count))
            for pos in range(4):
                with self.subTest(count=count, position=pos):
                    first, tail = self.splice.playout(block, pos, [], continuous=False)
                    self.assertEqual(len(tail), 2)
                    self.assertGreater(tail[0][0], first[-1][0])
                    self.assertLessEqual(2000*(pos+1)-tail[0][0], 43)
                    # Healthy picture has no periodic mute or packet loss.
                    following, last = self.splice.playout(block, pos+1, tail, continuous=True)
                    self.assertEqual(first + following + last,
                                     list(self.splice.packets(block, pos)) +
                                     list(self.splice.packets(block, pos+1)))
                    slate = self.splice.loop[0]
                    fallback, last = self.splice.playout(slate, pos+1, tail, continuous=False)
                    self.assertEqual(last, [])
                    self.assertEqual(fallback[:2], [(ms, tag(8, ms, audio(374))) for ms, _ in tail])
                    self.assertEqual(fallback[2:], list(self.splice.packets(slate, pos+1)))
                    fresh, last = self.splice.playout(block, pos+1, tail, continuous=False)
                    self.assertEqual(fresh[:2], fallback[:2])
                    self.assertEqual(fresh[2:] + last, list(self.splice.packets(block, pos+1)))

    def test_hours_of_switching_preserve_absolute_sample_clock(self):
        # Inspect successive groups of four GOPs at several absolute offsets.
        # The 8,388/8,389 pair straddles FLV's 24-bit timestamp extension.
        source = self.splice.program(self.program)
        for base in (0, 1800, 8388, 14400, 43200, 172800):
            with self.subTest(position=base):
                ordered = []
                for pos in range(base, base+4):
                    block = source if pos%2 else self.splice.loop[pos%4]
                    ordered.extend(self.splice.packets(block, pos))
                raw = HEADER + b"".join(data for _, data in ordered)
                rows = list(mux.tags(raw))
                self.assertEqual([ms for _, ms, _ in rows], sorted(t for t, _ in ordered))
                self.assertEqual([ms for k, ms, _ in rows if k == 9],
                                 [base * 2000 + i * 50 for i in range(160)])
                start = base * 375 // 4
                self.assertEqual([ms for k, ms, _ in rows if k == 8],
                                 [audio_time(start+i) for i in range(375)])

    def test_remux_copies_only_local_streams(self):
        with patch.object(mux.subprocess, "run", return_value=SimpleNamespace(stdout=b"result")) as run:
            for init, media in ((b"", b"m"), (b"i", b""), (bytes((1 << 20)+1), b"m"),
                                (b"i", bytes(1450001))):
                with self.assertRaises(ValueError):
                    mux.remux("ffmpeg", init, media)
            run.assert_not_called()
            self.assertEqual(mux.remux("ffmpeg", b"init", b"media"), b"result")
            run.assert_called_once()
            args = run.call_args.args[0]
            self.assertEqual(args[args.index("-protocol_whitelist")+1], "pipe")
            self.assertEqual(args[args.index("-c")+1], "copy")
            self.assertEqual(args[args.index("-i")+1], "pipe:0")
            self.assertEqual(args[-1], "pipe:1")
            self.assertEqual(run.call_args.kwargs["input"], b"initmedia")
            self.assertTrue(run.call_args.kwargs["check"])
            self.assertTrue(run.call_args.kwargs["close_fds"])


if __name__ == "__main__":
    unittest.main()
