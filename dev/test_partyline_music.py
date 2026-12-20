"""Private generated PCM and moving H.264. One in-memory FLV, no destination."""
from array import array
from hashlib import sha256
import json
import math
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch
import wave

from partyline import cli, music, mux, sender, worker
from test_partyline import Clock, secret
import test_partyline_rotation as rotation

HZ = 48000
# 949 cycles in three seconds. Neither a 2 s shot nor an AAC packet is a loop.
MUSIC = 949 / 3
TONE = {"WORLD": 800, "INSTANCE": 1200, "PVP": 1600, "replacement": 2000}
NORMAL = music.Levels(0, 0, False, False)


def score(peak=5000):
    return array("h", (round(peak * math.sin(2*math.pi*MUSIC*i/HZ))
                       for i in range(3*HZ))).tobytes()


def ffmpeg(*args, data=None):
    return subprocess.check_output(["ffmpeg", "-v", "error", "-nostdin", "-xerror",
                                    "-filter_threads", "1", *args], input=data)


def clip(n):
    freq = list(TONE.values())[n-1] if n else 0
    tone = f"sine=f={freq}:r=48000" if n else "anullsrc=r=48000:cl=mono"
    raw = ffmpeg("-f", "lavfi", "-i", f"testsrc2=s=160x90:r=20,hue=h={n*67}",
                 "-f", "lavfi", "-i", tone, "-t", "2" if n else "8",
                 "-c:v", "libx264", "-g", "40", "-sc_threshold", "0",
                 "-tune", "zerolatency", "-threads", "1", "-pix_fmt", "yuv420p",
                 "-c:a", "aac", "-aac_pns", "0", "-b:a", "96k",
                 "-bsf:a", r"noise=drop=lt(pts\,0)", "-f", "flv", "pipe:1")
    mux.parse(raw, 1 if n else 4)
    return raw


def amplitude(samples, hz, offset=0):
    # Signed in-phase projection also detects music skipping or restarting.
    return 2 * sum(x * math.sin(2*math.pi*hz*(i+offset)/HZ)
                   for i, x in enumerate(samples)) / len(samples)


def tone_level(samples, hz):
    # Camera phase depends on the first AAC tick at/after its first picture.
    return math.hypot(amplitude(samples, hz), amplitude(samples, hz, HZ/(4*hz)))


class Controls(unittest.TestCase):
    def test_optional_mix_keeps_the_same_launcher_owner_and_stops(self):
        with tempfile.TemporaryDirectory() as tmp, patch("builtins.print"), \
                patch.object(cli, "Input"), \
                patch.object(cli.terminal, "run", autospec=True, return_value=0) as handoff:
            host = cli.Host(Path(tmp).resolve())
            runs = cli.create(host.state / "runs")
            for n, mix in enumerate((None, music.Mixer(bytes(2), lambda: NORMAL))):
                session = cli.create(runs / str(n))
                cli.run_sender(host, runs, session, b"synthetic", mix)
                self.assertEqual(handoff.call_count, n + 1)
                options = handoff.call_args.kwargs
                self.assertIs(options.get("mix"), mix)
                self.assertEqual(options["login_home"], host.home)
                self.assertEqual(options["stops"], host.stops())
                self.assertIs(options["youtube_ongoing"], True)

    def test_private_levels_refresh_without_retargeting(self):
        with tempfile.TemporaryDirectory() as tmp:
            host = cli.Host(Path(tmp).resolve())
            root = cli.create(host.assets)
            track = root / "music.wav"
            with wave.open(str(track), "wb") as f:
                f.setparams((1, 2, HZ, 0, "NONE", ""))
                f.writeframes(score())
            track.chmod(0o600)
            path = root / "mix.json"
            cfg = dict(music=True, musicDb=-7, gameDb=-2, muteMusic=False, muteGame=True)

            def publish(**changes):
                new = root / "new"
                new.write_text(json.dumps({**cfg, **changes}))
                new.chmod(0o600)
                new.replace(path)

            publish()
            mix = cli.program_mix(host)
            self.assertEqual(mix.controls(), music.Levels(-7, -2, False, True))
            publish(muteGame=False, musicDb=-10)
            self.assertEqual(mix.controls(), music.Levels(-10, -2, False, False))
            for bad in (dict(muteGame=0), dict(musicDb=float("nan")), dict(gameDb=True),
                        dict(gameDb=1), dict(music="path"), dict(extra=True)):
                publish(**bad)
                self.assertEqual((mix.controls().game, mix.controls().music), (0, 0))
                with self.assertRaises((ValueError, cli.Problem)):
                    cli.program_mix(host)
            publish()
            path.chmod(0o644)
            with self.assertRaises(cli.Problem):
                cli.program_mix(host)
            publish()
            track.rename(root / "other")
            track.symlink_to(root / "other")
            self.assertEqual((mix.controls().game, mix.controls().music), (0, 0))
            with self.assertRaises(OSError):
                cli.program_mix(host)
            publish(music=False, muteGame=False)
            self.assertEqual(cli.program_mix(host).controls(), music.Levels(0, -2, True, False))

    def test_wrap_with_partial_and_multiple_loops(self):
        self.assertEqual(music.loop(b"abcdef", -1, 8), b"efabcdefabcdefab")
        with self.assertRaises(ValueError):
            music.Mixer(b"", lambda: NORMAL)


@unittest.skipUnless(shutil.which("ffmpeg"), "requires FFmpeg")
class Program(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.slate = clip(0)
        cls.media = {k: clip(i) for i, k in enumerate(TONE, 1)}
        cls.pcm = score()

    def output(self, plan, seconds, levels=lambda: NORMAL, hold=lambda t: False, clock=None):
        clock = clock or Clock()
        window = clock.window(seconds, allowance=20_000_000)
        lanes = dict.fromkeys(cli.CONTROLS)
        data, events, opens = bytearray(), [], []
        changes = list(plan)
        with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()):
            splicer = mux.Splicer(self.slate)
            feeds = {k: sender.Feed(splicer, clock, clock) for k in lanes}
            media = self.media

            class Sink:
                def __init__(self, *_):
                    opens.append(clock())

                def put(self, payload, *, begin, resume=None):
                    if not begin():
                        return False
                    for part in worker.packets(payload):
                        data.extend(part)
                    while changes and clock() >= changes[0][0]:
                        _, lane, take, expiry = changes.pop(0)
                        feed = feeds[lane]
                        feed.withdraw()
                        if take:
                            for n in (1, 2):
                                shot = rotation.Shot(n, clock()-35, media[take], stream=take, expires=expiry)
                                feed.offer(shot, feed.epoch)
                    return True

                def close(self):
                    pass

            mix = music.Mixer(self.pcm, levels) if levels else None
            with patch.object(sender, "Feed", side_effect=feeds.values()):
                sender.broadcast(secret(), self.slate, lanes, window, lambda *a: events.append(a),
                                 mix=mix, connect=Sink, hold=lambda: hold(clock()))
        self.assertEqual(opens, [0])
        self.assertEqual(window.attempted, len(data) + 65536)
        self.assertEqual(events[-1], ("broadcast ended",))
        self.assertFalse(changes)
        tags = [(k, ms, b) for k, ms, b in mux.tags(data) if b[1]]
        video = [(t, b) for k, t, b in tags if k == mux.VIDEO]
        ticks = [t for k, t, _ in tags if k == mux.AUDIO]
        self.assertEqual([t for t, _ in video], list(range(0, seconds*1000, 50)))
        self.assertEqual(ticks, [mux.audio_ms(i) for i in range(len(ticks))])
        pcm = ffmpeg("-f", "flv", "-i", "pipe:0", "-map", "0:a", "-f", "s16le", "pipe:1", data=data)
        self.assertEqual(len(pcm), len(ticks)*2048)
        return array("h", pcm), video, data

    def test_motion_loss_alternate_gap_replacement_and_return(self):
        plan = [(1, "WORLD", "WORLD", 2.75), (1.25, "INSTANCE", "INSTANCE", 3.15),
                (1.5, "PVP", "PVP", 3.95), (5, "WORLD", "replacement", 7.25)]
        pcm, video, data = self.output(plan, 8)
        self.assertEqual(len(pcm), 8*HZ)
        frames = ffmpeg("-f", "flv", "-i", "pipe:0", "-map", "0:v", "-vf", "scale=80:44,format=gray",
                        "-fps_mode", "passthrough", "-f", "rawvideo", "pipe:1", data=data)
        size = 80*44
        self.assertEqual(len(frames), len(video)*size)
        self.assertTrue(all(frames[i-size:i] != frames[i:i+size] for i in range(size, len(frames), size)))
        shots = [(0, None), (2000, "WORLD"), (2750, "INSTANCE"), (3150, "PVP"),
                 (3950, None), (6000, "replacement"), (7250, None)]
        for (ms, name), (end, _) in zip(shots, shots[1:] + [(8000, None)]):
            self.assertTrue(mux.idr(video[ms//50][1]))
            if name:
                source = mux.parse(self.media[name], 1)[1]
                self.assertEqual([b for _, b in video[ms//50:end//50]], source[:(end-ms)//50])
            middle = pcm[(ms+90)*48:(end-90)*48]
            for lane, hz in TONE.items():
                value = tone_level(middle, hz)
                if lane == name:
                    self.assertGreater(value, 2500, (name, value))
                else:
                    self.assertLess(value, 200, (name, lane, value))
        # First AAC frame has no preceding decoder overlap at cold start.
        self.assertGreater(amplitude(pcm[:1024], MUSIC), 1000)
        for i in range(1024, len(pcm) - 480, 480):
            self.assertGreater(amplitude(pcm[i:i+480], MUSIC, i), 3500, i)
        # Change only the withdrawn audio. Compare every decoded sample
        # from the replacement picture onward, including AAC history.
        for ms, name in shots:
            if not name:
                continue
            end = shots[shots.index((ms, name))+1][0]
            clean = dict(self.media)
            other = self.media["WORLD" if name != "WORLD" else "INSTANCE"]
            clean[name] = rotation.DecodedWithdrawal.replace_audio(
                self.media[name], mux.parse(other, 1)[2])
            with patch.object(self, "media", clean):
                reference = self.output(plan, 8)[0]
            self.assertNotEqual(reference[ms*48:end*48], pcm[ms*48:end*48])
            self.assertTrue(reference[end*48:] == pcm[end*48:], name)

    def test_independent_controls_and_silent_default(self):
        plan = [(1, "WORLD", "WORLD", 100)]
        default = self.output(plan, 8, levels=None)[0]
        self.assertFalse(any(default[:2*HZ]))
        self.assertTrue(any(default[2*HZ:5*HZ]))
        self.assertFalse(any(default[6*HZ:]))
        settings = iter([NORMAL, music.Levels(-6, 0, False, False),
                         music.Levels(0, -6, False, False), music.Levels(0, 0, True, False),
                         music.Levels(0, 0, False, True), music.Levels(0, 0, True, True),
                         NORMAL, NORMAL])
        plan += [(5, "PVP", "PVP", 100), (9, "INSTANCE", "INSTANCE", 100)]
        pcm = self.output(plan, 16, lambda: next(settings, NORMAL))[0]
        expected = [(5000, 0), (2500, 4100), (5000, 2050), (0, 4100),
                    (5000, 0), (0, 0), (5000, 4100), (5000, 0)]
        for n, (bed, game) in enumerate(expected):
            start = 2*n*HZ + HZ//2
            part = pcm[start:start+HZ]
            self.assertAlmostEqual(amplitude(part, MUSIC, start), bed, delta=350)
            self.assertAlmostEqual(max(tone_level(part, hz) for hz in TONE.values()),
                                   game, delta=350)

    def test_launcher_mixing_is_explicit_and_check_has_no_output(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(cli, "start") as start, \
                patch.object(cli.Path, "home", return_value=Path(tmp).resolve()), \
                patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()), \
                patch.object(cli.output, "_AV"), patch("builtins.print"):
            host = cli.Host(Path(tmp).resolve())
            assets = cli.create(host.assets)
            (assets / "recombobulating.flv").write_bytes(self.slate)
            path = assets / "mix.json"
            path.write_text(json.dumps(dict(music=True, musicDb=-7, gameDb=-3,
                                            muteMusic=False, muteGame=False)))
            path.chmod(0o600)
            with patch.object(cli.sys, "argv", ["connect", "check"]):
                cli.main()  # Never tries to open the absent music track by default.
            track = assets / "music.wav"
            with wave.open(str(track), "wb") as f:
                f.setparams((1, 2, HZ, 0, "NONE", ""))
                f.writeframes(self.pcm)
            track.chmod(0o600)
            with patch.object(cli.sys, "argv", ["connect", "check", "--mix"]):
                cli.main()
            start.assert_not_called()
            self.assertFalse(host.state.exists())

    def test_stop_during_preparation_never_opens_output(self):
        clock, key, sink = Clock(), secret(), Mock()
        window = clock.window()

        def controls():
            window.ended = True
            return NORMAL

        mix = music.Mixer(self.pcm, controls)
        with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()):
            sender.broadcast(key, self.slate, {}, window, lambda *a: None, mix=mix, connect=sink)
        sink.assert_not_called()
        self.assertEqual(window.attempted, 0)
        self.assertFalse(any(key))
        self.assertIsNone(mix.game_job)
        self.assertIsNone(mix.bed_job)

    def test_failed_preflight_has_no_attempted_bytes(self):
        clock, key, sink = Clock(), secret(), Mock()
        window = clock.window()
        mix = music.Mixer(self.pcm, lambda: NORMAL)
        with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()), \
                patch.object(music, "Encoder", side_effect=OSError):
            with self.assertRaises(music.Unavailable):
                sender.broadcast(key, self.slate, {}, window, lambda *a: None, mix=mix, connect=sink)
        sink.assert_not_called()
        self.assertEqual(window.attempted, 0)
        self.assertFalse(any(key))

    def test_failed_preflight_keeps_the_final_receipt(self):
        with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()):
            header = mux.Splicer(self.slate).header
            for saved in (False, True):
                for stage, total in (("stop", None), ("initial", 0), ("open", 65536),
                                     ("write", 65536 + len(header))):
                    with self.subTest(saved=saved, stage=stage):
                        self.check_receipt(saved, stage, total, header)

    def check_receipt(self, saved, stage, total, header):
        key, sink, encoder = secret(), Mock(), music.Encoder

        def launch(*args, **kwargs):
            if stage == "initial" or sink.called:
                raise OSError("synthetic encoder unavailable")
            return encoder(*args, **kwargs)

        def fail_write(raw, *, begin):
            self.assertEqual(raw, header)
            self.assertTrue(begin())
            raise BrokenPipeError

        def simulate(*args, **kwargs):
            sender.broadcast(*args, **kwargs, connect=sink)

        if stage == "open":
            sink.side_effect = ConnectionResetError
        sink.return_value.put.side_effect = fail_write
        terminal = cli.terminal
        with tempfile.TemporaryDirectory() as tmp, patch("builtins.print"), \
                patch.object(cli, "Input", return_value=None), patch.object(terminal, "secure_process"), \
                patch.object(terminal, "_saved_key", return_value=key if saved else None) as lookup, \
                patch.object(terminal.os, "isatty", return_value=True), \
                patch.object(terminal, "open", create=True), \
                patch.object(terminal, "read_key", return_value=key) as prompt, \
                patch.object(terminal, "broadcast", simulate), patch.object(music, "Encoder", launch):
            host = cli.Host(Path(tmp).resolve())
            runs = cli.create(host.state / "runs")
            session = cli.create(runs / "synthetic")
            mix = music.Mixer(self.pcm, lambda: NORMAL)
            if stage == "stop":
                (session / "STOP").touch()
                cli.run_sender(host, runs, session, self.slate, mix)
                lookup.assert_not_called()
            else:
                with self.assertRaises(music.Unavailable):
                    cli.run_sender(host, runs, session, self.slate, mix)
                lookup.assert_called_once()
                self.assertFalse(any(key))
            self.assertEqual(prompt.call_count, int(not saved and stage != "stop"))
            self.assertEqual(sink.call_count, int(stage in ("open", "write")))
            self.assertEqual(sink.return_value.close.call_count, int(stage == "write"))
            self.assertEqual((session / "sender.started").exists(), stage != "stop")
            receipt = json.loads((session / "ended.json").read_text())
            self.assertEqual(receipt["senderStarted"], stage != "stop")
            self.assertEqual(receipt["attemptedBytes"], total)
            self.assertEqual(receipt["endReason"], "stop_marker" if stage == "stop" else "sender_failure")

    def test_stop_while_encoder_cannot_return(self):
        entered, release, exited = threading.Event(), threading.Event(), threading.Event()

        def stall(job, *args):
            try:
                entered.set()
                release.wait()
            finally:
                job.close()
                exited.set()

        clock, key, sink = Clock(), secret(), Mock()
        window = clock.window(guard=lambda: not entered.is_set())
        mix = music.Mixer(self.pcm, lambda: NORMAL)
        try:
            with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()), \
                    patch.object(music.Encoder, "finish", stall):
                sender.broadcast(key, self.slate, {}, window, lambda *a: None, mix=mix, connect=sink)
            self.assertTrue(entered.is_set())
            sink.assert_not_called()
            self.assertEqual(window.attempted, 0)
        finally:
            release.set()
            if entered.is_set():
                exited.wait()

    def test_local_stall_never_replaces_a_healthy_output(self):
        submit, finish = music.submit, music.Encoder.finish
        reference, standby, _ = self.output([], 8)
        for camera in (False, True):
            clock = Clock()
            stalled = []
            ready = threading.Event()

            def schedule(kind, call, now):
                task = submit(kind, call, now)
                if kind == ("bed" if camera else "camera") and now() >= 2:
                    task.add_done_callback(lambda _: ready.set())
                return task

            def late(job, count, bed=None, game=()):
                if not stalled and clock() >= 2 and bool(game) == camera:
                    job.close()
                    # Advance only after the healthy sibling has timestamped
                    # its result. Otherwise one fake stall cancels both jobs
                    # and the fake clock can outrun real child cleanup.
                    ready.wait()
                    stalled.append(True)
                    clock.now += mux.BLOCK_MS/1000 + sender._TAG_TICK
                    raise OSError
                return finish(job, count, bed, game)

            with self.subTest(camera=camera), patch.object(music, "submit", schedule), \
                    patch.object(music.Encoder, "finish", late):
                pcm, pictures, _ = self.output([(1, "WORLD", "WORLD", 100)], 8, clock=clock)
                self.assertTrue(stalled)
                self.assertTrue(pictures == standby)
                if camera:
                    self.assertTrue(pcm == reference)
                else:
                    self.assertFalse(any(pcm[3*HZ:4*HZ]))
                    self.assertTrue(pcm[6*HZ:] == reference[6*HZ:])

    def test_slow_local_setup_never_replaces_a_healthy_output(self):
        popen = subprocess.Popen
        for stage in ("controls", "launch", "failed launch", "alternate"):
            clock, delayed = Clock(), []

            def stall():
                delayed.append(clock())
                clock.now += mux.BLOCK_MS/1000 + sender._TAG_TICK

            def controls():
                if stage == "controls" and clock() >= 2 and not delayed:
                    stall()
                return NORMAL

            def launch(args, *pos, **kwargs):
                if (stage != "controls" and not delayed and args.count("-i") == 2
                        and clock() >= (2.35 if stage == "alternate" else 2)):
                    stall()
                    if stage == "failed launch":
                        raise OSError("synthetic delayed launch failure")
                return popen(args, *pos, **kwargs)

            plan = [(1, "WORLD", "WORLD", 100)]
            if stage == "alternate":
                plan = [(1, "WORLD", "WORLD", 2.35), (1.25, "PVP", "PVP", 100)]
            with self.subTest(stage=stage), patch.object(subprocess, "Popen", launch):
                pcm, _, _ = self.output(plan, 8, controls, clock=clock)
                self.assertEqual(len(delayed), 1)
                self.assertTrue(any(pcm[6*HZ:]))

    def test_stop_during_blocked_control_or_process_start(self):
        for stage in ("controls", "launch"):
            entered, release, exited = threading.Event(), threading.Event(), threading.Event()

            def stall(*args, **kwargs):
                entered.set()
                release.wait()
                exited.set()
                raise OSError("finished after STOP")

            clock, sink = Clock(), Mock()
            window = clock.window(guard=lambda: not entered.is_set())
            mix = music.Mixer(self.pcm, stall if stage == "controls" else lambda: NORMAL)
            try:
                with self.subTest(stage=stage), patch.object(subprocess, "Popen", stall), \
                        patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()):
                    sender.broadcast(secret(), self.slate, {}, window, lambda *a: None,
                                     mix=mix, connect=sink)
                    self.assertTrue(entered.is_set())
                    sink.assert_not_called()
                    self.assertEqual(window.attempted, 0)
            finally:
                release.set()
                if entered.is_set():
                    exited.wait()

    def test_persistent_stall_has_one_outstanding_operation_and_recovers(self):
        popen, finish = subprocess.Popen, music.Encoder.finish
        reference = self.output([], 16)[0]
        for stage in ("controls", "launch", "bed"):
            clock, stalled, release = Clock(), [], threading.Event()
            opened = {}

            def block(kind):
                if (stage == kind and clock() >= 2 and not release.is_set()
                        and threading.current_thread().name.startswith("partyline-")):
                    stalled.append(threading.current_thread())
                    clock.now += mux.FRAME_MS/1000 + sender._TAG_TICK
                    release.wait()
                    return True
                return False

            def controls():
                if block("controls"):
                    return music.Levels(0, 0, True, True)  # Late, never reusable.
                return NORMAL

            def launch(*args, **kwargs):
                block("launch")
                child = popen(*args, **kwargs)
                opened[child] = clock()
                return child

            def encode(job, *args):
                block("bed")
                frames = finish(job, *args)
                # Model a cold encoder that cannot meet the next picture
                # after process creation becomes available again.
                if stage == "launch" and release.is_set() and opened[job.job] == clock():
                    clock.now += mux.FRAME_MS/1000 + sender._TAG_TICK
                return frames

            def resume():
                release.set()
                for thread in stalled:
                    thread.join()

            def hold(t):
                if t >= 12 and not release.is_set():
                    resume()
                return False

            with self.subTest(stage=stage), patch.object(subprocess, "Popen", launch), \
                    patch.object(music.Encoder, "finish", encode):
                try:
                    pcm, _, _ = self.output([], 16, controls, hold, clock)
                    self.assertEqual(len(stalled), 1)
                    self.assertFalse(any(pcm[9*HZ:11*HZ]))
                    self.assertTrue(pcm[15*HZ:] == reference[15*HZ:])
                finally:
                    resume()

    def test_worker_start_failure_does_not_lose_the_output_or_encoders(self):
        start, init = threading.Thread.start, music.Encoder.__init__
        for stage in ("controls", "bed", "camera", "launch", "all"):
            clock, encoders, refused = Clock(), [], []

            def opened(job, *args, **kwargs):
                init(job, *args, **kwargs)
                encoders.append(job)

            def submit(thread):
                if 2 <= clock() < 6 and thread.name.startswith("partyline-"):
                    if stage == "all" or (not refused and thread.name == f"partyline-{stage}"):
                        refused.append(thread.name)
                        raise RuntimeError("synthetic worker start failure")
                return start(thread)

            with self.subTest(stage=stage), patch.object(music.Encoder, "__init__", opened), \
                    patch.object(threading.Thread, "start", submit):
                pcm, _, _ = self.output([(1, "WORLD", "WORLD", 100)], 8, clock=clock)
                self.assertTrue(refused)
                self.assertTrue(any(pcm[7*HZ:]))
                for encoder in encoders:
                    self.assertIsNotNone(encoder.job.poll())
                    self.assertTrue(encoder.pcm.closed)
                    if encoder.audio:
                        self.assertTrue(encoder.audio.closed)

    def test_actual_output_stall_is_still_a_transport_loss(self):
        clock, events = Clock(), []
        window = clock.window()

        class Slow:
            def __init__(self, *_):
                pass

            def put(self, data, *, begin):
                if begin() and not data.startswith(mux.HEADER):
                    clock.now += mux.BLOCK_MS/1000 + mux.FRAME_MS/1000
                return True

            def close(self):
                pass

        def record(*args):
            events.append(args)
            if args[0] == "transport lost":
                window.ended = True

        with patch.object(mux, "STANDBY_SHA", sha256(self.slate).hexdigest()):
            sender.broadcast(secret(), self.slate, {}, window, record,
                             mix=music.Mixer(self.pcm, lambda: NORMAL), connect=Slow)
        self.assertIn(("transport lost", "TimeoutError", 0.), events)

    def test_music_edits_preserve_the_continuous_game_at_every_phase(self):
        for cut in (4, 6, 8, 10):
            for db in (0, -6):
                plan = [(cut-3, "WORLD", "WORLD", 100)]
                after = music.Levels(-6, db, True, False)
                clean, video, _ = self.output(plan, cut+2, lambda: after)
                for muted in (True, False):
                    clock = Clock()

                    def controls():
                        return music.Levels(0, db, muted, False) if clock() < cut else after

                    with self.subTest(cut=cut, db=db, muted=muted):
                        pcm, pictures, _ = self.output(plan, cut+2, controls, clock=clock)
                        self.assertTrue(pictures == video)
                        self.assertTrue(pcm[cut*HZ:] == clean[cut*HZ:])
                        if muted:
                            self.assertTrue(pcm == clean)
                        else:
                            self.assertNotEqual(pcm[:cut*HZ], clean[:cut*HZ])

    def test_mute_has_no_decoded_overlap_at_any_block_phase(self):
        for cut in (2, 4, 6, 8, 10):
            for active in (False, True):
                if cut == 2 and active:
                    continue  # First picture is always standby.
                with self.subTest(cut=cut, active=active):
                    clock = Clock()
                    plan = [(cut-3, "WORLD", "WORLD", 100)] if active else []

                    def controls():
                        return NORMAL if clock() < cut else music.Levels(0, 0, True, True)

                    pcm, _, _ = self.output(plan, cut+2, levels=controls, clock=clock)
                    self.assertTrue(any(pcm[(cut-1)*HZ:cut*HZ]))
                    self.assertFalse(any(pcm[cut*HZ:]))

    def test_malformed_update_mutes_both_tracks_at_the_picture(self):
        with tempfile.TemporaryDirectory() as tmp:
            host = cli.Host(Path(tmp).resolve())
            root = cli.create(host.assets)
            path = root / "mix.json"
            path.write_text(json.dumps(dict(music=True, musicDb=0, gameDb=0,
                                            muteMusic=False, muteGame=False)))
            path.chmod(0o600)
            track = root / "music.wav"
            with wave.open(str(track), "wb") as f:
                f.setparams((1, 2, HZ, 0, "NONE", ""))
                f.writeframes(self.pcm)
            track.chmod(0o600)
            mix = cli.program_mix(host)
            clock = Clock()

            def controls():
                if clock() == 4:
                    new = root / "new"
                    new.write_text("{}")
                    new.chmod(0o600)
                    new.replace(path)
                return mix.controls()

            pcm, _, _ = self.output([(1, "WORLD", "WORLD", 100)], 6, controls, clock=clock)
            self.assertGreater(tone_level(pcm[3*HZ:4*HZ], TONE["WORLD"]), 2500)
            self.assertFalse(any(pcm[4*HZ:]))

    def test_failed_camera_mix_cuts_both_tracks_without_a_link_retry(self):
        finish = music.Encoder.finish

        def reject(job, count, bed=None, game=()):
            if game:
                job.close()
                raise OSError("private encoder failure")
            return finish(job, count, bed, game)

        with patch.object(music.Encoder, "finish", reject):
            pcm, pictures, _ = self.output([(1, "WORLD", "WORLD", 100)], 4)
        clean, standby, _ = self.output([], 4)
        self.assertTrue(pcm == clean)
        self.assertTrue(pictures == standby)

    def test_camera_encoder_start_failure_keeps_the_music(self):
        encoder = music.Encoder

        def unavailable(*args, **kwargs):
            if kwargs.get("camera"):
                raise OSError("camera encoder unavailable")
            return encoder(*args, **kwargs)

        with patch.object(music, "Encoder", side_effect=unavailable):
            pcm, pictures, _ = self.output([(1, "WORLD", "WORLD", 100)], 6)
        bed, standby, _ = self.output([], 6)
        self.assertTrue(pcm == bed)
        self.assertEqual(pictures, standby)

    def test_full_scale_bed_leaves_headroom_for_decoded_camera_cuts(self):
        with patch.object(self, "pcm", score(32767)):
            for start in (2, 4, 6, 8):
                with self.subTest(start=start):
                    plan = [(start-1, "WORLD", "WORLD", 100)]
                    pcm, _, _ = self.output(plan, start+6)
                    self.assertLess(max(map(abs, pcm)), 32767)
                    active = pcm[(start+1)*HZ:(start+2)*HZ]
                    self.assertGreater(tone_level(active, TONE["WORLD"]), 1000)

    def test_hold_withdraws_game_only(self):
        plan = [(1, "WORLD", "WORLD", 100)]
        pcm = self.output(plan, 4, hold=lambda t: t >= 2.55)[0]
        bed = self.output([], 4)[0]
        self.assertTrue(any(bed))
        self.assertNotEqual(pcm[:int(2.55*HZ)], bed[:int(2.55*HZ)])
        self.assertTrue(pcm[2550*48:] == bed[2550*48:])


if __name__ == "__main__":
    unittest.main()
