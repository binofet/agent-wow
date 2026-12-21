"""Synthetic encoder receipts and owner clearance only. No display or GPU."""
from contextlib import ExitStack
from dataclasses import replace
from hashlib import sha256
import json
import os
from pathlib import Path
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from partyline import cli, mux, scene_receiver, warsong
from spectator import gpu_capture as gpu, scene_blocks as blocks
from spectator.scene_media import Inputs


class GameUITest(unittest.TestCase):
    origin = ("WB GPU capture initialized native_bits=64 size=1280x720 container=matroska "
              "origin_monotonic_us=1 origin_wall_before_us=1 origin_wall_after_us=5\n")
    frame = "WB_GPU_FRAME sequence=1 monotonic_us=0 submit_to_write_ms=1.0\n"
    full = "WB_GPU_PRIVACY full-ui-720p-idr-v1\n"
    masked = "WB_GPU_PRIVACY filtered-720p-idr-v2\n"

    def recorder(self, full, alias="PvP"):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        capture = gpu.GpuCapture(root, root, alias, "ffmpeg")
        with patch.object(gpu.shutil, "copyfile"), patch.object(gpu, "copy_asset"), \
                patch.object(gpu, "prepare_prefix"):
            capture.stage(root / "proton", private_input=True, full_game_ui=full)
        env = capture.renderer_environment({"WB_GPU_CAPTURE_PRIVACY": "wrong"},
                                           SimpleNamespace(width=1280, height=720))
        self.assertEqual(env["WB_GPU_CAPTURE_PRIVACY"], gpu.FULL_GAME_UI if full else gpu.SCENE_MASK)
        return capture

    def test_visible_party_count(self):
        from partyline import team_stats as stats

        for lane, map_id in (("WORLD", 1), ("INSTANCE", 429), ("PVP", 489)):
            source = "WarcraftBuddy" if lane == "PVP" else "filtered_scene"
            cut = stats.Cut(lane, map_id, "generation", "take", 0, 10, 20, source, "1")
            actor = dict(guid="1", present=True, mapKnown=True, mapId=map_id, positionKnown=True)
            rows = [dict(actor, guid=str(i)) for i in range(2, 5)]
            scene = dict(self=actor, nearbyPlayers=rows, nearbyCreatures=[])
            nearby = dict(nearbyPlayers=3, nearbyCreatures=0)
            original = stats.compose(cut, stats.observe(cut, 10, scene))
            self.assertEqual(original.facts, nearby)
            actor["visiblePartyCount"] = 2
            sample = stats.observe(cut, 10, scene)
            panel = stats.compose(cut, sample)
            facts = dict(nearby, visiblePartyCount=2)
            if lane == "PVP":
                self.assertEqual(panel, original)
                self.assertIsNone(stats.reference(lane, facts))
                continue
            self.assertEqual(panel.facts, facts)
            self.assertIn("Party in view", panel.vf)
            self.assertIn("Nearby players", panel.vf)
            self.assertEqual(panel.vf, stats.reference(lane, dict(reversed(facts.items()))))
            self.assertIsNone(stats.compose(replace(cut, take="other"), sample))
            self.assertIsNone(stats.observe(cut, 20, scene))
            self.assertIsNone(stats.observe(cut, 10, dict(scene, self=dict(actor, guid="9"))))
            for bad in (dict(actor), rows[1], dict(rows[0], mapId=530),
                        dict(rows[0], positionKnown=False)):
                self.assertIsNone(stats.observe(cut, 10, dict(scene, nearbyPlayers=[bad, *rows[1:]])))
            for bad in (None, True, "2", 2.0, 0, 5, 41):
                actor["visiblePartyCount"] = bad
                self.assertEqual(stats.compose(cut, stats.observe(cut, 10, scene)), original)
                self.assertIsNone(stats.reference(lane, dict(nearby, visiblePartyCount=bad)))
            actor["visiblePartyCount"] = 1
            solo = stats.observe(cut, 10, {"self": actor})
            self.assertEqual(stats.compose(cut, solo).facts, {"visiblePartyCount": 1})
            self.assertIsNone(stats.compose(cut, None))
            self.assertIsNotNone(stats.reference(lane, dict(nearbyPlayers=39, visiblePartyCount=40)))
            self.assertIsNone(stats.reference(lane, dict(nearbyPlayers=40, visiblePartyCount=41)))

    def test_positive_receipt_only_after_encoded_picture(self):
        for lane, alias in (("PVP", "PvP"), ("WORLD", "World"), ("INSTANCE", "West")):
            with self.subTest(lane=lane):
                self.check_profile(lane, alias)

    def check_profile(self, lane, alias):
        for full in (True, False):
            c = self.recorder(full, alias)
            c.log.write_text(self.origin + (self.full if full else self.masked))
            self.assertFalse({"gameUI", "preEncodeMask"} & c.poll().keys())
            with c.log.open("a") as log:
                log.write(self.frame)
            health = c.poll()
            self.assertEqual(health["frames"], 1)
            self.assertEqual(health.get("gameUI"), gpu.FULL_GAME_UI if full else None)
            self.assertEqual(health.get("preEncodeMask"), None if full else gpu.SCENE_MASK)
            self.assertEqual(gpu.verified_scene_ui(lane, health), full)
            self.assertFalse(gpu.verified_scene_ui("UNKNOWN", health))

    def test_missing_stale_conflicting_and_late_evidence(self):
        for line in ("", self.masked, self.full * 2, self.full + self.masked,
                     self.frame + self.full, self.full + self.frame + self.masked):
            with self.subTest(line=line):
                c = self.recorder(True)
                c.log.write_text(self.origin + line + self.frame)
                health = c.poll()
                self.assertIn("error", health)
                self.assertFalse({"gameUI", "preEncodeMask"} & health.keys())

    def test_block_clearance_rechecks_ui_and_entry(self):
        with patch.dict(blocks.ALIASES, PVP="PvP"):
            for lane, alias in (("PVP", "PvP"), ("WORLD", "World"), ("INSTANCE", "West")):
                with self.subTest(lane=lane):
                    self.check_clearance(lane, alias)

    def check_observation_binding(self, bound):
        view = bound.view
        identity = dict(sessionId=view.session, characterGuid=view.body, observationOnly=True)
        if bound.bridge_pid is not None:
            identity["pid"] = bound.bridge_pid
        actor = dict(guid=view.body, mapKnown=True, mapId=bound.map_id, present=True)
        for wrong in (dict(mapId=530), dict(guid="7")):
            for closed in (False, True):
                losses, calls = [], []
                inputs = Inputs(bound, None, losses.append)
                inputs.timeline = ("take", 8)
                token = inputs.pending = object()

                def reply(method):
                    calls.append(method)
                    if len(calls) == 1:
                        return identity
                    # Block assembly moved on during the snapshot. Do not
                    # miss a real change or query the wrong source again.
                    inputs.consume(bound, "take", 0, 8, ())
                    if closed:
                        inputs.invalidate(close=True)
                    return {"self": actor | wrong}

                with patch.object(blocks.View, "_read", side_effect=reply):
                    self.assertIsNone(inputs._snapshot(token))
                self.assertEqual(calls, ["session.describe", "buddy-world.snapshot"])
                self.assertEqual(len(losses), 0 if closed else 1)

        # Absence of optional facts alone does not end the camera.
        losses = []
        inputs = Inputs(bound, None, losses.append)
        token = inputs.pending = object()
        with patch.object(blocks.View, "_read", side_effect=[identity, {"self": actor}, identity]):
            self.assertEqual(inputs._snapshot(token), {"self": actor})
        self.assertFalse(losses)

    def check_capture_during_delivery(self, bound):
        # Drive the independent recorder updates without sleeping or running
        # an encoder. A held worker models the ordering of a pending RPC.
        inputs = Inputs(bound, None, self.fail)
        take, origin = "a"*32, 10
        identity = dict(sessionId=bound.view.session, characterGuid=bound.view.body, observationOnly=True)
        if bound.bridge_pid is not None:
            identity["pid"] = bound.bridge_pid
        actor = dict(guid=bound.view.body, present=True, mapKnown=True, mapId=bound.map_id, positionKnown=True)

        def tick(index, slot=1):
            frame = index * blocks.PICTURES + slot
            now = origin * blocks.NS + frame * blocks.NS // blocks.FPS
            clock.return_value = now
            video = bound.status["video"]
            health = dict(video["captureHealth"], frames=frame+2)
            status = dict(bound.status, sceneThroughUtcNs=now, lastFrameUtcBoundsNs=[now-4000, now],
                          lastCoveredSequence=frame+2, coveredFrames=frame+1, lastCoveredSlot=frame,
                          video=dict(video, captureHealth=health))
            sample = replace(bound, through_ns=now, status=status)
            self.assertEqual(blocks._checked(sample), inputs.pin)
            inputs.sample_panel(sample)
            return sample

        def finish_read(index):
            job = worker.call_args.kwargs
            self.assertEqual(job["args"][1:], (take, index, origin))
            others = [dict(actor, guid=str(10+i)) for i in range(index % 3 + 1)]
            scene = {"self": dict(actor, visiblePartyCount=len(others)+1), "nearbyPlayers": others}
            with patch.object(blocks.View, "_read", side_effect=[identity, scene, identity]):
                job["target"](*job["args"])

        def consume(index, sample):
            slots = range(index * blocks.PICTURES, (index+1) * blocks.PICTURES)
            times = (origin * blocks.NS + i*blocks.NS//blocks.FPS for i in slots)
            rows = tuple((i+2, i*1_000_000//blocks.FPS, t-4000, t, i) for i, t in zip(slots, times))
            args = sample, take, index, origin, rows
            graphic, sound = inputs.consume(*args)
            self.assertIsNone(sound)
            self.assertEqual(inputs.consume(*args), (None, None))
            block = blocks._block(*args, b"media", graphic=graphic)
            self.assertTrue(inputs.issue(block, sample, graphic, None))
            self.assertIs(inputs.check(block, sample).graphic, graphic)
            inputs.release()
            return json.loads(block.manifest)

        with patch.object(blocks.time, "time_ns") as clock, patch("spectator.scene_media.threading.Thread") as worker, \
                patch("spectator.scene_media.subprocess.run") as render:
            render.return_value.stdout = bytes(1280 * 720 * 3 // 2)
            inputs.begin(tick(0), take, 0, origin)
            finish_read(0)
            # The first offer blocks past the entire following interval.
            # Consumption and release must leave the next read untouched.
            first = consume(0, tick(1))
            finish_read(1)
            current = tick(2)
            finish_read(2)
            inputs.begin(current, take, 1, origin)  # delayed extractor catches up
            second = consume(1, current)
            third = consume(2, tick(3, blocks.PICTURES-1))
            self.assertEqual(worker.call_count, 4)
            for i, row in enumerate((first, second, third)):
                self.assertEqual((row["sequence"], row["panel"], row["gameAudio"]), (i, bound.lane, False))
                self.assertEqual(row["statistics"]["nearbyPlayers"], i+1)
                if bound.lane != "PVP":
                    self.assertEqual(row["statistics"]["visiblePartyCount"], i+2)
            # Inside the display interval but no longer bracketed by actual
            # capture. Then a delayed worker misses its interval entirely.
            finish_read(3)
            self.assertEqual(consume(3, tick(4))["panel"], "none")
            tick(5)
            finish_read(4)
            self.assertEqual(consume(4, tick(5))["panel"], "none")
            finish_read(5)
            tick(6)
            self.assertEqual(set(inputs.graphics), {5})

            # Leave 5 queued and stall 6 inside the renderer. Keep the
            # worker until it returns, even after both panels are too old.
            age_slots = mux.MAX_CAMERA_AGE_SECONDS * blocks.FPS
            observed = []

            def stalled_render(*args, **kwargs):
                for index, slot in ((5, age_slots-1), (5, age_slots), (6, age_slots)):
                    tick(index, slot)
                    observed.append((set(inputs.graphics), inputs.pending is not None, inputs.busy))
                return render.return_value

            render.side_effect = stalled_render
            finish_read(6)
            self.assertEqual(observed, [({5}, True, True), (set(), True, True), (set(), False, True)])
            self.assertEqual(worker.call_count, 7)
            self.assertFalse(inputs.graphics)
            self.assertFalse(inputs.busy)

            render.side_effect = None
            fresh = 6 + age_slots // blocks.PICTURES
            tick(fresh)
            finish_read(fresh)
            row = consume(fresh, tick(fresh+1))
            self.assertEqual(row["statistics"]["nearbyPlayers"], fresh % 3 + 1)

            # If the render returns before another status update, it
            # must still check age before inserting its finished plate.
            def late_render(*args, **kwargs):
                clock.return_value += mux.MAX_CAMERA_AGE_SECONDS * blocks.NS
                return render.return_value

            render.side_effect = late_render
            before = clock.return_value
            finish_read(fresh+1)
            self.assertEqual(clock.return_value - before, mux.MAX_CAMERA_AGE_SECONDS * blocks.NS)
            self.assertFalse(inputs.graphics)
            render.side_effect = None
            current = fresh + 1 + age_slots // blocks.PICTURES
            tick(current)
            finish_read(current)
            tick(current+1)
            self.assertEqual(set(inputs.graphics), {current})
            inputs.invalidate(discard=1)
            finish_read(current+1)
            self.assertFalse(inputs.graphics)
            inputs.begin(tick(current+2), take, 0, origin)
            self.assertIsNone(inputs.timeline)
            self.assertEqual(worker.call_count, 11)

    def check_audio_without_panel(self, bound, alias):
        # Only a confirmed identity and isolated renderer can qualify.
        # A selected view alone must not start a statistics read.
        start = 7 * blocks.NS
        rows = tuple((i+2, i*33000, start+i*33000000-4000, start+i*33000000, i) for i in range(60))
        status = dict(bound.status, firstFrameUtcBoundsNs=rows[0][2:4],
                      lastCoveredSequence=62, coveredFrames=61, lastCoveredSlot=90,
                      video=bound.status["video"] | {"captureHealth": bound.status["video"]["captureHealth"]
                                                     | {"frames": 62}})
        sample = replace(bound, status=status, team_stats=bound.lane == "PVP" and bound.map_id != 489)
        args = sample, "a"*32, 0, 7, rows
        epoch = dict(state="isolated", epoch="e"*32, helperPid=6)
        status["sceneAudio"] = epoch

        def attach():
            adapter, lost = Mock(revoked=False), Mock()
            adapter.attach.return_value = adapter.current.return_value = True
            adapter.wait_revoked.return_value = True
            inputs = Inputs(sample, adapter, lost)
            with patch("spectator.scene_media.threading.Thread") as worker:
                inputs.begin(*args[:4])
                inputs.begin(sample, args[1], 1, 7)
                worker.return_value.start.assert_called_once_with()
            adapter.attach.assert_called_once_with(sample, args[1], 7)
            self.assertIsNone(inputs.pending)
            waiter = worker.call_args.kwargs

            def notify():
                adapter.revoked = True
                waiter["target"](*waiter["args"])

            return inputs, adapter, lost, notify

        inputs, adapter, lost, notify = attach()
        with patch.dict(status, sceneAudio={"state": "muted"}):
            self.assertEqual(inputs.consume(*args), (None, None))
        adapter.cut.assert_not_called()
        pcm = b"x" * 384000
        sound = SimpleNamespace(pcm=pcm, digest=sha256(pcm).hexdigest())
        adapter.cut.return_value = sound
        adapter.current.return_value = False
        self.assertEqual(inputs.consume(*args), (None, None))
        adapter.current.return_value = True
        self.assertEqual(inputs.consume(*args), (None, sound))
        block = blocks._block(*args, b"media", sound=sound)
        seal = json.loads(block.manifest)
        self.assertEqual((seal["panel"], seal["content"]), ("none", alias + " camera"))
        self.assertEqual((seal["audioSource"], seal["gameAudio"]), (sample.lane, True))
        self.assertNotIn("statistics", seal)
        with self.assertRaises(ValueError):
            blocks._block(*args, b"media", graphic=SimpleNamespace(facts={"nearbyPlayers": 2}))
        # A loss during the final lookup is terminal, even when the
        # lookup itself returns success. Admit only the remuxed mute.
        def lose_before_admission(*_):
            notify()
            return True

        adapter.current.side_effect = lose_before_admission
        self.assertFalse(inputs.issue(block, sample, None, sound))
        self.assertIsNone(inputs.receipt)
        muted = blocks._block(*args, b"muted")
        self.assertTrue(inputs.issue(muted, sample, None, None))
        self.assertIsNone(inputs.check(muted, sample).sound)
        lost.assert_not_called()
        inputs.invalidate(close=True)

        inputs, adapter, lost, notify = attach()
        self.assertTrue(inputs.issue(block, sample, None, sound))
        self.assertIs(inputs.check(block, sample).sound, sound)
        inputs.release()
        inputs.watch(sample)
        for changed in (epoch | {"epoch": "f"*32}, epoch | {"helperPid": 7},
                        epoch | {"helperPid": 6.0}, dict(state="isolated", epoch="e"*32)):
            with patch.dict(status, sceneAudio=changed), self.assertRaises(ValueError):
                inputs.watch(sample)
        self.check_queued_loss(sample, block.take, inputs, lost, notify)
        inputs.invalidate(close=True)
        adapter.invalidate.assert_called_once_with()

        # Discard disarms a sleeping waiter. It cannot undo the next
        # muted receipt even when the old adapter wakes during that take.
        inputs, adapter, lost, notify = attach()
        self.assertTrue(inputs.issue(block, sample, None, sound))
        inputs.release()
        inputs.invalidate()
        successor = blocks._block(sample, "b"*32, 0, 7, rows, b"muted")
        inputs.begin(sample, successor.take, 0, 7)
        self.assertTrue(inputs.issue(successor, sample, None, None))
        notify()
        lost.assert_not_called()
        adapter.attach.assert_called_once()
        self.assertTrue(inputs.check(successor, sample).active())

    def check_queued_loss(self, sample, take, inputs, lost, notify):
        # Model the armed file only. No grant, helper process or sender.
        binding = (sample.generation, sample.map_id) if sample.lane == "PVP" else None
        with ExitStack() as stack:
            root = Path(stack.enter_context(tempfile.TemporaryDirectory()))
            folder = os.open(root, os.O_DIRECTORY)
            stack.callback(os.close, folder)
            rd, wr = os.pipe()
            stack.callback(os.close, rd)
            stack.callback(os.close, wr)
            stop = threading.Event()
            receiver = scene_receiver.SceneReceiver(sample.lane, warcraftbuddy=binding)
            control = scene_receiver._Control(folder, sample.lane, rd, stop)
            path = root / control.name
            pin = os.open(path, os.O_CREAT | os.O_EXCL | os.O_RDWR, 0o600)
            stack.callback(os.close, pin)
            control._armed = pin, warsong._stamp(os.fstat(pin), permissions=0)
            receiver.active = SimpleNamespace(name=take, control=control, stop=stop)
            shots = [cli.BoundShot(i, 0, b"", control=path, version=(), until=sample.until,
                                   directory=root, identity=(), original=Mock(current=lambda now: True))
                     for i in (2, 3)]
            self.assertEqual([shot.intact(10) for shot in shots], [True, True])
            lost.side_effect = lambda error, *, audio_take: receiver.withdraw(audio_take, "loss")

            def stalled_read(*_):
                # Deliver loss before this read can return, with no
                # subsequent status sample and no outstanding receipt.
                self.assertIsNone(inputs.receipt)
                notify()
                self.assertTrue(stop.is_set())
                self.assertEqual([shot.intact(10) for shot in shots], [False, False])
                return None

            with patch.object(inputs.sound, "cut", side_effect=stalled_read):
                self.assertEqual(inputs.consume(sample, take, 1, 7, ()), (None, None))
            lost.assert_called_once()
            self.assertEqual(lost.call_args.kwargs, {"audio_take": take})
            with self.assertRaises(ValueError):
                inputs.watch(sample)
            receiver.active = SimpleNamespace(name="b"*32, control=Mock(), stop=threading.Event())
            receiver.withdraw(take, "delayed withdrawal")
            self.assertFalse(receiver.active.stop.is_set())
            receiver.active.control.invalidate.assert_not_called()

    def check_clearance(self, lane, alias):
        now = 10 * blocks.NS
        bounds = [now - 5000, now - 1000]
        health = dict(frames=2, rawCpuPixelTransfer=False, presentationSurface=False)
        video = dict(trackReady=True, viewport=dict(width=1280, height=720), recordFps=30)
        status = dict(phase="recording", kind="observed-scene-spectator-gpu", character=alias, audio={"mode": "none"},
                      source="filtered_scene", observationOnly=True, video=video, window="fixture",
                      privateEntry=dict(login="character_list", selection="confirmed"),
                      sceneThroughUtcNs=now, firstFrameUtcBoundsNs=bounds, lastFrameUtcBoundsNs=bounds,
                      firstCoveredSequence=2, lastCoveredSequence=2, coveredFrames=1, missedSlots=0,
                      lastCoveredSlot=1, launcherPid=1, rendererPid=2, observerPid=3, displayPid=4, focusPid=5)
        sample = blocks.Coverage(lane, "test", now, True, True, "owner-stop", status)
        with patch.object(blocks.time, "time_ns", return_value=now):
            for rejected in ({}, dict(preEncodeMask=gpu.SCENE_MASK), dict(gameUI="other"),
                             dict(gameUI=gpu.FULL_GAME_UI, error="lost"),
                             dict(gameUI=gpu.FULL_GAME_UI, preEncodeMask=gpu.SCENE_MASK)):
                video["captureHealth"] = health | rejected
                with self.assertRaises(ValueError):
                    blocks._checked(sample)
            video["captureHealth"] = health | dict(gameUI=gpu.FULL_GAME_UI)
            self.assertEqual(blocks._checked(sample)[0], lane)
            # Auxiliary observations may only follow this exact filtered
            # selection. World map zero is distinct from a missing map.
            pvp = lane == "PVP"
            session = "spc1-" + "a"*32 if pvp else "aw-12"
            view = blocks.View(1234, "3", session)
            bound = replace(sample, view=view, map_id={"WORLD": 0, "INSTANCE": 429, "PVP": 489}[lane],
                            west_verified=lane == "INSTANCE", bridge_pid=42 if pvp else None,
                            generation=sha256(session.encode()).hexdigest() if pvp else "owner")
            pin = blocks._checked(bound)
            self.check_observation_binding(bound)
            self.check_capture_during_delivery(bound)
            self.assertNotEqual(pin, blocks._checked(replace(bound, view=replace(view, port=1235))))
            for wrong in (False, 489.0, 529.0, 2597, 429 if lane != "INSTANCE" else 0):
                with self.assertRaises(ValueError):
                    blocks._checked(replace(bound, map_id=wrong))
            for map_id in ((489, 529, 30) if pvp else (bound.map_id,)):
                candidate = replace(bound, map_id=map_id)
                with self.subTest(map_id=map_id):
                    self.assertEqual(candidate.allows_panel(), not pvp or map_id == 489)
                    self.assertEqual(blocks._checked(candidate) == pin, map_id == bound.map_id)
                    self.check_audio_without_panel(candidate, alias)
            if lane == "INSTANCE":
                with self.assertRaises(ValueError):
                    blocks._checked(replace(bound, west_verified=False))
            if pvp:
                with self.assertRaises(ValueError):
                    blocks._checked(replace(bound, generation="other"))
            rows = [(i, 0, 0, now - blocks.BLOCK_NS + i * blocks.NS // blocks.FPS)
                    for i in range(blocks.PICTURES)]
            seal = json.loads(blocks._block(sample, "fixture", 0, 8, rows, b"media").manifest)
            self.assertEqual((seal["source"], seal["content"]), (lane, alias + " camera"))
            self.assertEqual(seal["gameUI"], "full-ui-720p-idr-v1")
            self.assertFalse({"preEncodeMask", "generation", "mapId"} & seal.keys())
            self.assertEqual((seal["audioSource"], seal["panel"]), ("muted", "none"))
            self.assertEqual(seal, json.loads(blocks._block(bound, "fixture", 0, 8, rows, b"media").manifest))
            with patch.dict(video["captureHealth"], preEncodeMask=gpu.SCENE_MASK):
                with self.assertRaises(ValueError):
                    blocks._block(sample, "fixture", 0, 8, rows, b"media")
            for lost in (dict(privateEntry={}), dict(observationOnly=False), dict(audio={"mode": "game"}),
                         dict(character="West" if alias == "World" else "World")):
                with patch.dict(status, lost), self.assertRaises(ValueError):
                    blocks._block(sample, "fixture", 0, 8, rows, b"media")
