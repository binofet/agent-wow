"""Final loop of the private Warsong delivery stage, after camera validation.

Replaces the inline loop starting at target.mkdir. The owner's existing closed()
and process(k, i) still select closed inputs and validate and commit media first,
manifest last. Only the owner supplies cleared(): the current explicitly cleared
reservation, or None. Neither a reservation on disk nor privacyCleared grants it.
No discovery, recorder, sender or second media writer.
"""
from contextlib import contextmanager, ExitStack
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import signal
import stat
import threading
import time

from .mux import BLOCK_MS
from .terminal import _clear, _directory

_SECONDS = BLOCK_MS // 1000
_SOURCE = "source.json"


def _stops(target):
    return [p / mark for p in (target, target.parent)
            for mark in ("STOP_RECORDING", "STOP_VIEWERS", "STOP", "PAUSE")]


def _owner(reservation):
    keys = ("operator", "run", "validator", "source", "take")
    if (not isinstance(reservation, dict)
            or not all(isinstance(reservation.get(k), str) and reservation[k] for k in keys)
            or reservation["source"] != "PVP"
            or not re.fullmatch(r"[A-Za-z0-9_-]{1,128}", reservation["take"])
            or type(reservation.get("stop")) is not int
            or not 0 < reservation["stop"] < 2**63):
        raise ValueError("invalid Warsong reservation")
    return {k: reservation[k] for k in (*keys, "stop")}


def _pin(stack, path):
    fd = os.open(path, os.O_DIRECTORY | os.O_NOFOLLOW)
    stack.callback(os.close, fd)
    _check(fd, path)
    return fd


def _check(fd, path):
    if not os.path.samestat(os.fstat(fd), _directory(path)):
        raise ValueError("private directory replaced")


def _version(info):
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
            or stat.S_IMODE(info.st_mode) != 0o600 or info.st_nlink != 1):
        raise ValueError("expected private single-link file")
    return info.st_dev, info.st_ino, info.st_ctime_ns


def _current(folder):
    try:
        return _version(os.stat(_SOURCE, dir_fd=folder, follow_symlinks=False))
    except FileNotFoundError:
        return None


@contextmanager
def _locked(folder):
    # All producer generations serialize the compare AND rename/unlink on the
    # stable asset directory. Locking source.json would lock the old inode.
    fcntl.flock(folder, fcntl.LOCK_EX)
    try:
        yield
    finally:
        fcntl.flock(folder, fcntl.LOCK_UN)


def _unique_fields(pairs):
    # Never let a later value override a conflicting privacy or identity field.
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate Warsong sequence zero field")
    return fields


def _verify_zero(directory, take, origin):
    # process() has already validated the A/V. Bind to its committed timestamp,
    # never the process start, spool origin or arrival time.
    fd = os.open("000000.json", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                 dir_fd=directory)
    with os.fdopen(fd, "rb") as file:
        before = _version(os.fstat(fd))
        row = json.load(file, object_pairs_hook=_unique_fields)
        if (before != _version(os.stat("000000.json", dir_fd=directory, follow_symlinks=False))
                or row["source"] != "PVP" or row["take"] != take
                or type(row["sequence"]) is not int or row["sequence"] != 0
                or row["startUtc"] != time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(origin))
                or row["privacyCleared"] is not True or row["gameAudio"] is not True
                or row["live"] is not True or row["recorded"] is not False):
            raise ValueError("unexpected Warsong sequence zero")


class _Handoff:
    def __init__(self, folder):
        self.folder = folder
        self.previous = _current(folder)
        self.published = None
        self.retired = False

    def withdraw(self):
        if self.published is None:
            return
        self.retired = True
        fd, version = self.published
        self.published = None
        try:
            with _locked(self.folder):
                if _current(self.folder) == version:
                    os.unlink(_SOURCE, dir_fd=self.folder)
                    os.fsync(self.folder)
        finally:
            os.close(fd)

    def update(self, binding, allowed):
        if self.retired:
            return
        if not allowed():
            self.withdraw()
            return
        if self.published is not None:
            if _current(self.folder) != self.published[1]:
                self.withdraw()
            return

        tmp = ".source-" + secrets.token_hex(16)
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                     0o600, dir_fd=self.folder)
        try:
            with os.fdopen(fd, "wb", closefd=False) as file:
                file.write(json.dumps(binding).encode())
                file.flush()
                os.fsync(fd)
            with _locked(self.folder):
                if not allowed() or _current(self.folder) not in (None, self.previous):
                    self.retired = True
                    return
                if _version(os.fstat(fd)) != _version(os.stat(
                        tmp, dir_fd=self.folder, follow_symlinks=False)):
                    raise ValueError("staged binding replaced")
                os.replace(tmp, _SOURCE, src_dir_fd=self.folder, dst_dir_fd=self.folder)
                tmp = None
                # Retain the inode even if another generation replaces the path.
                # Neither inode reuse nor byte-identical contents prove ownership.
                self.published = fd, _version(os.fstat(fd))
                os.fsync(self.folder)
        finally:
            if self.published is None:
                try:
                    if tmp is not None and os.path.samestat(os.fstat(fd), os.stat(
                            tmp, dir_fd=self.folder, follow_symlinks=False)):
                        os.unlink(tmp, dir_fd=self.folder)
                finally:
                    os.close(fd)
        if not allowed():
            self.withdraw()


@contextmanager
def _termination():
    # The native delivery stage is a foreground process. Convert its default
    # SIGTERM into a normal loop exit so finally runs. Respect host handlers.
    stopping = threading.Event()
    install = (threading.current_thread() is threading.main_thread()
               and signal.getsignal(signal.SIGTERM) == signal.SIG_DFL)
    if install:
        signal.signal(signal.SIGTERM, lambda *_: stopping.set())
    try:
        yield stopping
    finally:
        if install:
            signal.signal(signal.SIGTERM, signal.SIG_DFL)


def deliver(target, spec, reservation, *, closed, process, guard, cleared, admitted=None):
    """Run in the sole writer. guard() raises on a producer hold or lost custody.

    The private owner passes its existing encoder spec, reservation and callbacks.
    Legacy takes start at the penultimate closed input. A match admission
    instead starts at the first whole interval after positive observation.
    """
    owner = _owner(reservation)
    take, until = owner["take"], owner["stop"]
    share = Path.home() / ".local/share"
    root = share / "atlas-fleet/incoming/party-line-goo35/PVP"
    assets = share / "party-line"
    if target != root / take or type(spec["start"]) is not int:
        raise ValueError("wrong Warsong target or media clock")
    stops = _stops(target)
    if guard() is False or time.time() >= until or not _clear(stops):
        return
    for parent in (root.parent.parent, root.parent, root):
        _directory(parent)
    with ExitStack() as stack:
        stopping = stack.enter_context(_termination())
        assets.mkdir(mode=0o700, exist_ok=True)
        folder = _pin(stack, assets)
        handoff = _Handoff(folder)
        if admitted is not None and handoff.previous is not None:
            raise ValueError("existing Warsong release")
        target.mkdir(mode=0o700)
        directory = _pin(stack, target)
        info = os.fstat(directory)
        if admitted is None:
            first = max(int(name[:-4]) for name in closed()
                        if re.fullmatch(r"[0-9]{6}\.mkv", name)) - 1
        else:
            if not spec["start"] <= admitted <= time.time():
                raise ValueError("invalid Warsong admission")
            first = math.ceil((admitted - spec["start"]) / _SECONDS)
        if first < 0:
            raise ValueError("no complete Warsong start pair")
        origin = spec["start"] + first * _SECONDS
        if origin <= 0 or time.time() >= until or (admitted is None and origin > time.time()):
            raise ValueError("invalid Warsong media origin")
        binding = dict(take=take, device=info.st_dev, inode=info.st_ino,
                       origin=origin, until=until)

        def active():
            if guard() is False:
                return False
            _check(directory, target)
            _check(folder, assets)
            return _clear(stops) and not stopping.is_set() and time.time() < until

        def allowed():
            if not active():
                return False
            current = cleared()
            return current is not None and _owner(current) == owner and active()

        stack.callback(handoff.withdraw)
        i = 0
        while active():
            k = first + i
            if admitted is not None and origin + (i + 1) * _SECONDS > until:
                return
            # Original delivery loop's late-input check and closed.csv cadence.
            if time.time() > origin + _SECONDS * i + 12:
                raise RuntimeError("late closed input")
            if i:
                handoff.update(binding, allowed)
                if admitted is not None and handoff.retired:
                    raise PermissionError("Warsong release withdrawn")
            if f"{k:06}.mkv" not in closed():
                time.sleep(.16)
                continue
            if not active():
                break
            process(k, i)
            if i == 0:
                _verify_zero(directory, take, origin)
            i += 1


class _MatchEnded(Exception):
    """A newer observation retired this slot. All other exits hold the series."""


def _positive(value):
    if not re.fullmatch(r"[1-9][0-9]*", str(value)):
        raise ValueError("invalid Warsong observation")
    return int(value)


class MatchSeries:
    """Source-owner entry point, called once per explicitly reserved match.

    observe() returns the bound battleground state and encounter observation.
    safe() must positively confirm custody, privacy and no uncertain operation.
    No background task, implicit next reservation or retry on an unknown exit.
    """

    def __init__(self, *, session, body, start, stop):
        if (not isinstance(session, str) or not session or type(start) is not int
                or type(stop) is not int or not 0 < start < stop):
            raise ValueError("invalid Warsong source")
        self.session, self.body = session, _positive(body)
        self.start, self.stop = start, stop
        self.revision = self.visit = 0
        self.operator = None
        self.held = False

    def _match(self, bg, world, current):
        if (bg["sessionId"] != self.session or world["sessionId"] != self.session
                or _positive(world["selfGuid"]) != self.body
                or any(a["transport"] != "WRITTEN" for a in bg.get("attempts", ()))):
            raise ValueError("unconfirmed Warsong session or operation")
        visit = _positive(world["visitId"])
        # Status is a cache per queue slot. Age and global revision do not
        # identify a new match. Instance numbers can be reused after a leave.
        slots = bg["slots"]
        active = [s for s in slots if s.get("status") == "IN_PROGRESS"]
        if len({s.get("queueSlot", 0) for s in slots}) != len(slots):
            raise ValueError("duplicate Warsong slot")
        candidates = active if current is None else [
            s for s in slots if s.get("queueSlot", 0) == current[0]]
        if len(candidates) != 1:
            raise ValueError("missing or ambiguous Warsong slot")
        slot = candidates[0]
        revision = _positive(slot["observedRevision"])
        if revision < self.revision or revision > _positive(bg["revision"]) or visit < self.visit:
            raise ValueError("stale Warsong observation")
        status = slot.get("status", "NONE")
        ended = status in ("WAIT_LEAVE", "WAIT_QUEUE", "WAIT_JOIN", "NONE")
        if ended:
            if (active or slot.get("bgTypeId", 0) != (0 if status == "NONE" else 2)
                    or (status == "NONE" and any(slot.get(k) for k in
                                                 ("wireStatus", "mapId", "clientInstanceId")))):
                raise ValueError("conflicting Warsong slot")
        elif (len(active) != 1 or status != "IN_PROGRESS" or slot.get("bgTypeId") != 2
              or slot.get("mapId") != 489):
            raise ValueError("ambiguous Warsong slot")
        else:
            ident = (slot.get("queueSlot", 0), _positive(slot["clientInstanceId"]), visit)
            if current is not None and current != ident:
                raise ValueError("Warsong identity changed without a witnessed exit")
            leave = slot.get("autoLeaveMs", 0)
            if type(leave) is not int or leave < 0:
                raise ValueError("invalid Warsong exit")
            ended = leave > 0
            if not ended and world.get("mapId") != 489:
                raise ValueError("unconfirmed Warsong map")
        if ended:
            if current is None or revision <= self.revision:
                raise ValueError("unconfirmed Warsong boundary")
            self.revision = revision
            raise _MatchEnded
        if current is None and (revision <= self.revision or visit <= self.visit):
            raise ValueError("no fresh Warsong admission")
        self.visit, self.revision = visit, revision
        return ident

    def deliver(self, target, reservation, *, observe, safe, closed, validate,
                publish, cleared, qualified):
        """Use the existing owner's validator and atomic publish(name, bytes).

        validate(k, i, start) returns the checked MKV bytes and observed
        panel/audio/privacy attestations for that interval. cleared() supplies
        the owner's exact reservation. qualified(take, zero_digest) checks the
        separate production verdict for these bytes. None means still pending.
        """
        if self.held:
            raise PermissionError("Warsong series held")
        self.held = True
        owner = _owner(reservation)
        if owner["stop"] != self.stop or self.operator not in (None, owner["operator"]):
            raise ValueError("changed Warsong owner or stop")
        self.operator = owner["operator"]

        stops = _stops(target)

        def guard():
            if safe() is not True or time.time() >= self.stop or not _clear(stops):
                raise PermissionError("Warsong source held")
            return True

        guard()
        match = self._match(*observe(), None)
        admitted = time.time()
        zero = None

        def check():
            guard()
            self._match(*observe(), match)
            guard()

        def clearance():
            current = cleared()
            if current is None:
                check()
                return None
            if _owner(current) != owner:
                raise PermissionError("different Warsong clearance")
            verdict = qualified(owner["take"], zero)
            if verdict is None:
                check()
                return None
            if verdict is not True:
                raise PermissionError("Warsong input disqualified")
            check()
            return current

        def process(k, i):
            nonlocal zero
            start = self.start + k * _SECONDS
            check()
            raw, proof = validate(k, i, start)
            if (not isinstance(raw, bytes) or not raw or proof.get("privacyCleared") is not True
                    or proof.get("gameAudio") is not True or proof.get("panel") != "PVP"
                    or proof.get("audioSource") != "PVP"):
                raise PermissionError("unverified Warsong picture or sound")
            digest = hashlib.sha256(raw).hexdigest()
            row = dict(source="PVP", panel="PVP", audioSource="PVP", take=owner["take"],
                       sequence=i, content="Warsong camera", audio="game-only stereo 48000 Hz PCM",
                       startUtc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(start)),
                       endUtc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(start + _SECONDS)),
                       durationMs=BLOCK_MS, sha256=digest, privacyCleared=True, gameAudio=True,
                       recorded=False, live=True)
            check()
            for ext, data in (("mkv", raw), ("json", json.dumps(row).encode())):
                guard()
                name = f"{i:06d}.{ext}"
                if publish(name, data) is False:
                    raise ValueError("Warsong publish failed")
                path = target / name
                version = _version(path.lstat())
                if path.read_bytes() != data or version != _version(path.lstat()):
                    raise ValueError("unconfirmed Warsong seal")
            if not i:
                zero = digest

        try:
            deliver(target, {"start": self.start}, owner, closed=closed, process=process,
                    guard=guard, cleared=clearance, admitted=admitted)
        except _MatchEnded:
            guard()
            if os.path.lexists(Path.home() / ".local/share/party-line" / _SOURCE):
                raise PermissionError("Warsong boundary held")
            self.held = False
            return "match_ended"
        return "held"
