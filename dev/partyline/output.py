"""One RTMPS connection for an isolated Linux writer process.

The parent owns the wall deadlines and reaps a stuck worker. TCP progress
only proves delivery to the peer transport. Nothing here retries a write.
"""
import ctypes as ct
import os
import re
import socket
import stat
import struct
import sys
import time

_HOST = b"a.rtmps.youtube.com"
_URL = b"rtmps://a.rtmps.youtube.com:443/live2/program"
_PORT = 443
_TRUST = b"/etc/ssl/certs/ca-certificates.crt"
_MAX_WRITE = 1 << 20
_ACK_TIMEOUT = 3.0


def _require(ok):
    if not ok:
        raise OSError("RTMPS transport check failed")


def _tcp_peer():
    """Duplicate the dedicated worker's sole connected TCP socket."""
    # Finish the descriptor snapshot before dup can recycle scandir's fd.
    seen = []
    for entry in os.listdir("/proc/self/fd"):
        try:
            st = os.fstat(int(entry))
        except OSError:
            continue
        if stat.S_ISSOCK(st.st_mode):
            seen.append((int(entry), st))
    peer = None
    try:
        for fd, st in seen:
            candidate = socket.socket(fileno=os.dup(fd))
            try:
                _require(os.path.samestat(st, os.fstat(candidate.fileno())))
                if candidate.family not in (socket.AF_INET, socket.AF_INET6):
                    continue
                _require(candidate.getsockopt(socket.SOL_SOCKET, socket.SO_TYPE) == socket.SOCK_STREAM)
                _require(peer is None and candidate.getpeername()[1] == _PORT)
                peer, candidate = candidate, None
            finally:
                if candidate is not None:
                    candidate.close()
        _require(peer is not None)
        return peer
    except BaseException:
        if peer is not None:
            peer.close()
        raise


def _acknowledged(peer):
    # Linux uapi struct tcp_info: tcpi_state, tcpi_bytes_acked (native u64).
    info = peer.getsockopt(socket.IPPROTO_TCP, socket.TCP_INFO, 256)
    _require(len(info) >= 128 and info[0] == 1)  # TCP_ESTABLISHED
    return struct.unpack_from("=Q", info, 120)[0]


def _now():
    return time.clock_gettime(time.CLOCK_BOOTTIME)


class _Progress:
    def __init__(self, peer):
        self.peer = peer
        self.ack = _acknowledged(peer)
        self.since = None

    def check(self):
        value = _acknowledged(self.peer)
        now = _now()
        _require(value >= self.ack)
        if self.since is None or value > self.ack:
            self.ack, self.since = value, now
        if now - self.since > _ACK_TIMEOUT:
            raise TimeoutError("RTMPS peer stopped acknowledging data")


_PTR, _INT, _STR = ct.c_void_p, ct.c_int, ct.c_char_p
_OUT = ct.POINTER(_PTR)


class _AVIOPrefix(ct.Structure):
    # Public libavformat 62 AVIOContext prefix. avio_write and avio_flush
    # return void. Their error is sticky in the context until it is closed.
    _fields_ = [
        ("av_class", _PTR), ("buffer", _PTR), ("buffer_size", _INT),
        ("buf_ptr", _PTR), ("buf_end", _PTR), ("opaque", _PTR),
        ("read_packet", _PTR), ("write_packet", _PTR), ("seek", _PTR),
        ("pos", ct.c_int64), ("eof_reached", _INT), ("error", _INT),
        ("write_flag", _INT),
    ]


def _function(lib, name, result, *arguments):
    fn = getattr(lib, name)
    fn.restype, fn.argtypes = result, arguments
    return fn


class _AV:
    """Resolve the specific FFmpeg ABI only when the worker opens a stream."""
    def __init__(self):
        _require(sys.platform == "linux")
        for key in tuple(os.environ):
            if key.lower().endswith("_proxy") or key in ("SSLKEYLOGFILE", "FFREPORT", "GNUTLS_DEBUG_LEVEL"):
                os.environ.pop(key, None)
        util = ct.CDLL("libavutil.so.60")
        _function(util, "av_log_set_level", None, _INT)(-8)
        lib = ct.CDLL("libavformat.so.62")
        _require(_function(lib, "avformat_version", ct.c_uint)() >> 16 == 62)
        _require(_function(lib, "avformat_network_init", _INT)() == 0)
        self.option = _function(util, "av_dict_set", _INT, _OUT, _STR, _STR, _INT)
        self.free = _function(util, "av_dict_free", None, _OUT)
        self.lookup = _function(util, "av_dict_get", _PTR, _PTR, _STR, _PTR, _INT)
        self.connect = _function(lib, "avio_open2", _INT, _OUT, _STR, _INT, _PTR, _OUT)
        self.write = _function(lib, "avio_write", None, _PTR, _STR, _INT)
        self.flush = _function(lib, "avio_flush", None, _PTR)
        self.release = _function(lib, "avio_closep", _INT, _OUT)
        self.io = _PTR()

    def open(self, secret):
        options = {
            b"rtmp_app": b"live2", b"tls_verify": b"1", b"ca_file": _TRUST,
            b"verifyhost": _HOST, b"rw_timeout": b"2500000",
            b"protocol_whitelist": b"rtmps,tls,tcp",
        }
        table = _PTR()
        try:
            for key, value in options.items():
                _require(self.option(ct.byref(table), key, value, 0) == 0)
            # av_dict_set copies the value. Clear both caller and temporary
            # before opening the connection, even if FFmpeg cannot connect.
            buf = ct.create_string_buffer(len(secret) + 1)
            try:
                memoryview(buf).cast("B")[:-1] = secret
                _require(self.option(ct.byref(table), b"rtmp_playpath", buf, 0) == 0)
            finally:
                ct.memset(buf, 0, ct.sizeof(buf))
                secret[:] = bytes(len(secret))
            _require(self.connect(ct.byref(self.io), _URL, 2, None, ct.byref(table)) >= 0)
            _require(self.io.value and all(not self.lookup(table, key, None, 0)
                                          for key in (*options, b"rtmp_playpath")))
            self.check()
        finally:
            self.free(ct.byref(table))

    def check(self):
        _require(self.io.value)
        context = ct.cast(self.io, ct.POINTER(_AVIOPrefix)).contents
        _require(context.write_flag and context.error == 0)

    def put(self, data):
        self.write(self.io, data, len(data))
        self.flush(self.io)
        self.check()

    def close(self):
        if self.io.value:
            _require(self.release(ct.byref(self.io)) >= 0)


class Stream:
    """Write complete FLV bytes in order. A failed link cannot be reused."""
    def __init__(self, secret: bytearray):
        self._av = self._peer = None
        self._failed = False
        try:
            _require(type(secret) is bytearray and re.fullmatch(rb"[A-Za-z0-9_-]{12,128}", secret))
            self._av = _AV()
            self._av.open(secret)
            self._peer = _tcp_peer()
            self._progress = _Progress(self._peer)
        except BaseException:
            self.close()
            raise
        finally:
            if isinstance(secret, bytearray):
                secret[:] = bytes(len(secret))

    def __enter__(self):
        _require(self._av is not None and not self._failed)
        return self

    def put(self, data: bytes):
        _require(self._av is not None and not self._failed)
        try:
            _require(type(data) is bytes and 0 < len(data) <= _MAX_WRITE)
            self._progress.check()
            self._av.put(data)
            self._progress.check()
        except BaseException:
            self._failed = True
            raise

    def close(self):
        peer, self._peer = self._peer, None
        av, self._av = self._av, None
        try:
            if peer is not None:
                peer.close()
        finally:
            if av is not None:
                av.close()

    def __exit__(self, exc_type, exc, tb):
        try:
            self.close()
        except OSError:
            if exc_type is None:
                raise
