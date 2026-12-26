"""Synthetic spectator protocol cases. No client, media, publisher or game data."""
import asyncio
from contextlib import AsyncExitStack, ExitStack
import json
import os
from pathlib import Path
import socket
import struct
import tempfile
import unittest

from spectator.spc1 import (BATCH, BATTLEGROUNDS, CAST, COMBAT, COMBAT_AGE_MS,
                            COMBAT_LIMIT, COUNT, ENTITY, FIELD, MOVE, RECORD,
                            VALUES, VISPACKET, VISUAL_AGE_MS, VISUAL_LIMIT, Scene)
from spectator.spc1_input import BUS, DESCRIBE, SNAPSHOT, Watch


def record(kind, body=b"", guid=42):
    return RECORD.pack(kind, 0, RECORD.size + len(body), 1234, guid) + body


def batch(*records, seq=17, snapshot=False, guid=42, map_id=489):
    return BATCH.pack(b"SPC1", 1, snapshot, seq, map_id, guid, 1234, 5678) + b"".join(records)


def avatar(guid):
    fields = [(0x17, 0x010501), (0x18, 300), (0x20, 310), (0x36, 60),
              (0x11B, 89), (0x99, 0x03020100), (0x492, 987654321)]
    return record(3, ENTITY.pack(4, 1, 0, len(fields), 0, 0, 2, 4, 6, 1, 7, 2, 0, 0, 0)
                  + b"".join(FIELD.pack(*item) for item in fields), guid)


BEGIN = record(1, COUNT.pack(2))
END = record(2, COUNT.pack(2))
FIRST = batch(BEGIN, avatar(42), snapshot=True)
SECOND = batch(avatar(43), END, snapshot=True)
STEP = record(4, MOVE.pack(0, 10, 5, 8, 2, 0))


NAMES = {42: "Alpha", 43: "Beta"}


class SpectatorScene(unittest.TestCase):
    def test_no_alias_placeholder_or_unnamed_player_reaches_the_viewer(self):
        for label in ("Unknown", "unknown", "A", "not a name", "Thirteenchars", "?", ""):
            scene = Scene(42, 489, names={42: label, 43: "Beta"})
            scene.apply(FIRST)
            scene.apply(SECOND)
            with self.assertRaises(ValueError):
                scene.snapshot()
        scene = Scene(42, 489, names={42: "Alpha"})
        scene.apply(FIRST)
        scene.apply(SECOND)
        self.assertEqual(scene.unnamed(), [43])
        view = scene.snapshot()
        self.assertEqual(view["self"]["characterName"], "Alpha")
        self.assertEqual(view["nearbyPlayers"], [])
        scene.learn({43: "Unknown"})
        self.assertEqual(scene.snapshot()["nearbyPlayers"], [])
        scene.learn({43: "Beta"})
        self.assertEqual(scene.unnamed(), [])
        self.assertEqual([p["characterName"] for p in scene.snapshot()["nearbyPlayers"]], ["Beta"])

    def test_a_dungeon_map_is_a_valid_selection(self):
        scene = Scene(42, 43, names=NAMES)
        scene.apply(batch(BEGIN, avatar(42), avatar(43), END, snapshot=True, map_id=43))
        self.assertEqual(scene.snapshot()["self"]["mapId"], 43)

    def test_split_snapshot_and_live_projection(self):
        roster = {42: "Alpha", 43: "Beta", 44: "Hidden"}
        scene = Scene(42, 489, names=roster)
        roster.clear()
        scene.apply(FIRST)
        with self.assertRaises(ValueError):
            scene.snapshot()
        scene.apply(SECOND)
        view = scene.snapshot()
        self.assertNotIn("987654321", json.dumps(view))
        self.assertEqual(view["self"]["guid"], "42")
        self.assertEqual(view["self"]["characterName"], "Alpha")
        self.assertEqual(view["nearbyPlayers"][0]["characterName"], "Beta")
        self.assertNotIn("Hidden", json.dumps(view))
        self.assertEqual(view["self"]["raceId"], 1)
        self.assertEqual(view["self"]["classId"], 5)
        self.assertEqual(view["nearbyPlayers"][0]["appearance"]["gender"], 1)
        self.assertEqual(view["self"]["appearance"]["visibleItems"][0]["entryId"], 89)
        scene.apply(batch(STEP, record(5, VALUES.pack(2, 0) + FIELD.pack(0x18, 0)
                                       + FIELD.pack(0x11B, 0)), record(9, guid=43)))
        view = scene.snapshot()
        self.assertEqual(view["self"]["x"], 10)
        self.assertEqual(view["self"]["health"], 0)
        self.assertEqual(view["self"]["appearance"]["visibleItems"][0]["entryId"], 0)
        self.assertFalse(view["nearbyPlayers"])
        self.assertNotIn("Beta", json.dumps(view))

    def test_combat_keeps_identity_time_and_target_in_order(self):
        def at(ms, kind, body, guid):
            return RECORD.pack(kind, 0, RECORD.size + len(body), ms, guid) + body

        scene = Scene(42, 489, names=NAMES)
        scene.apply(FIRST)
        scene.apply(SECOND)
        self.assertEqual(scene.snapshot()["self"]["combat"], dict(nextSequence=0, events=[]))
        scene.apply(batch(at(2000, 7, CAST.pack(0, 9, 0, 133, 1500), 42),
                          at(3500, 7, CAST.pack(1, 9, 0, 133, 0), 42),
                          at(3500, 8, COMBAT.pack(1, 43, 133, 70, 5), 42),
                          at(3600, 8, COMBAT.pack(0, 42, 0, 12, 0), 43),
                          at(3700, 7, CAST.pack(2, 4, 0, 116, 0), 43),
                          # Neither party of these is in the observed scene.
                          at(3700, 7, CAST.pack(0, 1, 0, 5, 0), 99),
                          at(3700, 8, COMBAT.pack(0, 99, 0, 12, 0), 43)))
        feed = scene.snapshot()["self"]["combat"]
        self.assertEqual(feed, dict(nextSequence=5, events=[
            dict(sequence=1, atMs=2000, source="42", kind="start", spell=133, castId=9, castTimeMs=1500),
            dict(sequence=2, atMs=3500, source="42", kind="go", spell=133, castId=9, castTimeMs=0),
            dict(sequence=3, atMs=3500, source="42", target="43", kind="hit", spell=133, amount=70, over=5),
            dict(sequence=4, atMs=3600, source="43", target="42", kind="melee", spell=0, amount=12, over=0),
            dict(sequence=5, atMs=3700, source="43", kind="fail", spell=116, castId=4, castTimeMs=0)]))
        # A second reader sees the same history. Scene keys stay unchanged.
        self.assertEqual(scene.snapshot()["self"]["combat"], feed)
        self.assertEqual(set(scene.snapshot()), {"self", "nearbyPlayers", "nearbyCreatures"})

        late = 3700 + COMBAT_AGE_MS + 1
        swing = at(late, 8, COMBAT.pack(0, 43, 0, 1, 0), 42)
        scene.apply(batch(*[swing] * (COMBAT_LIMIT + 1), seq=18))
        feed = scene.snapshot()["self"]["combat"]
        self.assertEqual((len(feed["events"]), feed["nextSequence"]), (COMBAT_LIMIT, COMBAT_LIMIT + 6))
        self.assertEqual(feed["events"][0]["sequence"], 7)

    def test_channel_fields_are_visible_and_malformed_combat_is_terminal(self):
        scene = Scene(42, 489, names=NAMES)
        scene.apply(FIRST)
        scene.apply(SECOND)
        channel = b"".join(FIELD.pack(*f) for f in ((0x14, 42), (0x15, 0), (0x16, 15407)))
        scene.apply(batch(record(5, VALUES.pack(3, 0) + channel, 43)))
        unit = scene.snapshot()["nearbyPlayers"][0]
        self.assertEqual((unit["channelSpellId"], unit["channelObjectGuid"]), (15407, "42"))
        for bad in (record(7, CAST.pack(3, 0, 0, 1, 0)), record(7, b"x" * 13),
                    record(8, COMBAT.pack(3, 43, 0, 1, 0)), record(8)):
            scene = Scene(42, 489, names=NAMES)
            scene.apply(FIRST)
            scene.apply(SECOND)
            with self.assertRaises(ValueError):
                scene.apply(batch(bad))
            with self.assertRaises(ValueError):
                scene.snapshot()

    def test_visual_packets_are_forwarded_unattributed_and_bounded(self):
        def at(ms, kind, body, guid):
            return RECORD.pack(kind, 0, RECORD.size + len(body), ms, guid) + body

        scene = Scene(42, 489)
        scene.apply(FIRST)
        scene.apply(SECOND)
        self.assertEqual(scene.snapshot()["self"]["visualPackets"], dict(nextSequence=0, events=[]))
        # The producer records visual packets with actor 0; the packet body
        # alone names the actors. Forward the exact bytes, hex-encoded.
        scene.apply(batch(at(2000, 11, VISPACKET.pack(0x2F, 0) + bytes(range(8)), 0)))
        feed = scene.snapshot()["self"]["visualPackets"]
        self.assertEqual(feed, dict(nextSequence=1, events=[
            dict(sequence=1, atMs=2000, opcode=0x2F, packet=bytes(range(8)).hex())]))
        # Packet records never pollute the combat feed.
        self.assertEqual(scene.snapshot()["self"]["combat"], dict(nextSequence=0, events=[]))
        # An opcode the viewer has never seen stays a forwarded record.
        scene.apply(batch(at(2000, 11, VISPACKET.pack(0x9999, 0) + b"\x01", 0), seq=18))
        feed = scene.snapshot()["self"]["visualPackets"]
        self.assertEqual((feed["nextSequence"], feed["events"][1]["opcode"]), (2, 0x9999))
        # Bounded by count and age, like combat.
        late = 2000 + VISUAL_AGE_MS + 1
        packet = at(late, 11, VISPACKET.pack(1, 0) + b"\x00", 0)
        scene.apply(batch(*[packet] * (VISUAL_LIMIT + 1), seq=19))
        feed = scene.snapshot()["self"]["visualPackets"]
        self.assertEqual((len(feed["events"]), feed["nextSequence"]), (VISUAL_LIMIT, VISUAL_LIMIT + 3))
        self.assertEqual(feed["events"][0]["sequence"], 4)

    def test_malformed_visual_packet_is_terminal(self):
        for bad in (record(11, b"ab", guid=0),                 # no opcode header
                    record(11, VISPACKET.pack(1, 7) + b"\x00", guid=0)):  # reserved set
            scene = Scene(42, 489)
            scene.apply(FIRST)
            scene.apply(SECOND)
            with self.assertRaises(ValueError):
                scene.apply(batch(bad))
            with self.assertRaises(ValueError):
                scene.snapshot()

    def test_melee_stance_slots_are_not_spells(self):
        def at(ms, kind, body, guid):
            return RECORD.pack(kind, 0, RECORD.size + len(body), ms, guid) + body

        scene = Scene(42, 489)
        scene.apply(FIRST)
        scene.apply(SECOND)
        # Reserved slots: (kind 0, spell 1) starts a stance, (kind 2, spell 0)
        # stops one. The victim rides in the cast-time field, low 32 bits only.
        scene.apply(batch(at(2000, 7, CAST.pack(0, 0, 0, 1, 43), 42),
                          at(2500, 7, CAST.pack(2, 0, 0, 0, 0), 42)))
        feed = scene.snapshot()["self"]["combat"]
        self.assertEqual(feed, dict(nextSequence=2, events=[
            dict(sequence=1, atMs=2000, source="42", target="43", kind="attack_start"),
            dict(sequence=2, atMs=2500, source="42", kind="attack_stop")]))
        # An unmatched victim low bits attribute nothing rather than guessing.
        scene.apply(batch(at(3000, 7, CAST.pack(0, 0, 0, 1, 999), 43), seq=18))
        # A second unit sharing the low 32 bits makes attribution ambiguous.
        scene.apply(batch(avatar(43 + (1 << 32)), seq=19))
        scene.apply(batch(at(4000, 7, CAST.pack(0, 0, 0, 1, 43), 42), seq=20))
        feed = scene.snapshot()["self"]["combat"]
        self.assertEqual(feed["events"][2:], [
            dict(sequence=3, atMs=3000, source="43", kind="attack_start"),
            dict(sequence=4, atMs=4000, source="42", kind="attack_start")])
        # An unseen attacker stays unreported, like every other event.
        scene.apply(batch(at(5000, 7, CAST.pack(0, 0, 0, 1, 42), 99), seq=21))
        self.assertEqual(scene.snapshot()["self"]["combat"]["nextSequence"], 4)
        # Spell ids 0/1 outside the exact contract pairings stay ordinary casts.
        scene.apply(batch(at(6000, 7, CAST.pack(1, 9, 0, 1, 0), 42),
                          at(6100, 7, CAST.pack(0, 9, 0, 0, 1500), 42),
                          at(6200, 7, CAST.pack(2, 9, 0, 1, 0), 42), seq=22))
        events = scene.snapshot()["self"]["combat"]["events"]
        self.assertEqual([(e["kind"], e["spell"]) for e in events[-3:]],
                         [("go", 1), ("start", 0), ("fail", 1)])

    def test_arathi_is_a_separate_binding(self):
        scene = Scene(42, 529, names={42: "Alpha", 43: "not a name"})
        scene.apply(batch(BEGIN, avatar(42), avatar(43), END, snapshot=True, map_id=529))
        self.assertEqual(scene.snapshot()["self"]["mapId"], 529)
        self.assertEqual(scene.snapshot()["nearbyPlayers"], [])
        with self.assertRaises(ValueError):
            scene.apply(batch(STEP))

    def test_alterac_split_full_field_of_view_still_has_one_observer(self):
        self.assertEqual(BATTLEGROUNDS, {30: 1, 489: 2, 529: 3})
        scene = Scene(42, 30, names={i: "P" + chr(97 + i // 26) + chr(97 + i % 26) for i in range(1, 81)})
        scene.apply(batch(record(1, COUNT.pack(80)), *(avatar(i) for i in range(1, 41)),
                          map_id=30, snapshot=True))
        with self.assertRaises(ValueError):
            scene.snapshot()
        scene.apply(batch(*(avatar(i) for i in range(41, 81)), record(2, COUNT.pack(80)),
                          map_id=30, snapshot=True))
        scene.apply(batch(STEP, map_id=30))
        view = scene.snapshot()
        self.assertEqual((view["self"]["guid"], view["self"]["mapId"], view["self"]["x"]),
                         ("42", 30, 10))
        self.assertEqual(len(view["nearbyPlayers"]), 79)
        self.assertLess(len(json.dumps(view)), 1 << 20)
        with self.assertRaises(ValueError):
            scene.apply(batch(STEP, seq=18, map_id=529))
        with self.assertRaises(ValueError):
            scene.snapshot()

    def test_discontinuity_is_terminal(self):
        for bad in [batch(STEP, seq=18), batch(STEP, guid=43), batch(STEP, map_id=529),
                    batch(record(10), STEP), batch(record(9)), FIRST, batch(STEP)[:-1],
                    batch(record(5, VALUES.pack(1, 0))), batch(record(80))]:
            scene = Scene(42, 489, names=NAMES)
            scene.apply(FIRST)
            scene.apply(SECOND)
            with self.assertRaises((ValueError, struct.error)):
                scene.apply(bad)
            with self.assertRaises(ValueError):
                scene.snapshot()
            with self.assertRaises(ValueError):
                scene.apply(FIRST)

    def test_incomplete_or_duplicate_snapshot(self):
        for bad in [batch(END, snapshot=True), batch(avatar(42), END, snapshot=True),
                    batch(avatar(43), END, seq=18, snapshot=True), batch(STEP)]:
            scene = Scene(42, 489, names=NAMES)
            scene.apply(FIRST)
            with self.assertRaises(ValueError):
                scene.apply(bad)


class InputFixture(unittest.IsolatedAsyncioTestCase):
    supervised = False

    async def asyncSetUp(self):
        temp = tempfile.TemporaryDirectory(dir="/tmp")
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.peer = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
        self.addCleanup(self.peer.close)
        self.peer.bind(str(root / "unit.sock"))
        self.peer.setblocking(False)
        self.watch = Watch(root / "unit.sock", 42, 489, root / "take")
        self.commands = []
        self.detached = asyncio.Event()
        self.lost = 0
        self.stalled = None
        loop = asyncio.get_running_loop()
        loop.add_reader(self.peer, self.respond)
        self.addCleanup(loop.remove_reader, self.peer)
        if self.supervised:
            self.handled = asyncio.Queue()
            serve = self.watch.serve

            async def observed(reader, writer):
                await serve(reader, writer)
                self.handled.put_nowait(writer)

            self.watch.serve = observed
            self.camera = AsyncExitStack()
            self.addAsyncCleanup(self.camera.aclose)
            await self.camera.enter_async_context(self.watch.camera_listener())
            self.watch.loss_fd = os.eventfd(0, os.EFD_NONBLOCK)
            self.addCleanup(os.close, self.watch.loss_fd)
        self.run_task = asyncio.create_task(self.watch.run())
        self.addAsyncCleanup(self.finish)
        ready = asyncio.create_task(self.watch.ready.wait())
        completed, _ = await asyncio.wait((ready, self.run_task), return_when=asyncio.FIRST_COMPLETED)
        if self.run_task in completed:
            ready.cancel()
            await self.run_task
            self.fail("ended before binding")
        self.row = json.loads(self.watch.binding.read_text())

    async def finish(self):
        self.watch.retire("fixture closed")
        await self.run_task

    def respond(self):
        data, addr = self.peer.recvfrom(60000)
        magic, kind, flags, serial, guid = BUS.unpack_from(data)
        command = data[BUS.size:]
        self.commands.append(command)
        if command.startswith(b"spectate off "):
            self.detached.set()
            return
        if command.startswith(b"spectate on "):
            for part in (FIRST, SECOND):
                self.peer.sendto(BUS.pack(b"WBB1", 48, 0, 0, 42) + part, addr)
            body = b"subscribed\n"
        elif command == b"status":
            if self.stalled is not None:
                self.stalled.set()
                return
            body = b"state=in_world\nguid=42\nmap=489\nbus_messages=9\nretries=0\nrss_kb=10\n"
        elif command == b"bg":
            body = b"battleground type 2: in progress, map 489, alliance, 8 s elapsed\n"
        elif command == b"names":
            body = b"42 Alpha\n43 Beta\n44 ?\n"
        elif command == b"bg states":
            body = b"3 world states\n  1581 = 2\n  1601 = 3\n"
        elif command == b"spectate":
            body = (f"records=2\nbatches=2\nnext_seq=17\n"
                    f"subscriber={addr} batches=2 lost={self.lost}\n").encode()
        else:
            body = b"unexpected"
        self.peer.sendto(BUS.pack(b"WBB1", 2, 0, serial, 42) + body, addr)

    async def open_request(self, method, params=None, extra=b""):
        r, w = await asyncio.open_connection("127.0.0.1", self.row["port"])
        body = json.dumps(dict(jsonrpc="2.0", id=1, method=method, params=params or {})).encode()
        w.write(f"POST /rpc HTTP/1.1\r\nHost: {self.watch.host}\r\nContent-Type: application/json\r\n"
                f"Content-Length: {len(body)}\r\n".encode() + extra + b"\r\n" + body)
        return r, w

    async def rpc(self, method, params=None, extra=b""):
        r, w = await self.open_request(method, params, extra)
        result = await r.read()
        w.close()
        await w.wait_closed()
        return result


class LocalInput(InputFixture):
    async def test_only_selected_scene_and_two_methods(self):
        self.assertEqual(self.watch.binding.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.row["source"], "WarcraftBuddy")
        self.assertEqual(self.row["mapId"], 489)
        for method in (DESCRIBE, SNAPSHOT):
            reply = json.loads((await self.rpc(method)).split(b"\r\n\r\n")[1])["result"]
            if method == DESCRIBE:
                self.assertTrue(reply["observationOnly"])
                self.assertEqual(reply["pid"], os.getpid())
                self.assertNotIn("pid", self.row)
                self.assertEqual(reply["sessionId"], self.row["sessionId"])
            else:
                self.assertEqual(reply["self"]["guid"], self.row["characterGuid"])
                self.assertEqual(reply["self"]["worldStates"], {"1581": 2, "1601": 3})
        commands = list(self.commands)
        for raw in (await self.rpc("other"), await self.rpc(DESCRIBE, {"name": "x"}),
                    await self.rpc(SNAPSHOT, extra=b"Origin: null\r\n")):
            self.assertIn(b"403", raw)
        self.assertEqual(self.commands, commands)

    async def test_lost_last_batch_revokes_binding(self):
        self.lost = 1
        self.assertNotIn(b"200 OK", await self.rpc(SNAPSHOT))
        await self.run_task
        self.assertFalse(self.watch.binding.exists())

    async def test_camera_reads_real_binding_and_withdraws_during_silent_peer(self):
        from spectator import warcraft_camera as camera

        # Exercise both sides of the actual loopback connection. Only the
        # WarcraftBuddy datagram peer is synthetic. No recorder is launched.
        binding = camera.binding(self.watch.binding.read_bytes())
        with ExitStack() as stack:
            loss = camera._Loss(stack)
            start = len(self.commands)
            pid = await asyncio.to_thread(camera._describe, binding, loss)
            self.assertEqual(pid, os.getpid())
            await asyncio.to_thread(camera._verify, binding, pid, loss)
            checks = [b"status", b"bg", b"spectate"]
            self.assertEqual(self.commands[start:], checks * 2 + [b"bg states"] + checks)

            self.stalled = asyncio.Event()
            read = asyncio.create_task(asyncio.to_thread(camera._verify, binding, pid, loss))
            held = asyncio.create_task(self.stalled.wait())
            done, _ = await asyncio.wait((read, held), return_when=asyncio.FIRST_COMPLETED)
            if read in done:
                held.cancel()
                await read
                self.fail("camera accepted a snapshot without a peer reply")
            loss.withdraw()
            with self.assertRaisesRegex(RuntimeError, "observer read withdrawn"):
                await read
        await self.run_task
        self.assertFalse(self.watch.binding.exists())
        self.assertFalse(self.watch.address.exists())
        self.assertTrue(self.watch.scene.ended)

    async def test_viewer_leaves_during_unanswered_peer_query(self):
        self.stalled = asyncio.Event()
        _, writer = await self.open_request(SNAPSHOT)
        await self.stalled.wait()
        self.assertTrue(self.watch.binding.exists())
        writer.close()
        await writer.wait_closed()
        await self.run_task
        self.assertFalse(self.watch.binding.exists())
        self.assertFalse(self.watch.address.exists())
        self.assertTrue(self.watch.scene.ended)

    async def test_clear_without_another_viewer_request(self):
        self.peer.sendto(BUS.pack(b"WBB1", 48, 0, 0, 42) + batch(record(10)), str(self.watch.address))
        await self.run_task
        self.assertFalse(self.watch.binding.exists())
        self.assertFalse(self.watch.address.exists())


class SupervisedInput(InputFixture):
    supervised = True

    async def test_clear_detaches_before_pending_and_next_read_close(self):
        self.stalled = asyncio.Event()
        waiting, writer = await self.open_request(SNAPSHOT)
        self.addCleanup(writer.close)
        await self.stalled.wait()
        self.peer.sendto(BUS.pack(b"WBB1", 48, 0, 0, 42) + batch(record(10)), str(self.watch.address))
        await self.run_task
        await self.detached.wait()
        self.assertEqual(os.eventfd_read(self.watch.loss_fd), 1)
        self.assertFalse(self.watch.binding.exists())
        self.assertFalse(self.watch.address.exists())
        self.assertTrue(self.watch.scene.ended)
        self.assertEqual(sum(c.startswith(b"spectate off ") for c in self.commands), 1)
        before = list(self.commands)

        # The recorder has yet to reap its observer. Its next read must not
        # get connection refused, EOF, or any stale state in this interval.
        late, other = await self.open_request(DESCRIBE)
        self.addCleanup(other.close)
        await other.drain()
        handled = {await self.handled.get(), await self.handled.get()}
        self.assertEqual(len(handled), 2)
        self.assertEqual(self.watch.connections, handled)
        self.assertTrue(all(not w.is_closing() for w in self.watch.connections))
        self.assertFalse(waiting.at_eof() or late.at_eof())
        self.assertEqual(self.commands, before)
        await self.camera.aclose()
        self.assertFalse(self.watch.connections)
        for reader in (waiting, late):
            try:
                self.assertEqual(await reader.read(), b"")
            except ConnectionResetError:
                pass  # An unread late request may reset at camera shutdown.
        self.assertEqual(self.commands, before)
        with self.assertRaises(ConnectionRefusedError):
            await asyncio.open_connection("127.0.0.1", self.row["port"])

    async def test_owner_stop_never_waits_for_camera_exit(self):
        self.stalled = asyncio.Event()
        pending, writer = await self.open_request(SNAPSHOT)
        self.addCleanup(writer.close)
        await self.stalled.wait()
        self.watch.retire("owner stop")
        await self.run_task
        self.assertEqual(await pending.read(), b"")
        self.assertFalse(self.watch.loss)
        self.assertFalse(self.watch.connections)
        with self.assertRaises(BlockingIOError):
            os.eventfd_read(self.watch.loss_fd)


if __name__ == "__main__":
    unittest.main()
