"""Synthetic only. Run with --trace for the reproducible three-map example."""
from dataclasses import replace
import json
import sys
import unittest

from partyline.moments import Angle, Moment, select


def fixture(world):
    match = f"fixture-{world}"
    kind, response = {
        489: ("flag_pickup", "flag_drop"),
        529: ("base_assault", "base_defense"),
        30: ("tower_assault", "tower_defense"),
    }[world]
    scope = match, world, "g1"
    start = 1797800000000000000
    event = Moment(match, "m1", world, start, "utc_ns", "g1", "ordinary", True)
    angle = Angle(match, "m1", world, "g1", "A", True, False, True, start, start + 9)
    events = [event, replace(event, moment="m2", kind=kind, event_ns=start + 1),
              replace(event, moment="m3", kind=response, event_ns=start + 2)]
    angles = [angle, replace(angle, camera="B", moment="m2"),
              replace(angle, moment="m3")]
    return scope, events, angles


def series(world):
    scope, (ordinary, attack, reply), (a, b, c) = fixture(world)
    surprise = replace(attack, unexpected=True, outcome="success")
    failure = replace(reply, unexpected=True, outcome="failure")
    previous = None
    for label, events, angles in [
        ("ordinary", [ordinary], [a]),
        ("objective", [ordinary, attack], [a, b]),
        ("tie", [attack], [b, replace(b, camera="A")]),
        ("near", [surprise, reply], [b, c]),
        ("reversal", [attack, failure], [b, c]),
        ("loss", [attack, failure], [b, replace(c, withdrawn=True)]),
        ("gap", [attack], [replace(b, scene_through_utc_ns=attack.event_ns - 1)]),
    ]:
        result = select(*scope, events, angles, previous)
        yield dict(fixture=True, world=world, step=label, **result)
        previous = result["cursor"]


class Moments(unittest.TestCase):
    def test_series(self):
        for world in (489, 529, 30):
            rows = list(series(world))
            self.assertEqual([r["choice"]["camera"] if r["choice"] else None for r in rows],
                             ["A", "B", "B", "B", "A", "B", None])
            self.assertEqual(rows[3]["choice"]["score"], 85)
            self.assertEqual(rows[4]["choice"]["points"]["unexpected_failure"], 30)
            self.assertIsNone(rows[-1]["cursor"])
            self.assertIsNone(rows[0]["choice"]["outcome"])

    def test_scope(self):
        scope, events, angles = fixture(489)
        for field in (dict(match="other"), dict(map_id=529), dict(generation="g0"),
                      dict(fresh=False), dict(fresh=None), dict(moment=None)):
            for index in (0, 1):
                inputs = [events[:1], angles[:1]]
                inputs[index] = [replace(inputs[index][0], **field)]
                self.assertIsNone(select(*scope, *inputs)["choice"])
        for field in (dict(clock=None), dict(event_ns=True), dict(kind="base_assault")):
            self.assertIsNone(select(*scope, [replace(events[0], **field)], angles)["choice"])
        for field in (dict(available=None), dict(available=False), dict(withdrawn=None),
                      dict(scene_from_utc_ns=events[0].event_ns + 1)):
            self.assertIsNone(select(*scope, events, [replace(angles[0], **field)])["choice"])

    def test_stability_and_loss(self):
        scope, events, (a, b, c) = fixture(489)
        other = replace(b, camera="A")
        first = select(*scope, events, [b, other])
        self.assertEqual(first, select(*scope, events, [other, b]))
        self.assertEqual(first["choice"]["camera"], "A")
        held = select(*scope, events, [b, c], [*scope, "B"])
        self.assertEqual(held["choice"]["camera"], "B")
        self.assertEqual(held["ranked"][0]["camera"], "A")
        self.assertEqual(select(*scope, events, [b, c, replace(a, withdrawn=True)],
                                first["cursor"])["choice"]["camera"], "B")
        self.assertIsNone(select(*scope, events * 2, [b])["choice"])
        self.assertIsNone(select(*scope, events, [b, b])["choice"])


if __name__ == "__main__":
    if sys.argv[1:] == ["--trace"]:
        for map_id in (489, 529, 30):
            for step in series(map_id):
                print(json.dumps(step))
    else:
        unittest.main()
