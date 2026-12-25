from dataclasses import replace
from fractions import Fraction
import json
import os
import socket
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from spectator.audio_capture import GameAudio, OutputQuantum
from spectator.gpu_audio import TimestampedGameAudio, capture_argv, mux_plan, parse_audio_probe


def probe(pts=(1700000000000, 1700000000021, 1700000000045)):
    return {"streams": [{"codec_name": "pcm_s16le", "sample_rate": "48000", "channels": 2,
                         "time_base": "1/1000"}],
            "packets": [{"pts": str(value)} for value in pts]}


def quantum(stream, left, right, raw):
    def bounds(pair):
        ns = pair * 1_000_000_000
        return (ns + 47_999) // 48_000, (ns + 47_999) // 48_000 + 1
    return OutputQuantum(stream, (left + 7, right + 7),
                         bounds(left), bounds(right), raw, right + 7)


class SceneAudioTest(unittest.TestCase):
    def test_renderer_packets(self):
        from spectator.audio_capture import scene_pcm

        stream = object()
        first = quantum(stream, 8, 11, b"x" * 8 + b"0123")
        last = quantum(stream, 11, 96012, b"a" * 384004)
        self.assertEqual(scene_pcm([first, last], stream, 10), (b"0123" + b"a" * 383996, 7))
        for bad in (replace(last, stream=object()), quantum(stream, 12, 96013, last.pcm),
                    quantum(stream, 10, 96011, last.pcm), replace(last, pcm=b"a"),
                    replace(last, closed_through=96018), replace(last, graph=(19, 96020)),
                    replace(last, start_ns=(1, 1_000_000)), replace(last, end_ns=(1, 1)),
                    (stream, 11, 96012, last.pcm)):
            self.assertIsNone(scene_pcm([first, bad], stream, 10))
        rendered = b"abcd" + bytes(383996)
        self.assertEqual(scene_pcm([quantum(stream, 10, 96010, rendered)], stream, 10), (rendered, 7))
        self.assertIsNone(scene_pcm([first], stream, 10))
        silence = [quantum(stream, 10, 96010, bytes(384000))]
        self.assertIsNone(scene_pcm(silence, stream, 10))
        self.assertEqual(scene_pcm(silence, stream, 10, 7), (bytes(384000), 7))

    @patch("spectator.scene_blocks._checked", return_value=("WORLD", "generation"))
    def test_cut(self, checked):
        from spectator.gpu_audio import SceneAudio, _RendererBuffer, _binding

        status = dict(sceneAudio=dict(epoch="f"*32, state="isolated"),
                      firstFrameUtcBoundsNs=[1, 2001], lastFrameUtcBoundsNs=[13*10**9, 13*10**9+2000],
                      firstCoveredSequence=1, lastCoveredSequence=100)
        sample = SimpleNamespace(status=status, through_ns=14*10**9, until="owner-stop",
                                 lane="WORLD", map_id=0, view=object(), bridge_pid=None)
        rows = tuple((i+1, i*33000, 10**10-2000+i*33000000, 10**10+i*33000000, i) for i in range(60))
        args = sample, "a"*32, 0, 10, rows
        empty = SceneAudio()
        self.assertFalse(empty.attach(sample, args[1], 10))
        self.assertFalse(empty.wait_revoked())
        self.assertIsNone(empty.cut(*args))  # Status alone cannot qualify.
        stream = object()  # No resolve or packet-read methods on the consumer path.
        data = b"p"*384000
        packets = [quantum(stream, 480000, 576000, data)]

        # Exercise the native wire without starting a reader or a device.
        from spectator.gpu_audio import _NativeReader
        tx, rx = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        with tx, rx, patch.dict(status, launcherPid=20, rendererPid=21,
                               sceneAudio=dict(epoch="f"*32, state="isolated", helperPid=os.getpid())):
            buf = _RendererBuffer(stream, None)
            sound = SceneAudio(renderer=buf)
            reader = sound._native = _NativeReader(rx, 20, buf)
            for i in range(4):
                ns = 10**10 + i * 500_000_000
                tx.send(reader.header.pack(24000*i, ns, ns+1, 24000, 20, 21) + data[:96000])
                reader.consume(reader.receive())
                if i == 0:
                    self.assertTrue(sound.attach(sample, args[1], 10))
            result = sound.cut(*args)
            self.assertEqual(result.pcm, data)
            self.assertTrue(sound.current(result, *args))
            tx.close()
            reader.watch()
            self.assertTrue(sound.revoked)
            self.assertEqual(sound.reason, "the recorder closed its sound channel")
            self.assertFalse(sound.current(result, *args))

        # 24 Dec: sound ended 69 times in a day and no log said which check did it.
        tx, rx = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        with tx, patch.dict(status, launcherPid=20, rendererPid=21):
            buf = _RendererBuffer(stream, None)
            sound = SceneAudio(renderer=buf)
            reader = sound._native = _NativeReader(rx, 20, buf)
            for tick in (0, 96000):  # More of the graph is missing than silence may cover.
                ns = 10**10 + tick // 48 * 1_000_000
                tx.send(reader.header.pack(tick, ns, ns+1, 24000, 20, 21) + data[:96000])
            reader.run()
            self.assertTrue(buf.revoked)
            self.assertEqual(sound.reason, "lost output interval")
            buf.invalidate(reason="later")
            self.assertEqual(sound.reason, "lost output interval")
        tx, rx = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        with tx:
            buf = _RendererBuffer(stream, None)
            sound = SceneAudio(renderer=buf)
            tx.send((123).to_bytes(4, "little"))
            _NativeReader(rx, 20, buf).run()
            self.assertEqual(sound.reason, "the sound helper stopped at line 123")

        # 25 Dec: the graph clock slips a sample every 22 minutes, and a busy
        # machine reads it late or misses a quantum. None of it ends the sound.
        tx, rx = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        with tx, rx, patch.dict(status, launcherPid=20, rendererPid=21,
                               sceneAudio=dict(epoch="f"*32, state="isolated", helperPid=os.getpid())):
            buf = _RendererBuffer(stream, None)
            sound = SceneAudio(renderer=buf)
            reader = sound._native = _NativeReader(rx, 20, buf)
            #        graph tick, clock slip in ns, clock uncertainty in ns
            for i, (tick, slip, width) in enumerate((
                    (0, 0, 1), (24000, -30_000, 1), (48000, 0, 3_000_000), (84000, 0, 1),
                    (108000, 0, 1), (132000, 0, 1), (156000, 0, 1), (180000, 0, 1))):
                ns = 10**10 + tick * 1_000_000_000 // 48_000 + slip
                tx.send(reader.header.pack(tick, ns, ns+width, 24000, 20, 21) + data[:96000])
                reader.consume(reader.receive())
                if i == 0:
                    self.assertTrue(sound.attach(sample, args[1], 10))
            # Two blocks finished before the camera asked for the first one.
            self.assertFalse(buf.revoked)
            self.assertEqual([buf.pending.sequence] + [b.sequence for b in buf.waiting], [0, 1])
            result = sound.cut(*args)
            self.assertEqual(result.pcm, data[:4*72000] + bytes(4*12000) + data[:4*12000])
            self.assertEqual((buf.pending.sequence, len(buf.waiting)), (1, 0))
            moved = 10**10 + 204000 * 1_000_000_000 // 48_000 + 50_000_000
            tx.send(reader.header.pack(204000, moved, moved+1, 24000, 20, 21) + data[:96000])
            with self.assertRaisesRegex(ValueError, "moved graph clock"):
                reader.consume(reader.receive())

        def prepared():
            binding = _binding(sample, args[1], 10)
            buf = _RendererBuffer(stream, binding[:-2])
            sound = SceneAudio(renderer=buf)
            self.assertTrue(sound.attach(sample, args[1], 10))
            self.assertEqual(buf.wait_binding(), binding)
            self.assertTrue(buf.publish(stream, binding, 0, packets))
            return sound, buf

        binding = _binding(sample, args[1], 10)
        buf = _RendererBuffer(stream, binding[:-2])
        orphan = SceneAudio(renderer=buf)
        with patch.object(sample, "map_id", 1):
            self.assertFalse(orphan.attach(sample, args[1], 11))
        self.assertIsNone(buf.wait_binding())
        self.assertTrue(buf.revoked)
        sound, buf = prepared()
        duplicate = SceneAudio(renderer=buf)
        self.assertFalse(duplicate.attach(sample, args[1], 10))
        self.assertIsNone(duplicate.cut(*args))
        duplicate.invalidate()
        self.assertIsNotNone(sound.cut(*args))
        buf.invalidate()
        self.assertTrue(sound.revoked)
        self.assertTrue(sound.wait_revoked())

        for field, change in (("discardThroughSequence", 1), ("lastCoveredSequence", 50),
                              ("sceneAudio", dict(epoch="f"*32, state="muted"))):
            sound, buf = prepared()
            with patch.dict(status, {field: change}):
                self.assertIsNone(sound.cut(*args))
            self.assertTrue(sound.revoked)
        for bad in (None, False, 0.0, 1, 489):
            sound, buf = prepared()
            with patch.object(sample, "map_id", bad):
                self.assertIsNone(sound.cut(*args))
            self.assertIsNone(buf.pending)
            sound, buf = prepared()
            result = sound.cut(*args)
            self.assertEqual(result.pcm, data)
            self.assertTrue(sound.current(result, *args))
            with patch.object(sample, "map_id", bad):
                self.assertFalse(sound.current(result, *args))
            self.assertFalse(sound.current(result, *args))
        for lane, mid in (("INSTANCE", 429), ("PVP", 489), ("PVP", 529), ("PVP", 30)):
            # Exercise the audio policy independently of the camera allowlist.
            with patch.dict(vars(sample), lane=lane, map_id=mid, west_verified=True, bridge_pid=7):
                sound, buf = prepared()
                result = sound.cut(*args)
                self.assertTrue(sound.current(result, *args))
                if lane == "INSTANCE":
                    sample.west_verified = False
                else:
                    sample.bridge_pid = None
                self.assertFalse(sound.current(result, *args))
        sound, buf = prepared()
        result = sound.cut(*args)
        self.assertFalse(sound.current(result, sample, "b"*32, *args[2:]))
        self.assertFalse(sound.current(result, *args))

        sound, buf = prepared()
        result = sound.cut(*args)
        self.assertTrue(buf.publish(stream, buf.binding, 1, [quantum(stream, 576000, 672000, data)]))
        sound.invalidate()
        self.assertIsNone(buf.pending)
        self.assertFalse(sound.current(result, *args))

        sound, buf = prepared()
        result = sound.cut(*args)

        # Correct byte count and UTC interval, but a one-pair graph skip.
        skipped = replace(quantum(stream, 576000, 672000, data), graph=(576008, 672008), closed_through=672008)
        self.assertFalse(buf.publish(stream, buf.binding, 1, [skipped]))
        self.assertTrue(sound.revoked)
        self.assertFalse(sound.current(result, *args))

        sound, buf = prepared()
        result = sound.cut(*args)

        def interrupted():
            self.assertTrue(sound.current(result, *args))
            sound.invalidate()
            yield quantum(stream, 576000, 672000, data)

        self.assertFalse(buf.publish(stream, buf.binding, 1, interrupted()))
        self.assertTrue(sound.revoked)
        self.assertIsNone(buf.pending)
        self.assertFalse(sound.current(result, *args))


class TimestampedGameAudioTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.work = Path(temp.name)
        self.base_env = {"PULSE_SERVER": "unix:/unrelated", "PULSE_COOKIE": "not-copied",
                         "LD_LIBRARY_PATH": "/normal/libraries"}
        self.audio = TimestampedGameAudio(self.work, self.base_env, "ffmpeg-fixture", "ffprobe-fixture",
                                          library_path="/audio/libraries")
        self.addCleanup(shutil.rmtree, self.audio.root, True)

    def start_capture(self):
        with patch.object(GameAudio, "start") as start:
            self.audio.start(Mock(), Mock())
            start.assert_called_once()
        self.process = Mock(poll=Mock(return_value=None))
        self.spawn = Mock(return_value=self.process)
        self.audio.start_capture(self.spawn)
        self.audio.output.touch()
        (self.work / "audio-encoder.log").write_text("")

    def finish(self, *, code=255, error=None, still_running=False):
        def stop(process, signum, timeout):
            self.assertIs(process, self.process)
            self.assertEqual((signum, timeout), (signal.SIGINT, 10))
            if not still_running:
                self.process.poll.return_value = code
            return {"action": "SIGINT", "returncode": None if still_running else code,
                    **({"error": error} if error else {})}
        with patch.object(self.audio, "inspect", return_value=parse_audio_probe(probe())):
            return self.audio.finish_capture(Mock(side_effect=stop))

    def test_capture_uses_only_private_monitor_with_demux_clock(self):
        self.start_capture()
        role, argv, log, env = self.spawn.call_args.args
        self.assertEqual((role, log), ("audio_encoder", "audio-encoder.log"))
        self.assertEqual(argv, capture_argv("ffmpeg-fixture", self.audio.pulse, self.audio.output))
        self.assertIn(f"unix:{self.audio.pulse}", argv)
        self.assertEqual(argv[argv.index("-i") + 1], "wb_game.monitor")
        self.assertEqual(argv[argv.index("-wallclock") + 1], "1")
        self.assertIn("-copyts", argv)
        self.assertNotIn("-use_wallclock_as_timestamps", argv)
        self.assertEqual(env["LD_LIBRARY_PATH"], "/audio/libraries")
        self.assertEqual(self.audio.plumbing["LD_LIBRARY_PATH"], "/normal/libraries")
        renderer = self.audio.renderer_environment(self.base_env)
        self.assertEqual(renderer["LD_LIBRARY_PATH"], "/normal/libraries")
        self.assertNotIn("PULSE_COOKIE", renderer)
        self.assertEqual(renderer["PULSE_SERVER"], f"unix:{self.audio.pulse}")
        self.assertEqual(self.base_env["PULSE_SERVER"], "unix:/unrelated")

    def test_capture_refuses_unready_duplicate_and_existing_output(self):
        with self.assertRaises(RuntimeError):
            self.audio.start_capture(Mock())
        self.audio.graph_ready = True
        self.audio.output.symlink_to(self.work / "absent")
        with self.assertRaises(RuntimeError):
            self.audio.start_capture(Mock())
        self.audio.output.unlink()
        self.audio.start_capture(Mock())
        with self.assertRaises(RuntimeError):
            self.audio.start_capture(Mock())

    def test_inspection_is_local_bounded_and_reports_irregular_packet_pts(self):
        self.audio.output.touch()
        result = SimpleNamespace(returncode=0, stdout=json.dumps(probe()))
        with patch("spectator.gpu_audio.subprocess.run", return_value=result) as run:
            facts = self.audio.inspect()
        self.assertTrue(facts["trackReady"])
        self.assertFalse(facts["audibleSoundQualified"])
        self.assertEqual((facts["firstPtsUs"], facts["lastInspectedPtsUs"]),
                         ("1700000000000000", "1700000000045000"))
        argv = run.call_args.args[0]
        self.assertEqual(argv[0], "ffprobe-fixture")
        self.assertEqual(argv[argv.index("-read_intervals") + 1], "%+#8")
        self.assertEqual(argv[-1], str(self.audio.output))
        self.assertEqual(run.call_args.kwargs["timeout"], 5)
        self.assertEqual(run.call_args.kwargs["env"]["LD_LIBRARY_PATH"], "/audio/libraries")
        self.assertEqual(run.call_args.kwargs["stdin"], subprocess.DEVNULL)

    def test_malformed_failed_and_incomplete_probe_never_qualify_audio(self):
        with patch("spectator.gpu_audio.subprocess.run") as run:
            self.assertFalse(self.audio.inspect()["trackReady"])
            run.assert_not_called()
        self.audio.output.touch()
        for result in (SimpleNamespace(returncode=1), SimpleNamespace(returncode=0, stdout="{"),
                       SimpleNamespace(returncode=0, stdout=json.dumps(probe((1, 1)))),
                       SimpleNamespace(returncode=0, stdout="null")):
            with self.subTest(result=result), patch("spectator.gpu_audio.subprocess.run", return_value=result):
                self.assertFalse(self.audio.inspect()["trackReady"])
        with patch("spectator.gpu_audio.subprocess.run", side_effect=subprocess.TimeoutExpired("probe", 5)):
            self.assertFalse(self.audio.inspect()["trackReady"])

    def test_flush_is_idempotent_and_leaves_graph_owned_by_caller(self):
        self.start_capture()
        with patch.object(GameAudio, "release") as release:
            terminal = self.finish()
            self.assertFalse(terminal["failed"])
            self.assertFalse(terminal["audibleSoundQualified"])
            self.assertFalse(terminal["synchronizationQualified"])
            self.assertTrue(self.audio.root.is_dir())
            repeated = Mock()
            self.assertIs(self.audio.finish_capture(repeated), terminal)
            repeated.assert_not_called()
            release.assert_not_called()
        self.assertEqual(set(terminal["outcomes"]),
                         {"audio_encoder_flush", "audio_track", "audio_timing"})

    def test_latency_fallback_and_logged_errors_are_retained_as_failure(self):
        for warning in ("[warning] pa_stream_get_latency() failed", "[error] encoder failed", "[fatal] mux failed"):
            with self.subTest(warning=warning):
                self.audio.terminal = None
                self.audio.encoder = None
                self.audio.output.unlink(missing_ok=True)
                self.start_capture()
                (self.work / "audio-encoder.log").write_text(warning)
                result = self.finish()
                self.assertTrue(result["failed"])
                self.assertTrue(result["outcomes"]["audio_track"]["trackReady"])
                self.assertEqual(result["outcomes"]["audio_timing"]["latencyQueryWarningObserved"],
                                 "pa_stream_get_latency" in warning)

    def test_early_exit_and_failed_or_incomplete_flush_fail_without_graph_cleanup(self):
        for early, code, error, running in ((True, 0, None, False), (False, 1, None, False),
                                           (False, 255, "timeout", False), (False, None, None, True)):
            with self.subTest(early=early, code=code, error=error, running=running):
                self.audio.terminal = None
                self.audio.encoder = None
                self.audio.output.unlink(missing_ok=True)
                self.start_capture()
                if early:
                    self.process.poll.return_value = 0
                result = self.finish(code=code, error=error, still_running=running)
                self.assertTrue(result["failed"])
                self.assertTrue(self.audio.root.is_dir())
                if running:
                    self.assertNotIn("audio_track", result["outcomes"])


class GPUAudioClockTest(unittest.TestCase):
    def plan(self, **values):
        return mux_plan("/run/video.mkv", "/run/audio.mka", "/run/final.mkv",
                        gpu_origin_monotonic_us=900000000, gpu_wall_before_us=1700000000000000,
                        gpu_wall_after_us=1700000000000003, **values)

    def test_common_origin_preserves_epoch_precision_and_irregular_gaps(self):
        plan = self.plan(audio_first_pts_us="1699999999976001", ffmpeg="fixture-ffmpeg")
        argv, clock = plan["argv"], plan["clockMapping"]
        self.assertEqual(argv[0], "fixture-ffmpeg")
        self.assertEqual([argv[i + 1] for i, value in enumerate(argv) if value == "-itsoffset"],
                         ["0.024000", "-1699999999.976001"])
        self.assertEqual(clock["originUncertaintyUs"], "2")
        self.assertFalse(clock["clockStabilityQualified"])
        video_pts = [0, 33333, 100000, 1090000]
        audio_pts = [1699999999976001, 1700000000000001, 1700000000045001]
        for pts, offset in ((video_pts, clock["videoInputOffsetUs"]),
                            (audio_pts, clock["audioInputOffsetUs"])):
            mapped = [Fraction(point) + Fraction(offset) for point in pts]
            self.assertEqual([b - a for a, b in zip(mapped, mapped[1:])],
                             [b - a for a, b in zip(pts, pts[1:])])
        self.assertIn("-copyts", argv)
        self.assertEqual(argv[argv.index("-c:v") + 1], "copy")
        self.assertEqual(argv[argv.index("-c:a") + 1], "aac")
        self.assertFalse({"-shortest", "-r", "-framerate", "-start_at_zero", "-vsync", "-fps_mode"} & set(argv))
        self.assertIn("AAC priming", clock["limitations"])

    def test_video_earlier_than_audio_keeps_its_origin(self):
        plan = self.plan(audio_first_pts_us=1700000000000042)
        self.assertEqual(plan["clockMapping"]["masterOriginWallUs"], "1700000000000001")
        self.assertEqual(plan["clockMapping"]["videoInputOffsetUs"], "0")

    def test_invalid_clocks_and_alias_media_paths_refuse(self):
        for pts in (1.5, 1700000000000000.0, True, "1/2", -1):
            with self.subTest(pts=pts), self.assertRaises(ValueError):
                self.plan(audio_first_pts_us=pts)
        with self.assertRaises(ValueError):
            mux_plan("relative.mkv", "/run/audio.mka", "/run/final.mkv",
                     gpu_origin_monotonic_us=1, gpu_wall_before_us=2, gpu_wall_after_us=3,
                     audio_first_pts_us=4)
        with self.assertRaises(ValueError):
            mux_plan("/run/video.mkv", "/run/audio.mka", "/run/video.mkv",
                     gpu_origin_monotonic_us=1, gpu_wall_before_us=3, gpu_wall_after_us=2,
                     audio_first_pts_us=4)

    def test_invalid_track_format_timebase_and_nonadvancing_timestamps_refuse(self):
        for value in (probe((1, 1)), probe((2, 1))):
            with self.assertRaises(ValueError):
                parse_audio_probe(value)
        for field, value in (("time_base", "0"), ("time_base", "1/0"), ("codec_name", "aac"),
                             ("sample_rate", "44100"), ("channels", 1)):
            data = probe()
            data["streams"][0][field] = value
            with self.subTest(field=field), self.assertRaises(ValueError):
                parse_audio_probe(data)
        self.assertFalse(parse_audio_probe(probe((1,)))["trackReady"])


if __name__ == "__main__":
    unittest.main()
