"""Exercise the input adapter, process isolation, and one-shot terminal handoff."""
import hashlib
import io
import os
from pathlib import Path
import tempfile
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from partyline import release, sender, terminal
from test_partyline import SLATE, PROGRAM


PREFIX = "/live/runs/test/generations/mock/views/program/"


class Release(unittest.TestCase):
    def setUp(self):
        self.keys = ["camera-a", "camera-a"]
        self.stamp = time.time()-37
        self.body = b"approved"
        self.rows = [dict(frame=80+i, chosen="camera-a", bindings=dict(a="body"),
                          time=self.stamp+i*.05, generation=4, testSignal=None) for i in (0, 20)]
        self.init = b"init"
        self.source = SimpleNamespace(folder=PREFIX, init=self.init,
            seal=hashlib.sha256(self.init).hexdigest(), mix=dict(generation=4, bindings=dict(a="body")),
            poll=Mock(side_effect=[[(2, self.keys, self.body)], EOFError]))
        self.hashes = {hashlib.sha256(self.body).hexdigest(): 2}
        self.pipe = io.BytesIO()

    def run_once(self, permitted=True):
        with patch.object(release, "remux", return_value=PROGRAM):
            release.forward(self.source, PREFIX, {"camera-a"}, lambda: (self.hashes, {2: self.rows}),
                            lambda: permitted, "/dev/null", pipe=self.pipe)

    def read_record(self, payload, **options):
        with tempfile.TemporaryDirectory() as tmp:
            adapter = Path(tmp)/"adapter.py"
            adapter.write_text("import sys\ndef stream():\n    sys.stdout.buffer.write("
                               + repr(payload) + ")\n")
            reader = release.Reader(adapter, hashlib.sha256(adapter.read_bytes()).hexdigest(), **options)
            data = reader()
            item = next(data)
            with self.assertRaises(EOFError):
                next(data)
            reader.cancel()
            return item

    def test_verified_bytes_through_isolated_reader(self):
        self.rows[1]["time"] += .25
        with self.assertRaises(EOFError):
            self.run_once()
        record = self.pipe.getvalue()
        item = self.read_record(record)
        self.assertEqual(item, sender.Verified(2, self.stamp+2.25, PROGRAM, self.stamp))
        feed = sender.Feed(Mock(), wall=lambda: self.stamp+70)
        with self.assertRaises(ValueError):
            feed.offer(item, feed.epoch)
        # A modified oldest timestamp must fail the payload check.
        changed = bytearray(record)
        changed[release._RECORD.size] ^= 1
        with self.assertRaises(ValueError):
            self.read_record(bytes(changed))

    def test_legacy_record_requires_known_end_stamped_adapter(self):
        # The former forward() put the FIRST cut in this exact layout.
        # At +30.25s the final frame is still too young, even if primed.
        self.stamp = time.time() - 30.25
        record = release._RECORD.pack(2, self.stamp, len(PROGRAM), hashlib.sha256(PROGRAM).digest())
        with self.assertRaises(ValueError):
            self.read_record(record + PROGRAM)
        item = self.read_record(record + PROGRAM, legacy_end_stamped=True)
        self.assertEqual(item, sender.Verified(2, self.stamp, PROGRAM))
        self.assertTrue(item.current(self.stamp+67.99))
        self.assertFalse(item.current(self.stamp+68))

    def test_camera_mute_requires_a_valid_digest_covered_flag_and_both_stamps(self):
        def record(marker, *, oldest=True):
            flags = release._HAS_MUTE
            payload = marker + PROGRAM
            if oldest:
                flags |= release._HAS_OLDEST
                payload = release._OLDEST.pack(self.stamp) + payload
            return release._RECORD.pack(2, self.stamp + 2, len(PROGRAM) | flags,
                                        hashlib.sha256(payload).digest()) + payload

        data = record(b"\x01")
        self.assertIs(self.read_record(data).muted, True)
        self.assertIs(self.read_record(record(b"\x00")).muted, False)
        changed = bytearray(data)
        changed[release._RECORD.size + release._OLDEST.size] = 0
        for invalid in (bytes(changed), record(b"\x02"), record(b"\x01", oldest=False)):
            with self.assertRaises(ValueError):
                self.read_record(invalid, legacy_end_stamped=True)

    def test_delay_starts_at_gop_end_and_covers_late_cuts(self):
        for now, extra, accepted in ((31.99, 0, False), (32, 0, True),
                                     (32, .25, False), (32.25, .25, True)):
            with self.subTest(now=now, extra=extra):
                self.setUp()
                self.rows[1]["time"] += extra
                with patch.object(release.time, "time", return_value=self.stamp + now):
                    with self.assertRaises(EOFError if accepted else ValueError):
                        self.run_once()
                self.assertEqual(bool(self.pipe.getvalue()), accepted)

    def test_withholds_unapproved_data(self):
        for issue in ("test", "stale", "bindings", "generation", "hash", "folder", "init",
                      "other", "confirm", "missing"):
            with self.subTest(issue=issue):
                self.setUp()
                if issue == "test":
                    self.rows[1]["testSignal"] = {}
                elif issue == "stale":
                    self.rows[0]["time"] -= 90
                elif issue == "bindings":
                    self.rows[1]["bindings"] = {}
                elif issue == "generation":
                    self.rows[1]["generation"] -= 1
                elif issue == "hash":
                    self.hashes.clear()
                elif issue == "folder":
                    self.source.folder = "/wrong/"
                elif issue == "init":
                    self.source.init = b"changed"
                elif issue == "other":
                    self.keys[0] = "unauthorized"
                elif issue == "missing":
                    self.rows.pop(0)
                with self.assertRaises((ValueError, KeyError)):
                    self.run_once(permitted=issue != "confirm")
                self.assertFalse(self.pipe.getvalue())


class Terminal(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.session = self.root/"one"
        self.session.mkdir(mode=0o700)
        self.key = bytearray(b"local_synthetic_key")
        for name, value in (("secure_process", Mock()), ("read_key", Mock(return_value=self.key)),
                            ("Splicer", Mock()), ("broadcast", Mock())):
            fake = patch.object(terminal, name, value)
            fake.start()
            self.addCleanup(fake.stop)
        tty = patch.object(terminal, "open", create=True)
        tty.start()
        self.addCleanup(tty.stop)

    def launch(self):
        return terminal.run(self.root, self.session.name, time.time()+60, 1_000_000, lambda: True,
                            SLATE, None, Mock())

    def test_standby_and_terminal_stop_are_distinct(self):
        def send(key, standby, reader, window, event, *, hold):
            self.assertFalse(hold())
            slate = self.session/"STANDBY"
            slate.touch()
            self.assertTrue(hold())
            window.check(500)
            slate.unlink()
            self.assertFalse(hold())
            (self.root/"STOP").touch()
            with self.assertRaises(sender.Ended):
                window.check()
        terminal.broadcast.side_effect = send
        self.assertEqual(self.launch(), 500)
        self.assertFalse(any(self.key))

    def test_one_prompt_even_if_calling_twice(self):
        self.launch()
        with self.assertRaises(FileExistsError):
            self.launch()
        terminal.read_key.assert_called_once()
        self.assertNotIn("synthetic", (self.session/"sender.started").read_text())

    def test_no_prompt_after_stop(self):
        (self.session/"STOP").touch()
        with self.assertRaises(sender.Ended):
            self.launch()
        terminal.read_key.assert_not_called()


if __name__ == "__main__":
    unittest.main()
