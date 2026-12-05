import csv
import io
import json
import unittest

from demonstration_events import parse_combat_line


STAMP = "12/5 09:03:07.012"
SOURCE, TARGET = "0x0000000000000003", "0xF130000000000123"


def line(event, *payload, source=SOURCE, target=TARGET, stamp=STAMP):
    output = io.StringIO(newline="")
    # Quoted commas and embedded quotes must not shift the GUID columns.
    csv.writer(output, lineterminator="").writerow([
        event, source, 'PRIVATE, "SOURCE"', "0x511", target,
        'PRIVATE, "TARGET"', "0x10a48", *payload])
    return stamp + "  " + output.getvalue()


SPELL = (3018, 'PRIVATE, "SPELL"', "0x1")
DAMAGE = (121, -1, 1, 0, 0, 0, "nil", "nil", "nil")


class DemonstrationEventsTests(unittest.TestCase):
    def test_installed_wrath_recount_public_log_vector(self):
        # Recount/debug.lua includes this legacy disk-log shape.
        row = parse_combat_line('3/7 17:29:14.878  SWING_DAMAGE,0xF530005DDA2EA33A,"Fanggore Worg",'
                                '0x10a48,0x00000000007DB5FD,"Renetta",0x511,158,0,1,0,0,0,nil,nil,nil')
        self.assertEqual((row["phase"], row["amount"], row["overkill"]), ("damage", 158, 0))
        self.assertEqual(row["targetGuid"], str(int("7DB5FD", 16)))

    def test_exact_local_timestamp_and_decimal_guids_without_private_names(self):
        row = parse_combat_line(line("RANGE_DAMAGE", *SPELL, *DAMAGE) + "\r\n")
        self.assertEqual(row["sourceTimestampLocal"], STAMP)
        self.assertEqual((row["sourceGuid"], row["targetGuid"]), ("3", str(int(TARGET, 16))))
        self.assertEqual((row["event"], row["phase"], row["spellId"], row["amount"]),
                         ("RANGE_DAMAGE", "damage", 3018, 121))
        self.assertNotIn("PRIVATE", json.dumps(row))
        self.assertFalse(set(row) & {"year", "timezone", "utc", "position", "x", "y", "z",
                                     "keystrokes", "input", "intent", "raw", "rawLine", "name"})

    def test_cast_start_and_launch_do_not_establish_impact(self):
        for event, phase in (("SPELL_CAST_START", "cast_start"),
                             ("SPELL_CAST_SUCCESS", "server_launch")):
            with self.subTest(event=event):
                row = parse_combat_line(line(event, *SPELL))
                self.assertEqual(row["phase"], phase)
                self.assertFalse(set(row) & {"amount", "effectiveAmount", "damage", "effectConfirmed"})

    def test_failure_discards_localized_free_text(self):
        row = parse_combat_line(line("SPELL_CAST_FAILED", *SPELL, "PRIVATE failure text"))
        self.assertEqual(row["phase"], "rejection")
        self.assertNotIn("PRIVATE", json.dumps(row))
        self.assertNotIn("failure", row)
        self.assertNotIn("amount", row)

    def test_damage_variants_and_boolean_fields(self):
        for event in ("SWING_DAMAGE", "RANGE_DAMAGE", "SPELL_DAMAGE", "SPELL_PERIODIC_DAMAGE"):
            with self.subTest(event=event):
                prefix = () if event == "SWING_DAMAGE" else SPELL
                row = parse_combat_line(line(event, *prefix, 99, 0, 1, "nil", 2, 3, 1, 0, "nil"))
                self.assertEqual((row["phase"], row["amount"], row["overkill"]), ("damage", 99, 0))
                self.assertEqual((row["blocked"], row["absorbed"], row["critical"], row["glancing"]),
                                 (2, 3, True, False))
                self.assertNotIn("resisted", row)
                self.assertNotIn("crushing", row)
                self.assertEqual("spellId" in row, event != "SWING_DAMAGE")

    def test_miss_variants_never_establish_damage(self):
        for event in ("SWING_MISSED", "RANGE_MISSED", "SPELL_MISSED", "SPELL_PERIODIC_MISSED"):
            prefix = () if event == "SWING_MISSED" else SPELL
            for suffix in (("EVADE",), ("ABSORB", 42), ("DODGE", "nil")):
                with self.subTest(event=event, suffix=suffix):
                    row = parse_combat_line(line(event, *prefix, *suffix))
                    self.assertEqual((row["phase"], row["miss"]), ("miss", suffix[0]))
                    self.assertNotIn("amount", row)
                    self.assertEqual(row.get("missedAmount"), 42 if suffix[0] == "ABSORB" else None)

    def test_healing_keeps_total_overheal_and_effective_separate(self):
        for event in ("SPELL_HEAL", "SPELL_PERIODIC_HEAL"):
            row = parse_combat_line(line(event, *SPELL, 100, 35, 7, 1))
            self.assertEqual((row["phase"], row["amount"], row["overheal"], row["effectiveAmount"]),
                             ("heal", 100, 35, 65))
            self.assertEqual((row["absorbed"], row["critical"]), (7, True))
        row = parse_combat_line(line("SPELL_HEAL", *SPELL, 0, 0, "nil", "nil"))
        self.assertEqual(row["effectiveAmount"], 0)

    def test_aura_lifecycle_does_not_classify_crowd_control(self):
        for event, phase in (("SPELL_AURA_APPLIED", "aura_applied"),
                             ("SPELL_AURA_REFRESH", "aura_refresh"),
                             ("SPELL_AURA_REMOVED", "aura_removed"),
                             ("SPELL_AURA_BROKEN", "aura_break")):
            row = parse_combat_line(line(event, 18647, "PRIVATE", 32, "DEBUFF"))
            self.assertEqual((row["phase"], row["auraType"]), (phase, "DEBUFF"))
            self.assertNotIn("cc", row)
            self.assertNotIn("crowdControl", row)
        for event, phase in (("SPELL_AURA_BROKEN_SPELL", "aura_break"), ("SPELL_DISPEL", "dispel")):
            row = parse_combat_line(line(event, 18647, "PRIVATE", 32, *SPELL, "DEBUFF"))
            self.assertEqual((row["phase"], row["extraSpellId"]), (phase, 3018))

    def test_interrupt_keeps_both_spell_ids(self):
        row = parse_combat_line(line("SPELL_INTERRUPT", 1766, "PRIVATE", 1, *SPELL))
        self.assertEqual((row["phase"], row["spellId"], row["extraSpellId"]), ("interrupt", 1766, 3018))

    def test_zero_and_absent_guids_are_unknown_and_death_is_not_a_clear(self):
        for event in ("UNIT_DIED", "PARTY_KILL"):
            row = parse_combat_line(line(event, source="0x0000000000000000", target="nil"))
            self.assertIsNone(row["sourceGuid"])
            self.assertIsNone(row["targetGuid"])
            self.assertEqual(row["phase"], "death")
            self.assertFalse(set(row) & {"clear", "completed", "completion", "dungeonClear"})

    def test_unknown_spell_id_is_not_invented(self):
        for spell_id in (0, "nil"):
            self.assertNotIn("spellId", parse_combat_line(line("SPELL_CAST_SUCCESS", spell_id, "PRIVATE", 1)))

    def test_unsupported_events_and_empty_lines(self):
        for value in ("", "\n", "\r\n", line("CHAT_MSG_SAY", "PRIVATE"), line("SPELL_ENERGIZE", *SPELL, 5, 0)):
            self.assertIsNone(parse_combat_line(value))

    def test_malformed_event_rejections_do_not_echo_source(self):
        broken = [
            "PRIVATE", line("SWING_DAMAGE", *DAMAGE, stamp="13/5 09:03:07.012"),
            line("UNIT_DIED", stamp="2/30 09:03:07.012"),
            line("UNIT_DIED", stamp="12/5 24:03:07.012"),
            line("UNIT_DIED", stamp="12/5 09:60:07.012"),
            line("UNIT_DIED", source="PRIVATE"), line("UNIT_DIED", target="0x10000000000000000"),
            line("UNIT_DIED", "PRIVATE"), line("SPELL_DAMAGE", *SPELL, *DAMAGE[:-1]),
            line("SPELL_DAMAGE", *SPELL, *DAMAGE, 1),
            line("SPELL_DAMAGE", *SPELL, -1, *DAMAGE[1:]),
            line("SPELL_DAMAGE", *SPELL, *DAMAGE[:6], "PRIVATE", "nil", "nil"),
            line("SPELL_CAST_START", 2**32, "PRIVATE", 1),
            line("SPELL_CAST_START", "9" * 5000, "PRIVATE", 1),
            line("SPELL_HEAL", *SPELL, 20, 21, 0, "nil"),
            line("SPELL_MISSED", *SPELL, "PRIVATE"),
            line("SPELL_AURA_APPLIED", *SPELL, "PRIVATE"),
            line("SPELL_INTERRUPT", *SPELL, 5, "PRIVATE"),
            line("UNIT_DIED").replace("0x511", "PRIVATE"),
            line("UNIT_DIED") + "\nPRIVATE", line("UNIT_DIED") + "\x00",
            STAMP + '  UNIT_DIED,0x3,"PRIVATE"oops,0x1,0x4,nil,0x1',
        ]
        for value in broken:
            with self.subTest(index=broken.index(value)), self.assertRaises(ValueError) as caught:
                parse_combat_line(value)
            self.assertEqual(str(caught.exception), "malformed Wrath combat-log event")

    def test_newer_base_layout_cannot_shift_fields(self):
        for extra in (("false",), ("0x0", "0x0")):
            value = line("SPELL_CAST_SUCCESS", *SPELL)
            event, rest = value.split("  ", 1)[1].split(",", 1)
            with self.assertRaises(ValueError):
                parse_combat_line(STAMP + "  " + event + "," + ",".join(extra) + "," + rest)

    def test_february_29_preserves_unknown_year(self):
        value = "2/29 00:00:00.000"
        self.assertEqual(parse_combat_line(line("UNIT_DIED", stamp=value))["sourceTimestampLocal"], value)


if __name__ == "__main__":
    unittest.main()
