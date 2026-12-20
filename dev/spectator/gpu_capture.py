"""Opt-in copied-client GPU capture mechanics; no display or client starts on import."""

from collections import deque
import fcntl
from hashlib import sha256
import json
import math
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tempfile
import time


GPU_FILES = ("d3d9.dll", "libwb_gpu_capture.so", "VkLayer_wb_gpu_capture.json", "wb-scoped-input.exe")
RUNTIME_FILES = ("proton", "files/bin/wine", "files/bin/wineserver",
                 "files/lib/wine/x86_64-unix/winevulkan.so", "files/lib/wine/dxvk/i386-windows/d3d9.dll")
DEVICE = "NVIDIA GeForce RTX 4090"
# ALSA can write its recovery prefix, optional PCM label and diagnostic
# text separately. Only these exact prefixes may share a frame line.
FRAME = re.compile(r"(?:ALSA lib pcm\.c:[0-9]+:\(snd_pcm_recover\) (?:\[error\.pcm\] )?)?"
                   r"WB_GPU_FRAME sequence=(\d+) monotonic_us=(\d+) submit_to_write_ms=([0-9.]+)")
STAGES = ("present_interval", "game", "previous_present", "lock", "pace", "flush", "queue",
          "layer", "fence", "commands")
TIMING = re.compile(r"WB_GPU_TIMING sequence=([0-9]{1,20})" +
                    "".join(rf" {stage}_us=(-1|[0-9]{{1,19}})" for stage in STAGES))
ORIGIN = re.compile(r"WB GPU capture initialized native_bits=64 size=(\d+)x(\d+).*"
                    r"container=matroska.*origin_monotonic_us=(\d+) "
                    r"origin_wall_before_us=(\d+) origin_wall_after_us=(\d+)")
CLOSED = re.compile(r"WB GPU capture complete reason=stop_requested frames=(\d+) output_closed=1")


def validate_video(video, args):
    if not (320 <= video.width <= 4096 and 200 <= video.height <= 4096
            and video.width % 2 == 0 and video.height % 2 == 0):
        raise ValueError("offscreen requires an even viewport between 320x200 and 4096x4096")
    if (video.render_fps, video.background_fps, video.record_fps) != (30, 30, 30):
        raise ValueError("offscreen currently requires --render-fps 30 --background-fps 30 --record-fps 30")
    if video.record_width not in (None, video.width):
        raise ValueError("offscreen records its native viewport; scaling with --record-width is unsupported")
    if args.render_backend != "dxvk":
        raise ValueError("offscreen requires --render-backend dxvk")
    render_device(args)


def render_device(args):
    """The exact Vulkan device name for this stream; the RTX 4090 unless another is named."""
    name = DEVICE if args.render_device is None else args.render_device
    if (not isinstance(name, str) or name != name.strip() or not name.startswith("NVIDIA ")
            or not re.fullmatch(r"[A-Za-z0-9 ._()/+-]{8,128}", name)):
        raise ValueError(f"offscreen requires an exact NVIDIA Vulkan device name such as {DEVICE}")
    return name


def copy_asset(source, destination):
    """Copy/reflink to a distinct read-only inode; never expose a writable original."""
    source = Path(source).resolve(strict=True)
    source_fd = os.open(source, os.O_RDONLY | os.O_CLOEXEC | os.O_NOFOLLOW)
    target_fd = None
    try:
        before = os.fstat(source_fd)
        if not stat.S_ISREG(before.st_mode):
            raise ValueError("copied client asset is not a regular file")
        target_fd = os.open(destination, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC | os.O_NOFOLLOW, 0o600)
        try:
            fcntl.ioctl(target_fd, 0x40049409, source_fd)  # Linux FICLONE.
        except OSError:
            os.ftruncate(target_fd, 0)
            os.lseek(source_fd, 0, os.SEEK_SET)
            with os.fdopen(os.dup(source_fd), "rb") as src, os.fdopen(os.dup(target_fd), "wb") as dst:
                shutil.copyfileobj(src, dst, 8 * 1024 * 1024)
        after, target = os.fstat(source_fd), os.fstat(target_fd)
        if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (after.st_size, after.st_mtime_ns, after.st_ctime_ns):
            raise ValueError("original asset changed while making the private copy")
        if target.st_size != before.st_size or (target.st_dev, target.st_ino) == (before.st_dev, before.st_ino):
            raise ValueError("copied asset is incomplete or aliases the original")
        os.fchmod(target_fd, 0o444)
    finally:
        if target_fd is not None:
            os.close(target_fd)
        os.close(source_fd)


def shared_game_data(template, shared):
    """Make one read-only copy of the client's MPQ assets that every stream links to.

    The copy is built once under an exclusive lock and reused while the prepared
    client's assets keep the same names, sizes and modification times. Streams get
    symbolic links to these 0444 files, so the prepared client itself is never
    exposed and no stream holds its own 17 GB of assets.
    """
    source, shared = (template / "Data").resolve(strict=True), Path(shared)
    shared.mkdir(mode=0o700, parents=True, exist_ok=True)
    if shared.is_symlink() or shared.stat().st_uid != os.getuid():
        raise ValueError("the shared game data directory must be an owned regular directory")
    directories = [(source, Path("."))]
    directories += [(path, Path(path.name)) for path in sorted(source.iterdir())
                    if path.is_dir() and re.fullmatch(r"[a-z]{2}[A-Z]{2}", path.name)]
    wanted = {}
    for original, relative in directories:
        for path in sorted(original.iterdir()):
            if path.is_file() and path.suffix.lower() == ".mpq":
                info = path.stat()
                wanted[(relative / path.name).as_posix()] = [info.st_size, info.st_mtime_ns]
    if not wanted:
        raise ValueError("the prepared client has no MPQ assets to copy")
    marker, data = shared / "complete.json", shared / "Data"
    lock = os.open(shared / ".lock", os.O_RDWR | os.O_CREAT | os.O_CLOEXEC | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            ready = json.loads(marker.read_text()) == {"source": str(source), "assets": wanted}
        except (OSError, ValueError):
            ready = False
        if not ready:
            if marker.exists() or data.exists():
                raise ValueError("the shared game data belongs to different client assets; choose a new directory")
            building = shared / "Data.building"
            if building.exists():
                shutil.rmtree(building)  # Only an interrupted build of this same directory.
            for original, relative in directories:
                (building / relative).mkdir(mode=0o700, parents=True, exist_ok=True)
            for relative in wanted:
                copy_asset(source / relative, building / relative)
            building.rename(data)
            marker.write_text(json.dumps({"source": str(source), "assets": wanted}))
    finally:
        os.close(lock)
    return data, sorted(wanted)


def copy_game_data(template, work, address, shared=None):
    source = template / "Data"
    target = work / "Data"
    target.mkdir()
    if shared is not None:
        data, assets = shared_game_data(template, shared)
        for relative in assets:
            link = target / relative
            link.parent.mkdir(exist_ok=True)
            link.symlink_to(data / relative)
        for directory in {(target / relative).parent for relative in assets} | {target}:
            (directory / "realmlist.wtf").write_text(f'SET realmlist "{address}"\nSET patchlist "{address}"\n')
        (work / "realmlist.wtf").write_text(f'SET realmlist "{address}"\nSET patchlist "{address}"\n')
        return
    directories = [(source, target)]
    directories += [(path, target / path.name) for path in source.iterdir()
                    if path.is_dir() and re.fullmatch(r"[a-z]{2}[A-Z]{2}", path.name)]
    count = 0
    for original, copied in directories:
        copied.mkdir(exist_ok=True)
        for path in original.iterdir():
            if path.is_file() and path.suffix.lower() == ".mpq":
                copy_asset(path, copied / path.name)
                count += 1
        (copied / "realmlist.wtf").write_text(f'SET realmlist "{address}"\nSET patchlist "{address}"\n')
    if count == 0:
        raise ValueError("the prepared client has no MPQ assets to copy")
    (work / "realmlist.wtf").write_text(f'SET realmlist "{address}"\nSET patchlist "{address}"\n')


def verify_runtime(manifest, proton, wineserver):
    expected = manifest.get("gpuRuntimeFiles")
    if not isinstance(expected, dict) or set(expected) != set(RUNTIME_FILES):
        raise ValueError("stage GPU mode with --gpu-build and --gpu-proton before launching")
    root = proton.parent
    for relative, digest in expected.items():
        if sha256((root / relative).read_bytes()).hexdigest() != digest:
            raise ValueError(f"the qualified GPU runtime changed: {relative}")
    if sha256(wineserver.read_bytes()).hexdigest() != expected["files/bin/wineserver"]:
        raise ValueError("the configured wineserver does not match the pinned GPU runtime")
    if (root / "dist").exists() or (root / "user_settings.py").exists():
        raise ValueError("offscreen refuses shared Proton legacy maintenance or custom startup code")
    fixups = root / "steampipe_fixups.json"
    if fixups.exists():
        stamp = root / "files/steampipe_fixups_mtime"
        if not stamp.is_file() or stamp.read_text().strip() != str(fixups.stat().st_mtime):
            raise ValueError("shared Proton fixups are pending; offscreen will not apply them")
    if not (root / "files/share/default_pfx").is_dir():
        raise ValueError("offscreen requires the installed Proton default prefix")


def _installed_prefix(proton):
    runtime = proton.parent.resolve(strict=True)
    source = runtime / "files/share/default_pfx"
    if source.is_symlink() or not source.is_dir():
        raise ValueError("the installed default prefix must be a regular directory")
    return runtime, source


def _copy_installed_prefix(runtime, source, destination):
    """Copy the installed default prefix as private bytes, without its drive mappings."""
    def runtime_file(path):
        try:
            target = path.resolve(strict=True)
        except (OSError, RuntimeError) as error:
            raise ValueError("default prefix has a missing or looping file target") from error
        if not target.is_relative_to(runtime) or not target.is_file():
            raise ValueError("default prefix files must resolve inside the installed runtime")
        return target

    # Installed DLL links leave default_pfx for the adjacent runtime library
    # directories. Validate the closure before copying; their relative links
    # cannot be retained in an unrelated run directory. Drive mappings are made
    # afresh for each stream, so never traverse a template Z: or copy its other mappings.
    for directory, names, files in os.walk(source, followlinks=False):
        if Path(directory) == source:
            names[:] = [name for name in names if name != "dosdevices"]
            files = [name for name in files if name != "dosdevices"]
        if any((Path(directory) / name).is_symlink() for name in names):
            raise ValueError("default prefix directory links are unsupported")
        for name in files:
            runtime_file(Path(directory) / name)

    def copy_file(original, target):
        return shutil.copy2(runtime_file(Path(original)), target)

    shutil.copytree(source, destination, symlinks=False, copy_function=copy_file,
                    ignore=lambda directory, _: ["dosdevices"] if Path(directory) == source else [])
    return str(int(runtime_file(runtime / "files/share/wine/wine.inf").stat().st_mtime))


# Wine writes a stream's registry, drive mappings and user folder (shader cache,
# cookies); a rendering stream was observed to write nothing else in its prefix.
PREFIX_USER_DIRECTORY = "users"


def shared_prefix(proton, shared):
    """Make one read-only copy of the installed prefix that every stream links to.

    Built once under an exclusive lock and reused while the installed runtime and
    its Wine recipe are unchanged; a changed runtime is refused rather than mixed.
    """
    runtime, source = _installed_prefix(proton)
    shared = Path(shared)
    shared.mkdir(mode=0o700, parents=True, exist_ok=True)
    if shared.is_symlink() or shared.stat().st_uid != os.getuid():
        raise ValueError("the shared prefix directory must be an owned regular directory")
    recipe = (runtime / "files/share/wine/wine.inf").stat()
    identity = {"runtime": str(runtime), "wineInf": [recipe.st_size, recipe.st_mtime_ns]}
    marker, prefix = shared / "complete.json", shared / "pfx"
    lock = os.open(shared / ".lock", os.O_RDWR | os.O_CREAT | os.O_CLOEXEC | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            saved = json.loads(marker.read_text())
        except (OSError, ValueError):
            saved = None
        if saved is None or {key: saved.get(key) for key in identity} != identity:
            if marker.exists() or prefix.exists():
                raise ValueError("the shared prefix belongs to a different Proton runtime; choose a new directory")
            building = shared / "pfx.building"
            if building.exists():
                shutil.rmtree(building)  # Only an interrupted build of this same directory.
            timestamp = _copy_installed_prefix(runtime, source, building)
            for directory, _, files in os.walk(building):
                for name in files:
                    os.chmod(Path(directory) / name, 0o444)
            building.rename(prefix)
            saved = {**identity, "updateTimestamp": timestamp}
            marker.write_text(json.dumps(saved))
    finally:
        os.close(lock)
    return prefix, saved["updateTimestamp"]


def prepare_prefix(work, proton, shared=None, *, private_input=False):
    prefix = work / ".proton/pfx"
    if shared is None:
        runtime, source = _installed_prefix(proton)
        update_timestamp = _copy_installed_prefix(runtime, source, prefix)
    else:
        # The stream owns its registry and user folder; the Windows system tree,
        # nearly all of the prefix, is linked from the shared read-only copy.
        common, update_timestamp = shared_prefix(proton, shared)
        prefix.mkdir()
        for item in common.iterdir():
            if item.name == "drive_c":
                (prefix / "drive_c").mkdir()
                for child in item.iterdir():
                    if child.name == PREFIX_USER_DIRECTORY or not child.is_dir():
                        (shutil.copytree if child.is_dir() else shutil.copy2)(child, prefix / "drive_c" / child.name)
                    else:
                        (prefix / "drive_c" / child.name).symlink_to(child, target_is_directory=True)
            elif item.is_dir():
                shutil.copytree(item, prefix / item.name)
            else:
                shutil.copy2(item, prefix / item.name)
        for directory, _, files in os.walk(prefix, followlinks=False):
            for name in files:
                os.chmod(Path(directory) / name, 0o600)
    # Match Proton copy_pfx: prevent Wine from updating this fresh prefix at
    # client startup merely because the installed template stamp is stale.
    (prefix / ".update-timestamp").write_text(update_timestamp)
    drives = prefix / "dosdevices"
    drives.mkdir()
    (drives / "c:").symlink_to("../drive_c", target_is_directory=True)
    (drives / "z:").symlink_to("/", target_is_directory=True)
    if private_input:
        # The filtered recorder uses its own X server for input and focus
        # events only. The D3D shim still takes the image before presentation.
        return
    registry = prefix / "user.reg"
    if registry.is_symlink():
        raise ValueError("the copied default user registry is a symbolic link")
    text = registry.read_text()
    section = r"[Software\\Wine\\Drivers]"
    if section in text:
        start = text.index(section) + len(section)
        end = text.find("\n[", start)
        end = len(text) if end == -1 else end
        block = text[start:end]
        block = re.sub(r'(?m)^"Graphics"=.*\n?', "", block)
        text = text[:start] + block.rstrip() + '\n"Graphics"="null"\n' + text[end:]
    else:
        text += '\n' + section + '\n"Graphics"="null"\n'
    registry.write_text(text)


def copied_profile_is_private(work):
    for name in ("WTF", "Interface"):
        if any(path.is_symlink() for path in (work / name).rglob("*")):
            raise ValueError("offscreen requires private copied UI/profile files, not symbolic links")
    for path in (work / "Interface/AddOns").rglob("*"):
        if path.is_file() and len(("Z:" + str(path).replace("/", "\\")).encode("utf-16-le")) // 2 >= 260:
            raise ValueError("copied addon path reaches the legacy Windows limit; choose a shorter --output-root")


class NativeCadence:
    """Summarize actual frame intervals ending in the last 10 s of source PTS.

    This is the camera H reporting interval. It never gates frame delivery.
    Keep gaps crossing the window boundary, even one longer than the window.
    """
    window_us = 10_000_000

    def __init__(self):
        self.intervals = deque()
        self.max_gap = 0

    def frame(self, sequence, pts, previous):
        if previous is None:
            return
        gap = pts - previous
        self.max_gap = max(self.max_gap, gap)
        while self.intervals and self.intervals[0][1] <= pts - self.window_us:
            self.intervals.popleft()
        self.intervals.append((sequence, pts, gap, {}))

    def timing(self, match):
        # Diagnostic lines can be missing or split across reads. They must
        # never count as frames or attach to a different sequence.
        if self.intervals and int(match[1]) == self.intervals[-1][0]:
            values = self.intervals[-1][3]
            for stage, value in zip(STAGES, match.groups()[1:]):
                if value != "-1":
                    values[stage] = int(value)

    def summary(self, elapsed_us):
        span = min(elapsed_us, self.window_us)
        sample = {"endPtsUs": self.intervals[-1][1], "spanUs": span,
                  "intervals": len(self.intervals), "fps": len(self.intervals) * 1_000_000 / span,
                  "gapMsMax": max(row[2] for row in self.intervals) / 1000}
        totals, counts = {}, {}
        for _, _, _, values in self.intervals:
            for key, value in values.items():
                totals[key] = totals.get(key, 0) + value
                counts[key] = counts.get(key, 0) + 1
        if totals:
            sample["meanUs"] = {key: total / counts[key] for key, total in totals.items()}
            sample["samples"] = counts
        return sample


class GpuCapture:
    def __init__(self, work, package, name, ffmpeg, device=DEVICE, spool=None, shared_prefix=None):
        self.work, self.package, self.ffmpeg, self.device = work, package, ffmpeg, device
        self.shared_prefix = shared_prefix
        # A spool is a transient feed for a live tap, which frees what it has read.
        self.output = (work if spool is None else spool) / (name.lower() + "-view-video.mkv")
        self.log = work / "proton.log"
        self.stop_file = work / ".gpu-stop"
        self.offset, self.partial = 0, ""
        self.origin, self.closed, self.error = None, None, None
        self.count, self.first_pts, self.last_pts = 0, None, None
        self.copy_sum, self.copy_max = 0.0, 0.0
        self.recent = deque(maxlen=240)
        self.cadence = NativeCadence()

    def stage(self, proton, *, private_input=False):
        layer = self.work / ".gpu"
        layer.mkdir()
        for name in GPU_FILES:
            target = self.work / name if name in ("d3d9.dll", "wb-scoped-input.exe") else layer / name
            shutil.copyfile(self.package / "gpu" / name, target)
        copy_asset(proton.parent / "files/lib/wine/dxvk/i386-windows/d3d9.dll", self.work / "wb-dxvk-d3d9.dll")
        prepare_prefix(self.work, proton, self.shared_prefix, private_input=private_input)
        copied_profile_is_private(self.work)

    def renderer_environment(self, env, video):
        result = env.copy()
        result.update(PROTON_USE_WOW64="1", DXVK_NO_VR="1", WINEDEBUG="-all",
                      WINEDLLOVERRIDES="winemenubuilder.exe=d;wineopenxr=d;d3d9=n",
                      DXVK_FILTER_DEVICE_NAME=self.device, WB_GPU_CAPTURE_DEVICE=self.device,
                      DXVK_LOG_PATH=str(self.work), DXVK_LOG_LEVEL="info",
                      DXVK_CONFIG="dxvk.enableDebugUtils = True; d3d9.enumerateByDisplays = False", DXVK_DEBUG="markers",
                      VK_LAYER_PATH=str(self.work / ".gpu"), VK_INSTANCE_LAYERS="VK_LAYER_WB_gpu_capture",
                      WB_GPU_CAPTURE_OUTPUT=str(self.output), WB_GPU_CAPTURE_FORMAT="matroska",
                      WB_GPU_CAPTURE_MODE="unlimited", WB_GPU_CAPTURE_STOP_FILE=str(self.stop_file),
                      WB_OFFSCREEN_WIDTH=str(video.width), WB_OFFSCREEN_HEIGHT=str(video.height))
        result.pop("WB_GPU_CAPTURE_FRAME_LIMIT", None)
        # The caller's environment is filtered; pass the optional encoder
        # bitrate (bits per second) through to the capture layer.
        if os.environ.get("WB_GPU_CAPTURE_BITRATE"):
            result["WB_GPU_CAPTURE_BITRATE"] = os.environ["WB_GPU_CAPTURE_BITRATE"]
        return result

    def poll(self, on_frame=None):
        if self.log.exists():
            with self.log.open() as stream:
                stream.seek(self.offset)
                text = self.partial + stream.read()
                self.offset = stream.tell()
            lines = text.split("\n")
            self.partial = lines.pop()
            for line in lines:
                if "WB GPU frame error" in line or "WB GPU device error" in line:
                    self.error = line
                if match := ORIGIN.search(line):
                    width, height, mono, before, after = map(int, match.groups())
                    if self.origin is not None or before > after:
                        self.error = "invalid or replaced GPU capture origin"
                    self.origin = {"width": width, "height": height, "originMonotonicUs": mono,
                                   "originWallBeforeUs": before, "originWallAfterUs": after}
                if match := FRAME.fullmatch(line):
                    try:
                        sequence, pts, latency = int(match[1]), int(match[2]), float(match[3])
                    except ValueError:
                        self.error = "invalid GPU frame number"
                        continue
                    if (not math.isfinite(latency) or latency < 0 or sequence != self.count + 1
                            or self.last_pts is not None and pts <= self.last_pts):
                        self.error = "nonconsecutive GPU frame or timestamp"
                        continue
                    self.count = sequence
                    self.first_pts = pts if self.first_pts is None else self.first_pts
                    self.cadence.frame(sequence, pts, self.last_pts)
                    self.last_pts = pts
                    self.copy_sum += latency
                    self.copy_max = max(self.copy_max, latency)
                    self.recent.append((sequence, pts))
                    if on_frame is not None:
                        on_frame(sequence, pts)
                if match := TIMING.fullmatch(line):
                    self.cadence.timing(match)
                if match := CLOSED.search(line):
                    self.closed = {"frames": int(match[1]), "outputClosed": True, "reason": "stop_requested"}
        return self.health()

    def health(self):
        result = {"frames": self.count, "output": str(self.output), "unlimited": True,
                  "rawCpuPixelTransfer": False, "presentationSurface": False}
        if self.count > 1:
            elapsed = (self.last_pts - self.first_pts) / 1_000_000
            result.update(elapsedFrameSeconds=elapsed, effectiveFps=(self.count - 1) / elapsed,
                          nativeGapMsMax=self.cadence.max_gap / 1000,
                          nativeRolling=self.cadence.summary(self.last_pts - self.first_pts),
                          submitToWriteMsMean=self.copy_sum / self.count, submitToWriteMsMax=self.copy_max)
        if self.origin is not None and self.last_pts is not None:
            result["lastFrameAgeSeconds"] = (time.monotonic_ns() // 1000 - self.origin["originMonotonicUs"] - self.last_pts) / 1_000_000
        if self.error:
            result["error"] = self.error
        return result

    def checkpoint(self, earliest_monotonic_ns, env, decode_seconds=5):
        self.poll()
        if self.error:
            raise RuntimeError(self.error)
        if self.origin is None:
            return None
        target = earliest_monotonic_ns // 1000 - self.origin["originMonotonicUs"]
        frame = next(((sequence, pts) for sequence, pts in self.recent if pts >= target), None)
        if frame is None:
            return None
        with tempfile.TemporaryDirectory(prefix="gpu-checkpoint-", dir=self.work) as directory:
            image = Path(directory) / "frame.jpg"
            command = [self.ffmpeg, "-n", "-v", "error", "-nostdin", "-hwaccel", "none", "-i", str(self.output),
                       "-an", "-vf", f"select=eq(n\\,{frame[0] - 1})", "-frames:v", "1", str(image)]
            process = subprocess.run(command, env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=decode_seconds)
            if process.returncode or not image.is_file() or image.stat().st_size == 0:
                return None
            checkpoint = self.work / "framing-checkpoint.jpg"
            image.replace(checkpoint)
        return {"file": str(checkpoint), "sequence": frame[0], "ptsUs": frame[1],
                "source": "GPU encoded file; software-decoded checkpoint only"}

    def finish(self, renderer, timeout=10, canceled_before_capture=False):
        self.poll()
        if self.error:
            return {"error": self.error}
        if self.closed:
            if self.closed["frames"] != self.count:
                return {"error": "GPU closed-frame count does not match its frame ledger"}
            return self.closed
        if renderer.poll() is not None:
            return {"error": "renderer exited before cooperative GPU finalization", "returncode": renderer.returncode}
        descriptor = os.open(self.stop_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        os.close(descriptor)
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            self.poll()
            if self.error:
                return {"error": self.error}
            if self.closed:
                if self.closed["frames"] != self.count:
                    return {"error": "GPU closed-frame count does not match its frame ledger"}
                return self.closed
            if renderer.poll() is not None:
                return {"error": "renderer exited before the checked GPU close marker", "returncode": renderer.returncode}
            time.sleep(.1)
        if canceled_before_capture and self.origin is None and not self.output.exists():
            return {"action": "canceled_before_capture", "frames": 0, "outputClosed": False}
        return {"error": "GPU close marker unavailable; preserved output may be partial", "frames": self.count}


def synthetic_input(work, proton, env, spawn, forget, wait_for, logfile, check_stop):
    def log():
        return logfile.read_text(errors="replace")

    wait_for(lambda: "WB_GPU_FRAME sequence=30 " in (work / "proton.log").read_text(errors="replace"),
             30, "offscreen renderer did not produce initial GPU frames", logfile)
    image = "Z:" + str(work / "Wow.exe").replace("/", "\\")
    helper = work / "wb-scoped-input.exe"

    def run(action, target=None, secret=None):
        argv = [proton, "runinprefix", helper, action]
        argv += [image] if target is None else [str(target["win32Pid"]), image, target["hwnd"]]
        with tempfile.TemporaryFile(mode="w+b", dir=work) as stream:
            if secret is not None:
                os.fchmod(stream.fileno(), 0o600)
                stream.write(secret)
                stream.flush()
                stream.seek(0)
            process = spawn("input_" + action, argv, "input-" + action + ".log", env,
                            stdin=stream if secret is not None else subprocess.DEVNULL)
            process.communicate(timeout=20)
        if process.returncode:
            raise RuntimeError(f"offscreen synthetic {action} input was refused; see its local log")
        forget("input_" + action, process)
        rows = [json.loads(line) for line in (work / ("input-" + action + ".log")).read_text().splitlines()
                if line.startswith("{")]
        selected = [row for row in rows if row.get("phase") == "target_verified" and row.get("action") == action]
        if len(selected) != 1 or target is not None and any(selected[0].get(key) != target.get(key)
                                                         for key in ("win32Pid", "hwnd", "width", "height")):
            raise RuntimeError("offscreen synthetic input target changed")
        if action != "inspect" and not any(row.get("phase") == "messages_delivered" for row in rows):
            raise RuntimeError("offscreen synthetic input did not complete")
        return selected[0]

    target = run("inspect")
    match = re.search(r"Account OBSERVER, one-run password ([0-9A-F]{16})", log())
    if match is None:
        raise RuntimeError("the local observer did not supply a one-run synthetic login")
    secret = bytearray(match[1], "ascii")
    try:
        run("login", target, bytes(secret))
    finally:
        for i in range(len(secret)):
            secret[i] = 0
        match = None
    wait_for(lambda: "SMSG_CHAR_ENUM" in log(), 20, "synthetic character selection did not load", logfile)
    check_stop(logfile)
    run("enter-world", target)
    # Transient, successfully exited helpers are no longer active recording roles.
    return target
