"""Private source-owner fixtures only. No client, real capture or sender."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import tempfile
import time
import unittest
from unittest.mock import patch

from partyline import cli, pvp, release, warsong
import test_partyline_pvp
from test_partyline_warsong import private


class Matches(unittest.TestCase):
    def setUp(self):
        # Most race tests exercise file custody with short byte strings. The
        # reader integration below runs the real codec on generated media.
        self.encode = pvp.encode
        self.codec = self.enterContext(patch.object(pvp, "encode"))
        self.fixture()

    def fixture(self, *, stop=1700000097):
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
        self.stop = stop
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
        if len(self.written) == 3 and self.approved is None:
            self.assertFalse(self.release.exists())
            self.approved = dict(self.reserve)
        if len(self.written) == 17 and self.qualified is None:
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
        for stop in (self.stop + 1, release.OWNER_STOP):
            with self.subTest(stop=stop):
                self.reserve["stop"] = stop
                with self.assertRaisesRegex(ValueError, "stop"):
                    self.run_take()
                self.assertFalse(self.target.exists())
                self.fixture()

    def test_exit_before_first_closed_input_needs_no_media(self):
        with patch.object(time, "sleep", side_effect=lambda _: self.end_match()):
            self.assertEqual(self.run_take(), "match_ended")
        self.assertEqual(self.verified, [])
        self.assertFalse(self.series.held)

    def test_lost_visit_between_media_and_manifest_leaves_no_seal(self):
        write = self.publish

        def lose(name, data):
            write(name, data)
            self.world["visitId"] = "4"

        self.publish = lose
        with self.assertRaisesRegex(ValueError, "identity"):
            self.run_take()
        self.assertEqual([p.name for p in self.target.iterdir()], ["000000.mkv"])
        self.assertTrue(self.series.held)

    def test_ongoing_requires_coverage_for_every_interval(self):
        for covered in (None, False, 1):
            self.fixture(stop=release.OWNER_STOP)
            self.proof["sceneCovered"] = True

            def lose():
                self.proof.pop("sceneCovered")
                if covered is not None:
                    self.proof["sceneCovered"] = covered

            self.transition = lose
            with self.subTest(covered=covered), self.assertRaises(PermissionError):
                self.run_take()
            self.assertEqual(len(self.written), 18)
            self.assertTrue(self.series.held)

    @unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
    def test_ongoing_seals_prime_rotating_reader_and_withdraw_on_exit(self):
        self.codec.side_effect = self.encode
        self.fixture(stop=release.OWNER_STOP)
        self.approved, self.qualified = self.reserve.copy(), True
        self.proof.update(sceneCovered=True)
        codec = test_partyline_pvp.Codec()
        video = "drawtext=text='Party Line   PvP   Warsong Gulch':x=24:y=24:fontsize=24"
        tone = codec.pair("testsrc2", "sine=sample_rate=48000", "-vf", video)
        quiet = codec.pair("testsrc2", "anullsrc=r=48000", "-vf", "hue=h=90," + video)
        shots = []

        def validate(k, i, start):
            self.assertFalse(self.release.exists())
            if i == 2:
                return quiet, dict(self.proof, gameAudio=False, audioSource="muted")
            return tone, self.proof

        def read(_):
            if not self.written:
                self.now = self.base + 12  # First three complete source intervals.
                return
            self.assertEqual(len(self.written), 3)
            self.now = self.base + 6 + 36  # Two reader intervals at the 32/30 s delays.
            camera = cli.Camera(cli.Host(Path.home()))
            self.assertEqual(camera.args[-1], release.OWNER_STOP)
            for n in (1, 2):
                shots.append(camera.bound(pvp.prepare(*camera.args, n, lane="PVP")))
            self.assertEqual([s.muted for s in shots], [False, True])
            self.assertTrue(all(s.current(self.now) for s in shots))
            self.end_match()

        self.validate = validate
        with patch.object(time, "sleep", side_effect=read):
            self.assertEqual(self.run_take(), "match_ended")
        self.assertEqual([s.sequence for s in shots], [1, 2])
        self.assertFalse(any(s.current(self.now) for s in shots))
        self.next_match()
        self.validate = lambda *_: (tone, dict(self.proof, gameAudio=False, audioSource="muted"))
        with self.assertRaises(ValueError):
            self.run_take()
        self.assertEqual(list(self.target.iterdir()), [])
        self.fixture(stop=release.OWNER_STOP)
        self.validate = lambda *_: (quiet, dict(self.proof, sceneCovered=True))
        with self.assertRaises(ValueError):
            self.run_take()
        self.assertEqual(list(self.target.iterdir()), [])

    def test_owner_withdrawal_during_qualification_prevents_rename(self):
        self.fixture(stop=release.OWNER_STOP)
        self.proof.update(sceneCovered=True)

        def qualify(*_):
            if list(self.release.parent.glob(".source-*")):
                self.approved = None
            return self.qualified

        self.qualification = qualify
        with patch.object(os, "replace", wraps=os.replace) as rename:
            with self.assertRaises(PermissionError):
                self.run_take()
            rename.assert_not_called()
        self.assertTrue(self.series.held)
        self.assertEqual(list(self.release.parent.iterdir()), [])

    def test_lost_prime_file_during_clearance_prevents_release(self):
        for name in ("000000.json", "000001.mkv", "000002.json", "000004.mkv"):
            self.fixture()

            def qualify(*_):
                if list(self.release.parent.glob(".source-*")):
                    if name == "000004.mkv":
                        # Qualification finished late. The reader now needs
                        # intervals 3 and 4 even though 1 and 2 are intact.
                        self.now = self.base + 6 + 40
                    (self.target / name).unlink()
                return self.qualified

            self.qualification = qualify
            with self.subTest(name=name), patch.object(os, "replace", wraps=os.replace) as rename:
                with self.assertRaises((ValueError, FileNotFoundError)):
                    self.run_take()
                rename.assert_not_called()
                self.assertTrue(self.series.held)

    @unittest.skipUnless(signal.getsignal(signal.SIGTERM) == signal.SIG_DFL, "runner owns SIGTERM")
    def test_termination_wins_during_validation_write_or_boundary(self):
        for at in ("validate", "media", "exit", "cleanup"):
            self.fixture()
            self.approved, self.qualified = self.reserve.copy(), True

            def stop():
                signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)

            def validate(k, i, start):
                if i == 3 and at == "validate":
                    stop()
                return Matches.validate(self, k, i, start)

            def publish(name, data):
                Matches.publish(self, name, data)
                if name == "000003.mkv" and at in ("media", "exit"):
                    stop()
                    if at == "exit":
                        self.end_match()

            unlink = os.unlink

            def remove(name, **kwargs):
                if name == "source.json" and at == "cleanup":
                    stop()
                unlink(name, **kwargs)

            self.validate, self.publish = validate, publish
            with self.subTest(at=at), patch.object(os, "unlink", side_effect=remove):
                with self.assertRaises(PermissionError):
                    self.run_take()
                self.assertTrue(self.series.held)
                self.assertEqual(signal.getsignal(signal.SIGTERM), signal.SIG_DFL)
                if at != "cleanup":
                    self.assertFalse((self.target / "000003.json").exists())
                if at == "validate":
                    self.assertFalse((self.target / "000003.mkv").exists())

    def test_swapped_directory_cannot_receive_other_takes_media(self):
        self.approved, self.qualified = self.reserve.copy(), True

        def validate(k, i, start):
            if i == 3:
                self.assertTrue(self.release.exists())
                self.target.rename(self.root / "previous")
                self.target.mkdir(mode=0o700)
            return Matches.validate(self, k, i, start)

        self.validate = validate
        with self.assertRaisesRegex(ValueError, "replaced"):
            self.run_take()
        self.assertEqual(list(self.target.iterdir()), [])

    def test_active_release_must_survive_media_write_before_manifest(self):
        for change in ("owner", "production", "release", "media"):
            self.fixture()
            self.approved, self.qualified = self.reserve.copy(), True

            def publish(name, data):
                Matches.publish(self, name, data)
                if name == "000003.mkv":
                    self.assertTrue(self.release.exists())
                    if change == "owner":
                        self.approved = None
                    elif change == "production":
                        self.qualified = None
                    elif change == "release":
                        self.release.unlink()
                    else:
                        (self.target / name).unlink()

            self.publish = publish
            with self.subTest(change=change), self.assertRaises((PermissionError, ValueError, FileNotFoundError)):
                self.run_take()
            self.assertFalse((self.target / "000003.json").exists())
            self.assertTrue(self.series.held)

    def test_conflicting_proof_is_not_relabelled(self):
        for change in (dict(source="WORLD"), dict(take="retired"), dict(until=release.OWNER_STOP),
                       dict(sceneCovered=False), dict(gameAudio=False), dict(audioSource="muted"),
                       dict(gameAudio=False, audioSource="muted")):
            self.proof.update(change)
            with self.subTest(change=change), self.assertRaises(PermissionError):
                self.run_take()
            self.assertEqual(list(self.target.iterdir()), [])
            self.fixture()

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
