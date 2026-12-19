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


def packets(frame):
    """Unpack a complete cut before giving the output its usual individual tags."""
    if frame[:1] != b"\x08":
        return (frame,)  # FLV header or a single video tag
    # Only a continuous boundary groups two AAC tags with the new IDR.
    # Ordinary audio still arrives as just one tag.
    pos = 0
    result = []
    for kind in (8, 8, 9):
        if len(frame) - pos < 15 or frame[pos] != kind:
            raise ValueError
        end = pos + 15 + int.from_bytes(frame[pos+1:pos+4], "big")
        if end > len(frame) or int.from_bytes(frame[end-4:end], "big") != end-pos-4:
            raise ValueError
        result.append(frame[pos:end])
        pos = end
        if pos == len(frame) and len(result) in (1, 3):
            return tuple(result)
    raise ValueError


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
