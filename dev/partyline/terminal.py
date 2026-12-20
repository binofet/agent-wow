"""One-use show launcher with protected key entry and operator cancellation."""
from contextlib import ExitStack
import fcntl
import os
from pathlib import Path
import re
import select
import signal
import stat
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


def run(root, session, until, allowance, permitted, standby, reader, event, *,
        stops=(), youtube_ongoing=False, login_home=None, mix=None, report_attempted=None,
        report_end=None):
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
        if cancelled.is_set():
            window.end("signal")
        return True

    def hold():
        return not _clear((root / "STANDBY", run_dir / "STANDBY"))

    def control_version():
        # A marker can appear and disappear between two path lookups.
        # Sample the containing directories, without opening any files.
        return root.lstat().st_ctime_ns, run_dir.lstat().st_ctime_ns

    window = Window(until, allowance, permitted, local_clear=local_clear,
                    control_version=control_version, youtube_ongoing=youtube_ongoing)
    Splicer(standby)  # Refuse an unusable emergency loop before asking for any key.
    handlers = {}
    locked = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
    secret = None
    try:
        fcntl.flock(locked, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            handlers[signum] = signal.signal(signum, lambda *_: cancelled.set())
        window.check()
        used = run_dir / "sender.started"
        if os.path.lexists(used):
            raise FileExistsError("broadcast session already used")
        # Only the checkout launcher opts in. Other callers remain prompt-only.
        if login_home is not None:
            secret = _saved_key(login_home, window.check)
        if secret is None:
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
        os.close(locked)
        for signum, handler in handlers.items():
            signal.signal(signum, handler)
        if report_end is not None:
            report_end(window.end_reason, window.slow_resamples)
    return window.attempted
