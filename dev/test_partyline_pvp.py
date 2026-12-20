"""Synthetic pairs only. No terminal, provider, capture or actual take."""
import hashlib
import io
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest
from unittest.mock import patch

from partyline import mux, pvp, sender
from test_partyline import SLATE, PROGRAM


class Pairs(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve() / "PVP" / "approved"
        self.root.mkdir(parents=True, mode=0o700)
        s = self.root.stat()
        self.now = int(time.time())
        self.origin = self.now - 40
        self.until = self.now + 40
        self.args = (self.root, (s.st_dev, s.st_ino), self.root.name, self.origin, self.until)
        self.media = b"closed input"
        self.info = dict(source="PVP", take="approved", live=True, recorded=False, gameAudio=True,
                         privacyCleared=True, durationMs=2000, audio="game-only stereo 48000 Hz PCM",
                         content="Warsong camera", sha256=hashlib.sha256(self.media).hexdigest())
        for n in range(6):
            start = self.origin + n*2
            self.save(n, "mkv", self.media)
            self.save(n, "json", json.dumps(dict(self.info, sequence=n, startUtc=pvp._utc(start),
                                                 endUtc=pvp._utc(start+2))).encode())

    def save(self, n, extension, data):
        path = self.root / f"{n:06d}.{extension}"
        path.write_bytes(data)
        path.chmod(0o600)
        return path

    def test_isolated_reader_requires_both_stamps_and_two_current_blocks(self):
        # Substitute just the codec in a disposable adapter. The reader
        # worker, verified record format and feed are production code.
        adapter = self.root.parent / "fixture.py"
        args = (str(self.root), *self.args[1:])
        adapter.write_text("from partyline import pvp\n"
                           f"pvp.time.time = lambda: {self.now}\n"
                           f"pvp.encode = lambda raw: {PROGRAM!r}\n"
                           f"def stream(): pvp.serve(*{args!r})\n")
        digest = hashlib.sha256(adapter.read_bytes()).hexdigest()
        reader = pvp.Reader(adapter, digest, until=self.until)
        with patch.object(mux, "STANDBY_SHA", hashlib.sha256(SLATE).hexdigest()):
            feed = sender.Feed(mux.Splicer(SLATE), wall=lambda: self.now)
        stream = reader()
        try:
            for n in (3, 4):
                item = next(stream)
                start = self.origin + 2*n
                self.assertEqual(item, pvp.Shot(n, start+2, PROGRAM, start, self.until))
                feed.offer(item, feed.epoch)
                if n == 3:
                    self.assertIsNone(feed.select())
            selected = feed.select()
            self.assertEqual(selected.item.sequence, 3)
            feed.withdraw()
            self.assertFalse(feed.still_current(selected))
            self.assertIsNone(feed.select())
        finally:
            stream.close()
        with patch.object(pvp.time, "time", return_value=self.until):
            with patch.object(pvp.release.subprocess, "Popen") as child:
                self.assertEqual(list(reader()), [])
                with patch.object(pvp.time, "time", return_value=self.now):
                    self.assertEqual(list(reader()), [])
                child.assert_not_called()

    def test_monotonic_stop_cuts_queued_shots_and_prevents_reopen(self):
        adapter = self.root / "fixture.py"
        adapter.touch()
        with patch.object(pvp.time, "time", return_value=self.now), \
                patch.object(sender, "boot", return_value=100) as clock:
            reader = pvp.Reader(adapter, "unused", until=self.until)
            blocks = [sender.Verified(n, self.now-34+2*n, PROGRAM, self.now-36+2*n) for n in (1, 2)]
            with patch.object(pvp.release.Reader, "__call__", return_value=blocks) as start:
                first, second = list(reader())
                self.assertTrue(first.current(self.now))
                clock.return_value = 138
                self.assertTrue(second.current(self.now))
                clock.return_value += .001
                self.assertFalse(first.current(self.now))
                self.assertFalse(second.current(self.now))
                self.assertEqual(list(reader()), [])
                start.assert_called_once()

    def test_duplicate_clearance_is_rejected_before_decode(self):
        manifest = self.root / "000003.json"
        manifest.write_bytes(b'{"privacyCleared":false,' + manifest.read_bytes()[1:])
        with patch.object(pvp.time, "time", return_value=self.now), patch.object(pvp, "encode") as codec:
            with self.assertRaises(ValueError):
                pvp.prepare(*self.args, 3)
            codec.assert_not_called()

    def test_explicit_ongoing_idle_contract_does_not_relax_the_original_reader(self):
        args = (*self.args[:-1], "owner-stop", 2)
        original = json.loads((self.root / "000002.json").read_bytes())
        row = dict(original, panel="none", content="PvP camera", gameAudio=False,
                   audioSource="muted", audio="muted stereo 48000 Hz PCM",
                   sceneCovered=True, until="owner-stop")
        self.save(2, "json", json.dumps(row).encode())
        with patch.object(pvp.time, "time", return_value=self.now), patch.object(pvp, "encode", return_value=PROGRAM) as codec:
            self.assertEqual(pvp.prepare(*args, lane="PVP").flv, PROGRAM)
            codec.assert_called_once_with(self.media, covered=True, muted=True)
            codec.reset_mock()
            with self.assertRaises(ValueError):
                pvp.prepare(*args)
            with self.assertRaises(ValueError):
                pvp.prepare(*self.args, 2, lane="PVP")
            for change in (dict(sceneCovered=1), dict(until=self.until), dict(privacyCleared=False),
                           dict(panel="WORLD"), dict(audioSource="PVP"), dict(gameAudio=True),
                           dict(audio=original["audio"]), dict(content="Warsong camera")):
                self.save(2, "json", json.dumps(dict(row, **change)).encode())
                with self.subTest(change=change), self.assertRaises(ValueError):
                    pvp.prepare(*args, lane="PVP")
            self.save(2, "json", json.dumps(dict(original, panel="PVP", audioSource="PVP")).encode())
            with self.assertRaises(ValueError):
                pvp.prepare(*args, lane="PVP")
            codec.assert_not_called()

    def test_lost_privacy_or_replaced_pair_withholds_both_tracks(self):
        media = self.root / "000003.mkv"
        manifest = self.root / "000003.json"
        def replace(path):
            copy = self.root / "replacement"
            copy.write_bytes(path.read_bytes())
            copy.chmod(0o600)
            copy.replace(path)

        for change in (media.unlink, lambda: media.chmod(0o644), lambda: self.root.chmod(0o755),
                       lambda: replace(media), lambda: replace(manifest), lambda: media.write_bytes(b"changed"),
                       lambda: manifest.chmod(0o644)):
            with self.subTest(change=change):
                def during(raw):
                    change()
                    return PROGRAM
                self.root.chmod(0o700)
                self.save(3, "mkv", self.media)
                manifest.chmod(0o600)
                out = io.BytesIO()
                with patch.object(pvp.time, "time", return_value=self.now), \
                        patch.object(pvp, "encode", side_effect=during), patch.object(pvp.sys, "stdout") as stdout:
                    stdout.buffer = out
                    with self.assertRaises((OSError, ValueError)):
                        pvp.serve(*self.args)
                self.assertEqual(out.getvalue(), b"")

    def test_delay_age_and_independent_source_stop(self):
        item = pvp.Shot(1, 102, PROGRAM, 100, 300)
        self.assertFalse(item.current(131.999))
        self.assertTrue(item.current(132))
        self.assertTrue(item.current(169.999))
        self.assertFalse(item.current(170))
        item = pvp.Shot(1, 102, PROGRAM, 100, 150)
        self.assertTrue(item.current(148))
        self.assertFalse(item.current(148.001))
        with patch.object(pvp.time, "time", side_effect=[self.now, self.until]), \
                patch.object(pvp, "encode", return_value=PROGRAM):
            with self.assertRaises(ValueError):
                pvp.prepare(*self.args, 2)

    def test_withdraw_wrong_take_unsafe_unsealed_or_missing_pair(self):
        original = json.loads((self.root / "000002.json").read_bytes())
        with patch.object(pvp.time, "time", return_value=self.now), patch.object(pvp, "encode") as codec:
            for key, value in (("recorded", True), ("live", False), ("privacyCleared", 1),
                               ("gameAudio", False), ("source", "other"), ("take", "withheld"),
                               ("sequence", 3), ("durationMs", 1999), ("startUtc", "bad"),
                               ("endUtc", original["startUtc"]), ("sha256", "0"*64)):
                with self.subTest(key=key), self.assertRaises(ValueError):
                    self.save(2, "json", json.dumps({**original, key: value}).encode())
                    pvp.prepare(*self.args, 2)
            self.save(2, "json", json.dumps(original).encode())
            for n in (0, 5, 6):
                with self.assertRaises((ValueError, FileNotFoundError)):
                    pvp.prepare(*self.args, n)
            with self.assertRaises(ValueError):
                pvp.prepare(self.root, (0, 0), *self.args[2:], 2)
            media = self.root / "000002.mkv"
            media.chmod(0o644)
            with self.assertRaises(ValueError):
                pvp.prepare(*self.args, 2)
            media.unlink()
            media.symlink_to(self.root / "000003.mkv")
            with self.assertRaises(OSError):
                pvp.prepare(*self.args, 2)
            codec.assert_not_called()

    def test_change_during_verification_does_not_emit_either_track(self):
        def changed(_):
            self.save(3, "json", b"{}")
            return PROGRAM
        out = io.BytesIO()
        with patch.object(pvp.time, "time", return_value=self.now), \
                patch.object(pvp, "encode", side_effect=changed), \
                patch.object(pvp.sys, "stdout") as stdout:
            stdout.buffer = out
            with self.assertRaises(ValueError):
                pvp.serve(*self.args)
        self.assertEqual(out.getvalue(), b"")


@unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
class Codec(unittest.TestCase):
    def pair(self, video, audio, *options):
        return subprocess.run([
            "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", video + "=s=1280x720:r=30",
            "-f", "lavfi", "-i", audio, "-t", "2", "-c:v", "libx264", "-preset", "ultrafast",
            "-threads", "3", "-pix_fmt", "yuv420p", *options, "-c:a", "pcm_s16le", "-ac", "2", "-ar", "48000",
            "-f", "matroska", "pipe:1"
        ], stdout=subprocess.PIPE, check=True).stdout

    def test_textured_freeze_with_audio_fails_before_lossy_conversion(self):
        raw = self.pair("testsrc2", "sine=sample_rate=48000", "-vf", "loop=loop=-1:size=1:start=0",
                        "-qp", "0")
        with self.assertRaises(ValueError):
            pvp._probe(raw)

    def test_mono_program_frozen_video_and_mute(self):
        tone = "sine=sample_rate=48000"
        raw = pvp.encode(self.pair("testsrc2", tone))
        config, frames, audio = mux.parse(raw, 1)
        self.assertEqual(config[mux.AUDIO], bytes.fromhex("af00118856e500"))
        self.assertEqual((len(frames), len(audio)), (40, 94))
        for video, sound in [("color", tone), ("testsrc2", "anullsrc=r=48000")]:
            with self.subTest(video=video), self.assertRaises(ValueError):
                pvp.encode(self.pair(video, sound))


if __name__ == "__main__":
    unittest.main()
