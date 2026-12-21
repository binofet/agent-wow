"""A recorder-owned PipeWire graph, with no physical source or sink."""

from dataclasses import dataclass
import json
import select
import socket
import struct
import os
import shutil
import subprocess
import tempfile
from threading import Thread
from pathlib import Path


SINK = "wb_game"
FFPROBE = os.environ.get("WB_FFPROBE", "ffprobe")
CONFIG = """
context.properties = {
    module.portal = false
    module.reserve-device = false
}
context.objects = [
    { factory = adapter
      args = {
          factory.name = support.null-audio-sink
          node.name = wb_game
          node.description = "Warcraft Buddy isolated game audio"
          media.class = Audio/Sink
          audio.position = [ FL FR ]
          monitor.channel-volumes = true
      }
    }
]
"""


class GameAudio:
    def __init__(self, env):
        # Unix sockets need a short name even when the recording path is long.
        self.root = Path(tempfile.mkdtemp(prefix="wb-game-audio-"))
        self.plumbing = env.copy()
        for key in ("PIPEWIRE_CONFIG_DIR", "PIPEWIRE_CONFIG_PREFIX", "PIPEWIRE_CONFIG_NAME",
                    "WIREPLUMBER_CONFIG_DIR", "WIREPLUMBER_DATA_DIR", "DBUS_SESSION_BUS_ADDRESS"):
            self.plumbing.pop(key, None)
        self.pulse = self.root / "pulse" / "native"
        self.plumbing.update(
            XDG_RUNTIME_DIR=str(self.root), XDG_CONFIG_HOME=str(self.root / "config"),
            XDG_STATE_HOME=str(self.root / "state"),
            PIPEWIRE_RUNTIME_DIR=str(self.root), PIPEWIRE_CORE="pipewire-0",
            PIPEWIRE_REMOTE="pipewire-0", PULSE_RUNTIME_PATH=str(self.pulse.parent),
            PULSE_SERVER=f"unix:{self.pulse}",
        )
        self.roles = ("audio_graph", "audio_policy", "audio_pulse", "audio_monitor", "audio_listen_monitor", "audio_playback")

    def start(self, spawn, wait_for):
        conf = self.root / "config/pipewire/pipewire.conf.d"
        conf.mkdir(mode=0o700, parents=True)
        (conf / "90-warcraft-buddy.conf").write_text(CONFIG)
        pulse_conf = self.root / "config/pipewire/pipewire-pulse.conf.d"
        pulse_conf.mkdir(mode=0o700, parents=True)
        (pulse_conf / "90-warcraft-buddy.conf").write_text("""
pulse.properties = {
    server.address = [ "unix:native" ]
    pulse.cmd.always-sink = false
}
""")
        self.pulse.parent.mkdir(mode=0o700)
        spawn("audio_graph", ["pipewire"], "audio-graph.log", self.plumbing)
        wait_for(lambda: (self.root / "pipewire-0").is_socket(), 5, "private PipeWire graph did not start")
        spawn("audio_policy", ["wireplumber", "--profile=policy"], "audio-policy.log", self.plumbing)
        spawn("audio_pulse", ["pipewire-pulse"], "audio-pulse.log", self.plumbing)
        wait_for(self.pulse.is_socket, 5, "private game audio socket did not start")
        graph = subprocess.run(["pw-dump"], env=self.plumbing, capture_output=True, text=True,
                               check=True, timeout=5)
        devices = []
        for obj in json.loads(graph.stdout):
            if obj.get("type") != "PipeWire:Interface:Node":
                continue
            props = obj.get("info", {}).get("props", {})
            media_class = props.get("media.class", "")
            if media_class.startswith(("Audio/Sink", "Audio/Source")):
                devices.append((props.get("node.name"), media_class))
        if devices != [(SINK, "Audio/Sink")]:
            raise RuntimeError("private PipeWire graph does not contain exactly its dedicated game sink")

    def renderer_environment(self, env):
        result = env.copy()
        result.pop("PULSE_COOKIE", None)
        result.update(SDL_AUDIODRIVER="pulseaudio", PULSE_SERVER=f"unix:{self.pulse}",
                      PULSE_SINK=SINK, PULSE_SOURCE=f"{SINK}.monitor",
                      PIPEWIRE_RUNTIME_DIR=str(self.root), PIPEWIRE_REMOTE="pipewire-0")
        return result

    def scene_environment(self, env, children):
        """Private playback only. Never use the null sink monitor as input."""
        if any(children[role].poll() is not None for role in
               ("audio_graph", "audio_policy", "audio_pulse")) or not self.pulse.is_socket():
            raise RuntimeError("private playback graph lost")
        result = self.renderer_environment(env)
        # The copy cannot fall back to an ALSA hardware default. No input
        # device is provisioned. Disable Pulse autospawn on server loss.
        client = self.root / "client.conf"
        client.write_text("autospawn = no\n")
        result.update(PULSE_CLIENTCONFIG=str(client), PULSE_SOURCE="wb_no_input",
                      PULSE_RUNTIME_PATH=str(self.pulse.parent), ALSA_CONFIG_PATH=os.devnull)
        return result

    def output_source(self, graph_socket, graph_process, sink_serial):
        """Configure an inactive source on the owned server connection.

        Caller retains the socket through source teardown. The independently
        watched route must still verify renderer -> sink -> reader links and
        close each graph cycle. Property readback alone is never admission.
        """
        if (graph_socket.family != socket.AF_UNIX or graph_process.poll() is not None
                or graph_socket.getpeername() != str(self.root / "pipewire-0")
                or type(sink_serial) is not int or not 0 < sink_serial < 2**64 - 1):
            raise ValueError("unbound output target")
        peer = graph_socket.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("iII"))
        pid, uid, _ = struct.unpack("iII", peer)
        if pid != graph_process.pid or uid != os.getuid() or graph_process.poll() is not None:
            raise ValueError("wrong private graph peer")
        from gi.repository import Gst

        source = Gst.ElementFactory.make("pipewiresrc")
        props = Gst.Structure.new_empty("properties")
        for key in ("stream.capture.sink", "node.dont-fallback", "node.dont-move", "node.dont-reconnect"):
            props.set_value(key, True)
        settings = {"fd": graph_socket.fileno(), "target-object": str(sink_serial),
                    "do-timestamp": False, "provide-clock": True, "keepalive-time": 0,
                    "resend-last": False, "on-disconnect": 2}
        if settings["fd"] < 0:
            raise ValueError("closed private graph")
        source.set_property("stream-properties", props)
        for key, value in settings.items():
            source.set_property(key, value)
            if source.get_property(key) != value:
                raise ValueError("unavailable private output control")
        return source

    def check_scene_writer(self, spawn, renderer):
        """Subscribe before the initial graph snapshot, fail on any change.

        A graph diagnostic alone never grants sound. Even a matching PID
        cannot establish a graph clock fence for the final output sample.
        """
        self.writer_snapshot = False
        self.roles += ("scene_graph_check",)
        proc = spawn("scene_graph_check", ["pw-dump", "--monitor", "--no-colors"],
                     "scene-graph-check.log", self.plumbing, stdout_pipe=True)

        def inspect():
            try:
                with proc.stdout as pipe:
                    # pw-dump emits a top-level JSON array for each batch.
                    # Retain only the initial snapshot. Any further event,
                    # including a transient second link, retires this epoch.
                    snapshot = bytearray()
                    while True:
                        chunk = pipe.read1()
                        if not chunk:
                            return
                        snapshot.extend(chunk)
                        if b"\n]" in snapshot:
                            break
                    objects = json.loads(snapshot)
                    if not _scene_writer(objects, renderer):
                        return
                    del objects, snapshot
                    with os.fdopen(os.pidfd_open(renderer.pid), "rb", buffering=0) as pid:
                        if renderer.poll() is not None:
                            return
                        self.writer_snapshot = True
                        select.select([pipe, pid], [], [])
            except (OSError, KeyError, ValueError, TypeError, AttributeError, IndexError):
                pass
            finally:
                self.writer_snapshot = False

        Thread(target=inspect, name="private playback identity", daemon=True).start()

    def monitor(self, spawn, role="audio_monitor"):
        properties = ('{"stream.capture.sink":true,"node.dont-fallback":true,'
                      '"node.dont-move":true,"node.dont-reconnect":true}')
        process = spawn(role,
                        ["pw-record", "--raw", "--target", SINK, "--properties", properties,
                         "--rate", "48000", "--channels", "2", "--channel-map", "stereo",
                         "--format", "s16", "-"],
                        role.replace("_", "-") + ".log", self.plumbing, stdout_pipe=True)
        return process.stdout

    def listen(self, spawn, caller_env):
        # The playback client connects to the caller's graph. Its only input
        # is the copied game's isolated monitor, also used by the recorder.
        with self.monitor(spawn, "audio_listen_monitor") as monitor:
            spawn("audio_playback", ["pw-play", "--raw", "--rate", "48000", "--channels", "2",
                                     "--channel-map", "stereo", "--format", "s16", "-"],
                  "audio-playback.log", caller_env, stdin=monitor)

    def release(self, children):
        if any(children[role].poll() is None for role in self.roles if role in children):
            return {"action": "kept_owned_audio_runtime", "error": "an owned audio process is still running"}
        try:
            shutil.rmtree(self.root)
        except OSError as error:
            return {"action": "remove_owned_audio_runtime", "error": str(error)}
        return {"action": "remove_owned_audio_runtime"}


def inspect_audio_track(segment):
    try:
        result = subprocess.run(
            [FFPROBE, "-v", "error", "-select_streams", "a:0", "-count_packets", "-show_entries",
             "stream=codec_name,sample_rate,channels,nb_read_packets", "-of", "json", segment],
            check=True, capture_output=True, text=True, timeout=5,
        )
        streams = json.loads(result.stdout)["streams"]
        if streams:
            stream = streams[0]
            packets = int(stream.get("nb_read_packets", "0"))
            if (stream.get("codec_name"), stream.get("sample_rate"), stream.get("channels")) == ("aac", "48000", 2) and packets > 0:
                return {"trackReady": True, "packets": packets}
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError):
        pass
    return {"trackReady": False}


def _scene_writer(objects, renderer):
    """Reject additional devices, streams and any proxy-only PID."""
    if renderer.poll() is not None:
        return False
    nodes = {o["id"]: o["info"]["props"] for o in objects
             if o["type"] == "PipeWire:Interface:Node"}
    clients = {o["id"]: o["info"]["props"] for o in objects
               if o["type"] == "PipeWire:Interface:Client"}
    sink, = [n for n, p in nodes.items() if p.get("media.class", "").startswith("Audio/")]
    source, = [n for n, p in nodes.items() if p.get("media.class", "").startswith("Stream/")]
    if (nodes[sink].get("node.name") != SINK or nodes[sink]["media.class"] != "Audio/Sink"
            or nodes[source]["media.class"] != "Stream/Output/Audio"):
        return False
    links = [o["info"] for o in objects if o["type"] == "PipeWire:Interface:Link"]
    if not links or any(link["state"] != "active" or link["output-node-id"] != source
                        or link["input-node-id"] != sink for link in links):
        return False
    peer = clients[int(nodes[source]["client.id"])]
    pid = int(peer["pipewire.sec.pid"])
    if pid != int(nodes[source]["application.process.id"]) or int(peer["pipewire.sec.uid"]) != os.getuid():
        return False
    # Follow only the reported peer's ancestry to the owned live launcher.
    seen = set()
    while pid != renderer.pid:
        if pid <= 1 or pid in seen:
            return False
        seen.add(pid)
        stat = Path(f"/proc/{pid}/stat").read_text()
        pid = int(stat.rsplit(")", 1)[1].split()[1])
    return renderer.poll() is None


@dataclass(frozen=True, repr=False)
class OutputQuantum:
    """A rendered stereo interval, including any silence on the device.

    Graph positions are measured in 48 kHz pairs. The independent graph
    observer must confirm the same route through the exclusive endpoint.
    Bounds are UTC presentation times, never read or callback times.
    """
    stream: object
    graph: tuple
    start_ns: tuple
    end_ns: tuple
    pcm: bytes
    closed_through: int


def output_sample(sample, stream, graph, pts_ns, utc_offset, closed_through):
    """Read an unconverted pipewiresrc sample on the producer worker.

    graph and pts_ns must come from an independent observation of the
    same graph cycle, with a bracketed graph-clock to UTC conversion.
    A GstBuffer offset may be a header sequence number, not a pair count.
    A monitor notification is not evidence of closure through a cycle.
    """
    from gi.repository import Gst

    caps = sample.get_caps()
    buf = sample.get_buffer()
    if not caps or not caps.is_fixed() or caps.get_size() != 1 or buf is None:
        raise ValueError("missing audio format")
    fmt = caps.get_structure(0)
    if (fmt.get_name() != "audio/x-raw" or fmt.get_string("format") != "S16LE"
            or fmt.get_string("layout") != "interleaved"
            or fmt.get_int("rate") != (True, 48000) or fmt.get_int("channels") != (True, 2)):
        raise ValueError("unexpected audio format")
    flags = Gst.BufferFlags
    if buf.get_flags() & (flags.DISCONT | flags.GAP | flags.CORRUPTED | flags.RESYNC
                          | flags.DECODE_ONLY | flags.HEADER):
        raise ValueError("invalid output buffer")
    a, b = graph
    size = buf.get_size()
    if (type(pts_ns) is not int or not 0 < pts_ns < Gst.CLOCK_TIME_NONE
            or buf.pts != pts_ns or size == 0 or size != (b - a) * 4
            or buf.duration != (b - a) * 1_000_000_000 // 48_000
            or closed_through < b):
        raise ValueError("unconfirmed output clock")
    low, high = utc_offset
    # The plugin truncates duration to integer ns. Carry its full
    # fractional remainder into the upper bound at the exclusive end.
    end = pts_ns + buf.duration
    remainder = int((b - a) * 1_000_000_000 % 48_000 != 0)
    return OutputQuantum(stream, graph, (pts_ns + low, pts_ns + high),
                         (end + low, end + high + remainder),
                         buf.extract_dup(0, size), closed_through)


def _pair(bounds):
    # Label each sample by the UTC cell containing its presentation.
    # The first sample on or after a whole second starts the block.
    # Reject uncertainty that crosses a cell boundary.
    low, high = bounds
    if type(low) is not int or type(high) is not int or not 0 < low <= high:
        return None
    first = low * 48_000 // 1_000_000_000
    return first if first == high * 48_000 // 1_000_000_000 else None


def scene_pcm(packets, source, start, offset=None):
    """Return an exact cut and its retained graph offset or mute.

    Only an authenticated producer may supply quanta. Device silence is
    valid within a block, but no missing output may be synthesized.
    """
    end = start + 96_000
    cursor = start
    data = bytearray()
    for packet in packets:
        if (type(packet) is not OutputQuantum or packet.stream is not source or source is None
                or type(packet.pcm) is not bytes or any(type(pair) is not tuple or len(pair) != 2
                    for pair in (packet.graph, packet.start_ns, packet.end_ns))):
            return None
        left, right = _pair(packet.start_ns), _pair(packet.end_ns)
        if (left is None or right is None or not left <= cursor < right
                or (cursor != start and left != cursor) or len(packet.pcm) != 4 * (right - left)):
            return None
        a, b = packet.graph
        if (type(a) is not int or type(b) is not int or a < 0 or b - a != right - left
                or type(packet.closed_through) is not int or packet.closed_through < b):
            return None
        measured = a - left
        if offset is not None and offset != measured:
            return None
        offset = measured
        data.extend(packet.pcm[4 * (cursor - left):4 * (min(right, end) - left)])
        cursor = min(right, end)
        if cursor == end:
            return (bytes(data), offset) if any(data) else None
    return None
