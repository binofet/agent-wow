"""Run with: python3 -B dev/policy_train/test_castlabels.py"""
import gzip
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import castlabels  # noqa: E402
import rows  # noqa: E402


def outcome(status, phase=None, **payload):
    record = {"t": "outcome", "tick": 1, "action_id": "a1", "status": status,
              "reason": {"phase": phase} if phase else {}}
    if payload:
        record["payload"] = payload
    return record


def spell_row(tick, action_id, spell=10916, power=1000):
    return {"t": "row", "tick": tick, "t_ms": tick * 250, "unix_ms": 1000 + tick * 250,
            "source": "lua:test", "action_id": action_id,
            "obs": {"tick": tick, "t_ms": tick * 250,
                    "self": {"slot": 0, "hp": 900, "hp_max": 1000, "power": power,
                             "power_max": 1000, "alive": True, "in_combat": True, "pos": [0, 0, 0]},
                    "units": [], "spells": [{"slot": 0, "id": spell, "cost": 234, "cast_ms": 1500}],
                    "zones": [], "known": {"spellbook": "partial"}},
            "act": {"button": {"kind": "spell", "slot": 0, "id": spell},
                    "target": {"kind": "unit", "slot": 1}, "move": {}}}


class CastLabelTest(unittest.TestCase):
    def test_confirmed_effect_is_started(self):
        got = castlabels.cast_label(outcome("accepted", "confirmed_heal",
                                            server_cast_start=True, server_cast_go=True,
                                            server_failure=0, server_failure_known=False,
                                            effect_observed=True, spell_id=10916))
        self.assertEqual(got, castlabels.STARTED)

    def test_cast_started_without_verified_effect_is_still_started(self):
        # settled_unverified: the server began the cast (SMSG_SPELL_START/GO seen),
        # the effect itself was never reconciled.
        got = castlabels.cast_label(outcome("sent", "server_cast_go_effect_unverified",
                                            server_cast_start=True, server_cast_go=True,
                                            server_failure=0, server_failure_known=False,
                                            transport_written=True, spell_id=10916))
        self.assertEqual(got, castlabels.STARTED)

    def test_cast_started_then_interrupted_is_started(self):
        # server_failure 40 (interrupted) with server_cast_start: the cast ran,
        # then failed. The failure code stays in the record, not the label.
        got = castlabels.cast_label(outcome("failed", "server_rejected_no_replay",
                                            server_cast_start=True,
                                            server_failure=40, server_failure_known=True))
        self.assertEqual(got, castlabels.STARTED)

    def test_result_105_is_rejected_cast_in_progress(self):
        got = castlabels.cast_label(outcome("failed", "server_rejected_no_replay",
                                            server_cast_start=False,
                                            server_failure=105, server_failure_known=True))
        self.assertEqual(got, castlabels.REJECTED_CAST_IN_PROGRESS)

    def test_result_67_is_rejected_cooldown(self):
        got = castlabels.cast_label(outcome("failed", "server_rejected_no_replay",
                                            server_cast_start=False,
                                            server_failure=67, server_failure_known=True))
        self.assertEqual(got, castlabels.REJECTED_COOLDOWN)

    def test_other_definitive_rejections_are_rejected_other(self):
        for code in (85, 51, 47, 68):  # no power, moving, line of sight, not shapeshifted
            got = castlabels.cast_label(outcome("failed", "server_rejected_no_replay",
                                                server_failure=code, server_failure_known=True))
            self.assertEqual(got, castlabels.REJECTED_OTHER, code)

    def test_failure_without_known_flag_is_unknown(self):
        got = castlabels.cast_label(outcome("failed", "server_rejected_no_replay",
                                            server_failure_known=False))
        self.assertEqual(got, castlabels.UNKNOWN)

    def test_transport_written_alone_is_unknown(self):
        got = castlabels.cast_label(outcome("sent", "transport_written",
                                            transport_written=True, spell_id=10916))
        self.assertEqual(got, castlabels.UNKNOWN)

    def test_never_dispatched_is_a_definitive_negative(self):
        got = castlabels.cast_label(outcome("not_sent"))
        self.assertEqual(got, castlabels.REJECTED_OTHER)

    def test_unrecognized_status_is_unknown(self):
        self.assertEqual(castlabels.cast_label(outcome("unknown")), castlabels.UNKNOWN)
        self.assertEqual(castlabels.cast_label(outcome("whatever")), castlabels.UNKNOWN)

    def test_missing_outcome_is_unknown(self):
        self.assertEqual(castlabels.cast_label(None), castlabels.UNKNOWN)

    def test_label_press_reads_the_joined_outcome(self):
        row = spell_row(2, "a1")
        self.assertEqual(castlabels.label_press(row), castlabels.UNKNOWN)  # nothing joined yet
        row["outcome"] = outcome("failed", "server_rejected_no_replay",
                                 server_failure=105, server_failure_known=True)
        self.assertEqual(castlabels.label_press(row), castlabels.REJECTED_CAST_IN_PROGRESS)


class ThroughRowsTest(unittest.TestCase):
    """A tiny canned episode read back through rows.rows()."""

    def setUp(self):
        self.root = tempfile.mkdtemp()
        episode = os.path.join(self.root, "92", "92-s-1-1")
        os.makedirs(episode)
        header = {"t": "header", "format": "policy-rows-v1", "schema_version": 1,
                  "episode": "92-s-1-1", "body_guid": "92", "segment": 0,
                  "source": "lua:test", "observer_guid": "91"}
        with gzip.open(os.path.join(episode, "seg-000000.ndjson.gz"), "wt", encoding="utf-8") as out:
            records = [
                header,
                spell_row(1, "p1"),   # transport only: unknown
                {"t": "outcome", "tick": 1, "action_id": "p1", "status": "sent",
                 "reason": {"phase": "transport_written"},
                 "payload": {"transport_written": True, "spell_id": 10916}},
                spell_row(2, "p2", power=1000),   # started, effect unverified
                {"t": "outcome", "tick": 2, "action_id": "p2", "status": "sent",
                 "reason": {"phase": "server_cast_go_effect_unverified"},
                 "payload": {"server_cast_start": True, "server_cast_go": True, "spell_id": 10916}},
                spell_row(3, "p3"),   # rejected: cast in progress
                {"t": "outcome", "tick": 3, "action_id": "p3", "status": "failed",
                 "reason": {"phase": "server_rejected_no_replay"},
                 "payload": {"server_failure": 105, "server_failure_known": True}},
                spell_row(4, "p4"),   # rejected: not ready (GCD)
                {"t": "outcome", "tick": 4, "action_id": "p4", "status": "failed",
                 "reason": {"phase": "server_rejected_no_replay"},
                 "payload": {"server_failure": 67, "server_failure_known": True}},
                spell_row(5, "p5"),   # interim not_sent, later reconciled to accepted
                {"t": "outcome", "tick": 5, "action_id": "p5", "status": "not_sent", "reason": {}},
                {"t": "outcome", "tick": 6, "action_id": "p5", "status": "accepted",
                 "reason": {"phase": "confirmed_heal"},
                 "payload": {"server_cast_start": True, "effect_observed": True}},
                spell_row(7, "p6"),   # pressed, never reported: unknown
            ]
            for record in records:
                out.write(json.dumps(record) + "\n")

    def test_labels_agree_when_read_through_rows(self):
        got = {row["action_id"]: castlabels.label_press(row) for row in rows.rows(self.root)}
        self.assertEqual(got, {
            "p1": castlabels.UNKNOWN,                      # transport_written only
            "p2": castlabels.STARTED,                      # cast started, effect unverified
            "p3": castlabels.REJECTED_CAST_IN_PROGRESS,    # 105
            "p4": castlabels.REJECTED_COOLDOWN,            # 67
            "p5": castlabels.STARTED,                      # last outcome wins: accepted
            "p6": castlabels.UNKNOWN,                      # no outcome at all
        })


if __name__ == "__main__":
    unittest.main()