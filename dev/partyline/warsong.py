"""Final loop of the private Warsong delivery stage, after camera validation.

Replaces the inline loop starting at target.mkdir. The owner's existing closed()
and process(k, i) still select closed inputs and validate and commit media first,
manifest last. Only the owner supplies cleared(): the current explicitly cleared
reservation, or None. Neither a reservation on disk nor privacyCleared grants it.
No discovery, recorder, sender or second media writer.
"""
from contextlib import contextmanager, ExitStack
import fcntl
import json
import os
from pathlib import Path
import re
import secrets
import signal
import stat
import threading
import time

from . import mux, pvp, release
from .mux import BLOCK_MS
from .terminal import _clear, _directory

_SECONDS = BLOCK_MS // 1000
_SOURCE = "source.json"


def prime_start(origin):
    """Shared by the owner's delayed seal check and retained-pair selection."""
    return mux.first_playable(origin, time.time())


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


def _stamp(info, *, disabled=False):
    # Rename changes ctime. Revocation additionally clears the permission bits.
    mode = stat.S_IFMT(info.st_mode) if disabled else info.st_mode
    identity = (info.st_dev, info.st_ino, info.st_uid, mode, info.st_nlink,
                info.st_size, info.st_mtime_ns)
    return identity, info.st_ctime_ns


def _version(info):
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
            or stat.S_IMODE(info.st_mode) != 0o600 or info.st_nlink != 1):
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
            self.disabled = _stamp(info, disabled=True)[0], None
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
            # Only withdrawal can release the pin. The writer never waits for
            # this lock and can finish a competing rename while we revoke it.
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

    def update(self, binding, allowed):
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

        tmp = ".source-" + secrets.token_hex(16)
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                     0o600, dir_fd=self.folder)
        try:
            with os.fdopen(fd, "wb", closefd=False) as file:
                file.write(json.dumps(binding).encode())
                file.flush()
                os.fsync(fd)
            with self._publication(allowed) as cleared:
                if not cleared or _current(self.folder, self.name) not in (None, self.previous):
                    self.retired = True
                    return
                staged = _version(os.fstat(fd))
                if staged != _version(os.stat(tmp, dir_fd=self.folder, follow_symlinks=False)):
                    raise ValueError("staged binding replaced")
                # Even a failed rename may have installed the file. Give
                # withdrawal the pin before the first potentially visible write.
                pin, fd = fd, None
                pending = staged[0], None
                self.published = pin, pending
                # If withdrawal saw no pin, it set retired before this check.
                # Otherwise it can disable the pinned inode across the rename.
                if self.retired:
                    self._discard(tmp, pin)
                    return
                try:
                    os.replace(tmp, self.name, src_dir_fd=self.folder, dst_dir_fd=self.folder)
                    installed = _version(os.fstat(pin))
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
            # Readers already see the binding. Let this or any other source
            # revoke it during durability work and the subsequent observation.
            os.fsync(self.folder)
        finally:
            if fd is not None:
                try:
                    self._discard(tmp, fd)
                finally:
                    os.close(fd)
        if not allowed():
            self.withdraw()

    def _discard(self, tmp, fd):
        info = _lookup(self.folder, tmp)
        if info is not None and os.path.samestat(os.fstat(fd), info):
            os.unlink(tmp, dir_fd=self.folder)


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


def deliver(target, spec, reservation, *, closed, process, guard, cleared):
    """Run in the sole writer. guard() raises on a producer hold or lost custody.

    The private owner passes its existing encoder spec, reservation and callbacks.
    Start at the penultimate closed input, numbered zero in the new take.
    """
    owner = _owner(reservation)
    take, until = owner["take"], owner["stop"]
    share = Path.home() / ".local/share"
    root = share / "atlas-fleet/incoming/party-line-goo35/PVP"
    assets = share / "party-line"
    if target != root / take or type(spec["start"]) is not int:
        raise ValueError("wrong Warsong target or media clock")
    stops = [p / mark for p in (target, root)
             for mark in ("STOP_RECORDING", "STOP_VIEWERS", "STOP", "PAUSE")]

    def running():
        return until == release.OWNER_STOP or time.time() < until

    if guard() is False or not running() or not _clear(stops):
        return
    for parent in (root.parent.parent, root.parent, root):
        _directory(parent)
    with ExitStack() as stack:
        stopping = stack.enter_context(_termination())
        assets.mkdir(mode=0o700, exist_ok=True)
        folder = _pin(stack, assets)
        handoff = _Handoff(folder)
        target.mkdir(mode=0o700)
        directory = _pin(stack, target)
        info = os.fstat(directory)
        first = max(int(name[:-4]) for name in closed()
                    if re.fullmatch(r"[0-9]{6}\.mkv", name)) - 1
        if first < 0:
            raise ValueError("no complete Warsong start pair")
        origin = spec["start"] + first * _SECONDS
        if not 0 < origin <= time.time() or not running():
            raise ValueError("invalid Warsong media origin")
        binding = dict(take=take, device=info.st_dev, inode=info.st_ino,
                       origin=origin, until=until)

        def active():
            if guard() is False:
                return False
            _check(directory, target)
            _check(folder, assets)
            return _clear(stops) and not stopping.is_set() and running()

        def allowed():
            if not active():
                return False
            current = cleared()
            return current is not None and _owner(current) == owner and active()

        stack.callback(handoff.close)
        i = 0
        while active():
            k = first + i
            # Original delivery loop's late-input check and closed.csv cadence.
            if time.time() > origin + _SECONDS * i + 12:
                raise RuntimeError("late closed input")
            if i:
                handoff.update(binding, allowed)
            if f"{k:06}.mkv" not in closed():
                time.sleep(.16)
                continue
            if not active():
                break
            process(k, i)
            if i == 0:
                _verify_zero(directory, take, origin, until)
            i += 1
