#!/usr/bin/env python3
"""Build one Warsong Gulch battleground goal per roster row, from checked-in data.

The policy (behaviors/battleground.lua) takes everything side-specific from its
goal: route, capturePoint, captureTrigger, rallyPoint, role, guardPoint. It has
no spells: all combat is the attached encounter session's shared class library,
which the policy hands enemies to with an `engage` command (Joel, 16 Dec: one
combat code for questing, dungeons and PvP). This generator turns a roster row
into that goal using two data tables under dev/data/ (class_spells_level19.json,
read only to plan roles, and wsg_points.json) plus the recorded Warsong route. It is preparation only: nothing is sent to the
realm here.

Usage:
  python3 dev/battleground_goals.py --roster PATH --out DIR
      Writes one <name>.goal.json per roster row into DIR.
  python3 dev/battleground_goals.py --print NAME
      Prints the single goal for NAME (for inspection/testing).

A value the inputs cannot supply is left out of the goal and reported on stderr,
never invented (no coordinates, spell ids or trigger ids are fabricated).
"""
import argparse
import json
import sys
from pathlib import Path

DATA = Path(__file__).resolve().parent / 'data'
# All data tables are checked in under dev/data/ so the generator is fully
# reproducible from a fresh checkout; nothing is read from a private artifact dir.
CLASS_SPELLS = DATA / 'class_spells_level19.json'
WSG_POINTS = DATA / 'wsg_points.json'

ALLOW = [
    'buddy-actions.status', 'buddy-battleground.state', 'buddy-battleground.queue_join',
    'buddy-battleground.port', 'buddy-battleground.leave', 'buddy-actions.encounter_observation',
    'buddy-world.snapshot', 'session.send_event', 'buddy-actions.use_game_object',
    'buddy-actions.press_area_trigger', 'buddy-actions.release_spirit',
    'buddy-battleground.spirit_healer_queue', 'buddy-actions.acquire_interaction',
    'buddy-actions.travel_to', 'buddy-actions.release_interaction',
]


def load_data():
    spells = json.loads(CLASS_SPELLS.read_text())
    wsg = json.loads(WSG_POINTS.read_text())
    return spells, wsg


def load_route():
    """The recorded verified route points (map 489), checked in with the WSG points."""
    route = json.loads(WSG_POINTS.read_text()).get('route')
    if not route:
        raise FileNotFoundError('no route points in %s' % WSG_POINTS)
    return route


def is_healer(row, spells):
    """True when the row's class has at least one level-19 heal spell in the table."""
    known = spells.get(row.get('class'))
    return bool(known and known.get('heal'))


# Per-class role plan, derived from the live map's per-faction composition
# (bg.py SIDE/ROLES/RAIDERS): each class maps to an ordered list of
# (role, is_raider) slots handed to that class's bodies in roster order; a class
# with more bodies than slots gives the extras the last slot. Class-based and
# never player names, so the plan is reproducible from the roster. Since the
# 10v10 decision (14 Dec) the warlock is the only defender, both priests escort,
# paladins attack, and hunter and rogue hunt the enemy carrier; warrior, mage
# and druid each give one raider (they join the raid while our flag is carried).
# The 10-body side is 1 defender, 2 escorts, 2 hunters, 5 attackers (3 raiders);
# the full 15-body roster adds two shamans: 1/3/2/9 with 4 raiders.
ROLE_SLOTS = {
    'warlock': (('defender', False),),
    'priest':  (('escort', False), ('escort', False)),
    'paladin': (('attacker', False), ('attacker', False)),
    'hunter':  (('hunter', False),),
    'rogue':   (('hunter', False),),
    'shaman':  (('escort', False), ('attacker', True)),  # not in the 10v10 roster today
    'warrior': (('attacker', True), ('attacker', False)),
    'mage':    (('attacker', True), ('attacker', False)),
    'druid':   (('attacker', True), ('attacker', False)),
}


def _role_and_raider(rows):
    """{name: (role, raider_bool)} from ROLE_SLOTS, roster order within each class."""
    plan = {}
    for faction in ('alliance', 'horde'):
        by_class = {}
        for r in rows:
            if r.get('faction') == faction:
                by_class.setdefault(r.get('class'), []).append(r)
        for cls, bodies in by_class.items():
            slots = ROLE_SLOTS.get(cls) or (('attacker', False),)
            for i, r in enumerate(bodies):
                role, raider = slots[i] if i < len(slots) else slots[-1]
                plan[r.get('name') or r.get('account')] = (role, raider)
    return plan


def assign_roles(rows, spells=None):
    """Deterministic per-faction role plan for the generated goals: {name: role}.

    Roles come from ROLE_SLOTS (class-based, derived from the live map's
    composition), never from hard-coded names. ``spells`` is accepted for
    call-site compatibility; the plan no longer depends on it.
    """
    return {name: v[0] for name, v in _role_and_raider(rows).items()}


def assign_raiders(rows):
    """{name: raider_bool}: attackers marked to join the raid while our flag is
    carried (the policy's p.raider). Derived from the same ROLE_SLOTS plan."""
    return {name: v[1] for name, v in _role_and_raider(rows).items()}


def world(gameObjectEntry=None, creatureEntry=None):
    params = {}
    if gameObjectEntry is not None:
        params['gameObjectEntry'] = gameObjectEntry
    if creatureEntry is not None:
        params['creatureEntry'] = creatureEntry
    return dict(method='buddy-world.snapshot', params=params,
                select=['requestedGameObjects', 'requestedCreatures'])


def build(row, spells, wsg, route, missing, role=None, raider=False):
    """One goal dict for a roster row. Records every value it could not fill."""
    faction = row.get('faction')
    name = row.get('name') or row.get('account')

    if faction not in ('alliance', 'horde'):
        missing.append('%s: unknown faction %r' % (name, faction))
    flag = wsg.get('flag', {}).get(faction, {})
    trigger = wsg.get('captureTrigger', {}).get(faction)

    params = dict(bgTypeId=2, role=role or 'attacker')
    if flag.get('capturePoint'):
        params['capturePoint'] = flag['capturePoint']
        # Defenders hold their own flag room; guardPoint is the own capture point.
        params['guardPoint'] = flag['capturePoint']
    else:
        missing.append('%s: no capture point for faction %r' % (name, faction))
    if trigger is not None:
        params['captureTrigger'] = trigger
    else:
        missing.append('%s: no capture trigger for faction %r' % (name, faction))
    if wsg.get('rallyPoint'):
        params['rallyPoint'] = wsg['rallyPoint']
    else:
        missing.append('%s: no rally point in the table' % name)
    if route:
        params['route'] = route
    else:
        missing.append('%s: no route points' % name)

    # Live match params (mirrors bg.py match_goal): the raider overlay, own-flag
    # world state, the enemy base, and the raid-gather tuning. All read from the
    # checked-in data tables.
    match = wsg.get('match', {})
    if raider:
        params['raider'] = True
    if flag.get('ownFlagState') is not None:
        params['ownFlagState'] = flag['ownFlagState']
    else:
        missing.append('%s: no ownFlagState for faction %r' % (name, faction))
    enemy_flag = wsg.get('flag', {}).get('horde' if faction == 'alliance' else 'alliance', {})
    if enemy_flag.get('ownFlagState') is not None:
        params['enemyFlagState'] = enemy_flag['ownFlagState']
    else:
        missing.append('%s: no enemy flag state for faction %r' % (name, faction))
    if enemy_flag.get('capturePoint'):
        params['enemyBase'] = enemy_flag['capturePoint']
    else:
        missing.append('%s: no enemy capture point for faction %r' % (name, faction))
    for key in ('returners', 'raidGroup', 'gatherSeconds'):
        if match.get(key) is not None:
            params[key] = match[key]

    goal = dict(id='wsg-' + str(name).lower(), kind='battleground_cycle', params=params,
                allow=ALLOW,
                observations=dict(
                    bg=dict(method='buddy-battleground.state', params={},
                            select=['sessionId', 'revision', 'slots', 'lastJoinResult', 'scoreboard', 'spiritHealer', 'worldStates']),
                    enc=dict(method='buddy-actions.encounter_observation', params={},
                             select=['sessionId', 'selfGuid', 'visitId', 'mapId', 'players', 'hostilePlayers',
                                     'spells', 'support.playerAuras', 'recovery', 'healing']),
                    enemyFlagStand=world(gameObjectEntry=flag.get('enemyFlagStand')),
                    enemyFlagDropped=world(gameObjectEntry=flag.get('enemyFlagDropped')),
                    ownFlagDropped=world(gameObjectEntry=flag.get('ownFlagDropped')),
                    spiritGuide=world(creatureEntry=flag.get('spiritGuide')),
                ))
    return goal


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--roster', help='path to roster.json (the {"rows": [...]} file)')
    ap.add_argument('--out', help='directory to write one <name>.goal.json per row into')
    ap.add_argument('--print', dest='one', help='print the single goal for this character name')
    args = ap.parse_args(argv)

    spells, wsg = load_data()
    route = load_route()

    if args.one:
        rows = json.loads(Path(args.roster).read_text())['rows'] if args.roster else []
        roles = assign_roles(rows, spells)
        raiders = assign_raiders(rows)
        for row in rows:
            if row.get('name') == args.one:
                missing = []
                key = row.get('name') or row.get('account')
                goal = build(row, spells, wsg, route, missing,
                             role=roles.get(key), raider=raiders.get(key, False))
                print(json.dumps(goal, indent=2))
                for m in missing:
                    print('MISSING: ' + m, file=sys.stderr)
                return
        print('no roster row named %r' % args.one, file=sys.stderr)
        return 1

    if not args.roster or not args.out:
        ap.error('--roster and --out are required (or use --print NAME)')
    rows = json.loads(Path(args.roster).read_text())['rows']
    roles = assign_roles(rows, spells)
    raiders = assign_raiders(rows)
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    all_missing = []
    for row in rows:
        missing = []
        key = row.get('name') or row.get('account')
        goal = build(row, spells, wsg, route, missing,
                     role=roles.get(key), raider=raiders.get(key, False))
        all_missing.extend(missing)
        name = key.lower()
        (out / (name + '.goal.json')).write_text(json.dumps(goal) + '\n')
    print('wrote %d goals to %s' % (len(rows), out))
    for m in all_missing:
        print('MISSING: ' + m, file=sys.stderr)
    return 0


if __name__ == '__main__':
    sys.exit(main())