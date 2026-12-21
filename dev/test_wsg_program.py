"""Single-program join checks. The optional --standby run uses actual fallback artwork only."""
from dataclasses import replace
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import Mock, patch

from partyline import gpu, mux, pvp, release
from partyline_offline import ProgramReel

SCOPE = ("wsg-demo-1", 489, "g1", "fixture")
EPOCH_NS = 1797800000000000000
EVENT_NS = EPOCH_NS + 21_000_000_000
CHOICE = dict(match=SCOPE[0], map_id=489, generation="g1", clock="utc_ns",
              camera="A", moment="return-7", event_ns=EVENT_NS, available=True)


class FixturePin(pvp.Shot):
    stream = "one"
    version = 1


def picture(signal, data=b"", *, start=20, phase=0):
    seq = start // 2
    pin = FixturePin(seq, start + 2 + phase, b"", start, release.OWNER_STOP, muted=True)
    return gpu.Picture(seq, start + 2, data, start, pins=(pin,), lanes=("PVP",),
                       prepared=1, controls=gpu.Coverage(((signal, 1),)), muted=True)


class ProgramJoin(unittest.TestCase):
    def setUp(self):
        self.signal = Mock()
        self.signal.current.return_value = True
        self.reel = Mock(identity=SCOPE, origin=0, now=-1, last=-1, closed=False, capacity=1)
        self.attest = Mock(return_value=(*SCOPE, "A"))
        self.bridge = ProgramReel(self.reel, "A", mux.Cadence.STANDARD, self.attest,
                                  fixture_epoch_ns=EPOCH_NS)
        self.item = picture(self.signal)
        decoder = patch("partyline_offline.decode_program", return_value=b"pixels")
        self.decode = decoder.start()
        self.addCleanup(decoder.stop)

    def test_director_join_and_delayed_edge(self):
        self.bridge.put(self.item, 25000)
        self.reel.put.assert_called_once_with(20000, "A", b"pixels")
        self.assertIsNone(self.bridge.cut(36999, choice=CHOICE))
        for change in (dict(camera="B"), dict(map_id=30), dict(match="other"), dict(clock="boot"),
                       dict(generation="g0"), dict(available=None), dict(event_ns=EVENT_NS + 10**9)):
            self.assertIsNone(self.bridge.cut(37000, choice=CHOICE | change))
        self.assertIsNone(self.bridge.cut(37000, choice=None))
        self.reel.live.assert_not_called()
        self.reel.replay.assert_not_called()
        self.reel.replay.return_value = "REPLAY", 20000, b"label"
        self.assertEqual(self.bridge.cut(37000, choice=CHOICE), self.reel.replay.return_value)
        self.reel.replay.assert_called_once_with("return-7", 21000, 37000, {"A"})
        self.bridge.put(picture(self.signal, start=22), 38000)
        self.assertEqual(list(self.bridge.guards), [22000])
        self.reel.live.return_value = "DELAYED LIVE", 22000, b"pixels"
        self.assertEqual(self.bridge.cut(39000), self.reel.live.return_value)
        self.assertIsNone(self.bridge.cut(41000))

    def test_aligned_later_pin_governs_both_legs(self):
        self.bridge.put(picture(self.signal, phase=1), 25000)
        self.assertIsNone(self.bridge.cut(37999, choice=CHOICE))
        self.assertIsNone(self.bridge.cut(37999))
        self.reel.replay.assert_not_called()
        self.reel.live.assert_not_called()
        self.reel.replay.return_value = "REPLAY", 20000, b"label"
        self.assertEqual(self.bridge.cut(38000, choice=CHOICE), self.reel.replay.return_value)

    def test_partial_loss_while_labeling(self):
        self.bridge.put(self.item, 25000)

        def revoke(*args):
            self.signal.current.return_value = False
            return "REPLAY", 20000, b"must not escape"

        self.reel.replay.side_effect = revoke
        self.assertIsNone(self.bridge.cut(37000, choice=CHOICE))
        self.assertFalse(self.bridge.guards)
        self.reel.close.assert_called()

    def test_missing_binding_or_gap_retires_source(self):
        for item in (replace(self.item, controls=None), replace(self.item, lanes=("WORLD", "PVP")),
                     replace(self.item, captured=23), replace(self.item, oldest=21)):
            with self.assertRaises(ValueError):
                self.bridge.put(item, 25000)
        self.decode.assert_not_called()
        self.bridge.put(self.item, 25000)
        with self.assertRaises(ValueError):
            self.bridge.put(picture(self.signal, start=24), 26000)
        self.assertFalse(self.bridge.guards)
        self.reel.close.assert_called()

    def test_age_evicts_only_old_media_before_next_put(self):
        self.reel.capacity = 34
        self.reel.blocks = {}
        for start in range(20, 100, 2):
            now = (start + 2) * 1000
            self.assertTrue(self.bridge.put(picture(self.signal, start=start), now))
            self.reel.blocks[start * 1000] = "A", b"pixels"
            self.assertEqual(set(self.bridge.guards), set(self.reel.blocks))
            self.assertLessEqual(len(self.reel.blocks), self.reel.capacity)
        self.assertNotIn(20000, self.reel.blocks)
        self.assertIsNone(self.bridge.cut(100000, choice=CHOICE))
        self.reel.replay.assert_not_called()
        self.reel.live.return_value = "DELAYED LIVE", 82000, b"fresh"
        self.assertEqual(self.bridge.cut(100000), self.reel.live.return_value)
        self.reel.close.assert_not_called()

    def test_all_expired_does_not_erase_gap(self):
        self.bridge.put(self.item, 25000)
        self.assertIsNone(self.bridge.cut(90000))
        self.assertFalse(self.bridge.guards)
        with self.assertRaises(ValueError):
            self.bridge.put(picture(self.signal, start=88), 90000)
        self.reel.close.assert_called()

    def test_withdrawal_at_expiry_still_retires_the_binding(self):
        self.bridge.put(self.item, 25000)
        self.signal.current.return_value = False
        self.assertIsNone(self.bridge.cut(90000))
        self.reel.close.assert_called()

    def test_generation_change(self):
        self.bridge.put(self.item, 25000)
        self.attest.return_value = (SCOPE[0], 489, "g2", "fixture", "A")
        self.assertIsNone(self.bridge.cut(37000))
        self.reel.close.assert_called()
        self.reel.live.assert_not_called()

    def test_clock_reversal(self):
        self.bridge.put(self.item, 25000)
        self.assertIsNone(self.bridge.cut(36999, choice=CHOICE))
        self.assertIsNone(self.bridge.cut(36000, choice=CHOICE))
        self.reel.close.assert_called()
        self.reel.replay.assert_not_called()

    def test_utc_preserves_last_nanosecond_in_block(self):
        utc = (*SCOPE[:3], "utc_ms")
        self.reel.identity = utc
        bridge = ProgramReel(self.reel, "A", mux.Cadence.STANDARD, lambda _: (*utc, "A"))
        epoch = EPOCH_NS // 10**9
        bridge.put(picture(self.signal, start=epoch + 20), epoch * 1000 + 25000)
        self.reel.replay.return_value = "REPLAY", epoch * 1000 + 20000, b"label"
        bridge.cut(epoch * 1000 + 37000, choice=CHOICE | dict(event_ns=EVENT_NS + 10**9 - 1))
        self.reel.replay.assert_called_once_with(
            "return-7", epoch * 1000 + 21999, epoch * 1000 + 37000, {"A"})

    def test_camera_lost_during_decode(self):
        self.decode.side_effect = lambda *_: setattr(self.signal.current, "return_value", False)
        with self.assertRaises(ValueError):
            self.bridge.put(self.item, 25000)
        self.reel.put.assert_not_called()
        self.reel.close.assert_called()


def standby_example(path):
    """Explicit offline run with the selector and extractor in the same checkout."""
    from partyline.moments import Angle, Moment, select
    from partyline.replay import FRAME, Reel

    sha = lambda data: hashlib.sha256(data).hexdigest()
    clip = Path(path).read_bytes()
    mux.require(sha(clip) == "c4ed50d98dc5b411a9477f5d3184310e5fe26438bc92bb667c5c795a3043da2b")
    # Original video packets plus a silent track matching the program envelope.
    flv = subprocess.run([
        "ffmpeg", "-nostdin", "-v", "error", "-xerror", "-protocol_whitelist", "pipe",
        "-f", "mp4", "-i", "pipe:0", "-f", "lavfi", "-i", "anullsrc=r=48000:cl=mono:d=2",
        "-map", "0:v:0", "-map", "1:a:0", "-map_metadata", "-1", "-c:v", "copy",
        "-c:a", "aac", "-bsf:a", r"noise=drop=lt(pts\,0)", "-f", "flv",
        "-flvflags", "no_duration_filesize", "pipe:1",
    ], input=clip, stdout=subprocess.PIPE, check=True).stdout
    event = Moment(SCOPE[0], "return-7", 489, EVENT_NS, "utc_ns", "g1", "flag_return", True, "success")
    angle = Angle(SCOPE[0], event.moment, 489, "g1", "A", True, False, True,
                  EVENT_NS - 10**9, EVENT_NS + 10**9 - 1)
    b = replace(angle, camera="B", withdrawn=True)
    trace = select(*SCOPE[:3], [event], [angle, b])
    choice = trace["choice"]
    mux.require([r["camera"] for r in trace["ranked"]] == ["A"])
    mux.require(select(*SCOPE[:3], [event], [replace(angle, withdrawn=True), b])["choice"] is None)
    reel = Reel(*SCOPE, 0, 20, 2 * 40 * FRAME, 2)
    bridge = ProgramReel(reel, "A", mux.Cadence.STANDARD, lambda _: (*SCOPE, "A"),
                         fixture_epoch_ns=EPOCH_NS)
    signal = Mock()
    signal.current.return_value = True
    mux.require(bridge.put(picture(signal, flv), 25000))
    mux.require(bridge.cut(36999, choice=choice) is None)
    label, start, highlight = bridge.cut(37000, choice=choice)
    mux.require((label, start) == ("REPLAY", 20000))
    mux.require(bridge.cut(39000) is None and bridge.cut(41000, choice=choice) is None)
    mux.require(reel.seen == {"return-7"})
    bridge.close()

    from partyline_offline import decode_program
    standby = decode_program(flv, mux.Cadence.STANDARD)
    # Reproduce the 35th-block boundary on the actual Reel and Shot clocks.
    # Share the single immutable decoded frame group across simulated cuts.
    long_reel = Reel(*SCOPE, 0, 20, 34 * len(standby), 2)
    long_bridge = ProgramReel(long_reel, "A", mux.Cadence.STANDARD, lambda _: (*SCOPE, "A"),
                              fixture_epoch_ns=EPOCH_NS)
    with patch("partyline_offline.decode_program", return_value=standby):
        for second in range(20, 100, 2):
            mux.require(long_bridge.put(picture(signal, flv, start=second), (second + 2) * 1000))
            mux.require(long_bridge.guards.keys() == long_reel.blocks.keys())
    mux.require(20000 not in long_reel.blocks and long_bridge.cut(100000, choice=choice) is None)
    mux.require(long_bridge.cut(100000) == ("DELAYED LIVE", 82000, standby))
    long_bridge.close()

    for p in range(0, len(standby), FRAME):
        mux.require(highlight[p + 36 * 1280 + 36] == 235 and highlight[p + 24 * 1280 + 24] == 16)
        mux.require(highlight[p + 90 * 1280:p + 720 * 1280] == standby[p + 90 * 1280:p + 720 * 1280])
    for name, raw in (("highlight", highlight), ("return", highlight + standby)):
        subprocess.run([
            "ffmpeg", "-nostdin", "-n", "-v", "error", "-f", "rawvideo", "-pix_fmt", "yuv420p",
            "-s", "1280x720", "-framerate", "20", "-i", "pipe:0", "-an", "-c:v", "libx264",
            "-crf", "26", "-movflags", "+faststart", "standby-" + name + ".mp4",
        ], input=raw, check=True)
    print(json.dumps(dict(artifact="standby only", fixture=True, choice=choice, source_sha=sha(clip),
                          start_ms=start, end_ms=start + mux.BLOCK_MS, play_ms=37000, fallback_ms=39000,
                          unique=1, raw_highlight_sha=sha(highlight), raw_fallback_sha=sha(standby))))


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--standby":
        standby_example(sys.argv[2])
    else:
        unittest.main()
