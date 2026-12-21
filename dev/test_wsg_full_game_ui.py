"""Synthetic encoder receipts and owner clearance only. No display or GPU."""
from dataclasses import replace
from hashlib import sha256
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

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
            self.assertNotEqual(pin, blocks._checked(replace(bound, view=replace(view, port=1235))))
            for wrong in (False, 489.0, 529, 429 if lane != "INSTANCE" else 0):
                with self.assertRaises(ValueError):
                    blocks._checked(replace(bound, map_id=wrong))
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
