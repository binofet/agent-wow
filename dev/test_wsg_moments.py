"""Synthetic scenarios and one documented empty-set observation. Run with --trace for the reproducible three-map example."""
from dataclasses import replace
import json
import sys
import unittest

from partyline.moments import Angle, Moment, arbitrate, select
from partyline.director import SHOT_SECONDS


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
        result = select(*scope, events, angles, previous, cut_ready=True)
        yield dict(fixture=True, world=world, step=label, **result)
        previous = result["cursor"]


def combined():
    epoch = 1797800000000000000
    ns = epoch + 21_000 * 1_000_000
    wsg = "wsg-demo-1", 489, "g1"
    event = Moment(wsg[0], "return-7", 489, ns, "utc_ns", "g1", "flag_return", True, "success")
    a = Angle(wsg[0], event.moment, 489, "g1", "A", True, False, True,
              ns - 10**9, ns + 10**9 - 1)
    b = replace(a, camera="B", withdrawn=True)
    sources = {wsg: ([event, event], [a, b])}
    first = arbitrate(sources)
    yield dict(fixture=True, step="return", epoch_ns=epoch, **first)
    lost = {wsg: ([event], [replace(a, withdrawn=True), b])}
    yield dict(fixture=True, step="return withdrawn", **arbitrate(lost, first["cursor"]))

    # Independent scenario. All three feeds use the local camera name A.
    ab = "basin", 529, "g2"
    av = "valley", 30, "g3"

    def feed(scope, kind, withdrawn=False):
        match, world, gen = scope
        row = Moment(match, kind, world, ns, "utc_ns", gen, kind, True)
        if kind == "base_capture":
            row = replace(row, unexpected=True, outcome="success")
        view = Angle(match, row.moment, world, gen, "A", True, withdrawn, True, ns, ns)
        return [row], [view]

    sources[av] = feed(av, "tower_assault")
    sources[ab] = feed(ab, "base_assault")
    previous = None
    for step, played, kind in [
        ("start", 0, "base_assault"),
        ("cut", SHOT_SECONDS, "base_capture"),
        ("reversal", 0, "ordinary"),
        ("withdrawal", 0, "ordinary"),
    ]:
        sources[ab] = feed(ab, kind, step == "withdrawal")
        # Foreign rows cannot withdraw or inflate a candidate in another scope.
        sources[ab][1].append(replace(a, withdrawn=True))
        ready = played >= SHOT_SECONDS
        result = arbitrate(sources, previous, cut_ready=ready)
        yield dict(fixture=True, step=step, cut_ready=ready, **result)
        previous = result["cursor"]

    # Reconstruct only the empty eligibility set reported by Coda.
    yield dict(fixture=False, step="reported empty set", evidence="GOO-306/3cd901e3",
               **arbitrate({}, previous))


class Moments(unittest.TestCase):
    def test_combined(self):
        rows = list(combined())
        self.assertEqual([r["cursor"][1] if r["cursor"] else None for r in rows],
                         [489, None, 489, 529, 529, 489, None])
        self.assertEqual(len(rows[0]["ranked"]), 1)
        self.assertEqual(rows[0]["choice"]["event_ns"], 1797800021000000000)
        self.assertIsNone(rows[0]["choice"]["unexpected"])
        self.assertEqual(rows[3]["choice"]["score"], 110)
        self.assertEqual([r["score"] for r in rows[4]["ranked"]], [70, 55, 5])
        self.assertEqual(rows[4]["choice"]["score"], 5)
        self.assertIn("playout", rows[4]["reason"])
        self.assertIn("lost", rows[5]["reason"])
        self.assertFalse(rows[-1]["fixture"])

    def test_scope_tie_and_loss(self):
        scope, events, angles = fixture(489)
        other = ("another", 489, "g2")
        sources = {scope: (events, angles[:1]),
                   other: ([replace(events[0], match=other[0], generation="g2")],
                           [replace(angles[0], match=other[0], generation="g2")])}
        self.assertEqual(arbitrate(sources)["cursor"], [*other, "A"])
        self.assertEqual(arbitrate(dict(reversed(sources.items())))["cursor"], [*other, "A"])
        sources[scope] = (events, [replace(angles[0], fresh=False)])
        self.assertEqual(arbitrate(sources, [*scope, "A"])["cursor"], [*other, "A"])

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
        held = select(*scope, events, [b, c], [*scope, "B"], cut_ready=True)
        self.assertEqual(held["choice"]["camera"], "B")
        self.assertEqual(held["ranked"][0]["camera"], "A")
        self.assertEqual(select(*scope, events, [b, c, replace(a, withdrawn=True)],
                                first["cursor"])["choice"]["camera"], "B")
        self.assertIsNone(select(*scope, events + [replace(events[1], outcome="failure")], [b])["choice"])
        self.assertIsNone(select(*scope, events, [b, b])["choice"])


if __name__ == "__main__":
    if sys.argv[1:] == ["--trace"]:
        for map_id in (489, 529, 30):
            for step in series(map_id):
                print(json.dumps(step))
        for step in combined():
            print(json.dumps(step))
    else:
        unittest.main()
