"""Timestamped isolated game audio for the recorder-owned GPU capture path."""

from fractions import Fraction
import json
import os
from pathlib import Path
import signal
import subprocess

try:
    from .audio_capture import GameAudio, SINK
except ImportError:  # The staged recorder keeps its helpers beside the launcher.
    from audio_capture import GameAudio, SINK


def capture_argv(ffmpeg, socket, output):
    # Pulse supplies latency-adjusted realtime PTS. Replacing them with generic
    # wallclock input timestamps would discard that adjustment.
    return [str(ffmpeg), "-n", "-nostdin", "-hide_banner", "-loglevel", "+level+warning",
            "-copyts", "-f", "pulse", "-server", f"unix:{socket}", "-sample_rate", "48000",
            "-channels", "2", "-wallclock", "1", "-i", f"{SINK}.monitor", "-map", "0:a:0",
            "-c:a", "pcm_s16le", "-avoid_negative_ts", "disabled", "-flush_packets", "1",
            "-cluster_time_limit", "250", "-f", "matroska", str(output)]


def parse_audio_probe(value):
    streams, packets = value.get("streams", []), value.get("packets", [])
    if len(streams) != 1 or len(packets) < 2:
        return {"trackReady": False, "audibleSoundQualified": False}
    stream = streams[0]
    if (stream.get("codec_name"), stream.get("sample_rate"), stream.get("channels")) != (
            "pcm_s16le", "48000", 2):
        raise ValueError("audio probe does not describe the dedicated 48kHz stereo PCM track")
    try:
        base = Fraction(stream["time_base"])
    except ZeroDivisionError as error:
        raise ValueError("audio capture time base is invalid") from error
    if base <= 0:
        raise ValueError("audio capture time base must be positive")
    timestamps = [Fraction(int(packet["pts"])) * base * 1_000_000 for packet in packets]
    if any(right <= left for left, right in zip(timestamps, timestamps[1:])):
        raise ValueError("audio capture packet timestamps did not advance")
    return {"trackReady": True, "audibleSoundQualified": False, "codec": "pcm_s16le",
            "sampleRate": 48000, "channels": 2, "packetsInspected": len(packets),
            "firstPtsUs": str(timestamps[0]), "lastInspectedPtsUs": str(timestamps[-1]),
            "timeBase": str(base), "clock": "Pulse latency-adjusted realtime"}


def _microseconds(value):
    if isinstance(value, (float, bool)):
        raise ValueError("capture clocks must be exact microsecond samples")
    result = Fraction(value)
    if result.denominator != 1:
        raise ValueError("capture clocks must be exact microsecond samples")
    return result


def _seconds(value_us):
    value = _microseconds(value_us)
    whole, fraction = divmod(abs(value.numerator), 1_000_000)
    return ("-" if value < 0 else "") + f"{whole}.{fraction:06d}"


def mux_plan(video, audio, output, *, gpu_origin_monotonic_us, gpu_wall_before_us,
             gpu_wall_after_us, audio_first_pts_us, ffmpeg="ffmpeg"):
    """Propose one common origin without changing either track's internal gaps.

    Video PTS are elapsed monotonic time; Pulse PTS are absolute realtime. The
    capture's realtime bracket bridges them with explicit uncertainty. The caller
    owns the mux process and must retain ending clock samples to assess stability.
    """
    paths = [Path(path) for path in (video, audio, output)]
    if not all(path.is_absolute() for path in paths) or len(set(paths)) != 3:
        raise ValueError("distinct absolute owned media paths are required")
    mono, before, after, first_audio = map(_microseconds, (
        gpu_origin_monotonic_us, gpu_wall_before_us, gpu_wall_after_us, audio_first_pts_us))
    if min(mono, before, after, first_audio) < 0 or after < before:
        raise ValueError("invalid origin samples or backwards realtime bracket")
    video_wall = (before + after) // 2
    master_wall = min(video_wall, first_audio)
    uncertainty = max(video_wall - before, after - video_wall)
    argv = [str(ffmpeg), "-n", "-nostdin", "-hide_banner", "-loglevel", "+level+warning",
            "-copyts", "-itsoffset", _seconds(video_wall - master_wall), "-i", str(paths[0]),
            "-itsoffset", _seconds(-master_wall), "-i", str(paths[1]),
            "-map", "0:v:0", "-map", "1:a:0", "-c:v", "copy", "-c:a", "aac",
            "-b:a", "160k", "-ar", "48000", "-ac", "2",
            "-avoid_negative_ts", "disabled", "-f", "matroska", str(paths[2])]
    return {"argv": argv, "clockMapping": {
        "gpuOriginMonotonicUs": str(mono), "gpuWallBeforeUs": str(before),
        "gpuWallAfterUs": str(after), "gpuOriginWallMidpointUs": str(video_wall),
        "audioFirstPtsUs": str(first_audio), "masterOriginWallUs": str(master_wall),
        "masterOriginMonotonicEstimateUs": str(mono + master_wall - video_wall),
        "videoInputOffsetUs": str(video_wall - master_wall), "audioInputOffsetUs": str(-master_wall),
        "originUncertaintyUs": str(uncertainty), "clockStabilityQualified": False,
        "policy": "constant midpoint bridge; retain start/end clock samples and check drift/jumps",
        "limitations": "AAC priming and native sound/render latency require measured final-file verification",
    }}


class TimestampedGameAudio(GameAudio):
    """Use the existing recorder's spawn/wait/stop callbacks and private graph."""

    def __init__(self, work, env, ffmpeg, ffprobe, library_path=None):
        self.work = Path(work)
        if (not self.work.is_absolute() or self.work.is_symlink() or not self.work.is_dir()
                or self.work.stat().st_uid != os.getuid()):
            raise ValueError("an existing owned run directory is required")
        super().__init__(env)
        self.ffmpeg, self.ffprobe = str(ffmpeg), str(ffprobe)
        self.output = self.work / "game-audio-wallclock.mka"
        self.capture_env = self.plumbing.copy()
        if library_path is not None:
            self.capture_env["LD_LIBRARY_PATH"] = str(library_path)
        self.encoder = None
        self.terminal = None
        self.graph_ready = False

    def start(self, spawn, wait_for):
        super().start(spawn, wait_for)
        self.graph_ready = True

    def start_capture(self, spawn):
        if not self.graph_ready or self.encoder is not None or self.output.exists() or self.output.is_symlink():
            raise RuntimeError("audio capture requires a ready private graph and fresh output")
        self.encoder = spawn("audio_encoder", capture_argv(self.ffmpeg, self.pulse, self.output),
                             "audio-encoder.log", self.capture_env)
        return self.encoder

    def inspect(self):
        if not self.output.is_file() or self.output.is_symlink():
            return {"trackReady": False, "audibleSoundQualified": False}
        argv = [self.ffprobe, "-v", "error", "-select_streams", "a:0", "-read_intervals", "%+#8",
                "-show_packets", "-show_streams", "-show_entries",
                "stream=codec_name,sample_rate,channels,time_base:packet=pts", "-of", "json", str(self.output)]
        try:
            result = subprocess.run(argv, env=self.capture_env, stdin=subprocess.DEVNULL,
                                    capture_output=True, text=True, timeout=5)
            if result.returncode:
                return {"trackReady": False, "audibleSoundQualified": False,
                        "probeReturncode": result.returncode}
            return parse_audio_probe(json.loads(result.stdout))
        except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError) as error:
            return {"trackReady": False, "audibleSoundQualified": False, "error": str(error)}

    def finish_capture(self, stop_child):
        """Flush only the encoder; the caller retains graph cleanup ownership."""
        if self.terminal is not None:
            return self.terminal
        if self.encoder is None:
            self.terminal = {"failed": True, "reason": "audio capture was not started", "outcomes": {}}
            return self.terminal
        already_exited = self.encoder.poll() is not None
        flush = dict(stop_child(self.encoder, signal.SIGINT, 10))
        outcomes = {"audio_encoder_flush": flush}
        failed = already_exited or flush.get("returncode") not in (0, 255) or "error" in flush
        if self.encoder.poll() is None:
            failed = True
            outcomes["audio_encoder_flush"]["error"] = "audio encoder is still running"
        else:
            outcomes["audio_track"] = self.inspect()
            failed |= not outcomes["audio_track"]["trackReady"]
            try:
                lines = (self.work / "audio-encoder.log").read_text(errors="replace").splitlines()
                latency_warning = any("pa_stream_get_latency() failed" in line for line in lines)
                outcomes["audio_timing"] = {"latencyQueryWarningObserved": latency_warning,
                                            "timestampClockQualified": False}
                failed |= latency_warning
                if any("[error]" in line or "[fatal]" in line for line in lines):
                    failed = True
                    outcomes["audio_encoder_log"] = {"error": "FFmpeg reported an error"}
            except OSError as error:
                failed = True
                outcomes["audio_encoder_log"] = {"error": str(error)}
        self.terminal = {"failed": bool(failed), "outcomes": outcomes,
                         "audibleSoundQualified": False, "synchronizationQualified": False}
        return self.terminal
