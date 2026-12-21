"""Select one fresh WarcraftBuddy observation per offscreen camera invocation.

Run from the same deployed dev directory as spectator.warcraft_camera. The
camera owner supplies the same package, game data and isolated loopback, plus
the absolute path of wb. Cycle the supplied maps in order at each handoff.
Only enable maps the running sender can label.
SIGUSR1 requests another player, SIGTERM or an owner hold ends the entire run.
Only recheck an empty roster automatically after a reconciled handoff.
No timed camera changes, old session adoption, publisher or gameplay commands.
"""
import argparse
import asyncio
from collections import Counter
from contextlib import ExitStack
import ctypes
import fcntl
from hashlib import sha256
import os
from pathlib import Path
import re
import secrets
import select
import signal
import subprocess
import sys

from partyline import cli, terminal, warsong
from . import warcraft_camera as camera
from .private_preview import read, require
from .spc1 import BATTLEGROUNDS, SourceLoss
from .spc1_input import Watch, complete_status, playing, private_socket, subscribers


def choose(query, maps, previous=None, *, names=None):
    """Reuse the current CHARACTER and status observations for this take only."""
    if names is not None:
        names.clear()
    rows = query("ps").splitlines()
    require(rows and rows[0].split()[:5] == ["CHARACTER", "STATE", "LEVEL", "CLASS", "MAP"],
            "unexpected roster")
    eligible = {str(m): m for m in maps}
    candidates, observations = [], []
    for line in rows[1:]:
        row = line.split()
        if not row:
            continue
        name = row[0]
        require(re.fullmatch("[A-Za-z]+", name), "invalid player name")
        if previous is None:
            # Reconcile even a stale subscriber whose local socket disappeared
            # with an earlier service. Never issue a detach for another watch.
            subs = subscribers(query("ctl", name, "spectate").encode())
            require(not any(b"khadgar-spc1-" in s for s in subs), "unresolved subscriber")
        if len(row) < 5 or row[1] != "in_world" or row[4] not in eligible:
            continue
        map_id = eligible[row[4]]
        raw = query("ctl", name, "status")
        fields = [x.split("=", 1) for x in raw.splitlines() if "=" in x]
        status = dict(fields)
        if status.get("state") != "in_world" or status.get("map") != row[4]:
            continue
        guid = int(status["guid"])
        # A player can be visible even when dead or ineligible for the
        # next turn. Keep the spelling from CHARACTER, never a socket path.
        # Missing name evidence must not change the camera ranking.
        if (names is not None and len(name) <= 12 and name.lower() != "unknown"
                and 0 < guid < 1 << 48 and status["guid"] == str(guid)
                and len(fields) == len(status) and complete_status(raw.encode())):
            observations.append((guid, name, map_id))
        # The map is available before the self entity after a world clear.
        # status_text omits health until then. Never select an unseen player.
        if guid == previous or "health" not in status or int(status["health"].split("/")[0]) <= 0:
            continue
        if playing(query("ctl", name, "bg"), map_id):
            rank = -maps.index(map_id), status.get("attacking") == "yes", status.get("moving") == "yes"
            candidates.append((rank, name.lower(), guid, map_id))
    if candidates:
        selected = max(candidates, key=lambda item: item[0])[1:]
        if names is not None:
            by_guid = Counter(guid for guid, _, _ in observations)
            by_name = Counter(name.lower() for _, name, _ in observations)
            names.update((guid, name) for guid, name, zone in observations
                         if zone == selected[2] and by_guid[guid] == by_name[name.lower()] == 1)
        return selected


def roster_query(binary, bus, *args):
    # The caller uses only ps, status, bg and spectate. Do not relay CLI
    # output or inherit the operator's unrelated environment.
    result = subprocess.run([binary, *args], env={"WB_RUNTIME_DIR": str(bus)},
                            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, text=True)
    require(result.returncode == 0, "status unavailable")
    return result.stdout


def _children_closed(cleanup):
    # stop_child can record an already dead process without an error key.
    # A clean private monitor exit is expected on viewer withdrawal. The
    # display, renderer and observer must instead survive until teardown.
    if set(cleanup) != {"gpu_finalize", "final_media", "wineserver", "private_watch",
                        "display", "renderer", "observer"}:
        return False
    for role in ("display", "renderer", "observer", "private_watch", "wineserver"):
        result = cleanup[role]
        action, code = result.get("action"), result.get("returncode")
        if type(code) is not int:
            return False
        if role == "wineserver":
            if (action, code) != ("stop_owned_prefix", 0):
                return False
        elif role == "private_watch" and (action, code) == ("already_exited", 0):
            continue
        elif action != "SIGTERM" or code not in (0, -signal.SIGTERM):
            return False
    return True


def reconciled(watch, code, state):
    # The supervised camera exits cleanly only after consuming its own
    # source event and draining the recorder and all generation holds.
    require(watch.loss and code == 0, "camera ended without a source loss")
    generation = sha256(watch.identity["sessionId"].encode()).hexdigest()
    folder = state / generation / camera.ALIAS
    root = folder / "take"
    final = read(root / ("view-" + camera.ALIAS.lower()) / "recording-status.json")
    cleanup = final["cleanup"]
    # record_view can notice the private observer disappearing before the
    # camera's teardown signal. No unrelated recorder exit is eligible.
    exits = final.get("exitedChildren", {})
    signal_stop = final.get("signal") == "SIGTERM" and final.get("signum") == signal.SIGTERM
    normal = (final["phase"] == "stopped" and final["reason"] == "signal" and signal_stop
              and not exits)
    viewer = (final["phase"] == "failed" and final["reason"] == "private_viewer_disconnected"
              and not exits and "signal" not in final and "signum" not in final)
    closed = (final["phase"] == "failed" and final["reason"] == "child_exit" and signal_stop
              and final.get("child") == "private_watch" and final.get("returncode") == 0
              and exits == {"private_watch": 0})
    require((normal or viewer or closed) and "marker" not in final and "watchCloseFailed" not in final
            and _children_closed(cleanup) and "recordingError" not in final["video"]
            and all("error" not in outcome for outcome in final["video"].get("recordingCleanup", {}).values())
            and cleanup["final_media"]["action"] == "withdrawn"
            and cleanup["gpu_finalize"]["outputClosed"] is True
            and all("error" not in outcome for outcome in cleanup.values())
            and terminal._clear([watch.binding, watch.address, folder / "WITHDRAWN",
                                 state / "active", *warsong._stops(root)]),
            "unreconciled camera")


async def detached(watch, peer, sock, query):
    # Keep both identity handles beyond Watch.run(). A path disappearing
    # while the process is alive cannot establish that the detach succeeded.
    if select.select([peer], [], [], 0)[0]:
        return
    require(watch.detach_sent, "detach not sent")
    original = os.fstat(sock)
    require(os.path.samestat(original, private_socket(watch.target)), "peer replaced")
    reply = await asyncio.to_thread(query, "ctl", watch.target.stem, "spectate")
    rows = subscribers(reply.encode())
    require(os.path.samestat(original, private_socket(watch.target))
            and not any(bytes(watch.address) in row for row in rows), "unverified detach")


async def camera_once(watch, spec):
    with ExitStack() as stack:
        watch.loss_fd = os.eventfd(0, os.EFD_CLOEXEC | os.EFD_NONBLOCK)
        stack.callback(os.close, watch.loss_fd)
        async with watch.camera_listener():
            code, peer, sock = await _camera_once(watch, spec, stack)
        # The viewer is gone. Close its listener and every held read before
        # waiting for any CLI response. Only the identity handles are needed.
        await detached(watch, peer, sock,
                       lambda *args: roster_query(spec.wb, watch.target.parent, *args))
        return code


async def _camera_once(watch, spec, stack):
    # Watch owns the loopback listener and the *only* spectator subscription.
    # The child observes this process by pidfd and withdrawal by binding loss.
    source = asyncio.create_task(watch.run())
    ready = asyncio.create_task(watch.ready.wait())
    child = None
    try:
        await asyncio.wait((source, ready), return_when=asyncio.FIRST_COMPLETED)
        require(watch.ready.is_set() and not watch.done.is_set(), "no fresh snapshot")
        peer = os.dup(watch.peer_fd)
        stack.callback(os.close, peer)
        sock = os.open(watch.target, os.O_PATH | os.O_NOFOLLOW)
        stack.callback(os.close, sock)
        require(os.path.samestat(watch.source, os.fstat(sock)), "changed observer socket")
        sound = ("--scene-audio",) if getattr(spec, "scene_audio", False) is True else ()
        proc = await asyncio.create_subprocess_exec(
            sys.executable, "-B", "-s", "-u", "-m", "spectator.warcraft_camera",
            watch.directory, spec.package, spec.shared_data, spec.address, *sound,
            "--handoff-fd", str(watch.loss_fd), pass_fds=(watch.loss_fd,), stdin=subprocess.DEVNULL)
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
    require(child.result() == 0 and not select.select([watch.loss_fd], [], [], 0)[0],
            "unacknowledged camera withdrawal")
    return child.result(), peer, sock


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
        require(maps and len(maps) == len(set(maps)) and set(maps) <= camera.MAPS.keys()
                and set(maps) - {489} <= set(getattr(cli, "EXTENDED_PVP_MAPS", ())),
                "unsupported camera map")
        previous = None
        rescan = None
        while not self.stopped:
            self.cleared()
            self.next_player.clear()
            names = {}
            selected = await asyncio.to_thread(choose, self.query, maps, previous, names=names)
            self.cleared()
            if selected is None:
                if previous is None:
                    print("No other eligible match player. Awaiting owner selection.", flush=True)
                    await self.next_player.wait()
                    continue
                # A world clear can empty the whole match before the next one
                # admits players. Recheck status only, with no camera attached.
                if rescan is None:
                    print("No eligible successor yet. Waiting for match players.", flush=True)
                    rescan = 2
                try:
                    await asyncio.wait_for(self.next_player.wait(), rescan)
                except asyncio.TimeoutError:
                    rescan = min(30, 2 * rescan)
                continue
            rescan = None
            name, guid, map_id = selected
            directory = self.runtime / ("khadgar-spc1-" + secrets.token_hex(12))
            watch = Watch(self.bus / (name + ".sock"), guid, map_id, directory, names=names)
            self.current = watch
            try:
                code = await camera_once(watch, self.spec)
            finally:
                self.current = None
            self.cleared()
            reconciled(watch, code, self.state)
            previous = guid
            index = maps.index(map_id) + 1
            maps = maps[index:] + maps[:index]
            print("Camera withdrawn and observer detached on map", map_id, flush=True)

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
    parser.add_argument("--scene-audio", action="store_true",
                        help="request isolated game sound from a matching recorder, otherwise mute")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        require(args.wb.is_absolute(), "use the installed wb path")
        asyncio.run(Handoff(args).run())
    except Exception as exc:
        sys.exit(f"Handoff ended ({type(exc).__name__}). Reconcile before another selection.")
