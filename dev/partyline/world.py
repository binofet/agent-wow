"""Private World camera and shared World/West single-writer handoff.

The source owner supplies an exact, cleared take and a positive observation
of continuous coverage on its media clock. A closed file, recorder status,
wall clock or advancing pixels alone cannot attest to that coverage. Call
check() on source events even when there is no media, withdraw() immediately
on disconnect, and leave the context on any exit. Recovery needs a new take.
"""
from contextlib import contextmanager, ExitStack
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import threading
import time

from . import cli, mux, pvp, release, terminal, warsong
from .mux import require


@dataclass(frozen=True)
class Take:
    name: str
    generation: str  # Owner's private identity for this run, session, body and viewer.
    encoder_pid: int
    origin: int      # UTC of the first picture, never recordingStartedAt.
    until: int       # Original owner stop. No inferred duration or renewal.

    def __post_init__(self):
        self._validate(ongoing=False)

    def _validate(self, *, ongoing):
        require(type(self.name) is str and re.fullmatch(r"[A-Za-z0-9_-]{1,128}", self.name)
                and type(self.generation) is str and self.generation.strip()
                and type(self.encoder_pid) is int and self.encoder_pid > 0
                and type(self.origin) is int and 0 < self.origin < 2**63
                and (type(self.until) is int or ongoing) and release.covers(self.until, self.origin+1))


@dataclass(frozen=True)
class Segment:
    """Owner validation of the exact closed, already masked game-only input."""
    take: Take
    start: int
    end: int
    sha256: str
    complete: bool
    masked: bool
    game_only: bool


def _clocks(raw, frames, *, muted=False, pts=None):
    # Inspect the original clocks before any filters. No fps repair, resampling
    # or silence padding. Private record_view uses H.264 and 48 kHz stereo AAC.
    fields = ("stream=codec_name,width,height,time_base,sample_rate,channels:"
              "frame=stream_index,pts,nb_samples,key_frame")
    result = subprocess.run([
        "ffprobe", "-v", "error", "-protocol_whitelist", "pipe", "-f", "matroska",
        *(["-select_streams", "v"] if muted else []), "-show_entries", fields, "-of", "json", "pipe:0"
    ], input=raw, capture_output=True, check=True)
    require(not result.stderr)
    info = json.loads(result.stdout)
    video, *others = info["streams"]
    require(video["codec_name"] == "h264" and (video["width"], video["height"]) == (1280, 720)
            and video["time_base"] == "1/1000")
    v = [f for f in info["frames"] if f["stream_index"] == 0]
    require(len(v) == frames and v[0]["key_frame"])
    zero = v[0]["pts"]
    require(all(f["pts"] == zero + round(i*1000/30) for i, f in enumerate(v)))
    if pts is not None:
        require(tuple(f["pts"] for f in v) == pts)
    if muted:
        require(not others)
        return 0
    audio, = others
    a = [f for f in info["frames"] if f["stream_index"] == 1]
    require(a and audio["codec_name"] == "aac" and audio["channels"] == 2
            and audio["sample_rate"] == "48000" and audio["time_base"] == "1/1000")
    # Segment muxing may shift *both* tracks by one AAC priming packet.
    # Align on the actual first picture. Only the last AAC frame may overhang.
    skip = 0 if a[0]["pts"] == zero else 1024
    require(len(a) > skip//1024 and a[skip//1024]["pts"] == zero)
    for i, f in enumerate(a):
        require(f["nb_samples"] == 1024 and abs(f["pts"] - zero - (i*1024-skip)/48) < 1)
    require(0 <= len(a)*1024 - skip - frames*1600 < 1024)
    return skip


def _motion(raw, count):
    # Match the reader's decoded-pixel criterion on EACH original block.
    # Even a static panel can introduce differences when compressed again.
    # Keep the source coverage check as well: some motion cannot prove the
    # source survived until the end of the block.
    size = 160 * 90
    with tempfile.TemporaryFile() as pixels:
        subprocess.run([
            "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
            "-threads", "3", "-filter_threads", "1", "-f", "matroska", "-i", "pipe:0",
            "-map", "0:v:0", "-vf", "scale=160:90,format=gray", "-fps_mode", "passthrough",
            "-threads", "1", "-f", "rawvideo", "pipe:1"
        ], input=raw, stdout=pixels, stderr=subprocess.PIPE, check=True)
        pixels.seek(0)
        for _ in range(count):
            block = pixels.read(60*size)
            require(len(block) == 60*size and block != block[:size]*60)
        require(not pixels.read(1))


def _panel(start, sequence, count, rotation=None, *, readbacks=None):
    # Overwrite the entire strip. Only fixed public labels and the media
    # clock go to drawtext, never a viewer alias, take name or other feed.
    filters = ["drawbox=0:0:iw:64:0x08151e:t=fill"]
    if rotation is None:  # Original, separately cleared World-only preview.
        filters.extend(["drawtext=text='WORLD':x=24:y=19:fontsize=26:fontcolor=0x62e8ce",
                        "drawtext=text='INSTANCE OFFLINE     PVP OFFLINE':x=795:y=21:fontsize=22:fontcolor=0xc5ced5"])
        clock = "x=175:y=20:fontsize=24"
    else:
        label, color = {"WORLD": ("Open World PvE", "0x62e8ce"),
                        "INSTANCE": ("Dire Maul West", "0x82c8ff")}[rotation]
        filters.extend([
            f"drawbox=0:0:7:64:{color}:t=fill",
            "drawtext=text='PARTY LINE':x=28:y=(64-text_h)/2:fontsize=24:fontcolor=0xf6f4e9",
            f"drawbox=202:12:158:40:{color}:t=fill",
            f"drawtext=text='{rotation}':x=281-text_w/2:y=(64-text_h)/2:fontsize=23:fontcolor=0x08151e",
            f"drawtext=text='{label}':x=384:y=(64-text_h)/2:fontsize=29:fontcolor=0xf6f4e9",
        ])
        clock = "x=w-text_w-28:y=(64-text_h)/2:fontsize=21"
    for i in range(count):
        picture = start + i*pvp.SECONDS if readbacks is None else readbacks[i]
        stamp = time.strftime("%Y-%m-%d  %H%M%S UTC", time.gmtime(picture))
        filters.append(f"drawtext=text='{stamp}    #{sequence+i:06d}':{clock}:"
                       f"fontcolor=white:enable='between(n,{60*i},{60*i+59})'")
    return ",".join(filters)


def _compose(raw, folder, start, sequence, count, *, rotation=None, muted=False, overlay=True,
             pts=None, readbacks=None, motion=False):
    skip = _clocks(raw, count*60, muted=muted, pts=pts)
    if rotation is None or motion:
        _motion(raw, count)
    panel = (_panel(start, sequence, count, rotation, readbacks=readbacks) if overlay
             else "drawbox=0:0:iw:64:0x08151e:t=fill")
    silence = ["-f", "lavfi", "-i", f"anullsrc=r=48000:cl=stereo:d={count*pvp.SECONDS}"]
    subprocess.run([
        "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-filter_threads", "2", "-threads", "3", "-f", "matroska", "-i", "pipe:0", *(silence if muted else []),
        "-map", "0:v:0", "-map", "1:a:0" if muted else "0:a:0", "-map_metadata", "-1", "-map_chapters", "-1",
        "-vf", "setpts=PTS-STARTPTS," + panel,
        "-fps_mode:v", "passthrough", "-enc_time_base:v", "1:30", "-c:v", "libx264",
        "-preset", "veryfast", "-tune", "zerolatency", "-threads", "3", "-pix_fmt", "yuv420p",
        "-g", "60", "-sc_threshold", "0", "-flags", "+cgop",
        "-af", f"atrim=start_sample={skip}:end_sample={skip+count*96000},asetpts=PTS-STARTPTS,"
               "asetnsamples=n=960:p=0",
        "-c:a", "pcm_s16le", "-f", "segment", "-segment_time", str(pvp.SECONDS),
        "-reset_timestamps", "1", str(folder / "%06d.mkv")
    ], input=raw, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, check=True)
    require(len(list(folder.iterdir())) == count)


def _commit(directory, name, data, check):
    # Publish complete bytes only, never replace an existing sequence.
    tmp = ".world-" + secrets.token_hex(16)
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=directory)
    with os.fdopen(fd, "wb") as file, ExitStack() as pending:
        def discard(path):
            try:
                info = os.stat(path, dir_fd=directory, follow_symlinks=False)
            except FileNotFoundError:
                return
            if os.path.samestat(os.fstat(fd), info):
                os.unlink(path, dir_fd=directory)

        pending.callback(discard, tmp)
        file.write(data)
        file.flush()
        os.fsync(fd)
        check()
        require(pvp._version(os.fstat(fd)) == pvp._version(os.stat(
            tmp, dir_fd=directory, follow_symlinks=False)))
        # link() may install the name and then report failure. Arm rollback
        # first. Invalidate the pinned inode before dropping either link so a
        # denied final unlink cannot turn a failed write into readable media.
        pending.callback(discard, name)
        pending.callback(os.fchmod, fd, 0)
        os.link(tmp, name, src_dir_fd=directory, dst_dir_fd=directory, follow_symlinks=False)
        check()
        discard(tmp)
        check()
        os.fsync(directory)
        require(pvp._read(directory, name)[0] == data)
        check()
        pending.pop_all()


class _Producer:
    def __init__(self, host, take, observe, stack, *, rotation=None, muted=False, overlay=True,
                 staged=False):
        self.take, self.observe = take, observe
        self.rotation = rotation
        self.muted, self.overlay = muted, overlay
        self.lane = "WORLD" if rotation is None else rotation
        self.writing = threading.Lock()
        self.retired = False
        self.sequence = 0
        self.through = take.origin
        self.cutoff = pvp.Cutoff(take.until)
        self.media_cutoff = None  # Only renewable releases have a separate age bound.
        self.assets = host.assets
        root = host.home / ".local/share/atlas-fleet/incoming/party-line-goo35" / self.lane
        self.target = root / take.name
        self.stops = host.stops() + [p / name for p in (root, self.target)
                                     for name in ("STOP", "PAUSE", "STOP_RECORDING", "STOP_VIEWERS")]
        for path in (root.parent.parent, root.parent, root):
            terminal._directory(path)
        require(terminal._clear(self.stops))
        folder = warsong._pin(stack, self.assets)
        self.handoff = warsong._Handoff(folder, cli.CONTROLS[self.lane])
        self.lock = self.handoff.lock
        self.staged = staged
        if staged:
            # The predecessor still owns its release during preparation.
            # Never allow update() to replace a control found on entry.
            self.handoff.previous = None
        else:
            require(self.handoff.previous is None)
        self.target.mkdir(mode=0o700)
        self.directory = warsong._pin(stack, self.target)
        info = os.fstat(self.directory)
        self.binding = dict(take=take.name, origin=take.origin, until=take.until,
                            device=info.st_dev, inode=info.st_ino)
        stack.callback(self._close)
        self.check()

    def _close(self):
        self.retired = True
        self.handoff.close()

    def withdraw(self):
        # The binding is independent of the writer. Never wait for media
        # conversion, flush or readback before invalidating queued shots.
        self.retired = True
        self.handoff.withdraw()

    def _allowed(self):
        return self._source_allowed() and not self.retired and not self.handoff.retired

    def fresh(self, now):
        return self.media_cutoff is None or self.media_cutoff.allows(now)

    def _source_allowed(self):
        # observe() returns None on any lost authority, or the owner's exact
        # take, continuously verified end UTC and matching record_view status.
        sample = self.observe()
        if sample is None:
            return False
        current, through, status = sample
        now = time.time()
        warsong._check(self.directory, self.target)
        warsong._check(self.handoff.folder, self.assets)
        return (current == self.take and self._covered(through, now) and self.cutoff.allows(now)
                and status["phase"] == "recording" and status["kind"] == "observed-scene-spectator-video"
                and type(status["encoderPid"]) is int and status["encoderPid"] == self.take.encoder_pid
                and not {"reason", "error", "exitedChildren", "exitedBeforeCleanup"} & status.keys()
                and status["video"]["trackReady"] is True
                and not {"recordingError", "recordingEnded"} & status["video"].keys()
                and (self.muted or (status["audio"]["mode"] == "game" and status["audio"]["trackReady"] is True
                                    and status["audio"]["source"] == "wb_game.monitor"))
                and terminal._clear(self.stops))

    def _covered(self, through, now):
        return type(through) in (int, float) and self.through <= through <= now

    def _check_binding(self):
        with self.lock:
            published = self.handoff.published
            require(not self.retired and not self.handoff.retired and (self.staged or warsong._current(
                self.handoff.folder, self.handoff.name) == (published[1] if published else None)))

    def check(self):
        try:
            require(not self.retired and self._allowed() and self.fresh(time.time()))
            self._check_binding()
        except BaseException:
            self.withdraw()
            raise

    def receive(self, segment, raw):
        """Single writer. Never wait for another file to learn about loss."""
        try:
            require(self.writing.acquire(blocking=False))
            try:
                self._receive(segment, raw)
            finally:
                self.writing.release()
        except BaseException:
            self.withdraw()
            raise

    def _publish(self, *, ready=None):
        """Defer an incomplete pair or spend an expired renewable release."""
        require(not self.staged and self.sequence >= 3)

        class DeferRelease(Exception):
            pass

        def allowed():
            if not self._allowed():
                return False
            # Check age *after* clearance. Returning False from the handoff
            # callback can retire the writer, obscuring why it stopped.
            now = time.time()
            if not self.fresh(now):
                require(ready is not None)
                raise DeferRelease
            if ready is not None and self.handoff.published is None and not ready(now):
                raise DeferRelease
            return True

        try:
            require(allowed())
            self._check_binding()
            self.handoff.update(self.binding, allowed)
            require(self.handoff.published is not None and allowed())
        except DeferRelease:
            # The callback runs before pinning or after a confirmed install.
            # A changed control, failed cleanup or uncertain rename must raise.
            self._check_binding()
            return False
        self._check_binding()
        return True

    def _receive(self, segment, raw, **capture):
        require(segment.take == self.take and segment.complete is True and segment.masked is True
                and segment.game_only is True and type(raw) is bytes
                and type(segment.start) is type(segment.end) is int and segment.start == self.through
                and segment.start < segment.end and release.covers(self.take.until, segment.end)
                and (segment.end-segment.start) % pvp.SECONDS == 0
                and segment.sha256 == hashlib.sha256(raw).hexdigest())
        self.through = segment.end
        self.check()
        count = (segment.end-segment.start)//pvp.SECONDS
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            _compose(raw, folder, segment.start, self.sequence, count,
                     rotation=self.rotation, muted=self.muted, overlay=self.overlay, **capture)
            # Validate every block before making even the first manifest
            # visible. A short or undecodable tail invalidates the segment.
            verified = []
            for i in range(count):
                self.check()
                path = folder / f"{i:06d}.mkv"
                media = path.read_bytes()
                pvp.encode(media, covered=self.rotation is not None and not capture.get("motion"), muted=self.muted)
                verified.append((path, hashlib.sha256(media).hexdigest()))
            for path, digest in verified:
                media = path.read_bytes()
                require(hashlib.sha256(media).hexdigest() == digest)
                n = self.sequence
                start = self.take.origin + n*pvp.SECONDS
                row = dict(source=self.lane, panel=self.lane if self.overlay else "none",
                           audioSource="muted" if self.muted else self.lane, take=self.take.name,
                           sequence=n, startUtc=pvp._utc(start), endUtc=pvp._utc(start+pvp.SECONDS),
                           durationMs=mux.BLOCK_MS, sha256=digest,
                           privacyCleared=True, gameAudio=not self.muted, live=True, recorded=False,
                           content=pvp.CONTENT[self.lane], audio=pvp.MUTED if self.muted else pvp.GAME_AUDIO)
                if self.rotation is not None:
                    row.update(sceneCovered=True, until=self.binding["until"])
                self.check()
                _commit(self.directory, f"{n:06d}.mkv", media, self.check)
                self.check()
                _commit(self.directory, f"{n:06d}.json", json.dumps(row).encode(), self.check)
                self.sequence += 1
                # Zero fixes the media origin. Only 1 and 2 can prime the reader.
                if n == 2 and not self.staged:
                    self._publish()
                self.check()


@contextmanager
def delivery(host, take, *, observe):
    """World-only preview. A mixed-show take must use its own renderer checks."""
    require(type(take) is Take)
    with ExitStack() as stack:
        yield _Producer(host, take, observe, stack)
