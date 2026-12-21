"""Synthetic single-player handoff. No live services, CLI, GPU or publisher."""
import asyncio
from hashlib import sha256
import json
import os
from pathlib import Path
import signal
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import AsyncMock, patch

from spectator import warcraft_handoff as handoff
from spectator.spc1 import SourceLoss
from test_wsg_spc1 import FIRST, SECOND, Scene, batch, record


def query(*args):
    if args == ("ps",):
        return ("CHARACTER STATE LEVEL CLASS MAP RSS_KB\n"
                "Alpha in_world 80 mage 489 200\nBeta in_world 80 mage 489 200\n"
                "Other in_world 80 mage 529 200\nAway in_world 80 mage 30 200\n"
                "Dead in_world 80 rogue 489 200\n")
    op, name, method = args
    assert op == "ctl"
    key = name.lower()
    guid, zone = dict(alpha=(1, 489), beta=(2, 489), other=(3, 529), away=(4, 30), dead=(5, 489))[key]
    if method == "status":
        active = "no" if guid == 1 else "yes"
        return (f"guid={guid}\nstate=in_world\nmap={zone}\nhealth={int(guid != 5)}/9\n"
                f"attacking={active}\nmoving={active}\n")
    if method == "bg":
        return f"battleground type {handoff.BATTLEGROUNDS[zone]}: in progress, map {zone}, team\n"
    if method == "spectate":
        return "next_seq=41\n"
    raise AssertionError("unexpected operation")


class Selection(unittest.TestCase):
    def test_select_only_verified_map_and_skip_previous(self):
        self.assertEqual(handoff.choose(query, [489]), ("beta", 2, 489))
        self.assertEqual(handoff.choose(query, [489], 2), ("alpha", 1, 489))
        self.assertEqual(handoff.choose(query, [489, 529], 2), ("other", 3, 529))
        self.assertEqual(handoff.choose(query, [30]), ("away", 4, 30))
        self.assertIsNone(handoff.choose(query, [30], 4))
        self.assertIsNone(handoff.choose(lambda *a: "not in progress" if a[-1] == "bg" else query(*a), [489]))

    def test_rotation_requires_positive_loss(self):
        for change, eligible in [(batch(record(10)), True), (batch(record(9)), True),
                                 (batch(record(9, guid=43), seq=18), True),
                                 (batch(record(10, b"x")), False), (batch(record(11)), False)]:
            scene = Scene(42, 489)
            scene.apply(FIRST)
            scene.apply(SECOND)
            with self.assertRaises(ValueError) as err:
                scene.apply(change)
            self.assertEqual(isinstance(err.exception, SourceLoss), eligible)
            with self.assertRaises(ValueError):
                scene.snapshot()


class HandoffTest(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        env = patch.dict(os.environ, HOME=str(self.root), XDG_RUNTIME_DIR=str(self.root))
        env.start()
        self.addCleanup(env.stop)
        self.spec = SimpleNamespace(maps=[489], package="kit", shared_data="data", address="127.0.0.1")
        self.owner = handoff.Handoff(self.spec)
        self.owner.query = query
        for path in (self.owner.state, self.owner.bus, self.owner.host.assets, self.owner.output):
            path.mkdir(mode=0o700, parents=True)

    def final(self, watch, closed=True):
        folder = self.owner.state / sha256(watch.identity["sessionId"].encode()).hexdigest()
        work = folder / "PvP/take/view-pvp"
        work.mkdir(parents=True)
        receipt = work / "recording-status.json"
        receipt.write_text(json.dumps(dict(phase="failed", reason="child_exit", cleanup=dict(
            final_media=dict(action="withdrawn"), gpu_finalize=dict(outputClosed=closed)))))
        receipt.chmod(0o600)

    async def test_two_distinct_attempts_and_no_restart_on_stop(self):
        history = []

        async def take(watch, spec):
            history.append(watch)
            self.assertIs(self.owner.current, watch)
            watch.ready.set()
            if len(history) == 1:
                self.final(watch)
                watch.retire(SourceLoss("world cleared"))
            else:
                self.owner.stop()
            return 1

        with patch.object(handoff, "camera_once", take), self.assertRaisesRegex(RuntimeError, "owner stop"):
            await self.owner.run()
        self.assertEqual([w.scene.guid for w in history], [2, 1])
        self.assertNotEqual(history[0].identity["sessionId"], history[1].identity["sessionId"])
        self.assertNotEqual(history[0].directory, history[1].directory)
        self.assertFalse(history[1].loss)

    async def test_marker_even_if_removed_prevents_successor(self):
        async def take(watch, spec):
            watch.ready.set()
            self.final(watch)
            watch.retire(SourceLoss("world cleared"))
            marker = self.owner.state / "STOP"
            marker.touch()
            marker.unlink()
            return 1

        with patch.object(handoff, "camera_once", AsyncMock(side_effect=take)) as start:
            with self.assertRaisesRegex(RuntimeError, "owner stop"):
                await self.owner.run()
            start.assert_awaited_once()

    async def test_no_automatic_retry_on_stale_or_incomplete_withdrawal(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        watch.ready.set()
        watch.retire(SourceLoss("player lost"))
        self.final(watch, False)
        with self.assertRaises(RuntimeError):
            handoff.reconciled(watch, 1, self.owner.state)
        with self.assertRaises(RuntimeError):
            handoff.reconciled(watch, -signal.SIGTERM, self.owner.state)
        for stale in (self.owner.state / "active", self.owner.host.assets / "source.json"):
            stale.touch()
            with patch.object(handoff, "camera_once") as start:
                with self.assertRaisesRegex(RuntimeError, "occupied"):
                    await self.owner.run()
                start.assert_not_called()
            stale.unlink()

    async def test_stalled_child_cleanup_precedes_return(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        release, detached = asyncio.Event(), asyncio.Event()

        async def source():
            watch.ready.set()
            await watch.done.wait()
            detached.set()

        async def child():
            watch.retire(SourceLoss("world cleared"))
            await release.wait()
            return 1

        watch.run = source
        with patch.object(asyncio, "create_subprocess_exec", return_value=SimpleNamespace(wait=child)) as start:
            job = asyncio.create_task(handoff.camera_once(watch, self.spec))
            await detached.wait()
            self.assertFalse(job.done())
            release.set()
            self.assertEqual(await job, 1)
            self.assertIn("spectator.warcraft_camera", start.await_args.args)
            start.assert_awaited_once()
