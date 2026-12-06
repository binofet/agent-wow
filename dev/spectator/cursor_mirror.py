#!/usr/bin/env python3
"""Enlarge the actual X11 cursor over one explicitly bound game window.

The transparent, input-empty visual never changes the application's cursor,
focus, input, window or process. Stop the helper to remove the visual.
"""

import argparse
import ctypes as ct
from dataclasses import dataclass
import json
import os
from pathlib import Path
import signal
import sys

from desktop_capture import Connection, CaptureError, XID, process_start


def process_effective_uid(pid):
    try:
        return next(int(line.split()[2]) for line in Path(f"/proc/{pid}/status").read_bytes().splitlines()
                    if line.startswith(b"Uid:"))
    except (OSError, StopIteration, IndexError, ValueError):
        return None


@dataclass(frozen=True)
class BoundWindow:
    xid: int
    pid: int
    start: int
    uid: int

    def verify(self, conn, window):
        return (window == self.xid and self.pid > 0 and self.start > 0 and
                self.uid == os.geteuid() and conn.owner_pid(window) == self.pid and
                process_start(self.pid) == self.start and
                process_effective_uid(self.pid) == self.uid and
                process_start(self.pid) == self.start)


class CursorImage(ct.Structure):
    _fields_ = [("x", ct.c_short), ("y", ct.c_short),
                ("width", ct.c_ushort), ("height", ct.c_ushort),
                ("xhot", ct.c_ushort), ("yhot", ct.c_ushort),
                ("serial", ct.c_ulong), ("pixels", ct.POINTER(ct.c_ulong)),
                ("atom", ct.c_ulong), ("name", ct.c_char_p)]


class NativeCursor:
    def __init__(self, connection):
        self.conn = connection
        self.ignore_window = 0
        self.fixes = ct.CDLL("libXfixes.so.3")
        self.fixes.XFixesGetCursorImage.argtypes = [ct.c_void_p]
        self.fixes.XFixesGetCursorImage.restype = ct.POINTER(CursorImage)
        self.query = connection.x11.XQueryPointer
        self.query.argtypes = [ct.c_void_p, XID, ct.POINTER(XID), ct.POINTER(XID),
                               *([ct.POINTER(ct.c_int)] * 4), ct.POINTER(ct.c_uint)]
        self.query.restype = ct.c_int
        self.shape = ct.CDLL("libXext.so.6").XShapeCombineRectangles
        self.shape.argtypes = [ct.c_void_p, XID, ct.c_int, ct.c_int, ct.c_int,
                               ct.c_void_p, ct.c_int, ct.c_int, ct.c_int]
        self.shape.restype = None
        self.rectangles = ct.CDLL("libXext.so.6").XShapeGetRectangles
        self.rectangles.argtypes = [ct.c_void_p, XID, ct.c_int,
                                    ct.POINTER(ct.c_int), ct.POINTER(ct.c_int)]
        self.rectangles.restype = ct.c_void_p

    def empty_input(self):
        if not self.ignore_window:
            raise CaptureError("cursor visual has no verified X11 window")
        if self.ignore_window:
            self.conn.error_code = 0
            self.shape(self.conn.display, self.ignore_window, 2, 0, 0, None, 0, 0, 0)
            self.conn.x11.XSync(self.conn.display, 0)
            count, ordering = ct.c_int(-1), ct.c_int()
            regions = self.rectangles(self.conn.display, self.ignore_window, 2,
                                      ct.byref(count), ct.byref(ordering))
            try:
                self.conn.x11.XSync(self.conn.display, 0)
                if self.conn.error_code or count.value != 0:
                    raise CaptureError("cursor visual input shape could not be made empty")
            finally:
                if regions:
                    self.conn.x11.XFree(regions)

    def over_window(self, target):
        # Coordinates alone would also accept another application covering WoW.
        window = self.conn.root
        root, child = XID(), XID()
        rx, ry, wx, wy = (ct.c_int() for _ in range(4))
        mask = ct.c_uint()
        for _ in range(64):
            if not self.query(self.conn.display, window, ct.byref(root), ct.byref(child),
                              ct.byref(rx), ct.byref(ry), ct.byref(wx), ct.byref(wy), ct.byref(mask)):
                return False
            if window == target:
                return True
            if window == self.conn.root and child.value == self.ignore_window:
                # QueryPointer reports bounding boxes even for our input-empty
                # window. Inspect the actual underlay stack, never just assume
                # that a pointer coordinate inside WoW belongs to WoW.
                child.value = 0
                for candidate in reversed(self.conn.children(window)):
                    if candidate == self.ignore_window:
                        continue
                    attrs = self.conn.attributes(candidate)
                    if (attrs and attrs.map_state == 2 and
                        attrs.x <= rx.value < attrs.x + attrs.width and
                        attrs.y <= ry.value < attrs.y + attrs.height):
                        child.value = candidate
                        break
            if not child.value or child.value == window:
                return False
            window = child.value
        return False

    def image(self):
        ptr = self.fixes.XFixesGetCursorImage(self.conn.display)
        if not ptr:
            return None
        try:
            image = ptr.contents
            w, h = image.width, image.height
            if not 0 < w <= 512 or not 0 < h <= 512 or image.xhot >= w or image.yhot >= h:
                return None
            words = [int(image.pixels[i]) & 0xffffffff for i in range(w * h)]
            if not any(word >> 24 for word in words):
                return None  # Native hidden cursor / mouse-look.
            pixels = bytearray().join(word.to_bytes(4, sys.byteorder) for word in words)
            return (image.x, image.y, w, h, image.xhot, image.yhot, pixels)
        finally:
            self.conn.x11.XFree(ptr)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--window", type=lambda v: int(v, 0), required=True)
    parser.add_argument("--pid", type=int, required=True)
    parser.add_argument("--start", type=int, required=True)
    parser.add_argument("--uid", type=int, default=os.geteuid())
    parser.add_argument("--size", type=int, default=48)
    parser.add_argument("--stop-file", type=Path, required=True)
    args = parser.parse_args()
    if not 16 <= args.size <= 192:
        parser.error("size must be between 16 and 192 pixels")
    display = os.environ.get("DISPLAY", "")
    if not display:
        parser.error("the caller's authorized DISPLAY is required")
    # Only this helper uses X11; it neither reconnects nor configures the game.
    os.environ["GDK_BACKEND"] = "x11"
    os.environ["GDK_SCALE"] = "1"
    os.environ["GDK_DPI_SCALE"] = "1"
    import gi
    gi.require_version("Gtk", "3.0")
    gi.require_version("Gdk", "3.0")
    gi.require_version("GdkX11", "3.0")
    gi.require_version("GdkPixbuf", "2.0")
    from gi.repository import GdkPixbuf, GdkX11, GLib, Gtk

    binding = BoundWindow(args.window, args.pid, args.start, args.uid)
    with Connection(display) as conn:
        if not binding.verify(conn, args.window):
            raise CaptureError("window PID/start/UID binding does not match")
        native = NativeCursor(conn)
        overlay = Gtk.Window(type=Gtk.WindowType.POPUP)
        overlay.set_decorated(False)
        overlay.set_accept_focus(False)
        overlay.set_focus_on_map(False)
        overlay.set_keep_above(True)
        overlay.set_app_paintable(True)
        if overlay.get_scale_factor() != 1:
            raise CaptureError("cursor mirror requires one device pixel per helper pixel")
        visual = overlay.get_screen().get_rgba_visual()
        if visual is None or not overlay.get_screen().is_composited():
            raise CaptureError("a composited RGBA X11 display is required")
        overlay.set_visual(visual)
        overlay.set_default_size(1, 1)
        image_widget = Gtk.Image()
        overlay.add(image_widget)
        image_widget.show()
        failed = []
        last_phase = None

        def phase(value):
            nonlocal last_phase
            if value != last_phase:
                print(json.dumps({"state": value}), flush=True)
                last_phase = value

        def realize(widget):
            try:
                widget.get_window().set_pass_through(True)
                native.ignore_window = GdkX11.X11Window.get_xid(widget.get_window())
                # The X window exists but is still unmapped: prove input
                # emptiness before any visual can cover the game.
                native.empty_input()
            except Exception as error:
                failed.append(str(error))

        def update():
            try:
                if args.stop_file.exists():
                    Gtk.main_quit()
                    return False
                if not binding.verify(conn, args.window):
                    raise CaptureError("bound game window identity is no longer available")
                if not native.over_window(args.window):
                    overlay.hide()
                    phase("outside_game")
                    return True
                image = native.image()
                if image is None or not binding.verify(conn, args.window):
                    overlay.hide()
                    phase("native_cursor_hidden_or_unavailable")
                    return True
                x, y, w, h, hx, hy, pixels = image
                rgba = bytearray()
                for offset in range(0, len(pixels), 4):
                    value = int.from_bytes(pixels[offset:offset+4], sys.byteorder)
                    alpha = value >> 24
                    rgba.extend((*[min(255, round(((value >> shift) & 255) * 255 / alpha))
                                   if alpha else 0 for shift in (16, 8, 0)], alpha))
                pixbuf = GdkPixbuf.Pixbuf.new_from_bytes(GLib.Bytes.new(bytes(rgba)),
                    GdkPixbuf.Colorspace.RGB, True, 8, w, h, w * 4)
                factor = args.size / max(w, h)
                width, height = max(1, round(w * factor)), max(1, round(h * factor))
                image_widget.set_from_pixbuf(pixbuf.scale_simple(width, height,
                    GdkPixbuf.InterpType.BILINEAR))
                overlay.resize(width, height)
                overlay.move(round(x - hx * width / w), round(y - hy * height / h))
                native.empty_input()
                overlay.show()
                native.empty_input()
                overlay.queue_draw()
                phase("mirroring")
                return True
            except Exception as error:
                overlay.hide()
                failed.append(str(error))
                Gtk.main_quit()
                return False

        overlay.connect("realize", realize)
        overlay.realize()
        if failed or not native.ignore_window:
            overlay.destroy()
            raise CaptureError(failed[0] if failed else "cursor visual realization failed")
        for sig in (signal.SIGINT, signal.SIGTERM):
            GLib.unix_signal_add(GLib.PRIORITY_DEFAULT, sig, lambda: (Gtk.main_quit(), False)[1])
        GLib.timeout_add(16, update)
        try:
            Gtk.main()
        finally:
            overlay.destroy()
        if failed:
            raise CaptureError(failed[0])


if __name__ == "__main__":
    main()
