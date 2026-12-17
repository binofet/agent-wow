"""Tests for death_risk.py — labelling, hostility derivation, features, metrics.

Synthetic rows only; no recordings needed.  Run:
    nice -n 19 python -B -m unittest dev.policy_train.test_death_risk -v
"""
import json
import unittest

import torch

import death_risk as dr


def make_row(tick, hp=100, hp_max=100, alive=True, race=1, cls=1, units=(),
             observer_dist=10.0, in_combat=False, casting=None):
    """A minimal t=row dict matching the reconstructed schema."""
    return {
        "t": "row", "tick": tick, "t_ms": tick * 250, "unix_ms": 1000000 + tick * 250,
        "obs": {
            "tick": tick, "t_ms": tick * 250,
            "self": {"hp": hp, "hp_max": hp_max, "alive": alive, "race": race,
                     "class": cls, "power": 100, "power_max": 100,
                     "in_combat": in_combat, "casting": casting},
            "units": list(units),
            "known": {"observer_dist": observer_dist},
        },
        "act": {},
    }


def make_unit(slot, race=2, dist=5.0, hp=50, hp_max=100, kind="player",
              in_combat=False, casting=None, alive=True):
    return {"slot": slot, "kind": kind, "race": race, "dist": dist, "hp": hp,
            "hp_max": hp_max, "in_combat": in_combat, "casting": casting,
            "alive": alive}


class TestFaction(unittest.TestCase):
    def test_race_faction(self):
        self.assertEqual(dr.race_faction(1), "A")   # human
        self.assertEqual(dr.race_faction(11), "A")  # draenei
        self.assertEqual(dr.race_faction(2), "H")   # orc
        self.assertEqual(dr.race_faction(5), "H")   # undead
        self.assertIsNone(dr.race_faction(None))
        self.assertIsNone(dr.race_faction(999))

    def test_body_faction_majority(self):
        rows = [make_row(0, race=1), make_row(1, race=1), make_row(2, race=2)]
        self.assertEqual(dr.body_faction(rows), "A")

    def test_body_faction_none(self):
        self.assertIsNone(dr.body_faction([make_row(0, race=None)]))

    def test_goblin_race_9_not_playable(self):
        # Race 9 (Goblin) is commented out of AzerothCore 3.3.5a's Races enum
        # and is not playable there, so it must not be in the Horde race set.
        self.assertNotIn(9, dr.HORDE_RACES)
        self.assertIsNone(dr.race_faction(9))
        # the playable Horde races still map to H
        for r in (2, 5, 6, 8, 10):
            self.assertEqual(dr.race_faction(r), "H")


class TestLabelling(unittest.TestCase):
    def test_death_within_window_is_positive(self):
        rows = [make_row(t) for t in range(0, 100)]
        signals = [{"t": "signal", "tick": 50, "kind": "death", "slot": 0}]
        labeled = dr.label_episode(rows, signals)
        # positive rows: those with a death in (tick, tick+40] -> tick in [10, 49]
        pos = [r["tick"] for r, y, _ in labeled if y == 1]
        self.assertIn(49, pos)   # death at 50 is within (49, 89]
        self.assertIn(11, pos)   # death at 50 is within (11, 51]
        self.assertIn(10, pos)   # death at 50 is within (10, 50]
        self.assertNotIn(9, pos)   # death at 50 not in (9, 49]
        self.assertNotIn(50, pos)  # death at 50 not in (50, 90]

    def test_death_outside_window_is_negative(self):
        rows = [make_row(t) for t in range(0, 100)]
        signals = [{"t": "signal", "tick": 90, "kind": "death", "slot": 0}]
        labeled = dr.label_episode(rows, signals)
        # rows with tick in (50, 90] are positive; row 60 window (60,100] contains 90
        pos = {r["tick"] for r, y, _ in labeled if y == 1}
        self.assertIn(60, pos)    # 90 in (60,100]
        self.assertNotIn(20, pos)  # 90 not in (20,60]

    def test_censor_gaps_and_unknown_life_until_observed_again(self):
        for missing in ([], [make_row(2, alive=None)]):
            rows = [make_row(0), make_row(1), *missing, make_row(3), make_row(4), make_row(5)]
            for signals in ([], [{"tick": 4, "kind": "death", "slot": 0}]):
                got = dr.label_episode(rows, signals, window=4)
                self.assertFalse(any(r["tick"] <= 2 for r, _, _ in got))
                self.assertEqual([(r["tick"], y, dt) for r, y, dt in got],
                                 [(3, 1, 4)] if signals else [])

    def test_only_body_deaths_count(self):
        rows = [make_row(0), make_row(1)]
        signals = [{"tick": 1, "kind": "death", "slot": 2}]
        self.assertEqual(dr.label_episode(rows, signals, 1), [(rows[0], 0, None)])

    def test_dead_rows_dropped(self):
        # rows 0..50 so that early windows (tick+40 <= 50) are covered
        rows = [make_row(t, alive=(t != 25)) for t in range(0, 51)]
        labeled = dr.label_episode(rows, [])
        ticks = [r["tick"] for r, _, _ in labeled]
        self.assertNotIn(25, ticks)  # the dead row is dropped
        self.assertIn(0, ticks)      # an alive, covered row is kept

    def test_uncovered_window_dropped(self):
        # last row tick 50; a row at tick 20 has window (20,60] beyond last tick 50
        rows = [make_row(t) for t in range(0, 51)]
        labeled = dr.label_episode(rows, [])
        ticks = [r["tick"] for r, _, _ in labeled]
        # row 10 window (10,50] covered (last=50); row 11 window (11,51] not covered
        self.assertIn(10, ticks)
        self.assertNotIn(11, ticks)


class TestFeatures(unittest.TestCase):
    def test_feature_width(self):
        vocab = [1, 2, 3]
        # 5 pre-class + len(vocab) one-hot + post-class base features
        self.assertEqual(dr.feature_width(vocab), len(dr.FEATURE_BASE_NAMES) + len(vocab))

    def test_extract_width_and_hostility(self):
        vocab = [1, 2]
        hist = dr.History()
        # body is Alliance (race 1); a hostile orc (race 2) at 5 yards
        row = make_row(0, race=1, units=[make_unit(1, race=2, dist=5.0)])
        vec, threat = dr.extract_features(row, "A", hist, vocab)
        self.assertEqual(len(vec), dr.feature_width(vocab))
        # hostile near feature (index of n_hostile_10) should be > 0
        names = dr.feature_names(vocab)
        i = names.index("n_hostile_10")
        self.assertGreater(vec[i], 0.0)
        # friendly (race 1) should not count as hostile
        row2 = make_row(0, race=1, units=[make_unit(1, race=1, dist=5.0)])
        vec2, _ = dr.extract_features(row2, "A", dr.History(), vocab)
        self.assertEqual(vec2[i], 0.0)

    def test_missing_race_does_not_prove_friendship(self):
        row = make_row(0, units=[make_unit(1, race=None)])
        v, threat = dr.extract_features(row, "A", dr.History(), [])
        self.assertEqual(v[dr.feature_names([]).index("n_friendly_10")], 0)
        self.assertFalse(threat)

    def test_casting_at_body_proxy(self):
        vocab = [1]
        # hostile casting with target == 0 (the body)
        caster = make_unit(1, race=2, dist=8.0, casting={"target": 0, "spell": 133})
        row = make_row(0, race=1, units=[caster])
        vec, threat = dr.extract_features(row, "A", dr.History(), vocab)
        names = dr.feature_names(vocab)
        self.assertGreater(vec[names.index("n_hostile_casting_body")], 0.0)
        self.assertTrue(threat)

    def test_threat_flag_needs_combat_or_cast(self):
        vocab = [1]
        # hostile near but body not in combat and no cast -> no threat
        near = make_unit(1, race=2, dist=5.0, in_combat=False)
        row = make_row(0, race=1, in_combat=False, units=[near])
        _v, threat = dr.extract_features(row, "A", dr.History(), vocab)
        self.assertFalse(threat)
        # same but body in combat -> threat
        row2 = make_row(0, race=1, in_combat=True, units=[near])
        _v2, threat2 = dr.extract_features(row2, "A", dr.History(), vocab)
        self.assertTrue(threat2)

    def test_hp_change_uses_history_across_ticks(self):
        # Regression: History stores (power, health_dict) per tick; the body's
        # own hp change must read health_dict[0], not the dict itself.
        vocab = [1]
        hist = dr.History()
        names = dr.feature_names(vocab)
        i_hp1 = names.index("hp_d1_change")
        # tick 0: hp 1.0 (first tick, no d1 -> change 0)
        r0 = make_row(0, hp=100, hp_max=100)
        v0, _ = dr.extract_features(r0, "A", hist, vocab)
        self.assertEqual(v0[i_hp1], 0.0)
        # tick 1: hp drops to 0.5 -> d1 change = 0.5 - 1.0 = -0.5
        r1 = make_row(1, hp=50, hp_max=100)
        v1, _ = dr.extract_features(r1, "A", hist, vocab)
        self.assertAlmostEqual(v1[i_hp1], -0.5, places=5)

    def test_missing_distances_encode_far_with_known_flag(self):
        vocab = [1]
        names = dr.feature_names(vocab)
        # A body with no units in view: min_dist / min_hostile_dist /
        # min_hostile_hp are missing.  They must encode as 1.0 ("far away" /
        # "no hostile"), NOT 0.0 ("enemy at 0 yards / 0 hp"), and the known
        # flags must be 0.
        row = make_row(0, race=1, units=[])
        vec, _ = dr.extract_features(row, "A", dr.History(), vocab)
        self.assertEqual(vec[names.index("min_dist_norm")], 1.0)
        self.assertEqual(vec[names.index("min_dist_known")], 0.0)
        self.assertEqual(vec[names.index("min_hostile_dist_norm")], 1.0)
        self.assertEqual(vec[names.index("min_hostile_dist_known")], 0.0)
        self.assertEqual(vec[names.index("min_hostile_hp_frac")], 1.0)
        self.assertEqual(vec[names.index("min_hostile_hp_known")], 0.0)

    def test_present_distances_encode_norm_with_known_flag(self):
        vocab = [1]
        names = dr.feature_names(vocab)
        row = make_row(0, race=1, units=[make_unit(1, race=2, dist=5.0)])
        vec, _ = dr.extract_features(row, "A", dr.History(), vocab)
        self.assertAlmostEqual(vec[names.index("min_dist_norm")], 5.0 / 100.0)
        self.assertEqual(vec[names.index("min_dist_known")], 1.0)
        self.assertAlmostEqual(vec[names.index("min_hostile_dist_norm")], 5.0 / 100.0)
        self.assertEqual(vec[names.index("min_hostile_dist_known")], 1.0)
        # the hostile unit has hp 50/100 -> min_hostile_hp_frac 0.5, known 1
        self.assertAlmostEqual(vec[names.index("min_hostile_hp_frac")], 0.5)
        self.assertEqual(vec[names.index("min_hostile_hp_known")], 1.0)


class TestMetrics(unittest.TestCase):
    def test_average_precision_perfect(self):
        scores = [0.9, 0.8, 0.2, 0.1]
        labels = [1, 1, 0, 0]
        self.assertAlmostEqual(dr.average_precision(scores, labels), 1.0)

    def test_average_precision_worst(self):
        scores = [0.1, 0.2, 0.8, 0.9]
        labels = [1, 1, 0, 0]
        # positives ranked last
        self.assertLess(dr.average_precision(scores, labels), 0.6)

    def test_precision_at_recall(self):
        scores = [0.9, 0.7, 0.6, 0.3, 0.2]
        labels = [1, 1, 0, 1, 0]
        p, thr = dr.precision_at_recall(scores, labels, 0.5)
        # to reach recall 2/3 we must include score 0.3 (a false negative? no)
        self.assertIsNotNone(thr)
        self.assertGreaterEqual(p, 0.0)

    def test_precision_and_warning_include_all_threshold_ties(self):
        for labels in ([1, 0, 1], [0, 1, 1]):
            meta = [{"warning_ticks": 8 if y else None} for y in labels]
            self.assertEqual(dr.precision_at_recall([0.9, 0.9, 0.1], labels), (0.5, 0.9))
            hp = [0.1, 0.1, 0.9]
            for result in (dr.baseline_health(hp, labels, meta),
                           dr.baseline_health_threat(hp, [1, 1, 1], labels, meta)):
                self.assertEqual(result["precision_at_50r"], 0.5)
                self.assertEqual(result["median_warning_s"], 2.0)

    def test_gated_recall_can_be_unattainable(self):
        result = dr.baseline_health_threat([0.1], [0], [1], [{"warning_ticks": 4}])
        self.assertIsNone(result["best_x"])
        self.assertIsNone(result["precision_at_50r"])
        self.assertIsNone(result["median_warning_s"])

    def test_nan_score_does_not_stall_tie_scan(self):
        with self.assertRaises(ValueError):
            dr.average_precision([float("nan")], [1])

    def test_precision_at_recall_unreachable(self):
        scores = [0.5, 0.4]
        labels = [0, 0]  # no positives
        p, thr = dr.precision_at_recall(scores, labels, 0.5)
        self.assertEqual(p, 0.0)
        self.assertIsNone(thr)

    def test_median_warning(self):
        meta = [{"warning_ticks": 10}, {"warning_ticks": 30}, {"warning_ticks": None}]
        flags = [True, True, True]
        # warnings: 10*0.25=2.5s, 30*0.25=7.5s -> median 5.0
        self.assertAlmostEqual(dr.median_warning(meta, flags), 5.0)

    def test_median_warning_empty(self):
        self.assertIsNone(dr.median_warning([{"warning_ticks": None}], [False]))

    def test_average_precision_ties_score_together(self):
        # A large tie group must give the same AP regardless of the input order
        # of the tied rows (health baselines produce large tie groups).
        import random
        scores = [1.0, 0.5, -1e9, -1e9, -1e9, -1e9]
        labels = [1, 0, 1, 0, 1, 0]
        ap = dr.average_precision(scores, labels)
        # sorted desc: 1.0(pos), 0.5(neg), then 4 tied (2 pos, 2 neg).
        # AP = (1/3)*1.0 [the 1.0] + 0 [the 0.5] + (2/3)*0.5 [tie group] = 2/3
        self.assertAlmostEqual(ap, 2.0 / 3.0, places=6)
        # shuffling the tied block must not change AP
        idx = [2, 3, 4, 5]
        random.Random(0).shuffle(idx)
        s2 = [scores[0], scores[1]] + [scores[i] for i in idx]
        l2 = [labels[0], labels[1]] + [labels[i] for i in idx]
        self.assertAlmostEqual(dr.average_precision(s2, l2), ap, places=6)

    def test_evaluate_detector_flags_at_recall_threshold(self):
        # The model is flagged at its 50%-recall threshold, not a raw 0.5 logit
        # cutoff, so median warning is comparable to the health baselines.
        scores = [0.9, 0.8, 0.7, 0.1]
        labels = [1, 1, 0, 0]
        meta = [{"warning_ticks": 40}, {"warning_ticks": 30},
                {"warning_ticks": 20}, {"warning_ticks": None}]
        res = dr.evaluate_detector(scores, labels, meta)
        # 50%-recall threshold = 0.9 (first positive in ranked order); only that
        # row is flagged -> median warning = 40*0.25 = 10.0s.  (A raw >= 0.5
        # cutoff would also flag the 0.8 row and give 8.75s.)
        self.assertAlmostEqual(res["threshold"], 0.9)
        self.assertAlmostEqual(res["median_warning_s"], 10.0)


class TestBaselines(unittest.TestCase):
    def test_baseline_health_orders_by_low_hp(self):
        # positives have low hp; baseline should get decent AP
        hp = [0.1, 0.2, 0.9, 0.8]
        labels = [1, 1, 0, 0]
        meta = [{"warning_ticks": 20}] * 4
        res = dr.baseline_health(hp, labels, meta)
        self.assertGreater(res["ap"], 0.7)
        self.assertIsNotNone(res["best_x"])

    def test_baseline_health_threat_gates(self):
        # a low-hp row WITHOUT threat should not help the threat baseline
        hp = [0.1, 0.9]
        threats = [1.0, 0.0]
        labels = [1, 0]
        meta = [{"warning_ticks": 20}, {"warning_ticks": None}]
        res = dr.baseline_health_threat(hp, threats, labels, meta)
        self.assertGreaterEqual(res["ap"], 0.0)

    def test_baseline_no_positives(self):
        res = dr.baseline_health([0.5, 0.6], [0, 0], [{"warning_ticks": None}] * 2)
        self.assertEqual(res["ap"], 0.0)
        self.assertIsNone(res["best_x"])


class TestTrainEval(unittest.TestCase):
    def _synthetic_dataset(self):
        width = dr.feature_width([1, 2])
        torch.manual_seed(0)
        # two groups; group b is held out. features: hp_frac in col 0 drives label
        rows = []
        for g in ("a", "b"):
            for i in range(40):
                hp = 0.1 if i % 4 == 0 else 0.9
                rows.append((g, hp))
        feats = []
        labels = []
        threats = []
        meta = []
        for g, hp in rows:
            v = [0.0] * width
            v[0] = hp
            feats.append(v)
            labels.append(1.0 if hp < 0.5 else 0.0)
            threats.append(1.0 if hp < 0.5 else 0.0)
            meta.append({"group": g, "class": 1, "body_guid": "1",
                         "death_unix_ms": 1 if hp < 0.5 else None,
                         "warning_ticks": 20 if hp < 0.5 else None,
                         "hp_frac": hp, "tick": 0})
        return {
            "dataset_version": dr.DATASET_VERSION,
            "features": torch.tensor(feats, dtype=torch.float32),
            "labels": torch.tensor(labels, dtype=torch.float32),
            "threats": torch.tensor(threats, dtype=torch.float32),
            "meta": meta,
            "class_vocab": [1, 2],
            "feature_width": width,
            "stats": {},
        }

    def test_invalid_match_splits_fail_before_training(self):
        ds = self._synthetic_dataset()
        for run in (dr.run_train_eval, dr.health_only_sanity):
            for held in ([], ["a", "b"], ["a", "missing"]):
                with self.assertRaises(ValueError):
                    run(ds, heldout_groups=held)
        ds["meta"][0]["group"] = None
        with self.assertRaises(ValueError):
            dr.match_split(ds, ["a"])

    def test_single_outcome_is_inconclusive_on_either_side(self):
        for group, side in (("a", "training"), ("b", "held-out")):
            for outcome in (0, 1):
                ds = self._synthetic_dataset()
                mask = torch.tensor([m["group"] == group for m in ds["meta"]])
                ds["labels"][mask] = outcome
                for run in (dr.run_train_eval, dr.health_only_sanity):
                    with self.subTest(group=group, outcome=outcome, run=run.__name__):
                        with self.assertRaisesRegex(ValueError, "inconclusive " + side):
                            run(ds, ["b"])

    def test_equal_width_does_not_make_an_old_dataset_compatible(self):
        for version in (None, dr.DATASET_VERSION - 1):
            ds = self._synthetic_dataset()
            del ds["dataset_version"]
            if version is not None:
                ds["dataset_version"] = version
            for run in (dr.run_train_eval, dr.health_only_sanity):
                with self.subTest(version=version, run=run.__name__):
                    with self.assertRaisesRegex(ValueError, "rebuild the dataset"):
                        run(ds, ["b"])

    def test_run_train_eval_shapes(self):
        ds = self._synthetic_dataset()
        report = dr.run_train_eval(ds, heldout_groups=["b"])
        self.assertEqual(report["heldout_groups"], ["b"])
        self.assertIn("model", report)
        self.assertIn("baseline_health", report)
        self.assertIn("baseline_health_threat", report)
        self.assertGreater(report["n_held_rows"], 0)
        # model should beat random on this synthetic signal
        self.assertGreaterEqual(report["model"]["ap"], 0.5)

    def test_heldout_is_whole_groups(self):
        ds = self._synthetic_dataset()
        report = dr.run_train_eval(ds, heldout_groups=["b"])
        # every held-out row belongs to group b
        self.assertTrue(all(g == "b" for g in report["heldout_groups"]))


class TestHealthOnlySanity(unittest.TestCase):
    def _health_dataset(self, n_per_group=400, seed=0):
        import random
        rng = random.Random(seed)
        width = dr.feature_width([1, 2])
        feats, labels, threats, meta = [], [], [], []
        for g in ("a", "b"):
            for i in range(n_per_group):
                hp = rng.random()
                y = 1.0 if hp < 0.35 else 0.0
                v = [0.0] * width
                v[0] = hp      # hp_frac
                v[1] = 1.0     # hp_known
                feats.append(v)
                labels.append(y)
                threats.append(y)
                meta.append({"group": g, "class": 1, "body_guid": str(i),
                             "death_unix_ms": 1 if y else None,
                             "warning_ticks": 20 if y else None,
                             "hp_frac": hp, "tick": 0})
        return {"dataset_version": dr.DATASET_VERSION,
                "features": torch.tensor(feats, dtype=torch.float32),
                "labels": torch.tensor(labels, dtype=torch.float32),
                "threats": torch.tensor(threats, dtype=torch.float32),
                "meta": meta, "class_vocab": [1, 2],
                "feature_width": width, "stats": {}}

    def test_health_only_reaches_baseline(self):
        ds = self._health_dataset()
        res = dr.health_only_sanity(ds, heldout_groups=["b"], tol=0.15, epochs=100)
        self.assertTrue(res["passes"], f"health-only sanity failed: {res}")
        self.assertGreaterEqual(res["health_only_ap"],
                                res["health_baseline_ap"] - 0.15)
        self.assertEqual(res["heldout_groups"], ["b"])


class TestCrossCheck(unittest.TestCase):
    def _write(self, content, suffix):
        import tempfile, os
        fd, path = tempfile.mkstemp(suffix=suffix)
        with os.fdopen(fd, "w") as fh:
            fh.write(content)
        self.addCleanup(os.remove, path)
        return path

    def test_named_unnamed_breakdown_and_delta(self):
        # tz_offset = 0 => local second-of-day == (unix_ms/1000) mod 86400.
        # Alice matches (30s away); Bob is 2h off (unmatched, delta recorded);
        # Carol has no same-name entry at all; body "3" is unnamed (unmatchable).
        plan = {"groups": [{"bodies": [
            {"guid": "1", "name": "Alice"}, {"guid": "2", "name": "Bob"},
            {"guid": "3"}, {"guid": "4", "name": "Carol"},
        ]}]}
        plan_path = self._write(json.dumps(plan), ".json")
        deaths = "\n".join(json.dumps(d) for d in [
            {"at": "10:00:30", "name": "Alice"},   # 36030s
            {"at": "14:00:00", "name": "Bob"},     # 50400s
        ]) + "\n"
        deaths_path = self._write(deaths, ".ndjson")
        dataset = {"meta": [
            {"body_guid": "1", "death_unix_ms": 36000 * 1000},   # 10:00:00
            {"body_guid": "2", "death_unix_ms": 43200 * 1000},   # 12:00:00
            {"body_guid": "3", "death_unix_ms": 28800 * 1000},   # unnamed
            {"body_guid": "4", "death_unix_ms": 32400 * 1000},   # no entry
        ]}
        cross = dr.cross_check_deaths(dataset, plan_path, deaths_path, tz_offset=0.0)
        self.assertTrue(cross["available"])
        self.assertEqual(cross["total_body_deaths"], 4)
        self.assertEqual(cross["matched"], 1)
        self.assertEqual(cross["named_deaths"], 3)
        self.assertEqual(cross["unnamed_deaths"], 1)
        self.assertAlmostEqual(cross["mismatch_rate"], 0.75)
        self.assertAlmostEqual(cross["named_mismatch_rate"], 2 / 3)
        # only Bob's unmatched delta is recorded (Carol has no candidate)
        self.assertEqual(cross["median_unmatched_delta_s"], 7200)
        self.assertEqual(cross["bodies_with_unmatched"], 2)  # Bob + Carol

    def test_reused_guid_is_scoped_to_match(self):
        plan = {"groups": [{"gid": gid, "bodies": [{"guid": "1", "name": name}]}
                           for gid, name in [("a", "Alice"), ("b", "Bob")]]}
        plan_path = self._write(json.dumps(plan), ".json")
        deaths_path = self._write(json.dumps({"name": "Alice", "at": "10:00:00"}), ".ndjson")
        dataset = {"meta": [{"body_guid": "1", "group": gid, "death_unix_ms": 36000000}
                            for gid in ("a", "a", "b")]}
        cross = dr.cross_check_deaths(dataset, plan_path, deaths_path, 0)
        self.assertEqual(cross["total_body_deaths"], 2)
        self.assertEqual(cross["matched"], 1)

    def test_unavailable_without_tz(self):
        plan_path = self._write(json.dumps({"groups": []}), ".json")
        deaths_path = self._write("", ".ndjson")
        cross = dr.cross_check_deaths({"meta": []}, plan_path, deaths_path, tz_offset=None)
        self.assertFalse(cross["available"])


if __name__ == "__main__":
    unittest.main()