"""One disposable, non-dumpable connection. Only a private socket crosses exec."""
import ctypes
import os
import resource
import socket
import sys
from pathlib import Path


def secure_process():
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    if ctypes.CDLL(None).prctl(4, 0, 0, 0, 0):
        raise RuntimeError("unable to disable core dumps")


def receive(sock, size):
    buf = bytearray(size)
    offset = 0
    try:
        while offset < size:
            n = sock.recv_into(memoryview(buf)[offset:])
            if not n:
                raise EOFError
            offset += n
        return buf
    except BaseException:
        buf[:] = bytes(size)
        raise


def run(fd):
    secure_process()
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    from output import Stream
    with socket.socket(fileno=fd) as sock:
        sock.sendall(b"P")
        length = receive(sock, 1)[0]
        if not 12 <= length <= 128:
            raise ValueError
        key = receive(sock, length)
        try:
            with Stream(key) as link:
                sock.sendall(b"K")
                while True:
                    n = int.from_bytes(receive(sock, 4), "big")
                    if n == 0:
                        return
                    if n > 1048576:
                        raise ValueError
                    link.put(bytes(receive(sock, n)))
                    sock.sendall(b".")
        finally:
            key[:] = bytes(length)


if __name__ == "__main__":
    try:
        run(int(sys.argv[1]))
    except BaseException:
        # Never log arbitrary exception text from a credential-bearing library.
        os._exit(1)
