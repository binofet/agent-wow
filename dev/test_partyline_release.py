"""Exercise the input adapter, process isolation, and one-shot terminal handoff."""
from contextlib import contextmanager, redirect_stderr, redirect_stdout
import fcntl
from functools import partial
import hashlib
import io
import json
import os
from pathlib import Path
import pty
import runpy
import select
import signal
import subprocess
import sys
import tempfile
import termios
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from partyline import link, mux, release, sender, terminal, youtube
from test_partyline import Clock, memory_sink, SLATE, PROGRAM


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


class YouTube(unittest.TestCase):
    """Run the entry point on a private PTY. No real controls, keys or transport."""
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name).resolve()
        self.owner = self.home/".config"/"partyline"
        self.owner.mkdir(parents=True, mode=0o700)
        self.root = self.home/"publisher"
        self.session = self.root/"youtube-synthetic"
        self.root.mkdir(mode=0o700)
        self.session.mkdir(mode=0o700)
        self.approval = self.owner/"youtube.json"
        self.marker = self.session/"sender.started"
        self.stop = self.home/"operator-stop"
        self.clock = Clock()
        self.clock.now = 200
        self.output = io.StringIO()
        self.sink = memory_sink()
        self.master, self.slave = pty.openpty()
        self.addCleanup(os.close, self.master)
        self.addCleanup(os.close, self.slave)
        self.settings = termios.tcgetattr(self.slave)
        self.tty = Mock(side_effect=lambda *a, **k: os.fdopen(os.dup(self.slave), "r+b", 0))
        self.key = b"offline_synthetic_entry"
        self.ready = threading.Event()
        self.prompt = b""
        self.write(self.session/"standby.flv", SLATE)
        # Pin a disposable adapter with two real, end-stamped pipe records.
        records = bytearray()
        for n in (1, 2):
            start = 160 + 2*n
            data = release._OLDEST.pack(start) + PROGRAM
            records += release._RECORD.pack(n, start+2, len(PROGRAM) | release._HAS_OLDEST,
                                            hashlib.sha256(data).digest()) + data
        source = ("import sys, time\ndef stream():\n    sys.stdout.buffer.write("
                  + repr(bytes(records)) + ")\n    sys.stdout.buffer.flush()\n    time.sleep(10)\n")
        self.write(self.session/"reader.py", source.encode())
        self.grant = dict(action="partyline-youtube-ongoing-v1", root=str(self.root),
                          session=self.session.name, start_before=205, stops=[str(self.stop)],
                          reader_sha256=hashlib.sha256(source.encode()).hexdigest())
        self.authorize()
        offer = sender.Feed.offer

        def observe(feed, item, epoch):
            offer(feed, item, epoch)
            if feed.ready():
                self.ready.set()

        def advance(delta):
            self.assertTrue(self.ready.wait(4), "synthetic reader did not prime")
            self.clock.sleep(delta)

        for change in (
                patch.object(youtube.pwd, "getpwuid", return_value=SimpleNamespace(pw_dir=str(self.home))),
                patch.object(mux, "STANDBY_SHA", hashlib.sha256(SLATE).hexdigest()),
                patch.object(terminal, "open", self.tty, create=True),
                patch.object(terminal, "secure_process"),
                patch.object(terminal, "Window", partial(sender.Window, clock=self.clock,
                                                         wall=self.clock, sleep=advance)),
                patch.object(sender.Feed, "offer", observe),
                patch.object(link.Link, "__init__", side_effect=AssertionError("real output forbidden")),
                patch.object(terminal, "broadcast", partial(sender.broadcast, connect=self.sink))):
            change.start()
            self.addCleanup(change.stop)

    def write(self, path, data):
        path.write_bytes(data)
        path.chmod(0o600)

    def authorize(self, **changes):
        self.write(self.approval, json.dumps({**self.grant, **changes}).encode())

    def invoke(self, *args):
        with patch.object(sys, "argv", [youtube.__file__, *args]), \
                redirect_stdout(self.output), redirect_stderr(self.output):
            return youtube.main()

    def enter(self, action=None):
        def supply(rx, tx, errors, timeout):
            self.assertTrue(self.marker.is_file())
            self.assertFalse(termios.tcgetattr(self.slave)[3] & (termios.ECHO | termios.ECHONL))
            self.assertTrue(select.select([self.master], [], [], 1)[0])
            self.prompt += os.read(self.master, 2048)
            if action:
                action()
                return [], [], []
            os.write(self.master, self.key + b"\n")
            return select.select(rx, tx, errors, timeout)

        with patch.object(terminal, "select", SimpleNamespace(select=supply)), \
                patch.object(sys, "argv", [youtube.__file__]), redirect_stdout(self.output), \
                redirect_stderr(self.output), self.assertRaises(SystemExit) as result:
            runpy.run_path(youtube.__file__, run_name="__main__")
        self.assertIn(b"hidden", self.prompt)
        self.assertEqual(termios.tcgetattr(self.slave), self.settings)
        self.assertFalse(select.select([self.master], [], [], 0)[0], "unexpected terminal echo")
        self.assertNotIn(self.key, self.output.getvalue().encode())
        self.assertFalse(any(self.key in p.read_bytes() for p in self.home.rglob("*") if p.is_file()))
        return result.exception.code

    def test_no_arguments_or_prompt_without_current_private_authority(self):
        self.assertEqual(self.invoke("unexpected"), 2)
        self.approval.unlink()
        self.assertEqual(self.invoke(), 1)
        for changes in (dict(start_before=200), dict(start_before=True), dict(action="legacy"),
                        dict(stops=["relative"]), dict(reader_sha256="0"*64),
                        dict(session="../old"), dict(allowance=None)):
            with self.subTest(changes=changes):
                self.authorize(**changes)
                self.assertEqual(self.invoke(), 1)
        self.authorize()
        self.approval.chmod(0o644)
        self.assertEqual(self.invoke(), 1)
        self.authorize()
        for control in (self.root/"STOP", self.session/"STOP", self.stop, self.root/"STANDBY"):
            control.touch()
            self.assertEqual(self.invoke(), 1)
            control.unlink()
        with self.root_lock():
            self.assertEqual(self.invoke(), 1)
        self.write(self.session/"standby.flv", b"unapproved")
        self.assertEqual(self.invoke(), 1)
        self.assertFalse(self.marker.exists())
        self.tty.assert_not_called()
        self.sink.assert_not_called()

    @contextmanager
    def root_lock(self):
        fd = os.open(self.root, os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            yield
        finally:
            os.close(fd)

    def test_no_prompt_without_two_current_blocks(self):
        self.ready.set()
        with patch.object(sender.Feed, "pump", return_value=None):
            self.assertEqual(self.invoke(), 1)
        self.assertGreaterEqual(self.clock(), self.grant["start_before"])
        self.tty.assert_not_called()
        self.sink.assert_not_called()
        self.assertFalse(self.marker.exists())

    def assert_no_late_prompt(self):
        # Abort on unexpected input wait so a regression cannot hang the test.
        with patch.object(terminal, "select", SimpleNamespace(select=Mock(side_effect=EOFError))):
            self.assertEqual(self.invoke(), 1)
        self.assertTrue(self.marker.is_file())
        self.assertFalse(select.select([self.master], [], [], 0)[0], "prompt was displayed")
        self.assertEqual(termios.tcgetattr(self.slave), self.settings)
        self.sink.assert_not_called()

    def interrupt_standby_check(self, action):
        clear = terminal._clear
        interrupt = Mock(side_effect=action)

        def checking(paths):
            result = clear(paths)
            if self.marker.exists() and paths[0].name == "STANDBY" and not interrupt.called:
                interrupt()
            return result

        with patch.object(terminal, "_clear", checking):
            self.assert_no_late_prompt()
        interrupt.assert_called_once()

    def test_stop_during_final_standby_read_suppresses_prompt(self):
        self.interrupt_standby_check(self.stop.touch)

    def test_revocation_during_final_standby_read_suppresses_prompt(self):
        self.interrupt_standby_check(self.approval.unlink)

    def test_start_expires_during_final_program_check(self):
        ready = sender.Feed.ready

        def slow_check(feed, **options):
            result = ready(feed, **options)
            if self.marker.exists():
                self.clock.now = self.grant["start_before"]
            return result

        with patch.object(sender.Feed, "ready", slow_check):
            self.assert_no_late_prompt()
        self.assertEqual(self.clock(), self.grant["start_before"])

    def test_revocation_during_final_program_check_suppresses_prompt(self):
        ready = sender.Feed.ready

        def revoke(feed, **options):
            result = ready(feed, **options)
            if self.marker.exists():
                self.approval.unlink(missing_ok=True)
            return result

        with patch.object(sender.Feed, "ready", revoke):
            self.assert_no_late_prompt()
        self.assertFalse(self.approval.exists())

    def test_start_expires_after_entry_while_checking_feed(self):
        ready = sender.Feed.ready

        def delay(feed, **options):
            result = ready(feed, **options)
            if self.prompt and termios.tcgetattr(self.slave) == self.settings:
                self.clock.now = self.grant["start_before"]
            return result

        self.sink.write.side_effect = lambda data: self.stop.touch()
        with patch.object(sender.Feed, "ready", delay):
            self.assertEqual(self.enter(), 1)
        self.assertEqual(self.clock(), self.grant["start_before"])
        self.sink.assert_not_called()

    def test_start_expires_at_initial_connection_reservation(self):
        charge = sender.Window.charge

        def delay(window, cost, **options):
            if cost:
                self.clock.now = self.grant["start_before"]
            return charge(window, cost, **options)

        self.sink.write.side_effect = lambda data: self.stop.touch()
        with patch.object(sender.Window, "charge", delay):
            self.assertEqual(self.enter(), 1)
        self.assertEqual(self.clock(), self.grant["start_before"])
        self.sink.assert_not_called()

    def test_startup_rechecks_controls_and_pair_after_each_wait(self):
        for stage in ("prompt", "after-entry", "reserve"):
            for wait in ("initial-grant", "feed", "grant", "standby-scan", "operator-stop",
                         "final-grant", "stop-scan", "last-operator-stop"):
                for change in ("standby", "stop", "pulse", "withdraw", "reprime", "expire",
                               "revoke", "replace"):
                    with self.subTest(stage=stage, wait=wait, change=change):
                        self.check_start_interruption(stage, wait, change)

    def check_start_interruption(self, stage, wait, change):
        # Each attempt gets a fresh grant and marker. Keep the start deadline
        # open even when the first of the two verified blocks ages out.
        session = self.root / f"youtube-{stage}-{wait}-{change}"
        session.mkdir(mode=0o700)
        self.marker = session / "sender.started"
        self.write(session/"reader.py", (self.session/"reader.py").read_bytes())
        self.write(session/"standby.flv", SLATE)
        self.authorize(session=session.name, start_before=220)
        self.clock.now = 200
        self.ready.clear()
        self.prompt = b""
        self.sink.reset_mock()
        self.tty.reset_mock()
        self.sink.write.side_effect = lambda data: self.stop.touch()
        standby = self.root/"STANDBY"
        charge, ready, stat = sender.Window.charge, sender.Feed.ready, Path.lstat
        reserving = sampled = checked_hold = checked_grant = False

        def pump(feed, *args):
            self.feed = feed
            feed.offer(sender.Verified(1, 164, PROGRAM), feed.epoch)
            self.clock.now = 202
            feed.offer(sender.Verified(2, 166, PROGRAM), feed.epoch)

        def meter(window, cost, **options):
            nonlocal reserving
            self.window = window
            if cost == 65536:
                reserving = True
            return charge(window, cost, **options)

        def at_stage():
            if stage == "reserve":
                return reserving
            if stage == "prompt":
                return self.marker.exists() and not self.prompt
            return self.prompt and termios.tcgetattr(self.slave) == self.settings and not reserving

        def interrupt():
            if change == "standby":
                standby.touch()
            elif change == "stop":
                self.stop.touch()
            elif change == "pulse":
                time.sleep(.01)  # Give the directory a distinct filesystem timestamp.
                standby.touch()
                standby.unlink()
            elif change in ("withdraw", "reprime"):
                self.feed.withdraw()
                if change == "reprime":
                    self.feed.offer(sender.Verified(3, 168, PROGRAM), self.feed.epoch)
                    self.feed.offer(sender.Verified(4, 170, PROGRAM), self.feed.epoch)
            elif change == "expire":
                self.clock.now = 205.2
            elif change == "replace":
                self.replace_grant()
            else:
                self.approval.unlink()

        trigger = Mock(side_effect=interrupt)

        def sample(feed, **options):
            nonlocal sampled
            result = ready(feed, **options)
            if at_stage() and not trigger.called:
                sampled = True
                if wait == "feed":
                    trigger()
            return result

        def lookup(path):
            nonlocal checked_hold, checked_grant
            if not trigger.called and at_stage():
                if path == self.approval:
                    checked_grant = checked_hold
                    grant = "initial-grant"
                    if sampled:
                        grant = "final-grant" if checked_hold else "grant"
                    if wait == grant:
                        trigger()
                elif sampled and path == session/"STANDBY":
                    checked_hold = True
                    if wait == "standby-scan":
                        self.clock.sleep(.04)
                        trigger()
                elif checked_grant and path == session/"STOP" and wait == "stop-scan":
                    self.clock.sleep(.04)
                    trigger()
                elif checked_hold and path == self.stop:
                    # No clock advance. A change in the last lookup still
                    # invalidates startup even within one timestamp tick.
                    if wait == ("last-operator-stop" if checked_grant else "operator-stop"):
                        trigger()
            return stat(path)

        try:
            with patch.object(sender.Feed, "pump", pump), patch.object(sender.Feed, "ready", sample), \
                    patch.object(sender.Window, "charge", meter), patch.object(Path, "lstat", lookup):
                if stage == "prompt":
                    self.assert_no_late_prompt()
                else:
                    self.assertEqual(self.enter(), 1)
            trigger.assert_called_once()
            self.assertEqual(self.window.attempted, 0)
            self.sink.assert_not_called()
            self.sink.write.assert_not_called()
        finally:
            termios.tcflush(self.slave, termios.TCIOFLUSH)
            while select.select([self.master], [], [], 0)[0]:
                os.read(self.master, 2048)
            self.stop.unlink(missing_ok=True)
            standby.unlink(missing_ok=True)
        self.authorize(session=session.name, start_before=220)
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_not_called()

    def test_entry_survives_expired_prefix_with_a_fresh_pair(self):
        self.authorize(start_before=220)
        readv = os.readv

        def pump(feed, *args):
            self.feed = feed
            feed.offer(sender.Verified(1, 164, PROGRAM), feed.epoch)
            self.clock.now = 202
            feed.offer(sender.Verified(2, 166, PROGRAM), feed.epoch)

        def typing(fd, buffers):
            self.clock.now = 204
            self.feed.offer(sender.Verified(3, 168, PROGRAM), self.feed.epoch)
            self.clock.now = 205.2
            return readv(fd, buffers)

        self.sink.write.side_effect = lambda data: self.stop.touch()
        with patch.object(sender.Feed, "pump", pump), patch.object(os, "readv", typing):
            self.assertEqual(self.enter(), 0)
        self.sink.assert_called_once()
        self.assertEqual([self.feed.select().item.sequence for _ in range(2)], [2, 3])

    def test_hidden_cancellation_spends_one_prompt(self):
        self.assertEqual(self.enter(lambda: signal.raise_signal(signal.SIGINT)), 1)
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_not_called()

    def test_invalid_entry_discloses_nothing_and_cannot_be_retried(self):
        self.key = b"invalid input"
        self.assertEqual(self.enter(), 1)
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_not_called()

    def test_expired_start_grant_while_typing(self):
        self.assertEqual(self.enter(lambda: self.clock.sleep(5)), 1)
        self.sink.assert_not_called()

    def replace_grant(self):
        replacement = self.owner/"replacement"
        self.write(replacement, self.approval.read_bytes())
        replacement.replace(self.approval)

    def test_grant_replacement_while_typing(self):
        self.assertEqual(self.enter(self.replace_grant), 1)
        self.sink.assert_not_called()

    def test_input_expiry_while_typing(self):
        self.authorize(start_before=220)
        self.assertEqual(self.enter(lambda: self.clock.sleep(6)), 1)
        self.sink.assert_not_called()

    def test_operator_stop_prevents_the_very_next_write(self):
        self.sink.write.side_effect = lambda data: self.stop.touch()
        self.assertEqual(self.enter(), 0)
        self.sink.write.assert_called_once()
        self.sink.return_value.close.assert_called_once()
        self.stop.unlink()
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_called_once()

    def assert_failed_close_accounted(self, failure):
        self.sink.write.side_effect = lambda data: self.stop.touch()
        self.sink.return_value.close.side_effect = failure
        self.assertEqual(self.enter(), 1)
        self.sink.assert_called_once()
        self.sink.write.assert_called_once()
        self.sink.return_value.close.assert_called_once()
        expected = 65536 + len(self.sink.write.call_args.args[0])
        self.assertIn(f"Attempted bytes including connection reserves: {expected}", self.output.getvalue())
        self.assertNotIn("private diagnostic", self.output.getvalue())
        self.assertFalse(any(self.sink.call_args.args[0]))
        self.stop.unlink()
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_called_once()

    def test_close_error_preserves_total_and_failure(self):
        self.assert_failed_close_accounted(OSError("private diagnostic"))

    def test_close_timeout_preserves_total_and_failure(self):
        self.assert_failed_close_accounted(subprocess.TimeoutExpired("private diagnostic", 1))

    def test_no_echo_no_repeat_and_revocation_after_start_by_time(self):
        def stop_after_write(data):
            if self.clock() > 206:
                self.approval.unlink()

        self.sink.write.side_effect = stop_after_write
        self.assertEqual(self.enter(), 0)
        self.assertGreater(self.clock(), 206)
        self.assertFalse(self.approval.exists())
        self.sink.assert_called_once()
        self.sink.return_value.close.assert_called_once()
        self.assertFalse(any(self.sink.call_args.args[0]))
        expected = 65536 + sum(len(c.args[0]) for c in self.sink.write.call_args_list)
        self.assertIn(str(expected), self.output.getvalue())
        self.authorize(start_before=220)
        self.assertEqual(self.invoke(), 1)
        self.tty.assert_called_once()
        self.sink.assert_called_once()


if __name__ == "__main__":
    unittest.main()
