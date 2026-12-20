"""Invented recording fragments for the read-only Warsong comparison."""
import json
import unittest

from wsg_combat import outcome_counts, summarize


def visit(body='fixture-body', visit_id='one'):
    header = dict(t='header', body_guid=body, session_id='fixture-session', visit_id=visit_id,
                  episode='fixture-episode', tick_ms=250)
    source = dict(selfGuid=body, sessionId='fixture-session', visitId=visit_id)
    cast = dict(spellId=2054, remainingMs=1200, targetGuid='ally')
    flags = [dict(targetGuid='ally', auras=[dict(spellId=23335)])]
    raw = dict(source, players={body: dict(casting=cast)}, support=dict(playerAuras=flags),
               healing=dict(patients=[dict(guid='ally')]))
    obs = dict(map=489, self={'class': 5, 'level': 19, 'alive': True},
               known=dict(viewpoint='self', spellbook='full'),
               spells=[dict(id=2054, ready=True, ext=dict(familyId=2054, rank=1))])
    action = dict(source, capability='heal', spellId=2054, targetGuid='ally')
    row = dict(t='row', obs=obs, source='lua:sample', output=dict(action=action))
    return [header, dict(t='event', kind='encounter_observation', seq='1', value=raw),
            dict(row, seqs=dict(encounter='1'), action_id='first'),
            dict(t='outcome', action_id='first', status='sent', payload=dict(transport_written=True)),
            dict(t='event', kind='encounter_observation', seq='2', same=list(source),
                 value=dict(players={body: {}})),
            dict(row, seqs=dict(encounter='2'), action_id='second'),
            dict(t='outcome', action_id='second', status='failed',
                 payload=dict(transport_written=True, server_failure=105, server_failure_known=True)),
            dict(t='outcome', action_id='first', status='accepted',
                 payload=dict(transport_written=True, server_cast_start=True,
                              server_cast_go=True, effect_observed=True)),
            dict(t='end', complete=True, rows=2)]


class Comparison(unittest.TestCase):
    def test_late_result_and_omitted_fields(self):
        cls, stats = summarize(visit())
        self.assertEqual(cls, 'priest')
        self.assertEqual(stats['heal']['selected'], 2)
        self.assertEqual(stats['heal']['label_rejected_cast_in_progress'], 1)
        self.assertEqual(stats['heal/same_target_beyond_next_tick']['selected'], 1)
        self.assertEqual(stats['heal/target_carrier']['effect'], 1)
        self.assertEqual(stats['observations']['injured_carrier_patient'], 1)
        self.assertEqual(stats['spell/2054/family/2054/rank/1']['written'], 2)
        self.assertNotIn('fixture', json.dumps(stats))
        self.assertNotIn('ally', json.dumps(stats))

    def test_missing_ambiguous_and_unverified_results(self):
        summarize(visit())
        second = visit('other', 'two')
        del second[-2]
        _, stats = summarize(second)
        self.assertEqual(stats['heal']['unresolved'], 1)
        self.assertEqual(stats['heal']['effect'], 0)
        go = dict(status='sent', payload=dict(server_cast_go=True, transport_written=True))
        self.assertEqual(outcome_counts(2054, go)['go'], 1)
        self.assertEqual(outcome_counts(2054, go)['unresolved'], 1)
        for why in (dict(correlation_ambiguous=True), dict(spell_id=5187)):
            bad = dict(status='accepted', payload=dict(why, effect_observed=True))
            self.assertEqual(outcome_counts(2054, bad)['effect'], 0)
            self.assertEqual(outcome_counts(2054, bad)['unresolved'], 1)

    def test_hit_cast_and_interrupt_are_separate_observations(self):
        records = visit()
        raw = records[1]['value']
        raw['hostilePlayers'] = {'enemy': dict(meleeHitSelfAgeMs='0', casting=dict(spellId=116))}
        raw['support']['interrupts'] = [dict(targetGuid='creature')]
        raw['spells'] = {'5277': dict(known=True, ready=True, selfAuraKnown=True),
                         '2054': dict(capability='heal')}
        _, stats = summarize(records)
        facts = stats['observations']
        self.assertEqual(facts['enemy_cast_visible'], 1)
        self.assertEqual(facts['melee_hit_evasion_ready_aura_clear'], 1)
        self.assertEqual(facts['interrupt_option'], 1)
        self.assertEqual(facts['player_interrupt_option'], 0)
        self.assertEqual(stats['heal/same_target_direct_heal']['effect'], 1)
        raw['support']['interrupts'][0]['targetGuid'] = 'enemy'
        raw['spells']['5277']['selfAuraActive'] = True
        _, stats = summarize(records)
        self.assertEqual(stats['observations']['player_interrupt_option'], 1)
        self.assertEqual(stats['observations']['melee_hit_evasion_ready_aura_clear'], 0)

    def test_only_numeric_spell_metadata_reaches_totals(self):
        records = visit()
        records[2]['obs']['spells'][0]['ext']['rank'] = 'private'
        self.assertNotIn('private', json.dumps(summarize(records)))

    def test_reject_cut_mixed_or_duplicate_inputs(self):
        records = visit()
        for bad in (records[:-1], records + records, records[:-1] + [dict(t='gap')],
                    records[:2] + visit('other'), records[:3] + records[2:],
                    [dict(records[0], segment=1), dict(records[0], segment=3), *records[1:]],
                    records[:-1] + [dict(t='end', complete=False, rows=2)]):
            with self.assertRaises(ValueError):
                summarize(bad)
        records[2]['output']['action']['visitId'] = 'other'
        with self.assertRaises(ValueError):
            summarize(records)


if __name__ == '__main__':
    unittest.main()
