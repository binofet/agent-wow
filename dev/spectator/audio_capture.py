"""A recorder-owned PipeWire graph, with no physical source or sink."""

from dataclasses import dataclass
import json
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

    def check_scene_writer(self, spawn, renderer):
        """One private post-entry diagnostic. Never an audio grant.

        A Pulse proxy may be the only peer the core can authenticate. In
        that case the renderer is unproven, even with an application PID.
        Never block a frame read on the graph or report graph contents.
        """
        self.writer_snapshot = False
        self.roles += ("scene_graph_check",)
        proc = spawn("scene_graph_check", ["pw-dump"], "scene-graph-check.log",
                     self.plumbing, stdout_pipe=True)

        def inspect():
            try:
                with proc.stdout as pipe:
                    objects = json.load(pipe)
                if proc.wait() == 0:
                    self.writer_snapshot = _scene_writer(objects, renderer)
            except (OSError, KeyError, ValueError, TypeError, AttributeError, IndexError):
                pass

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
class WriterQuantum:
    """Private pre-padding measurements for one 48 kHz stereo quantum.

    The producer pins a fresh stream object per peer, route and take.
    Writer indices count actual pairs consumed from that peer. Graph
    indices count requested pairs. UTC bounds bracket the presentation
    of each endpoint, never the time a record callback ran.
    """
    stream: object
    writer: tuple
    graph: tuple
    start_ns: tuple
    end_ns: tuple
    pcm: bytes


def _pair(bounds):
    # Exactly one grid point must be possible. Integer arithmetic avoids
    # rounding epoch nanoseconds or inventing a fractional sample offset.
    low, high = bounds
    if type(low) is not int or type(high) is not int or not 0 < low <= high:
        return None
    first = (low * 48_000 + 999_999_999) // 1_000_000_000
    return first if first == high * 48_000 // 1_000_000_000 else None


def scene_pcm(packets, source, start, offsets=None):
    """Return an exact cut and its retained writer/graph offsets or mute.

    Only an authenticated producer may supply quanta. Pulse record indices
    cannot substitute for writer counters, even on a targeted monitor.
    """
    end = start + 96_000
    cursor = start
    data = bytearray()
    for packet in packets:
        if (type(packet) is not WriterQuantum or packet.stream is not source or source is None
                or type(packet.pcm) is not bytes or any(type(pair) is not tuple or len(pair) != 2
                    for pair in (packet.writer, packet.graph, packet.start_ns, packet.end_ns))):
            return None
        left, right = _pair(packet.start_ns), _pair(packet.end_ns)
        if (left is None or right is None or not left <= cursor < right
                or (cursor != start and left != cursor) or len(packet.pcm) != 4 * (right - left)):
            return None
        if any(type(a) is not int or type(b) is not int or a < 0 or b - a != right - left
               for a, b in (packet.writer, packet.graph)):
            return None
        measured = packet.writer[0] - left, packet.graph[0] - left
        if offsets is not None and offsets != measured:
            return None
        offsets = measured
        data.extend(packet.pcm[4 * (cursor - left):4 * (min(right, end) - left)])
        cursor = min(right, end)
        if cursor == end:
            return (bytes(data), offsets) if any(data) else None
    return None
