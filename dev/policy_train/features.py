"""Fixed-width features from one canonical observation.

Everything here is computed from the observations a body has been sent so
far, so the same code runs in training (over recorded rows) and in the policy
server (over live ticks). Standard library only; the trainer turns the lists
into tensors.

Two things beyond the current tick's plain values feed the question of when
to press. A History holds the last few ticks of one episode and yields
changes: health falling on a unit, the body's own power dropping (it just
cast). And a list of aura spell IDs, chosen by the trainer from its training
rows and saved with the checkpoint, yields per unit whether each of those
auras is present, whether the body put it there, and how long it has left.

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
    "power_d1", "power_d1_known", "power_d4", "power_d4_known", "since_power_drop", "power_drop_seen",
    "since_casting", "casting_seen", "history_ticks",
]
UNIT_NAMES = [
    "present", "is_self", "is_player", "is_creature", "hp", "hp_known", "missing_hp", "alive", "alive_known",
    "dist", "dist_known", "rel_x", "rel_y", "in_combat", "casting", "targets_self", "targets_a_player",
    "is_selected", "attackable", "targeted_by_creatures",
    "hp_d1", "hp_d1_known", "hp_d4", "hp_d4_known", "harmful_auras",
]
SELF_WIDTH = len(SELF_NAMES)
HISTORY_TICKS = 8

# Extra self features that only exist when the trainer derives cast state
# from the recording (caststate.derive); see self_width().
DERIVED_EXTRA_NAMES = ["gcd_remaining"]


def self_width(derived=False):
    """Width of the body feature vector; derived adds the GCD feature."""
    return SELF_WIDTH + (len(DERIVED_EXTRA_NAMES) if derived else 0)


def unit_names(auras=()):
    """Names of one unit's features, given the aura spell IDs in use."""
    names = list(UNIT_NAMES)
    for spell in auras:
        names += ["aura_%d" % spell, "aura_%d_mine" % spell, "aura_%d_remaining" % spell]
    return names


class History:
    """The last few ticks of one episode, for change features.

    Make one per episode (per connection when serving) and pass it to every
    encode call in tick order. A tick that goes backwards starts over. A tick
    that was not seen has unknown changes, never a guessed zero.
    """

    def __init__(self):
        self.reset()

    def reset(self):
        self.ticks, self.last_tick, self.count = {}, None, 0
        self.power_drop, self.casting = None, None

    def advance(self, tick, power, casting, health):
        """Record this tick and return what was known before it."""
        if self.last_tick is not None and tick <= self.last_tick:
            self.reset()
        before = self.ticks.get(tick - 1)
        if power is not None and before is not None and before[0] is not None and power < before[0] - 0.005:
            self.power_drop = tick
        if casting:
            self.casting = tick
        view = {"d1": before, "d4": self.ticks.get(tick - 4), "power_drop": self.power_drop, "casting": self.casting, "count": self.count}
        self.ticks[tick] = (power, health)
        self.ticks.pop(tick - HISTORY_TICKS, None)
        if len(self.ticks) > HISTORY_TICKS:
            self.ticks = {t: v for t, v in self.ticks.items() if t > tick - HISTORY_TICKS}
        self.last_tick, self.count = tick, self.count + 1
        return view


def _change(now, known, earlier):
    if not known or earlier is None:
        return 0.0, 0.0
    return max(-1.0, min(1.0, now - earlier)), 1.0


def _since(tick, earlier):
    if earlier is None:
        return 0.0, 0.0
    return min(tick - earlier, 40) / 40.0, 1.0


def _fraction(unit, value, maximum):
    v, m = unit.get(value), unit.get(maximum)
    if v is None or not m:
        return 0.0, 0.0
    return min(1.0, v / m), 1.0


def _flag(value):
    return 1.0 if value else 0.0


def _unit(unit, body, players, pressure, is_self, auras, view):
    hp, hp_known = _fraction(unit, "hp", "hp_max")
    slot = 0 if is_self else unit.get("slot")
    changes = []
    for key in ("d1", "d4"):
        earlier = view.get(key)
        changes += _change(hp, hp_known, earlier[1].get(slot) if earlier else None)
    present = {}
    harmful = 0
    for aura in unit.get("auras") or []:
        if aura.get("positive") is False:
            harmful += 1
        if aura.get("spell") in auras:
            mine, remaining = aura.get("caster") == 0, aura.get("remaining_ms")
            known = present.get(aura["spell"])
            if known is None or mine and not known[0]:
                present[aura["spell"]] = (mine, remaining)
    aura_values = []
    for spell in auras:
        mine, remaining = present.get(spell, (False, None))
        aura_values += [_flag(spell in present), _flag(mine), min(remaining or 0, 60000) / 60000.0]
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
    ] + changes + [min(harmful, 5) / 5.0] + aura_values


def encode(observation, auras=(), history=None, cast_state=None):
    """Return {"self": [...], "units": [[...]], "mask": [...], "slots": [...]}.

    auras: the aura spell IDs that get per-unit features (see unit_names).
    history: this episode's History; without one, changes are unknown.
    cast_state: a derived cast-state dict from caststate.derive (keys
    "casting", "cast_remaining_ms", "gcd_remaining_ms"), for recordings whose
    rows carry no casting field. It stands in for observation.self.casting in
    the "casting"/"cast_remaining" features and appends one "gcd_remaining"
    feature, so the self vector is self_width(derived=True) wide.
    """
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
    if cast_state is not None:
        cast = {"remaining_ms": cast_state.get("cast_remaining_ms")} if cast_state.get("casting") else {}
    tick = observation.get("tick", 0)
    health = {0: hp} if hp_known else {}
    for unit in ordered:
        value, known = _fraction(unit, "hp", "hp_max")
        if known:
            health[unit.get("slot")] = value
    view = {"count": 0}
    if history is not None:
        view = history.advance(tick, power if power_known else None, bool(cast), health)
    recent = []
    for key in ("d1", "d4"):
        earlier = view.get(key)
        recent += _change(power, power_known, earlier[0] if earlier else None)
    recent += _since(tick, view.get("power_drop")) + _since(tick, view.get("casting")) + (min(view["count"], HISTORY_TICKS) / HISTORY_TICKS,)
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
    ] + list(recent)
    if cast_state is not None:
        own.append(min(cast_state.get("gcd_remaining_ms") or 0, 4000) / 4000.0)
    auras = tuple(auras)
    rows = [_unit(body, body, players, pressure, True, auras, view)] + [_unit(u, body, players, pressure, False, auras, view) for u in ordered]
    slots = [0] + [u["slot"] for u in ordered]
    mask = [1] * len(rows)
    while len(rows) < MAX_UNITS:
        rows.append([0.0] * len(rows[0]))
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
