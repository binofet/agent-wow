"""Single-use entry point: python3 -IB dev/partyline/youtube.py

Only the production owner provisions the private, non-secret youtube.json
grant. It pins the existing shared publisher root, a fresh session, its
release adapter and all additional stop paths. Removing or replacing that
grant revokes the session. Its start_before is a Unix start-by time, never
a broadcast deadline. This command cannot issue or refresh a grant.
"""
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import stat
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from partyline import release, terminal


def _identity(info):
    if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
            or info.st_nlink != 1 or stat.S_IMODE(info.st_mode) != 0o600):
        raise ValueError("expected a private file")
    return info.st_dev, info.st_ino, info.st_ctime_ns


@contextmanager
def _pinned(path, limit):
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as f:
        stamp = _identity(os.fstat(f.fileno()))
        data = f.read(limit + 1)
        if len(data) > limit or _identity(path.lstat()) != stamp:
            raise ValueError("invalid or changed input")
        yield f.fileno(), stamp, data


def _read(path, limit):
    with _pinned(path, limit) as (_, _, data):
        return data


def _grant(pairs):
    fields = {"action", "root", "session", "start_before", "reader_sha256", "stops"}
    grant = dict(pairs)
    if (len(pairs) != len(fields) or grant.keys() != fields
            or grant["action"] != "partyline-youtube-ongoing-v1"
            or not re.fullmatch(r"youtube-[A-Za-z0-9_-]{1,120}", grant["session"])
            or not re.fullmatch(r"[a-f0-9]{64}", grant["reader_sha256"])
            or type(grant["start_before"]) is not int
            or not isinstance(grant["stops"], list)
            or not all(Path(p).is_absolute() for p in [grant["root"], *grant["stops"]])):
        raise ValueError("invalid production grant")
    return grant


def launch():
    # No argv, environment, current-directory or legacy session override.
    owner = Path(pwd.getpwuid(os.getuid()).pw_dir) / ".config" / "partyline"
    directory = terminal._directory(owner)
    path = owner / "youtube.json"
    with _pinned(path, 16384) as (fd, stamp, data):
        grant = json.loads(data, object_pairs_hook=_grant)

        def permitted():
            return (os.path.samestat(directory, terminal._directory(owner))
                    and _identity(path.lstat()) == stamp)

        def grant_current():
            # Unlink or replacement invalidates the original descriptor even
            # if it happened in the last STOP lookup, after permitted().
            return _identity(os.fstat(fd)) == stamp

        root, session = Path(grant["root"]), grant["session"]
        terminal._directory(root)
        terminal._directory(root / session)
        adapter = root / session / "reader.py"
        digest = grant["reader_sha256"]
        if hashlib.sha256(_read(adapter, 1 << 20)).hexdigest() != digest:
            raise ValueError("release adapter changed")
        reader = release.Reader(adapter, digest, legacy_end_stamped=False)
        standby = _read(root / session / "standby.flv", 3 << 20)
        return terminal.run_youtube(root, session, grant["start_before"], permitted, standby,
                                    reader, lambda *args: None, grant_current=grant_current,
                                    stops=grant["stops"])


def main():
    if len(sys.argv) != 1:
        print("Party Line takes no arguments.", file=sys.stderr)
        return 2
    try:
        attempted = launch()
    except (Exception, KeyboardInterrupt) as failure:
        # Never render exception text from an input, control or output path.
        print("Party Line cancelled or unavailable. Do not retry.", file=sys.stderr)
        if isinstance(failure, terminal.YouTubeInterrupted):
            print(f"Attempted bytes including connection reserves: {failure.attempted}", file=sys.stderr)
        return 1
    print(f"Party Line ended. Attempted bytes including connection reserves: {attempted}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
