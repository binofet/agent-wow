"""Read closed, explicitly selected Warsong visits. Print only aggregate counts.

python3 -B dev/policy_train/wsg_combat.py RECORD_ROOT --start-minute 2026-12-20T00:14 2026-12-20T00:41

Each UTC minute identifies a match by episode start, not a cutoff on its rows.
Use only with permitted samples. Counts of observations are not independent
opportunities, and a cast GO without an effect is not a confirmed heal or hit.
"""
import argparse
from collections import Counter, defaultdict
from concurrent.futures import ProcessPoolExecutor
from datetime import datetime, timezone
import json

import castlabels
import rows


FLAGS = {23333, 23335}
CLASSES = {1: 'warrior', 2: 'paladin', 3: 'hunter', 4: 'rogue', 5: 'priest',
           6: 'death_knight', 7: 'shaman', 8: 'mage', 9: 'warlock', 11: 'druid'}


def start(header):
    return datetime.fromtimestamp(header['started_unix_ms'] / 1000, timezone.utc).strftime('%Y-%m-%dT%H:%M')


def identity(header):
    return tuple(header.get(key) for key in ('body_guid', 'session_id', 'visit_id'))


def outcome_counts(spell, outcome):
    counts = Counter(selected=1)
    outcome = outcome or {}
    p = outcome.get('payload') or {}
    if p.get('spell_id', spell) != spell:
        counts.update(['mismatched_spell', 'unresolved'])
        return counts
    status = outcome.get('status')
    if p.get('transport_written') is True:
        counts['written'] += 1
    if p.get('correlation_ambiguous'):
        counts.update(['ambiguous', 'unresolved'])
        return counts
    counts['label_' + castlabels.cast_label(outcome)] += 1
    for key, field in [('start', 'server_cast_start'), ('go', 'server_cast_go'),
                       ('effect', 'effect_observed'), ('server_failure', 'server_failure_known')]:
        if p.get(field) is True:
            counts[key] += 1
    if status in ('failed', 'not_sent'):
        counts[status] += 1
    elif status in (None, 'unknown') or not (counts['effect'] or counts['server_failure']):
        counts['unresolved'] += 1
    return counts


def spell_key(spell, book):
    ext = book.get(spell, {}).get('ext', {})
    def number(value):
        return value if type(value) is int and 0 <= value < 2**32 else '?'
    return f"spell/{number(spell)}/family/{number(ext.get('familyId'))}/rank/{number(ext.get('rank'))}"


def carriers(obs):
    return {p['targetGuid'] for p in obs.get('support', {}).get('playerAuras', [])
            if any(a.get('spellId') in FLAGS and
                   (not a.get('durationKnown') or a.get('remainingMs', 0) > 0)
                   for a in p.get('auras', []))}


def opportunities(raw, facts, tags, action, me, tick_ms):
    """Count simultaneous observations, without simulating any policy presses."""
    own = raw['players'][raw['selfGuid']]
    enemies = raw.get('hostilePlayers', {})
    flags = carriers(raw)
    if raw['selfGuid'] in flags:
        facts['carrying'] += 1
    if flags:
        facts['visible_carrier'] += 1
    patients = raw.get('healing', {}).get('patients', [])
    if any(p.get('guid') in flags for p in patients):
        facts['injured_carrier_patient'] += 1
    if action.get('targetGuid') in flags:
        tags.append('target_carrier')
    if any(p.get('casting') for p in enemies.values()):
        facts['enemy_cast_visible'] += 1
    interrupts = raw.get('support', {}).get('interrupts', [])
    if interrupts:
        facts['interrupt_option'] += 1
    if any(option.get('targetGuid') in enemies for option in interrupts):
        facts['player_interrupt_option'] += 1
    # Same hit recency as encounter-kite. Repeated rows count separately.
    # This does not establish reach, pose freshness or freedom from control.
    if me.get('alive') and any(0 <= int(p['meleeHitSelfAgeMs']) <= 1500
                               for p in enemies.values() if p.get('meleeHitSelfAgeMs') is not None):
        facts['recent_melee_hit'] += 1
        evasion = raw.get('spells', {}).get('5277', {})
        if evasion.get('known') and evasion.get('ready'):
            facts['melee_hit_evasion_ready'] += 1
            if evasion.get('selfAuraKnown') and not evasion.get('selfAuraActive'):
                facts['melee_hit_evasion_ready_aura_clear'] += 1
    if action.get('capability') != 'heal':
        return
    cast = own.get('casting') or {}
    if cast.get('remainingMs', 0) > 0:
        tags.append('during_cast')
        if cast.get('targetGuid') and cast['targetGuid'] == action.get('targetGuid'):
            tags.append('same_cast_target')
            if cast['remainingMs'] > tick_ms:
                tags.append('same_target_beyond_next_tick')
            rank = raw.get('spells', {}).get(str(cast.get('spellId')), {})
            if rank.get('capability') == 'heal':
                tags.append('same_target_direct_heal')
    if own.get('moving') and own.get('movementKnown'):
        tags.append('moving')
    if action.get('needsApproach'):
        tags.append('needs_approach')


def summarize(records):
    """One validated body/session/visit. Resolve by original action ID, never by rank or time."""
    stats = defaultdict(Counter)
    facts = stats['observations']
    final, presses, actions = {}, [], set()
    header = end = previous = seq = segment = None
    raw = {}
    cls = None
    for r in records:
        kind = r['t']
        if end or kind == 'gap' or not header and kind != 'header':
            raise ValueError('incomplete or mixed sample')
        if kind == 'header':
            if not all(identity(r)) or header and (identity(header) != identity(r) or
                                                  r['episode'] != header['episode']):
                raise ValueError('unbound visit or crossed identity')
            if header and (segment is None or r.get('segment') != segment + 1):
                raise ValueError('incomplete segment sequence')
            segment = r.get('segment')
            header = header or r
            raw, seq = {}, None
        elif kind == 'event' and r['kind'] == 'encounter_observation':
            # Only the named fields survive a delta. Never carry an omitted cast forward.
            raw = {**{k: raw[k] for k in r.get('same', [])}, **r['value']}
            seq = r['seq']
        elif kind == 'outcome':
            final[r['action_id']] = r
        elif kind == 'signal':
            if r['kind'] == 'death' and r.get('slot') == 0:
                facts['deaths'] += 1
                if previous:
                    facts['evasion_ready_last_alive'] += 1
                previous = None
            elif r['kind'] == 'world_state':
                facts['world_state_signals'] += 1
        elif kind == 'end':
            end = r
        elif kind == 'row':
            obs = r['obs']
            me = obs['self']
            cls = cls or me['class']
            if (obs.get('map') != 489 or me.get('class') != cls or me.get('level') != 19 or
                    not r['source'].startswith('lua:') or obs['known']['viewpoint'] != 'self' or
                    obs['known']['spellbook'] != 'full'):
                raise ValueError('expected level 19 Warsong Lua with full own spellbook')
            facts['decisions'] += 1
            book = {s['id']: s for s in obs['spells']}
            if me.get('alive') is True:
                previous = book.get(5277, {}).get('ready') is True
            for s in book.values():
                key = spell_key(s['id'], book)
                stats[key]['learned_rows'] += 1
                if s.get('ready'):
                    stats[key]['ready_rows'] += 1
            action = r.get('output', {}).get('action') or {}
            cap = action.get('capability')
            spell = action.get('spellId')
            action_id = r.get('action_id')
            if action_id:
                if action_id in actions:
                    raise ValueError('duplicate action in same visit')
                actions.add(action_id)
            tags = []
            if seq and seq == r.get('seqs', {}).get('encounter'):
                if tuple(raw.get(k) for k in ('selfGuid', 'sessionId', 'visitId')) != identity(header):
                    raise ValueError('encounter identity mismatch')
                opportunities(raw, facts, tags, action, me, header['tick_ms'])
            else:
                facts['missing_encounter'] += 1
            if spell:
                if any(k in action and action[k] != v for k, v in
                       zip(('selfGuid', 'sessionId', 'visitId'), identity(header))):
                    raise ValueError('foreign action')
                key = spell_key(spell, book)
                group = cap if cap in ('heal', 'offense', 'cast_spell', 'interrupt', 'buff', 'cleanse') else 'other'
                if action.get('controlBreak'):
                    tags.append('break_control')
                presses.append((action_id, spell, [key, group] + [group + '/' + t for t in tags]))
    if not end or not end.get('complete') or not cls or end['rows'] != facts['decisions']:
        raise ValueError('missing complete end or wrong row count')
    for action_id, spell, groups in presses:
        counts = outcome_counts(spell, final.get(action_id) if action_id else None)
        for key in groups:
            stats[key].update(counts)
    facts['visits'] += 1
    return CLASSES[cls], stats


def visit(path):
    return summarize(rows.records(path))


def compare(root, starts):
    selected, seen = [], set()
    for path in rows.episodes(root):
        stream = rows.records(path)
        header = next(stream)
        minute = start(header)
        if minute not in starts:
            continue
        first = next((r for r in stream if r['t'] == 'row'), None)
        if not first or first['obs'].get('map') != 489:
            continue
        if identity(header) in seen:
            raise ValueError('duplicate visit')
        seen.add(identity(header))
        selected.append((minute, path))
    if {m for m, _ in selected} != set(starts):
        raise ValueError('requested match missing')
    result = {minute: defaultdict(lambda: defaultdict(Counter)) for minute in starts}
    with ProcessPoolExecutor() as pool:
        for (minute, _), (cls, stats) in zip(selected, pool.map(visit, (p for _, p in selected))):
            for key, counts in stats.items():
                result[minute][cls][key].update(counts)
    return result


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root')
    parser.add_argument('--start-minute', nargs='+', required=True)
    args = parser.parse_args()
    print(json.dumps(compare(args.root, args.start_minute), sort_keys=True, indent=2))
