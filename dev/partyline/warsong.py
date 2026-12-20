"""Final loop of the private Warsong delivery stage, after camera validation.

Replaces the inline loop starting at target.mkdir. The owner's existing closed()
and process(k, i) still select closed inputs and validate and commit media first,
manifest last. Only the owner supplies cleared(): the current explicitly cleared
reservation, or None. Neither a reservation on disk nor privacyCleared grants it.
No discovery, recorder, sender or second media writer.
"""
from contextlib import contextmanager, ExitStack
import ctypes
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import select
import signal
import stat
import threading
import time

from . import pvp, release
from .mux import BLOCK_MS
from .terminal import _clear, _directory, _stop_latch

_SECONDS = BLOCK_MS // 1000
_SOURCE = "source.json"


def _stops(target):
    return [p / mark for p in (target, target.parent)
            for mark in ("STOP_RECORDING", "STOP_VIEWERS", "STOP", "PAUSE")]


def _running(until):
    return until == release.OWNER_STOP or time.time() < until


def _owner(reservation):
    keys = ("operator", "run", "validator", "source", "take")
    if (not isinstance(reservation, dict)
            or not all(isinstance(reservation.get(k), str) and reservation[k] for k in keys)
            or reservation["source"] != "PVP"
            or not re.fullmatch(r"[A-Za-z0-9_-]{1,128}", reservation["take"])
            or not release.covers(reservation.get("stop"), 1)):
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


def _stamp(info, *, permissions=None):
    # Rename and permission changes both update ctime.
    mode = info.st_mode if permissions is None else stat.S_IFMT(info.st_mode) | permissions
    identity = (info.st_dev, info.st_ino, info.st_uid, mode, info.st_nlink,
                info.st_size, info.st_mtime_ns)
    return identity, info.st_ctime_ns


def _version(info, mode=0o600):
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
            or stat.S_IMODE(info.st_mode) != mode or info.st_nlink != 1):
        raise ValueError("expected private single-link file")
    return _stamp(info)


def _matches(info, version):
    # A pending rename or chmod has no observed post-operation ctime yet.
    # The open descriptor prevents inode reuse during reconciliation.
    identity, ctime = version
    return _stamp(info)[0] == identity and (ctime is None or info.st_ctime_ns == ctime)


def _lookup(folder, name):
    try:
        return os.stat(name, dir_fd=folder, follow_symlinks=False)
    except FileNotFoundError:
        return None


def _current(folder, name=_SOURCE):
    info = _lookup(folder, name)
    return None if info is None else _version(info)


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


def _verify_zero(directory, take, origin, until):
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
                or row["privacyCleared"] is not True
                or row["live"] is not True or row["recorded"] is not False):
            raise ValueError("unexpected Warsong sequence zero")
        if "sceneCovered" in row:
            pvp.scene_muted(row, "PVP", until)
        elif row["gameAudio"] is not True or "until" in row or until == release.OWNER_STOP:
            raise ValueError("unexpected Warsong sequence zero")


class _Handoff:
    def __init__(self, folder, name=_SOURCE):
        self.folder = folder
        self.name = name
        # flock serializes separate opens. Serialize use of our own directory
        # descriptor too, but let loss revoke the pin even *during* rename.
        self.lock = threading.RLock()
        self._withdrawals = threading.RLock()
        self.previous = _current(folder, name)
        self.published = None
        self.disabled = None
        self.retired = False

    def _release_pin(self):
        if self.published is not None:
            fd, _ = self.published
            self.published = None
            self.disabled = None
            os.close(fd)

    def close(self):
        # Final exit owns the last attempt. Surface a persistent failure, but
        # never leave a descriptor to be closed again after its number is reused.
        try:
            self.withdraw()
        finally:
            with self._withdrawals, self.lock:
                self._release_pin()

    def _disable(self):
        # Readers require mode 0600. Invalidate the pinned control before
        # waiting for either lane's directory lock, even on normal exit.
        if self.published is None or self.disabled is not None:
            return
        fd, version = self.published
        info = os.fstat(fd)
        if _matches(info, version) and stat.S_IMODE(info.st_mode) == 0o600:
            # Either the chmod or the following stat may report an error
            # after the change. Remember both possible versions, never replay.
            self.disabled = _stamp(info, permissions=0)[0], None
            os.fchmod(fd, 0)
            current = os.fstat(fd)
            # A concurrent rename may still change ctime. In that case
            # reconcile under the directory lock after the rename finishes.
            if version[1] is not None and _matches(current, self.disabled):
                self.disabled = _stamp(current)

    def _remove(self):
        with _locked(self.folder):
            current = _lookup(self.folder, self.name)
            if current is None:
                return False
            if self.disabled is not None and _matches(current, self.disabled):
                self.disabled = _stamp(current)
            elif not _matches(current, self.published[1]):
                return False  # A different version belongs to its new owner.
            os.unlink(self.name, dir_fd=self.folder)
            return True

    def withdraw(self):
        self.retired = True
        removed = False
        try:
            # Only withdrawal can release the pin. Rename never waits
            # for this lock, so we can revoke across a competing rename.
            with self._withdrawals:
                try:
                    self._disable()
                finally:
                    with self.lock:
                        if self.published is not None:
                            # A failed removal retains the pin until close().
                            removed = self._remove()
                            self._release_pin()
        finally:
            if removed:
                os.fsync(self.folder)

    @contextmanager
    def _publication(self, allowed):
        # A clearance callback can stall. Never hold up another source's
        # withdrawal while it runs. If the directory is busy, wait for the
        # other writer and obtain fresh clearance before attempting a rename.
        while not self.retired and allowed():
            with self.lock:
                if self.retired:
                    break
                try:
                    fcntl.flock(self.folder, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    with _locked(self.folder):
                        pass
                    continue
                try:
                    yield not self.retired
                finally:
                    fcntl.flock(self.folder, fcntl.LOCK_UN)
                return
        yield False

    def _reveal(self, stopped):
        # Match only. Serialize the transition to 0600 with pin revocation.
        # No clearance callback, directory lock or flush inside this section.
        with self._withdrawals:
            if self.retired:
                return
            pin, hidden = self.published
            info = _lookup(self.folder, self.name)
            if info is None or _stamp(info) != hidden:
                raise ValueError("staged binding replaced")
            ready = _stamp(info, permissions=0o600)[0]
            if stopped() or self.retired:
                self.retired = True
                return
            self.published = pin, (ready, None)
            try:
                os.fchmod(pin, 0o600)
            except BaseException:
                # A failed chmod may already have taken effect. Reconcile
                # either version for cleanup without issuing a second grant.
                if _matches(os.fstat(pin), hidden):
                    self.published = pin, hidden
                raise
        # Withdrawal may disable the pin even while we read back its ctime.
        with self.lock:
            if self.retired or stopped():
                self.retired = True
                return
            visible = _version(os.fstat(pin))
            if visible[0] != ready:
                raise ValueError("binding changed during release")
            self.published = pin, visible

    def update(self, binding, allowed, *, stopped=None):
        if self.retired:
            return
        if not allowed():
            # Warsong can still be waiting for its initial clearance.
            if self.published is not None:
                self.withdraw()
            return
        published = self.published
        if published is not None:
            if _current(self.folder, self.name) != published[1]:
                self.withdraw()
            return

        # The rotating reader requires 0600. For matches keep the control
        # unreadable across rename, directory flush and the last observation.
        # Legacy and other lanes still commit directly by rename.
        mode = 0 if stopped is not None else 0o600
        tmp = ".source-" + secrets.token_hex(16)
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                     mode, dir_fd=self.folder)
        try:
            with os.fdopen(fd, "wb", closefd=False) as file:
                file.write(json.dumps(binding).encode())
                file.flush()
                os.fsync(fd)
            with self._publication(allowed) as cleared:
                if not cleared or _current(self.folder, self.name) not in (None, self.previous):
                    self.retired = True
                    return
                staged = _version(os.fstat(fd), mode)
                if staged != _version(os.stat(tmp, dir_fd=self.folder, follow_symlinks=False), mode):
                    raise ValueError("staged binding replaced")
                # Even a failed rename may have installed the file. Give
                # withdrawal the pin before the first potentially visible write.
                pin, fd = fd, None
                pending = staged[0], None
                self.published = pin, pending
                # If withdrawal saw no pin, it set retired before this check.
                # Otherwise it can disable the pinned inode across the rename.
                try:
                    if self.retired or (stopped is not None and stopped()):
                        self.retired = True
                        self._discard(tmp, pin)
                        return
                    os.replace(tmp, self.name, src_dir_fd=self.folder, dst_dir_fd=self.folder)
                    installed = _version(os.fstat(pin), mode)
                    if installed[0] != staged[0]:
                        raise ValueError("binding changed during rename")
                except BaseException:
                    self.retired = True
                    # Recover the exact ctime under the same lock when the
                    # post-rename descriptor check itself failed.
                    try:
                        current = _lookup(self.folder, self.name)
                        if current is not None and _matches(current, pending):
                            self.published = pin, _stamp(current)
                    finally:
                        self._discard(tmp, pin)
                    raise
                self.published = pin, installed
            if stopped is not None and (self.retired or stopped()):
                self.withdraw()
                return
            os.fsync(self.folder)
        finally:
            if fd is not None:
                try:
                    self._discard(tmp, fd)
                finally:
                    os.close(fd)
        if (stopped is not None and (self.retired or stopped())) or not allowed():
            self.withdraw()
        elif stopped is not None:
            self._reveal(stopped)
            if self.retired or stopped():
                self.withdraw()

    def _discard(self, tmp, fd):
        info = _lookup(self.folder, tmp)
        if info is not None and os.path.samestat(os.fstat(fd), info):
            os.unlink(tmp, dir_fd=self.folder)


class _Stop:
    """Latch a stop without taking a lock from the SIGTERM handler."""

    def __init__(self):
        self.requested = False
        self._wake = self._changed = None
        self._drain = threading.Lock()

    def set(self, *_):
        if not self.requested:
            self.requested = True
            if self._wake is not None:
                os.write(self._wake, b"1")

    def is_set(self):
        # Publication can beat the listener to a queued marker. Either
        # consumer must latch it before the other can report all clear.
        with self._drain:
            if not self.requested and self._changed is not None and self._changed():
                self.set()
            return self.requested

    @contextmanager
    def watch(self, paths, handoff):
        # A match can be readable while its owner is blocked in an observation
        # or write. Revoke on a local marker or signal without waiting for it.
        with ExitStack() as stack:
            markers = ctypes.CDLL(None).inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
            if markers < 0:
                raise OSError("cannot watch Warsong stops")
            stack.callback(os.close, markers)
            changed = _stop_latch(markers, paths)
            read, wake = os.pipe2(os.O_CLOEXEC | os.O_NONBLOCK)
            stack.callback(os.close, read)
            stack.callback(os.close, wake)
            events = select.poll()
            events.register(read, select.POLLIN)
            events.register(markers, select.POLLIN)
            errors = []

            def listen():
                try:
                    while not self.is_set():
                        for fd, flags in events.poll():
                            if flags != select.POLLIN:
                                raise OSError("lost Warsong stop watch")
                            if fd == read and not self.requested:
                                return  # The pin has already closed.
                except BaseException as exc:
                    self.set()
                    errors.append(exc)
                try:
                    handoff.withdraw()
                except BaseException as exc:
                    errors.append(exc)

            self._wake, self._changed = wake, changed
            try:
                if not _clear(paths):
                    self.set()
                listener = threading.Thread(target=listen, name="Warsong withdrawal")
                listener.start()
                try:
                    yield
                finally:
                    os.write(wake, b"0")
                    listener.join()
                    self.is_set()
                    if errors:
                        raise errors[0]
            finally:
                self._wake = self._changed = None


@contextmanager
def _termination():
    # The native delivery stage is a foreground process. Convert its default
    # SIGTERM into a normal loop exit so finally runs. Respect host handlers.
    stopping = _Stop()
    install = (threading.current_thread() is threading.main_thread()
               and signal.getsignal(signal.SIGTERM) == signal.SIG_DFL)
    if install:
        signal.signal(signal.SIGTERM, stopping.set)
    try:
        yield stopping
    finally:
        if install:
            signal.signal(signal.SIGTERM, signal.SIG_DFL)


def deliver(target, spec, reservation, *, closed, process, guard, cleared):
    """Run in the sole writer. guard() raises on a producer hold or lost custody.

    The private owner passes its existing encoder spec, reservation and callbacks.
    Start at the penultimate closed input, numbered zero in the new take.
    """
    with _termination() as stopping:
        _deliver(target, spec, reservation, closed=closed, process=process,
                 guard=guard, cleared=cleared, stopping=stopping, admitted=None)


def _verify_files(directory, files):
    for name, version in files.items():
        info = os.stat(name, dir_fd=directory, follow_symlinks=False)
        if pvp._version(info) != version:
            raise ValueError("Warsong seal changed")


def _deliver(target, spec, reservation, *, closed, process, guard, cleared, stopping, admitted,
             approvals=None):
    owner = _owner(reservation)
    take, until = owner["take"], owner["stop"]
    share = Path.home() / ".local/share"
    root = share / "atlas-fleet/incoming/party-line-goo35/PVP"
    assets = share / "party-line"
    if target != root / take or type(spec["start"]) is not int:
        raise ValueError("wrong Warsong target or media clock")
    stops = _stops(target)
    if guard() is False or not _running(until) or not _clear(stops):
        return
    for parent in (root.parent.parent, root.parent, root):
        _directory(parent)
    with ExitStack() as stack:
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
        if origin <= 0 or (admitted is None and origin > time.time()) or not _running(until):
            raise ValueError("invalid Warsong media origin")
        binding = dict(take=take, device=info.st_dev, inode=info.st_ino,
                       origin=origin, until=until)
        seals = {}

        def first_playable():
            # pvp.serve starts at the newest pair whose last frame has the
            # required 30 s delay. Before that, verify the first positive pair.
            return max(1, int((time.time() - origin - 30) // _SECONDS) - 2)

        def stopped():
            return not _running(until) or stopping.is_set()

        def active():
            if guard() is False:
                return False
            _check(directory, target)
            _check(folder, assets)
            # The final observation can itself withdraw this take, even
            # during private staging when there is no binding to recheck.
            return (_clear(stops) and not stopping.is_set() and _running(until)
                    and (admitted is None or not handoff.retired))

        def allowed():
            if not active():
                return False
            current = cleared()
            if current is None or _owner(current) != owner or not active():
                return False
            if admitted is not None and (handoff.published is None or seals):
                # Check after qualification, including the final check while
                # the binding is staged. Never expose a missing or swapped pair.
                first_cut = first_playable()
                for seq in {0, 1, 2, first_cut, first_cut + 1}:
                    if seq not in seals:
                        raise ValueError("missing Warsong prime interval")
                    _verify_files(directory, seals[seq])
            return not stopping.is_set()

        def writable(files=None):
            # A withdrawal may finish during the final media stat. Keep the
            # control and stop checks on the write side of that stat.
            published = handoff.published
            if handoff.retired or not (allowed() if published else active()):
                raise PermissionError("Warsong release withdrawn")
            if files:
                _verify_files(directory, files)
                _check(directory, target)
                _check(folder, assets)
            if (_current(folder) != (published[1] if published else None)
                    or stopped() or handoff.retired or handoff.published is not published):
                raise PermissionError("Warsong release withdrawn")

        if admitted is not None:
            stack.enter_context(approvals._bound(handoff))
            stack.enter_context(stopping.watch(stops, handoff))
        # Close before unbinding, so a concurrent withdrawal can still
        # disable the pinned release throughout final cleanup.
        stack.callback(handoff.close)
        i = 0
        while active():
            k = first + i
            if admitted is not None and not release.covers(until, origin + (i + 1) * _SECONDS):
                return
            # Original delivery loop's late-input check and closed.csv cadence.
            if time.time() > origin + _SECONDS * i + 12:
                raise RuntimeError("late closed input")
            # For a match, zero anchors the clock. The rotating reader needs
            # two more complete intervals before it can select this source.
            if i >= (1 if admitted is None else 3):
                if admitted is None:
                    handoff.update(binding, allowed)
                else:
                    handoff.update(binding, allowed, stopped=stopped)
                    if handoff.retired or stopped():
                        raise PermissionError("Warsong release withdrawn")
                    if handoff.published is not None:
                        seals.clear()
            if f"{k:06}.mkv" not in closed():
                time.sleep(.16)
                continue
            if not active():
                break
            if admitted is None:
                process(k, i)
            else:
                receipt = process(k, i, directory, writable, handoff.withdraw)
                if handoff.published is None:
                    seals[i] = receipt
                    # Bound pending metadata to the initial and delayed pairs
                    # plus the intervals that have not yet reached the reader.
                    oldest = first_playable()
                    for seq in list(seals):
                        if 2 < seq < oldest:
                            del seals[seq]
            if i == 0:
                _verify_zero(directory, take, origin, until)
            i += 1


class _MatchEnded(Exception):
    """A newer observation retired this slot. All other exits hold the series."""


def _positive(value):
    if not re.fullmatch(r"[1-9][0-9]*", str(value)):
        raise ValueError("invalid Warsong observation")
    return int(value)


class MatchApprovals:
    """One take, two independent decisions and a shared withdrawal path.

    The owner calls clear with its exact reservation. Production calls qualify
    with its verified take and sequence-zero digest. Either calls withdraw on
    loss, including during observation, validation and publication. A later
    grant cannot rearm this take. No callbacks run under the decision lock.
    """

    def __init__(self):
        self._lock = threading.Lock()
        self._owner = self._production = self._handoff = None
        self._retired = False

    def clear(self, reservation):
        with self._lock:
            if self._retired or self._owner is not None:
                raise PermissionError("Warsong owner decision already closed")
            self._owner = _owner(reservation)

    def qualify(self, take, zero_digest):
        with self._lock:
            if self._retired or self._production is not None:
                raise PermissionError("Warsong production decision already closed")
            self._production = take, zero_digest

    def withdraw(self):
        with self._lock:
            self._retired = True
            if self._handoff is not None:
                self._handoff.withdraw()

    @contextmanager
    def _bound(self, handoff):
        with self._lock:
            if self._retired or self._handoff is not None:
                raise PermissionError("Warsong approvals unavailable")
            self._handoff = handoff
        try:
            yield
        finally:
            with self._lock:
                self._retired = True
                self._handoff = None

    def _current(self, owner, zero_digest):
        with self._lock:
            if (self._retired or self._owner not in (None, owner)
                    or self._production not in (None, (owner["take"], zero_digest))):
                raise PermissionError("Warsong approvals withdrawn or mismatched")
            if self._owner is not None and self._production is not None:
                return owner


class MatchSeries:
    """Source-owner entry point, called once per explicitly reserved match.

    observe() returns the bound battleground state and encounter observation.
    safe() must positively confirm custody, privacy and no uncertain operation.
    The stop listener only revokes and exits with this call. No second writer,
    implicit next reservation or retry on an unknown exit.
    """

    def __init__(self, *, session, body, start, stop):
        if (not isinstance(session, str) or not session or type(start) is not int
                or not 0 < start < 2**63 or not release.covers(stop, start + 1)):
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
                publish, approvals):
        """Use the existing owner's validator and atomic publish(name, bytes).

        validate(k, i, start) returns the checked MKV bytes and observed
        panel/audio/privacy attestations for that interval. An open-ended or
        muted take requires explicit continuous scene coverage. Pass a fresh
        MatchApprovals per take. Missing decisions allow only private staging.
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
            if (stopping.is_set() or safe() is not True or not _running(self.stop)
                    or not _clear(stops) or stopping.is_set()):
                raise PermissionError("Warsong source held")

        def check():
            guard()
            self._match(*observe(), match)
            guard()

        def clearance():
            return approvals._current(owner, zero)

        def process(k, i, directory, writable, withdraw):
            nonlocal zero
            start = self.start + k * _SECONDS
            if start + _SECONDS > time.time():
                raise ValueError("incomplete Warsong interval")
            raw, proof = validate(k, i, start)
            writable()
            audio_source = proof.get("audioSource")
            game_audio = audio_source == "PVP"
            covered = proof.get("sceneCovered") is True
            if (not isinstance(raw, bytes) or not raw or proof.get("privacyCleared") is not True
                    or proof.get("take", owner["take"]) != owner["take"]
                    or proof.get("source", "PVP") != "PVP" or proof.get("panel") != "PVP"
                    or audio_source not in ("PVP", "muted") or proof.get("gameAudio") is not game_audio
                    or proof.get("until", self.stop) != self.stop
                    or (not covered and ("sceneCovered" in proof or not game_audio or self.stop == release.OWNER_STOP))):
                raise PermissionError("unverified Warsong picture or sound")
            # Run the reader's actual checks before staging these exact bytes,
            # including the decoded game track or verified stereo silence.
            pvp.encode(raw, covered=covered, muted=not game_audio)
            digest = hashlib.sha256(raw).hexdigest()
            row = dict(source="PVP", panel="PVP", audioSource=audio_source, take=owner["take"],
                       sequence=i, content=pvp.CONTENT["PVP"], audio=pvp.GAME_AUDIO if game_audio else pvp.MUTED,
                       startUtc=pvp._utc(start), endUtc=pvp._utc(start + _SECONDS),
                       durationMs=BLOCK_MS, sha256=digest, privacyCleared=True, gameAudio=game_audio,
                       recorded=False, live=True)
            if covered:
                row.update(sceneCovered=True, until=self.stop)
            files = {}
            for ext, data in (("mkv", raw), ("json", json.dumps(row).encode())):
                name = f"{i:06d}.{ext}"
                writable(files)
                try:
                    if publish(name, data) is False:
                        raise ValueError("Warsong publish failed")
                    writable()
                except BaseException:
                    withdraw()
                    raise
                finally:
                    # Even a stop, withdrawal or witnessed exit during the
                    # write requires exact readback. Never retry either file.
                    _check(directory, target)
                    actual, files[name] = pvp._read(directory, name)
                    if actual != data:
                        raise ValueError("unconfirmed Warsong seal")
                    _verify_files(directory, files)
                    _check(directory, target)
                writable()
            if not i:
                zero = digest
            return files

        # Keep termination latched through final revocation and cleanup. A
        # witnessed boundary cannot rearm the series over an owner stop.
        with _termination() as stopping:
            guard()
            match = self._match(*observe(), None)
            admitted = time.time()
            zero = None
            try:
                _deliver(target, {"start": self.start}, owner, closed=closed, process=process,
                         guard=check, cleared=clearance, admitted=admitted, stopping=stopping,
                         approvals=approvals)
            except _MatchEnded:
                if not _clear([Path.home() / ".local/share/party-line" / _SOURCE]):
                    raise PermissionError("Warsong boundary held")
                guard()
                self.held = False
                return "match_ended"
        return "held"
