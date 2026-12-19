"""Shared WSG encounter on the real Lua bridge with public observation fixtures."""
import copy
import importlib.machinery
import importlib.util
import math
import os
from pathlib import Path
import subprocess
import sys
import unittest

ROOT = Path(__file__).resolve().parents[1]
BINARY = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
loader = importlib.machinery.SourceFileLoader('kite_runtime', str(ROOT / 'dev/task-runtime'))
spec = importlib.util.spec_from_loader(loader.name, loader)
host = importlib.util.module_from_spec(spec)
loader.exec_module(host)


def player(guid, x, cls):
    return dict(guid=guid, mapKnown=True, mapId=489, aliveKnown=True, alive=True, present=True,
                healthKnown=True, health=400, maxHealth=500, combatKnown=True, inCombat=True,
                classKnown=True, classId=cls, positionKnown=True, x=x, y=1458.62, z=323.27,
                movementKnown=True, positionRevision='42', positionAgeMs='200', positionAgeKnown=True)


def spell(family, cast, damage):
    return dict(known=True, ready=True, available=True, metadataKnown=True, capability='offense',
                familyId=family, castTimeMs=cast, directDamage=damage, maxRange=30, powerType=0,
                cost='25', globalCooldownMs=1500)


def observation(healer=False):
    # Dec 17 tunnel start pose. Attacker and lane geometry here are fixtures.
    me = dict(player('4', 1051.103, 5 if healer else 8), orientation=0, groundRunSpeed=7,
              powerKnown=True, power=150, powerType=0, maxPower=400)
    foe = dict(player('9', me['x']-3, 1), meleeHitSelfAgeMs='0')
    o = dict(sessionId='kite', selfGuid='4', visitId='1', mapId=489, hostOwned=True, hostTargetRangeBandSupported=True,
             worldObservationRevision='10', spellbookKnown=True, spellbookRevision='3',
             players={'4': me}, hostilePlayers={'9': foe}, targets={}, engagement={},
             navigation=dict(independent=True, groundNavigationConfigured=True, movementOwner={},
                             bodyMovementSupported=True, creatureClearancesSupported=True),
             targetMovement=dict(targetGuid='9', visitId='1', ready=True, phase='in_position', rangeYards=30, requireLos=True),
             groundEffectsSupported=True, nearbyCreaturesComplete=True,
             support=dict(playerAuras=[dict(targetGuid='4', complete=True, auras=[])]),
             spells={'837': spell(116, 2200, 92), '2137': spell(2136, 0, 73)})
    if healer:
        o['spells'] = {'585': spell(585, 1500, 52),
                       '2050': dict(known=True, ready=True, available=True, capability='heal', metadataKnown=True, targetRule='ally', maxRange=40)}
        o['healing'] = dict(sessionId='kite', caster=dict(guid='4', ready=True, mana=30), hostOwned=True,
                            patients=[], spells=[dict(spellId=2050, cost=45, amount=51, minRange=0, maxRange=40, castMs=1500, rank=1, level=1)])
    return o


def receipt(written=False, seq='2', **extra):
    payload = dict(capability='move_body', self_guid='4', visit_id='1', sequence_id=seq,
                   transport_written=written, phase='body_input_written' if written else 'local_physics_refused')
    payload.update(extra)
    return dict(action_id='44', outcome='settled_unverified' if written else 'not_dispatched', payload=payload)


def after_step(o, phase='in_position', facing=math.pi, reply=True):
    n = copy.deepcopy(o)
    n['worldObservationRevision'] = '11'
    n['players']['4'].update(x=1055.303, positionRevision='43')
    n['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
    # The old in_position is deliberately still present. The band must
    # only be considered checked by the post-move turn's own receipt.
    z = copy.deepcopy(n)
    z['players']['4'].update(orientation=facing, moving=phase=='approaching')
    z['worldObservationRevision'] = '12'
    z['targetMovement'].update(phase=phase, ready=phase=='in_position', minRangeYards=6.85)
    result = dict(action_id='45', outcome='settled_unverified',
                  payload=dict(capability='approach_target', self_guid='4', target_guid='9', visit_id='1',
                               policy_request_id='kite-face:5', native_movement_phase=phase))
    return (dict(obs=n, now=1000, receipt=receipt(True), reload=True),
            dict(obs=z, now=1850, receipt=result if reply else None, reload=True))


def pending(i, capability='offense', outcome='unknown'):
    return dict(action_id=str(i), outcome=outcome,
                action=dict(sessionId='kite', selfGuid='4', visitId='1', targetGuid='9',
                            capability=capability, observationSequence='1'))


# Compose the shipped bundle once per fresh session. Input is a series of
# observations and real event shapes, never a second implementation of policy.
HARNESS = """
local function session_for(encounter_intent)
%s
end
return {decide=function(input)
    local s=session_for(input.intent)
    local results={}
    for i,row in ipairs(input.rows) do
        local clock={monotonicMs=row.now,unixMs=1700000000000+row.now}
        if row.reload then
            local saved=s.export_state()
            s=session_for(input.intent)
            if not s.import_state(saved) then error("import failed") end
        end
        if row.receipt then
            s.on_event({sequence=tostring(i*3-2),kind="action_receipt",clock=clock,receipt=row.receipt})
        end
        local seq=tostring(i*3-1)
        s.on_event({sequence=seq,kind="encounter_observation",clock=clock,value=row.obs})
        if row.command then
            s.on_event({sequence=tostring(i*3),kind="command",clock=clock,value=row.command})
        end
        local output=s.decide({session_id=row.obs.sessionId,cursor=tostring(i*3),clock=clock,
            pending=row.pending or {},input={kind="encounter",observationSequence=seq}})
        results[i]=output
    end
    return {results=results}
end}
"""


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class Kite(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.bridge = host.Bridge(BINARY, ROOT / 'modules', source_bytes=8*1024*1024,
                                 value_bytes=8*1024*1024, execution_ms=1000)
        cls.source = HARNESS % subprocess.check_output([sys.executable, str(ROOT/'dev/encounter-bundle')], text=True)

    def play(self, obs, *later, enabled=True, role='damage', pending=None, engage=True):
        first = dict(now=100, obs=obs, pending=pending,
                     command=dict(task='engage', targetGuid='9', force=True, id='bg:9:1:100'))
        if not engage:
            first.pop("command")
        rows = [first, *later]
        intent = dict(role=role)
        if enabled is not None:
            intent['wsgKite'] = enabled
        value = self.bridge.evaluate(self.source, dict(intent=intent, rows=rows))
        return value['results']

    def step(self, decision, phase='escape'):
        self.assertEqual(decision.get('kite'), dict(phase=phase, sourceGuid='9'))
        action = decision['action']
        self.assertEqual(action['capability'], 'move_body')
        self.assertEqual(action['durationMs'], 600)
        self.assertEqual(action['sequenceId'], action['observationSequence'])
        self.assertTrue(action['respectCreatureClearances'])
        self.assertFalse(action['jump'])
        self.assertEqual(decision['focusGuid'], '9')
        return action['bearingRadians']

    def no_step(self, decision):
        action = decision.get('action', {})
        if action.get('capability') == 'move_body':
            self.assertTrue(action.get('witnessPose'))
            self.assertNotIn('durationMs', action)
        self.assertNotIn('kite', decision)

    def test_escape_and_resume_using_fresh_obs(self):
        o = observation()
        a, b, c = self.play(o, *after_step(o))
        self.assertAlmostEqual(self.step(a), 0, places=5)
        self.assertEqual(a['engageIntent'], c['engageIntent'])
        self.assertEqual(b['kite']['phase'], 'turn_after_gap')
        self.assertEqual(b['action']['capability'], 'approach_target')
        self.assertTrue(b['action']['requireLos'])
        self.assertAlmostEqual(b['action']['minRangeYards'], 6.85)
        self.assertEqual(b['actionRequestId'], 'kite-face:5')
        self.assertEqual(c['kite']['phase'], 'cast_after_turn')
        self.assertEqual((c['action']['capability'], c['action']['spellId']), ('offense', 837))
        self.assertEqual(c['action']['observationSequence'], '8')
        _, b = self.play(o, dict(obs=o, now=850, receipt=receipt(True)))
        self.assertEqual(b['kite']['phase'], 'no_progress')
        self.assertEqual(b['action']['capability'], 'offense')

    def test_only_known_generic_frostbolt_after_verified_turn(self):
        o = observation()
        o['spells']['837'].update(capability='generic', directDamage=54)
        o['spells']['3140'] = spell(133, 3000, 121)
        _, _, c = self.play(o, *after_step(o))
        action = c['action']
        self.assertEqual((action['capability'], action['spellId']), ('cast_spell', 837))
        self.assertEqual(action['targets'], dict(mask=2, objectGuid='9'))
        for rows in (after_step(o, reply=False), after_step(o, facing=0)):
            _, _, c = self.play(o, *rows)
            self.assertNotEqual(c.get('action', {}).get('capability'), 'cast_spell')
        _, _, c = self.play(o, *after_step(o, phase='approaching'))
        self.assertEqual(c['action']['capability'], 'stop_movement')
        self.assertEqual(c['action']['targetGuid'], '9')
        rows = after_step(o)
        rows[1]['obs']['spells']['837'].update(ready=False, available=False)
        _, _, c = self.play(o, *rows)
        self.assertEqual(c['action']['capability'], 'offense')
        self.assertNotEqual(c['action']['spellId'], 837)

    def test_nova_then_escape_during_gcd_and_quick_bolt_after_turn(self):
        o = observation()
        o['spells']['122'] = dict(spell(122, 0, 21), capability='generic', maxRange=0)
        o['spells']['116'] = dict(spell(116, 1500, 20), capability='generic', rank=1)
        o['spells']['837']['rank'] = 3
        o['spells']['3140'] = spell(133, 3000, 400)
        n = copy.deepcopy(o)
        n['players']['4']['gcdRemainingMs'] = 1250
        n['hostilePlayers']['9']['meleeHitSelfAgeMs'] = '250'
        gap, turn = after_step(o)
        gap['obs']['players']['4']['gcdRemainingMs'] = 600
        gap['receipt'] = receipt(True, '5')
        face = dict(obs=copy.deepcopy(gap['obs']), now=1650, reload=True)
        face['obs']['players']['4']['gcdRemainingMs'] = 0
        turn['receipt']['payload']['policy_request_id'] = 'kite-face:11'
        turn['now'] = 1950
        a, b, c, d, e = self.play(o, dict(obs=n, now=350, reload=True), gap, face, turn)
        self.assertEqual(a['kite']['phase'], 'frost_nova')
        self.assertEqual((a['action']['capability'], a['action']['spellId']), ('cast_spell', 122))
        self.assertNotIn('targetGuid', a['action'])
        self.assertNotIn('targets', a['action'])
        self.step(b)
        self.assertNotIn('action', c)
        self.assertEqual(d['kite']['phase'], 'turn_after_gap')
        self.assertEqual(e['kite']['phase'], 'cast_after_turn')
        self.assertEqual(e['action']['spellId'], 116)
        self.assertEqual(e['action']['targets'], dict(mask=2, objectGuid='9'))

    def test_nova_requires_fresh_pressure_and_does_not_loop(self):
        o = observation()
        o['spells']['122'] = dict(spell(122, 0, 21), capability='generic', maxRange=0)
        held = pending(61, 'cast_spell')
        held['action']['spellId'] = 122
        held['action'].pop('targetGuid')
        _, b = self.play(o, dict(obs=o, now=300, reload=True, pending=[held]))
        self.assertEqual(b['retainedUnknownActions'], [held])
        self.step(b)
        for changes in (dict(ready=False), dict(known=False), dict(available=False),
                        dict(metadataKnown=False), dict(cost='301'), dict(cooldownRemainingMs=1)):
            x = copy.deepcopy(o)
            x['spells']['122'].update(changes)
            self.step(self.play(x)[0])
        x = copy.deepcopy(o)
        x['hostilePlayers']['9']['positionAgeMs'] = '2000'
        self.no_step(self.play(x)[0])
        self.no_step(self.play(o, enabled=False)[0])
        x = copy.deepcopy(o)
        x['protectedAuras'] = [dict(targetGuid='11')]
        self.step(self.play(x)[0])
        o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        self.no_step(self.play(o)[0])

    def test_quick_slow_before_melee_requires_current_hostile_aim_and_los(self):
        o = observation()
        o['hostilePlayers']['9'].update(x=1062, selectedTargetGuid='4')
        o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        o['spells']['116'] = dict(spell(116, 1500, 20), capability='generic')
        a, = self.play(o)
        self.assertEqual(a['kite']['phase'], 'frostbolt')
        self.assertEqual(a['action']['targets'], dict(mask=2, objectGuid='9'))
        self.assertEqual(a['action']['spellId'], 116)
        self.no_step(self.play(o, enabled=False)[0])
        for field, change in [('foe', dict(positionInferred=True)), ('foe', dict(selectedTargetGuid='7')),
                              ('caster', dict(orientation=math.pi)), ('caster', dict(moving=True)),
                              ('view', dict(visitId='2')), ('view', dict(ready=False)),
                              ('view', dict(requireLos=False)), ('view', dict(targetGuid='7'))]:
            x = copy.deepcopy(o)
            dict(foe=x['hostilePlayers']['9'], caster=x['players']['4'], view=x['targetMovement'])[field].update(change)
            self.no_step(self.play(x)[0])

    def test_tunnel_pressure_with_partial_creature_set_and_no_selection(self):
        # Rounded relative positions from two 100 ms frames. Only one fresh
        # melee hit is required. A stale secondary may rule out unsafe lanes.
        for healer, x, y, facing, bearing, offsets in [
                (False, 1051.103, 1458.620, .7543, 2.737,
                 [(1.20, .44, 163), (2.73, .31, 11685), (3.27, .39, 11589), (2.73, .31, 8155)]),
                (True, 1051.355, 1457.931, 3.1191, -.966,
                 [(-.19, -.91, 277), (3.02, 1.08, 796), (2.48, 1, 124), (-6.69, .56, 277)])]:
            o = observation(healer)
            o.pop('nearbyCreaturesComplete')
            o['players']['4'].update(x=x, y=y, orientation=facing, positionEstimated=True,
                                     positionAgeMs='10705' if healer else '822', writtenPositionRevision='52')
            for i, (dx, dy, age) in enumerate(offsets):
                g = str(9+i)
                o['hostilePlayers'][g] = dict(player(g, x+dx, 1), y=y+dy, positionAgeMs=str(age))
            o['hostilePlayers']['9']['meleeHitSelfAgeMs'] = '96' if healer else '587'
            if healer:
                o['healing']['spells'] = []
                o['players']['4']['power'] = o['healing']['caster']['mana'] = 42
                o['spells']['2050'].update(ready=False, available=False)
            a, = self.play(o, role='healer' if healer else 'damage')
            self.assertAlmostEqual(self.step(a), bearing, delta=.01)

    def test_only_exact_unwritten_refusal_can_choose_one_new_heading(self):
        o = observation()
        a, b, c = self.play(o, dict(obs=o, now=350, receipt=receipt(), reload=True),
                           dict(obs=o, now=600, receipt=receipt(seq='5')))
        self.assertAlmostEqual(self.step(a), 0, places=5)
        self.assertAlmostEqual(self.step(b, 'alternate'), math.pi/4, places=5)
        self.assertNotEqual(a['action']['sequenceId'], b['action']['sequenceId'])
        self.no_step(c)
        for r in (receipt(visit_id='2'), receipt(seq='1'), receipt(self_guid='8'), receipt(transport_written=True),
                  receipt(reconciliationRequired=True), receipt(phase='body_scope_not_dispatched'),
                  dict(receipt(), outcome='unknown')):
            with self.subTest(receipt=r):
                _, b = self.play(o, dict(obs=o, now=400, receipt=r))
                self.no_step(b)
                self.assertEqual(b['action']['capability'], 'offense')

    def test_no_guess_from_selection_or_stale_press(self):
        for change in (dict(meleeHitSelfAgeMs=None, selectedTargetGuid='4'), dict(meleeHitSelfAgeMs='1501'),
                       dict(inCombat=False), dict(positionAgeKnown=False), dict(positionAgeMs='2500'),
                       dict(positionEstimated=True), dict(positionInferred=True), dict(x=1046.99)):
            with self.subTest(change=change):
                o = observation()
                o['hostilePlayers']['9'].update(change)
                self.no_step(self.play(o)[0])

    def test_cast_root_and_unsafe_lanes(self):
        for where, fields in (
                ('me', dict(casting=dict(spellId=133, remainingMs=1500))), ('me', dict(inCombat=False)),
                ('me', dict(movementKnown=False)), ('me', dict(positionInferred=True)),
                ('me', dict(positionAgeMs='10600', positionEstimated=True)),
                ('navigation', dict(movementOwner=dict(active=True))), ('navigation', dict(motionUnconfirmed=True)),
                ('navigation', dict(groundNavigationConfigured=False)), ('navigation', dict(creatureClearancesSupported=False)),
                ('self', dict(groundEffects=[dict(spellId=10)])), ('self', dict(nearbyCreaturesComplete=False, targets={'77': dict(present=True, alive=True)})),
                ('self', dict(selfMovementHealth=dict(ownFlagsKnown=True, ownFlags=2048))),
                ('self', dict(interaction=dict(owner='other'))), ('self', dict(recovery=dict(active=True))),
                ('aura', dict(complete=False)), ('aura', dict(auras=[dict(spellId=23333)])),
                ('aura', dict(auras=[dict(metadataKnown=True, negative=True, auraTypes=[26])]))):
            with self.subTest(where=where, fields=fields):
                o = observation()
                parts = dict(me=o['players']['4'], aura=o['support']['playerAuras'][0],
                             navigation=o['navigation'], self=o)
                parts[where].update(fields)
                self.no_step(self.play(o)[0])
        o = observation()
        o['hostilePlayers']['11'] = dict(player('11', 1056, 4), positionAgeMs='11000')
        self.no_step(self.play(o)[0])
        o['hostilePlayers'].pop('11')
        o['players']['7'] = dict(player('7', 1055, 1), y=1465.9)
        self.assertAlmostEqual(self.step(self.play(o)[0]), math.pi/4, places=5)

    def test_moving_instant_does_not_bypass_range_mana_or_cooldown(self):
        o = observation()
        o['players']['4']['moving'] = True
        for s in o['spells'].values():
            s['ready'] = False
        a, = self.play(o)
        self.assertEqual(a['kite']['phase'], 'moving_instant')
        self.assertEqual((a['action']['spellId'], a['action']['targetGuid']), (2137, '9'))
        for change in (dict(available=False), dict(known=False), dict(maxRange=2), dict(cost='301'),
                       dict(requiresFacing=True), dict(castTimeMs=100), dict(metadataKnown=False)):
            with self.subTest(change=change):
                x = copy.deepcopy(o)
                x['spells']['2137'].update(change)
                r, = self.play(x)
                self.no_step(r)
                self.assertNotEqual(r.get('action', {}).get('capability'), 'offense')

    def test_heal_priority_limited_mana_and_coverage(self):
        o = observation(True)
        o['players']['4'].update(positionEstimated=True, writtenPositionRevision='25', positionAgeMs='10600',
                                 health=180, power=120)
        o['healing']['caster']['mana'] = 120
        for who in ('4', '5'):
            o['players']['5'] = dict(player('5', 1047, 1), health=180)
            o['healing']['patients'] = [dict(guid=who, health=180, maxHealth=500, distance=4)]
            a, = self.play(o, role='healer')
            self.assertEqual((a['action']['capability'], a['action']['targetGuid']), ('heal', who))
        o['healing']['caster']['mana'] = o['players']['4']['power'] = 30
        o['healing']['spells'] = []
        o['spells']['2050'].update(ready=False, available=False)
        self.step(self.play(o, role='healer')[0])
        o['players']['5']['x'] = 1012
        o['healing']['patients'][0]['distance'] = 39
        self.no_step(self.play(o, role='healer')[0])

    def test_active_mage_swing_yields_after_confirmed_stop(self):
        # WSG 01:11:55 UTC. An acknowledged same-focus swing and a ready
        # 3.5 yd position previously bypassed all spacing and ranged damage.
        o = observation()
        o.update(activeMeleeTargetGuid='9', meleeKnown=True)
        o['players']['4'].update(power=407, orientation=math.pi, positionAgeMs='807')
        o['hostilePlayers']['9'].update(positionAgeMs='742', meleeHitSelfAgeMs='485')
        o['targetMovement']['rangeYards'] = 3.5
        for rank in o['spells'].values():
            rank['ready'] = False  # Active swing, but still available.
        held = [pending(i, 'approach_target') for i in range(1, 13)]
        n = copy.deepcopy(o)
        n.pop('activeMeleeTargetGuid')
        n['worldObservationRevision'] = '11'
        n['hostilePlayers']['9'].update(positionAgeMs='992', meleeHitSelfAgeMs='735')
        stop = dict(action_id='50', outcome='confirmed', payload=dict(
            capability='melee_stop', self_guid='4', visit_id='1', target_guid='9', enabled=False,
            policy_request_id='kite-stop:2', phase='confirmed_attack_stop', effect_observed=True,
            transport_written=True))
        a, b = self.play(o, dict(now=350, obs=n, receipt=stop, reload=True, pending=held), pending=held)
        self.assertEqual((a['action']['capability'], a['action']['targetGuid']), ('melee_stop', '9'))
        self.assertEqual(a['actionRequestId'], 'kite-stop:2')
        self.assertEqual(a['retainedUnknownActions'], held)
        self.assertAlmostEqual(abs(self.step(b)), math.pi, places=5)
        self.assertEqual(b['retainedUnknownActions'], held)
        # Missing active swing alone is ambiguous while the STOP is pending.
        unknown = dict(stop, outcome='unknown', payload=dict(stop['payload'], effect_observed=False,
                                                             phase='transport_unconfirmed_no_retry'))
        unresolved = [pending(50, 'melee_stop')]
        _, b, c = self.play(o, dict(obs=n, now=350, receipt=unknown, pending=unresolved),
                            dict(obs=o, now=600, reload=True, pending=unresolved))
        for result in (b, c):
            self.assertNotIn(result.get('action', {}).get('capability'), ('move_body', 'melee_stop', 'melee_start'))
            self.assertEqual(result['retainedUnknownActions'], unresolved)
        # A late STOP on another visit cannot stand in for the current one.
        foreign = dict(stop, payload=dict(stop['payload'], visit_id='2'))
        _, b = self.play(o, dict(obs=n, now=350, receipt=foreign))
        self.no_step(b)
        for change in (dict(casting=dict(spellId=133)), dict(positionInferred=True)):
            blocked = copy.deepcopy(o)
            blocked['players']['4'].update(change)
            self.assertNotEqual(self.play(blocked)[0].get('action', {}).get('capability'), 'melee_stop')
        self.assertNotEqual(self.play(o, enabled=False)[0].get('action', {}).get('capability'), 'melee_stop')

    def test_recovering_caster_does_not_reenter_melee_during_gcd_or_step(self):
        o = observation()
        o.update(meleeKnown=True)
        o['players']['4'].update(gcdRemainingMs=300, orientation=math.pi)
        o['targetMovement']['rangeYards'] = 3.5
        o['hostilePlayers']['9']['meleeReady'] = True
        for rank in o['spells'].values():
            rank.update(ready=False, available=False)
        n = copy.deepcopy(o)
        n['players']['4'].update(gcdRemainingMs=0, positionRevision='43', x=1055.303)
        n['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        a, b = self.play(o, dict(obs=n, now=1050, receipt=receipt(True)))
        self.step(a)
        self.assertNotIn(b.get('action', {}).get('capability'), ('melee_start', 'approach_target'))
        o['hostilePlayers']['9'].pop('meleeHitSelfAgeMs')
        self.assertNotEqual(self.play(o)[0].get('action', {}).get('capability'), 'melee_start')

    def test_unknowns_keep_identity_and_motion_custody(self):
        o = observation()
        held = [pending(i, 'offense' if i%2 else 'approach_target') for i in range(1, 76)]
        a, = self.play(o, pending=held)
        self.step(a)
        self.assertEqual(a['retainedUnknownActions'], held)
        held.append(pending(76, 'move_body'))
        a, = self.play(o, pending=held)
        self.no_step(a)
        self.assertEqual(a['retainedUnknownActions'], held)
        self.no_step(self.play(o, pending=[pending(77, 'move_body', 'pending')])[0])

    def test_wsg_melee_does_not_flee_its_opponent_as_an_unpulled_creature(self):
        # Dec 19. Both opponents chose 2.5 s retreats at 3.3 yd, then
        # chased each other again. Neither had a selected-target witness.
        o = observation()
        o.update(meleeKnown=True, spells={})
        me, foe = o['players']['4'], o['hostilePlayers']['9']
        me.update(classId=1, levelKnown=True, level=19, power=0, powerType=1)
        foe.pop('meleeHitSelfAgeMs')
        foe.update(classId=11, levelKnown=True, level=19, x=me['x'] + 3.3)
        o['targetMovement']['rangeYards'] = 3.5
        far = copy.deepcopy(o)
        far.pop('targetMovement')
        far['hostilePlayers']['9']['x'] = me['x'] + 15
        for sample, expected in ((far, 'approach_target'), (o, 'melee_start')):
            result, = self.play(sample, enabled=False)
            self.assertEqual(result['action']['capability'], expected)
            self.assertEqual(result['action']['targetGuid'], '9')
            self.assertNotIn('kite', result)

        # An actual untouched creature still matters even in the same fight.
        o['targets']['101'] = dict(foe, guid='101', entry=999, x=me['x'] + 16, inCombat=False,
                                  factionTemplateKnown=True, factionTemplateHostileToSelf=True, attackable=True)
        result, = self.play(o, enabled=False)
        self.assertEqual(result['action']['capability'], 'move_body')
        self.assertEqual(result['proximity']['sourceGuid'], '101')

    def test_ordinary_damage_profile_kites_only_independent_wsg_mages(self):
        o = observation()
        self.step(self.play(o, enabled=None)[0])
        o['spells']['122'] = dict(spell(122, 0, 21), capability='generic', maxRange=0)
        a, = self.play(o, enabled=None)
        self.assertEqual(a['kite']['phase'], 'frost_nova')
        self.no_step(self.play(o, enabled=False)[0])
        o['navigation']['independent'] = False
        self.no_step(self.play(o, enabled=None)[0])
        self.no_step(self.play(observation(True), role='healer', enabled=None)[0])
        for cls in (1, 4, 5, 9):
            x = observation()
            x['players']['4']['classId'] = cls
            self.assertEqual(self.play(x, enabled=None), self.play(x, enabled=False))

    def test_non_opted_or_outside_wsg_unchanged(self):
        for h in (True, False):
            o = observation(h)
            o['hostilePlayers']['9']['selectedTargetGuid'] = '4'
            role = 'healer' if h else 'damage'
            self.no_step(self.play(o, enabled=False, role=role)[0])
            for row in [o, o['players']['4'], o['hostilePlayers']['9']]:
                row['mapId'] = 529
            self.assertEqual(self.play(o, role=role), self.play(o, role=role, enabled=False))

    def test_shared_armor_upkeep(self):
        o = observation()
        o['players']['4'].update(health=500, power=300, inCombat=False)
        o['hostilePlayers'] = {}
        o.pop('targetMovement')
        for rank, level, sid in [(1, 1, 168), (2, 10, 7300)]:
            o['spells'][str(sid)] = dict(known=True, metadataKnown=True, capability='buff', familySet=3,
                                         familyId=168, rank=rank, level=level, powerType=0, cost='60',
                                         targetRule='self', ready=True, available=True)
        a, = self.play(o, engage=False)
        self.assertEqual((a['action']['capability'], a['action']['spellId']), ('buff', 7300))
        o['spells']['7300'].update(ready=False, available=False)
        self.assertEqual(self.play(o, engage=False)[0]['action']['spellId'], 168)
        o['support']['auraSpells'] = {'7300': o['spells']['7300']}
        o['support']['playerAuras'][0]['auras'] = [dict(spellId=7300, positive=True)]
        self.assertNotIn('action', self.play(o, engage=False)[0])
