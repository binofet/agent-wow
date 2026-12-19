"""Hermetic transport checks. No shared libraries, actual sockets or service calls."""
import ctypes as ct
from pathlib import Path
import runpy
import socket
import struct
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from partyline import output


def token():
    return bytearray(b"synthetic_test_only")


class Peer:
    def __init__(self):
        self.state = 1
        self.ack = 1 << 34
        self.closed = 0

    def getsockopt(self, *args):
        info = bytearray(256)
        info[0] = self.state
        struct.pack_into("=Q", info, 120, self.ack)
        return info

    def close(self):
        self.closed += 1


class Output(unittest.TestCase):
    def setUp(self):
        self.peer = Peer()
        self.av = Mock()
        self.clock = 100.
        self.secret = token()
        self.load = Mock(return_value=self.av)
        for target, value in (("_AV", self.load), ("_now", lambda: self.clock),
                              ("_tcp_peer", lambda: self.peer)):
            change = patch.object(output, target, value)
            change.start()
            self.addCleanup(change.stop)

    def test_no_ffmpeg_load_on_import(self):
        with patch.object(ct, "CDLL", side_effect=AssertionError("unexpected library load")):
            runpy.run_path(str(Path(output.__file__)))

    def test_invalid_secrets_scrubbed_before_load(self):
        for secret in (bytearray(), bytearray(b"a"*11), bytearray(b"a"*129),
                       bytearray(b"untrusted\nvalue"), bytearray(b"a"*12+b"\0")):
            with self.assertRaises(OSError):
                output.Stream(secret)
            self.assertFalse(any(secret))
        with self.assertRaises(OSError):
            output.Stream(b"immutable_example")
        self.load.assert_not_called()

    def test_failed_startup_scrubs_secret_and_releases(self):
        self.av.open.side_effect = OSError("open")
        with self.assertRaises(OSError):
            output.Stream(self.secret)
        self.assertFalse(any(self.secret))
        self.av.close.assert_called_once()
        self.load.side_effect = OSError("FFmpeg absent")
        fresh = token()
        with self.assertRaises(OSError):
            output.Stream(fresh)
        self.assertFalse(any(fresh))

    def test_context_forwards_once_closes_once(self):
        with output.Stream(self.secret) as link:
            self.assertFalse(any(self.secret))
            data = b"\0\x07" * (1 << 19)
            link.put(data)
            self.av.put.assert_called_once_with(data)
        link.close()
        self.assertEqual(self.peer.closed, 1)
        self.av.close.assert_called_once()
        with self.assertRaises(OSError):
            link.put(b"unexpected")
        self.av.put.assert_called_once()

    def test_bad_payload_never_crosses_ffi(self):
        for payload in (b"", bytearray(b"wrong type"), bytes((1 << 20) + 1)):
            with output.Stream(token()) as link, self.assertRaises(OSError):
                link.put(payload)
        self.av.put.assert_not_called()

    def test_send_error_is_terminal_and_close_preserves_it(self):
        self.av.put.side_effect = OSError("uncertain send")
        self.av.close.side_effect = OSError("close failure")
        with self.assertRaisesRegex(OSError, "uncertain send"):
            with output.Stream(self.secret) as link:
                try:
                    link.put(b"1")
                finally:
                    with self.assertRaises(OSError):
                        link.put(b"2")
        self.av.put.assert_called_once_with(b"1")
        self.assertEqual(self.peer.closed, 1)

    def test_close_failure_surfaces_without_write_error(self):
        self.av.close.side_effect = OSError("close failure")
        with self.assertRaisesRegex(OSError, "close failure"):
            with output.Stream(self.secret) as link:
                link.put(b"ok")

    def test_dead_on_arrival_and_short_tcp_info(self):
        self.peer.state = 8
        with self.assertRaises(OSError):
            output.Stream(self.secret)
        self.assertEqual(self.peer.closed, 1)
        self.peer.getsockopt = lambda *args: b"\1"+bytes(125)
        with self.assertRaises(OSError):
            output.Stream(token())

    def test_disconnect_before_and_after_write(self):
        with output.Stream(self.secret) as link:
            self.peer.state = 8
            with self.assertRaises(OSError):
                link.put(b"never")
            self.av.put.assert_not_called()
        self.peer.state = 1
        self.av.put.side_effect = lambda data: setattr(self.peer, "state", 8)
        with output.Stream(token()) as link, self.assertRaises(OSError):
            link.put(b"uncertain")
        self.av.put.assert_called_once_with(b"uncertain")

    def test_ack_progress_resets_timeout_only_on_increase(self):
        with output.Stream(self.secret) as link:
            self.clock += 20  # open, no media issued yet
            link.put(b"a")
            self.clock += 2.8
            self.peer.ack += 1
            link.put(b"b")
            self.clock += 3
            link.put(b"c")
            self.clock += .001
            with self.assertRaises(TimeoutError):
                link.put(b"d")
            self.assertEqual(self.av.put.call_count, 3)

    def test_stall_during_write_and_regression(self):
        self.av.put.side_effect = lambda _: setattr(self, "clock", self.clock + 3.01)
        with output.Stream(self.secret) as link, self.assertRaises(TimeoutError):
            link.put(b"stalled")
        with output.Stream(token()) as link:
            self.peer.ack -= 1
            with self.assertRaises(OSError):
                link.put(b"regressed")
        self.av.put.assert_called_once()


class Options(unittest.TestCase):
    def test_fixed_transport_and_scrub_before_connect(self):
        secret = token()
        av = object.__new__(output._AV)
        av.io = ct.c_void_p()
        av.free = Mock()
        av.check = Mock()
        captured = {}

        def option(table, key, value, flags):
            if key == b"rtmp_playpath":
                self.assertEqual(ct.string_at(value), token())
            else:
                captured[key] = value
            return 0

        def connect(ptr, url, flag, callback, table):
            self.assertFalse(any(secret))
            self.assertEqual(url, b"rtmps://a.rtmps.youtube.com:443/live2/program")
            self.assertNotIn(token(), url)
            self.assertEqual(flag, 2)
            av.io.value = 1
            return 0

        av.option = option
        av.connect = connect
        av.lookup = lambda *args: None
        av.open(secret)
        self.assertEqual(captured[b"tls_verify"], b"1")
        self.assertEqual(captured[b"verifyhost"], b"a.rtmps.youtube.com")
        self.assertEqual(captured[b"ca_file"], b"/etc/ssl/certs/ca-certificates.crt")
        self.assertEqual(captured[b"protocol_whitelist"], b"rtmps,tls,tcp")
        av.lookup = lambda table, key, *_: key == b"tls_verify"
        with self.assertRaises(OSError):
            av.open(token())
        self.assertEqual(av.free.call_count, 2)

    def test_avio_flush_failure_cannot_pass_as_success(self):
        obj = object.__new__(output._AV)
        context = output._AVIOPrefix(write_flag=1)
        obj.io = ct.c_void_p(ct.addressof(context))
        obj.write = Mock()
        obj.flush = lambda ptr: setattr(context, "error", -32)
        with self.assertRaises(OSError):
            obj.put(b"x")
        obj.write.assert_called_once_with(obj.io, b"x", 1)


class Discovery(unittest.TestCase):
    def test_duplicate_descriptor_and_ambiguous_peer(self):
        entries = ["8", "9", "10"]
        fake_os = SimpleNamespace(listdir=lambda path: entries, dup=lambda fd:fd+20,
                                  path=SimpleNamespace(samestat=lambda a,b:a.st_ino==b.st_ino))
        fake_os.fstat = lambda fd: SimpleNamespace(st_ino=fd % 20, st_mode=0o140600)
        peers = []

        def new_socket(fileno):
            peer = Mock()
            peer.family = socket.AF_UNIX if fileno == 28 else socket.AF_INET
            peer.fileno.return_value = fileno
            peer.getsockopt.return_value = socket.SOCK_STREAM
            peer.getpeername.return_value = ("local.invalid", 443)
            peers.append(peer)
            return peer

        with patch.object(output, "os", fake_os), patch.object(output.socket, "socket", new_socket):
            with self.assertRaises(OSError):
                output._tcp_peer()
            for peer in peers:
                peer.close.assert_called_once()
            entries.pop()
            self.assertIs(output._tcp_peer(), peers[-1])
            peers[-1].close.assert_not_called()
            fake_os.dup = lambda fd:fd+21
            with self.assertRaises(OSError):
                output._tcp_peer()
            peers[-1].close.assert_called_once()


if __name__ == "__main__":
    unittest.main()
