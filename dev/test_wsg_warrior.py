"""Warsong warrior decisions on the shipped encounter bridge."""
import copy
import unittest

import test_encounter_kite as kite


@unittest.skipUnless(kite.BINARY, 'requires luapolicy')
class Warrior(unittest.TestCase):
    setUpClass = classmethod(kite.Kite.setUpClass.__func__)
    play = kite.Kite.play

    def sample(self):
        o = kite.observation()
        me, enemy = o['players']['4'], o['hostilePlayers']['9']
        me.update(classId=1, powerType=1, power=100)
        enemy.update(x=me['x']+3.3)
        enemy.pop('meleeHitSelfAgeMs')
        o.update(meleeKnown=True, activeMeleeTargetGuid='9', spells={'1715': dict(
            known=True, metadataKnown=True, familyId=1715, rank=1, capability='generic',
            powerType=1, cost='100', available=True, ready=True, castTimeMs=0,
            globalCooldownMs=1500, minRange=0, maxRange=5)})
        o['support']['playerAuras'].append(dict(targetGuid='9', complete=True, auras=[]))
        return o

    def test_maintain_on_swing_without_enemy_selection(self):
        o = self.sample()
        first, held, retry = self.play(o, dict(obs=o, now=3099, reload=True),
                                       dict(obs=o, now=3100), enabled=False)
        a = first['action']
        self.assertEqual((a['capability'], a['spellId'], a['targetGuid'], a['targets']),
                         ('cast_spell', 1715, '9', dict(mask=2, objectGuid='9')))
        self.assertNotEqual((held.get('action') or {}).get('spellId'), 1715)
        self.assertEqual(retry['action']['spellId'], 1715)

    def test_target_aura_and_fallback(self):
        for duration, expected in ((None, False), (3000, False), (900, True)):
            o = self.sample()
            o['support']['playerAuras'][1]['auras'] = [
                dict(spellId=1715, casterGuid='7', durationKnown=duration is not None, remainingMs=duration or 0)]
            row, = self.play(o, enabled=False)
            self.assertEqual((row.get('action') or {}).get('spellId') == 1715, expected)
        for missing in (True, False):
            o = self.sample()
            if missing:
                o.pop('support')
            else:
                o['support']['playerAuras'][1]['complete'] = False
            first, held, retry = self.play(o, dict(obs=o, now=10099, reload=True),
                                           dict(obs=o, now=10100), enabled=False)
            self.assertEqual(first['action']['spellId'], 1715)
            self.assertNotEqual((held.get('action') or {}).get('spellId'), 1715)
            self.assertEqual(retry['action']['spellId'], 1715)

    def test_authority_and_melee(self):
        o = self.sample()
        for path, changes in [
                ((), dict(mapId=429)), ((), dict(activeMeleeTargetGuid='0')),
                ((), dict(activeMeleeTargetGuid='8')), ((), dict(meleeKnown=False)),
                ((), dict(targetProtectionOverflow=True)), ((), dict(spellbookKnown=False)),
                (('players', '4'), dict(power=99)), (('players', '4'), dict(inCombat=False)),
                (('players', '4'), dict(orientation=3.14)),
                (('spells', '1715'), dict(known=False)), (('spells', '1715'), dict(available=False)),
                (('spells', '1715'), dict(ready=False)), (('spells', '1715'), dict(powerType=0)),
                (('hostilePlayers', '9'), dict(positionAgeMs='2001')),
                (('hostilePlayers', '9'), dict(positionInferred=True)),
                (('hostilePlayers', '9'), dict(x=o['players']['4']['x']+5.1))]:
            with self.subTest(path=path, changes=changes):
                obs = copy.deepcopy(o)
                unit = obs
                for k in path:
                    unit = unit[k]
                unit.update(changes)
                row, = self.play(obs, enabled=False)
                self.assertNotEqual((row.get('action') or {}).get('spellId'), 1715)
        held = [kite.pending(1, 'cast_spell')]
        row, = self.play(o, enabled=False, pending=held)
        self.assertEqual(row['retainedUnknownActions'], held)
        row, = self.play(o, enabled=False, pending=[kite.pending(2, 'cast_spell', 'pending')])
        self.assertNotEqual((row.get('action') or {}).get('spellId'), 1715)
