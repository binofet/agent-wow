"""Run with: python3 -B dev/policy_train/test_caststate.py"""
import gzip
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import caststate  # noqa: E402
import rows as rowfile  # noqa: E402


def spell_row(tick, episode, spell=10916, cast_ms=1500, gcd_ms=1500, outcome=None, press=True):
    button = {"kind": "spell", "slot": 0, "id": spell} if press else {"kind": "none"}
    return {"t": "row", "tick": tick, "action_id": "a%d" % tick, "header": {"episode": episode},
            "act": {"button": button, "target": {"kind": "unit", "slot": 1}},
            "obs": {"tick": tick, "spells": [{"slot": 0, "id": spell, "cast_ms": cast_ms, "gcd_ms": gcd_ms}]},
            "outcome": outcome}


def started(tick, episode, spell=10916, cast_ms=1500, gcd_ms=1500):
    return spell_row(tick, episode, spell, cast_ms, gcd_ms,
                     outcome={"t": "outcome", "tick": tick, "action_id": "a%d" % tick, "status": "accepted",
                              "payload": {"server_cast_start": True, "spell_id": spell}})


def instant(tick, episode, spell=19242, cast_ms=0, gcd_ms=1500):
    return spell_row(tick, episode, spell, cast_ms, gcd_ms,
                     outcome={"t": "outcome", "tick": tick, "action_id": "i%d" % tick, "status": "accepted",
                              "payload": {"server_cast_start": True, "spell_id": spell}})


def rejected(tick, episode, code, spell=10916, cast_ms=1500, gcd_ms=1500):
    return spell_row(tick, episode, spell, cast_ms, gcd_ms,
                     outcome={"t": "outcome", "tick": tick, "action_id": "a%d" % tick, "status": "failed",
                              "payload": {"server_failure": code, "server_failure_known": True}})


def written(tick, episode, spell=10916, cast_ms=1500, gcd_ms=1500):
    return spell_row(tick, episode, spell, cast_ms, gcd_ms,
                     outcome={"t": "outcome", "tick": tick, "action_id": "a%d" % tick, "status": "sent",
                              "reason": {"phase": "transport_written"},
                              "payload": {"transport_written": True}})


class TickArithmeticTest(unittest.TestCase):
    def test_ticks_round_up(self):
        self.assertEqual(caststate._ticks(1500), 6)
        self.assertEqual(caststate._ticks(0), 0)
        self.assertEqual(caststate._ticks(1200), 5)
        self.assertEqual(caststate._ticks(None), 0)

    def test_spell_times_from_the_recorded_spellbook(self):
        row = spell_row(1, "ep")
        self.assertEqual(caststate._spell_times(row, 10916), (1500, 1500))
        self.assertEqual(caststate._spell_times(row, 99999), (None, None))


class DeriveTest(unittest.TestCase):
    def test_no_presses_means_idle(self):
        states = caststate.derive([spell_row(t, "ep", press=False) for t in range(5)])
        for state in states:
            self.assertEqual(state, {"casting": False, "cast_remaining_ms": 0, "gcd_remaining_ms": 0})

    def test_started_cast_occupies_the_ticks_after_the_press(self):
        # The press's own row is the observation before the press: not casting
        # there. A 1500 ms cast started at tick 10 is mid-cast at ticks 11..15.
        row_list = [spell_row(t, "ep", press=False) for t in range(8, 10)]
        row_list.append(started(10, "ep"))
        row_list += [spell_row(t, "ep", press=False) for t in range(11, 18)]
        states = caststate.derive(row_list)
        self.assertFalse(states[2]["casting"])  # tick 10, the press tick
        for tick in range(11, 16):
            state = states[tick - 8]
            self.assertTrue(state["casting"], tick)
            self.assertEqual(state["cast_remaining_ms"], (10 + 6 - tick) * 250, tick)
            self.assertEqual(state["gcd_remaining_ms"], (10 + 6 - tick) * 250, tick)
        for tick in (16, 17):
            state = states[tick - 8]
            self.assertFalse(state["casting"], tick)
            self.assertEqual(state["gcd_remaining_ms"], 0, tick)

    def test_instant_cast_has_no_casting_ticks_but_starts_the_gcd(self):
        row_list = [instant(10, "ep")] + [spell_row(t, "ep", press=False) for t in range(11, 17)]
        states = caststate.derive(row_list)
        for index, tick in enumerate(range(10, 17)):
            state = states[index]
            self.assertFalse(state["casting"], tick)
            self.assertEqual(state["cast_remaining_ms"], 0, tick)
        self.assertEqual(states[1]["gcd_remaining_ms"], 1250)  # tick 11
        self.assertEqual(states[5]["gcd_remaining_ms"], 250)   # tick 15
        self.assertEqual(states[6]["gcd_remaining_ms"], 0)     # tick 16

    def test_rejected_presses_start_nothing(self):
        row_list = [rejected(10, "ep", 105), rejected(11, "ep", 67)]
        row_list += [spell_row(t, "ep", press=False) for t in range(12, 18)]
        for state in caststate.derive(row_list):
            self.assertFalse(state["casting"])
            self.assertEqual(state["gcd_remaining_ms"], 0)

    def test_unknown_corroborated_by_a_later_105(self):
        # written(10) then a 105 at 11: the 105 needs a cast in progress, so
        # the unknown at 10 is corroborated as a start when asked for.
        row_list = [written(10, "ep"), rejected(11, "ep", 105)]
        row_list += [spell_row(t, "ep", press=False) for t in range(12, 18)]
        with_corroboration = caststate.derive(row_list)
        without = caststate.derive(row_list, corroborate_unknowns=False)
        self.assertTrue(with_corroboration[1]["casting"])       # tick 11
        self.assertEqual(with_corroboration[1]["cast_remaining_ms"], 1250)
        self.assertFalse(without[1]["casting"])
        self.assertTrue(with_corroboration[5]["casting"])       # tick 15, last busy tick
        self.assertFalse(with_corroboration[6]["casting"])      # tick 16, cast over

    def test_unknown_without_a_later_105_stays_unknown(self):
        row_list = [written(10, "ep"), spell_row(11, "ep", press=False)]
        row_list += [spell_row(t, "ep", press=False) for t in range(12, 18)]
        for state in caststate.derive(row_list):
            self.assertFalse(state["casting"])

    def test_unknown_chain_resolves_to_the_earliest_member(self):
        # Two unknowns then a 105: the earliest unknown began the cast.
        row_list = [written(10, "ep"), written(11, "ep"), rejected(12, "ep", 105)]
        row_list += [spell_row(t, "ep", press=False) for t in range(13, 18)]
        states = caststate.derive(row_list)
        self.assertTrue(states[3]["casting"])   # tick 12, the 105 tick
        self.assertTrue(states[5]["casting"])   # tick 15, still inside the corroborated cast
        self.assertFalse(states[6]["casting"])  # tick 16, over

    def test_state_resets_at_an_episode_boundary(self):
        row_list = [started(10, "ep1")] + [spell_row(t, "ep1", press=False) for t in range(11, 14)]
        row_list += [spell_row(t, "ep2", press=False) for t in range(0, 4)]
        states = caststate.derive(row_list)
        self.assertTrue(states[1]["casting"])   # ep1 tick 11
        self.assertFalse(states[4]["casting"])  # ep2 tick 0: nothing survived
        self.assertEqual(states[4]["gcd_remaining_ms"], 0)

    def test_positions_align_with_the_input(self):
        row_list = [started(10, "ep"), spell_row(11, "ep", press=False), rejected(12, "ep", 105)]
        self.assertEqual(len(caststate.derive(row_list)), 3)

    def test_spell_missing_from_the_spellbook_contributes_no_window(self):
        row_list = [spell_row(10, "ep", spell=99999, outcome=None),
                    {"t": "row", "tick": 11, "header": {"episode": "ep"},
                     "act": {"button": {"kind": "spell", "slot": 0, "id": 99999}},
                     "obs": {"tick": 11, "spells": []},
                     "outcome": {"t": "outcome", "tick": 11, "action_id": "x", "status": "accepted",
                                 "payload": {"server_cast_start": True}}}]
        row_list += [spell_row(t, "ep", press=False) for t in range(12, 16)]
        for state in caststate.derive(row_list):
            self.assertFalse(state["casting"])
            self.assertEqual(state["gcd_remaining_ms"], 0)


class ThroughRowsTest(unittest.TestCase):
    """A tiny canned episode read back through rows.rows()."""

    def test_derive_over_a_canned_episode(self):
        root = tempfile.mkdtemp()
        episode = os.path.join(root, "92", "92-s-1-1")
        os.makedirs(episode)
        header = {"t": "header", "format": "policy-rows-v1", "schema_version": 1,
                  "episode": "92-s-1-1", "body_guid": "92", "segment": 0}
        with gzip.open(os.path.join(episode, "seg-000000.ndjson.gz"), "wt", encoding="utf-8") as out:
            records = [header,
                       spell_row(1, "92-s-1-1", press=False),
                       started(2, "92-s-1-1"),
                       {"t": "outcome", "tick": 2, "action_id": "a2", "status": "accepted",
                        "payload": {"server_cast_start": True, "spell_id": 10916}},
                       spell_row(3, "92-s-1-1", press=False),
                       rejected(4, "92-s-1-1", 105),
                       {"t": "outcome", "tick": 4, "action_id": "a4", "status": "failed",
                        "payload": {"server_failure": 105, "server_failure_known": True}}]
            for record in records:
                out.write(json.dumps(record) + "\n")
        states = caststate.derive(rowfile.rows(root))
        self.assertEqual(len(states), 4)
        self.assertFalse(states[0]["casting"])   # tick 1, before the press
        self.assertFalse(states[1]["casting"])   # tick 2, the press tick itself
        self.assertTrue(states[2]["casting"])    # tick 3, mid-cast
        self.assertEqual(states[2]["cast_remaining_ms"], 1250)  # (2+6-3)*250
        self.assertTrue(states[3]["casting"])    # tick 4, the 105 tick
        self.assertEqual(states[3]["cast_remaining_ms"], 1000)  # (2+6-4)*250


if __name__ == "__main__":
    unittest.main()