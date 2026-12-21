"""Stage one already selected, independently cleared GPU view for its owner.

Run with dev on the module path. No source discovery, viewer actions, new
network connection, preview registration or publisher control. A private
candidate directory is never itself permission to use its contents.
"""
from contextlib import ExitStack
import fcntl
from hashlib import sha256
import os
from pathlib import Path
import select
import socket
import stat
import subprocess
import sys
import threading
import time

from partyline import terminal
from partyline.world import _commit
from .private_preview import Changes, graph_identity, owner, read
from .scene_blocks import ALIASES, NS, _checked, _withdraw_at, extract, require


def _sound_kit(package, manifest):
    # --audio none bypasses the archive recorder's helper checks. Pin
    # both copies and the staged native reader before passing a socket.
    try:
        from .gpu_audio import SceneAudio
        if not all(hasattr(SceneAudio, name) for name in
                   ("from_recorder", "attach", "cut", "current", "wait_revoked", "revoked", "invalidate")):
            return None
        sources = Path(__file__).parent
        for name in ("record_view.py", "gpu_audio.py", "audio_capture.py"):
            expected = (manifest["launcher"]["sha256"] if name == "record_view.py"
                        else manifest["launcherFiles"][name])
            if not (expected == sha256((sources / name).read_bytes()).hexdigest()
                    == sha256((package / name).read_bytes()).hexdigest()):
                return None
        reader = package / "scene-audio"
        info = reader.lstat()
        if (stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid() and os.access(reader, os.X_OK)
                and sha256(reader.read_bytes()).hexdigest() == manifest["launcherFiles"]["scene-audio"]):
            return SceneAudio
    except (ImportError, KeyError, TypeError, OSError):
        pass
    return None


def _recorder_pair():
    # record_view requires an inherited descriptor outside stdio. Arm
    # sender identification before it can write the first graph packet.
    with ExitStack() as cleanup:
        try:
            camera, recorder = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
            cleanup.callback(camera.close)
            cleanup.callback(recorder.close)
            if recorder.fileno() < 3:
                return None
            camera.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
        except OSError:
            return None
        cleanup.pop_all()
        return camera, recorder


def launch_recorder(package, args, *, env, scene_audio=False):
    """Launch one owner-selected World, West or PvP full-UI recorder.

    args starts at the alias, after record_view.py. The caller retains
    the child, passes sound to stage and invalidates it on every exit,
    including loss during entry. No lookup or adoption of a prior source.
    """
    terminal._directory(package)
    launcher = package / "record_view.py"
    manifest = read(package / "manifest.json")
    require(sha256(launcher.read_bytes()).hexdigest() == manifest["launcher"]["sha256"],
            "changed recorder package")
    require(args[0] in ("World", "West", "PvP") and args[4] == "offscreen"
            and {"--observation-only", "--select-observation", "--full-game-ui"} <= set(args)
            and args.count("--audio") == 1 and args[args.index("--audio")+1] == "none"
            and not any(str(a).startswith(("--scene-audio", "--audio=", "--listen-game-audio")) for a in args),
            "expected a filtered, muted recorder")
    command = [sys.executable, "-B", launcher, *args]
    options = dict(start_new_session=True, env=env, stdin=subprocess.DEVNULL,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    adapter = _sound_kit(package, manifest) if scene_audio else None
    pair = _recorder_pair() if adapter is not None else None
    if pair is None:
        return subprocess.Popen(command, **options), None
    camera, recorder = pair
    fd = recorder.fileno()
    # Only the launcher end crosses exec. Never retry Popen, including
    # when the launcher might already own the take.
    try:
        with recorder:
            child = subprocess.Popen([*command, "--scene-audio", "--scene-audio-fd", str(fd)],
                                     pass_fds=(fd,), **options)
    except BaseException:
        camera.close()
        raise
    try:
        sound = adapter.from_recorder(camera, child.pid)
        if type(sound) is adapter:
            return child, sound
    except Exception:
        pass  # Failed optional attachment must not relaunch or drop video.
    camera.close()
    return child, None


class _CoverageClock:
    """Track when this lane must withdraw. Access under the delivery lock."""

    def __init__(self, first):
        boot = time.clock_gettime_ns(time.CLOCK_BOOTTIME)
        self.offset = time.time_ns() - boot
        self.end = _withdraw_at(first)

    def remaining(self):
        # Like the receiver, count suspend time and never extend a stop on
        # a wall-clock rollback. UTC can also move forward independently.
        now = max(self.offset + time.clock_gettime_ns(time.CLOCK_BOOTTIME), time.time_ns())
        require(now < self.end, "scene coverage lapsed or owner stopped")
        return (self.end - now) / NS

    def advance(self, sample):
        end = _withdraw_at(sample)
        require(end >= self.end, "regressed scene coverage")
        # A late status replacement must not erase a lapse before the
        # independent waiter gets scheduled. Identical samples add no time.
        self.remaining()
        self.end = end


class _Input:
    """A forward-only pinned file. Short reads never turn a live edge into EOF."""

    def __init__(self, stack, path, wait):
        self.path, self.wait = path, wait
        self.size = 0
        owner(path)
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
        self.file = stack.enter_context(os.fdopen(fd, "rb", buffering=0))
        self.check()

    def check(self):
        info = os.fstat(self.file.fileno())
        require(owner(self.path)[:2] == (info.st_dev, info.st_ino)
                and info.st_nlink == 1 and info.st_size >= self.size, "changed input file")
        self.size = info.st_size

    def read(self, size):
        require(size > 0, "invalid demux request")
        while True:
            data = self.file.read(size)
            if data:
                return data
            self.wait()


def _children(stack, status):
    parent = status["launcherPid"]
    ids = {status[key] for key in ("displayPid", "observerPid", "rendererPid", "focusPid")}
    handles = []
    for pid in ids | {parent}:
        fd = os.pidfd_open(pid)
        stack.callback(os.close, fd)
        handles.append(fd)
    children = Path(f"/proc/{parent}/task/{parent}/children")
    require(len(ids) == 4 and ids <= set(map(int, children.read_text().split())),
            "lost original recorder children")
    return handles


class SourceWithdrawn(RuntimeError):
    """The original observer explicitly retired this active generation."""


def _source_event(source_fd, children):
    if source_fd is not None:
        ready, _, _ = select.select([source_fd, *children], [], [], 0)
        if source_fd in ready:
            require(ready == [source_fd], "recorder ended during source loss")
            raise SourceWithdrawn("observer retired")


def stage(directory, receivers, output, *, attest, loss_fd, offer, withdraw, report_gap,
          source_fd=None, sound=None):
    """Follow a single explicit recording from its beginning, privately.

    attest(evidence, status) supplies an independent, nonblocking Coverage
    for those exact inputs after checking filtered identity, visual clearance,
    owner and holds. The owner must signal loss_fd on *any* loss, including
    a stop that is later removed. It remains live throughout blocked I/O.
    offer(block, folder, check, (revoked_fd, arm)) receives only sealed files
    and their mapping. During offer zero the consumer must dup the read end
    and obtain True from arm(invalidate) before granting use. invalidate()
    runs synchronously before EOF and must never wait on offer, check or
    cleanup. Still check before use and invalidate on readability (including
    writer death). withdraw(take, reason) runs after EOF and must
    not wait on offer. No callback is retried. A lapse ends this stage and
    leaves the recorder alone. A fresh stage needs new clearance and drops
    the entire initial prefix before creating a distinct take.

    For statistics attest the exact filtered world_views.View and map_id
    on every Coverage, including west_verified for Dire Maul West. Use the
    same port, body and session as the selected recorder. For isolated PCM
    pass the sound returned by launch_recorder and keep the same map and
    View even when team_stats is False. Renderer loss must also signal via recorder
    status. Missing optional evidence keeps the original picture eligible.
    """
    import av

    with ExitStack() as stack:
        root = directory / "take"
        alias = directory.name
        lane, = [lane for lane, name in ALIASES.items() if name == alias]
        work = root / ("view-" + alias.lower())
        for folder in (directory, root, work, receivers, output):
            require(folder.resolve(strict=True) == folder, "indirect source directory")
            owner(folder, True)
        require(output.name == lane, "wrong destination lane")
        # Serialize only competing writers for this lane or this recording.
        def exclusive(path):
            fd = os.open(path, os.O_DIRECTORY | os.O_NOFOLLOW)
            stack.callback(os.close, fd)
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            return fd

        lock, lane_lock = exclusive(work), exclusive(output)

        status = work / "recording-status.json"
        evidence = directory / "source.json"
        binding = receivers / (lane + ".json")
        stops = {directory / "WITHDRAWN", root / "STOP_RECORDING", work / ".gpu-stop"}
        protected = {directory, root, work, receivers, output, evidence, binding, *stops}
        initial = read(status)
        audio = initial["audio"]
        require(audio["mode"] in ("none", "game"), "unrecognized audio input")
        runtime = graph = None
        if audio["mode"] == "game":
            runtime = Path(audio["runtime"])
            graph = graph_identity(runtime)
            protected.update((runtime, runtime / "pipewire-0", runtime / "pulse", runtime / "pulse/native"))
        watch = Changes(work, protected)
        stack.callback(os.close, watch.fd)
        # Separate wakeups so a synchronous clearance check cannot consume
        # the edge that wakes a blocked Matroska or CSV read.
        progress = Changes(work, set())
        stack.callback(os.close, progress.fd)
        original = read(evidence)
        pin = owner(binding)
        require(original["alias"] == alias and pin[1:] ==
                (original["bindingInode"], original["bindingUpdated"]), "wrong source binding")
        first = attest(original, initial)
        identity = _checked(first)
        require(first.status is initial and first.lane == lane, "wrong viewer")
        children = _children(stack, initial)
        live = [loss_fd, *children]
        if source_fd is not None:
            live.append(source_fd)
        cancel, signal = os.pipe2(os.O_CLOEXEC)
        stack.callback(os.close, cancel)
        stack.callback(os.close, signal)
        # Keep guard independent of input, attestation and delivery. Neither
        # stage lock may be held when calling the receiver on detachment.
        sampling = threading.Lock()
        guard = threading.Lock()
        clock = _CoverageClock(first)
        ended = threading.Event()
        active = None
        start_boundary = initial.get("discardThroughSequence", 0)
        revoked_fd = revoke_writer = invalidator = None
        failures = []
        inputs = None

        def wait():
            readable, _, _ = select.select([cancel, progress.fd], [], [])
            require(cancel not in readable, "recording withdrawn")
            progress.check()

        media = _Input(stack, work / (alias.lower() + "-view-video.mkv"), wait)
        rows = _Input(stack, work / "gpu-readbacks.csv", wait)

        def end_locked(error=None):
            if error is not None:
                failures.append(error)
            if not ended.is_set():
                ended.set()
                os.write(signal, b"x")

        def detach_locked():
            nonlocal active, revoke_writer, invalidator
            if active is None:
                return None
            detached = active, invalidator, revoke_writer
            active = invalidator = revoke_writer = None
            return detached

        def retire(detached, reason):
            # Called outside both locks. Use only the detached writer, even
            # if another take starts while the receiver is invalidating.
            if detached is None:
                return
            take, invalidate, writer = detached
            try:
                try:
                    if invalidate is not None:
                        invalidate()
                finally:
                    os.close(writer)
            except BaseException as exc:
                # Even a discard must now stop the stage. Wake blocked
                # readers before calling out to withdrawal. Never retry.
                with guard:
                    end_locked(exc)
            withdraw(take, reason)

        def revoke(take, reason):
            with guard:
                if active != take:
                    return
                detached = detach_locked()
            try:
                if inputs is not None:
                    inputs.invalidate()
            finally:
                retire(detached, reason)

        def finish(error=None, *, audio_take=None):
            with guard:
                # A renderer notification may race a discard. Do not let
                # a previous adapter detach a subsequent muted take.
                if audio_take is not None and active != audio_take:
                    return
                if ended.is_set() and active is None:
                    return
                if isinstance(error, SourceWithdrawn) and active is None:
                    error = RuntimeError("no active take to withdraw")
                detached = detach_locked()
                end_locked(error)
            try:
                if inputs is not None:
                    inputs.invalidate(close=True)
            except BaseException as exc:
                failures.append(exc)
            try:
                retire(detached, "lost viewer or clearance")
            except BaseException as exc:
                failures.append(exc)

        def sample_source():
            nonlocal start_boundary
            with sampling:
                require(not ended.is_set(), "recording withdrawn")
                _source_event(source_fd, children)
                watch.check()
                require(not any(os.path.lexists(path) for path in stops)
                        and owner(binding) == pin and read(evidence) == original
                        and os.path.samestat(os.fstat(lane_lock), output.lstat())
                        and os.path.samestat(os.fstat(lock), work.lstat()), "lost source or stop")
                media.check()
                rows.check()
                current = read(status)
                require(current["audio"] == audio and (runtime is None or graph_identity(runtime) == graph)
                        and Path(current["video"]["captureHealth"]["output"]) == media.path,
                        "changed graph or recording")
                sample = attest(original, current)
                require(sample.status is current and _checked(sample) == identity, "changed clearance")
                if inputs is not None:
                    inputs.watch(sample)
                watch.check()
                require(not select.select(live, [], [], 0)[0], "lost viewer or owner")
                with guard:
                    require(not ended.is_set(), "recording withdrawn")
                    clock.advance(sample)
                    expired = None
                    boundary = current.get("discardThroughSequence", 0)
                    require(boundary >= start_boundary, "regressed discard")
                    if boundary > start_boundary:
                        start_boundary = boundary
                        if inputs is not None:
                            inputs.invalidate(discard=boundary)
                        expired = detach_locked()
            if expired is not None:
                retire(expired, "no new picture for a receiver block")
                require(not ended.is_set(), "recording withdrawn")
            # Both the status monitor and synchronous checks advance the
            # same take. Never hold the sampling or withdrawal locks while
            # scheduling an optional read.
            if inputs is not None:
                inputs.sample_panel(sample)
            return sample

        def observe():
            try:
                return sample_source()
            except BaseException as exc:
                # A consumer's synchronous check can be first to see loss.
                finish(exc)
                raise

        def watch_clock():
            # No status reads here. A blocked read or offer cannot delay EOF
            # on the per-take pipe. Wake at the last proven limit even when
            # no files change. Only a verified advance can move it later.
            try:
                while True:
                    with guard:
                        if ended.is_set():
                            return
                        remaining = clock.remaining()
                    ready, _, _ = select.select([cancel, *live], [], [], remaining)
                    if cancel in ready:
                        return
                    if source_fd in ready:
                        _source_event(source_fd, children)
                    require(not ready, "lost viewer or owner")
            except BaseException as exc:
                finish(exc)

        def monitor():
            try:
                while True:
                    ready, _, _ = select.select([cancel, watch.fd], [], [])
                    if cancel in ready:
                        return
                    sample_source()
            except BaseException as exc:
                finish(exc)

        def confirmed():
            number = initial["firstCoveredSequence"]
            while True:
                s = observe().status
                if number > s["lastCoveredSequence"]:
                    wait()
                    continue
                # The launcher flushes this prefix before replacing status.
                for _ in range(s["lastCoveredSequence"] - number + 1):
                    line = rows.file.readline()
                    require(line.endswith(b"\n"), "lost confirmed readback")
                    number += 1
                    yield line

        target = None
        folder_fd = None

        def commit(block):
            nonlocal active, start_boundary, target, folder_fd, revoked_fd, revoke_writer
            take = block.take
            current = observe()
            boundary = current.status.get("discardThroughSequence", 0)
            require(block.rows[0][0] > boundary, "retired block")
            if block.sequence == 0:
                with guard:
                    require(active is None and not ended.is_set() and start_boundary == boundary,
                            "delivery already active or retired")
                    clock.remaining()
                    if revoked_fd is not None:
                        os.close(revoked_fd)
                        revoked_fd = None
                    revoked_fd, revoke_writer = os.pipe2(os.O_CLOEXEC)
                    active, start_boundary = take, boundary
                target = output / take
                target.mkdir(mode=0o700)
                if folder_fd is not None:
                    os.close(folder_fd)
                    folder_fd = None
                folder_fd = os.open(target, os.O_DIRECTORY | os.O_NOFOLLOW)

            def check_take():
                with guard:
                    require(active == take and not ended.is_set(), "delivery withdrawn")
                    clock.remaining()

            def check():
                check_take()
                sample = observe()
                s = sample.status
                require(s.get("discardThroughSequence", 0) == boundary
                        and owner(target, True)[:2] == (os.fstat(folder_fd).st_dev, os.fstat(folder_fd).st_ino),
                        "changed delivery")
                proof = None if inputs is None else inputs.check(block, sample)
                check_take()
                return proof

            check()
            stem = f"{block.sequence:06d}"
            _commit(folder_fd, stem + ".mkv", block.media, check)
            _commit(folder_fd, stem + ".json", block.manifest, check)
            check()
            registering = block.sequence == 0

            def arm(invalidate):
                nonlocal invalidator
                with guard:
                    if (not registering or active != take or ended.is_set()
                            or invalidator is not None or not callable(invalidate)):
                        return False
                    clock.remaining()
                    invalidator = invalidate
                    return True

            try:
                offer(block, target, check, (revoked_fd, arm))
            finally:
                # An escaped offer-zero closure cannot arm a later block or
                # a replacement take, even if the pipe number is reused.
                with guard:
                    registering = False
            check()
            if inputs is not None:
                inputs.release()

        if getattr(first, "view", None) is not None or sound is not None:
            from .scene_media import Inputs
            if sound is not None:
                from .gpu_audio import SceneAudio
                require(type(sound) is SceneAudio, "unknown audio adapter")
            inputs = Inputs(first, sound, finish)
        workers = []
        try:
            observe()
            for watch_source in (watch_clock, monitor):
                worker = threading.Thread(target=watch_source)
                worker.start()
                workers.append(worker)
            with av.open(media, "r", format="matroska", options={"protocol_whitelist": "pipe"}) as src:
                extract(src, confirmed(), observe=observe, emit=commit, withdraw=revoke, report_gap=report_gap,
                        inputs=inputs)
        finally:
            finish()
            for worker in workers:
                worker.join()
            if folder_fd is not None:
                os.close(folder_fd)
            if revoked_fd is not None:
                os.close(revoked_fd)
            # The cause is frozen by the first finish() under the guard.
            # Never turn a later observer exit during cleanup into success.
            if len(failures) == 1 and isinstance(failures[0], SourceWithdrawn):
                raise failures[0]
            if failures:
                raise RuntimeError("lost delivery guard") from failures[0]
