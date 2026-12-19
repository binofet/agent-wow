"""Real encounter bridge with WSG warlock support observations."""
import unittest

import test_encounter_kite as kite


@unittest.skipUnless(kite.BINARY, 'requires luapolicy')
class Warlock(unittest.TestCase):
    setUpClass = classmethod(kite.Kite.setUpClass.__func__)
    play = kite.Kite.play

    def curse(self):
        o = kite.observation()
        o['players']['4'].update(classId=9)
        o['hostilePlayers']['9'].update(x=o['players']['4']['x']+10)
        o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        o['support']['playerAuras'].append(dict(targetGuid='9', complete=True, auras=[
            dict(casterGuid='4', negative=True, spellId=1014, durationKnown=True, remainingMs=23759)]))
        o['spells'] = {'1014': dict(kite.spell(980, 0, 0), periodicDamage=[dict(periodMs=2000, damagePerTick=15)]),
                       '5676': kite.spell(5676, 0, 35)}
        return o

    def test_filler_while_own_curse_is_active(self):
        o = self.curse()
        a, = self.play(o, enabled=False)
        self.assertEqual(a['action']['spellId'], 5676)
        for change in (dict(casterGuid='8'), dict(remainingMs=0), dict(negative=False), dict(spellId=1)):
            with self.subTest(change=change):
                o = self.curse()
                o['support']['playerAuras'][1]['auras'][0].update(change)
                a, = self.play(o, enabled=False)
                self.assertEqual(a['action']['spellId'], 1014)

    def test_water_breathing_only_for_swimmer_in_warsong(self):
        for map_id, wet, want in ((489, False, False), (489, True, True), (0, False, True)):
            with self.subTest(map_id=map_id, wet=wet):
                o = kite.observation()
                o.update(mapId=map_id, hostilePlayers={})
                o.pop('targetMovement')
                o['players']['4'].update(classId=9, mapId=map_id, inCombat=False, swimming=wet)
                o['spells'] = {'5697': dict(kite.spell(5697, 0, 0), capability='buff',
                                         targetRule='ally', auraEffects=[dict(aura=82, kind=6)])}
                a, = self.play(o, enabled=False, engage=False)
                self.assertEqual((a.get('action') or {}).get('spellId') == 5697, want)

    def imp(self):
        o = self.curse()
        o['pet'] = dict(supported=True, known=True, petGuid='17383894561767555073', family=23,
                        reactState=0, commandState=1, revision='29', spells=[])
        return o

    def test_aggressive_and_current_focus_once(self):
        o = self.imp()
        r, attack, later = self.play(o, dict(obs=o, now=400, reload=True), dict(obs=o, now=16100, reload=True))
        for row, kind, target in ((r, 'reaction', '0'), (attack, 'command', '9')):
            a = row['action']
            self.assertEqual((a['capability'], a['kind'], a['value'], a['petGuid'], a['targetGuid']),
                             ('pet_action', kind, 2, o['pet']['petGuid'], target))
        self.assertEqual(later['action']['spellId'], 5676)

    def test_imp_idle_and_scope(self):
        for area, family, react, want in ((489, 23, 0, 2), (489, 23, 1, 2), (489, 23, 2, None),
                                           (489, 16, 1, None), (0, 23, 2, 1), (429, 23, 1, None)):
            with self.subTest(area=area, family=family, react=react):
                o = self.imp()
                o.update(mapId=area, hostilePlayers={})
                o.pop('targetMovement')
                o['players']['4'].update(mapId=area, inCombat=False)
                o['pet'].update(family=family, reactState=react)
                r, = self.play(o, engage=False)
                a = r.get('action') or {}
                self.assertEqual(a.get('value') if a.get('kind') == 'reaction' else None, want)

    def test_no_replay_on_pet_feedback_or_held_action(self):
        o = self.imp()
        later = self.imp()
        later['pet']['revision'] = '30'
        r, n = self.play(o, dict(now=2000, obs=later, reload=True))
        self.assertEqual(r['action']['kind'], 'reaction')
        self.assertEqual(n['action']['kind'], 'command')
        for outcome in ('unknown', 'pending'):
            held = kite.pending(7, 'pet_action', outcome)
            held['action']['petGuid'] = o['pet']['petGuid']
            a, = self.play(o, pending=[held])
            self.assertNotEqual((a.get('action') or {}).get('capability'), 'pet_action')
