"""CPU-only source, path, timestamp and owned-lifecycle checks. No native launch."""

from contextlib import nullcontext, redirect_stderr
from hashlib import sha256
from io import StringIO
import json
import os
from pathlib import Path
import runpy
import select
import signal
import stat
import subprocess
import sys
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch

from spectator import gpu_capture
from spectator.gpu_capture import (DEVICE, GPU_FILES, RUNTIME_FILES, GpuCapture, copy_game_data,
                                   copied_profile_is_private, prepare_prefix, synthetic_input,
                                   validate_video, verify_runtime)
from spectator.package_recorder import stage
from spectator.video_settings import VideoSettings
from partyline import cli, gpu, gpu_worker, mux, pvp, sender


class OffscreenRecorderTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.observer = self.root / "observer"
        self.observer.write_text("not executed")
        self.observer.chmod(0o700)
        self.package = self.root / "package"
        stage(self.observer, self.package)
        self.video = VideoSettings(960, 600, 30, 30, 30, None, False)

    def test_scene_receiver_requires_explicit_warcraftbuddy_battleground_generation(self):
        from partyline import scene_receiver as receiver

        with patch.object(Path, "home", return_value=self.root):
            for source in (None, ("", 489), ("", 529), ("", 30), ("new", 530), ("new", "489"),
                           ("new", "529"), ("new", 529.0), ("new", "30"), ("new", 30.0)):
                with self.subTest(source=source), self.assertRaises(ValueError):
                    receiver.SceneReceiver("PVP", warcraftbuddy=source)
            for lane in ("INSTANCE", "WORLD"):
                with self.assertRaises(ValueError):
                    receiver.SceneReceiver(lane, warcraftbuddy=("new", 489))
                self.assertEqual(receiver.SceneReceiver(lane).output.name, lane)
            for map_id, extra in ((489, {}), (529, {"mapId": 529}), (30, {"mapId": 30})):
                with (self.subTest(map_id=map_id),
                      receiver.SceneReceiver("PVP", warcraftbuddy=("new", map_id)) as camera):
                    block = SimpleNamespace(lane="PVP", generation="previous", take="a"*32,
                                            sequence=0, origin=100, manifest=b'{"until":200}')
                    folder = camera.output / block.take
                    arm = Mock(return_value=True)
                    revocation = (-1, arm)
                    with self.assertRaises(ValueError):
                        camera.offer(block, folder, lambda: True, revocation)
                    block.generation = "new"
                    with self.assertRaises(ValueError):
                        camera.offer(block, folder, lambda: True, revocation)
                    arm.assert_not_called()
                    with patch.object(receiver, "_Take") as take:
                        block.manifest = b'{"until":"owner-stop"}'
                        with self.assertRaises(ValueError):
                            camera.offer(block, folder, lambda: True, -1)
                        with self.assertRaises(ValueError):
                            camera.offer(block, folder, lambda: True, (-1, lambda fn: False))
                        take.return_value.offer.assert_not_called()
                        take.return_value.binding = {}
                        take.return_value.offer.side_effect = lambda *_: self.assertEqual(
                            take.return_value.binding, extra)
                        camera.offer(block, folder, lambda: True, revocation)
                        arm.assert_called_once_with(take.return_value.control.invalidate)
                        take.return_value.offer.assert_called_once()
                        block.generation = "next"
                        with self.assertRaises(ValueError):
                            camera.offer(block, folder, lambda: True, revocation)
                        take.return_value.stop.set.assert_called_once()
                        take.return_value.offer.assert_called_once()

    def test_scene_preparation_needs_current_positive_pair_but_airtime_still_waits(self):
        from partyline import scene_receiver as receiver

        # No frames or live directories. Only exercise seal ordering, the
        # grant callback and the independent playout clock.
        for now, pair in ((106, (1, 2)), (125, (3, 4))):
            with self.subTest(now=now), tempfile.TemporaryFile() as pin:
                control = Mock(published=None)
                control.lost.return_value = False
                take = SimpleNamespace(generation="owner", name="take", origin=100,
                                       sequence=0, seals={}, revoked=pin.fileno(), directory=1,
                                       check=Mock(), until="owner-stop", binding={}, control=control,
                                       cutoff=receiver.pvp.Cutoff("owner-stop"))

                def grant(binding, allowed, stopped):
                    self.assertTrue(allowed())
                    self.assertFalse(stopped())
                    control.published = True

                control.grant.side_effect = grant
                with (patch.object(receiver.time, "time", return_value=now),
                      patch.object(receiver, "_seal", side_effect=lambda b, *_: b.sequence),
                      patch.object(receiver.warsong, "_verify_files") as verify):
                    for n in range(pair[1] + 1):
                        control.grant.assert_not_called()
                        block = SimpleNamespace(generation="owner", take="take", origin=100, sequence=n)
                        receiver._Take.offer(take, block, lambda: True, pin.fileno())
                    control.grant.assert_called_once()
                    self.assertEqual([args.args[1] for args in verify.call_args_list], [0, *pair])
        shot = receiver.pvp.Shot(2, 106, b"", 104, "owner-stop", muted=True)
        self.assertFalse(shot.current(120.999))
        self.assertTrue(shot.current(121))

    @staticmethod
    def _exit_during_grant(root, pipe, binding=None):
        from partyline import scene_receiver as receiver

        read, writer = os.pipe()
        folder = os.open(root, os.O_DIRECTORY)
        control = receiver._Control(folder, "INSTANCE", read, receiver.warsong._Stop())
        chmod = os.fchmod

        def interrupt(pin, mode):
            if mode != 0o600:
                raise AssertionError("unexpected operation before grant")
            if binding is not None:
                # Stop only our disposable guard and confirm it cannot
                # perform even its first loss check before the reader.
                pid = control.child.pid
                pipe.send((control.name, pid))
                pipe.recv()
                os.kill(pid, signal.SIGSTOP)
                if not os.WIFSTOPPED(os.waitpid(pid, os.WUNTRACED)[1]):
                    raise AssertionError("guard did not stop")
                try:
                    control.invalidate()  # Producer detach, before EOF.
                    os.close(writer)
                    chmod(pin, mode)
                    os._exit(0)  # No post-grant check or writer cleanup.
                finally:
                    os.kill(pid, signal.SIGCONT)
            # The last stop check has passed. Revoke while still hidden and
            # wait until the guard has observed loss under the writer's lock.
            os.close(writer)
            control.listener.join()
            if control.child.stdout.read() != b"":
                raise AssertionError("guard failed to signal loss")
            pipe.send((control.name, control.child.pid))
            pipe.recv()
            chmod(pin, mode)
            os._exit(0)  # No writer cleanup or post-grant check.

        with patch.object(os, "fchmod", interrupt):
            control.grant(binding or {}, lambda: True, control.lost)
        raise AssertionError("grant never reached the final write")

    def test_scene_reader_rejects_late_grant_before_guard_can_run(self):
        import multiprocessing
        import select
        from partyline import cli

        host = cli.Host(self.root)
        cli.create(host.assets)
        take = "a" * 32
        target = cli.create(self.root / ".local/share/atlas-fleet/incoming/party-line-goo35"
                           / "INSTANCE" / take)
        info = target.stat()
        binding = dict(take=take, device=info.st_dev, inode=info.st_ino,
                       origin=100, until="owner-stop")
        path = host.assets / cli.CONTROLS["INSTANCE"]
        # Prove the same real reader accepts these fields and directory.
        path.write_text(json.dumps(binding))
        path.chmod(0o600)
        self.assertEqual(cli.Camera(host, "INSTANCE").args[2], take)
        path.unlink()

        ctx = multiprocessing.get_context("spawn")
        reader, writer = ctx.Pipe()
        process = ctx.Process(target=self._exit_during_grant, args=(host.assets, writer, binding))
        process.start()
        writer.close()
        guard = None
        try:
            name, pid = reader.recv()
            guard = os.pidfd_open(pid)
            self.addCleanup(os.close, guard)
            self.assertEqual(path.name, name)
            original = path.lstat()
            self.assertEqual(stat.S_IMODE(original.st_mode), 0)
            reader.send("pause guard and revoke")
            process.join()
            self.assertEqual(process.exitcode, 0)
            self.assertFalse(select.select([guard], [], [], 0)[0])
            current = path.lstat()
            self.assertTrue(os.path.samestat(original, current))
            self.assertEqual(stat.S_IMODE(current.st_mode), 0o600)
            with self.assertRaisesRegex(cli.Problem, "Oversized control"):
                cli.Camera(host, "INSTANCE")
        finally:
            reader.close()
            if guard is not None:
                try:
                    signal.pidfd_send_signal(guard, signal.SIGCONT)
                except ProcessLookupError:
                    pass
            process.join()
        select.select([guard], [], [])

    def test_scene_guard_outlives_late_grant_and_never_disables_replacement(self):
        import multiprocessing
        import select

        ctx = multiprocessing.get_context("spawn")
        reader, writer = ctx.Pipe()
        process = ctx.Process(target=self._exit_during_grant, args=(self.root, writer))
        process.start()
        writer.close()
        try:
            name, pid = reader.recv()
            guard = os.pidfd_open(pid)
            self.addCleanup(os.close, guard)
            path = self.root / name
            original = path.rename(self.root / "original")
            self.assertEqual(stat.S_IMODE(original.stat().st_mode), 0)
            path.write_bytes(b"replacement")
            path.chmod(0o600)
            reader.send("resume")
        finally:
            reader.close()
            process.join()
        self.assertEqual(process.exitcode, 0)
        select.select([guard], [], [])
        self.assertEqual(stat.S_IMODE(original.stat().st_mode), 0)
        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
        self.assertEqual(path.read_bytes(), b"replacement")

    def test_scene_invalidation_retires_only_the_pinned_control(self):
        from partyline import scene_receiver as receiver

        for replace in (False, True):
            with self.subTest(replace=replace):
                read, writer = os.pipe()
                folder = os.open(self.root, os.O_DIRECTORY)
                stop = receiver.warsong._Stop()
                control = receiver._Control(folder, "INSTANCE", read, stop)
                path = self.root / control.name
                try:
                    control.grant({"take": "active"}, lambda: True, control.lost)
                    receiver.cli.stamp(path)
                    original = path
                    if replace:
                        original = path.rename(self.root / "retired")
                        path.write_bytes(b"replacement")
                        path.chmod(0o600)
                    control.invalidate()
                    with self.assertRaisesRegex(receiver.cli.Problem, "Oversized control"):
                        receiver.cli.stamp(original)
                finally:
                    os.close(writer)
                    try:
                        control.close()
                    finally:
                        os.close(folder)
                        os.close(read)
                if replace:
                    receiver.cli.stamp(path)
                    self.assertEqual(path.read_bytes(), b"replacement")
                else:
                    self.assertFalse(path.exists())

    def runtime_wine_inf(self, runtime):
        wine_inf = runtime / "files/share/wine/wine.inf"
        wine_inf.parent.mkdir(parents=True)
        wine_inf.write_text("synthetic installed Wine initialization recipe")
        return wine_inf

    def launcher(self, *options, session="aw-synthetic", observed=True, display="offscreen", name="Nvenc"):
        argv = [str(self.package / "record_view.py"), name, "20001", "10001", session,
                display, "127.0.0.52", *options]
        if observed:
            argv += ["--observed-packets", str(self.root / "synthetic-source.ndjson")]
        env = {"WB_VIEWER_TEMPLATE": str(self.root / "template"), "WB_PROTON": str(self.root / "proton/proton")}
        if display == "desktop":
            env["DISPLAY"] = ":212"
        with patch.dict(os.environ, env, clear=True), patch.object(sys, "argv", argv):
            return runpy.run_path(str(self.package / "record_view.py"))

    def test_offscreen_requires_exact_source_and_identity_before_launch(self):
        for observed, session in ((False, "aw-synthetic"), (True, "auto"), (True, "")):
            with self.subTest(observed=observed, session=session), redirect_stderr(StringIO()):
                with self.assertRaises(SystemExit):
                    self.launcher("--party-chat", observed=observed, session=session)
        self.assertFalse(list(self.package.glob("view-*")))

    def test_battleground_strip_keeps_pve_titles_and_actual_view_status(self):
        # Observe the text sent to the strip without a display, camera or encoder.
        pil = Mock()
        pil.Image.new.return_value.width = 1280
        draw = pil.ImageDraw.Draw.return_value
        draw.textlength.return_value = 100
        muted = gpu_worker.Cut(SimpleNamespace(muted=True), (), (), b"")
        with patch.dict(sys.modules, {"PIL": pil}):
            for selected, ready, status in (
                    ({"PVP": muted}, (), "Main view  /  Muted"),
                    ({"WORLD": muted, "PVP": muted}, (), "Second view  /  Muted"),
                    ({"INSTANCE": muted}, ("PVP",), "Ready"),
                    ({}, (), "Picture unavailable")):
                with self.subTest(status=status):
                    draw.text.reset_mock()
                    gpu_worker.strip(MagicMock(), selected, ready)
                    text = [call.args[1] for call in draw.text.call_args_list]
                    self.assertCountEqual(text[::2], ["World PvE", "Dire Maul West", "Battlegrounds"])
                    self.assertEqual(text[text.index("Battlegrounds") + 1], status)

    def test_battleground_binding_rejects_other_lanes_and_revokes_on_loss(self):
        host = cli.Host(self.root)
        host.assets.mkdir(parents=True, mode=0o700)
        for lane, name in cli.CONTROLS.items():
            folder = self.root / ".local/share/atlas-fleet/incoming/party-line-goo35" / lane / "fresh"
            folder.mkdir(parents=True, mode=0o700)
            control = host.assets / name
            binding = dict(take=folder.name, device=folder.stat().st_dev, inode=folder.stat().st_ino,
                           origin=100, until="owner-stop")
            cli.write(control, json.dumps(binding).encode())
            control.chmod(0o600)
            shot = pvp.Shot(2, 106, b"", 104, "owner-stop", muted=True)
            original = cli.Camera(host, lane).bound(shot)
            self.assertTrue(original.current(121))
            for map_id in (529, 30):
                with self.subTest(lane=lane, map_id=map_id):
                    extended = dict(binding, mapId=map_id)
                    replacement = control.with_suffix(".next")
                    cli.write(replacement, json.dumps(extended).encode())
                    replacement.chmod(0o600)
                    replacement.replace(control)
                    self.assertFalse(original.current(121))
                    if lane != "PVP":
                        with self.assertRaises(cli.Problem):
                            cli.Camera(host, lane)
                        continue
                    current = cli.Camera(host, lane).bound(shot)
                    self.assertTrue(current.current(121))
                    control.chmod(0)
                    self.assertFalse(current.current(121))
                    control.chmod(0o600)
                    self.assertFalse(current.current(121))
                    for invalid in (dict(mapId=489), dict(mapId=530), dict(mapId=str(map_id)),
                                    dict(mapId=float(map_id)), dict(until=2**62), dict(title="custom")):
                        control.write_text(json.dumps(extended | invalid))
                        with self.assertRaises(cli.Problem):
                            cli.Camera(host, lane)

    def test_scene_audio_requires_filtered_full_ui_and_keeps_archive_silent(self):
        flags = ("--observation-only", "--select-observation", "--scene-audio")
        spec = dict(name="World", session="aw-123", observed=False)
        for extra in ((), ("--full-game-ui", "--audio", "game")):
            with redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.launcher(*flags, *extra, **spec)
        recorder = self.launcher(*flags, "--full-game-ui", **spec)
        self.addCleanup(recorder["observation_clock"].close)
        self.assertTrue(recorder["args"].scene_audio)
        self.assertEqual(recorder["args"].audio, "none")

        configure = recorder["scene_sound_config"]
        original = ('SET EnableVoiceChat "1"\n SET EnableMicrophone "1"\n'
                    'SET Sound_EnableMusic "1"\nSET Sound_OutputDriverName "external"\n'
                    'SET Sound_EnableSFX "0"\nSET gxWindow "1"\n')
        disabled = configure(original, False)
        self.assertIn('SET Sound_EnableAllSound "0"', disabled)
        playback = configure(disabled, True)
        self.assertEqual(configure(playback, True), playback)
        self.assertNotIn("external", playback)
        for key in ("EnableVoiceChat", "EnableMicrophone", "Sound_EnableMusic"):
            self.assertIn(f'SET {key} "0"', playback)
            self.assertNotIn(f'SET {key} "1"', playback)
        for key in ("Sound_EnableAllSound", "Sound_EnableSFX", "Sound_EnableAmbience", "gxWindow"):
            self.assertIn(f'SET {key} "1"', playback)

    def test_full_game_ui_only_for_exact_muted_pvp_selection(self):
        args = ("--observation-only", "--select-observation", "--full-game-ui")
        spec = dict(name="PvP", session="spc1-" + "a" * 32, observed=False)
        for change in (dict(name="World"), dict(display="desktop"), dict(session="auto"),
                       dict(session="another"), dict(observed=True)):
            with self.subTest(change=change), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.launcher(*args, **(spec | change))
        for extra in (("--party-chat",), ("--event-feed",), ("--ui-source", ".")):
            with self.subTest(extra=extra), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.launcher(*args, *extra, **spec)
        recorder = self.launcher(*args, **spec)
        self.addCleanup(recorder["observation_clock"].close)
        self.assertTrue(recorder["FILTERED_GPU"] and recorder["args"].full_game_ui)

    def test_full_game_ui_pvp_take_can_carry_game_sound(self):
        recorder = self.launcher("--observation-only", "--select-observation", "--full-game-ui", "--audio", "game",
                                 name="PvP", session="spc1-" + "a" * 32, observed=False)
        self.addCleanup(recorder["observation_clock"].close)
        self.assertEqual(recorder["args"].audio, "game")
        # The viewer template keeps sound off; a take asked for game sound turns it on.
        config = recorder["copied_sound_config"](
            'SET Sound_EnableAllSound "0"\nSET Sound_EnableSFX "0"\nSET Sound_EnableMusic "0"\n'
            'SET Sound_EnableAmbience "0"\nSET Sound_MasterVolume "0.5"\n')
        for key in ("sound_enableallsound", "sound_enablesfx", "sound_enablemusic", "sound_enableambience"):
            self.assertIn(f'SET {key} "1"', config)
            self.assertNotIn(f'SET {key} "0"', config)
        self.assertIn('SET sound_mastervolume "0.5"', config)

    def test_full_game_ui_pvp_reaps_observer_before_wine_closes_the_world(self):
        from spectator.warcraft_handoff import _children_closed
        for alias, prior in (("PvP", None), ("PvP", 1), ("World", None), ("West", None)):
            with self.subTest(alias=alias, prior=prior):
                session = "spc1-" + "a" * 32 if alias == "PvP" else "aw-12345"
                recorder = self.launcher("--observation-only", "--select-observation",
                                         "--full-game-ui", name=alias, session=session, observed=False)
                cleanup = recorder["cleanup"]
                (recorder["WORK"] / ".proton/pfx").mkdir(parents=True, exist_ok=True)
                observer = Mock(poll=Mock(return_value=prior))
                children = {"display": Mock(), "observer": observer, "renderer": Mock(),
                            "private_watch": Mock()}
                for role in ("display", "renderer", "private_watch"):
                    children[role].poll.return_value = None
                    children[role].wait.return_value = -signal.SIGTERM

                def reap(timeout):
                    observer.poll.return_value = -signal.SIGTERM
                    return -signal.SIGTERM

                def stop_wine(*args, **kwargs):
                    if observer.poll() is None:
                        # The watched observer sees a game socket EOF.
                        observer.poll.return_value = 1
                    return SimpleNamespace(returncode=0)

                observer.wait.side_effect = reap
                with patch.dict(cleanup.__globals__, {"children": children}), \
                        patch.object(subprocess, "run", side_effect=stop_wine) as wine:
                    receipt = cleanup({})
                wine.assert_called_once()
                children["renderer"].send_signal.assert_called_once_with(signal.SIGTERM)
                if alias == "PvP" and prior is None:
                    observer.send_signal.assert_called_once_with(signal.SIGTERM)
                    observer.wait.assert_called_once_with(timeout=5)
                    self.assertEqual(receipt["observer"], dict(action="SIGTERM", returncode=-signal.SIGTERM))
                else:
                    observer.send_signal.assert_not_called()
                    self.assertEqual(receipt["observer"], dict(action="already_exited", returncode=1))
                self.assertEqual(_children_closed(dict(receipt, gpu_finalize={}, final_media={})),
                                 alias == "PvP" and prior is None)

    def test_full_game_ui_pve_requires_muted_filtered_selection_and_matching_session(self):
        args = ("--observation-only", "--select-observation", "--full-game-ui")
        for alias in ("World", "West"):
            spec = dict(name=alias, session="aw-12345", observed=False)
            recorder = self.launcher(*args, **spec)
            self.addCleanup(recorder["observation_clock"].close)
            self.assertTrue(recorder["FILTERED_GPU"] and recorder["args"].full_game_ui)
            self.assertEqual((recorder["NAME"], recorder["SESSION"], recorder["args"].audio),
                             (alias, spec["session"], "none"))
            for change in (dict(name="PvP"), dict(name="Other"), dict(session="auto"),
                           dict(session="spc1-" + "a" * 32), dict(session="aw-"),
                           dict(display="private"), dict(display="desktop"), dict(observed=True)):
                with self.subTest(alias=alias, change=change), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                    self.launcher(*args, **(spec | change))
            for extra in (("--audio", "game"), ("--listen-game-audio",), ("--party-chat",),
                          ("--event-feed",), ("--ui-source", "."), ("--spool-dir", ".")):
                with self.subTest(alias=alias, extra=extra), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                    self.launcher(*args, *extra, **spec)
            with redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.launcher("--observation-only", "--full-game-ui", **spec)
        self.assertFalse(list(self.package.glob("view-*")))

    def filtered(self):
        recorder = self.launcher("--observation-only", "--select-observation", observed=False)
        clock = recorder["observation_clock"]
        clock.selected.stage = "attached"
        clock.watch = Mock()
        clock.watch.poll.return_value = [(1, select.EPOLLIN)]
        return recorder, clock

    def test_filtered_reader_pins_the_observer_before_the_first_write(self):
        for change in ("rotate", "foreign_append", "ok"):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as tmp:
                r = self.launcher("--observation-only", "--select-observation", "--output-root", tmp, observed=False)
                r["WORK"].mkdir()
                clock = r["observation_clock"]
                self.addCleanup(clock.close)
                log = r["WORK"] / ".viewer-playback.log"

                def child(argv, **options):
                    self.assertEqual(argv[-2:], ["--viewer-watch-fd", str(clock.watch.fileno())])
                    self.assertEqual(options["pass_fds"], (clock.watch.fileno(),))
                    self.assertIs(options["stdout"], options["stderr"])
                    row = b"Loopback login 127.0.0.52:3724, playback 127.0.0.52:18085\n"
                    if change == "rotate":
                        log.rename(log.with_suffix(".old"))
                    if change == "ok":
                        os.write(options["stdout"].fileno(), row)
                    else:
                        log.write_bytes(row)
                    return Mock(poll=Mock(return_value=None))

                with patch("subprocess.Popen", side_effect=child):
                    r["spawn"]("observer", r["observer_command"](), log.name, {})
                if change == "ok":
                    r["check_stop"](log)
                    self.assertEqual(clock.selected.stage, "bound")
                else:
                    with self.assertRaises(r["RecordingEnded"]) as end:
                        r["check_stop"](log)
                    code = "replaced" if change == "rotate" else "writer_position_changed"
                    self.assertEqual(end.exception.fields["observerLogCheck"], code)

    def test_filtered_history_consumed_once_with_split_utf8_and_partial_sample(self):
        recorder, clock = self.filtered()
        check = recorder["check_stop"]
        log = self.root / "filtered.log"
        block = self.root.stat().st_blksize
        history = b"".join(b"Observation verified %d\n" % i for i in range(1, 1025))
        log.write_bytes(history + b"2026/12/20 18:01:00 viewer \xe2")
        check(log)
        self.assertEqual(clock.verified_ns, 1024)
        self.assertFalse(clock.complete)
        with patch.object(os, "pread", wraps=os.pread) as read, \
                patch.object(Path, "read_text", side_effect=AssertionError("reread full log")), \
                patch.object(Path, "iterdir", side_effect=AssertionError("walked descriptors")):
            check(log)
            self.assertEqual(read.call_args.args[1], block)
            added = b"\x86\x92 replay CMSG_TIME_SYNC_RESP (0x391)\nObservation verified 1025\r"
            with log.open("ab") as stream:
                stream.write(added)
            check(log)
            self.assertEqual(read.call_args.args[1], block + len(added))
            self.assertTrue(clock.selected.synced)
            self.assertFalse(clock.complete)
            self.assertEqual(clock.verified_ns, 1024)
            with log.open("ab") as stream:
                stream.write(b"\n")
            check(log)
            self.assertTrue(clock.complete)
            self.assertEqual(clock.verified_ns, 1025)
        self.assertEqual(clock.watch.poll.call_count, 4)

    def test_filtered_reader_withdraws_on_ambiguous_evidence(self):
        log = self.root / "filtered.log"
        for change in ("missing", "rotated", "shortened", "regrown", "incomplete_exit",
                       b"\xff", b"\x00\n", b"Observation verified 30\rjunk\n",
                       b"Observation verified 30x\n", b"Observation verified 20\n",
                       b"Observation verified 31\nObservation verified 30\n",
                       b"Observation verified 9999999999999999999\n",
                       b"Observation truncated\n", b"Viewer attached live to West in fixture\n",
                       "replay → viewer SMSG_AUTH_CHALLENGE (0x1ec)\n".encode(),
                       "replay → viewer SMSG_CHAR_ENUM (0x3b)\n".encode(),
                       "viewer → replay CMSG_PLAYER_LOGIN (0x3d)\n".encode()):
            with self.subTest(change=change):
                r, clock = self.filtered()
                log.write_bytes(b"Observation verified 20\n")
                r["check_stop"](log)
                if change == "missing":
                    log.unlink()
                elif change == "rotated":
                    log.rename(self.root / "rotated.log")
                    log.write_bytes(b"Observation verified 20\nObservation verified 40\n")
                elif change == "shortened":
                    log.write_bytes(b"")
                elif change == "regrown":
                    log.write_bytes(b"Observation verified 21\nObservation verified 40\n")
                elif change == "incomplete_exit":
                    with log.open("ab") as stream:
                        stream.write(b"Observation verified 30")
                    r["check_stop"](log)
                    r["children"]["observer"] = Mock(poll=Mock(return_value=0))
                else:
                    with log.open("ab") as stream:
                        stream.write(change + b"Observation verified 40\n")
                with self.assertRaises(r["RecordingEnded"]) as end:
                    r["check_stop"](log)
                self.assertEqual(end.exception.fields["reason"], "feed_ended")
                self.assertEqual(clock.verified_ns, 20)

    def test_filtered_gpu_withdraws_between_readback_and_confirmation(self):
        for change in ("fin", "replace", "closed", "marker", "signal", "partial", "mask_error",
                       "Observation map transition", "live buddy feed stopped", "buddy session changed",
                       "viewer connection:", "ok"):
            with self.subTest(change=change):
                r, clock = self.filtered()
                log = self.root / "filtered.log"
                log.write_bytes(b"Observation verified 20\n")
                marker = r["ROOT"] / "STOP_RECORDING"
                gpu, frames = Mock(closed=False), Mock()
                health = {"preEncodeMask": "fixture"}

                def poll(receive):
                    receive(1, 0)
                    if change == "fin":
                        clock.watch.poll.return_value = [(1, select.EPOLLIN), (3, select.EPOLLRDHUP)]
                    elif change == "replace":
                        clock.watch.poll.return_value = [(2, select.EPOLLIN), (1, select.EPOLLIN)]
                    elif change == "closed":
                        clock.watch.poll.return_value = []
                    elif change == "marker":
                        marker.touch()
                    elif change == "signal":
                        r["stop"](signal.SIGTERM, None)
                    elif change == "mask_error":
                        return {"error": "missing filtered GPU mask receipt"}
                    elif change == "partial":
                        with log.open("a") as stream:
                            stream.write("Observation verified 30")
                    elif change != "ok":
                        with log.open("a") as stream:
                            stream.write(change + "\nObservation verified 30\n")
                    return health

                gpu.poll.side_effect = poll
                updates = r["filtered_gpu_updates"](gpu, frames, log, {})
                if change == "ok":
                    self.assertEqual(next(updates), health)
                    frames.confirm.assert_called_once_with(20, {})
                    continue
                if change == "partial":
                    with patch.object(r["time"], "sleep", side_effect=InterruptedError), \
                            self.assertRaises(InterruptedError):
                        next(updates)
                elif change == "mask_error":
                    with self.assertRaisesRegex(RuntimeError, "filtered GPU capture ended"):
                        next(updates)
                else:
                    with self.assertRaises(r["RecordingEnded"]) as end:
                        next(updates)
                    reason = {"marker": "stop_marker", "signal": "signal"}.get(change, "feed_ended")
                    self.assertEqual(end.exception.fields["reason"], reason)
                marker.unlink(missing_ok=True)
                self.assertEqual(clock.verified_ns, 20)
                frames.receive.assert_called_once_with(1, 0)
                frames.confirm.assert_not_called()

    def test_stop_scan_starts_at_zero_then_reads_only_boundary_and_append(self):
        recorder = self.launcher()
        check = recorder["check_stop"]
        path = self.root / "observer.log"
        block = self.root.stat().st_blksize
        history = b"frame\n" * block + b"\xe2"
        path.write_bytes(history)
        with patch.object(os, "pread", wraps=os.pread) as read:
            check(path)
            self.assertEqual(read.call_args.args[1:], (len(history), 0))
            check(path)
            self.assertEqual(read.call_args.args[1:], (block, len(history) - block))
            added = b"\x98\x83\r\n2026/12/20 18:01:00 observed source sess"
            with path.open("ab") as stream:
                stream.write(added)
            check(path)
            self.assertEqual(read.call_args.args[1:], (block + len(added), len(history) - block))
            with path.open("ab") as stream:
                stream.write(b"ion ended\r\n")
            with self.assertRaises(recorder["RecordingEnded"]) as end:
                check(path)
        self.assertEqual(end.exception.fields["reason"], "observed_source_ended")

    def test_stop_scan_preserves_feed_failure_precedence_and_exit_evidence(self):
        path = self.root / "observer.log"
        recorder = self.launcher()
        path.write_bytes(b"observed local viewer disconnected\nbuddy session changed\n" + b"frame\n" * 4096)
        recorder["children"]["observer"] = Mock(poll=Mock(return_value=1))
        recorder["stop"](signal.SIGTERM, None)
        (recorder["ROOT"] / "STOP_RECORDING").touch()
        with self.assertRaises(recorder["RecordingEnded"]) as end:
            recorder["check_stop"](path)
        self.assertEqual(end.exception.fields, {
            "reason": "feed_ended", "detail": "buddy session changed",
            "exitedChildren": {"observer": 1}, "marker": "STOP_RECORDING",
            "signal": "SIGTERM", "signum": signal.SIGTERM,
        })

    def test_stop_scan_carries_split_records_without_inventing_line_starts(self):
        path = self.root / "observer.log"
        for before, after, reason in (
            (b"live buddy feed sto", b"pped", "feed_ended"),
            (b"buddy session ch", b"anged", "feed_ended"),
            (b"invalid obs", b"erved packet", "feed_ended"),
            (b"observed source session ended with", b"out a terminal packet record", "feed_ended"),
            (b"2026/12/20 18:", b"01:00 observed local viewer disconnected\n", "viewer_disconnected"),
        ):
            with self.subTest(before=before):
                recorder = self.launcher()
                check = recorder["check_stop"]
                path.write_bytes(b"x" * (path.parent.stat().st_blksize * 2) + b"observed source ")
                check(path)
                with path.open("ab") as stream:
                    stream.write(b"session ended\n" + before)
                check(path)
                with path.open("ab") as stream:
                    stream.write(after)
                with self.assertRaises(recorder["RecordingEnded"]) as end:
                    check(path)
                self.assertEqual(end.exception.fields["reason"], reason)

    def test_stop_scan_waits_for_the_rest_of_a_possible_packet_failure(self):
        path = self.root / "observer.log"
        prefix = "observed source session ended"
        for suffix in (" without a terminal packet record", " with an incomplete packet prefix"):
            with self.subTest(suffix=suffix):
                recorder = self.launcher()
                recorder["children"]["observer"] = Mock(poll=Mock(return_value=None))
                path.write_text("2026/12/20 18:01:00 " + prefix)
                recorder["check_stop"](path)
                with path.open("a") as stream:
                    stream.write(suffix)
                with self.assertRaises(recorder["RecordingEnded"]) as end:
                    recorder["check_stop"](path)
                self.assertEqual(end.exception.fields, {"reason": "feed_ended", "detail": prefix + suffix})

    def test_stop_scan_confirms_unterminated_final_record_on_observer_exit(self):
        path = self.root / "observer.log"
        for marker, reason in (("observed source session ended", "observed_source_ended"),
                               ("observed local viewer disconnected", "viewer_disconnected")):
            with self.subTest(marker=marker):
                recorder = self.launcher()
                recorder["children"]["observer"] = Mock(poll=Mock(side_effect=[None, 0]))
                path.write_text(marker)
                recorder["check_stop"](path)
                with self.assertRaises(recorder["RecordingEnded"]) as end:
                    recorder["check_stop"](path)
                self.assertEqual(end.exception.fields["reason"], reason)

    def test_stop_scan_retains_source_end_across_recoverable_desktop_exit(self):
        path = self.root / "observer.log"
        for failure in (False, True):
            with self.subTest(failure=failure):
                recorder = self.launcher("--record-desktop", display="desktop")
                children = recorder["children"]
                children.update(observer=Mock(poll=Mock(return_value=0)), renderer=Mock(poll=Mock(return_value=None)),
                                desktop_capture=Mock(poll=Mock(return_value=0)))
                path.write_text("observed source session ended\n")
                with self.assertRaises(recorder["RecordingEnded"]) as first:
                    recorder["check_stop"](path)
                self.assertEqual(first.exception.fields["reason"], "viewer_window_closed")
                self.assertTrue(recorder["desktop_recording_child_failed"](first.exception))
                del children["desktop_capture"]
                if failure:
                    with path.open("a") as stream:
                        stream.write("buddy session changed\n")
                with self.assertRaises(recorder["RecordingEnded"]) as second:
                    recorder["check_stop"](path)
                self.assertEqual(second.exception.fields["reason"], "feed_ended" if failure else "observed_source_ended")

    def test_stop_scan_rejects_lost_or_ambiguous_history(self):
        path = self.root / "observer.log"
        for change in ("missing", "rotated", "shorter", "rewritten", "regrown", "invalid"):
            with self.subTest(change=change):
                recorder = self.launcher()
                path.write_bytes(b"frame\n")
                recorder["check_stop"](path)
                if change == "missing":
                    path.unlink()
                elif change == "rotated":
                    path.rename(self.root / "old.log")
                    path.write_bytes(b"frame\nframe\n")
                elif change == "invalid":
                    with path.open("ab") as stream:
                        stream.write(b"\xff")
                else:
                    path.write_bytes({"shorter": b"", "rewritten": b"other\n", "regrown": b"other\nmore\n"}[change])
                with self.assertRaises(recorder["RecordingEnded"]) as end:
                    recorder["check_stop"](path)
                code = {"missing": "io_error", "rotated": "replaced", "shorter": "shortened",
                        "rewritten": "boundary_changed", "regrown": "boundary_changed",
                        "invalid": "invalid_utf8"}[change]
                self.assertEqual(end.exception.fields, {
                    "reason": "feed_ended", "detail": "unverifiable observer log", "observerLogCheck": code})

    def test_stop_scan_checks_entire_prefix_when_append_metadata_precedes_size(self):
        path = self.root / "observer.log"
        history = b"frame\n" * self.root.stat().st_blksize + b"buddy session ch"
        for change in ("append", "late", "rewrite", "metadata", "exit"):
            with self.subTest(change=change):
                recorder = self.launcher()
                check = recorder["check_stop"]
                path.write_bytes(history)
                # Give the original sample a distinct timestamp on coarse filesystems.
                os.utime(path, ns=(0, 0))
                check(path)
                old = path.stat()
                if change == "exit":
                    recorder["children"]["observer"] = Mock(poll=Mock(return_value=0))

                def during_write():
                    if change == "rewrite":
                        with path.open("r+b") as file:
                            file.write(b"other\n")  # Before the boundary block.
                    if change == "metadata":
                        os.utime(path, None)
                    else:
                        with path.open("ab") as file:
                            file.write(b"anged\n")
                    grown = path.stat()
                    return SimpleNamespace(st_mode=grown.st_mode, st_size=old.st_size,
                                           st_dev=grown.st_dev, st_ino=grown.st_ino,
                                           st_mtime_ns=grown.st_mtime_ns, st_ctime_ns=grown.st_ctime_ns)

                def snapshot():
                    half = during_write()
                    yield half
                    if change == "late":  # The writer is paused, and then starts its next write.
                        yield half
                        yield half
                        grown = path.stat()
                        yield grown
                        yield SimpleNamespace(st_mode=grown.st_mode, st_size=grown.st_size,
                                              st_dev=grown.st_dev, st_ino=grown.st_ino,
                                              st_mtime_ns=grown.st_mtime_ns + 1, st_ctime_ns=grown.st_ctime_ns + 1)
                    while True:
                        yield path.stat()

                with patch.object(Path, "lstat", side_effect=snapshot()), self.assertRaises(recorder["RecordingEnded"]) as end:
                    check(path)
                fields = end.exception.fields
                self.assertEqual(fields["reason"], "feed_ended")
                if change in ("append", "late"):
                    self.assertEqual(fields["detail"], "buddy session changed")
                else:
                    self.assertEqual(fields["observerLogCheck"],
                                     "prefix_changed" if change == "rewrite" else "metadata_only")

    def test_existing_observer_party_chat_route_and_identity_are_preserved(self):
        source = self.launcher("--party-chat")
        command = list(map(str, source["observer_command"]()))
        for flag, expected in (("--buddy-session", "aw-synthetic"), ("--buddy-guid", "10001"),
                               ("--buddy-rpc-port", "20001"), ("--capture", str(self.root / "synthetic-source.ndjson"))):
            self.assertEqual(command[command.index(flag) + 1], expected)
        self.assertIn("--party-chat", command)
        self.assertNotIn("--live-buddy", command)

    def test_environment_has_no_display_auth_inherited_driver_or_debugger(self):
        source = self.launcher()
        base = source["launcher_environment"]({"HOME": "/owned/home", "DISPLAY": ":0", "XAUTHORITY": "/caller/auth",
                    "WAYLAND_DISPLAY": "wayland-0", "LD_PRELOAD": "/caller/hook", "LD_LIBRARY_PATH": "/caller/libs",
                    "VK_LAYER_PATH": "/caller/layer", "PULSE_COOKIE": "not copied", "WINEPREFIX": "/caller/prefix"})
        for name in ("DISPLAY", "XAUTHORITY", "WAYLAND_DISPLAY", "LD_PRELOAD", "LD_LIBRARY_PATH", "VK_LAYER_PATH", "PULSE_COOKIE", "WINEPREFIX"):
            self.assertNotIn(name, base)
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        env = gpu.renderer_environment(base, self.video)
        self.assertEqual(env["WB_GPU_CAPTURE_MODE"], "unlimited")
        self.assertNotIn("WB_GPU_CAPTURE_FRAME_LIMIT", env)
        self.assertEqual(env["DXVK_FILTER_DEVICE_NAME"], DEVICE)
        self.assertEqual(env["WB_GPU_CAPTURE_STOP_FILE"], str(self.root / ".gpu-stop"))
        self.assertEqual(env["PROTON_USE_WOW64"], "1")

    def test_encoder_bitrate_reaches_the_capture_layer_only_when_set(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        with patch.dict(os.environ, {"WB_GPU_CAPTURE_BITRATE": "900000"}):
            self.assertEqual(gpu.renderer_environment({}, self.video)["WB_GPU_CAPTURE_BITRATE"], "900000")
        with patch.dict(os.environ, {}, clear=False):
            os.environ.pop("WB_GPU_CAPTURE_BITRATE", None)
            self.assertNotIn("WB_GPU_CAPTURE_BITRATE", gpu.renderer_environment({}, self.video))

    def test_unqualified_rate_geometry_scaling_and_device_are_refused(self):
        args = SimpleNamespace(render_backend="dxvk", render_device=DEVICE)
        validate_video(self.video, args)
        for changes in ({"width": 961}, {"height": 199}, {"width": 4098}, {"record_fps": 24},
                        {"background_fps": 8}, {"render_fps": 0}, {"record_width": 640}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                validate_video(SimpleNamespace(**{**self.video.__dict__, **changes}), args)
        with self.assertRaises(ValueError):
            validate_video(self.video, SimpleNamespace(render_backend="software", render_device=None))

    def test_a_stream_names_its_own_nvidia_device_and_spool(self):
        other = "NVIDIA RTX PRO 5000 72GB Blackwell"
        validate_video(self.video, SimpleNamespace(render_backend="dxvk", render_device=other))
        validate_video(self.video, SimpleNamespace(render_backend="dxvk", render_device=None))
        for name in ("", "RTX 4090", "NVIDIA", " NVIDIA GeForce RTX 4090", "NVIDIA GeForce RTX 4090;x=1"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                validate_video(self.video, SimpleNamespace(render_backend="dxvk", render_device=name))
        spool = self.root / "spool"
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg", other, spool)
        env = gpu.renderer_environment({}, self.video)
        self.assertEqual((env["DXVK_FILTER_DEVICE_NAME"], env["WB_GPU_CAPTURE_DEVICE"]), (other, other))
        self.assertEqual(env["WB_GPU_CAPTURE_OUTPUT"], str(spool / "nvenc-view-video.mkv"))
        self.assertEqual(env["WB_GPU_CAPTURE_STOP_FILE"], str(self.root / ".gpu-stop"))

    def test_streams_link_one_shared_read_only_asset_copy(self):
        template, shared = self.root / "template", self.root / "shared"
        (template / "Data/enUS").mkdir(parents=True)
        (template / "Data/common.MPQ").write_bytes(b"common")
        original = template / "Data/enUS/locale.MPQ"
        original.write_bytes(b"locale")
        works = [self.root / "one", self.root / "two"]
        for index, work in enumerate(works):
            work.mkdir()
            copy_game_data(template, work, f"127.0.0.{60 + index}", shared)
        first, second = (work / "Data/enUS/locale.MPQ" for work in works)
        self.assertTrue(first.is_symlink() and second.is_symlink())
        self.assertEqual(first.stat().st_ino, second.stat().st_ino)
        self.assertNotEqual(first.stat().st_ino, original.stat().st_ino)
        self.assertEqual(stat.S_IMODE(first.stat().st_mode), 0o444)
        self.assertEqual((works[0] / "Data/common.MPQ").read_bytes(), b"common")
        self.assertIn("127.0.0.60", (works[0] / "Data/enUS/realmlist.wtf").read_text())
        self.assertIn("127.0.0.61", (works[1] / "Data/realmlist.wtf").read_text())
        self.assertFalse((works[1] / "Data/enUS/realmlist.wtf").is_symlink())
        original.write_bytes(b"changed locale")
        third = self.root / "three"
        third.mkdir()
        with self.assertRaisesRegex(ValueError, "different client assets"):
            copy_game_data(template, third, "127.0.0.62", shared)

    def test_gpu_package_and_runtime_are_exact_and_legacy_package_is_not_sufficient(self):
        build, runtime = self.root / "build", self.root / "proton"
        build.mkdir()
        for name in GPU_FILES:
            (build / name).write_bytes(name.encode())
        for name in RUNTIME_FILES:
            path = runtime / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(name.encode())
        (runtime / "files/share/default_pfx").mkdir(parents=True)
        gpu_package = self.root / "gpu-package"
        stage(self.observer, gpu_package, gpu_build=build, gpu_proton=runtime / "proton")
        manifest = json.loads((gpu_package / "manifest.json").read_text())
        self.assertEqual(set(manifest["gpuFiles"]), {"gpu/" + name for name in GPU_FILES})
        verify_runtime(manifest, runtime / "proton", runtime / "files/bin/wineserver")
        (runtime / "proton").write_text("changed")
        with self.assertRaisesRegex(ValueError, "runtime changed"):
            verify_runtime(manifest, runtime / "proton", runtime / "files/bin/wineserver")
        with self.assertRaisesRegex(ValueError, "stage GPU mode"):
            verify_runtime({}, runtime / "proton", runtime / "files/bin/wineserver")

    def test_assets_are_distinct_read_only_copies_and_ui_links_refuse(self):
        template, work = self.root / "template", self.root / "work"
        (template / "Data/enUS").mkdir(parents=True)
        work.mkdir()
        original = template / "Data/enUS/test.MPQ"
        original.write_bytes(b"synthetic asset bytes")
        copy_game_data(template, work, "127.0.0.52")
        copied = work / "Data/enUS/test.MPQ"
        self.assertEqual(copied.read_bytes(), original.read_bytes())
        self.assertNotEqual(copied.stat().st_ino, original.stat().st_ino)
        self.assertEqual(stat.S_IMODE(copied.stat().st_mode), 0o444)
        self.assertIn("127.0.0.52", (work / "Data/enUS/realmlist.wtf").read_text())
        (work / "WTF").mkdir()
        (work / "Interface/AddOns").mkdir(parents=True)
        copied_profile_is_private(work)
        (work / "WTF/linked").symlink_to(original)
        with self.assertRaisesRegex(ValueError, "private copied"):
            copied_profile_is_private(work)

    def test_null_driver_is_set_only_in_fresh_copied_prefix(self):
        runtime, work = self.root / "proton", self.root / "work"
        self.runtime_wine_inf(runtime)
        prefix = runtime / "files/share/default_pfx"
        prefix.mkdir(parents=True)
        work.mkdir()
        (work / ".proton").mkdir()
        original = '[Software\\\\Wine\\\\Drivers]\n"Graphics"="x11"\n"Audio"="pulse"\n\n[Other]\n"Key"="value"\n'
        (prefix / "user.reg").write_text(original)
        prepare_prefix(work, runtime / "proton")
        copied = (work / ".proton/pfx/user.reg").read_text()
        self.assertIn('"Graphics"="null"', copied)
        self.assertNotIn('"Graphics"="x11"', copied)
        self.assertIn('"Audio"="pulse"', copied)
        self.assertIn('[Other]', copied)
        self.assertEqual((prefix / "user.reg").read_text(), original)

    def test_relocated_prefix_has_private_dll_bytes_and_fresh_drive_mappings(self):
        runtime, work = self.root / "proton", self.root / "work"
        self.runtime_wine_inf(runtime)
        source = runtime / "files/share/default_pfx"
        (source / "drive_c/windows/system32").mkdir(parents=True)
        library = runtime / "files/lib/wine/x86_64-windows/kernel32.dll"
        library.parent.mkdir(parents=True)
        library.write_bytes(b"synthetic runtime DLL")
        link = source / "drive_c/windows/system32/kernel32.dll"
        link.symlink_to("../../../../../lib/wine/x86_64-windows/kernel32.dll")
        (source / "user.reg").write_text("WINE REGISTRY Version 2\n")
        (source / "dosdevices").mkdir()
        (source / "dosdevices/z:").symlink_to("/")  # Must not traverse an existing root drive.
        (work / ".proton").mkdir(parents=True)
        prepare_prefix(work, runtime / "proton")
        copied = work / ".proton/pfx"
        dll = copied / "drive_c/windows/system32/kernel32.dll"
        self.assertFalse(dll.is_symlink())
        self.assertEqual(dll.read_bytes(), library.read_bytes())
        self.assertNotEqual(dll.stat().st_ino, library.stat().st_ino)
        self.assertEqual(os.readlink(copied / "dosdevices/c:"), "../drive_c")
        self.assertEqual(os.readlink(copied / "dosdevices/z:"), "/")
        self.assertEqual((copied / "dosdevices/c:").resolve(), copied / "drive_c")
        self.assertIn('"Graphics"="null"', (copied / "user.reg").read_text())
        self.assertTrue(link.is_symlink())
        self.assertEqual(library.read_bytes(), b"synthetic runtime DLL")
        self.assertNotIn("null", (source / "user.reg").read_text())
        with self.assertRaises(FileExistsError):
            prepare_prefix(work, runtime / "proton")

    def test_streams_link_one_shared_prefix_and_keep_their_own_registry_and_user_folder(self):
        runtime, shared = self.root / "proton", self.root / "shared-prefix"
        wine_inf = self.runtime_wine_inf(runtime)
        source = runtime / "files/share/default_pfx"
        (source / "drive_c/windows/system32").mkdir(parents=True)
        (source / "drive_c/users/steamuser").mkdir(parents=True)
        (source / "drive_c/users/steamuser/profile.ini").write_text("template profile")
        library = runtime / "files/lib/wine/x86_64-windows/kernel32.dll"
        library.parent.mkdir(parents=True)
        library.write_bytes(b"synthetic runtime DLL")
        (source / "drive_c/windows/system32/kernel32.dll").symlink_to("../../../../../lib/wine/x86_64-windows/kernel32.dll")
        (source / "user.reg").write_text("WINE REGISTRY Version 2\n")
        (source / "system.reg").write_text("WINE REGISTRY Version 2\n")
        prefixes = []
        for name in ("one", "two"):
            (self.root / name / ".proton").mkdir(parents=True)
            prepare_prefix(self.root / name, runtime / "proton", shared)
            prefixes.append(self.root / name / ".proton/pfx")
        first, second = prefixes
        common = shared / "pfx/drive_c/windows/system32/kernel32.dll"
        # The system tree is one read-only copy, distinct from the installed runtime.
        self.assertTrue((first / "drive_c/windows").is_symlink())
        self.assertEqual((first / "drive_c/windows/system32/kernel32.dll").stat().st_ino, common.stat().st_ino)
        self.assertEqual((second / "drive_c/windows/system32/kernel32.dll").stat().st_ino, common.stat().st_ino)
        self.assertNotEqual(common.stat().st_ino, library.stat().st_ino)
        self.assertEqual(stat.S_IMODE(common.stat().st_mode), 0o444)
        # What Wine writes stays private and writable per stream.
        for prefix in prefixes:
            for private in ("user.reg", "system.reg", "drive_c/users/steamuser/profile.ini"):
                path = prefix / private
                self.assertFalse(path.is_symlink() or (prefix / "drive_c/users").is_symlink())
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
            self.assertIn('"Graphics"="null"', (prefix / "user.reg").read_text())
            self.assertEqual((prefix / "dosdevices/c:").resolve(), prefix / "drive_c")
            self.assertEqual((prefix / ".update-timestamp").read_text(), str(int(wine_inf.stat().st_mtime)))
        (first / "user.reg").write_text("changed by one stream")
        (first / "drive_c/users/steamuser/shader.cache").write_text("one stream's cache")
        self.assertIn("Graphics", (second / "user.reg").read_text())
        self.assertFalse((second / "drive_c/users/steamuser/shader.cache").exists())
        self.assertNotIn("null", (shared / "pfx/user.reg").read_text())
        # A changed runtime must not be mixed with the existing shared copy.
        os.utime(wine_inf, ns=(1, 1))
        (self.root / "three/.proton").mkdir(parents=True)
        with self.assertRaisesRegex(ValueError, "different Proton runtime"):
            prepare_prefix(self.root / "three", runtime / "proton", shared)

    def test_copied_prefix_timestamp_matches_runtime_recipe_not_stale_template(self):
        runtime, work = self.root / "proton", self.root / "work"
        wine_inf = self.runtime_wine_inf(runtime)
        os.utime(wine_inf, (1234.75, 1234.75))
        source = runtime / "files/share/default_pfx"
        source.mkdir()
        (source / "user.reg").write_text("WINE REGISTRY Version 2\n")
        (source / ".update-timestamp").write_text("1")
        original_inf = wine_inf.read_bytes()
        (work / ".proton").mkdir(parents=True)
        prepare_prefix(work, runtime / "proton")
        copied = work / ".proton/pfx/.update-timestamp"
        self.assertEqual(copied.read_text(), str(int(wine_inf.stat().st_mtime)))
        self.assertEqual(copied.read_text(), "1234")
        self.assertFalse(copied.is_symlink())
        self.assertEqual((source / ".update-timestamp").read_text(), "1")
        self.assertEqual(wine_inf.read_bytes(), original_inf)
        self.assertEqual(wine_inf.stat().st_mtime, 1234.75)

    def test_invalid_prefix_links_refuse_before_any_copy(self):
        for variant in ("missing", "escape", "loop", "directory"):
            with self.subTest(variant=variant):
                runtime, work = self.root / variant, self.root / (variant + "-work")
                self.runtime_wine_inf(runtime)
                source = runtime / "files/share/default_pfx"
                source.mkdir(parents=True)
                (source / "user.reg").write_text("registry")
                (work / ".proton").mkdir(parents=True)
                link = source / "invalid"
                if variant == "missing":
                    link.symlink_to("missing-file")
                elif variant == "escape":
                    outside = self.root / "outside.dll"
                    outside.write_bytes(b"unrelated file")
                    link.symlink_to(outside)
                elif variant == "loop":
                    link.symlink_to("invalid")
                else:
                    directory = runtime / "some-directory"
                    directory.mkdir()
                    link.symlink_to(directory, target_is_directory=True)
                with self.assertRaises(ValueError):
                    prepare_prefix(work, runtime / "proton")
                self.assertFalse((work / ".proton/pfx").exists())

    def test_reused_template_backend_is_replaced_only_in_offscreen_mode(self):
        source = self.launcher("--render-backend", "dxvk")
        template, work, proton = source["TEMPLATE"], source["WORK"], source["PROTON"]
        (template / "Interface/AddOns").mkdir(parents=True)
        (template / "WTF").mkdir()
        (template / "WTF/Config.wtf").write_text('SET gxResolution "960x600"\n')
        (template / "Data").mkdir()
        (template / "Data/test.MPQ").write_bytes(b"synthetic asset")
        reserved = ("D3D9.DLL", "WB-DXVK-D3D9.DLL", "WB-SCOPED-INPUT.EXE")
        for name in (*reserved, "Wow.exe", "ordinary.dll"):
            (template / name).write_bytes(b"old private template file")
        original = {name: (template / name).read_bytes() for name in reserved}
        work.mkdir()
        with patch.dict(sys.modules, {"gpu_capture": gpu_capture}):
            source["prepare"]({}, self.video)
        self.assertFalse(any((work / name).exists() for name in reserved))
        self.assertEqual((work / "ordinary.dll").read_bytes(), b"old private template file")
        (self.package / "gpu").mkdir()
        for name in GPU_FILES:
            (self.package / "gpu" / name).write_bytes(b"pinned " + name.encode())
        runtime_dll = proton.parent / "files/lib/wine/dxvk/i386-windows/d3d9.dll"
        runtime_dll.parent.mkdir(parents=True)
        runtime_dll.write_bytes(b"pinned runtime DXVK")
        self.runtime_wine_inf(proton.parent)
        default = proton.parent / "files/share/default_pfx"
        default.mkdir(parents=True)
        (default / "user.reg").write_text("WINE REGISTRY Version 2\n")
        gpu = GpuCapture(work, self.package, "Nvenc", "ffmpeg")
        gpu.stage(proton)  # O_EXCL staging must succeed, without deleting prior source files.
        self.assertEqual((work / "wb-dxvk-d3d9.dll").read_bytes(), b"pinned runtime DXVK")
        self.assertEqual((work / "d3d9.dll").read_bytes(), b"pinned d3d9.dll")
        self.assertEqual((work / "wb-scoped-input.exe").read_bytes(), b"pinned wb-scoped-input.exe")
        self.assertEqual({name: (template / name).read_bytes() for name in reserved}, original)
        legacy = self.root / "legacy"
        legacy.mkdir()
        with patch.dict(source["prepare"].__globals__, {"OFFSCREEN": False, "OWNED_WINDOW": True, "WORK": legacy}):
            source["prepare"]({}, self.video)
        self.assertTrue(all((legacy / name).read_bytes() == original[name] for name in reserved))

    def test_alsa_recovery_prefix_preserves_one_complete_frame_across_polls(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        gpu.log.write_text(
            "WB_GPU_FRAME sequence=1 monotonic_us=2762192702 submit_to_write_ms=9.605\n"
            "ALSA lib pcm.c:8787:(snd_pcm_recover) WB_GPU_FRAME sequence=2")
        self.assertEqual(gpu.poll()["frames"], 1)
        with gpu.log.open("a") as log:
            log.write(" monotonic_us=2762354834 submit_to_write_ms=8.688\n"
                      "WB_GPU_FRAME sequence=3 monotonic_us=2762592350 submit_to_write_ms=57.100\n")
        health = gpu.poll()
        self.assertNotIn("error", health)
        self.assertEqual(list(gpu.recent), [(1, 2762192702), (2, 2762354834), (3, 2762592350)])
        self.assertEqual(gpu.poll()["frames"], 3)

    def test_alsa_recovery_with_pcm_label_split_across_polls(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        gpu.log.write_text("WB_GPU_FRAME sequence=1 monotonic_us=10 submit_to_write_ms=1.0\n"
                           "ALSA lib pcm.c:8787:(snd_pcm_recover) [error.")
        self.assertEqual(gpu.poll()["frames"], 1)
        with gpu.log.open("a") as log:
            log.write("pcm] WB_GPU_FRAME sequence=2 monotonic_us=20 submit_to_write_ms=2.0\n"
                      "WB_GPU_FRAME sequence=3 monotonic_us=30 submit_to_write_ms=3.0\n")
        self.assertNotIn("error", gpu.poll())
        self.assertEqual(list(gpu.recent), [(1, 10), (2, 20), (3, 30)])
        self.assertEqual(gpu.poll()["frames"], 3)

    def test_alsa_recovery_does_not_hide_a_gap_or_admit_embedded_records(self):
        prefix = "ALSA lib pcm.c:8787:(snd_pcm_recover) "
        frame = "WB_GPU_FRAME sequence=2 monotonic_us=20 submit_to_write_ms=1.0"
        for line in (prefix + frame.replace("sequence=2", "sequence=4"),
                     prefix + frame.replace("monotonic_us=20", "monotonic_us=10"),
                     prefix + frame + " extra", "other " + frame, prefix + prefix + frame,
                     "[error.pcm] " + frame, prefix + "[errorXpcm] " + frame,
                     prefix + "[error.pcm] [error.pcm] " + frame, prefix + "[error.pcm] " + frame + " extra",
                     prefix.replace("snd_pcm_recover", "snd_pcm_open") + frame):
            with self.subTest(line=line):
                gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
                gpu.log.write_text("WB_GPU_FRAME sequence=1 monotonic_us=10 submit_to_write_ms=1.0\n"
                                   + line + "\nWB_GPU_FRAME sequence=3 monotonic_us=30 submit_to_write_ms=1.0\n")
                self.assertEqual(gpu.poll().get("error"), "nonconsecutive GPU frame or timestamp")

    def test_frame_error_on_last_row_keeps_last_valid_health(self):
        first = "WB_GPU_FRAME sequence=1 monotonic_us=10 submit_to_write_ms=1.0\n"
        frame = "WB_GPU_FRAME sequence=2 monotonic_us=20 submit_to_write_ms=1.0\n"
        alsa = "ALSA lib pcm.c:8787:(snd_pcm_recover) "
        for prefix in ("", alsa, alsa + "[error.pcm] "):
            for lead, row in (("", frame),
                              (first, frame.replace("sequence=2", "sequence=1")),
                              (first, frame.replace("monotonic_us=20", "monotonic_us=10")),
                              (first, frame.replace("1.0", "1..2"))):
                with self.subTest(prefix=prefix, lead=lead, row=row):
                    gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
                    gpu.log.write_text(lead + prefix + row)
                    health = gpu.poll()
                    self.assertIn("error", health)
                    self.assertNotIn("effectiveFps", health)
                    self.assertEqual(health["frames"], 1 if lead else 0)

    def test_frame_ledger_is_incremental_and_close_count_is_verified(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        origin = "WB GPU capture initialized native_bits=64 size=960x600 container=matroska origin_monotonic_us=1000000 origin_wall_before_us=9000000 origin_wall_after_us=9000002\n"
        gpu.log.write_text(origin + "WB_GPU_FRAME sequence=1 monotonic_us=0 submit_to_write_ms=1.0\nWB_GPU_FRAME sequence=2")
        self.assertEqual(gpu.poll()["frames"], 1)
        with gpu.log.open("a") as log:
            log.write(" monotonic_us=40000 submit_to_write_ms=3.0\n")
        self.assertEqual(gpu.poll()["effectiveFps"], 25.0)
        self.assertEqual(gpu.poll()["submitToWriteMsMean"], 2.0)
        with gpu.log.open("a") as log:
            log.write("WB GPU capture complete reason=stop_requested frames=1 output_closed=1\n")
        self.assertIn("does not match", gpu.finish(Mock())["error"])

    def test_close_requires_requested_gpu_eos_before_renderer_shutdown(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        renderer = Mock(poll=Mock(return_value=None))
        def progress():
            if gpu.stop_file.exists():
                self.assertEqual(stat.S_IMODE(gpu.stop_file.stat().st_mode), 0o600)
                gpu.closed = {"frames": 0, "outputClosed": True}
            return {}
        with patch.object(gpu, "poll", side_effect=progress):
            self.assertTrue(gpu.finish(renderer)["outputClosed"])
        renderer.send_signal.assert_not_called()

    def test_checkpoint_decodes_only_encoded_file_not_native_screenshot(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        gpu.origin = {"originMonotonicUs": 1000}
        gpu.recent.append((8, 2000))
        def decode(argv, **_):
            self.assertEqual(argv[argv.index("-i") + 1], str(gpu.output))
            self.assertEqual(argv[argv.index("-hwaccel") + 1], "none")
            self.assertNotIn("x11grab", argv)
            Path(argv[-1]).write_bytes(b"synthetic JPEG")
            return SimpleNamespace(returncode=0)
        with patch.object(gpu, "poll"), patch("spectator.gpu_capture.subprocess.run", side_effect=decode):
            result = gpu.checkpoint(3000 * 1000, {})
        self.assertEqual(result["sequence"], 8)

    def test_checkpoint_decode_wait_follows_the_startup_scale(self):
        gpu = GpuCapture(self.root, self.package, "Nvenc", "ffmpeg")
        gpu.origin = {"originMonotonicUs": 1000}
        gpu.recent.append((8, 2000))
        timeouts = []
        def decode(argv, **options):
            timeouts.append(options["timeout"])
            Path(argv[-1]).write_bytes(b"synthetic JPEG")
            return SimpleNamespace(returncode=0)
        with patch.object(gpu, "poll"), patch("spectator.gpu_capture.subprocess.run", side_effect=decode):
            gpu.checkpoint(3000 * 1000, {})
            gpu.checkpoint(3000 * 1000, {}, decode_seconds=15)
        self.assertEqual(timeouts, [5, 15])
        source = (Path(__file__).parent / "spectator" / "record_view.py").read_text()
        self.assertIn("decode_seconds=5 * args.startup_wait_scale", source)

    def test_fenced_synthetic_input_uses_regular_stdin_and_retires_exited_helpers(self):
        (self.root / "proton.log").write_text("WB_GPU_FRAME sequence=30 monotonic_us=1\n")
        log = self.root / "observer.log"
        log.write_text("Account OBSERVER, one-run password 0123456789ABCDEF\nSMSG_CHAR_ENUM\n")
        target = {"win32Pid": 123, "hwnd": "0x10", "width": 960, "height": 600}
        roles, forgotten = [], []
        def spawn(role, argv, output, env, **options):
            action = argv[3]
            roles.append(role)
            self.assertEqual(env, {"PRIVATE": "fixture"})
            if action == "login":
                stream = options["stdin"]
                self.assertTrue(stat.S_ISREG(os.fstat(stream.fileno()).st_mode))
                self.assertEqual(stream.read(), b"0123456789ABCDEF")
                self.assertNotIn("0123456789ABCDEF", list(map(str, argv)))
            rows = [{"phase": "target_verified", "action": action, **target}]
            if action != "inspect":
                rows.append({"phase": "messages_delivered"})
            (self.root / output).write_text("\n".join(map(json.dumps, rows)))
            return Mock(returncode=0)
        result = synthetic_input(self.root, Path("proton"), {"PRIVATE": "fixture"}, spawn,
            lambda role, process: forgotten.append(role), lambda predicate, *_: self.assertTrue(predicate()), log, Mock())
        self.assertEqual(result["win32Pid"], 123)
        self.assertEqual(roles, ["input_inspect", "input_login", "input_enter-world"])
        self.assertEqual(forgotten, roles)

    def lifecycle(self, *, finalize_error=False, audio_error=False):
        source = self.launcher("--audio", "game", "--render-backend", "dxvk")
        work = source["WORK"]
        work.mkdir()
        (work / ".viewer-playback.log").write_text("Loopback login fixture\nCMSG_TIME_SYNC_RESP\nViewer attached observed packets to Nvenc\n")
        record = source["record_gpu"]
        events = []
        gpu = Mock(origin={"width": 960, "height": 600}, count=8)
        gpu.poll.return_value = {"frames": 8}
        gpu.renderer_environment.return_value = {"WOW64": "private"}
        gpu.checkpoint.return_value = {"file": "encoded-only.jpg"}
        def finish(*_, **__):
            events.append("gpu_eos")
            return {"error": "no EOS"} if finalize_error else {"outputClosed": True}
        gpu.finish.side_effect = finish
        audio = Mock(capture_env={"AUDIO": "private"}, root=self.root / "private-graph")
        audio.renderer_environment.side_effect = lambda env: env
        audio.inspect.return_value = {"trackReady": True}
        def audio_finish(*_):
            events.append("audio_flush")
            if audio_error:
                raise RuntimeError("audio flush failed")
            return {"failed": False}
        audio.finish_capture.side_effect = audio_finish
        audio.release.return_value = {}
        def spawn(role, *_):
            child = Mock()
            record.__globals__["children"][role] = child
            return child
        def wait(predicate, *_):
            self.assertTrue(predicate())
        overrides = {"status": Mock(), "verify_package": Mock(), "prepare": Mock(), "spawn": spawn,
            "wait_for": wait, "check_stop": Mock(side_effect=[None, source["RecordingEnded"]("stop_marker")]),
            "cleanup": Mock(side_effect=lambda *_: events.append("renderer_and_graph_cleanup") or {}),
            "finalize_gpu_media": Mock(side_effect=lambda *_: events.append("mux"))}
        modules = {"gpu_capture": SimpleNamespace(GpuCapture=Mock(return_value=gpu), synthetic_input=Mock(), validate_video=Mock(),
                                                   render_device=Mock(return_value=DEVICE)),
                   "gpu_audio": SimpleNamespace(TimestampedGameAudio=Mock(return_value=audio)),
                   "video_settings": SimpleNamespace(apply_video_settings=Mock(return_value=self.video))}
        with patch.dict(sys.modules, modules), patch.dict(record.__globals__, overrides), \
             patch("subprocess.run", return_value=SimpleNamespace(returncode=0, stdout="Demuxer pulse", stderr="")):
            result = record({})
        statuses = overrides["status"].call_args_list
        return result, events, statuses[-1]

    def test_cooperative_close_then_audio_flush_cleanup_and_mux(self):
        result, events, final = self.lifecycle()
        self.assertEqual(result, 0)
        self.assertEqual(events, ["gpu_eos", "audio_flush", "renderer_and_graph_cleanup", "mux"])
        self.assertEqual(final.args, ("stopped",))

    def test_gpu_or_audio_finalization_failure_is_visible_and_cleanup_still_runs(self):
        for gpu_error, audio_error in ((True, False), (False, True)):
            with self.subTest(gpu_error=gpu_error, audio_error=audio_error):
                result, events, final = self.lifecycle(finalize_error=gpu_error, audio_error=audio_error)
                self.assertEqual(result, 1)
                self.assertIn("renderer_and_graph_cleanup", events)
                self.assertEqual(final.args, ("failed",))
                self.assertEqual(final.kwargs["reason"], "stop_marker")
                # Each subtest needs a fresh owned run.
                import shutil
                shutil.rmtree(self.package / "view-nvenc")

    def test_finalization_signal_stops_owned_mux_and_restores_handlers(self):
        source = self.launcher()
        function = source["run_gpu_mux"]
        handlers, events = {}, []
        process = Mock(pid=111, poll=Mock(return_value=None))
        def install(kind, handler):
            previous = handlers.get(kind, "original")
            handlers[kind] = handler
            return previous
        def wait(**_):
            handlers[signal.SIGTERM](signal.SIGTERM, None)
            raise subprocess.TimeoutExpired("owned-mux", .25)
        process.wait.side_effect = wait
        def stop(*_):
            events.append("stop_mux")
            process.poll.return_value = 255
            return {"returncode": 255}
        with patch.dict(function.__globals__, {"spawn": Mock(return_value=process), "status": Mock(), "stop_child": stop}), \
             patch("signal.signal", side_effect=install):
            with self.assertRaisesRegex(RuntimeError, "interrupted by SIGTERM"):
                function({}, ["not-executed"], {})
        self.assertEqual(events, ["stop_mux"])
        self.assertEqual(set(handlers.values()), {"original"})

    def test_final_file_uses_bounded_hashing_and_validates_actual_geometry(self):
        source = self.launcher()
        work = source["WORK"]
        work.mkdir()
        function = source["finalize_gpu_media"]
        content = b"synthetic compressed data" * 60000
        gpu = SimpleNamespace(output=work / "video-only.mkv", count=8, origin={"width": 960, "height": 600})
        gpu.output.write_bytes(content)
        metadata = {"streams": [{"codec_type": "video", "codec_name": "h264", "width": 960, "height": 600}],
                    "packets": [{"stream_index": 0}]}
        active = {"video": {}}
        with patch("subprocess.run", return_value=SimpleNamespace(stdout=json.dumps(metadata))), \
             patch.object(Path, "read_bytes", side_effect=AssertionError("whole recording read")):
            function(active, gpu, None, {})
        self.assertTrue(active["video"]["trackReady"])
        self.assertEqual(active["outputSHA256"], sha256(content).hexdigest())
        self.assertEqual(active["nativeClosedFrames"], 8)
        (work / "nvenc-view.mkv").unlink()
        gpu.output.write_bytes(b"another synthetic compressed file")
        metadata["streams"][0]["width"] = 1280
        with patch("subprocess.run", return_value=SimpleNamespace(stdout=json.dumps(metadata))):
            with self.assertRaisesRegex(RuntimeError, "native-sized"):
                function({"video": {}}, gpu, None, {})


class GPUHandoffTest(unittest.TestCase):
    """Exercise ownership and clocks with counters only. No media or launcher."""

    def setUp(self):
        read, self.writer = os.pipe2(os.O_NONBLOCK | os.O_CLOEXEC)
        self.addCleanup(os.close, self.writer)
        self.signal = gpu.LaneSignal(os.fdopen(read, "rb", buffering=0))
        self.addCleanup(self.signal.reader.close)
        self.lane = Mock()
        self.buffer = gpu_worker.Playout(self.lane, self.writer)
        self.buffer.binding = "take"
        self.feed = gpu.ProgramFeed(Mock(), lambda: 10, lambda: 120)

    def picture(self, seq, end, epoch=0, lane="WORLD"):
        pin = Mock(sequence=seq, captured=end, stream=lane, muted=False)
        return gpu.Picture(seq, end, b"", end-2, pins=(pin,), lanes=(lane,), prepared=10,
                           controls=gpu.Coverage(((self.signal, epoch),)))

    def test_gap_reaches_pending_playing_and_held_audio_without_another_record(self):
        a = self.picture(2, 100)
        self.feed.offer(a, 0)
        self.feed.offer(None, 0)
        playing = self.feed.select()
        self.assertTrue(self.feed.intact(playing))
        self.feed.offer(self.picture(3, 102), 0)
        self.buffer.clear("withdrawn")
        self.assertFalse(self.feed.intact(playing))
        self.assertIsNone(self.feed.select())
        self.signal.advance(1)
        b = self.picture(4, 104, 1)
        self.feed.offer(b, 0)
        new = self.feed.select()
        self.assertTrue(self.feed.intact(new))
        self.assertFalse(self.feed.intact(new, a))
        self.assertFalse(new.continuous)

    def test_old_record_cannot_consume_a_second_revocation(self):
        self.buffer.invalidate()
        self.buffer.revoked = threading.Event()
        self.buffer.invalidate()
        self.signal.advance(1)
        self.assertFalse(self.signal.current(1))
        self.signal.advance(2)
        self.assertTrue(self.signal.current(2))
        self.assertFalse(self.signal.current(1))

    def test_staging_and_delivery_poll_independently_during_withdrawal(self):
        from concurrent.futures import ThreadPoolExecutor
        real_poll = gpu.select.poll
        delivery = threading.current_thread()
        observed = []

        def watch():
            events = real_poll()
            active = False

            def poll(wait):
                nonlocal active
                self.assertEqual(wait, 0)
                self.assertFalse(active, "concurrent poll on the same object")
                active = True
                try:
                    if threading.current_thread() is delivery:
                        # Hold delivery inside poll while the pump stages B.
                        if revoke:
                            self.buffer.invalidate()
                        observed.append(pump.submit(b.staged, 120).result())
                    return events.poll(wait)
                finally:
                    active = False

            return SimpleNamespace(register=events.register, poll=poll)

        with patch.object(gpu.select, "poll", watch), ThreadPoolExecutor(max_workers=1) as pump:
            self.signal = gpu.LaneSignal(self.signal.reader)
            a, b = self.picture(2, 100), self.picture(3, 102)
            for revoke in (False, True):
                self.assertEqual(a.intact(120), not revoke)
            self.assertEqual(observed, [True, False])
            pump.submit(self.signal.advance, 1).result()
            self.assertFalse(pump.submit(b.staged, 120).result())
            self.assertTrue(pump.submit(self.signal.current, 1).result())

    def test_primary_strip_tracks_mute_across_aligned_halves(self):
        newer = gpu_worker.Cut(Mock(captured=102, muted=False), (), (1, 2), b"abcd",
                               preceding=((3, 4), bytes(4), True))
        joined, whole = newer.aligned(101), newer.aligned(102)
        selected = {"WORLD": joined, "INSTANCE": whole}
        self.assertFalse(joined.pin.muted)
        self.assertEqual(joined.pcm, bytes(4))
        self.assertTrue(joined.row("WORLD")[-1])
        self.assertEqual(gpu_worker.view_status("WORLD", selected, ()), "Main view  /  Muted")
        self.assertEqual(gpu_worker.view_status("INSTANCE", selected, ()), "Second view  /  Muted")
        self.assertEqual(gpu_worker.view_status("INSTANCE", {"INSTANCE": whole}, ()), "Main view")

    def test_opposite_camera_phases_share_picture_panel_and_audio_interval(self):
        for rate in mux.Cadence:
            for first in (99, 100):
                seen = []
                for edge in (100, 102, 104):
                    for phase in (99, 100):
                        end = phase + edge - 100
                        # Each second carries its source timestamp as a marker.
                        def marks(n, count):
                            return (n-2,) * count + (n-1,) * count
                        prior = marks(end-2, rate.value), bytes(marks(end-2, 4)), False
                        cut = gpu_worker.Cut(Mock(captured=end, muted=False), (),
                                             marks(end, rate.value), bytes(marks(end, 4)),
                                             revoked=self.buffer.revoked, preceding=prior)
                        self.buffer.queue.append(cut)
                        chosen, _, _ = self.buffer.advance(edge + .2)
                        self.assertEqual(chosen.frames, marks(edge-1, rate.value))
                        self.assertEqual(chosen.pcm, bytes(marks(edge-1, 4)))
                        if (phase == first) == (edge != 102):
                            seen.extend(chosen.frames[::rate.value])
                self.assertEqual(seen, list(range(97, 103)))

    def test_parent_rejects_overlap_even_if_end_advanced(self):
        self.feed.offer(self.picture(2, 100), 0)
        self.feed.offer(self.picture(2, 101, lane="PVP"), 0)
        self.feed.offer(self.picture(3, 102, lane="PVP"), 0)
        self.assertEqual(self.feed.select().item.captured, 100)
        self.assertEqual(self.feed.select().item.captured, 102)

    def test_expired_check_does_not_hold_next_result_or_survive_failed_drain(self):
        from concurrent.futures import Future
        failed = threading.Event()
        late, good = Future(), Future()
        good.set_result(("B", False))
        with patch.object(sender, "boot", return_value=15):
            self.assertEqual(gpu_worker.checked((None, None, 10), late, failed),
                             (None, "verification_deadline"))
            self.assertEqual(gpu_worker.checked((None, None, 12), good, failed), ("B", False))
            late.set_result(("A", False))
            bad = Mock()
            bad.result.side_effect = lambda timeout: failed.set()
            with self.assertRaises(ValueError):
                gpu_worker.checked((None, None, 12), bad, failed)

    def test_future_beyond_finite_stop_preserves_playable_pin(self):
        camera = Mock(args=("root", (1, 2), "take", 100, 160))
        self.buffer.binding = camera.version, camera.args
        self.buffer.previous = Mock(item=Mock(sequence=20))
        pin = pvp.Shot(19, 140, b"", 138, 160)
        self.buffer.queue.append(pin)
        with patch.object(gpu_worker.cli, "Camera", return_value=camera), \
                patch.object(gpu_worker.time, "time", return_value=155):
            self.assertFalse(self.buffer.fill())  # Block 21 would need coverage until 161.
        self.assertTrue(self.buffer.queue[0].current(155))
        self.assertTrue(self.signal.current(0))

    def test_final_scan_crossing_queue_limit_rejects_first_tag_and_continuation(self):
        for rate in mux.Cadence:
            for cost, queued, allowed in ((1, 10, False), (0, 10, False), (1, None, True)):
                now = [14.999]
                def closing_scan():
                    now[0] += .003
                    return False
                window = sender.Window(None, None, lambda: True, youtube_ongoing=True,
                                       stopped=closing_scan, clock=lambda: now[0])
                window.tick = rate.tick
                self.assertEqual(window.charge(cost, current=lambda: True, sampled=now[0],
                                               intact=lambda: True, queued_at=queued), allowed)
                self.assertEqual(window.attempted, cost if allowed else 0)


class SceneDeliveryTest(unittest.TestCase):
    """Exercise stage, its independent watches and real take pipes without a viewer."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name).resolve()
        self.directory, self.bindings, self.output = root / "World", root / "inputs", root / "WORLD"
        work = self.directory / "take" / "view-world"
        for path in (self.directory, work.parent, work, self.bindings, self.output):
            path.mkdir(mode=0o700)
        binding = self.bindings / "WORLD.json"
        media = work / "world-view-video.mkv"
        for path in (binding, media, work / "gpu-readbacks.csv"):
            path.touch(mode=0o600)
        self.source = dict(alias="World", bindingInode=binding.stat().st_ino,
                           bindingUpdated=binding.stat().st_mtime_ns)
        self.status = dict(audio=dict(mode="none"), video=dict(captureHealth=dict(output=str(media))))
        self.loss, self.signal = os.pipe()
        self.addCleanup(os.close, self.loss)
        self.addCleanup(os.close, self.signal)
        self.readers = {}
        self.events = []
        self.locks = threading.Lock(), threading.Lock()
        self.watching = threading.Event()
        self.workers = []

    def deliver(self, extract, offer, on_check=None, source_fd=None):
        from spectator import scene_delivery as delivery

        def read(path):
            return self.source if path.name == "source.json" else self.status.copy()

        def attest(source, status):
            if on_check and self.readers:
                on_check()
            return SimpleNamespace(status=status, lane="WORLD")

        def receive(block, target, check, revocation):
            self.assertIs(type(revocation), tuple)
            fd, arm = revocation
            if block.sequence == 0:
                self.readers[block.take] = os.dup(fd)
                self.addCleanup(os.close, self.readers[block.take])
            reader = self.readers[block.take]
            self.assertTrue(os.path.samestat(os.fstat(fd), os.fstat(reader)))
            offer(block, reader, arm, check)

        def withdraw(take, reason):
            reader = self.readers[take]
            self.assertTrue(select.select([reader], [], [], 0)[0])
            self.assertEqual(os.read(reader, 1), b"")
            self.events.append(("withdraw", take))

        def worker(**kwargs):
            thread = threading.Thread(**kwargs)
            self.workers.append(thread)
            return thread

        # Drive coverage and extraction explicitly. The independent watcher
        # waits for actual loss or cancellation, without a wall-clock race.
        av = SimpleNamespace(open=lambda *args, **kwargs: nullcontext())
        threads = SimpleNamespace(Thread=worker, Event=threading.Event, Lock=Mock(side_effect=self.locks))
        with patch.dict(sys.modules, av=av), patch.object(delivery, "extract", extract), \
                patch.object(delivery, "threading", threads), \
                patch.object(delivery, "read", read), patch.object(delivery, "_checked", return_value=True), \
                patch.object(delivery, "_children", return_value=[]), patch.object(delivery, "_CoverageClock") as clock:
            clock.return_value.remaining.side_effect = self.watching.set
            delivery.stage(self.directory, self.bindings, self.output, attest=attest, loss_fd=self.loss,
                           offer=receive, withdraw=withdraw, report_gap=Mock(), source_fd=source_fd)

    @staticmethod
    def block(take, sequence=0):
        return SimpleNamespace(take=take, sequence=sequence, rows=((2,),), media=b"video", manifest=b"seal")

    def invalidate(self, take):
        self.events.append(("invalidate", take))
        self.assertFalse(select.select([self.readers[take]], [], [], 0)[0])

    def test_discard_invalidates_before_eof_and_old_take_cannot_touch_replacement(self):
        arms = {}

        def invalidate(take):
            for lock in self.locks:
                self.assertTrue(lock.acquire(blocking=False))
                lock.release()
            self.invalidate(take)

        def offer(block, reader, arm, check):
            take = block.take
            if block.sequence:
                self.assertIs(arm(Mock()), False)
                return
            for old in arms.values():
                self.assertIs(old(Mock()), False)
            arms[take] = arm
            self.assertIs(arm(None), False)
            self.assertIs(arm(lambda: invalidate(take)), True)
            self.assertIs(arm(Mock()), False)

        def extract(*args, emit, observe, withdraw, **kwargs):
            self.watching.wait()  # The clock worker has taken its initial sample.
            emit(self.block("first"))
            emit(self.block("first", 1))
            self.status["discardThroughSequence"] = 1
            observe()
            self.assertEqual(self.events, [("invalidate", "first"), ("withdraw", "first")])
            emit(self.block("next"))
            withdraw("first", "stale")
            emit(self.block("next", 1))
            withdraw("next", "retired")
            withdraw("next", "duplicate")

        self.deliver(extract, offer)
        self.assertEqual(self.events, [("invalidate", "first"), ("withdraw", "first"),
                                       ("invalidate", "next"), ("withdraw", "next")])

    def test_unregistered_first_offer_cannot_be_armed_later(self):
        saved = []

        def offer(block, reader, arm, check):
            if not block.sequence:
                saved.append(arm)
            else:
                self.assertIs(saved[0](Mock()), False)
                self.assertIs(arm(Mock()), False)

        def extract(*args, emit, **kwargs):
            emit(self.block("unarmed"))
            emit(self.block("unarmed", 1))

        self.deliver(extract, offer)
        self.assertIs(saved[0](Mock()), False)
        self.assertEqual(self.events, [("withdraw", "unarmed")])

    def test_loss_before_registration_rejects_even_the_open_first_offer(self):
        results = []

        def offer(block, reader, arm, check):
            os.write(self.signal, b"x")
            self.assertEqual(os.read(reader, 1), b"")
            results.append(arm(Mock()))

        def extract(*args, emit, **kwargs):
            emit(self.block("lost"))

        with self.assertRaisesRegex(RuntimeError, "lost delivery guard"):
            self.deliver(extract, offer)
        self.assertEqual(results, [False])
        self.assertEqual(self.events, [("withdraw", "lost")])

    def test_failed_invalidation_still_closes_exact_writer_and_withdraws_once(self):
        self.failed_invalidation(discard=False)

    def test_failed_discard_invalidation_wakes_workers_and_withdraws_once(self):
        self.failed_invalidation(discard=True)

    def failed_invalidation(self, *, discard):
        error = OSError("cannot invalidate")

        def invalidate():
            self.invalidate("original")
            raise error

        def offer(block, reader, arm, check):
            self.assertIs(arm(invalidate), True)

        def extract(*args, emit, observe, **kwargs):
            emit(self.block("original"))
            if discard:
                self.status["discardThroughSequence"] = 1
                observe()
                self.events.append(("continued", "original"))

        with self.assertRaisesRegex(RuntimeError, "lost delivery guard") as caught:
            self.deliver(extract, offer)
        self.assertIs(caught.exception.__cause__, error)
        self.assertEqual(self.events, [("invalidate", "original"), ("withdraw", "original")])
        self.assertEqual(len(self.workers), 2)
        self.assertFalse(any(thread.is_alive() for thread in self.workers))
        os.write(self.signal, b"x")
        self.assertEqual(os.read(self.loss, 1), b"x")

    def test_only_first_terminal_event_can_authorize_a_handoff(self):
        from spectator import scene_delivery as delivery
        source = os.eventfd(0, os.EFD_NONBLOCK)
        self.addCleanup(os.close, source)

        def offer(block, reader, arm, check):
            self.assertIs(arm(lambda: self.invalidate(block.take)), True)
            os.eventfd_write(source, 1)
            self.assertEqual(os.read(reader, 1), b"")

        def extract(*args, emit, **kwargs):
            emit(self.block("handoff"))

        with self.assertRaises(delivery.SourceWithdrawn):
            self.deliver(extract, offer, source_fd=source)
        self.assertEqual(self.events, [("invalidate", "handoff"), ("withdraw", "handoff")])
        self.assertEqual(os.eventfd_read(source), 1)

    def test_late_source_event_cannot_override_a_fault(self):
        source = os.eventfd(0, os.EFD_NONBLOCK)
        self.addCleanup(os.close, source)

        def offer(block, reader, arm, check):
            self.assertIs(arm(lambda: os.eventfd_write(source, 1)), True)
            os.write(self.signal, b"x")
            self.assertEqual(os.read(reader, 1), b"")

        def extract(*args, emit, **kwargs):
            emit(self.block("failed"))

        with self.assertRaisesRegex(RuntimeError, "lost delivery guard"):
            self.deliver(extract, offer, source_fd=source)
        self.assertEqual(self.events, [("withdraw", "failed")])
        self.assertEqual(os.eventfd_read(source), 1)

    def test_loss_invalidates_during_blocked_offer_and_owner_check(self):
        def offer(block, reader, arm, check):
            self.assertIs(arm(lambda: self.invalidate("held")), True)
            check()

        def on_check():
            os.write(self.signal, b"x")
            # Only the independent watcher can release this read. Both
            # offer and the owner's sampling lock remain occupied.
            self.assertEqual(os.read(self.readers["held"], 1), b"")

        def extract(*args, emit, **kwargs):
            emit(self.block("held"))

        with self.assertRaisesRegex(RuntimeError, "lost delivery guard") as caught:
            self.deliver(extract, offer, on_check)
        self.assertEqual(str(caught.exception.__cause__), "lost viewer or owner")
        self.assertEqual(self.events, [("invalidate", "held"), ("withdraw", "held")])


if __name__ == "__main__":
    unittest.main()
