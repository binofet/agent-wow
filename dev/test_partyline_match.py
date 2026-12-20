"""Private source-owner fixtures only. No client, real capture or sender."""
import hashlib
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

from partyline import warsong
from test_partyline_warsong import private


class Matches(unittest.TestCase):
    def setUp(self):
        self.fixture()

    def fixture(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        home = Path(tmp.name).resolve()
        self.enterContext(patch.object(Path, "home", return_value=home))
        share = home / ".local/share"
        self.root = share / "atlas-fleet/incoming/party-line-goo35/PVP"
        for p in (self.root.parent.parent, self.root.parent, self.root):
            p.mkdir(mode=0o700, parents=True)
        self.release = share / "party-line/source.json"
        self.base = 1700000000
        self.stop = 1700000097
        self.now = self.base + 5.5
        self.enterContext(patch.object(time, "time", side_effect=lambda: self.now))
        self.enterContext(patch.object(time, "sleep", side_effect=self.advance))
        self.world = dict(sessionId="fixture", selfGuid="7", visitId="3", mapId=489)
        self.slot = dict(status="IN_PROGRESS", observedRevision="20", bgTypeId=2,
                         mapId=489, clientInstanceId=8)
        self.bg = dict(sessionId="fixture", revision="20", slots=[self.slot])
        self.series = warsong.MatchSeries(session="fixture", body=7, start=self.base, stop=self.stop)
        self.safe = True
        self.approved = None
        self.qualified = None
        self.verified = []
        self.written = []
        self.proof = dict(privacyCleared=True, gameAudio=True, panel="PVP", audioSource="PVP")
        self.reserve = dict(operator="owner", run="fixture", validator="checked", stop=self.stop,
                            source="PVP", take="synthetic-boundary-0")
        self.transition = self.end_match

    def end_match(self):
        self.bg.update(revision="21", slots=[dict(observedRevision="21")])

    def closed(self):
        return {f"{n:06d}.mkv" for n in range(int(self.now-self.base)//2)}

    def advance(self, _):
        self.now = self.base + 2 * (len(self.closed()) + 1)
        if len(self.written) == 3:
            self.assertFalse(self.release.exists())
            self.approved = dict(self.reserve)
        if len(self.written) == 17:
            self.assertFalse(self.release.exists())
            self.qualified = True
        if len(self.written) == 18:
            self.binding = json.loads(self.release.read_bytes())
            self.transition()

    def validate(self, k, i, start):
        self.assertEqual(start, self.base + 2*k)
        self.assertLessEqual(start+2, self.now)
        self.verified.append((k, i, start))
        return f"test-{k}".encode(), self.proof

    def publish(self, name, data):
        private(self.target / name, data)
        if name.endswith(".json"):
            row = json.loads(data)
            raw = (self.target / name.replace("json", "mkv")).read_bytes()
            self.assertEqual(row["sha256"], hashlib.sha256(raw).hexdigest())
            self.written.append(row)

    def qualification(self, take, digest):
        self.assertEqual(take, self.reserve["take"])
        self.assertEqual(digest, self.written[0]["sha256"])
        return self.qualified

    def run_take(self):
        self.target = self.root / self.reserve["take"]
        try:
            return self.series.deliver(self.target, self.reserve, safe=lambda: self.safe,
                observe=lambda: (self.bg, self.world), closed=self.closed, validate=self.validate,
                publish=self.publish, cleared=lambda: self.approved, qualified=self.qualification)
        finally:
            self.assertFalse(self.release.exists())

    def next_match(self):
        # Client-visible instance numbers may be reused.
        self.now = self.base + 45.5
        self.slot["observedRevision"] = "22"
        self.bg.update(revision="22", slots=[self.slot])
        self.world["visitId"] = "5"
        self.reserve["take"] = "synthetic-boundary-1"
        self.verified.clear()
        self.written.clear()
        self.approved = self.qualified = None

    def test_normal_boundary_new_identity_then_privacy_latches(self):
        self.assertEqual(self.run_take(), "match_ended")
        self.assertFalse(self.series.held)
        self.assertEqual(self.binding["origin"], self.base+6)
        self.assertEqual(self.binding["until"], self.stop)
        self.assertEqual(self.verified[0], (3, 0, self.base+6))
        previous = self.target
        before = {p:p.read_bytes() for p in previous.iterdir()}
        self.assertEqual(len(before), 36)
        self.next_match()
        self.transition = lambda: setattr(self, "safe", False)
        with self.assertRaises(PermissionError):
            self.run_take()
        self.assertEqual(self.binding["origin"], self.base+46)
        self.assertEqual(self.binding["inode"], self.target.stat().st_ino)
        self.assertNotEqual(self.binding["inode"], previous.stat().st_ino)
        self.assertEqual(self.verified[0], (23, 0, self.base+46))
        self.assertEqual([m["sequence"] for m in self.written], list(range(18)))
        for m in self.written:
            self.assertEqual((m["source"], m["panel"], m["audioSource"]), ("PVP",)*3)
        self.assertEqual(before, {p:p.read_bytes() for p in previous.iterdir()})
        self.safe = True
        with self.assertRaisesRegex(PermissionError, "held"):
            self.run_take()

    def test_ended_slot_can_still_say_in_progress(self):
        def leave():
            self.bg["revision"] = "21"
            self.slot.update(autoLeaveMs=1, observedRevision="21")
        self.transition = leave
        self.assertEqual(self.run_take(), "match_ended")
        self.next_match()
        self.slot.pop("autoLeaveMs")
        self.slot["observedRevision"] = "20"
        with self.assertRaisesRegex(ValueError, "stale"):
            self.run_take()

    def test_repeated_visit_is_not_a_fresh_admission(self):
        self.run_take()
        self.next_match()
        self.world["visitId"] = "3"
        with self.assertRaisesRegex(ValueError, "fresh"):
            self.run_take()

    def test_unknown_during_media_write_is_not_retried(self):
        def uncertain(name, data):
            private(self.target / name, data)
            raise OSError("uncertain")
        self.publish = uncertain
        with self.assertRaises(OSError):
            self.run_take()
        self.assertEqual([p.name for p in self.target.iterdir()], ["000000.mkv"])
        self.next_match()
        with self.assertRaises(PermissionError):
            self.run_take()

    def test_changed_identity_missing_or_unknown_status_holds(self):
        for change in (lambda: self.world.update(sessionId="other"),
                       lambda: self.world.update(selfGuid="8"),
                       lambda: self.slot.update(clientInstanceId=9),
                       lambda: self.bg.update(slots=[]),
                       lambda: self.bg.update(slots=[self.slot, self.slot]),
                       lambda: self.bg.update(attempts=[dict(transport="UNKNOWN")]),
                       lambda: self.bg.update(attempts=[dict(transport="PENDING")])):
            with self.subTest(change=change):
                self.transition = change
                with self.assertRaises(ValueError):
                    self.run_take()
                self.assertTrue(self.series.held)
                self.fixture()

    def test_withdrawn_owner_clearance_cannot_reenable(self):
        self.transition = lambda: setattr(self, "approved", None)
        with self.assertRaises(PermissionError):
            self.run_take()
        self.assertTrue(self.series.held)

    def test_existing_stop_closes_without_another_reservation(self):
        self.transition = lambda: (self.root / "STOP").touch()
        with self.assertRaises(PermissionError):
            self.run_take()
        self.assertTrue(self.series.held)

    def test_no_match_can_extend_the_source_limit(self):
        self.reserve["stop"] += 1
        with self.assertRaisesRegex(ValueError, "stop"):
            self.run_take()
        self.assertFalse(self.target.exists())

    def test_missing_panel_audio_or_privacy_rejected_before_write(self):
        for k in self.proof.copy():
            with self.subTest(field=k):
                self.proof.pop(k)
                with self.assertRaises(PermissionError):
                    self.run_take()
                self.assertEqual(list(self.target.iterdir()), [])
                self.fixture()


if __name__ == "__main__":
    unittest.main()
