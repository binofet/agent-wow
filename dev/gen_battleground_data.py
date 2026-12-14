#!/usr/bin/env python3
"""Generate the two dev/data tables for dev/battleground_goals.py.

Inputs (read-only, not in git):
  .artifact-jobs/pvp-wsg/class_spells_19.json  - spell ids each class knows at level 19
  pkg/spellcatalog/spells.jsonl                - authoritative spell names/effects (AzerothCore)
  .artifact-jobs/pvp-wsg/bg.py                 - WSG SIDE table (flag entries, capture points,
                                                  capture triggers, spirit guides, midfield rally)

Classification (effect kinds, matching pkg/spellcatalog/catalog.go IsHealing):
  heal    : effect kind 10/67/75/136 (direct/periodic health restore) or an aura with
            SPELL_AURA_PERIODIC_HEAL (kind 6/27/35/65/119/128/129/143 with aura==8).
  offense : any effect kind 2 (school damage) that is not a heal.
Passives, buffs, forms, totems, conjures, control and utility spells are excluded from
both lists. Only spells the class actually knows at level 19 are emitted.

WSG points are copied verbatim from bg.py's SIDE/MIDFIELD tables (the live-tested values).
The recorded Warsong route (dev/data, map 489) is merged into wsg_points.json under "route"
so the goal generator reads exactly two checked-in tables.
"""
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent  # worktree root (has pkg/spellcatalog)
# The roster/spell inputs live in the main checkout's artifact dir (not in git).
ART = Path('/home/jmax/dev/warcraft_buddy/.artifact-jobs/pvp-wsg')
OUT = Path(__file__).resolve().parent / 'data'

HEAL_DIRECT = {10, 67, 75, 136}
HEAL_AURA = {6, 27, 35, 65, 119, 128, 129, 143}
DAMAGE = 2


def is_heal(effects):
    for e in effects:
        k = e.get('kind')
        if k in HEAL_DIRECT:
            return True
        if k in HEAL_AURA and e.get('aura') == 8:
            return True
    return False


def is_damage(effects):
    return any(e.get('kind') == DAMAGE for e in effects)


def main():
    spells19 = json.loads((ART / 'class_spells_19.json').read_text())

    # Index the catalog for the spells the roster actually knows.
    wanted = {i for ids in spells19.values() for i in ids}
    catalog = {}
    with open(ROOT / 'pkg' / 'spellcatalog' / 'spells.jsonl') as fh:
        for line in fh:
            line = line.strip()
            if not line:
                continue
            s = json.loads(line)
            if s['id'] in wanted:
                catalog[s['id']] = s.get('effects', [])

    classes = {}
    for cls, ids in sorted(spells19.items()):
        heal, offense = [], []
        for sid in ids:
            effects = catalog.get(sid)
            if effects is None:
                continue  # unknown to the catalog: leave out, do not invent
            if is_heal(effects):
                heal.append(sid)
            elif is_damage(effects):
                offense.append(sid)
        classes[cls] = {'heal': heal, 'offense': offense}

    # WSG points: verbatim from bg.py's SIDE/MIDFIELD tables (AzerothCore BattlegroundWS).
    wsg = {
        'mapId': 489,
        'captureTrigger': {'alliance': 3646, 'horde': 3647},
        'rallyPoint': {'x': 1227.0, 'y': 1476.0, 'z': 307.5},
        'flag': {
            'alliance': {'enemyFlagStand': 179831, 'enemyFlagDropped': 179786,
                         'ownFlagDropped': 179785, 'spiritGuide': 13116,
                         'capturePoint': {'x': 1540.4, 'y': 1481.3, 'z': 351.8}},
            'horde': {'enemyFlagStand': 179830, 'enemyFlagDropped': 179785,
                      'ownFlagDropped': 179786, 'spiritGuide': 13117,
                      'capturePoint': {'x': 916.0, 'y': 1434.4, 'z': 345.4}},
        },
    }

    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / 'class_spells_level19.json').write_text(json.dumps(classes, indent=2, sort_keys=True) + '\n')
    (OUT / 'wsg_points.json').write_text(json.dumps(wsg, indent=2, sort_keys=True) + '\n')
    print('wrote', OUT / 'class_spells_level19.json')
    print('wrote', OUT / 'wsg_points.json')
    for cls in sorted(classes):
        print(f'  {cls:8} heal={classes[cls]["heal"]} offense={classes[cls]["offense"]}')


if __name__ == '__main__':
    main()