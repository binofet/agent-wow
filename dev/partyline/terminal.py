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
from .sender import broadcast, Ended, Window
from .worker import secure_process


class YouTubeInterrupted(Exception):
    """Only the session meter may cross the terminal error boundary."""

    def __init__(self, attempted):
        super().__init__("YouTube session interrupted")
        self.attempted = attempted


def read_key(fd, check):
    original = termios.tcgetattr(fd)
    hidden = termios.tcgetattr(fd)
    hidden[3] |= termios.ICANON
    hidden[3] &= ~(termios.ECHO | termios.ECHONL)
    data = bytearray(131)
    try:
        try:
            termios.tcsetattr(fd, termios.TCSAFLUSH, hidden)
            if termios.tcgetattr(fd)[3] & (termios.ECHO | termios.ECHONL):
                raise ValueError("terminal echo still enabled")
            check()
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


def run(root, session, until, allowance, permitted, standby, reader, event, *, stops=()):
    """Called once by the show's operator with its own deadline and meter.

    root is shared across runs. session is a fresh private child directory.
    permitted checks the independent owner and cumulative spend limits, never
    camera health. STANDBY is reversible. STOP terminates all output attempts.
    """
    return _run(root, session, until, allowance, permitted, standby, reader, event, stops)


def run_youtube(root, session, start_before, permitted, standby, reader, event, *,
                grant_current, stops=()):
    """One ongoing show. Only permission to START expires at start_before."""
    if type(start_before) is not int or not callable(reader) or not callable(grant_current):
        raise ValueError("missing start permission or release reader")
    return _run(root, session, None, None, permitted, standby, reader, event, stops,
                start_before=start_before, grant_current=grant_current)


def _run(root, session, until, allowance, permitted, standby, reader, event, stops, *,
         start_before=None, grant_current=None):
    secure_process()
    ongoing = start_before is not None
    root = Path(root)
    if not re.fullmatch("[A-Za-z0-9_-]{1,128}", session):
        raise ValueError("invalid session")
    run_dir = root / session
    original = _directory(root), _directory(run_dir)
    paths = (root / "STOP", run_dir / "STOP", *(Path(p) for p in stops))
    cancelled = threading.Event()

    def local_clear():
        if (cancelled.is_set()
                or not os.path.samestat(original[0], _directory(root))
                or not os.path.samestat(original[1], _directory(run_dir))
                or not _clear(paths) or cancelled.is_set()):
            return False
        # The first connection reserve commits the start. Validate its
        # deadline through that charge, never again on a running session.
        if ongoing and not window.attempted:
            return window.wall() < start_before and window.clock() < start_deadline
        return True

    def hold():
        return not _clear((root / "STANDBY", run_dir / "STANDBY"))

    def control_version():
        # A marker can appear and disappear between two path lookups.
        # Sample the containing directories, without opening any files.
        version = root.lstat().st_ctime_ns, run_dir.lstat().st_ctime_ns
        if ongoing and not window.attempted and grant_current() is not True:
            raise Ended
        return version

    window = Window(until, allowance, permitted, local_clear=local_clear,
                    control_version=control_version, youtube_ongoing=ongoing)
    if ongoing:
        start_deadline = window.clock() + (start_before - window.wall())
    Splicer(standby)  # Refuse an unusable emergency loop before asking for any key.
    handlers = {}
    locked = os.open(root, os.O_DIRECTORY | os.O_NOFOLLOW)
    secret = None
    used = run_dir / "sender.started"

    def claim():
        details = "youtube-ongoing" if ongoing else f"{until} {allowance}"
        with os.fdopen(os.open(used, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as marker:
            marker.write(f"{os.getpid()} {details}\n")
            marker.flush()
            os.fsync(marker.fileno())
        parent = os.open(run_dir, os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            os.fsync(parent)
        finally:
            os.close(parent)

    def acquire(check_prompt):
        nonlocal secret
        # Spend this grant before showing a prompt, even on cancellation.
        with open("/dev/tty", "r+b", buffering=0) as terminal:
            claim()
            secret = read_key(terminal.fileno(), check_prompt)
        check_prompt()
        return secret

    try:
        fcntl.flock(locked, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            handlers[signum] = signal.signal(signum, lambda *_: cancelled.set())
        window.check()
        if os.path.lexists(used):
            raise FileExistsError("broadcast session already used")
        if ongoing:
            if hold():
                raise Ended
            broadcast(None, standby, reader, window, event, hold=hold, acquire=acquire)
        else:
            with open("/dev/tty", "r+b", buffering=0) as terminal:
                secret = read_key(terminal.fileno(), window.check)
            window.check()
            claim()
            broadcast(secret, standby, reader, window, event, hold=hold)
    except (Exception, KeyboardInterrupt):
        if ongoing and window.attempted:
            raise YouTubeInterrupted(window.attempted) from None
        raise
    finally:
        if secret is not None:
            secret[:] = bytes(len(secret))
        os.close(locked)
        for signum, handler in handlers.items():
            signal.signal(signum, handler)
    return window.attempted
