#!/usr/bin/env python3
"""Read frames from the copied viewer's own redirected X11 window."""

import argparse
import ctypes as ct
import json
import os
from pathlib import Path
import re
import signal
import sys
import time


WOW_TITLE = b"World of Warcraft"
PREFIX_KEY = b"STEAM_COMPAT_DATA_PATH="
RGB_MASKS = (0xFF0000, 0x00FF00, 0x0000FF)
IS_VIEWABLE = 2
TRUE_COLOR = 4
Z_PIXMAP = 2
LSB_FIRST = 0
LOCAL_PID_MASK = 2
AUTOMATIC_REDIRECT = 0
BAD_WINDOW = 3
DESTROY_NOTIFY = 17
UNMAP_NOTIFY = 18
CONFIGURE_NOTIFY = 22
STRUCTURE_NOTIFY_MASK = 1 << 17

Display = ct.c_void_p
XID = ct.c_ulong
IntPtr = ct.POINTER(ct.c_int)
XIDPtr = ct.POINTER(XID)


class CaptureError(RuntimeError):
    pass


class WindowClosed(Exception):
    pass


class Visual(ct.Structure):
    _fields_ = [
        ("ext_data", ct.c_void_p), ("visualid", XID), ("class_", ct.c_int),
        ("red_mask", ct.c_ulong), ("green_mask", ct.c_ulong), ("blue_mask", ct.c_ulong),
        ("bits_per_rgb", ct.c_int), ("map_entries", ct.c_int),
    ]


class WindowAttributes(ct.Structure):
    _fields_ = [
        ("x", ct.c_int), ("y", ct.c_int), ("width", ct.c_int), ("height", ct.c_int),
        ("border_width", ct.c_int), ("depth", ct.c_int), ("visual", ct.POINTER(Visual)),
        ("root", XID), ("class_", ct.c_int), ("bit_gravity", ct.c_int), ("win_gravity", ct.c_int),
        ("backing_store", ct.c_int), ("backing_planes", ct.c_ulong), ("backing_pixel", ct.c_ulong),
        ("save_under", ct.c_int), ("colormap", XID), ("map_installed", ct.c_int), ("map_state", ct.c_int),
        ("all_event_masks", ct.c_long), ("your_event_mask", ct.c_long), ("do_not_propagate_mask", ct.c_long),
        ("override_redirect", ct.c_int), ("screen", ct.c_void_p),
    ]


class XImage(ct.Structure):
    # Xlib owns the full XImage, including its trailing function table.
    _fields_ = [
        ("width", ct.c_int), ("height", ct.c_int), ("xoffset", ct.c_int), ("format", ct.c_int),
        ("data", ct.c_void_p), ("byte_order", ct.c_int), ("bitmap_unit", ct.c_int),
        ("bitmap_bit_order", ct.c_int), ("bitmap_pad", ct.c_int), ("depth", ct.c_int),
        ("bytes_per_line", ct.c_int), ("bits_per_pixel", ct.c_int),
        ("red_mask", ct.c_ulong), ("green_mask", ct.c_ulong), ("blue_mask", ct.c_ulong),
    ]


class ClientIdSpec(ct.Structure):
    _fields_ = [("client", XID), ("mask", ct.c_uint)]


class ClientIdValue(ct.Structure):
    _fields_ = [("spec", ClientIdSpec), ("length", ct.c_long), ("value", ct.c_void_p)]


class XErrorEvent(ct.Structure):
    _fields_ = [
        ("type", ct.c_int), ("display", Display), ("resourceid", XID), ("serial", ct.c_ulong),
        ("error_code", ct.c_ubyte), ("request_code", ct.c_ubyte), ("minor_code", ct.c_ubyte),
    ]


class ConfigureEvent(ct.Structure):
    _fields_ = [
        ("type", ct.c_int), ("serial", ct.c_ulong), ("send_event", ct.c_int),
        ("display", Display), ("event", XID), ("window", XID), ("x", ct.c_int), ("y", ct.c_int),
        ("width", ct.c_int), ("height", ct.c_int), ("border_width", ct.c_int),
        ("above", XID), ("override_redirect", ct.c_int),
    ]


class XEvent(ct.Union):
    _fields_ = [("type", ct.c_int), ("configure", ConfigureEvent), ("pad", ct.c_long * 24)]


ErrorHandler = ct.CFUNCTYPE(ct.c_int, Display, ct.POINTER(XErrorEvent))
ImagePtr = ct.POINTER(XImage)
ClientIdPtr = ct.POINTER(ClientIdValue)


def load_library(soname, symbols):
    try:
        library = ct.CDLL(soname)
        for name, result, arguments in symbols:
            function = getattr(library, name)
            function.restype = result
            function.argtypes = arguments
        return library
    except (OSError, AttributeError) as error:
        raise CaptureError(f"cannot load required desktop capture library {soname}") from error


class Connection:
    def __init__(self, display):
        if not re.fullmatch(r":[0-9]+(?:\.[0-9]+)?", display):
            raise CaptureError("desktop capture requires a local X11 display")
        self.display_name = display
        self.x11 = load_library("libX11.so.6", (
            ("XOpenDisplay", Display, (ct.c_char_p,)),
            ("XCloseDisplay", ct.c_int, (Display,)),
            ("XSetErrorHandler", ct.c_void_p, (ct.c_void_p,)),
            ("XDefaultRootWindow", XID, (Display,)),
            ("XQueryTree", ct.c_int, (Display, XID, XIDPtr, XIDPtr, ct.POINTER(XIDPtr), ct.POINTER(ct.c_uint))),
            ("XGetWindowAttributes", ct.c_int, (Display, XID, ct.POINTER(WindowAttributes))),
            ("XFetchName", ct.c_int, (Display, XID, ct.POINTER(ct.c_void_p))),
            ("XFree", ct.c_int, (ct.c_void_p,)),
            ("XFreePixmap", ct.c_int, (Display, XID)),
            ("XSync", ct.c_int, (Display, ct.c_int)),
            ("XSelectInput", ct.c_int, (Display, XID, ct.c_long)),
            ("XPending", ct.c_int, (Display,)),
            ("XNextEvent", ct.c_int, (Display, ct.POINTER(XEvent))),
            ("XGetImage", ImagePtr, (Display, XID, ct.c_int, ct.c_int, ct.c_uint, ct.c_uint, ct.c_ulong, ct.c_int)),
            ("XDestroyImage", ct.c_int, (ImagePtr,)),
        ))
        self.res = load_library("libXRes.so.1", (
            ("XResQueryVersion", ct.c_int, (Display, IntPtr, IntPtr)),
            ("XResQueryClientIds", ct.c_int, (Display, ct.c_long, ct.POINTER(ClientIdSpec),
                                             ct.POINTER(ct.c_long), ct.POINTER(ClientIdPtr))),
            ("XResGetClientPid", ct.c_int, (ClientIdPtr,)),
            ("XResClientIdsDestroy", None, (ct.c_long, ClientIdPtr)),
        ))

    def __enter__(self):
        self.display = self.x11.XOpenDisplay(self.display_name.encode("ascii"))
        if not self.display:
            raise CaptureError("cannot open the caller's local X11 display")
        self.error_code = 0
        self.error_handler = ErrorHandler(self._note_error)
        self.previous_handler = self.x11.XSetErrorHandler(ct.cast(self.error_handler, ct.c_void_p))
        major, minor = ct.c_int(), ct.c_int()
        if not self.res.XResQueryVersion(self.display, ct.byref(major), ct.byref(minor)) or (major.value, minor.value) < (1, 2):
            self.__exit__(None, None, None)
            raise CaptureError("desktop capture requires XRes 1.2 local process attribution")
        self.root = self.x11.XDefaultRootWindow(self.display)
        return self

    def __exit__(self, *_):
        # Closing this connection releases its redirection of the named window.
        self.x11.XCloseDisplay(self.display)
        self.x11.XSetErrorHandler(self.previous_handler)

    def _note_error(self, display, event):
        if display == self.display:
            self.error_code = event.contents.error_code
        elif self.previous_handler:
            return ErrorHandler(self.previous_handler)(display, event)
        return 0

    def children(self, window):
        root, parent, children, count = XID(), XID(), XIDPtr(), ct.c_uint()
        try:
            if self.x11.XQueryTree(self.display, window, ct.byref(root), ct.byref(parent),
                                   ct.byref(children), ct.byref(count)):
                return children[:count.value] if children else []
            return []
        finally:
            if children:
                self.x11.XFree(children)

    def attributes(self, window):
        self.error_code = 0
        attrs = WindowAttributes()
        return attrs if self.x11.XGetWindowAttributes(self.display, window, ct.byref(attrs)) else None

    def title(self, window):
        title = ct.c_void_p()
        try:
            if self.x11.XFetchName(self.display, window, ct.byref(title)) and title.value:
                return ct.string_at(title.value)
            return None
        finally:
            if title.value:
                self.x11.XFree(title)

    def owner_pid(self, window):
        spec = ClientIdSpec(window, LOCAL_PID_MASK)
        count, values = ct.c_long(), ClientIdPtr()
        try:
            if self.res.XResQueryClientIds(self.display, 1, ct.byref(spec), ct.byref(count), ct.byref(values)) != 0:
                return None
            pids = {self.res.XResGetClientPid(ct.byref(values[index])) for index in range(count.value)}
            pids.discard(-1)
            return next(iter(pids)) if len(pids) == 1 else None
        finally:
            if values:
                self.res.XResClientIdsDestroy(count.value, values)

    def select_structure_events(self, window):
        self.error_code = 0
        self.x11.XSelectInput(self.display, window, STRUCTURE_NOTIFY_MASK)
        self.x11.XSync(self.display, 0)
        if self.error_code:
            raise CaptureError(f"could not monitor owned viewer window changes (X11 error {self.error_code})")

    def check_structure_events(self, width, height, border):
        event = XEvent()
        while self.x11.XPending(self.display):
            self.x11.XNextEvent(self.display, ct.byref(event))
            if event.type == DESTROY_NOTIFY:
                raise WindowClosed("owned viewer window closed")
            if event.type == UNMAP_NOTIFY:
                raise WindowClosed("owned viewer window unmapped")
            if event.type == CONFIGURE_NOTIFY:
                changed = event.configure
                require_size(width, height, changed.width, changed.height)
                if changed.border_width != border:
                    raise CaptureError("owned viewer window changed border width")

    def name_pixmap(self, window):
        composite = load_library("libXcomposite.so.1", (
            ("XCompositeQueryVersion", ct.c_int, (Display, IntPtr, IntPtr)),
            ("XCompositeRedirectWindow", None, (Display, XID, ct.c_int)),
            ("XCompositeNameWindowPixmap", XID, (Display, XID)),
        ))
        major, minor = ct.c_int(), ct.c_int()
        if (not composite.XCompositeQueryVersion(self.display, ct.byref(major), ct.byref(minor))
                or (major.value, minor.value) < (0, 2)):
            raise CaptureError("desktop capture requires XComposite 0.2 window pixmaps")
        self.error_code = 0
        composite.XCompositeRedirectWindow(self.display, window, AUTOMATIC_REDIRECT)
        self.x11.XSync(self.display, 0)
        if self.error_code:
            raise CaptureError(f"could not redirect the owned viewer window (X11 error {self.error_code})")
        pixmap = composite.XCompositeNameWindowPixmap(self.display, window)
        self.x11.XSync(self.display, 0)
        if not pixmap or self.error_code:
            raise CaptureError(f"could not name the owned viewer pixmap (X11 error {self.error_code})")
        return pixmap


def process_start(pid):
    try:
        # The parenthesized command can contain spaces and closing parentheses.
        fields = Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()
        return int(fields[19])
    except (OSError, IndexError, ValueError):
        return None


def owned_process(pid, work):
    if pid is None or pid <= 0:
        return None
    start = process_start(pid)
    if start is None:
        return None
    proc = Path("/proc") / str(pid)
    try:
        uid = next(line.split()[2] for line in (proc / "status").read_bytes().splitlines()
                   if line.startswith(b"Uid:"))
        if int(uid) != os.geteuid():
            return None
        prefixes = [entry for entry in (proc / "environ").read_bytes().split(b"\0")
                    if entry.startswith(PREFIX_KEY)]
    except (OSError, StopIteration, IndexError, ValueError):
        return None
    if prefixes != [PREFIX_KEY + os.fsencode(work / ".proton")] or process_start(pid) != start:
        return None
    return pid, start


def find_owned_window(display: str, work: Path) -> str | None:
    """Find the unique viewable WoW client carrying this copied prefix."""
    work = work.resolve()
    with Connection(display) as conn:
        pending = conn.children(conn.root)
        match = None
        while pending:
            window = pending.pop()
            attrs = conn.attributes(window)
            if attrs is None or attrs.map_state != IS_VIEWABLE:
                continue
            if conn.title(window) == WOW_TITLE and owned_process(conn.owner_pid(window), work):
                if match is not None:
                    return None
                match = f"0x{window:x}"
            pending.extend(conn.children(window))
        return match


def write_all(fd, data):
    pending = memoryview(data)
    while pending:
        pending = pending[os.write(fd, pending):]


def unsigned_bytes(value):
    return value.to_bytes(max(1, (value.bit_length() + 7) // 8), "big")


def element_header(element, size):
    # EBML reserves the value bits of all ones for an unknown element size.
    for length in range(1, 9):
        marker = 1 << (7 * length)
        if size < marker - 1:
            return unsigned_bytes(element) + (marker | size).to_bytes(length, "big")
    raise CaptureError("desktop frame exceeds the Matroska element size limit")


def element(element_id, data):
    return element_header(element_id, len(data)) + data


def uint_element(element_id, value):
    return element(element_id, unsigned_bytes(value))


class TimestampedFrames:
    """Stream uncompressed BGR0 with capture-clock PTS through one video pipe."""

    def __init__(self, fd, width, height, fps):
        self.fd = fd
        self.origin_ns = None
        self.last_timestamp_ms = -1
        header = element(0x1A45DFA3, b"".join((
            uint_element(0x4286, 1), uint_element(0x42F7, 1),
            uint_element(0x42F2, 4), uint_element(0x42F3, 8),
            element(0x4282, b"matroska"), uint_element(0x4287, 4), uint_element(0x4285, 2),
        )))
        info = element(0x1549A966, b"".join((
            uint_element(0x2AD7B1, 1_000_000),  # TimestampScale in nanoseconds
            element(0x4D80, b"Warcraft Buddy"), element(0x5741, b"Warcraft Buddy"),
        )))
        video = element(0xE0, b"".join((
            uint_element(0xB0, width), uint_element(0xBA, height), element(0x2EB524, b"BGR\0"),
        )))
        track = element(0xAE, b"".join((
            uint_element(0xD7, 1), uint_element(0x73C5, 1), uint_element(0x83, 1),
            element(0x86, b"V_UNCOMPRESSED"),
            uint_element(0x23E383, 1_000_000_000 // fps), video,
        )))
        segment = bytes.fromhex("18538067 01ffffffffffffff")  # Unknown-sized Segment on a pipe.
        write_all(fd, header + segment + info + element(0x1654AE6B, track))

    def write_frame(self, pixels, captured_ns):
        if self.origin_ns is None:
            self.origin_ns = captured_ns
        elapsed_ms = (captured_ns - self.origin_ns) // 1_000_000
        # Preserve strict PTS order if two captures land in one timestamp tick.
        self.last_timestamp_ms = max(self.last_timestamp_ms + 1, elapsed_ms)
        stamp = uint_element(0xE7, self.last_timestamp_ms)
        # One Cluster per frame keeps the relative SimpleBlock timestamp zero.
        block = element_header(0xA3, 4 + len(pixels)) + b"\x81\0\0\x80"
        write_all(self.fd, element_header(0x1F43B675, len(stamp) + len(block) + len(pixels)) + stamp + block)
        write_all(self.fd, pixels)


class CaptureHealth:
    def __init__(self):
        self.started_ns = time.monotonic_ns()
        self.reported_ns = self.started_ns
        self.frames = 0
        self.readback_ns = 0
        self.pipe_ns = 0

    def report(self, *, final=False):
        now = time.monotonic_ns()
        if not final and now - self.reported_ns < 5_000_000_000:
            return
        self.reported_ns = now
        elapsed = (now - self.started_ns) / 1e9
        sample = {
            "elapsedSeconds": round(elapsed, 3), "frames": self.frames,
            "fps": round(self.frames / elapsed, 2) if elapsed else 0,
            "readbackSeconds": round(self.readback_ns / 1e9, 3),
            "pipeSeconds": round(self.pipe_ns / 1e9, 3),
        }
        print("desktop capture health " + json.dumps(sample), file=sys.stderr, flush=True)


def rgb_masks(image_or_visual):
    return image_or_visual.red_mask, image_or_visual.green_mask, image_or_visual.blue_mask


def frame_pixels(image, width, height, depth):
    if (image.width, image.height) != (width, height) or image.depth != depth:
        raise CaptureError("owned viewer pixmap returned unexpected frame dimensions or depth")
    if (not image.data or image.format != Z_PIXMAP or image.xoffset != 0 or image.byte_order != LSB_FIRST
            or image.bits_per_pixel != 32 or image.bytes_per_line != width * 4
            or rgb_masks(image) not in ((0, 0, 0), RGB_MASKS)):
        raise CaptureError("owned viewer pixmap does not provide packed BGR0 pixels")
    return memoryview((ct.c_ubyte * (image.bytes_per_line * height)).from_address(image.data)).cast("B")


def require_size(width, height, actual_width, actual_height):
    if (actual_width, actual_height) != (width, height):
        raise CaptureError(f"owned viewer window resized from {width}x{height} to {actual_width}x{actual_height}")


def require_window(conn, window, width, height, *, capturing=False):
    attrs = conn.attributes(window)
    if attrs is None:
        if capturing and conn.error_code == BAD_WINDOW:
            raise WindowClosed("owned viewer window closed")
        raise CaptureError("could not inspect the selected viewer window")
    if attrs.map_state != IS_VIEWABLE:
        if capturing:
            raise WindowClosed("owned viewer window unmapped")
        raise CaptureError("the selected viewer window is not viewable")
    require_size(width, height, attrs.width, attrs.height)
    return attrs


def capture(display, work, window, width, height, fps, output_fd, *, timestamped=False, one_frame=False):
    with Connection(display) as conn:
        if window <= 0 or window == conn.root or conn.title(window) != WOW_TITLE:
            raise CaptureError("selected X11 window is not the copied WoW viewer")
        owner = owned_process(conn.owner_pid(window), work.resolve())
        if not owner:
            raise CaptureError("selected WoW window is not owned by the copied viewer prefix")
        attrs = require_window(conn, window, width, height)
        visual = attrs.visual.contents if attrs.visual else None
        if attrs.depth not in (24, 32) or visual is None or visual.class_ != TRUE_COLOR or rgb_masks(visual) != RGB_MASKS:
            raise CaptureError("owned viewer window does not use a BGR0-compatible TrueColor visual")
        border, depth = attrs.border_width, attrs.depth
        conn.select_structure_events(window)
        pixmap = conn.name_pixmap(window)
        health = CaptureHealth()
        try:
            stream = TimestampedFrames(output_fd, width, height, fps) if timestamped else None
            interval = 1.0 / fps
            deadline = time.monotonic()
            while True:
                conn.check_structure_events(width, height, border)
                attrs = require_window(conn, window, width, height, capturing=True)
                if conn.owner_pid(window) != owner[0] or process_start(owner[0]) != owner[1]:
                    require_window(conn, window, width, height, capturing=True)
                    raise CaptureError("owned viewer window changed X11 process identity")
                if (attrs.border_width, attrs.depth) != (border, depth):
                    raise CaptureError("owned viewer window changed border width or pixel depth")
                read_started_ns = time.monotonic_ns()
                image = conn.x11.XGetImage(conn.display, pixmap, border, border, width, height,
                                          ct.c_ulong(-1).value, Z_PIXMAP)
                captured_ns = time.monotonic_ns()
                health.readback_ns += captured_ns - read_started_ns
                if not image:
                    raise CaptureError("could not read the owned viewer pixmap")
                try:
                    conn.check_structure_events(width, height, border)
                    pixels = frame_pixels(image.contents, width, height, depth)
                    pipe_started_ns = time.monotonic_ns()
                    try:
                        if stream is not None:
                            stream.write_frame(pixels, captured_ns)
                        else:
                            write_all(output_fd, pixels)
                        health.frames += 1
                    finally:
                        health.pipe_ns += time.monotonic_ns() - pipe_started_ns
                finally:
                    conn.x11.XDestroyImage(image)
                if one_frame:
                    return
                health.report()
                deadline = max(deadline + interval, time.monotonic())
                time.sleep(max(0, deadline - time.monotonic()))
        finally:
            conn.x11.XFreePixmap(conn.display, pixmap)
            health.report(final=True)


def interrupt_capture(_signum, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--find-window", action="store_true", help="print the unique owned XID, if present")
    mode.add_argument("--timestamped", action="store_true", help="stream BGR0 frames in Matroska with capture-clock PTS")
    mode.add_argument("--one-frame", action="store_true", help="write one verified BGR0 frame")
    parser.add_argument("display")
    parser.add_argument("work", type=Path)
    parser.add_argument("window", type=lambda value: int(value, 16), nargs="?")
    parser.add_argument("width", type=int, nargs="?")
    parser.add_argument("height", type=int, nargs="?")
    parser.add_argument("fps", type=int, nargs="?")
    args = parser.parse_args()
    capture_args = (args.window, args.width, args.height, args.fps)
    if args.find_window:
        if any(value is not None for value in capture_args):
            parser.error("--find-window accepts only DISPLAY and WORK")
    elif (None in capture_args or not (0 < args.window <= 0xFFFFFFFF and 1 <= args.width <= 16384
                                      and 1 <= args.height <= 16384 and 1 <= args.fps <= 240)):
        parser.error("capture requires a valid X11 window ID, size and frame rate")
    try:
        if args.find_window:
            window = find_owned_window(args.display, args.work)
            if window is not None:
                print(window)
        else:
            signal.signal(signal.SIGTERM, interrupt_capture)
            capture(args.display, args.work, *capture_args, sys.stdout.fileno(), timestamped=args.timestamped,
                    one_frame=args.one_frame)
    except WindowClosed as error:
        print(f"desktop capture: {error}", file=sys.stderr)
    except (KeyboardInterrupt, BrokenPipeError):
        pass
    except (CaptureError, OSError) as error:
        print(f"desktop capture: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
