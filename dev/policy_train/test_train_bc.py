"""Tests for the common-reference scoring in train_bc.py.

The four-model comparison scores every model against the same reference: the
held-out presses labelled `started` by castlabels, whatever curation the model
was trained with. These cover press_reference() and common_reference_scores()
with hand-computed values.

Run: $PY -B -m unittest discover dev/policy_train
"""
import unittest

try:
    import numpy as np
    import train_bc
except ImportError:  # torch or numpy is not installed
    np = None
    train_bc = None


def press_row(kind, outcome):
    return {"act": {"button": {"kind": kind, "id": 10916}}, "outcome": outcome}


@unittest.skipIf(train_bc is None, "torch/numpy not installed")
class PressReferenceTest(unittest.TestCase):
    def test_accepted_press_is_reference(self):
        self.assertTrue(train_bc.press_reference(press_row("spell", {"status": "accepted", "payload": {}})))

    def test_server_cast_start_payload_is_reference(self):
        self.assertTrue(train_bc.press_reference(
            press_row("spell", {"status": "sent", "payload": {"server_cast_start": True}})))

    def test_cast_in_progress_rejection_is_not(self):
        self.assertFalse(train_bc.press_reference(
            press_row("spell", {"status": "failed",
                                "payload": {"server_failure_known": True, "server_failure": 105}})))

    def test_not_ready_rejection_is_not(self):
        self.assertFalse(train_bc.press_reference(
            press_row("spell", {"status": "failed",
                                "payload": {"server_failure_known": True, "server_failure": 67}})))

    def test_not_sent_is_not(self):
        self.assertFalse(train_bc.press_reference(press_row("spell", {"status": "not_sent"})))

    def test_unknown_is_not(self):
        self.assertFalse(train_bc.press_reference(press_row("spell", {"status": "sent", "payload": {}})))

    def test_no_outcome_is_not(self):
        self.assertFalse(train_bc.press_reference(press_row("spell", None)))

    def test_no_press_is_not(self):
        self.assertFalse(train_bc.press_reference(press_row("none", {"status": "accepted", "payload": {}})))

    def test_aux_press_accepted_is_reference(self):
        # aux presses are not curated away; an accepted one is a started press.
        self.assertTrue(train_bc.press_reference(press_row("aux", {"status": "accepted", "payload": {}})))


@unittest.skipIf(train_bc is None, "torch/numpy not installed")
class CommonReferenceScoresTest(unittest.TestCase):
    def test_hand_computed(self):
        # Five held-out rows, one episode, ticks far apart so "within 2 ticks"
        # only ever matches the exact tick. Three reference presses (rows 0, 2, 3).
        ref = np.asarray([True, False, True, True, False])
        raw_button = np.asarray([2, 3, 2, 4, 0], np.int64)
        true_target = np.asarray([1, -1, 0, 1, -1], np.int64)
        lowest = np.asarray([1, 9, 1, 1, 0], np.int64)
        predicted_press = np.asarray([True, True, False, True, False])
        spaced_press = np.asarray([True, False, True, True, False])
        press_choice = np.asarray([2, 2, 0, 4, 1], np.int64)
        target_given_true = np.asarray([1, 0, 0, 0, 0], np.int64)
        tick = np.asarray([0, 10, 20, 30, 40], np.int64)
        episode = np.asarray([0, 0, 0, 0, 0], np.int64)
        out = train_bc.common_reference_scores(ref, raw_button, true_target, lowest,
                                               predicted_press, spaced_press, press_choice,
                                               target_given_true, tick, episode)
        two_thirds = round(2 / 3, 4)
        self.assertEqual(out["presses"], 3)
        # Exact tick: predictions on rows 0, 1 and 3; rows 0 and 3 are
        # reference, row 1 (tick 10) is near nothing.
        self.assertEqual(out["press_this_exact_tick"]["precision"], two_thirds)
        self.assertEqual(out["press_this_exact_tick"]["recall"], two_thirds)
        self.assertEqual(out["press_this_exact_tick"]["predicted_presses"], 3)
        # Within 2 ticks: predictions on rows 0 and 3 are near reference rows
        # 0 and 3; near_true misses reference row 2 (tick 20, no prediction
        # within 2 ticks).
        self.assertEqual(out["press_within_2_ticks"]["precision"], two_thirds)
        self.assertEqual(out["press_within_2_ticks"]["recall"], two_thirds)
        # Spaced predictions land exactly on all three reference rows.
        self.assertEqual(out["press_spaced_within_2_ticks"]["precision"], 1.0)
        self.assertEqual(out["press_spaced_within_2_ticks"]["recall"], 1.0)
        self.assertEqual(out["press_spaced_exact_tick"]["precision"], 1.0)
        self.assertEqual(out["press_spaced_exact_tick"]["recall"], 1.0)
        # Button given a press: reference rows 0, 2, 3; choices [2, 0, 4] vs
        # raw [2, 2, 4] -> two right. Majority raw button is 2, twice in ref.
        self.assertEqual(out["which_button_given_a_press"]["accuracy"], two_thirds)
        self.assertEqual(out["which_button_given_a_press"]["baseline_most_frequent"], two_thirds)
        # Target given the button: reference targets [1, 0, 1]; choices
        # [1, 0, 0] -> two right. Majority target 1, twice. Most-hurt baseline
        # [1, 1, 1] vs [1, 0, 1] -> two right.
        self.assertEqual(out["which_target_given_the_button"]["rows"], 3)
        self.assertEqual(out["which_target_given_the_button"]["accuracy"], two_thirds)
        self.assertEqual(out["which_target_given_the_button"]["baseline_most_frequent_candidate"], two_thirds)
        self.assertEqual(out["which_target_given_the_button"]["baseline_most_hurt_player"], two_thirds)

    def test_empty_reference_does_not_raise(self):
        ref = np.zeros(4, bool)
        raw_button = np.zeros(4, np.int64)
        true_target = np.full(4, -1, np.int64)
        lowest = np.zeros(4, np.int64)
        predicted_press = np.asarray([True, False, False, False])
        spaced_press = np.zeros(4, bool)
        press_choice = np.zeros(4, np.int64)
        target_given_true = np.zeros(4, np.int64)
        tick = np.arange(4, dtype=np.int64)
        episode = np.zeros(4, np.int64)
        out = train_bc.common_reference_scores(ref, raw_button, true_target, lowest,
                                               predicted_press, spaced_press, press_choice,
                                               target_given_true, tick, episode)
        self.assertEqual(out["presses"], 0)
        self.assertEqual(out["press_this_exact_tick"]["precision"], 0.0)
        self.assertEqual(out["press_this_exact_tick"]["recall"], 0.0)
        self.assertEqual(out["which_target_given_the_button"]["rows"], 0)


if __name__ == "__main__":
    unittest.main()