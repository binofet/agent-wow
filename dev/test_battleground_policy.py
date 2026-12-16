"""Battleground lifecycle through the real Lua bridge; every game RPC below is a fake."""
import copy
import importlib.machinery
import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent
loader = importlib.machinery.SourceFileLoader('battleground_host_tested', str(ROOT/'dev/task-runtime'))
spec = importlib.util.spec_from_loader(loader.name, loader)
host = importlib.util.module_from_spec(spec); loader.exec_module(host)
BINARY = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
ALLOW = ['buddy-actions.status', 'buddy-battleground.state', 'buddy-battleground.queue_join',
         'buddy-battleground.port', 'buddy-battleground.leave']


class Endpoint:
    """A realm that only changes state when the test says so: a press alone proves nothing."""
    url = 'http://127.0.0.1:8090/rpc'

    def __init__(self):
        self.guid, self.sid = '97', 'aw-battleground-test'
        self.slots, self.join, self.board, self.revision = [], None, None, 1
        self.calls, self.ambiguous, self.auto = [], '', True

    def presses(self, method):
        return [p for m, p in self.calls if m == 'buddy-battleground.'+method]

    def state(self):
        out = dict(sessionId=self.sid, revision=str(self.revision), slots=copy.deepcopy(self.slots))
        if self.join is not None: out['lastJoinResult'] = copy.deepcopy(self.join)
        if self.board is not None: out['scoreboard'] = copy.deepcopy(self.board)
        if self.world_states: out['worldStates'] = dict(values=dict(self.world_states))
        return out

    world_states = None

    def set_slot(self, status):
        self.revision += 1
        self.slots = [] if status is None else [dict(status=status, bgTypeId=2, minLevel=10, maxLevel=80,
                                                    observedRevision=str(self.revision))]

    def call(self, method, params, timeout=5):
        self.calls.append((method, copy.deepcopy(params)))
        if method == 'buddy-actions.status': return dict(sessionId=self.sid, selfGuid=self.guid)
        if method == 'buddy-battleground.state': return self.state()
        assert params['sessionId'] == self.sid and params['operationId'] and params['bgTypeId'] == 2
        if method == self.ambiguous: raise host.Error('rpc_result_unconfirmed')
        if self.auto:
            if method == 'buddy-battleground.queue_join': self.set_slot('WAIT_QUEUE')
            if method == 'buddy-battleground.port':
                assert params['enter'] is True
                self.set_slot('IN_PROGRESS')
            if method == 'buddy-battleground.leave': self.set_slot(None)
        return dict(transportWritten=True, attemptSequence=str(len(self.calls)))


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class BattlegroundLifecycleTests(unittest.TestCase):
    endpoint = Endpoint

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name); self.rpc = self.endpoint(); self.clock = 1700000000.
        self.bridge = host.Bridge(BINARY, ROOT/'modules')
        self.source = ROOT/'behaviors/battleground.lua'

    def runner(self, **params):
        goal = dict(id='wsg-test', kind='battleground_cycle', params=dict(bgTypeId=2, **params), allow=ALLOW,
                    observations=dict(bg=dict(method='buddy-battleground.state', params={},
                        select=['sessionId', 'revision', 'slots', 'lastJoinResult', 'scoreboard'])))
        store = host.Store(self.root/'state'); store.__enter__(); self.addCleanup(store.__exit__, None, None, None)
        return host.Runner(store, self.bridge, self.rpc,
                           int(self.rpc.guid), self.rpc.sid, goal, self.source, ROOT/'behaviors/task-stack.lua', rpc_timeout=5)

    def tick(self, runner, seconds=1):
        self.clock += seconds
        with patch.object(host.time, 'time', return_value=self.clock):
            try: return runner.tick()
            except host.Error: raise AssertionError(runner.data.get('policyError'))

    def test_full_cycle_then_queues_again(self):
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        self.assertEqual(self.rpc.presses('queue_join')[0]['operationId'], 'wsg-test:queue:1')
        self.assertEqual(self.tick(runner)['phase'], 'in_queue')
        self.rpc.set_slot('WAIT_JOIN')
        self.assertEqual(self.tick(runner)['phase'], 'accepting_invitation')
        self.assertEqual(self.tick(runner)['phase'], 'in_match')
        self.rpc.board = dict(known=True, ended=True, winner=1, observedRevision='40')
        self.assertEqual(self.tick(runner)['phase'], 'leaving_finished_match')
        self.assertEqual(len(self.rpc.presses('leave')), 1)
        # The slot is gone: the match counts, and the same finished scoreboard does not end the next one.
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        self.assertEqual(len(self.rpc.presses('queue_join')), 2)
        self.rpc.set_slot('IN_PROGRESS')
        self.assertEqual(self.tick(runner)['phase'], 'in_match')
        self.assertEqual(len(self.rpc.presses('leave')), 1)

    def test_a_restarted_runner_does_not_leave_a_running_match_over_the_previous_board(self):
        # Live 13 Dec 23:26: fresh runners in a running match saw the last match's ended board and left (Deserter).
        self.rpc.set_slot('IN_PROGRESS')
        self.rpc.board = dict(known=True, ended=True, winner=1, observedRevision='40')
        runner = self.runner()
        for _ in range(3): self.assertEqual(self.tick(runner)['phase'], 'in_match')
        self.assertEqual(self.rpc.presses('leave'), [])
        self.rpc.board = dict(known=True, ended=True, winner=0, observedRevision='41')  # this match ends
        self.assertEqual(self.tick(runner)['phase'], 'leaving_finished_match')

    def test_max_matches_completes(self):
        runner = self.runner(maxMatches=1)
        self.tick(runner); self.rpc.set_slot('IN_PROGRESS'); self.tick(runner)
        self.rpc.set_slot(None)
        data = self.tick(runner)
        self.assertTrue(data['done']); self.assertEqual(data['phase'], 'battleground_cycle_complete')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)

    def test_written_press_without_slot_is_pressed_again_as_new_operation(self):
        self.rpc.auto = False
        runner = self.runner(pressAgainSeconds=5)
        self.tick(runner)
        for _ in range(4): self.assertEqual(self.tick(runner)['phase'], 'waiting_for_queue_slot')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        ids = [p['operationId'] for p in self.rpc.presses('queue_join')]
        self.assertEqual(ids, ['wsg-test:queue:1', 'wsg-test:queue:2'])

    def test_realm_refusal_backs_off_then_tries_again(self):
        self.rpc.auto = False
        runner = self.runner(pressAgainSeconds=2, refusalBackoffSeconds=10)
        self.tick(runner)
        self.rpc.join = dict(known=True, result=-2, observedRevision='7')
        for _ in range(9): self.assertEqual(self.tick(runner)['phase'], 'queue_refused_backing_off')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.tick(runner); self.tick(runner)
        self.assertEqual(len(self.rpc.presses('queue_join')), 2)

    def test_unconfirmed_queue_write_is_not_replayed_and_resolves_on_observed_slot(self):
        self.rpc.ambiguous = 'buddy-battleground.queue_join'
        runner = self.runner(pressAgainSeconds=1)
        self.tick(runner)
        for _ in range(5): self.assertEqual(self.tick(runner)['phase'], 'blocked_on_ambiguous_call')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.rpc.set_slot('WAIT_QUEUE')
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(self.tick(runner)['phase'], 'in_queue')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)



MATCH_ALLOW = ALLOW + ['buddy-actions.encounter_observation', 'buddy-world.snapshot', 'buddy-actions.cast_spell',
                       'buddy-actions.use_game_object', 'buddy-actions.press_area_trigger', 'buddy-actions.release_spirit',
                       'buddy-battleground.spirit_healer_queue', 'buddy-actions.acquire_interaction',
                       'buddy-actions.travel_to', 'buddy-actions.release_interaction', 'buddy-actions.melee']
FLAG, GUIDE = str(0xf110 << 48 | 179831 << 24 | 9), str(0xf130 << 48 | 13117 << 24 | 4)


def body(guid, x=0., health=1000, **more):
    return dict(guid=str(guid), present=True, alive=True, aliveKnown=True, healthKnown=True, health=health,
                maxHealth=1000, positionKnown=True, x=x, y=0., z=0., **more)


class MatchEndpoint(Endpoint):
    """Adds the fight a body observes. Presses change nothing unless a test changes it."""
    def __init__(self):
        super().__init__()
        self.players, self.hostile, self.auras, self.recovery = {'97': body(97)}, {}, [], {}
        self.objects, self.creatures, self.fail = {}, [], ''
        self.spells = {'133': dict(known=True, ready=True, maxRange=30., capability='offense'),
                       '2050': dict(known=True, ready=True, maxRange=40., capability='heal')}
        self.set_slot('IN_PROGRESS')

    def call(self, method, params, timeout=5):
        if method == 'buddy-actions.encounter_observation':
            out = dict(sessionId=self.sid, selfGuid=self.guid, visitId='5', mapId=489, players=copy.deepcopy(self.players),
                       spells=self.spells, support=dict(playerAuras=copy.deepcopy(self.auras), auraSpells=copy.deepcopy(self.aura_spells)),
                       recovery=dict(self.recovery), spellbookKnown=True)
            if self.party is not None: out['party'] = copy.deepcopy(self.party)
            if self.hostile: out['hostilePlayers'] = copy.deepcopy(self.hostile)
            if self.healing_enabled: out['healing'] = self.healing_view()
            return out
        if method == 'buddy-world.snapshot':
            if params.get('creatureEntry'): return dict(requestedCreatures=copy.deepcopy(self.creatures))
            return dict(requestedGameObjects=copy.deepcopy(self.objects.get(params.get('gameObjectEntry'), [])))
        if method == 'buddy-actions.status':
            out = super().call(method, params, timeout)
            out.update(autoAttacking=self.swinging and not self.flag_lies, autoAttackRequested=False,
                       autoAttackTargetGuid=self.victim if not self.flag_lies else '0')
            if self.melee_op: out['lastMeleeOperation'] = dict(self.melee_op)
            return out
        if method == 'buddy-battleground.state': return super().call(method, params, timeout)
        self.calls.append((method, copy.deepcopy(params)))
        if method == 'buddy-actions.melee' and method != self.fail and self.melee_unanswered:
            self.melee_op = dict(phase='sent', enabled=not params.get('stop', False), targetGuid=params.get('targetGuid'))
            return dict(operation=dict(self.melee_op))
        if method == 'buddy-actions.melee' and method != self.fail:
            self.swinging, self.victim = not params.get('stop', False), params.get('targetGuid', '0')
            self.melee_op = dict(phase='confirmed_attack_start', enabled=not params.get('stop', False), targetGuid=params.get('targetGuid'))
        if method == self.fail: raise host.Error('rpc_error: FailedPrecondition')
        if method == 'buddy-actions.acquire_interaction': return dict(token=params.get('token') or 'lease-%d' % len(self.calls))
        if method == 'buddy-actions.travel_to':
            if self.refuse_walk: return dict(reason='exploration_navigation_unavailable')
            if self.short_walk:  # accepted, moved part of the way, and says nothing about why it returned
                self.players['97']['x'] += 5.
                return dict()
            self.players['97'].update(x=params.get('x', 0.), y=params.get('y', 0.))
            return dict(reason='exploration_within_distance')
        return dict(transportWritten=True)

    refuse_walk = False
    party = None
    aura_spells = {}
    short_walk = False
    swinging = False
    victim = '0'
    melee_op = None
    melee_unanswered = False  # the realm never confirms a melee start (target turned, moved, line of sight)
    flag_lies = False  # live: status autoAttacking reads false while the realm swing lands
    healing_enabled = True  # tests can disable to isolate healing from other behaviors
    healing_mana = 4000
    heal_spell_ids = [2050]  # the harness default heal; tests passing healSpells= update this

    def healing_view(self):
        """Mirror the host's healing view: caster (self), injured allies as patients,
        and the body's own healSpells as learned heal ranks. Spell 133 is an offense
        spell, never a heal rank; the heal list defaults to the harness's 2050 and
        tests that pass healSpells= teach the fake from the goal's first cast."""
        self_body = self.players.get(self.guid)
        if not self_body or not self_body.get('alive', False):
            return None
        caster = dict(guid=self.guid, mana=self.healing_mana, ready=True)
        patients = []
        for guid, p in self.players.items():
            if guid != self.guid and p.get('alive', False) and p.get('healthKnown', False) and \
               p.get('health', 0) > 0 and p.get('health', 0) < p.get('maxHealth', 1000):
                distance = None
                if p.get('positionKnown', False) and self_body.get('positionKnown', False):
                    dx = (p.get('x', 0.) - self_body.get('x', 0.))
                    dy = (p.get('y', 0.) - self_body.get('y', 0.))
                    dz = (p.get('z', 0.) - self_body.get('z', 0.))
                    distance = (dx*dx + dy*dy + dz*dz) ** 0.5
                patients.append(dict(guid=guid, health=p['health'], maxHealth=p['maxHealth'],
                                     distance=distance, isOwner=False, underAttack=False))
        spells = []
        for spell_id in self.heal_spell_ids:
            spell = self.spells.get(str(spell_id))
            if spell and spell.get('known', False) and spell.get('ready', False):
                spells.append(dict(spellId=spell_id, rank=1, cost=100, amount=500,
                                   castMs=1500, level=1, minRange=0.,
                                   maxRange=spell.get('maxRange', 30.), selfOnly=False))
        return dict(caster=caster, patients=patients, spells=spells)

    def did(self, method):
        return [p for m, p in self.calls if m.endswith('.' + method)]


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class BattlegroundMatchTests(unittest.TestCase):
    setUp, tick, endpoint = BattlegroundLifecycleTests.setUp, BattlegroundLifecycleTests.tick, MatchEndpoint

    def runner(self, **params):
        def world(**q): return dict(method='buddy-world.snapshot', params=q, select=['requestedGameObjects', 'requestedCreatures'])
        goal = dict(id='wsg-match', kind='battleground_cycle', allow=MATCH_ALLOW,
                    params=dict(bgTypeId=2, offenseSpells=[133], healSpells=[2050], **params),
                    observations=dict(
                        bg=dict(method='buddy-battleground.state', params={},
                                select=['sessionId', 'revision', 'slots', 'lastJoinResult', 'scoreboard', 'spiritHealer', 'worldStates']),
                        enc=dict(method='buddy-actions.encounter_observation', params={},
                                 select=['sessionId', 'selfGuid', 'visitId', 'mapId', 'players', 'hostilePlayers', 'spells',
                                         'support', 'recovery', 'healing', 'party', 'spellbookKnown']),
                        act=dict(method='buddy-actions.status', params={},
                                 select=['autoAttacking', 'autoAttackRequested', 'autoAttackTargetGuid', 'lastMeleeOperation']),
                        enemyFlagStand=world(gameObjectEntry=179831), enemyFlagDropped=world(gameObjectEntry=179786),
                        ownFlagDropped=world(gameObjectEntry=179785), spiritGuide=world(creatureEntry=13117)))
        store = host.Store(self.root/'state'); store.__enter__(); self.addCleanup(store.__exit__, None, None, None)
        return host.Runner(store, self.bridge, self.rpc, int(self.rpc.guid), self.rpc.sid, goal, self.source,
                           ROOT/'behaviors/task-stack.lua', rpc_timeout=5)

    def test_attacks_the_flag_carrier_before_a_weaker_enemy(self):
        self.rpc.hostile = {'201': body(201, x=20., health=200), '202': body(202, x=25.), '203': body(203, x=90., health=10)}
        self.rpc.auras = [dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_flag_carrier')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets'], cast['visitId']), (133, dict(mask=2, objectGuid='202'), '5'))
        # Every tick is a new press with its own identity; nothing is held back for a cooldown.
        self.tick(runner); self.tick(runner)
        self.assertEqual(len(self.rpc.did('cast_spell')), 3)
        del self.rpc.hostile['202']
        self.tick(runner)
        self.assertEqual(self.rpc.did('cast_spell')[-1]['targets']['objectGuid'], '201')

    def test_heals_the_ally_enemies_have_selected_before_attacking(self):
        self.rpc.players.update({'98': body(98, x=10., health=800), '99': body(99, x=12., health=700)})
        self.rpc.hostile = {'201': body(201, x=20., selectedTargetGuid='98')}
        runner = self.runner()
        # 98 is above the ordinary threshold but is being focused; 99 isn't hurt enough.
        self.assertEqual(self.tick(runner)['phase'], 'healing_focused_ally')
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '98')
        self.rpc.players['98']['health'] = 1000
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.rpc.players['99']['health'] = 300
        self.assertEqual(self.tick(runner)['phase'], 'healing_ally')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 2050)

    def test_death_releases_once_then_asks_the_spirit_guide(self):
        self.rpc.players['97'].update(alive=False, health=0); self.rpc.recovery = dict(deathEpoch='3')
        runner = self.runner(pressAgainSeconds=5, guideAgainSeconds=10)
        self.assertEqual(self.tick(runner)['phase'], 'releasing_spirit')
        self.assertEqual(self.rpc.did('release_spirit'), [dict(sessionId=self.rpc.sid, selfGuid='97', deathEpoch='3')])
        self.tick(runner); self.assertEqual(len(self.rpc.did('release_spirit')), 1)
        self.rpc.players['97'].update(playerFlags=16, health=1)
        self.assertEqual(self.tick(runner)['phase'], 'ghost_no_spirit_guide_observed')
        self.rpc.creatures = [dict(guid=GUIDE, present=True)]
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.assertEqual(self.rpc.did('spirit_healer_queue')[0]['guideGuid'], GUIDE)
        for _ in range(9): self.assertEqual(self.tick(runner)['phase'], 'waiting_for_spirit_guide_resurrection')
        self.tick(runner); self.assertEqual(len(self.rpc.did('spirit_healer_queue')), 2)
        self.rpc.players['97'] = body(97)
        self.assertEqual(self.tick(runner)['phase'], 'in_match')

    def test_walks_in_hops_to_the_enemy_flag_and_presses_it(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        # Far targets are walked along the goal's route points, never to an invented point.
        runner = self.runner(route=[dict(x=x, y=0., z=0.) for x in (0., 30., 60., 90.)])
        phases = [self.tick(runner)['phase'] for _ in range(6)]
        self.assertEqual(phases, ['taking_enemy_flag'] * 4 + ['releasing_movement_for_use', 'taking_enemy_flag'])
        self.assertEqual([round(p.get('x', 0)) for p in self.rpc.did('travel_to')], [30, 60, 70])
        self.assertEqual(self.rpc.did('travel_to')[0]['token'], self.rpc.did('release_interaction')[0]['token'])
        self.assertEqual(self.rpc.did('use_game_object')[0]['objectGuid'], FLAG)

    def test_a_feared_body_reports_feared_not_own_position_unobserved(self):
        # Grommash 14 Dec: the server holds a feared body (self unit flag 0x800000,
        # fleeing) and moves it along a spline, so World and Actions report no own
        # position until the fear ends. The phase must say "feared", never
        # "own_position_unobserved".
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        self.rpc.players['97'].update(unitFlags=0x800000, unitFlagsKnown=True, positionKnown=False)
        self.rpc.spells['7744'] = dict(known=True, ready=True, maxRange=30.)
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'feared')

    def test_a_feared_body_presses_a_learned_ready_fear_break(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        self.rpc.players['97'].update(unitFlags=0x800000, unitFlagsKnown=True, positionKnown=False)
        # The shared loss-of-control break (class-registry.lua): Will of the
        # Forsaken is the Forsaken racial, found by its learned family.
        self.rpc.players['97'].update(raceKnown=True, raceId=5)
        self.rpc.spells['7744'] = dict(known=True, ready=True, available=True, metadataKnown=True, familyId=7744, rank=1)
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'feared')
        self.assertEqual(self.rpc.did('cast_spell')[0]['spellId'], 7744)

    def test_a_feared_body_without_a_fear_break_awaits_feared_and_presses_nothing(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        self.rpc.players['97'].update(unitFlags=0x800000, unitFlagsKnown=True, positionKnown=False)
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'feared')
        self.assertEqual(self.rpc.did('cast_spell'), [])

    def test_a_route_step_the_body_already_stands_on_is_skipped(self):
        # Live 13 Dec: in the flag room the last two route points are 2.7 yards apart.
        # The carrier's next step was the point it stood on; the walk "arrived" at once
        # and the carrier never left the room. The step now skips such points.
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.short_walk = True
        runner = self.runner(route=[dict(x=x, y=0., z=0.) for x in (0., 2.7, 45., 90.)],
                             capturePoint=dict(x=120., y=0., z=0.), captureTrigger=3647)
        for _ in range(3): self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')
        self.assertEqual({round(p['x']) for p in self.rpc.did('travel_to')}, {45})

    def test_a_refused_walk_is_asked_again_after_a_pause_not_every_tick(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.refuse_walk = True
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(11)]
        self.assertEqual(len(self.rpc.did('travel_to')), 2)
        self.assertIn('walk_refused_waiting', phases)
        # The planner accepts again: the next ask goes out and the walk resumes.
        self.rpc.refuse_walk = False
        for _ in range(5): self.tick(runner)
        self.assertEqual(self.rpc.players['97']['x'], 20.)

    def test_an_accepted_walk_to_the_same_point_is_pressed_again_without_a_wait(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=30., y=0., z=0.)]
        self.rpc.short_walk = True
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(5)]
        self.assertNotIn('walk_refused_waiting', phases)
        self.assertEqual([round(p['x']) for p in self.rpc.did('travel_to')], [30, 30, 30, 30])  # lease, then one press a tick

    def test_flag_carrier_walks_home_and_presses_the_capture_trigger(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        runner = self.runner(capturePoint=dict(x=-30., y=0., z=0.), captureTrigger=3647, pressAgainSeconds=4)
        self.assertEqual([self.tick(runner)['phase'] for _ in range(2)], ['carrying_flag_home'] * 2)
        self.assertEqual(round(self.rpc.did('travel_to')[0]['x']), -30)  # no route in this goal: straight to the real point
        # At the point the walking lease is handed back, then the notice is pressed; the realm decides if it counts.
        self.assertEqual([self.tick(runner)['phase'] for _ in range(2)], ['releasing_movement_for_capture', 'capturing_flag'])
        self.assertEqual(self.rpc.did('press_area_trigger'), [dict(sessionId=self.rpc.sid, selfGuid='97', triggerId=3647,
                                                                   requestId='wsg-match:capture:4')])
        for _ in range(3): self.assertEqual(self.tick(runner)['phase'], 'capturing_flag')
        self.assertEqual(len(self.rpc.did('press_area_trigger')), 1)
        self.tick(runner)
        self.assertEqual(len(self.rpc.did('press_area_trigger')), 2)
        self.assertEqual(self.rpc.did('use_game_object'), [])
        # A carrier in combat away from home keeps walking home (it no longer waits out the fight).
        self.rpc.players['97']['inCombat'] = True; self.rpc.players['97']['x'] = 0.
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')

    def test_out_of_reach_the_enemy_flag_carrier_is_chased_before_a_nearer_enemy(self):
        # Live 13 Dec: both flags out, nobody went after the enemy carrier, no capture could count.
        self.rpc.hostile = {'201': body(201, x=60.), '202': body(202, x=150.)}
        self.rpc.auras = [dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('chasing_flag_carrier', phases)
        self.assertEqual({round(p['x']) for p in self.rpc.did('travel_to')}, {150})

    def test_a_flag_carrier_in_combat_keeps_walking_home_and_casts_nothing(self):
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.players['97']['inCombat'] = True
        self.rpc.short_walk = True  # the walk is accepted but the body has not arrived yet
        runner = self.runner(capturePoint=dict(x=-60., y=0., z=0.), captureTrigger=3647)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertEqual(set(phases), {'carrying_flag_home'})
        self.assertEqual(self.rpc.did('cast_spell'), [])
        self.assertEqual({round(p['x']) for p in self.rpc.did('travel_to')}, {-60})

    def test_a_defender_holds_the_flag_room_and_leaves_the_enemy_flag_alone(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=200., y=0., z=0.)]
        self.rpc.players['97']['x'] = 100.
        runner = self.runner(role='defender', guardPoint=dict(x=0., y=0., z=0.), guardYards=40)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('returning_to_guard', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {0})  # a zero coordinate is omitted on the wire
        self.assertEqual(self.rpc.did('use_game_object'), [])
        # An enemy far from the room is not chased; one inside it is.
        self.rpc.hostile = {'201': body(201, x=150.)}
        self.assertEqual(self.tick(runner)['phase'], 'guarding_flag_room')
        self.rpc.hostile = {'201': body(201, x=35.)}
        for _ in range(3): phase = self.tick(runner)['phase']
        self.assertIn(35, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})

    # --- chase lead (Grommash 14 Dec: chasers walked to where the carrier had been) ---
    def hunt(self, positions, refuse=False):
        # A hunter chasing the enemy carrier (201) out of spell range; the carrier is
        # observed at each (x, y) in turn, 2 s apart. Returns the travel_to presses.
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.refuse_walk = refuse
        runner = self.runner(role='hunter')
        for x, y in positions:
            carrier = body(201, x=x); carrier['y'] = y
            self.rpc.hostile = {'201': carrier}
            self.tick(runner, seconds=2)
        return self.rpc.did('travel_to')

    def test_a_chase_aims_ahead_of_a_moving_enemy_carrier(self):
        # The carrier runs +y at 10 yd/s, 45 yd away: the chase aims 3 s ahead
        # (leadMaxSeconds), well past where it was last seen.
        walks = self.hunt([(40., 0.), (40., 20.)])
        self.assertEqual(len(walks), 1)
        self.assertAlmostEqual(walks[0].get('y', 0.), 50., delta=1.)
        self.assertAlmostEqual(walks[0].get('x', 0.), 40., delta=1.)

    def test_a_chase_walks_straight_to_a_standing_enemy_carrier(self):
        walks = self.hunt([(40., 0.), (40., 0.)])
        self.assertEqual(len(walks), 1)
        self.assertAlmostEqual(walks[0].get('x', 0.), 40., delta=0.5)
        self.assertAlmostEqual(walks[0].get('y', 0.), 0., delta=0.5)

    def test_a_refused_lead_point_falls_back_to_the_enemy_itself(self):
        # The planner refuses the predicted point (off the walkable ground): the
        # next chase goes to the carrier's observed position instead.
        walks = self.hunt([(40., 0.), (40., 20.), (40., 40.)], refuse=True)
        self.assertAlmostEqual(walks[0].get('y', 0.), 50., delta=1.)   # a lead point, refused
        self.assertAlmostEqual(walks[-1].get('y', 0.), 40., delta=0.5)  # then the carrier itself

    def test_a_hunter_chases_the_enemy_carrier_in_combat_and_leaves_the_enemy_flag(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.hostile = {'201': body(201, x=150.)}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner(role='hunter')
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('hunting_flag_carrier', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {150})
        self.assertEqual(self.rpc.did('use_game_object'), [])

    def test_with_our_flag_carried_an_attacker_raids_the_enemy_base_and_leaves_their_flag(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.world_states = {'2339': 2}
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('raiding_enemy_base', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {300})
        self.assertEqual(self.rpc.did('use_game_object'), [])

    def test_with_our_flag_carried_a_non_raider_attacker_still_takes_the_enemy_flag(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertNotIn('raiding_enemy_base', phases)
        self.assertIn('taking_enemy_flag', phases)

    def test_a_lone_raider_gathers_at_the_rally_point_then_goes_with_two_more(self):
        self.rpc.world_states = {'2339': 2}
        rally = dict(x=100., y=0., z=0.)
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.), rallyPoint=rally, raidGroup=3)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('gathering_raid', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {100})
        self.rpc.players['98'] = body(98, x=105.)
        self.rpc.players['99'] = body(99, x=95.)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('raiding_enemy_base', phases)
        self.assertIn(300, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})

    def test_a_raider_that_died_gathers_again_after_respawn(self):
        self.rpc.world_states = {'2339': 2}
        self.rpc.players['98'] = body(98, x=5.)
        self.rpc.players['99'] = body(99, x=-5.)
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.), rallyPoint=dict(x=0., y=0., z=0.), raidGroup=3)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('raiding_enemy_base', phases)
        del self.rpc.players['98']; del self.rpc.players['99']
        self.rpc.players['97'].update(alive=False, health=0)
        self.tick(runner)
        self.rpc.players['97'].update(alive=True, health=1000, x=0.)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('gathering_raid', phases)

    def test_a_raider_alone_goes_in_after_gather_seconds(self):
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.), rallyPoint=dict(x=0., y=0., z=0.),
                             raidGroup=3, gatherSeconds=4)
        phases = [self.tick(runner)['phase'] for _ in range(2)]
        self.assertEqual(set(phases), {'gathering_raid'})
        phases = [self.tick(runner)['phase'] for _ in range(8)]
        self.assertIn('raiding_enemy_base', phases)

    def test_a_committed_raider_does_not_walk_back_after_losing_its_group(self):
        self.rpc.world_states = {'2339': 2}
        self.rpc.players['98'] = body(98, x=5.)
        self.rpc.players['99'] = body(99, x=-5.)
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.), rallyPoint=dict(x=0., y=0., z=0.), raidGroup=3)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('raiding_enemy_base', phases)
        del self.rpc.players['98']; del self.rpc.players['99']  # the group is lost inside the base
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertNotIn('gathering_raid', phases)
        self.rpc.world_states = {'2339': 1}  # our flag is home: the commitment ends
        self.tick(runner)
        self.rpc.world_states = {'2339': 2}
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('gathering_raid', phases)

    def test_an_escort_follows_our_flag_carrier_instead_of_the_enemy_flag(self):
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=200., y=0., z=0.)]
        self.rpc.players['98'] = body(98, x=60.)
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner(role='escort', escortYards=12)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('escorting_carrier', phases)
        self.assertEqual({round(p['x']) for p in self.rpc.did('travel_to')}, {60})
        self.assertEqual(self.rpc.did('use_game_object'), [])

    def test_in_combat_with_nothing_in_reach_a_body_keeps_moving(self):
        self.rpc.hostile = {'201': body(201, x=150.)}
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertNotIn('in_combat_nothing_in_reach', phases)
        self.assertIn(150, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})

    def test_an_escort_goes_at_an_enemy_near_our_carrier(self):
        self.rpc.players['98'] = body(98, x=60.)
        self.rpc.players['97']['x'] = 50.
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile = {'201': body(201, x=89.)}
        runner = self.runner(role='escort', escortYards=12, escortEngageYards=30)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('defending_carrier', phases)
        self.assertIn(89, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})

    def test_with_nothing_in_sight_a_body_pushes_to_the_enemy_base_not_the_rally_point(self):
        runner = self.runner(enemyBase=dict(x=300., y=0., z=0.), rallyPoint=dict(x=100., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('pushing_enemy_half', phases)
        self.assertEqual(round(self.rpc.did('travel_to')[0].get('x', 0.)), 300)  # (the fake arrives at once; only then the rally)

    def test_a_defender_patrols_toward_the_rally_point(self):
        runner = self.runner(role='defender', guardPoint=dict(x=0., y=0., z=0.), guardYards=40,
                             rallyPoint=dict(x=100., y=0., z=0.), patrolYards=20, patrolSeconds=4)
        phases = []
        for _ in range(14):  # ticks take about a second here; the patrol turns every 4 s
            phases.append(self.tick(runner)['phase'])
            if 20 in {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}: break
        self.assertIn('patrolling_flag_room', phases)
        self.assertIn(20, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})

    def test_only_the_two_nearest_go_back_for_our_dropped_flag(self):
        self.rpc.objects[179785] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.players['98'] = body(98, x=18.)
        self.rpc.players['99'] = body(99, x=19.)
        runner = self.runner(returners=2)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertNotIn('returning_own_flag', phases)
        self.assertEqual(self.rpc.did('use_game_object'), [])
        del self.rpc.players['99']
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('returning_own_flag', phases)

    def test_in_combat_our_dropped_flag_nearby_is_returned(self):
        self.rpc.objects[179785] = [dict(guid=FLAG, present=True, positionKnown=True, x=20., y=0., z=0.)]
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(5)]
        self.assertIn('returning_own_flag', phases)
        self.assertEqual(self.rpc.did('use_game_object')[0]['objectGuid'], FLAG)

    def test_a_melee_body_closes_in_starts_its_auto_attack_then_uses_abilities(self):
        self.rpc.hostile = {'201': body(201, x=20.)}
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner(melee=True, meleeYards=4)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('closing_for_melee', phases)
        self.assertEqual(self.rpc.did('cast_spell'), [])  # the swing comes first
        for _ in range(4): phases.append(self.tick(runner)['phase'])
        self.assertIn('starting_melee', phases)
        self.assertEqual(self.rpc.did('melee')[0]['targetGuid'], '201')
        self.assertNotIn('stop', self.rpc.did('melee')[0])
        for _ in range(2): phases.append(self.tick(runner)['phase'])
        self.assertIn('attacking_enemy', phases)  # swinging: abilities are pressed too

    def test_a_confirmed_melee_start_counts_as_swinging_when_auto_attacking_reads_false(self):
        self.rpc.hostile = {'201': body(201, x=2.)}
        self.rpc.players['97']['inCombat'] = True
        self.rpc.flag_lies = True
        runner = self.runner(melee=True, meleeYards=4, meleeRepressSeconds=30)
        phases = [self.tick(runner)['phase'] for _ in range(6)]
        self.assertEqual(len(self.rpc.did('melee')), 1)
        self.assertIn('attacking_enemy', phases)  # abilities are pressed while the confirmed swing runs

    # --- melee stall (Grommash 15 Dec: 34-52 min per melee body in starting_melee) ---
    def test_a_melee_body_beside_an_enemy_uses_its_ability_before_the_swing_is_confirmed(self):
        self.rpc.hostile = {'201': body(201, x=2.)}
        self.rpc.players['97']['inCombat'] = True
        self.rpc.melee_unanswered = True
        self.rpc.spells = {'133': dict(known=True, ready=True, maxRange=5., capability='offense')}
        runner = self.runner(melee=True, meleeYards=4)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertEqual(len(self.rpc.did('melee')), 1)        # the swing is still pressed first
        self.assertIn('attacking_enemy', phases)                # then the ability, unconfirmed swing or not
        self.assertEqual(self.rpc.did('cast_spell')[0]['spellId'], 133)

    def test_an_unconfirmed_melee_start_is_pressed_again_within_two_seconds(self):
        self.rpc.hostile = {'201': body(201, x=2.)}
        self.rpc.players['97']['inCombat'] = True
        self.rpc.melee_unanswered = True
        self.rpc.spells = {}
        runner = self.runner(melee=True, meleeYards=4)
        for _ in range(3): self.tick(runner)
        first = len(self.rpc.did('melee'))
        self.assertGreaterEqual(first, 1)
        for _ in range(3): self.tick(runner)                 # 3 s later, still unconfirmed
        self.assertGreater(len(self.rpc.did('melee')), first)

    def test_a_melee_body_swinging_at_a_far_body_switches_to_the_near_one(self):
        self.rpc.hostile = {'201': body(201, x=2.), '202': body(202, x=90.)}
        self.rpc.swinging, self.rpc.victim = True, '202'
        self.rpc.spells = {}
        runner = self.runner(melee=True)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('switching_melee_target', phases)
        self.assertEqual(self.rpc.did('melee')[0], dict(sessionId=self.rpc.sid, selfGuid='97', targetGuid='202', visitId='5', stop=True))
        self.assertIn('starting_melee', phases)

    def test_error_reply_to_a_cast_is_recorded_and_the_fight_goes_on_with_a_new_press(self):
        self.rpc.hostile = {'201': body(201, x=20.)}
        self.rpc.fail = 'buddy-actions.cast_spell'
        runner = self.runner()
        self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.rpc.fail = ''
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(len(self.rpc.did('cast_spell')), 2)
        attempts = [a for a in runner.data['attempts'] if a['method'] == 'buddy-actions.cast_spell']
        self.assertEqual(len({a['id'] for a in attempts}), 2)
        self.assertIn('FailedPrecondition', attempts[0]['error'])

    # --- class combat priorities (choose_class_action), one test per rule -----
    def test_close_spell_goes_on_self_when_the_spell_needs_it(self):
        # Rule 2: a mage with a warrior at 5 yards casts Frost Nova on itself.
        self.rpc.hostile = {'201': body(201, x=5.)}
        self.rpc.spells['122'] = dict(known=True, ready=True, maxRange=10.)
        runner = self.runner(closeSpells=[122], closeSpellTarget={'122': 'self'})
        self.assertEqual(self.tick(runner)['phase'], 'close_defense')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (122, '97'))

    def test_emergency_spell_shields_self_under_emergency_health(self):
        # Rule 1: a priest under the emergency threshold shields itself.
        self.rpc.players['97']['health'] = 250
        self.rpc.spells['600'] = dict(known=True, ready=True, maxRange=40.)
        runner = self.runner(emergencySpells=[600])
        self.assertEqual(self.tick(runner)['phase'], 'emergency_defense')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (600, '97'))

    def test_control_spell_hits_the_enemy_carrier_only_once_per_window(self):
        # Rule 3: the carrier is controlled, not controlled again within
        # controlAgainSeconds (default 8); the ordinary attack fills the gap.
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.spells['118'] = dict(known=True, ready=True, maxRange=30.)
        runner = self.runner(controlSpells=[118])
        self.assertEqual(self.tick(runner)['phase'], 'controlling_flag_carrier')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (118, '201'))
        self.assertEqual(self.tick(runner)['phase'], 'attacking_flag_carrier')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 133)
        self.assertEqual(self.tick(runner, seconds=9)['phase'], 'controlling_flag_carrier')
        polymorphs = [p for p in self.rpc.did('cast_spell') if p['spellId'] == 118]
        self.assertEqual(len(polymorphs), 2)

    def test_shield_spell_goes_on_the_own_flag_carrier(self):
        # Rule 4: an ally carrying the flag is shielded.
        self.rpc.players['98'] = body(98, x=10.)
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.spells['600'] = dict(known=True, ready=True, maxRange=40.)
        runner = self.runner(shieldSpells=[600])
        self.assertEqual(self.tick(runner)['phase'], 'shielding_flag_carrier')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (600, '98'))

    def buff_fight(self):
        # A party of three on the battleground map; the buff is a learned ally
        # rank the shared chooser (buffs.lua) finds by its observed mechanics.
        for guid, x in (('97', 0.), ('98', 10.), ('99', 12.)):
            self.rpc.players[guid] = body(int(guid), x=x, mapKnown=True, mapId=489, combatKnown=True, inCombat=False,
                                          powerKnown=True, powerType=0, power=1000, maxPower=1000)
        self.rpc.party = dict(group=dict(known=True, inGroup=True, members=[dict(guid='98', online=True), dict(guid='99', online=True)]))
        self.rpc.spells['1244'] = dict(known=True, ready=True, available=True, capability='buff', metadataKnown=True, familyId=1243,
                                       rank=1, level=1, cost=50, powerType=0, targetRule='ally', maxRange=30.)
        self.rpc.aura_spells = {'1244': dict(metadataKnown=True, familyId=1243, rank=1)}
        self.rpc.auras = [dict(targetGuid='97', complete=True, auras=[dict(slot=1, spellId=1244, positive=True)]),
                          dict(targetGuid='99', complete=True, auras=[dict(slot=1, spellId=1244, positive=True)])]

    def test_out_of_combat_the_shared_buff_chooser_buffs_the_member_missing_it(self):
        self.buff_fight()
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'buffing_ally')
        self.assertEqual((self.rpc.did('cast_spell')[0]['spellId'], self.rpc.did('cast_spell')[0]['targets']['objectGuid']), (1244, '98'))
        # The aura is still unobserved: the per-target window, not the
        # observation, bounds the loop, and the buffed members are left alone.
        self.tick(runner)
        self.assertEqual(len(self.rpc.did('cast_spell')), 1)
        self.assertEqual(self.tick(runner, seconds=30)['phase'], 'buffing_ally')
        for press in self.rpc.did('cast_spell'):
            self.assertEqual(press['targets']['objectGuid'], '98')

    def test_in_combat_the_shared_buff_chooser_buffs_no_one(self):
        self.buff_fight()
        self.rpc.players['97']['inCombat'] = True
        runner = self.runner()
        self.assertNotIn('buff', self.tick(runner)['phase'])
        self.assertEqual(self.rpc.did('cast_spell'), [])

    def test_the_shared_scorer_opens_with_a_dot_and_does_not_reapply_our_own(self):
        # encounter-spells.lua scores every learned offense rank: the damage
        # over time outscores the slow nuke until our own copy is observed on
        # the enemy, and then it is not pressed again.
        self.rpc.hostile = {'201': body(201, x=15.)}
        self.rpc.spells['133'] = dict(known=True, ready=True, capability='offense', metadataKnown=True, familyId=133,
                                      maxRange=30., cost=10, powerType=0, castTimeMs=2500, directDamage=100)
        self.rpc.spells['348'] = dict(known=True, ready=True, capability='offense', metadataKnown=True, familyId=348,
                                      maxRange=30., cost=10, powerType=0, castTimeMs=1500, directDamage=0,
                                      periodicDamage=[dict(periodMs=3000, damagePerTick=60)])
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[0]['spellId'], 348)
        self.rpc.auras = [dict(targetGuid='201', complete=True, auras=[dict(slot=1, spellId=348, casterGuid='97')])]
        self.tick(runner)
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 133)

    def test_every_class_module_fights_an_enemy_player_through_the_shared_path(self):
        # Each class body, warlock and warrior included (their modules keep
        # their own rotations), presses a damage spell at an enemy player.
        for class_id, power_type in ((1, 1), (2, 0), (3, 0), (4, 3), (5, 0), (7, 0), (8, 0), (9, 0), (11, 0)):
            with self.subTest(class_id=class_id):
                self.setUp()
                self.rpc.players['97'].update(classKnown=True, classId=class_id, powerKnown=True, powerType=power_type,
                                              power=1000, maxPower=1000, combatKnown=True, inCombat=True, mapKnown=True, mapId=489)
                self.rpc.hostile = {'201': body(201, x=15.)}
                self.rpc.spells['133'] = dict(known=True, ready=True, available=True, capability='offense', metadataKnown=True,
                                              familyId=133, maxRange=30., cost=10, powerType=power_type, castTimeMs=2500, directDamage=100)
                runner = self.runner()
                self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
                self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '201')

    def test_chase_spell_closes_on_an_enemy_beyond_offense_reach(self):
        # Grommash's match-7 ask: the rogue's Sprint closes on an enemy no
        # offense spell can reach but chaseYards still covers, and never again
        # within chaseAgainSeconds of the last press on that target.
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.spells['133'] = dict(known=True, ready=True, maxRange=5., capability='offense')  # melee-only offense
        self.rpc.spells['2983'] = dict(known=True, ready=True, maxRange=40.)
        runner = self.runner(chaseSpells=[2983])
        self.assertEqual(self.tick(runner)['phase'], 'chasing_enemy')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (2983, '97'))
        # Inside the window: no re-press on the same target.
        self.tick(runner)
        self.assertEqual(len(self.rpc.did('cast_spell')), 1)
        # Past the window while the body walks: the press is deferred to the
        # movement release and lands the next tick, without spending the window
        # on a press that never went out.
        self.assertEqual(self.tick(runner, seconds=9)['phase'], 'releasing_movement_for_cast')
        self.assertEqual(len(self.rpc.did('cast_spell')), 1)
        self.assertEqual(self.tick(runner)['phase'], 'chasing_enemy')
        self.assertEqual(len(self.rpc.did('cast_spell')), 2)
        # An enemy inside offense reach is attacked, not chased.
        self.rpc.spells['133'] = dict(known=True, ready=True, maxRange=30., capability='offense')
        before = len(self.rpc.did('cast_spell'))
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(len(self.rpc.did('cast_spell')), before + 1)
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 133)

    # --- Joel's aggressive lean (14 Dec): carrier instants, carrier heal, aggression ---
    def test_a_carrier_presses_its_own_emergency_and_mobility_while_running_home(self):
        # The carrier keeps walking home (PR 719), but presses its own non-stopping
        # instants -- emergency self-defense below emergencyBelow and chase mobility.
        self.rpc.players['97'].update(health=300)   # 30%: below emergencyBelow
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.spells['2565'] = dict(known=True, ready=True, maxRange=40.)
        self.rpc.spells['2983'] = dict(known=True, ready=True, maxRange=40.)
        self.rpc.spells['133'] = dict(known=True, ready=True, maxRange=5., capability='offense')  # offense reach below the chaser
        self.rpc.hostile = {'201': body(201, x=10.)}
        runner = self.runner(emergencySpells=[2565], chaseSpells=[2983],
                             capturePoint=dict(x=500., y=0., z=0.))
        # Below the emergency line: the self-defense press goes out on the run.
        self.assertEqual(self.tick(runner)['phase'], 'emergency_defense')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (2565, '97'))
        # Healthy, with a chaser beyond every offense spell: Sprint on self.
        self.rpc.players['97']['health'] = 500
        self.assertEqual(self.tick(runner)['phase'], 'chasing_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 2983)
        # Inside the chase window and healthy: the carrier walks home instead.
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')

    def test_a_carrier_in_combat_still_presses_its_own_emergency(self):
        # PR 719 kept a carrier from casting anything in combat; the lean of 14 Dec
        # adds back only its own non-stopping instants.
        self.rpc.players['97'].update(health=300, inCombat=True)
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.spells['2565'] = dict(known=True, ready=True, maxRange=40.)
        self.rpc.hostile = {'201': body(201, x=10.)}
        runner = self.runner(emergencySpells=[2565], capturePoint=dict(x=-60., y=0., z=0.))
        self.assertEqual(self.tick(runner)['phase'], 'emergency_defense')
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '97')

    def test_a_nearly_dead_carrier_presses_emergency_then_keeps_walking_home(self):
        # Khadgar's review of PR 733 point 1: the carrier's emergency spell goes
        # out first with phase emergency_defense, and the carrier does not stop
        # walking home on the next tick -- the press does not derail the run.
        self.rpc.players['97'].update(health=300)   # 30%: below emergencyBelow
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.spells['2565'] = dict(known=True, ready=True, maxRange=40.)
        runner = self.runner(emergencySpells=[2565], capturePoint=dict(x=500., y=0., z=0.))
        # Below the emergency line: the self-defense press goes out, on the run.
        self.assertEqual(self.tick(runner)['phase'], 'emergency_defense')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (2565, '97'))
        # The press spends the emergency spell (now on cooldown), so the next
        # tick the carrier walks home instead of standing or fighting.
        self.rpc.spells['2565'] = dict(known=True, ready=False, maxRange=40.)
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')

    def test_a_healer_keeps_our_flag_carrier_up_before_close_and_chase(self):
        # reviews/724.txt point 1: the carrier heal runs ahead of the close and
        # chase rules -- a body that can heal does not spend the GCD on a panic
        # spell while our carrier runs at 80%.
        self.rpc.players['98'] = body(98, x=10., health=800)  # our carrier at 80%
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=5.)}           # an enemy inside close range
        self.rpc.spells['853'] = dict(known=True, ready=True, maxRange=30.)
        runner = self.runner(closeSpells=[853])
        # The heal goes to the carrier, not the close-range enemy.
        self.assertEqual(self.tick(runner)['phase'], 'healing_flag_carrier')
        cast = self.rpc.did('cast_spell')[0]
        self.assertEqual((cast['spellId'], cast['targets']['objectGuid']), (2050, '98'))
        # The carrier recovers: the close-range enemy is now the panic target.
        self.rpc.players['98']['health'] = 1000
        self.assertEqual(self.tick(runner)['phase'], 'close_defense')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 853)
        # Out of healing range the carrier heal does not hold the close spell.
        self.rpc.players['98']['health'] = 800
        self.rpc.players['98']['x'] = 50.
        self.assertEqual(self.tick(runner)['phase'], 'close_defense')

    def test_an_attacker_in_combat_closes_on_a_visible_enemy_instead_of_waiting(self):
        # Grommash match 17: 28% of living time was in_combat_nothing_in_reach --
        # bodies in combat with a visible enemy they could not reach just stood.
        # An attacker in combat with a visible enemy within aggressionYards (40)
        # closes on it instead.
        self.rpc.players['97']['inCombat'] = True
        self.rpc.hostile = {'201': body(201, x=35.)}  # beyond the 30-yard spell
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'closing_on_enemy')
        # Beyond aggressionYards it still does not stand (PR 732): it goes on.
        self.rpc.hostile = {'201': body(201, x=45.)}
        self.assertNotEqual(self.tick(runner)['phase'], 'in_combat_nothing_in_reach')

    def test_a_melee_body_in_combat_closes_on_an_enemy_beyond_its_chase_yards(self):
        # The live meleeChaseYards=10 kept melee bodies waiting on an enemy at
        # 15 yards; the aggression close now walks them in instead.
        self.rpc.players['97']['inCombat'] = True
        self.rpc.hostile = {'201': body(201, x=15.)}
        runner = self.runner(melee=True, meleeChaseYards=10)
        self.assertEqual(self.tick(runner)['phase'], 'closing_on_enemy')

    def test_a_long_walk_renews_its_lease_in_place_instead_of_stopping(self):
        # Releasing the lease every 20 s stopped the body; on a loaded machine
        # each stop cost 10+ s. The walk renews the same token instead.
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=150., y=0., z=0.)]
        self.rpc.short_walk = True                           # each leg moves 5 yd: the walk is still going
        runner = self.runner()
        self.tick(runner); self.tick(runner)                 # lease, then the first leg
        token = self.rpc.did('acquire_interaction')[0].get('token')
        self.assertIsNone(token)
        first = self.rpc.did('travel_to')[0]['token']
        self.assertEqual(self.tick(runner, seconds=25)['phase'], 'renewing_movement')
        renew = self.rpc.did('acquire_interaction')[-1]
        self.assertEqual(renew.get('token'), first)
        self.assertEqual(self.rpc.did('release_interaction'), [])
        self.tick(runner)
        self.assertEqual(self.rpc.did('travel_to')[-1]['token'], first)

    def test_an_attacker_in_combat_takes_the_enemy_flag_before_the_enemy_beside_it(self):
        # Grommash 14 Dec: with the aggression close first, attackers fought the
        # defender patrolling the flag room instead of pressing the flag beside
        # them (37 flag presses before it went live, 4 after). The enemy flag
        # seen within flagFirstYards (40) now comes before casting at or
        # closing on an enemy.
        self.rpc.players['97']['inCombat'] = True
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=2., y=0., z=0.)]
        runner = self.runner()
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertNotIn('closing_on_enemy', phases)
        self.assertEqual(self.rpc.did('use_game_object')[0]['objectGuid'], FLAG)
        # A flag farther than flagFirstYards holds nothing: the enemy is fought.
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=60., y=0., z=0.)]
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')

    # --- Grommash's peel brief (14 Dec): peel for our carrier, then the enemy healer ---
    def test_an_enemy_attacking_our_carrier_peels_before_the_enemy_carrier_and_a_closer_enemy(self):
        # Maiev's guide: peel for your own flag carrier before chasing theirs.
        # An enemy focused on our carrier and near it is the top target -- ahead
        # of the enemy flag carrier and ahead of a closer ordinary enemy.
        self.rpc.players['98'] = body(98, x=10.)  # our flag carrier
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {
            '201': body(201, x=15., selectedTargetGuid='98'),  # focused on our carrier, 5 yd from it
            '202': body(202, x=20.),                           # the enemy flag carrier
            '203': body(203, x=5.),                            # a closer, ordinary enemy
        }
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '201')

    def test_a_far_peel_does_not_pull_bodies_off_the_enemy_carrier(self):
        # Peel is local: our carrier is attacked 120 yd away, the enemy carrier is
        # 60 yd from us (out of casting range, so movement decides). A hunter keeps
        # on the enemy carrier; so does an attacker, because it is not near our
        # carrier either.
        for role in ('hunter', 'attacker'):
            with self.subTest(role=role):
                self.setUp()
                self.rpc.players['98'] = body(98, x=-120.)  # our flag carrier, far away
                self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                                  dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
                self.rpc.hostile = {
                    '201': body(201, x=60.),                               # the enemy flag carrier
                    '202': body(202, x=-115., selectedTargetGuid='98'),    # attacking our carrier, far away
                }
                runner = self.runner(role=role)
                for _ in range(3): self.tick(runner)
                casts = self.rpc.did('cast_spell')
                moves = self.rpc.did('travel_to')
                self.assertTrue(casts or moves, role)
                if casts: self.assertEqual(casts[0]['targets']['objectGuid'], '201', role)
                for m in moves: self.assertGreater(m.get('x', 0.), 0., '%s walked toward the far peel' % role)

    def test_a_hunter_near_our_attacked_carrier_still_hunts_the_enemy_carrier(self):
        # Hunters never peel, even right next to our carrier.
        self.rpc.players['98'] = body(98, x=5.)  # our flag carrier, next to us
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {
            '201': body(201, x=20.),                            # the enemy flag carrier
            '202': body(202, x=8., selectedTargetGuid='98'),    # attacking our carrier, closer
        }
        runner = self.runner(role='hunter')
        self.tick(runner)
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '201')

    def test_an_enemy_healer_is_attacked_before_a_closer_non_healer(self):
        # With no threat to our carrier, an enemy healer (classId in
        # healerClasses) ranks above the other enemies: the priest goes down
        # before a closer, weaker enemy warrior.
        self.rpc.players['98'] = body(98, x=10.)  # our carrier, untargeted
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile = {
            '201': body(201, x=20., classId=5, classKnown=True),             # enemy priest
            '202': body(202, x=5., classId=1, classKnown=True, health=300),  # closer, weaker warrior
        }
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '201')

    # --- Grommash's shared-healing brief (15 Dec): carrier weight, PvP offense_hold, projection ---
    def test_the_flag_carrier_is_healed_before_an_equal_need_non_carrier(self):
        # The carrier's patient weight ranks it above a non-carrier at equal
        # priority, even though the non-carrier is the more injured of the two.
        # This is the generic weight hook -- no PvP name lives in healing.lua.
        self.rpc.players['98'] = body(98, x=10., health=850)  # our carrier at 85%
        self.rpc.players['99'] = body(99, x=12., health=550)  # a non-carrier at 55%, the more injured
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23333)])]
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'healing_flag_carrier')
        self.assertEqual(self.rpc.did('cast_spell')[0]['targets']['objectGuid'], '98')

    def test_a_priest_keeps_attacking_with_an_ally_at_seventy_percent_under_the_pvp_offense_hold(self):
        # The PvP offense_hold is ~60%, not the dungeon 85%. An ally at 70% --
        # within heal range but above the 60% hold threshold -- does not hold the
        # priest's damage; under the dungeon 85% threshold this ally would hold
        # every damage press and the priest would never attack.
        self.rpc.players['99'] = body(99, x=10., health=700)  # ally at 70%, within heal range
        self.rpc.hostile = {'201': body(201, x=20.)}           # enemy within the 30-yard offense spell
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 133)

    def test_projection_heals_a_dropping_ally_before_a_steadier_more_injured_one(self):
        # 768's projection: an ally losing health fast has its projected health
        # fall under the heal threshold, so it is healed even though the steadier
        # ally is currently the more injured. 98 starts above 99 and takes heavy
        # damage; the steady 65% ally stays above the 60% ordinary threshold.
        self.rpc.players['98'] = body(98, x=10., health=800)  # 80%, about to take heavy damage
        self.rpc.players['99'] = body(99, x=12., health=650)  # 65%, stable, above the threshold
        runner = self.runner()
        self.tick(runner)                       # baseline; neither ally is under 60% yet
        self.rpc.players['98']['health'] = 700  # 98 is now taking heavy damage (dropping)
        self.assertEqual(self.tick(runner)['phase'], 'healing_ally')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['targets']['objectGuid'], '98')

    def test_a_healer_does_not_hold_damage_for_an_ally_out_of_heal_range(self):
        # Grommash review 800-A: offense_hold only counts patients this body can
        # heal now. An ally at 40% -- below the 60% hold threshold -- but 100
        # yards away is out of heal range, so holding damage buys nothing and the
        # healer attacks. This fails on the pre-fix head 91ef75b6, where the hold
        # scanned every patient across the whole battleground view.
        self.rpc.players['99'] = body(99, x=100., health=400)  # ally at 40%, 100 yd away
        self.rpc.hostile = {'201': body(201, x=20.)}            # enemy within the 30-yard offense spell
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'attacking_enemy')
        self.assertEqual(self.rpc.did('cast_spell')[-1]['spellId'], 133)
    # --- Grommash's standoff brief (14 Dec): break the both-flags-out standoff ---
    def test_a_carrier_in_a_standoff_holds_near_home_and_does_not_capture(self):
        # Standoff (both flags out): our capture cannot count, so the carrier holds
        # near its capture point and stops travelling once it is there.
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]  # we carry the enemy flag
        self.rpc.world_states = {'2339': 2}  # our flag is carried too: a standoff
        runner = self.runner(ownFlagState=2339, capturePoint=dict(x=100., y=0., z=0.), captureTrigger=3647)
        phases = [self.tick(runner)['phase'] for _ in range(4)]
        self.assertIn('holding_in_standoff', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {100})
        before = len(self.rpc.did('travel_to'))
        for _ in range(3): self.tick(runner)
        self.assertEqual(len(self.rpc.did('travel_to')), before)  # holds: no travel once there
        self.assertEqual(self.rpc.did('press_area_trigger'), [])  # no capture while our flag is out

    def test_an_attacker_in_a_standoff_converges_on_the_enemy_carrier_over_a_closer_one(self):
        # Standoff: an attacker goes for the enemy carrier even with a closer enemy
        # in combat range -- the convergence comes before the aggression close.
        self.rpc.players['98'] = body(98, x=10.)  # an ally carries the enemy flag
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=60.), '202': body(202, x=35.)}  # 202 is the closer enemy
        self.rpc.players['97']['inCombat'] = True
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(ownFlagState=2339)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('converging_on_enemy_carrier', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {60})

    def test_an_escort_in_a_standoff_converges_on_the_enemy_carrier(self):
        # Standoff: an escort leaves our carrier to converge on the enemy carrier
        # (peel would still come first if our carrier were under attack).
        self.rpc.players['98'] = body(98, x=10.)  # our carrier
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=60.)}  # the enemy carrier of our flag
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(role='escort', ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('converging_on_enemy_carrier', phases)
        self.assertEqual({round(p.get('x', 0.)) for p in self.rpc.did('travel_to')}, {60})

    def test_a_defender_in_a_standoff_stays_on_its_guard_point(self):
        # The defender keeps the flag room in a standoff; it does not converge on
        # the enemy carrier even though our flag is out.
        self.rpc.players['98'] = body(98, x=10.)  # our carrier
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=200.)}  # enemy carrier, far from the guard
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(role='defender', ownFlagState=2339, guardPoint=dict(x=0., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertNotIn('converging_on_enemy_carrier', phases)
        self.assertIn('guarding_flag_room', phases)

    def test_with_only_one_flag_out_there_is_no_standoff_convergence(self):
        # Our flag is carried but no ally carries the enemy flag: not a standoff,
        # so the convergence does not fire (the attacker just chases as before).
        self.rpc.hostile = {'201': body(201, x=60.)}  # enemy carrier of our flag
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.world_states = {'2339': 2}
        runner = self.runner(ownFlagState=2339, enemyBase=dict(x=300., y=0., z=0.))
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertNotIn('converging_on_enemy_carrier', phases)
        self.assertNotIn('converging_enemy_base', phases)


if __name__ == '__main__':
    unittest.main()
