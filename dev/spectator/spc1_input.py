"""Serve one selected WarcraftBuddy battleground to the local filtered viewer.

Run python3 -B -m spectator.spc1_input from dev with a live socket path,
expected decimal GUID, map number and NEW local handoff directory. End the
old take before changing selection. No recording or gameplay interface.
"""
import argparse
import asyncio
from contextlib import ExitStack, asynccontextmanager, nullcontext, suppress
from http.client import parse_headers
from io import BytesIO
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import stat
from struct import Struct

from .spc1 import BATTLEGROUNDS, Scene, SourceLoss, require


BUS = Struct("<4sHHIQ")
CRED = Struct("3i")
DESCRIBE = "session.describe"
SNAPSHOT = "buddy-world.snapshot"


def subscribers(data):
    """Parse the entire v1 spectator status, including the no-viewers case."""
    require(re.fullmatch(rb"records=\d+\nbatches=\d+\nnext_seq=\d+\n"
                         rb"(?:recording=[^\n]+\nrecorded_bytes=\d+\n)?"
                         rb"(?:nobody is watching\n|(?:subscriber=[^\n]+ batches=\d+ lost=\d+\n)+)",
                         data), "incomplete spectator status")
    return [line for line in data.splitlines() if line.startswith(b"subscriber=")]


def playing(data, map_id):
    if not data.endswith("\n"):
        return False
    prefix = f"battleground type {BATTLEGROUNDS[map_id]}: in progress, map {map_id}, "
    return any(re.fullmatch(prefix + r"(?:alliance|horde), \d+ s elapsed", line)
               for line in data.splitlines())


def world_states(raw):
    """WarcraftBuddy bg states lists only nonzero entries. A missing value clears it."""
    lines = raw.splitlines()
    if not lines or not re.fullmatch(rb"[0-9]+ world states", lines[0]):
        return None
    states = {}
    for line in lines[1:]:
        m = re.fullmatch(rb"  ([0-9]+) = (-?[0-9]+)", line)
        if not m:
            return None
        key, value = map(int, m.groups())
        if not 0 < key < 2**32 or not -(2**31) <= value < 2**31 or key in states:
            return None
        states[key] = value
    if len(states) > int(lines[0].split()[0]):
        return None
    return states


def complete_status(data):
    # Character::status_text ends with these counters and an optional
    # error line. Never use a datagram prefix as proof of an identity.
    return re.search(rb"\nbus_messages=\d+\nretries=\d+\nrss_kb=\d+\n"
                     rb"(?:last_error=[^\n]*\n)?\Z", data) is not None


def unique(items):
    fields = dict(items)
    require(len(fields) == len(items), "duplicate key")
    return fields


async def request(reader, host):
    # Same request envelope as cmd/observer-replay/observation_input.go.
    header = BytesIO(await reader.readuntil(b"\r\n\r\n"))
    require(header.readline() in (b"POST /rpc HTTP/1.1\r\n", b"POST /rpc HTTP/1.0\r\n"), "route")
    headers = parse_headers(header)
    require(not headers.defects and headers.get_all("Host") == [host]
            and "Origin" not in headers and "Sec-Fetch-Site" not in headers
            and "Transfer-Encoding" not in headers and "Expect" not in headers
            and len(headers.get_all("Content-Type", [])) == 1
            and headers.get_content_type() == "application/json"
            and len(headers.get_all("Content-Length", [])) == 1, "headers")
    size = int(headers["Content-Length"])
    require(0 < size <= 64 << 10, "request length")
    msg = json.loads(await reader.readexactly(size), object_pairs_hook=unique)
    require(isinstance(msg, dict) and type(msg.get("id")) is int
            and msg.get("method") in (DESCRIBE, SNAPSHOT)
            and msg == dict(jsonrpc="2.0", id=1, method=msg["method"], params={}), "request")
    return msg["method"]


def private_socket(path):
    root = path.parent.lstat()
    info = path.lstat()
    require(stat.S_ISDIR(root.st_mode) and not root.st_mode & 0o077
            and stat.S_ISSOCK(info.st_mode) and root.st_uid == info.st_uid == os.getuid(),
            "expected local character socket")
    return info


class Watch:
    def __init__(self, target, guid, map_id, directory, *, names=None):
        self.target, self.directory = target, directory
        self.address = directory / "viewer.sock"
        self.binding = directory / "PVP.json"
        self.scene = Scene(guid, map_id, names=names)
        self.identity = dict(observationOnly=True, pid=os.getpid(), sessionId="spc1-" + secrets.token_hex(16),
                             characterGuid=str(guid))
        self.loop = asyncio.get_running_loop()
        self.lock = asyncio.Lock()
        self.done = asyncio.Event()
        self.ready = asyncio.Event()
        self.pending = self.pid = self.file = None
        self.serial = 0
        self.subscribed = False
        self.names_after = 0.0
        self.loss = False
        self.detach_sent = False
        self.loss_fd = None
        self.camera_server = None
        self.connections = set()

    def listener(self):
        return asyncio.start_server(self.serve, "127.0.0.1", 0, start_serving=False)

    @asynccontextmanager
    async def camera_listener(self):
        # The camera receives loss through its own eventfd. Refusing a new
        # viewer read or closing one in flight makes the Go observer exit 1
        # before the recorder can stop it. Keep only the loopback transport
        # until the supervised camera has exited. Watch.run still unbinds
        # and detaches the game subscription immediately.
        async with await self.listener() as server:
            self.camera_server = server
            try:
                yield
            finally:
                server.close()
                self.camera_server = None
                for writer in self.connections:
                    writer.close()
                self.connections.clear()

    def retire(self, reason):
        if self.done.is_set():
            return
        self.loss = self.ready.is_set() and isinstance(reason, SourceLoss)
        if self.loss and self.loss_fd is not None:
            # A fresh per-camera event. Signal before unlink can reach the
            # receiver. No camera fault, owner stop or unknown input sets it.
            os.eventfd_write(self.loss_fd, 1)
        self.done.set()
        self.scene.ended = True
        if self.pending and not self.pending.done():
            self.pending.set_exception(ValueError("source ended"))
        if self.file:
            with suppress(FileNotFoundError):
                if os.path.samestat(self.file, self.binding.lstat()):
                    self.binding.unlink()
        print("SPC1 retired:", reason, flush=True)

    def check_socket(self):
        require(not self.done.is_set() and os.path.samestat(self.source, private_socket(self.target)),
                "source lost")

    def receive(self):
        try:
            data, ancillary, flags, _ = self.sock.recvmsg(60000, socket.CMSG_SPACE(CRED.size))
            require(not flags, "truncated bus message")
            creds = [CRED.unpack(raw) for level, kind, raw in ancillary
                     if (level, kind) == (socket.SOL_SOCKET, socket.SCM_CREDENTIALS)]
            require(len(creds) == 1 and creds[0][1] == os.getuid(), "wrong source")
            pid = creds[0][0]
            if self.pid is None:
                fd = os.pidfd_open(pid)
                self.peer_fd = fd
                self.stack.callback(os.close, fd)
                self.loop.add_reader(fd, self.retire, SourceLoss("source exited"))
                self.stack.callback(self.loop.remove_reader, fd)
                self.pid = pid
            magic, kind, flags, serial, guid = BUS.unpack_from(data)
            require((magic, flags, pid, guid) == (b"WBB1", 0, self.pid, self.scene.guid),
                    "source changed")
            if kind == 48:
                self.scene.apply(data[BUS.size:])
            else:
                require(kind == 2 and self.pending and not self.pending.done()
                        and serial == self.serial, "unexpected bus reply")
                # Pin the next sequence at receipt, before a subsequent live datagram.
                self.pending.set_result((data[BUS.size:], self.scene.sequence))
        except Exception as exc:
            self.retire(exc if isinstance(exc, ValueError) else type(exc).__name__)

    def send(self, command):
        self.serial = (self.serial + 1) & 0xFFFFFFFF
        data = BUS.pack(b"WBB1", 1, 0, self.serial, 0) + command
        require(self.sock.send(data) == len(data), "local observer write failed")

    async def query(self, command):
        self.check_socket()
        self.pending = self.loop.create_future()
        self.send(command)
        result = await self.pending
        self.check_socket()
        return result

    async def verify(self):
        # No age guess for idle gameplay. Query the live peer and verify our
        # subscription's delivery count even when the last change was lost.
        status, _ = await self.query(b"status")
        require(complete_status(status), "incomplete player status")
        lines = [line.partition(b"=") for line in status.splitlines()]
        keys = {k: [v for key, sep, v in lines if key == k and sep]
                for k in (b"state", b"map", b"guid")}
        require(keys[b"guid"] == [str(self.scene.guid).encode()] and
                len(keys[b"state"]) == len(keys[b"map"]) == 1 and
                keys[b"state"][0] in (b"in_world", b"logging_out") and
                keys[b"map"][0].isdigit() and int(keys[b"map"][0]) < 1 << 32,
                "incomplete or changed player")
        if keys[b"state"] != [b"in_world"] or int(keys[b"map"][0]) != self.scene.map_id:
            raise SourceLoss("player left")
        # A dungeon or world take has no match to verify. The state, map and
        # guid checks above still bind it to the one live character.
        if self.scene.map_id in BATTLEGROUNDS:
            match, _ = await self.query(b"bg")
            if match == b"not queued for any battleground\n":
                raise SourceLoss("match ended")
            require(playing(match.decode(), self.scene.map_id), "match unavailable")
        if self.subscribed:
            state, seq = await self.query(b"spectate")
            start = b"subscriber=" + bytes(self.address) + b" batches="
            if not any(line.startswith(start) and line.endswith(b" lost=0") for line in subscribers(state)) or (
                    f"next_seq={seq}".encode() not in state.splitlines()):
                raise SourceLoss("subscription lost")

    async def learn_names(self):
        # The watched character is the authority on who it sees: it asks the
        # game server for every visible player's name. An older client without
        # the command answers with text that matches no line here.
        now = self.loop.time()
        if now < self.names_after:
            return
        self.names_after = now + 1.0
        raw, _ = await self.query(b"names")
        found = {}
        for line in raw.decode("utf-8", "replace").splitlines():
            guid, _, name = line.partition(" ")
            if guid.isdigit() and name.isalpha():
                found[int(guid)] = name
        self.scene.learn(found)

    async def watch_request(self, reader):
        # This is a single request/close connection, with the entire body
        # already read. EOF or a reset while awaiting a bus reply must also
        # remove the handoff. There may never be another event from the peer.
        with suppress(ConnectionError):
            await reader.read(1)
        self.retire("observation interrupted")

    async def serve(self, reader, writer):
        disconnect = None
        self.connections.add(writer)
        try:
            if self.done.is_set():
                return
            try:
                method = await request(reader, self.host)
            except Exception:
                if not self.done.is_set():
                    writer.write(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                return
            disconnect = asyncio.create_task(self.watch_request(reader))
            async with self.lock:
                await self.verify()
                require(os.path.samestat(self.file, self.binding.lstat()), "handoff withdrawn")
                if method == DESCRIBE:
                    value = self.identity
                else:
                    # Same bound peer and request lock as match verification. No subprocess.
                    raw, _ = await self.query(b"bg states")
                    if self.scene.unnamed():
                        await self.learn_names()
                    value = self.scene.snapshot()
                    states = world_states(raw)
                    if states is not None:
                        value["self"]["worldStates"] = states
                body = json.dumps(dict(jsonrpc="2.0", id=1, result=value),
                                  allow_nan=False, separators=(",", ":")).encode()
                require(len(body) <= 1 << 20, "observer reply too large")
                writer.write(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"
                             b"Cache-Control: no-store\r\nConnection: close\r\nContent-Length: "
                             + str(len(body)).encode() + b"\r\n\r\n" + body)
                await writer.drain()
        except SourceLoss as exc:
            self.retire(exc)
        except Exception:
            self.retire("observation lost")
        finally:
            if disconnect is not None:
                disconnect.cancel()
            # No reply, stale state or additional status request after loss.
            # Owner stops and malformed inputs retain immediate close.
            if self.camera_server is None or not self.loss:
                self.connections.discard(writer)
                writer.close()

    def detach(self):
        if self.subscribed:
            # Only our socket, only the original connected peer, once.
            with suppress(OSError):
                self.send(b"spectate off " + bytes(self.address))
                self.detach_sent = True

    async def run(self):
        self.source = private_socket(self.target)
        self.directory.mkdir(mode=0o700)
        require(self.address.is_absolute() and not any(chr(b).isspace() for b in bytes(self.address)),
                "use an absolute path without spaces")
        with ExitStack() as self.stack:
            self.sock = self.stack.enter_context(socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM))
            self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
            self.sock.setblocking(False)
            self.sock.bind(str(self.address))
            self.stack.callback(self.address.unlink, missing_ok=True)
            self.sock.connect(str(self.target))
            self.loop.add_reader(self.sock, self.receive)
            self.stack.callback(self.loop.remove_reader, self.sock)
            self.stack.callback(self.detach)
            self.stack.callback(self.retire, "stopped")
            await self.verify()
            self.subscribed = True
            ack, _ = await self.query(b"spectate on " + bytes(self.address))
            require(ack == b"subscribed\n" and self.scene.ready, "missing complete snapshot")
            scope = nullcontext(self.camera_server) if self.camera_server is not None else await self.listener()
            async with scope as server:
                port = server.sockets[0].getsockname()[1]
                self.host = f"127.0.0.1:{port}"
                await self.verify()
                if self.scene.unnamed():
                    await self.learn_names()
                self.scene.snapshot()
                row = dict(source="WarcraftBuddy", port=port, mapId=self.scene.map_id,
                           sessionId=self.identity["sessionId"], characterGuid=self.identity["characterGuid"])
                tmp = self.directory / "binding.new"
                with tmp.open("x") as out:
                    os.fchmod(out.fileno(), 0o600)
                    json.dump(row, out)
                    self.file = os.fstat(out.fileno())
                await server.start_serving()
                self.check_socket()
                os.link(tmp, self.binding)
                tmp.unlink()
                self.ready.set()
                print("SPC1 observation ready, map", self.scene.map_id, flush=True)
                await self.done.wait()


async def main(args):
    # Names never travel in SPC1: a launch without this map renders nameless players.
    names = {int(k): v for k, v in json.load(args.names.open()).items()} if args.names else None
    watch = Watch(args.socket, args.guid, args.map, args.directory, names=names)
    for sig in (signal.SIGINT, signal.SIGTERM):
        watch.loop.add_signal_handler(sig, watch.retire, "owner stop")
    await watch.run()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("socket", type=Path)
    parser.add_argument("guid", type=int)
    parser.add_argument("map", type=int)
    parser.add_argument("--names", type=Path, help="guid -> character name, for a client too old to answer names")
    parser.add_argument("directory", type=Path)
    asyncio.run(main(parser.parse_args()))
