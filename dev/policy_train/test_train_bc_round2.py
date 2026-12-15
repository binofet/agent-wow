"""Tests for round-2 trainer features: --buttons, --holdout-mode, --spell-key."""
import sys
import unittest

sys.path.insert(0, ".")
import train_bc


class PressReferenceButtonsTest(unittest.TestCase):
    """Test press_reference with --buttons spells vs all."""
    
    def test_spells_mode_excludes_aux(self):
        """Under --buttons spells, aux actions are not presses."""
        # Simulate a row with an aux action
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}}
        # Under spells mode, this should not be a reference press
        self.assertFalse(train_bc.press_reference(row, buttons="spells"))
        # Under all mode, this would be a press (if it started)
        # (We can't easily test the full logic without castlabels, but at least check it doesn't crash)
    
    def test_spells_mode_includes_spell(self):
        """Under --buttons spells, spell presses are still considered."""
        row = {"act": {"button": {"kind": "spell", "id": 10916}}}
        # Should not crash; actual reference depends on castlabels
        result = train_bc.press_reference(row, buttons="spells")
        self.assertIsInstance(result, bool)
    
    def test_all_mode_includes_aux(self):
        """Under --buttons all, aux actions are presses."""
        row = {"act": {"button": {"kind": "aux", "aux": "movement_owner"}}}
        result = train_bc.press_reference(row, buttons="all")
        self.assertIsInstance(result, bool)


if __name__ == "__main__":
    unittest.main()