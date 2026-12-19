"""Synthetic pre-encode pictures, cut records and A/V. No source or output service."""
from array import array
from dataclasses import replace
import hashlib
import math
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

from partyline import mux, panels, sender

try:
    import cairo
except ImportError:
    cairo = None


CUT = panels.WarsongCut("a", "c"*64, 2, 17, 100., 102.)


def record(cut=CUT, frame=0):
    key = cut.camera
    return dict(chosen=key, audioSource=key, lane="pvp", available=[key],
                generation=cut.generation, bindings={key: cut.binding},
                frames={key: [cut.sequence, 0, None]}, testSignal=None, recoverySignal=None,
                shots={key: [cut.sequence, frame, 1.]}, time=cut.start+frame*.05)


class Bindings(unittest.TestCase):
    def test_match_only_the_selected_shot(self):
        row = record()
        self.assertTrue(CUT.matches(row))
        self.assertTrue(CUT.matches(dict(row, time=101.999)))
        for missing in row:
            with self.subTest(missing=missing):
                self.assertFalse(CUT.matches({k: v for k, v in row.items() if k != missing}))
        for change in (dict(chosen="b"), dict(audioSource="b"), dict(available=[]),
                       dict(available="a"), dict(generation=3), dict(bindings={"a": "e"*64}), dict(testSignal={}),
                       dict(recoverySignal={}), dict(time=99.999), dict(time=102.),
                       dict(time=float("nan")), dict(time=True), dict(lane="world"),
                       dict(lane="west"), dict(frames={"a": [16, 0, None]}),
                       dict(frames={"a": [17, 0, "lost"]})):
            with self.subTest(change=change):
                self.assertFalse(CUT.matches(dict(row, **change)))
        for shot in (None, [], [18, 0, 1], [17, True, 1], [17, 0, -1], [17, 0, 4.7]):
            with self.subTest(shot=shot):
                self.assertFalse(CUT.matches(dict(row, shots={"a": shot})))

    def test_offline_studio_boundaries(self):
        original = object()
        studio = SimpleNamespace(index=0, panels=original, overlay=object(),
                                 draw=Mock(return_value=(b"video", b"pcm")), info=record())
        encoder = Mock()
        with self.assertRaises(ValueError):
            panels.compose_block(studio, encoder, lambda: CUT)
        studio.overlay, studio.index = None, 1
        with self.assertRaises(ValueError):
            panels.compose_block(studio, encoder, lambda: CUT)
        encoder.add.assert_not_called()
        studio.index = 0
        encoder.add.side_effect = TimeoutError
        with self.assertRaises(TimeoutError):
            panels.compose_block(studio, encoder, lambda: CUT)
        encoder.add.assert_called_once_with(b"video", b"pcm")
        self.assertIs(studio.panels, original)

    def test_bad_clearance(self):
        for change in (dict(camera=""), dict(binding=""), dict(generation=False),
                       dict(sequence=0), dict(start=102), dict(end=103),
                       dict(start=float("nan")), dict(end=float("inf"))):
            with self.subTest(change=change), self.assertRaises(ValueError):
                replace(CUT, **change)


@unittest.skipUnless(cairo, "studio requires Pycairo")
class Pictures(unittest.TestCase):
    def test_reused_surface_and_untrusted_fields(self):
        src = cairo.ImageSurface(cairo.FORMAT_ARGB32, 1280, 720)
        out = cairo.ImageSurface(cairo.FORMAT_RGB24, 1280, 720)
        c = cairo.Context(src)
        c.set_source_rgb(.5, .3, .2)
        c.paint()
        current = CUT
        panel = panels.WarsongPanel(lambda: current)

        def render(row, score=None):
            self.assertTrue(panel.paint(cairo, out, src, row, None, score, None))
            return bytes(out.get_data())

        plain = bytes(src.get_data())
        marked = render(record())
        self.assertNotEqual(plain, marked)
        for data in (None, [0, 0], [3, 1], {"name": "PRIVATE", "flag": "PRIVATE", "at": 104}):
            self.assertEqual(render(dict(record(), match=data, caption="PRIVATE"), data), marked)
        for row in (record(replace(CUT, camera="b")), dict(record(), time=102.),
                    dict(record(), recoverySignal={}), dict(record(), lane="world")):
            self.assertEqual(render(row), plain)
        current = None
        self.assertEqual(render(record()), plain)
        current = replace(CUT, camera="b", binding="b"*64)
        self.assertEqual(render(record()), plain)
        self.assertEqual(render(record(current)), marked)


class Studio:
    """Moving picture with a synchronous 150 ms center flash and 1 kHz sound."""
    tone = array("h", (round(8192*math.sin(i*math.tau/24)) for i in range(1200))).tobytes()

    def __init__(self):
        self.index = 0
        self.panels = self.overlay = None
        self.out = cairo.ImageSurface(cairo.FORMAT_RGB24, 1280, 720)
        self.source = cairo.ImageSurface(cairo.FORMAT_ARGB32, 1280, 720)

    @classmethod
    def audio(cls, index):
        return cls.tone if index < 200 and 10 <= index % 40 < 13 else bytes(2400)

    def draw(self):
        n, frame = divmod(self.index, 40)
        key = "a" if self.index < 100 else "b"
        shot = replace(CUT, camera=key, sequence=17+n, binding=key*64,
                       start=100.+n*2, end=102.+n*2)
        self.info = record(shot, frame)
        # The camera changes halfway through block two. Its independent
        # clearance only arrives for the *next* block.
        self.current = replace(shot, camera="a") if n == 2 else shot
        c = cairo.Context(self.source)
        c.set_source_rgb(*((.3, .5, .6) if key == "a" else (.6, .5, .3)))
        c.paint()
        if n < 5:
            c.set_source_rgb(.1, .15, .25)
            c.rectangle(frame*30, 200, 60, 120)
            c.fill()
            if 10 <= frame < 13:
                c.set_source_rgb(1, 1, 1)
                c.rectangle(580, 300, 120, 120)
                c.fill()
        else:
            self.current = None
            self.info["recoverySignal"] = {}
        if not self.panels.paint(cairo, self.out, self.source, self.info, None, None, None):
            raise AssertionError("would fall through to the camera name")
        self.out.flush()
        self.index += 1
        return self.out.get_data(), self.audio(self.index-1)


@unittest.skipUnless(cairo and shutil.which("ffmpeg"), "requires studio Pycairo and FFmpeg")
class Composition(unittest.TestCase):
    def encode(self, folder):
        studio = Studio()
        # Supply the deterministic PCM track up front and verify every paired
        # chunk at the encoder input. Only the picture goes through Cairo.
        sound = b"".join(studio.audio(i) for i in range(360))
        (folder/"fixture.pcm").write_bytes(sound)
        args = ("-nostdin -v error -n -filter_threads 2 -f rawvideo -pix_fmt bgra -s 1280x720 "
                "-r 20 -i pipe:0 -f s16le -ar 24000 -ac 1 -i fixture.pcm -map_metadata -1 "
                "-map 0:v:0 -map 1:a:0 -c:v libx264 -preset superfast -tune zerolatency "
                "-threads 3 -crf 21 -maxrate 1350k -bufsize 1500k -pix_fmt yuv420p "
                "-profile:v main -level:v 3.1 -g 40 -sc_threshold 0 -flags +cgop "
                "-c:a aac -b:a 96k -ar 48000 -f hls -hls_segment_type fmp4 "
                "-hls_fmp4_init_filename init.mp4 -hls_time 2 -hls_list_size 0 "
                "-hls_flags independent_segments -hls_segment_filename %d.m4s index.m3u8")
        with subprocess.Popen(["ffmpeg", *args.split()], stdin=subprocess.PIPE, cwd=folder) as proc:
            class Encoder:
                def add(self, picture, pcm):
                    lo = (studio.index-1)*2400
                    if pcm != sound[lo:lo+2400]:
                        raise AssertionError("changed audio")
                    proc.stdin.write(picture)

            for n in range(9):
                rows = panels.compose_block(studio, Encoder(), lambda: studio.current)
                self.assertIsNone(studio.panels)
                self.assertEqual([r["frame"] for r in rows], list(range(40*n, 40*n+40)))
                self.assertEqual([r["time"] for r in rows], [100.+2*n+i*.05 for i in range(40)])
            proc.stdin.close()
            self.assertEqual(proc.wait(timeout=15), 0)

        init = (folder/"init.mp4").read_bytes()
        media = [(folder/f"{n}.m4s").read_bytes() for n in range(9)]
        slate = mux.remux("ffmpeg", init, b"".join(media[5:]))
        with patch.object(mux, "STANDBY_SHA", hashlib.sha256(slate).hexdigest()):
            splice = mux.Splicer(slate)
        return splice, [mux.remux("ffmpeg", init, part) for part in media[:5]]

    def test_decoded_cuts_and_recovery(self):
        with tempfile.TemporaryDirectory() as tmp:
            splice, clips = self.encode(Path(tmp))
        now = 136.
        feed = sender.Feed(splice, clock=lambda: now, wall=lambda: now)
        with self.assertRaises(ValueError):
            feed.offer(sender.Verified(1, now-29.999, clips[1]), feed.epoch)
        with self.assertRaises(ValueError):
            feed.offer(sender.Verified(1, now-70, clips[1]), feed.epoch)
        raw = bytearray(splice.header)
        # Lose the feed, re-prime on two fresh GOPs and finish on standby.
        for pos, offer, expect in ((0, 1, False), (1, 2, True), (2, None, True),
                                   (3, None, False), (4, 3, False), (5, 4, True),
                                   (6, None, True), (7, None, False)):
            now = 136.+2*pos
            if pos in (3, 7):
                feed.withdraw()
            if offer:
                feed.offer(sender.Verified(offer, 102.+2*offer, clips[offer]), feed.epoch)
            block = feed.take()
            self.assertEqual(block is not None, expect)
            for _, packet in splice.packets(block or splice.loop[pos % 4], pos):
                raw.extend(packet)
        _, video, audio = mux.parse(raw, 8)
        self.assertEqual((len(video), len(audio)), (320, 750))

        def decode(*args):
            return subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-xerror",
                                   "-protocol_whitelist", "pipe", "-f", "flv", "-i", "pipe:0",
                                   *args, "pipe:1"], input=raw, stdout=subprocess.PIPE,
                                  check=True, timeout=15).stdout

        gray = decode("-an", "-vf", "scale=320:180", "-pix_fmt", "gray", "-f", "rawvideo")
        pcm = array("h", decode("-vn", "-f", "s16le"))
        self.assertEqual(len(gray), 320*320*180)
        self.assertEqual(len(pcm), 16*48000)
        for i in range(320):
            start = i*320*180
            title = [gray[start+y*320+14:start+y*320+89] for y in range(20, 29)]
            self.assertEqual(max(map(max, title)) > 205, 40 <= i < 100 or 200 <= i < 280, i)
        for pos in range(8):
            samples = pcm[pos*96000:(pos+1)*96000]
            if pos in (0, 3, 4, 7):
                self.assertFalse(any(samples))
            else:
                flash = next(i for i in range(40) if gray[((pos*40+i)*180+90)*320+160] > 220)
                tone = next(i for i, s in enumerate(samples) if abs(s) > 2500)
                self.assertLessEqual(abs(tone/48000-flash/20), .1)


if __name__ == "__main__":
    unittest.main()
