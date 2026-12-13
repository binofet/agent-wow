"""Fixed-width features from one canonical observation.

Everything here is computed from the observation alone, so the same code runs
in training (over recorded rows) and in the policy server (over live ticks).
Standard library only; the trainer turns the lists into tensors.

Candidates are what a target can point at: candidate 0 is the body itself,
then up to MAX_UNITS-1 units, players first and then the nearest creatures.
Every value that can be unknown has a companion known-flag; an unknown value
is 0 with its flag 0, never a guessed number.
"""
import math

MAX_UNITS = 32

SELF_NAMES = [
    "hp", "hp_known", "power", "power_known", "alive", "in_combat", "combat_known", "moving", "casting",
    "cast_remaining", "last_known", "since_last", "last_failed", "players_near", "creatures_near", "players_hurt",
]
UNIT_NAMES = [
    "present", "is_self", "is_player", "is_creature", "hp", "hp_known", "missing_hp", "alive", "alive_known",
    "dist", "dist_known", "rel_x", "rel_y", "in_combat", "casting", "targets_self", "targets_a_player",
    "is_selected", "attackable", "targeted_by_creatures",
]
SELF_WIDTH, UNIT_WIDTH = len(SELF_NAMES), len(UNIT_NAMES)


def _fraction(unit, value, maximum):
    v, m = unit.get(value), unit.get(maximum)
    if v is None or not m:
        return 0.0, 0.0
    return min(1.0, v / m), 1.0


def _flag(value):
    return 1.0 if value else 0.0


def _unit(unit, body, players, pressure, is_self):
    hp, hp_known = _fraction(unit, "hp", "hp_max")
    dist = unit.get("dist")
    rel = unit.get("rel") or [0.0, 0.0, 0.0]
    target = unit.get("target")
    is_player = is_self or unit.get("kind") in ("party", "player")
    return [
        1.0, _flag(is_self), _flag(is_player), _flag(unit.get("kind") == "creature"),
        hp, hp_known, (1.0 - hp) * hp_known, _flag(unit.get("alive")), _flag(unit.get("alive") is not None),
        0.0 if is_self or dist is None else min(dist, 100.0) / 40.0, _flag(is_self or dist is not None),
        0.0 if is_self else max(-2.5, min(2.5, rel[0] / 40.0)), 0.0 if is_self else max(-2.5, min(2.5, rel[1] / 40.0)),
        _flag(unit.get("in_combat")), _flag(unit.get("casting")),
        _flag(target == 0 and not is_self), _flag(target in players and not is_player),
        _flag(body.get("target") == unit.get("slot") and not is_self), _flag(unit.get("attackable")),
        min(pressure.get(unit.get("slot"), 0), 5) / 5.0,
    ]


def encode(observation):
    """Return {"self": [...], "units": [[...]], "mask": [...], "slots": [...]}."""
    body = observation.get("self") or {}
    units = observation.get("units") or []
    players = {0} | {u["slot"] for u in units if u.get("kind") in ("party", "player")}
    # How many creatures have each slot selected: who is being attacked.
    pressure = {}
    for unit in units:
        if unit.get("kind") == "creature" and unit.get("alive") is not False and unit.get("target") is not None:
            pressure[unit["target"]] = pressure.get(unit["target"], 0) + 1

    def near(unit):
        return unit.get("dist") if unit.get("dist") is not None else math.inf

    ordered = sorted((u for u in units if u.get("kind") in ("party", "player")), key=near)
    ordered += sorted((u for u in units if u.get("kind") not in ("party", "player")), key=near)
    ordered = ordered[:MAX_UNITS - 1]

    hp, hp_known = _fraction(body, "hp", "hp_max")
    power, power_known = _fraction(body, "power", "power_max")
    cast = body.get("casting") or {}
    last = observation.get("last") or {}
    since = (observation.get("tick", 0) - last.get("tick", 0)) if last else 0
    hurt = sum(1 for u in ordered if u.get("kind") in ("party", "player") and u.get("hp_max") and u.get("hp", 0) / u["hp_max"] < 0.7)
    own = [
        hp, hp_known, power, power_known, _flag(body.get("alive")), _flag(body.get("in_combat")), _flag(body.get("in_combat") is not None),
        _flag(body.get("moving")), _flag(cast), min(cast.get("remaining_ms") or 0, 4000) / 4000.0,
        _flag(last), min(max(since, 0), 40) / 40.0, _flag(last.get("status") == "failed"),
        min(sum(1 for u in ordered if u.get("kind") in ("party", "player")), 8) / 8.0,
        min(sum(1 for u in ordered if u.get("kind") == "creature" and (u.get("dist") or 999) < 40), 16) / 16.0,
        min(hurt + (1 if hp_known and hp < 0.7 else 0), 5) / 5.0,
    ]
    rows = [_unit(body, body, players, pressure, True)] + [_unit(u, body, players, pressure, False) for u in ordered]
    slots = [0] + [u["slot"] for u in ordered]
    mask = [1] * len(rows)
    while len(rows) < MAX_UNITS:
        rows.append([0.0] * UNIT_WIDTH)
        slots.append(-1)
        mask.append(0)
    return {"self": own, "units": rows, "mask": mask, "slots": slots}


def candidate_of(example, slot):
    """The candidate index of a unit slot, or None when it is not a candidate."""
    if slot is None:
        return None
    try:
        return example["slots"].index(slot)
    except ValueError:
        return None
