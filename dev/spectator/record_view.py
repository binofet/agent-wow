#!/usr/bin/env python3
"""Use the existing isolated spectator harness; no connection to the game realm."""
import argparse
import codecs
from collections import deque
from contextlib import ExitStack
from hashlib import sha256
from ipaddress import IPv4Address
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import signal
import socket
import struct
import subprocess
import sys
import time
from stat import S_ISREG
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


def camera_zoom(value):
    amount = int(value)
    if not 0 <= amount <= 20:
        raise argparse.ArgumentTypeError("expected a zoom-out amount from 0 to 20")
    return amount


def sound_volume(value):
    amount = float(value)
    if not 0 <= amount <= 1:
        raise argparse.ArgumentTypeError("expected a volume from 0 to 1")
    return amount


def dimensions(value, separator):
    match = re.fullmatch(rf"([1-9][0-9]{{0,4}}){separator}([1-9][0-9]{{0,4}})", value)
    if match is None:
        raise argparse.ArgumentTypeError(f"expected two positive numbers separated by {separator}")
    return tuple(int(part) for part in match.groups())


def frame_rate(value):
    number = int(value)
    if not 0 <= number <= 240:
        raise argparse.ArgumentTypeError("expected a frame rate from 0 to 240")
    return number


def output_width(value):
    number = int(value)
    if not 320 <= number <= 16384 or number % 2 != 0:
        raise argparse.ArgumentTypeError("expected an even output width from 320 to 16384")
    return number


def player_name(value):
    if not 1 <= len(value) <= 12 or not value.isalpha():
        raise argparse.ArgumentTypeError("expected a player name of 1 to 12 letters")
    return value


def loopback_address(value):
    message = "expected a numeric IPv4 loopback address"
    try:
        address = IPv4Address(value)
    except ValueError as error:
        raise argparse.ArgumentTypeError(message) from error
    if not address.is_loopback:
        raise argparse.ArgumentTypeError(message)
    return str(address)


parser = argparse.ArgumentParser(
    description="Record an isolated copied spectator with optional observed party chat.",
    epilog="Set WB_VIEWER_TEMPLATE to a prepared client copy. Optional dependency paths: "
           "WB_STEAM_ROOT, WB_PROTON, WB_STEAM_RUNTIME, WB_WINESERVER, WB_FFMPEG, WB_FFPROBE, WB_XVFB.",
)
parser.add_argument("name", type=player_name, help="watched WoW player name")
parser.add_argument("port", type=int, help="watched local Buddy RPC port")
parser.add_argument("guid", help="expected watched character GUID")
parser.add_argument("session", help="expected session ID, or auto for fresh binding in desktop mode or with --party-chat")
parser.add_argument("display_number", metavar="private|display_number|desktop|offscreen",
                    help="private or a display number for window capture, desktop for viewing, or opt-in offscreen GPU recording")
parser.add_argument("address", type=loopback_address, help="IPv4 loopback address for the synthetic realm")
parser.add_argument("--output-root", type=Path, default=Path(__file__).resolve().parent)
parser.add_argument("--record-desktop", action="store_true",
                    help="record the copied game window while watching it on the caller's desktop")
parser.add_argument("--detach", action="store_true",
                    help="start a private recorder in the background with a retained launcher log")
parser.add_argument("--observation-only", action="store_true",
                    help="private window with a public alias, filtered loopback port, exact GUID and session only")
parser.add_argument("--select-observation", action="store_true",
                    help="enter the one filtered character once on a fresh private viewer")
parser.add_argument("--full-game-ui", action="store_true",
                    help="retain the native game UI on a muted, offscreen World, West or PvP observation")
parser.add_argument("--party-chat", action="store_true", help="enable scoped observed party text and the matching copied viewer addon")
parser.add_argument("--event-feed", action="store_true",
                    help="show the watched Buddy's whispers, system lines, loot rolls, loot and money in the viewer chat frame")
packet_mode = parser.add_mutually_exclusive_group()
packet_mode.add_argument("--capture-viewer-wire", type=Path,
                         help="save replayable public synthetic scene frames to a new local NDJSON file")
packet_mode.add_argument("--observed-packets", type=Path, metavar="FRESH_LOCAL_FILE",
                         help="follow a fresh, private session-start packet capture from the watched Buddy")
parser.add_argument("--camera-zoom-out", type=camera_zoom, metavar="0..20",
                    help="initial zoom-out amount (default: 0 on the desktop, 10 on an isolated display)")
parser.add_argument("--camera-orbit", choices=("none", "left", "right"), default="none",
                    help="orbit once after entering the world, before the framing screenshot (default: none)")
parser.add_argument("--ui-source", type=Path, metavar="GAME_DIR",
                    help="copy the watched character's installed addons and local UI settings from this game directory")
parser.add_argument("--viewer-character", metavar="NAME",
                    help="the watched character's real name, under which the client keeps its settings")
parser.add_argument("--recount", action="store_true",
                    help="show the packaged Recount meter, fed only by the observed combat records")
parser.add_argument("--raid-groups", action="store_true",
                    help="open the client's own frames for all eight raid groups when the character is in a raid")
parser.add_argument("--scene-audio-fd", type=int)
parser.add_argument("--scene-audio", action="store_true",
                    help="request isolated full-UI PCM evidence, retaining silent video on unavailable proof")
parser.add_argument("--audio", choices=("none", "game"), default="none",
                    help="record copied-client audio only, or record silent video (default: none)")
parser.add_argument("--listen-game-audio", action="store_true",
                    help="let the desktop viewer play sound through the caller's audio defaults")
parser.add_argument("--sound-volume", type=sound_volume, metavar="0..1",
                    help="override the copied client's master volume in game-audio mode")
parser.add_argument("--preset", choices=("profile", "low-cost"), default="profile",
                    help="use saved rendering settings or choose reduced viewport and frame rates explicitly")
parser.add_argument("--render-backend", choices=("software", "dxvk"), default="software",
                    help="choose the copied client's software renderer or Proton's Vulkan renderer")
parser.add_argument("--render-device", help="select a Vulkan device by name substring with --render-backend dxvk; "
                                             "offscreen needs the exact NVIDIA device name and defaults to the RTX 4090")
parser.add_argument("--shared-data", type=Path, metavar="DIR",
                    help="offscreen only: link game assets from one shared read-only copy instead of copying them per stream")
parser.add_argument("--shared-prefix", type=Path, metavar="DIR",
                    help="offscreen only: link the Wine prefix's Windows system files from one shared read-only copy; "
                         "the stream keeps its own registry, drive mappings and user folder")
parser.add_argument("--spool-dir", type=Path, metavar="NEW_DIR",
                    help="offscreen only: write the encoded video and audio here as a transient feed for a live tap "
                         "(dev/stream-director); nothing is finalized into the output root")
size = parser.add_mutually_exclusive_group()
size.add_argument("--viewport", type=lambda value: dimensions(value, "x"), metavar="WIDTHxHEIGHT",
                  help="request an exact copied-client viewport")
size.add_argument("--aspect", type=lambda value: dimensions(value, ":"), metavar="WIDTH:HEIGHT",
                  help="fit the requested aspect at the profile or preset width")
parser.add_argument("--render-fps", type=frame_rate, help="override the in-game FPS cap (0 means uncapped)")
parser.add_argument("--background-fps", type=frame_rate, help="override the inactive-window FPS cap")
parser.add_argument("--record-fps", type=frame_rate, help="video sampling rate (default 30, or 24 for low-cost)")
parser.add_argument("--record-width", type=output_width, help="scale recording to this width without stretching")
parser.add_argument("--startup-wait-scale", type=float, default=3, metavar="FACTOR",
                    help="multiply every start-up wait by this factor (1-20, default 3); a loaded machine starts slowly")
parser.add_argument("--selection-fd", type=int, help=argparse.SUPPRESS)
args = parser.parse_args()
PACKAGE = Path(__file__).resolve().parent
ROOT = args.output_root.resolve()
NAME, PORT, GUID, SESSION = args.name, str(args.port), args.guid, args.session
DISPLAY_NUMBER, ADDRESS = args.display_number, args.address
DESKTOP = DISPLAY_NUMBER == "desktop"
OFFSCREEN = DISPLAY_NUMBER == "offscreen"
FILTERED_GPU = OFFSCREEN and args.observation_only and args.select_observation
PRIVATE = DISPLAY_NUMBER == "private" or FILTERED_GPU
OWNED_WINDOW = DESKTOP or PRIVATE
RECORD_WINDOW = args.record_desktop or PRIVATE and not FILTERED_GPU
RECORDING = not DESKTOP or args.record_desktop
if args.select_observation and not args.observation_only:
    parser.error("--select-observation requires --observation-only")
if args.scene_audio_fd is not None:
    if not args.scene_audio or args.scene_audio_fd < 3 or args.detach:
        parser.error("scene audio endpoint requires a directly owned launcher")
    with socket.socket(fileno=os.dup(args.scene_audio_fd)) as endpoint:
        if endpoint.family != socket.AF_UNIX or endpoint.type != socket.SOCK_SEQPACKET:
            parser.error("invalid scene endpoint")
        endpoint.getpeername()
    os.set_inheritable(args.scene_audio_fd, False)
if args.selection_fd is not None:
    # The owner chooses the character while the client already waits at its
    # login screen. The session is fixed at launch. Port and GUID arrive on
    # this pipe, once, as one JSON line. A running client ignores settings
    # files written after its start, so those hold for whoever is chosen.
    if (args.selection_fd < 3 or args.detach or not FILTERED_GPU or not args.full_game_ui or NAME != "PvP"
            or args.viewer_character):
        parser.error("--selection-fd requires a directly owned, filtered PvP recorder without a chosen character")
    os.set_inheritable(args.selection_fd, False)
if args.scene_audio and not args.full_game_ui:
    parser.error("--scene-audio requires --full-game-ui")
if args.full_game_ui:
    # The PvE filter retains the module runtime's aw- directory name.
    # Never accept a battleground session under a PvE alias or vice versa.
    pve = NAME in ("World", "West") and re.fullmatch(r"aw-[0-9]+", SESSION)
    pvp = NAME == "PvP" and re.fullmatch(r"spc1-[0-9a-f]{32}", SESSION)
    # A replayed SPC1 take may carry the game's own sound. The live PvE aliases stay muted.
    if not FILTERED_GPU or not (pve or pvp) or (args.audio != "none" and not pvp):
        parser.error("--full-game-ui requires a muted offscreen selection with a matching observer session")
if (args.recount or args.raid_groups) and args.selection_fd is None:
    if not args.full_game_ui or args.ui_source is not None:
        parser.error("--recount and --raid-groups require --full-game-ui and no --ui-source")
    if not re.fullmatch(r"[A-Za-z]{2,12}", args.viewer_character or ""):
        parser.error("--recount and --raid-groups require --viewer-character")
if args.observation_only and re.fullmatch(r"spc1-[0-9a-f]{32}", SESSION) and not args.full_game_ui:
    # No second way to record a WarcraftBuddy character: the game UI and the
    # real names it shows are part of every take.
    parser.error("a WarcraftBuddy selection records with --full-game-ui")
if args.observation_only:
    if (not PRIVATE or args.party_chat or args.event_feed or args.listen_game_audio or args.ui_source is not None
            or args.observed_packets is not None or args.capture_viewer_wire is not None):
        parser.error("--observation-only requires private mode without feeds, captures, UI import or playback")
    if (not 0 < args.port <= 65535 or SESSION in ("", "auto") or SESSION != SESSION.strip()
            or not re.fullmatch(r"[1-9][0-9]{0,14}", GUID) or int(GUID) >= 1 << 48):
        parser.error("--observation-only requires a filtered port, exact session and player GUID")
if args.camera_zoom_out is None:
    args.camera_zoom_out = 0 if DESKTOP else 10
if args.render_device is not None and (args.render_backend != "dxvk" or not args.render_device.strip()):
    parser.error("--render-device requires --render-backend dxvk and a nonempty device name")
if not OFFSCREEN and (args.shared_data is not None or args.shared_prefix is not None or args.spool_dir is not None):
    parser.error("--shared-data, --shared-prefix and --spool-dir apply only to offscreen GPU recording")
if DESKTOP:
    DISPLAY = os.environ.get("DISPLAY", "")
    if not re.fullmatch(r":[0-9]+(?:\.[0-9]+)?", DISPLAY):
        parser.error("desktop requires a local DISPLAY inherited from the desktop session")
elif PRIVATE or OFFSCREEN:
    DISPLAY = None
else:
    if not re.fullmatch(r"[0-9]+", DISPLAY_NUMBER):
        parser.error("expected private, a numeric X display, desktop, or offscreen")
    DISPLAY_NUMBER = DISPLAY_NUMBER.lstrip("0") or "0"
    DISPLAY = ":" + DISPLAY_NUMBER
if args.record_desktop and not DESKTOP:
    parser.error("--record-desktop requires desktop mode")
if args.detach and (not (PRIVATE or OFFSCREEN) or "--detach" not in sys.argv[1:]):
    parser.error("--detach requires private or offscreen mode and the full option name")
if args.audio == "game" and not RECORDING:
    parser.error("game-audio capture on the desktop requires --record-desktop")
if args.listen_game_audio and not DESKTOP:
    parser.error("--listen-game-audio requires desktop mode")
if args.sound_volume is not None and args.audio != "game":
    parser.error("--sound-volume requires --audio game")
if not 1 <= args.startup_wait_scale <= 20:
    parser.error("--startup-wait-scale must be between 1 and 20")
if args.record_fps == 0:
    parser.error("--record-fps must be positive")
if not RECORDING and (args.record_fps is not None or args.record_width is not None):
    parser.error("recording settings on the desktop require --record-desktop")
if args.observed_packets is not None:
    if not args.party_chat and SESSION in ("", "auto"):
        parser.error("--observed-packets requires an exact session ID without --party-chat")
    args.observed_packets = args.observed_packets.expanduser().resolve()
if FILTERED_GPU and args.spool_dir is not None:
    parser.error("filtered GPU recordings stay private, with no packet spool")
if OFFSCREEN and not FILTERED_GPU and (args.observed_packets is None or SESSION in ("", "auto")):
    parser.error("offscreen requires --observed-packets and the exact watched session ID; no alternate source is selected")
WORK = ROOT / ("view-" + NAME.lower())
if not (PACKAGE / "manifest.json").is_file():
    parser.error("stage a recorder instance with package_recorder.py before launching")
template = os.environ.get("WB_VIEWER_TEMPLATE")
if not template:
    parser.error("set WB_VIEWER_TEMPLATE to the prepared client copy")
TEMPLATE = Path(template).expanduser().resolve()
VIEWER = Path(os.environ.get("WB_OBSERVER_BINARY", PACKAGE / "observer-replay")).resolve()
ADDON = PACKAGE / "addons" / "WarcraftBuddySpectator"
FFMPEG = os.environ.get("WB_FFMPEG", "ffmpeg")
FFPROBE = os.environ.get("WB_FFPROBE", "ffprobe")
GPU_AUDIO_LIBRARY_PATH = os.environ.get("WB_GPU_AUDIO_LIBRARY_PATH")
XVFB = os.environ.get("WB_XVFB", "Xvfb")
STEAM = Path(os.environ.get("WB_STEAM_ROOT", Path.home() / ".local/share/Steam")).expanduser().resolve()
PROTON = Path(os.environ.get(
    "WB_PROTON", STEAM / "steamapps/common/Proton - Experimental/proton"
)).expanduser().resolve()
RUNTIME = Path(os.environ.get(
    "WB_STEAM_RUNTIME", STEAM / "steamapps/common/SteamLinuxRuntime_4/run"
)).expanduser().resolve()
WINESERVER = Path(os.environ.get(
    "WB_WINESERVER", PROTON.parent / "files/bin/wineserver"
)).expanduser().resolve()
children = {}
stop_signum = None


class RecordingEnded(Exception):
    def __init__(self, reason, **fields):
        super().__init__(reason)
        self.fields = {"reason": reason, **fields}


def stop(signum, _frame):
    global stop_signum
    if stop_signum is None:
        stop_signum = signum
        if observation_clock is not None and observation_clock.viewer is not None:
            observation_clock.viewer.cancel()


def spawn(role, args, logname, env, *, stdin=subprocess.DEVNULL, stdout_pipe=False, pass_fds=()):
    filtered = role == "observer" and observation_clock is not None
    with (WORK / logname).open("xb" if filtered else "wb") as file:
        if filtered:
            observation_clock.started_ns = time.time_ns()
            # Read the observer's file offset without moving it.
            # An unrelated append cannot supply a verification sample.
            observation_clock.writer = os.dup(file.fileno())
            if observation_clock.selected:
                observation_clock.watch = select.epoll()
                fd = observation_clock.watch.fileno()
                args = [*args, "--viewer-watch-fd", fd]
                pass_fds = (*pass_fds, fd)
        if role == "observer":
            # Pin the empty file before the first child write can race a rename.
            playback_log.previous = os.fstat(file.fileno())
            if playback_log.previous.st_size:
                raise RecordingEnded("feed_ended", detail="unexpected observer log data")
        process = subprocess.Popen([str(x) for x in args], cwd=WORK, env=env,
                                   stdin=stdin, stdout=subprocess.PIPE if stdout_pipe else file,
                                   stderr=file, start_new_session=True, pass_fds=pass_fds)
        children[role] = process
        return process


def start_private_display(env, video):
    auth = Path(env["XAUTHORITY"])
    # FamilyWild allows a private cookie before Xvfb chooses the display number.
    fields = (b"", b"", b"MIT-MAGIC-COOKIE-1", secrets.token_bytes(16))
    with auth.open("xb") as authority:
        authority.write(struct.pack(">H", 65535))
        for field in fields:
            authority.write(struct.pack(">H", len(field)) + field)
    read_fd, write_fd = os.pipe()
    try:
        try:
            size = f"{max(video.width, 1920)}x{max(video.height, 1080)}x24"
            display = spawn("display", [XVFB, "-screen", "0", size, "-nolisten", "tcp", "-auth", auth,
                                        "-displayfd", str(write_fd)], "xvfb.log", env, pass_fds=(write_fd,))
        finally:
            os.close(write_fd)
        wait_for(lambda: select.select([read_fd], [], [], 0)[0], 10, "private Xvfb did not announce a display")
        ready = os.read(read_fd, 32)
        if not re.fullmatch(rb"[0-9]+\n", ready):
            check_stop()
            raise RuntimeError("private Xvfb returned an invalid display number")
        return ":" + ready.strip().decode("ascii"), display.pid
    finally:
        os.close(read_fd)


def operator_request():
    request = {}
    if stop_signum is not None:
        request.update(signal=signal.Signals(stop_signum).name, signum=stop_signum)
    if (ROOT / "STOP_RECORDING").exists():
        request["marker"] = "STOP_RECORDING"
    return request


def exited_children():
    return {role: code for role, process in children.items() if (code := process.poll()) is not None}


class PlaybackLogError(ValueError):
    """Fixed check names only. Keep the private log out of the stop receipt."""


class ViewerEntry:
    """Consume ordered, complete records for the one selected viewer."""

    trace = re.compile(r"(?:viewer → replay|replay → viewer) [A-Z0-9_]+ \(0x[0-9a-f]+\)")

    def __init__(self):
        self.stage = "starting"
        self.focus = None
        self.synced = False

    def advance(self, expected, stage):
        if self.stage != expected:
            raise PlaybackLogError("ambiguous_viewer_entry")
        self.stage = stage

    def consume(self, line):
        if line.startswith("Loopback login "):
            if line != f"Loopback login {ADDRESS}:3724, playback {ADDRESS}:18085":
                raise PlaybackLogError("invalid_viewer_binding")
            self.advance("starting", "bound")
        elif line.startswith("Account OBSERVER"):
            match = re.fullmatch(r"Account OBSERVER, one-run password ([0-9A-F]{16})", line)
            if not match:
                raise PlaybackLogError("invalid_viewer_bootstrap")
            self.advance("bound", "ready")
            self.focus = match[1].lower().encode("ascii")
        elif line == "replay → viewer SMSG_AUTH_CHALLENGE (0x1ec)":
            self.advance("login", "challenge")
        elif line == "replay → viewer SMSG_CHAR_ENUM (0x3b)":
            self.advance("challenge", "listed")
        elif line == "viewer → replay CMSG_PLAYER_LOGIN (0x3d)":
            self.advance("selection", "selected")
        elif "Viewer attached live to " in line:
            if not re.fullmatch(rf"Viewer attached live to {re.escape(NAME)} in \S.*", line):
                raise PlaybackLogError("invalid_viewer_identity")
            self.advance("selected", "attached")
        elif line == "viewer → replay CMSG_TIME_SYNC_RESP (0x391)":
            if self.stage not in ("selected", "attached"):
                raise PlaybackLogError("ambiguous_viewer_entry")
            self.synced = True
        elif any(marker in line for marker in ("SMSG_AUTH_CHALLENGE", "SMSG_CHAR_ENUM",
                                               "CMSG_PLAYER_LOGIN", "CMSG_TIME_SYNC_RESP")):
            raise PlaybackLogError("invalid_viewer_entry")
        elif (self.stage in ("starting", "bound", "ready", "login")
              or not self.trace.fullmatch(line) and line != "replay → viewer SMSG_CLIENT_CONTROL_UPDATE (local input off)"):
            raise PlaybackLogError("invalid_viewer_record")


class ObservationClock:
    """Intersect completed window writes with successful viewer samples.

    This is a receiver observation only. Neither the source owner's clearance
    nor the encoded segment's timing and masking can be inferred from it.
    """
    def __init__(self):
        self.offset = 0
        self.viewer = None
        self.selected = ViewerEntry() if args.select_observation else None
        self.started_ns = 0
        self.writer = None
        self.complete = False
        self.watch = None
        self.connected = False
        self.slots = None
        self.verified_ns = 0
        self.last_pts = -1
        self.last_elapsed_ns = -1
        self.fields = {"firstUncoveredFrame": 0}

    def close(self):
        if self.watch is not None:
            self.watch.close()
        if self.writer is not None:
            os.close(self.writer)
            self.writer = None

    def verify_connection(self):
        # viewer_watch_linux.go registers the accepted socket, the listener
        # and a lifetime event in our private epoll set. Nothing is consumed
        # or cached. Even an unchanged log requires fresh kernel evidence.
        if self.watch is None:
            raise PlaybackLogError("missing_viewer_watch")
        events = self.watch.poll(0)
        if not events and not self.connected and self.selected.stage in ("starting", "bound", "ready", "login"):
            return
        if any(tag == 2 for tag, _ in events):
            raise PlaybackLogError("private_viewer_replaced")
        if events != [(1, select.EPOLLIN)]:
            raise PlaybackLogError("private_viewer_disconnected")
        if self.selected.stage in ("starting", "bound", "ready"):
            raise PlaybackLogError("unsolicited_viewer")
        self.connected = True

    def update(self, log, path):
        verified = self.verified_ns
        now = time.time_ns()
        if verified > now:
            raise PlaybackLogError("invalid_observation_clock")
        self.complete = not playback_log.partial and not playback_log.decoder.getstate()[0]
        # Only LF completes a Go log record. Inspect every sample in order,
        # so a later good sample cannot hide a regression or an invalid one.
        for raw in log.split("\n")[:-1]:
            line = re.sub(r"^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} ", "", raw)
            if "Observation verified" in line:
                match = re.fullmatch(r"Observation verified ([1-9][0-9]{0,18})", line)
                if not match or self.selected and self.selected.stage != "attached":
                    raise PlaybackLogError("invalid_observation")
                sample = int(match[1])
                if not self.started_ns <= sample <= now or sample <= verified:
                    raise PlaybackLogError("invalid_observation_clock")
                verified = sample
            elif self.selected:
                self.selected.consume(line)
        if self.writer is not None:
            written = os.lseek(self.writer, 0, os.SEEK_CUR)
            size = os.fstat(self.writer).st_size
            if written < playback_log.previous.st_size or size < written:
                raise PlaybackLogError("writer_position_changed")
            # A concurrent append might be a withdrawal. Read its records
            # on the next check before issuing input or confirming frames.
            self.complete &= size == playback_log.previous.st_size
        if self.selected:
            self.verify_connection()
        self.verified_ns = verified
        if FILTERED_GPU or not path.exists() and not self.offset:
            return
        with path.open("rb") as rows:
            if os.fstat(rows.fileno()).st_size < self.offset:
                raise RuntimeError("Frame clock was truncated")
            rows.seek(self.offset)
            while (line := rows.readline()).endswith(b"\n"):
                utc, pts, elapsed_ns = map(int, line.split(b","))
                if (utc <= self.fields.get("viewerThroughUtcNs", 0) or pts <= self.last_pts
                        or elapsed_ns <= self.last_elapsed_ns or not self.offset and (pts or elapsed_ns)):
                    raise RuntimeError("Invalid frame clock")
                if utc > self.verified_ns:
                    break  # Revisit this frame only after another verified scene.
                self.fields.setdefault("firstFrameUtcNs", utc)
                if self.slots is not None:
                    # The row count is never a slot number after a gap. Only
                    # whole aligned cuts within a continuous range can qualify.
                    self.fields.update(self.slots.confirm(elapsed_ns, utc - self.fields["firstFrameUtcNs"], pts))
                self.fields["viewerThroughUtcNs"] = utc
                self.fields["firstUncoveredFrame"] += 1
                self.last_pts = pts
                self.last_elapsed_ns = elapsed_ns
                self.offset = rows.tell()


observation_clock = ObservationClock() if args.observation_only else None


class PlaybackLog:
    """Follow the one observer's output from byte zero for this recording."""

    terminal_line = re.compile(r"(?m)^(?:[0-9/]+ [0-9:]+ )?"
                               r"(observed source session ended|observed local viewer disconnected)$")

    write_wait = .5  # Seconds.

    def __init__(self):
        self.previous = None
        self.boundary = b""
        self.history = sha256()
        self.decoder = codecs.getincrementaldecoder("utf-8")()
        self.partial = ""
        self.terminal = None

    @staticmethod
    def check_append(old, new):
        """Return whether timestamps changed without visible growth."""
        if not S_ISREG(new.st_mode):
            raise PlaybackLogError("not_regular")
        if old is None:
            return False
        if not os.path.samestat(old, new):
            raise PlaybackLogError("replaced")
        if new.st_size < old.st_size:
            raise PlaybackLogError("shortened")
        if new.st_mtime_ns < old.st_mtime_ns or new.st_ctime_ns < old.st_ctime_ns:
            raise PlaybackLogError("time_regressed")
        return new.st_size == old.st_size and (new.st_mtime_ns != old.st_mtime_ns
                                               or new.st_ctime_ns != old.st_ctime_ns)

    def verify_growth(self, path, fd, after, offset, added):
        # A stat during a write can see the timestamp before the new size, and
        # a busy machine can pause the writer right there. Give it a moment.
        # Only resolve this ambiguity with positive growth and an exact
        # prefix check. A stable metadata-only change still ends the feed.
        deadline = time.monotonic() + self.write_wait
        while True:
            grown = path.lstat()
            self.check_append(after, grown)
            if grown.st_size > offset + len(added):
                break
            if time.monotonic() >= deadline:
                raise PlaybackLogError("metadata_only")
            time.sleep(.002)
        previous = sha256()
        pos = 0
        while pos < offset:
            size = min(grown.st_blksize, offset - pos)
            block = os.pread(fd, size, pos)
            if len(block) != size:
                raise PlaybackLogError("short_read")
            previous.update(block)
            pos += size
        if previous.digest() != self.history.digest():
            raise PlaybackLogError("prefix_changed")
        tail = os.pread(fd, grown.st_size - offset, offset)
        if len(tail) != grown.st_size - offset or not tail.startswith(added):
            raise PlaybackLogError("append_changed")
        # The next write may have begun. The next read verifies that one.
        self.check_append(grown, path.lstat())
        return grown, tail

    def read(self, path, *, final=False):
        # The observer inherits a single sequential output file. Never follow a
        # replacement or silently seek past a gap, even on truncate and regrow.
        def regular_file(name, flags):
            return os.open(name, flags | os.O_NOFOLLOW | os.O_NONBLOCK)

        with open(path, "rb", buffering=0, opener=regular_file) as stream:
            current = os.fstat(stream.fileno())
            changed = self.check_append(self.previous, current)
            offset = self.previous.st_size if self.previous else 0
            start = offset - len(self.boundary)
            data = os.pread(stream.fileno(), current.st_size - start, start)
            after = path.lstat()
            changed |= self.check_append(current, after)
            if final and after.st_size != current.st_size:
                raise PlaybackLogError("growth_after_exit")
            if len(data) != current.st_size - start:
                raise PlaybackLogError("short_read")
            if not data.startswith(self.boundary):
                raise PlaybackLogError("boundary_changed")
            added = data[len(self.boundary):]
            if changed:
                if final:
                    raise PlaybackLogError("metadata_only")
                current, added = self.verify_growth(path, stream.fileno(), after, offset, added)

        # Only new bytes enter the decoder, including on a verified append.
        text = self.decoder.decode(added, final=final)
        self.history.update(added)
        self.previous = current
        self.boundary = (self.boundary + added)[-current.st_blksize:]
        if not text and not final:
            return ""
        if observation_clock is not None:
            log = (self.partial + text).replace("\r\n", "\n")
            if "\r" in log[:-1] or "\x00" in log:
                raise PlaybackLogError("invalid_record")
        else:
            log = self.partial + text.replace("\r\n", "\n").replace("\r", "\n")
        complete = log.rfind("\n") + 1
        # A live partial "observed source session ended" can still grow into
        # either packet failure. An observer exit settles even an unchanged
        # tail. Retain the first terminal across recoverable desktop exits.
        if self.terminal is None and args.observed_packets is not None:
            match = self.terminal_line.search(log, 0, len(log) if final else complete)
            if match:
                self.terminal = match[1]
        self.partial = log[complete:]
        if observation_clock is not None and final and self.partial:
            raise PlaybackLogError("incomplete_record")
        if len(self.partial) > current.st_blksize:
            if observation_clock is not None:
                raise PlaybackLogError("incomplete_record")
            # A long unfinished line must not become a second growing log.
            # Collapse only the optional date/time at the true line start.
            line = re.sub(r"^[0-9/]+", "0", self.partial)
            line = re.sub(r"^0 [0-9:]+", "0 0", line)
            # All literal markers fit in one block. A clipped suffix must
            # never turn an embedded terminal into an anchored one.
            self.partial = line if len(line) <= current.st_blksize else "!" + line[-current.st_blksize:]
        return log


playback_log = PlaybackLog()


def check_stop(logfile=None):
    request = operator_request()
    exited = exited_children()
    if args.scene_audio:
        # Optional, silent scene plumbing is never a picture dependency.
        # Keep the children registered for normal owned cleanup.
        for role in ("audio_graph", "audio_policy", "audio_pulse", "scene_reader"):
            exited.pop(role, None)
    if exited:
        request["exitedChildren"] = exited
    if PRIVATE and "display" in exited:
        raise RecordingEnded("display_exit", child="display", returncode=exited["display"], **request)
    detail = None
    if logfile is not None:
        failures = ("live buddy feed stopped", "buddy session changed")
        if observation_clock is not None:
            failures += ("Observation map transition",)
            if args.select_observation:
                failures += ("viewer connection:",)
                if observation_clock.viewer is not None and not request:
                    observation_clock.viewer.verify()
        try:
            log = playback_log.read(logfile, final="observer" in exited)
            if observation_clock is not None:
                log_before_loss = log
                for failure in failures:
                    log_before_loss = log_before_loss.partition(failure)[0]
                observation_clock.update(log_before_loss, WORK / "frame-clock.csv")
        except (OSError, ValueError) as error:
            if isinstance(error, PlaybackLogError):
                request["observerLogCheck"] = str(error)
            elif isinstance(error, UnicodeDecodeError):
                request["observerLogCheck"] = "invalid_utf8"
            else:
                request["observerLogCheck"] = "io_error"
            raise RecordingEnded("feed_ended", detail="unverifiable observer log", **request) from None
        if args.observed_packets is not None:
            failures += (
                "observed source session ended with an incomplete packet prefix",
                "observed source session ended without a terminal packet record",
                "observed capture exceeded its byte or record limit",
                "observed capture record ",
                "invalid observed ",
            )
            detail = playback_log.terminal
        for message in failures:
            if message in log:
                raise RecordingEnded("feed_ended", detail=message, **request)
    if detail == "observed local viewer disconnected" and exited.get("observer", 0) == 0:
        raise RecordingEnded("viewer_disconnected", detail=detail, **request)
    for role, returncode in exited.items():
        if detail == "observed source session ended" and role == "observer" and returncode == 0:
            continue
        if OWNED_WINDOW and role == "renderer" and returncode == 0:
            raise RecordingEnded("viewer_exit", child=role, returncode=returncode, **request)
        if RECORD_WINDOW and role == "desktop_capture" and returncode == 0:
            raise RecordingEnded("viewer_window_closed", child=role, returncode=returncode, **request)
        raise RecordingEnded("child_exit", child=role, returncode=returncode, **request)
    if detail == "observed source session ended":
        raise RecordingEnded("observed_source_ended", detail=detail, **request)
    if args.select_observation:
        # A stop may have arrived during the log and X11 round trips above.
        request.update(operator_request())
    if "signum" in request:
        raise RecordingEnded("signal", **request)
    if "marker" in request:
        raise RecordingEnded("stop_marker", **request)


def wait_for(predicate, seconds, description, logfile=None):
    deadline = None if seconds is None else time.monotonic() + seconds * args.startup_wait_scale
    while True:
        check_stop(logfile)
        if predicate():
            return
        if deadline is not None and time.monotonic() >= deadline:
            raise RuntimeError(description)
        time.sleep(.25)


def status(phase, **fields):
    kind = "observed-packets-offscreen-gpu" if OFFSCREEN else ("observed-scene-spectator-desktop" if DESKTOP else "observed-scene-spectator-video")
    if FILTERED_GPU:
        kind = "observed-scene-spectator-gpu"
    value = {"at": time.time(), "character": NAME, "kind": kind,
             "limitation": "Scene coverage and animation fidelity require native visual verification", "phase": phase, **fields}
    if observation_clock is not None:
        value.update(observationOnly=True, **observation_clock.fields)
    temporary = WORK / ".recording-status.json.tmp"
    temporary.write_text(json.dumps(value, indent=2) + "\n")
    temporary.replace(WORK / "recording-status.json")
    try:
        print(json.dumps(value), flush=True)
    except BrokenPipeError:
        pass


def stop_child(process, signum, timeout):
    result = {"action": signal.Signals(signum).name, "returncode": process.poll()}
    if result["returncode"] is not None:
        result["action"] = "already_exited"
        return result
    try:
        process.send_signal(signum)
        result["returncode"] = process.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        result["returncode"] = process.poll()
        if result["returncode"] is None:
            result["error"] = f"still running after {timeout} seconds"
    except OSError as error:
        result["returncode"] = process.poll()
        if result["returncode"] is None:
            result["error"] = str(error)
    return result


def flush_encoder(encoder, *, canceled_before_encoder_output=False, desktop_eof=False):
    flush = stop_child(encoder, signal.SIGINT, 10)
    if flush["action"] == "already_exited" and not (desktop_eof and flush["returncode"] == 0):
        flush["error"] = f"encoder exited before requested flush with code {flush['returncode']}"
    elif (flush["returncode"] not in (0, 255, None)
          and not (canceled_before_encoder_output and flush["returncode"] == -signal.SIGINT)):
        flush["error"] = f"encoder flush returned {flush['returncode']}"
    if "error" not in flush:
        try:
            with (WORK / "encoder.log").open(errors="replace") as lines:
                if any(re.match(r"^(?:\[[^\]]+\] )?\[(?:error|fatal)\] ", line) for line in lines):
                    flush["error"] = "encoder reported an error; see encoder.log"
        except OSError as error:
            flush["error"] = f"cannot verify encoder.log: {error}"
    return flush


def cleanup(env, *, canceled_before_encoder_output=False, desktop_eof=False):
    outcomes = {}
    if observation_clock is not None:
        observation_clock.close()
    if "encoder" in children:
        encoder = children["encoder"]
        outcomes["encoder_flush"] = flush_encoder(encoder, canceled_before_encoder_output=canceled_before_encoder_output,
                                                  desktop_eof=desktop_eof)
        if encoder.poll() is None:
            outcomes["encoder"] = stop_child(encoder, signal.SIGTERM, 5)

    # Full-UI WarcraftBuddy takes have a single watched world connection.
    # Killing Wine first closes that connection and makes the observer exit
    # with EOF (1) before we can reap it. GPU finalization has already run.
    # Keep the exact first outcome, including an unexpected earlier exit.
    if FILTERED_GPU and args.full_game_ui and NAME == "PvP" and "observer" in children:
        outcomes["observer"] = stop_child(children["observer"], signal.SIGTERM, 5)

    prefix = WORK / ".proton/pfx"
    if "renderer" in children and prefix.is_dir():
        wine_env = env.copy()
        wine_env["WINEPREFIX"] = str(prefix)
        wine = {"action": "stop_owned_prefix"}
        outcomes["wineserver"] = wine
        try:
            completed = subprocess.run([WINESERVER, "-k"],
                                       env=wine_env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                       timeout=5)
            wine["returncode"] = completed.returncode
            if completed.returncode != 0:
                wine["error"] = "wineserver returned nonzero"
        except (OSError, subprocess.TimeoutExpired) as error:
            wine["error"] = str(error)

    for role, process in reversed(children.items()):
        if role != "encoder" and role not in outcomes:
            outcomes[role] = stop_child(process, signal.SIGTERM, 5)
            if role == "private_watch" and outcomes[role]["returncode"] not in (0, -signal.SIGTERM):
                outcomes[role]["error"] = "private viewer monitor failed"
    if args.capture_viewer_wire is not None and "observer" in children:
        try:
            with (WORK / ".viewer-playback.log").open(errors="replace") as lines:
                if any(" viewer wire capture:" in line for line in lines):
                    outcomes["wire_capture"] = {"error": "observer reported a wire capture failure; see .viewer-playback.log"}
        except OSError as error:
            outcomes["wire_capture"] = {"error": f"cannot verify .viewer-playback.log: {error}"}
    return outcomes


def verify_package():
    manifest = json.loads((PACKAGE / "manifest.json").read_text())
    expected = manifest["builds"]["observer"]["sha256"]
    if sha256(VIEWER.read_bytes()).hexdigest() != expected:
        raise RuntimeError("The observer binary does not match the spectator package")
    for addon_name in ("RecorderCamera.lua", "WarcraftBuddySpectator.lua", "WarcraftBuddySpectator.toc"):
        addon_path = ADDON / addon_name
        key = f"addons/WarcraftBuddySpectator/{addon_name}"
        if sha256(addon_path.read_bytes()).hexdigest() != manifest["addonFiles"][key]:
            raise RuntimeError(f"The copied addon pin does not match {addon_name}")
    if args.recount:
        listed = {name: want for name, want in manifest["addonFiles"].items() if name.startswith("addons/Recount/")}
        found = {path.relative_to(PACKAGE).as_posix(): sha256(path.read_bytes()).hexdigest()
                 for path in (PACKAGE / "addons/Recount").rglob("*") if path.is_file()}
        if "addons/Recount/Recount.toc" not in listed or listed != found:
            raise RuntimeError("The packaged Recount does not match the spectator package")
    for needed, name in ((args.ui_source is not None or args.recount or args.raid_groups, "ui_profile.py"),
                         (args.audio == "game", "audio_capture.py"),
                         (OWNED_WINDOW, "desktop_capture.py"),
                         (True, "video_settings.py"), (not OWNED_WINDOW and not OFFSCREEN, "isolated_input.py"),
                         (OFFSCREEN, "gpu_capture.py"), (OFFSCREEN and args.audio == "game", "gpu_audio.py")):
        if needed and sha256((PACKAGE / name).read_bytes()).hexdigest() != manifest["launcherFiles"][name]:
            raise RuntimeError(f"{name} does not match the spectator package")
    if OFFSCREEN:
        from gpu_capture import GPU_FILES, verify_runtime
        expected_files = {f"gpu/{name}" for name in GPU_FILES}
        if set(manifest.get("gpuFiles", {})) != expected_files:
            raise RuntimeError("stage this instance with the built offscreen GPU backend")
        for name, expected in manifest["gpuFiles"].items():
            if sha256((PACKAGE / name).read_bytes()).hexdigest() != expected:
                raise RuntimeError(f"{name} does not match the GPU package")
        verify_runtime(manifest, PROTON, WINESERVER)


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        raise RuntimeError("The local viewer input redirected the binding check")


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise RuntimeError("Ambiguous local viewer binding")
    return fields


def bind_viewer_session():
    if not 0 < args.port <= 65535:
        raise RuntimeError("Expected a numeric local Buddy RPC port")
    opener = build_opener(ProxyHandler({}), NoRedirect())

    def read(method, params):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
        request = Request(f"http://127.0.0.1:{args.port}/rpc", body, {"Content-Type": "application/json"})
        with opener.open(request, timeout=3) as response:
            reply = json.loads(response.read(1 << 20), object_pairs_hook=unique_fields)
        if not isinstance(reply, dict) or reply.get("jsonrpc") != "2.0":
            raise RuntimeError("Invalid local viewer reply")
        result = reply.get("result")
        if (type(reply.get("id")) is not int or reply["id"] != 1
                or reply.get("error") is not None or not isinstance(result, dict)):
            raise RuntimeError(f"The local Buddy endpoint rejected {method}")
        if method == "session.describe" and (result.get("observationOnly") is True) != args.observation_only:
            raise RuntimeError("Filtered input and --observation-only must be used together")
        return result

    identity = read("session.describe", {})
    current = identity.get("sessionId")
    if identity.get("characterGuid") != GUID or not isinstance(current, str) or not current:
        raise RuntimeError("The local read-only Buddy endpoint does not identify the expected character")
    if SESSION != "auto" and SESSION != current:
        raise RuntimeError("The supplied session no longer matches the watched character")
    if args.party_chat:
        feed = read("session.visual_events", {"includePartyChat": True})
        if feed.get("partyChat") is not True or feed.get("characterGuid") != GUID or feed.get("events"):
            raise RuntimeError("The watched Core did not confirm the metadata-only party chat feed")
    identity = read("session.describe", {})
    if identity.get("characterGuid") != GUID or identity.get("sessionId") != current:
        raise RuntimeError("The watched character session changed during spectator setup")
    return current


def omit_template_spectator(path, names):
    if args.ui_source is not None and Path(path) == TEMPLATE / "Interface":
        return ["AddOns"]
    if Path(path) == TEMPLATE / "Interface" / "AddOns":
        return ["WarcraftBuddySpectator"]
    return []


def scene_sound_config(config, enabled):
    # Only the copied observer. Never inherit a device or a voice setting.
    settings = dict(EnableVoiceChat=0, EnableMicrophone=0, InboundChatVolume=0,
                    OutboundChatVolume=0, Sound_EnableMusic=0, Sound_MusicVolume=0,
                    Sound_EnableAllSound=int(enabled), Sound_EnableSFX=int(enabled),
                    Sound_EnableAmbience=int(enabled), Sound_MasterVolume=1,
                    Sound_SFXVolume=1, Sound_AmbienceVolume=1)
    remove = {key.lower() for key in settings}
    remove.update(("sound_outputdrivername", "sound_outputdriverindex",
                   "sound_voicechatinputdriverindex", "sound_voicechatoutputdriverindex"))
    lines = []
    for line in config.splitlines():
        match = re.match(r"(?i)^\s*SET\s+(\w+)\b", line)
        if not match or match[1].lower() not in remove:
            lines.append(line)
    lines.extend(f'SET {key} "{value}"' for key, value in settings.items())
    return "\n".join(lines) + "\n"


def copied_sound_config(config):
    controls = {
        "sound_enableallsound", "sound_enablesfx", "sound_enablemusic", "sound_enableambience",
        "sound_mastervolume", "sound_sfxvolume", "sound_musicvolume", "sound_ambiencevolume",
    }
    device_keys = {"sound_outputdrivername", "sound_outputdriverindex"}
    if args.ui_source is not None:
        source = args.ui_source / "WTF" / "Config.wtf"
        if source.is_symlink() or source.parent.is_symlink():
            raise RuntimeError("The regular client's sound settings path is a symbolic link")
        original = source.read_text(errors="replace")
    else:
        original = config

    retained = []
    for line in config.splitlines():
        match = re.match(r"(?i)^SET (\w+)\s", line)
        if not match or match[1].lower() not in controls | device_keys:
            retained.append(line)
    settings = {"sound_enableallsound": "1", "sound_enablesfx": "1",
                "sound_enablemusic": "1", "sound_enableambience": "1"}
    for line in original.splitlines():
        match = re.fullmatch(r'(?i)SET (\w+) "([0-9.]+)"', line)
        if match and match[1].lower() in controls:
            settings[match[1].lower()] = match[2]
    if args.full_game_ui:
        # The viewer template keeps sound off. A full-UI take with --audio game is asked for its sound.
        settings.update(sound_enableallsound="1", sound_enablesfx="1", sound_enableambience="1", sound_enablemusic="1")
    if args.sound_volume is not None:
        settings["sound_mastervolume"] = str(args.sound_volume)
    retained.extend(f'SET {key} "{value}"' for key, value in settings.items())
    return "\n".join(retained) + "\n"


def prepare(env, video):
    global SESSION
    if args.capture_viewer_wire is not None:
        args.capture_viewer_wire = args.capture_viewer_wire.resolve()
        if args.capture_viewer_wire.exists():
            raise RuntimeError("Choose a new file for the synthetic viewer wire capture")
    if args.selection_fd is None and args.observed_packets is None and (
            OWNED_WINDOW or args.party_chat or args.capture_viewer_wire is not None):
        SESSION = bind_viewer_session()
    (WORK / ".proton").mkdir(mode=0o700)
    (WORK / ".runtime").mkdir(mode=0o700)
    for item in TEMPLATE.iterdir():
        if item.is_file() and item.suffix.lower() in (".exe", ".dll"):
            if OFFSCREEN and item.name.lower() in ("d3d9.dll", "wb-dxvk-d3d9.dll", "wb-scoped-input.exe"):
                continue  # These are supplied only by the pinned backend/runtime stage.
            shutil.copy2(item, WORK / item.name)
    if OFFSCREEN:
        from gpu_capture import copy_game_data
        copy_game_data(TEMPLATE, WORK, ADDRESS, args.shared_data.resolve() if args.shared_data else None)
    else:
        (WORK / "Data").mkdir()
        for item in (TEMPLATE / "Data").iterdir():
            if item.is_dir() and (item / "realmlist.wtf").exists():
                local = WORK / "Data" / item.name
                local.mkdir()
                for asset in item.iterdir():
                    if asset.name != "realmlist.wtf":
                        (local / asset.name).symlink_to(asset, target_is_directory=asset.is_dir())
                (local / "realmlist.wtf").write_text(f'SET realmlist "{ADDRESS}"\nSET patchlist "{ADDRESS}"\n')
            else:
                (WORK / "Data" / item.name).symlink_to(item, target_is_directory=item.is_dir())
    shutil.copytree(TEMPLATE / "Interface", WORK / "Interface", symlinks=not OFFSCREEN, ignore=omit_template_spectator)
    addon_copy = WORK / "Interface" / "AddOns" / "WarcraftBuddySpectator"
    shutil.copytree(ADDON, addon_copy)
    if args.recount:
        shutil.copytree(PACKAGE / "addons/Recount", WORK / "Interface/AddOns/Recount")
    open_recount = "true" if args.ui_source is not None or args.recount else "false"
    capture_screenshot = "false" if OWNED_WINDOW or OFFSCREEN else "true"
    hide_controls = "true" if OFFSCREEN else "false"
    recount_placement = '"bottom-right"' if OFFSCREEN else "nil"
    recount_profile = '"Viewer"' if args.recount and args.selection_fd is not None else "nil"
    raid_groups = "nil"
    if args.raid_groups and args.selection_fd is not None:
        from ui_profile import lua_literal, raid_group_positions
        raid_groups = lua_literal(raid_group_positions())
    (addon_copy / "RecorderCamera.lua").write_text(
        f'WarcraftBuddyRecorderCamera = {{ zoomOut = {args.camera_zoom_out}, orbit = "{args.camera_orbit}", '
        f'openRecount = {open_recount}, captureScreenshot = {capture_screenshot}, '
        f'hideControls = {hide_controls}, recountPlacement = {recount_placement}, '
        f'settleSeconds = {0.5 if FILTERED_GPU else 4}, raidGroups = {raid_groups}, '
        f'recountProfile = {recount_profile} }}\n'
    )
    (WORK / "WTF").mkdir()
    config = (TEMPLATE / "WTF/Config.wtf").read_text()
    rewritten_cvars = "accountName|accountList|realmList|realmName|patchlist|maxFPS|maxFPSBk|gxResolution|gxWindow|gxMaximize|screenshotFormat"
    if args.render_backend == "dxvk":
        rewritten_cvars += "|gxApi"
    config = "\n".join(line for line in config.splitlines() if not re.match(
        rf"(?i)^SET (?:{rewritten_cvars})\b", line))
    config += (f'\nSET realmList "{ADDRESS}"\nSET patchlist "{ADDRESS}"\n'
               'SET screenshotFormat "jpg"\n')
    config += video.config()
    if args.scene_audio:
        config = scene_sound_config(config, False)
    elif args.audio == "game" or args.listen_game_audio:
        config = copied_sound_config(config)
    (WORK / "WTF/Config.wtf").write_text(config)
    if args.ui_source is not None:
        from ui_profile import import_ui_profile
        realm = "Buddy Live (Party Chat)" if args.party_chat else "Buddy Live"
        import_ui_profile(args.ui_source, WORK, NAME, realm)
    if args.recount or args.raid_groups:
        from ui_profile import write_viewer_settings
        write_viewer_settings(WORK, args.viewer_character, "Buddy Live",
                              recount=args.recount, raid_groups=args.raid_groups)
    if not OWNED_WINDOW and not OFFSCREEN:
        input_source = (PACKAGE / "isolated_input.py").read_text().replace(":193", DISPLAY)
        (WORK / "input.py").write_text(input_source)
        cookie = secrets.token_hex(16)
        subprocess.run(["xauth", "-f", env["XAUTHORITY"]], input=f"add {DISPLAY} MIT-MAGIC-COOKIE-1 {cookie}\n",
                       text=True, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=True, timeout=10)


def framing_checkpoint(logfile, env):
    ready = []

    def screenshot_written():
        for shot in (WORK / "Screenshots").glob("WoWScrnShot*.jpg"):
            with shot.open("rb") as stream:
                if stream.read(2) != b"\xff\xd8":
                    continue
                stream.seek(-2, os.SEEK_END)
                if stream.read() == b"\xff\xd9":
                    ready.append(shot)
                    return True
        return False

    wait_for(screenshot_written, 15, "copied viewer did not save its camera checkpoint", logfile)
    checkpoint = WORK / "framing-checkpoint.jpg"
    subprocess.run([FFMPEG, "-v", "error", "-xerror", "-nostdin", "-i", ready[0],
                    "-frames:v", "1", "-f", "null", "-"],
                   env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=True, timeout=5)
    ready[0].replace(checkpoint)
    return checkpoint


def desktop_encoder_size(width, height, record_width):
    output_width = record_width or max(2, width // 2 * 2)
    return output_width, max(2, 2 * round(height * output_width / (2 * width)))


def desktop_framing_checkpoint(env, window, width, height, *, record_width=None):
    # The desktop can present normally even when WoW's screenshot writer stalls.
    command = [sys.executable, PACKAGE / "desktop_capture.py", "--one-frame"]
    if args.select_observation:
        command.append("--require-focus")
    output_width, output_height = width, height
    if record_width is not None and record_width < width:
        output_width, output_height = desktop_encoder_size(width, height, record_width)
        command.extend(["--output-size", str(output_width), str(output_height)])
    command.extend([DISPLAY, WORK, window, str(width), str(height), "1"])
    captured = subprocess.run(command, env=env, capture_output=True, check=True, timeout=5).stdout
    if len(captured) != output_width * output_height * 4:
        raise RuntimeError("the owned viewer did not yield a complete framing image")
    checkpoint = WORK / "framing-checkpoint.jpg"
    temporary = WORK / ".framing-checkpoint.jpg"
    subprocess.run([FFMPEG, "-n", "-v", "error", "-xerror", "-nostdin", "-f", "rawvideo", "-pixel_format", "bgr0",
                    "-video_size", f"{output_width}x{output_height}", "-i", "pipe:0", "-frames:v", "1", temporary],
                   input=captured,
                   env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=True, timeout=5)
    temporary.replace(checkpoint)
    return checkpoint


DESKTOP_RECORDING_CHILDREN = {"encoder", "desktop_capture", "audio_monitor"}


def desktop_recording_child_failed(ending):
    return (ending.fields["reason"] in ("child_exit", "viewer_window_closed")
            and ending.fields.get("child") in DESKTOP_RECORDING_CHILDREN)


def keep_desktop_viewing(active, reason, *, failed=True):
    active["video"]["recordingError" if failed else "recordingEnded"] = str(reason)
    cleanup_results = {}
    for role, signum in (("encoder", signal.SIGINT), ("desktop_capture", signal.SIGTERM),
                         ("audio_monitor", signal.SIGTERM)):
        if role in children:
            process = children[role]
            if role == "encoder":
                has_segment = (WORK / (NAME.lower() + "-view-000.mkv")).exists()
                outcome = flush_encoder(process, canceled_before_encoder_output=not has_segment, desktop_eof=not failed)
            else:
                outcome = stop_child(process, signum, 5)
            cleanup_results[role] = outcome
            if process.poll() is not None:
                del children[role]
                if role == "encoder":
                    active.pop("encoderPid", None)
    active["video"]["recordingCleanup"] = cleanup_results
    status("viewing", **active)


def handle_desktop_recording_exit(active, ending):
    if ending.fields["reason"] == "viewer_window_closed":
        keep_desktop_viewing(active, "the owned window stopped providing frames", failed=False)
    else:
        keep_desktop_viewing(active, f"{ending.fields['child']} exited with code {ending.fields['returncode']}")


def start_recording(active, env, video, audio, logfile, video_segment, audio_segment):
    outfile = WORK / (NAME.lower() + "-view-%03d.mkv")
    check_stop(logfile)
    _, _, width, height = window_rect(active["window"], env)
    active["video"]["capturedViewport"] = {"width": width, "height": height}
    if args.select_observation:
        check_stop(logfile)
    start_encoder(active["window"], outfile, env, audio, video,
                  desktop_size=(width, height) if RECORD_WINDOW else None)
    active.update(encoderPid=children["encoder"].pid, output=str(outfile))
    if audio_segment is not None or video_segment is not None:
        status("starting_encoder", **active)
    if video_segment is not None:
        wait_for(lambda: recorded_video(video_segment), 12, "encoder did not produce desktop video packets", logfile)
        active["video"]["trackReady"] = True
        if "framingCheckpoint" not in active:
            temporary = WORK / ".framing-checkpoint.jpg"
            checkpoint = WORK / "framing-checkpoint.jpg"
            try:
                subprocess.run([FFMPEG, "-y", "-v", "error", "-xerror", "-nostdin", "-i", video_segment,
                                "-map", "0:v:0", "-frames:v", "1", temporary], env=env,
                               stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=True, timeout=5)
                temporary.replace(checkpoint)
                active["framingCheckpoint"] = str(checkpoint)
                active["camera"]["checkpointSource"] = "owned_recording"
            except (OSError, subprocess.SubprocessError) as error:
                active["camera"]["encodedCheckpointError"] = str(error)
    if audio_segment is not None:
        from audio_capture import inspect_audio_track

        def track_ready():
            if not audio_segment.is_file():
                return False
            track = inspect_audio_track(audio_segment)
            if track["trackReady"]:
                active["audio"].update(track)
            return track["trackReady"]

        wait_for(track_ready, 12, "encoder did not produce game audio packets", logfile)
    active["recordingStartedAt"] = time.time()
    report_recording(active, logfile)


def report_recording(active, logfile):
    # An encoder probe or capture health read can finish after withdrawal.
    if args.observation_only:
        check_stop(logfile)
    status("recording", **active)


def observer_command():
    command = [VIEWER, "-trace", "--keep-open", "--listen-ip", ADDRESS, "--buddy-name", NAME, "--buddy-guid", GUID]
    if args.observation_only:
        command.append("--observation-only")
    if args.party_chat:
        command.append("--party-chat")
    if args.event_feed:
        command.append("--event-feed")
    if args.observed_packets is not None:
        command.extend(["--capture", args.observed_packets, "--follow-capture"])
        if SESSION != "auto":
            command.extend(["--buddy-session", SESSION])
        if args.party_chat or args.event_feed:
            command.extend(["--buddy-rpc-port", PORT])
    else:
        command.extend(["--buddy-session", SESSION, "--buddy-rpc-port", PORT,
                        "--buddy-gender", "female" if NAME == "Arlen" else "male"])
        if args.capture_viewer_wire is not None:
            command.extend(["--capture-viewer-wire", args.capture_viewer_wire])
    return command


def observer_ready(logfile):
    if args.select_observation:
        return observation_clock.complete and observation_clock.selected.stage == "ready"
    return "Loopback login " in logfile.read_text()


def viewer_in_world(log):
    if "CMSG_TIME_SYNC_RESP" not in log:
        return False
    if args.observed_packets is not None:
        return any(line.endswith(f"Viewer attached observed packets to {NAME}") for line in log.splitlines())
    return f"Viewer attached live to {NAME}" in log


def gpu_clock_sample():
    before = time.time_ns()
    monotonic = time.monotonic_ns()
    return {"wallBeforeNs": before, "monotonicNs": monotonic, "wallAfterNs": time.time_ns()}


def run_gpu_mux(active, command, env):
    # Preserve the original recording stop reason. A new signal during finalizing
    # cancels this owned mux, without leaving a child beyond the cleanup scope.
    interrupted = []
    def interrupt(signum, _frame):
        if not interrupted:
            interrupted.append(signum)
    previous = {kind: signal.signal(kind, interrupt) for kind in (signal.SIGINT, signal.SIGTERM)}
    muxer = None
    try:
        muxer = spawn("muxer", command, "gpu-mux.log", env)
        status("finalizing", **active, muxerPid=muxer.pid)
        while True:
            if interrupted:
                raise RuntimeError("media finalization interrupted by " + signal.Signals(interrupted[0]).name)
            try:
                code = muxer.wait(timeout=.25)
                break
            except subprocess.TimeoutExpired:
                pass
        if code != 0:
            raise RuntimeError("GPU/audio mux failed; original tracks remain preserved")
    finally:
        try:
            if muxer is not None and muxer.poll() is None:
                outcome = stop_child(muxer, signal.SIGINT, 10)
                if "error" in outcome:
                    raise RuntimeError("media mux cleanup failed: " + outcome["error"])
        finally:
            for kind, handler in previous.items():
                signal.signal(kind, handler)


def publish_spool(spool, gpu, audio):
    """Tell a live tap where this stream's tracks are and how their clocks relate."""
    if spool is None or gpu.origin is None or (spool / "origin.json").exists():
        return
    document = {"video": str(gpu.output), "audio": str(audio.output) if audio is not None else None,
                "work": str(WORK), "launcherPid": os.getpid(), **gpu.origin}
    temporary = spool / "origin.json.tmp"
    temporary.write_text(json.dumps(document) + "\n")
    temporary.replace(spool / "origin.json")


def finalize_gpu_media(active, gpu, audio, env):
    output = WORK / (NAME.lower() + "-view.mkv")
    if audio is None:
        gpu.output.replace(output)
    else:
        from gpu_audio import mux_plan
        track = audio.inspect()
        if not track.get("trackReady") or gpu.origin is None:
            raise RuntimeError("closed GPU/audio tracks have no verified timestamp origins")
        origin = gpu.origin
        plan = mux_plan(gpu.output, audio.output, output,
                        gpu_origin_monotonic_us=origin["originMonotonicUs"],
                        gpu_wall_before_us=origin["originWallBeforeUs"],
                        gpu_wall_after_us=origin["originWallAfterUs"],
                        audio_first_pts_us=track["firstPtsUs"], ffmpeg=FFMPEG)
        (WORK / "gpu-audio-clock.json").write_text(json.dumps(plan["clockMapping"], indent=2) + "\n")
        active["audio"].update(clockMapping=plan["clockMapping"], audibleSoundQualified=False,
                               synchronizationQualified=False)
        run_gpu_mux(active, plan["argv"], audio.capture_env)
    probe = subprocess.run([FFPROBE, "-v", "error", "-read_intervals", "%+#8", "-show_packets", "-show_streams", "-show_entries",
                            "stream=codec_type,codec_name,width,height,sample_rate,channels:packet=stream_index",
                            "-of", "json", output], env=env, stdin=subprocess.DEVNULL,
                           capture_output=True, text=True, check=True, timeout=20)
    metadata = json.loads(probe.stdout)
    streams = metadata.get("streams", [])
    video = [stream for stream in streams if stream.get("codec_type") == "video"]
    sound = [stream for stream in streams if stream.get("codec_type") == "audio"]
    if (len(video) != 1 or video[0].get("codec_name") != "h264" or not metadata.get("packets")
            or (video[0].get("width"), video[0].get("height")) != (gpu.origin["width"], gpu.origin["height"])):
        raise RuntimeError("finalized GPU video has no valid native-sized H264 stream")
    if audio is not None and (len(sound) != 1 or (sound[0].get("codec_name"), sound[0].get("sample_rate"),
                                                sound[0].get("channels")) != ("aac", "48000", 2)):
        raise RuntimeError("finalized GPU recording has no expected game audio track")
    digest = sha256()
    with output.open("rb") as recording:
        for block in iter(lambda: recording.read(1024 * 1024), b""):
            digest.update(block)
    active.update(output=str(output), outputSHA256=digest.hexdigest(), nativeClosedFrames=gpu.count)
    active["video"]["trackReady"] = True


class SceneFrames:
    """Keep the encoder's original sequence and PTS after confirmed entry.

    The layer brackets its monotonic origin with two wall samples. Use the
    later bound for coverage, retain both, and never count a missed slot as
    a real picture. The first column is a sequence, not a 30 Hz slot.
    """

    # One entire receiver block without a new picture cannot show current
    # video. Keep recording the same viewer, but retire that delivery even if
    # the reader is busy demuxing when the next picture arrives.
    block_ns = 2_000_000_000

    def __init__(self, gpu, earliest):
        self.gpu, self.earliest = gpu, earliest
        self.pending = deque()
        self.first = self.last = self.slot = None
        self.missed = self.count = 0
        self.path = WORK / "gpu-readbacks.csv"
        self.path.touch(mode=0o600, exist_ok=False)

    def receive(self, sequence, pts):
        origin = self.gpu.origin
        if origin is None:
            raise RuntimeError("GPU picture without clock origin")
        if (origin["originMonotonicUs"] + pts) * 1000 >= self.earliest:
            self.pending.append((sequence, pts))

    def check_delivery(self, through_ns, active):
        # Keep the inter-picture gap check when draining a backlog, but do
        # not let a frozen verification timestamp keep the old take alive.
        if self.last is None:
            return
        last_upper = active["lastFrameUtcBoundsNs"][1]
        if max(time.time_ns(), through_ns) >= last_upper + self.block_ns:
            active["discardThroughSequence"] = self.last

    def confirm(self, verified, active):
        if not self.pending:
            return
        origin = self.gpu.origin
        with self.path.open("a") as out:
            while self.pending:
                sequence, pts = self.pending[0]
                before = (origin["originWallBeforeUs"] + pts) * 1000
                # capture_layer.cpp truncates the wall sample and elapsed PTS
                # separately to microseconds. Allow one lost microsecond each.
                after = (origin["originWallAfterUs"] + pts) * 1000 + 2_000
                if after > verified:
                    break
                self.check_delivery(after, active)
                self.pending.popleft()
                if self.first is None:
                    self.first = pts
                    active.update(firstCoveredSequence=sequence, firstFrameUtcBoundsNs=[before, after])
                elif sequence != self.last + 1:
                    raise RuntimeError("GPU receipt sequence changed")
                slot = ((pts - self.first) * 30 + 500_000) // 1_000_000
                if self.slot is not None:
                    self.missed += max(0, slot - self.slot - 1)
                self.count += 1
                self.last, self.slot = sequence, slot
                out.write(f"{sequence},{pts},{before},{after},{slot}\n")
                active.update(coveredFrames=self.count, lastCoveredSequence=sequence,
                              lastFrameUtcBoundsNs=[before, after], missedSlots=self.missed,
                              lastCoveredSlot=slot)


def filtered_gpu_updates(gpu, frames, logfile, active):
    while True:
        check_stop(logfile)
        health = gpu.poll(frames.receive)
        if "error" in health or gpu.closed:
            raise RuntimeError("filtered GPU capture ended")
        check_stop(logfile)
        if observation_clock.complete:
            frames.confirm(observation_clock.verified_ns, active)
            yield health
        time.sleep(.25)  # same cadence as wait_for and focus checks


def record_gpu(env):
    global DISPLAY
    from gpu_capture import GpuCapture, render_device, synthetic_input, validate_video
    from video_settings import apply_video_settings
    active = {"source": "observed_packets", "sourceSession": SESSION, "sourceGuid": GUID,
              "audio": {"mode": args.audio}, "parentClockSamples": {"start": gpu_clock_sample()}}
    if FILTERED_GPU:
        active = {"source": "filtered_scene", "launcherPid": os.getpid(),
                  "audio": {"mode": args.audio}, "parentClockSamples": active["parentClockSamples"]}
    gpu, audio, scene_graph = None, None, None
    decode_env = env.copy()
    if GPU_AUDIO_LIBRARY_PATH:
        decode_env["LD_LIBRARY_PATH"] = str(Path(GPU_AUDIO_LIBRARY_PATH).expanduser().resolve())
    try:
        status("starting", **active)
        check_stop()
        verify_package()
        video = apply_video_settings(args, TEMPLATE, False)
        validate_video(video, args)
        if FILTERED_GPU:
            env["XAUTHORITY"] = str(WORK / "capture.xauth")
            DISPLAY, display_pid = start_private_display(env, video)
            env["DISPLAY"] = DISPLAY
            active["displayPid"] = display_pid
        active["video"] = video.status(args.preset, True)
        device = render_device(args)
        spool = None
        if args.spool_dir is not None:
            spool = args.spool_dir.resolve()
            spool.mkdir(mode=0o700, parents=True)  # A fresh directory: the encoder never reuses a file.
            active["spool"] = str(spool)
        active["video"].update(captureBackend="gpu", renderBackend="dxvk", renderDeviceFilter=device,
                               captureMode="unlimited_until_owned_stop", presentationSurface=False, rawCpuPixelTransfer=False)
        prepare(env, video)
        gpu = GpuCapture(WORK, PACKAGE, NAME, FFMPEG, device, spool,
                         args.shared_prefix.resolve() if args.shared_prefix else None)
        gpu.stage(PROTON, private_input=FILTERED_GPU, full_game_ui=args.full_game_ui)
        renderer_env = gpu.renderer_environment(env, video)

        def wait_gpu(predicate, seconds, description, logfile=None):
            def checked():
                health = gpu.poll()
                if "error" in health:
                    raise RuntimeError(health["error"])
                if gpu.origin is not None and (gpu.origin["width"], gpu.origin["height"]) != (video.width, video.height):
                    raise RuntimeError("native GPU capture geometry differs from the requested viewport")
                return predicate()
            wait_for(checked, seconds, description, logfile)

        if args.scene_audio:
            # No recorder, monitor, default input or archive is opened here.
            # Enabling a private playback graph does not qualify any samples.
            scene_ready = False
            scene_reason = "private playback unavailable"
            try:
                if args.scene_audio_fd is None:
                    raise ValueError("no scene audio endpoint")
                pins = json.loads((PACKAGE / "manifest.json").read_text())["launcherFiles"]
                for helper in ("audio_capture.py", "gpu_audio.py", "scene-audio"):
                    if sha256((PACKAGE / helper).read_bytes()).hexdigest() != pins[helper]:
                        raise ValueError("unverified scene helper")
                from audio_capture import GameAudio
                scene_graph = GameAudio(env)
                scene_graph.start(spawn, wait_for)
                private_env = scene_graph.scene_environment(renderer_env, children)
            except RecordingEnded:
                raise
            except (ImportError, KeyError, TypeError, ValueError, RuntimeError,
                    OSError, subprocess.SubprocessError):
                # prepare left the copy disabled and the dummy backend intact.
                pass
            else:
                config = WORK / "WTF/Config.wtf"
                config.write_text(scene_sound_config(config.read_text(), True))
                renderer_env = private_env
                scene_ready = True
                scene_reason = "no verified graph output fence"
        if args.audio == "game":
            from gpu_audio import TimestampedGameAudio
            audio = TimestampedGameAudio(WORK, env, FFMPEG, FFPROBE, GPU_AUDIO_LIBRARY_PATH)
            if spool is not None:
                audio.output = spool / audio.output.name
            capability = subprocess.run([FFMPEG, "-hide_banner", "-h", "demuxer=pulse"], env=audio.capture_env,
                                        stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=5)
            if capability.returncode or "Demuxer pulse" not in capability.stdout + capability.stderr:
                raise RuntimeError("offscreen game audio requires a Pulse-enabled WB_FFMPEG binary")
            audio.start(spawn, wait_gpu)
            audio.start_capture(spawn)
            wait_gpu(lambda: audio.inspect().get("trackReady"), 12,
                     "offscreen audio did not produce timestamped private PCM packets")
            renderer_env = audio.renderer_environment(renderer_env)
            active["audio"].update(source="wb_game.monitor", format="timestamped PCM, finalized AAC/48000Hz/stereo",
                                   runtime=str(audio.root), trackReady=True, audibleSoundQualified=False)
        window = None
        if args.selection_fd is not None:
            active["parentClockSamples"]["beforeRenderer"] = gpu_clock_sample()
            spawn("renderer", [PROTON, "runinprefix", WORK / "Wow.exe"], "proton.log", renderer_env)
            window, healthy = open_waiting_viewer(env, active, video, gpu)
            await_selection(healthy, active)
            bind_viewer_session()
        spawn("observer", observer_command(), ".viewer-playback.log", env)
        logfile = WORK / ".viewer-playback.log"
        status("awaiting_world_bootstrap", **active)
        wait_gpu(lambda: observer_ready(logfile), 15,
                 "observed source did not provide a world bootstrap", logfile)
        if window is None:
            active["parentClockSamples"]["beforeRenderer"] = gpu_clock_sample()
            spawn("renderer", [PROTON, "runinprefix", WORK / "Wow.exe"], "proton.log", renderer_env)

        def forget(role, process):
            if children.get(role) is process and process.poll() == 0:
                del children[role]

        if FILTERED_GPU:
            active.update(observerPid=children["observer"].pid, rendererPid=children["renderer"].pid)
            active["window"] = select_observation(logfile, env, active, video, gpu=gpu, window=window)
            active["focusPid"] = children["private_watch"].pid
            if args.scene_audio:
                # A distinct recording epoch even for reused PIDs. The stock
                # monitor cannot attest writer identity or sample continuity.
                active["sceneAudio"] = dict(epoch=secrets.token_hex(16), state="muted",
                                            reason=scene_reason)
                if scene_ready:
                    try:
                        scene_graph.start_scene(spawn, children, PACKAGE / "scene-audio", args.scene_audio_fd)
                        active["sceneAudio"]["helperPid"] = scene_graph.reader.pid
                    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError):
                        scene_ready = False
                if args.scene_audio_fd is not None:
                    os.close(args.scene_audio_fd)
        else:
            active["syntheticWindow"] = synthetic_input(WORK, PROTON, renderer_env, spawn, forget, wait_gpu, logfile, check_stop)
            wait_gpu(lambda: viewer_in_world(logfile.read_text()), 30, "offscreen spectator did not enter the world", logfile)
        active["camera"] = {"zoomOut": args.camera_zoom_out, "orbit": args.camera_orbit,
                            "checkpointSource": "GPU encoded file"}
        status("framing", **active)
        # Off screen, the first models are drawn within about a second of
        # entering. The add-on places its windows after half a second.
        checkpoint_after = time.monotonic_ns() + (1_500_000_000 if FILTERED_GPU else 4_000_000_000)
        def framed():
            # Decoding one frame in software takes seconds when the recorder
            # runs at low priority on a loaded machine.
            checkpoint = gpu.checkpoint(checkpoint_after, decode_env, decode_seconds=5 * args.startup_wait_scale)
            if checkpoint:
                active["framingCheckpoint"] = checkpoint
            return checkpoint
        if FILTERED_GPU:
            # Do not decode login or framing material. Keep the original GPU
            # timestamps and let the owner match covered frames to the MKV.
            active["camera"]["checkpointSource"] = "filtered post-framing NVENC receipts"
            frames = SceneFrames(gpu, checkpoint_after)
            for health in filtered_gpu_updates(gpu, frames, logfile, active):
                if frames.count:
                    if args.scene_audio and scene_ready:
                        evidence = active["sceneAudio"]
                        if scene_graph.scene_active(children):
                            evidence.update(state="isolated")
                            evidence.pop("reason", None)
                        else:
                            evidence.update(state="muted", reason="private graph unconfirmed")
                    frames.check_delivery(observation_clock.verified_ns, active)
                    active["sceneThroughUtcNs"] = observation_clock.verified_ns
                    active["video"].update(captureHealth=health, trackReady=True)
                    active.setdefault("recordingStartedAt", time.time())
                    status("recording", **active)
        wait_gpu(framed, 15, "GPU stream did not yield a decoded world/camera checkpoint", logfile)
        active["recordingStartedAt"] = time.time()
        status("recording", **active)
        # Offer the spool to a live tap only now. A tap starts at the live edge
        # of the newest spool, so publishing during login and framing put the
        # client's uneven startup frames on air: a rotating view's switch made
        # 10-12 s segments that the stream publisher rejects (14 Dec).
        publish_spool(spool, gpu, audio)
        while True:
            check_stop(logfile)
            health = gpu.poll()
            if "error" in health:
                raise RuntimeError(health["error"])
            active["video"]["captureHealth"] = health
            status("recording", **active)
            time.sleep(1)
    except RecordingEnded as ending:
        terminal = ending.fields
    except Exception as error:
        terminal = {"reason": "launcher_error", "error": str(error), **operator_request()}
    clean_stop = terminal["reason"] in ("signal", "stop_marker", "observed_source_ended", "viewer_disconnected",
                                        "no_selection")
    outcomes = {}
    try:
        status("stopping", **active, **terminal)
    except OSError as error:
        outcomes["stopping_status"] = {"error": str(error)}
    active["parentClockSamples"]["beforeFinalization"] = gpu_clock_sample()
    if FILTERED_GPU and observation_clock.viewer is not None:
        observation_clock.viewer.close()
    if gpu is not None and "renderer" in children:
        try:
            outcomes["gpu_finalize"] = gpu.finish(children["renderer"],
                canceled_before_capture=clean_stop and "recordingStartedAt" not in active)
        except Exception as error:
            outcomes["gpu_finalize"] = {"error": str(error)}
    if audio is not None:
        try:
            outcomes["audio_finalize"] = audio.finish_capture(stop_child)
            if outcomes["audio_finalize"].get("failed"):
                outcomes["audio_finalize"]["error"] = "timestamped game audio failed to finalize"
        except Exception as error:
            outcomes["audio_finalize"] = {"error": str(error)}
    try:
        outcomes.update(cleanup(env))
    except Exception as error:
        outcomes["owned_cleanup"] = {"error": str(error)}
    if scene_graph is not None:
        try:
            outcomes["scene_audio_runtime"] = scene_graph.release(children)
        except OSError:
            outcomes["scene_audio_runtime"] = {"error": "private graph cleanup failed"}
    if audio is not None:
        try:
            outcomes["audio_runtime"] = audio.release(children)
        except Exception as error:
            outcomes["audio_runtime"] = {"error": str(error)}
    active["parentClockSamples"]["afterOwnedCleanup"] = gpu_clock_sample()
    if gpu is not None:
        try:
            active.setdefault("video", {})["captureHealth"] = gpu.poll()
        except Exception as error:
            outcomes["gpu_health"] = {"error": str(error)}
        if FILTERED_GPU:
            # The private GPU file includes pre-entry frames. Do not relabel
            # or remux it into an ordinary recording on stop.
            outcomes["final_media"] = {"action": "withdrawn"}
        elif args.spool_dir is not None:
            outcomes["final_media"] = {"action": "spool_only", "spool": str(gpu.output.parent)}
        elif outcomes.get("gpu_finalize", {}).get("outputClosed") and gpu.count:
            try:
                finalize_gpu_media(active, gpu, audio, audio.capture_env if audio is not None else decode_env)
            except Exception as error:
                outcomes["final_media"] = {"error": str(error)}
    failed = not clean_stop or any("error" in result for result in outcomes.values())
    status("failed" if failed else "stopped", **active, **terminal, cleanup=outcomes)
    return int(failed)


def record(env):
    global DISPLAY
    if OFFSCREEN:
        return record_gpu(env)
    active = {"display": DISPLAY}
    if PRIVATE:
        active.update(launcherPid=os.getpid(), xauthority=env["XAUTHORITY"])
    if args.observed_packets is not None:
        active["source"] = "observed_packets"
    audio_mode = "listen" if args.audio == "none" and args.listen_game_audio else args.audio
    active["audio"] = {"mode": audio_mode}
    if RECORD_WINDOW:
        active["desktopRecording"] = True
    audio = None
    audio_segment = None
    video_segment = None
    if args.ui_source is not None:
        active["uiProfile"] = "copied"
    try:
        status("starting", **active)
        check_stop()
        if DESKTOP:
            probe = subprocess.run(["xdpyinfo"], env=env, stdout=subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL, timeout=5)
            if probe.returncode != 0:
                raise RuntimeError("cannot open the caller's desktop DISPLAY with its existing X authorization")
        verify_package()
        from video_settings import apply_video_settings
        video = apply_video_settings(args, TEMPLATE, DESKTOP)
        if args.select_observation:
            from desktop_capture import CoveredSlots
            observation_clock.slots = CoveredSlots(video.record_fps)
        if PRIVATE:
            DISPLAY, display_pid = start_private_display(env, video)
            env["DISPLAY"] = DISPLAY
            active.update(display=DISPLAY, displayPid=display_pid)
        active["video"] = video.status(args.preset, RECORDING)
        active["video"]["renderBackend"] = args.render_backend
        renderer_env = renderer_environment(env)
        if args.render_backend == "dxvk" and renderer_env.get("DXVK_FILTER_DEVICE_NAME"):
            active["video"]["renderDeviceFilter"] = renderer_env["DXVK_FILTER_DEVICE_NAME"]
        prepare(env, video)
        check_stop()
        if args.audio == "game":
            from audio_capture import GameAudio
            audio = GameAudio(env)
            audio.start(spawn, wait_for)
            renderer_env = audio.renderer_environment(renderer_env)
            active["audio"].update(source="wb_game.monitor", runtime=str(audio.root),
                                   format="aac/48000Hz/stereo", trackReady=None)
            if args.listen_game_audio:
                audio.listen(spawn, env)
                active["audio"]["playback"] = "caller-pipewire-default"
            if args.sound_volume is not None:
                active["audio"]["masterVolumeOverride"] = args.sound_volume
        if not OWNED_WINDOW:
            spawn("display", [XVFB, DISPLAY, "-screen", "0", f"{video.width}x{video.height}x24",
                              "-nolisten", "tcp", "-auth", env["XAUTHORITY"]], "xvfb.log", env)
            wait_for(lambda: Path("/tmp/.X11-unix/X" + DISPLAY_NUMBER).exists(), 10, "isolated display did not start")
        if args.capture_viewer_wire is not None:
            args.capture_viewer_wire.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        spawn("observer", observer_command(), ".viewer-playback.log", env)
        logfile = WORK / ".viewer-playback.log"
        startup_error = "synthetic viewer did not start"
        if args.observed_packets is not None:
            status("awaiting_world_bootstrap", **active)
            startup_error = "observed packets did not contain a world bootstrap before the startup deadline"
        wait_for(lambda: observer_ready(logfile), 15, startup_error, logfile)
        spawn("renderer", [RUNTIME, PROTON, "run", WORK / "Wow.exe"], "proton.log", renderer_env)
        if args.observation_only:
            active.update(observerPid=children["observer"].pid, rendererPid=children["renderer"].pid)
        if args.select_observation:
            active["window"] = select_observation(logfile, env, active, video)
        elif OWNED_WINDOW:
            status("awaiting_login", **active, loginLog=str(logfile), loginAccount="observer")
        else:
            active["window"] = enter_private_viewer(logfile, env)

        if not args.select_observation:
            wait_for(lambda: viewer_in_world(logfile.read_text()), None if OWNED_WINDOW else 30,
                     "spectator did not enter the world", logfile)
        active["camera"] = {"zoomOut": args.camera_zoom_out, "orbit": args.camera_orbit}
        status("framing", **active)
        if OWNED_WINDOW:
            try:
                window = desktop_window(env)
                if window is None:
                    raise RuntimeError("could not identify the copied game window on the desktop")
                if args.select_observation and window != active["window"]:
                    raise RuntimeError("selected private viewer changed before framing")
                active["window"] = window
                _, _, width, height = window_rect(window, env)
                if args.select_observation:
                    check_stop(logfile)
                active["framingCheckpoint"] = str(desktop_framing_checkpoint(
                    env, window, width, height, record_width=video.record_width))
                active["camera"]["checkpointSource"] = "initial_owned_window"
            except (OSError, RuntimeError, subprocess.SubprocessError) as error:
                if args.select_observation:
                    raise
                active["camera"]["checkpointError"] = str(error)
        else:
            active["framingCheckpoint"] = str(framing_checkpoint(logfile, env))
        check_stop(logfile)
        if PRIVATE and "window" not in active:
            raise RuntimeError("the private viewer did not provide an owned recording window")
        if not RECORDING or "window" not in active:
            if RECORDING:
                keep_desktop_viewing(active, "desktop framing checkpoint is unavailable")
            else:
                status("viewing", **active)
        else:
            first_segment = WORK / (NAME.lower() + "-view-000.mkv")
            video_segment = first_segment if RECORD_WINDOW else None
            audio_segment = first_segment if audio is not None else None
            try:
                start_recording(active, env, video, audio, logfile, video_segment, audio_segment)
            except RecordingEnded as ending:
                if not args.record_desktop or not desktop_recording_child_failed(ending):
                    raise
                handle_desktop_recording_exit(active, ending)
            except (OSError, RuntimeError, subprocess.SubprocessError) as error:
                if not args.record_desktop:
                    raise
                keep_desktop_viewing(active, error)
        while True:
            try:
                check_stop(logfile)
            except RecordingEnded as ending:
                if not args.record_desktop or not desktop_recording_child_failed(ending):
                    raise
                handle_desktop_recording_exit(active, ending)
            if (RECORD_WINDOW and "recordingStartedAt" in active
                    and not {"recordingError", "recordingEnded"} & active["video"].keys()
                    and (update_capture_health(active["video"]) or args.observation_only)):
                report_recording(active, logfile)
            time.sleep(1)
    except RecordingEnded as ending:
        terminal = ending.fields
    except Exception as error:
        terminal = {"reason": "launcher_error", "error": str(error), **operator_request()}
    before_cleanup = exited_children()
    if before_cleanup:
        terminal["exitedBeforeCleanup"] = before_cleanup
    try:
        status("stopping", **active, **terminal)
    finally:
        clean_stop = terminal["reason"] in ("signal", "stop_marker", "viewer_exit", "viewer_window_closed",
                                            "observed_source_ended", "viewer_disconnected")
        first_segment = video_segment or audio_segment
        canceled_before_encoder_output = clean_stop and first_segment is not None and not first_segment.exists()
        if observation_clock is not None and observation_clock.viewer is not None:
            try:
                observation_clock.viewer.close()
            except OSError:
                terminal["watchCloseFailed"] = True
                clean_stop = False
        outcomes = cleanup(env, canceled_before_encoder_output=canceled_before_encoder_output,
                           desktop_eof=RECORD_WINDOW and clean_stop)
        if video_segment is not None:
            update_capture_health(active["video"])
            video_ready = recorded_video(video_segment)
            active["video"]["trackReady"] = video_ready
            if not video_ready and ("recordingStartedAt" in active or video_segment.exists()):
                outcomes["video_track"] = {"error": "the finalized first segment has no recorded desktop video packets"}
        if audio is not None:
            outcomes["audio_runtime"] = audio.release(children)
            if audio_segment is not None:
                from audio_capture import inspect_audio_track
                started = active["audio"]["trackReady"] is True
                track = inspect_audio_track(audio_segment)
                active["audio"].pop("packets", None)
                active["audio"].update(track)
                video_ready = video_segment is not None and active["video"]["trackReady"]
                if (started or video_ready) and not track["trackReady"]:
                    outcomes["audio_track"] = {"error": "the finalized first segment has no expected game audio packets"}
        observed_exits = terminal.get("exitedChildren", {}) | before_cleanup
        transport_child_failed = any(observed_exits.get(role, 0) != 0
                                     for role in ("renderer", "observer", "desktop_capture", "private_watch"))
        display = outcomes.get("display", {})
        display_code = observed_exits.get("display", display.get("returncode"))
        display_failed = PRIVATE and ("display" in observed_exits or display.get("action") == "already_exited"
                                      or display_code not in (None, 0, -signal.SIGTERM))
        if display_failed and terminal["reason"] != "display_exit":
            terminal.update(previousReason=terminal["reason"], reason="display_exit", child="display",
                            returncode=display_code)
        failed = (not clean_stop or transport_child_failed or display_failed or "recordingError" in active.get("video", {})
                  or any("error" in outcome for outcome in active.get("video", {}).get("recordingCleanup", {}).values())
                  or any("error" in outcome for outcome in outcomes.values()))
        status("failed" if failed else "stopped", **active, **terminal, cleanup=outcomes)
    return int(failed)


def desktop_window(env):
    result = subprocess.run([sys.executable, PACKAGE / "desktop_capture.py", "--find-window", DISPLAY, WORK],
                            env=env, capture_output=True, text=True, timeout=5)
    if result.returncode != 0:
        raise RuntimeError(result.stderr.strip() or "could not inspect the caller's X11 windows")
    window = result.stdout.strip()
    if window and not re.fullmatch(r"0x[0-9a-f]+", window):
        raise RuntimeError("the desktop capture helper did not return a valid window ID")
    return window or None


def update_capture_health(video):
    prefix = b"desktop capture health "
    try:
        with (WORK / "desktop-capture.log").open("rb") as log:
            size = log.seek(0, os.SEEK_END)
            log.seek(max(0, size - 4096))
            for line in reversed(log.read().splitlines()):
                if line.startswith(prefix):
                    try:
                        sample = json.loads(line[len(prefix):])
                    except ValueError:
                        continue
                    if isinstance(sample, dict) and sample != video.get("captureHealth"):
                        video["captureHealth"] = sample
                        return True
                    return False
    except OSError:
        pass
    return False


def recorded_video(segment):
    if not segment.is_file():
        return False
    try:
        result = subprocess.run(
            [os.environ.get("WB_FFPROBE", "ffprobe"), "-v", "error", "-select_streams", "v:0", "-count_packets",
             "-show_entries", "stream=codec_name,nb_read_packets", "-of", "json", segment],
            capture_output=True, text=True, check=True, timeout=5,
        )
        streams = json.loads(result.stdout)["streams"]
        return bool(streams and streams[0].get("codec_name") == "h264" and int(streams[0].get("nb_read_packets", "0")) > 0)
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError):
        return False


def start_encoder(window, outfile, env, audio, video, *, desktop_size=None):
    fps = str(video.record_fps)
    command = [FFMPEG, "-n", "-nostdin", "-hide_banner", "-loglevel", "+level+warning"]
    with ExitStack() as sources:
        input_pipe = subprocess.DEVNULL
        pass_fds = ()
        if desktop_size is None:
            command.extend(["-f", "x11grab", "-window_id", str(int(window, 16)), "-draw_mouse", "0",
                            "-framerate", fps, "-i", DISPLAY])
        else:
            width, height = desktop_size
            output_width, output_height = desktop_encoder_size(width, height, video.record_width)
            capture = spawn("desktop_capture", [sys.executable, PACKAGE / "desktop_capture.py", "--timestamped",
                                                  *(["--frame-clock"] if args.observation_only else []),
                                                  *(["--require-focus", "--recover-gaps"] if args.select_observation else []),
                                                  "--output-size", str(output_width), str(output_height),
                                                  DISPLAY, WORK, window, str(width), str(height), fps],
                            "desktop-capture.log", env, stdout_pipe=True)
            input_pipe = sources.enter_context(capture.stdout)
            command.extend(["-thread_queue_size", "8", "-probesize", "32", "-analyzeduration", "0",
                            "-f", "matroska", "-i", "pipe:0"])
        if audio is None:
            command.append("-an")
        else:
            monitor = sources.enter_context(audio.monitor(spawn))
            if desktop_size is None:
                input_pipe = monitor
                audio_url = "pipe:0"
            else:
                pass_fds = (monitor.fileno(),)
                audio_url = f"pipe:{monitor.fileno()}"
                command.extend(["-probesize", "32", "-analyzeduration", "0"])
            command.extend(["-thread_queue_size", "512", "-f", "s16le", "-ar", "48000", "-ac", "2", "-i", audio_url,
                            "-map", "0:v:0", "-map", "1:a:0", "-c:a", "aac", "-b:a", "160k"])
        encode_video(command, outfile, env, video, input_pipe, pass_fds, desktop_recording=desktop_size is not None,
                     observation_only=args.observation_only)


def encode_video(command, outfile, env, video, input_pipe, pass_fds, *, desktop_recording, observation_only=False):
    filters = "format=yuv420p"
    if not desktop_recording:
        scale = (f"scale={video.record_width}:-2:flags=fast_bilinear" if video.record_width is not None
                 else "scale=trunc(iw/2)*2:trunc(ih/2)*2")
        filters = scale + "," + filters
    command.extend(["-vf", filters, "-c:v", "libx264", "-preset", "veryfast", "-crf", "25"])
    if desktop_recording:
        # Preserve capture-clock PTS across gaps and publish early packets for readiness.
        command.extend(["-fps_mode:v", "passthrough", "-enc_time_base:v", "1:1000",
                        "-tune", "zerolatency", "-segment_format_options",
                        "flush_packets=1:cluster_time_limit=500"])
    command.extend(["-g", str(2 * video.record_fps), "-sc_threshold", "0", "-f", "segment"])
    if observation_only:
        # Four two-second Party Line blocks are the shortest whole number
        # that also fits complete 1024-sample AAC packets at 48 kHz (375).
        if args.select_observation:
            # A GOP based on frame count alone stays offset after a miss.
            # Force the first real picture at each cut boundary to be a key
            # frame. A short or late cut stays ineligible, even when closed.
            command.extend(["-force_key_frames:v", "expr:gte(t,n_forced*8)"])
        command.extend(["-segment_time", "8", "-segment_list_type", "csv",
                        "-segment_list", str(outfile.parent / "closed-segments.csv")])
    else:
        command.extend(["-segment_times", "8,128,248,368,488,608,728,848,968,1088,1208,1328,1448,1568,1688,1808,1928,2048,2168,2288,2408,2528,2648,2768,2888,3008,3128,3248,3368,3488,3608"])
    command.extend(["-reset_timestamps", "1", outfile])
    spawn("encoder", command, "encoder.log", env, stdin=input_pipe, pass_fds=pass_fds)


class PrivateWatch:
    """The launcher owns stop and cleanup. Only the child has an X connection."""

    def __init__(self, env, window, video):
        self.channel, child = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        try:
            with child:
                command = [sys.executable, "-B", PACKAGE / "desktop_capture.py", "--private-watch",
                           child.fileno(), DISPLAY, WORK, window, video.width, video.height]
                spawn("private_watch", command, ".private-watch.log", env, pass_fds=(child.fileno(),))
        except BaseException:
            self.channel.close()
            raise

    def cancel(self):
        # Wake both sides without taking a buffered pipe or Popen lock.
        try:
            self.channel.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass

    def close(self):
        self.cancel()
        self.channel.close()

    def ask(self, command, expected=(b"ok",)):
        # One private packet per operation. Never log or retry a failed input.
        try:
            self.channel.sendall(command)
            reply = self.channel.recv(64)
            if reply in expected:
                return reply
        except OSError:
            pass
        request = operator_request()
        if request:
            raise RecordingEnded("signal" if "signum" in request else "stop_marker", **request)
        raise RecordingEnded("private_viewer_watch_failed")

    def verify(self):
        return self.ask(b"verify", (b"ok", b"painted")) == b"painted"


def open_waiting_viewer(env, active, video, gpu):
    """Bring the copied client to its login screen. It has no source and no connection yet."""
    status("waiting_for_private_window", **active)
    window = None

    def healthy():
        check_stop()
        health = gpu.poll()
        if "error" in health or gpu.closed or (gpu.origin is not None and
                (gpu.origin["width"], gpu.origin["height"]) != (video.width, video.height)):
            raise RecordingEnded("private_gpu_unavailable")
        if observation_clock.viewer is not None:
            observation_clock.viewer.verify()

    def locate():
        nonlocal window
        healthy()
        window = desktop_window(env)
        return window

    wait_for(locate, None, "isolated game window did not open")
    observation_clock.viewer = PrivateWatch(env, window, video)
    target = gpu.count + 30

    def painted():
        healthy()
        return gpu.origin is not None and gpu.count >= target
    wait_for(painted, None, "waiting for private GPU frames")
    return window, healthy


def await_selection(healthy, active):
    """Read the owner's one choice. A closed pipe without one ends an unused viewer cleanly."""
    global PORT, GUID
    status("waiting_for_selection", **active)
    os.set_blocking(args.selection_fd, False)
    raw = b""
    while not raw.endswith(b"\n"):
        healthy()
        if not select.select([args.selection_fd], [], [], .1)[0]:
            continue
        part = os.read(args.selection_fd, 4096)
        if not part:
            raise RecordingEnded("no_selection")
        raw += part
        if len(raw) > 4096:
            raise RuntimeError("oversized selection")
    os.close(args.selection_fd)
    choice = json.loads(raw, object_pairs_hook=unique_fields)
    if (not isinstance(choice, dict) or set(choice) != {"port", "guid"}
            or type(choice["port"]) is not int or not 0 < choice["port"] <= 65535
            or not re.fullmatch(r"[1-9][0-9]{0,14}", str(choice["guid"])) or int(choice["guid"]) >= 1 << 48):
        raise RuntimeError("invalid selection")
    args.port, PORT, GUID = choice["port"], str(choice["port"]), str(choice["guid"])


def select_observation(logfile, env, active, video, *, gpu=None, window=None):
    """One pass through the copied viewer. An uncertain input ends this take."""

    if env["DISPLAY"] != DISPLAY or env["XAUTHORITY"] != str(WORK / "capture.xauth"):
        raise RuntimeError("private viewer target unavailable")
    waiting = window is not None
    if not waiting:
        status("waiting_for_private_window", **active)
    receipts = active["privateEntry"] = {}
    entry = observation_clock.selected

    def progress():
        check_stop(logfile)
        if gpu is not None:
            health = gpu.poll()
            if "error" in health or gpu.closed or (gpu.origin is not None and
                    (gpu.origin["width"], gpu.origin["height"]) != (video.width, video.height)):
                raise RecordingEnded("private_gpu_unavailable")
        if bind_viewer_session() != SESSION:
            raise RuntimeError("filtered viewer target changed")
        check_stop(logfile)
        return entry.stage if observation_clock.complete else None

    def settled():
        # The observer appends its log while we read. A record caught half
        # written says nothing about the stage: read again, within a limit.
        stage = None

        def read():
            nonlocal stage
            stage = progress()
            return stage is not None
        wait_for(read, 5, "viewer log record stayed incomplete", logfile)
        return stage

    def locate():
        nonlocal window
        progress()
        window = desktop_window(env)
        return window

    if not waiting:
        wait_for(locate, None, "isolated game window did not open", logfile)
        # Keep the original subscription alive across the checkpoint and recorder
        # subprocesses. A transient FocusOut between them must also end this take.
        observation_clock.viewer = PrivateWatch(env, window, video)
    viewer = observation_clock.viewer

    def wait_paints(count):
        if gpu is not None:
            # Offscreen presents produce no X damage. Verify progress on
            # the same device stream while retaining the original X watch.
            progress()
            target = gpu.count + count
            def submitted():
                progress()
                return gpu.origin is not None and gpu.count >= target
            wait_for(submitted, None, "waiting for private GPU frames", logfile)
            return
        def ready():
            progress()
            return viewer.verify()
        for _ in range(count):
            viewer.ask(b"reset")
            wait_for(ready, None, "waiting for private viewer paints", logfile)

    def send(action):
        if action in receipts or desktop_window(env) != window:
            raise RecordingEnded("ambiguous_viewer_entry")
        progress()
        receipts[action] = "unknown"
        status("viewer-login" if action == "login" else "viewer-select", **active)
        if action == "login":
            while True:
                check_stop(logfile)
                if viewer.ask(b"type", (b"ok", b"more")) == b"ok":
                    break
        # The source may disappear during typing or the status write. Bind
        # again immediately before each Return and reject unsolicited entry.
        expected = "ready" if action == "login" else "listed"
        if settled() != expected:
            raise RecordingEnded("ambiguous_viewer_entry")
        entry.advance(expected, action)
        viewer.ask(action.encode("ascii"))
        check_stop(logfile)

    # Same initial paint requirement as gpu_capture.synthetic_input.
    wait_paints(1 if waiting else 30)
    if settled() != "ready" or entry.focus is None:
        raise RuntimeError("local synthetic login unavailable")
    check_stop(logfile)
    viewer.ask(b"focus:" + entry.focus)
    entry.focus = None
    send("login")
    # A client in about forty never asks for its characters and never will.
    # The others need two seconds. Let the owner start another one soon.
    wait_for(lambda: progress() == "listed", 4 if FILTERED_GPU else 20,
             "synthetic character selection did not load", logfile)
    receipts["login"] = "character_list"
    wait_paints(1)
    send("selection")

    def attached():
        return progress() == "attached" and entry.synced and observation_clock.verified_ns > 0

    # An ignored Return or clean EOF ends the one watched world connection.
    wait_for(attached, None, "spectator did not enter the world", logfile)
    wait_paints(1)
    if settled() != "attached" or not entry.synced or observation_clock.verified_ns <= 0:
        raise RecordingEnded("unconfirmed_viewer_entry")
    check_stop(logfile)
    receipts["selection"] = "confirmed"
    return window


def enter_private_viewer(logfile, env):
    window = []

    def locate():
        result = subprocess.run(["xwininfo", "-root", "-tree"], env=env, capture_output=True, text=True, timeout=5)
        match = re.search(r'(0x[0-9a-f]+) "World of Warcraft"', result.stdout)
        if match:
            window[:] = [match[1]]
            return True
        return False

    wait_for(locate, 60, "isolated game window did not open", logfile)
    time.sleep(8)
    check_stop(logfile)
    rect = window_rect(window[0], env)
    points = [str(axis) for location in ((636, 427), (637, 497), (649, 596))
              for axis in login_point(rect, *location)]
    subprocess.run([sys.executable, "input.py", window[0], "login", *points],
                   cwd=WORK, env=env, check=True, timeout=20)
    wait_for(lambda: "SMSG_CHAR_ENUM" in logfile.read_text(), 20, "synthetic character selection did not load", logfile)
    time.sleep(2)
    check_stop(logfile)
    point = login_point(window_rect(window[0], env), 640, 730)
    subprocess.run([sys.executable, "input.py", window[0], "click", *map(str, point)],
                   cwd=WORK, env=env, check=True, timeout=20)
    return window[0]


def window_rect(window, env):
    result = subprocess.run(["xwininfo", "-id", window, "-stats"], env=env | {"LC_ALL": "C"},
                            capture_output=True, check=True, text=True, timeout=5)
    coords = []
    for label in ("Absolute upper-left X", "Absolute upper-left Y", "Width", "Height"):
        match = re.search(rf"(?m)^\s*{label}:\s*(-?\d+)\s*$", result.stdout)
        if match is None:
            raise RuntimeError("could not determine the copied viewer window geometry")
        coords.append(int(match[1]))
    return coords


def login_point(rect, x, y):
    left, top, width, height = rect
    # The stock login panel scales with the content height and is centered
    # horizontally. The reference copy's content was 1232x770 at (24,24).
    scale = height / 770
    return round(left + width / 2 + (x - 640) * scale), round(top + (y - 24) * scale)


def launcher_environment(caller_env):
    if OFFSCREEN:
        env = {key: caller_env[key] for key in ("HOME", "USER", "LOGNAME", "LANG", "LC_CTYPE", "LC_MESSAGES")
               if key in caller_env}
        env.update(PATH=os.defpath, XDG_RUNTIME_DIR=str(WORK / ".runtime"),
                   XDG_CONFIG_HOME=str(WORK / ".config"), XDG_CACHE_HOME=str(WORK / ".cache"),
                   XDG_DATA_HOME=str(WORK / ".data"))
    else:
        env = caller_env.copy()
    if DESKTOP:
        # Open the viewer on the X display checked during desktop startup.
        env.pop("WAYLAND_DISPLAY", None)
        env.pop("WAYLAND_SOCKET", None)
    elif not OFFSCREEN:
        env.update(XAUTHORITY=str(WORK / "capture.xauth"))
        if PRIVATE:
            for key in ("DISPLAY", "WAYLAND_DISPLAY", "WAYLAND_SOCKET"):
                env.pop(key, None)
        else:
            env["DISPLAY"] = DISPLAY
    env.update(STEAM_COMPAT_CLIENT_INSTALL_PATH=str(STEAM), STEAM_COMPAT_DATA_PATH=str(WORK / ".proton"),
               PRESSURE_VESSEL_VARIABLE_DIR=str(WORK / ".runtime"), PROTON_LOG_DIR=str(WORK))
    if not args.listen_game_audio:
        env.update(SDL_AUDIODRIVER="dummy", PULSE_SERVER="unix:" + str(WORK / ".no-audio"))
    return env


def renderer_environment(base):
    env = base.copy()
    if args.render_backend == "dxvk":
        for key in ("PROTON_USE_WINED3D", "PROTON_USE_WINED3D11", "LIBGL_ALWAYS_SOFTWARE"):
            env.pop(key, None)
        if args.render_device is not None:
            env["DXVK_FILTER_DEVICE_NAME"] = args.render_device.strip()
            env.pop("DXVK_FILTER_DEVICE_UUID", None)
        env.update(DXVK_LOG_PATH=str(WORK), DXVK_LOG_LEVEL="info")
    else:
        env.update(PROTON_USE_WINED3D="1", LIBGL_ALWAYS_SOFTWARE="1")
    return env


def detach():
    if os.path.lexists(WORK):
        raise FileExistsError(f"viewer output already exists: {WORK}")
    log = ROOT / f"{WORK.name}.launcher.log"
    receipt_path = ROOT / f"{WORK.name}.launcher.json"
    command = [sys.executable, "-B", str(Path(__file__).resolve()),
               *(arg for arg in sys.argv[1:] if arg != "--detach")]
    receipt = None
    try:
        with receipt_path.open("x") as retained, log.open("xb") as output:
            child = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=output,
                                     stderr=subprocess.STDOUT, start_new_session=True, close_fds=True)
            receipt = {"launcherPid": child.pid, "log": str(log), "status": str(WORK / "recording-status.json")}
            retained.write(json.dumps(receipt, indent=2) + "\n")
    finally:
        if receipt is not None:
            print(json.dumps(receipt), flush=True)


if __name__ == "__main__":
    if not OWNED_WINDOW and not OFFSCREEN:
        socket_path = f"/tmp/.X11-unix/X{DISPLAY_NUMBER}"
        lock_path = f"/tmp/.X{DISPLAY_NUMBER}-lock"
        if os.path.lexists(socket_path) or os.path.lexists(lock_path):
            parser.error(f"private X display {DISPLAY} is already occupied")
    os.umask(0o077)
    signal.signal(signal.SIGINT, stop)
    signal.signal(signal.SIGTERM, stop)
    ROOT.mkdir(parents=True, exist_ok=True, mode=0o700)
    if args.detach:
        try:
            detach()
        except OSError as error:
            parser.exit(1, f"{parser.prog}: {error}\n")
        sys.exit(0)
    WORK.mkdir(mode=0o700)
    sys.exit(record(launcher_environment(os.environ)))
