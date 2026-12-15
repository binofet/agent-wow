"""The live rotation's camera choice: carrier feed parsing and rotate.sh's decisions, without game clients."""

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

LIVE = Path(__file__).resolve().parent / "spectator" / "live"
sys.path.insert(0, str(LIVE))
import carrier_rank  # noqa: E402

ROSTER = """# Name port guid account
Grukmar 8700 97 wsgh01
Tinkwyn 8716 113 wsga02
Zalika 8707 104 wsgh08
"""


class CarrierRankTest(unittest.TestCase):
    def feed(self, updated, ranked):
        handle = tempfile.NamedTemporaryFile("w", suffix=".json", delete=False)
        json.dump({"updatedAt": updated, "ranked": ranked}, handle)
        handle.close()
        self.addCleanup(Path(handle.name).unlink)
        return handle.name

    def test_fresh_feed_keeps_order(self):
        path = self.feed(1000, [{"name": "Grukmar", "score": 3}, {"name": "Zalika", "score": 2}])
        self.assertEqual(carrier_rank.ranking(path, now=1005), [("Grukmar", 3), ("Zalika", 2)])

    def test_stale_future_missing_or_malformed_feed_is_empty(self):
        path = self.feed(1000, [{"name": "Grukmar", "score": 3}])
        self.assertEqual(carrier_rank.ranking(path, now=1016), [])
        self.assertEqual(carrier_rank.ranking(path, now=990), [])
        self.assertEqual(carrier_rank.ranking("/nonexistent/carriers.json"), [])
        self.assertEqual(carrier_rank.ranking(self.feed("soon", [])), [])
        self.assertEqual(carrier_rank.ranking(self.feed(1000, [{"name": "Grukmar"}]), now=1000), [])

    def test_names_with_spaces_are_dropped(self):
        path = self.feed(1000, [{"name": "Bad name", "score": 3}, {"name": "Zalika", "score": 1}])
        self.assertEqual(carrier_rank.ranking(path, now=1000), [("Zalika", 1)])


class RotateDecisionTest(unittest.TestCase):
    """Sources rotate.sh's functions with every body answering on Warsong Gulch, then asks wanted() and pick()."""

    def decide(self, ranked, current, expression, down=()):
        work = Path(tempfile.mkdtemp())
        self.addCleanup(subprocess.run, ["rm", "-rf", str(work)])
        (work / "roster.txt").write_text(ROSTER)
        (work / "carriers.json").write_text(json.dumps({"updatedAt": time.time(), "ranked": ranked}))
        (work / "live.env").write_text(
            f"STATE_DIR={work}/state\nVIEW_ROOT={work}/views\nSPOOL_ROOT={work}/spool\n"
            f"ROTATION_ROSTER={work}/roster.txt\nROTATION_IPS='127.0.89.1 127.0.89.2'\n"
            f"ROTATION_SOURCE=pvp\nCARRIER_FEED={work}/carriers.json\n")
        down_ports = " ".join({"Grukmar": "8700", "Tinkwyn": "8716", "Zalika": "8707"}[name] for name in down)
        script = (f"ROTATE_FUNCTIONS_ONLY=1 LIVE_ENV={work}/live.env source {LIVE}/rotate.sh\n"
                  f"map_of(){{ case \" {down_ports} \" in *\" $1 \"*) echo down;; *) echo 489;; esac; }}\n"
                  f"current=$(index_of {current}); r=$({expression}); [ \"$r\" -ge 0 ] && name_of $r || echo none\n")
        result = subprocess.run(["bash", "-c", script], capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((work / "state" / "rotate.pid").exists(), "sourcing must not start the rotation")
        return result.stdout.strip()

    def test_carrier_takes_the_camera_from_a_lower_score(self):
        ranked = [{"name": "Grukmar", "score": 3}, {"name": "Zalika", "score": 2}]
        self.assertEqual(self.decide(ranked, "Zalika", "wanted"), "Grukmar")
        self.assertEqual(self.decide(ranked, "Tinkwyn", "wanted"), "Grukmar")

    def test_body_on_air_keeps_the_camera_when_not_outranked(self):
        ranked = [{"name": "Grukmar", "score": 2}, {"name": "Zalika", "score": 2}]
        self.assertEqual(self.decide(ranked, "Grukmar", "wanted"), "none")
        self.assertEqual(self.decide(ranked, "Zalika", "wanted"), "none")

    def test_ordinary_fighting_does_not_move_the_camera(self):
        self.assertEqual(self.decide([{"name": "Grukmar", "score": 1}], "Zalika", "wanted"), "none")

    def test_unanswering_or_unknown_top_body_is_not_wanted(self):
        self.assertEqual(self.decide([{"name": "Grukmar", "score": 3}], "Zalika", "wanted", down=["Grukmar"]), "none")
        self.assertEqual(self.decide([{"name": "Stranger", "score": 3}], "Zalika", "wanted"), "none")

    def test_round_robin_skips_bodies_that_do_not_answer(self):
        self.assertEqual(self.decide([], "Grukmar", "pick $current"), "Tinkwyn")
        self.assertEqual(self.decide([], "Grukmar", "pick $current", down=["Tinkwyn"]), "Zalika")
        self.assertEqual(self.decide([], "Zalika", "pick $current"), "Grukmar")

    def test_empty_spool_settings_stop_the_rotation_before_it_deletes_anything(self):
        work = Path(tempfile.mkdtemp())
        self.addCleanup(subprocess.run, ["rm", "-rf", str(work)])
        (work / "roster.txt").write_text(ROSTER)
        for empty in ("SPOOL_ROOT", "ROTATION_SOURCE", "VIEW_ROOT"):
            settings = {"STATE_DIR": f"{work}/state", "VIEW_ROOT": f"{work}/views", "SPOOL_ROOT": f"{work}/spool",
                        "ROTATION_SOURCE": "pvp", "ROTATION_ROSTER": f"{work}/roster.txt"}
            settings[empty] = ""
            (work / "live.env").write_text("".join(f"{k}='{v}'\n" for k, v in settings.items()))
            for script in ("rotate.sh", "view.sh"):
                if script == "view.sh" and empty == "ROTATION_SOURCE":
                    continue
                result = subprocess.run(["bash", str(LIVE / script), "k", "Grukmar", "8700", "97", "ip", "gpu", "glob"],
                                        env={"LIVE_ENV": f"{work}/live.env", "PATH": "/usr/bin:/bin"},
                                        capture_output=True, text=True, timeout=30)
                self.assertNotEqual(result.returncode, 0, f"{script} ran with {empty} empty")
                self.assertIn(empty, result.stderr)
            self.assertFalse((work / "state" / "rotate.pid").exists())


if __name__ == "__main__":
    unittest.main()
