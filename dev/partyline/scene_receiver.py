"""Accept only the explicit, revocable offers of one filtered scene writer.

The source owner supplies one SceneReceiver to one scene_delivery.stage call.
Offer and context exit run on its commit thread. The fourth offer argument
is (revocation read end, arm). The stage calls the armed invalidator before
closing the writer. Withdrawal can re-enter from the owner's clearance check.
"""
from contextlib import ExitStack
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import select
import stat
import subprocess
import sys
import threading
import time

from . import cli, mux, pvp, release, terminal, warsong
from .mux import require


# cli.stamp rejects any control larger than 4096 bytes, even at mode 0600.
# Nothing writes the control contents again after the hidden rename.
_RETIRED_SIZE = 4096 + 1


class _Control(warsong._Handoff):
    """Arm revocation while the ordinary single-writer pin is still hidden."""
    def __init__(self, folder, lane, revoked, stop):
        super().__init__(folder, cli.CONTROLS[lane])
        require(self.previous is None)
        self.revoked, self.stop = revoked, stop
        self.child = self.listener = self.recheck = None
        self.poll = select.poll()
        self.poll.register(revoked, select.POLLIN)
        self._latch = threading.Lock()
        self._armed = self._invalid_version = None
        self.invalidated = False

    def invalidate(self):
        """Before EOF, make even a suspended final chmod unable to grant.

        No offer, check, process wait, path lookup or cleanup under this
        latch. It protects the lifetime of the exact staged descriptor.
        In particular, never acquire _withdrawals here: the grant can
        be suspended holding it after its last stopped() check.
        """
        with self._latch:
            if self.invalidated:
                return
            self.invalidated = True
            if self._armed is None:
                return  # Earlier than arm, or already disabled.
            pin, (hidden, _) = self._armed
            current = os.fstat(pin)
            if (stat.S_IMODE(current.st_mode) not in (0, 0o600)
                    or warsong._stamp(current, permissions=0)[0] != hidden):
                return  # Never mutate a different version.
            os.ftruncate(pin, _RETIRED_SIZE)
            changed = os.fstat(pin)
            require(changed.st_size == _RETIRED_SIZE and changed.st_nlink == 1
                    and changed.st_uid == current.st_uid)
            self._invalid_version = warsong._stamp(changed, permissions=0)[0]

    def lost(self):
        return self.invalidated or self.retired or self.stop.is_set() or bool(self.poll.poll(0))

    def grant(self, binding, allowed, stopped):
        self.recheck = allowed
        try:
            self.update(binding, allowed, stopped=stopped)
        finally:
            self.recheck = None

    def _reveal(self, stopped):
        with self._withdrawals:
            if self.retired:
                return
            with self._latch:
                if self.invalidated:
                    self.retired = True
                    return
                self._armed = self.published
            pin = os.dup(self.published[0])
        try:
            # Neither the source's write end nor any other owner descriptor
            # can survive exec. This child can only turn this one pin off.
            self.child = subprocess.Popen(
                [sys.executable, "-IBS", str(Path(__file__).with_name("scene_guard.py").resolve()),
                 str(pin), str(self.revoked)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL, env={}, pass_fds=(pin, self.revoked))
        finally:
            os.close(pin)
        child = self.child
        ready = select.poll()
        ready.register(child.stdout, select.POLLIN)
        ready.register(self.revoked, select.POLLIN)
        # Wait for the guard or the owner's withdrawal. A simultaneous loss
        # or EOF must win even if the readiness byte has already arrived.
        require(not stopped() and ready.poll() == [(child.stdout.fileno(), select.POLLIN)]
                and child.stdout.read(1) == b"1")
        self.poll.register(child.stdout, select.POLLIN)

        def listen():
            # A guard failure is itself loss. An owner check may be blocked
            # or re-enter withdraw, so never wait on the offer thread.
            try:
                events = select.poll()
                events.register(child.stdout, select.POLLIN)
                events.register(self.revoked, select.POLLIN)
                events.poll()
            finally:
                self.stop.set()

        self.listener = threading.Thread(target=listen, name="scene withdrawal")
        self.listener.start()
        if not self.recheck():
            self.retired = True
            return
        # POSIX record locks belong to the process. flock would share
        # ownership with the guard through the inherited open description.
        # Hold it over the last loss poll AND chmod. Neither polling for
        # clearance nor starting the guard requires holding this lock.
        with self._withdrawals:
            if self.retired:
                return
            gate = os.dup(self.published[0])
        try:
            fcntl.lockf(gate, fcntl.LOCK_EX)
            super()._reveal(stopped)
        finally:
            # Closing the descriptor (also on process death) releases the
            # record lock, so the guard always gets its final mode check.
            os.close(gate)

    def _disable(self):
        super()._disable()
        # _withdrawals excludes grants here. The old version is now hidden
        # or the invalidator changed its contents. Retire that exact version
        # only, then let _remove compare the name under the directory lock.
        with self._latch:
            self._armed = None
            retired = self._invalid_version
        if self.published is not None and retired is not None:
            pin = self.published[0]
            current = os.fstat(pin)
            if warsong._stamp(current, permissions=0)[0] == retired:
                self.disabled = retired, None
                if stat.S_IMODE(current.st_mode) == 0o600:
                    os.fchmod(pin, 0)
        elif self.published is not None and self.child is not None:
            # Either process may have disabled this exact descriptor first.
            # Reconcile mode zero under the existing directory lock. Never
            # adopt a changed inode, owner, data stamp, size or link count.
            pin, (identity, _) = self.published
            current = os.fstat(pin)
            if warsong._stamp(current, permissions=0o600)[0] == identity:
                self.disabled = warsong._stamp(current, permissions=0)[0], None

    def _release_pin(self):
        # Also cover an exceptional exit from _disable. A late callback
        # must never see a descriptor number after it can be reused.
        with self._latch:
            self._armed = None
        super()._release_pin()

    def close(self):
        try:
            super().close()
        finally:
            if self.child is not None:
                with self.child:
                    self.child.stdin.close()
                    if self.listener is not None and self.listener.ident is not None:
                        self.listener.join()


def _seal(block, until, directory, proof=None, binding=None):
    from spectator.gpu_capture import FULL_GAME_UI
    from spectator.scene_blocks import MUTE, _verify_media

    n = block.sequence
    start = block.origin + n * pvp.SECONDS
    end = start + pvp.SECONDS
    row = json.loads(block.manifest, object_pairs_hook=pvp.unique_fields)
    # Never infer evidence from the public seal, even with a correct hash.
    # check() returns the current stage's private, one-off receipt. Older
    # silent producers do not need a graphics or audio module installed.
    graphic = sound = None
    if proof is not None and proof is not True:
        from spectator.scene_media import Evidence
        require(type(proof) is Evidence and proof.block is block and proof.active())
        graphic, sound = proof.graphic, proof.sound
        if graphic is not None or sound is not None:
            require(type(proof.map_id) is int)
        if block.lane == "PVP" and proof.map_id is not None:
            # A five-field control is Warsong. Extended controls carry
            # their explicit map and may have game PCM, never a Warsong panel.
            require(type(binding) is dict and type(proof.map_id) is int)
            if "mapId" in binding:
                require(type(binding["mapId"]) is int and binding["mapId"] in cli.EXTENDED_PVP_MAPS
                        and binding["mapId"] == proof.map_id and graphic is None)
            else:
                require(proof.map_id == 489)
    muted = pvp.scene_muted(row, block.lane, until)
    require(row["source"] == block.lane and row["take"] == block.take
            and type(row["sequence"]) is int and row["sequence"] == n
            and row["startUtc"] == pvp._utc(start) and row["endUtc"] == pvp._utc(end)
            and type(row["durationMs"]) is int and row["durationMs"] == mux.BLOCK_MS
            and row["privacyCleared"] is True and row["gameUI"] == FULL_GAME_UI
            and row["live"] is True and row["recorded"] is False
            and row["panel"] == ("none" if graphic is None else block.lane)
            and muted is (sound is None)
            and row["sha256"] == hashlib.sha256(block.media).hexdigest()
            and end <= time.time() < start + mux.MAX_CAMERA_AGE_SECONDS and len(block.rows) == 60)
    fields = {"source", "take", "sequence", "startUtc", "endUtc", "durationMs", "sha256",
              "sceneCovered", "privacyCleared", "live", "recorded", "panel", "until",
              "audioSource", "gameAudio", "audio", "gameUI", "content"}
    if graphic is not None:
        fields.add("statistics")
        require(row["statistics"] == graphic.facts
                and all(type(value) is int for value in row["statistics"].values()))
    require(set(row) == fields)
    if sound is not None:
        require(sound.pcm != MUTE and sound.digest == hashlib.sha256(sound.pcm).hexdigest())
    # The owner verified the packet-to-readback mapping. Preserve its true
    # upper UTC bound even when a held image occupies several display slots.
    ns = 1_000_000_000
    previous = None
    for sample in block.rows:
        require(type(sample) is tuple and len(sample) == 5 and all(type(v) is int for v in sample)
                and sample[0] > 0 and sample[1] >= 0 and 0 < sample[2] <= sample[3] and sample[4] >= 0
                and (previous is None or sample == previous or
                     (sample[0] > previous[0] and sample[1] > previous[1] and sample[3] > previous[3])))
        previous = sample
    upper = [sample[3] for sample in block.rows]
    require(upper == sorted(upper) and upper[-1] >= start * ns
            and all((start * ns + i * ns // 30) - 2 * ns < stamp <= start * ns + i * ns // 30
                    for i, stamp in enumerate(upper)))
    files = {}
    for suffix, data in (("json", block.manifest), ("mkv", block.media)):
        name = f"{n:06d}.{suffix}"
        raw, files[name] = pvp._read(directory, name)
        require(raw == data)
    _verify_media(block.media, MUTE if sound is None else sound.pcm, graphic)
    warsong._verify_files(directory, files)
    return files

class _Take:
    def __init__(self, stack, host, block, folder, fd):
        self.name, self.generation, self.origin = block.take, block.generation, block.origin
        self.until = json.loads(block.manifest, object_pairs_hook=pvp.unique_fields)["until"]
        if block.lane == "PVP":
            require(self.until == release.OWNER_STOP)
        self.cutoff = pvp.Cutoff(self.until)
        self.sequence, self.seals = 0, {}
        self.target, self.assets = folder, host.assets
        self.revoked = os.dup(fd)
        stack.callback(os.close, self.revoked)
        require(stat.S_ISFIFO(os.fstat(self.revoked).st_mode)
                and fcntl.fcntl(self.revoked, fcntl.F_GETFL) & os.O_ACCMODE == os.O_RDONLY)
        self.stop = warsong._Stop()
        self.stops = host.stops() + warsong._stops(folder)
        for parent in (folder.parents[2], folder.parents[1], folder.parent):
            terminal._directory(parent)
        self.directory = warsong._pin(stack, folder)
        info = os.fstat(self.directory)
        self.binding = dict(take=self.name, device=info.st_dev, inode=info.st_ino,
                            origin=self.origin, until=self.until)
        assets = warsong._pin(stack, self.assets)
        self.control = _Control(assets, block.lane, self.revoked, self.stop)
        stack.enter_context(self.stop.watch(self.stops, self.control))
        stack.callback(self.control.close)

    def check(self, check):
        require(not self.control.lost() and self.cutoff.allows(time.time()))
        evidence = check()
        require(evidence is not False)
        warsong._check(self.directory, self.target)
        warsong._check(self.control.folder, self.assets)
        require(terminal._clear(self.stops) and not self.control.lost())
        return evidence

    def offer(self, block, check, fd):
        require((block.generation, block.take, block.origin, block.sequence)
                == (self.generation, self.name, self.origin, self.sequence)
                and os.path.samestat(os.fstat(self.revoked), os.fstat(fd)))
        proof = self.check(check)
        n = self.sequence
        self.seals[n] = _seal(block, self.until, self.directory, proof, self.binding)
        self.check(check)
        self.sequence += 1
        # Release for preparation once zero and both positive seals exist.
        # A late join needs the pair at the current playhead. Only the reader
        # decides when the newer block has reached the minimum broadcast age.
        if n < mux.first_playable(self.origin, time.time()) + 1:
            require(self.control.published is None)
            return

        def allowed():
            self.check(check)
            first = mux.first_playable(self.origin, time.time())
            for index in (0, first, first + 1):
                warsong._verify_files(self.directory, self.seals[index])
            return not self.control.lost()

        def stopped():
            return self.control.lost() or not self.cutoff.allows(time.time())

        self.control.grant(self.binding, allowed, stopped)
        require(not stopped() and self.control.published is not None)
        # Keep the clock anchor and all possibly current seals. A rollback
        # beyond the retained window must fail rather than revive an old pair.
        first = mux.first_playable(self.origin, time.time())
        self.seals = {key: val for key, val in self.seals.items() if key == 0 or key >= first}


class SceneReceiver:
    """Use offer and withdraw together, once per stage and lane, inside with."""
    def __init__(self, lane, *, warcraftbuddy=None):
        # For the new spectator only, bind the owner's independently attested
        # generation before any offer. The owner checks player, match and map
        # on every observation and signals loss on a switch.
        self.generation = self.map_id = None
        if lane == "PVP":
            require(type(warcraftbuddy) is tuple and len(warcraftbuddy) == 2)
            generation, map_id = warcraftbuddy
            require(type(generation) is str and generation.strip()
                    and type(map_id) is int and (map_id == 489 or map_id in cli.EXTENDED_PVP_MAPS))
            self.generation, self.map_id = generation, map_id
        else:
            require(lane in ("WORLD", "INSTANCE") and warcraftbuddy is None)
        self.host = cli.Host(Path.home())
        self.output = self.host.home / ".local/share/atlas-fleet/incoming/party-line-goo35" / lane
        self.lane = lane
        self.retired = set()
        self.lock = threading.Lock()
        self.active = self.stack = None

    def __enter__(self):
        require(self.stack is None)
        self.stack = ExitStack()
        return self

    def __exit__(self, *_):
        self._finish()
        self.stack = None

    def _finish(self):
        with self.lock:
            if self.active is not None:
                self.retired.add(self.active.name)
                self.active.stop.set()
                self.active = None
        self.stack.close()

    def withdraw(self, take, reason):
        # Signal the local latch without waiting on offer or touching another take.
        with self.lock:
            self.retired.add(take)
            if self.active is not None and self.active.name == take:
                try:
                    self.active.control.invalidate()
                finally:
                    self.active.stop.set()

    def offer(self, block, folder, check, revocation):
        require(self.stack is not None)
        try:
            require(type(revocation) is tuple and len(revocation) == 2)
            revoked_fd, arm = revocation
            require(block.lane == self.lane and re.fullmatch("[0-9a-f]{32}", block.take)
                    and type(block.generation) is str and block.generation.strip()
                    and (self.generation is None or block.generation == self.generation)
                    and folder == self.output / block.take and type(block.origin) is int
                    and block.origin > 0 and type(block.sequence) is int)
            if block.sequence == 0:
                with self.lock:
                    require(self.active is None or self.active.name in self.retired)
                self._finish()
                active = _Take(self.stack, self.host, block, folder, revoked_fd)
                # Only Warsong may use the five-field PVP control. Older
                # readers reject an extended binding before reading a frame.
                if self.lane == "PVP" and self.map_id != 489:
                    active.binding["mapId"] = self.map_id
                require(callable(arm) and arm(active.control.invalidate) is True)
                with self.lock:
                    require(block.take not in self.retired)
                    self.active = active
            require(self.active is not None)
            self.active.offer(block, check, revoked_fd)
        except BaseException:
            self._finish()
            raise
