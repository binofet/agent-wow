"""Revoke one pinned camera control if its producer disappears mid-offer.

Called only by scene_receiver with inherited descriptors. No camera discovery,
directory access, sender, network connection, or ability to grant a release.
"""
import os
import select
import signal
import stat
import sys


def guard(control, revoked):
    # stdin closes even on abrupt parent death. Only the producer has the
    # write end of the separate per-take revocation pipe.
    events = select.poll()
    for fd in (0, revoked):
        events.register(fd, select.POLLIN)
    def stop(*_):
        raise SystemExit

    staged = os.fstat(control)
    try:
        for sig in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            signal.signal(sig, stop)
        if stat.S_IMODE(staged.st_mode) == 0 and not events.poll(0):
            os.write(1, b"1")
            events.poll()
    finally:
        # Never follow a path or touch the replacement. Leave reconciliation
        # of a disabled pin to its owner, even after an uncertain write.
        info = os.fstat(control)
        if (info.st_nlink == 1 and stat.S_IMODE(info.st_mode) == 0o600
                and (info.st_uid, info.st_size, info.st_mtime_ns)
                == (staged.st_uid, staged.st_size, staged.st_mtime_ns)):
            os.fchmod(control, 0)


if __name__ == "__main__":
    guard(*map(int, sys.argv[1:]))
