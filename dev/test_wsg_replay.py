"""Synthetic shared join. Run directly to write private, silent raw fixtures."""
import unittest

from partyline.replay import BLOCK_MS, FRAME, Reel, Y


def picture(luma):
    return (bytes([luma]) * Y + bytes([128]) * (Y // 2)) * 40


def fixture(capacity=2, limit=1, generation="g1", seen=None):
    return Reel("wsg-demo-1", 489, generation, "fixture", 0, 20,
                capacity * 40 * FRAME, limit, seen=seen)


class Replay(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.first = picture(90)
        cls.second = picture(150)

    def setUp(self):
        self.r = fixture()
        self.assertTrue(self.r.put(20000, "A", self.first))

    def test_shared_join(self):
        r = self.r
        r.put(22000, "A", self.second)
        self.assertIsNone(r.replay("return-7", 21000, 36999, {"A"}))
        label, start, data = r.replay("return-7", 21000, 37000, {"A"})
        self.assertEqual((label, start), ("REPLAY", 20000))
        for pos in range(0, len(data), FRAME):
            self.assertEqual(data[pos + 36 * 1280 + 36], 235)
            self.assertEqual(data[pos + 24 * 1280 + 24], 16)
            self.assertEqual(data[pos], 90)
        self.assertIsNone(r.live(38999, {"A"}))
        self.assertEqual(r.live(39000, {"A"}), ("DELAYED LIVE", 22000, self.second))
        self.assertIsNone(r.replay("return-8", 21000, 41000, {"A"}))
        self.assertEqual(r.seen, {"return-7"})

    def test_retry_other_angle(self):
        r = self.r
        r.replay("return-7", 21000, 37000, {"A"})
        self.assertIsNone(r.live(39000, set()))
        self.assertFalse(r.blocks)
        new = fixture(limit=2, generation="g2", seen=r.seen)
        new.put(20000, "B", self.first)
        self.assertIsNone(new.replay("return-7", 21000, 41000, {"B"}))
        self.assertEqual(new.seen, {"return-7"})

    def test_missing_and_evicted(self):
        r = self.r
        r.put(22000, "A", self.second)
        r.put(24000, "A", self.first)
        self.assertEqual(list(r.blocks), [22000, 24000])
        self.assertIsNone(r.replay("return-7", 21000, 41000, {"A"}))
        self.assertIsNone(r.live(43000, {"A"}))
        self.assertFalse(r.seen)

    def test_gap(self):
        self.assertFalse(self.r.put(24000, "A", self.second))
        self.assertIsNone(self.r.replay("return-7", 21000, 37000, {"A"}))

    def test_clock(self):
        self.assertIsNone(self.r.live(36999, {"A"}))
        self.assertIsNone(self.r.live(36000, {"A"}))
        self.assertTrue(self.r.closed)

    def test_bad_material(self):
        for stamp, data in [(22000, b""), (20000, self.first), (True, self.first)]:
            r = fixture()
            r.put(20000, "A", self.first)
            self.assertFalse(r.put(stamp, "A", data))
            self.assertFalse(r.blocks)

    def test_withdrawn(self):
        self.assertIsNone(self.r.replay("return-7", 21000, 37000, {"B"}))
        self.assertIsNone(self.r.live(39000, {"A"}))

    def test_late_cut(self):
        r = self.r
        r.put(22000, "A", self.second)
        self.assertIsNone(r.replay("return-7", 22000, 38999, {"A"}))
        self.assertIsNotNone(r.replay("return-7", 21000, 38999, {"A"}))
        self.assertIsNone(r.live(39000, {"A"}))
        self.assertEqual(r.live(38999 + BLOCK_MS, {"A"})[1], 22000)


if __name__ == "__main__":
    reel = fixture()
    reel.put(20000, "A", picture(90))
    reel.put(22000, "A", picture(150))
    _, _, highlight = reel.replay("return-7", 21000, 37000, {"A"})
    _, _, resumed = reel.live(39000, {"A"})
    with open("highlight.yuv", "xb") as out:
        out.write(highlight)
    with open("sequence.yuv", "xb") as out:
        out.write(highlight)
        out.write(resumed)
