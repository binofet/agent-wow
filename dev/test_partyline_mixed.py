"""World and West through the real release worker. Synthetic media and memory only."""
from array import array
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from dataclasses import replace
import hashlib
import json
import re
import shutil
import time
import unittest
from unittest.mock import patch

from partyline import cli, mixed, mux, pvp, release, sender, world
from test_partyline import secret
from test_partyline_music import ffmpeg, tone_level
from test_partyline_world import Fixture, record, standby


class Viewers(Fixture):
    def setUp(self):
        super().setUp()
        self.enterContext(patch.object(time, "time_ns", lambda: int(self.now()*10**9)))
        cli.create(self.root.parent / "INSTANCE")
        self.show = mixed.Show(self.host)
        self.samples = {}
        self.takes = {lane: self.viewer(lane, n) for n, lane in enumerate(("WORLD", "INSTANCE"))}

    def viewer(self, lane, n, *, muted=False):
        graph = None if muted else cli.create(self.home / f"audio{n}")
        take = mixed.Take(f"shot{n}", f"private{n}", 100+n, self.origin, self.take.until,
                          lane, "World" if lane == "WORLD" else "West", 200+n, graph,
                          300+n, 400+n, self.origin*10**9)
        audio = ({"mode": "none"} if muted else
                 dict(self.status["audio"], runtime=str(graph), format="aac/48000Hz/stereo"))
        status = dict(self.status, character=take.alias, launcherPid=take.launcher_pid,
                      encoderPid=take.encoder_pid, audio=audio, desktopRecording=True, observationOnly=True,
                      observerPid=take.observer_pid, rendererPid=take.renderer_pid,
                      firstFrameUtcNs=take.first_frame_utc_ns, firstUncoveredFrame=240,
                      viewerThroughUtcNs=take.first_frame_utc_ns+239*10**9//30)
        self.samples[take] = mixed.Coverage(take, self.through*10**9, None if muted else take,
                                            None if muted else self.through*10**9, status, observation_only=True)
        return take

    def open_take(self, take):
        return self.show.delivery(take, observe=lambda: self.samples[take])

    def receipt(self, take, data, *, audio=True):
        start = take.first_frame // 30
        frames = tuple((take.first_frame_utc_ns+i*10**9//30, round(i*1000/30), i*10**9//30)
                       for i in range(take.first_frame, take.first_frame + 240))
        shift = "021" if audio else "000"
        closed = (f"{take.alias.lower()}-view-{start//8:03d}.mkv,{start}.{shift if start else '000'}000,"
                  f"{start+8}.{shift}000\n")
        return mixed.Segment(take, hashlib.sha256(data).hexdigest(), True, True, closed, frames)


class Binding(Viewers):
    def test_public_alias_must_match_the_lane_even_when_the_recorder_agrees(self):
        for lane, wrong in (("WORLD", "West"), ("INSTANCE", "World")):
            with self.subTest(lane=lane), self.assertRaises(ValueError):
                replace(self.takes[lane], alias=wrong)

    def test_conflicting_recorder_status_refuses_initial_clearance(self):
        for muted in (False, True):
            for i, conflict in enumerate((dict(uiProfile="copied"), dict(observationOnly=False),
                                          dict(observationOnly=1), dict(observationOnly=None))):
                take = self.viewer("WORLD", 10 + i + 4*muted, muted=muted)
                self.samples[take].status.update(conflict)
                with self.subTest(muted=muted, conflict=conflict), self.assertRaises(ValueError), self.open_take(take):
                    self.fail("accepted conflicting recorder evidence")
        self.assertFalse(self.control.exists())

    def test_missing_stop_does_not_imply_ongoing_or_extend_a_finite_take(self):
        a = self.takes["WORLD"]
        for stop in (None, "", "ongoing", False, 0, self.origin):
            with self.subTest(stop=stop), self.assertRaises(ValueError):
                replace(a, until=stop)
        with self.assertRaises(ValueError):
            replace(self.take, until=release.OWNER_STOP)
        with self.open_take(a) as first:
            self.samples[a] = replace(self.samples[a], scene=replace(a, until=release.OWNER_STOP))
            with self.assertRaises(ValueError):
                first.check()

    def test_private_and_mixed_approvals_are_not_interchangeable(self):
        with self.assertRaises(ValueError), self.open_take(self.take):
            self.fail("accepted a private preview")
        for take in self.takes.values():
            with self.assertRaises(ValueError), world.delivery(self.host, take, observe=self.observe):
                self.fail("bypassed mixed clearance")
            with self.assertRaises(ValueError):
                replace(take, lane="PVP")
        self.assertIn("INSTANCE OFFLINE     PVP OFFLINE", world._panel(self.origin, 0, 1))

    def test_no_shared_viewer_graph_encoder_or_relabelled_generation(self):
        a, b = self.takes.values()
        with self.open_take(a) as first:
            for field in ("audio_runtime", "encoder_pid", "launcher_pid", "observer_pid", "renderer_pid", "generation"):
                other = replace(b, **{field: getattr(a, field)})
                with self.subTest(field=field), self.assertRaises((BlockingIOError, ValueError)), self.open_take(other):
                    self.fail("shared an active input")
                first.check()
            with self.open_take(b) as second:
                a.audio_runtime.rename(self.home / "retired")
                cli.create(a.audio_runtime)
                with self.assertRaises(ValueError):
                    first.check()
                second.check()
        new = self.viewer("INSTANCE", 3)
        for stale in (replace(new, generation=a.generation), replace(new, audio_runtime=b.audio_runtime)):
            with self.assertRaises(ValueError), self.open_take(stale):
                self.fail("reopened a retired source")

    def test_missing_mismatched_and_partial_coverage_revokes_before_decode(self):
        a, b = self.takes.values()
        with patch.object(world, "_compose") as compose:
            for n, change in enumerate((dict(scene=b), dict(sound=b), dict(scene=replace(a, until=a.until+1)),
                                        dict(scene_through_ns=self.through*10**9-1),
                                        dict(sound_through_ns=self.through*10**9-1),
                                        dict(scene_through_ns=time.time_ns()+1), dict(sound_through_ns=float("nan")),
                                        dict(status=self.samples[b].status), dict(observation_only=False), None)):
                take = self.viewer("WORLD", 10+n)
                with self.subTest(n=n), self.open_take(take) as producer:
                    sample = self.samples[take]
                    self.samples[take] = replace(sample, **change) if change else None
                    with self.assertRaises(ValueError):
                        producer.receive(self.receipt(take, b"bad"), b"bad")
                    self.samples[take] = sample
                    with self.assertRaises(ValueError):
                        producer.check()
                    self.assertFalse(self.control.exists())
            with self.open_take(b) as producer, self.assertRaises(ValueError):
                producer.receive(self.receipt(a, b"other"), b"other")
            compose.assert_not_called()

    def test_recorder_changes_and_stops_are_not_coverage(self):
        other = self.samples[self.takes["WORLD"]].status
        for n, change in enumerate((dict(launcherPid=201), dict(encoderPid=101), dict(character="Other"),
                                    dict(phase="failed"), dict(marker="STOP_RECORDING"),
                                    dict(audio=other["audio"]), dict(source="observed_packets"),
                                    dict(exitedChildren={"audio_monitor": 0}))):
            take = self.viewer("INSTANCE", 10+n)
            with self.subTest(n=n), self.open_take(take) as producer:
                self.samples[take].status.update(change)
                with self.assertRaises(ValueError):
                    producer.check()
        a, b = self.takes.values()
        with self.open_take(a) as first, self.open_take(b) as second:
            (second.target.parent / "STOP_VIEWERS").touch()
            with self.assertRaises(ValueError):
                second.check()
            first.check()
            cli.create(self.host.state)
            (self.host.state / "STOP").touch()
            with self.assertRaises(ValueError):
                first.check()


@unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
class MuteCut(Fixture):
    def test_same_take_mute_discards_aac_overlap_at_every_packet_phase(self):
        slate = standby()
        self.enterContext(patch.object(mux, "STANDBY_SHA", hashlib.sha256(slate).hexdigest()))
        root = cli.create(self.root.parent / "PVP" / "take")
        info = root.stat()
        binding = dict(take=root.name, device=info.st_dev, inode=info.st_ino,
                       origin=self.origin, until=release.OWNER_STOP)

        def write(path, data):
            cli.write(path, data)
            path.chmod(0o600)

        for n, color, audio in ((1, "red", "sine=f=900:r=48000"), (2, "lime", "anullsrc=r=48000:cl=stereo")):
            raw = ffmpeg("-f", "lavfi", "-i", f"color=c={color}:s=1280x720:r=30",
                         "-f", "lavfi", "-i", audio, "-t", "2", "-c:v", "libx264", "-threads", "3",
                         "-preset", "ultrafast", "-c:a", "pcm_s16le", "-ac", "2", "-f", "matroska", "pipe:1")
            start = self.origin + n*pvp.SECONDS
            row = dict(source="PVP", take=root.name, sequence=n, content="PvP camera", panel="none",
                       durationMs=mux.BLOCK_MS, startUtc=pvp._utc(start), endUtc=pvp._utc(start+pvp.SECONDS),
                       sha256=hashlib.sha256(raw).hexdigest(), privacyCleared=True, sceneCovered=True,
                       recorded=False, live=True, until=release.OWNER_STOP, gameAudio=n == 1,
                       audioSource="PVP" if n == 1 else "muted", audio=pvp.GAME_AUDIO if n == 1 else pvp.MUTED)
            write(root / f"{n:06d}.mkv", raw)
            write(root / f"{n:06d}.json", json.dumps(row).encode())
        write(self.host.assets / cli.CONTROLS["PVP"], json.dumps(binding).encode())
        camera = cli.Camera(self.host, "PVP")
        camera.probe(slate)
        audible, muted = self.read_pair(camera)
        self.assertEqual(audible.stream, muted.stream)
        self.assertIs(audible.muted, False)
        self.assertIs(muted.muted, True)
        self.assertFalse(any(ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=muted.flv)))

        # A 2 s GOP spans 93.75 AAC packets. Exercise all four alignments.
        for cut in (4, 6, 8, 10):
            with self.subTest(cut=cut):
                self.clock.now = 0
                # Feed and output must see the same UTC. Otherwise the previous
                # shot looks stale and the test never exercises its audio tail.
                window = sender.Window(None, None, lambda: self.clock() < cut + 2*pvp.SECONDS,
                                       youtube_ongoing=True, clock=self.clock, wall=self.now, sleep=self.clock.sleep)
                feed = sender.Feed(mux.Splicer(slate), window.clock, window.wall)
                output = bytearray()

                class Sink:
                    def __init__(self, *_):
                        self.offered = False

                    def put(self, payload, *, begin, resume=None):
                        if not begin():
                            return False
                        output.extend(payload)
                        if not self.offered and window.clock() >= cut - 3:
                            self.offered = True
                            feed.offer(audible, feed.epoch)
                            feed.offer(muted, feed.epoch)
                        return True

                    def close(self):
                        pass

                with patch.object(sender, "Feed", return_value=feed):
                    sender.broadcast(secret(), slate, {"PVP": None}, window, lambda *_: None, connect=Sink)
                pictures = [b for k, ms, b in mux.tags(output) if k == mux.VIDEO and b[1] == 1
                            and cut*1000 <= ms < (cut+2)*1000]
                self.assertEqual(pictures, mux.parse(muted.flv, 1)[1])
                pcm = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=output))
                offset = cut*48000
                self.assertGreater(tone_level(pcm[offset-48000:offset-4800], 900), 1000)
                self.assertGreaterEqual(len(pcm), offset+96000)
                self.assertEqual(sum(s != 0 for s in pcm[offset:]), 0)


@unittest.skipUnless(shutil.which("ffmpeg") and shutil.which("ffprobe"), "requires FFmpeg")
class Rotation(Viewers):
    # X of the mark, tone before/after the simultaneous color change.
    signals = {"WORLD": (500, 600, 900), "INSTANCE": (760, 1200, 1500), "fresh": (300, 1800, 2100)}

    @classmethod
    def setUpClass(cls):
        cls.slate = standby()
        cls.enterClassContext(patch.object(mux, "STANDBY_SHA", hashlib.sha256(cls.slate).hexdigest()))
        cls.raw = {key: record(hue=i*75, frequency=low, cue=high, mark=x)[0]
                   for i, (key, (x, low, high)) in enumerate(cls.signals.items())}

    def test_world_then_west(self):
        self.rotate("WORLD", "INSTANCE")

    def test_west_then_world(self):
        self.rotate("INSTANCE", "WORLD")

    def test_recorder_conflict_withdraws_playing_and_queued_shots_only_on_affected_lane(self):
        other = self.takes["WORLD"]
        with self.open_take(other) as safe:
            safe.receive(self.receipt(other, self.raw["WORLD"]), self.raw["WORLD"])
            unaffected = self.read_pair(cli.Camera(self.host, "WORLD"))
            for muted in (False, True):
                for i, conflict in enumerate((dict(uiProfile="copied"), dict(observationOnly=False))):
                    take = self.viewer("INSTANCE", 10 + i + 2*muted, muted=muted)
                    status = self.samples[take].status
                    status["observationOnly"] = True
                    with self.subTest(muted=muted, conflict=conflict), self.open_take(take) as writer:
                        data = self.raw["INSTANCE"]
                        writer.receive(self.receipt(take, data), data)
                        camera = cli.Camera(self.host, "INSTANCE")
                        shots = self.read_pair(camera)
                        feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
                        for item in shots:
                            feed.offer(item, feed.epoch)
                        selected = feed.select()
                        self.assertTrue(feed.still_playing(selected))
                        self.assertEqual(len(feed.pending), 1)
                        status.update(conflict)
                        with self.assertRaises(ValueError):
                            writer.check()
                        self.assertFalse(camera.active())
                        self.assertFalse(feed.still_playing(selected))
                        self.assertFalse(shots[1].current(self.now()))
                        self.assertIsNone(feed.select())
                        self.assertFalse(feed.pending)
                        safe.check()
                        self.assertTrue(all(item.current(self.now()) for item in unaffected))

    def test_idle_video_only_and_discarded_unisolated_sound_until_owner_stop(self):
        idle = ffmpeg("-f", "lavfi", "-i", "color=c=lime:s=1280x720:r=30:d=8",
                      "-c:v", "libx264", "-threads", "3", "-preset", "ultrafast", "-qp", "0",
                      "-g", "60", "-sc_threshold", "0", "-f", "matroska", "pipe:1")
        with self.assertRaises(ValueError):
            world._motion(idle, 4)
        for lane, data in (("WORLD", idle), ("INSTANCE", self.raw["INSTANCE"])):
            original = self.takes[lane]
            take = replace(original, until=release.OWNER_STOP, overlay=False, audio_runtime=None)
            status = dict(self.samples[original].status, audio={"mode": "none"})
            self.samples[take] = mixed.Coverage(take, self.through*10**9, None, None, status, observation_only=True)
            with self.subTest(lane=lane), self.open_take(take) as producer:
                producer.receive(self.receipt(take, data, audio=lane != "WORLD"), data)
                self.assertIsNone(producer.cutoff.deadline)
                self.assertTrue(producer.cutoff.allows(self.take.until+1))
                camera = cli.Camera(self.host, lane)
                self.assertEqual(camera.args[-1], "owner-stop")
                camera.probe(self.slate)
                a, b = self.read_pair(camera)
                feed = sender.Feed(mux.Splicer(self.slate), self.clock, self.now)
                for shot in (a, b):
                    path = producer.target / f"{shot.sequence:06d}"
                    row = json.loads(path.with_suffix(".json").read_bytes())
                    self.assertEqual((row["panel"], row["audioSource"], row["audio"], row["until"]),
                                     ("none", "muted", "muted stereo 48000 Hz PCM", "owner-stop"))
                    self.assertIs(row["gameAudio"], False)
                    self.assertIs(row["sceneCovered"], True)
                    raw = path.with_suffix(".mkv").read_bytes()
                    pcm = ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=raw)
                    self.assertEqual(len(pcm), 96000*4)
                    self.assertFalse(any(pcm))
                    sound = ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=shot.flv)
                    self.assertTrue(sound)
                    self.assertFalse(any(sound))
                    top = ffmpeg("-i", "pipe:0", "-vf", "crop=1280:48:0:0", "-frames:v", "1",
                                 "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1", data=shot.flv)
                    self.assertLess(max(top), 60)
                    feed.offer(shot, feed.epoch)
                selected = feed.select()
                self.assertTrue(feed.still_playing(selected))
                self.assertEqual(len(feed.pending), 1)
                (producer.target / "STOP").touch()
                with self.assertRaises(ValueError):
                    producer.check()
                self.assertFalse(camera.active())
                self.assertFalse(feed.still_playing(selected))
                self.assertFalse(b.current(self.now()))
                self.assertIsNone(feed.select())

    def test_reader_rejects_audible_pcm_under_mute_even_if_channels_cancel(self):
        raw = ffmpeg("-f", "lavfi", "-i", "color=s=1280x720:r=30:d=2",
                     "-f", "lavfi", "-i", "sine=f=900:r=48000:d=2,pan=stereo|c0=c0|c1=-1*c0",
                     "-c:v", "libx264", "-threads", "3", "-preset", "ultrafast",
                     "-c:a", "pcm_s16le", "-f", "matroska", "pipe:1")
        pvp._probe(raw, covered=True)
        with self.assertRaises(ValueError):
            pvp.encode(raw, covered=True, muted=True)

    def rotate(self, first, second):
        order = (first, second)
        splicer = mux.Splicer(self.slate)
        feeds = {lane: sender.Feed(splicer, self.clock, self.now) for lane in order}
        warsong = self.host.assets / cli.CONTROLS["PVP"]
        warsong.write_bytes(b"untouched")
        with ExitStack() as stack:
            writers = {lane: stack.enter_context(self.open_take(self.takes[lane])) for lane in order}
            with ThreadPoolExecutor(max_workers=2) as pool:
                jobs = [pool.submit(writer.receive, self.receipt(writer.take, self.raw[lane]), self.raw[lane])
                        for lane, writer in writers.items()]
                for job in jobs:
                    job.result()
            pairs = {}
            for lane, writer in writers.items():
                self.check_media(writer, lane)
                camera = cli.Camera(self.host, lane)
                self.assertEqual(camera.args[-1], writer.take.until)
                camera.probe(self.slate)
                pairs[lane] = self.read_pair(camera)
                self.assertEqual([shot.sequence for shot in pairs[lane]], [1, 2])
                for shot in pairs[lane]:
                    feeds[lane].offer(shot, feeds[lane].epoch)
            self.cut(feeds, pairs, writers, first, second)
            for lane, writer in writers.items():
                self.assertIsNone(cli.camera(self.host, lane, quiet=True))
                self.assertIsNone(feeds[lane].select())
                self.assertFalse(feeds[lane].pending)
                with self.assertRaises(ValueError):
                    writer.check()
        self.assertEqual(warsong.read_bytes(), b"untouched")
        with self.assertRaises(ValueError), self.open_take(self.takes[first]):
            self.fail("reopened a withdrawn take")
        self.origin += int(self.clock())
        self.through = self.origin+8
        fresh = self.viewer(first, 2)
        with self.open_take(fresh) as replacement:
            replacement.receive(self.receipt(fresh, self.raw["fresh"]), self.raw["fresh"])
            a, b = self.read_pair(cli.Camera(self.host, first))
            feed = feeds[first]
            for shot in pairs[first]:
                with self.assertRaises(ValueError):
                    feed.offer(shot, feed.epoch)
            feed.offer(a, feed.epoch)
            self.assertIsNone(feed.select())
            feed.offer(b, feed.epoch)
            cut = feed.select()
            self.assertEqual(cut.item.stream, a.stream)
            self.assertFalse(cut.continuous)
            self.assert_cue(a.flv, "fresh", 1)
            self.assertIsNone(cli.camera(self.host, second, quiet=True))

    def check_media(self, writer, lane):
        take = writer.take
        self.assertEqual(writer.target, self.root.parent / lane / take.name)
        for n in (1, 2):
            path = writer.target / f"{n:06d}"
            row = json.loads(path.with_suffix(".json").read_bytes())
            raw = path.with_suffix(".mkv").read_bytes()
            self.assertEqual([row[k] for k in ("source", "panel", "audioSource")], [lane]*3)
            self.assertEqual(row["content"], "West camera" if lane == "INSTANCE" else "World camera")
            self.assertEqual(row["sha256"], hashlib.sha256(raw).hexdigest())
            self.assertEqual(row["startUtc"], pvp._utc(take.origin+2*n))
            # The public labels contain "West" or "World". No private viewer
            # metadata, including the character field, belongs in a manifest.
            self.assertFalse({"character", "launcherPid", "encoderPid", "runtime"} & row.keys())
            for private in (take.generation, str(take.audio_runtime)):
                self.assertNotIn(private, json.dumps(row))
            pvp._probe(raw)
            self.assert_cue(raw, lane, n)
            # Compare the decoded first and last strip against an isolated
            # rendering of this block alone, including the exact clock glyphs.
            panel = world._panel(take.origin+n*2, n, 1, lane)
            label = "Dire Maul West" if lane == "INSTANCE" else "Open World PvE"
            self.assertEqual(re.findall("text='([^']*)'", panel),
                             ["PARTY LINE", lane, label, f"2023-11-14  22132{n*2} UTC    #{n:06d}"])
            expected = ffmpeg("-f", "lavfi", "-i", "color=s=1280x64", "-vf", panel, "-frames:v", "1",
                              "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
            decoded = ffmpeg("-i", "pipe:0", "-an", "-vf", "select='eq(n,0)+eq(n,59)',crop=1280:64:0:0",
                             "-fps_mode", "passthrough", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1", data=raw)
            self.assertEqual(len(decoded), 2*len(expected))
            for strip in (decoded[:len(expected)], decoded[len(expected):]):
                for left, right in ((0, 202), (202, 360), (360, 760), (760, 1280)):
                    region = [i for i in range(len(strip)) if left <= i % 1280 < right]
                    self.assertGreater(max(strip[i] for i in region)-min(strip[i] for i in region), 110)
                    self.assertLess(sum(abs(strip[i]-expected[i]) for i in region)/len(region), 4)

    def assert_cue(self, raw, key, n):
        x, low, high = self.signals[key]
        pcm = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=raw))
        block = not raw.startswith(b"FLV")
        frames = 60 if block else 40
        samples = 96000 // frames
        if block:
            self.assertEqual(len(pcm), 2*96000)
        rgb = ffmpeg("-i", "pipe:0", "-an", "-vf", f"crop=8:720:{x+46}:0", "-pix_fmt", "rgb24",
                     "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1", data=raw)
        stride = 8*720*3
        self.assertEqual(len(rgb), frames*stride)
        tracks = (pcm[::2], pcm[1::2]) if block else (pcm,)
        for i in range(frames):
            picture = rgb[i*stride:(i+1)*stride]
            after = n == 2 or i >= frames//2
            self.assertGreater(picture[8*250*3+(2 if after else 0)], 210)
            self.assertLess(max(picture[8*660*3:]), 12)
            for track in tracks:
                section = track[i*samples:(i+1)*samples]
                self.assertGreater(tone_level(section, high if after else low), 1000)
                self.assertLess(tone_level(section, low if after else high), 300)

    def cut(self, feeds, pairs, writers, first, second):
        case = self
        output = bytearray()
        events = []

        class Sink:
            def __init__(self, *_):
                self.losses = [(2.5, first), (3.5, second)]

            def put(self, payload, *, begin, resume=None):
                if self.losses and case.clock() >= self.losses[0][0]:
                    _, lane = self.losses.pop(0)
                    case.assertEqual(len(feeds[lane].pending), 1)
                    take = writers[lane].take
                    if lane == first:
                        case.samples[take] = None
                    else:
                        case.samples[take].status["audio"]["trackReady"] = False
                    with case.assertRaises(ValueError):
                        writers[lane].check()
                    case.assertFalse(any(shot.current(case.now()) for shot in pairs[lane]))
                    if lane == first:
                        case.assertTrue(all(shot.current(case.now()) for shot in pairs[second]))
                if not begin():
                    return False
                output.extend(payload)
                return True

            def close(self):
                pass

        with patch.object(sender, "Feed", side_effect=feeds.values()):
            sender.broadcast(secret(), self.slate, dict.fromkeys(feeds), self.clock.window(6),
                             lambda *args: events.append(args), connect=Sink)
        self.assertEqual([e[2] for e in events if e[0] == "program"], [first, second])
        rows = [(k, ms, b) for k, ms, b in mux.tags(bytes(output)) if b[1] == 1]
        video = [b for k, ms, b in rows if k == mux.VIDEO]
        splicer = mux.Splicer(self.slate)
        self.assertEqual(video[40:50], list(splicer.program(pairs[first][0].flv).video[:10]))
        self.assertEqual(video[50:70], list(splicer.program(pairs[second][0].flv).video[:20]))
        self.assertEqual(video[70:], list(splicer.loop[1].video[:10]+splicer.loop[2].video))
        pcm = array("h", ffmpeg("-i", "pipe:0", "-vn", "-f", "s16le", "pipe:1", data=bytes(output)))
        for start, end, lane in ((2.1, 2.4, first), (2.6, 3.4, second)):
            section = pcm[round(start*48000):round(end*48000)]
            self.assertGreater(tone_level(section, self.signals[lane][1]), 1000)
            other = first if lane == second else second
            self.assertLess(tone_level(section, self.signals[other][1]), 10)
        self.assertGreaterEqual(len(pcm), 6*48000)
        self.assertFalse(any(pcm[168000:]))


if __name__ == "__main__":
    unittest.main()
