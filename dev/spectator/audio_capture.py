"""A recorder-owned PipeWire graph, with no physical source or sink."""

import json
import os
import shutil
import subprocess
import tempfile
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


def scene_pcm(packets, source, start):
    """Slice trusted renderer packets on the UTC 48 kHz grid, or return mute.

    Each packet carries a pinned stream identity, first pair index, exclusive
    end index and raw interleaved s16le. Both endpoints must be measured on
    that grid. Never infer a missing endpoint from byte count or arrival time.
    This checks continuity, not provenance. GameAudio.monitor is a sink mix
    without timestamps and must never be used as the packet provider.
    """
    end = start + 96_000
    cursor = start
    data = bytearray()
    for identity, left, right, raw in packets:
        if (identity is not source or source is None or type(left) is not int or type(right) is not int
                or type(raw) is not bytes or len(raw) != 4 * (right - left)
                or not left <= cursor < right or (cursor != start and left != cursor)):
            return None
        data.extend(raw[4 * (cursor - left):4 * (min(right, end) - left)])
        cursor = min(right, end)
        if cursor == end:
            break
    if cursor == end and any(data):
        return bytes(data)
    return None
