#!/usr/bin/env python3
"""Read frames from the copied viewer's own redirected X11 window."""

import argparse
from contextlib import nullcontext
import ctypes as ct
import json
import os
from pathlib import Path
import re
import select
import signal
import socket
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
BAD_MATCH = 8
PICT_OP_SRC = 1
PICT_STANDARD_RGB24 = 1
FOCUS_OUT = 10
DESTROY_NOTIFY = 17
UNMAP_NOTIFY = 18
MAP_NOTIFY = 19
CONFIGURE_NOTIFY = 22
STRUCTURE_NOTIFY_MASK = 1 << 17
FOCUS_CHANGE_MASK = 1 << 21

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


class RenderTransform(ct.Structure):
    _fields_ = [("matrix", (ct.c_int32 * 3) * 3)]


class RenderColor(ct.Structure):
    _fields_ = [(channel, ct.c_ushort) for channel in ("red", "green", "blue", "alpha")]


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
        self.focus_window = None
        self.x11 = load_library("libX11.so.6", (
            ("XOpenDisplay", Display, (ct.c_char_p,)),
            ("XCloseDisplay", ct.c_int, (Display,)),
            ("XSetErrorHandler", ct.c_void_p, (ct.c_void_p,)),
            ("XDefaultRootWindow", XID, (Display,)),
            ("XQueryTree", ct.c_int, (Display, XID, XIDPtr, XIDPtr, ct.POINTER(XIDPtr), ct.POINTER(ct.c_uint))),
            ("XGetWindowAttributes", ct.c_int, (Display, XID, ct.POINTER(WindowAttributes))),
            ("XFetchName", ct.c_int, (Display, XID, ct.POINTER(ct.c_void_p))),
            ("XFree", ct.c_int, (ct.c_void_p,)),
            ("XCreatePixmap", XID, (Display, XID, ct.c_uint, ct.c_uint, ct.c_uint)),
            ("XFreePixmap", ct.c_int, (Display, XID)),
            ("XSync", ct.c_int, (Display, ct.c_int)),
            ("XSelectInput", ct.c_int, (Display, XID, ct.c_long)),
            ("XGetInputFocus", ct.c_int, (Display, XIDPtr, IntPtr)),
            ("XSetInputFocus", ct.c_int, (Display, XID, ct.c_int, XID)),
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

    def select_structure_events(self, window, *, focus=False):
        self.error_code = 0
        self.focus_window = window if focus else None
        mask = STRUCTURE_NOTIFY_MASK | (FOCUS_CHANGE_MASK if focus else 0)
        self.x11.XSelectInput(self.display, window, mask)
        self.x11.XSync(self.display, 0)
        if self.error_code:
            raise CaptureError(f"could not monitor owned viewer window changes (X11 error {self.error_code})")

    def check_structure_events(self, width, height, border, *, allow_resize=False, on_event=None):
        if self.focus_window is not None:
            focus, revert = XID(), ct.c_int()
            if (not self.x11.XGetInputFocus(self.display, ct.byref(focus), ct.byref(revert))
                    or focus.value != self.focus_window):
                raise CaptureError("private viewer lost focus")
        event = XEvent()
        replaced = False
        while self.x11.XPending(self.display):
            self.x11.XNextEvent(self.display, ct.byref(event))
            # Querying current focus alone misses a loss followed by a return.
            if event.type == FOCUS_OUT:
                raise CaptureError("private viewer lost focus")
            if event.type == DESTROY_NOTIFY:
                raise WindowClosed("owned viewer window closed")
            if event.type in (UNMAP_NOTIFY, MAP_NOTIFY):
                if event.type == UNMAP_NOTIFY and not allow_resize:
                    raise WindowClosed("owned viewer window unmapped")
                replaced = True
            if event.type == CONFIGURE_NOTIFY:
                changed = event.configure
                if allow_resize:
                    replaced |= (changed.width, changed.height, changed.border_width) != (width, height, border)
                else:
                    require_size(width, height, changed.width, changed.height)
                    if changed.border_width != border:
                        raise CaptureError("owned viewer window changed border width")
            elif on_event is not None:
                on_event(event)
        return replaced

    def redirect_window(self, window):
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
        return composite

    def name_pixmap(self, window, composite, *, allow_resize=False):
        self.error_code = 0
        pixmap = composite.XCompositeNameWindowPixmap(self.display, window)
        self.x11.XSync(self.display, 0)
        if self.error_code == BAD_WINDOW and allow_resize:
            raise WindowClosed("owned viewer window closed")
        if self.error_code == BAD_MATCH and allow_resize:
            return 0  # An unmap may arrive between the geometry query and the naming request.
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


class PrivateViewer:
    """Keep one event subscription from initial focus through the last frame."""

    def __init__(self, conn, window, work, size):
        self.conn, self.window, self.work, self.size = conn, window, work, size
        self.owner = owned_process(conn.owner_pid(window), work)
        if not self.owner or conn.title(window) != WOW_TITLE or window == conn.root:
            raise CaptureError("private entry requires the copied viewer")
        self.border = require_window(conn, window, *size).border_width
        conn.select_structure_events(window)
        self.damage = load_library("libXdamage.so.1", (
            ("XDamageQueryExtension", ct.c_int, (Display, IntPtr, IntPtr)),
            ("XDamageCreate", XID, (Display, XID, ct.c_int)),
            ("XDamageSubtract", None, (Display, XID, XID, XID)),
        ))
        event_base, error_base = ct.c_int(), ct.c_int()
        if not self.damage.XDamageQueryExtension(conn.display, ct.byref(event_base), ct.byref(error_base)):
            raise CaptureError("private viewer requires XDamage for entry")
        self.damage_event = event_base.value
        self.painted = False
        # NonEmpty coalesces rectangles until acknowledged. The connection
        # owns this handle and releases it on close.
        self.handle = self.damage.XDamageCreate(conn.display, window, 3)
        conn.x11.XSync(conn.display, 0)
        if not self.handle or conn.error_code:
            raise CaptureError("could not monitor private viewer paints")

    def _event(self, event):
        if event.type == self.damage_event and not event.configure.send_event:
            self.painted = True

    def verify(self):
        conn = self.conn
        attrs = require_window(conn, self.window, *self.size)
        if (attrs.border_width != self.border or conn.title(self.window) != WOW_TITLE
                or owned_process(conn.owner_pid(self.window), self.work) != self.owner):
            raise CaptureError("private viewer changed")
        conn.check_structure_events(*self.size, self.border, on_event=self._event)

    def reset_paint(self):
        # Discard initial damage and any draw preceding this checkpoint.
        self.verify()
        self.painted = False
        self.damage.XDamageSubtract(self.conn.display, self.handle, 0, 0)
        self.conn.x11.XSync(self.conn.display, 0)
        if self.conn.error_code:
            raise CaptureError("lost private viewer drawing surface")

    def acquire_focus(self):
        conn = self.conn
        if conn.focus_window is not None:
            raise CaptureError("private focus already acquired")
        self.verify()
        # Queue the subscription just after acquisition, so focus transitions
        # from the initial pointer root do not count as losing our focus.
        conn.x11.XSetInputFocus(conn.display, self.window, 1, 0)
        conn.select_structure_events(self.window, focus=True)
        self.verify()

    def type_keys(self, names, check_stop):
        # Check the owner's cancellation channel after the X round trips.
        # Never reacquire focus or repeat a key.
        conn = self.conn
        if conn.focus_window != self.window:
            raise CaptureError("private focus has not been acquired")
        keys = load_library("libX11.so.6", (
            ("XStringToKeysym", XID, (ct.c_char_p,)),
            ("XKeysymToKeycode", ct.c_ubyte, (Display, XID)),
        ))
        fake = load_library("libXtst.so.6", (
            ("XTestFakeKeyEvent", ct.c_int, (Display, ct.c_uint, ct.c_int, ct.c_ulong)),
        )).XTestFakeKeyEvent
        for name in names:
            code = keys.XKeysymToKeycode(conn.display, keys.XStringToKeysym(name.encode("ascii")))
            if not code:
                raise CaptureError("private viewer key unavailable")
            self.verify()
            check_stop()
            if not fake(conn.display, code, 1, 0):
                raise CaptureError("private viewer key press refused")
            try:
                conn.x11.XSync(conn.display, 0)
                if conn.error_code:
                    raise CaptureError("private viewer key press uncertain")
                time.sleep(.025)  # Match isolated_input.py's key cadence.
            finally:
                # A stop or loss after key-down still owes exactly one up.
                released = fake(conn.display, code, 0, 0)
                conn.x11.XSync(conn.display, 0)
                if not released or conn.error_code:
                    raise CaptureError("private viewer key release uncertain")
            check_stop()
            time.sleep(.025)
        self.verify()


def watch_private_viewer(channel, viewer, marker):
    """One X connection in a disposable process. No general input commands."""
    cancelled = False

    def cancel(*_):
        nonlocal cancelled
        cancelled = True
        # Also wake a blocking recv. Never raise through a held key.
        try:
            channel.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass

    def check_cancel():
        # The owner waits for each reply. Readability mid-command is either
        # cancellation (including owner exit) or an invalid pipelined command.
        if cancelled or marker.exists() or select.select([channel], [], [], 0)[0]:
            raise CaptureError("private viewer input cancelled")

    signal.signal(signal.SIGINT, cancel)
    signal.signal(signal.SIGTERM, cancel)
    phase = "waiting"
    pending = []
    while command := channel.recv(64):
        answer = b"ok"
        if command == b"verify":
            viewer.verify()
            if viewer.painted:
                answer = b"painted"
        elif command == b"reset":
            viewer.reset_paint()
        elif phase == "waiting" and re.fullmatch(rb"focus:[0-9a-f]{16}", command):
            check_cancel()
            viewer.acquire_focus()
            pending = [*"observer", "Tab", *command[6:].decode("ascii")]
            phase = "typing"
        elif phase == "typing" and command == b"type":
            # One acknowledged press per owner check. Neither Return can be
            # buffered behind these keys, even if the source drops mid-entry.
            viewer.type_keys([pending.pop(0)], check_cancel)
            if pending:
                answer = b"more"
            else:
                phase = "login"
        elif phase in ("login", "selection") and command == phase.encode("ascii"):
            viewer.type_keys(["Return"], check_cancel)
            phase = "selection" if phase == "login" else "watching"
        else:
            raise CaptureError("unexpected private viewer command")
        channel.sendall(answer)


def private_watch(fd, display, work, window, width, height):
    # Xlib can exit the process even during XCloseDisplay. The owner of
    # withdrawal, observer and encoder cleanup must never open this display.
    if (os.environ.get("DISPLAY") != display or os.environ.get("XAUTHORITY") != str(work / "capture.xauth")
            or not work.is_absolute() or work != Path.cwd()):
        raise CaptureError("expected the launcher's private display")
    with socket.socket(fileno=fd) as channel:
        if (channel.family != socket.AF_UNIX or channel.type != socket.SOCK_SEQPACKET
                or channel.getsockname() or channel.getpeername()):
            raise CaptureError("expected the launcher's private socket pair")
        with Connection(display) as conn:
            viewer = PrivateViewer(conn, window, work, (width, height))
            watch_private_viewer(channel, viewer, work.parent / "STOP_RECORDING")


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


def capture_slot(fps, elapsed_ns, utc_delta_ns):
    """Convert both measured clocks to the same global presentation slot."""
    slot = (elapsed_ns * fps + 500_000_000) // 1_000_000_000
    if slot != (utc_delta_ns * fps + 500_000_000) // 1_000_000_000:
        raise CaptureError("readback clocks disagree on the capture slot")
    return slot


class CoveredSlots:
    """Track only complete writes covered by a subsequent verified scene."""

    def __init__(self, fps):
        self.fps = fps
        self.first = 0
        self.last = -1
        self.missed = 0

    def confirm(self, elapsed_ns, utc_delta_ns, pts):
        slot = capture_slot(self.fps, elapsed_ns, utc_delta_ns)
        if (slot <= self.last or self.last < 0 and slot != 0
                or pts != (slot * 1000 + self.fps // 2) // self.fps):
            raise CaptureError("invalid confirmed capture slot")
        if slot > self.last + 1:
            self.missed += slot - self.last - 1
            self.first = slot
        self.last = slot
        return dict(firstContinuousSlot=self.first, lastCoveredSlot=self.last, missedSlots=self.missed)


class TimestampedFrames:
    """Stream uncompressed BGR0 with capture-clock PTS through one video pipe."""

    def __init__(self, fd, width, height, fps, *, recover_gaps=False):
        self.fd = fd
        self.fps = fps
        self.recover_gaps = recover_gaps
        self.last_utc_ns = 0
        self.last_elapsed_ns = -1
        self.next_slot = 0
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

    def write_frame(self, pixels, captured_ns, *, frame_clock=None, utc_ns=None):
        if self.origin_ns is None:
            self.origin_ns = captured_ns
            self.origin_utc_ns = utc_ns
        elapsed_ns = captured_ns - self.origin_ns
        if frame_clock is not None:
            if self.recover_gaps:
                if utc_ns <= self.last_utc_ns or elapsed_ns <= self.last_elapsed_ns:
                    raise CaptureError("readback clock did not advance")
                self.last_utc_ns, self.last_elapsed_ns = utc_ns, elapsed_ns
                slot = capture_slot(self.fps, elapsed_ns, utc_ns - self.origin_utc_ns)
                if slot < self.next_slot:
                    return False  # Already wrote this slot. Never write a duplicate.
                if slot > self.next_slot:
                    print(f"capture gap: missing slots [{self.next_slot},{slot})", file=sys.stderr, flush=True)
            else:
                slot = (elapsed_ns * self.fps + 500_000_000) // 1_000_000_000
                if slot != self.next_slot:
                    raise CaptureError(f"expected capture slot {self.next_slot}, got {slot}")
            # Never renumber a late picture to hide the missing time.
            self.last_timestamp_ms = (slot * 1000 + self.fps // 2) // self.fps
        else:
            # Ordinary desktop recordings retain sparse capture-clock PTS.
            self.last_timestamp_ms = max(self.last_timestamp_ms + 1, elapsed_ns // 1_000_000)
        stamp = uint_element(0xE7, self.last_timestamp_ms)
        # One Cluster per frame keeps the relative SimpleBlock timestamp zero.
        block = element_header(0xA3, 4 + len(pixels)) + b"\x81\0\0\x80"
        write_all(self.fd, element_header(0x1F43B675, len(stamp) + len(block) + len(pixels)) + stamp + block)
        write_all(self.fd, pixels)
        if frame_clock is not None:
            # Only complete writes count. Keep both measured clocks distinct from PTS.
            print(f"{utc_ns},{self.last_timestamp_ms},{elapsed_ns}", file=frame_clock, flush=True)
            self.next_slot = slot + 1
        return True


class CaptureHealth:
    def __init__(self):
        self.started_ns = time.monotonic_ns()
        self.reported_ns = self.started_ns
        self.frames = 0
        self.readback_ns = 0
        self.scale_ns = 0
        self.pipe_ns = 0
        self.source_size = None

    def report(self, *, final=False, scaled_size=None):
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
        if scaled_size is not None:
            sample.update(scaleSeconds=round(self.scale_ns / 1e9, 3),
                          readbackWidth=scaled_size[0], readbackHeight=scaled_size[1])
            if self.source_size is not None:
                sample.update(sourceWidth=self.source_size[0], sourceHeight=self.source_size[1])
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


def require_window(conn, window, width, height, *, capturing=False, allow_resize=False):
    attrs = conn.attributes(window)
    if attrs is None:
        if capturing and conn.error_code == BAD_WINDOW:
            raise WindowClosed("owned viewer window closed")
        raise CaptureError("could not inspect the selected viewer window")
    if attrs.map_state != IS_VIEWABLE:
        if capturing and allow_resize:
            return None
        if capturing:
            raise WindowClosed("owned viewer window unmapped")
        raise CaptureError("the selected viewer window is not viewable")
    if not allow_resize:
        require_size(width, height, attrs.width, attrs.height)
    return attrs


def validate_visual(attrs):
    visual = attrs.visual.contents if attrs.visual else None
    if attrs.depth not in (24, 32) or visual is None or visual.class_ != TRUE_COLOR or rgb_masks(visual) != RGB_MASKS:
        raise CaptureError("owned viewer window does not use a BGR0-compatible TrueColor visual")


def fitted_region(width, height, output_width, output_height):
    if width * output_height > height * output_width:
        fitted_width = output_width
        fitted_height = max(2, round(height * output_width / width))
    else:
        fitted_width = max(2, round(width * output_height / height))
        fitted_height = output_height
    return ((output_width - fitted_width) // 2, (output_height - fitted_height) // 2,
            fitted_width, fitted_height)


class ScaledWindow:
    """XRender source and destination resources for one verified X11 window."""

    def __init__(self, conn, window, size, composite):
        self.conn = conn
        self.window = window
        self.size = size
        self.composite = composite
        self.geometry = None
        self.source = 0
        self.source_pixmap = 0
        self.render = load_library("libXrender.so.1", (
            ("XRenderQueryVersion", ct.c_int, (Display, IntPtr, IntPtr)),
            ("XRenderFindStandardFormat", ct.c_void_p, (Display, ct.c_int)),
            ("XRenderFindVisualFormat", ct.c_void_p, (Display, ct.POINTER(Visual))),
            ("XRenderCreatePicture", XID, (Display, XID, ct.c_void_p, ct.c_ulong, ct.c_void_p)),
            ("XRenderFreePicture", None, (Display, XID)),
            ("XRenderSetPictureTransform", None, (Display, XID, ct.POINTER(RenderTransform))),
            ("XRenderSetPictureFilter", None, (Display, XID, ct.c_char_p, IntPtr, ct.c_int)),
            ("XRenderFillRectangle", None, (Display, ct.c_int, XID, ct.POINTER(RenderColor),
                                            ct.c_int, ct.c_int, ct.c_uint, ct.c_uint)),
            ("XRenderComposite", None, (Display, ct.c_int, XID, XID, XID, ct.c_int, ct.c_int,
                                        ct.c_int, ct.c_int, ct.c_int, ct.c_int, ct.c_uint, ct.c_uint)),
        ))
        major, minor = ct.c_int(), ct.c_int()
        if (not self.render.XRenderQueryVersion(conn.display, ct.byref(major), ct.byref(minor))
                or (major.value, minor.value) < (0, 6)):
            raise CaptureError("desktop scaling requires XRender picture transforms")
        format_ = self.render.XRenderFindStandardFormat(conn.display, PICT_STANDARD_RGB24)
        if not format_:
            raise CaptureError("desktop scaling requires an XRender RGB24 format")
        # Allocate off-screen storage on the owned window's screen without reading its root.
        conn.error_code = 0
        self.output_pixmap = conn.x11.XCreatePixmap(conn.display, window, *size, 24)
        self.output = self.render.XRenderCreatePicture(conn.display, self.output_pixmap, format_, 0, None)
        self.check_render("allocating the desktop capture buffer")

    def check_render(self, action):
        self.conn.x11.XSync(self.conn.display, 0)
        if self.conn.error_code:
            raise CaptureError(f"{action} failed (X11 error {self.conn.error_code})")

    def release_source(self, *, clear_geometry=True):
        if self.source:
            self.render.XRenderFreePicture(self.conn.display, self.source)
            self.source = 0
        if self.source_pixmap:
            self.conn.x11.XFreePixmap(self.conn.display, self.source_pixmap)
            self.source_pixmap = 0
        if clear_geometry:
            self.geometry = None

    def close(self):
        self.release_source()
        self.render.XRenderFreePicture(self.conn.display, self.output)
        self.conn.x11.XFreePixmap(self.conn.display, self.output_pixmap)

    def changed(self):
        geometry = self.geometry or (0, 0, 0, 0)
        changed = self.conn.check_structure_events(*geometry[:3], allow_resize=True)
        if changed:
            self.release_source()
        return changed

    def bind(self, attrs, geometry, owner, work):
        self.release_source()
        if owned_process(self.conn.owner_pid(self.window), work) != owner:
            require_window(self.conn, self.window, 0, 0, capturing=True, allow_resize=True)
            raise CaptureError("owned viewer window changed X11 process identity")
        validate_visual(attrs)
        self.source_format = self.render.XRenderFindVisualFormat(self.conn.display, attrs.visual)
        if not self.source_format:
            raise CaptureError("owned viewer window has no XRender picture format")
        x, y, width, height = fitted_region(*geometry[:2], *self.size)
        # Render transforms destination sample coordinates to source pixels.
        transform = RenderTransform()
        transform.matrix[0][:] = round(attrs.width * 65536 / width), 0, attrs.border_width << 16
        transform.matrix[1][:] = 0, round(attrs.height * 65536 / height), attrs.border_width << 16
        transform.matrix[2][2] = 1 << 16
        self.transform = transform
        black = RenderColor(0, 0, 0, 65535)
        self.render.XRenderFillRectangle(self.conn.display, PICT_OP_SRC, self.output, ct.byref(black), 0, 0,
                                         *self.size)
        self.check_render("preparing the owned viewer capture buffer")
        self.geometry = geometry
        self.region = x, y, width, height
        return True

    def draw(self, attrs, owner, work):
        if attrs is None:
            self.release_source()
            return False
        geometry = attrs.width, attrs.height, attrs.border_width, attrs.depth
        if self.geometry != geometry and not self.bind(attrs, geometry, owner, work):
            return False
        # A named pixmap retains one backing allocation, not the window's
        # current surface. Obtain the current backing for every captured frame,
        # even when its window identity and geometry have not changed.
        try:
            display = self.conn.display
            self.source_pixmap = self.conn.name_pixmap(self.window, self.composite, allow_resize=True)
            if not self.source_pixmap:
                return False
            self.conn.error_code = 0
            self.source = self.render.XRenderCreatePicture(display, self.source_pixmap, self.source_format, 0, None)
            self.render.XRenderSetPictureTransform(display, self.source, ct.byref(self.transform))
            self.render.XRenderSetPictureFilter(display, self.source, b"bilinear", None, 0)
            self.render.XRenderComposite(display, PICT_OP_SRC, self.source, 0, self.output,
                                         0, 0, 0, 0, *self.region)
            self.check_render("scaling the owned viewer pixmap")
            return True
        finally:
            self.release_source(clear_geometry=False)


def capture(display, work, window, width, height, fps, output_fd, *,
            timestamped=False, one_frame=False, output_size=None, frame_clock=None, require_focus=False,
            recover_gaps=False):
    if recover_gaps and not (timestamped and require_focus and frame_clock is not None):
        raise CaptureError("gap recovery requires focused timestamped capture and a frame clock")
    with Connection(display) as conn:
        if window <= 0 or window == conn.root or conn.title(window) != WOW_TITLE:
            raise CaptureError("selected X11 window is not the copied WoW viewer")
        work = work.resolve()
        owner = owned_process(conn.owner_pid(window), work)
        if not owner:
            raise CaptureError("selected WoW window is not owned by the copied viewer prefix")
        # Strict native captures must end on resize. Avoid an extra full-size
        # XRender copy, but still name the current backing on every read.
        # argparse's nargs=2 supplies a list. Compare dimensions, not container types.
        native = frame_clock is not None and output_size is not None and tuple(output_size) == (width, height)
        scaled = output_size is not None and not native
        attrs = require_window(conn, window, width, height, allow_resize=scaled)
        validate_visual(attrs)
        border, depth = attrs.border_width, attrs.depth
        conn.select_structure_events(window, focus=require_focus)
        if require_focus:
            conn.check_structure_events(width, height, border)
        composite = conn.redirect_window(window)
        if scaled:
            scaler = ScaledWindow(conn, window, output_size, composite)
            pixmap, border, depth = scaler.output_pixmap, 0, 24
            frame_width, frame_height = output_size
        else:
            scaler = None
            pixmap = 0 if native else conn.name_pixmap(window, composite)
            frame_width, frame_height = width, height
        health = CaptureHealth()
        health.source_size = attrs.width, attrs.height
        try:
            stream = (TimestampedFrames(output_fd, frame_width, frame_height, fps, recover_gaps=recover_gaps)
                      if timestamped else None)
            interval = 1.0 / fps
            deadline = time.monotonic()
            while True:
                if scaler is not None:
                    scaler.changed()
                else:
                    conn.check_structure_events(width, height, border)
                attrs = require_window(conn, window, width, height, capturing=True, allow_resize=scaled)
                if conn.owner_pid(window) != owner[0] or process_start(owner[0]) != owner[1]:
                    require_window(conn, window, width, height, capturing=True, allow_resize=scaled)
                    raise CaptureError("owned viewer window changed X11 process identity")
                if scaler is not None:
                    if attrs is not None:
                        health.source_size = attrs.width, attrs.height
                    start_ns = time.monotonic_ns()
                    ready = scaler.draw(attrs, owner, work)
                    health.scale_ns += time.monotonic_ns() - start_ns
                else:
                    if (attrs.border_width, attrs.depth) != (border, depth):
                        raise CaptureError("owned viewer window changed border width or pixel depth")
                    ready = True
                if ready:
                    if native:
                        pixmap = conn.name_pixmap(window, composite)
                    read_started_ns = time.monotonic_ns()
                    image = conn.x11.XGetImage(conn.display, pixmap, border, border, frame_width, frame_height,
                                              ct.c_ulong(-1).value, Z_PIXMAP)
                    captured_ns = time.monotonic_ns()
                    utc_ns = time.time_ns() if frame_clock is not None else None
                    health.readback_ns += captured_ns - read_started_ns
                    if not image:
                        raise CaptureError("could not read the owned viewer pixmap")
                    try:
                        if scaler is not None:
                            ready = not scaler.changed()
                        else:
                            conn.check_structure_events(width, height, border)
                        if ready:
                            pixels = frame_pixels(image.contents, frame_width, frame_height, depth)
                            pipe_started_ns = time.monotonic_ns()
                            try:
                                if stream is not None:
                                    if stream.write_frame(pixels, captured_ns, frame_clock=frame_clock, utc_ns=utc_ns):
                                        health.frames += 1
                                else:
                                    write_all(output_fd, pixels)
                                    health.frames += 1
                            finally:
                                health.pipe_ns += time.monotonic_ns() - pipe_started_ns
                    finally:
                        conn.x11.XDestroyImage(image)
                        if native:
                            conn.x11.XFreePixmap(conn.display, pixmap)
                            pixmap = 0
                    if one_frame and health.frames:
                        return
                health.report(scaled_size=output_size)
                deadline = max(deadline + interval, time.monotonic())
                time.sleep(max(0, deadline - time.monotonic()))
        finally:
            if scaler is not None:
                scaler.close()
            elif pixmap:
                conn.x11.XFreePixmap(conn.display, pixmap)
            health.report(final=True, scaled_size=output_size)


def interrupt_capture(_signum, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--find-window", action="store_true", help="print the unique owned XID, if present")
    mode.add_argument("--timestamped", action="store_true", help="stream BGR0 frames in Matroska with capture-clock PTS")
    mode.add_argument("--one-frame", action="store_true", help="write one verified BGR0 frame")
    mode.add_argument("--private-watch", type=int, help=argparse.SUPPRESS)
    parser.add_argument("--require-focus", action="store_true", help="stop on any loss of private viewer focus")
    parser.add_argument("--recover-gaps", action="store_true",
                        help="keep actual global slots after a missed readback on a focused private viewer")
    parser.add_argument("--frame-clock", action="store_true",
                        help="require consecutive slots and record readback UTC ns, PTS ms and measured elapsed ns")
    parser.add_argument("--output-size", type=int, nargs=2, metavar=("WIDTH", "HEIGHT"),
                        help="scale before readback and keep a fixed letterboxed frame through resize")
    parser.add_argument("display")
    parser.add_argument("work", type=Path)
    parser.add_argument("window", type=lambda value: int(value, 16), nargs="?")
    parser.add_argument("width", type=int, nargs="?")
    parser.add_argument("height", type=int, nargs="?")
    parser.add_argument("fps", type=int, nargs="?")
    args = parser.parse_args()
    capture_args = (args.window, args.width, args.height, args.fps)
    if args.frame_clock and not args.timestamped:
        parser.error("--frame-clock requires --timestamped")
    if args.recover_gaps and not (args.frame_clock and args.require_focus):
        parser.error("--recover-gaps requires --frame-clock and --require-focus")
    if args.output_size is not None and (args.find_window or
            not all(2 <= value <= 16384 and value % 2 == 0 for value in args.output_size)):
        parser.error("--output-size requires capture and even dimensions from 2 to 16384")
    if args.private_watch is not None:
        if (args.private_watch < 3 or args.fps is not None or args.output_size or args.require_focus
                or None in capture_args[:3] or not 0 < args.window <= 0xFFFFFFFF
                or not (1 <= args.width <= 16384 and 1 <= args.height <= 16384)):
            parser.error("invalid private watch arguments")
    elif args.find_window:
        if any(value is not None for value in capture_args):
            parser.error("--find-window accepts only DISPLAY and WORK")
    elif (None in capture_args or not (0 < args.window <= 0xFFFFFFFF and 1 <= args.width <= 16384
                                      and 1 <= args.height <= 16384 and 1 <= args.fps <= 240)):
        parser.error("capture requires a valid X11 window ID, size and frame rate")
    try:
        if args.private_watch is not None:
            private_watch(args.private_watch, args.display, args.work, args.window, args.width, args.height)
        elif args.find_window:
            window = find_owned_window(args.display, args.work)
            if window is not None:
                print(window)
        else:
            signal.signal(signal.SIGTERM, interrupt_capture)
            with ((args.work / "frame-clock.csv").open("x") if args.frame_clock else nullcontext()) as clock:
                capture(args.display, args.work, *capture_args, sys.stdout.fileno(), timestamped=args.timestamped,
                        one_frame=args.one_frame, output_size=args.output_size, frame_clock=clock,
                        require_focus=args.require_focus, recover_gaps=args.recover_gaps)
    except WindowClosed as error:
        print(f"desktop capture: {error}", file=sys.stderr)
        if args.private_watch is not None:
            return 1
    except (KeyboardInterrupt, BrokenPipeError):
        pass
    except (CaptureError, OSError) as error:
        print(f"desktop capture: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
