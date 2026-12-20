"""Generated recorder cuts, private temporary homes, no source or publisher."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from dataclasses import replace
import hashlib
import json
from pathlib import Path
import shutil
import tempfile
import threading
import unittest
from unittest.mock import patch

from partyline import cli, mixed, mux, pvp, release, sender, world
from test_partyline_mixed import Viewers
from test_partyline_music import ffmpeg
from test_partyline_world import standby

NS = 10**9


class Clocks(Viewers):
    def setUp(self):
        super().setUp()
        # The fixture manually advances UTC through reader requests. Advance
        # the take's monotonic stop by the same amount, independently of how
        # long FFmpeg takes on the test machine. The isolated worker and
        # release.Reader continue to use their real I/O clocks.
        self.enterContext(patch.object(sender, "boot", self.clock))

    def sequence(self, lane, *, until=release.OWNER_STOP):
        base = self.takes[lane]
        # Neither the first UTC nor the next readback is on a whole second.
        utc = (self.origin-1)*NS + 123456789
        first = replace(base, until=until, first_frame_utc_ns=utc)
        second = replace(first, name=first.name+"b", generation=first.generation+"b",
                         first_frame=240, origin=first.origin+8)
        for take in (first, second):
            end = take.first_frame + 240
            sample = self.samples[base]
            # Both observations describe one recorder. Owner clearances
            # below still end at their respective cuts.
            status = dict(sample.status, firstFrameUtcNs=utc, firstUncoveredFrame=480,
                          viewerThroughUtcNs=utc + 479*NS//30)
            self.samples[take] = mixed.Coverage(take, utc+end*NS//30, take, utc+end*NS//30, status, True)
        return first, second

    def open_lane(self, take):
        return self.show.renewable(take, observe=self.samples.get, legacy=True)


class Evidence(Clocks):
    def stage(self, lane, take):
        # Exercise the actual control/withdrawal protocol without a codec in
        # these failure injections. Renewal below verifies real media.
        def compose(raw, folder, start, sequence, count, **kwargs):
            for n in range(count):
                (folder / f"{n:06d}.mkv").write_bytes(bytes([n]))

        with patch.object(world, "_compose", compose), patch.object(world.pvp, "encode"):
            lane.receive(self.receipt(take, b"generated"), b"generated")
        self.assertTrue(self.control.exists())

    def test_missing_marker_process_or_exact_first_picture_revokes_both_modes(self):
        for i, key in enumerate(("observationOnly", "observerPid", "rendererPid",
                                 "firstFrameUtcNs", "firstUncoveredFrame", "viewerThroughUtcNs")):
            for muted in (False, True):
                take = self.viewer("WORLD", 10+2*i+muted, muted=muted)
                with self.subTest(key=key, muted=muted), self.open_take(take) as writer:
                    del self.samples[take].status[key]
                    with self.assertRaises(ValueError):
                        writer.check()
                    self.assertTrue(writer.retired)
        a, _ = self.sequence("WORLD")
        with self.open_lane(a) as lane:
            self.samples[a].status["firstFrameUtcNs"] += 1
            with self.assertRaises(ValueError):
                lane.check()
            self.assertTrue(lane.retired)

    def test_require_consecutive_slots_exact_pts_closure_and_exclusive_coverage(self):
        take, new = self.sequence("INSTANCE")
        good = self.receipt(take, b"input")
        self.assertEqual(good.clocks(0)[:3], (21, 54, 88))
        with self.assertRaises(ValueError):
            replace(take, origin=take.origin-1)
        for key in ("masked", "game_only"):
            candidate = self.viewer("WORLD", 30 + int(key == "masked"))
            with self.open_take(candidate) as writer, self.assertRaises(ValueError):
                writer.receive(replace(self.receipt(candidate, b"input"), **{key: False}), b"input")
        for bad in (good.closed.rstrip(), good.closed.replace("west", "world"),
                    good.closed.replace("8.021000", "8.020999"), good.closed.replace("000.mkv", "001.mkv")):
            with self.subTest(closed=bad), self.assertRaises(ValueError):
                replace(good, closed=bad).clocks(0)
        for rows in (good.frames[:-1], good.frames[1:]+good.frames[-1:], good.frames[::-1]):
            with self.assertRaises(ValueError):
                replace(good, frames=rows).clocks(0)
        for index, column, delta in ((0, 0, 1), (0, 2, 1), (17, 1, 1), (91, 0, 20_000_000),
                                     (121, 2, -20_000_000)):
            rows = list(good.frames)
            row = list(rows[index])
            row[column] += delta
            rows[index] = tuple(row)
            with self.subTest(i=index, field=column), self.assertRaises(ValueError):
                replace(good, frames=tuple(rows)).clocks(0)
        # A real closed cut with frame 479 unconfirmed must never be decoded.
        status = self.samples[new].status
        status.update(firstUncoveredFrame=479, viewerThroughUtcNs=new.first_frame_utc_ns + 478*NS//30)
        with self.open_lane(new) as lane, patch.object(world, "_compose") as compose:
            with self.assertRaises(ValueError):
                lane.receive(self.receipt(new, b"input"), b"input")
            compose.assert_not_called()
            self.assertTrue(lane.retired)

    def test_never_release_a_rounded_mismatch_or_legacy_mute(self):
        a, _ = self.sequence("WORLD")
        with self.assertRaises(ValueError), self.open_lane(replace(a, overlay=False)):
            self.fail()
        with self.assertRaises(ValueError), self.open_lane(replace(a, audio_runtime=None)):
            self.fail()
        with self.open_lane(a) as lane, patch.object(world, "_compose") as compose:
            self.samples[a].status["viewerThroughUtcNs"] -= 1
            with self.assertRaises(ValueError):
                lane.receive(self.receipt(a, b"input"), b"input")
            compose.assert_not_called()

    def test_never_change_viewer_graph_stop_or_reuse_a_generation(self):
        for i, delta in enumerate((dict(generation="used"), dict(first_frame=480, origin=self.origin+16),
                                   dict(renderer_pid=500), dict(until=release.OWNER_STOP),
                                   dict(audio_runtime=self.takes["INSTANCE"].audio_runtime))):
            take = self.viewer("WORLD", i+10)
            new = replace(take, name="next", generation="new", first_frame=240, origin=take.origin+8)
            if "generation" in delta:
                delta["generation"] = take.generation
            with self.subTest(change=delta), self.open_lane(take) as lane:
                self.stage(lane, take)
                with self.assertRaises(ValueError):
                    lane.receive(self.receipt(replace(new, **delta), b"input"), b"input")
                self.assertTrue(lane.retired)
                self.assertFalse(self.control.exists())

    def test_lost_coverage_during_successor_encode_revokes_without_waiting(self):
        entered = threading.Event()
        resume = threading.Event()

        def compose(*args, **kwargs):
            entered.set()
            resume.wait()

        first, new = self.sequence("WORLD")
        with self.open_lane(first) as lane, ThreadPoolExecutor(max_workers=1) as pool:
            self.stage(lane, first)
            old = cli.Camera(self.host, "WORLD")
            with patch.object(world, "_compose", compose):
                job = pool.submit(lane.receive, self.receipt(new, b"next"), b"next")
                job.add_done_callback(lambda _: entered.set())
                entered.wait()
                try:
                    self.assertFalse(job.done())
                    self.assertTrue(old.active())
                    self.samples[new].status["observationOnly"] = False
                    with self.assertRaises(ValueError):
                        lane.check()
                    self.assertFalse(old.active())
                    self.assertFalse(self.control.exists())
                finally:
                    resume.set()
                with self.assertRaises(ValueError):
                    job.result()
            self.assertFalse(self.control.exists())

    def test_a_clock_regression_or_replayed_receipt_retires_the_viewer(self):
        for i, regression in enumerate((True, False)):
            take = self.viewer("WORLD", i+10)
            with self.open_lane(take) as lane:
                self.stage(lane, take)
                status = self.samples[take].status
                if regression:
                    prior = status.copy()
                    status.update(firstUncoveredFrame=241, viewerThroughUtcNs=take.first_frame_utc_ns+8*NS)
                    lane.check()
                    status.update(prior)
                    with self.assertRaises(ValueError):
                        lane.check()
                else:
                    with self.assertRaises(ValueError):
                        lane.receive(self.receipt(take, b"generated"), b"generated")
                self.assertTrue(lane.retired)
                self.assertFalse(self.control.exists())

    def test_promotion_rejects_recorder_rollback_and_conflicting_utc_at_same_count(self):
        for i, (count, delta) in enumerate(((480, 0), (510, -1), (510, 1))):
            take = self.viewer("WORLD", 10+i)
            new = replace(take, name=f"next{i}", generation=f"batch{i}",
                          first_frame=240, origin=take.origin+8)
            sample = self.samples[take]
            origin = take.first_frame_utc_ns
            sample.status.update(firstUncoveredFrame=480, viewerThroughUtcNs=origin+479*NS//30)
            self.samples[new] = mixed.Coverage(new, origin+16*NS, new, origin+16*NS, sample.status.copy(), True)
            self.clock.now = 0
            with self.subTest(count=count, delta=delta), self.open_lane(take) as lane:
                self.stage(lane, take)
                self.stage(lane, new)
                self.assertEqual(lane.live.take, take)
                sample.status.update(firstUncoveredFrame=510, viewerThroughUtcNs=origin+509*NS//30)
                self.samples[new].status.update(firstUncoveredFrame=count,
                                                viewerThroughUtcNs=origin+(count-1)*NS//30+delta)
                self.clock.now = 8
                with patch.object(world._Producer, "_publish") as publish, self.assertRaises(ValueError):
                    lane.check()
                publish.assert_not_called()
                self.assertTrue(lane.retired)
                self.assertFalse(self.control.exists())


def cuts(root, lane):
    alias = "world" if lane == "WORLD" else "west"
    tone = 600 if lane == "WORLD" else 1200
    listing = root / f"{alias}-closed.csv"
    ffmpeg("-f", "lavfi", "-i", f"testsrc2=s=1280x720:r=30:d=17,hue=h={tone//5},drawbox=0:640:iw:80:black:t=fill",
           "-f", "lavfi", "-i", f"sine=f={tone}:r=48000:d=8[a];sine=f={tone+300}:r=48000:d=9[b];"
           "[a][b]concat=n=2:v=0:a=1", "-ac", "2", "-c:a", "aac", "-b:a", "160k",
           "-c:v", "libx264", "-threads", "3", "-preset", "veryfast", "-crf", "25",
           "-fps_mode:v", "passthrough", "-enc_time_base:v", "1:1000", "-tune", "zerolatency",
           "-g", "60", "-sc_threshold", "0", "-f", "segment", "-segment_time", "8",
           "-segment_list_type", "csv", "-segment_list", str(listing), "-reset_timestamps", "1",
           str(root / f"{alias}-view-%03d.mkv"))
    return [(line, (root / line.split(",")[0]).read_bytes()) for line in listing.read_text().splitlines(True)]


def recorded(case, take, cut):
    closed, data = cut
    receipt = case.receipt(take, data)
    rows = list(receipt.frames)
    if take.first_frame:
        # Actual measured readback is early. Do not snap it to the grid.
        utc, stamp, elapsed = rows[0]
        rows[0] = utc-2_191_801, stamp, elapsed-2_191_801
    return replace(receipt, closed=closed, frames=tuple(rows)), data


@unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
class Renewal(Clocks):
    @classmethod
    def setUpClass(cls):
        cls.slate = standby()
        cls.enterClassContext(patch.object(mux, "STANDBY_SHA", hashlib.sha256(cls.slate).hexdigest()))
        with tempfile.TemporaryDirectory() as tmp:
            cls.generated = {lane: cuts(Path(tmp), lane) for lane in ("WORLD", "INSTANCE")}

    def test_blocked_successor_observation_cannot_hold_playing_or_queued_shots(self):
        first, new = self.sequence("WORLD")
        a, b, _ = self.generated["WORLD"]
        entered, resume = threading.Event(), threading.Event()

        def observe(take):
            if take == new and not entered.is_set():
                entered.set()
                resume.wait()
            return self.samples[take]

        with self.show.renewable(first, observe=observe, legacy=False) as lane, ThreadPoolExecutor(1) as pool:
            lane.receive(*recorded(self, first, a))
            old = cli.Camera(self.host, "WORLD")
            feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
            playing, queued = self.read_pair(old)
            for item in (playing, queued):
                feed.offer(item, feed.epoch)
            selected = feed.select()
            self.assertTrue(feed.still_playing(selected))
            self.assertEqual(len(feed.pending), 1)
            job = pool.submit(lane.receive, *recorded(self, new, b))
            job.add_done_callback(lambda _: entered.set())
            entered.wait()
            try:
                self.assertFalse(job.done())
                self.samples[first].status["observationOnly"] = False
                # Fail deterministically instead of deadlocking the test if
                # the observer again runs under the lane's transition lock.
                self.assertTrue(lane.lock.acquire(blocking=False))
                lane.lock.release()
                with self.assertRaises(ValueError):
                    lane.check()
                self.assertFalse(old.active())
                self.assertFalse(feed.still_playing(selected))
                self.assertFalse(queued.current(self.now()))
                self.assertIsNone(feed.select())
                self.assertFalse(feed.pending)
                self.assertFalse(job.done())
            finally:
                resume.set()
            with self.assertRaises(ValueError):
                job.result()
            self.assertFalse(self.control.exists())

    def test_actual_two_cuts_per_lane_handoff_withdrawal_and_finite_stop(self):
        lanes = {}
        prior = {}
        with ExitStack() as stack:
            for key in ("WORLD", "INSTANCE"):
                stop = release.OWNER_STOP if key == "WORLD" else self.origin+50
                first, new = self.sequence(key, until=stop)
                a, b, tail = self.generated[key]
                lane = lanes[key] = stack.enter_context(self.open_lane(first))
                lane.receive(*recorded(self, first, a))
                cam = cli.Camera(self.host, key)
                cam.probe(self.slate)
                prior[key] = cam, self.read_pair(cam)
                self.assertEqual(cam.args[3:], (first.origin, self.origin+71 if key == "WORLD" else stop))
                lane.receive(*recorded(self, new, b))
                self.assertTrue(cam.active())
                self.assertEqual(lane.live.take, first)
                with self.assertRaises(ValueError):
                    world._clocks(tail[1], 240)
                with self.assertRaises(ValueError):
                    world._clocks(a[1], 240, pts=recorded(self, new, b)[0].clocks(240))
            # The original reader asks for shot 3 at +38 and shot 4 at
            # +40. A disjoint successor cannot fill the old take's hole.
            self.clock.now = 2
            for key, lane in lanes.items():
                lane.check()
                cam, _ = prior[key]
                self.assertTrue(cam.bound(pvp.prepare(*cam.args, 3, lane=key)).current(self.now()))
            self.clock.now = 4
            for key, lane in lanes.items():
                cam, shots = prior[key]
                with self.assertRaises(FileNotFoundError):
                    pvp.prepare(*cam.args, 4, lane=key)
                lane.check()
                self.assertFalse(cam.active())
                self.assertFalse(any(item.current(self.now()) for item in shots))
                self.assertIsNone(cli.camera(self.host, key, quiet=True))
            self.clock.now = 6
            for key, lane in lanes.items():
                lane.check()
                self.assertIsNone(cli.camera(self.host, key, quiet=True))
            self.clock.now = 8
            for key, lane in lanes.items():
                lane.check()
                old, shots = prior[key]
                self.assertFalse(old.active())
                self.assertFalse(any(shot.current(self.now()) for shot in shots))
                cam = cli.Camera(self.host, key)
                self.assertNotEqual(cam.args[1:3], old.args[1:3])
                self.assertEqual(lane.live.last[1][0],
                                 (lane.first.first_frame_utc_ns + 8*NS - 2_191_801, 8000, 8*NS - 2_191_801))
                self.assertEqual(cam.args[3:], (self.origin+8, self.origin+79 if key == "WORLD" else self.origin+50))
                self.assertEqual(set(json.loads(cam.control.read_bytes())), {"take", "device", "inode", "origin", "until"})
                self.assertTrue(all(item.current(self.now()) for item in self.read_pair(cam)))
            self.clock.now = 13
            with self.assertRaises(ValueError):
                lanes["INSTANCE"].check()
            self.assertIsNone(cli.camera(self.host, "INSTANCE", quiet=True))
            safe = lanes["WORLD"]
            safe.check()
            self.samples[safe.live.take].status["rendererPid"] += 1
            with self.assertRaises(ValueError):
                safe.check()
            self.assertIsNone(cli.camera(self.host, "WORLD", quiet=True))

    def test_continuous_append_serves_intervening_requests_without_a_switch(self):
        first, next_cut = self.sequence("WORLD")
        a, b, _ = self.generated["WORLD"]
        with self.open_lane(first) as lane:
            lane.receive(*recorded(self, first, a))
            cam = cli.Camera(self.host, "WORLD")
            sample = self.samples[next_cut]
            self.samples[first] = replace(sample, scene=first, sound=first)
            receipt, raw = recorded(self, next_cut, b)
            lane.receive(replace(receipt, take=first), raw)
            for self.clock.now in (4, 6, 8):
                lane.check()
                self.assertTrue(cam.active())
                cam.probe(self.slate)
