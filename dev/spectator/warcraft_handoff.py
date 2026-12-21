"""Select one fresh WarcraftBuddy observation per offscreen camera invocation.

Run from the same deployed dev directory as spectator.warcraft_camera. The
camera owner supplies the same package, game data and isolated loopback, plus
the absolute path of wb. Only enable maps the running sender can label.
SIGUSR1 requests another player, SIGTERM or an owner hold ends the entire run.
No timer, old session adoption, publisher operations or gameplay commands.
"""
import argparse
import asyncio
from contextlib import ExitStack
import ctypes
import fcntl
from hashlib import sha256
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys

from partyline import cli, terminal, warsong
from . import warcraft_camera as camera
from .private_preview import read, require
from .spc1 import BATTLEGROUNDS, SourceLoss
from .spc1_input import Watch


def choose(query, maps, previous=None):
    """Use status only. Never attach a viewer while ranking candidates."""
    rows = query("ps").splitlines()
    require(rows and rows[0].split()[:5] == ["CHARACTER", "STATE", "LEVEL", "CLASS", "MAP"],
            "unexpected roster")
    eligible = {str(m): m for m in maps}
    candidates = []
    for line in rows[1:]:
        row = line.split()
        if not row:
            continue
        name = row[0]
        require(re.fullmatch("[A-Za-z]+", name), "invalid player name")
        if previous is None:
            # Reconcile even a stale subscriber whose local socket disappeared
            # with an earlier service. Never issue a detach for another watch.
            subs = query("ctl", name, "spectate")
            require("next_seq=" in subs and "khadgar-spc1-" not in subs, "unresolved subscriber")
        if len(row) < 5 or row[1] != "in_world" or row[4] not in eligible:
            continue
        map_id = eligible[row[4]]
        status = dict(x.split("=", 1) for x in query("ctl", name, "status").splitlines() if "=" in x)
        if status.get("state") != "in_world" or status.get("map") != row[4]:
            continue
        guid = int(status["guid"])
        if guid == previous or int(status["health"].split("/")[0]) <= 0:
            continue
        prefix = f"battleground type {BATTLEGROUNDS[map_id]}: in progress, map {map_id},"
        if any(s.startswith(prefix) for s in query("ctl", name, "bg").splitlines()):
            rank = status.get("attacking") == "yes", status.get("moving") == "yes"
            candidates.append((rank, name.lower(), guid, map_id))
    if candidates:
        return max(candidates, key=lambda item: item[0])[1:]


def roster_query(binary, bus, *args):
    # The caller uses only ps, status, bg and spectate. Do not relay CLI
    # output or inherit the operator's unrelated environment.
    result = subprocess.run([binary, *args], env={"WB_RUNTIME_DIR": str(bus)},
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, text=True)
    require(result.returncode == 0, "status unavailable")
    return result.stdout


def reconciled(watch, code, state):
    # The one-shot camera normally exits 1 on binding loss. The exit status
    # alone can never authorize another start. Require its original receipt.
    require(watch.loss and code in (0, 1), "camera ended without a source loss")
    generation = sha256(watch.identity["sessionId"].encode()).hexdigest()
    folder = state / generation / camera.ALIAS
    root = folder / "take"
    final = read(root / ("view-" + camera.ALIAS.lower()) / "recording-status.json")
    cleanup = final["cleanup"]
    require(final["phase"] in ("failed", "stopped") and "marker" not in final
            and final["reason"] != "stop_marker"
            and cleanup["final_media"]["action"] == "withdrawn"
            and cleanup["gpu_finalize"]["outputClosed"] is True
            and all("error" not in outcome for outcome in cleanup.values())
            and terminal._clear([watch.binding, watch.address, folder / "WITHDRAWN",
                                 state / "active", *warsong._stops(root)]),
            "unreconciled camera")


async def camera_once(watch, spec):
    # Watch owns the loopback listener and the *only* spectator subscription.
    # The child observes this process by pidfd and withdrawal by binding loss.
    source = asyncio.create_task(watch.run())
    ready = asyncio.create_task(watch.ready.wait())
    child = None
    try:
        await asyncio.wait((source, ready), return_when=asyncio.FIRST_COMPLETED)
        require(watch.ready.is_set() and not watch.done.is_set(), "no fresh snapshot")
        proc = await asyncio.create_subprocess_exec(
            sys.executable, "-B", "-s", "-u", "-m", "spectator.warcraft_camera",
            watch.directory, spec.package, spec.shared_data, spec.address,
            stdin=subprocess.DEVNULL)
        child = asyncio.create_task(proc.wait())
        ended, _ = await asyncio.wait((source, child), return_when=asyncio.FIRST_COMPLETED)
        require(watch.loss and source in ended, "camera or operator stopped")
    finally:
        ready.cancel()
        watch.retire("camera ended")
        try:
            await source
        finally:
            if child is not None:
                await child
    return child.result()


class Handoff:
    def __init__(self, spec):
        self.spec = spec
        self.runtime = Path(os.environ["XDG_RUNTIME_DIR"])
        self.bus = self.runtime / "wb"
        self.state = Path.home() / ".local/state/wb-spc1"
        self.host = cli.Host(Path.home())
        self.output = Path.home() / ".local/share/atlas-fleet/incoming/party-line-goo35/PVP"
        self.stops = self.host.stops() + warsong._stops(self.output) + [self.state / "STOP"]
        self.stopped = False
        self.current = None
        self.next_player = asyncio.Event()

    def stop(self):
        self.stopped = True
        self.next_player.set()
        if self.current:
            self.current.retire("owner stop")

    def switch(self):
        if self.current is None:
            self.next_player.set()
        elif self.current.ready.is_set():
            self.current.retire(SourceLoss("owner switch"))

    def query(self, *args):
        return roster_query(self.spec.wb, self.bus, *args)

    def cleared(self):
        if self.changed() or not terminal._clear(self.stops):
            self.stop()
        require(not self.stopped, "owner stop")
        require(terminal._clear([self.state / "active", self.host.assets / cli.CONTROLS["PVP"]]),
                "occupied PVP lane")
        for name in ("PVP.json", "binding.new", "viewer.sock"):
            require(not any(self.runtime.glob("khadgar-spc1-*/" + name)), "unresolved observation")
        with ExitStack() as stack:
            warsong._check(self.pin, self.state)
            lane = warsong._pin(stack, self.output)
            fcntl.flock(lane, fcntl.LOCK_EX | fcntl.LOCK_NB)

    async def rotate(self):
        maps = self.spec.maps
        require(maps and set(maps) <= camera.MAPS.keys()
                and set(maps) - {489} <= set(getattr(cli, "EXTENDED_PVP_MAPS", ())),
                "unsupported camera map")
        previous = None
        while not self.stopped:
            self.cleared()
            self.next_player.clear()
            selected = await asyncio.to_thread(choose, self.query, maps, previous)
            self.cleared()
            if selected is None:
                print("No other eligible match player. Awaiting owner selection.", flush=True)
                await self.next_player.wait()
                continue
            name, guid, map_id = selected
            directory = self.runtime / ("khadgar-spc1-" + secrets.token_hex(12))
            watch = Watch(self.bus / (name + ".sock"), guid, map_id, directory)
            self.current = watch
            try:
                code = await camera_once(watch, self.spec)
            finally:
                self.current = None
            self.cleared()
            reconciled(watch, code, self.state)
            if os.path.lexists(watch.target):
                status = await asyncio.to_thread(self.query, "ctl", name, "spectate")
                require(any(s.startswith("next_seq=") for s in status.splitlines())
                        and str(watch.address) not in status, "observer still attached")
            previous = guid
            print("Prior camera withdrawn and observer detached. Selecting again.", flush=True)

    async def run(self):
        loop = asyncio.get_running_loop()
        self.state.mkdir(mode=0o700, exist_ok=True)
        with ExitStack() as stack:
            for folder in (self.runtime, self.bus, self.state, self.output, self.host.assets):
                terminal._directory(folder)
            # Lock the single SPC1 selector only. The existing camera still
            # claims its own immutable attempt and exclusive recorder and lane.
            self.pin = warsong._pin(stack, self.state)
            fcntl.flock(self.pin, fcntl.LOCK_EX | fcntl.LOCK_NB)
            markers = ctypes.CDLL(None, use_errno=True).inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
            require(markers >= 0, "stop watch failed")
            stack.callback(os.close, markers)
            self.changed = terminal._stop_latch(markers, self.stops)

            def check_stop():
                try:
                    if not self.changed():
                        return
                except OSError:
                    # Failure to read a stop indication also ends selection.
                    loop.remove_reader(markers)
                self.stop()

            loop.add_reader(markers, check_stop)
            stack.callback(loop.remove_reader, markers)
            for sig, method in ((signal.SIGTERM, self.stop), (signal.SIGINT, self.stop),
                                (signal.SIGUSR1, self.switch)):
                loop.add_signal_handler(sig, method)
                stack.callback(loop.remove_signal_handler, sig)
            await self.rotate()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("wb", type=Path)
    parser.add_argument("package", type=Path)
    parser.add_argument("shared_data", type=Path)
    parser.add_argument("address")
    parser.add_argument("--maps", type=int, nargs="+", choices=BATTLEGROUNDS, default=[489])
    args = parser.parse_args()
    os.umask(0o077)
    try:
        require(args.wb.is_absolute(), "use the installed wb path")
        asyncio.run(Handoff(args).run())
    except Exception as exc:
        sys.exit(f"Handoff ended ({type(exc).__name__}). Reconcile before another selection.")
