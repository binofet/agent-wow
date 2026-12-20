import ctypes as ct
from contextlib import redirect_stderr
from io import StringIO
import json
import os
from pathlib import Path
import secrets
import select
import struct
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

from spectator import desktop_capture as capture


HELPER = Path(capture.__file__).resolve()
XVFB = os.environ.get("WB_TEST_XVFB")
PAINTER = """
import ctypes as ct
import select
import sys
from spectator.desktop_capture import Connection, Display, XID, load_library

display, color = sys.argv[1:]
x = load_library("libX11.so.6", (
    ("XCreateSimpleWindow", XID, (Display, XID, ct.c_int, ct.c_int, ct.c_uint, ct.c_uint,
                                  ct.c_uint, ct.c_ulong, ct.c_ulong)),
    ("XStoreName", ct.c_int, (Display, XID, ct.c_char_p)),
    ("XMapRaised", ct.c_int, (Display, XID)),
    ("XUnmapWindow", ct.c_int, (Display, XID)),
    ("XResizeWindow", ct.c_int, (Display, XID, ct.c_uint, ct.c_uint)),
    ("XMoveWindow", ct.c_int, (Display, XID, ct.c_int, ct.c_int)),
    ("XSetWindowBackground", ct.c_int, (Display, XID, ct.c_ulong)),
    ("XClearWindow", ct.c_int, (Display, XID)),
))
with Connection(display) as conn:
    dpy = conn.display
    window = x.XCreateSimpleWindow(dpy, conn.root, 20, 20, 64, 48, 0, 0, int(color, 16))
    x.XStoreName(dpy, window, b"World of Warcraft")
    x.XMapRaised(dpy, window)
    conn.x11.XSync(dpy, 0)
    print(f"0x{window:x}", flush=True)
    while True:
        if select.select([sys.stdin], [], [], .025)[0]:
            command = sys.stdin.readline()
            if command in ("unmap\\n", "remap\\n"):
                x.XUnmapWindow(dpy, window)
                if command == "remap\\n":
                    x.XMapRaised(dpy, window)
            elif command == "resize\\n":
                x.XResizeWindow(dpy, window, 80, 48)
            elif command.strip() == "move":
                x.XMoveWindow(dpy, window, 60, 40)
            elif command.strip() == "wide":
                x.XSetWindowBackground(dpy, window, 0x00C000)
                x.XResizeWindow(dpy, window, 96, 32)
            elif command.strip() == "green":
                x.XSetWindowBackground(dpy, window, 0x00C000)
                x.XClearWindow(dpy, window)
                conn.x11.XSync(dpy, 0)
                print("painted green", flush=True)
            else:
                break
        x.XClearWindow(dpy, window)
        conn.x11.XSync(dpy, 0)
"""


class DesktopCaptureTest(unittest.TestCase):
    def test_rejects_nonlocal_display_without_opening_x(self):
        with self.assertRaisesRegex(capture.CaptureError, "local X11"):
            capture.find_owned_window("other-computer:0", Path("/fixture"))

    def test_gap_keeps_true_slots_and_only_complete_writes(self):
        zero = 1_000_000_000
        for resumed in (12, 9):
            with (self.subTest(resumed=resumed), patch.object(capture, "write_all") as write,
                  redirect_stderr(StringIO())):
                stream = capture.TimestampedFrames(1, 2, 2, 30, recover_gaps=True)
                clock = StringIO()
                covered = capture.CoveredSlots(30)
                write.reset_mock()
                for slot in (0, resumed, resumed + 1):
                    delta = (slot * zero + 15) // 30
                    self.assertTrue(stream.write_frame(b"picture", delta, frame_clock=clock, utc_ns=zero+delta))
                    self.assertFalse(stream.write_frame(b"extra", delta+1, frame_clock=clock, utc_ns=zero+delta+1))
                self.assertEqual(write.call_count, 6)  # Three clusters and their payloads.
                rows = [tuple(map(int, line.split(","))) for line in clock.getvalue().splitlines()]
                self.assertEqual(len(rows), 3)
                for slot, (utc, pts, elapsed) in zip((0, resumed, resumed + 1), rows):
                    self.assertEqual((utc-zero, elapsed, pts),
                                     ((slot*zero+15)//30, (slot*zero+15)//30, (slot*1000+15)//30))
                    confirmed = covered.confirm(elapsed, utc-zero, pts)
                self.assertEqual(confirmed, dict(firstContinuousSlot=resumed, lastCoveredSlot=resumed+1,
                                                 missedSlots=resumed-1))
                with self.assertRaises(capture.CaptureError):
                    covered.confirm(elapsed, utc-zero, pts)
                with self.assertRaises(capture.CaptureError):
                    stream.write_frame(b"wrong clock", zero, frame_clock=clock, utc_ns=3*zero)
                self.assertEqual(write.call_count, 6)

    def test_private_input_stop_releases_key_without_sending_return(self):
        conn = Mock(focus_window=7, error_code=0)
        viewer = Mock(conn=conn, window=7)
        events = []

        def send(display, code, down, delay):
            events.append((code, down))
            return True

        def stop_after_down():
            if events:
                raise InterruptedError("launcher stopped")

        with (patch.object(capture, "load_library") as library, patch.object(capture.time, "sleep"),
              self.assertRaises(InterruptedError)):
            library.return_value.XKeysymToKeycode.return_value = 23
            library.return_value.XTestFakeKeyEvent.side_effect = send
            capture.PrivateViewer.type_keys(viewer, ["Tab", "Return"], stop_after_down)
        self.assertEqual(events, [(23, 1), (23, 0)])
        conn.x11.XSetInputFocus.assert_not_called()

    def test_frame_clock_selects_native_backing_for_cli_size_list(self):
        # Stop at the first geometry check. The native window must reject
        # resize even when the output dimensions came from argparse.
        for size, clock, scaled in (([1280, 720], StringIO(), False), ((1280, 720), StringIO(), False),
                                    ([640, 360], StringIO(), True), ([1280, 720], None, True)):
            with (self.subTest(size=size, clock=clock), patch.object(capture, "Connection") as open_x,
                  patch.object(capture, "owned_process", return_value=(1, 2)),
                  patch.object(capture, "require_window", side_effect=capture.WindowClosed) as geometry):
                conn = open_x.return_value.__enter__.return_value
                conn.title.return_value = capture.WOW_TITLE
                with self.assertRaises(capture.WindowClosed):
                    capture.capture(":1", Path("/fixture"), 7, 1280, 720, 30, 1,
                                    timestamped=True, frame_clock=clock, output_size=size)
                geometry.assert_called_once_with(conn, 7, 1280, 720, allow_resize=scaled)

    def test_private_monitor_allows_only_one_ordered_pair_of_submissions(self):
        for cancel in (False, True):
            with (self.subTest(cancel=cancel), patch.object(capture.signal, "signal"),
                  patch.object(capture.select, "select") as ready):
                channel, viewer = Mock(), Mock()
                keys = [*"observer", "Tab", *("a" * 16)]
                channel.recv.side_effect = [b"focus:" + b"a" * 16, *([b"type"] * len(keys)),
                                            b"login", b"selection", b"selection"]
                ready.return_value = ([], [], [])
                sent = []

                def press(names, check):
                    check()
                    sent.extend(names)
                    if cancel:
                        ready.return_value = ([channel], [], [])
                    check()

                viewer.type_keys.side_effect = press
                error = "input cancelled" if cancel else "unexpected private viewer command"
                with self.assertRaisesRegex(capture.CaptureError, error):
                    capture.watch_private_viewer(channel, viewer, Mock(exists=Mock(return_value=False)))
                viewer.acquire_focus.assert_called_once()
                self.assertEqual(sent, keys[:1] if cancel else [*keys, "Return", "Return"])

    def test_accepts_only_expected_packed_bgr0_image(self):
        storage = ct.create_string_buffer(b"\x12\x34\x56\x00" * 2)
        image = capture.XImage(width=2, height=1, data=ct.addressof(storage),
                               depth=24, format=capture.Z_PIXMAP, bits_per_pixel=32, bytes_per_line=8)
        self.assertEqual(bytes(capture.frame_pixels(image, 2, 1, 24)), storage.raw[:8])
        for field, invalid in (("byte_order", 1), ("bits_per_pixel", 24), ("bytes_per_line", 12),
                               ("xoffset", 1), ("red_mask", 0xFF)):
            with self.subTest(field=field):
                previous = getattr(image, field)
                setattr(image, field, invalid)
                with self.assertRaisesRegex(capture.CaptureError, "packed BGR0"):
                    capture.frame_pixels(image, 2, 1, 24)
                setattr(image, field, previous)

    def test_health_reports_monotonic_fps_and_separate_readback_and_pipe_time(self):
        with patch.object(capture.time, "monotonic_ns", side_effect=[1_000_000_000, 7_000_000_000]):
            health = capture.CaptureHealth()
            health.frames = 90
            health.readback_ns = 2_400_000_000
            health.pipe_ns = 1_900_000_000
            with redirect_stderr(StringIO()) as log:
                health.report()
        self.assertEqual(json.loads(log.getvalue().removeprefix("desktop capture health ")), {
            "elapsedSeconds": 6.0, "frames": 90, "fps": 15.0,
            "readbackSeconds": 2.4, "pipeSeconds": 1.9,
        })

    def test_scaled_region_fits_width_or_height_without_cropping(self):
        self.assertEqual(capture.fitted_region(9082, 3776, 1280, 720), (0, 94, 1280, 532))
        self.assertEqual(capture.fitted_region(30, 90, 64, 48), (24, 0, 16, 48))
        self.assertEqual(capture.fitted_region(640, 480, 320, 240), (0, 0, 320, 240))

    def test_owner_requires_matching_uid_exact_prefix_and_stable_start(self):
        path = Path("/fixture/work")
        exact = b"STEAM_COMPAT_DATA_PATH=/fixture/work/.proton\0"
        for effective_uid, env, starts, owned in (
            (314, exact, (10, 10), (123, 10)),
            (9, exact, (10, 10), None),
            (314, b"STEAM_COMPAT_DATA_PATH=/fixture/work/.proton-new\0", (10, 10), None),
            (314, exact, (10, 11), None),
        ):
            with self.subTest(uid=effective_uid, env=env, starts=starts):
                def read(file):
                    if file.name == "status":
                        return f"Uid:\t9\t{effective_uid}\t9\t9\n".encode()
                    self.assertEqual(effective_uid, 314)
                    return env

                with (patch.object(capture.os, "geteuid", return_value=314),
                      patch.object(capture, "process_start", side_effect=starts),
                      patch.object(Path, "read_bytes", read)):
                    self.assertEqual(capture.owned_process(123, path), owned)


@unittest.skipUnless(XVFB, "set WB_TEST_XVFB to run the private X11 mechanics fixture")
class DesktopCaptureX11Test(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.work = self.root / "owned"
        auth = self.root / "xauthority"
        # FamilyWild allows a private cookie before the server allocates its display number.
        fields = (b"", b"", b"MIT-MAGIC-COOKIE-1", secrets.token_bytes(16))
        auth.write_bytes(struct.pack(">H", 65535) + b"".join(struct.pack(">H", len(x)) + x for x in fields))
        auth.chmod(0o600)
        self.env = {"XAUTHORITY": str(auth), "PYTHONPATH": str(HELPER.parents[1])}
        read, write = os.pipe()
        try:
            try:
                self.start([XVFB, "-screen", "0", "320x240x24", "-nolisten", "tcp", "-auth", str(auth),
                            "-displayfd", str(write)], pass_fds=(write,))
            finally:
                os.close(write)
            self.display = ":" + self.read_ready(read, None).decode().strip()
        finally:
            os.close(read)

    def start(self, command, *, env=None, pass_fds=()):
        process = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, env=env, pass_fds=pass_fds)
        self.addCleanup(self.stop, process)
        return process

    @staticmethod
    def stop(process):
        if process.poll() is None:
            process.terminate()
        try:
            process.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            process.kill()
            process.communicate(timeout=3)

    def read_ready(self, fd, count):
        deadline = time.monotonic() + 4
        data = bytearray()
        while (count is not None and len(data) < count) or (count is None and not data.endswith(b"\n")):
            remaining = max(0, deadline - time.monotonic())
            if not select.select([fd], [], [], remaining)[0]:
                self.fail("timed out waiting for fixture output")
            chunk = os.read(fd, count - len(data) if count is not None else 1)
            if not chunk:
                self.fail("fixture closed stdout before producing expected output")
            data.extend(chunk)
        return bytes(data)

    def painter(self, work, color):
        process = self.start([sys.executable, "-B", "-c", PAINTER, self.display, color],
                             env=self.env | {"STEAM_COMPAT_DATA_PATH": str(work / ".proton")})
        window = self.read_ready(process.stdout.fileno(), None).decode().strip()
        return process, window

    def helper(self, *args):
        return self.start([sys.executable, "-B", str(HELPER), *args], env=self.env)

    def command(self, process, command):
        process.stdin.write(command + b"\n")
        process.stdin.flush()

    def test_private_capture_rejects_focus_loss_even_after_focus_returns(self):
        _, resource = self.painter(self.work, "c00000")
        window = int(resource, 16)
        with patch.dict(os.environ, self.env, clear=True), capture.Connection(self.display) as conn:
            conn.x11.XSetInputFocus(conn.display, window, 1, 0)
            conn.select_structure_events(window, focus=True)
            conn.check_structure_events(64, 48, 0)
            conn.x11.XSetInputFocus(conn.display, conn.root, 1, 0)
            conn.x11.XSetInputFocus(conn.display, window, 1, 0)
            with self.assertRaisesRegex(capture.CaptureError, "lost focus"):
                conn.check_structure_events(64, 48, 0)

    def test_named_pixmap_excludes_foreign_overlay_and_stops_on_structure_change(self):
        owner, window = self.painter(self.work, "c00000")
        _, foreign = self.painter(self.root / "foreign", "0000ca")
        finder = self.helper("--find-window", self.display, str(self.work))
        result, error = finder.communicate(timeout=4)
        self.assertEqual((finder.returncode, result, error), (0, f"{window}\n".encode(), b""))
        decoy, _ = self.painter(self.work, "0000aa")
        finder = self.helper("--find-window", self.display, str(self.work))
        result, error = finder.communicate(timeout=4)
        self.assertEqual((finder.returncode, result, error), (0, b"", b""))
        self.stop(decoy)

        rejected = self.helper(self.display, str(self.work), foreign, "64", "48", "25")
        result, error = rejected.communicate(timeout=4)
        self.assertEqual((rejected.returncode, result), (1, b""))
        self.assertIn(b"not owned by the copied viewer", error)

        for stop_command, returncode, diagnostic in (
            (b"remap", 0, b"window unmapped"),
            (b"resize", 1, b"window resized"),
        ):
            with self.subTest(stop_command=stop_command):
                worker = self.helper(self.display, str(self.work), window, "64", "48", "25")
                for _ in range(8):
                    frame = self.read_ready(worker.stdout.fileno(), 64 * 48 * 4)
                    if frame[:3] == b"\0\0\xc0":
                        break
                self.assertEqual(frame[:3], b"\0\0\xc0")
                self.assertEqual(frame[2::4], b"\xc0" * (64 * 48))
                self.assertEqual(frame[0::4], b"\0" * (64 * 48))
                self.command(owner, stop_command)
                _, error = worker.communicate(timeout=4)
                self.assertEqual(worker.returncode, returncode, error)
                self.assertIn(diagnostic, error)

    def test_scaled_draw_follows_replaced_backing_without_structure_event(self):
        painter, resource = self.painter(self.work, "c00000")
        window = int(resource, 16)
        red, green = b"\0\0\xc0", b"\0\xc0\0"

        with patch.dict(os.environ, self.env, clear=True), capture.Connection(self.display) as conn:
            owner = capture.owned_process(conn.owner_pid(window), self.work)
            self.assertIsNotNone(owner)
            self.assertEqual(owner[0], painter.pid)
            attrs = capture.require_window(conn, window, 64, 48)
            conn.select_structure_events(window)
            composite = conn.redirect_window(window)
            unredirect = capture.load_library("libXcomposite.so.1", (
                ("XCompositeUnredirectWindow", None, (capture.Display, capture.XID, ct.c_int)),
            )).XCompositeUnredirectWindow
            old_pixmap = conn.name_pixmap(window, composite)
            scaler = capture.ScaledWindow(conn, window, (32, 24), composite)

            def pixel(drawable, x, y):
                image = conn.x11.XGetImage(conn.display, drawable, x, y, 1, 1,
                                           ct.c_ulong(-1).value, capture.Z_PIXMAP)
                self.assertTrue(image)
                try:
                    return bytes(capture.frame_pixels(image.contents, 1, 1, 24)[:3])
                finally:
                    conn.x11.XDestroyImage(image)

            try:
                self.assertTrue(scaler.draw(attrs, owner, self.work))
                self.assertEqual(pixel(scaler.output_pixmap, 16, 12), red)

                # Reallocate the window backing on this same capture connection.
                # Our retained name still reads the old pixmap after the swap.
                unredirect(conn.display, window, capture.AUTOMATIC_REDIRECT)
                composite.XCompositeRedirectWindow(conn.display, window, capture.AUTOMATIC_REDIRECT)
                conn.x11.XSync(conn.display, 0)
                self.assertEqual(conn.error_code, 0)
                self.command(painter, b"green")
                self.assertEqual(self.read_ready(painter.stdout.fileno(), None), b"painted green\n")

                current = capture.require_window(conn, window, 64, 48)
                self.assertEqual((current.x, current.y, current.border_width, current.depth, current.map_state),
                                 (attrs.x, attrs.y, attrs.border_width, attrs.depth, attrs.map_state))
                self.assertEqual(capture.owned_process(conn.owner_pid(window), self.work), owner)
                self.assertEqual(conn.x11.XPending(conn.display), 0, "backing swap emitted a structure event")
                self.assertEqual(pixel(old_pixmap, 32, 24), red)
                fresh_pixmap = conn.name_pixmap(window, composite)
                try:
                    self.assertEqual(pixel(fresh_pixmap, 32, 24), green)
                finally:
                    conn.x11.XFreePixmap(conn.display, fresh_pixmap)

                self.assertFalse(scaler.changed())
                self.assertTrue(scaler.draw(current, owner, self.work))
                self.assertEqual(pixel(scaler.output_pixmap, 16, 12), green)
            finally:
                scaler.close()
                conn.x11.XFreePixmap(conn.display, old_pixmap)

    def test_scaled_capture_rebinds_owned_pixmap_after_move_resize_and_remap(self):
        owner, window = self.painter(self.work, "c00000")
        _, foreign = self.painter(self.root / "foreign", "0000ca")
        self.assertNotEqual(window, foreign)
        width, height = 32, 24
        worker = self.helper("--output-size", str(width), str(height),
                             self.display, str(self.work), window, "64", "48", "25")

        def frame_with(color):
            for _ in range(10):
                frame = self.read_ready(worker.stdout.fileno(), width * height * 4)
                center = (width * (height // 2) + width // 2) * 4
                if frame[center:center + 3] == color:
                    return frame
            self.fail("owned window never supplied the expected scaled frame")

        red = b"\0\0\xc0"
        green = b"\0\xc0\0"
        first = frame_with(red)
        self.assertEqual(first[2::4], b"\xc0" * (width * height))
        self.assertEqual(first[0::4], b"\0" * (width * height))
        self.command(owner, b"move")
        self.assertEqual(frame_with(red)[2::4], b"\xc0" * (width * height))
        self.command(owner, b"wide")
        wide = frame_with(green)
        self.assertEqual(wide[:3], b"\0\0\0")
        self.assertEqual(wide[-4:-1], b"\0\0\0")
        self.assertEqual(wide[0::4], b"\0" * (width * height))
        self.command(owner, b"remap")
        self.assertEqual(frame_with(green)[0::4], b"\0" * (width * height))
        self.stop(owner)
        remaining, error = worker.communicate(timeout=4)
        self.assertEqual(worker.returncode, 0, error)
        self.assertIn(b"owned viewer window closed", error)
        self.assertEqual(remaining[0::4], b"\0" * (len(remaining) // 4))
        health = json.loads(next(line.removeprefix(b"desktop capture health ") for line in reversed(error.splitlines())
                                 if line.startswith(b"desktop capture health ")))
        self.assertEqual((health["sourceWidth"], health["sourceHeight"]), (96, 32))
        self.assertEqual((health["readbackWidth"], health["readbackHeight"]), (width, height))

    def test_one_frame_can_use_the_scaled_owned_buffer(self):
        _, window = self.painter(self.work, "c00000")
        worker = self.helper("--one-frame", "--output-size", "32", "24",
                             self.display, str(self.work), window, "64", "48", "1")
        frame, error = worker.communicate(timeout=4)
        self.assertEqual(worker.returncode, 0, error)
        self.assertEqual(len(frame), 32 * 24 * 4)
        self.assertIn(b'"frames": 1', error)


if __name__ == "__main__":
    unittest.main()
