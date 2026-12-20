"""Terminal entry point for the approved show launcher. No key file or retry prompt."""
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


def read_key(fd, check):
    original = termios.tcgetattr(fd)
    hidden = termios.tcgetattr(fd)
    hidden[3] |= termios.ICANON
    hidden[3] &= ~(termios.ECHO | termios.ECHONL)
    data = bytearray(131)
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
            if not re.fullmatch(rb"[A-Za-z0-9_-]{12,128}", memoryview(data)[:size-1]):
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
        stops=(), youtube_ongoing=False, mix=None):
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
        return (not cancelled.is_set()
                and os.path.samestat(original[0], root.lstat())
                and os.path.samestat(original[1], run_dir.lstat())
                and _clear(paths) and not cancelled.is_set())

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
        with open("/dev/tty", "r+b", buffering=0) as terminal:
            secret = read_key(terminal.fileno(), window.check)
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
        broadcast(secret, standby, reader, window, event, hold=hold, **options)
    finally:
        if secret is not None:
            secret[:] = bytes(len(secret))
        os.close(locked)
        for signum, handler in handlers.items():
            signal.signal(signum, handler)
    return window.attempted
