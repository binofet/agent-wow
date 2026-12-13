"""Run with: python3 -B dev/policy_train/test_rows.py"""
import gzip
import subprocess
import shutil
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import features  # noqa: E402
import rows  # noqa: E402


def write(path, records, truncate=False):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with gzip.open(path, "wt", encoding="utf-8") as out:
        for record in records:
            out.write(json.dumps(record) + "\n")
        if truncate:
            out.write('{"t":"row","tick":99,"obs":{"se')


def header(segment=0):
    return {"t": "header", "format": "policy-rows-v1", "schema_version": 1, "episode": "92-s-1-1", "body_guid": "92", "segment": segment,
            "source": "human", "observer_guid": "91"}


def row(tick, button, target=None, action_id=None, source="human"):
    observation = {
        "tick": tick, "t_ms": tick * 250,
        "self": {"slot": 0, "hp": 900, "hp_max": 1000, "power": 50, "power_max": 100, "alive": True, "in_combat": True, "pos": [0, 0, 0]},
        "units": [
            {"slot": 1, "kind": "party", "hp": 200, "hp_max": 1000, "alive": True, "dist": 5.0, "rel": [3, 4, 0], "target": 2},
            {"slot": 2, "kind": "creature", "hp": 80, "hp_max": 80, "alive": True, "dist": 30.0, "rel": [0, 30, 0], "target": 1, "attackable": True},
        ],
        "spells": [{"slot": 0, "id": 2061}], "zones": [], "known": {"spellbook": "partial", "viewpoint": "observer"},
    }
    record = {"t": "row", "tick": tick, "t_ms": tick * 250, "unix_ms": 1000 + tick * 250, "source": source, "obs": observation,
              "act": {"button": button, "target": target or {"kind": "keep"}, "move": {}}}
    if action_id:
        record["action_id"] = action_id
    return record


class RowsTest(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        episode = os.path.join(self.root, "92", "92-s-1-1")
        write(os.path.join(episode, "seg-000000.ndjson.gz"), [
            header(),
            {"t": "slot", "tick": 1, "table": "unit", "op": "assign", "slot": 0, "guid": "92"},
            row(1, {"kind": "none"}),
            row(2, {"kind": "spell", "slot": 0, "id": 2061}, {"kind": "unit", "slot": 1}, "h1"),
            {"t": "outcome", "tick": 2, "action_id": "h1", "status": "sent"},
            {"t": "shadow", "tick": 2, "source": "nn:x", "status": "answered", "act": {"button": {"kind": "none"}, "target": {"kind": "keep"}}},
        ])
        write(os.path.join(episode, "seg-000001.ndjson.gz"), [
            header(1),
            {"t": "outcome", "tick": 6, "action_id": "h1", "status": "accepted"},
            row(7, {"kind": "attack"}, {"kind": "self"}, "h2", source="lua:abc"),
        ], truncate=True)

    def test_rows_join_final_outcome_across_segments_and_survive_truncation(self):
        got = list(rows.rows(self.root))
        self.assertEqual([r["tick"] for r in got], [1, 2, 7])
        self.assertIsNone(got[0]["outcome"])
        self.assertEqual(got[1]["outcome"]["status"], "accepted")  # the last outcome wins
        self.assertEqual(got[1]["shadow"]["source"], "nn:x")
        self.assertIsNone(got[2]["outcome"])  # pressed, never reported
        self.assertEqual(got[2]["header"]["observer_guid"], "91")
        self.assertEqual([r["tick"] for r in rows.rows(self.root, sources=["lua:"])], [7])
        self.assertEqual([rows.button_label(r["act"]) for r in got], ["none", "spell:2061", "attack"])
        self.assertEqual([rows.target_slot(r["act"]) for r in got], [None, 1, 0])

    def test_zstd_segments_read_like_gzip_ones(self):
        if shutil.which("zstd") is None:
            self.skipTest("no zstd command to write the fixture with")
        root = tempfile.mkdtemp()
        episode = os.path.join(root, "92", "92-s-2-1")
        os.makedirs(episode)
        lines = [header(), row(1, {"kind": "none"}), row(2, {"kind": "attack"}, {"kind": "self"}, "z1")]
        text = "".join(json.dumps(line) + "\n" for line in lines)
        subprocess.run(["zstd", "-q", "-o", os.path.join(episode, "seg-000000.ndjson.zst")], input=text.encode(), check=True)
        # A second segment cut off mid-record, as a copy of an open recording is.
        more = (json.dumps(header(1)) + "\n" + json.dumps(row(3, {"kind": "none"})) + "\n" + json.dumps(row(4, {"kind": "none"}))[:40]).encode()
        packed = subprocess.run(["zstd", "-q", "-c"], input=more, check=True, capture_output=True).stdout
        with open(os.path.join(episode, "seg-000001.ndjson.zst"), "wb") as out:
            out.write(packed[:-5])
        self.assertEqual(rows.episodes(root), [episode])
        module = rows._zstd
        for reader in ([module, None] if module is not None else [None]):
            rows._zstd = reader  # None reads through the zstd command instead
            try:
                ticks = [r["tick"] for r in rows.rows(root)]
            finally:
                rows._zstd = module
            self.assertEqual(ticks[:2], [1, 2])
            self.assertLessEqual(len(ticks), 3)

    def test_unknown_format_is_refused(self):
        bad = os.path.join(self.root, "93", "e", "seg-000000.ndjson.gz")
        write(bad, [{"t": "header", "format": "policy-rows-v9", "schema_version": 1}])
        with self.assertRaises(ValueError):
            list(rows.rows(self.root))

    def test_features_have_a_fixed_shape_and_mark_unknowns(self):
        got = list(rows.rows(self.root))
        example = features.encode(got[1]["obs"])
        self.assertEqual(len(example["self"]), features.SELF_WIDTH)
        self.assertEqual(len(example["units"]), features.MAX_UNITS)
        self.assertTrue(all(len(unit) == len(features.UNIT_NAMES) for unit in example["units"]))
        # Candidate 0 is the body; units follow nearest first; the rest is padding.
        self.assertEqual(example["slots"][:3], [0, 1, 2])
        self.assertEqual(example["mask"][:4], [1, 1, 1, 0])
        self.assertEqual(features.candidate_of(example, rows.target_slot(got[1]["act"])), 1)
        self.assertIsNone(features.candidate_of(example, 77))
        # An unknown value is a zero with its known-flag off, never a guess.
        blind = dict(got[1]["obs"], self={"slot": 0})
        encoded = features.encode(blind)["self"]
        self.assertEqual(encoded[features.SELF_NAMES.index("hp_known")], 0.0)
        self.assertEqual(encoded[features.SELF_NAMES.index("hp")], 0.0)


    def test_history_gives_changes_and_never_guesses_across_a_gap(self):
        def tick(number, hp, power):
            return {"tick": number, "self": {"hp": 100, "hp_max": 100, "power": power, "power_max": 100, "auras": []},
                    "units": [{"slot": 3, "kind": "party", "hp": hp, "hp_max": 100, "dist": 5,
                               "auras": [{"spell": 7, "caster": 0, "remaining_ms": 30000}, {"spell": 9, "caster": 2, "positive": False}]}]}
        names, history, seen = features.unit_names((7, 9)), features.History(), {}
        for number, hp, power in [(1, 100, 100), (2, 90, 100), (3, 80, 60), (5, 50, 60), (2, 50, 60)]:
            example = features.encode(tick(number, hp, power), (7, 9), history)
            self.assertEqual(len(example["units"][1]), len(names))
            self.assertEqual(len(example["units"][-1]), len(names))  # padding has the same width
            seen[len(seen)] = (dict(zip(names, example["units"][1])), dict(zip(features.SELF_NAMES, example["self"])))
        unit, body = seen[0]
        self.assertEqual((unit["hp_d1_known"], body["power_d1_known"], body["power_drop_seen"]), (0.0, 0.0, 0.0))
        self.assertEqual((unit["aura_7"], unit["aura_7_mine"], unit["aura_7_remaining"], unit["aura_9"], unit["aura_9_mine"]), (1.0, 1.0, 0.5, 1.0, 0.0))
        self.assertEqual(unit["harmful_auras"], 0.2)
        unit, body = seen[1]
        self.assertAlmostEqual(unit["hp_d1"], -0.1)
        unit, body = seen[2]  # the body's power fell: it just cast
        self.assertAlmostEqual(body["power_d1"], -0.4)
        self.assertEqual(body["power_drop_seen"], 1.0)
        unit, body = seen[3]  # tick 4 was never seen
        self.assertEqual((unit["hp_d1_known"], body["power_d1_known"]), (0.0, 0.0))
        self.assertEqual(body["since_power_drop"], 2 / 40.0)
        unit, body = seen[4]  # a tick going backwards is a new episode
        self.assertEqual((unit["hp_d1_known"], body["power_drop_seen"], body["history_ticks"]), (0.0, 0.0, 0.0))

if __name__ == "__main__":
    unittest.main()
