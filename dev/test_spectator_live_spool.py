"""A live tap may see a recorder's spool only once the recorder is recording.

A stream-director tap starts at the live edge of the newest spool with an origin.json. Publishing it during
login and framing put a client's uneven startup frames on air; on a rotating view every switch made a 10-12 s
segment that the stream publisher rejects (14 Dec). The recorder's main flow needs a game client, so this
checks the flow's structure: publish_spool runs right after the "recording" status and never inside the
startup wait.
"""

import ast
import json
from pathlib import Path
import tempfile
import unittest
from types import SimpleNamespace

SPECTATOR = Path(__file__).resolve().parent / "spectator"
SOURCE = (SPECTATOR / "record_view.py").read_text()


def calls(node, name):
    return [n for n in ast.walk(node) if isinstance(n, ast.Call) and getattr(n.func, "id", None) == name]


class LiveSpoolTimingTest(unittest.TestCase):
    def test_spool_is_published_only_after_recording_begins(self):
        tree = ast.parse(SOURCE)
        publishes = [c for c in calls(tree, "publish_spool")]
        self.assertEqual(len(publishes), 1, "publish_spool must have exactly one call site")
        publish = publishes[0]
        recording = [c for c in calls(tree, "status")
                     if c.args and isinstance(c.args[0], ast.Constant) and c.args[0].value == "recording"]
        before = [c.lineno for c in recording if c.lineno < publish.lineno]
        self.assertTrue(before, "the spool is offered before any recording status")
        self.assertLessEqual(publish.lineno - max(before), 6, "publish_spool is not right after recording begins")
        for function in ast.walk(tree):
            if isinstance(function, ast.FunctionDef) and function.name in {"checked", "wait_gpu", "framed"}:
                self.assertEqual(calls(function, "publish_spool"), [], f"spool published inside {function.name}")

    def test_publish_spool_writes_one_complete_origin(self):
        # record_view parses its command line on import; compile just this function.
        function = next(n for n in ast.parse(SOURCE).body if isinstance(n, ast.FunctionDef) and n.name == "publish_spool")
        scope = {"json": json, "os": __import__("os"), "WORK": Path("/work")}
        exec(compile(ast.Module(body=[function], type_ignores=[]), "record_view.py", "exec"), scope)
        record_view = SimpleNamespace(publish_spool=scope["publish_spool"])
        with tempfile.TemporaryDirectory() as directory:
            spool = Path(directory)
            gpu = SimpleNamespace(output=spool / "v.mkv", origin={"originWallBeforeUs": 1, "originWallAfterUs": 2})
            record_view.publish_spool(spool, gpu, None)
            first = json.loads((spool / "origin.json").read_text())
            self.assertEqual((first["video"], first["audio"], first["originWallAfterUs"]), (str(spool / "v.mkv"), None, 2))
            gpu.origin = {"originWallBeforeUs": 5, "originWallAfterUs": 6}
            record_view.publish_spool(spool, gpu, None)
            self.assertEqual(json.loads((spool / "origin.json").read_text()), first, "a second call rewrote the origin")
            self.assertFalse((spool / "origin.json.tmp").exists())


if __name__ == "__main__":
    unittest.main()
