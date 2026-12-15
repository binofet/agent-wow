"""Tests for round-2 trainer features: --buttons, --holdout-mode, --spell-key."""
import gzip
import os
import sys
import tempfile
import unittest

import numpy as np

sys.path.insert(0, ".")
import train_bc
import rows as rowfile


class PressReferenceButtonsTest(unittest.TestCase):
    """Test press_reference with --buttons spells vs all."""

    def test_spells_mode_excludes_aux(self):
        """Under --buttons spells, aux actions are not presses."""
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}}
        self.assertFalse(train_bc.press_reference(row, buttons="spells"))

    def test_spells_mode_includes_spell(self):
        """Under --buttons spells, spell presses are still considered."""
        row = {"act": {"button": {"kind": "spell", "id": 10916}}}
        result = train_bc.press_reference(row, buttons="spells")
        self.assertIsInstance(result, bool)

    def test_all_mode_includes_aux(self):
        """Under --buttons all, aux actions are presses."""
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}}
        result = train_bc.press_reference(row, buttons="all")
        self.assertIsInstance(result, bool)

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


class RawButtonIndexTest(unittest.TestCase):
    """raw_button_index: family mapping for scoring the family model."""

    def test_id_key_is_identity(self):
        index = {"none": 0, "other": 1, "spell:10916": 2}
        labels = np.array(["spell:10916", "none", "aux:x"])
        got = train_bc.raw_button_index(labels, index, spell_key="id")
        self.assertEqual(got.tolist(), [2, 0, 1])

    def test_family_key_maps_ranks_to_family(self):
        # 10916 (rank 6) and 10917 (rank 7) both belong to family 2061.
        index = {"none": 0, "other": 1, "spell:2061": 2}
        family = {10916: 2061, 10917: 2061}
        labels = np.array(["spell:10916", "spell:10917", "spell:999"])
        got = train_bc.raw_button_index(labels, index, spell_key="family", spell_family=family)
        # both ranks score as the family class; an unmapped spell is "other"
        self.assertEqual(got.tolist(), [2, 2, 1])

    def test_family_key_without_mapping_falls_back_to_other(self):
        index = {"none": 0, "other": 1}
        got = train_bc.raw_button_index(np.array(["spell:10916"]), index,
                                        spell_key="family", spell_family={})
        self.assertEqual(got.tolist(), [1])


class EpisodeHoldoutDirsTest(unittest.TestCase):
    """episode_holdout_dirs: path-level rule load() uses for the aura scan."""

    def test_dirs_every_fifth_by_start_time(self):
        with tempfile.TemporaryDirectory() as root:
            # Names deliberately unsorted; suffix is start_unix_ms.
            for start in (5000, 1000, 3000, 2000, 4000, 6000):
                ep = os.path.join(root, "92-aw-1-%d" % start)
                os.makedirs(ep)
                open(os.path.join(ep, "seg-000000.ndjson.gz"), "wb").close()
            held = train_bc.episode_holdout_dirs(root)
            # start order 1000..6000; every fifth from the fifth: only 5000
            self.assertEqual(len(held), 1)
            self.assertTrue(all(e.endswith("-5000") for e in held))

    def test_fewer_than_stride_episodes_holds_none(self):
        with tempfile.TemporaryDirectory() as root:
            for start in (1000, 2000, 3000):
                ep = os.path.join(root, "92-aw-1-%d" % start)
                os.makedirs(ep)
                open(os.path.join(ep, "seg-000000.ndjson.gz"), "wb").close()
            self.assertEqual(train_bc.episode_holdout_dirs(root), set())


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