"""Battleground lifecycle through the real Lua bridge; every game RPC below is a fake."""
import copy
import importlib.machinery
import importlib.util
import json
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



# No combat method is allowed: casts, swings and approaches belong to the body's
# attached encounter session; this policy only sends it encounter commands.
MATCH_ALLOW = ALLOW + ['buddy-actions.encounter_observation', 'buddy-world.snapshot',
                       'buddy-actions.use_game_object', 'buddy-actions.press_area_trigger', 'buddy-actions.release_spirit',
                       'buddy-battleground.spirit_healer_queue', 'buddy-actions.acquire_interaction',
                       'buddy-actions.travel_to', 'buddy-actions.release_interaction', 'session.send_event']
FLAG, GUIDE = str(0xf110 << 48 | 179831 << 24 | 9), str(0xf130 << 48 | 13117 << 24 | 4)


def body(guid, x=0., health=1000, **more):
    return dict(guid=str(guid), present=True, alive=True, aliveKnown=True, healthKnown=True, health=health,
                maxHealth=1000, positionKnown=True, x=x, y=0., z=0., **more)


class MatchEndpoint(Endpoint):
    """Adds the fight a body observes. Presses change nothing unless a test changes it."""
    visit = '5'
    map_id = 489
    wave = None
    bg_session = None

    def state(self):
        out = super().state()
        if self.bg_session is not None:
            out['sessionId'] = self.bg_session
        if self.wave is not None:
            out['spiritHealer'] = dict(self.wave)
        return out

    def __init__(self):
        super().__init__()
        self.players, self.hostile, self.auras, self.recovery = {'97': body(97)}, {}, [], {}
        self.objects, self.creatures, self.fail = {}, [], ''
        self.spells = {'133': dict(known=True, ready=True, maxRange=30.), '2050': dict(known=True, ready=True, maxRange=40.)}
        self.set_slot('IN_PROGRESS')

    def call(self, method, params, timeout=5):
        if method == 'buddy-actions.encounter_observation':
            out = dict(sessionId=self.sid, selfGuid=self.guid, visitId=self.visit, mapId=self.map_id, players=copy.deepcopy(self.players),
                       spells=self.spells, support=dict(playerAuras=copy.deepcopy(self.auras)), recovery=dict(self.recovery))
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
        if self.reject and method == self.reject[0]:
            _, reason, *codes = self.reject
            status = codes[0] if codes else 'FailedPrecondition'
            self.reject = None
            module, alias = method.split('.')
            raise host.RPCRejected(method, self.url, len(self.calls), -32000,
                                   'rpc error: code = ' + status + ' desc = ' + reason,
                                   dict(module=module, method=alias, grpc_status=status))
        if method == self.fail: raise host.Error('rpc_error: FailedPrecondition')
        if method == 'buddy-actions.acquire_interaction':
            lease = dict(token=params.get('token') or 'lease-%d' % len(self.calls))
            if self.lease_state: lease['state'] = copy.deepcopy(self.lease_state)
            return lease
        if method == 'buddy-actions.travel_to':
            if self.refuse_walk: return dict(reason='exploration_navigation_unavailable')
            if self.short_walk:  # accepted, moved part of the way, and says nothing about why it returned
                self.players['97']['x'] += 5.
                return dict()
            self.players['97'].update(x=params.get('x', 0.), y=params.get('y', 0.), z=params.get('z', 0.))
            return dict(reason='exploration_within_distance')
        return dict(transportWritten=True)

    reject = None
    lease_state = None
    refuse_walk = False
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
                                         'support.playerAuras', 'recovery', 'healing']),
                        act=dict(method='buddy-actions.status', params={},
                                 select=['autoAttacking', 'autoAttackRequested', 'autoAttackTargetGuid', 'lastMeleeOperation']),
                        enemyFlagStand=world(gameObjectEntry=179831), enemyFlagDropped=world(gameObjectEntry=179786),
                        ownFlagDropped=world(gameObjectEntry=179785), spiritGuide=world(creatureEntry=13117)))
        store = host.Store(self.root/'state'); store.__enter__(); self.addCleanup(store.__exit__, None, None, None)
        return host.Runner(store, self.bridge, self.rpc, int(self.rpc.guid), self.rpc.sid, goal, self.source,
                           ROOT/'behaviors/task-stack.lua', rpc_timeout=5)

    def test_hands_the_flag_carrier_to_the_encounter_session_before_a_weaker_enemy(self):
        self.rpc.hostile = {'201': body(201, x=20., health=200), '202': body(202, x=25.), '203': body(203, x=90., health=10)}
        self.rpc.auras = [dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['202'])
        command = self.events()[0]
        self.assertEqual((command['task'], command['force']), ('engage', True))
        # The session keeps fighting it: the same engage is not re-sent each tick.
        self.tick(runner); self.tick(runner)
        self.assertEqual(self.engaged(), ['202'])
        self.tick(runner, seconds=60)
        self.assertEqual(self.engaged(), ['202'])
        del self.rpc.hostile['202']
        self.tick(runner)
        self.assertEqual(self.engaged()[-1], '201')
        # Nobody within reach: the hand-off is retired, then the body walks on.
        self.rpc.hostile = {}
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.events()[-1], dict(task='engage', enabled=False))

    def events(self):
        return [p['value'] for m, p in self.rpc.calls if m == 'session.send_event']

    def engaged(self):
        return [e['targetGuid'] for e in self.events() if e.get('task') == 'engage' and e.get('enabled') is not False]

    def hate(self, runner):
        return runner.data['memory']['stack'][-1]['data'].get('hate')

    def death(self, runner, killer, epoch=None, repeat=False):
        r = self.rpc.recovery
        r.update(deathEpoch=str(epoch or int(r.get('deathEpoch', 0)) + 1), ghostObserved=True)
        if killer is None: r.pop('deathOverkillSourceGuid', None)
        else: r['deathOverkillSourceGuid'] = str(killer)
        self.rpc.players['97'].update(alive=False, health=0)
        self.tick(runner)
        if repeat: self.tick(runner)
        self.rpc.players['97'].update(alive=True, health=1000)
        r['ghostObserved'] = False
        self.tick(runner)

    def grudge(self, count=3, **params):
        self.rpc.recovery = dict(combatVisitId=self.rpc.visit)
        runner = self.runner(**params)
        self.tick(runner)
        for _ in range(count): self.death(runner, 201)
        return runner

    def contact(self, size=5):
        self.rpc.players.update({str(i): body(i, x=20.) for i in range(100, 100+size-1)})
        self.rpc.hostile = {str(i): body(i, x=60.) for i in range(201, 201+size)}
        self.rpc.hostile['201'].update(x=7., mapKnown=True, mapId=489, positionAgeKnown=True)
        self.rpc.hostile['202'].update(x=6., health=100, classId=5)

    def reload_runner(self, runner):
        return host.Runner(runner.store, self.bridge, self.rpc, int(self.rpc.guid), self.rpc.sid,
                           runner.goal, self.source, ROOT/'behaviors/task-stack.lua', rpc_timeout=5)

    def test_hate_two_deaths_even_with_duplicate_observations_keep_the_normal_choice(self):
        runner = self.grudge(1)
        self.death(runner, 201, repeat=True)
        runner = self.reload_runner(runner)
        self.contact()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['202'])
        self.assertEqual(self.hate(runner)['streak'], 2)
        self.assertNotIn('draw', self.hate(runner))

    def test_hate_5v5_three_deaths_one_draw_then_the_shared_fight_returns_to_the_healer(self):
        runner = self.grudge()
        self.contact(5)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        draw = self.hate(runner)['draw']
        self.assertEqual((draw['roll'], draw['percent']), (3, 70))
        runner = self.reload_runner(runner)
        for _ in range(3): self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.tick(runner, seconds=60)
        self.assertEqual(self.hate(runner)['draw'], draw)
        self.assertEqual(self.hate(runner)['state'], 'handback')
        self.assertEqual(self.engaged(), ['201', '202'])
        self.assertFalse([m for m, _ in self.rpc.calls if m.split('.')[-1] in self.COMBAT])

    def test_hate_10v10_an_urgent_draw_can_briefly_override_a_better_carrier_target(self):
        runner = self.grudge(role='hunter')
        self.contact(10)
        self.rpc.auras = [dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        self.assertEqual(self.hate(runner)['draw']['percent'], 15)
        self.assertEqual(self.tick(runner, seconds=4)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201', '202'])

    def check_world_flag_draw(self, role, own, enemy, percent):
        runner = self.grudge(role=role, ownFlagState=2339, enemyFlagState=2338)
        self.tick(runner, seconds=2)  # same first-contact roll between the two thresholds
        self.contact()
        self.rpc.world_states = {'2339': own, '2338': enemy}  # no local aura or flag object
        self.tick(runner)
        draw = self.hate(runner)['draw']
        self.assertEqual((draw['roll'], draw['percent']), (45, percent))
        self.assertEqual(self.engaged(), ['201' if percent == 70 else '202'])
        self.rpc.world_states = {'2339': 1, '2338': 2 if percent == 70 else 1}
        runner = self.reload_runner(runner)
        self.tick(runner)
        self.assertEqual(self.hate(runner)['draw'], draw)
        self.death(runner, 201)
        self.assertEqual(self.hate(runner)['state'], 'spent')
        self.assertEqual(self.hate(runner)['draw'], draw)

    def test_hate_both_flags_home_uses_ordinary_odds(self):
        self.check_world_flag_draw('attacker', 1, 1, 70)

    def test_hate_escort_sees_remote_friendly_carrier_through_world_states(self):
        self.check_world_flag_draw('escort', 1, 2, 15)

    def test_hate_our_flag_dropped_outside_object_view_is_urgent(self):
        self.check_world_flag_draw('attacker', 3, 1, 15)

    def test_hate_enemy_flag_dropped_outside_object_view_is_urgent(self):
        self.check_world_flag_draw('escort', 1, 3, 15)

    def test_hate_our_flag_carried_outside_aura_view_is_urgent(self):
        self.check_world_flag_draw('attacker', 2, 1, 15)

    def test_hate_hands_back_to_the_new_flag_run_in_combat(self):
        runner = self.grudge(capturePoint=dict(x=-60., y=0., z=0.), captureTrigger=3647)
        self.contact()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        # While the grudge is active we become the carrier. The old healer
        # target and the nemesis are still alive, neither is attacking us.
        self.rpc.players['97'].update(combatKnown=True, inCombat=True)
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        self.assertEqual(self.tick(runner, seconds=4)['phase'], 'ending_engagement')
        self.assertEqual([self.tick(runner)['phase'] for _ in range(4)], [
            'carrying_flag_home', 'carrying_flag_home', 'releasing_movement_for_capture', 'capturing_flag'])
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(self.events()[1:], [dict(task='engage', enabled=False)])
        travel, = self.rpc.did('travel_to')
        self.assertEqual((travel['x'], travel['moveInCombat']), (-60., True))
        self.assertEqual([p['triggerId'] for p in self.rpc.did('press_area_trigger')], [3647])
        self.assertFalse(runner.data['pending'])

    def test_hate_old_visit_must_not_cancel_combat_in_the_new_visit(self):
        runner = self.grudge()
        self.contact()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        self.rpc.visit = '6'
        self.rpc.recovery.update(combatVisitId='6', personalKillRevision='1', personalKillTargetGuid='201')
        self.rpc.hostile.clear()
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=2., y=0., z=0.)]
        self.assertEqual(self.tick(runner)['phase'], 'taking_enemy_flag')
        self.assertEqual([p['objectGuid'] for p in self.rpc.did('use_game_object')], [FLAG])
        self.assertEqual(self.hate(runner)['streak'], 0)
        self.assertEqual(len(self.events()), 1)  # no unscoped cancel in the new visit

    def test_hate_decline_survives_urgency_change_reload_and_another_death(self):
        runner = self.grudge()
        self.tick(runner)  # the following first contact produces a different roll
        self.contact()
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=1., y=0., z=0.)]
        self.assertEqual(self.tick(runner)['phase'], 'taking_enemy_flag')
        self.assertEqual(len(self.rpc.did('use_game_object')), 1)
        draw = self.hate(runner)['draw']
        self.assertEqual((draw['roll'], draw['percent']), (74, 15))
        self.rpc.objects.clear()
        runner = self.reload_runner(runner)
        for _ in range(5): self.tick(runner)
        self.assertEqual(self.hate(runner)['state'], 'declined')
        self.assertEqual(self.hate(runner)['draw'], draw)
        self.death(runner, 201)
        self.assertEqual(self.hate(runner)['state'], 'spent')
        self.assertNotIn('201', self.engaged())

    def test_hate_no_target_walks_release_preserves_draw_and_lost_target_gets_no_chase(self):
        runner = self.grudge(hatePercent=100)
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        self.rpc.short_walk = True
        self.tick(runner)
        self.tick(runner)
        self.assertEqual(self.rpc.players['97']['x'], 5.)
        self.contact()
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        draw = self.hate(runner)['draw']
        runner = self.reload_runner(runner)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        self.assertEqual(self.hate(runner)['draw'], draw)
        self.rpc.hostile['201']['x'] = 42.  # inside a normal fight's extra chase leash
        self.rpc.hostile.pop('202')
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.hate(runner)['state'], 'lost_sight')
        self.assertEqual(self.tick(runner)['phase'], 'taking_enemy_flag')
        self.tick(runner)
        self.assertEqual([p['x'] for p in self.rpc.did('travel_to')], [70., 70.])
        self.assertEqual(self.engaged(), ['201'])

    def test_hate_only_a_fresh_personal_kill_clears_the_streak(self):
        runner = self.grudge(0)
        self.rpc.recovery.update(personalKillRevision='1', personalKillTargetGuid='201')
        self.tick(runner)
        for _ in range(3): self.death(runner, 201)
        self.contact()
        self.rpc.recovery.update(personalKillRevision='2', personalKillTargetGuid='299')
        self.tick(runner)
        self.assertEqual(self.hate(runner)['streak'], 3)
        self.rpc.recovery.update(personalKillRevision='3', personalKillTargetGuid='201')
        self.rpc.hostile['201'].update(alive=False, health=0)
        self.tick(runner)
        self.assertEqual(self.hate(runner)['state'], 'avenged')
        self.rpc.hostile['201'].update(alive=True, health=800)
        self.tick(runner)
        self.assertEqual(self.hate(runner)['streak'], 0)
        self.assertEqual(self.engaged()[-1], '202')

    def test_exit_between_engage_decision_and_reservation(self):
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.revision = 40
        self.rpc.board = dict(known=True, ended=True, observedRevision='40')
        runner = self.runner()
        request = runner.request

        def interrupt(action, **kwargs):
            if action['method'] == 'session.send_event':
                raise host.Error('task_stopped_or_deadline')
            return request(action, **kwargs)

        with patch.object(runner, 'request', side_effect=interrupt):
            with self.assertRaisesRegex(host.Error, 'task_stopped_or_deadline'):
                runner.tick()
        runner = self.reload_runner(runner)
        waiting = runner.data['memory']['stack'][-1]['waiting']
        saved_event = runner.data['memory']['stack'][-1]['data']['engaged']['id']
        self.assertEqual(waiting['method'], 'session.send_event')
        self.assertFalse(runner.data['attempts'])
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_call_result')
        self.rpc.set_slot(None)
        self.rpc.board['observedRevision'] = '41'
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_call_result')  # Same visit.
        self.rpc.visit, self.rpc.map_id = '6', 1
        self.rpc.board['observedRevision'] = '40'
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_call_result')  # Stale board.
        self.rpc.board['observedRevision'] = '41'
        self.rpc.bg_session = 'another-session'
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_call_result')
        self.rpc.bg_session = None
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        frame = runner.data['memory']['stack'][-1]
        self.assertEqual(frame['data']['matches'], 1)
        self.assertEqual(frame['data']['retiredEngagement']['id'], waiting['id'])
        self.assertNotEqual(frame['waiting']['id'], waiting['id'])
        self.assertEqual([row['method'] for row in runner.data['attempts']], ['buddy-battleground.queue_join'])
        self.assertFalse(self.events())
        # The last completed scoreboard can remain visible through entry.
        self.rpc.set_slot('IN_PROGRESS')
        self.rpc.visit, self.rpc.map_id = '7', 489
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.rpc.presses('leave'), [])
        current = runner.data['memory']['stack'][-1]['data']
        self.assertEqual((current['leftBoard'], current['matches']), ('41', 1))
        self.assertEqual(len(self.events()), 1)
        self.assertNotEqual(self.events()[0]['id'], saved_event)
        self.rpc.board['observedRevision'] = str(self.rpc.revision)
        self.assertEqual(self.tick(runner)['phase'], 'leaving_finished_match')
        self.assertEqual(len(self.rpc.presses('leave')), 1)

    def test_ended_match_keeps_reserved_event_in_the_pending_resolution_path(self):
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.rpc.fail = 'session.send_event'
        runner = self.runner()
        self.tick(runner)
        pending, = runner.data['pending']
        self.rpc.set_slot(None)
        self.rpc.board = dict(known=True, ended=True, observedRevision=str(self.rpc.revision))
        self.rpc.visit, self.rpc.map_id = '6', 1
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        old, = runner.data['attempts']
        self.assertEqual(old['id'], pending['id'])
        self.assertEqual(old['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.assertNotIn('retiredEngagement', runner.data['memory']['stack'][-1]['data'])
        self.assertEqual(len(self.events()), 1)

    def test_hate_unknown_engage_is_not_replayed_or_confused_with_handback(self):
        runner = self.grudge()
        self.contact()
        self.rpc.fail = 'session.send_event'
        self.tick(runner)
        pending, = runner.data['pending']
        self.rpc.fail = ''
        runner = self.reload_runner(runner)
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        for _ in range(3): self.tick(runner)
        old, new = runner.data['attempts']
        self.assertEqual(old['id'], pending['id'])
        self.assertEqual(old['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.assertNotEqual(new['id'], old['id'])
        self.assertEqual(self.engaged(), ['201', '202'])

    def test_hate_interleaved_unattributed_skipped_stale_and_other_visit_deaths(self):
        runner = self.grudge(2)
        self.death(runner, 202)
        self.assertEqual((self.hate(runner)['killer'], self.hate(runner)['streak']), ('202', 1))
        self.death(runner, None)
        self.assertEqual(self.hate(runner)['streak'], 0)
        self.death(runner, 201)
        self.death(runner, 201, epoch=7)
        self.assertEqual(self.hate(runner)['streak'], 1)
        self.death(runner, 201, epoch=6)
        self.assertEqual(self.hate(runner)['streak'], 0)
        self.death(runner, 201, epoch=8)
        self.rpc.visit = '6'
        self.death(runner, 201)
        self.assertIsNone(self.hate(runner))
        self.rpc.recovery['combatVisitId'] = '6'
        self.tick(runner)
        self.assertEqual(self.hate(runner)['streak'], 0)

    def test_hate_requires_a_live_verified_nearby_opponent(self):
        runner = self.grudge(hatePercent=100)
        self.contact()
        enemy = self.rpc.hostile['201']
        for invalid in (dict(health=0, alive=False), dict(present=False), dict(positionKnown=False),
                        dict(x=20.), dict(positionInferred=True), dict(positionAgeMs='4500'),
                        dict(mapId=0), dict(guid='202'), dict(healthKnown=False)):
            self.rpc.hostile['201'] = dict(enemy, **invalid)
            self.tick(runner)
            self.assertNotIn('draw', self.hate(runner))
        self.assertEqual(self.engaged(), ['202'])

    def test_hate_mutual_kills_and_skipped_credits_are_consumed_together(self):
        runner = self.grudge(2)
        # Both receipts arrived between polls. A later projectile may have
        # avenged this death, even when our previous killer was someone else.
        for killer, credit, revision in [(201, 201, 1), (202, 202, 2), (201, 299, 4)]:
            self.rpc.recovery.update(personalKillRevision=str(revision), personalKillTargetGuid=str(credit))
            self.death(runner, killer, repeat=True)
            runner = self.reload_runner(runner)
            self.tick(runner)
            self.assertEqual(self.hate(runner)['streak'], 0)
            self.assertEqual(self.hate(runner)['kills'], revision)
            self.assertNotIn('killer', self.hate(runner))
            self.death(runner, 201)
            self.assertEqual(self.hate(runner)['streak'], 1)

    def test_hate_missing_self_pose_cannot_draw_or_reopen_the_opportunity(self):
        runner = self.grudge(hatePercent=100)
        self.contact()
        me = self.rpc.players['97']
        me['positionKnown'] = False
        self.tick(runner)
        self.assertNotIn('draw', self.hate(runner))
        self.assertFalse(self.events())
        me['positionKnown'] = True
        self.assertEqual(self.tick(runner)['phase'], 'fighting_nemesis')
        draw = self.hate(runner)['draw']
        runner = self.reload_runner(runner)
        me['positionKnown'] = False
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        me['positionKnown'] = True
        runner = self.reload_runner(runner)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.hate(runner)['draw'], draw)
        self.assertEqual(self.engaged(), ['201', '202'])

    def test_hate_immediate_defense_uses_lower_odds_and_can_be_tuned_off(self):
        runner = self.grudge(hateUrgentPercent=0)
        self.contact()
        self.rpc.hostile['202'].update(x=2., selectedTargetGuid='97')
        self.tick(runner)
        self.assertEqual(self.hate(runner)['draw']['percent'], 0)
        self.assertEqual(self.engaged(), ['202'])

    def test_hate_disabled_leaves_ordinary_targets_and_no_meter(self):
        runner = self.grudge(hateEnabled=False)
        self.contact()
        self.tick(runner)
        self.assertIsNone(self.hate(runner))
        self.assertEqual(self.engaged(), ['202'])

    COMBAT = ('cast_spell', 'cast_heal', 'melee', 'approach_target', 'break_control', 'use_item')

    def test_combat_is_handed_to_the_encounter_session_and_never_pressed_here(self):
        # A healer next to a hurt ally, an enemy carrier in reach, a feared body:
        # the battleground only sends encounter commands. Every heal, damage
        # press, swing, approach and control break is the session's.
        self.rpc.players['98'] = body(98, x=5., health=200)
        self.rpc.hostile = {'201': body(201, x=10., selectedTargetGuid='98')}
        self.rpc.spells['7744'] = dict(known=True, ready=True, available=True, metadataKnown=True, familyId=7744)
        runner = self.runner()
        for _ in range(4): self.tick(runner)
        self.rpc.players['97'].update(unitFlags=0x800000, unitFlagsKnown=True, positionKnown=False)
        for _ in range(3): self.tick(runner)
        self.assertEqual(self.engaged()[0], '201')
        self.assertEqual([m for m, _ in self.rpc.calls if m.split('.')[-1] in self.COMBAT], [])

    # Khadgar, 16 Dec: 27 min of 5v5 with no deaths and 563-853 damage per
    # player. An engage every 10 s restarted the session's pull, and an enemy
    # past engageYards ended the fight: lease, walk, unlease, engage again.
    def test_an_engaged_enemy_is_fought_until_it_dies_or_leaves_the_leash(self):
        self.rpc.hostile = {'201': body(201, x=20.)}
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        # It backs off past engageYards (30) but stays inside leashYards (45).
        self.rpc.hostile['201']['x'] = 40.
        phases = [self.tick(runner, seconds=4)['phase'] for _ in range(3)]
        self.assertEqual(set(phases), {'fighting_enemy'})
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(self.rpc.did('acquire_interaction'), [])
        # Back within reach, a closer, ordinary enemy does not take it over.
        # (Beyond reach it would: an enemy in reach beats one held 40 yd off.)
        self.rpc.hostile['201']['x'] = 25.
        self.rpc.hostile['202'] = body(202, x=5.)
        self.tick(runner)
        self.assertEqual(self.engaged(), ['201'])
        # It dies: the next enemy is engaged.
        self.rpc.hostile['201'].update(alive=False, health=0)
        self.tick(runner)
        self.assertEqual(self.engaged(), ['201', '202'])
        # It runs out of the leash: the fight ends.
        del self.rpc.hostile['201']
        self.rpc.hostile['202']['x'] = 50.
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')

    # Gazlowe, review of 960: a held enemy beyond engageYards must not pin a
    # body away from the objectives.
    def held_at_40(self, **params):
        self.rpc.hostile = {'201': body(201, x=20.)}
        runner = self.runner(**params)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.rpc.hostile['201']['x'] = 40.
        return runner

    def test_a_held_enemy_beyond_reach_yields_to_a_peel_on_our_carrier(self):
        runner = self.held_at_40()
        self.rpc.players['98'] = body(98, x=-30.)  # our flag carrier
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile['203'] = body(203, x=-34., selectedTargetGuid='98')
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('ending_engagement', phases)
        self.assertIn('closing_on_enemy', phases)

    def test_a_held_enemy_beyond_reach_yields_to_our_dropped_flag(self):
        runner = self.held_at_40()
        self.rpc.objects[179785] = [dict(guid=FLAG, present=True, positionKnown=True, x=-10., y=0., z=0.)]
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('ending_engagement', phases)
        self.assertIn('returning_own_flag', phases)

    def test_a_held_enemy_beyond_reach_yields_to_a_raid_while_our_flag_is_carried(self):
        runner = self.held_at_40(raider=True, ownFlagState=2339, enemyBase=dict(x=-300., y=0., z=0.))
        self.rpc.world_states = {'2339': 2}
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('ending_engagement', phases)
        self.assertIn('raiding_enemy_base', phases)

    def test_a_held_enemy_beyond_reach_is_let_go_after_leash_seconds(self):
        runner = self.held_at_40()
        phases = [self.tick(runner, seconds=5)['phase'] for _ in range(3)]
        self.assertEqual(set(phases), {'fighting_enemy'})
        phases = [self.tick(runner, seconds=5)['phase'] for _ in range(2)]
        self.assertIn('ending_engagement', phases)
        # Back within reach, it is a new fight.
        self.rpc.hostile['201']['x'] = 20.
        self.tick(runner); self.tick(runner)
        self.assertEqual(self.engaged(), ['201', '201'])

    def test_the_enemy_carrier_in_reach_takes_over_a_held_fight(self):
        self.rpc.hostile = {'201': body(201, x=10.)}
        runner = self.runner()
        self.tick(runner)
        self.rpc.hostile['202'] = body(202, x=25.)
        self.rpc.auras = [dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201', '202'])

    def test_the_engage_is_sent_again_only_for_a_new_visit_or_after_death(self):
        self.rpc.hostile = {'201': body(201, x=10.)}
        runner = self.runner()
        for _ in range(5): self.tick(runner, seconds=10)
        self.assertEqual(self.engaged(), ['201'])
        self.rpc.visit = '6'  # a relogged body: its session dropped the engage
        self.tick(runner)
        self.assertEqual(self.engaged(), ['201', '201'])
        self.rpc.players['97'].update(alive=False, health=0)
        self.rpc.recovery = dict(deathEpoch='3')
        self.tick(runner)
        self.rpc.players['97'].update(alive=True, health=1000)
        self.tick(runner)
        self.assertEqual(self.engaged(), ['201', '201', '201'])

    def test_a_held_movement_lease_is_handed_back_before_the_hand_off(self):
        # The lease blocks the session's casts and approach.
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=70., y=0., z=0.)]
        runner = self.runner()
        self.tick(runner)  # takes the lease for the walk to the flag
        self.assertTrue(self.rpc.did('acquire_interaction'))
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        self.assertEqual(self.engaged(), [])
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])

    def test_a_carrier_runs_from_what_it_can_outrun_and_fights_what_it_cannot(self):
        # Joel, 16 Dec: fight or run, whatever wins. Carrying the enemy flag:
        # an attacker 20 yd off is outrun, an enemy beside it that is not on it
        # is ignored, and one attacking it within carrierFightYards is fought.
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=-20., selectedTargetGuid='97'), '202': body(202, x=-4.)}
        runner = self.runner(capturePoint=dict(x=300., y=0., z=0.), captureTrigger=3647)
        phases = [self.tick(runner)['phase'] for _ in range(2)]
        self.assertIn('carrying_flag_home', phases)
        self.assertEqual(self.engaged(), [])
        self.rpc.players['97']['x'] = 0.  # the fake walk moved it; put it back beside them
        self.rpc.hostile['202']['selectedTargetGuid'] = '97'
        phases = [self.tick(runner)['phase'] for _ in range(2)]
        self.assertIn('carrier_fighting', phases)
        self.assertEqual(self.engaged(), ['202'])
        # The attacker gone, the carrier ends the hand-off and runs home again.
        del self.rpc.hostile['202']
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('ending_engagement', phases)
        self.assertIn('carrying_flag_home', phases)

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

    def ghost_at_guide(self):
        self.rpc.players['97'].update(alive=False, playerFlags=16, health=1)
        self.rpc.recovery = dict(deathEpoch='3', combatVisitId=self.rpc.visit)
        self.rpc.creatures = [dict(guid=GUIDE, present=True)]
        self.rpc.revision = 2**53
        self.rpc.wave = dict(known=True, guideGuid=GUIDE, nextResurrectMs=17500, ageMs='500',
                             observedRevision=str(self.rpc.revision))
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        return runner

    def observe_wave(self):
        self.rpc.revision += 1
        self.rpc.wave['observedRevision'] = str(self.rpc.revision)

    def test_foreign_guide_press_cannot_seed_another_sessions_countdown(self):
        self.rpc.bg_session = 'other-battleground'
        runner = self.ghost_at_guide()
        self.rpc.bg_session = None
        self.observe_wave()
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        calls = self.rpc.did('spirit_healer_queue')
        self.assertEqual([c['sessionId'] for c in calls], ['other-battleground', self.rpc.sid])
        self.assertNotEqual(calls[0]['operationId'], calls[1]['operationId'])
        self.observe_wave()
        self.assertEqual(self.tick(runner)['phase'], 'observing_spirit_guide_countdown')

    def test_guide_fallback_cannot_bridge_a_session_or_visit_mismatch(self):
        runner = self.ghost_at_guide()
        self.rpc.wave = None
        self.rpc.bg_session = 'other-battleground'
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.rpc.bg_session = None
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.rpc.recovery['combatVisitId'] = '6'
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.rpc.recovery['combatVisitId'] = self.rpc.visit
        self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_spirit_guide_resurrection')
        self.assertEqual(len({c['operationId'] for c in self.rpc.did('spirit_healer_queue')}), 5)

    def test_guide_countdown_requires_new_evidence_and_cannot_extend_itself(self):
        runner = self.ghost_at_guide()
        self.assertEqual(self.tick(runner)['phase'], 'waiting_for_spirit_guide_resurrection')
        self.observe_wave()
        self.assertEqual(self.tick(runner)['phase'], 'observing_spirit_guide_countdown')
        self.rpc.wave['ageMs'] = '15500'
        self.assertEqual(self.tick(runner, 15)['phase'], 'observing_spirit_guide_countdown')
        self.assertEqual(len(self.rpc.did('spirit_healer_queue')), 1)
        # Same sample, even if its reported age freezes at the previous tick.
        self.assertEqual(self.tick(runner, 2)['phase'], 'asking_spirit_guide')
        calls = self.rpc.did('spirit_healer_queue')
        self.assertEqual(len(calls), 2)
        self.assertNotEqual(calls[0]['operationId'], calls[1]['operationId'])

    def test_guide_wave_loss_or_expiry_reassesses_before_the_fallback_press(self):
        runner = self.ghost_at_guide()
        for change in (dict(known=False), dict(ageMs='17500'), dict(ageMs='499'),
                       dict(nextResurrectMs=0), dict(guideGuid=str(int(GUIDE)+1)), None):
            with self.subTest(change=change):
                self.rpc.wave = dict(known=True, guideGuid=GUIDE, nextResurrectMs=17500, ageMs='500')
                self.observe_wave()
                self.assertEqual(self.tick(runner)['phase'], 'observing_spirit_guide_countdown')
                self.rpc.wave = dict(self.rpc.wave, **change) if change else None
                self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        calls = self.rpc.did('spirit_healer_queue')
        self.assertEqual(len({c['operationId'] for c in calls}), 7)

    def test_guide_time_cannot_cross_death_visit_guide_or_resurrection(self):
        runner = self.ghost_at_guide()
        for change in ('death', 'visit', 'guide', 'alive'):
            self.observe_wave()
            self.assertEqual(self.tick(runner)['phase'], 'observing_spirit_guide_countdown')
            if change == 'death':
                self.rpc.recovery['deathEpoch'] = '4'
            elif change == 'visit':
                self.rpc.visit = self.rpc.recovery['combatVisitId'] = '6'
            elif change == 'guide':
                self.rpc.creatures[0]['guid'] = self.rpc.wave['guideGuid'] = str(int(GUIDE)+1)
            else:
                self.rpc.players['97'] = body(97)
                self.assertEqual(self.tick(runner)['phase'], 'in_match')
                break
            self.assertEqual(self.tick(runner)['phase'], 'asking_spirit_guide')
        self.assertEqual(len(self.rpc.did('spirit_healer_queue')), 4)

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

    RANGE_REJECTION = ('buddy-actions.travel_to', 'exploration destination must be within200yards', 'InvalidArgument')

    def test_out_of_range_walk_rejoins_the_recorded_route_from_the_movement_position(self):
        # Dec 17, two runners kept pressing waypoint 7 for over 70s. Reproduce
        # the refusal with a disagreement between the two position observations.
        wsg = json.loads((ROOT/'dev/data/wsg_points.json').read_text())
        route, stand = wsg['route'], wsg['flag']['alliance']['capturePoint']
        self.rpc.players['97'].update(route[5])
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, **stand)]
        runner = self.runner(route=route)
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.assertEqual(runner.data['last']['outcome'], 'rejected_before_write')
        self.rpc.lease_state = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid,
                                    position=dict(known=True, mapKnown=True, mapId=489, **route[0]))
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        for _ in range(18): self.tick(runner)
        walks = self.rpc.did('travel_to')
        expected = [route[6], *route[1:16], stand]
        self.assertEqual([tuple(round(p[k], 2) for k in 'xyz') for p in walks],
                         [tuple(r[k] for k in 'xyz') for r in expected])
        self.assertEqual({p['token'] for p in walks}, {walks[0]['token']})
        self.assertEqual([p['objectGuid'] for p in self.rpc.did('use_game_object')], [FLAG])
        self.assertFalse(runner.data['pending'])

    def travel_planner(self, origin, unavailable):
        # Actions checks range before planning and moves only on success.
        self.rpc.lease_state = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid,
                                    position=dict(known=True, mapKnown=True, mapId=489, **origin))
        call = self.rpc.call
        def travel(method, params, timeout=5):
            pos = self.rpc.lease_state['position']
            if method == 'buddy-actions.travel_to':
                if sum((params[k] - pos[k])**2 for k in 'xyz') > 200**2:
                    self.rpc.reject = self.RANGE_REJECTION
                else:
                    self.rpc.refuse_walk = unavailable(params)
            result = call(method, params, timeout)
            if method == 'buddy-actions.status':
                result['position'] = copy.deepcopy(pos)
            if method == 'buddy-actions.travel_to' and not self.rpc.refuse_walk:
                pos.update({k: params[k] for k in 'xyz'})
            return result
        return patch.object(self.rpc, 'call', travel)

    def test_range_recovery_skips_a_second_refused_route_leg(self):
        wsg = json.loads((ROOT/'dev/data/wsg_points.json').read_text())
        route, stand = wsg['route'], wsg['flag']['alliance']['capturePoint']
        self.rpc.players['97'].update(route[5])
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, **stand)]
        runner = self.runner(route=route)
        with self.travel_planner(route[0], lambda p: abs(p['x'] - route[1]['x']) < .1):
            for _ in range(24):
                self.tick(runner, seconds=2)
                if self.rpc.did('use_game_object'): break
        walks = [round(r['x'], 2) for r in self.rpc.did('travel_to')]
        self.assertEqual(walks[:3], [route[i]['x'] for i in (6, 1, 2)])
        self.assertEqual([p['objectGuid'] for p in self.rpc.did('use_game_object')], [FLAG])

    def test_range_recovery_replans_after_transient_forward_refusals(self):
        wsg = json.loads((ROOT/'dev/data/wsg_points.json').read_text())
        route, stand = wsg['route'], wsg['flag']['alliance']['capturePoint']
        self.rpc.players['97'].update(route[10])
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, **stand)]
        runner = self.runner(route=route)
        start, phases, used_at = self.clock, [], None
        def unavailable(p):
            return p['x'] > route[5]['x'] and self.clock - start < 22
        with self.travel_planner(route[5], unavailable):
            for _ in range(70):
                phases.append(self.tick(runner, seconds=2)['phase'])
                if used_at is None and self.rpc.did('use_game_object'):
                    used_at = self.clock - start
                    self.rpc.objects.clear()
        walks = self.rpc.did('travel_to')
        self.assertEqual([round(r['x'], 2) for r in walks[:5]], [route[i]['x'] for i in (11, 6, 7, 8, 9)])
        self.assertIn('replanning_out_of_range_walk', phases)
        self.assertIsNotNone(used_at, f"No flag use after {phases.count('checking_route_position')} position checks")
        self.assertLessEqual(used_at, 60)
        self.assertNotEqual(walks[4]['token'], walks[5]['token'])
        self.assertEqual([p['objectGuid'] for p in self.rpc.did('use_game_object')], [FLAG])
        self.assertFalse(runner.data['pending'])

    def test_range_recovery_reconsiders_only_planner_refusals_and_yields_to_combat(self):
        # A stale position still puts the hard-refused 40 yd leg in reach.
        route = [dict(x=x, y=0., z=0.) for x in (0., 40., 80.)]
        runner = self.runner(route=route, enemyBase=route[-1])
        self.tick(runner, seconds=2)
        self.rpc.reject = self.RANGE_REJECTION
        self.rpc.refuse_walk = True
        for _ in range(9): self.tick(runner, seconds=2)
        self.assertEqual([p['x'] for p in self.rpc.did('travel_to')], [40., 80., 80.])
        self.assertEqual(len(self.rpc.did('release_interaction')), 2)
        # On the very tick another planning pass is due, the session takes over.
        self.rpc.hostile = {'201': body(201, x=2., selectedTargetGuid='97')}
        self.assertEqual(self.tick(runner, seconds=2)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 3)

    def test_repeated_range_refusals_try_distinct_steps_toward_the_flag(self):
        route = [dict(x=x, y=0., z=0.) for x in (0., 40., 80., 120., 160., 200., 240.)]
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        runner = self.runner(route=route, capturePoint=route[-1], captureTrigger=3647)
        self.tick(runner)
        # A position from another map must never steer this walk.
        self.rpc.lease_state = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid,
                                    position=dict(known=True, mapKnown=True, mapId=0, **route[4]))
        for _ in range(2):
            self.rpc.reject = self.RANGE_REJECTION
            self.tick(runner)
            self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')
        self.assertEqual([p['x'] for p in self.rpc.did('travel_to')], [40., 80., 120.])
        self.assertEqual(self.rpc.players['97']['x'], 120.)
        self.assertFalse(self.rpc.did('press_area_trigger'))

    def test_range_refusal_does_not_preempt_a_new_carrier_in_combat_reach(self):
        runner = self.runner(role='hunter', enemyBase=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.rpc.hostile = {'201': body(201, x=12.)}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 1)

    def test_range_recovery_turns_toward_a_newly_seen_carrier(self):
        route = [dict(x=x, y=0., z=0.) for x in (-80., -40., 0., 40., 80.)]
        runner = self.runner(role='hunter', route=route, enemyBase=route[-1])
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.tick(runner)
        self.rpc.hostile = {'201': body(201, x=-80.)}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.assertEqual(self.tick(runner)['phase'], 'hunting_flag_carrier')
        self.assertEqual([p['x'] for p in self.rpc.did('travel_to')], [40., -40.])

    def test_range_check_unknown_stays_with_the_old_request(self):
        runner = self.runner(enemyBase=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.rpc.fail = 'buddy-actions.acquire_interaction'
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        pending, = runner.data['pending']
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(self.tick(runner)['phase'], 'movement_lease_unconfirmed')
        self.assertEqual(runner.data['attempts'][-1]['id'], pending['id'])
        self.assertEqual(runner.data['attempts'][-1]['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.assertEqual(len(self.rpc.did('travel_to')), 1)

    def test_unroutable_flag_run_frees_the_body_instead_of_repeating_the_point(self):
        runner = self.runner(enemyBase=dict(x=250., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'replanning_out_of_range_walk')
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.assertEqual(self.rpc.did('release_interaction')[0]['token'], self.rpc.did('travel_to')[0]['token'])
        for _ in range(10):
            self.rpc.reject = self.RANGE_REJECTION
            self.tick(runner, seconds=2)
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 2)
        self.assertEqual(len(self.rpc.did('release_interaction')), 1)
        self.rpc.hostile = {'201': body(201, x=12.)}
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])

    def test_range_recovery_allows_a_new_attempt_after_observed_progress(self):
        runner = self.runner(enemyBase=dict(x=250., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        for _ in range(5): self.tick(runner)
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.rpc.players['97']['x'] = 60.
        self.tick(runner)
        self.tick(runner)
        self.assertEqual(self.rpc.players['97']['x'], 250.)
        self.assertEqual(len(self.rpc.did('travel_to')), 2)

    def test_range_recovery_rechecks_position_without_holding_the_body(self):
        runner = self.runner(enemyBase=dict(x=250., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        for _ in range(3): self.tick(runner)
        call = self.rpc.call
        def corrected(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-actions.status':
                result['position'] = dict(known=True, mapKnown=True, mapId=489, x=65., y=0., z=0.)
            return result
        with patch.object(self.rpc, 'call', corrected):
            self.assertEqual(self.tick(runner)['phase'], 'checking_route_position')
            self.tick(runner)
            self.tick(runner)
        self.assertEqual(len(self.rpc.did('travel_to')), 2)
        self.assertEqual(self.rpc.players['97']['x'], 250.)

    def test_range_recovery_is_scoped_to_the_current_visit(self):
        route = [dict(x=x, y=0., z=0.) for x in (0., 40., 80., 120.)]
        runner = self.runner(route=route, enemyBase=route[-1])
        self.tick(runner)
        self.rpc.reject = self.RANGE_REJECTION
        self.tick(runner)
        self.rpc.lease_state = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid,
                                    position=dict(known=True, mapKnown=True, mapId=489, **route[1]))
        self.tick(runner)
        self.rpc.visit = '6'
        self.tick(runner)
        self.assertEqual([p['x'] for p in self.rpc.did('travel_to')], [40., 40.])
        self.assertEqual(self.rpc.players['97']['x'], 40.)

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

    def test_carrier_combat_travel_opts_in_only_for_the_current_run_home(self):
        # Dec 17: the carrier was stopped here for 62s. The default movement
        # contract returned an ordinary response, with no movement, 24 times.
        me = self.rpc.players['97']
        me.update(x=1260.18, y=1453.691, z=313.07, combatKnown=True, inCombat=True)
        home = dict(x=916., y=1434.4, z=345.4)
        route = [dict(x=1232.64, y=1475.51, z=307.89), dict(x=1275.17, y=1471.83, z=313.63)]
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        runner = self.runner(capturePoint=home, captureTrigger=3647, route=route,
                             enemyBase=dict(x=1540.4, y=1481.3, z=351.8))
        call = self.rpc.call
        def interrupt(method, params, timeout=5):
            if method == 'buddy-actions.travel_to' and me['inCombat'] and not params.get('moveInCombat'):
                self.rpc.calls.append((method, copy.deepcopy(params)))
                return dict(reason='exploration_character_unsafe_or_in_combat')
            return call(method, params, timeout)
        with patch.object(self.rpc, 'call', interrupt):
            self.tick(runner)
            self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')
            self.assertAlmostEqual(me['x'], route[1]['x'], places=2)
            self.assertTrue(self.rpc.did('travel_to')[-1]['moveInCombat'])
            me['inCombat'] = False
            self.tick(runner)
            self.assertFalse(self.rpc.did('travel_to')[-1].get('moveInCombat'))
            self.rpc.auras, me['inCombat'] = [], True
            self.tick(runner)
            self.assertEqual(len(self.rpc.did('travel_to')), 3)
            self.assertFalse(self.rpc.did('travel_to')[-1].get('moveInCombat'))
        self.assertFalse(self.rpc.did('press_area_trigger'))

    def test_carrier_combat_travel_still_yields_to_a_close_attacker(self):
        me = self.rpc.players['97']
        me.update(combatKnown=True, inCombat=True)
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile = {'201': body(201, x=15., selectedTargetGuid='97')}
        self.rpc.short_walk = True
        runner = self.runner(capturePoint=dict(x=60., y=0., z=0.), captureTrigger=3647)
        self.tick(runner)
        self.tick(runner)
        self.assertTrue(self.rpc.did('travel_to')[0].get('moveInCombat'))
        self.rpc.hostile['201']['x'] = me['x'] + 4.
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        self.assertEqual(self.tick(runner)['phase'], 'carrier_fighting')
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(len(self.rpc.did('travel_to')), 1)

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

    # --- melee stall (Grommash 15 Dec: 34-52 min per melee body in starting_melee) ---
    # --- class combat priorities (choose_class_action), one test per rule -----
    # --- Joel's aggressive lean (14 Dec): carrier instants, carrier heal, aggression ---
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

    def test_a_body_hands_over_an_enemy_in_reach_and_walks_toward_one_beyond_it(self):
        # Within engageYards the session fights (and approaches) the enemy,
        # and keeps it as it backs off inside leashYards. Once it is dead, a
        # visible enemy beyond reach in combat is walked toward, not waited for.
        self.rpc.players['97']['inCombat'] = True
        self.rpc.hostile = {'201': body(201, x=15.)}
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.rpc.hostile = {'201': body(201, x=35.), '202': body(202, x=35.)}
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertEqual(set(phases), {'fighting_enemy'})
        del self.rpc.hostile['201']
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('ending_engagement', phases)
        self.assertIn('closing_on_enemy', phases)

    def shared_support(self):
        """The encounter can release the runner's lease *between* runner ticks."""
        rpc, called = self.rpc, self.rpc.call
        rpc.players['98'] = body(98, x=55., health=300)
        rpc.owner, rpc.busy, rpc.healing_sid = None, False, rpc.sid

        def call(method, params, timeout=5):
            if method == 'buddy-actions.encounter_observation':
                view = called(method, params, timeout)
                healing = view['healing']
                healing.update(sessionId=rpc.healing_sid, hostOwned=True)
                healing['caster']['ready'] = not (rpc.owner or rpc.busy)
                if not healing['caster']['ready']: healing['reason'] = 'healing_caster_busy'
                return view
            if method == 'buddy-actions.status':
                status = called(method, params, timeout)
                if rpc.owner: status.update(interactionOwner='exploration', interactionLeaseRemainingMs='25000')
                return status
            if method == 'buddy-actions.travel_to' and params['token'] != rpc.owner:
                rpc.reject = (method, 'exclusive owned exploration lease is required')
            if method == 'buddy-actions.acquire_interaction' and not rpc.reject and params.get('token') != rpc.owner:
                rpc.reject = (method, 'interaction lease expired; acquire a new lease')
            response = called(method, params, timeout)
            if method == 'buddy-actions.acquire_interaction': rpc.owner = response['token']
            if method == 'buddy-actions.release_interaction': rpc.owner = None
            return response
        rpc.call = call

    def test_healing_handoffs_keep_the_shared_approach_moving_then_take_the_current_flag(self):
        # Dec 18: 34 walks lost the lease between ticks. 31 pre-walk
        # samples already showed the caster ready, 23 during approach.
        self.shared_support()
        runner = self.runner(role='escort', rallyPoint=dict(x=100., y=0., z=0.))
        me = self.rpc.players['97']
        self.tick(runner)
        for i in range(34):
            self.rpc.owner = None
            me.update(movementKnown=True, moving=True, x=i+1.)
            self.tick(runner, seconds=2)
        self.assertEqual(self.rpc.did('travel_to'), [])
        self.assertEqual(self.rpc.did('release_interaction'), [])
        leases = self.rpc.did('acquire_interaction')
        self.assertTrue(all('token' not in p for p in leases))
        self.assertLessEqual(len(leases), 6)  # no STOP every other tick
        self.assertGreater(len(leases), 1)   # a bounded handoff
        me['moving'] = False
        self.rpc.owner = None
        self.rpc.players['98']['health'] = 1000
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=51., y=0., z=0.)]
        self.assertEqual(self.tick(runner, seconds=2)['phase'], 'taking_enemy_flag')
        token = self.rpc.owner
        self.assertTrue(token)
        self.tick(runner, seconds=2)
        self.assertEqual([(p['token'], p['x']) for p in self.rpc.did('travel_to')], [(token, 51.)])
        self.assertEqual(me['x'], 51.)
        self.tick(runner); self.tick(runner)
        self.assertEqual([p['objectGuid'] for p in self.rpc.did('use_game_object')], [FLAG])
        self.assertFalse(runner.data['pending'])

    def test_a_busy_healer_moving_after_acquisition_checks_ownership_before_walking(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=80., y=0., z=0.))
        self.tick(runner)
        self.rpc.busy, self.rpc.owner = True, None
        self.rpc.players['97'].update(movementKnown=True, moving=True)
        self.assertEqual(self.tick(runner)['phase'], 'checking_movement_owner')
        self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        self.assertEqual(self.rpc.did('travel_to'), [])
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 1)

    def test_busy_healer_walk_refusal_checks_ownership_once_and_restores_the_route(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=80., y=0., z=0.))
        self.tick(runner)
        self.rpc.busy, self.rpc.owner = True, None
        self.tick(runner)
        self.assertEqual(runner.data['last']['outcome'], 'rejected_before_write')
        self.assertEqual(self.tick(runner)['phase'], 'checking_movement_owner')
        self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        # A patient who stays injured cannot hold this body still indefinitely.
        self.tick(runner, seconds=4)
        self.tick(runner)
        self.assertEqual([p.get('token') for p in self.rpc.did('acquire_interaction')], [None, None])
        self.assertEqual(self.rpc.players['97']['x'], 80.)
        self.assertFalse(runner.data['pending'])

    def test_supporting_does_not_mask_fresh_combat_or_flag_use(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.owner = None
        self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])
        self.rpc.hostile = {}
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=2., y=0., z=0.)]
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.tick(runner)['phase'], 'taking_enemy_flag')
        self.assertEqual(len(self.rpc.did('use_game_object')), 1)
        self.assertEqual(self.rpc.did('release_interaction'), [])
        self.assertEqual(self.rpc.did('travel_to'), [])

    def test_busy_support_does_not_invalidate_a_held_lease_or_an_unknown_check(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.travel_to', 'exclusive owned exploration lease is required')
        self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'checking_movement_owner')
        self.rpc.fail = 'buddy-actions.acquire_interaction'
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        pending, = runner.data['pending']
        self.rpc.owner = None
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(self.tick(runner, seconds=6)['phase'], 'movement_lease_unconfirmed')
        self.assertEqual(runner.data['attempts'][-1]['id'], pending['id'])
        self.assertEqual(runner.data['attempts'][-1]['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.rpc.did('release_interaction'), [])
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 2)

    def test_late_unknown_renewal_fences_walks_from_the_new_reservation(self):
        self.shared_support()
        self.rpc.short_walk = True
        runner = self.runner(role='escort', rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner); self.tick(runner)
        self.rpc.fail = 'buddy-actions.acquire_interaction'
        self.assertEqual(self.tick(runner, seconds=25)['phase'], 'renewing_movement')
        pending, = runner.data['pending']
        self.rpc.owner = None
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.rpc.fail = ''
        for seconds in (6, 22):
            self.assertEqual(self.tick(runner, seconds=seconds)['phase'], 'movement_lease_unconfirmed')
            self.assertEqual(runner.data['attempts'][-1]['id'], pending['id'])
        self.tick(runner, seconds=2)
        self.assertEqual([p.get('token') for p in self.rpc.did('acquire_interaction')],
                         [None, pending['params']['token'], None])
        self.assertEqual(runner.data['attempts'][-2]['resolution']['outcome'], 'outcome_unknown_not_replayed')

    def test_subyard_support_progress_accumulates_without_extending_the_hard_limit(self):
        self.shared_support()
        runner = self.runner(role='escort', rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.owner = None
        for i in range(12):
            self.rpc.players['97'].update(movementKnown=True, moving=True, x=(i + 1) * .75)
            self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 1)
        self.tick(runner)
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 2)

    def test_support_handoff_replans_on_new_objective_and_new_visit(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.), capturePoint=dict(x=-50., y=0., z=0.))
        self.tick(runner)
        self.rpc.owner = None
        self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        self.rpc.auras = [dict(targetGuid='97', auras=[dict(spellId=23333)])]
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')
        self.rpc.owner = None
        self.assertEqual(self.tick(runner)['phase'], 'supporting_party')
        self.rpc.visit = '6'
        self.assertEqual(self.tick(runner)['phase'], 'carrying_flag_home')
        self.tick(runner)
        self.assertEqual(self.rpc.players['97']['x'], -50.)
        self.assertEqual(len(self.rpc.did('travel_to')), 1)

    def test_foreign_healing_readiness_does_not_prove_loss(self):
        self.shared_support()
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.healing_sid = 'older-session'
        self.rpc.owner = None
        self.tick(runner)
        self.assertEqual(runner.data['last']['outcome'], 'rejected_before_write')
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')

    def test_a_lost_walk_lease_is_checked_then_replaced_for_the_current_goal(self):
        # WSG 17 Dec: a token was reused for nine rejected walks, followed by
        # repeated renewals even after AcquireInteraction reported expiry.
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.travel_to', 'exclusive owned exploration lease is required')
        self.tick(runner)
        stale = self.rpc.did('travel_to')[0]['token']
        rejected = runner.data['last']
        self.assertEqual(rejected['outcome'], 'rejected_before_write')
        self.rpc.reject = ('buddy-actions.acquire_interaction', 'interaction lease expired; acquire a new lease')
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        self.assertEqual(self.rpc.did('acquire_interaction')[-1]['token'], stale)
        self.assertEqual(runner.data['memory']['stack'][-1]['data']['travel']['reason'], rejected['error'])
        self.tick(runner)
        self.assertEqual([a.get('token') for a in self.rpc.did('acquire_interaction')], [None, stale, None])
        self.rpc.objects[179831] = [dict(guid=FLAG, present=True, positionKnown=True, x=60., y=0., z=0.)]
        self.assertEqual(self.tick(runner)['phase'], 'taking_enemy_flag')
        walks = self.rpc.did('travel_to')
        self.assertEqual([w['x'] for w in walks], [100., 60.])
        self.assertNotEqual(walks[-1]['token'], stale)
        self.assertEqual(self.rpc.did('release_interaction'), [])
        self.assertFalse(runner.data['pending'])

    def test_a_busy_approach_does_not_abandon_a_valid_lease(self):
        # TravelTo reports the same refusal when an approach is still finishing.
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.travel_to', 'exclusive owned exploration lease is required')
        self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        self.tick(runner)
        token = self.rpc.did('travel_to')[0]['token']
        self.assertEqual([p.get('token') for p in self.rpc.did('acquire_interaction')], [None, token])
        self.assertEqual([p['token'] for p in self.rpc.did('travel_to')], [token, token])
        self.assertEqual(self.rpc.did('release_interaction'), [])

    def test_an_expired_renewal_does_not_delay_or_override_combat(self):
        self.rpc.short_walk = True
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner); self.tick(runner)
        self.rpc.reject = ('buddy-actions.acquire_interaction', 'interaction lease expired; acquire a new lease')
        self.assertEqual(self.tick(runner, seconds=25)['phase'], 'renewing_movement')
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 2)
        self.assertEqual(self.rpc.did('release_interaction'), [])

    def test_an_unconfirmed_walk_is_not_a_lease_rejection(self):
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.fail = 'buddy-actions.travel_to'  # untyped transport error
        self.tick(runner)
        pending, = runner.data['pending']
        self.assertEqual(pending['method'], self.rpc.fail)
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(runner.data['attempts'][-1]['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        self.assertEqual(self.rpc.did('release_interaction')[0]['token'], pending['params']['token'])
        self.assertEqual(len(self.rpc.did('travel_to')), 1)
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 1)

    def test_an_unknown_lease_check_is_not_replayed_or_trusted(self):
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.travel_to', 'exclusive owned exploration lease is required')
        self.tick(runner)
        self.rpc.fail = 'buddy-actions.acquire_interaction'
        self.assertEqual(self.tick(runner)['phase'], 'renewing_movement')
        pending, = runner.data['pending']
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(self.tick(runner, seconds=5)['phase'], 'movement_lease_unconfirmed')
        self.assertEqual(runner.data['attempts'][-1]['id'], pending['id'])
        self.assertEqual(runner.data['attempts'][-1]['resolution']['outcome'], 'outcome_unknown_not_replayed')
        self.rpc.fail = ''
        self.tick(runner, seconds=30)
        checks = self.rpc.did('acquire_interaction')
        self.assertEqual([a.get('token') for a in checks], [None, pending['params']['token'], None])
        self.assertEqual(len(self.rpc.did('travel_to')), 1)

    def test_a_competing_movement_owner_is_left_alone(self):
        runner = self.runner(rallyPoint=dict(x=100., y=0., z=0.))
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.travel_to', 'exclusive owned exploration lease is required')
        self.tick(runner)
        self.rpc.reject = ('buddy-actions.acquire_interaction', 'another interaction is active')
        self.tick(runner)
        self.assertEqual(self.tick(runner)['phase'], 'movement_lease_refused')
        self.rpc.hostile = {'201': body(201, x=10.)}
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(self.rpc.did('release_interaction'), [])
        self.assertEqual(len(self.rpc.did('acquire_interaction')), 2)
        self.assertEqual(len(self.rpc.did('travel_to')), 1)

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
        phases = [self.tick(runner)['phase'] for _ in range(2)]
        self.assertIn('fighting_enemy', phases)
        self.assertEqual(self.engaged(), ['201'])

    # --- Grommash's peel brief (14 Dec): peel for our carrier, then the enemy healer ---
    def test_an_enemy_attacking_our_carrier_peels_before_the_enemy_carrier_and_a_closer_enemy(self):
        # Maiev's guide: peel for your own flag carrier before chasing theirs.
        self.rpc.players['98'] = body(98, x=10.)  # our flag carrier
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='202', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {
            '201': body(201, x=15., selectedTargetGuid='98'),  # focused on our carrier, 5 yd from it
            '202': body(202, x=20.),                           # the enemy flag carrier
            '203': body(203, x=5.),                            # a closer, ordinary enemy
        }
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])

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
        self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201'])

    def test_an_enemy_healer_is_chosen_before_a_closer_non_healer(self):
        # With no threat to our carrier, an enemy healer (classId in
        # healerClasses) ranks above the other enemies.
        self.rpc.players['98'] = body(98, x=10.)  # our carrier, untargeted
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)])]
        self.rpc.hostile = {
            '201': body(201, x=20., classId=5, classKnown=True),             # enemy priest
            '202': body(202, x=5., classId=1, classKnown=True, health=300),  # closer, weaker warrior
        }
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['201'])

    # --- Grommash's shared-healing brief (15 Dec): carrier weight, PvP offense_hold, projection ---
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

    def test_a_quiet_defender_goes_out_and_comes_back(self):
        # Khadgar, 17 Dec: Gorzul guarded an empty flag room a whole match with
        # 0 damage. After defenderQuietSeconds with no threat the defender goes
        # out as an attacker; a threat to the room ends that at once, and the
        # sortie itself ends after sortieSeconds.
        guard = {'guarding_flag_room', 'patrolling_flag_room', 'returning_to_guard', 'defending_flag_room', 'chasing_flag_carrier'}
        runner = self.runner(role='defender', guardPoint=dict(x=0., y=0., z=0.), guardYards=40,
                             rallyPoint=dict(x=200., y=0., z=0.), defenderQuietSeconds=60, sortieSeconds=90)
        phases = [self.tick(runner, seconds=10)['phase'] for _ in range(5)]
        self.assertTrue(set(phases) <= guard, phases)                 # 50 s: still guarding
        phases = [self.tick(runner, seconds=10)['phase'] for _ in range(3)]
        out = [ph for ph in phases if ph not in guard]
        self.assertTrue(out, phases)                                  # past 60 s quiet: out on a sortie
        self.assertTrue(any(round(p.get('x', 0.)) > 40 for p in self.rpc.did('travel_to')), self.rpc.did('travel_to'))
        # An enemy at the flag room ends the sortie on the next tick.
        self.rpc.hostile = {'201': body(201, x=35.)}
        self.assertIn(self.tick(runner)['phase'], guard)
        # Quiet again: a new sortie after another 60 s, which ends after 90 s.
        self.rpc.hostile = {}
        for _ in range(7): self.tick(runner, seconds=10)
        self.assertNotIn(self.tick(runner, seconds=10)['phase'], guard)
        phases = [self.tick(runner, seconds=10)['phase'] for _ in range(10)]
        self.assertIn('in_match', phases)                             # on the sortie
        self.assertTrue(set(phases[-3:]) <= guard, phases)            # then back on guard

    def fighting_on_sortie(self, enemy_x=165., **params):
        # Malvor, WSG 17 Dec 04:09-05:03: on every sortie the guard-area rule
        # still refused enemies away from the flag room, so he engaged nothing.
        runner = self.runner(role='defender', ownFlagState=2339, guardPoint=dict(x=0., y=0., z=0.), guardYards=40,
                             rallyPoint=dict(x=200., y=0., z=0.), defenderQuietSeconds=60, sortieSeconds=90, **params)
        for _ in range(7): self.tick(runner, seconds=10)
        self.assertNotIn(self.tick(runner, seconds=10)['phase'], {'guarding_flag_room', 'returning_to_guard'})
        self.rpc.players['97']['x'] = enemy_x + 15.
        self.rpc.hostile = {'201': body(201, x=enemy_x)}
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('fighting_enemy', phases)
        self.assertEqual(self.engaged(), ['201'])
        return runner

    def test_a_defender_on_sortie_engages_an_enemy_outside_its_guard_area(self):
        runner = self.fighting_on_sortie()
        self.assertEqual(self.tick(runner, seconds=90)['phase'], 'ending_engagement')
        self.assertIn(self.tick(runner)['phase'], {'returning_to_guard', 'patrolling_flag_room'})

    def test_a_sortie_fight_yields_immediately_when_our_flag_is_taken(self):
        runner = self.fighting_on_sortie()
        self.rpc.world_states = {'2339': 2}
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.events()[-1], dict(task='engage', enabled=False))
        for _ in range(2):
            self.assertIn(self.tick(runner)['phase'], {'returning_to_guard', 'patrolling_flag_room'})
        self.assertLessEqual(self.rpc.did('travel_to')[-1].get('x', 0.), 40)
        self.assertEqual(self.engaged(), ['201'])

    def test_a_recalled_sortie_releases_its_decoy_then_guards_in_a_standoff(self):
        # A real goal supplies the enemy base. The defender must first end
        # its old fight, even when the carrier is outside local aura range.
        runner = self.fighting_on_sortie(enemy_x=50., enemyFlagState=2338,
                                         enemyBase=dict(x=300., y=0., z=0.), raidGroup=1)
        self.rpc.players['97']['inCombat'] = True
        self.rpc.world_states = {'2339': 2, '2338': 1}
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.events()[-1], dict(task='engage', enabled=False))
        for _ in range(2):
            self.assertEqual(self.tick(runner)['phase'], 'raiding_enemy_base')
        self.assertEqual(self.rpc.did('travel_to')[-1]['x'], 300.)

        # Both flags are out. Leave the raid and go back to protect our carrier.
        self.rpc.world_states['2338'] = 2
        self.assertIn(self.tick(runner)['phase'], {'returning_to_guard', 'patrolling_flag_room'})
        self.assertLessEqual(self.rpc.did('travel_to')[-1].get('x', 0.), 40)
        self.assertEqual(self.engaged(), ['201'])
        self.assertEqual(len(self.events()), 2)

    def test_a_sortie_fight_yields_to_a_dropped_flag_or_a_guard_room_enemy(self):
        for threat in ('dropped_object', 'dropped_state', 'enemy'):
            with self.subTest(threat=threat):
                self.setUp()
                # Just outside the room, even within the normal extra chase leash.
                runner = self.fighting_on_sortie(enemy_x=50.)
                if threat == 'dropped_object':
                    self.rpc.objects[179785] = [dict(guid=FLAG, present=True, positionKnown=True, x=5., y=0., z=0.)]
                elif threat == 'dropped_state':
                    self.rpc.world_states = {'2339': 3}
                else:
                    self.rpc.hostile['202'] = body(202, x=10.)
                self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
                self.assertEqual(self.events()[-1], dict(task='engage', enabled=False))
                self.assertIn(self.tick(runner)['phase'], {'returning_to_guard', 'patrolling_flag_room',
                                                          'returning_own_flag', 'defending_flag_room'})

    def test_a_defender_on_sortie_comes_back_when_our_flag_is_taken(self):
        runner = self.runner(role='defender', ownFlagState=2339, guardPoint=dict(x=0., y=0., z=0.), guardYards=40,
                             rallyPoint=dict(x=200., y=0., z=0.), defenderQuietSeconds=60, sortieSeconds=90)
        for _ in range(7): self.tick(runner, seconds=10)
        self.assertNotIn(self.tick(runner, seconds=10)['phase'], {'guarding_flag_room', 'returning_to_guard'})
        self.rpc.world_states = {'2339': 2}
        self.assertIn(self.tick(runner)['phase'], {'guarding_flag_room', 'patrolling_flag_room', 'returning_to_guard'})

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

    # --- Grommash's carrier-focus brief (15 Dec): while our flag is carried the
    # free bodies hunt its carrier -- defenders leave the empty flag room, raiders
    # search the enemy base, and hunters focus the carrier instead of brawling. ---
    def test_a_defender_hunts_the_enemy_carrier_while_our_flag_is_carried(self):
        # While our flag is carried the defender has no flag to guard: it joins
        # the hunters instead of patrolling an empty flag room.
        self.rpc.world_states = {'2339': 2}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=50.)}
        runner = self.runner(role='defender', guardPoint=dict(x=0., y=0., z=0.), guardYards=40, ownFlagState=2339)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertIn('hunting_flag_carrier', phases)
        self.assertIn(50, {round(p.get('x', 0.)) for p in self.rpc.did('travel_to')})
        self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201'])
        # Our carrier arrives. A held target outside the room must not keep
        # the defender away, even within the extra chase leash.
        self.rpc.players['98'] = body(98, x=10.)
        self.rpc.auras.append(dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]))
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.tick(runner)['phase'], 'returning_to_guard')

    def test_a_defender_still_guards_the_flag_room_when_our_flag_is_home(self):
        # Control: the same defender with our flag home (state 1) guards instead
        # of hunting -- the carrier-focus change does not leak into the home case.
        self.rpc.world_states = {'2339': 1}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=50.)}
        runner = self.runner(role='defender', guardPoint=dict(x=0., y=0., z=0.), guardYards=40, ownFlagState=2339)
        phases = [self.tick(runner)['phase'] for _ in range(3)]
        self.assertNotIn('hunting_flag_carrier', phases)
        self.assertIn('guarding_flag_room', phases)

    def test_a_raider_at_the_enemy_base_searches_instead_of_idling(self):
        self.rpc.world_states = {'2339': 2}
        self.rpc.players['97']['x'] = 92.
        runner = self.runner(raider=True, ownFlagState=2339, enemyBase=dict(x=100., y=0., z=0.),
                             rallyPoint=dict(x=0., y=0., z=0.), raidGroup=1)
        self.assertEqual(self.tick(runner)['phase'], 'searching_enemy_base')
        self.tick(runner)
        self.tick(runner, seconds=10)
        self.assertEqual({p.get('x', 0.) for p in self.rpc.did('travel_to')}, {80., 100.})
        self.assertEqual(self.events(), [])

    def test_a_hunter_focuses_the_carrier_instead_of_brawling_with_a_non_carrier(self):
        # A decoy is within engage range. Close on the carrier, release
        # the movement lease and hand it to the shared session once.
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=35.), '202': body(202, x=20.)}
        runner = self.runner(role='hunter')
        self.assertEqual(self.tick(runner)['phase'], 'hunting_flag_carrier')
        self.tick(runner)
        self.assertEqual(self.rpc.did('travel_to')[-1]['x'], 35.)
        self.assertEqual(self.tick(runner)['phase'], 'releasing_movement_for_combat')
        for _ in range(2):
            self.assertEqual(self.tick(runner)['phase'], 'fighting_flag_carrier')
        self.assertEqual(self.engaged(), ['201'])
        for method in self.COMBAT:
            self.assertEqual(self.rpc.did(method), [])

    def test_a_raider_releases_a_held_decoy_to_chase_the_carrier(self):
        self.rpc.hostile = {'202': body(202, x=20.)}
        runner = self.runner(role='attacker', raider=True, ownFlagState=2339)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.rpc.world_states = {'2339': 2}
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile['201'] = body(201, x=35.)
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.events()[-1], dict(task='engage', enabled=False))
        self.assertEqual(self.tick(runner)['phase'], 'hunting_flag_carrier')
        self.assertEqual(self.engaged(), ['202'])

    def test_a_raider_still_peels_for_our_carrier_in_a_standoff(self):
        self.rpc.players['98'] = body(98, x=10.)
        self.rpc.world_states = {'2339': 2}
        self.rpc.auras = [dict(targetGuid='98', auras=[dict(slot=1, spellId=23335)]),
                          dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=35.), '202': body(202, x=15., selectedTargetGuid='98')}
        runner = self.runner(role='attacker', raider=True, ownFlagState=2339)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['202'])

    def test_a_hunter_still_hits_a_non_carrier_that_is_a_melee_threat(self):
        # Control: the focus yields when the non-carrier is within melee reach and
        # targeting the body -- it is a threat and gets hit.
        self.rpc.auras = [dict(targetGuid='201', auras=[dict(slot=1, spellId=23333)])]
        self.rpc.hostile = {'201': body(201, x=35.), '203': body(203, x=15., classId=5),
                            '202': body(202, x=5., selectedTargetGuid='97')}
        runner = self.runner(role='hunter', meleeYards=6)
        self.assertEqual(self.tick(runner)['phase'], 'fighting_enemy')
        self.assertEqual(self.engaged(), ['202'])
        self.rpc.hostile['202']['x'] = 7.
        self.assertEqual(self.tick(runner)['phase'], 'ending_engagement')
        self.assertEqual(self.tick(runner)['phase'], 'hunting_flag_carrier')
        self.assertEqual(self.rpc.did('cast_spell'), [])


if __name__ == '__main__':
    unittest.main()
