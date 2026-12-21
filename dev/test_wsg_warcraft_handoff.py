"""Synthetic single-player handoff. No live services, CLI, GPU or publisher."""
import asyncio
from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import signal
import socket
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import AsyncMock, Mock, patch

from spectator import warcraft_handoff as handoff
from spectator import scene_delivery as delivery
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
                f"attacking={active}\nmoving={active}\nbus_messages=9\nretries=0\nrss_kb=10\n")
    if method == "bg":
        return f"battleground type {handoff.BATTLEGROUNDS[zone]}: in progress, map {zone}, horde, 8 s elapsed\n"
    if method == "spectate":
        return "records=5\nbatches=2\nnext_seq=41\nnobody is watching\n"
    raise AssertionError("unexpected operation")


class Selection(unittest.TestCase):
    def test_select_only_verified_map_and_skip_previous(self):
        names = {99: "Stale"}
        self.assertEqual(handoff.choose(query, [489, 529, 30], names=names), ("beta", 2, 489))
        self.assertEqual(names, {1: "Alpha", 2: "Beta", 5: "Dead"})
        self.assertEqual(handoff.choose(query, [489], 2, names=names), ("alpha", 1, 489))
        self.assertEqual(names[2], "Beta")

        def ambiguous(*args):
            data = query(*args)
            if args == ("ctl", "Alpha", "status"):
                return data.replace("guid=1", "guid=2")
            if args == ("ctl", "Dead", "status"):
                return data.split("bus_messages")[0]
            return data

        self.assertEqual(handoff.choose(ambiguous, [489], names=names), ("beta", 2, 489))
        self.assertEqual(names, {})
        self.assertEqual(handoff.choose(query, [489, 529], 2), ("alpha", 1, 489))
        self.assertEqual(handoff.choose(query, [529, 30, 489], 2), ("other", 3, 529))
        self.assertEqual(handoff.choose(query, [30]), ("away", 4, 30))
        self.assertIsNone(handoff.choose(query, [30], 4))
        self.assertIsNone(handoff.choose(lambda *a: "not in progress" if a[-1] == "bg" else query(*a), [489]))

    def test_in_world_before_self_entity_is_ineligible(self):
        def entering(*args):
            reply = query(*args)
            if args == ("ctl", "Beta", "status"):
                return reply.replace("health=1/9\n", "")
            self.assertNotEqual(args, ("ctl", "Beta", "bg"))
            return reply

        self.assertEqual(handoff.choose(entering, [489]), ("alpha", 1, 489))
        self.assertIsNone(handoff.choose(entering, [489], 1))

    def test_rotation_requires_positive_loss(self):
        for change, eligible in [(batch(record(10)), True), (batch(record(9)), True),
                                 (batch(record(9, guid=43), seq=18), True),
                                 (batch(record(10, b"x")), False), (batch(record(11)), False),
                                 (batch(map_id=30), False), (batch(record(11), seq=18), False),
                                 (batch(record(10), record(11)), False)]:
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
        self.spec = SimpleNamespace(maps=[489], wb="wb", package="kit", shared_data="data",
                                    address="127.0.0.1")
        self.owner = handoff.Handoff(self.spec)
        self.owner.query = query
        for path in (self.owner.state, self.owner.bus, self.owner.host.assets, self.owner.output):
            path.mkdir(mode=0o700, parents=True)

    def final(self, watch, closed=True, children=None, **updates):
        folder = self.owner.state / sha256(watch.identity["sessionId"].encode()).hexdigest()
        work = folder / "PvP/take/view-pvp"
        work.mkdir(parents=True)
        receipt = work / "recording-status.json"
        cleanup = dict(final_media=dict(action="withdrawn"), gpu_finalize=dict(outputClosed=closed),
                       wineserver=dict(action="stop_owned_prefix", returncode=0),
                       private_watch=dict(action="already_exited", returncode=0),
                       renderer=dict(action="SIGTERM", returncode=-15),
                       observer=dict(action="SIGTERM", returncode=-15),
                       display=dict(action="SIGTERM", returncode=0))
        cleanup.update(children or {})
        receipt.write_text(json.dumps(dict(phase="stopped", reason="signal", signal="SIGTERM",
                                           signum=15, video={}, cleanup=cleanup) | updates))
        receipt.chmod(0o600)

    def peer(self, watch):
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
        self.addCleanup(sock.close)
        sock.bind(str(watch.target))
        watch.source = handoff.private_socket(watch.target)
        watch.peer_fd = os.pidfd_open(os.getpid())
        self.addCleanup(os.close, watch.peer_fd)

    async def test_malformed_peer_reply_is_not_a_switch(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        watch.subscribed = True
        status = query("ctl", "beta", "status").encode()
        bg = query("ctl", "beta", "bg").encode()
        for replies in [[b"guid=2\n"], [status.replace(b"in_world", b"unknown")],
                        [b"guid=2\nstate=in_world\nmap=48"], [b"guid=2\nstate=in_world\nmap=48\n"],
                        [status, b""], [status, bg[:-5]], [status, bg, b"unavailable"],
                        [status, bg, b"records=5\nbatches=2\nnext_seq=41\n"]]:
            watch.query = AsyncMock(side_effect=[(r, 41) for r in replies])
            with self.assertRaises(ValueError) as err:
                await watch.verify()
            self.assertNotIsInstance(err.exception, SourceLoss)
        watch.query = AsyncMock(side_effect=[(status, 41), (b"not queued for any battleground\n", 41)])
        with self.assertRaisesRegex(SourceLoss, "match ended"):
            await watch.verify()

    async def test_truncated_map_never_signals_a_ready_camera(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        watch.ready.set()
        watch.loss_fd = os.eventfd(0, os.EFD_NONBLOCK)
        self.addCleanup(os.close, watch.loss_fd)
        watch.query = AsyncMock(return_value=(b"guid=2\nstate=in_world\nmap=48", 41))
        with self.assertRaisesRegex(ValueError, "incomplete player status") as err:
            await watch.verify()
        watch.retire(err.exception)
        self.assertFalse(watch.loss)
        with self.assertRaises(BlockingIOError):
            os.eventfd_read(watch.loss_fd)

    async def test_exit_or_detach_on_the_original_socket(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        self.peer(watch)
        pin = os.open(watch.target, os.O_PATH)
        self.addCleanup(os.close, pin)

        async def check(read=query):
            await handoff.detached(watch, watch.peer_fd, pin, read)

        with self.assertRaisesRegex(RuntimeError, "not sent"):
            await check()
        watch.detach_sent = True
        await check()
        with self.assertRaises(ValueError):
            await check(lambda *args: "next_seq=1\n")
        with self.assertRaisesRegex(RuntimeError, "unverified"):
            await check(lambda *a: query(*a).replace("nobody is watching",
                        f"subscriber={watch.address} batches=3 lost=0"))
        watch.target.unlink()
        with self.assertRaises(FileNotFoundError):
            await check()
        with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as replacement:
            replacement.bind(str(watch.target))
            with self.assertRaisesRegex(RuntimeError, "replaced"):
                await check()
            watch.detach_sent = False
            with self.assertRaisesRegex(RuntimeError, "not sent"):
                await check()

    async def test_two_distinct_attempts_and_no_restart_on_stop(self):
        history = []

        async def take(watch, spec):
            history.append(watch)
            self.assertIs(self.owner.current, watch)
            self.assertEqual(watch.scene.names[watch.scene.guid].lower(), watch.target.stem)
            watch.ready.set()
            if len(history) == 1:
                self.final(watch)
                watch.retire(SourceLoss("world cleared"))
            else:
                self.owner.stop()
            return 0

        with patch.object(handoff, "camera_once", take), self.assertRaisesRegex(RuntimeError, "owner stop"):
            await self.owner.run()
        self.assertEqual([w.scene.guid for w in history], [2, 1])
        self.assertNotEqual(history[0].identity["sessionId"], history[1].identity["sessionId"])
        self.assertNotEqual(history[0].directory, history[1].directory)
        self.assertFalse(history[1].loss)

    async def test_empty_match_after_clear_recovers_without_an_owner_signal(self):
        history, delays = [], []
        wait_for = asyncio.wait_for

        def roster(*args):
            if args == ("ps",) and history and len(delays) < 6:
                # Even if the old player returns first, a successor must differ.
                rows = query(*args).splitlines()
                return rows[0] if not delays else "\n".join((rows[0], rows[2]))
            return query(*args)

        async def expire(event, seconds):
            self.assertIsNone(self.owner.current)
            self.assertFalse(self.owner.next_player.is_set())
            delays.append(seconds)
            return await wait_for(event, 0)

        async def take(watch, spec):
            history.append(watch)
            watch.ready.set()
            if len(history) == 1:
                self.final(watch)
                watch.retire(SourceLoss("world cleared"))
            else:
                self.owner.stop()
            return 0

        self.owner.query = roster
        with patch.object(handoff, "camera_once", take), patch.object(asyncio, "wait_for", expire), \
                self.assertRaisesRegex(RuntimeError, "owner stop"):
            await self.owner.run()
        self.assertEqual(delays, [2, 4, 8, 16, 30, 30])
        self.assertEqual([w.scene.guid for w in history], [2, 1])
        self.assertNotEqual(history[0].identity["sessionId"], history[1].identity["sessionId"])

    async def test_owner_stop_while_waiting_between_matches_prevents_reselection(self):
        wait = self.owner.next_player.wait

        async def stopped():
            self.owner.stop()
            await wait()

        async def take(watch, spec):
            watch.ready.set()
            self.final(watch)
            watch.retire(SourceLoss("world cleared"))
            self.owner.query = lambda *a: query("ps").splitlines()[0]
            return 0

        with patch.object(handoff, "camera_once", AsyncMock(side_effect=take)) as start, \
                patch.object(self.owner.next_player, "wait", stopped):
            await self.owner.run()
        start.assert_awaited_once()
        self.assertTrue(self.owner.stopped)

    async def test_empty_startup_still_needs_an_owner_signal(self):
        self.owner.query = lambda *a: query("ps").splitlines()[0]
        with patch.object(handoff, "camera_once") as start, \
                patch.object(asyncio, "wait_for", side_effect=AssertionError("unexpected rescan")), \
                patch.object(self.owner.next_player, "wait", AsyncMock(side_effect=self.owner.stop)):
            await self.owner.run()
        start.assert_not_called()

    async def test_cycle_again_on_actual_scene_boundaries(self):
        self.spec.maps = [489, 529, 30]
        seen = []

        async def take(watch, spec):
            seen.append(watch.scene.map_id)
            watch.ready.set()
            if len(seen) == 4:
                self.owner.stop()
            else:
                self.final(watch)
                watch.retire(SourceLoss("world cleared"))
            return 0

        with patch.object(handoff, "camera_once", take), \
                patch.dict(handoff.camera.MAPS, {529: "Arathi Basin", 30: "Alterac Valley"}), \
                patch.object(handoff.cli, "EXTENDED_PVP_MAPS", (529, 30), create=True), \
                self.assertRaisesRegex(RuntimeError, "owner stop"):
            await self.owner.run()
        self.assertEqual(seen, [489, 529, 30, 489])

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
            handoff.reconciled(watch, 0, self.owner.state)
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

    async def test_failure_and_loss_together_do_not_restart(self):
        async def take(watch, spec):
            self.final(watch, phase="failed", reason="child_exit",
                       child="renderer", returncode=1, exitedChildren={"renderer": 1})
            watch.ready.set()
            watch.retire(SourceLoss("world cleared"))
            return 0

        with patch.object(handoff, "camera_once", AsyncMock(side_effect=take)) as start:
            with self.assertRaisesRegex(RuntimeError, "unreconciled"):
                await self.owner.run()
            start.assert_awaited_once()

    async def test_late_child_crash_without_top_level_error_is_terminal(self):
        async def take(watch, spec):
            self.final(watch, children={"display": dict(action="already_exited", returncode=-11)})
            watch.ready.set()
            watch.retire(SourceLoss("world cleared"))
            return 0

        with patch.object(handoff, "camera_once", AsyncMock(side_effect=take)) as start:
            with self.assertRaisesRegex(RuntimeError, "unreconciled"):
                await self.owner.run()
            start.assert_awaited_once()
        self.assertFalse(handoff._children_closed({"gpu_finalize": {"outputClosed": True},
                                                   "final_media": {"action": "withdrawn"}}))

    async def test_early_observer_exit_is_still_terminal_after_clear(self):
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        watch.ready.set()
        watch.retire(SourceLoss("world cleared"))
        self.final(watch, children={"observer": dict(action="already_exited", returncode=1)})
        with self.assertRaisesRegex(RuntimeError, "unreconciled"):
            handoff.reconciled(watch, 0, self.owner.state)

    async def test_coincident_recorder_exit_is_not_source_withdrawal(self):
        source = os.eventfd(1, os.EFD_NONBLOCK)
        self.addCleanup(os.close, source)
        child = os.eventfd(0, os.EFD_NONBLOCK)
        self.addCleanup(os.close, child)
        with self.assertRaises(delivery.SourceWithdrawn):
            delivery._source_event(source, [child])
        os.eventfd_write(child, 1)
        with self.assertRaisesRegex(ValueError, "recorder ended"):
            delivery._source_event(source, [child])

    async def test_camera_generation_hold_during_cleanup_is_terminal(self):
        async def take(watch, spec):
            directory = self.owner.state / sha256(watch.identity["sessionId"].encode()).hexdigest() / "PvP"
            self.final(watch)
            stops = [directory / "WITHDRAWN", *handoff.warsong._stops(directory / "take")]
            watch.ready.set()
            for marker in (stops[0], directory / "take" / "STOP_RECORDING"):
                with ExitStack() as stack:
                    stop = stack.enter_context(handoff.warsong._termination())
                    stack.enter_context(stop.watch(stops, Mock()))
                    watch.retire(SourceLoss("world cleared"))
                    marker.touch()
                    marker.unlink()
                with self.assertRaisesRegex(RuntimeError, "camera stopped"):
                    handoff.camera._handoff_clear(stop, stops)
            return 1

        with patch.object(handoff, "camera_once", AsyncMock(side_effect=take)) as start:
            with self.assertRaisesRegex(RuntimeError, "camera ended"):
                await self.owner.run()
            start.assert_awaited_once()

    async def test_stalled_child_cleanup_precedes_return(self):
        self.spec.scene_audio = True
        watch = handoff.Watch(self.owner.bus / "beta.sock", 2, 489, self.root / "receiver")
        self.peer(watch)
        release, detached = asyncio.Event(), asyncio.Event()
        checking, complete = asyncio.Event(), asyncio.Event()
        accepted = asyncio.Queue()
        serve, verify = watch.serve, handoff.detached
        reads = []

        async def tracked(reader, writer):
            accepted.put_nowait(writer)
            await serve(reader, writer)

        async def connect():
            reader, writer = await asyncio.open_connection(*address)
            self.addCleanup(writer.close)
            reads.append((reader, await accepted.get()))

        async def stalled_verify(*args):
            checking.set()
            await complete.wait()
            await verify(*args)

        async def source():
            nonlocal address
            address = watch.camera_server.sockets[0].getsockname()
            watch.host = "%s:%s" % address
            await watch.camera_server.start_serving()
            watch.ready.set()
            await watch.done.wait()
            watch.detach_sent = True
            detached.set()

        async def child():
            await connect()
            watch.retire(SourceLoss("world cleared"))
            self.assertEqual(os.eventfd_read(watch.loss_fd), 1)
            await release.wait()
            return 0

        address = None
        watch.run, watch.serve = source, tracked
        with patch.object(asyncio, "create_subprocess_exec", return_value=SimpleNamespace(wait=child)) as start, \
                patch.object(handoff, "detached", side_effect=stalled_verify), \
                patch.object(handoff, "roster_query", side_effect=lambda wb, bus, *args: query(*args)):
            job = asyncio.create_task(handoff.camera_once(watch, self.spec))
            await detached.wait()
            await connect()
            self.assertFalse(job.done())
            self.assertTrue(all(not writer.is_closing() for _, writer in reads))
            release.set()
            await checking.wait()
            try:
                self.assertFalse(job.done())
                self.assertIsNone(watch.camera_server)
                self.assertFalse(watch.connections)
                for reader, writer in reads:
                    self.assertTrue(writer.is_closing())
                    self.assertEqual(await reader.read(), b"")
                with self.assertRaises(ConnectionRefusedError):
                    await asyncio.open_connection(*address)
            finally:
                complete.set()
            self.assertEqual(await job, 0)
            self.assertEqual(start.await_args.kwargs["pass_fds"], (watch.loss_fd,))
            self.assertIn("spectator.warcraft_camera", start.await_args.args)
            self.assertIn("--scene-audio", start.await_args.args)
            start.assert_awaited_once()
