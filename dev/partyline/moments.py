"""Advisory Party Line ranking. Each call replaces the entire input snapshot.

The source owns freshness and the inclusive coverage interval in UTC ns.
Only pass opaque public IDs. A perspective row attests coverage of exactly
one moment, never visibility inferred from being on the same map.
"""
from collections import Counter
from dataclasses import dataclass
import re


OBJECTIVES = {
    489: {"flag_pickup": 55, "flag_drop": 60, "flag_return": 70, "flag_capture": 90},
    529: {"base_assault": 55, "base_defense": 70, "base_capture": 80},
    30: {"tower_assault": 55, "tower_defense": 70, "tower_destroyed": 80,
         "general_engaged": 85},
}
COMMON = {"ordinary": 5, "kill": 20, "rescue": 45}
# Require more than a minor score improvement to displace a valid shot.
SWITCH_MARGIN = 10


@dataclass(frozen=True)
class Moment:
    match: str
    moment: str
    map_id: int
    event_ns: int
    clock: str
    generation: str
    kind: str
    fresh: bool
    outcome: str | None = None
    unexpected: bool | None = None


@dataclass(frozen=True)
class Angle:
    match: str
    moment: str
    map_id: int
    generation: str
    camera: str
    available: bool
    withdrawn: bool
    fresh: bool
    scene_from_utc_ns: int
    scene_through_utc_ns: int


def _id(value):
    return type(value) is str and re.fullmatch(r"[A-Za-z0-9_-]+", value)


def _stamp(value):
    return type(value) is int and value > 0


def _invalid(row, match, map_id, generation):
    if not _id(row.moment):
        return "unknown moment"
    if row.match != match:
        return "wrong match"
    if type(row.map_id) is not int or row.map_id != map_id:
        return "wrong map"
    if row.generation != generation:
        return "wrong generation"
    if row.fresh is not True:
        return "stale or unknown freshness"


def _rank(match, map_id, generation, events, angles):
    """Validate a single pinned source before combining candidates."""
    ranked, rejected = [], []
    if (not _id(match) or not _id(generation) or type(map_id) is not int
            or map_id not in OBJECTIVES):
        return [], [("unknown scope",)]

    weights = COMMON | OBJECTIVES[map_id]
    moments = {}
    for i, event in enumerate(events):
        reason = _invalid(event, match, map_id, generation)
        if reason:
            rejected.append(("event", i, reason))
        elif event.moment in moments and event == moments[event.moment] and _stamp(event.event_ns) and (
                event.unexpected is None or type(event.unexpected) is bool):
            rejected.append(("event", i, "duplicate report"))
        elif event.moment in moments:
            moments[event.moment] = None
            rejected.append(("event", i, "ambiguous moment"))
        elif event.clock != "utc_ns" or not _stamp(event.event_ns):
            rejected.append(("event", i, "unknown time"))
        elif (type(event.kind) is not str or event.kind not in weights
              or event.outcome not in (None, "success", "failure")
              or (event.unexpected is not None and type(event.unexpected) is not bool)):
            rejected.append(("event", i, "unsupported facts"))
        else:
            moments[event.moment] = event

    angles = tuple(angles)
    counts = Counter((a.camera, a.moment) for a in angles
                     if _id(a.camera) and _id(a.moment)
                     and a.match == match and a.generation == generation and a.map_id == map_id)
    # A camera withdrawal invalidates every angle on this source snapshot.
    lost = {a.camera for a in angles if _id(a.camera) and a.match == match
            and a.map_id == map_id and a.generation == generation
            and (a.withdrawn is not False or a.available is not True or a.fresh is not True)}
    for i, angle in enumerate(angles):
        reason = _invalid(angle, match, map_id, generation)
        if reason:
            rejected.append(("angle", i, reason))
            continue
        event = moments.get(angle.moment)
        if not _id(angle.camera) or angle.camera in lost:
            reason = "withdrawn or unavailable"
        elif counts[angle.camera, angle.moment] != 1:
            reason = "ambiguous perspective"
        elif event is None:
            reason = "missing moment"
        elif (not _stamp(angle.scene_from_utc_ns) or not _stamp(angle.scene_through_utc_ns)
              or not angle.scene_from_utc_ns <= event.event_ns <= angle.scene_through_utc_ns):
            reason = "coverage gap"
        if reason:
            rejected.append(("angle", i, reason))
            continue

        points = {event.kind: weights[event.kind]}
        if event.unexpected and event.outcome:
            points["unexpected_" + event.outcome] = 30
        ranked.append(dict(match=match, map_id=map_id, generation=generation,
                           moment=event.moment, camera=angle.camera, available=True,
                           event_ns=event.event_ns, clock=event.clock, outcome=event.outcome,
                           unexpected=event.unexpected, points=points, score=sum(points.values())))

    return ranked, rejected


def _cursor(row):
    return [row[key] for key in ("match", "map_id", "generation", "camera")]


def select(match, map_id, generation, events, angles, previous=None, *, cut_ready=False):
    """Single-source convenience interface."""
    return arbitrate({(match, map_id, generation): (events, angles)}, previous,
                     cut_ready=cut_ready)


def arbitrate(sources, previous=None, *, cut_ready=False):
    """Map each trusted (match, map_id, generation) to (events, angles).

    Supply the actual on-air cursor and playout's shot-boundary signal on
    each update. Missing readiness holds a still-eligible shot. No timers.
    """
    ranked, rejected = [], []
    for index, (scope, (events, angles)) in enumerate(sources.items()):
        candidates, errors = _rank(*scope, events, angles)
        ranked.extend(candidates)
        rejected.extend((index, *item) for item in errors)

    trace = dict(choice=None, cursor=None, ranked=ranked, rejected=rejected,
                 reason="no covered moment")
    if not ranked:
        return trace
    ranked.sort(key=lambda r: (-r["score"], -r["event_ns"], r["camera"], r["moment"],
                               r["match"], r["map_id"], r["generation"]))
    best = ranked[0]
    reason = "highest score, then newest, camera, moment and scope"
    current = next((r for r in ranked if previous == _cursor(r)), None)
    if current is None:
        if previous is not None:
            reason = "current lost, immediate highest ranked replacement"
    elif current is not best:
        if cut_ready is not True:
            best = current
            reason = "keep current until playout cut"
        elif best["score"] - current["score"] <= SWITCH_MARGIN:
            best = current
            reason = "keep current within 10 points"
        else:
            reason = "cut ready and challenger leads by more than 10"
    trace.update(choice=best, cursor=_cursor(best), reason=reason)
    return trace
