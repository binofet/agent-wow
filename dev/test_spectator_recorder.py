from contextlib import redirect_stderr
from io import StringIO
import json
import os
from pathlib import Path
import runpy
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from spectator.audio_capture import GameAudio
from spectator.package_recorder import stage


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

    def run_launcher(self, name, address, *options, display="231", session="auto", run_name=None):
        launcher = self.instance / "record_view.py"
        argv = [str(launcher), name, "27841", "9001", session, display, address, *options]
        env = {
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
                         {"audio_capture.py", "desktop_capture.py", "isolated_input.py", "ui_profile.py", "video_settings.py"})
        self.assertEqual(len(manifest["addonFiles"]), 3)
        self.assertTrue(os.access(self.instance / "observer-replay", os.X_OK))
        self.assertEqual((self.instance / "observer-replay").read_bytes(), self.observer.read_bytes())
        self.assertEqual((self.instance / "record_view.py").read_bytes(),
                         (Path(__file__).parent / "spectator/record_view.py").read_bytes())
        with self.assertRaises(FileExistsError):
            stage(self.observer, self.instance)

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
        recorder = self.run_launcher("Mira", "127.0.0.42", "--observed-packets", str(self.root / "source.ndjson"),
                                     session="fixture-session")
        log = self.root / "relay.log"
        ending = recorder["RecordingEnded"]
        for message, reason in (
            ("observed source session ended", "observed_source_ended"),
            ("observed source session ended with an incomplete packet prefix", "feed_ended"),
            ("invalid observed owner movement record 9", "feed_ended"),
        ):
            with self.subTest(reason=reason):
                log.write_text("2026/12/03 13:50:00 " + message + "\n")
                observer = Mock(poll=Mock(return_value=0 if reason == "observed_source_ended" else 1))
                with patch.dict(recorder["children"], {"observer": observer}), self.assertRaises(ending) as raised:
                    recorder["check_stop"](log)
                self.assertEqual(raised.exception.fields["reason"], reason)

        log.write_text("observed capture has no complete character bootstrap: observed source session ended\n")
        recorder["check_stop"](log)
        observer = Mock(poll=Mock(return_value=0))
        with patch.dict(recorder["children"], {"observer": observer}), self.assertRaises(ending) as raised:
            recorder["check_stop"](log)
        self.assertEqual(raised.exception.fields["reason"], "child_exit")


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
                self.assertIn("rawvideo", command)
                self.assertNotIn("x11grab", command)
                self.assertIs(encoder.kwargs["stdin"], frames)
                if with_audio:
                    self.assertEqual(encoder.kwargs["pass_fds"], (sound_fd,))
                    self.assertIn(f"pipe:{sound_fd}", command)
                else:
                    self.assertEqual(encoder.kwargs["pass_fds"], ())
                    self.assertIn("-an", command)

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
