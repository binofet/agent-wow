"""Synthetic sources on a single deterministic playout clock. No destinations."""
from dataclasses import dataclass
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from partyline import cli, mux, pvp, sender
from partyline.director import Director
from test_partyline import Clock, PROGRAM, SLATE, secret

LANES = tuple(cli.CONTROLS)
MARKS = {"WORLD": 222, "INSTANCE": 223, "PVP": 224}


def marked(lane):
    data = []
    for kind, ms, body in mux.tags(PROGRAM):
        if kind in (mux.AUDIO, mux.VIDEO) and body[1] == 1:
            body = body[:-1] + bytes([MARKS[lane]])
        data.append(mux.packet(kind, ms, body))
    return mux.HEADER + b"".join(data)


@dataclass(frozen=True)
class Shot(sender.Verified):
    revocable = True
    stream: str = "first"
    expires: float = 100.

    def current(self, now):
        return now < self.expires and super().current(now)


class Rotation(unittest.TestCase):
    def setUp(self):
        pin = patch.object(mux, "STANDBY_SHA", sha256(SLATE).hexdigest())
        pin.start()
        self.addCleanup(pin.stop)
        self.clock = Clock()
        self.feeds = {k: sender.Feed(mux.Splicer(SLATE), self.clock, self.clock) for k in LANES}
        self.media = {k: marked(k) for k in LANES}

    def offer(self, lane, n, **options):
        feed = self.feeds[lane]
        feed.offer(Shot(n, self.clock()-33, self.media[lane], **options), feed.epoch)

    def test_independent_warmup_rotation_and_rebinding(self):
        director = Director(self.feeds)
        self.offer("WORLD", 51)
        self.offer("INSTANCE", 1)
        self.assertIsNone(director.select())
        seen = []
        for i in range(19):
            self.clock.now = 2*i + (.002 if i % 2 else 0)
            self.offer("WORLD", 52+i)
            self.offer("INSTANCE", 2+i)
            self.offer("PVP", i+1)
            cut = director.select()
            seen.append(cut.lane)
            self.assertEqual(cut.continuous, bool(i % 6))
        self.assertEqual(seen, ["WORLD"]*6 + ["INSTANCE"]*6 + ["PVP"]*6 + ["WORLD"])
        self.feeds["WORLD"].withdraw()
        self.assertFalse(director.still_playing(cut))
        self.offer("WORLD", 1, stream="replacement")
        self.assertEqual(director.select().lane, "INSTANCE")
        self.offer("WORLD", 2, stream="replacement")
        self.assertEqual(self.feeds["WORLD"].select().item.sequence, 1)
        self.feeds["WORLD"].withdraw()
        for n in (68, 69, 70):
            self.offer("WORLD", n)
        self.assertIsNone(self.feeds["WORLD"].select())  # No replay of original take.
        director.withdraw()
        self.assertIsNone(director.select())

    def test_revoke_twice_inside_one_gop_then_recover_on_same_transport(self):
        # The first lane disappears during an inter frame, the second just
        # after an audio tag. Both replacements must start on an IDR.
        for lane, end in zip(LANES, (2.345, 2.808, 3.35)):
            for n in (1, 2):
                self.offer(lane, n, expires=end)
        data = bytearray()
        events = []
        starts = []
        owner = self

        class Sink:
            def __init__(self, *_):
                starts.append(owner.clock())

            def put(self, payload, *, begin, resume=None):
                if not begin():
                    return False
                data.extend(payload)
                if 4.5 < owner.clock() < 5 and not owner.feeds["WORLD"].pending:
                    owner.offer("WORLD", 3)
                    owner.offer("WORLD", 4)
                return True

            def close(self):
                pass

        with patch.object(sender, "Feed", side_effect=self.feeds.values()):
            sender.broadcast(secret(), SLATE, dict.fromkeys(LANES), self.clock.window(8),
                             lambda *args: events.append(args), connect=Sink)
        self.assertEqual(starts, [0])
        self.assertEqual([e[2] for e in events if e[0] == "program"], [*LANES, "WORLD"])
        self.assertEqual(data.count(mux.HEADER), 1)
        rows = [(k, ms, b) for k, ms, b in mux.tags(data) if b[1] == 1]
        video = [(ms, b) for k, ms, b in rows if k == mux.VIDEO]
        self.assertEqual([ms for ms, _ in video], list(range(0, 8000, 50)))
        for ms, picture in video:
            expected = (222 if 2000 <= ms < 2350 or ms >= 6000 else
                        223 if 2350 <= ms < 2850 else 224 if 2850 <= ms < 3350 else None)
            if expected:
                self.assertEqual(picture[-1], expected)
            else:
                self.assertNotIn(picture[-1], MARKS.values())
            if ms in (2350, 2850, 3350, 6000):
                self.assertTrue(mux.idr(picture))
        sound = [(ms, b[-1]) for k, ms, b in rows if k == mux.AUDIO]
        self.assertEqual([ms for ms, _ in sound], [mux.audio_ms(i) for i in range(len(sound))])
        for lo, hi, marker in ((2050, 2345, 222), (2350, 2808, 223), (2850, 3350, 224),
                               (3350, 6000, mux.Splicer(SLATE).silence[-1]), (6100, 7700, 222)):
            self.assertEqual({m for ms, m in sound if lo <= ms < hi}, {marker})


class PanelSeal(unittest.TestCase):
    def test_each_lane_requires_matching_panel_audio_and_content_before_decode(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(pvp.time, "time", return_value=140), \
                patch.object(pvp, "encode", return_value=PROGRAM) as encode:
            for lane in LANES:
                root = Path(tmp).resolve() / lane / "team"
                info = cli.create(root).stat()
                args = root, (info.st_dev, info.st_ino), root.name, 100, 200, 3
                cli.write(root / "000003.mkv", b"media")
                (root / "000003.mkv").chmod(0o600)
                path = root / "000003.json"
                manifest = dict(source=lane, panel=lane, audioSource=lane, take=root.name, sequence=3,
                                content=pvp.CONTENT[lane], startUtc=pvp._utc(106), endUtc=pvp._utc(108),
                                durationMs=2000, privacyCleared=True, gameAudio=True, recorded=False,
                                live=True, audio="game-only stereo 48000 Hz PCM", sha256=sha256(b"media").hexdigest())
                cli.write(path, json.dumps(manifest).encode())
                path.chmod(0o600)
                self.assertEqual(pvp.prepare(*args, lane=lane).flv, PROGRAM)
                encode.reset_mock()
                other = next(k for k in LANES if k != lane)
                for field in ("source", "panel", "audioSource", "content"):
                    bad = {**manifest, field: pvp.CONTENT[other] if field == "content" else other}
                    path.write_text(json.dumps(bad))
                    with self.assertRaises(ValueError):
                        pvp.prepare(*args, lane=lane)
                for field in ("panel", "audioSource"):
                    path.write_text(json.dumps({k: v for k, v in manifest.items() if k != field}))
                    with self.assertRaises(ValueError):
                        pvp.prepare(*args, lane=lane)
                encode.assert_not_called()
