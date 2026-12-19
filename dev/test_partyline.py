"""Media-clock and failure-injection tests. Never connect to any live service."""
import hashlib
import os
from pathlib import Path
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from partyline import link, mux, release, sender, terminal, worker
from test_partyline_mux import clip

SLATE = clip(160, 375)
PROGRAM = clip()


def secret():
    return bytearray(b"local_test_stream")


def memory_sink():
    sink = Mock()

    def put(payload, *, begin, resume=None):
        if not begin():
            return False
        sink.write(payload)
        return True

    sink.return_value.put.side_effect = put
    return sink


class Clock:
    now = 0.

    def __call__(self):
        return self.now

    def sleep(self, delta):
        self.now += delta

    def window(self, seconds=100, allowance=5_000_000, guard=lambda: True):
        return sender.Window(seconds, allowance, guard, clock=self, wall=self, sleep=self.sleep)


class Sender(unittest.TestCase):
    def setUp(self):
        pin = patch.object(mux, "STANDBY_SHA", hashlib.sha256(SLATE).hexdigest())
        pin.start()
        self.addCleanup(pin.stop)
        self.t = Clock()
        self.key = secret()
        self.events = []
        self.splicer = mux.Splicer(SLATE)
        self.feed = sender.Feed(self.splicer, self.t, self.t)

    def log(self, *args):
        self.events.append((self.t(), *args))

    def offer(self, n, age=35):
        self.feed.offer(sender.Verified(n, self.t()-age, PROGRAM), self.feed.epoch)

    def test_outlasts_source_and_reconnects_with_new_idr_without_overlap(self):
        connections = []
        clock = self.t

        class Sink:
            closed = False

            def __init__(self, key, check):
                if connections and not connections[-1].closed:
                    raise AssertionError("overlapping outputs")
                self.data = bytearray()
                self.number = len(connections)
                connections.append(self)

            def put(self, payload, *, begin, resume=None):
                if not begin():
                    return False
                if self.number == 0 and clock() >= 44:
                    raise ConnectionResetError
                self.data.extend(payload)
                return True

            def close(self):
                self.closed = True

        sender.broadcast(self.key, SLATE, None, self.t.window(seconds=51), self.log, connect=Sink)
        self.assertFalse(any(self.key))
        self.assertEqual([r[0] for r in self.events if r[1] == "transport opened"], [0, 44])
        self.assertEqual(len(connections), 2)
        for sink, count in zip(connections, (880, 140)):
            self.assertTrue(sink.closed)
            rows = list(mux.tags(bytes(sink.data)))
            self.assertEqual(rows[:2], [(k, 0, self.splicer.config[k]) for k in (9, 8)])
            pics = [(ms, raw) for k, ms, raw in rows[2:] if k == 9]
            self.assertEqual([t for t, _ in pics], list(range(0, count*50, 50)))
            self.assertTrue(mux.idr(pics[0][1]))
            self.assertTrue(all(raw == self.splicer.silence for k, _, raw in rows[2:] if k == 8))

    def test_open_failures_have_bounded_backoff_and_stop(self):
        times = []

        def fail(key, check):
            times.append(self.t())
            raise TimeoutError("private reason")

        w = self.t.window(guard=lambda: self.t() < 17)
        sender.broadcast(self.key, SLATE, None, w, self.log, connect=fail)
        self.assertEqual(times, [0, 0, .5, 1.5, 3.5, 7.5, 12.5])
        self.assertNotIn("private", repr(self.events))
        self.assertFalse(any(self.key))
        self.assertTrue(w.ended)

    def test_budget_charges_failed_attempts_and_never_resets(self):
        fail = Mock(side_effect=BrokenPipeError)
        w = self.t.window(allowance=65536*2+5)
        sender.broadcast(self.key, SLATE, None, w, self.log, connect=fail)
        self.assertEqual(fail.call_count, 2)
        self.assertEqual(w.remaining, 5)
        self.assertEqual(w.attempted, 2 * 65536)
        self.assertTrue(w.ended)

    def test_only_explicit_ongoing_youtube_can_omit_both_limits(self):
        for until, allowance, mode in (
                (None, None, False), (None, 10, False), (0, 1, False),
                (10, None, False), (10, 0, False), (float("inf"), 1, False),
                (None, 10, True), (10, None, True), (10, 10, True), (None, None, 1)):
            with self.subTest(until=until, allowance=allowance, mode=mode), self.assertRaises(ValueError):
                sender.Window(until, allowance, lambda: True, wall=self.t, youtube_ongoing=mode)
        with self.assertRaises(ValueError):
            sender.Window(None, None, None, youtube_ongoing=True)
        w = self.t.window(seconds=5, allowance=10)
        w.check(10)
        with self.assertRaises(sender.Ended):
            w.check(1)
        self.assertEqual((w.attempted, w.remaining), (10, 0))

    def test_ongoing_meter_has_no_sentinel_and_latches_revocation(self):
        guard = Mock(return_value=True)
        w = sender.Window(None, None, guard, clock=self.t, wall=self.t, youtube_ongoing=True)
        self.assertEqual((w.remaining, w.until, w.deadline), (None, None, None))
        self.t.now = 10**9
        w.check(2**65)
        self.assertFalse(w.charge(900, current=lambda: False))
        w.check(17)
        guard.return_value = 1  # Only explicit True gives permission.
        with self.assertRaises(sender.Ended):
            w.check(100)
        guard.return_value = True
        with self.assertRaises(sender.Ended):
            w.check()
        self.assertEqual(w.attempted, 2**65+17)

    def test_ongoing_failed_connect_and_failed_packet_count_once_each(self):
        attempts = []
        guard = Mock(return_value=True)
        w = sender.Window(None, None, guard, clock=self.t, wall=self.t,
                          sleep=self.t.sleep, youtube_ongoing=True)
        sink = Mock()

        def put(data, *, begin):
            self.assertTrue(begin())
            attempts.append(len(data))
            if len(attempts) == 2:
                guard.return_value = False
                raise BrokenPipeError
            return True

        sink.put.side_effect = put
        connect = Mock(side_effect=[TimeoutError, sink])
        sender.broadcast(self.key, SLATE, None, w, self.log, connect=connect)
        self.assertEqual(connect.call_count, 2)
        self.assertEqual(len(attempts), 2)
        self.assertEqual(w.attempted, 2*65536 + sum(attempts))
        self.assertFalse(any(self.key))
        sink.close.assert_called_once()

    def test_ongoing_flv_rollover_keeps_the_session_meter(self):
        w = sender.Window(None, None, lambda: self.t() < 7, clock=self.t, wall=self.t,
                          sleep=self.t.sleep, youtube_ongoing=True)
        sink = memory_sink()
        with patch.object(sender, "_FLV_CLOCK_MS", 6296):
            sender.broadcast(self.key, SLATE, None, w, self.log, connect=sink)
        self.assertEqual(sink.call_count, 2)
        self.assertEqual(sink.return_value.close.call_count, 2)
        attempted = [c.args[0] for c in sink.write.call_args_list]
        self.assertEqual(attempted.count(self.splicer.header), 2)
        self.assertEqual(w.attempted, 2*65536 + sum(map(len, attempted)))

    def test_prompt_and_first_reserve_refuse_a_busy_final_feed_lock(self):
        for reserve in (False, True):
            with self.subTest(reserve=reserve):
                feed = sender.Feed(self.splicer, self.t, self.t)
                for n in (1, 2):
                    feed.offer(sender.Verified(n, -35, PROGRAM), feed.epoch)
                sink = memory_sink()
                window = sender.Window(None, None, lambda: not sink.called, clock=self.t, wall=self.t,
                                       sleep=self.t.sleep, youtube_ongoing=True)
                acquired = False
                lock = feed.lock

                def acquire(check):
                    nonlocal acquired
                    check()
                    acquired = True
                    return secret()

                def attempt(*, blocking):
                    # Contention only on the final, nonblocking sample.
                    if not blocking and acquired == reserve:
                        return False
                    return lock.acquire(blocking=blocking)

                with patch.object(sender, "Feed", return_value=feed), patch.object(feed, "pump"), \
                        patch.object(feed, "lock", wraps=lock) as guard, self.assertRaises(sender.Ended):
                    guard.acquire.side_effect = attempt
                    sender.broadcast(None, SLATE, Mock(), window, self.log, connect=sink, acquire=acquire)
                self.assertEqual(acquired, reserve)
                self.assertTrue(window.ended)
                self.assertEqual(window.attempted, 0)
                sink.assert_not_called()
                sink.write.assert_not_called()

    def test_ongoing_reconnect_in_standby_keeps_meter_and_needs_fresh_pair(self):
        self.offer(1)
        self.offer(2)
        sink = memory_sink()
        window = sender.Window(None, None, lambda: self.t() < 5, clock=self.t, wall=self.t,
                               sleep=self.t.sleep, youtube_ongoing=True)

        def write(data):
            if sink.call_count == 1:
                raise ConnectionResetError
            if self.t() >= 2 and self.feed.high == 2:
                self.offer(3)
                self.offer(4)

        sink.write.side_effect = write
        acquire = Mock(return_value=self.key)
        with patch.object(sender, "Feed", return_value=self.feed), patch.object(self.feed, "pump"):
            sender.broadcast(None, SLATE, Mock(), window, self.log, connect=sink,
                             hold=lambda: sink.called and self.t() < 2, acquire=acquire)
        acquire.assert_called_once()
        self.assertEqual(sink.call_count, 2)
        self.assertEqual([e[1:] for e in self.events if e[1] in ("standby", "program")],
                         [("standby", 0), ("program", 2)])
        self.assertEqual(self.feed.last_selected, 3)
        self.assertEqual(window.attempted, 2*65536 + sum(len(c.args[0]) for c in sink.write.call_args_list))
        self.assertFalse(any(self.key))

    def test_ongoing_source_expiry_cuts_video_and_mutes_held_audio(self):
        def wall():
            return self.t() + (1 if self.t() >= 4 else 0)

        w = sender.Window(None, None, lambda: self.t() < 6, clock=self.t, wall=wall,
                          sleep=self.t.sleep, youtube_ongoing=True)
        feed = sender.Feed(self.splicer, self.t, wall)
        for n, oldest in enumerate((-67, -65), 1):
            feed.offer(sender.Verified(n, oldest+2, PROGRAM, oldest), feed.epoch)
        self.assertTrue(feed.ready())
        sink = memory_sink()
        with patch.object(sender, "Feed", return_value=feed):
            sender.broadcast(self.key, SLATE, None, w, self.log, connect=sink)
        sent = b"".join(c.args[0] for c in sink.write.call_args_list)
        rows = list(mux.tags(sent))[2:]
        self.assertEqual([e[1:] for e in self.events if e[1] in ("standby", "program")],
                         [("standby", 0), ("program", 1), ("standby", 2)])
        self.assertEqual(tuple(v for k, t, v in rows if k == mux.VIDEO and t >= 4000),
                         self.splicer.loop[1].video)
        self.assertEqual([a for k, _, a in rows if k == mux.AUDIO], [self.splicer.silence]*94 +
                         list(self.splicer.program(PROGRAM).audio[:-2]) + [self.splicer.silence]*96)
        self.assertEqual(w.attempted, 65536 + len(sent))
        self.assertFalse(feed.ready())

    def test_failure_of_meter_is_terminal(self):
        w = self.t.window(guard=Mock(side_effect=OSError))
        fail = Mock()
        sender.broadcast(self.key, SLATE, None, w, self.log, connect=fail)
        fail.assert_not_called()
        self.assertTrue(w.ended)

    def test_wall_clock_rollback_does_not_extend_show(self):
        w = sender.Window(25, 3, lambda: True, clock=self.t, wall=lambda: 10-self.t())
        self.t.now = 15
        with self.assertRaises(sender.Ended):
            w.check()

    def test_window_closes_during_permission_or_selection_before_any_charge(self):
        for boundary in ("wall", "boot"):
            for step in ("permission", "selection"):
                with self.subTest(boundary=boundary, step=step):
                    wall, boot = Clock(), Clock()

                    def check(stage):
                        if stage == step:
                            (wall if boundary == "wall" else boot).now = 1
                        return True

                    w = sender.Window(1, 100, lambda: check("permission"), clock=boot, wall=wall)
                    with self.assertRaises(sender.Ended):
                        w.charge(50, current=lambda: check("selection"))
                    self.assertEqual(w.remaining, 100)
                    wall.now = boot.now = 0
                    with self.assertRaises(sender.Ended):
                        w.check()

    def test_stop_or_revocation_inside_last_local_check_prevents_plain_packet(self):
        for control in ("STOP", "revoked"):
            with self.subTest(control=control), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                checks = 0

                def local_clear():
                    nonlocal checks
                    checks += 1
                    if not terminal._clear((root/"STOP",)):
                        return False
                    if checks == 2:
                        (root/control).touch()
                        self.t.sleep(.04)
                    return terminal._clear((root/"session-STOP",))

                window = self.t.window(guard=lambda: terminal._clear((root/"revoked",)))
                window.local_clear = local_clear
                before = window.remaining
                with self.assertRaises(sender.Ended):
                    window.charge(86)
                self.assertEqual(window.remaining, before)
                (root/control).unlink()
                with self.assertRaises(sender.Ended):
                    window.check()

    def test_telemetry_failure_does_not_break_output(self):
        connected = memory_sink()
        sender.broadcast(self.key, SLATE, None, self.t.window(2),
                         Mock(side_effect=BrokenPipeError), connect=connected)
        connected.assert_called_once()
        self.assertGreater(connected.write.call_count, 100)

    def test_wipe_on_failed_setup(self):
        with self.assertRaises(ValueError):
            sender.broadcast(self.key, SLATE[:-1], None, self.t.window(), self.log, connect=Mock())
        self.assertFalse(any(self.key))

    def test_two_fresh_consecutive_blocks_no_replay(self):
        self.offer(1)
        self.assertIsNone(self.feed.take())
        self.offer(3)
        self.assertIsNone(self.feed.take())
        self.offer(4)
        self.assertIsNotNone(self.feed.take())
        epoch = self.feed.epoch
        self.feed.withdraw()
        self.feed.offer(sender.Verified(5, -35, PROGRAM), epoch)
        self.offer(4)
        self.offer(5)
        self.assertIsNone(self.feed.take())
        self.offer(6)
        self.assertIsNotNone(self.feed.take())
        self.t.now += 6
        self.assertIsNone(self.feed.take())

    def test_hold_flushes_unsent_and_needs_new_priming(self):
        for ix in (1, 2):
            self.offer(ix)
        sink = memory_sink()
        paused = Mock(side_effect=[False, True, False, False])
        with patch.object(sender, "Feed", return_value=self.feed):
            sender.broadcast(self.key, SLATE, None, self.t.window(8), self.log,
                             connect=sink, hold=paused)
        self.assertFalse(any(row[1] == "program" for row in self.events))
        self.assertFalse(self.feed.pending)

    def test_startup_rejection_and_timeout_do_not_replay_or_end_the_feed(self):
        stop = threading.Event()
        attempts = []
        observations = []

        def current(n):
            return sender.Verified(n, self.t()-35, PROGRAM)

        def reader():
            attempts.append(self.t())
            if len(attempts) == 1:
                yield current(0)
                yield current(1)
                observations.append(self.feed.take())
                yield current(2)
                observations.append(self.feed.take())
                raise TimeoutError("private verifier failure")
            yield current(2)  # queued before timeout, never eligible again
            yield current(3)
            observations.append(self.feed.take())
            yield current(4)
            observations.append(self.feed.take())
            stop.set()

        def event(*args):
            # A slow status display may run across the next cut.
            self.log(*args)
            observations.append(self.feed.take())

        with patch.object(stop, "wait", side_effect=self.t.sleep):
            self.feed.pump(reader, stop, event)
        self.assertEqual(attempts, [0, .4])
        self.assertEqual(self.events, [(0, "input unavailable", "ValueError"),
                                       (0, "input unavailable", "TimeoutError")])
        block = self.splicer.program(PROGRAM)
        self.assertEqual(observations, [None, None, block, None, None, block])

    def test_program_tail_replaced_only_at_unplanned_cut(self):
        for i in (1, 2):
            self.offer(i)
        sink = memory_sink()
        with patch.object(sender, "Feed", return_value=self.feed):
            sender.broadcast(self.key, SLATE, None, self.t.window(8), self.log, connect=sink)
        data = b"".join(c.args[0] for c in sink.write.call_args_list)
        rows = list(mux.tags(data))[2:]
        self.assertEqual([ms for k, ms, _ in rows if k == mux.VIDEO], list(range(0, 8000, 50)))
        audio = [(ms, raw) for k, ms, raw in rows if k == mux.AUDIO]
        self.assertEqual([ms for ms, _ in audio], [mux.audio_ms(i) for i in range(375)])
        program = list(self.splicer.program(PROGRAM).audio)
        self.assertEqual([raw for _, raw in audio], [self.splicer.silence]*94 +
                         program + program[:-2] + [self.splicer.silence]*95)
        self.assertEqual([row[1:] for row in self.events if row[1] in ("program", "standby")],
                         [("standby", 0), ("program", 1), ("standby", 3)])

    def test_uninterrupted_cut_is_one_worker_attempt_with_three_original_tags(self):
        self.offer(1)
        self.offer(2)
        sink = memory_sink()
        window = self.t.window(6)
        initial = window.remaining
        with patch.object(sender, "Feed", return_value=self.feed):
            sender.broadcast(self.key, SLATE, None, window, self.log, connect=sink)
        frames = [c.args[0] for c in sink.write.call_args_list]
        groups = [worker.packets(data) for data in frames]
        program = self.splicer.program(PROGRAM)
        first, second = [[raw for _, raw in self.splicer.packets(program, n)] for n in (1, 2)]
        slate = [raw for _, raw in self.splicer.packets(self.splicer.loop[0], 0)]
        self.assertEqual([p for group in groups for p in group],
                         [self.splicer.header] + slate + first + second[:-2])
        self.assertEqual([group for group in groups if len(group) > 1],
                         [(first[-2], first[-1], second[0])])
        self.assertEqual(initial - window.remaining, 65536 + sum(map(len, frames)))
        joined = first[-2] + first[-1] + second[0]
        for invalid in (joined[:-1], joined + b"!", first[-2]+first[-1], first[-1]+second[0]):
            with self.assertRaises(ValueError):
                worker.packets(invalid)

    def test_oldest_frame_expires_in_queue_before_first_program_cut(self):
        for age in (68, 69):
            with self.subTest(age=age):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)
                for n in (1, 2):
                    start = 2*(n-1) - age
                    feed.offer(sender.Verified(n, start+2.25, PROGRAM, start), feed.epoch)
                sink = memory_sink()
                events = []
                with patch.object(sender, "Feed", return_value=feed):
                    sender.broadcast(secret(), SLATE, None, clock.window(4),
                                     lambda *e: events.append(e), connect=sink)
                # After the first slate, the first cut is 70 or 71 seconds
                # old. The later block cannot get either track on air alone.
                self.assertNotIn(("program", 1), events)
                sent = b"".join(c.args[0] for c in sink.write.call_args_list)
                expected = self.splicer.header + b"".join(
                    b for pos in range(2) for _, b in self.splicer.packets(self.splicer.loop[pos], pos))
                self.assertEqual(sent, expected)
                self.assertIsNone(feed.take())
                for n in (3, 4):
                    feed.offer(sender.Verified(n, clock()-36 + (n-3)*2, PROGRAM), feed.epoch)
                    self.assertEqual(feed.take() is not None, n == 4)

    def test_fast_return_does_not_restore_held_audio_across_a_break(self):
        for failure in ("withdraw", "gap", "overrun"):
            with self.subTest(failure=failure):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)

                def offer(seq):
                    feed.offer(sender.Verified(seq, clock()-35, PROGRAM), feed.epoch)

                offer(1)
                offer(2)
                sink = memory_sink()

                def change():
                    # The second cut already has two fresh blocks. No full
                    # slate separates the previous and current picture. Inject
                    # this change once even if the hold is sampled again.
                    if clock() == 4 and feed.high == 2:
                        if failure == "withdraw":
                            feed.withdraw()
                        if failure == "overrun":
                            offer(3)
                        offer(4)
                        offer(5)
                    return False

                with patch.object(sender, "Feed", return_value=feed):
                    sender.broadcast(secret(), SLATE, None, clock.window(6),
                                     self.log, connect=sink, hold=change)
                raw = b"".join(c.args[0] for c in sink.write.call_args_list)
                audio = {t: b for k, t, b in mux.tags(raw) if k == mux.AUDIO}
                for t in (3968, 3989):
                    self.assertEqual(audio[t], self.splicer.silence)
                self.assertEqual(audio[4011], self.splicer.program(PROGRAM).audio[0])

    def test_expiry_during_mode_callback_replaces_both_tracks(self):
        for delay in (.25, .5):
            with self.subTest(delay=delay):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)
                for n in (1, 2):
                    oldest = -67.75 + (n-1)*2
                    feed.offer(sender.Verified(n, oldest+2, PROGRAM, oldest), feed.epoch)
                sink = memory_sink()
                def slow(mode, *args):
                    if mode == "program":
                        clock.sleep(delay)
                with patch.object(sender, "Feed", return_value=feed):
                    sender.broadcast(secret(), SLATE, None, clock.window(4), slow, connect=sink)
                raw = b"".join(c.args[0] for c in sink.write.call_args_list)
                self.assertEqual(raw, self.splicer.header + b"".join(
                    b for pos in range(2) for _, b in self.splicer.packets(self.splicer.loop[pos], pos)))

    def test_expiry_during_first_packet_checks_charges_only_slate(self):
        for stall in (1, 2, 3):  # First packet wait and both sides of the standby read.
            with self.subTest(stall=stall):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)
                for n in (1, 2):
                    oldest = -67.75 + (n-1)*2
                    feed.offer(sender.Verified(n, oldest+2, PROGRAM, oldest), feed.epoch)
                checks = []

                def permitted():
                    if feed.primed:
                        checks.append(clock())
                        if len(checks) == stall:
                            clock.sleep(.25)
                    return True

                sink = memory_sink()
                window = clock.window(4, guard=permitted)
                initial = window.remaining
                with patch.object(sender, "Feed", return_value=feed):
                    sender.broadcast(secret(), SLATE, None, window, self.log, connect=sink)
                self.assertGreaterEqual(len(checks), stall)
                raw = b"".join(c.args[0] for c in sink.write.call_args_list)
                self.assertEqual(raw, self.splicer.header + b"".join(
                    b for pos in range(2) for _, b in self.splicer.packets(self.splicer.loop[pos], pos)))
                self.assertEqual(initial - window.remaining, 65536 + len(raw))

    def test_late_hold_mutes_the_previous_tail_and_requires_a_new_pair(self):
        for seq in (1, 2, 3):
            self.offer(seq)

        def hold():
            # Standby starts after selection but before the first held
            # packet, and ends before the next cut.
            return self.feed.last_selected == 2 and self.t() < 5

        sink = memory_sink()
        window = self.t.window(6)
        initial = window.remaining
        with patch.object(sender, "Feed", return_value=self.feed):
            sender.broadcast(self.key, SLATE, None, window, self.log,
                             connect=sink, hold=hold)
        raw = b"".join(c.args[0] for c in sink.write.call_args_list)
        self.assertEqual(self.feed.last_selected, 2)
        self.assertEqual(initial - window.remaining, 65536 + len(raw))
        rows = list(mux.tags(raw))[2:]
        audio = [b for k, _, b in rows if k == mux.AUDIO]
        self.assertEqual(audio, [self.splicer.silence]*94 +
                         list(self.splicer.program(PROGRAM).audio[:-2]) +
                         [self.splicer.silence]*96)
        self.assertEqual(tuple(b for k, t, b in rows if k == mux.VIDEO and t >= 4000),
                         self.splicer.loop[1].video)
        self.assertFalse(self.feed.pending)
        self.assertFalse(self.feed.primed)
        self.assertFalse(hold())
        self.offer(3)  # Queued before the hold, never eligible again.
        self.offer(4)
        self.assertIsNone(self.feed.take())
        self.offer(5)
        self.assertIsNotNone(self.feed.take())

    def test_stop_during_final_standby_read_preempts_picture_and_held_audio(self):
        for control in ("shared", "session", "independent"):
            for cut in (1, 2):
                with self.subTest(control=control, cut=cut), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    session = root / "one"
                    session.mkdir()
                    stops = {"shared": root / "STOP", "session": session / "STOP",
                             "independent": root / "revoked"}
                    clock = Clock()
                    feed = sender.Feed(self.splicer, clock, clock)
                    for n in (1, 2, 3):
                        feed.offer(sender.Verified(n, -40 + 2*n, PROGRAM), feed.epoch)

                    def hold():
                        # STOP appears after the worker is writable, while the
                        # independent STANDBY read still reports a clear path.
                        if feed.last_selected == cut:
                            clock.sleep(.25)
                            stops[control].touch()
                        return not terminal._clear((root / "STANDBY", session / "STANDBY"))

                    sink = memory_sink()
                    window = clock.window(6, guard=lambda: terminal._clear(stops.values()))
                    initial = window.remaining
                    with patch.object(sender, "Feed", return_value=feed):
                        sender.broadcast(secret(), SLATE, None, window, self.log,
                                         connect=sink, hold=hold)
                    self.assertTrue(stops[control].exists())
                    self.assertTrue(window.ended)
                    sink.assert_called_once()
                    expected = [self.splicer.header]
                    expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[0], 0))
                    if cut == 2:
                        first = self.splicer.program(PROGRAM)
                        expected.extend(b for _, b in list(self.splicer.packets(first, 1))[:-2])
                    self.assertEqual(len(sink.write.call_args_list), len(expected))
                    self.assertEqual([c.args[0] for c in sink.write.call_args_list], expected)
                    self.assertEqual(initial - window.remaining, 65536 + sum(map(len, expected)))
                    stops[control].unlink()
                    with self.assertRaises(sender.Ended):
                        window.check()

    def test_cutover_rechecks_the_picture_held_audio_and_both_controls(self):
        # Each case goes through Link's real writable wait. Only its socket
        # and the clocks are simulated. Keep the bytes and the charge total.
        for cause in ("withdraw", "hold", "unreadable", "expiry", "stale tail", "tail expires",
                      "permission hold", "permission error", "permission stop", "permission stall"):
            with self.subTest(cause=cause):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)
                wire = bytearray()
                waiting = checks = 0
                stopped = held = False
                final = cause.startswith("permission")
                cut = 1 if final else 2
                first = {"stale tail": -67.75, "tail expires": -65.75}.get(cause, -40)
                for n, start in enumerate((first, first+2.5), 1):
                    feed.offer(sender.Verified(n, start+2, PROGRAM, start), feed.epoch)

                def hold():
                    nonlocal stopped
                    if not final and clock() == 4 and feed.high == 2 and first == -40:
                        # A fast return after withdrawal has two muted packets
                        # before the first picture of the new selection.
                        feed.withdraw()
                        for n in (4, 5):
                            start = (-65.75 if cause == "expiry" else -35) + (n-4)*2
                            feed.offer(sender.Verified(n, start+2, PROGRAM, start), feed.epoch)
                    if cause == "permission stop" and checks == 2:
                        stopped = True
                    if held and cause in ("unreadable", "permission error"):
                        raise OSError
                    return held

                def permitted():
                    nonlocal checks, held
                    if final and waiting == 1:
                        checks += 1
                        if ((checks == 2 and cause in ("permission hold", "permission error"))
                                or (checks == 3 and cause == "permission stall")):
                            clock.sleep(.25)
                            held = True
                    return not stopped

                def ready(rx, tx, *_):
                    nonlocal waiting, held
                    if tx and clock() >= cut*2:
                        waiting += 1
                        if cause == "stale tail" and waiting == 1:
                            clock.sleep(.5)  # A ended 70.25 s ago. B started 69.75 s ago.
                        if cause == "tail expires" and waiting == 1:
                            clock.sleep(.25)  # A reaches 70 s in the worker wait.
                        if waiting == 3:
                            if cause == "withdraw":
                                feed.withdraw()
                            elif cause == "expiry":
                                clock.sleep(.25)
                            elif cause in ("hold", "unreadable"):
                                held = True
                    return rx, tx, []

                def write(data):
                    wire.extend(data)
                    return len(data)

                def connect(key, check):
                    worker = object.__new__(link.Link)
                    worker.proc, worker.check, worker.sock = None, check, Mock()
                    worker.sock.send.side_effect = write
                    worker.sock.recv.return_value = b"."
                    return worker

                window = clock.window(2*cut+2, guard=permitted)
                initial = window.remaining
                with patch.object(sender, "Feed", return_value=feed), \
                        patch.object(link, "select", SimpleNamespace(select=ready)):
                    sender.broadcast(secret(), SLATE, None, window, self.log,
                                     connect=connect, hold=hold)
                expected = [self.splicer.header]
                expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[0], 0))
                program = self.splicer.program(PROGRAM)
                if cut == 2:
                    prior = list(self.splicer.packets(program, 1))
                    expected.extend(b for _, b in prior[:-2])
                    expected.extend(mux.packet(mux.AUDIO, t, self.splicer.silence)
                                    for t, _ in prior[-2:])
                if cause in ("stale tail", "tail expires"):
                    expected.extend(b for _, b in list(self.splicer.packets(program, 2))[:-2])
                elif cause == "permission stop":
                    self.assertTrue(stopped)
                else:
                    expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[1], cut))
                    self.assertFalse(feed.primed)
                if cause in ("hold", "unreadable", "permission hold", "permission error", "permission stall"):
                    self.assertFalse(feed.pending)
                self.assertEqual(initial - window.remaining, 65536 + sum(map(len, expected)))
                self.assertEqual(bytes(wire), b"".join(len(b).to_bytes(4, "big")+b for b in expected))

    def test_worker_can_stall_or_lose_input_before_first_write(self):
        # Exercise the real worker framing and readiness loop, without a
        # process or socket. A plain in-memory sink skips this last wait.
        for case in ("expiry", "withdrawal", "deadline", "short write",
                     "hold", "hold error", "slow hold"):
            with self.subTest(case=case):
                clock = Clock()
                feed = sender.Feed(self.splicer, clock, clock)
                for n in (1, 2):
                    oldest = -67.75 + (n-1)*2
                    feed.offer(sender.Verified(n, oldest+2, PROGRAM, oldest), feed.epoch)
                wire = bytearray()
                stalled = False

                def ready(rx, tx, *_):
                    nonlocal stalled
                    if tx and feed.primed and not stalled:
                        stalled = True
                        if case == "withdrawal":
                            feed.withdraw()
                        elif case in ("expiry", "deadline"):
                            clock.sleep(.25)
                    return rx, tx, []

                def hold():
                    if stalled and case == "hold error":
                        raise OSError("unavailable standby control")
                    if stalled and case == "slow hold":
                        clock.sleep(.25)  # Expire during the last control read.
                    return stalled and case == "hold"

                def write(data):
                    if case == "short write":
                        data = data[:11]
                    wire.extend(data)
                    return len(data)

                def connect(key, check):
                    worker = object.__new__(link.Link)
                    worker.proc = None
                    worker.check = check
                    worker.sock = Mock()
                    worker.sock.send.side_effect = write
                    worker.sock.recv.return_value = b"."
                    return worker

                window = clock.window(2.25 if case == "deadline" else 4)
                initial = window.remaining
                with patch.object(sender, "Feed", return_value=feed), \
                        patch.object(link, "select", SimpleNamespace(select=ready)):
                    sender.broadcast(secret(), SLATE, None, window, self.log,
                                     connect=connect, hold=hold)
                self.assertTrue(stalled)
                if case in ("hold", "hold error"):
                    self.assertFalse(feed.pending)
                    self.assertFalse(feed.primed)
                blocks = self.splicer.loop
                expected = [self.splicer.header]
                expected.extend(b for _, b in self.splicer.packets(blocks[0], 0))
                if case == "short write":
                    expected.extend(b for _, b in list(self.splicer.packets(
                        self.splicer.program(PROGRAM), 1))[:-2])
                elif case != "deadline":
                    expected.extend(b for _, b in self.splicer.packets(blocks[1], 1))
                self.assertEqual(bytes(wire), b"".join(len(b).to_bytes(4, "big") + b for b in expected))
                self.assertEqual(initial - window.remaining, 65536 + sum(map(len, expected)))

    def test_worker_failure_after_attempt_keeps_one_charge(self):
        packet = self.splicer.header
        for partial in (False, True):
            with self.subTest(partial=partial):
                window = self.t.window(allowance=2*len(packet))
                worker = object.__new__(link.Link)
                worker.check = window.check
                worker.sock = Mock()
                worker.sock.send.side_effect = ([2] if partial else []) + [BrokenPipeError]
                ready = SimpleNamespace(select=lambda rx, tx, *_: (rx, tx, []))
                with patch.object(link, "select", ready), self.assertRaises(BrokenPipeError):
                    worker.put(packet, begin=lambda: window.charge(len(packet)))
                self.assertEqual(window.remaining, len(packet))
                self.assertEqual(worker.sock.send.call_count, 2 if partial else 1)
                worker.sock.recv.assert_not_called()

    def test_incomplete_cut_is_aborted_before_any_worker_output(self):
        for cut in (1, 2):
            for cause in ("withdraw", "hold", "unreadable", "expired", "stop", "valid",
                          "late hold", "late stop", "late revoke", "selection revoke"):
                with self.subTest(cut=cut, cause=cause):
                    clock = Clock()
                    feed = sender.Feed(self.splicer, clock, clock)
                    # On a continuous cut only the previous source expires.
                    for n in (1, 2, 3):
                        oldest = (cut*2 - 69.75 if cause == "expired" else -40) + 2*(n-1)
                        feed.offer(sender.Verified(n, oldest+2, PROGRAM, oldest), feed.epoch)
                    wire = bytearray()
                    partial = interrupted = changed = False
                    scans = 0
                    connections = []

                    def write(data):
                        nonlocal partial
                        if feed.last_selected == cut and not partial:
                            partial = True
                            data = data[:7]  # Worker has a length and part of one tag.
                        wire.extend(data)
                        return len(data)

                    def writable(rx, tx, *_):
                        nonlocal interrupted
                        if tx and partial and not interrupted:
                            interrupted = True
                            clock.sleep(.3)
                            if cause == "withdraw":
                                feed.withdraw()
                        return rx, tx, []

                    def hold():
                        nonlocal scans, changed
                        if interrupted:
                            scans += 1
                            if scans == 3 and cause.startswith("late"):
                                clock.sleep(.04)
                                changed = True
                                return False  # The first path already returned absent.
                        if interrupted and cause == "unreadable":
                            raise OSError
                        return (interrupted and cause == "hold") or (changed and cause == "late hold")

                    current = feed.still_current

                    def selected(item, *, wait=True):
                        nonlocal changed
                        if interrupted and wait and cause == "selection revoke":
                            clock.sleep(.04)
                            changed = True
                        return current(item, wait=wait)

                    def permitted():
                        return not ((interrupted and cause == "stop") or (changed and cause.endswith("revoke")))

                    def connect(key, check):
                        obj = object.__new__(link.Link)
                        obj.check, obj.proc, obj.sock = check, None, Mock()
                        obj.sock.send.side_effect = write
                        obj.sock.recv.return_value = b"."
                        connections.append(obj)
                        return obj

                    # End this fixture once the failed connection is closed.
                    def log(event, *args):
                        if event == "transport lost":
                            clock.now = 10

                    window = clock.window(2*cut+2, guard=permitted)
                    window.local_clear = lambda: not (changed and cause == "late stop")
                    initial = window.remaining
                    with patch.object(sender, "Feed", return_value=feed), \
                            patch.object(feed, "still_current", selected), \
                            patch.object(link, "select", SimpleNamespace(select=writable)):
                        sender.broadcast(secret(), SLATE, None, window, log, connect=connect, hold=hold)
                    self.assertTrue(interrupted)
                    if cause.startswith("late") or cause == "selection revoke":
                        self.assertTrue(changed)
                    self.assertEqual(len(connections), 1)
                    connections[0].sock.close.assert_called_once()
                    expected = [self.splicer.header]
                    expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[0], 0))
                    program = self.splicer.program(PROGRAM)
                    shot = [b for _, b in self.splicer.packets(program, cut)]
                    boundary = shot[0]
                    if cut == 2:
                        first = [b for _, b in self.splicer.packets(program, 1)]
                        expected.extend(first[:-2])
                        boundary = first[-2] + first[-1] + boundary
                    prefix = b"".join(len(b).to_bytes(4, "big")+b for b in expected)
                    frame = len(boundary).to_bytes(4, "big")+boundary
                    cost = sum(map(len, expected)) + len(boundary)
                    if cause == "valid":
                        prefix += frame + b"".join(len(b).to_bytes(4, "big")+b for b in shot[1:-2])
                        cost += sum(map(len, shot[1:-2]))
                    else:
                        prefix += frame[:7]
                    self.assertEqual(bytes(wire), prefix)
                    self.assertEqual(initial - window.remaining, 65536 + cost)

    def test_local_controls_after_owner_callback_and_during_standby_scan(self):
        for cut in (1, 2):
            for cause in ("owner stop", "owner hold", "slow scan", "unreadable", "last scan",
                          "slow selection", "selection stop", "selection hold", "selection revoke", "selection pulse",
                          "standby scan hold", "standby scan unreadable", "standby scan revoke",
                          "stop scan hold", "stop scan unreadable", "stop scan stop", "stop scan revoke",
                          "stop scan pulse", "repeated stall"):
                with self.subTest(cut=cut, cause=cause), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp).resolve()
                    session = root / "one"
                    session.mkdir(mode=0o700)
                    clock = Clock()
                    feed = sender.Feed(self.splicer, clock, clock)
                    for n in (1, 2, 3):
                        feed.offer(sender.Verified(n, -40+2*n, PROGRAM), feed.epoch)
                    sink = memory_sink()
                    scans = 0
                    triggered = False
                    stat = Path.lstat
                    current = feed.still_current

                    def pulse():
                        # Transient changes invalidate the sample even
                        # without advancing the simulated media clock.
                        time.sleep(.01)  # Separate filesystem timestamps.
                        (root/"STANDBY").touch()
                        (root/"STANDBY").unlink()

                    def lookup(path):
                        nonlocal scans, triggered
                        if feed.last_selected == cut and path == session/"STANDBY":
                            scans += 1
                            if scans == 2 and cause in ("slow scan", "unreadable"):
                                triggered = True
                                clock.sleep(.25)
                                if cause == "slow scan":
                                    (root/"STANDBY").touch()
                            if scans == 3 and cause == "last scan":
                                triggered = True
                                clock.sleep(.05)
                        # Shared controls have already been read. The last
                        # session lookup can block for less than one frame.
                        if scans >= 3 and not triggered and (
                                (path == session/"STANDBY" and cause.startswith("standby scan"))
                                or (path == session/"STOP" and cause.startswith("stop scan"))):
                            triggered = True
                            if cause == "stop scan pulse":
                                pulse()
                            else:
                                clock.sleep(.04)
                            if cause.endswith("hold"):
                                (root/"STANDBY").touch()
                            if cause.endswith("stop"):
                                (root/"STOP").touch()
                        if scans in (3, 4) and path == session/"STANDBY" and cause == "repeated stall":
                            triggered = True
                            clock.sleep(.005)
                        if triggered and cause.endswith("unreadable") and path == root/"STANDBY":
                            raise PermissionError
                        return stat(path)

                    def permitted():
                        nonlocal triggered
                        if scans == 2 and not triggered and cause.startswith("owner"):
                            triggered = True
                            clock.sleep(.04)
                            (root/("STOP" if cause == "owner stop" else "STANDBY")).touch()
                        return not (triggered and cause.endswith("revoke"))

                    def selected(item, **kwargs):
                        nonlocal triggered
                        if scans >= 2 and not triggered and cause == "slow selection":
                            triggered = True
                            clock.sleep(.06)
                        if scans >= 2 and not triggered and cause.startswith("selection"):
                            triggered = True
                            if cause == "selection pulse":
                                pulse()
                            else:
                                clock.sleep(.04)
                                if not cause.endswith("revoke"):
                                    (session/("STOP" if cause.endswith("stop") else "STANDBY")).touch()
                        return current(item, **kwargs)

                    def simulate(*args, **kwargs):
                        sender.broadcast(*args, **kwargs, connect=sink)

                    def window(until, allowance, guard, **kwargs):
                        return sender.Window(until, allowance, guard, clock=clock, wall=clock,
                                             sleep=clock.sleep, **kwargs)

                    with patch.object(sender, "Feed", return_value=feed), \
                            patch.object(feed, "still_current", selected), patch.object(Path, "lstat", lookup), \
                            patch.object(terminal, "secure_process"), patch.object(terminal, "open", create=True), \
                            patch.object(terminal, "read_key", return_value=secret()), \
                            patch.object(terminal, "Window", window), patch.object(terminal, "broadcast", simulate):
                        cost = terminal.run(root, "one", 2*cut+2, 5_000_000, permitted, SLATE, None, self.log)
                    self.assertTrue(triggered)
                    expected = [self.splicer.header]
                    expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[0], 0))
                    ended = cause.endswith(("stop", "revoke"))
                    if cut == 2:
                        first = list(self.splicer.packets(self.splicer.program(PROGRAM), 1))
                        expected.extend(b for _, b in first[:-2])
                        if not ended:
                            expected.extend(mux.packet(mux.AUDIO, t, self.splicer.silence) for t, _ in first[-2:])
                    if not ended:
                        expected.extend(b for _, b in self.splicer.packets(self.splicer.loop[1], cut))
                        self.assertFalse(feed.pending)
                    self.assertEqual([c.args[0] for c in sink.write.call_args_list], expected)
                    self.assertEqual(cost, 65536 + sum(map(len, expected)))

    def test_rejects_early_stale_or_corrupted(self):
        for age in (-1, 29.99, 70, float("nan")):
            with self.assertRaises(ValueError):
                self.offer(5, age)
        with self.assertRaises(ValueError):
            self.feed.offer(sender.Verified(5, -35, PROGRAM[:-1]), self.feed.epoch)

    def test_hung_open_is_reaped_without_a_second_worker(self):
        with tempfile.TemporaryDirectory() as temp:
            script = Path(temp) / "hang.py"
            script.write_text("import time\ntime.sleep(60)\n")
            started = time.monotonic()
            def stop():
                if time.monotonic()-started >= .15:
                    raise sender.Ended
            with patch.object(link.Link, "worker", script):
                with self.assertRaises(sender.Ended):
                    link.Link(self.key, stop)
            self.assertLess(time.monotonic()-started, 3)

    def test_dead_source_process_and_wrong_pin(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "source.py"
            path.write_text("def stream():\n    print('bad', flush=True)\n")
            for pin in ("0"*64, hashlib.sha256(path.read_bytes()).hexdigest()):
                with self.assertRaises(EOFError):
                    next(release.Reader(path, pin)())

    def test_stalled_pipe_fast_cancellation(self):
        r, w = os.pipe()
        try:
            stop = threading.Event()
            stop.set()
            with self.assertRaises(TimeoutError):
                release._read(r, 20, sender.boot()+10, stop)
        finally:
            os.close(r)
            os.close(w)


if __name__ == "__main__":
    unittest.main()
