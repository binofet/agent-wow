from contextlib import redirect_stderr, redirect_stdout
from io import BytesIO, StringIO
import json
from math import ceil
import os
from pathlib import Path
import runpy
import select
import struct
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from spectator.audio_capture import GameAudio
from spectator.desktop_capture import CaptureError, TimestampedFrames
from spectator.package_recorder import stage
from spectator.ui_profile import import_ui_profile, lua_literal, read_recount_settings, write_viewer_settings


class SpectatorUIProfileTest(unittest.TestCase):
    def test_imported_recount_layout_silences_automatic_reset_confirmations(self):
        for saved_layout in (False, True):
            with self.subTest(saved_layout=saved_layout), tempfile.TemporaryDirectory() as temp:
                root = Path(temp)
                source, target = root / "regular", root / "viewer"
                character = source / "WTF/Account/REGULAR/OriginalRealm/Joel"
                character.mkdir(parents=True)
                (source / "Interface/AddOns/Recount").mkdir(parents=True)
                saved = character.parent.parent / "SavedVariables/Recount.lua"
                if saved_layout:
                    saved.parent.mkdir()
                    saved.write_text("RecountDB = " + lua_literal({
                        "profileKeys": {"Joel - OriginalRealm": "Original"},
                        "profiles": {"Original": {"MainWindowWidth": 240,
                            "AutoDeleteNewInstance": False, "ConfirmDeleteInstance": True,
                            "ConfirmDeleteGroup": True, "ConfirmDeleteRaid": True,
                            "DeleteJoinGroup": False, "DeleteJoinRaid": False,
                            "DeleteNewInstanceOnly": False, "LastInstanceName": "Old instance",
                            "combatants": {"old": {"damage": 100}}}},
                        "combatants": {"old": {"damage": 100}},
                    }))
                original = saved.read_bytes() if saved_layout else None
                import_ui_profile(source, target, "Joel", "ObserverRealm")
                copied = target / "WTF/Account/OBSERVER/SavedVariables/Recount.lua"
                data = read_recount_settings(copied.read_text())
                expected = {"MainWindowVis": True, "AutoDeleteNewInstance": True,
                            "ConfirmDeleteInstance": False, "DeleteNewInstanceOnly": True,
                            "ConfirmDeleteGroup": False, "ConfirmDeleteRaid": False}
                if saved_layout:
                    expected["MainWindowWidth"] = 240
                self.assertEqual(data, {"profileKeys": {"Joel - ObserverRealm": "Copied UI"},
                                        "profiles": {"Copied UI": expected}})
                self.assertEqual(saved.read_bytes() if saved.exists() else None, original)


class SpectatorPackageTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.observer = self.root / "fixture-observer"
        self.observer.write_text("#!/bin/sh\nexit 97\n")
        self.observer.chmod(0o700)
        self.instance = self.root / "instance"
        stage(self.observer, self.instance)

    def run_launcher(self, name, address, *options, display="231", session="auto", run_name=None,
                     port="27841", guid="9001"):
        launcher = self.instance / "record_view.py"
        argv = [str(launcher), name, port, guid, session, display, address, *options]
        env = {
            "HOME": str(self.root),
            "DISPLAY": ":212",
            "WB_VIEWER_TEMPLATE": str(self.root / "prepared-viewer"),
            "WB_STEAM_ROOT": str(self.root / "steam"),
            "WB_PROTON": str(self.root / "proton" / "proton"),
            "WB_FFMPEG": str(self.root / "ffmpeg"),
            "WB_XVFB": str(self.root / "Xvfb"),
        }
        with patch.dict(os.environ, env, clear=True), patch.object(sys, "argv", argv):
            return runpy.run_path(str(launcher), run_name=run_name)

    def test_private_instance_pins_binary_launcher_and_source(self):
        manifest = json.loads((self.instance / "manifest.json").read_text())
        self.assertEqual(set(manifest["launcherFiles"]),
                         {"audio_capture.py", "desktop_capture.py", "isolated_input.py", "ui_profile.py", "video_settings.py",
                          "gpu_capture.py", "gpu_audio.py"})
        self.assertEqual(len(manifest["addonFiles"]), 3)
        self.assertTrue(os.access(self.instance / "observer-replay", os.X_OK))
        self.assertEqual((self.instance / "observer-replay").read_bytes(), self.observer.read_bytes())
        self.assertEqual((self.instance / "record_view.py").read_bytes(),
                         (Path(__file__).parent / "spectator/record_view.py").read_bytes())
        with self.assertRaises(FileExistsError):
            stage(self.observer, self.instance)

    def test_recount_is_packaged_and_checked_whole(self):
        addon = self.root / "Recount"
        (addon / "Libs").mkdir(parents=True)
        (addon / "Recount.toc").write_text("## Interface: 30300\n")
        (addon / "Libs/lib.lua").write_text("-- library\n")
        self.instance = self.root / "metered"
        stage(self.observer, self.instance, recount=addon)
        options = ("--observation-only", "--select-observation", "--full-game-ui", "--audio", "none", "--recount",
                   "--render-backend", "dxvk", "--render-device", "fixture")
        launch = dict(display="offscreen", session="spc1-" + "0" * 32)
        recorder = self.run_launcher("PvP", "127.0.0.8", *options, "--viewer-character", "Maldan", **launch)
        recorder["verify_package"].__globals__["OFFSCREEN"] = False
        recorder["verify_package"]()
        extra = self.instance / "addons/Recount/extra.lua"
        extra.write_text("-- not packaged\n")
        with self.assertRaisesRegex(RuntimeError, "Recount does not match"):
            recorder["verify_package"]()
        for refused in (options, (*options, "--viewer-character", "../x")):
            with self.assertRaises(SystemExit), redirect_stderr(StringIO()):
                self.run_launcher("PvP", "127.0.0.8", *refused, **launch)

    def test_viewer_settings_are_the_clients_own(self):
        write_viewer_settings(self.root, "Maldan", "Buddy Live", recount=True, raid_groups=True)
        account = self.root / "WTF/Account/OBSERVER"
        self.assertIn('["Maldan - Buddy Live"] = "Viewer"', (account / "SavedVariables/Recount.lua").read_text())
        raid = (account / "Buddy Live/Maldan/SavedVariables/Blizzard_RaidUI.lua").read_text()
        self.assertEqual(raid.count('["point"] = "TOPLEFT"'), 8)
        self.assertIn('["8"] = {["point"] = "TOPLEFT", ["relativePoint"] = "TOPLEFT", ["x"] = 416, ["y"] = -294', raid)

    def test_viewer_settings_can_hold_for_a_character_chosen_later(self):
        write_viewer_settings(self.root, None, "Buddy Live", recount=True, raid_groups=True)
        account = self.root / "WTF/Account/OBSERVER"
        saved = read_recount_settings((account / "SavedVariables/Recount.lua").read_text())
        self.assertEqual(saved["profileKeys"], {})
        self.assertIs(saved["profiles"]["Viewer"]["AutoDeleteNewInstance"], False)
        self.assertFalse((account / "Buddy Live").exists())

    def test_a_waiting_viewer_takes_one_valid_selection(self):
        options = ("--observation-only", "--select-observation", "--full-game-ui", "--audio", "none", "--recount",
                   "--raid-groups", "--render-backend", "dxvk", "--render-device", "fixture")
        launch = dict(display="offscreen", session="spc1-" + "0" * 32)
        for refused in (("--viewer-character", "Maldan"), ("--detach",)):
            read, write = os.pipe()
            self.addCleanup(os.close, read)
            self.addCleanup(os.close, write)
            with self.assertRaises(SystemExit), redirect_stderr(StringIO()):
                self.run_launcher("PvP", "127.0.0.8", *options, *refused, "--selection-fd", str(read), **launch)
        for sent, accepted in ((b'{"port": 4000, "guid": "77"}\n', True), (b'{"port": 4000}\n', False),
                               (b'{"port": 0, "guid": "77"}\n', False), (b'{"port": 4000, "guid": "x"}\n', False),
                               (b"", False)):
            with self.subTest(sent=sent):
                read, write = os.pipe()
                recorder = self.run_launcher("PvP", "127.0.0.8", *options, "--selection-fd", str(read), **launch)
                choose = recorder["await_selection"]
                os.write(write, sent)
                os.close(write)
                with patch.dict(choose.__globals__, status=lambda *a, **k: None):
                    if accepted:
                        choose(lambda: None, {})
                        self.assertEqual((choose.__globals__["PORT"], choose.__globals__["GUID"]), ("4000", "77"))
                    else:
                        with self.assertRaises((RuntimeError, recorder["RecordingEnded"])):
                            choose(lambda: None, {})
                        if not sent:
                            os.close(read)

    def test_packaged_launcher_uses_platform_inputs_and_checks_helper_pins(self):
        recorder = self.run_launcher("Joel", "127.0.0.8", "--audio", "game")
        self.assertEqual(recorder["TEMPLATE"], self.root / "prepared-viewer")
        self.assertEqual(recorder["WINESERVER"], self.root / "proton/files/bin/wineserver")
        self.assertEqual(recorder["RUNTIME"], self.root / "steam/steamapps/common/SteamLinuxRuntime_4/run")
        self.assertEqual(recorder["FFMPEG"], str(self.root / "ffmpeg"))
        self.assertEqual(recorder["XVFB"], str(self.root / "Xvfb"))
        recorder["verify_package"]()
        (self.instance / "audio_capture.py").write_text("# changed after packaging\n")
        with self.assertRaisesRegex(RuntimeError, "audio_capture.py does not match"):
            recorder["verify_package"]()

    def test_accepts_other_player_names_and_ipv4_loopback(self):
        for name, address in (("Mira", "127.0.0.42"), ("Élan", "127.5.0.1"), ("Arlen", "127.0.0.9")):
            with self.subTest(name=name, address=address):
                recorder = self.run_launcher(name, address)
                self.assertEqual(recorder["NAME"], name)
                self.assertEqual(recorder["ADDRESS"], address)
                self.assertEqual(recorder["WORK"], self.instance / f"view-{name.lower()}")

    def test_rejects_invalid_identity_and_external_realm_before_copying(self):
        cases = (
            ("../Mira", "127.0.0.42", "1 to 12 letters"),
            ("Mira7", "127.0.0.42", "1 to 12 letters"),
            ("Abcdefghijklm", "127.0.0.42", "1 to 12 letters"),
            ("Mira", "192.0.2.9", "IPv4 loopback address"),
            ("Mira", "localhost", "IPv4 loopback address"),
            ("Mira", "::1", "IPv4 loopback address"),
        )
        for name, address, message in cases:
            with self.subTest(name=name, address=address), redirect_stderr(StringIO()) as stderr:
                with self.assertRaises(SystemExit) as raised:
                    self.run_launcher(name, address, run_name="__main__")
                self.assertEqual(raised.exception.code, 2)
                self.assertIn(message, stderr.getvalue())
        self.assertFalse(list(self.instance.glob("view-*")))

    def test_rejects_display_socket_or_lock_before_copying(self):
        for occupied in ("/tmp/.X11-unix/X231", "/tmp/.X231-lock"):
            with self.subTest(occupied=occupied), redirect_stderr(StringIO()) as stderr:
                with patch("os.path.lexists", side_effect=lambda path: path == occupied):
                    with self.assertRaises(SystemExit) as raised:
                        self.run_launcher("Mira", "127.0.0.42", display="0231", run_name="__main__")
                self.assertEqual(raised.exception.code, 2)
                self.assertIn("private X display :231 is already occupied", stderr.getvalue())
        self.assertFalse((self.instance / "view-mira").exists())


    def test_private_xrender_recording_ignores_caller_display(self):
        recorder = self.run_launcher("Joel", "127.0.0.8", display="private")
        env = recorder["launcher_environment"]({"DISPLAY": ":212", "XAUTHORITY": "/caller/auth",
                                                  "WAYLAND_DISPLAY": "wayland-0", "WAYLAND_SOCKET": "9"})
        self.assertTrue(recorder["RECORD_WINDOW"])
        self.assertIsNone(recorder["DISPLAY"])
        self.assertFalse({"DISPLAY", "WAYLAND_DISPLAY", "WAYLAND_SOCKET"} & env.keys())
        self.assertEqual(env["XAUTHORITY"], str(self.instance / "view-joel" / "capture.xauth"))
        recorder["verify_package"]()

    def test_observation_only_rejects_ambiguous_or_private_inputs_before_launch(self):
        for overrides in ({"session": "auto"}, {"session": ""}, {"session": " world"}, {"guid": "0"},
                          {"guid": "01"}, {"guid": str(1 << 48)}, {"port": "0"}, {"port": "65536"},
                          {"display": "desktop"}, {"display": "231"}):
            with self.subTest(overrides=overrides), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.run_launcher("World", "127.0.0.2", "--observation-only",
                                  **({"display": "private", "session": "world"} | overrides))
        for options in (["--party-chat"], ["--event-feed"], ["--observed-packets", "input"],
                        ["--capture-viewer-wire", "output"], ["--ui-source", "ui"], ["--listen-game-audio"]):
            with self.subTest(options=options), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                self.run_launcher("World", "127.0.0.2", "--observation-only", *options,
                                  display="private", session="world")

    def test_observation_only_requires_both_filtered_identity_reads(self):
        recorder = self.run_launcher("World", "127.0.0.2", "--observation-only", "--audio", "game",
                                     display="private", session="world")
        bind = recorder["bind_viewer_session"]
        expected = {"characterGuid": "9001", "sessionId": "world", "observationOnly": True}

        def reply(data):
            return BytesIO(json.dumps({"jsonrpc": "2.0", "id": 1, "result": data}).encode())

        with patch.dict(bind.__globals__, {"build_opener": Mock()}) as scope:
            opener = scope["build_opener"].return_value
            opener.open.side_effect = [reply(expected), reply(expected)]
            self.assertEqual(bind(), "world")
            self.assertEqual(len(opener.open.call_args_list), 2)
            for call in opener.open.call_args_list:
                request = call.args[0]
                self.assertEqual(request.full_url, "http://127.0.0.1:27841/rpc")
                self.assertEqual(json.loads(request.data), {"jsonrpc": "2.0", "id": 1,
                                                            "method": "session.describe", "params": {}})
            for bad in ({"sessionId": "world", "characterGuid": "9001"}, expected | {"observationOnly": 1},
                        expected | {"observationOnly": False}, expected | {"sessionId": "west"},
                        expected | {"characterGuid": "9002"}):
                for first in (False, True):
                    opener.open.side_effect = [reply(bad)] if first else [reply(expected), reply(bad)]
                    with self.subTest(first=first, bad=bad), self.assertRaises(RuntimeError):
                        bind()
            opener.open.side_effect = [BytesIO(b'{"id":1,"id":1}')]
            with self.assertRaisesRegex(RuntimeError, "Ambiguous"):
                bind()
        self.assertEqual(recorder["observer_command"](), [
            self.instance / "observer-replay", "-trace", "--keep-open", "--listen-ip", "127.0.0.2",
            "--buddy-name", "World", "--buddy-guid", "9001", "--observation-only",
            "--buddy-session", "world", "--buddy-rpc-port", "27841", "--buddy-gender", "male",
        ])
        legacy = self.run_launcher("World", "127.0.0.2", display="private")["bind_viewer_session"]
        opener = Mock()
        opener.open.return_value = reply(expected)
        with patch.dict(legacy.__globals__, {"build_opener": Mock(return_value=opener)}):
            with self.assertRaisesRegex(RuntimeError, "observation-only"):
                legacy()

    def test_private_observation_windows_have_separate_game_monitors(self):
        servers = set()
        for name, address in (("World", "127.0.0.2"), ("West", "127.0.0.3")):
            recorder = self.run_launcher(name, address, "--audio", "game", "--observation-only",
                                         display="private", session=name.lower())
            env = recorder["launcher_environment"]({"PULSE_SERVER": "caller", "PIPEWIRE_REMOTE": "caller"})
            audio = GameAudio(env)
            self.addCleanup(audio.release, {})
            renderer = audio.renderer_environment(recorder["renderer_environment"](env))
            self.assertEqual(renderer["PULSE_SERVER"], "unix:" + str(audio.pulse))
            self.assertEqual(renderer["PULSE_SINK"], "wb_game")
            self.assertEqual(renderer["PULSE_SOURCE"], "wb_game.monitor")
            self.assertEqual(renderer["PIPEWIRE_RUNTIME_DIR"], str(audio.root))
            self.assertEqual(renderer["PIPEWIRE_REMOTE"], "pipewire-0")
            monitor = Mock()
            audio.monitor(monitor)
            self.assertIn("wb_game", monitor.call_args.args[1])
            self.assertEqual(monitor.call_args.args[3]["PIPEWIRE_RUNTIME_DIR"], str(audio.root))
            servers.add(renderer["PULSE_SERVER"])
        self.assertEqual(len(servers), 2)

    def test_observation_clock_withholds_unconfirmed_tail_and_never_uses_file_time(self):
        r = self.run_launcher("West", "127.0.0.3", "--observation-only", "--audio", "none",
                              display="private", session="fixture-west")
        work = r["WORK"]
        work.mkdir()
        log = work / ".viewer-playback.log"
        first = 1700000000123456789
        # The last eight pictures have no successful scene observation.
        with (work / "frame-clock.csv").open("x") as clock, tempfile.TemporaryFile() as frames:
            stream = TimestampedFrames(frames.fileno(), 2, 2, 30)
            for i in range(60):
                at = round(i * 1e9 / 30)
                stream.write_frame(bytes(16), at, frame_clock=clock, utc_ns=first + at)
        self.assertEqual(stream.last_timestamp_ms, 1967)
        log.write_text(f"Observation verified {first}\n")
        r["check_stop"](log)
        self.assertEqual(r["observation_clock"].fields["firstUncoveredFrame"], 1)
        last = first + 1700000000
        with log.open("a") as stream:
            stream.write(f"Observation verified {last}\nlive buddy feed stopped\n"
                         f"Observation verified {first + 2000000000}\n")
        with self.assertRaises(r["RecordingEnded"]) as failure:
            r["check_stop"](log)
        self.assertEqual(failure.exception.fields["reason"], "feed_ended")
        with redirect_stdout(StringIO()):
            r["status"]("failed", **failure.exception.fields)
        status = json.loads((work / "recording-status.json").read_text())
        self.assertIs(status["observationOnly"], True)
        self.assertEqual(status["firstFrameUtcNs"], first)
        self.assertEqual(status["viewerThroughUtcNs"], last)
        self.assertEqual(status["firstUncoveredFrame"], 52)
        self.assertNotIn("fixture-west", json.dumps(status))

    def test_observation_rejects_missing_or_duplicate_slots_before_writing(self):
        # On either side of the 50 ms midpoint, millisecond rounding alone
        # cannot distinguish slot 1 from slot 2.
        for at, slot in ((49_999_999, 1), (83_333_334, 3)):
            with self.subTest(slot=slot), tempfile.TemporaryFile() as frames:
                clock = StringIO()
                stream = TimestampedFrames(frames.fileno(), 2, 2, 30)
                first = 1700000000123456789
                for ns in (0, 33_000_000):
                    stream.write_frame(bytes(16), ns, frame_clock=clock, utc_ns=first + ns)
                before = frames.tell(), clock.getvalue()
                with self.assertRaisesRegex(CaptureError, f"expected capture slot 2, got {slot}"):
                    stream.write_frame(bytes(16), at, frame_clock=clock, utc_ns=first + at)
                self.assertEqual((frames.tell(), clock.getvalue()), before)

    @unittest.skipUnless(os.environ.get("WB_TEST_FFMPEG"), "set WB_TEST_FFMPEG for the offline FFmpeg fixture")
    def test_observation_jitter_preserves_measured_clocks_and_exact_encoded_cuts(self):
        ffmpeg = Path(os.environ["WB_TEST_FFMPEG"])
        for mode in ("none", "game"):
            with self.subTest(mode=mode), tempfile.TemporaryFile() as frames, tempfile.TemporaryFile() as sound:
                out = self.root / mode
                out.mkdir()
                r = self.run_launcher("West", "127.0.0.3", "--observation-only", "--audio", mode,
                                      display="private", session="fixture-west")
                stream = TimestampedFrames(frames.fileno(), 64, 48, 30)
                clock = StringIO()
                first = 1700000000123456789
                for i in range(540):
                    ns = 7_997_000_000 if i == 240 else round(i * 1e9 / 30)
                    stream.write_frame(bytes((i % 256, 40, 90, 0)) * (64 * 48), ns,
                                       frame_clock=clock, utc_ns=first + ns)
                self.assertEqual(clock.getvalue().splitlines()[240], f"{first + 7_997_000_000},8000,7997000000")
                frames.seek(0)
                sound.write(struct.pack("<hh", 1200, -900) * (18 * 48000))
                sound.seek(0)
                audio = Mock(monitor=Mock(return_value=sound)) if mode == "game" else None
                start = r["start_encoder"]
                def spawn(role, command, _log, _env, **options):
                    if role == "desktop_capture":
                        return SimpleNamespace(stdout=frames)
                    self.assertEqual(role, "encoder")
                    subprocess.run(command, stdin=options["stdin"], pass_fds=options["pass_fds"],
                                   check=True, capture_output=True)

                with patch.dict(start.__globals__, {"spawn": spawn, "FFMPEG": ffmpeg}):
                    start("0x1", out / "cut-%03d.mkv", {}, audio,
                          SimpleNamespace(record_fps=30, record_width=None), desktop_size=(64, 48))
                cuts = sorted(out.glob("cut-*.mkv"))
                self.assertEqual(len(cuts), 3)
                for cut, count in zip(cuts, (240, 240, 60)):
                    probe = subprocess.check_output([ffmpeg.with_name("ffprobe"), "-v", "error", "-show_entries",
                                                     "frame=stream_index,pts", "-of", "json", cut])
                    decoded = json.loads(probe)["frames"]
                    self.assertEqual(any(f["stream_index"] == 1 for f in decoded), mode == "game")
                    pts = [f["pts"] for f in decoded if f["stream_index"] == 0]
                    self.assertEqual([t - pts[0] for t in pts], [round(i * 1000 / 30) for i in range(count)])

    def test_muted_observation_uses_closed_segments_and_no_audio_graph(self):
        r = self.run_launcher("World", "127.0.0.2", "--observation-only", "--audio", "none",
                              display="private", session="fixture-world")
        start = r["start_encoder"]
        with tempfile.TemporaryFile() as frames:
            spawn = Mock(side_effect=(SimpleNamespace(stdout=frames), None))
            with patch.dict(start.__globals__, {"spawn": spawn}):
                start("0x1", self.root / "view-%03d.mkv", {}, None,
                      SimpleNamespace(record_fps=30, record_width=None), desktop_size=(1280, 720))
            capture, encoder = spawn.call_args_list
            self.assertIn("--frame-clock", capture.args[1])
            cmd = encoder.args[1]
            self.assertIn("-an", cmd)
            self.assertNotIn("-segment_times", cmd)
            self.assertEqual(cmd[cmd.index("-segment_time") + 1], "8")
            self.assertEqual(cmd[cmd.index("-segment_list") + 1], str(self.root / "closed-segments.csv"))
            self.assertEqual(encoder.kwargs["pass_fds"], ())

    def test_observation_withdrawal_during_probe_or_health_prevents_positive_status(self):
        for step in ("probe", "health"):
            for loss in ("feed_ended", "stop_marker"):
                with self.subTest(step=step, loss=loss), tempfile.TemporaryDirectory() as tmp:
                    r = self.run_launcher("World", "127.0.0.2", "--observation-only", "--output-root", tmp,
                                          display="private", session="fixture-world")
                    r["WORK"].mkdir()
                    log = r["WORK"] / ".viewer-playback.log"
                    log.touch()
                    phases = []

                    def withdraw():
                        if loss == "feed_ended":
                            with log.open("a") as stream:
                                stream.write("live buddy feed stopped\n")
                        else:
                            (r["ROOT"] / "STOP_RECORDING").touch()
                        return True

                    def probe(_):
                        return withdraw() if step == "probe" else True

                    def health(_):
                        return withdraw() if step == "health" else True

                    def wait_for(predicate, *_):
                        self.assertTrue(predicate())

                    def spawn(role, *_):
                        r["children"][role] = Mock(pid=42, poll=Mock(return_value=None))

                    def status(phase, **fields):
                        phases.append((phase, fields.get("reason")))

                    settings = SimpleNamespace(apply_video_settings=Mock(return_value=Mock(status=Mock(return_value={}))))
                    overrides = dict(status=status, spawn=spawn, prepare=Mock(), start_private_display=lambda *_: (":1", 1),
                                     wait_for=wait_for, viewer_in_world=lambda _: True, desktop_window=lambda _: "0x1",
                                     window_rect=lambda *_: (0, 0, 1280, 720), desktop_framing_checkpoint=Mock(),
                                     start_encoder=lambda *_args, **_kwargs: spawn("encoder"),
                                     recorded_video=probe, update_capture_health=health, cleanup=Mock(return_value={}))
                    log.write_text("Loopback login fixture\n")
                    with patch.dict(r["record"].__globals__, overrides), patch.dict(sys.modules, {"video_settings": settings}), \
                            patch.object(r["time"], "sleep", side_effect=AssertionError("missed withdrawal")):
                        r["record"]({"XAUTHORITY": "fixture"})
                    self.assertEqual(phases[-1][1], loss)
                    self.assertEqual(phases.count(("recording", None)), int(step == "health"))

    def test_private_submission_checks_after_typing_and_before_selection(self):
        # "half" is no loss: the observer's last log record is caught half written.
        for loss in ("typing", "selection", "connection", "stop", "half", None):
            with self.subTest(loss=loss):
                r = self.run_launcher("World", "127.0.0.2", "--observation-only", "--select-observation",
                                      display="private", session="world")
                enter = r["select_observation"]
                env = {"DISPLAY": ":123", "XAUTHORITY": str(r["WORK"] / "capture.xauth")}
                log = self.root / "observer.log"
                log.write_text("Loopback login 127.0.0.2:3724, playback 127.0.0.2:18085\n"
                               "Account OBSERVER, one-run password " + "A" * 16 + "\n")
                actions, active = [], {}
                viewer = Mock()
                viewer.verify.return_value = True
                watch = r["observation_clock"].watch = Mock()
                watch.poll.return_value = []

                def command(op, *_):
                    if op == b"reset" and loss == "half" and actions:
                        with log.open("a") as stream:
                            stream.write("viewer → replay CMSG_PI")
                    if op in (b"type", b"login", b"selection"):
                        actions.append(op)
                    if op == b"login":
                        watch.poll.return_value = [(1, select.EPOLLIN)]
                        with log.open("a") as stream:
                            stream.write("replay → viewer SMSG_AUTH_CHALLENGE (0x1ec)\n"
                                         "replay → viewer SMSG_CHAR_ENUM (0x3b)\n")
                    if op == b"selection":
                        with log.open("a") as stream:
                            stream.write("viewer → replay CMSG_PLAYER_LOGIN (0x3d)\n"
                                         "Viewer attached live to World in fixture\n"
                                         "viewer → replay CMSG_TIME_SYNC_RESP (0x391)\nObservation verified 1\n")
                    return b"ok"

                def bind():
                    if loss == "typing" and actions == [b"type"]:
                        return "changed"
                    if active.get("privateEntry", {}).get("selection") == "unknown" and b"selection" not in actions:
                        if loss == "selection":
                            return "changed"
                        if loss == "connection":
                            watch.poll.return_value = [(1, select.EPOLLIN), (2, select.EPOLLIN)]
                        if loss == "stop":
                            enter.__globals__["stop_signum"] = 15
                    return "world"

                def rest(_):
                    if log.read_text().endswith("CMSG_PI"):
                        with log.open("a") as stream:
                            stream.write("NG (0x1dc)\n")

                viewer.ask.side_effect = command
                overrides = dict(DISPLAY=env["DISPLAY"], status=Mock(), desktop_window=Mock(return_value="0x7"),
                                 PrivateWatch=Mock(return_value=viewer), bind_viewer_session=bind)
                with patch.dict(enter.__globals__, overrides), patch.object(r["time"], "sleep", side_effect=rest):
                    if loss in ("half", None):
                        self.assertEqual(enter(log, env, active, Mock()), "0x7")
                        self.assertEqual(actions, [b"type", b"login", b"selection"])
                        self.assertEqual(active["privateEntry"]["selection"], "confirmed")
                    else:
                        with self.assertRaises((RuntimeError, r["RecordingEnded"])):
                            enter(log, env, active, Mock())
                        self.assertEqual(actions, [b"type"] if loss == "typing" else [b"type", b"login"])
                        pending = "login" if loss == "typing" else "selection"
                        self.assertEqual(active["privateEntry"][pending], "unknown")

    def test_display_worker_eof_preserves_withdrawal_and_cleanup(self):
        r = self.run_launcher("World", "127.0.0.2", "--observation-only", "--select-observation",
                              display="private", session="world")
        record = r["record"]
        watch = r["PrivateWatch"].__new__(r["PrivateWatch"])
        watch.channel = Mock()
        watch.channel.recv.return_value = b""
        r["observation_clock"].viewer = watch
        ended = Mock(poll=Mock(return_value=1))
        observer = Mock(poll=Mock(return_value=None), wait=Mock(return_value=0))
        r["children"].update(observer=observer, private_watch=ended)
        phases = []

        def status(phase, **fields):
            if phase == "stopping":
                watch.channel.close.assert_not_called()
                self.assertEqual(fields["reason"], "private_viewer_watch_failed")
            phases.append(phase)

        with patch.dict(record.__globals__, dict(status=status, check_stop=watch.verify)):
            self.assertEqual(record({"XAUTHORITY": "fixture"}), 1)
        self.assertEqual(phases, ["starting", "stopping", "failed"])
        watch.channel.sendall.assert_called_once_with(b"verify")
        watch.channel.close.assert_called_once()
        observer.wait.assert_called_once()

    def test_display_exit_takes_precedence_over_capture_exit(self):
        recorder = self.run_launcher("Joel", "127.0.0.8", display="private")
        recorder["children"].update(display=Mock(poll=Mock(return_value=-9)),
                                    desktop_capture=Mock(poll=Mock(return_value=1)))
        with self.assertRaises(recorder["RecordingEnded"]) as raised:
            recorder["check_stop"]()
        self.assertEqual(raised.exception.fields, {"reason": "display_exit", "child": "display", "returncode": -9,
                                                  "exitedChildren": {"display": -9, "desktop_capture": 1}})

    def test_display_exit_during_teardown_keeps_terminal_failure(self):
        for observed, display_outcome, failed in (
            ({}, {"action": "SIGTERM", "returncode": 0}, False),
            ({"display": -9}, {"action": "already_exited", "returncode": -9}, True),
            ({}, {"action": "already_exited", "returncode": 0}, True),
        ):
            with self.subTest(observed=observed, display_outcome=display_outcome):
                recorder = self.run_launcher("Joel", "127.0.0.8", display="private")
                record = recorder["record"]
                status = Mock()
                overrides = {"status": status, "exited_children": Mock(return_value=observed),
                             "check_stop": Mock(side_effect=recorder["RecordingEnded"]("observed_source_ended")),
                             "cleanup": Mock(return_value={"display": display_outcome})}
                with patch.dict(record.__globals__, overrides):
                    self.assertEqual(record({"XAUTHORITY": "/private/auth"}), int(failed))
                self.assertEqual(status.call_args.args, ("failed" if failed else "stopped",))
                self.assertEqual(status.call_args.kwargs["reason"], "display_exit" if failed else "observed_source_ended")

    def test_detach_retains_job_identity_and_rejects_second_start(self):
        recorder = self.run_launcher("Joel", "127.0.0.8", display="private")
        launcher = self.instance / "record_view.py"
        argv = [str(launcher), "Joel", "27841", "9001", "auto", "private", "127.0.0.8", "--detach"]
        with patch.object(sys, "argv", argv), patch("subprocess.Popen", return_value=Mock(pid=123)) as popen:
            with redirect_stdout(StringIO()) as output:
                recorder["detach"]()
            receipt = json.loads(output.getvalue())
            self.assertEqual(receipt, json.loads((self.instance / "view-joel.launcher.json").read_text()))
            self.assertEqual(receipt["launcherPid"], 123)
            self.assertEqual(receipt["status"], str(self.instance / "view-joel" / "recording-status.json"))
            self.assertEqual(popen.call_args.args[0], [sys.executable, "-B", *argv[:-1]])
            self.assertTrue(popen.call_args.kwargs["start_new_session"])
            with self.assertRaises(FileExistsError):
                recorder["detach"]()
            popen.assert_called_once()

    def test_detach_rejects_conflicting_receipt_before_spawning(self):
        recorder = self.run_launcher("Joel", "127.0.0.8", display="private")
        existing = self.root / "existing-receipt.json"
        existing.write_text("retained\n")
        (self.instance / "view-joel.launcher.json").symlink_to(existing)
        with patch("subprocess.Popen") as popen, self.assertRaises(FileExistsError):
            recorder["detach"]()
        popen.assert_not_called()
        self.assertEqual(existing.read_text(), "retained\n")

    def test_packet_follow_passes_exact_session_without_rpc(self):
        path = self.root / "future capture.ndjson"
        recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(path),
                                     session="fixture-session")
        self.assertEqual(recorder["observer_command"](), [
            self.instance / "observer-replay", "-trace", "--keep-open", "--listen-ip", "127.0.0.42",
            "--buddy-name", "Mira", "--buddy-guid", "9001", "--capture", path, "--follow-capture",
            "--buddy-session", "fixture-session",
        ])
        self.assertFalse(path.exists())

    def test_packet_follow_passes_exact_session_and_rpc_only_for_party_chat(self):
        path = self.root / "observed.ndjson"
        recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(path),
                                     "--party-chat", session="fixture-session")
        command = recorder["observer_command"]()
        self.assertIn("--party-chat", command)
        self.assertEqual(command[command.index("--buddy-session") + 1], "fixture-session")
        self.assertEqual(command[command.index("--buddy-rpc-port") + 1], "27841")
        auto = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(path),
                                 "--party-chat")["observer_command"]()
        self.assertNotIn("--buddy-session", auto)
        self.assertEqual(auto[auto.index("--buddy-rpc-port") + 1], "27841")
        base = self.run_launcher("Mira", "127.0.0.42", session="fixture-session")["observer_command"]()
        self.assertNotIn("--follow-capture", base)
        self.assertEqual(base[base.index("--buddy-rpc-port") + 1], "27841")

    def test_packet_follow_event_feed_passes_the_rpc_port(self):
        path = self.root / "observed.ndjson"
        command = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(path),
                                    "--event-feed", session="fixture-session")["observer_command"]()
        self.assertIn("--event-feed", command)
        self.assertNotIn("--party-chat", command)
        self.assertEqual(command[command.index("--buddy-session") + 1], "fixture-session")
        self.assertEqual(command[command.index("--buddy-rpc-port") + 1], "27841")
        live = self.run_launcher("Mira", "127.0.0.42", "--event-feed", session="fixture-session")["observer_command"]()
        self.assertIn("--event-feed", live)
        self.assertEqual(live.count("--buddy-rpc-port"), 1)

    def test_packet_follow_without_party_chat_requires_an_exact_session(self):
        with redirect_stderr(StringIO()) as stderr, self.assertRaises(SystemExit) as raised:
            self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                              run_name="__main__")
        self.assertEqual(raised.exception.code, 2)
        self.assertIn("requires an exact session ID without --party-chat", stderr.getvalue())
        self.assertFalse(list(self.instance.glob("view-*")))

    def test_packet_follow_rejects_synthetic_wire_capture_before_copying(self):
        with redirect_stderr(StringIO()) as stderr, self.assertRaises(SystemExit) as raised:
            self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                              "--capture-viewer-wire", str(self.root / "output.ndjson"), run_name="__main__")
        self.assertEqual(raised.exception.code, 2)
        self.assertIn("not allowed with argument", stderr.getvalue())
        self.assertFalse(list(self.instance.glob("view-*")))

    def test_packet_follow_requires_its_attachment_and_time_sync(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                                     session="fixture-session")
        attached = "Viewer attached observed packets to Mira"
        ack = "CMSG_TIME_SYNC_RESP"
        in_world = recorder["viewer_in_world"]
        self.assertFalse(in_world(attached))
        self.assertFalse(in_world(f"Viewer attached live to Mira in Azeroth\n{ack}"))
        self.assertFalse(in_world(f"{attached}ge\n{ack}"))
        self.assertTrue(in_world(f"{attached}\n{ack}"))

    def test_packet_follow_distinguishes_complete_from_incomplete_source(self):
        def launch():
            return self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                                     session="fixture-session")

        log = self.root / "relay.log"
        for message, reason in (
            ("observed source session ended", "observed_source_ended"),
            ("observed source session ended with an incomplete packet prefix", "feed_ended"),
            ("invalid observed owner movement record 9", "feed_ended"),
        ):
            with self.subTest(reason=reason):
                recorder = launch()  # Each ending belongs to a distinct recording.
                ending = recorder["RecordingEnded"]
                log.write_text("2026/12/03 13:50:00 " + message + "\n")
                observer = Mock(poll=Mock(return_value=0 if reason == "observed_source_ended" else 1))
                with patch.dict(recorder["children"], {"observer": observer}), self.assertRaises(ending) as raised:
                    recorder["check_stop"](log)
                self.assertEqual(raised.exception.fields["reason"], reason)

        recorder = launch()
        ending = recorder["RecordingEnded"]
        log.write_text("observed capture has no complete character bootstrap: observed source session ended\n")
        recorder["check_stop"](log)
        observer = Mock(poll=Mock(return_value=0))
        with patch.dict(recorder["children"], {"observer": observer}), self.assertRaises(ending) as raised:
            recorder["check_stop"](log)
        self.assertEqual(raised.exception.fields["reason"], "child_exit")


    def test_packet_follow_distinguishes_local_disconnect_and_preserves_exit_snapshot(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                                     session="fixture-session", display="desktop")
        log = self.root / "relay.log"
        log.write_text("2026/12/03 13:50:00 observed local viewer disconnected\n")
        children = {"observer": Mock(poll=Mock(return_value=0)), "renderer": Mock(poll=Mock(return_value=1)),
                    "encoder": Mock(poll=Mock(return_value=None))}
        with patch.dict(recorder["children"], children), self.assertRaises(recorder["RecordingEnded"]) as raised:
            recorder["check_stop"](log)
        self.assertEqual(raised.exception.fields["reason"], "viewer_disconnected")
        self.assertEqual(raised.exception.fields["exitedChildren"], {"observer": 0, "renderer": 1})
        self.assertNotIn("child", raised.exception.fields)

    def test_clean_source_end_distinguishes_preexisting_renderer_exit_from_cleanup(self):
        for code_before_cleanup, expected in ((None, "stopped"), (1, "failed")):
            with self.subTest(code_before_cleanup=code_before_cleanup):
                recorder = self.run_launcher("Mira", "127.0.0.42", display="desktop")
                (recorder["WORK"] / ".proton" / "pfx").mkdir(parents=True, exist_ok=True)
                record = recorder["record"]
                renderer = Mock(poll=Mock(return_value=code_before_cleanup))
                status = Mock()
                ending = recorder["RecordingEnded"]("observed_source_ended")

                def wineserver(*_args, **_kwargs):
                    renderer.poll.return_value = 1
                    return SimpleNamespace(returncode=0)

                overrides = {"status": status, "check_stop": Mock(side_effect=ending), "children": {"renderer": renderer}}
                with patch.dict(record.__globals__, overrides), patch.object(recorder["subprocess"], "run", side_effect=wineserver):
                    self.assertEqual(record({}), int(expected == "failed"))
                self.assertEqual(status.call_args.args, (expected,))
                self.assertEqual(status.call_args.kwargs["cleanup"]["renderer"]["returncode"], 1)
                observed = status.call_args.kwargs.get("exitedBeforeCleanup", {})
                self.assertEqual(observed.get("renderer"), code_before_cleanup)

    def test_desktop_audio_opt_in_uses_caller_settings_and_keeps_capture_off(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--listen-game-audio", display="desktop")
        self.assertEqual(recorder["args"].audio, "none")
        caller = {"DISPLAY": ":212", "XAUTHORITY": "/fixture/xauthority",
                  "PULSE_SERVER": "unix:/fixture/pulse", "PIPEWIRE_REMOTE": "fixture-pipewire",
                  "SDL_AUDIODRIVER": "pulseaudio"}
        child = recorder["launcher_environment"](caller)
        for name, value in caller.items():
            self.assertEqual(child[name], value)
        self.assertNotIn("PULSE_SERVER", recorder["launcher_environment"]({}))
        self.assertNotIn("SDL_AUDIODRIVER", recorder["launcher_environment"]({}))
        config = recorder["copied_sound_config"](
            'SET Sound_OutputDriverName "old device"\nSET Sound_MasterVolume "0.3"\n')
        self.assertNotIn("old device", config)
        self.assertIn('SET sound_mastervolume "0.3"', config)

    def test_silent_desktop_and_isolated_audio_capture_keep_muted_base_environment(self):
        for display, options in (("desktop", ()), ("231", ("--audio", "game"))):
            with self.subTest(display=display):
                recorder = self.run_launcher("Mira", "127.0.0.42", *options, display=display)
                child = recorder["launcher_environment"]({"PULSE_SERVER": "unix:/fixture/pulse"})
                self.assertEqual(child["SDL_AUDIODRIVER"], "dummy")
                self.assertEqual(child["PULSE_SERVER"], f"unix:{self.instance / 'view-mira/.no-audio'}")

    def test_desktop_audio_opt_in_rejects_numeric_display(self):
        with redirect_stderr(StringIO()) as stderr, self.assertRaises(SystemExit) as raised:
            self.run_launcher("Mira", "127.0.0.42", "--listen-game-audio", run_name="__main__")
        self.assertEqual(raised.exception.code, 2)
        self.assertIn("--listen-game-audio requires desktop mode", stderr.getvalue())
        self.assertFalse(list(self.instance.glob("view-*")))

    def test_dxvk_mode_selects_only_the_copied_renderers_device(self):
        caller = {"DISPLAY": ":212", "PROTON_USE_WINED3D": "1", "PROTON_USE_WINED3D11": "1",
                  "LIBGL_ALWAYS_SOFTWARE": "1", "DXVK_FILTER_DEVICE_UUID": "prior-device"}
        software = self.run_launcher("Mira", "127.0.0.42", display="desktop")
        self.assertEqual(software["renderer_environment"](caller)["LIBGL_ALWAYS_SOFTWARE"], "1")
        hardware = self.run_launcher("Mira", "127.0.0.42", "--render-backend", "dxvk",
                                     "--render-device", "GeForce RTX 4090", display="desktop")
        general_env = hardware["launcher_environment"](caller)
        self.assertNotIn("DXVK_FILTER_DEVICE_NAME", general_env)
        environment = hardware["renderer_environment"](general_env)
        self.assertEqual(environment["DXVK_FILTER_DEVICE_NAME"], "GeForce RTX 4090")
        self.assertEqual(environment["DXVK_LOG_PATH"], str(hardware["WORK"]))
        self.assertEqual(environment["DISPLAY"], caller["DISPLAY"])
        for key in ("PROTON_USE_WINED3D", "PROTON_USE_WINED3D11", "LIBGL_ALWAYS_SOFTWARE", "DXVK_FILTER_DEVICE_UUID"):
            self.assertNotIn(key, environment)
            self.assertIn(key, caller)

    def test_explicit_dxvk_uses_stock_d3d_instead_of_inherited_opengl(self):
        template = self.root / "prepared-viewer"
        (template / "Data").mkdir(parents=True)
        (template / "Interface" / "AddOns").mkdir(parents=True)
        (template / "WTF").mkdir()
        config = template / "WTF" / "Config.wtf"
        config.write_text('SET gxApi "OpenGL"\nSET cameraDistanceMaxFactor "2"\n')
        video = Mock(config=Mock(return_value=""))
        for backend in ("software", "dxvk"):
            with self.subTest(backend=backend):
                recorder = self.run_launcher("Mira", "127.0.0.42", "--render-backend", backend,
                                             "--observed-packets", str(self.root / "fixture.ndjson"),
                                             "--output-root", str(self.root / backend), display="desktop", session="fixture")
                work = recorder["WORK"]
                work.mkdir(parents=True)
                recorder["prepare"]({}, video)
                prepared = (work / "WTF" / "Config.wtf").read_text()
                self.assertEqual('SET gxApi "OpenGL"' in prepared, backend == "software")
                self.assertIn('SET cameraDistanceMaxFactor "2"', prepared)
                self.assertIn('SET gxApi "OpenGL"', config.read_text())

    def test_offscreen_presentation_settings_keep_visible_controls_available(self):
        template = self.root / "prepared-viewer"
        (template / "Data/enUS").mkdir(parents=True)
        (template / "Data/enUS/fixture.MPQ").write_bytes(b"synthetic local asset")
        (template / "Data/enUS/realmlist.wtf").write_text('SET realmlist "fixture"\n')
        (template / "Interface/AddOns").mkdir(parents=True)
        (template / "WTF").mkdir()
        (template / "WTF/Config.wtf").write_text('SET gxResolution "1280x720"\n')
        video = Mock(config=Mock(return_value=""))
        for display, hidden, placement in (("offscreen", "true", '"bottom-right"'),
                                            ("desktop", "false", "nil"),
                                            ("231", "false", "nil")):
            with self.subTest(display=display):
                recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets",
                                             str(self.root / "fixture.ndjson"), "--output-root",
                                             str(self.root / display), display=display, session="fixture")
                work = recorder["WORK"]
                work.mkdir(parents=True)
                with patch.object(recorder["subprocess"], "run"), \
                        patch.object(sys, "path", [str(self.instance), *sys.path]), patch.dict(sys.modules):
                    recorder["prepare"]({"XAUTHORITY": str(work / "fixture-auth")}, video)
                config = (work / "Interface/AddOns/WarcraftBuddySpectator/RecorderCamera.lua").read_text()
                self.assertIn(f"hideControls = {hidden}", config)
                self.assertIn(f"recountPlacement = {placement}", config)
                self.assertIn("captureScreenshot = false" if display != "231" else
                              "captureScreenshot = true", config)
        self.assertEqual((template / "WTF/Config.wtf").read_text(), 'SET gxResolution "1280x720"\n')

    def test_startup_waits_scale_for_a_loaded_machine(self):
        recorder = self.run_launcher("Mira", "127.0.0.42")
        self.assertEqual(recorder["args"].startup_wait_scale, 3)
        clock = [100.0]
        recorder["wait_for"].__globals__["check_stop"] = lambda logfile: None
        with patch.object(recorder["time"], "monotonic", lambda: clock[0]), \
                patch.object(recorder["time"], "sleep", lambda seconds: clock.__setitem__(0, clock[0] + seconds)):
            started = clock[0]
            with self.assertRaisesRegex(RuntimeError, "fixture slow start"):
                recorder["wait_for"](lambda: False, 30, "fixture slow start")
            self.assertGreaterEqual(clock[0] - started, 90)
            ready = iter([False] * 200 + [True])
            recorder["wait_for"](lambda: next(ready), 30, "fixture slow start")
        for bad in ("0.5", "21"):
            with self.assertRaises(SystemExit):
                self.run_launcher("Mira", "127.0.0.42", "--startup-wait-scale", bad)

    def test_desktop_recording_preserves_caller_x_and_pins_window_helper(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", "--audio", "game",
                                     "--record-fps", "12", display="desktop")
        self.assertTrue(recorder["RECORDING"])
        caller = {"DISPLAY": ":212", "XAUTHORITY": "/fixture/auth"}
        env = recorder["launcher_environment"](caller)
        self.assertEqual({key: env[key] for key in caller}, caller)
        recorder["verify_package"]()
        (self.instance / "desktop_capture.py").write_text("# changed after packaging\n")
        with self.assertRaisesRegex(RuntimeError, "desktop_capture.py does not match"):
            recorder["verify_package"]()

    def test_desktop_recording_must_be_selected_explicitly(self):
        for display, options, error in (
            ("231", ("--record-desktop",), "--record-desktop requires desktop mode"),
            ("desktop", ("--audio", "game"), "game-audio capture on the desktop requires --record-desktop"),
            ("desktop", ("--record-width", "960"), "recording settings on the desktop require --record-desktop"),
        ):
            with self.subTest(display=display, options=options), redirect_stderr(StringIO()) as stderr:
                with self.assertRaises(SystemExit) as raised:
                    self.run_launcher("Mira", "127.0.0.42", *options, display=display)
                self.assertEqual(raised.exception.code, 2)
                self.assertIn(error, stderr.getvalue())

    def test_desktop_camera_defaults_to_manual_and_view_only_pins_capture_helper(self):
        viewer = self.run_launcher("Mira", "127.0.0.42", display="desktop")
        isolated = self.run_launcher("Mira", "127.0.0.42")
        self.assertEqual(viewer["args"].camera_zoom_out, 0)
        self.assertEqual(isolated["args"].camera_zoom_out, 10)
        (self.instance / "desktop_capture.py").write_text("# changed after staging\n")
        with self.assertRaisesRegex(RuntimeError, "desktop_capture.py does not match"):
            viewer["verify_package"]()

    def test_desktop_checkpoint_uses_only_the_attested_window_frame(self):
        launcher = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", display="desktop")
        work = launcher["WORK"]
        work.mkdir()
        empty_native_shot = work / "Screenshots" / "WoWScrnShot_fixture.jpg"
        empty_native_shot.parent.mkdir()
        empty_native_shot.touch()
        for record_width, dimensions in ((None, (8, 4)), (4, (4, 2))):
            with self.subTest(record_width=record_width):
                pixel_count = dimensions[0] * dimensions[1]
                pixels = b"\x11\x22\x33\0" * pixel_count

                def run(command, **options):
                    if "--one-frame" in command:
                        self.assertEqual(command[-5:], [work, "0xabcd", "8", "4", "1"])
                        if record_width:
                            self.assertEqual(command[3:6], ["--output-size", "4", "2"])
                        else:
                            self.assertNotIn("--output-size", command)
                        return SimpleNamespace(stdout=pixels)
                    self.assertEqual(command[command.index("-video_size") + 1], f"{dimensions[0]}x{dimensions[1]}")
                    self.assertEqual(options["input"], pixels)
                    command[-1].write_bytes(b"fixture-jpg")
                    return SimpleNamespace(returncode=0)

                with patch.object(launcher["subprocess"], "run", side_effect=run):
                    checkpoint = launcher["desktop_framing_checkpoint"]({}, "0xabcd", 8, 4, record_width=record_width)
                self.assertEqual(checkpoint.read_bytes(), b"fixture-jpg")
        self.assertEqual(empty_native_shot.stat().st_size, 0)

    def test_desktop_checkpoint_and_encoder_failure_leave_viewer_open(self):
        launcher = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", display="desktop")
        record = launcher["record"]
        phases = []

        def status(phase, **fields):
            phases.append(phase)
            if phase == "viewing":
                self.assertIn("could not get pixels", fields["camera"]["checkpointError"])
                self.assertIn("encoder setup failed", fields["video"]["recordingError"])

        def check_stop(_logfile=None):
            if "viewing" in phases:
                raise launcher["RecordingEnded"]("stop_marker")

        start_recording = Mock(side_effect=RuntimeError("encoder setup failed"))
        replaced = {"status": status, "check_stop": check_stop, "wait_for": Mock(), "prepare": Mock(),
                    "spawn": Mock(), "desktop_window": Mock(return_value="0xabcd"),
                    "desktop_framing_checkpoint": Mock(side_effect=RuntimeError("could not get pixels")),
                    "start_recording": start_recording, "cleanup": Mock(return_value={}),
                    "recorded_video": Mock(return_value=False), "update_capture_health": Mock(),
                    "window_rect": Mock(return_value=(0, 0, 800, 600))}
        settings = SimpleNamespace(apply_video_settings=Mock(return_value=Mock(status=Mock(return_value={}))))
        with patch.dict(record.__globals__, replaced), patch.object(launcher["subprocess"], "run", return_value=SimpleNamespace(returncode=0)), \
                patch.dict(sys.modules, {"video_settings": settings}):
            self.assertEqual(record({}), 1)
        self.assertIn("viewing", phases)
        self.assertNotIn("recording", phases)
        start_recording.assert_called_once()

    def test_optional_desktop_jpeg_failure_preserves_verified_video_recording(self):
        launcher = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", display="desktop")
        start = launcher["start_recording"]
        status = Mock()
        state = {"window": "0xabcd", "video": {}, "camera": {}}
        dependencies = {"status": status, "check_stop": Mock(), "wait_for": Mock(),
                        "start_encoder": Mock(), "children": {"encoder": SimpleNamespace(pid=42)},
                        "window_rect": Mock(return_value=(0, 0, 800, 600))}
        with patch.dict(start.__globals__, dependencies), patch.object(launcher["subprocess"], "run", side_effect=OSError("JPEG export failed")):
            start(state, {}, object(), None, None, self.root / "segment.mkv", None)
        self.assertEqual(status.call_args.args, ("recording",))
        self.assertTrue(state["video"]["trackReady"])
        self.assertEqual(state["camera"]["encodedCheckpointError"], "JPEG export failed")

    def test_desktop_capture_unmap_ends_recording_without_treating_renderer_as_failed(self):
        launcher = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", display="desktop")
        handle = launcher["handle_desktop_recording_exit"]
        ended = launcher["RecordingEnded"]("viewer_window_closed", child="desktop_capture", returncode=0)
        launcher["WORK"].mkdir()
        (launcher["WORK"] / "encoder.log").touch()
        for code in (0, 1):
            with self.subTest(encoder_returncode=code):
                recorder = Mock(poll=Mock(return_value=code))
                viewer = Mock()
                children = {"encoder": recorder, "renderer": viewer}
                state = {"video": {}, "encoderPid": 42}
                with patch.dict(handle.__globals__, {"children": children, "status": Mock()}):
                    handle(state, ended)
                self.assertEqual(children, {"renderer": viewer})
                self.assertIn("recordingEnded", state["video"])
                self.assertNotIn("recordingError", state["video"])
                self.assertNotIn("encoderPid", state)
                self.assertEqual("error" in state["video"]["recordingCleanup"]["encoder"], code != 0)

    def test_desktop_encoder_uses_owned_window_frames_and_separate_game_audio_pipe(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", "--audio", "game", display="desktop")
        for with_audio in (False, True):
            with self.subTest(with_audio=with_audio), tempfile.TemporaryFile() as frames, tempfile.TemporaryFile() as sound:
                spawn = Mock(side_effect=(SimpleNamespace(stdout=frames), None))
                audio = Mock(monitor=Mock(return_value=sound)) if with_audio else None
                video = SimpleNamespace(record_fps=23, record_width=960)
                env = {"DISPLAY": ":212", "XAUTHORITY": "/fixture/auth"}
                desktop_window = "0x80002"
                sound_fd = sound.fileno()
                start_encoder = recorder["start_encoder"]
                with patch.dict(start_encoder.__globals__, {"spawn": spawn}):
                    start_encoder(desktop_window, "out.mkv", env, audio, video, desktop_size=(1224, 800))
                capture, encoder = spawn.call_args_list
                self.assertEqual(capture.args[0], "desktop_capture")
                self.assertEqual(capture.args[1][-4:], [desktop_window, "1224", "800", "23"])
                self.assertIs(capture.args[3], env)
                command = encoder.args[1]
                self.assertIn("--timestamped", capture.args[1])
                target = capture.args[1].index("--output-size")
                self.assertEqual(capture.args[1][target + 1:target + 3], ["960", "628"])
                self.assertEqual(command[command.index("-vf") + 1], "format=yuv420p")
                self.assertIn("matroska", command)
                self.assertNotIn("-framerate", command)
                self.assertNotIn("-threads", command)
                self.assertEqual(command[command.index("-fps_mode:v") + 1], "passthrough")
                self.assertEqual(command[command.index("-enc_time_base:v") + 1], "1:1000")
                self.assertNotIn("x11grab", command)
                self.assertIs(encoder.kwargs["stdin"], frames)
                if with_audio:
                    self.assertEqual(encoder.kwargs["pass_fds"], (sound_fd,))
                    self.assertIn(f"pipe:{sound_fd}", command)
                else:
                    self.assertEqual(encoder.kwargs["pass_fds"], ())
                    self.assertIn("-an", command)

    def test_desktop_capture_status_reads_last_completed_health_sample(self):
        recorder = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", display="desktop")
        work = recorder["WORK"]
        work.mkdir()
        previous = {"elapsedSeconds": 5.0, "frames": 100, "fps": 20.0, "readbackSeconds": 1.4, "pipeSeconds": 0.5}
        newest = {"elapsedSeconds": 10.0, "frames": 185, "fps": 18.5, "readbackSeconds": 3.3, "pipeSeconds": 1.7}
        (work / "desktop-capture.log").write_text(
            "desktop capture health " + json.dumps(previous) + "\n"
            "desktop capture health " + json.dumps(newest) + "\n"
            "desktop capture health {"
        )
        video = {}
        update_health = recorder["update_capture_health"]
        self.assertTrue(update_health(video))
        self.assertEqual(video["captureHealth"], newest)
        self.assertFalse(update_health(video))

    @unittest.skipUnless(os.environ.get("WB_TEST_FFMPEG"), "set WB_TEST_FFMPEG for the offline FFmpeg fixture")
    def test_desktop_encoder_preserves_sparse_video_pts_and_continuous_game_audio(self):
        ffmpeg = Path(os.environ["WB_TEST_FFMPEG"])
        probe = ffmpeg.with_name("ffprobe")
        recorder = self.run_launcher("Mira", "127.0.0.42", "--record-desktop", "--audio", "game",
                                     display="desktop")
        pattern = self.root / "out-%03d.mkv"
        relative_ms = [0, 42, 84, 584, 625, 667, 1250, 1292, 1750, 1792, 1834]
        audio_samples = 105_600
        children = []

        def spawn(role, command, _log, _env, **options):
            if role == "desktop_capture":
                return SimpleNamespace(stdout=frames)
            self.assertEqual(role, "encoder")
            process = subprocess.Popen([str(arg) for arg in command], stdin=options["stdin"],
                                       pass_fds=options["pass_fds"], stderr=subprocess.PIPE)
            children.append(process)
            return process

        with tempfile.TemporaryFile() as frames, tempfile.TemporaryFile() as sound:
            stream = TimestampedFrames(frames.fileno(), 64, 48, 24)
            pixels = b"\x10\x20\xa0\0" * (64 * 48)
            for offset in relative_ms:
                stream.write_frame(pixels, 987_000_000_000 + offset * 1_000_000)
            frames.seek(0)
            sound.write(struct.pack("<hh", 1200, -900) * audio_samples)
            sound.seek(0)
            audio = Mock(monitor=Mock(return_value=sound))
            video = SimpleNamespace(record_fps=24, record_width=None)
            start_encoder = recorder["start_encoder"]
            with patch.dict(start_encoder.__globals__, {"spawn": spawn, "FFMPEG": ffmpeg}):
                start_encoder("0xabcd", pattern, {}, audio, video, desktop_size=(64, 48))
            self.assertEqual(len(children), 1)
            with children[0] as process:
                try:
                    _, diagnostic = process.communicate(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.communicate(timeout=3)
                    self.fail("synthetic desktop encoder did not finish")
                self.assertEqual(process.returncode, 0, diagnostic.decode())

        completed = subprocess.run(
            [probe, "-v", "error", "-show_packets", "-show_entries",
             "packet=stream_index,pts_time,duration_time:format=duration", "-of", "json", self.root / "out-000.mkv"],
            check=True, capture_output=True, text=True, timeout=5,
        )
        result = json.loads(completed.stdout)
        video_packets = [row for row in result["packets"] if row["stream_index"] == 0]
        audio_packets = [row for row in result["packets"] if row["stream_index"] == 1]
        first_pts = float(video_packets[0]["pts_time"])
        actual_video_ms = [round((float(row["pts_time"]) - first_pts) * 1000) for row in video_packets]
        self.assertEqual(actual_video_ms, relative_ms)
        audio_pts = [float(row["pts_time"]) for row in audio_packets]
        self.assertGreater(len(audio_pts), 75)
        self.assertTrue(all(0.020 <= right - left <= 0.023 for left, right in zip(audio_pts, audio_pts[1:])))
        video_end = float(video_packets[-1]["pts_time"]) + float(video_packets[-1].get("duration_time", "0"))
        audio_end = audio_pts[-1] + float(audio_packets[-1]["duration_time"])
        # This fixture closes its two input files at different media times.
        # Each track ends with its own input; the recorder coordinates live shutdown.
        self.assertAlmostEqual(video_end - first_pts, relative_ms[-1] / 1000 + 1 / 24, delta=0.003)
        aac_packets = ceil(audio_samples / 1024) + 1  # One encoder priming packet.
        self.assertAlmostEqual(audio_end - audio_pts[0], aac_packets * 1024 / 48_000, delta=0.003)
        self.assertAlmostEqual(float(result["format"]["duration"]), audio_end, delta=0.035)

    def test_desktop_listening_plays_only_the_private_game_monitor(self):
        audio = GameAudio.__new__(GameAudio)
        audio.plumbing = {"PIPEWIRE_REMOTE": "private-game-graph"}
        caller = {"PIPEWIRE_REMOTE": "caller-graph"}
        with tempfile.TemporaryFile() as samples:
            spawn = Mock(side_effect=(SimpleNamespace(stdout=samples), None))
            audio.listen(spawn, caller)
            monitor, playback = spawn.call_args_list
            self.assertEqual(monitor.args[0], "audio_listen_monitor")
            self.assertIn("wb_game", monitor.args[1])
            self.assertEqual(monitor.args[3], audio.plumbing)
            self.assertEqual(playback.args[0], "audio_playback")
            self.assertEqual(playback.args[1][0], "pw-play")
            self.assertEqual(playback.args[3], caller)
            self.assertIs(playback.kwargs["stdin"], samples)


if __name__ == "__main__":
    unittest.main()
