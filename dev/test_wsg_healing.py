"""Warsong triage through the real Lua encounter, using invented patients."""
import copy
import unittest

import test_encounter_kite as kite


def patient(o, who='5', hp=310, yards=12, carrier=False):
    me = o['players']['4']
    o['players'][who] = dict(kite.player(who, me['x'] + yards, 1), health=hp, mapId=o['mapId'])
    o['healing']['patients'].append(dict(guid=who, health=hp, maxHealth=500, distance=yards))
    auras = [dict(spellId=23335)] if carrier else []
    o['support']['playerAuras'].append(dict(targetGuid=who, complete=True, auras=auras))


def sample(cls=5, moving=False, hp=310, yards=12, casting=False, area=489):
    o = kite.observation(True)
    me = o['players']['4']
    o.update(mapId=area, hostilePlayers={})
    o.pop('targetMovement')
    me.update(classId=cls, level=19, mapId=area, power=300, moving=moving)
    o['spells'] = {}
    h = o['healing']
    h.update(spells=[], caster=dict(guid='4', ready=not moving and not casting, mana=300))
    direct = [(2050, 51, 59, 1500, 1), (2054, 318, 117, 3000, 16)]
    family, ranks, cost = 139, [139, 6074], 63
    if cls == 11:
        direct = [(5185, 44, 56, 1500, 1), (5187, 219, 93, 2500, 14)]
        family, ranks, cost = 774, [774, 1058, 1430], 60
    for spell, amount, mana, cast, level in direct:
        rank = 3 if spell == 5187 else 1
        h['spells'].append(dict(spellId=spell, cost=mana, amount=amount, minRange=0, maxRange=40,
                                castMs=cast, level=level, rank=rank))
        o['spells'][str(spell)] = dict(known=True, ready=h['caster']['ready'], available=True,
                                       capability='heal', metadataKnown=True, castTimeMs=cast,
                                       targetRule='ally', minRange=0, maxRange=40)
    for rank, spell in enumerate(ranks, 1):
        o['spells'][str(spell)] = dict(known=True, ready=False, available=True, metadataKnown=True,
                                       capability='generic', rank=rank, familyId=family,
                                       cost=str(cost), powerType=0, castTimeMs=0, globalCooldownMs=1500,
                                       minRange=0, maxRange=40, selfCastSupported=True,
                                       auraEffects=[dict(kind=6, aura=8, a=21, b=0)])
    if casting:
        me['casting'] = dict(spellId=direct[-1][0], targetGuid='5', remainingMs=1250)
    patient(o, hp=hp, yards=yards)
    return o


@unittest.skipUnless(kite.BINARY, 'requires luapolicy')
class Triage(unittest.TestCase):
    setUpClass = classmethod(kite.Kite.setUpClass.__func__)
    play = kite.Kite.play

    def decide(self, o, **kw):
        return self.play(o, role='healer', engage=False, **kw)[0]

    def test_finish_a_useful_cast_then_reassess(self):
        for cls, spell in ((5, 2054), (11, 5187)):
            o = sample(cls, casting=True)
            n = sample(cls)
            held = [kite.pending(1, 'heal')]
            first, next_turn = self.play(o, dict(now=1400, obs=n, reload=True),
                                         pending=held, role='healer', engage=False)
            self.assertNotIn('action', first)
            self.assertEqual(first['healingCast']['spellId'], spell)
            self.assertEqual(first['retainedUnknownActions'], held)
            self.assertEqual(next_turn['action']['spellId'], spell)

    def test_new_emergency_and_unrelated_or_expired_cast(self):
        o = sample(casting=True)
        patient(o, '6', hp=75)
        for status in ('unknown', 'pending'):
            r = self.decide(o, pending=[kite.pending(2, 'heal', status)])
            self.assertEqual((r['action']['targetGuid'], r['action']['spellId']), ('6', 2054))
        for change in (dict(remainingMs=0), dict(spellId=585), dict(targetGuid='8')):
            o = sample(casting=True)
            o['players']['4']['casting'].update(change)
            self.assertEqual(self.decide(o)['action']['capability'], 'heal')
        o = sample(casting=True, hp=70)
        self.assertEqual(self.decide(o)['action']['targetGuid'], '5')

    def test_moving_healer_and_no_direct_rank(self):
        for cls, instant in ((5, 6074), (11, 1430)):
            o = sample(cls, moving=True)
            for direct in (True, False):
                if not direct:
                    o['healing']['spells'] = []
                a = self.decide(o)['action']
                self.assertEqual((a['capability'], a['spellId'], a['targets']),
                                 ('cast_spell', instant, dict(mask=2, objectGuid='5')))
            o['support']['playerAuras'][-1]['auras'] = [dict(spellId=instant, durationKnown=True,
                                                              remainingMs=0)]
            self.assertEqual(self.decide(o)['action']['spellId'], instant)

    def test_claims_with_only_a_learned_warsong_periodic_family(self):
        for cls, instant in ((5, 6074), (11, 1430)):
            o = sample(cls, moving=True)
            o['spells'] = {str(instant): o['spells'][str(instant)]}
            o['healing']['spells'] = []
            fresh = dict(o, hostRequested=True, hostOwned=False)
            claim, owned = self.play(fresh, dict(now=350, obs=o), role='healer', engage=False)
            self.assertEqual(claim['encounterOwnership']['visitId'], '1')
            self.assertEqual(owned['action'].get('spellId'), instant)
            fresh['mapId'] = fresh['players']['4']['mapId'] = 429
            self.assertNotIn('encounterOwnership', self.decide(fresh))

    def test_known_aura_range_rank_and_mana(self):
        o = sample(moving=True)
        for change in (dict(complete=False), dict(auras=[dict(spellId=139, casterGuid='3')])):
            n = copy.deepcopy(o)
            n['support']['playerAuras'][-1].update(change)
            self.assertEqual(self.decide(n)['action']['capability'], 'heal')
        o['spells']['6074']['known'] = False
        self.assertEqual(self.decide(o)['action']['spellId'], 139)
        for change in (dict(cost='301'), dict(available=False), dict(metadataKnown=False),
                       dict(auraEffects=[]), dict(castTimeMs=1500), dict(maxRange=10)):
            n = copy.deepcopy(o)
            n['spells']['139'].update(change)
            self.assertEqual(self.decide(n)['action']['capability'], 'heal')
        o = sample(moving=True, yards=44)
        self.assertEqual(self.decide(o)['action']['capability'], 'approach_target')
        self.assertEqual(self.decide(sample(moving=True, area=429))['action']['capability'], 'heal')
        self.assertEqual(self.decide(sample(casting=True, area=429))['action']['capability'], 'heal')

    def test_carrier_with_equal_need_and_an_emergency_elsewhere(self):
        o = sample()
        patient(o, '6', hp=310, carrier=True)
        self.assertEqual(self.decide(o)['action']['targetGuid'], '6')
        patient(o, '7', hp=60)
        self.assertEqual(self.decide(o)['action']['targetGuid'], '7')
        o = sample(hp=55)
        patient(o, '6', hp=160, carrier=True)
        self.assertEqual(self.decide(o)['action']['targetGuid'], '5')

    def test_unlearned_aura_rank_and_missing_direct_list(self):
        o = sample(11, moving=True)
        o['spells'].pop('1430')
        o['support'].update(auraSpells={'1430': dict(metadataKnown=True, familyId=774)})
        o['support']['playerAuras'][-1]['auras'] = [dict(spellId=1430, casterGuid='7')]
        self.assertEqual(self.decide(o)['action']['capability'], 'heal')
        o['support']['playerAuras'][-1]['auras'] = []
        o['healing'].pop('spells')
        self.assertEqual(self.decide(o)['action']['spellId'], 1058)
        o['healing']['caster']['mana'] = 0
        self.assertNotIn('action', self.decide(o))

    def test_paid_cast_and_last_known_range(self):
        o = sample(casting=True)
        o['healing']['spells'] = []
        o['healing']['caster']['mana'] = 0
        self.assertEqual(self.decide(o)['healingCast']['spellId'], 2054)
        for yards in (None, 45):
            n = sample(casting=True)
            n['healing']['patients'][0]['distance'] = yards
            r = self.decide(n)
            self.assertNotIn('healingCast', r)
            self.assertEqual(r['action']['capability'], 'heal' if yards is None else 'approach_target')

    def test_fresh_progress_and_frozen_cast_after_reload(self):
        start = sample(11, hp=325, yards=30, casting=True)
        later = copy.deepcopy(start)
        later['players']['4']['casting']['remainingMs'] = 1000
        a, b, c = self.play(start, dict(now=350, obs=later), dict(now=600, obs=later, reload=True),
                            role='healer', engage=False)
        self.assertEqual([r['healingCast']['remainingMs'] for r in (a, b)], [1250, 1000])
        self.assertEqual(c['action']['spellId'], 5187)

    def test_rapid_change_and_manual_press_remain_possible(self):
        a = sample(11, hp=400, casting=True)
        b = sample(11, hp=295, casting=True)
        c = sample(11, hp=290, casting=True)
        command = dict(task='cast_spell', id='chosen-now', spellId=1058, targets=dict(mask=2, objectGuid='5'))
        start, falling, manual = self.play(a, dict(now=350, obs=b, reload=True),
                                           dict(now=600, obs=c, command=command),
                                           role='healer', engage=False)
        self.assertEqual(start['healingCast']['spellId'], 5187)
        self.assertEqual(falling['action']['capability'], 'heal')
        self.assertEqual(manual['action']['spellId'], 1058)

    def test_busy_is_not_a_cast_or_a_veto(self):
        o = sample(hp=260)
        o['healing']['caster']['ready'] = False
        o['healing']['reason'] = 'healing_caster_busy'
        held = kite.pending(21, 'heal')
        held['action'].update(spellId=2054, targetGuid='5')
        pending = kite.pending(22, 'heal', 'transport_accepted')
        pending['action'].update(spellId=2054, targetGuid='5')
        manual = dict(task='cast_spell', id='renew-now', spellId=6074, targets=dict(mask=2, objectGuid='5'))
        a, b, c = self.play(o, dict(now=350, obs=o, pending=[held, pending], reload=True),
                            dict(now=600, obs=sample(casting=True), pending=[held], command=manual),
                            pending=[held], role='healer', engage=False)
        self.assertEqual([r['action']['spellId'] for r in (a, b, c)], [2054, 2054, 6074])
        self.assertEqual(c['actionRequestId'], 'spell:cast:renew-now')
        self.assertEqual(len({r['action']['observationSequence'] for r in (a, b, c)}), 3)
        for r in (a, b, c):
            self.assertEqual(r['retainedUnknownActions'], [held])

    def test_owner_instant_presses_keep_distinct_results_through_reload(self):
        o = sample(5, hp=310, casting=True)
        earlier = kite.pending(20, 'heal', 'transport_accepted')
        earlier['action'].update(spellId=2054, targetGuid='5')
        press = dict(task='cast_spell', id='one', spellId=6074, targets=dict(mask=2, objectGuid='5'))
        payload = dict(capability='cast_spell', policy_request_id='spell:cast:one', spell_id=6074,
                       target_guid='5')
        # Inspect the real policy checkpoint, without changing its decisions.
        source = self.source.replace('results[i]=output',
                                     'output.requests=s.export_state().data.spellInvocation.data; results[i]=output')
        for outcome in ('transport_accepted', 'unknown'):
            held = kite.pending(21, 'cast_spell', outcome)
            held['action'].update(spellId=6074, targetGuid='5')
            result = dict(action_id='21', outcome=outcome, payload=payload)
            late = dict(action_id='21', outcome='failed', payload=dict(
                capability='cast_spell', spell_id=6074, server_failure_known=True, server_failure=105))
            rows = [dict(now=100, obs=o, pending=[earlier], command=press),
                    dict(now=350, obs=o, pending=[held], command=dict(press, id='two'), receipt=result, reload=True),
                    dict(now=600, obs=o, receipt=late, command=press, reload=True)]
            a, b, c = self.bridge.evaluate(source, dict(intent=dict(role='healer'), rows=rows))['results']
            self.assertEqual([r.get('actionRequestId') for r in (a, b)], ['spell:cast:one', 'spell:cast:two'])
            self.assertEqual(b['requests']['archived']['one']['actionId'], '21')
            if outcome == 'unknown':
                self.assertEqual(b['retainedUnknownActions'], [held])
                self.assertEqual(b['requests']['archived']['one']['receipt']['outcome'], 'unknown')
            self.assertEqual(c['requests']['archived']['one']['receipt']['serverFailure'], 105)
            self.assertEqual(c['requests']['current']['id'], 'two')
            self.assertNotIn('receipt', c['requests']['current'])
            self.assertNotEqual(c.get('actionRequestId'), 'spell:cast:one')

    def test_new_patients_and_range_edges(self):
        moving = sample(11, moving=True, hp=350, yards=40)
        moving['healing']['spells'] = []
        self.assertEqual(self.decide(moving)['action']['spellId'], 1430)
        for distance in (None, 41):
            n = copy.deepcopy(moving)
            n['healing']['patients'][0]['distance'] = distance
            self.assertNotIn('action', self.decide(n))
        o = sample(hp=395, casting=True)
        patient(o, '7', hp=170, yards=18)
        self.assertEqual(self.decide(o)['action']['targetGuid'], '7')
        o = sample(hp=420, yards=22)
        self.assertEqual(self.decide(o)['action']['spellId'], 2050)
        o = sample(moving=True, hp=380)
        o['healing']['patients'][0].update(guid='4', distance=0)
        o['players']['4']['health'] = 380
        self.assertEqual(self.decide(o)['action']['targets'], dict(mask=2, objectGuid='4'))

    def test_second_patient_while_escorting(self):
        # Different injuries and distances from the single-patient cases.
        for cls, direct, periodic in ((5, 2054, 6074), (11, 5187, 1430)):
            with self.subTest(cls=cls):
                start = sample(cls, hp=273, yards=32, casting=True)
                patient(start, '8', hp=362, yards=7, carrier=True)
                changed = copy.deepcopy(start)
                changed['players']['8']['health'] = changed['healing']['patients'][1]['health'] = 111
                changed['players']['4']['casting']['remainingMs'] = 900
                moving = copy.deepcopy(changed)
                moving['players']['4'].pop('casting')
                moving['players']['4']['moving'] = True
                covered = copy.deepcopy(moving)
                covered['support']['playerAuras'][-1]['auras'].append(dict(spellId=periodic))
                first, urgent, mobile, overlap = self.play(
                    start, dict(now=450, obs=changed, reload=True),
                    dict(now=800, obs=moving), dict(now=1150, obs=covered, reload=True),
                    role='healer', engage=False)
                self.assertEqual(first['healingCast']['targetGuid'], '5')
                self.assertEqual([(r['action']['targetGuid'], r['action']['spellId'])
                                  for r in (urgent, mobile, overlap)],
                                 [('8', direct), ('8', periodic), ('8', direct)])

    def test_range_is_not_lost_while_an_earlier_heal_is_in_flight(self):
        for cls, direct in ((5, 2054), (11, 5187)):
            far = sample(cls, hp=72, moving=True, yards=56)
            near = sample(cls, hp=72, yards=27)
            held = kite.pending(13, 'heal', 'transport_accepted')
            held['action'].update(spellId=direct, targetGuid='5')
            a, b = self.play(far, dict(now=350, obs=near, pending=[held], reload=True),
                             role='healer', engage=False, pending=[held])
            reach = a['action']
            self.assertEqual((reach['capability'], reach['targetGuid'], reach['rangeYards']),
                             ('approach_target', '5', 40))
            self.assertEqual((b['action']['capability'], b['action']['spellId']), ('heal', direct))
            # Do not take over an outstanding movement or alter shared PvE.
            move = kite.pending(14, 'approach_target', 'transport_accepted')
            self.assertEqual(self.decide(far, pending=[held, move])['action']['capability'], 'heal')
            pve = sample(cls, hp=72, moving=True, yards=56, area=429)
            self.assertEqual(self.decide(pve, pending=[held])['action']['capability'], 'heal')

    def test_manual_cast_then_instant_before_the_direct_result(self):
        for cls, direct, instant in ((5, 2054, 6074), (11, 5187, 1430)):
            o = sample(cls)
            cmd = dict(task='cast_spell', id='direct', spellId=direct, requirements=dict(stationary=False),
                       targets=dict(mask=2, objectGuid='5'))
            next_cmd = dict(cmd, id='instant', spellId=instant)
            cast = dict(capability='cast_spell', spell_id=direct, target_guid='5')
            for outcome in ('transport_accepted', 'unknown'):
                receipt = dict(action_id='31', outcome=outcome,
                               payload=dict(cast, policy_request_id='spell:cast:direct'))
                held = kite.pending(31, 'cast_spell', outcome)
                held['action'].update(spellId=direct, targetGuid='5')
                late = dict(action_id='31', outcome='failed',
                            payload=dict(cast, server_failure_known=True, server_failure=105))
                _, a, b, c = self.play(o, dict(now=350, obs=o, command=cmd),
                                        dict(now=600, obs=o, command=next_cmd, pending=[held],
                                             receipt=receipt, reload=True),
                                        dict(now=850, obs=o, receipt=late, command=cmd, reload=True),
                                        role='healer', engage=False)
                self.assertEqual([r.get('actionRequestId') for r in (a, b)],
                                 ['spell:cast:direct', 'spell:cast:instant'])
                self.assertEqual(c['spellInvocation']['id'], 'instant')
                self.assertNotIn('receipt', c['spellInvocation'])
                self.assertNotEqual(c.get('actionRequestId'), 'spell:cast:direct')

    def test_periodic_receipt_then_direct_position_and_emergency_approach(self):
        for cls, periodic, direct in ((5, 6074, 2054), (11, 1430, 5187)):
            moving = sample(cls, moving=True)
            moving['healing']['spells'] = []
            here = sample(cls)
            cast = dict(capability='cast_spell', spell_id=periodic, target_guid='5')
            accepted = dict(action_id='51', outcome='transport_accepted',
                            payload=dict(cast, policy_request_id='wsg:unit:1:2', transport_written=True))
            held = kite.pending(51, 'cast_spell', 'transport_accepted')
            held['action'].update(spellId=periodic, targetGuid='5', targets=dict(mask=2, objectGuid='5'))
            for reason in (47, 97):
                failed = dict(action_id='51', outcome='failed',
                              payload=dict(cast, server_failure_known=True, server_failure=reason))
                check = dict(action_id='54', outcome='settled_unverified', payload=dict(
                    capability='approach_target', target_guid='5', self_guid='4', visit_id='1',
                    policy_request_id='wsg:position:1:8', native_movement_phase='in_position'))
                _, _, a, b = self.play(moving, dict(now=350, obs=moving, receipt=accepted, pending=[held]),
                                       dict(now=600, obs=here, receipt=failed, reload=True),
                                       dict(now=850, obs=here, receipt=check, reload=True),
                                       role='healer', engage=False)
                self.assertEqual(a.get('actionRequestId'), 'wsg:position:1:8')
                self.assertEqual(b['action']['spellId'], direct)
            far = sample(cls)
            patient(far, '6', 72, 56)
            _, a, b = self.play(moving, dict(now=350, obs=far, receipt=accepted, pending=[held]),
                                dict(now=600, obs=far, pending=[held], reload=True), role='healer', engage=False)
            for out in (a, b):
                self.assertEqual((out['action']['capability'], out['action']['targetGuid']), ('approach_target', '6'))
            other = dict(held, action_id='52')
            self.assertEqual(self.decide(far, pending=[other])['action']['capability'], 'heal')

    def test_direct_position_failure_follows_the_patient_to_a_periodic_rank(self):
        for cls, periodic, direct in ((5, 6074, 2054), (11, 1430, 5187)):
            here, moving = sample(cls), sample(cls, moving=True)
            moving['healing']['spells'] = []
            cast = dict(capability='heal', spell_id=direct, target_guid='5')
            accepted = dict(action_id='41', outcome='transport_accepted',
                            payload=dict(cast, policy_request_id='wsg:unit:1:2', transport_written=True))
            for reason in (47, 97):
                failed = dict(action_id='41', outcome='failed',
                              payload=dict(cast, server_failure_known=True, server_failure=reason))
                check = dict(action_id='48', outcome='settled_unverified', payload=dict(
                    capability='approach_target', target_guid='5', self_guid='4', visit_id='1',
                    policy_request_id='wsg:position:1:11', native_movement_phase='in_position'))
                stale = dict(check, payload=dict(check['payload'], policy_request_id='wsg:position:1:5'))
                a, _, b, c, d = self.play(
                    here, dict(now=350, obs=here, receipt=accepted),
                    dict(now=600, obs=moving, receipt=failed, reload=True),
                    dict(now=850, obs=moving, receipt=stale, reload=True),
                    dict(now=1100, obs=moving, receipt=check), role='healer', engage=False)
                self.assertEqual(a['action']['spellId'], direct)
                for r in (b, c):
                    self.assertEqual(r['action']['capability'], 'approach_target')
                    self.assertTrue(r['action']['requireLos'])
                self.assertEqual(a.get('actionRequestId'), 'wsg:unit:1:2')
                self.assertEqual(c.get('actionRequestId'), 'wsg:position:1:11')
                self.assertEqual(d['action'].get('spellId'), periodic)
            for change in (dict(action_id='40'), dict(outcome='unknown'),
                           dict(payload=dict(failed['payload'], server_failure=105)),
                           dict(payload=dict(failed['payload'], correlation_ambiguous=True))):
                r = self.play(here, dict(now=350, obs=here, receipt=accepted),
                              dict(now=600, obs=moving, receipt=dict(failed, **change)),
                              role='healer', engage=False)[-1]
                self.assertEqual(r['action'].get('spellId'), periodic)

    def test_mobile_help_in_reach_yields_to_urgent_patients_and_the_carrier(self):
        for cls, instant in ((5, 6074), (11, 1430)):
            o = sample(cls, moving=True, hp=252, yards=56)
            patient(o, '6', hp=296, yards=17)
            a = self.decide(o)['action']
            self.assertEqual((a['capability'], a['targetGuid'], a['spellId']), ('cast_spell', '6', instant))
            for case in ('urgent', 'carrier', 'covered'):
                n = copy.deepcopy(o)
                if case == 'urgent':
                    n['players']['5']['health'] = n['healing']['patients'][0]['health'] = 72
                elif case == 'carrier':
                    n['support']['playerAuras'][1]['auras'].append(dict(spellId=23333))
                else:
                    n['support']['playerAuras'][2]['auras'].append(dict(spellId=instant))
                a = self.decide(n)['action']
                self.assertEqual((a['capability'], a['targetGuid']), ('approach_target', '5'))
