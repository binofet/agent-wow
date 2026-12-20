"""Exercise the existing one-shot terminal with and without both limits."""
import fcntl
import hashlib
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

from partyline import mux, sender, terminal
from test_partyline import Clock, SLATE, secret


class Connect(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.session = self.root/"fresh"
        self.session.mkdir(mode=0o700)
        self.stop = self.root/"operator-stop"
        self.marker = self.session/"sender.started"
        self.clock = Clock()
        self.permitted = Mock(return_value=True)
        self.key = secret()
        self.read = Mock(return_value=self.key)
        self.sink = Mock()
        self.attempts = []

        def put(raw, *, begin=None, resume=None):
            if begin is not None and not begin():
                return False
            self.attempts.append(raw)
            return True

        def window(*args, **kwargs):
            self.window = sender.Window(*args, **kwargs, clock=self.clock, wall=self.clock,
                                        sleep=self.clock.sleep)
            return self.window

        def send(*args, **kwargs):
            sender.broadcast(*args, **kwargs, connect=self.sink)

        self.sink.return_value.put.side_effect = put
        for change in (patch.object(mux, "STANDBY_SHA", hashlib.sha256(SLATE).hexdigest()),
                       patch.object(terminal, "secure_process"),
                       patch.object(terminal, "Window", window),
                       patch.object(terminal, "open", create=True),
                       patch.object(terminal, "read_key", self.read),
                       patch.object(terminal, "broadcast", send)):
            change.start()
            self.addCleanup(change.stop)

    def launch(self, until=None, allowance=None, ongoing=True):
        return terminal.run(self.root, self.session.name, until, allowance, self.permitted,
                            SLATE, None, Mock(), stops=[self.stop], youtube_ongoing=ongoing)

    def test_legacy_and_mixed_modes_cannot_remove_limits(self):
        for args in [(None, None, False), (5, None, False), (None, 50, False), (0, 50, False),
                     (5, 0, False), (5, None, True), (None, 50, True), (5, 50, True), (None, None, 1)]:
            with self.subTest(args=args), self.assertRaises(ValueError):
                self.launch(*args)
        with self.assertRaises(ValueError):
            sender.Window(None, None, lambda: True)
        with self.assertRaises(ValueError):
            sender.Window(None, None, None, youtube_ongoing=True)
        self.assertFalse(self.marker.exists())
        self.read.assert_not_called()
        self.sink.assert_not_called()

    def test_existing_cap_still_prevents_header_and_preserves_marker(self):
        self.assertEqual(self.launch(30, 65536, False), 65536)
        self.assertEqual(self.marker.read_text().split()[1:], ["30", "65536"])
        self.assertEqual(self.window.remaining, 0)
        self.sink.assert_called_once()
        self.assertEqual(self.attempts, [])

    def test_meter_has_no_sentinel_and_revocation_latches(self):
        window = sender.Window(None, None, self.permitted, clock=self.clock, wall=self.clock,
                               youtube_ongoing=True)
        self.assertEqual((window.until, window.deadline, window.remaining), (None, None, None))
        self.clock.now = 10**10
        window.check(2**65)
        window.check(13)
        for allowed in (False, True):
            self.permitted.return_value = allowed
            with self.assertRaises(sender.Ended):
                window.check(20)
        self.assertEqual(window.attempted, 2**65+13)

    def test_existing_stops_permission_and_exclusive_ownership_precede_prompt(self):
        for stop in (self.stop, self.root/"STOP", self.session/"STOP"):
            stop.touch()
            with self.assertRaises(sender.Ended):
                self.launch()
            stop.unlink()
        self.permitted.return_value = False
        with self.assertRaises(sender.Ended):
            self.launch()
        self.permitted.return_value = True
        fd = os.open(self.root, os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                self.launch()
        finally:
            os.close(fd)
        self.read.assert_not_called()
        self.sink.assert_not_called()
        self.assertFalse(self.marker.exists())

    def test_standby_first_and_stop_preserve_the_existing_one_use_boundary(self):
        (self.root/"STANDBY").touch()
        self.permitted.side_effect = lambda: self.clock() < 2
        cost = self.launch()
        self.read.assert_called_once()
        self.sink.assert_called_once()
        self.assertFalse(any(self.key))
        self.assertEqual(self.marker.read_text().split()[1:], ["youtube-ongoing"])
        slate = mux.Splicer(SLATE)
        self.assertEqual(self.attempts, [slate.header] + [raw for _, raw in slate.packets(slate.loop[0], 0)])
        self.assertEqual(cost, 65536 + sum(map(len, self.attempts)))
        self.permitted.side_effect = None
        with self.assertRaises(FileExistsError):
            self.launch()
        self.read.assert_called_once()
        self.sink.assert_called_once()

    def test_failed_connection_and_write_count_once_each(self):
        link = self.sink.return_value
        self.sink.side_effect = [ConnectionResetError, link]

        def fail(raw, *, begin=None, **kwargs):
            if begin is not None:
                self.assertTrue(begin())
            self.attempts.append(raw)
            self.stop.touch()
            raise BrokenPipeError

        link.put.side_effect = fail
        cost = self.launch()
        self.assertEqual(self.sink.call_count, 2)
        self.assertEqual(self.attempts, [mux.Splicer(SLATE).header])
        self.assertEqual(cost, 2*65536 + len(self.attempts[0]))
        link.close.assert_called_once()

    def test_rollover_preserves_session_and_accounting(self):
        self.permitted.side_effect = lambda: self.clock() < 7
        with patch.object(sender, "_FLV_CLOCK_MS", 6296):
            cost = self.launch()
        self.read.assert_called_once()
        self.assertEqual(self.sink.call_count, 2)
        self.assertEqual(self.sink.return_value.close.call_count, 2)
        self.assertEqual(self.attempts.count(mux.Splicer(SLATE).header), 2)
        self.assertEqual(cost, 2*65536 + sum(map(len, self.attempts)))


if __name__ == "__main__":
    unittest.main()
