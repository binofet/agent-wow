"""One-use show launcher with protected key entry and operator cancellation."""
from contextlib import ExitStack
import ctypes
import errno
import fcntl
import io
import os
from pathlib import Path
import re
import select
import signal
import stat
import struct
import termios
import threading

from .mux import Splicer
from .sender import broadcast, Window
from .worker import secure_process


class KeyProblem(ValueError):
    """Only fixed, operator-facing messages may cross the CLI boundary."""


_KEY = re.compile(rb"[A-Za-z0-9_-]{12,128}")
_BUFFER_SIZE = 128 + 2 + 1  # Longest key, optional CRLF, one overflow byte.


def _read_saved(home, data, check):
    # Linux O_PATH pins each component without following links or opening
    # an unexpected device or FIFO for I/O.
    with ExitStack() as stack:
        def directory(name, parent=None):
            fd = os.open(name, os.O_PATH | os.O_NOFOLLOW | os.O_DIRECTORY, dir_fd=parent)
            stack.callback(os.close, fd)
            info = os.fstat(fd)
            if info.st_uid != os.getuid() or info.st_mode & 0o022:
                raise KeyProblem("Unsafe directory ownership or permissions for ~/.config/yt/.key.")
            return fd

        login = directory(home)
        try:
            config = directory(".config", login)
            folder = directory("yt", config)
            pin = os.open(".key", os.O_PATH | os.O_NOFOLLOW, dir_fd=folder)
        except FileNotFoundError:
            return None
        stack.callback(os.close, pin)
        info = os.fstat(pin)
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1
                or stat.S_IMODE(info.st_mode) not in (0o400, 0o600)):
            raise KeyProblem("Expected a private regular file (0400 or 0600) at ~/.config/yt/.key.")
        if not 0 < info.st_size < len(data):
            raise KeyProblem("Invalid key in ~/.config/yt/.key.")

        # Read only the checked inode, even if the name is replaced.
        source = os.open(f"/proc/self/fd/{pin}", os.O_RDONLY | os.O_NONBLOCK | os.O_NOATIME)
        stack.callback(os.close, source)
        check()
        size = os.readv(source, [data])
        current = os.stat(".key", dir_fd=folder, follow_symlinks=False)
        if (size != info.st_size or not os.path.samestat(info, current)
                or current.st_ctime_ns != info.st_ctime_ns or current.st_size != size):
            raise KeyProblem("Saved key changed during launch.")
        return size


def _saved_key(home, check):
    """Return None only for an absent path, never for a rejected file."""
    data = bytearray(_BUFFER_SIZE)
    try:
        size = _read_saved(home, data, check)
        if size is None:
            return None
        if data[size-1] == 10:
            size -= 1
            if size and data[size-1] == 13:
                size -= 1
        if not _KEY.fullmatch(memoryview(data)[:size]):
            raise KeyProblem("Invalid key in ~/.config/yt/.key.")
        check()
        return data[:size]
    except OSError:
        raise KeyProblem("Cannot safely read ~/.config/yt/.key.") from None
    finally:
        data[:] = bytes(len(data))


def read_key(fd, check):
    original = termios.tcgetattr(fd)
    hidden = termios.tcgetattr(fd)
    hidden[3] |= termios.ICANON
    hidden[3] &= ~(termios.ECHO | termios.ECHONL)
    data = bytearray(_BUFFER_SIZE)
    try:
        try:
            termios.tcsetattr(fd, termios.TCSAFLUSH, hidden)
            os.write(fd, b"Party Line can go live immediately on YouTube. "
                         b"Paste the stream key here (hidden), or cancel with Ctrl+C.\n")
            while True:
                check()
                if select.select([fd], [], [], .2)[0]:
                    break
            size = os.readv(fd, [data])
            if size < 1 or data[size-1] != 10:
                raise ValueError("incomplete terminal input")
            # Do not shrink the buffer before wiping the original allocation.
            if not _KEY.fullmatch(memoryview(data)[:size-1]):
                raise ValueError("invalid terminal input")
            check()
        finally:
            termios.tcsetattr(fd, termios.TCSAFLUSH, original)
        return data[:size-1]
    finally:
        data[:] = bytes(len(data))


def _clear(paths):
    for path in paths:
        try:
            path.lstat()
        except FileNotFoundError:
            continue
        return False
    return True


def _directory(path):
    info = path.lstat()
    if (not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid()
            or stat.S_IMODE(info.st_mode) != 0o700 or path.resolve() != path):
        raise ValueError("private session directory required")
    return info


def _stop_latch(fd, paths, *, watch_writes=False):
    """Latch changes to the exact stop names across a multi-path scan.

    The sending thread consumes these notifications inline. No service,
    background thread, or independent lifetime. An absent legacy directory
    is pinned at its first missing component, never created here.
    """
    libc = ctypes.CDLL(None, use_errno=True)
    names = {}
    # linux/inotify.h: ONLYDIR, DONT_FOLLOW, DELETE_SELF, MOVE_SELF,
    # CREATE, DELETE, MOVED_FROM, MOVED_TO and ATTRIB.
    mask = 0x01000000 | 0x02000000 | 0x400 | 0x800 | 0x100 | 0x200 | 0x40 | 0x80 | 0x04
    if watch_writes:
        mask |= 0x02 | 0x08  # MODIFY, CLOSE_WRITE on existing preview registrations.
    for path in set(paths):
        target = path
        while True:
            wd = libc.inotify_add_watch(fd, os.fsencode(path.parent), mask)
            if wd >= 0:
                if path != target and os.path.lexists(path):
                    raise OSError("Stop controls changed during launch")
                names.setdefault(wd, set()).add(os.fsencode(path.name))
                break
            if ctypes.get_errno() != errno.ENOENT or path.parent == path:
                raise OSError("Cannot pin stop controls")
            path = path.parent


    header = struct.Struct("iIII")

    def changed():
        while True:
            try:
                data = os.read(fd, io.DEFAULT_BUFFER_SIZE)
            except BlockingIOError:
                return False
            offset = 0
            while offset + header.size <= len(data):
                wd, _, _, size = header.unpack_from(data, offset)
                offset += header.size
                # No name means the pinned directory itself changed,
                # an overflow, or removal of a watch. Fail closed.
                if (not size or wd not in names or
                        data[offset:offset+size].rstrip(b"\0") in names[wd]):
                    return True
                offset += size
            if not offset or offset != len(data):
                return True
    return changed


def run(root, session, until, allowance, permitted, standby, reader, event, *,
        stops=(), youtube_ongoing=False, login_home=None, mix=None, report_attempted=None,
        report_end=None, recovery=None):
    """Only an explicitly ongoing YouTube session can omit both limits.

    root is shared across runs. session is a fresh private child directory.
    permitted checks the independent owner and cumulative spend limits, never
    camera health. STANDBY is reversible. STOP terminates all output attempts.
    """
    secure_process()
    root = Path(root)
    if not re.fullmatch("[A-Za-z0-9_-]{1,128}", session):
        raise ValueError("invalid session")
    run_dir = root / session
    original = _directory(root), _directory(run_dir)
    paths = (root / "STOP", run_dir / "STOP", *(Path(p) for p in stops))
    cancelled = threading.Event()

    def local_clear():
        if cancelled.is_set():
            window.end("signal")
        if (not os.path.samestat(original[0], root.lstat())
                or not os.path.samestat(original[1], run_dir.lstat())):
            window.end("directory_replaced")
        if not _clear(paths):
            window.end("stop_marker")
        return True

    def hold():
        return not _clear((root / "STANDBY", run_dir / "STANDBY"))

    def control_version():
        # A marker can appear and disappear between two path lookups.
        # Sample the containing directories, without opening any files.
        return root.lstat().st_ctime_ns, run_dir.lstat().st_ctime_ns

    window = Window(until, allowance, permitted, local_clear=local_clear, cancelled=cancelled.is_set,
                    control_version=control_version, youtube_ongoing=youtube_ongoing)
    Splicer(standby)  # Refuse an unusable emergency loop before asking for any key.
    handlers = {}
    locked = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
    markers = -1
    secret = None
    try:
        fcntl.flock(locked, fcntl.LOCK_EX | fcntl.LOCK_NB)
        markers = ctypes.CDLL(None).inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
        if markers < 0:
            window.end("control_unreadable")
        window.stopped = _stop_latch(markers, paths)
        for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            handlers[signum] = signal.signal(signum, lambda *_: cancelled.set())
        window.check()
        used = run_dir / "sender.started"
        if os.path.lexists(used):
            raise FileExistsError("broadcast session already used")
        from .gpu import Program
        if isinstance(reader, Program):
            if reader.private or not youtube_ongoing or login_home is None:
                raise ValueError("GPU program requires the ongoing operator launcher")
            reader.prime(standby, mix, window.check)
            window.check()
        # Confirm the public destination again after all local preflight,
        # before a recovery can enter the saved-key path.
        if recovery is not None:
            window.check()
            recovery.before_launch(run_dir, locked)
            window.check()
        # Only the checkout launcher opts in. Other callers remain prompt-only.
        if login_home is not None:
            secret = _saved_key(login_home, window.check)
        if secret is None:
            if recovery is not None:
                raise KeyProblem("Recovery requires the saved key.")
            if login_home is not None:
                window.check()
                if not (os.isatty(0) and os.isatty(1)):
                    raise KeyProblem("No ~/.config/yt/.key. Run ./connect in a local terminal for hidden entry.")
            try:
                with open("/dev/tty", "r+b", buffering=0) as terminal:
                    secret = read_key(terminal.fileno(), window.check)
            except OSError:
                if login_home is None:
                    raise
                raise KeyProblem("Cannot read the key from a local terminal.") from None
        window.check()
        with os.fdopen(os.open(used, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as marker:
            limits = "youtube-ongoing" if youtube_ongoing else f"{until} {allowance}"
            marker.write(f"{os.getpid()} {limits}\n")
            marker.flush()
            os.fsync(marker.fileno())
        parent = os.open(run_dir, os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            os.fsync(parent)
        finally:
            os.close(parent)
        options = {"mix": mix} if mix is not None else {}
        try:
            broadcast(secret, standby, reader, window, event, hold=hold, **options)
        finally:
            # Only a started session has a measured total. A failed mix
            # preflight can follow earlier charged attempts on this window.
            if report_attempted is not None:
                report_attempted(window.attempted)
    finally:
        if secret is not None:
            secret[:] = bytes(len(secret))
        # A sender exception can unwind through cleanup without another
        # window check. Preserve any earlier decision and sample both latches
        # before publishing positive stop clearance to the exit receipt.
        reason = window.end_reason
        try:
            if report_end is not None and reason is None:
                # Drain last so even a transient hold during the scan wins.
                if markers < 0 or not _clear(paths) or window.stopped():
                    reason = "stop_marker"
        except OSError:
            reason = "control_unreadable"
        finally:
            if markers >= 0:
                os.close(markers)
            os.close(locked)
            for signum, handler in handlers.items():
                signal.signal(signum, handler)
        if report_end is not None:
            report_end(reason or ("signal" if cancelled.is_set() else None))
    return window.attempted
