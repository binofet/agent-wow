"""Synthetic coverage for the five classes absent from the recorded pair."""
import unittest

import test_encounter_kite as kite


@unittest.skipUnless(kite.BINARY, 'requires luapolicy')
class OtherClasses(unittest.TestCase):
    setUpClass = classmethod(kite.Kite.setUpClass.__func__)
    play = kite.Kite.play

    def test_ranged_choice_needs_a_learned_rank(self):
        # The catalog classifies Lightning Bolt and Fire Blast for offense.
        # Compound Frostbolt is generic and covered by test_encounter_kite.
        for cls, spell, family, cast, damage, reach in ((7, 548, 403, 2500, 49, 30),
                                                       (8, 2137, 2136, 0, 64, 20)):
            o = kite.observation()
            me = o['players']['4']
            me.update(classId=cls, level=19)
            o['hostilePlayers']['9'].update(x=me['x'] + 15)
            o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
            o['targetMovement']['rangeYards'] = reach
            o['spells'] = {str(spell): dict(kite.spell(family, cast, damage), maxRange=reach)}
            first, = self.play(o)
            self.assertEqual((first['action']['capability'], first['action']['spellId']), ('offense', spell))
            o['spells'][str(spell)]['known'] = False
            without, = self.play(o)
            self.assertNotEqual((without.get('action') or {}).get('spellId'), spell)

    @staticmethod
    def hunter():
        # The equipped-weapon requirement keeps this family out of offense.
        o = kite.observation()
        me = o['players']['4']
        me.update(classId=3, level=19)
        enemy = o['hostilePlayers']['9']
        enemy.update(x=me['x'] + 19)
        enemy.pop('meleeHitSelfAgeMs')
        o['targetMovement']['rangeYards'] = 35
        o['spells'] = {str(spell): dict(kite.spell(3044, 0, dmg), capability='generic', rank=rank,
                                       maxRange=35, categoryCooldownMs=6000,
                                       auraEffects=[dict(kind=2, a=6, b=0, aura=0)])
                       for spell, rank, dmg in ((3044, 1, 15), (14281, 2, 23))}
        return o

    def test_mixed_hunter_book_prefers_attacks_in_reach(self):
        o = self.hunter()
        o['spells']['1495'] = dict(kite.spell(1495, 0, 25), rank=1, maxRange=5)
        for out in self.play(o, dict(now=350, obs=o), dict(now=650, obs=o, reload=True)):
            self.assertEqual(out['action'].get('spellId'), 14281)
        o['hostilePlayers']['9']['x'] = o['players']['4']['x'] + 3
        o['targetMovement']['rangeYards'] = 5
        self.assertEqual(self.play(o)[0]['action'].get('spellId'), 1495)

    def test_hunter_returns_to_ranged_attacks_after_a_swing(self):
        o = self.hunter()
        o.update(meleeKnown=True, activeMeleeTargetGuid='9')
        o['spells']['1495'] = dict(kite.spell(1495, 0, 25), rank=1, maxRange=5)
        close = dict(o, hostilePlayers={'9': dict(o['hostilePlayers']['9'], x=o['players']['4']['x'] + 3)},
                     targetMovement=dict(o['targetMovement'], rangeYards=3.5))
        first, mid, after = self.play(close, dict(now=350, obs=o), dict(now=600, obs=o, reload=True))
        self.assertNotEqual(first.get('action', {}).get('spellId'), 14281)
        for r in (mid, after):
            self.assertEqual(r['action'].get('spellId'), 14281)
            self.assertEqual(r['action']['targets'], dict(mask=2, objectGuid='9'))
        o['mapId'] = o['players']['4']['mapId'] = o['hostilePlayers']['9']['mapId'] = 429
        self.assertNotEqual(self.play(o)[0].get('action', {}).get('spellId'), 14281)

    def test_hunter_claims_the_generic_family_before_acting(self):
        o = self.hunter()
        fresh = dict(o, hostRequested=True, hostOwned=False)
        claim, owned = self.play(fresh, dict(now=350, obs=o))
        self.assertEqual(claim['encounterOwnership']['visitId'], '1')
        self.assertEqual(owned['action'].get('spellId'), 14281)
        for s in o['spells'].values():
            s['familyId'] = 1978
        self.assertNotIn('encounterOwnership', self.play(fresh)[0])

    def test_unit_spell_los_rechecks_only_correlated_automatic_failures(self):
        from test_wsg_healing import sample
        for cls, spell, target in ((3, 14281, '9'), (5, 6074, '5'), (11, 1430, '5')):
            hunter = cls == 3
            o = self.hunter() if hunter else sample(cls, moving=True)
            if not hunter:
                o['healing']['spells'] = []
                o['targetMovement'] = dict(targetGuid=target, visitId='1', ready=True,
                                           phase='in_position', rangeYards=40, requireLos=True)
            config = dict(role='damage' if hunter else 'healer', engage=hunter)
            cast = dict(capability='cast_spell', target_guid=target, spell_id=spell)
            accepted = dict(action_id='81', outcome='transport_accepted',
                            payload=dict(cast, policy_request_id='wsg:unit:1:2', transport_written=True))
            blocked = dict(action_id='81', outcome='failed',
                           payload=dict(cast, server_failure_known=True, server_failure=47))
            clear = dict(action_id='84', outcome='settled_unverified',
                         payload=dict(capability='approach_target', self_guid='4', visit_id='1',
                                      target_guid=target, sequence_id='0', policy_request_id='wsg:position:1:8',
                                      native_movement_phase='in_position'))
            first, _, check, back = self.play(
                o, dict(obs=o, now=350, receipt=accepted), dict(obs=o, now=600, reload=True, receipt=blocked),
                dict(obs=o, now=850, receipt=clear, reload=True), **config)
            self.assertEqual(first.get('actionRequestId'), 'wsg:unit:1:2')
            self.assertEqual((check['action']['capability'], check['action']['targetGuid']),
                             ('approach_target', target))
            self.assertEqual(check['actionRequestId'], 'wsg:position:1:8')
            self.assertEqual(back['action'].get('spellId'), spell)
            for change in (dict(action_id='80'), dict(outcome='unknown'),
                           dict(payload=dict(blocked['payload'], server_failure=105)),
                           dict(payload=dict(blocked['payload'], correlation_ambiguous=True))):
                later = self.play(o, dict(obs=o, now=350, receipt=accepted),
                                  dict(obs=o, now=600, receipt=dict(blocked, **change)), **config)[-1]
                self.assertEqual(later['action'].get('spellId'), spell)
            manual = dict(accepted, payload=dict(accepted['payload'], policy_request_id='spell:cast:manual'))
            later = self.play(o, dict(obs=o, now=350, receipt=manual),
                              dict(obs=o, now=600, receipt=blocked), **config)[-1]
            self.assertEqual(later['action'].get('spellId'), spell)

    def test_hunter_arcane_shot_uses_generic_player_target(self):
        o = self.hunter()
        me, enemy = o['players']['4'], o['hostilePlayers']['9']
        a = self.play(o)[0]['action']
        self.assertEqual((a['capability'], a['spellId'], a['targets']),
                         ('cast_spell', 14281, dict(mask=2, objectGuid='9')))
        o['spells']['14281']['known'] = False
        self.assertEqual(self.play(o)[0]['action']['spellId'], 3044)
        for field, value in (('known', False), ('available', False), ('familyId', 1978),
                             ('metadataKnown', False), ('cost', '151')):
            row = o['spells']['3044']
            before, row[field] = row[field], value
            self.assertNotEqual(self.play(o)[0].get('action', {}).get('spellId'), 3044)
            row[field] = before
        enemy['x'] = me['x'] + 42
        o.pop('targetMovement')
        self.assertEqual(self.play(o)[0]['action']['capability'], 'approach_target')
        enemy['x'] = me['x'] + 19
        o['mapId'] = me['mapId'] = enemy['mapId'] = 429
        self.assertNotEqual(self.play(o)[0].get('action', {}).get('spellId'), 3044)

    def test_shaman_and_paladin_share_direct_triage(self):
        # Lesser Healing Wave is a classified direct heal at 20. Level 19
        # Healing Wave is generic (selector 45), absent from HealingOptions.
        for cls, level, spell, cast, amount in ((7, 20, 8004, 1500, 174), (2, 19, 635, 2500, 55)):
            o = kite.observation(True)
            me = o['players']['4']
            me.update(classId=cls, level=level, health=105)
            o['hostilePlayers'] = {}
            h = o['healing']
            h['caster'].update(mana=100)
            h['patients'] = [dict(guid='4', health=105, maxHealth=500, distance=0)]
            h['spells'][0].update(spellId=spell, castMs=cast, amount=amount, level=20 if cls == 7 else 1)
            o['spells'] = {str(spell): dict(o['spells']['2050'], castTimeMs=cast)}
            first, = self.play(o, role='healer', engage=False)
            a = first['action']
            self.assertEqual((a['capability'], a['spellId'], a['targetGuid']), ('heal', spell, '4'))
            h['patients'][0]['health'] = me['health'] = 500
            healthy, = self.play(o, role='healer', engage=False)
            self.assertNotEqual((healthy.get('action') or {}).get('capability'), 'heal')

    def test_death_knight_uses_shared_swing_and_control_recovery(self):
        # A higher bracket. No level 19 Death Knight or invented rune spell.
        o = kite.observation()
        me = o['players']['4']
        me.update(classId=6, level=59, raceKnown=True, raceId=1, powerType=6, power=0)
        o['hostilePlayers']['9'].update(x=me['x'] + 3, level=59)
        o['targetMovement']['rangeYards'] = 3.5
        o.update(meleeKnown=True, activeMeleeTargetGuid='0',
                 spells={'59752': dict(known=True, available=True, metadataKnown=True, familyId=59752)})
        first, = self.play(o)
        self.assertEqual(first['action']['capability'], 'melee_start')
        o['support']['playerAuras'][0]['auras'] = [dict(negative=True, auraTypes=[12])]
        controlled, = self.play(o)
        self.assertEqual(controlled['action']['spellId'], 59752)
        o['spells']['59752']['known'] = False
        missing, = self.play(o)
        self.assertNotEqual((missing.get('action') or {}).get('spellId'), 59752)
