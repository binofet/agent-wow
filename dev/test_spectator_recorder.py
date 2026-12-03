from contextlib import redirect_stderr
from io import StringIO
import json
import os
from pathlib import Path
import runpy
import sys
import tempfile
import unittest
from unittest.mock import patch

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

    def run_launcher(self, name, address, *options, display="231", run_name=None):
        launcher = self.instance / "record_view.py"
        argv = [str(launcher), name, "27841", "9001", "auto", display, address, *options]
        env = {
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
                         {"audio_capture.py", "isolated_input.py", "ui_profile.py", "video_settings.py"})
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


if __name__ == "__main__":
    unittest.main()
