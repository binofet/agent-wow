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


_HEADER = b"FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"
# A single tag, a 20/30 Hz guarded cut, or a 30 Hz cut whose overlap
# includes the preceding picture. Never forward a prefix on parse failure.
_MEDIA = {(8,), (9,), (8, 8, 9), (9, 8, 9), (8, 8, 9, 8, 9)}


def packets(frame):
    """Validate a complete worker message before exposing individual tags."""
    if not 0 < len(frame) <= 1 << 20:
        raise ValueError
    header = frame.startswith(_HEADER)
    pos = len(_HEADER) if header else 0
    result = []
    last = 0
    while pos < len(frame):
        if len(result) >= 5 or len(frame) - pos < 15 or frame[pos] not in (8, 9):
            raise ValueError
        size = int.from_bytes(frame[pos+1:pos+4], "big")
        end = pos + 15 + size
        if (size < 2 or end > len(frame) or any(frame[pos+8:pos+11])
                or int.from_bytes(frame[end-4:end], "big") != size + 11):
            raise ValueError
        stamp = int.from_bytes(frame[pos+4:pos+7], "big") | frame[pos+7] << 24
        if stamp < last or (header and stamp) or frame[pos+12] != (0 if header else 1):
            raise ValueError
        last = stamp
        result.append(frame[pos:end])
        pos = end
    shape = tuple(tag[0] for tag in result)
    if header and shape == (9, 8):
        return (frame,)  # Keep the complete startup header in one write.
    if header or shape not in _MEDIA:
        raise ValueError
    return tuple(result)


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
                    for packet in packets(bytes(receive(sock, n))):
                        link.put(packet)
                    sock.sendall(b".")
        finally:
            key[:] = bytes(length)


if __name__ == "__main__":
    try:
        run(int(sys.argv[1]))
    except BaseException:
        # Never log arbitrary exception text from a credential-bearing library.
        os._exit(1)
