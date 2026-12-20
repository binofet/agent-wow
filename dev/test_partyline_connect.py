"""Exercise one-use starts, key selection and accounting with fake output."""
import fcntl
import hashlib
import os
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

from partyline import cli, link, mux, sender, terminal
from test_partyline import Clock, PROGRAM, SLATE, secret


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

    def launch(self, until=None, allowance=None, ongoing=True, *, login_home=None):
        return terminal.run(self.root, self.session.name, until, allowance, self.permitted,
                            SLATE, None, Mock(), stops=[self.stop], youtube_ongoing=ongoing,
                            login_home=login_home)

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

    def test_ongoing_resamples_clear_but_late_controls_before_one_write(self):
        original = terminal._clear
        checks = 0

        def delayed(paths):
            nonlocal checks
            if self.attempts and self.stop in paths:
                checks += 1
                # A full tick on successive post-permission scans used to
                # exit the show even with every stop path verified absent.
                if checks in (2, 3, 4):
                    self.clock.sleep(sender._TAG_TICK * 2)
                    self.assertEqual(len(self.attempts), 1)
            return original(paths)

        self.permitted.side_effect = lambda: self.clock() < 2
        with patch.object(terminal, "_clear", side_effect=delayed):
            cost = self.launch()
        self.sink.assert_called_once()
        self.assertEqual(self.window.slow_resamples, 2)
        self.assertEqual(self.window.end_reason, "owner_revoked")
        slate = mux.Splicer(SLATE)
        self.assertEqual(self.attempts, [slate.header] + [raw for _, raw in slate.packets(slate.loop[0], 0)])
        self.assertEqual(cost, 65536 + sum(map(len, self.attempts)))

    def test_slow_scans_keep_denials_terminal_and_never_double_charge(self):
        for cause, reason in (("stop", "local_stop"), ("error", "control_unreadable"),
                              ("owner", "owner_revoked"), ("pulse", "control_changed"),
                              ("unpinned", "control_stale"), ("healthy", None)):
            with self.subTest(cause=cause):
                clock, checks = Clock(), 0

                def local():
                    nonlocal checks
                    checks += 1
                    if checks in (2, 3):
                        clock.sleep(sender._TAG_TICK * 2)
                    if checks >= 4 and cause == "error":
                        raise PermissionError("private exception")
                    return checks < 4 or cause != "stop"

                def version():
                    if cause != "unpinned":
                        return (1, int(cause == "pulse" and checks >= 3))

                window = sender.Window(None, None, lambda: checks < 3 or cause != "owner",
                                       local_clear=local, control_version=version,
                                       clock=clock, wall=clock, youtube_ongoing=True)
                selected = Mock(return_value=True)
                if reason:
                    with self.assertRaises(sender.Ended):
                        window.charge(21, current=selected)
                    selected.assert_not_called()
                    window.local_clear = window.permitted = lambda: True
                    with self.assertRaises(sender.Ended):
                        window.check()
                    self.assertEqual(window.end_reason, reason)
                    self.assertEqual(window.attempted, 0)
                else:
                    self.assertTrue(window.charge(21, current=selected))
                    selected.assert_called_once()
                    checks = 0
                    self.assertTrue(window.charge(0))
                    self.assertEqual(window.attempted, 21)

    def test_stop_or_signal_before_first_write_or_continuation(self):
        for cause in ("stop", "signal", "selection"):
            for partial in (False, True):
                with self.subTest(cause=cause, partial=partial):
                    self.session = self.root / f"{cause}-{int(partial)}"
                    self.session.mkdir(mode=0o700)
                    self.read.return_value = secret()
                    with patch.object(terminal, "broadcast", self.race_write):
                        self.race = cause, partial
                        cost = self.launch()
                    self.assertEqual(cost, len(self.frame) if partial else 0)
                    self.assertEqual(self.window.end_reason, "control_changed" if cause == "stop" else "signal")

    def race_write(self, key, standby, reader, window, event, **kwargs):
        cause, partial = self.race
        self.frame = mux.Splicer(standby).header
        wire = bytearray()
        output = link.Link.__new__(link.Link)
        output.sock, output.check = Mock(), window.check
        output.sock.recv.return_value = b"."
        signal = terminal.signal
        cancel = signal.getsignal(signal.SIGTERM)
        clear, snapshot = terminal._clear, window.control_version
        scans = 0
        changed = False

        def send(buf):
            wire.extend(buf[:3] if partial and not wire else buf)
            return 3 if len(wire) == 3 else len(buf)

        def check_paths(paths):
            nonlocal scans, changed
            scans += 1
            result = clear(paths)
            if cause == "stop" and scans == 2:
                # Session STOP was absent when scanned. It arrives before
                # the last extra path check returns, in the same media tick.
                (self.session / "STOP").touch()
                changed = True
            if cause == "signal" and scans in (2, 3):
                self.clock.sleep(2 * sender._TAG_TICK)
            return result

        def version():
            stamp = snapshot()
            if cause == "signal" and scans == 4:
                cancel(signal.SIGTERM, None)
            # Model the directory change even on a coarse filesystem.
            return stamp, changed

        def select():
            if cause == "selection":
                cancel(signal.SIGTERM, None)
            return True

        def attempt(cost):
            if partial and cost:
                return window.charge(cost)
            with patch.object(terminal, "_clear", check_paths), patch.object(window, "control_version", version):
                return window.charge(cost, current=select)

        output.sock.send.side_effect = send
        with patch.object(link.select, "select", side_effect=lambda r, w, *args: (r, w, [])), \
                self.assertRaises(sender.Ended):
            output.put(self.frame, begin=lambda: attempt(len(self.frame)), resume=lambda: attempt(0))
        self.assertEqual(wire, len(self.frame).to_bytes(4, "big")[:3] if partial else b"")
        self.assertEqual(scans, 4 if cause == "signal" else 2)

    def test_slow_closing_scan_drops_stale_cut_without_ending_standby(self):
        selected = False

        def permit():
            nonlocal selected
            if selected:
                selected = False
                self.clock.sleep(2 * sender._TAG_TICK)
            return True

        def current():
            nonlocal selected
            selected = True
            return True

        window = sender.Window(None, None, permit, clock=self.clock, wall=self.clock,
                               control_version=lambda: (1, 2), youtube_ongoing=True)
        self.assertFalse(window.charge(38, current=current))
        self.assertEqual(window.attempted, 0)
        self.assertTrue(window.charge(12))
        self.assertEqual(window.attempted, 12)
        self.assertFalse(window.ended)

    def test_controls_during_final_camera_lookup_before_worker_write(self):
        for cause in ("stop", "owner", "pulse", "signal"):
            for partial in (False, True):
                for prior in (False, True):
                    for delayed in (False, True):
                        case = cause, partial, prior, delayed
                        with self.subTest(case=case):
                            self.race = case
                            self.session = self.root / "-".join(map(str, case))
                            self.session.mkdir(mode=0o700)
                            self.permitted.return_value = True
                            self.read.return_value = secret()
                            with patch.object(terminal, "broadcast", self.camera_race):
                                cost = self.launch()
                            self.assertEqual(cost, len(self.frame) if partial else 0)
                            self.assertEqual(self.window.end_reason, {
                                "stop": "stop_marker", "owner": "owner_revoked",
                                "pulse": "control_changed", "signal": "signal",
                            }[cause])
                            self.assertEqual(self.window.slow_resamples, int(delayed))

    def test_camera_withdrawal_during_closing_scan_or_prior_audio(self):
        for cause in ("withdraw", "unlink", "replace", "mode", "mode_pulse",
                      "prior_withdraw", "prior_unlink", "prior_mode"):
            for partial in (False, True):
                for prior in ((True,) if cause.startswith("prior_") else (False, True)):
                    for delayed in (False, True):
                        case = cause, partial, prior, delayed
                        with self.subTest(case=case):
                            self.race = case
                            self.session = self.root / "-".join(map(str, case))
                            self.session.mkdir(mode=0o700)
                            self.read.return_value = secret()
                            with patch.object(terminal, "broadcast", self.camera_race):
                                cost = self.launch()
                            self.assertEqual(cost, len(self.frame) if partial else 0)
                            self.assertFalse(self.window.ended)
                            self.assertEqual(self.window.slow_resamples, int(delayed))

    def camera_race(self, key, standby, reader, window, event, **kwargs):
        cause, partial, prior, delayed = self.race
        splicer = mux.Splicer(standby)
        feed = sender.Feed(splicer, self.clock, self.clock)
        # The real release is outside both STOP directories. Its removal
        # must invalidate the camera without ending the whole program.
        external = tempfile.TemporaryDirectory()
        self.addCleanup(external.cleanup)
        control = Path(external.name) / "release"
        control.touch(mode=0o600)
        directory = cli.create(control.parent / "take")
        info = directory.stat()
        for n in (1, 2):
            oldest = self.clock() - 40 + 2*n
            item = sender.Verified(n, oldest+2, PROGRAM, oldest)
            feed.offer(cli.BoundShot(n, item.captured, PROGRAM, oldest,
                       control=control, version=cli.stamp(control), until="owner-stop",
                       directory=directory, identity=(info.st_dev, info.st_ino),
                       original=item), feed.epoch)
        first, second = feed.select(), feed.select()
        selected = second if prior else first
        self.frame = next(splicer.packets(selected.block, 1))[1]
        if prior:
            self.frame = b"".join(raw for _, raw in list(splicer.packets(first.block, 0))[-2:]) + self.frame
        output = link.Link.__new__(link.Link)
        output.sock, output.check = Mock(), window.check
        output.sock.recv.return_value = b"."
        wire = bytearray()
        scans = lookups = 0
        clear, stamp, version = terminal._clear, cli.stamp, window.control_version

        def send(buf):
            data = buf[:3] if partial and not wire else buf
            wire.extend(data)
            return len(data)

        revoked = False
        camera_loss = cause not in ("stop", "owner", "signal", "pulse")

        def revoke():
            nonlocal revoked
            if cause.endswith("withdraw"):
                worker = threading.Thread(target=feed.withdraw)
                worker.start()
                worker.join()
            elif cause == "replace":
                replacement = control.with_suffix(".new")
                replacement.touch(mode=0o600)
                replacement.replace(control)
            elif "mode" in cause:
                directory.chmod(0o755)
                if cause == "mode_pulse":
                    directory.chmod(0o700)
            else:
                control.unlink()
            revoked = True

        def check_paths(paths):
            nonlocal scans
            scans += 1
            if delayed and scans in (2, 3):
                self.clock.sleep(2 * sender._TAG_TICK)
            if camera_loss and lookups and not revoked:
                revoke()
            return clear(paths)

        def lookup(path):
            nonlocal lookups
            result = stamp(path)
            lookups += 1
            if lookups == 1 + int(prior):
                if camera_loss:
                    if cause.startswith("prior_"):
                        self.clock.sleep(2 * sender._TAG_TICK)
                        revoke()
                    return result
                self.clock.sleep(2 * sender._TAG_TICK)
                if cause == "stop":
                    (self.session / "STOP").touch()
                elif cause == "owner":
                    self.permitted.return_value = False
                elif cause == "signal":
                    terminal.signal.getsignal(terminal.signal.SIGTERM)(None, None)
            return result

        def current():
            return (feed.still_current(selected, wait=False)
                    and (not prior or first.item.current(self.clock())))

        def attempt(cost):
            if partial and cost:
                return window.charge(cost)
            with patch.object(terminal, "_clear", check_paths), patch.object(cli, "stamp", lookup), \
                    patch.object(window, "control_version",
                                 lambda: (version(), cause == "pulse" and lookups > int(prior))):
                return window.charge(cost, current=current,
                                     intact=lambda: feed.intact(selected, first.item if prior else None))

        output.sock.send.side_effect = send
        def submit():
            return output.put(self.frame, begin=lambda: attempt(len(self.frame)), resume=lambda: attempt(0))

        with patch.object(link.select, "select", side_effect=lambda r, w, *args: (r, w, [])):
            if camera_loss:
                if partial:
                    with self.assertRaises(ConnectionAbortedError):
                        submit()
                else:
                    self.assertFalse(submit())
                self.assertTrue(revoked)
                self.assertFalse(feed.still_playing(selected))
                self.assertTrue(window.charge(0))  # standby can continue
            else:
                with self.assertRaises(sender.Ended):
                    submit()
        self.assertEqual(wire, len(self.frame).to_bytes(4, "big")[:3] if partial else b"")
        self.assertEqual(lookups, 1 + int(prior))

    def test_camera_pin_ignores_file_activity_inside_take(self):
        control = self.root / "release"
        control.touch(mode=0o600)
        d = cli.create(self.root / "take")
        stat = d.stat()
        shot = cli.BoundShot(1, 60, PROGRAM, 58, control=control,
                             version=cli.stamp(control), until="owner-stop",
                             directory=d, identity=(stat.st_dev, stat.st_ino),
                             original=sender.Verified(1, 60, PROGRAM, 58))
        self.assertTrue(shot.current(100))
        part = d / "partial"
        part.write_bytes(PROGRAM)
        part.chmod(0o600)
        part.rename(d / "complete")
        self.assertTrue(shot.intact(100))
        self.assertTrue(shot.current(100))
        (d / "complete").touch()
        d.chmod(0o755)
        d.chmod(0o700)
        self.assertFalse(shot.intact(100))
        self.assertFalse(shot.current(100))

    @patch.object(terminal, "_saved_key")
    def test_stops_permission_and_exclusive_ownership_precede_key_lookup(self, saved):
        for stop in (self.stop, self.root/"STOP", self.session/"STOP"):
            stop.touch()
            with self.assertRaises(sender.Ended):
                self.launch(login_home=self.root)
            stop.unlink()
        self.permitted.return_value = False
        with self.assertRaises(sender.Ended):
            self.launch(login_home=self.root)
        self.permitted.return_value = True
        fd = os.open(self.root, os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaises(BlockingIOError):
                self.launch(login_home=self.root)
        finally:
            os.close(fd)
        with patch.object(terminal, "Splicer", side_effect=ValueError), self.assertRaises(ValueError):
            self.launch(login_home=self.root)
        self.assertFalse(self.marker.exists())
        self.marker.touch()
        with self.assertRaises(FileExistsError):
            self.launch(login_home=self.root)
        saved.assert_not_called()
        self.read.assert_not_called()
        self.sink.assert_not_called()
        self.assertEqual(self.marker.read_bytes(), b"")

    def test_late_stop_wipes_saved_key_before_marker_or_worker(self):
        def acquire(home, check):
            terminal.secure_process.assert_called_once()
            self.stop.touch()
            return self.key

        with patch.object(terminal, "_saved_key", acquire), self.assertRaises(sender.Ended):
            self.launch(login_home=self.root)
        self.assertFalse(any(self.key))
        self.assertFalse(self.marker.exists())
        self.read.assert_not_called()
        self.sink.assert_not_called()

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

    @patch.object(terminal, "_saved_key")
    def test_failed_connection_and_write_count_once_each(self, saved):
        saved.return_value = self.key
        link = self.sink.return_value
        self.sink.side_effect = [ConnectionResetError, link]

        def fail(raw, *, begin=None, **kwargs):
            if begin is not None:
                self.assertTrue(begin())
            self.attempts.append(raw)
            self.stop.touch()
            raise BrokenPipeError

        link.put.side_effect = fail
        cost = self.launch(login_home=self.root)
        saved.assert_called_once()
        self.read.assert_not_called()
        self.assertFalse(any(self.key))
        self.assertEqual(self.sink.call_count, 2)
        self.assertEqual(self.attempts, [mux.Splicer(SLATE).header])
        self.assertEqual(cost, 2*65536 + len(self.attempts[0]))
        link.close.assert_called_once()

    @patch.object(terminal, "_saved_key")
    def test_rollover_preserves_session_and_accounting(self, saved):
        self.permitted.side_effect = lambda: self.clock() < 7
        with patch.object(sender, "_FLV_CLOCK_MS", 6296):
            cost = self.launch()
        self.read.assert_called_once()
        saved.assert_not_called()
        self.assertEqual(self.sink.call_count, 2)
        self.assertEqual(self.sink.return_value.close.call_count, 2)
        self.assertEqual(self.attempts.count(mux.Splicer(SLATE).header), 2)
        self.assertEqual(cost, 2*65536 + sum(map(len, self.attempts)))


class SavedKey(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name).resolve()
        self.path = self.home / ".config/yt/.key"
        self.path.parent.parent.mkdir(mode=0o700)
        self.path.parent.mkdir(mode=0o700)
        self.path.touch(mode=0o600)
        self.path.write_bytes(secret())

    def read(self):
        return terminal._saved_key(self.home, lambda: None)

    def test_single_line_and_length_boundaries(self):
        for key in (b"x"*12, b"A9_-"*32):
            for ending in (b"", b"\n", b"\r\n"):
                with self.subTest(size=len(key), ending=ending):
                    self.path.write_bytes(key + ending)
                    result = self.read()
                    self.assertIsInstance(result, bytearray)
                    self.assertEqual(result, key)
        for data in (b"", b"\n", b"x"*11, b"x"*129, b"x"*131, secret()+b"\r",
                     secret()+b" ", b"\t"+secret(), secret()+b"\x00", secret()+b"\xff",
                     secret()+b"\n\n", secret()+b"\n"+secret()):
            self.path.write_bytes(data)
            with self.assertRaises(terminal.KeyProblem):
                self.read()

    def test_unsafe_files_never_read_or_fall_back(self):
        with patch.object(os, "readv") as read:
            for mode in (0, 0o200, 0o640, 0o604, 0o700, 0o4600):
                self.path.chmod(mode)
                with self.assertRaises(terminal.KeyProblem):
                    self.read()
            self.path.chmod(0o600)
            fstat = os.fstat

            def wrong_owner(fd):
                info = fstat(fd)
                if os.path.samestat(self.path.stat(), info):
                    return os.stat_result((*info[:4], info.st_uid+1, *info[5:]))
                return info

            with patch.object(os, "fstat", wrong_owner), self.assertRaises(terminal.KeyProblem):
                self.read()
            other = self.home / "other"
            os.link(self.path, other)
            with self.assertRaises(terminal.KeyProblem):
                self.read()
            self.path.unlink()
            self.path.symlink_to(other)
            with self.assertRaises(terminal.KeyProblem):
                self.read()
            other.unlink()
            with self.assertRaises(terminal.KeyProblem):
                self.read()
            self.path.unlink()
            self.assertIsNone(self.read())
            self.path.mkdir()
            with self.assertRaises(terminal.KeyProblem):
                self.read()
            read.assert_not_called()

    def test_unsafe_parents_cannot_redirect_or_prompt(self):
        self.path.parent.chmod(0o770)
        with self.assertRaises(terminal.KeyProblem):
            self.read()
        self.path.parent.chmod(0o700)
        for folder in (self.path.parent, self.path.parent.parent):
            other = folder.rename(folder.with_suffix(".moved"))
            folder.symlink_to(other)
            with self.assertRaises(terminal.KeyProblem):
                self.read()
            folder.unlink()
            other.rename(folder)

    def test_bounded_read_scrubbed_on_success_error_cancellation_and_replacement(self):
        read = os.readv
        for result in ("valid", "unreadable", "cancel", "replace", "short"):
            def inject(fd, buffers):
                self.buffer, = buffers
                size = read(fd, buffers)
                if result == "unreadable":
                    raise PermissionError("private error")
                if result == "replace":
                    self.path.unlink()
                    self.path.touch(mode=0o600)
                    self.path.write_bytes(secret())
                return size - 1 if result == "short" else size

            with self.subTest(result=result), patch.object(os, "readv", inject):
                if result == "valid":
                    self.assertEqual(self.read(), secret())
                elif result == "cancel":
                    with self.assertRaises(sender.Ended):
                        terminal._saved_key(self.home, Mock(side_effect=[None, sender.Ended]))
                else:
                    with self.assertRaises(terminal.KeyProblem) as caught:
                        self.read()
                    self.assertNotIn("private error", str(caught.exception))
                self.assertEqual(len(self.buffer), 131)
                self.assertFalse(any(self.buffer))


if __name__ == "__main__":
    unittest.main()
