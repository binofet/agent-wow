"""Generated pictures and tones, disposable home and memory sink only."""
from array import array
import ast
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing, ExitStack
from dataclasses import replace
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from partyline import cli, mux, pvp, sender, warsong, world
from test_partyline import Clock, secret
from test_partyline_music import ffmpeg, tone_level


def record(hue=0, frequency=1000, *, cue=None, mark=500):
    # Exercise the recorder's real encoder settings with lavfi in place of
    # BOTH devices. EOF flushes 48 good frames plus 15 clones into file two.
    source = Path(__file__).with_name("spectator") / "record_view.py"
    function = next(n for n in ast.parse(source.read_bytes()).body
                    if isinstance(n, ast.FunctionDef) and n.name == "encode_video")

    def encode(role, command, *args, **kwargs):
        assert role == "encoder"
        subprocess.run(command, check=True)

    # Mixed-show tests put a simultaneous color/tone edge inside block one.
    audio = f"sine=frequency={frequency}:sample_rate=48000:duration=9.6"
    edge = 120
    if cue is not None:
        edge = 90
        audio = (f"sine=f={frequency}:r=48000:d=3[a];sine=f={cue}:r=48000:d=6.6[b];"
                 "[a][b]concat=n=2:v=0:a=1")
    scope = {"spawn": encode}
    exec(compile(ast.Module(body=[function], type_ignores=[]), str(source), "exec"), scope)
    command = [
        "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
        f"testsrc2=s=1280x720:r=30:d=9.6,hue=h={hue},drawbox=0:640:iw:80:black:t=fill,"
        f"drawbox={mark}:200:100:100:color=red:t=fill:enable='lt(n,{edge})',"
        f"drawbox={mark}:200:100:100:color=blue:t=fill:enable='gte(n,{edge})',tpad=stop_mode=clone:stop=15",
        "-f", "lavfi", "-i", audio + ",apad=pad_len=24000",
        "-map", "0:v:0", "-map", "1:a:0", "-ac", "2", "-c:a", "aac", "-b:a", "160k", "-threads", "3"
    ]
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        scope["encode_video"](command, root / "%03d.mkv", None, SimpleNamespace(record_fps=30),
                              None, (), desktop_recording=True)
        return (root / "000.mkv").read_bytes(), (root / "001.mkv").read_bytes()


def standby():
    # CI has no operator assets. For a local probe the real slate is supplied
    # explicitly and goes through the original digest check without a patch.
    if path := os.environ.get("PARTYLINE_TEST_STANDBY"):
        return Path(path).read_bytes()
    return ffmpeg("-f", "lavfi", "-i", "color=c=navy:s=1280x720:r=20:d=8",
                  "-f", "lavfi", "-i", "anullsrc=r=48000:cl=mono:d=8",
                  "-vf", "setsar=0", "-c:v", "libx264", "-preset", "superfast", "-tune", "zerolatency",
                  "-threads", "3", "-crf", "21", "-maxrate", "1350k", "-bufsize", "1500k",
                  "-pix_fmt", "yuv420p", "-profile:v", "main", "-level:v", "3.1", "-g", "40",
                  "-sc_threshold", "0", "-flags", "+cgop", "-c:a", "aac", "-b:a", "96k",
                  "-bsf:a", r"noise=drop=lt(pts\,0)", "-f", "flv", "pipe:1")


class Fixture(unittest.TestCase):
    def setUp(self):
        self.home = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.host = cli.Host(self.home)
        cli.create(self.host.assets)
        self.control = self.host.assets / "source-WORLD.json"
        self.root = self.home / ".local/share/atlas-fleet/incoming/party-line-goo35/WORLD"
        for path in (self.root.parent.parent, self.root.parent, self.root):
            path.mkdir(mode=0o700, parents=True)
        self.clock = Clock()
        self.origin = 1700000000
        # Camera.probe's delayed pair is 1,2. Stop at the fixture's oldest-age boundary.
        base = self.origin + 36
        self.now = lambda: base + self.clock()
        self.enterContext(patch.object(time, "time", self.now))
        self.take = world.Take("first", "synthetic-a", 10, self.origin, self.origin + 70)
        self.current = self.take
        self.through = self.origin + 8
        self.status = dict(phase="recording", kind="observed-scene-spectator-video", encoderPid=10,
                           video=dict(trackReady=True), audio=dict(mode="game", trackReady=True,
                                                                   source="wb_game.monitor"))

    def observe(self):
        return self.current, self.through, self.status

    def segment(self, raw):
        return world.Segment(self.take, self.take.origin, self.take.origin+8,
                             hashlib.sha256(raw).hexdigest(), True, True, True)

    def delivery(self):
        return world.delivery(self.host, self.take, observe=self.observe)

    def delivery_for_new_take(self):
        self.current = self.take = replace(self.take, name="replacement", generation="synthetic-b")
        return self.delivery()

    def read_pair(self, camera):
        # Use the real isolated reader, with the same synthetic clock as probe.
        camera.bind(self.home)
        code = b"import time\ntime.time = lambda: %r\n" % self.now() + camera.reader.adapter.read_bytes()
        adapter = self.home / (camera.lane + "-" + camera.args[2] + ".py")
        cli.write(adapter, code)
        camera.reader = pvp.Reader(adapter, hashlib.sha256(code).hexdigest(), until=camera.args[-1])
        camera.reader.active = camera.active
        with closing(camera()) as shots:
            return next(shots), next(shots)


class Delivery(Fixture):
    @staticmethod
    def compose(raw, folder, start, sequence, count, *, rotation, muted, overlay):
        assert rotation is None and not muted and overlay
        for i in range(count):
            (folder / f"{i:06d}.mkv").write_bytes(bytes([i]))

    def test_refuse_mismatched_receipts_missing_coverage_and_incomplete_inputs_before_encoding(self):
        raw = b"untrusted input"
        with patch.object(world, "_compose") as compose:
            for i, change in enumerate((dict(complete=False), dict(masked=False), dict(game_only=1),
                                        dict(sha256="wrong"), dict(start=self.origin+2),
                                        dict(take=replace(self.take, generation="old")),
                                        dict(end=self.through+2), dict(end=self.origin+7))):
                self.current = self.take = replace(self.take, name=f"bad{i}")
                with self.subTest(change=change), self.delivery() as producer:
                    with self.assertRaises(ValueError):
                        producer.receive(replace(self.segment(raw), **change), raw)
                    with self.assertRaises(ValueError):
                        producer.receive(self.segment(raw), raw)
                    self.assertEqual(list(producer.target.iterdir()), [])
                    self.assertFalse(self.control.exists())
            compose.assert_not_called()

    def test_owner_stop_identity_and_recorder_outcomes_latch(self):
        for i, change in enumerate((dict(phase="starting_encoder"), dict(phase="stopping"),
                                    dict(phase="stopped"), dict(phase="failed", reason="feed_ended"),
                                    dict(encoderPid=11), dict(video=dict(trackReady=True, recordingError="failed")),
                                    dict(audio=dict(mode="game", trackReady=False)), dict(reason="feed_ended"))):
            self.current = self.take = replace(self.take, name=f"bad{i}")
            with self.subTest(change=change), self.delivery() as producer:
                before = self.status
                self.status = dict(before, **change)
                with self.assertRaises(ValueError):
                    producer.check()
                self.status = before
                with self.assertRaises(ValueError):
                    producer.check()
        with self.delivery_for_new_take() as producer:
            (self.root / "STOP_RECORDING").touch()
            with self.assertRaises(ValueError):
                producer.check()
        self.assertFalse(self.control.exists())

    def test_segment_validation_and_revocation_during_commit(self):
        # Isolate the commit path. The pipeline tests below use the actual codec.
        raw = b"input"

        with patch.object(world, "_compose", self.compose), patch.object(pvp, "encode") as encode:
            with self.delivery() as producer:
                encode.side_effect = [None, None, None, ValueError("bad final block")]
                with self.assertRaisesRegex(ValueError, "bad final block"):
                    producer.receive(self.segment(raw), raw)
                self.assertEqual(list(producer.target.iterdir()), [])
                self.assertFalse(self.control.exists())
            encode.side_effect = None
            with self.delivery_for_new_take() as producer:
                def during_commit():
                    if (producer.target / "000002.mkv").exists():
                        return None
                    return self.observe()
                producer.observe = during_commit
                with self.assertRaises(ValueError):
                    producer.receive(self.segment(raw), raw)
                self.assertFalse((producer.target / "000002.json").exists())
                self.assertFalse(self.control.exists())

    def test_withdraw_at_final_manifest_unlink(self):
        unlink = os.unlink
        with self.delivery() as producer:
            manifest = producer.target / "000003.json"

            def drop(name, *, dir_fd=None):
                if (dir_fd == producer.directory and name.startswith(".world-")
                        and manifest.exists() and manifest.samefile(producer.target / name)):
                    self.assertEqual(manifest.stat().st_nlink, 2)
                    self.assertTrue(self.control.exists())
                    producer.withdraw()
                unlink(name, dir_fd=dir_fd)

            with patch.object(world, "_compose", self.compose), patch.object(pvp, "encode"), \
                    patch.object(os, "unlink", drop), self.assertRaises(ValueError):
                producer.receive(self.segment(b"input"), b"input")
            self.assertTrue((producer.target / "000003.mkv").exists())
            self.assertFalse(manifest.exists())
            self.assertFalse(list(producer.target.glob(".world-*")))
            self.assertFalse(self.control.exists())

    def test_denied_link_rollback_cannot_expose_a_single_link_manifest(self):
        link, unlink = os.link, os.unlink
        with self.delivery() as producer:
            name = "000003.json"

            def interrupted(tmp, final, **kwargs):
                link(tmp, final, **kwargs)
                raise OSError(errno.EIO, "after link")

            def deny(final, **kwargs):
                if final == name:
                    raise PermissionError("rollback denied")
                unlink(final, **kwargs)

            with patch.object(os, "link", interrupted), patch.object(os, "unlink", deny), \
                    self.assertRaisesRegex(PermissionError, "rollback denied"):
                world._commit(producer.directory, name, b"failed", producer.check)
            self.assertEqual((producer.target / name).stat().st_mode & 0o777, 0)
            with self.assertRaises((PermissionError, ValueError)):
                pvp._read(producer.directory, name)

    def test_uncertain_link_rollback_preserves_replacement_and_existing_files(self):
        link = os.link
        with self.delivery() as producer:
            path = producer.target / "000003.json"

            def replace_link(tmp, name, **kwargs):
                link(tmp, name, **kwargs)
                other = producer.target / "other"
                other.write_bytes(b"successor")
                other.chmod(0o600)
                other.replace(path)
                raise OSError(errno.EIO, "after replacement")

            with patch.object(os, "link", replace_link), self.assertRaisesRegex(OSError, "after replacement"):
                world._commit(producer.directory, path.name, b"old", producer.check)
            version = cli.stamp(path)
            with self.assertRaises(FileExistsError):
                world._commit(producer.directory, path.name, b"other", producer.check)
            self.assertEqual(cli.stamp(path), version)
            self.assertEqual(path.read_bytes(), b"successor")
            self.assertEqual(list(producer.target.iterdir()), [path])

    def test_world_can_revoke_its_own_pin_during_rename(self):
        rename = os.replace
        for after in (False, True):
            self.current = self.take = replace(self.take, name=f"paused{after}")
            with self.subTest(after=after), self.delivery() as producer:
                waiting = threading.Event()
                writer = threading.get_ident()
                lock = producer.handoff.lock

                class DirectoryLock:
                    def __enter__(self):
                        if threading.get_ident() != writer:
                            waiting.set()
                        lock.acquire()

                    def __exit__(self, *args):
                        lock.release()

                def interrupted(src, dst, **kwargs):
                    nonlocal loss
                    if after:
                        rename(src, dst, **kwargs)
                    self.current = None
                    loss = pool.submit(producer.check)
                    loss.add_done_callback(lambda _: waiting.set())
                    waiting.wait()
                    if not after:
                        rename(src, dst, **kwargs)
                    self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))

                loss = None
                with ThreadPoolExecutor(max_workers=1) as pool, \
                        patch.object(producer.handoff, "lock", DirectoryLock()), \
                        patch.object(os, "replace", interrupted), self.assertRaises(ValueError):
                    producer.handoff.update(producer.binding, producer._allowed)
                with self.assertRaises(ValueError):
                    loss.result()
                self.assertEqual(list(self.host.assets.iterdir()), [])

    def test_world_can_withdraw_inside_warsong_clearance(self):
        with self.delivery() as producer, ExitStack() as stack:
            with patch.object(world, "_compose", self.compose), patch.object(pvp, "encode"):
                producer.receive(self.segment(b"input"), b"input")
            other = warsong._Handoff(warsong._pin(stack, self.host.assets))
            stack.callback(other.withdraw)
            probe = warsong._pin(stack, self.host.assets)

            def cleared():
                if list(self.host.assets.glob(".source-*")):
                    self.assertTrue(self.control.exists())
                    fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    fcntl.flock(probe, fcntl.LOCK_UN)
                    producer.withdraw()
                return True

            other.update({"take": "other"}, cleared)
            self.assertFalse(self.control.exists())
            self.assertTrue((self.host.assets / "source.json").exists())

    def test_lost_clearance_while_waiting_for_directory_cannot_publish(self):
        flock = fcntl.flock
        with self.delivery() as producer:
            def contend(fd, operation):
                if fd == producer.handoff.folder and operation & fcntl.LOCK_NB and self.current:
                    self.current = None
                    raise BlockingIOError
                flock(fd, operation)

            with patch.object(fcntl, "flock", contend), patch.object(os, "replace") as publish:
                producer.handoff.update(producer.binding, producer._allowed)
            self.assertIsNone(self.current)
            publish.assert_not_called()
            self.assertTrue(producer.handoff.retired)
            self.assertFalse(self.control.exists())

    def test_no_replacement_or_withdrawal_of_another_binding(self):
        with self.delivery() as producer:
            self.control.write_bytes(b"new owner")
            self.control.chmod(0o600)
            with self.assertRaises(ValueError):
                producer.check()
        self.assertEqual(self.control.read_bytes(), b"new owner")

    def test_failed_withdrawal_preserves_successor_and_closes_pin_once(self):
        with self.delivery() as producer:
            handoff = producer.handoff
            handoff.update(producer.binding, producer._allowed)
            original = self.control.read_bytes()
            pin, _ = handoff.published
            with patch.object(os, "unlink", side_effect=PermissionError), self.assertRaises(PermissionError):
                producer.withdraw()
            self.assertTrue(os.path.samestat(os.fstat(pin), self.control.stat()))
            successor = self.host.assets / "next"
            successor.write_bytes(original)
            successor.chmod(0o600)
            successor.replace(self.control)
            version = cli.stamp(self.control)
            producer.withdraw()
            with self.assertRaises(OSError) as closed:
                os.fstat(pin)
            self.assertEqual(closed.exception.errno, errno.EBADF)
            # Reuse the descriptor before the delivery exit callback.
            reused = os.open(self.control, os.O_RDONLY)
            self.addCleanup(os.close, reused)
            self.assertEqual(reused, pin)
        self.assertTrue(os.path.samestat(os.fstat(reused), self.control.stat()))
        self.assertEqual(cli.stamp(self.control), version)

    def test_interrupted_disable_is_reconciled_once_before_a_fresh_take(self):
        chmod, fstat = os.fchmod, os.fstat
        for name in (self.control.name, "source.json"):
            for failure in ("chmod", "stat"):
                with self.subTest(name=name, failure=failure), ExitStack() as stack:
                    path = self.host.assets / name
                    folder = warsong._pin(stack, self.host.assets)
                    handoff = warsong._Handoff(folder, name)
                    handoff.update({"take": "old"}, lambda: True)
                    pin, _ = handoff.published
                    disabled = False

                    def disable(fd, mode):
                        nonlocal disabled
                        self.assertEqual((fd, mode), (pin, 0))
                        self.assertFalse(disabled, "repeated an uncertain chmod")
                        chmod(fd, mode)
                        disabled = True
                        if failure == "chmod":
                            raise OSError(errno.EIO, "chmod result lost")

                    def inspect(fd):
                        if fd == pin and disabled and failure == "stat":
                            raise OSError(errno.EIO, "could not read disabled version")
                        return fstat(fd)

                    with patch.object(os, "fchmod", disable):
                        with patch.object(os, "unlink", side_effect=PermissionError), \
                                patch.object(os, "fstat", inspect), self.assertRaises(OSError):
                            handoff.withdraw()
                        self.assertTrue(disabled)
                        self.assertEqual(path.stat().st_mode & 0o777, 0)
                        handoff.close()
                    self.assertFalse(path.exists())
                    fresh = warsong._Handoff(folder, name)
                    stack.callback(fresh.close)
                    fresh.update({"take": "fresh"}, lambda: True)
                    self.assertEqual(json.loads(path.read_bytes()), {"take": "fresh"})

    def test_persistent_removal_failure_is_reported_with_unusable_control_and_no_pin_leak(self):
        with patch.object(os, "unlink", side_effect=PermissionError("still denied")), \
                self.assertRaisesRegex(PermissionError, "still denied"), self.delivery() as producer:
            producer.handoff.update(producer.binding, producer._allowed)
            pin, _ = producer.handoff.published
            camera = cli.Camera(self.host, "WORLD")
            with self.assertRaises(PermissionError):
                producer.withdraw()
        self.assertFalse(camera.active())
        self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
        self.assertEqual(self.control.stat().st_mode & 0o777, 0)
        with self.assertRaises(OSError) as closed:
            os.fstat(pin)
        self.assertEqual(closed.exception.errno, errno.EBADF)

    def test_uncertain_unlink_does_not_repeat_or_remove_a_replacement(self):
        unlink = os.unlink
        with self.delivery() as producer:
            producer.handoff.update(producer.binding, producer._allowed)
            original = self.control.read_bytes()

            def removed(name, **kwargs):
                unlink(name, **kwargs)
                self.control.write_bytes(original)
                self.control.chmod(0o600)
                raise OSError(errno.EIO, "after unlink")

            with patch.object(os, "unlink", side_effect=removed) as remove, self.assertRaises(OSError):
                producer.withdraw()
            remove.assert_called_once()
            version = cli.stamp(self.control)
        self.assertEqual(cli.stamp(self.control), version)

    def test_uncertain_rename_never_adopts_an_identical_successor(self):
        rename = os.replace
        versions = []

        def replaced(src, dst, **kwargs):
            rename(src, dst, **kwargs)
            successor = self.host.assets / "other"
            successor.write_bytes(self.control.read_bytes())
            successor.chmod(0o600)
            rename(successor, self.control)
            versions.append(cli.stamp(self.control))
            raise OSError(errno.EIO, "after replace")

        with self.delivery() as producer, patch.object(os, "replace", side_effect=replaced) as move:
            with self.assertRaisesRegex(OSError, "after replace"):
                producer.handoff.update(producer.binding, producer._allowed)
        move.assert_called_once()
        self.assertEqual(versions, [cli.stamp(self.control)])
        self.assertEqual(list(self.host.assets.iterdir()), [self.control])

    def test_rename_error_before_and_after_install_never_repeats_or_leaves_a_control(self):
        rename = os.replace
        for installed in (False, True):
            self.current = self.take = replace(self.take, name=f"rename{installed}")

            def fail(src, dst, **kwargs):
                if installed:
                    rename(src, dst, **kwargs)
                raise OSError(errno.EIO, "rename failed")

            with self.subTest(installed=installed):
                with patch.object(os, "replace", side_effect=fail) as move, \
                        self.assertRaisesRegex(OSError, "rename failed"), self.delivery() as producer:
                    producer.handoff.update(producer.binding, producer._allowed)
                move.assert_called_once()
                self.assertEqual(list(self.host.assets.iterdir()), [])

    def test_preserve_prior_control_and_reject_unknown_or_extended_stop(self):
        self.control.write_bytes(b"earlier owner")
        self.control.chmod(0o600)
        with self.assertRaises(ValueError), self.delivery():
            self.fail("unexpected takeover")
        self.assertEqual(self.control.read_bytes(), b"earlier owner")
        for until in (None, True, 0, self.origin):
            with self.assertRaises(ValueError):
                replace(self.take, until=until)
        self.control.unlink()
        with self.delivery() as producer:
            self.current = replace(self.take, until=self.take.until+1)
            with self.assertRaises(ValueError):
                producer.check()


@unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
class Pipeline(Fixture):
    @classmethod
    def setUpClass(cls):
        cls.good, cls.tail = record()
        cls.slate = standby()
        if not os.environ.get("PARTYLINE_TEST_STANDBY"):
            cls.enterClassContext(patch.object(mux, "STANDBY_SHA", hashlib.sha256(cls.slate).hexdigest()))

    def test_original_motion_required_in_every_block_before_composition(self):
        # Keep tone and exact clocks. Lossless input keeps each textured
        # freeze identical even though composing the panel can add noise.
        for n in range(4):
            self.current = self.take = replace(self.take, name=f"freeze{n}")
            video = (f"testsrc2=s=1280x720:r=30:d=8,loop=loop=61:size=1:start={60*n},"
                     "trim=end_frame=240,setpts=N/(30*TB)")
            raw = ffmpeg("-f", "lavfi", "-i", video, "-f", "lavfi", "-i", "sine=r=48000:d=8",
                         "-c:a", "aac", "-ac", "2", "-c:v", "libx264", "-threads", "3",
                         "-preset", "ultrafast", "-qp", "0", "-g", "60", "-sc_threshold", "0",
                         "-f", "matroska", "pipe:1")
            with self.subTest(block=n), self.delivery() as producer:
                world._clocks(raw, 240)
                with self.assertRaises(ValueError):
                    producer.receive(self.segment(raw), raw)
                self.assertFalse(self.control.exists())
                self.assertEqual(list(producer.target.iterdir()), [])

    def test_withdraw_selected_and_queued_shots_while_media_flush_is_paused(self):
        self.withdraw_during_flush("media")

    def test_withdraw_during_world_control_flush(self):
        self.withdraw_during_flush("world")

    def test_withdraw_during_warsong_control_flush(self):
        self.withdraw_during_flush("warsong")

    def test_loss_invalidates_world_before_waiting_for_warsong_rename(self):
        rename, flock = os.replace, fcntl.flock
        waiting = threading.Event()
        with self.delivery() as producer, ExitStack() as stack:
            producer.receive(self.segment(self.good), self.good)
            original = self.control.read_bytes()
            camera = cli.Camera(self.host, "WORLD")
            first, second = self.read_pair(camera)
            feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
            for shot in (first, second):
                feed.offer(shot, feed.epoch)
            cut = feed.select()
            self.assertTrue(feed.still_playing(cut))
            self.assertTrue(second.current(self.now()))
            other = warsong._Handoff(warsong._pin(stack, self.host.assets))
            stack.callback(other.close)
            other_path = self.host.assets / other.name

            def lock(fd, operation):
                if fd == producer.handoff.folder and operation == fcntl.LOCK_EX:
                    waiting.set()
                return flock(fd, operation)

            def publish(src, dst, **kwargs):
                nonlocal loss, version, other_version
                rename(src, dst, **kwargs)
                other_version = cli.stamp(other_path)
                # Warsong still holds the real exclusive directory lock.
                with self.assertRaises(BlockingIOError):
                    flock(producer.handoff.folder, fcntl.LOCK_EX | fcntl.LOCK_NB)
                self.current = None
                loss = pool.submit(producer.check)
                loss.add_done_callback(lambda _: waiting.set())
                waiting.wait()
                self.assertFalse(camera.active())
                self.assertFalse(feed.still_playing(cut))
                self.assertFalse(second.current(self.now()))
                self.assertIsNone(feed.select())
                self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
                with self.assertRaises(cli.Problem):
                    camera.probe(self.slate)
                # Another owner installs identical bytes before cleanup gets
                # the lock. The old pin must not invalidate the successor.
                successor = self.host.assets / "successor"
                successor.write_bytes(original)
                successor.chmod(0o600)
                rename(successor, self.control)
                version = cli.stamp(self.control)

            loss = version = other_version = None
            with ThreadPoolExecutor(max_workers=1) as pool, patch.object(fcntl, "flock", lock), \
                    patch.object(os, "replace", publish):
                other.update({"take": "other"}, lambda: True)
                with self.assertRaises(ValueError):
                    loss.result()
            self.assertEqual(cli.stamp(other_path), other_version)
        self.assertEqual(cli.stamp(self.control), version)

    def test_loss_and_uncertain_manifest_link_cannot_commit_a_late_block(self):
        link = os.link
        with self.delivery() as producer:
            manifest = producer.target / "000003.json"

            def interrupted(tmp, name, **kwargs):
                link(tmp, name, **kwargs)
                if name == manifest.name:
                    self.assertEqual(manifest.stat().st_nlink, 2)
                    self.assertTrue(self.control.exists())
                    producer.withdraw()
                    raise OSError(errno.EIO, "link result lost")

            with patch.object(os, "link", interrupted), self.assertRaisesRegex(OSError, "link result lost"):
                producer.receive(self.segment(self.good), self.good)
        self.assertFalse(self.control.exists())
        self.assertTrue(manifest.with_suffix(".mkv").exists())
        self.assertFalse(list(producer.target.glob(".world-*")))
        self.clock.sleep(2)  # Block 3 now meets the reader's existing delay.
        identity = producer.binding["device"], producer.binding["inode"]
        with self.assertRaises(FileNotFoundError):
            pvp.prepare(str(producer.target), identity, self.take.name, self.origin,
                        self.take.until, 3, lane="WORLD")
        self.assertFalse(manifest.exists())

    def test_loss_with_failed_lock_or_unlink_disables_shots_and_reconciles_on_exit(self):
        for error in (errno.ENOLCK, errno.EACCES):
            self.current = self.take = replace(self.take, name=f"loss{error}")
            with self.subTest(error=error):
                with self.delivery() as producer:
                    producer.receive(self.segment(self.good), self.good)
                    camera = cli.Camera(self.host, "WORLD")
                    first, second = self.read_pair(camera)
                    feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
                    for shot in (first, second):
                        feed.offer(shot, feed.epoch)
                    cut = feed.select()
                    self.assertTrue(feed.still_playing(cut))
                    self.assertTrue(second.current(self.now()))
                    self.current = None
                    with ExitStack() as fault:
                        if error == errno.ENOLCK:
                            fault.enter_context(patch.object(fcntl, "flock", side_effect=OSError(error, "lock")))
                        else:
                            fault.enter_context(patch.object(os, "unlink", side_effect=PermissionError(error, "unlink")))
                        with self.assertRaises(OSError) as failed:
                            producer.check()
                    self.assertEqual(failed.exception.errno, error)
                    self.assertFalse(camera.active())
                    self.assertFalse(feed.still_playing(cut))
                    self.assertFalse(second.current(self.now()))
                    self.assertIsNone(feed.select())
                    self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
                self.assertFalse(self.control.exists())

    def test_failed_stat_after_control_rename_cannot_leave_a_readable_release(self):
        rename, fstat = os.replace, os.fstat
        moved = None

        def publish(src, dst, **kwargs):
            nonlocal moved
            rename(src, dst, **kwargs)
            moved = self.control.stat()

        def fail(fd):
            nonlocal moved
            info = fstat(fd)
            if moved and os.path.samestat(moved, info):
                moved = None
                raise OSError(errno.EIO, "after rename")
            return info

        with self.delivery() as producer:
            with patch.object(os, "replace", publish), patch.object(os, "fstat", fail), \
                    self.assertRaisesRegex(OSError, "after rename"):
                producer.receive(self.segment(self.good), self.good)
            self.assertTrue(producer.retired)
            self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
        self.assertEqual(list(self.host.assets.iterdir()), [])

    def withdraw_during_flush(self, stage):
        paused, resume = threading.Event(), threading.Event()
        fsync = os.fsync
        with self.delivery() as producer, ExitStack() as stack:
            # Test the directory lock through a distinct open file description.
            probe = warsong._pin(stack, self.host.assets)
            work = (producer.receive, self.segment(self.good), self.good)
            if stage == "warsong":
                producer.receive(self.segment(self.good), self.good)
                other = warsong._Handoff(warsong._pin(stack, self.host.assets))
                stack.callback(other.withdraw)
                work = (other.update, {"take": "other"}, lambda: True)
                directory, visible = other.folder, self.host.assets / "source.json"
            elif stage == "world":
                directory, visible = producer.handoff.folder, self.control
            else:
                directory, visible = producer.directory, producer.target / "000003.mkv"

            def flush(fd):
                if fd == directory and visible.exists() and not paused.is_set():
                    paused.set()
                    resume.wait()
                fsync(fd)

            with patch.object(os, "fsync", flush), ThreadPoolExecutor(max_workers=1) as pool:
                writer = pool.submit(*work)
                writer.add_done_callback(lambda _: paused.set())
                paused.wait()
                try:
                    if writer.done():
                        writer.result()
                        self.fail(f"missed the {stage} flush")
                    camera = cli.Camera(self.host, "WORLD")
                    first, second = self.read_pair(camera)
                    feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
                    for shot in (first, second):
                        feed.offer(shot, feed.epoch)
                    cut = feed.select()
                    self.assertTrue(feed.still_playing(cut))
                    self.assertTrue(second.current(self.now()))
                    # Fail deterministically instead of deadlocking if the
                    # blocked writer still owns the withdrawal lock.
                    self.assertTrue(producer.lock.acquire(blocking=False), "flush blocks withdrawal")
                    producer.lock.release()
                    fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    fcntl.flock(probe, fcntl.LOCK_UN)
                    original = self.control.read_bytes()
                    if stage == "warsong":
                        other_version = cli.stamp(visible)
                    producer.withdraw()
                    self.assertFalse(camera.active())
                    self.assertFalse(feed.still_playing(cut))
                    self.assertFalse(second.current(self.now()))
                    self.assertIsNone(feed.select())
                    self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
                    self.assertFalse(writer.done())
                    self.assertFalse(self.control.exists())
                    self.control.write_bytes(original)
                    self.control.chmod(0o600)
                    version = cli.stamp(self.control)
                finally:
                    resume.set()
                if stage == "warsong":
                    writer.result()
                    self.assertEqual(cli.stamp(visible), other_version)
                else:
                    with self.assertRaises(ValueError):
                        writer.result()
                    self.assertFalse((producer.target / "000003.json").exists())
        self.assertEqual(cli.stamp(self.control), version)

    def test_flushed_final_and_full_length_loss_overlap_are_not_committed(self):
        count = ffmpeg("-f", "matroska", "-i", "pipe:0", "-an", "-vf", "scale=160:90,format=gray",
                       "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1", data=self.tail)
        self.assertEqual(len(count), 63*160*90)
        with self.delivery() as producer:
            self.status.update(phase="failed", reason="feed_ended")
            with self.assertRaises(ValueError):
                producer.receive(self.segment(self.tail), self.tail)
            self.assertFalse(self.control.exists())
            self.assertEqual(list(producer.target.iterdir()), [])
        self.status.pop("reason")
        self.status["phase"] = "recording"
        with self.delivery_for_new_take() as producer:
            # A closure flag alone cannot turn a flushed extra tail into one complete block.
            tail = replace(self.segment(self.tail), end=self.origin+2)
            with self.assertRaises(ValueError):
                producer.receive(tail, self.tail)
            self.assertEqual(list(producer.target.iterdir()), [])
        self.current = self.take = replace(self.take, name="overlap")
        # Even a cut that fits the codec contract still crosses the last
        # verified picture. 48 good frames followed by 12 repeated frames.
        overlap = ffmpeg("-i", "pipe:0", "-t", "2", "-c", "copy", "-f", "matroska",
                         "pipe:1", data=self.tail)
        world._clocks(overlap, 60)
        self.through = self.origin + 48/30
        with self.delivery() as producer, patch.object(world, "_compose") as compose:
            with self.assertRaises(ValueError):
                producer.receive(replace(self.segment(overlap), end=self.origin+2), overlap)
            compose.assert_not_called()
            self.assertEqual(list(producer.target.iterdir()), [])
            self.assertFalse(self.control.exists())

    def check_media(self, target):
        panels = []
        for n in (1, 2):
            base = target / f"{n:06d}"
            row = json.loads(base.with_suffix(".json").read_bytes())
            raw = base.with_suffix(".mkv").read_bytes()
            self.assertEqual([row[k] for k in ("source", "audioSource", "panel")], ["WORLD"]*3)
            self.assertEqual(row["startUtc"], pvp._utc(self.origin+n*2))
            self.assertEqual(row["sha256"], hashlib.sha256(raw).hexdigest())
            pvp._probe(raw)
            pcm = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=raw))
            self.assertEqual(len(pcm), 2*96000)
            for channel in (pcm[0::2], pcm[1::2]):
                self.assertGreater(tone_level(channel, 1000), 1000)
            rgb = ffmpeg("-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "rgb24",
                         "-f", "rawvideo", "pipe:1", data=raw)
            # Coded red then blue center mark, the bottom mask stays black.
            pos = (1280*250+550)*3
            self.assertGreater(rgb[pos + (0 if n == 1 else 2)], 220)
            self.assertLess(max(rgb[1280*660*3:]), 10)
            # Both the World label and the offline team strip are visible.
            panel = rgb[:1280*64*3]
            for x, width in ((24, 90), (175, 400), (795, 175), (1010, 145)):
                self.assertTrue(any(max(panel[(y*1280+x)*3:(y*1280+x+width)*3]) > 160
                                    for y in range(19, 42)))
            panels.append(panel)
        self.assertNotEqual(*panels)

    def test_probe_queue_loss_silent_standby_and_fresh_pair(self):
        splicer = mux.Splicer(self.slate)
        feed = sender.Feed(splicer, self.clock, self.now)
        other = self.host.assets / "source-INSTANCE.json"
        other.write_bytes(b"untouched")
        with self.delivery() as producer:
            producer.receive(self.segment(self.good), self.good)
            self.check_media(producer.target)
            camera = cli.Camera(self.host, "WORLD")
            camera.probe(self.slate)
            first, second = self.read_pair(camera)
            self.assertEqual((first.sequence, second.sequence), (1, 2))
            self.assertNotEqual(first.flv, second.flv)
            feed.offer(first, feed.epoch)
            self.assertIsNone(feed.select())
            feed.offer(second, feed.epoch)
            self.check_loss(producer, feed, splicer)
            self.assertFalse(camera.active())
            self.assertFalse(second.current(self.now()))
            self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))
            self.current = self.take
            with self.assertRaises(ValueError):
                producer.check()
            self.assertFalse(self.control.exists())
        self.assertEqual(other.read_bytes(), b"untouched")
        with self.assertRaises(FileExistsError), self.delivery():
            self.fail("old take was reopened")
        self.origin += int(self.clock())
        self.through = self.origin+8
        self.take = replace(self.take, origin=self.origin)
        with self.delivery_for_new_take() as replacement:
            fresh, final = record(hue=90, frequency=1600)
            replacement.receive(self.segment(fresh), fresh)
            self.assertFalse(first.current(self.now()))
            self.assertFalse(second.current(self.now()))
            camera = cli.Camera(self.host, "WORLD")
            a, b = self.read_pair(camera)
            feed.offer(a, feed.epoch)
            self.assertIsNone(feed.select())
            feed.offer(b, feed.epoch)
            cut = feed.select()
            self.assertEqual(cut.item.stream, a.stream)
            self.assertFalse(cut.continuous)
            self.assertNotEqual(cut.item.flv, first.flv)
            sound = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=a.flv))
            self.assertGreater(tone_level(sound, 1600), 1000)
            self.assertLess(tone_level(sound, 1000), 10)
            self.through = self.origin+10
            self.status.update(phase="failed", reason="feed_ended")
            with self.assertRaises(ValueError):
                replacement.receive(replace(self.segment(final), start=self.origin+8, end=self.origin+10),
                                    final)
            self.assertFalse(camera.active())
            self.assertFalse(feed.still_playing(cut))
            self.assertIsNone(feed.select())
            self.assertFalse((replacement.target / "000004.json").exists())

    def check_loss(self, producer, feed, splicer):
        output = bytearray()
        events = []
        test = self

        class Sink:
            def __init__(self, *_):
                self.lost = False

            def put(self, raw, *, begin, resume=None):
                if not self.lost and test.clock() >= 3:
                    self.lost = True
                    test.assertEqual(len(feed.pending), 1)
                    test.current = replace(test.take, generation="different body")
                    with test.assertRaises(ValueError):
                        producer.check()
                    test.assertFalse(test.control.exists())
                if not begin():
                    return False
                output.extend(raw)
                return True

            def close(self):
                pass

        with patch.object(sender, "Feed", return_value=feed):
            sender.broadcast(secret(), self.slate, {"WORLD": None}, self.clock.window(6),
                             lambda *args: events.append(args), connect=Sink)
        self.assertIn(("program", 1, "WORLD"), events)
        self.assertFalse(feed.pending)
        rows = [(k, ms, b) for k, ms, b in mux.tags(bytes(output)) if b[1] == 1]
        video = [b for k, ms, b in rows if k == mux.VIDEO and ms >= 3000]
        self.assertEqual(video, list(splicer.loop[1].video[:20] + splicer.loop[2].video))
        self.assertEqual({b for k, ms, b in rows if k == mux.AUDIO and ms >= 3000}, {splicer.silence})
        pcm = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=bytes(output)))
        self.assertGreater(tone_level(pcm[105600:134400], 1000), 1000)
        self.assertTrue(len(pcm) >= 6*48000)
        self.assertFalse(any(pcm[3*48000:]))


if __name__ == "__main__":
    unittest.main()
