"""Revoke one pinned camera control if its producer disappears mid-offer.

Called only by scene_receiver with inherited descriptors. No camera discovery,
directory access, sender, network connection, or ability to grant a release.
"""
import fcntl
import os
import select
import signal
import stat
import sys
import time


def guard(control, revoked):
    # stdin closes even on abrupt parent death. Only the producer has the
    # write end of the separate per-take revocation pipe.
    events = select.poll()
    for fd in (0, revoked):
        events.register(fd, select.POLLIN)
    def stop(*_):
        raise SystemExit

    signals = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)
    staged = os.fstat(control)
    try:
        for sig in signals:
            signal.signal(sig, stop)
        if stat.S_IMODE(staged.st_mode) == 0 and not events.poll(0):
            os.write(1, b"1")
            events.poll()
    finally:
        # Advertise loss BEFORE contending with a possible final grant.
        # The owner will see HUP under the record lock if we got here first.
        signal.pthread_sigmask(signal.SIG_BLOCK, signals)
        os.close(1)
        while True:
            try:
                fcntl.lockf(control, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                # The owner passed its final check but could be suspended
                # either side of chmod. Disable a visible pin immediately.
                # Never exit on a hidden pin until the grant cannot resume.
                disable(control, staged)
                time.sleep(.01)
            else:
                disable(control, staged)
                break


def disable(control, staged):
    info = os.fstat(control)
    if (info.st_nlink == 1 and stat.S_IMODE(info.st_mode) == 0o600
            and (info.st_uid, info.st_size, info.st_mtime_ns)
            == (staged.st_uid, staged.st_size, staged.st_mtime_ns)):
        os.fchmod(control, 0)


if __name__ == "__main__":
    guard(*map(int, sys.argv[1:]))
