"""Synthetic level 19 decisions through the shipped encounter and class bundle."""
import copy
import unittest

import test_encounter_kite as kite


def rogue():
    o = kite.observation()
    me = o['players']['4']
    me.update(classId=4, level=19, powerType=3, power=100, maxPower=100)
    o['hostilePlayers']['9'].update(x=me['x'] + 3, selectedTargetGuid='4')
    o.update(meleeKnown=True, activeMeleeTargetGuid='0', spells={'5277': dict(
        known=True, metadataKnown=True, available=True, ready=True, capability='generic',
        familyId=5277, rank=1, level=8, cost='0', powerType=3, castTimeMs=0,
        selfCastSupported=True, selfAuraKnown=True, categoryCooldownMs=180000,
        auraEffects=[dict(kind=6, aura=49, a=1, b=0)])})
    o['targetMovement']['rangeYards'] = 3.5
    return o


@unittest.skipUnless(kite.BINARY, 'requires luapolicy')
class Rogue(unittest.TestCase):
    setUpClass = classmethod(kite.Kite.setUpClass.__func__)
    play = kite.Kite.play

    def test_survive_without_retargeting_or_losing_the_flag_goal(self):
        for carrier in ('4', '8'):
            o = rogue()
            if carrier != '4':
                o['players'][carrier] = kite.player(carrier, 1052, 1)
                o['support']['playerAuras'].append(dict(targetGuid=carrier, complete=True, auras=[]))
            o['support']['playerAuras'][-1]['auras'].append(dict(spellId=23333))
            other = dict(o['hostilePlayers']['9'], guid='7')
            o['hostilePlayers']['7'] = other
            o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
            saved = kite.pending(1, 'cast_spell')
            first, follow = self.play(o, dict(obs=o, now=350, reload=True, pending=[saved]))
            a = first['action']
            self.assertEqual((a['capability'], a['spellId'], a['targetGuid'], a['targets']),
                             ('cast_spell', 5277, '4', {}))
            self.assertEqual(first['focusGuid'], '9')
            self.assertEqual(first['engageIntent'], follow['engageIntent'])
            self.assertEqual(follow['retainedUnknownActions'], [saved])
            self.assertEqual(follow['action']['capability'], 'melee_start')

    def test_fresh_pressure_after_disengagement(self):
        o = rogue()
        clear = copy.deepcopy(o)
        clear['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        saved = kite.pending(5, 'cast_spell')
        saved['action'].update(spellId=5277, targetGuid='4')
        first, held, resumed, fresh = self.play(
            o, dict(now=350, obs=o, reload=True, pending=[saved]),
            dict(now=2100, obs=clear), dict(now=2350, obs=o, pending=[saved]))
        self.assertEqual([r['action']['capability'] for r in (first, held, resumed, fresh)],
                         ['cast_spell', 'melee_start', 'melee_start', 'cast_spell'])
        self.assertNotEqual(first['action']['observationSequence'], fresh['action']['observationSequence'])
        self.assertEqual(fresh['retainedUnknownActions'], [saved])

    def test_no_spend_on_selection_alone_or_invalid_facts(self):
        for path, changes in (
                ((), dict(spells={})), ((), dict(spellbookKnown=False)),
                (('spells', '5277'), dict(known=False)), (('spells', '5277'), dict(ready=False)),
                (('spells', '5277'), dict(selfAuraActive=True)), (('spells', '5277'), dict(available=False)),
                (('spells', '5277'), dict(selfCastSupported=False)),
                (('hostilePlayers', '9'), dict(meleeHitSelfAgeMs=None)),
                (('hostilePlayers', '9'), dict(meleeHitSelfAgeMs='1501')),
                (('hostilePlayers', '9'), dict(positionInferred=True)),
                (('hostilePlayers', '9'), dict(x=1061)),
                (('players', '4'), dict(inCombat=False)), (('players', '4'), dict(classKnown=False)),
                (('support', 'playerAuras', 0), dict(auras=[dict(negative=True, auraTypes=[12])]))):
            with self.subTest(path=path, changes=changes):
                o = rogue()
                unit = o
                for k in path:
                    unit = unit[k]
                unit.update(changes)
                r, = self.play(o)
                self.assertNotEqual((r.get('action') or {}).get('spellId'), 5277)
        o = rogue()
        o['mapId'] = o['players']['4']['mapId'] = o['hostilePlayers']['9']['mapId'] = 429
        r, = self.play(o)
        self.assertNotEqual((r.get('action') or {}).get('spellId'), 5277)
