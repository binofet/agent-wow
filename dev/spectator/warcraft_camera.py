"""One selected, observation-only WarcraftBuddy camera. No publisher or discovery.

Run as spectator.warcraft_camera with dev on the import path. A new selection
requires a new owner directory, a new session and a new invocation. Never
adopt a running recorder, clear a previous pin, or resume a failed take.
"""
import argparse
import asyncio
from contextlib import ExitStack, contextmanager
from dataclasses import replace
from hashlib import sha256
from http.client import parse_headers
from io import BytesIO
from ipaddress import IPv4Address
import json
import os
from pathlib import Path
import re
import select
import subprocess
import sys

from partyline import cli, pvp, terminal, warsong
from .gpu_capture import DEVICE, verified_scene_ui
from .private_preview import Changes, read, require
from .world_views import View


LANE = "PVP"
ALIAS = "PvP"
# Exact observer-replay entry labels from pkg/maps/labels_gen.go. A matching
# name alone cannot qualify another map ID or a switch during a take.
MAPS = {489: "Warsong Gulch", 529: "Arathi Basin", 30: "Alterac Valley"}


def binding(raw):
    b = json.loads(raw, object_pairs_hook=pvp.unique_fields)
    require(type(b) is dict and set(b) == {"source", "mapId", "port", "sessionId", "characterGuid"}
            and b["source"] == "WarcraftBuddy"
            and type(b["mapId"]) is int and b["mapId"] in MAPS
            and type(b["port"]) is int and 0 < b["port"] < 65536
            and type(b["sessionId"]) is str and re.fullmatch(r"spc1-[0-9a-f]{32}", b["sessionId"])
            and type(b["characterGuid"]) is str and re.fullmatch(r"[1-9][0-9]{0,14}", b["characterGuid"])
            and int(b["characterGuid"]) < 1 << 48, "invalid or unapproved observer selection")
    return b


async def _exchange(port, method, loss):
    # Arm before connect and retain through the last body byte. In particular,
    # a bridge waiting for its own upstream never owns our stop path.
    loop = asyncio.get_running_loop()
    writer = None
    fd = loss.events.fileno()
    loop.add_reader(fd, asyncio.current_task().cancel)
    try:
        loss.check()
        reader, writer = await asyncio.open_connection("127.0.0.1", port)
        body = json.dumps(dict(jsonrpc="2.0", id=1, method=method, params={})).encode()
        writer.write((f"POST /rpc HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\n"
                      f"Content-Type: application/json\r\nContent-Length: {len(body)}\r\n"
                      "Connection: close\r\n\r\n").encode() + body)
        await writer.drain()
        head = BytesIO(await reader.readuntil(b"\r\n\r\n"))
        require(head.readline() == b"HTTP/1.1 200 OK\r\n", "observer read failed")
        headers = parse_headers(head)
        require(not headers.defects and "Transfer-Encoding" not in headers
                and headers.get_content_type() == "application/json"
                and len(headers.get_all("Content-Length", [])) == 1, "invalid observer headers")
        length = int(headers["Content-Length"])
        require(0 < length <= 1 << 20, "bad observer response length")
        raw = await reader.readexactly(length)
        loss.check()
        return raw
    except asyncio.CancelledError:
        raise RuntimeError("observer read withdrawn") from None
    finally:
        loop.remove_reader(fd)
        if writer is not None:
            writer.close()


def _rpc(port, method, loss):
    # Match the viewer's loopback-only, no-redirect, empty-params contract
    # and its maxSnapshotBytes in cmd/observer-replay/live.go.
    raw = asyncio.run(_exchange(port, method, loss))
    reply = json.loads(raw, object_pairs_hook=pvp.unique_fields)
    require(reply["jsonrpc"] == "2.0" and type(reply["id"]) is int and reply["id"] == 1
            and "error" not in reply and type(reply["result"]) is dict, "bad observer response")
    return reply["result"]


def _describe(b, loss):
    desc = _rpc(b["port"], "session.describe", loss)
    require(desc["observationOnly"] is True and desc["sessionId"] == b["sessionId"]
            and desc["characterGuid"] == b["characterGuid"]
            and type(desc["pid"]) is int and desc["pid"] > 0, "wrong observer identity")
    return desc["pid"]


def _verify(b, pid, loss):
    actor = _rpc(b["port"], "buddy-world.snapshot", loss)["self"]
    require(actor["guid"] == b["characterGuid"] and actor["present"] is True
            and actor["positionKnown"] is True and actor["mapKnown"] is True
            and type(actor["mapId"]) is int and actor["mapId"] == b["mapId"]
            and _describe(b, loss) == pid, "changed observer scene")


def _fd(stack, fd):
    stack.callback(os.close, fd)
    return fd


def _claim(state, session):
    # A named attempt survives a crash. Losing the writer lock is never
    # permission to reuse a session or duplicate an unreconciled recorder.
    generation = sha256(session.encode()).hexdigest()
    run = state / generation
    run.mkdir(mode=0o700)
    directory = run / ALIAS
    directory.mkdir(mode=0o700)
    (directory / "take").mkdir(mode=0o700)
    return generation, directory


def _sound_kit(package, manifest):
    # --audio none bypasses the archive recorder's audio-helper checks.
    # Require both installed and outer copies, including the loss API.
    try:
        from .gpu_audio import SceneAudio
        sources = Path(__file__).parent
        if not all(hasattr(SceneAudio, name) for name in ("attach", "wait_revoked", "revoked")):
            return False
        for name in ("record_view.py", "gpu_audio.py", "audio_capture.py"):
            expected = (manifest["launcher"]["sha256"] if name == "record_view.py"
                        else manifest["launcherFiles"][name])
            if not (expected == sha256((sources / name).read_bytes()).hexdigest()
                    == sha256((package / name).read_bytes()).hexdigest()):
                return False
        return True
    except (ImportError, KeyError, TypeError, OSError):
        return False


def _record(package, shared, address, b, root, *, scene_audio=False):
    require(IPv4Address(address).is_loopback, "viewer must use loopback")
    terminal._directory(package)
    launcher = package / "record_view.py"
    manifest = read(package / "manifest.json")
    require(sha256(launcher.read_bytes()).hexdigest() == manifest["launcher"]["sha256"],
            "changed recorder package")
    args = [sys.executable, "-B", launcher, ALIAS, str(b["port"]), b["characterGuid"],
            b["sessionId"], "offscreen", address, "--output-root", root,
            "--observation-only", "--select-observation", "--full-game-ui", "--audio", "none",
            "--render-backend", "dxvk", "--render-device", DEVICE, "--viewport", "1280x720",
            "--render-fps", "30", "--background-fps", "30", "--record-fps", "30",
            "--shared-data", shared]
    # Older, muted packages remain eligible. Never substitute --audio game,
    # a default device or a mixed monitor for a missing renderer proof.
    if scene_audio and type(b["mapId"]) is int and b["mapId"] in MAPS and _sound_kit(package, manifest):
        args.append("--scene-audio")
    env = {k: os.environ[k] for k in ("HOME", "USER", "LOGNAME", "LANG", "PATH", "WB_VIEWER_TEMPLATE",
                                      "WB_PROTON", "WB_STEAM_ROOT", "WB_STEAM_RUNTIME", "WB_WINESERVER",
                                      "WB_XVFB", "WB_GPU_CAPTURE_BITRATE") if k in os.environ}
    return subprocess.Popen(args, start_new_session=True, env=env, stdin=subprocess.DEVNULL,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def _entry(work, map_id):
    # The map here is the actual world entered by the observer, independently
    # of preflight. record_view checks every subsequent transition and loss.
    prefix = "Viewer attached live to "
    expected = f"{ALIAS} in {MAPS[map_id]}"
    with (work / ".viewer-playback.log").open() as trace:
        for line in trace:
            if prefix in line:
                require(line.partition(prefix)[2].rstrip("\n") == expected, "wrong viewer map")
                return
    raise RuntimeError("missing viewer entry")


def _await_recording(root, loss, check):
    work = root / ("view-" + ALIAS.lower())
    status = work / "recording-status.json"
    # Watch before checking existence. No startup timer and no replay of
    # either selection input if the viewer leaves during preparation.
    for parent, wanted in ((root, work), (work, status)):
        changes = Changes(parent, set())
        try:
            while True:
                check()
                if wanted == work and work.is_dir():
                    break
                if wanted == status and status.exists():
                    phase = read(status)["phase"]
                    require(phase not in ("failed", "stopping", "stopped"), "recorder ended")
                    if phase == "recording":
                        return work
                ready, _, _ = select.select([changes.fd, loss], [], [])
                require(loss not in ready, "lost observer during entry")
                changes.check()
        finally:
            os.close(changes.fd)


def _coverage(status, pid, generation, coverage):
    video = status["video"]
    require(status["launcherPid"] == pid and status["audio"] == {"mode": "none"}
            and status["observationOnly"] is True and status["source"] == "filtered_scene"
            and status["privateEntry"] == {"login": "character_list", "selection": "confirmed"}
            and verified_scene_ui(LANE, video["captureHealth"])
            and video["captureBackend"] == "gpu" and video["renderBackend"] == "dxvk"
            and video["renderDeviceFilter"] == DEVICE and video["presentationSurface"] is False
            and status["character"] == ALIAS and status.get("discardThroughSequence", 0) == 0,
            "lost original filtered GPU recorder")
    # scene_delivery checks the full post-entry receipt, focus, game UI,
    # sequence continuity and timestamps before consuming this attestation.
    return coverage(LANE, generation, status["sceneThroughUtcNs"], True, True, "owner-stop", status)


@contextmanager
def _recorder(state, directory, spec, b):
    # Reserve only this camera. If launch, cleanup or receipt is uncertain,
    # keep the reservation for reconciliation, even if the owner was killed.
    active = state / "active"
    with active.open("xb") as reservation:
        reservation.write(directory.parent.name.encode())
        reservation.flush()
        root = directory / "take"
        options = {"scene_audio": True} if getattr(spec, "scene_audio", False) else {}
        child = _record(spec.package, spec.shared_data, spec.address, b, root, **options)
        try:
            yield child
        finally:
            if child.poll() is None:
                child.terminate()
            child.wait()
            final = read(root / ("view-" + ALIAS.lower()) / "recording-status.json")
            cleanup = final["cleanup"]
            require(final["launcherPid"] == child.pid and final["phase"] in ("stopped", "failed")
                    and cleanup["final_media"]["action"] == "withdrawn"
                    and cleanup["gpu_finalize"]["outputClosed"] is True
                    and all("error" not in outcome for outcome in cleanup.values())
                    and os.path.samestat(os.fstat(reservation.fileno()), active.lstat()),
                    "recorder requires reconciliation")
            active.unlink()


class _Loss:
    """Expose bridge/recorder death and all stops as one latched readable FD."""
    def __init__(self, stack):
        self.events = stack.enter_context(select.epoll())
        self.wake = _fd(stack, os.eventfd(0, os.EFD_CLOEXEC | os.EFD_NONBLOCK))
        self.events.register(self.wake, select.EPOLLIN)

    def withdraw(self):
        os.eventfd_write(self.wake, 1)

    def watch(self, stack, pid):
        self.events.register(_fd(stack, os.pidfd_open(pid)), select.EPOLLIN)

    def check(self):
        require(not self.events.poll(0), "owner stopped or process exited")


def run(spec):
    from .scene_blocks import ALIASES, Coverage
    from partyline.scene_receiver import SceneReceiver
    from .scene_delivery import stage
    require(pvp._reader_library() is not None, "missing maintained media library")
    _serve(spec, ALIASES, Coverage, stage, SceneReceiver)


def _handoff_clear(stop, stops):
    require(not stop.is_set() and terminal._clear(stops), "camera stopped")


def _serve(spec, aliases, coverage, stage, receiver_type):
    from .scene_delivery import SourceWithdrawn
    source_fd = getattr(spec, "handoff_fd", None)
    if source_fd is not None:
        require(source_fd > 2 and not os.get_blocking(source_fd), "bad observer event")
        os.set_inheritable(source_fd, False)
    state = Path.home() / ".local/state/wb-spc1"
    state.mkdir(mode=0o700, exist_ok=True)
    terminal._directory(state)
    receivers = spec.receivers
    source = receivers / "PVP.json"
    terminal._directory(receivers)
    with ExitStack() as stack:
        changes = Changes(receivers, {source})
        stack.callback(os.close, changes.fd)
        parent = warsong._pin(stack, receivers)
        raw, version = pvp._read(parent, source.name)
        b = binding(raw)
        # A Warsong-only release has no extended control format. Refuse it
        # before claiming a session. The sender owner separately confirms
        # live adoption of the neutral strip before any extended selection.
        require(b["mapId"] == 489 or b["mapId"] in getattr(cli, "EXTENDED_PVP_MAPS", ()),
                "incompatible battleground reader")
        generation, directory = _claim(state, b["sessionId"])
        root = directory / "take"
        receiver = receiver_type(LANE, warcraftbuddy=(generation, b["mapId"]))
        host = receiver.host
        release = host.assets / cli.CONTROLS[LANE]
        for folder in (host.assets, receiver.output):
            terminal._directory(folder)
        require(terminal._clear([state / "active", release]), "previous camera unresolved")
        lost = _Loss(stack)
        # The bridge owns this dedicated, immutable selection directory.
        # Wake during RPC, startup and delivery, including blocked media I/O.
        lost.events.register(changes.fd, select.EPOLLIN)
        stops = host.stops() + warsong._stops(receiver.output) + warsong._stops(root)
        stops += [state / "STOP", directory / "WITHDRAWN"]
        stop = stack.enter_context(warsong._termination())
        stack.enter_context(stop.watch(stops, lost))

        def check():
            changes.check()
            warsong._check(parent, receivers)
            require(not stop.is_set() and terminal._clear(stops)
                    and pvp._version(source.lstat()) == version, "observer selection retired")
            lost.check()

        check()
        pid = _describe(b, lost)
        lost.watch(stack, pid)
        _verify(b, pid, lost)
        evidence = dict(alias=ALIAS, bindingInode=version[1], bindingUpdated=version[3])
        with (directory / "source.json").open("x") as stream:
            os.fchmod(stream.fileno(), 0o600)
            json.dump(evidence, stream)
        check()
        require(terminal._clear([release]), "PVP already released")
        recorder = stack.enter_context(_recorder(state, directory, spec, b))
        lost.watch(stack, recorder.pid)
        work = _await_recording(root, lost.events.fileno(), check)
        _entry(work, b["mapId"])
        check()
        require(_describe(b, lost) == pid, "replaced observer")
        _verify(b, pid, lost)
        check()
        require(terminal._clear([release]), "PVP already released")
        # The bridge verifies active match, exact map, subscription and
        # player on each filtered read. Keep the same pin for sound even
        # with no statistics, including the two neutral-label maps.
        stats = b["mapId"] == 489 and getattr(spec, "team_stats", False)
        sound = None
        if (getattr(spec, "scene_audio", False)
                and _sound_kit(spec.package, read(spec.package / "manifest.json"))):
            from .gpu_audio import SceneAudio
            sound = SceneAudio()
        view = View(b["port"], b["characterGuid"], b["sessionId"]) if stats or sound is not None else None

        def attest(original, status):
            # The filtered viewer brackets every read with describe, validates
            # the body, rejects map changes, and advances sceneThroughUtcNs
            # only on success. Do not put blocking RPC in the delivery lock.
            check()
            require(original == evidence, "wrong camera evidence")
            sample = _coverage(status, recorder.pid, generation, coverage)
            if view is not None:
                return replace(sample, map_id=b["mapId"], view=view, bridge_pid=pid, team_stats=stats)
            return sample

        confirmed = False

        def offer(block, target, verify, revoked):
            nonlocal confirmed
            receiver.offer(block, target, verify, revoked)
            if not confirmed and not terminal._clear([release]):
                verify()
                control = cli.Camera(host, LANE)
                info = target.lstat()
                require(control.args == (str(target), (info.st_dev, info.st_ino), block.take,
                                         block.origin, "owner-stop"), "unconfirmed camera control")
                verify()
                confirmed = True
                print("Confirmed fresh PVP control at sequence", block.sequence, flush=True)
            if block.sequence in (0, 1, 2):
                print("Sealed", block.sequence, "origin", block.origin,
                      "first UTC ns", block.rows[0][2:4], "last UTC ns", block.rows[-1][2:4],
                      "distinct readbacks", len({r[0] for r in block.rows}), flush=True)

        def gap(reason, sequence, slot):
            if reason == "delivery withdrawn":
                lost.withdraw()

        # Only this standalone process registers the filtered alias during
        # its guarded call. Stage and the block extractor use this same table
        # to choose the directory, recorder name and literal "PvP camera".
        if LANE not in aliases:
            aliases[LANE] = ALIAS
            stack.callback(aliases.pop, LANE)
        require(aliases[LANE] == ALIAS, "incompatible PVP alias")
        stack.enter_context(receiver)
        options = {} if source_fd is None else {"source_fd": source_fd}
        if sound is not None:
            options["sound"] = sound
        try:
            stage(directory, receivers, receiver.output, attest=attest, loss_fd=lost.events.fileno(),
                  offer=offer, withdraw=receiver.withdraw, report_gap=gap, **options)
        except SourceWithdrawn:
            require(source_fd is not None and confirmed and recorder.poll() is None
                    and os.eventfd_read(source_fd) == 1, "unconfirmed observer withdrawal")
        else:
            require(source_fd is None, "unexpected delivery end")
    # stop.watch drains marker events even while the recorder is closing.
    # A transient generation hold or a signal must end the entire handoff.
    if source_fd is not None:
        _handoff_clear(stop, stops)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("receivers", type=Path)
    parser.add_argument("package", type=Path)
    parser.add_argument("shared_data", type=Path)
    parser.add_argument("address", help="isolated viewer loopback address")
    parser.add_argument("--team-stats", action=argparse.BooleanOptionalAction, default=True,
                        help="use verified nearby counts on Warsong, otherwise preserve the original picture")
    parser.add_argument("--scene-audio", action="store_true",
                        help="request isolated renderer evidence on a compatible battleground recorder")
    parser.add_argument("--handoff-fd", type=int, help=argparse.SUPPRESS)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        run(args)
    except Exception as exc:
        # Never print private arguments, paths, responses or tracebacks.
        sys.exit(f"Camera ended ({type(exc).__name__}). Reconcile before another selection.")
