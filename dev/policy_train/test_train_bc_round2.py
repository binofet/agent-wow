"""Tests for round-2 trainer features: --buttons, --holdout-mode, --spell-key."""
import gzip
import json
from unittest import mock
import os
import sys
import tempfile
import unittest

import numpy as np

import torch

import features
import train_bc
import serve_bc


class PressReferenceButtonsTest(unittest.TestCase):
    """Test press_reference with --buttons spells vs all."""

    def test_spells_mode_excludes_aux(self):
        """Under --buttons spells, aux actions are not presses."""
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}, "outcome": {"status": "accepted"}}
        self.assertFalse(train_bc.press_reference(row, buttons="spells"))

    def test_spells_mode_includes_spell(self):
        """Under --buttons spells, spell presses are still considered."""
        row = {"act": {"button": {"kind": "spell", "id": 10916}}, "outcome": {"status": "accepted"}}
        result = train_bc.press_reference(row, buttons="spells")
        self.assertTrue(result)

    def test_all_mode_includes_aux(self):
        """Under --buttons all, aux actions are presses."""
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}, "outcome": {"status": "accepted"}}
        result = train_bc.press_reference(row, buttons="all")
        self.assertTrue(result)

    def test_none_is_never_a_press(self):
        row = {"act": {"button": {"kind": "none"}}}
        self.assertFalse(train_bc.press_reference(row, buttons="spells"))
        self.assertFalse(train_bc.press_reference(row, buttons="all"))


class EpisodeHoldoutTest(unittest.TestCase):
    """episode_holdout: every stride-th episode by start time, never split."""

    def test_every_fifth_episode_held_out(self):
        # 11 episodes, 2 rows each, episode e starts at e*1000.
        episode = np.repeat(np.arange(11), 2)
        when = np.repeat(np.arange(11) * 1000, 2)
        train, test, held = train_bc.episode_holdout(episode, when, stride=5)
        # start order 0..10; every fifth from the fifth: 4 and 9
        self.assertEqual(held, [4, 9])
        self.assertEqual(int(test.sum()), 4)  # 2 episodes x 2 rows
        # no episode split across train and test
        for e in range(11):
            rows = episode == e
            self.assertTrue(bool(train[rows].all()) != bool(test[rows].all()))

    def test_start_time_ordering_not_id_order(self):
        # Episode ids in reverse start-time order: starts 2->1000, 8->2000, 5->3000.
        episode = np.repeat(np.array([5, 2, 8]), 2)
        when = np.repeat(np.array([3000, 1000, 2000]), 2)
        train, test, held = train_bc.episode_holdout(episode, when, stride=5)
        # only 3 episodes: the fifth does not exist yet, nothing held out
        self.assertEqual(held, [])
        self.assertTrue(bool(train.all()))
        self.assertFalse(bool(test.any()))

    def test_held_out_episodes_are_whole(self):
        # One long episode and one short: the held-out one stays intact.
        episode = np.array([0] * 100 + [1] * 7)
        when = np.array([0] * 100 + [10**9] * 7)
        train, test, held = train_bc.episode_holdout(episode, when, stride=2)
        self.assertEqual(held, [1])
        self.assertEqual(int(test.sum()), 7)
        self.assertEqual(int(train.sum()), 100)


def spell(sid, rank):
    return {"id": sid, "ext": {"familyId": 2061, "rank": rank}}


def write_episode(root, name, start, source="lua:test", metadata=True, targeted=True):
    ep = os.path.join(root, name)
    os.makedirs(ep)
    with gzip.open(os.path.join(ep, "seg-000000.ndjson.gz"), "wt") as fh:
        def emit(value):
            fh.write(json.dumps(value, separators=(",", ":")) + "\n")
        emit({"t": "header", "format": "policy-rows-v1", "schema_version": 1, "episode": name})
        for tick, kind in enumerate(("spell", "attack", "aux", "none") * 3):
            button = {"kind": kind, "id": 10916, "aux": "movement_owner"}
            entry = spell(10916, 6) if metadata else {"slot": 0, "id": 10916}
            obs = {"tick": tick, "spells": [entry], "self": {},
                   "known": {"spellbook": "full" if metadata else "partial"}}
            target = {"kind": "self"} if targeted or kind != "spell" else {"kind": "keep"}
            emit({"t": "row", "unix_ms": start + tick, "source": source, "tick": tick,
                  "obs": obs, "act": {"button": button, "target": target}})


class FamilyTest(unittest.TestCase):
    def test_training_key_uses_only_current_observation(self):
        for sid in (10916, 10917):
            obs = {"spells": [spell(sid, 6)]}
            label = f"spell:{sid}"
            self.assertEqual(train_bc.button_key(label, obs, "id"), label)
            self.assertEqual(train_bc.button_key(label, obs, "family"), "spell:2061")
            self.assertEqual(train_bc.button_key(label, {}, "family"), "other")

    def test_resolve_observed_rank_without_readiness_filters(self):
        obs = {"known": {"spellbook": "full"}, "spells": [
            dict(spell(10917, 7), ready=False, available=False), spell(2061, 1), spell(10916, 6)]}
        self.assertEqual(serve_bc.family_rank(obs, 2061), 10917)
        self.assertIsNone(serve_bc.family_rank(obs, 999))
        obs["spells"].append(spell(999, 7))
        self.assertIsNone(serve_bc.family_rank(obs, 2061))
        obs["spells"] = [spell(10916, 6)]
        self.assertEqual(serve_bc.family_rank(obs, 2061), 10916)
        obs["known"]["spellbook"] = "partial"
        self.assertIsNone(serve_bc.family_rank(obs, 2061))

    def test_unusable_family_supervision_stops_before_fit_or_export(self):
        cases = [
            (False, True, 1, "--spell-key id"),   # observer slot and ID only
            (True, True, 13, "no spell family"),  # 12 training presses, 3 held out
            (True, False, 1, "no usable target labels"),
        ]
        for metadata, targeted, minimum, reason in cases:
            with self.subTest(reason=reason), tempfile.TemporaryDirectory() as root:
                for i in range(5):
                    # In the last case only the held-out episode supplies spell targets.
                    write_episode(root, str(i), i * 1000, metadata=metadata, targeted=targeted or i == 4)
                out = os.path.join(root, "out")
                argv = ["train_bc", "--rows", root, "--out", out, "--spell-key", "family",
                        "--min-presses", str(minimum), "--device", "cpu"]
                with mock.patch.object(sys, "argv", argv), mock.patch("builtins.print"), \
                        mock.patch.object(train_bc, "ButtonTarget") as fit:
                    with self.assertRaisesRegex(SystemExit, reason):
                        train_bc.main()
                    fit.assert_not_called()
                for name in ("model.pt", "model.json", "metrics.json"):
                    self.assertFalse(os.path.exists(os.path.join(out, name)))

    def test_other_does_not_score_as_a_correct_press(self):
        labels = np.array([1, 1, 2])
        score = train_bc.button_accuracy(labels, labels, labels)
        self.assertEqual(score["accuracy"], 0.3333)
        self.assertEqual(score["baseline_most_frequent"], 0.3333)
        self.assertEqual(score["unrepresented"], 2)
        self.assertEqual(train_bc.button_accuracy(labels[:2], labels[:2], labels[:2])["accuracy"], 0)

    def test_train_reload_and_serve_family(self):
        with tempfile.TemporaryDirectory() as root:
            for i in range(5):
                write_episode(root, str(i), 1000 * i)
            out = os.path.join(root, "model")
            args = ["train_bc", "--rows", root, "--out", out, "--spell-key", "family",
                    "--epochs", "1", "--hidden", "8", "--min-presses", "1", "--device", "cpu"]
            with mock.patch.object(sys, "argv", args), mock.patch("builtins.print"):
                train_bc.main()
            cache = os.path.join(out, "features.npz")
            ds = train_bc.load(root, None, cache, 0.2, 24, buttons="spells", spell_key="family",
                               holdout_mode="episodes")
            self.assertEqual(ds["aux_counts"], {"movement_owner": 15})
            self.assertEqual(ds["labels"][:4].tolist(), ["spell:2061", "none", "none", "none"])
            self.assertEqual(ds["targets"][:4].tolist(), [0, -1, -1, -1])
            self.assertEqual(ds["raw_labels"][0], "spell:10916")
            self.assertEqual(ds["scoring_keys"][0], "spell:2061")
            with open(os.path.join(out, "metrics.json")) as fh:
                metrics = json.load(fh)
            self.assertEqual(metrics["buttons"], ["none", "other", "spell:2061"])
            self.assertEqual(metrics["button_mode"], "spells")
            for section in ("held_out", "common_reference"):
                self.assertEqual(metrics[section]["timing_scope"], "pre-decoding")
            with self.assertRaises(SystemExit):
                train_bc.load(root, None, cache, 0.2, 24, buttons="spells", holdout_mode="episodes")
            policy = serve_bc.Policy(os.path.join(out, "model.pt"), "test")
            self.assertEqual(policy.spell_key, "family")
            # Pin the logits to isolate decoding independently of optimization.
            with torch.no_grad():
                policy.model.button.weight.zero_()
                policy.model.button.bias.zero_()
                policy.model.button.bias[policy.buttons.index("spell:2061")] = 10
            policy.threshold = 0.5
            history = features.History()
            obs = {"tick": 1, "known": {"spellbook": "full"}, "spells": []}
            self.assertIsNone(policy.act(obs, history))
            obs.update(tick=2, spells=[spell(10917, 7)])
            self.assertEqual(policy.act(obs, history)["button"]["id"], 10917)
            policy.spell_key = "id"
            self.assertEqual(policy.act(obs, features.History())["button"]["id"], 2061)
            meta = os.path.join(out, "model.json")
            with open(meta) as fh:
                about = json.load(fh)
            del about["spell_key"]
            with open(meta, "w") as fh:
                json.dump(about, fh)
            with self.assertRaisesRegex(SystemExit, "missing spell_key"):
                serve_bc.Policy(os.path.join(out, "model.pt"), "legacy")


class EpisodeHoldoutDirsTest(unittest.TestCase):
    def test_dirs_use_first_eligible_row_and_ignore_empty_episodes(self):
        with tempfile.TemporaryDirectory() as root:
            for i in range(5):
                write_episode(root, f"reversed-{10-i}", i * 1000)
            write_episode(root, "ignored", 200, "human")
            self.assertEqual(train_bc.episode_holdout_dirs(root, sources=["lua:"]),
                             {os.path.join(root, "reversed-6")})

    def test_fewer_than_stride_episodes_holds_none(self):
        with tempfile.TemporaryDirectory() as root:
            for i in range(3):
                write_episode(root, str(i), i * 1000)
            self.assertEqual(train_bc.episode_holdout_dirs(root), set())
            with self.assertRaisesRegex(SystemExit, "five eligible episodes"):
                train_bc.load(root, None, None, 0.2, 24, holdout_mode="episodes")


class AuraVocabularySkipTest(unittest.TestCase):
    """aura_vocabulary(skip_episodes=...): held-out episodes inform nothing."""

    @staticmethod
    def _write_episode(root, start, spell):
        ep = os.path.join(root, "92-aw-1-%d" % start)
        os.makedirs(ep)
        line = b'{"t":"row","tick":0,"unix_ms":%d,"x":{"spell":%d,"caster":null}}' % (start, spell)
        with gzip.open(os.path.join(ep, "seg-000000.ndjson.gz"), "wb") as fh:
            fh.write(line + b"\n")
        return ep

    def test_source_filter_tolerates_a_truncated_sampled_row(self):
        with tempfile.TemporaryDirectory() as root:
            ep = self._write_episode(root, 1000, 7)
            with gzip.open(os.path.join(ep, "seg-000000.ndjson.gz"), "wb") as fh:
                fh.write(b'{"t":"header","format":"policy-rows-v1","schema_version":1}\n')
                fh.write(b'{"t":"slot"}\n' * 9)
                fh.write(b'{"t":"row","source":"lua:test","unix_ms":999,"spell":7,"caster":0}\n')
                fh.write(b'{"t":"slot"}\n' * 9)
                fh.write(b'{"t":"row","source":"lua:test","unix_ms":1000,"spell":9,"caster":')
            got = train_bc.aura_vocabulary(root, 0.2, 10, skip_episodes=set(), sources=["lua:"])
            self.assertEqual(got, [7])

    def test_skip_excludes_held_out_auras(self):
        with tempfile.TemporaryDirectory() as root:
            self._write_episode(root, 1000, 7)
            mid = self._write_episode(root, 2000, 9)
            self._write_episode(root, 3000, 11)
            # No skip: the time limit (75th pct of {1000,2000,3000} = 2500)
            # keeps auras 7 and 9, drops 11.
            vocab_all = train_bc.aura_vocabulary(root, 0.2, 10)
            self.assertIn(7, vocab_all)
            self.assertIn(9, vocab_all)
            self.assertNotIn(11, vocab_all)
            # Skip the 2000 episode: kept episodes are all training-side, so
            # every row counts (no time limit): auras 7 and 11, not 9.
            vocab_skip = train_bc.aura_vocabulary(root, 0.2, 10, skip_episodes={mid})
            self.assertIn(7, vocab_skip)
            self.assertIn(11, vocab_skip)
            self.assertNotIn(9, vocab_skip)


if __name__ == "__main__":
    unittest.main()
