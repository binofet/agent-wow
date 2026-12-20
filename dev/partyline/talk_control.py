"""Local, keyless GNOME control. Only a portal hold can open the AirPods."""
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
from partyline import talk
from partyline.worker import secure_process

import gi
gi.require_version("Gtk", "3.0")
gi.require_version("Gst", "1.0")
from gi.repository import Gio, GLib, Gst, Gtk

APP = "com.goobwerx.PartyLine"
PORTAL = "org.freedesktop.portal.Desktop"
DESKTOP = "/org/freedesktop/portal/desktop"
SHORTCUTS = "org.freedesktop.portal.GlobalShortcuts"
SAVER = "org.gnome.ScreenSaver"
SAVER_PATH = "/org/gnome/ScreenSaver"
MIC = "Pimp daddy’s AirPods Max"
KEY = "commentary"
V = GLib.Variant


def headset(graph):
    # Metadata only. The BlueZ loopback can exist even in playback-only mode.
    cards = []
    sources = []
    for obj in graph:
        info = obj.get("info") or {}
        p = info.get("props") or {}
        if (obj["type"] == "PipeWire:Interface:Device" and p.get("device.api") == "bluez5"
                and p.get("api.bluez5.connection") == "connected"
                and p.get("device.description") == MIC and p.get("device.vendor.id") == "bluetooth:004c"
                and p.get("device.product.id") == "0x200a"):
            cards.append((obj["id"], p["device.string"], info["params"]["Profile"]))
        if (obj["type"] == "PipeWire:Interface:Node" and p.get("media.class") == "Audio/Source"
                and p.get("node.description") == MIC):
            sources.append(p)
    (card, address, profiles), = cards
    profile, = profiles
    source, = sources
    if (profile["name"] != "headset-head-unit" or "msbc" not in profile["description"].lower()
            or source["device.id"] != card or source["node.name"] != "bluez_input." + address
            or type(source["object.serial"]) is not int or source["object.serial"] <= 0):
        raise ValueError
    return source["node.name"], address, source["object.serial"]


class Panel:
    def __init__(self, channel, key):
        self.channel, self.key = channel, key
        self.failed = False
        self.checking = None
        self.pipe = self.session = self.binding = self.target = self.pending = None
        self.channel.setblocking(False)
        GLib.io_add_watch(channel.fileno(), GLib.IO_HUP | GLib.IO_ERR | GLib.IO_IN, self.lost)
        self.window = Gtk.Window(title="Party Line  ·  Commentary")
        self.window.connect("destroy", self.exit)
        self.window.set_keep_above(True)
        column = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=10, margin=18)
        self.window.add(column)
        self.state, self.note = Gtk.Label(), Gtk.Label()
        self.note.set_max_width_chars(45)
        self.note.set_line_wrap(True)
        self.note.set_justify(Gtk.Justification.CENTER)
        self.button = Gtk.Button()
        self.button.connect("clicked", self.click)
        for widget in (self.state, Gtk.Label(label=MIC), self.note, self.button):
            column.add(widget)
        self.muted("GNOME may ask to bind the shortcut. Headset mode (mSBC) can lower "
                   "playback quality. No automatic mode change.", "Set up shortcut")
        self.window.show_all()
        # Register a fresh connection before any portal calls. GTK has its own.
        flags = Gio.DBusConnectionFlags
        self.bus = Gio.DBusConnection.new_for_address_sync(
            os.environ["DBUS_SESSION_BUS_ADDRESS"], flags.AUTHENTICATION_CLIENT | flags.MESSAGE_BUS_CONNECTION,
            None, None)
        self.bus.connect("closed", self.exit)
        self.bus.call_sync(PORTAL, DESKTOP, "org.freedesktop.host.portal.Registry",
                           "Register", V("(sa{sv})", (APP, {})), None, 0, -1, None)
        self.watch(self.bus, PORTAL, "org.freedesktop.portal.Request", "Response", None, self.response)
        self.watch(self.bus, PORTAL, SHORTCUTS, None, DESKTOP, self.shortcut)
        self.watch(self.bus, PORTAL, "org.freedesktop.portal.Session", "Closed", None, self.closed)
        self.watch(self.bus, SAVER, SAVER, "ActiveChanged", SAVER_PATH, self.locked)
        self.watch(self.bus, "org.freedesktop.DBus", "org.freedesktop.DBus", "NameOwnerChanged",
                   "/org/freedesktop/DBus", self.owner)
        self.system = Gio.bus_get_sync(Gio.BusType.SYSTEM)
        self.system.connect("closed", self.exit)
        self.watch(self.system, "org.freedesktop.login1", "org.freedesktop.login1.Manager",
                   "PrepareForSleep", "/org/freedesktop/login1", self.locked)
        self.watch(self.system, "org.bluez", "org.freedesktop.DBus.Properties",
                   "PropertiesChanged", None, self.bluetooth)
        self.watch(self.system, "org.freedesktop.DBus", "org.freedesktop.DBus", "NameOwnerChanged",
                   "/org/freedesktop/DBus", self.owner)

    def watch(self, bus, sender, interface, name, path, callback):
        def dispatch(connection, owner, obj, iface, signal, args, *_):
            try:
                callback(obj, signal, args.unpack())
            except Exception:
                self.exit()
        bus.signal_subscribe(sender, interface, name, path, None, 0, dispatch)

    def exit(self, *_):
        self.channel.close()
        os._exit(0)  # Tear down the in-process capture even on desktop loss.

    def lost(self, fd, condition):
        if condition & (GLib.IO_HUP | GLib.IO_ERR):
            self.exit()
        try:
            code = self.channel.recv(2)
            if code == b"F":
                self.failed = True
                self.disarm("Mixer unavailable. Mic off.")
            elif code == b"R":
                self.failed = False
                self.disarm("Mixer restored. Arm again when ready.")
                self.send(b"R")
            elif code == b"!":
                self.disarm("Control lost. Check the headset and arm again.")
            else:
                self.exit()
        except Exception:
            self.exit()
        return True

    def send(self, msg):
        try:
            if self.channel.send(msg) != len(msg):
                self.exit()
        except OSError:
            self.exit()  # Includes backpressure. Never leave a release queued.

    def muted(self, note, label):
        if self.checking is not None:
            self.checking.force_exit()
            self.checking = None
        pipe, self.pipe = self.pipe, None
        if pipe is not None:
            self.send(b"-")
            pipe.get_bus().remove_signal_watch()
            pipe.get_bus().disconnect(self.bus_handler)
            pipe.get_by_name("out").disconnect(self.sink_handler)
            pipe.set_state(Gst.State.NULL)
        self.state.set_markup('<span size="x-large"><b>MIC MUTED</b></span>')
        self.note.set_text(note)
        self.button.set_label(label)
        self.button.set_sensitive(self.pending is None and not self.failed)

    def disarm(self, note):
        self.target = None
        self.muted(note, "Arm " + self.binding if self.binding else "Set up shortcut")

    def request(self, method):
        token = "talk" + uuid.uuid4().hex
        options = {"handle_token": V("s", token)}
        if method == "CreateSession":
            options["session_handle_token"] = V("s", token)
            args = V("(a{sv})", (options,))
        else:
            spec = {"description": V("s", "Hold to speak on Party Line"),
                    "preferred_trigger": V("s", self.key)}
            args = V("(oa(sa{sv})sa{sv})", (self.session, [(KEY, spec)], "", options))
        self.button.set_sensitive(False)
        result = self.bus.call_sync(PORTAL, DESKTOP, SHORTCUTS, method, args, None, 0, -1, None)
        self.pending = result.unpack()[0]

    def click(self, *_):
        if self.failed:
            return
        if self.target:
            self.disarm("Disarmed. A new press will be required.")
            return
        if not self.binding:
            try:
                self.request("CreateSession")
            except Exception:
                self.disarm("GNOME shortcut service unavailable.")
            return
        try:
            active, = self.bus.call_sync(SAVER, SAVER_PATH, SAVER, "GetActive",
                                         None, None, 0, -1, None).unpack()
            if active:
                raise ValueError
            self.target = headset(json.loads(subprocess.check_output(["/usr/bin/pw-dump"])))
        except Exception:
            self.disarm("Select Headset Head Unit (mSBC) in Sound, then arm again. "
                        "This can reduce headphone playback quality.")
            return
        self.ready()

    def ready(self):
        self.muted(f"Hold {self.binding} to speak on the show. Release to mute.", "Disarm")

    def response(self, obj, signal, args):
        if obj != self.pending:
            return
        self.pending = None
        code, result = args
        if code:
            self.unbind("Shortcut not granted.")
        elif not self.session:
            self.session = result["session_handle"]
            self.request("BindShortcuts")
        else:
            self.bound(result.get("shortcuts", []))

    def bound(self, shortcuts):
        matches = [row.get("trigger_description") for name, row in shortcuts if name == KEY]
        self.binding = matches[0] if len(matches) == 1 and matches[0] else None
        if not self.binding:
            self.unbind("Choose a shortcut in GNOME Keyboard settings, then set up again.")
        else:
            self.disarm(f"GNOME assigned {self.binding}. Select Headset Head Unit (mSBC) "
                        "in Sound before arming. This can reduce playback quality.")

    def unbind(self, note):
        session, self.session = self.session, None
        self.binding = self.pending = None
        self.disarm(note)
        if session:
            self.bus.call(PORTAL, session, "org.freedesktop.portal.Session", "Close",
                          None, None, 0, -1, None, None)

    def owner(self, obj, signal, args):
        if args[1] and args[0] in (PORTAL, "org.freedesktop.impl.portal.desktop.gnome",
                                   "org.bluez", "org.freedesktop.login1", SAVER):
            self.exit()

    def locked(self, obj, signal, args):
        if args[0]:
            self.disarm("Desktop locked or suspended. Arm again after returning.")

    def closed(self, obj, signal, args):
        if obj == self.session:
            self.session = self.pending = self.binding = None
            self.disarm("Shortcut session closed.")

    def bluetooth(self, obj, signal, args):
        if (self.target and obj.endswith("/dev_" + self.target[1].replace(":", "_"))
                and args[0] == "org.bluez.Device1"
                and (args[1].get("Connected") is False or "Connected" in args[2])):
            self.disarm("AirPods disconnected.")

    def shortcut(self, obj, signal, args):
        if args[0] != self.session:
            return
        if signal == "ShortcutsChanged":
            self.bound(args[1])
        elif args[1] == KEY and self.target:
            if signal == "Deactivated":
                self.ready()
            elif signal == "Activated" and self.pipe is None and self.checking is None:
                # The card, profile or PipeWire server could have changed
                # since arming. Never block delivery of the release signal.
                flags = Gio.SubprocessFlags
                self.checking = Gio.Subprocess.new(["/usr/bin/pw-dump"], flags.STDOUT_PIPE | flags.STDERR_SILENCE)
                self.checking.communicate_async(None, None, self.checked)

    def checked(self, process, result, *_):
        if process is not self.checking:
            return
        self.checking = None
        try:
            ok, graph, _ = process.communicate_finish(result)
            if not ok or not process.get_successful() or headset(json.loads(graph.get_data())) != self.target:
                raise ValueError
        except Exception:
            self.disarm("AirPods input changed. Check Sound and arm again.")
            return
        try:
            self.start()
        except Exception:
            self.exit()

    def start(self):
        # Never target the default device. WirePlumber must destroy this stream
        # if the exact BlueZ node disappears. Target its device-specific name,
        # since a restarted PipeWire server can recycle numeric serials.
        pipe = Gst.parse_launch(
            'pipewiresrc name=mic ! audioconvert ! audioresample ! '
            'audio/x-raw,format=S16LE,rate=48000,channels=1 ! '
            'appsink name=out max-buffers=1 drop=true sync=false emit-signals=true')
        source = pipe.get_by_name("mic")
        source.set_property("target-object", self.target[0])
        props = Gst.Structure.new_empty("props")
        for option in ("node.dont-fallback", "node.dont-reconnect", "node.dont-move"):
            props.set_value(option, True)
        props.set_value("node.follow-default-target", False)
        props.set_value("node.latency", "1024/48000")  # One program AAC frame.
        source.set_property("stream-properties", props)
        sink = pipe.get_by_name("out")
        self.sink_handler = sink.connect("new-sample", self.sample, pipe)
        bus = pipe.get_bus()
        bus.add_signal_watch()
        self.bus_handler = bus.connect("message", self.message, pipe)
        self.pipe = pipe
        self.send(b"+")
        self.state.set_markup('<span size="x-large" foreground="#e34444"><b>MIC HELD</b></span>')
        if pipe.set_state(Gst.State.PLAYING) == Gst.StateChangeReturn.FAILURE:
            self.disarm("AirPods input unavailable.")

    def message(self, bus, msg, pipe):
        if pipe is self.pipe and msg.type in (Gst.MessageType.ERROR, Gst.MessageType.EOS):
            self.disarm("AirPods input lost. Check Sound and arm again.")

    def sample(self, sink, pipe):
        # Streaming threads cannot authorize speech. Dispatch through the same
        # main context as release, session closure, lock and disarm.
        GLib.idle_add(self.forward, sink, pipe, talk.now())
        return Gst.FlowReturn.OK

    def forward(self, sink, pipe, stamp):
        if self.pipe is not pipe:
            return False
        try:
            sample = sink.emit("try-pull-sample", 0)
            if sample is not None and talk.now() - stamp < talk.TICK_NS:
                buf = sample.get_buffer()
                size = buf.get_size()
                if size:
                    self.send(talk.STAMP.pack(stamp) + buf.extract_dup(0, size)[-talk.SPAN:])
        except Exception:
            self.disarm("AirPods input unavailable.")
        return False


if __name__ == "__main__":
    secure_process()
    GLib.set_application_name("Party Line Commentary")
    Gst.init(None)
    panel = Panel(socket.socket(fileno=int(sys.argv[1])), sys.argv[2])
    Gtk.main()
