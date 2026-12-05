import argparse
import base64
import json
from pathlib import Path
import stat
import struct
import tempfile
import unittest

from demonstration_ingest import NativeJournal, SourceTail, ingest


def packed(value):
    data = value.to_bytes(8, "little")
    return bytes([sum(1 << n for n, byte in enumerate(data) if byte)]) + bytes(byte for byte in data if byte)


def binding(path):
    return dict(journalPath=str(path), subjectGuid="3", selfGuid="1", sessionId="test-observer",
                observedAtUtc="2026-12-05T17:00:00+00:00")


def heal(sequence=1):
    raw = packed(3) + packed(1) + struct.pack("<IIIIBB", 2050, 100, 40, 0, 0, 0)
    return dict(sequence=str(sequence), receivedAtUnixMs="10000", kind="heal", sourceGuid="1", targetGuid="3",
                opcode=0x150, amountKnown=True, amount=60, spellId=2050, rawPayload=base64.b64encode(raw).decode())


class NativeTest(unittest.TestCase):
    def journal(self):
        return NativeJournal(binding(Path("/operator/explicit-combat.jsonl")))

    def test_launch_is_not_effect_and_rejection_is_not_damage(self):
        journal = self.journal()
        row = dict(sequence="1", receivedAtUnixMs="10000", sourceGuid="3", targetGuid="7", spellId=3018)
        launched = journal.parse(json.dumps(dict(row, kind="cast_go")))[0]
        self.assertEqual((launched["phase"], launched["effectConfirmed"]), ("server_launch", False))
        self.assertNotIn("amount", launched)
        rejected = journal.parse(json.dumps(dict(row, sequence="2", kind="cast_failure", resultKnown=True, result=0)))[0]
        self.assertEqual((rejected["phase"], rejected["result"]), ("rejection", 0))

    def test_effect_wire_checked_and_heal_total_not_effective(self):
        row = heal()
        effect = self.journal().parse(json.dumps(row))[0]
        self.assertEqual((effect["amount"], effect["overheal"], effect["effectiveAmount"]), (100, 40, 60))
        row["amount"] = 100
        unknown = self.journal().parse(json.dumps(row))[0]
        self.assertEqual(unknown["phase"], "unknown")
        self.assertNotIn("amount", unknown)

    def test_wrong_body_regression_and_sequence_gaps(self):
        row = heal()
        with self.assertRaises(ValueError):
            self.journal().parse(json.dumps(dict(row, sessionId="new-session")))
        with self.assertRaises(ValueError):
            self.journal().parse(json.dumps(dict(row, selfGuid="4")))
        journal = self.journal()
        gap, effect = journal.parse(json.dumps(heal(3)))
        self.assertEqual((gap["fromSequence"], gap["throughSequence"]), ("1", "2"))
        with self.assertRaises(ValueError):
            journal.parse(json.dumps(heal(3)))
        with self.assertRaises(ValueError):
            journal.parse(json.dumps(heal(1)))

    def test_unrelated_observer_effect_not_attributed_to_subject(self):
        row = dict(heal(), sourceGuid="4", targetGuid="5")
        self.assertEqual(self.journal().parse(json.dumps(row)), [])

    def test_malformed_event_with_cleared_guids_preserves_unattributed_uncertainty(self):
        row = dict(sequence="1", receivedAtUnixMs="10000", kind="unknown", malformed=True)
        marker = self.journal().parse(json.dumps(row))[0]
        self.assertEqual(marker["type"], "coverage_uncertainty")
        self.assertEqual(marker["reason"], "malformed_native_event_actor_unknown")
        self.assertNotIn("sourceGuid", marker)
        self.assertNotIn("amount", marker)


class TailTest(unittest.TestCase):
    def test_partial_line_then_append_and_no_duplicate(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "source"
            path.write_bytes(b"partial")
            tail = SourceTail(path)
            try:
                tail.open()
                self.assertIsNone(tail.read())
                with path.open("ab") as output:
                    output.write(b"-complete\n")
                self.assertEqual(tail.read(), (0, 17, "partial-complete"))
                self.assertIsNone(tail.read())
            finally:
                tail.close()

    def test_from_end_never_parses_prior_partial_suffix(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "source"
            path.write_bytes(b"old partial")
            tail = SourceTail(path, True)
            try:
                self.assertTrue(tail.open()["initialPartialLine"])
                with path.open("ab") as output:
                    output.write(b" suffix\nnew\n")
                self.assertIsNone(tail.read()[2])
                self.assertEqual(tail.read()[2], "new")
                self.assertIsNone(tail.read())
            finally:
                tail.close()

    def test_truncation_and_replacement_stop_instead_of_rebinding(self):
        for replace in (True, False):
            with self.subTest(replace=replace), tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / "source"
                path.write_text("old\n")
                tail = SourceTail(path)
                try:
                    tail.open()
                    tail.read()
                    if replace:
                        path.rename(path.with_suffix(".old"))
                    path.write_text("")
                    with self.assertRaises(ValueError):
                        tail.read()
                finally:
                    tail.close()

    def test_oversize_line_is_bounded(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "source"
            path.write_text("x" * 65537)
            tail = SourceTail(path)
            try:
                tail.open()
                with self.assertRaises(ValueError):
                    tail.read()
            finally:
                tail.close()

    def test_private_snapshot_has_explicit_unknowns_and_no_raw_payload(self):
        with tempfile.TemporaryDirectory() as directory:
            source, receipt, output = [Path(directory) / name for name in ("source", "binding", "evidence")]
            source.write_text(json.dumps(heal()) + "\n")
            receipt.write_text(json.dumps(binding(source)))
            args = argparse.Namespace(native_binding=receipt, combat_log=None, subject_guid=None, output=output,
                                      run_id="unit-test-not-human", from_end=False, once=True)
            self.assertEqual(ingest(args), 0)
            rows = [json.loads(line) for line in output.read_text().splitlines()]
            self.assertEqual(stat.S_IMODE(output.stat().st_mode), 0o600)
            self.assertEqual(rows[0]["humanControl"], "not_established_by_feed")
            self.assertEqual(rows[0]["intent"], "unavailable")
            self.assertEqual(rows[-1]["type"], "snapshot_end")
            self.assertNotIn("rawPayload", output.read_text())
            with self.assertRaises(FileExistsError):
                ingest(args)
            self.assertEqual(len(output.read_text().splitlines()), len(rows))

    def test_missing_source_once_records_wait_without_claiming_monitor(self):
        with tempfile.TemporaryDirectory() as directory:
            args = argparse.Namespace(native_binding=None, combat_log=Path(directory) / "absent",
                                      subject_guid="3", output=Path(directory) / "evidence", run_id="test",
                                      from_end=False, once=True)
            self.assertEqual(ingest(args), 2)
            rows = [json.loads(line) for line in args.output.read_text().splitlines()]
            self.assertEqual(rows[-1]["type"], "waiting_for_source")


if __name__ == "__main__":
    unittest.main()
