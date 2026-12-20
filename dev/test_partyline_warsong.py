"""Private synthetic files only. Exercise the producer's loop, never a camera."""
import fcntl
import json
import os
from pathlib import Path
import signal
import stat
import tempfile
import threading
import time
import unittest
from unittest.mock import Mock, patch

from partyline import warsong


def private(path, data):
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "wb") as f:
        f.write(data)


class Delivery(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name).resolve()
        self.enterContext(patch.object(Path, "home", return_value=self.home))
        share = self.home / ".local/share"
        self.assets = share / "party-line"
        self.source = self.assets / "source.json"
        self.root = share / "atlas-fleet/incoming/party-line-goo35/PVP"
        for path in (self.root.parent.parent, self.root.parent, self.root):
            path.mkdir(mode=0o700, parents=True)
        self.take = self.root / "PVP37-live-test"
        self.start = 1700000000
        self.origin = self.start + 2 * 3
        self.now = self.origin + 5
        self.reserve = dict(operator="owner", run="new", validator="checked",
                            source="PVP", take=self.take.name, stop=self.origin + 91,
                            at=self.start - 11, extra="never serialize me")
        self.current = self.reserve.copy()
        self.closed = {"000003.mkv", "000004.mkv"}
        self.processed = []
        self.zero = dict(source="PVP", take=self.take.name, sequence=0,
                         startUtc="2023-11-14T22:13:26Z", privacyCleared=True,
                         recorded=False, live=True, gameAudio=True)
        self.guard = Mock(return_value=None)
        self.enterContext(patch.object(time, "time", side_effect=lambda: self.now))
        self.sleep = self.enterContext(patch.object(time, "sleep", side_effect=self.stop))

    def stop(self, _):
        (self.take / "STOP").touch()

    def commit(self, k, i):
        self.processed.append((k, i))
        if not i:
            private(self.take / "000000.json", json.dumps(self.zero).encode())

    def deliver(self, process=None, cleared=None):
        warsong.deliver(self.take, {"start": self.start}, self.reserve,
                        closed=lambda: self.closed, process=process or self.commit,
                        guard=self.guard, cleared=cleared or (lambda: self.current))

    def binding(self):
        s = self.take.stat()
        return dict(take=self.take.name, origin=self.origin, until=self.reserve["stop"],
                    device=s.st_dev, inode=s.st_ino)

    def test_sequence_zero_stable_owner_only_atomic_and_withdrawn(self):
        versions = []
        replace = os.replace

        def inspect(old, new, **dirs):
            self.assertFalse(self.source.exists())
            self.assertEqual(new, "source.json")
            self.assertEqual(dirs["src_dir_fd"], dirs["dst_dir_fd"])
            self.assertEqual(json.loads((self.assets / old).read_bytes()), self.binding())
            replace(old, new, **dirs)

        def process(k, i):
            self.closed.add("000005.mkv")  # Arrived after the initial selection.
            self.assertEqual(self.source.exists(), i > 0)
            self.commit(k, i)
            if i:
                info = self.source.lstat()
                self.assertEqual(stat.S_IMODE(self.assets.stat().st_mode), 0o700)
                self.assertEqual((info.st_uid, info.st_nlink, stat.S_IMODE(info.st_mode)),
                                 (os.getuid(), 1, 0o600))
                self.assertTrue(stat.S_ISREG(info.st_mode))
                self.assertEqual(json.loads(self.source.read_bytes()), self.binding())
                versions.append((info.st_dev, info.st_ino, info.st_ctime_ns))

        with patch.object(os, "replace", side_effect=inspect) as move:
            self.deliver(process)
        self.assertEqual(self.processed, [(3, 0), (4, 1), (5, 2)])
        self.assertEqual(versions[0], versions[1])
        move.assert_called_once()
        self.assertEqual(list(self.assets.iterdir()), [])

    def test_delayed_clearance_then_withdraw_while_waiting(self):
        self.current = None
        states = []

        def wait(_):
            states.append(self.source.exists())
            if len(states) == 1:
                self.current = self.reserve.copy()
            elif len(states) == 2:
                self.current = None
            elif len(states) == 3:
                self.current = self.reserve.copy()
            else:
                self.stop(None)
        self.sleep.side_effect = wait
        self.deliver()
        self.assertEqual(states, [False, True, False, False])
        self.assertEqual(self.processed, [(3, 0), (4, 1)])

    def test_unapproved_stale_or_different_owner_cannot_publish(self):
        for n, change in enumerate((None, dict(operator="other"), dict(run="old"),
                                    dict(take="other"), dict(validator="wrong"),
                                    dict(stop=self.reserve["stop"] + 1))):
            with self.subTest(change=change):
                self.current = None if change is None else dict(self.reserve, **change)
                with patch.object(os, "replace", side_effect=AssertionError("unexpected publish")):
                    self.deliver()
                self.assertFalse(self.source.exists())
                self.take.rename(self.root / f"prior-{n}")

    def test_existing_control_prevents_take_creation(self):
        (self.root / "STOP_VIEWERS").touch()
        self.deliver()
        self.assertFalse(self.take.exists())
        self.assertFalse(self.assets.exists())

    def test_expiry_while_waiting(self):
        def expire(_):
            self.assertTrue(self.source.exists())
            self.now = self.reserve["stop"]
        self.sleep.side_effect = expire
        self.deliver()
        self.assertFalse(self.source.exists())
        self.sleep.assert_called_once()

    def test_expired_on_entry(self):
        self.now = self.reserve["stop"]
        self.deliver()
        self.assertFalse(self.assets.exists())
        self.assertFalse(self.take.exists())

    def test_ongoing_muted_idle_requires_explicit_coverage_and_owner_clearance(self):
        self.reserve["stop"] = "owner-stop"
        self.current = self.reserve.copy()
        with self.assertRaises(ValueError):
            self.deliver()
        self.assertFalse(self.source.exists())
        self.take.rename(self.root / "prior")
        self.zero.update(until="owner-stop", sceneCovered=True, gameAudio=False,
                         audio="muted stereo 48000 Hz PCM", audioSource="muted",
                         panel="none", content="PvP camera")

        def revoke(_):
            self.assertEqual(json.loads(self.source.read_bytes()), self.binding())
            self.stop(None)

        self.sleep.side_effect = revoke
        self.deliver()
        self.sleep.assert_called_once()
        self.assertFalse(self.source.exists())

    def test_revoked_during_staging_does_not_commit(self):
        def clearance():
            return None if list(self.assets.glob(".source-*")) else self.current

        with patch.object(os, "replace", side_effect=AssertionError("late release")):
            self.deliver(cleared=clearance)
        self.assertEqual(list(self.assets.iterdir()), [])

    def test_staging_failure_preserves_previous_file(self):
        self.assets.mkdir(mode=0o700)
        private(self.source, b"prior")
        with patch.object(os, "fsync", side_effect=OSError("flush failed")), self.assertRaises(OSError):
            self.deliver()
        self.assertEqual(list(self.assets.iterdir()), [self.source])
        self.assertEqual(self.source.read_bytes(), b"prior")

    def test_withdraws_if_directory_flush_fails_after_rename(self):
        flush = os.fsync
        def fail_on_commit(fd):
            if self.source.exists() and stat.S_ISDIR(os.fstat(fd).st_mode):
                raise OSError("uncertain directory flush")
            flush(fd)
        with patch.object(os, "fsync", side_effect=fail_on_commit), self.assertRaises(OSError):
            self.deliver()
        self.assertEqual(list(self.assets.iterdir()), [])
        self.assertEqual(self.processed, [(3, 0)])

    def test_control_failure_always_withdraws_without_retry(self):
        def fail(k, i):
            self.commit(k, i)
            if i:
                self.assertTrue(self.source.exists())
                raise OSError("original writer failed")
        with self.assertRaisesRegex(OSError, "original writer"):
            self.deliver(fail)
        self.assertFalse(self.source.exists())
        self.assertEqual(self.processed, [(3, 0), (4, 1)])

    def test_producer_guard_raises_while_waiting(self):
        def held(_):
            self.assertTrue(self.source.exists())
            self.guard.side_effect = PermissionError("held")
        self.sleep.side_effect = held
        with self.assertRaises(PermissionError):
            self.deliver()
        self.assertFalse(self.source.exists())

    def test_native_termination_withdraws_and_restores_handler(self):
        original = signal.getsignal(signal.SIGTERM)
        if original != signal.SIG_DFL:
            self.skipTest("test runner owns SIGTERM")

        def terminate(_):
            self.assertTrue(self.source.exists())
            signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
        self.sleep.side_effect = terminate
        self.deliver()
        self.assertFalse(self.source.exists())
        self.assertEqual(signal.getsignal(signal.SIGTERM), original)

    def test_existing_late_input_rule_withdraws(self):
        def late(_):
            self.assertTrue(self.source.exists())
            self.now = self.origin + 17
        self.sleep.side_effect = late
        with self.assertRaisesRegex(RuntimeError, "late closed input"):
            self.deliver()
        self.assertFalse(self.source.exists())

    def test_mismatched_media_origin(self):
        self.zero["startUtc"] = "2023-11-14T22:13:20Z"
        with self.assertRaisesRegex(ValueError, "sequence zero"):
            self.deliver()
        self.assertFalse(self.source.exists())

    def test_unapproved_zero_manifest(self):
        self.zero["privacyCleared"] = 1
        with self.assertRaisesRegex(ValueError, "sequence zero"):
            self.deliver()
        self.assertFalse(self.source.exists())

    def test_duplicate_zero_fields_never_publish(self):
        cases = (("privacyCleared", False, True), ("privacyCleared", True, False),
                 ("privacyCleared", True, True), ("take", "other", self.take.name))
        for n, (key, first, second) in enumerate(cases):
            with self.subTest(key=key, first=first, second=second):
                row = json.dumps(dict(self.zero, **{key: second}))
                raw = "{" + json.dumps(key) + ":" + json.dumps(first) + "," + row[1:]

                def commit(k, i):
                    self.assertEqual(i, 0)
                    private(self.take / "000000.json", raw.encode())

                with patch.object(os, "replace", wraps=os.replace) as publish:
                    with self.assertRaisesRegex(ValueError, "duplicate"):
                        self.deliver(commit)
                    publish.assert_not_called()
                self.assertEqual(list(self.assets.iterdir()), [])
            self.take.rename(self.root / f"prior-{n}")

    def test_swapped_take_cannot_retain_release(self):
        def swap(_):
            self.assertTrue(self.source.exists())
            self.take.rename(self.root / "old")
            self.take.mkdir(mode=0o700)
        self.sleep.side_effect = swap
        with self.assertRaisesRegex(ValueError, "replaced"):
            self.deliver()
        self.assertFalse(self.source.exists())

    def test_unsafe_directories_and_files_are_preserved(self):
        real = self.home / "real"
        real.mkdir(mode=0o700)
        self.assets.symlink_to(real)
        with self.assertRaises(OSError):
            self.deliver()
        self.assertEqual(list(real.iterdir()), [])
        self.assets.unlink()
        self.assets.mkdir()
        self.assets.chmod(0o755)
        with self.assertRaises(ValueError):
            self.deliver()
        self.assets.chmod(0o700)
        sentinel = real / "other"
        private(sentinel, b"preserve")
        for make in (lambda: self.source.symlink_to(sentinel),
                     lambda: os.link(sentinel, self.source),
                     lambda: os.mkfifo(self.source),
                     lambda: self.source.touch() or self.source.chmod(0o644)):
            make()
            with self.assertRaises(ValueError):
                self.deliver()
            self.source.unlink()
        self.assertEqual(sentinel.read_bytes(), b"preserve")
        with patch.object(os, "getuid", return_value=os.getuid() + 1), self.assertRaises(ValueError):
            self.deliver()
        self.assertFalse(self.take.exists())

    def test_replacement_between_reservation_and_publish_is_preserved(self):
        def process(k, i):
            self.commit(k, i)
            if i == 0:
                private(self.source, b"successor")
        self.deliver(process)
        self.assertEqual(self.source.read_bytes(), b"successor")

    def test_pinned_asset_directory_survives_path_replacement(self):
        old = self.home / "old"
        def replace(_):
            self.assets.rename(old)
            self.assets.mkdir(mode=0o700)
            private(self.source, b"successor")
        self.sleep.side_effect = replace
        with self.assertRaisesRegex(ValueError, "replaced"):
            self.deliver()
        self.assertFalse((old / "source.json").exists())
        self.assertEqual(self.source.read_bytes(), b"successor")

    def test_identical_successor_survives_old_finally(self):
        def replace(_):
            other = self.assets / "new"
            private(other, self.source.read_bytes())
            os.replace(other, self.source)
            self.stop(None)
        self.sleep.side_effect = replace
        self.deliver()
        self.assertEqual(json.loads(self.source.read_bytes()), self.binding())

    def test_concurrent_replacement_serialized_across_check_and_unlink(self):
        entered, contended = threading.Event(), threading.Event()
        errors = []

        def successor():
            entered.wait()
            fd = os.open(self.assets, os.O_DIRECTORY)
            try:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                contended.set()
                fcntl.flock(fd, fcntl.LOCK_EX)
                other = self.assets / "next"
                private(other, b"successor")
                os.replace(other, self.source)
            except BaseException as error:
                errors.append(error)
            finally:
                contended.set()
                os.close(fd)

        unlink = os.unlink
        def pause(name, **kwargs):
            self.assertEqual(name, "source.json")
            entered.set()
            contended.wait()
            unlink(name, **kwargs)

        thread = threading.Thread(target=successor)
        thread.start()
        try:
            with patch.object(os, "unlink", side_effect=pause) as remove:
                self.deliver()
            remove.assert_called_once()
        finally:
            entered.set()
            thread.join()
        if errors:
            raise errors[0]
        self.assertEqual(self.source.read_bytes(), b"successor")


if __name__ == "__main__":
    unittest.main()
