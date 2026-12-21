"""Run Party Line from a checkout. One private sender per login across checkouts."""
import argparse
from contextlib import ExitStack, contextmanager
import ctypes
from dataclasses import dataclass, field
import fcntl
from functools import cached_property
import hashlib
import io
import json
import math
import os
from pathlib import Path
import re
import select
import shutil
import stat
import struct
import sys
import tempfile
import threading
import time
import uuid
import weakref

if __name__ == "__main__":
    # Both kinds of worker may restart mid-show. Resolve imports and subprocess
    # paths against one private copy even if the team pulls a new revision.
    import atexit
    snapshot = tempfile.TemporaryDirectory(prefix="party-line-")
    atexit.register(snapshot.cleanup)
    package = Path(snapshot.name) / "partyline"
    package.mkdir(mode=0o700)
    for module in Path(__file__).resolve().parent.glob("*.py"):
        shutil.copyfile(module, package / module.name)
    sys.path.insert(0, snapshot.name)

from partyline import music, mux, output, release, sender, terminal


class Problem(Exception):
    pass


def private(path):
    terminal._directory(path)
    return path


def create(path):
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    return private(path)


def write(path, data):
    with path.open("xb") as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())


def file_stamp(path, s):
    if (not stat.S_ISREG(s.st_mode) or stat.S_IMODE(s.st_mode) != 0o600
            or s.st_uid != os.getuid() or s.st_nlink != 1):
        raise Problem(f"Expected a private 0600 file at {path}")
    return s.st_dev, s.st_ino, s.st_ctime_ns


def stamp(path):
    s = path.lstat()
    if s.st_size > 4096:
        raise Problem(f"Oversized control file at {path}")
    return file_stamp(path, s)


@dataclass(frozen=True)
class Host:
    home: Path
    recovery: object = None

    @property
    def assets(self):
        return self.home / ".local/share/party-line"

    @property
    def state(self):
        return self.home / ".local/state/party-line"

    @property
    def legacy(self):
        # Existing Laniakea senders lock these directories. Never create,
        # reset or repurpose their state when starting a new session.
        return self.home / "dev/.wb-khadgar-1218/youtube-show/night/continuity"

    def stops(self):
        c = self.legacy
        night = c.parent
        old = [night.parent, night, night / "yt", night / "yt2", night / "regular", c]
        for folder in (c / "morning", c / "day"):
            old.extend([folder, folder / "air", folder / "youtube"])
        extra = list(self.recovery.stops) if self.recovery else []
        return (extra + [d / "STOP" for d in old] + [self.state / "runs/STOP"] +
                [c / "day/YOUTUBE-HOLD", c / "morning/YOUTUBE-HOLD",
                 self.state / "STOP", self.state / "YOUTUBE-HOLD"])

    def check(self, *, local=False):
        for stop in self.stops():
            if not terminal._clear([stop]):
                raise Problem(f"Operator hold active at {stop}")
        if not self.assets.exists():
            raise Problem(f"Missing Party Line assets at {self.assets}")
        path = private(self.assets) / "recombobulating.flv"
        if path.resolve() != path or not path.is_file():
            raise Problem(f"Missing standby clip at {path}")
        raw = path.read_bytes()
        if hashlib.sha256(raw).hexdigest() != mux.STANDBY_SHA:
            raise Problem(f"Wrong standby clip at {path}")
        mux.Splicer(raw)
        if not local:
            output._AV()
        return raw


@contextmanager
def ownership(host, checking=False):
    # Lock before allocating any new run, including while waiting at the tty.
    # terminal.run also holds its original lock on the runs directory.
    with ExitStack() as stack:
        c = host.legacy
        state = host.state if checking else create(host.state)
        locks = []
        for path in (state, c / "morning", c / "day", c / "day/youtube"):
            try:
                fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            except FileNotFoundError:
                if path == host.state and not checking:
                    raise
                continue
            stack.callback(os.close, fd)
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise Problem(f"Party Line already has an owner at {path}") from None
            locks.append((path, fd))
        yield locks


def unique_fields(pairs):
    fields = {}
    for key, value in pairs:
        if key in fields:
            raise Problem("Duplicate camera field")
        fields[key] = value
    return fields


class _PinWatch:
    def __init__(self):
        self.lock = threading.Lock()
        self.failed = False


@dataclass(frozen=True, kw_only=True)
class BoundShot(sender.Verified):
    revocable = True
    control: Path
    version: tuple
    until: int | str
    directory: Path
    identity: tuple
    original: sender.Verified
    seals: tuple = ()
    _watch: _PinWatch = field(default_factory=_PinWatch, init=False, compare=False, repr=False)

    @property
    def stream(self):
        return self.directory, self.identity

    @cached_property
    def invalidated(self):
        # Arm before checking the exact file and directory identities.
        # Only this shot owns the descriptor. The final check needs no
        # thread, blocking reads or further path lookups.
        libc = ctypes.CDLL(None)
        fd = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
        if fd < 0:
            raise Problem("Cannot pin camera release")
        weakref.finalize(self, os.close, fd)
        # linux/inotify.h: DONT_FOLLOW, DELETE_SELF, MOVE_SELF, ATTRIB.
        common = 0x02000000 | 0x400 | 0x800 | 0x04
        written = 0x02 | 0x08  # MODIFY, CLOSE_WRITE
        for path, mask in ((self.control, common | written), (self.directory, common)):
            if libc.inotify_add_watch(fd, os.fsencode(path), mask) < 0:
                raise Problem("Cannot pin camera release")
        # Public GPU cuts also pin both original manifests and media.
        # Install watches before checking stamps to close the receive race.
        if self.seals:
            if len(self.seals) != 4 or self.sequence < 2:
                raise Problem("Incomplete pair")
            for i, expected in enumerate(self.seals):
                suffix = ("json", "mkv")[i % 2]
                path = self.directory / f"{self.sequence - 1 + i//2:06d}.{suffix}"
                if (libc.inotify_add_watch(fd, os.fsencode(path), common | written) < 0
                        or file_stamp(path, path.lstat()) != expected):
                    raise Problem("Camera seal changed")
        events = select.poll()
        events.register(fd, select.POLLIN)
        header = struct.Struct("iIII")  # struct inotify_event
        revoked = False

        def changed():
            nonlocal revoked
            if revoked:
                return True
            while events.poll(0):
                # Latch even on an error, a truncated record, or overflow.
                # Named events are children (e.g. a new segment's chmod).
                # A change to either pinned object itself has no name.
                revoked = True
                data = os.read(fd, io.DEFAULT_BUFFER_SIZE)
                pos = 0
                while pos + header.size <= len(data):
                    size = header.unpack_from(data, pos)[3]
                    if not size:
                        return True
                    pos += header.size + size
                if not pos or pos != len(data):
                    return True
                revoked = False
            return False

        return changed

    def intact(self, now, *, wait=False):
        return self._intact(now, wait, staging=False)

    def _intact(self, now, wait, *, staging):
        # The lane, audio and compositor may share a pin. Serialize even the
        # first cached-property lookup, and latch a failed watch forever.
        # The final transport guard must never wait for a concurrent check.
        watch = self._watch
        if not watch.lock.acquire(blocking=wait):
            return False
        try:
            return (not watch.failed and release.covers(self.until, now + mux.BLOCK_MS / 1000)
                    and (self.original.staging(now) if staging else self.original.current(now))
                    and not self.invalidated())
        except (OSError, Problem, AttributeError, RuntimeError, ValueError, struct.error):
            watch.failed = True
            return False
        finally:
            watch.lock.release()

    def staging(self, now):
        return self._current(now, staging=True)

    def current(self, now):
        return self._current(now, staging=False)

    def _current(self, now, *, staging):
        try:
            if not self._intact(now, True, staging=staging):
                return False
            info = self.directory.lstat()
            return (self.oldest is not None
                    and (info.st_dev, info.st_ino) == self.identity
                    and info.st_uid == os.getuid() and stat.S_IMODE(info.st_mode) == 0o700
                    and stamp(self.control) == self.version)
        except (OSError, Problem):
            return False


# Each source owner can publish and revoke independently. Do not search
# the incoming tree or accept a path or a display label from a descriptor.
CAMERA_SCAN = .25  # Original input discovery cadence.
CONTROLS = {"WORLD": "source-WORLD.json", "INSTANCE": "source-INSTANCE.json", "PVP": "source.json"}
# Arathi Basin and Alterac Valley need a reader with the neutral strip.
EXTENDED_PVP_MAPS = (529, 30)


class Camera:
    """Bind only the camera owner's explicit handoff. Never pick the newest file."""
    def __init__(self, host, lane="PVP"):
        from partyline import pvp
        self.pvp = pvp
        self.lane = lane
        pvp.content_for(lane)
        self.control = private(host.assets) / CONTROLS.get(lane, f"source-{lane}.json")
        self.version = stamp(self.control)
        data = json.loads(self.control.read_bytes(), object_pairs_hook=unique_fields)
        now = time.time()
        fields = {"take", "device", "inode", "origin", "until"}
        # The running Warsong-only compositor requires exactly five fields.
        # An extended binding must never be accepted by that older reader.
        if (lane == "PVP" and isinstance(data, dict) and data.get("until") == release.OWNER_STOP
                and type(data.get("mapId")) is int and data["mapId"] in EXTENDED_PVP_MAPS):
            fields.add("mapId")
        if (stamp(self.control) != self.version or not isinstance(data, dict)
                or set(data) != fields
                or not isinstance(data["take"], str)
                or not re.fullmatch(r"[a-zA-Z0-9_-]{1,128}", data["take"])
                or any(type(data[k]) is not int or data[k] <= 0 for k in ("device", "inode", "origin"))
                or data["origin"] > now
                or not (type(data["until"]) is int and now < data["until"] < 2**63
                        or data["until"] == release.OWNER_STOP)):
            raise Problem("Invalid or expired camera binding")
        root = host.home / ".local/share/atlas-fleet/incoming/party-line-goo35" / lane / data["take"]
        ds = private(root).lstat()
        identity = (ds.st_dev, ds.st_ino)
        if identity != (data["device"], data["inode"]):
            raise Problem("Camera directory changed")
        self.args = (str(root), identity, data["take"], data["origin"], data["until"])
        self.reader = None

    def probe(self, slate):
        _, _, _, origin, _ = self.args
        start = mux.first_playable(origin, time.time())
        splicer = mux.Splicer(slate)
        for n in (start, start + 1):
            item = self.pvp.prepare(*self.args, n, lane=self.lane)
            splicer.program(item.flv)
            if not self.bound(item).current(time.time()):
                raise Problem("Camera withdrawn or stale")

    def bind(self, run):
        # The isolated worker only receives a pinned literal tuple. It has
        # neither a stream key nor any executable supplied by the operator.
        code = ("from partyline.pvp import serve\n\ndef stream():\n    serve(*"
                + repr(self.args) + f", lane={self.lane!r})\n").encode()
        digest = hashlib.sha256(code).hexdigest()
        adapter = run / (digest + ".py")
        write(adapter, code)
        self.reader = self.pvp.Reader(adapter, digest, until=self.args[-1])

    def bound(self, item, *, seals=()):
        return BoundShot(item.sequence, item.captured, item.flv, item.oldest, muted=item.muted,
                         control=self.control, version=self.version, until=self.args[-1],
                         directory=Path(self.args[0]), identity=self.args[1], original=item, seals=seals)

    def active(self):
        try:
            return stamp(self.control) == self.version
        except (OSError, Problem):
            return False

    def __call__(self):
        if not self.active():
            return
        for item in self.reader():
            shot = self.bound(item)
            if not shot.current(time.time()):
                return
            yield shot

    def cancel(self):
        self.reader.cancel()


def camera(host, lane="PVP", *, quiet=False):
    try:
        return Camera(host, lane)
    except ImportError:
        message = "This checkout lacks the PvP reader."
    except FileNotFoundError:
        message = f"Waiting for {CONTROLS[lane]} and camera directory."
    except (OSError, ValueError, Problem, TypeError, RecursionError) as exc:
        message = f"Camera binding unavailable ({type(exc).__name__})."
    if not quiet:
        print(lane, "unavailable.", message)
    return None


class Input:
    """One independently renewable camera. Never carry a queue across a release."""
    def __init__(self, host, folder, lane, event):
        self.host, self.folder, self.lane = host, folder, lane
        self.event, self.cancelled = event, threading.Event()
        self.source = None
        self.takes = {}

    def __call__(self):
        # An EOF returns to Feed.pump, invalidating this lane's current and
        # queued pictures before waiting for a new release. No cross-lane lock.
        while not self.cancelled.is_set():
            source = camera(self.host, self.lane, quiet=True)
            if source is None:
                self.cancelled.wait(CAMERA_SCAN)
                continue
            # Re-publication of the same take cannot change its origin, extend
            # the hard stop, or un-latch its monotonic cutoff on a clock rollback.
            key = source.args[:3]
            prior = self.takes.get(key)
            if prior is None:
                source.bind(self.folder)
                self.takes[key] = source
            elif prior.args == source.args:
                source.reader = prior.reader
            else:
                raise Problem("Changed camera clock")
            self.source = source
            source.reader.active = source.active
            if self.cancelled.is_set():
                return
            self.event("camera bound", self.lane, source.args[2])
            yield from source()
            return

    def cancel(self):
        self.cancelled.set()
        if self.source is not None:
            self.source.cancel()


def owned(root):
    fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        return False
    except BlockingIOError:
        return True
    finally:
        os.close(fd)


def control(host, stop):
    root = host.state
    if not root.exists():
        print("Party Line is idle.")
        return
    path = private(root) / "current"
    if not path.exists():
        print("No session recorded.")
        return
    stamp(path)
    name = path.read_text().strip()
    if not re.fullmatch(r"run-[0-9a-f]{32}", name):
        raise Problem("Bad session pointer")
    run = private(root / "runs" / name)
    if stop:
        # Publish the cancellation *before* looking at ownership or a
        # possibly half-written receipt. It follows only this predecessor.
        try:
            write(root / ("cancel-" + name), b"operator stop\n")
        except FileExistsError:
            pass
        parent = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            os.fsync(parent)
        finally:
            os.close(parent)
        if owned(run):
            # Preserve the original run-local stop for every live launcher.
            try:
                write(run / "STOP", b"operator stop\n")
            except FileExistsError:
                pass
            print("Stop requested for", run, flush=True)
        deadline = time.monotonic() + 8
        while owned(run) or (owned(root) and path.read_text().strip() == name):
            if time.monotonic() >= deadline:
                raise Problem("Stop pending. Check ./connect status before restarting.")
            time.sleep(.05)
        if path.read_text().strip() != name:
            raise Problem("Cancellation recorded for the previous run. Session changed. Check ./connect status.")
        if not (run / "ended.json").is_file():
            raise Problem("Launcher exited without an end receipt.")
        print("Stopped.", run)
    elif (run / "ended.json").is_file():
        print("Stopped.", run)
    elif not owned(run):
        print("No launcher running. Last run has no end receipt.", run)
    else:
        print("Session", run)
        log = run / "status.log"
        if log.exists():
            with log.open("rb") as f:
                f.seek(max(0, f.seek(0, 2) - 2048))
                lines = f.read().decode().strip().splitlines()
                print(lines[-1] if lines else "Waiting for first transport event.")
        else:
            print("No transport event recorded.")


def program_mix(host, factory=music.Mixer):
    """An explicit private mix. No auto-discovery, retargeting or file watcher."""
    import wave

    root = private(host.assets)
    path = root / "mix.json"

    def read():
        before = stamp(path)
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as f:
            if file_stamp(path, os.fstat(f.fileno())) != before:
                raise Problem("Mix controls changed")
            cfg = json.loads(f.read(4097), object_pairs_hook=unique_fields)
        if (before != stamp(path) or not isinstance(cfg, dict)
                or set(cfg) != {"music", "musicDb", "gameDb", "muteMusic", "muteGame"}
                or type(cfg["music"]) is not bool):
            raise Problem("Invalid private mix.json")
        return cfg["music"], music.Levels(cfg["musicDb"], cfg["gameDb"],
                                          cfg["muteMusic"], cfg["muteGame"])

    enabled, _ = read()
    pcm = b"\0\0"
    track = root / "music.wav"
    if enabled:
        with os.fdopen(os.open(track, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as f:
            version = file_stamp(track, os.fstat(f.fileno()))
            with wave.open(f, "rb") as source:
                if (source.getnchannels(), source.getsampwidth(), source.getframerate()) != (1, 2, 48000):
                    raise Problem("Expected 48 kHz mono 16-bit PCM music.wav")
                pcm = source.readframes(source.getnframes())
                if len(pcm) != 2 * source.getnframes() or version != file_stamp(track, track.lstat()):
                    raise Problem("Incomplete or changed music.wav")

    def controls():
        try:
            private(root)
            active, levels = read()
            if active == enabled and (not enabled or version == file_stamp(track, track.lstat())):
                if enabled:
                    return levels
                return music.Levels(0, levels.game_db, True, levels.mute_game)
        except (OSError, ValueError, Problem, TypeError, OverflowError, RecursionError):
            pass
        # Withdrawal, a partial edit or a different asset never unmutes a bus.
        return music.Levels(0, 0, True, True)

    mix = factory(pcm, controls)
    mix.track = list(version) if enabled else None
    return mix


def commentary_mix(host, *, use_mix, key, voice_db, duck_db):
    from partyline.commentary import Commentary

    if (type(use_mix) is not bool or not isinstance(key, str)
            or not re.fullmatch(r"(?:(?:CTRL|SHIFT|ALT|LOGO|NUM)\+)*[a-zA-Z0-9_]+", key)):
        raise Problem("Use an XDG shortcut such as grave or CTRL+space.")
    if (not all(type(x) in (float, int) and math.isfinite(x) for x in (voice_db, duck_db))
            or voice_db > 0 or duck_db >= 0):
        raise Problem("Voice gain must be nonpositive and ducking must be negative, both finite dB.")

    def create_mix(pcm, controls):
        return Commentary(pcm, controls, key, voice_db, duck_db)

    mix = (program_mix(host, create_mix) if use_mix else
           create_mix(b"\0\0", lambda: music.Levels(0, 0, True, False)))
    # No capture state, arm, press or samples can cross a process boundary.
    mix.settings = dict(use_mix=use_mix, key=key, voice_db=voice_db, duck_db=duck_db,
                        track=getattr(mix, "track", None))
    return mix


def start(host, slate, mix=None, *, lanes=None, dual=False, cadence=mux.Cadence.STANDARD):
    runs = create(host.state / "runs")
    run = runs / ("run-" + uuid.uuid4().hex)
    run.mkdir(mode=0o700)
    # A preflight can hold the outer lock while current still points at a
    # crashed predecessor. Only this exact directory identifies the sender.
    fd = os.open(run, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        run_sender(host, runs, run, slate, mix, lanes=lanes, dual=dual, cadence=cadence)
    finally:
        os.close(fd)


def run_sender(host, runs, run, slate, mix=None, *, lanes=None, dual=False, cadence=mux.Cadence.STANDARD):
    write(run / "status.log", b"")
    pointer = run / "pointer"
    write(pointer, run.name.encode())
    pointer.replace(host.state / "current")
    lock = threading.Lock()
    receipt = dict(began=time.time(), attemptedBytes=None)
    if mix is None and not dual and (lanes is None or tuple(lanes) == tuple(CONTROLS)):
        receipt["programMode"] = ("standard" if lanes is None else
                                  "gpu30" if cadence is mux.Cadence.HD30 else "gpu")
    elif not dual and lanes == tuple(CONTROLS) and hasattr(mix, "settings"):
        mode = "gpu30-commentary" if cadence is mux.Cadence.HD30 else "gpu-commentary"
        receipt.update(programMode=mode, commentary=mix.settings)

    def report_attempted(total):
        receipt["attemptedBytes"] = total

    def report_end(reason):
        # A predecessor without final stop reconciliation is not eligible.
        receipt["stopClear"] = reason is None
        if reason is not None:
            receipt["endReason"] = reason

    def event(*args):
        with lock:
            line = " ".join(map(str, args))
            with (run / "status.log").open("a") as f:
                print(f"{time.time():.3f}", line, file=f)
            print(line, flush=True)

    print("YouTube can go live immediately. Recombobulating plays first. "
          "Ctrl+C or ./connect stop ends this run.", flush=True)
    program = None
    try:
        if lanes is None:
            folder = create(run / "input")
            feed = {lane: Input(host, folder, lane, event) for lane in CONTROLS}
        else:
            from partyline.gpu import Program
            program = feed = Program(host, lanes, dual, event, cadence=cadence)
        identity = host.state.stat()

        def permitted():
            return (os.path.samestat(identity, host.state.lstat())
                    and (host.recovery is None or host.recovery.intact()))

        terminal.run(runs, run.name, None, None, permitted, slate, feed,
                     event, stops=[*host.stops(), host.state / ("cancel-" + run.name)], youtube_ongoing=True,
                     login_home=host.home, mix=mix, report_attempted=report_attempted,
                     report_end=report_end, recovery=host.recovery)
    except sender.Ended:
        print("Cancelled before broadcast.")
    except BaseException:
        # Preserve the exception and any specific control decision. Never
        # copy an arbitrary exception message into the accounting receipt.
        receipt.setdefault("endReason", "sender_failure")
        raise
    finally:
        try:
            if program is not None:
                program.cancel()
        finally:
            receipt.update(ended=time.time(), senderStarted=(run / "sender.started").exists())
            write(run / "ended.json", json.dumps(receipt).encode())


def main():
    parser = argparse.ArgumentParser(
        prog="./connect",
        description="Party Line on YouTube. Running with no arguments can go live immediately "
                    "using your private ~/.config/yt/.key (0400 or 0600), even without a terminal. "
                    "Only a missing file allows hidden entry in a local terminal.",
        epilog="check verifies standby and probes each released camera offline. "
               "Standby plays until an approved camera is ready. Ctrl+C or stop ends just this run. "
               "check, status, stop and help never read the key.")
    parser.add_argument("command", choices=("check", "status", "stop", "preview", "preview-add", "preview-remove"), nargs="?")
    parser.add_argument("--mix", action="store_true", help=(
        "Opt into private mix.json beside the standby clip. Set music (true loads a private "
        "48 kHz mono PCM16 music.wav), musicDb and gameDb (dB up to 0), muteMusic and muteGame "
        "(booleans). Atomically replace this 0600 file for level and mute changes at block boundaries."))
    parser.add_argument("--commentary", action="store_true", help=(
        "On a public --gpu launch, show the muted Party Line panel. GNOME may prompt "
        "when you set up the shortcut. Select AirPods Max mSBC in Sound before arming "
        "(lower playback quality). Hold grave below Esc to speak. Add --mix for music."))
    parser.add_argument("--talk-key", help="Preferred XDG shortcut, default grave. Confirm GNOME's actual binding.")
    parser.add_argument("--voice-db", type=float, help="Commentary gain in dB, default 0, maximum 0.")
    parser.add_argument("--duck-db", type=float, help="Music adjustment while held, default -12 dB.")
    parser.add_argument("--recover-from", nargs=5, metavar=("RUN", "UNIT", "INVOCATION", "CHANNEL", "VIDEO"),
                        help="Operator-pinned systemd OnFailure handoff for a confirmed public sender failure.")
    parser.add_argument("--gpu", action="store_true", help=(
        "Use one persistent CUDA compositor and NVENC video encoder. Verify the resident "
        "fallback before accessing the saved key. Cleared game feeds can join later."))
    parser.add_argument("--fps30", action="store_true", help=(
        "Opt into the public --gpu 720p30 profile at 8 Mb/s CBR. Requires a new launch."))
    parser.add_argument("--camera", action="append", default=[], metavar="SLOT",
                        help="Enable another explicitly assigned source slot with --gpu.")
    parser.add_argument("--dual", action="store_true",
                        help="With --gpu, show two cleared views side by side with primary audio.")
    parser.add_argument("--slot", help="Operator-assigned input for preview-add or preview-remove.")
    parser.add_argument("--directory", help="Explicit private preview handoff for preview-add.")
    args = parser.parse_args()
    if args.commentary:
        if args.command or args.recover_from or not args.gpu:
            parser.error("--commentary requires a public --gpu launch")
        key = "grave" if args.talk_key is None else args.talk_key
        voice_db = 0 if args.voice_db is None else args.voice_db
        duck_db = -12 if args.duck_db is None else args.duck_db
    elif any(value is not None for value in (args.talk_key, args.voice_db, args.duck_db)):
        parser.error("talk settings require --commentary")
    if args.fps30 and (not args.gpu or args.command or args.recover_from):
        parser.error("--fps30 requires a normal public --gpu launch")
    if args.recover_from and (args.command or args.mix or args.gpu or args.camera
                              or args.dual or args.slot or args.directory):
        parser.error("recovery uses only the original public sender configuration")
    if args.command == "preview":
        args.gpu = True
    if args.command in ("preview-add", "preview-remove"):
        if not args.slot:
            parser.error("supply the source --slot")
        from partyline import preview
        return preview.change(Host(Path.home()), args.slot, args.directory, args.command == "preview-remove")
    if args.slot or args.directory:
        parser.error("--slot and --directory require a preview command")
    if (args.dual or args.camera) and not args.gpu:
        parser.error("additional slots and dual view require --gpu")
    if args.gpu and args.command == "check":
        parser.error("check is for the original isolated camera path")
    host = Host(Path.home())
    if args.recover_from:
        from partyline import recovery
        try:
            with (ownership(host, checking=True) as locks,
                  recovery.confirmed(host, locks, *args.recover_from) as guarded):
                slate = guarded.check()
                mix = guarded.recovery.restore_mix(guarded)
                mode = guarded.recovery.claim()
                return start(guarded, slate, mix, lanes=None if mode == "standard" else tuple(CONTROLS),
                             cadence=(mux.Cadence.HD30 if mode in ("gpu30", "gpu30-commentary")
                                      else mux.Cadence.STANDARD))
        except recovery.Refused:
            raise Problem("Could not confirm the failed sender, live event and exclusive custody.") from None
    if args.command in ("status", "stop"):
        return control(host, args.command == "stop")
    if args.command == "preview":
        from partyline import preview
        if args.mix:
            parser.error("preview uses isolated game audio or mute")
        with ownership(host, checking=True):
            return preview.run(host, host.check(local=True), (*CONTROLS, *args.camera), args.dual)
    with ownership(host, args.command == "check"):
        slate = host.check()
        if args.commentary:
            mix = commentary_mix(host, use_mix=args.mix, key=key, voice_db=voice_db, duck_db=duck_db)
        else:
            mix = program_mix(host) if args.mix else None
        if args.command is None:
            lanes = (*CONTROLS, *args.camera) if args.gpu else None
            return start(host, slate, mix, lanes=lanes, dual=args.dual,
                         cadence=mux.Cadence.HD30 if args.fps30 else mux.Cadence.STANDARD)
        if mix:
            try:
                silence = mux.Splicer(slate).silence
                mix.prepare(0, silence)
                mix.program(0, (silence,) * music.index(mux.BLOCK_MS))
                print("Private program mix verified.")
            finally:
                mix.close()
    # Don't hold the sender lock while doing the optional offline decode.
    print("Sender ready. Standby verified. No key read or YouTube connection.")
    ready = failed = False
    for lane in CONTROLS:
        source = camera(host, lane)
        if source is None:
            continue
        try:
            source.probe(slate)
        except Exception as exc:
            print(lane, f"camera probe failed ({type(exc).__name__}).")
            failed = True
        else:
            print("Two delayed gameplay blocks verified for", lane, source.args[2])
            ready = True
    if not ready:
        print("Standby only.")
        if failed:
            raise Problem("No released camera passed the probe.")


if __name__ == "__main__":
    os.umask(0o077)
    try:
        main()
    except (Problem, terminal.KeyProblem) as exc:
        sys.exit(f"Party Line: {exc}")
    except Exception as exc:
        # Avoid echoing library errors in a credential-bearing process.
        sys.exit(f"Party Line: {type(exc).__name__}. Check the private assets, FFmpeg and live source.")
