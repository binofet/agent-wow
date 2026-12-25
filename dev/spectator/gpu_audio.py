"""Timestamped isolated game audio for the recorder-owned GPU capture path."""

from dataclasses import dataclass, replace
from hashlib import sha256
from threading import Event, Lock, Thread
from collections import deque
import socket
import struct
import select
from fractions import Fraction
import json
import os
from pathlib import Path
import signal
import subprocess

try:
    from .audio_capture import GameAudio, SINK, OutputQuantum, _pair, scene_pcm
except ImportError:  # The staged recorder keeps its helpers beside the launcher.
    from audio_capture import GameAudio, SINK, OutputQuantum, _pair, scene_pcm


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


@dataclass(frozen=True, repr=False, eq=False)
class _Cut:
    binding: tuple
    sequence: int
    rows: tuple
    pcm: bytes
    digest: str


def _binding(sample, take, origin):
    # Reuse the owner's filtered, post-entry, focus and freshness checks.
    from .scene_blocks import _checked, require

    pin = _checked(sample)
    maps = {"WORLD": (0, 1, 530, 571), "INSTANCE": (429,), "PVP": (489, 529, 30)}
    require(type(sample.map_id) is int and sample.map_id in maps[sample.lane]
            and sample.view is not None
            and (sample.lane != "INSTANCE" or sample.west_verified is True)
            and (sample.lane != "PVP" or type(sample.bridge_pid) is int and sample.bridge_pid > 0),
            "missing confirmed view or map")
    status = sample.status
    evidence = status["sceneAudio"]
    epoch = evidence["epoch"]
    boundary = status.get("discardThroughSequence", 0)
    require(evidence["state"] == "isolated" and type(epoch) is str and len(epoch) == 32
            and type(take) is str and len(take) == 32 and type(origin) is int and origin > 0,
            "no audio binding")
    return pin, sample.map_id, epoch, boundary, evidence.get("helperPid"), take, origin


def _interval(sample, take, sequence, origin, rows):
    from .scene_blocks import require

    binding = _binding(sample, take, origin)
    status = sample.status
    boundary = binding[3]
    require(type(sequence) is int and sequence >= 0 and type(rows) is tuple and len(rows) == 60,
            "invalid audio interval")
    start = origin + 2 * sequence
    ns = start * 1_000_000_000
    end = ns + 2_000_000_000
    require(status["firstFrameUtcBoundsNs"][1] <= ns and end <= sample.through_ns
            and end <= status["lastFrameUtcBoundsNs"][0]
            and (sample.until == "owner-stop" or start + 2 <= sample.until), "uncovered audio")
    previous = None
    for i, row in enumerate(rows):
        number, pts, low, high, slot = row
        require(type(row) is tuple and all(type(x) is int for x in row)
                and boundary < number <= status["lastCoveredSequence"]
                and number >= status["firstCoveredSequence"] and pts >= 0 and slot >= 0
                and 0 < low <= high <= ns + i * 1_000_000_000 // 30
                and (previous is None or previous == row or
                     (number > previous[0] and pts > previous[1] and high > previous[3])),
                "unbound display row")
        previous = row
    require(previous[3] >= ns, "no new picture in audio interval")
    return binding


@dataclass(frozen=True, repr=False)
class _Buffered:
    sequence: int
    pcm: bytes
    digest: str


class _RendererBuffer:
    """One trusted game-only stream per take. Never constructed from status.

    The renderer producer must independently verify the full _binding tuple,
    including the active filtered view, before publishing each interval.
    It must signal loss directly on any change, clear its native queue and
    propagate lost to recorder status even after delivery released its cut.
    No Pulse monitor or file provides this evidence. No stock producer.
    """

    def __init__(self, stream, source_pin):
        self._stream = stream
        self.source_pin = source_pin
        self.binding = None
        self._attached = Event()
        self._lost = Event()
        self.reason = None  # The first check that ended this sound, for the camera's log.
        self.lock = Lock()
        self.pending = self.last = None
        self.waiting = deque()  # Finished blocks behind pending, when the camera is late.
        self._next = 0
        self._offset = None
        self.consumer = None

    @property
    def revoked(self):
        return self._lost.is_set()

    def invalidate(self, consumer=None, reason=None):
        # Neither packet reads nor validation ever hold this lock.
        with self.lock:
            if consumer is not None and self.consumer is not None and self.consumer is not consumer:
                return
            if not self._lost.is_set():
                self.reason = reason
            self.pending = self.last = None
            self.waiting.clear()
            self._lost.set()
            self._attached.set()

    def wait_binding(self):
        """Producer worker only. Recheck this request against live ownership."""
        self._attached.wait()
        with self.lock:
            return None if self.revoked else self.binding

    def publish(self, stream, binding, sequence, packets):
        """Producer thread only. Never wait for the consumer or overwrite PCM."""
        if self._lost.is_set():
            return False
        try:
            if (stream is self._stream and stream is not None and type(binding[1]) is int
                    and type(binding[-1]) is int and binding == self.binding
                    and type(sequence) is int and sequence >= 0):
                start = (binding[-1] + 2 * sequence) * 48_000
                cut = scene_pcm(packets, stream, start, self._offset)
                if cut is not None:
                    pcm, offset = cut
                    block = _Buffered(sequence, pcm, sha256(pcm).hexdigest())
                    with self.lock:
                        # A concurrent or reentrant producer may have finished
                        # the previous interval during packet iteration.
                        if (not self._lost.is_set() and len(self.waiting) < 3 and sequence == self._next
                                and (self._offset is None or self._offset == offset)):
                            self._offset = offset
                            if self.pending is None:
                                self.pending = block
                            else:
                                self.waiting.append(block)
                            self._next += 1
                            return True
        except Exception:
            pass
        self.invalidate(reason="uncovered output")
        return False


def _cell(pair):
    """The exact UTC bounds of one 48 kHz position."""
    ns = (pair * 1_000_000_000 + 47_999) // 48_000
    return ns, ns


class _NativeReader:
    """One inherited recorder channel. No filesystem or device discovery.

    The graph counts samples exactly, but its timer drops a fraction of a
    nanosecond every cycle, so its clock slips one sample against UTC about
    every 22 minutes. The first clear packet ties the count to UTC. Later
    packets are placed by the count, and their clock only has to agree
    within CLOCK_NS. Output missed for up to GAP samples becomes silence.
    """
    header = struct.Struct("=6Q")
    cred = struct.Struct("3i")
    CLOCK_NS = 10_000_000
    GAP = 48_000

    def __init__(self, sock, launcher, buf):
        if (sock.family != socket.AF_UNIX or sock.type != socket.SOCK_SEQPACKET
                or type(launcher) is not int or launcher <= 1):
            raise ValueError("invalid recorder channel")
        sock.getpeername()
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
        self.sock, self.launcher, self.buf = sock, launcher, buf
        self.peer = None
        self.history = deque()
        self.previous = None
        self.offset = None  # UTC sample position less graph position.

    def receive(self):
        data, control, flags, _ = self.sock.recvmsg(
            self.header.size + 384000, socket.CMSG_SPACE(self.cred.size))
        if len(data) == 4:
            raise ValueError(f"the sound helper stopped at line {int.from_bytes(data, 'little')}")
        if flags or len(control) != 1 or len(data) <= self.header.size:
            raise ValueError("lost graph channel")
        level, kind, raw = control[0]
        if level != socket.SOL_SOCKET or kind != socket.SCM_CREDENTIALS:
            raise ValueError("missing source identity")
        pid, uid, _ = self.cred.unpack(raw)
        tick, low, high, count, launcher, renderer = self.header.unpack_from(data)
        if (pid <= 1 or uid != os.getuid() or launcher != self.launcher or renderer <= 1
                or len(data) != self.header.size + 4 * count or low > high):
            raise ValueError("changed graph peer")
        peer = launcher, renderer, pid
        if self.peer is not None and self.peer != peer:
            raise ValueError("changed audio writer")
        self.peer = peer
        duration, rem = divmod(count * 1_000_000_000, 48_000)
        return OutputQuantum(self.buf._stream, (tick, tick + count), (low, high),
                             (low + duration, high + duration + bool(rem)),
                             data[self.header.size:], tick + count)

    def watch(self):
        # EOF is independent of buffered audio and picture reads.
        try:
            poll = select.poll()
            poll.register(self.sock, select.POLLHUP | select.POLLERR | select.POLLRDHUP)
            if not self.buf.revoked:
                poll.poll()
        except (OSError, ValueError):
            pass
        finally:
            # The packet reader may hold the helper's own last word. Give it a moment.
            self.buf._lost.wait(0.5)
            self.buf.invalidate(reason="the recorder closed its sound channel")

    def consume(self, packet):
        first, last = packet.graph
        if self.offset is None:
            left = _pair(packet.start_ns)
            if left is None:
                return  # Too near a sample boundary to place. The next one may be clear.
            self.offset = left - first
        left, right = first + self.offset, last + self.offset
        start, end = _cell(left), _cell(right)
        low, high = packet.start_ns
        if low > start[1] + self.CLOCK_NS or high < start[0] - self.CLOCK_NS:
            raise ValueError("moved graph clock")
        history = self.history
        if self.previous is not None and self.previous != first:
            missed = first - self.previous
            if not 0 < missed <= self.GAP:
                raise ValueError("lost output interval")
            history.append(OutputQuantum(packet.stream, (self.previous, first),
                                         _cell(left - missed), start, bytes(4 * missed), first))
        self.previous = last
        history.append(replace(packet, start_ns=start, end_ns=end))
        binding = self.buf.binding
        if binding is None:
            # Retain one candidate interval before the camera knows slot zero.
            while history and _pair(history[0].end_ns) <= right - 96000:
                history.popleft()
            return
        sequence = self.buf._next
        start = (binding[-1] + 2 * sequence) * 48000
        while history and _pair(history[0].end_ns) <= start:
            history.popleft()
        if right >= start + 96000:
            if not self.buf.publish(self.buf._stream, binding, sequence, history):
                raise ValueError("uncovered output")
            while history and _pair(history[0].end_ns) <= start + 96000:
                history.popleft()

    def run(self):
        reason = None
        try:
            while not self.buf.revoked:
                self.consume(self.receive())
        except (OSError, ValueError, struct.error) as error:
            # This reader's own fixed phrases, or only the kind of a system error.
            reason = str(error) if type(error) is ValueError else type(error).__name__
        finally:
            self.buf.invalidate(reason=reason)
            self.history.clear()
            self.sock.close()


class SceneAudio:
    """One camera, one take. Stock construction always returns explicit mute."""

    def __init__(self, *, renderer=None):
        self._buffer = renderer if type(renderer) is _RendererBuffer else None
        self._token = object()
        self._native = None

    @classmethod
    def from_recorder(cls, sock, launcher_pid):
        """Take ownership immediately after spawning the pinned recorder."""
        buf = _RendererBuffer(object(), None)
        sound = cls(renderer=buf)
        try:
            reader = _NativeReader(sock, launcher_pid, buf)
            sound._native = reader
            Thread(target=reader.watch, daemon=True, name="scene audio loss").start()
            Thread(target=reader.run, daemon=True, name="scene audio output").start()
            return sound
        except (OSError, ValueError, RuntimeError):
            sound.invalidate()
            sock.close()
            return cls()

    def attach(self, sample, take, origin):
        """Claim an independently supplied stream once at take start.

        Call with fresh Coverage when sequence zero begins. A recording
        path or a status document cannot supply a renderer. False means
        continue with silent video. Never discover a source from disk.
        """
        buf = self._buffer
        if buf is None:
            return False
        try:
            binding = _binding(sample, take, origin)
            if self._native is None:
                matches = binding[:-2] == buf.source_pin
            else:
                status = sample.status
                matches = self._native.peer == (status["launcherPid"], status["rendererPid"],
                                                 status["sceneAudio"]["helperPid"])
            with buf.lock:
                if buf.consumer is not None or buf.revoked:
                    return False
                if matches:
                    buf.binding = binding
                    buf.consumer = self._token
                    buf._attached.set()
                    return True
        except Exception:
            pass
        self.invalidate()
        return False

    def wait_revoked(self):
        """Dedicated watcher only. Never call in delivery or withdrawal.

        Returns False immediately without an attachment. True means the
        take ended or lost its source, even if loss preceded this wait.
        The camera checks the same take is still admitted before retiring
        it. Always invalidate on teardown to release the watcher.
        """
        buf = self._buffer
        if buf is None or buf.consumer is not self._token:
            return False
        return buf._lost.wait()

    @property
    def reason(self):
        """Which check ended the sound, or None when it was simply released."""
        return None if self._buffer is None else self._buffer.reason

    @property
    def revoked(self):
        """Loss signal for the independent watcher, even after release."""
        return self._buffer is not None and self._buffer.revoked

    def invalidate(self):
        buf = self._buffer
        if buf is not None:
            buf.invalidate(self._token)
            if self._native is not None:
                try:
                    self._native.sock.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass

    def cut(self, sample, take, sequence, origin, rows):
        buf = self._buffer
        if buf is None or buf.consumer is not self._token or buf.revoked:
            return None
        try:
            binding = _interval(sample, take, sequence, origin, rows)
            if binding == buf.binding:
                with buf.lock:
                    block = buf.pending
                    if block is not None and block.sequence == sequence and not buf.revoked:
                        buf.pending = buf.waiting.popleft() if buf.waiting else None
                        buf.last = _Cut(binding, sequence, rows, block.pcm, block.digest)
                        return buf.last
        except Exception:
            pass
        self.invalidate()
        return None

    def current(self, result, sample, take, sequence, origin, rows):
        buf = self._buffer
        if buf is None or buf.consumer is not self._token or buf.revoked:
            return False
        try:
            binding = _interval(sample, take, sequence, origin, rows)
            if (type(result) is _Cut and binding == result.binding
                    and sequence == result.sequence and rows == result.rows):
                with buf.lock:
                    if result is buf.last and not buf.revoked:
                        return True
        except Exception:
            pass
        self.invalidate()
        return False
