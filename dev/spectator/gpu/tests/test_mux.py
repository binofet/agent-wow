"""Exercise the production compressed writer with generated media, without a GPU."""

import argparse
from hashlib import sha256
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest


class ThirdPartySourceTests(unittest.TestCase):
    def test_pinned_public_header_sources(self):
        root = Path(__file__).resolve().parents[1]
        manifest = json.loads((root / "third_party.json").read_text())
        self.assertEqual(manifest["formatVersion"], 1)
        seen = set()
        for component in manifest["components"]:
            self.assertTrue(component["upstream"].startswith("https://github.com/"))
            for name, expected in component["files"].items():
                relative = Path(name)
                self.assertFalse(relative.is_absolute())
                self.assertNotIn("..", relative.parts)
                self.assertNotIn(name, seen)
                seen.add(name)
                self.assertEqual(sha256((root / relative).read_bytes()).hexdigest(), expected)
        self.assertEqual(len(seen), 20)
        self.assertIn("Apache License", (root / "front/include/LICENSE-APACHE-2.0").read_text())


class BridgeImportTests(unittest.TestCase):
    bridge = None
    objdump = None

    def test_pe_bridge_requires_only_stock_windows_dlls(self):
        result = subprocess.run([self.objdump, "-p", self.bridge], stdin=subprocess.DEVNULL,
                                capture_output=True, text=True, check=True, timeout=10)
        self.assertIn("file format pei-i386", result.stdout)
        imports = {name.lower() for name in re.findall(r"DLL Name: ([^\s]+)", result.stdout)}
        self.assertTrue({"kernel32.dll", "msvcrt.dll"} <= imports, imports)
        # MinGW's static C++/GCC options alone leave a POSIX-thread runtime
        # import. The copied client must not depend on unstaged compiler DLLs.
        self.assertFalse(imports - {"kernel32.dll", "msvcrt.dll", "user32.dll"}, imports)


class TimestampedOutputTests(unittest.TestCase):
    mux_test = None
    ffmpeg = None

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="spectator-gpu-mux-")
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        self.input = self.root / "synthetic.h264"
        subprocess.run([
            self.ffmpeg, "-v", "error", "-nostdin", "-f", "lavfi", "-i",
            "testsrc2=size=64x48:rate=30", "-frames:v", "3", "-c:v", "libx264",
            "-pix_fmt", "yuv420p", "-bf", "0", "-preset", "ultrafast", "-tune", "zerolatency",
            "-f", "h264", str(self.input),
        ], check=True, stdin=subprocess.DEVNULL, capture_output=True, timeout=20)

    def run_mux(self, output, source=None):
        return subprocess.run([
            self.mux_test, str(source or self.input), str(output),
        ], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=20)

    def test_irregular_timestamps_and_decoded_frames(self):
        output = self.root / "gap.mkv"
        result = self.run_mux(output)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("pts=dts=200,234,524ms", result.stdout)
        self.assertIn("decoded=3", result.stdout)
        self.assertEqual(output.stat().st_mode & 0o777, 0o600)

    def test_live_cluster_is_readable_before_trailer_close(self):
        output = self.root / "live.mkv"
        result = subprocess.run([
            self.mux_test, "--live-check", str(self.input), str(output),
        ], stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=20)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("pts=dts=200,234,1524ms", result.stdout)
        self.assertIn("live_prefix=1", result.stdout)

    def test_existing_output_is_preserved(self):
        output = self.root / "existing.mkv"
        first = self.run_mux(output)
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        before = sha256(output.read_bytes()).hexdigest()
        second = self.run_mux(output)
        self.assertNotEqual(second.returncode, 0)
        self.assertIn("open fresh compressed output", second.stderr)
        self.assertEqual(sha256(output.read_bytes()).hexdigest(), before)

    def test_output_symlink_does_not_replace_its_target(self):
        retained = self.root / "retained"
        retained.write_bytes(b"preserve this file")
        output = self.root / "linked.mkv"
        output.symlink_to(retained.name)
        result = self.run_mux(output)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("open fresh compressed output", result.stderr)
        self.assertEqual(retained.read_bytes(), b"preserve this file")
        self.assertTrue(output.is_symlink())

    def test_invalid_input_does_not_create_output(self):
        source = self.root / "empty.h264"
        source.touch()
        output = self.root / "missing.mkv"
        result = self.run_mux(output, source)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(output.exists())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mux-test", required=True, type=Path)
    parser.add_argument("--ffmpeg", default="ffmpeg")
    parser.add_argument("--bridge", required=True, type=Path)
    parser.add_argument("--objdump", default="objdump")
    args, tests = parser.parse_known_args()
    TimestampedOutputTests.mux_test = str(args.mux_test.resolve(strict=True))
    TimestampedOutputTests.ffmpeg = args.ffmpeg
    BridgeImportTests.bridge = str(args.bridge.resolve(strict=True))
    BridgeImportTests.objdump = args.objdump
    unittest.main(argv=[__file__, *tests])


if __name__ == "__main__":
    main()
