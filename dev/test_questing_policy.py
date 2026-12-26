"""Questing objective hunting on the actual Go Lua bridge with a fake public-client endpoint."""
import copy
import importlib.machinery
import importlib.util
import math
from pathlib import Path
import tempfile
import time
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent


def load(name, path):
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec); loader.exec_module(module)
    return module


expedition_test = load('questing_expedition_fixture', ROOT / 'dev/test_expedition_policy.py')
host, BINARY = expedition_test.host, expedition_test.BINARY
bundle = load('questing_bundle_tested', ROOT / 'dev/questing-bundle')


class Endpoint(expedition_test.Endpoint):
    def __init__(self):
        super().__init__()
        self.quest['questLog'] = [dict(questId=7)] + [{} for _ in range(24)]
        self.events, self.lead_phase, self.readiness, self.visible_below = [], 'waiting_for_objective_candidates', None, 50
        self.leader, self.party_messages, self.sent_messages, self.have_messages = None, [], [], []
        self.group_guid, self.visit_id = '900', '5'

    def call(self, method, params, timeout=5):
        if method == 'buddy-quests.journal':
            self.calls.append((method, copy.deepcopy(params)))
            targets = getattr(self, 'journal_targets', None) or [dict(kind='CREATURE', targetId=6, requiredCount=10),
                                                                 dict(kind='ITEM', targetId=50432, requiredCount=8)]
            return dict(sessionId=self.sid, questLogRevision=self.quest['questLogRevision'], entries=[dict(questId=7, templateKnown=True,
                targets=copy.deepcopy(targets))])
        if method == 'buddy-party.state':
            self.calls.append((method, copy.deepcopy(params)))
            if hasattr(self, 'group_override'):
                return dict(sessionId=self.sid, group=copy.deepcopy(self.group_override))
            if self.group_guid is None:
                return dict(sessionId=self.sid, group=dict(known=True, inGroup=False))
            return dict(sessionId=self.sid, group=dict(known=True, inGroup=True, groupGuid=self.group_guid, leaderGuid=self.leader or self.guid,
                members=[dict(guid=self.guid, self=True, online=True), dict(guid='88', online=not getattr(self, 'member_offline', False))]
                        + [dict(guid=g, online=True) for g in getattr(self, 'extra_members', [])]))
        if method == 'buddy-world.snapshot':
            value = super().call(method, params, timeout)
            # The follower stays behind: visible only until the leader leaves x < 50.
            value['nearbyPlayers'] = [dict(guid='88', present=True)] if self.pose['x'] < self.visible_below else []
            value['nearbyCreatures'] = copy.deepcopy(getattr(self, 'nearby_creatures', []))
            value['lootableCorpses'] = copy.deepcopy(getattr(self, 'lootable_corpses', []))
            return value
        if method == 'buddy-actions.encounter_observation':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(sessionId=self.sid, selfGuid=self.guid, visitId=self.visit_id, mapId=0,
                        party=dict(messages=copy.deepcopy(self.party_messages)), targets=copy.deepcopy(getattr(self, 'targets', {})))
        if method == 'buddy-actions.send_party_message':
            self.calls.append((method, copy.deepcopy(params)))
            assert (params['visitId'], params['expectedGroupGuid']) == (self.visit_id, self.group_guid) and len(params['body']) <= 200
            if params['body'].startswith('HAVE'): self.have_messages.append(params['body'])
            else: self.sent_messages.append(params['body'])
            return dict(sessionId=self.sid, selfGuid=self.guid, visitId=self.visit_id, transportWritten=True, phase='party_message_written')
        if method == 'buddy-loot.state':
            self.calls.append((method, copy.deepcopy(params)))
            return copy.deepcopy(getattr(self, 'loot_state',
                dict(phase='idle', lastCorpseGuid='0', recentItems=[], lastGather={})))
        if method == 'session.policy_state':
            self.calls.append((method, copy.deepcopy(params)))
            assert params == dict(sessionId=self.sid, characterGuid=self.guid)
            lead = self.events[-1]['value'] if self.events else {}
            report = dict(id=lead.get('id'), phase=self.lead_phase)
            report.update(getattr(self, 'notice', {}))
            if self.readiness: report['partyReadiness'] = copy.deepcopy(self.readiness)
            return dict(generation='1', fault='', latestDecision=dict(leadObjective=report))
        if method == 'buddy-quests.query_quest_poi':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(transportWritten=True, serverResponseReceived=True, receipt=dict(requestId=params.get('requestId')))
        if method == 'buddy-quests.quest_poi':
            self.calls.append((method, copy.deepcopy(params)))
            blocks = getattr(self, 'poi_blocks', [])
            return dict(sessionId=self.sid, summary={}, quests=[dict(questId=i, known=True, blocks=copy.deepcopy(blocks))
                                                                for i in params['questIds']])
        if method == 'buddy-actions.plan_route_leg':
            return dict(super().call(method, params, timeout), visitId=self.visit_id)
        if method == 'buddy-actions.ground_layers':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(sessionId=self.sid, selfGuid=self.guid, mapId=params.get('mapId', 0),
                        columns=[dict(point=p, heights=[2.0, 5.0, 40.0]) for p in params['points']])
        if method == 'buddy-actions.flightpath_reference':
            self.calls.append((method, copy.deepcopy(params)))
            node = getattr(self, 'town_nodes', {}).get(params['nodeId'])
            return dict(referenceOnly=True, nodeFound=bool(node), node=copy.deepcopy(node or {}))
        if method in ('buddy-quests.share_quest', 'buddy-quests.accept_shared'):
            self.calls.append((method, copy.deepcopy(params)))
            assert params['sessionId'] == self.sid
            return dict(transportWritten=True)
        if method == 'session.send_event':
            self.calls.append((method, copy.deepcopy(params)))
            self.events.append(copy.deepcopy(params))
            return dict(queued=True)
        return super().call(method, params, timeout)


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class QuestingTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name).resolve()
        self.source = self.folder / 'questing.lua'
        self.source.write_text(bundle.compose())
        self.rpc = Endpoint()
        self.bridge = host.Bridge(BINARY, ROOT / 'modules', execution_ms=1000)  # Runs as dev/task-runtime --execution-ms 1000.
        self.goal = bundle.goal('questing-test', dict(targetQuestIds=[7], handIns=[], pickups=[], rendezvous={'known': False},
            objectives=[dict(questId=7, mapId=0, x=100, y=0, z=5, radiusYards=30)]))

    def runner(self, store):
        return host.Runner(store, self.bridge, self.rpc, 87, self.rpc.sid, self.goal, self.source,
                           ROOT / 'behaviors/task-stack.lua', rpc_timeout=35, reward_policy=ROOT / 'behaviors/quest-rewards.lua')

    def until(self, runner, predicate, limit=20, pause=0.0):
        for _ in range(limit):
            runner.tick(); time.sleep(pause)  # pause lets wall-clock waits such as regroupSeconds elapse.
            if predicate(): return
        self.fail(str(host.status(runner.data)))

    def test_travels_into_area_then_leads_journal_creatures_and_cancels_when_complete(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (100, 0))  # Arrived through expedition travel.
            event = self.rpc.events[0]
            # The runtime binds identity; Lua supplies only the command.
            self.assertEqual((event['sessionId'], event['characterGuid'], event['kind']), (self.rpc.sid, '87', 'command'))
            lead = event['value']
            self.assertEqual((lead['task'], lead['entries'], lead['visitId'], lead['groupGuid'], lead['radiusYards']),
                             ('lead_objective', [6], '5', '900', 30))
            self.assertEqual(lead['anchor'], dict(x=100, y=0, z=5))
            for _ in range(3): runner.tick()
            self.assertEqual(len(self.rpc.events), 1)  # A live, not ended lead is not reissued.
            self.rpc.quest['questLog'][0] = dict(questId=7, complete=True)
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=lead['id']))

    def meeting_party(self, lead=False):
        self.auto_goal()
        self.goal["params"]["holdMovementWhileBusy"] = not lead
        rpc = self.rpc
        rpc.visible_below = -100
        rpc.leader = '87' if lead else '88'
        rpc.quest['questLog'] = [{} for _ in range(25)]
        rpc.nearby = []
        call = rpc.call
        def observe(method, params, timeout):
            reply = call(method, params, timeout)
            if method == 'buddy-world.snapshot' and not lead:
                reply['owner'] = dict(guid='88', present=getattr(rpc, 'owner_visible', False))
            if method == 'buddy-actions.encounter_observation':
                reply['players'] = getattr(rpc, 'meeting_players', {})
                reply['party']['group'] = call('buddy-party.state', {}, timeout)['group']
            if method == 'buddy-actions.plan_route_leg':
                reply['guidanceStatus'] = 'complete_corridor'
                if getattr(rpc, 'unwalked', False): reply['unwalkedEdge'] = dict(skipped=1)
            return reply
        rpc.call = observe
        rpc.party_messages = [dict(senderGuid='88', sequence='3', ageMs=1000,
                                    fields=['MEET', '900,87,88', '0', '220', '0', '5'])]

    def test_meeting_leader_reports_own_observation(self):
        self.meeting_party(True)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.sent_messages)
            self.assertEqual(self.rpc.sent_messages, ['MEET|900,87,88|0|10|0|5'])

    def test_meeting_unseen_member_one_leg(self):
        self.meeting_party()
        self.goal["observations"]["encounter"]["select"].remove("players")  # Existing immutable goals.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.pose['x'] > 10)
            for _ in range(6):
                runner.tick()
            self.assertFalse(self.rpc.lease)
            self.assertEqual(self.rpc.pose['x'], 190)
            self.assertEqual(self.count_calls("buddy-actions.acquire_movement"), 0)
            self.assertEqual(sum(name == 'buddy-actions.travel_to' for name, _ in self.rpc.calls), 1)

    def test_meeting_water_requires_independent_short_leg(self):
        for mode in ('clear','second','all water','wrong visit','visible','moved','edge','lost','other'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.rpc = Endpoint()
                self.meeting_party()
                self.goal['observations']['encounter']['select'].remove('players')
                rpc = self.rpc
                runner = self.runner(store)
                call = rpc.call
                plans = []
                def water(method, params, timeout):
                    if method == 'buddy-actions.plan_route_leg':
                        plans.append(params)
                        if mode == 'other': raise host.Error('rpc_result_unconfirmed')
                        if len(plans) == 1 or mode == 'all water' or (mode == 'second' and len(plans) == 2):
                            raise host.Error('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = '
                                             'no verified recovery leg: navigation water depth exceeds shallow wading limit')
                    reply = call(method, params, timeout)
                    if method == 'buddy-actions.ground_layers':
                        self.assertEqual(len(params['points']), 21)
                        reply['visitId'] = '6' if mode == 'wrong visit' else rpc.visit_id
                        if mode == 'visible': rpc.owner_visible = True
                        if mode == 'moved': rpc.pose['revision'] = '6'
                    if method == 'buddy-actions.plan_route_leg' and mode == 'edge':
                        reply['unwalkedEdge'] = dict(skipped=1)
                    if method == 'buddy-actions.travel_to' and mode == 'lost':
                        raise host.Error('rpc_result_unconfirmed')
                    return reply
                rpc.call = water
                for _ in range(16): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), int(mode != 'other'))
                walks = int(mode in ('clear','second','lost'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), walks)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(walks and mode!='lost'))
                if walks:
                    self.assertAlmostEqual(math.hypot(rpc.pose['x']-10, rpc.pose['y']),50,places=3)
                    self.assertEqual(len(plans), 3 if mode=='second' else 2)
                if mode == 'lost': self.assertEqual(len(runner.data['pending']), 1)
                if mode == 'all water': self.assertEqual(len(plans), 5)

    def test_meeting_rechecks_before_walking(self):
        for mode in ('leader visible', 'new visit', 'roster', 'expired', 'new message', 'leader replaced', 'movement',
                     'encounter visible', 'combat', 'bad age'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.rpc = Endpoint()
                self.meeting_party()
                rpc = self.rpc
                runner = self.runner(store)
                self.until(runner, lambda: rpc.lease)
                if mode == 'encounter visible': rpc.meeting_players = {'88': dict(guid='88', present=True)}
                if mode == 'combat': rpc.meeting_players = {'87': dict(guid='87', present=True, inCombat=True)}
                if mode == 'bad age': rpc.party_messages[0]['ageMs'] = 'not-known'
                if mode == 'leader visible': rpc.owner_visible = True
                if mode == 'new visit': rpc.visit_id = '6'
                if mode == 'roster': rpc.extra_members = ['89']
                if mode == 'expired': rpc.party_messages[0]['ageMs'] = 20000
                if mode == 'new message': rpc.party_messages.append(dict(rpc.party_messages[0], sequence='4'))
                if mode == 'leader replaced': rpc.leader = '87'
                if mode == 'movement': rpc.pose.update(x=11, revision='6')
                self.until(runner, lambda: not rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)

    def test_meeting_rejects_untrusted_report(self):
        for mode in ('peer', 'wrong map', 'unwalked', 'old', 'remote', 'missing'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.rpc = Endpoint()
                self.meeting_party()
                rpc = self.rpc
                runner = self.runner(store)
                msg = rpc.party_messages[0]
                if mode == 'peer': msg['senderGuid'] = '87'
                if mode == 'wrong map': msg['fields'][2] = '1'
                if mode == 'unwalked': rpc.unwalked = True
                if mode == 'old': msg['ageMs'] = 21000
                if mode == 'remote': msg['fields'][3] = '2000'
                if mode == 'missing': msg['fields'][3] = 'unknown'
                for _ in range(11):
                    runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), int(mode == 'unwalked'))
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)

    def test_meeting_lost_travel_preserves_custody(self):
        self.meeting_party()
        call = self.rpc.call
        def lost(method, params, timeout):
            reply = call(method, params, timeout)
            if method == 'buddy-actions.travel_to':
                raise host.Error('rpc_result_unconfirmed')
            return reply
        self.rpc.call = lost
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
        self.rpc.owner_visible = True
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for _ in range(3):
                runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)

    def auto_goal(self):
        self.goal = bundle.goal('questing-auto', dict(autoQuests=True, nearbyGiverYards=20, rendezvous={'known': False}))
        square = lambda cx, cy: [dict(x=cx - 10, y=cy - 10), dict(x=cx + 10, y=cy - 10), dict(x=cx + 10, y=cy + 10), dict(x=cx - 10, y=cy + 10)]
        self.rpc.poi_blocks = [dict(id=1, objectiveIndex=-1, mapId=0, points=square(-60, 0)),
                               dict(id=2, objectiveIndex=0, mapId=0, points=square(100, 0))]
        self.rpc.offer_quests = [dict(questId=999, icon=2, available=False)]  # Nearby giver: nothing to take or end.

    def test_auto_leader_reads_quest_map_and_leads_the_objective_area(self):
        self.auto_goal()
        self.assertNotIn('completed', self.goal['observations'])  # No whole rewarded set read every tick.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            query = [p for m, p in self.rpc.calls if m == 'buddy-quests.query_quest_poi']
            self.assertEqual(len(query), 1); self.assertEqual(query[0]['questIds'], [7])
            lead = self.rpc.events[0]['value']
            # Centroid of the objective block, floor height nearest the leader (z 5), journal creature 6.
            self.assertEqual((lead['task'], lead['entries'], lead['anchor'], lead['radiusYards']),
                             ('lead_objective', [6], dict(x=100, y=0, z=5), 20))
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (100, 0))
            for _ in range(3): runner.tick()
            self.assertEqual(len([m for m, _ in self.rpc.calls if m == 'buddy-quests.query_quest_poi']), 1)  # Once.

    def test_auto_leader_leads_what_two_members_need_before_its_own_quest(self):
        # Live 15 Dec: Hollin's own quest 6 (no member holds it) won every
        # retry over quest 18, which all four members needed.
        self.auto_goal(); self.rpc.extra_members = ['89']
        need = ['NEED', '33', '0', '0', '150.0', '0.0', '5.0', '40', '299']
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=need),
                                   dict(senderGuid='89', sequence='2', ageMs=1000, fields=need)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['entries'], lead['anchor']), ([299], dict(x=150, y=0, z=5)))

    def test_auto_leader_leads_its_own_quest_before_one_members_need(self):
        self.auto_goal()
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000,
                                        fields=['NEED', '33', '0', '0', '150.0', '0.0', '5.0', '40', '299'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['entries'], lead['anchor']), ([6], dict(x=100, y=0, z=5)))

    def test_an_objective_with_nothing_to_fight_waits_ten_minutes(self):
        # Live 15 Dec: Hollin walked to quest 6's absent named target every
        # minute or two; a trip that finds nothing now waits ten minutes.
        self.auto_goal()
        self.rpc.journal_targets = [dict(kind='ITEM', index=0, targetId=182, requiredCount=1, currentKnown=True, currentCount=0)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            deferred = lambda: (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:7') or {}
            self.until(runner, lambda: deferred().get('attempts') == 1, limit=60)
            self.assertIn(deferred()['reason'], ('objective_entries_unknown', 'objective_sources_unobserved'))  # The latter with #801.
            real = time.time
            with mock.patch.object(time, 'time', lambda: real() + 300):  # Past the 60 s cooldown.
                for _ in range(20): runner.tick()
                self.assertEqual(deferred()['attempts'], 1)
            with mock.patch.object(time, 'time', lambda: real() + 700):
                self.until(runner, lambda: deferred().get('attempts') == 2, limit=60)

    def test_auto_leader_takes_a_complete_quest_to_its_turn_in_area(self):
        self.auto_goal()
        self.rpc.quest['questLog'][0] = dict(questId=7, complete=True)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (self.rpc.pose['x'], self.rpc.pose['y']) == (-60, 0), limit=40)
            self.assertEqual(self.rpc.events, [])  # No objective lead for a complete quest.

    def browsed_giver_with_other_trip(self, store, followup=False):
        self.auto_goal()
        self.rpc.quest['questLog'][:2] = [dict(questId=i, complete=True) for i in (701, 703)]
        self.rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        if followup:
            self.rpc.offer_quests.append(dict(questId=702, icon=2, available=True))
        self.rpc.poi_blocks = []
        self.rpc.giver_x = 100
        runner = self.runner(store)
        self.until(runner, lambda: runner.data['memory'].get('haveSent'))
        self.rpc.giver_x = self.rpc.pose['x']
        self.rpc.discover()
        self.until(runner, lambda: runner.data['memory'].get('autoTodo'), limit=30)
        memory = runner.data['memory']
        self.assertEqual(memory['autoTodo'][0]['data']['questId'], 701)
        # A due discovery between the browse result and the next task leaves
        # the root free for the other completed quest's turn-in trip.
        memory['discoveredAt'] = 0
        memory['poi']['703'] = dict(sessionId=self.rpc.sid, state='located',
                                    turnin=dict(mapId=0, x=-60, y=0, z=5))
        return runner

    def test_auto_leader_finishes_nearby_hand_in_and_followup_before_other_trip(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.browsed_giver_with_other_trip(store, followup=True)
            self.until(runner, lambda: self.rpc.lease or self.count_calls('buddy-quests.claim_reward'))
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 1)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)
            self.assertNotIn('703', runner.data['memory'].get('turninTrips', {}))
            self.rpc.confirm_reward()
            runner.data['memory']['discoveredAt'] = 0
            self.until(runner, lambda: self.rpc.lease or self.rpc.accept_requested)
            self.assertTrue(self.rpc.accept_requested)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
            self.rpc.confirm_acceptance()
            self.until(runner, lambda: self.rpc.pose['x'] == -60, limit=35)
            self.assertEqual(self.count_calls('buddy-quests.accept'), 1)

    def lost_journal_discovery(self, store):
        self.auto_goal()
        self.rpc.leader = '88'
        self.rpc.extra_members = ['89', '90', '91']
        call = self.rpc.call

        def interrupted(method, params, timeout=5):
            reply = call(method, params, timeout)
            if method == 'buddy-quests.discover' and self.count_calls(method) == 1:
                raise host.Error('rpc_result_unconfirmed')
            return reply

        self.rpc.call = interrupted
        runner = self.runner(store)
        self.until(runner, lambda: runner.data['pending'])
        self.assertEqual(runner.data['phase'], 'discovering_nearby_givers')
        self.assertEqual(runner.data['pending'][0]['effect'], 'query')
        return runner

    def test_lost_journal_discovery_reopens_as_unknown_and_requires_another_sample(self):
        directory = self.folder / 'state'
        with host.Store(directory) as store:
            runner = self.lost_journal_discovery(store)
            old = runner.data['pending'][0]['id']
            # The query may already have replaced Nearby with a giver in reach.
            self.assertTrue(self.rpc.quest['nearby'][0]['canInteract'])
            runner.data['memory']['giverScope'] = runner.data['memory']['stack'][0]['giverScope']
            runner.persist()
        now = time.time() + 90
        with host.Store(directory) as store, mock.patch.object(time, 'time', return_value=now):
            runner = self.runner(store)
            runner.tick()
            self.assertFalse(runner.data['pending'])
            prior = next(r for r in runner.data['attempts'] if r['id'] == old)
            self.assertEqual(prior['outcome'], 'policy_observation_resolution')
            self.assertEqual(prior['resolution']['outcome'], 'giver_discovery_query_read_only_outcome_unknown')
            self.assertNotIn('response', prior)
            self.assertNotIn('giverScope', runner.data['memory'])
            self.assertNotIn('giverScope', runner.data['memory']['stack'][0])
            self.assertEqual(self.count_calls('buddy-quests.discover'), 1)
        with host.Store(directory) as store:
            runner = self.runner(store)
            with mock.patch.object(time, 'time', return_value=now + 9):
                runner.tick()
            self.assertEqual(self.count_calls('buddy-quests.discover'), 1)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
            with mock.patch.object(time, 'time', return_value=now + 10):
                self.until(runner, lambda: self.count_calls('buddy-quests.discover') == 2, limit=8)
                self.assertNotEqual(runner.data['last']['id'], old)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
                runner.tick()
            self.assertEqual(runner.data['phase'], 'nearby_givers_discovered')
            self.assertTrue(runner.data['memory']['giverScope'])

    def test_discovery_resolution_interrupted_before_pending_retirement_stays_in_custody(self):
        directory = self.folder / 'state'
        with host.Store(directory) as store:
            runner = self.lost_journal_discovery(store)
            old = runner.data['pending'][0]['id']
            save = store.save

            def interrupt(data, *args, **kwargs):
                if not data['pending'] and any(row['id'] == old and row['outcome'] == 'policy_observation_resolution'
                                               for row in data['attempts']):
                    raise OSError('interrupted before retirement')
                save(data, *args, **kwargs)

            with mock.patch.object(store, 'save', interrupt), self.assertRaisesRegex(OSError, 'before retirement'):
                runner.tick()
        with host.Store(directory) as store:
            runner = self.runner(store)
            self.assertEqual(runner.data['pending'][0]['id'], old)
            self.rpc.visit_id = '6'
            runner.tick()
            self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
            self.assertEqual(runner.data['pending'][0]['id'], old)
            self.rpc.visit_id = '5'
            runner.tick()
            self.assertFalse(runner.data['pending'])
            self.assertEqual(self.count_calls('buddy-quests.discover'), 1)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
            self.assertEqual([r['id'] for r in runner.data['attempts']
                              if r['outcome'] == 'policy_observation_resolution'], [old])

    def test_discovery_deadline_before_reservation_never_replays_the_waiting_id(self):
        directory = self.folder / 'state'
        self.auto_goal()
        self.rpc.leader = '88'
        self.rpc.extra_members = ['89', '90', '91']
        with host.Store(directory) as store:
            runner = self.runner(store)
            runner.data['last'] = dict(id='earlier', method='buddy-actions.send_party_message',
                                       effect='mutation', response=dict(transportWritten=True))
            runner.stopped = lambda: bool(runner.data['memory'].get('stack') and
                                           runner.data['memory']['stack'][0].get('waiting'))
            with self.assertRaisesRegex(host.Error, 'task_stopped_or_deadline'):
                runner.tick()
        with host.Store(directory) as store:
            runner = self.runner(store)
            waiting = runner.data['memory']['stack'][0]['waiting']
            self.assertEqual(waiting['method'], 'buddy-quests.discover')
            self.assertFalse(runner.data['pending'])
            self.assertFalse(any(row['id'] == waiting['id'] for row in runner.data['attempts']))
            now = time.time() + 90
            with mock.patch.object(time, 'time', return_value=now):
                runner.tick()
            self.assertEqual(runner.data['phase'], 'waiting_for_next_discovery')
            self.assertEqual(runner.data['last']['id'], 'earlier')
            self.assertEqual(self.count_calls('buddy-quests.discover'), 0)
            with mock.patch.object(time, 'time', return_value=now + 10):
                self.until(runner, lambda: self.count_calls('buddy-quests.discover') == 1, limit=8)
                self.assertNotEqual(runner.data['last']['id'], waiting['id'])
                self.assertFalse(any(row['id'] == waiting['id'] for row in runner.data['attempts']))
                runner.tick()
            # The ordinary successful reply must still be consumed.
            self.assertEqual(runner.data['phase'], 'nearby_givers_discovered')
            self.assertEqual(self.count_calls('buddy-quests.discover'), 1)

    def test_discovery_deadline_after_reservation_requires_confirmed_non_dispatch(self):
        self.auto_goal()
        directory = self.folder / 'state'
        with host.Store(directory) as store:
            runner = self.runner(store)
            runner.stopped = lambda: any(r['method'] == 'buddy-quests.discover' for r in runner.data['pending'])
            runner.tick()
        with host.Store(directory) as store:
            runner = self.runner(store)
            saved = copy.deepcopy(runner.data)
            last = saved['last']
            self.assertFalse(saved['pending'])
            self.assertEqual(last['outcome'], 'not_dispatched')
            self.assertEqual(last['id'], saved['memory']['stack'][0]['waiting']['id'])
            for altered in (dict(outcome='unconfirmed'), dict(effect='mutation'),
                            dict(error='rpc_result_unconfirmed'), dict(response={})):
                with self.subTest(altered=altered):
                    runner.data = copy.deepcopy(saved)
                    runner.data['last'].update(altered)
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
            runner.data = saved
            now = time.time() + 70
            with mock.patch.object(time, 'time', return_value=now):
                runner.tick()
                self.assertEqual(runner.data['phase'], 'waiting_for_next_discovery')
            self.assertEqual(self.count_calls('buddy-quests.discover'), 0)
            with mock.patch.object(time, 'time', return_value=now + 10):
                self.until(runner, lambda: self.count_calls('buddy-quests.discover') == 1, limit=8)
            self.assertNotEqual(runner.data['last']['id'], last['id'])
            self.assertEqual([r['outcome'] for r in runner.data['attempts'] if r['id'] == last['id']], ['not_dispatched'])

    def test_lost_discovery_requires_its_bound_query_and_a_current_journal(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.lost_journal_discovery(store)
            saved = copy.deepcopy(runner.data)
            original = self.rpc.call
            for case in ('wrong-session', 'partial', 'changed-visit', 'other-self', 'other-map', 'no-scope',
                         'wrong-id', 'not-query', 'child', 'other-pending'):
                with self.subTest(case=case):
                    def changed(method, params, timeout=5):
                        response = original(method, params, timeout)
                        if method == 'buddy-quests.state':
                            if case == 'wrong-session':
                                response['sessionId'] = 'other'
                            if case == 'partial':
                                response['questLog'].pop()
                        if method == 'buddy-actions.encounter_observation':
                            if case == 'other-self':
                                response['selfGuid'] = '91'
                            if case == 'other-map':
                                response['mapId'] = 1
                        return response

                    self.rpc.call = changed
                    runner.data = copy.deepcopy(saved)
                    frame = runner.data['memory']['stack'][0]
                    self.rpc.visit_id = '6' if case == 'changed-visit' else '5'
                    if case == 'wrong-id':
                        frame['waiting']['id'] = 'another'
                    if case == 'not-query':
                        runner.data['pending'][0]['effect'] = 'mutation'
                    if case == 'child':
                        frame['kind'] = 'browse'
                    if case == 'no-scope':
                        frame.pop('giverScope')
                    if case == 'other-pending':
                        other = dict(runner.data['pending'][0], id='other', method='buddy-quests.offer', effect='mutation')
                        runner.data['pending'].append(other)
                        runner.data['attempts'].append(other)
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
                    self.assertEqual(runner.data['pending'][0]['id'], saved['pending'][0]['id'])
            self.assertEqual(self.count_calls('buddy-quests.discover'), 1)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)

    def member_offer_gap(self, store, movement=False):
        self.rpc = rpc = Endpoint()
        self.auto_goal()
        if movement:
            expedition_test.ExpeditionTests.movement_hold(self)
            self.goal['allow'] = list(dict.fromkeys(self.goal['allow']))
            actions = self.goal['observations']['actions']
            actions['select'] = list(dict.fromkeys(actions['select']))
        rpc.extra_members = ['89', '90', '91']
        rpc.leader = '88'
        rpc.quest['questLog'][0] = dict(questId=701, complete=True)
        rpc.poi_blocks = [dict(id=1, objectiveIndex=-1, mapId=0, points=[dict(x=10, y=0)])]
        rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        self.owner = dict(guid='88', present=True, positionKnown=True, mapKnown=True, x=11, y=0, z=5)
        call = rpc.call

        def member(method, params, timeout=5):
            reply = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['owner'] = copy.deepcopy(self.owner)
            if method == 'buddy-quests.offer' and self.count_calls(method) == 2:
                revision = getattr(rpc, 'new_revision', '9')
                rpc.quest['offer']['revision'] = reply['state']['offer']['revision'] = revision
                if getattr(rpc, 'direct_panel', False):
                    rpc.quest.pop('offer')
                    rpc.quest['turnInOffer'] = dict(npcGuid=rpc.npc, questId=701, revision=revision,
                        source='requirements', canComplete=True, expiresInMs='10000')
                    reply['state'] = copy.deepcopy(rpc.quest)
            return reply

        rpc.call = member
        runner = self.runner(store)
        self.until(runner, lambda: runner.data['memory'].get('autoTodo'), limit=35)
        self.assertEqual(runner.data['memory']['autoTodo'][0]['kind'], 'hand_in')
        self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
        self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
        return runner

    def hide_offering_giver(self, runner):
        rpc = self.rpc
        discover = rpc.discover
        rpc.discover = lambda: rpc.quest.update(nearby=[])
        rpc.discover()
        for _ in range(6): runner.tick()
        rpc.discover = discover
        rpc.discover()
        self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
        self.assertFalse(runner.data['memory'].get('autoTodo'))

    def formation_member(self, store, yards):
        # Revisit after a real positive list was interrupted. The member has
        # settled in formation beside its leader, just out of interaction range.
        runner = self.member_offer_gap(store, movement=True)
        self.hide_offering_giver(runner)
        rpc = self.rpc
        rpc.pose.update(x=10-yards, revision='8')
        self.owner.update(x=10.2, aliveKnown=True, alive=True, movementFlagsKnown=True,
                          positionRevision='8', positionAgeMs=500)
        call, discover = rpc.call, rpc.discover

        def nearby():
            discover()
            row = rpc.quest['nearby'][0]
            if not row['canInteract']:
                row.update(blockedReason='questgiver_outside_conservative_range')
            rpc.nearby_creatures = [copy.deepcopy(row['creature'])]

        def observed(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                result.update(guidanceStatus='complete_corridor')
            elif method == 'buddy-actions.send_party_message':
                result['phase'] = 'transport_written'
            elif method == 'buddy-world.snapshot':
                result['self'].update(rpc.pose)
            elif method == 'buddy-actions.encounter_observation':
                result['party']['group'] = copy.deepcopy(call('buddy-party.state', {})['group'])
            return result

        rpc.discover, rpc.call = nearby, observed
        nearby()
        return runner

    def member_at_marker(self, store, yards, formation):
        runner = self.formation_member(store, yards)
        rpc = self.rpc
        # Translated geometry. Preserve the measured distances to the marker
        # and giver, including a small height difference at the giver.
        offset = math.sqrt(14.42**2 - .15**2)
        x = (yards**2 - formation**2 + offset**2 - .15**2) / (2 * offset)
        rpc.pose.update(x=10-x, y=math.sqrt(formation**2 - (offset-x)**2), z=5.15)
        point = dict(mapId=0, x=10-offset, y=0, z=5.15, objectiveIndex=-1)
        self.owner.update(x=point['x']+.27, z=point['z'])
        runner.data['memory']['poi']['701']['turnin'] = point
        discover = rpc.discover

        def nearby():
            discover()
            row = rpc.quest['nearby'][0]
            d = math.dist([rpc.pose[axis] for axis in 'xyz'], [10, 0, 5])
            row.update(distance=d, canInteract=d<=4)
            if d > 4: row['blockedReason'] = 'questgiver_outside_conservative_range'

        rpc.discover = nearby
        nearby()
        return runner

    def test_formation_member_closes_small_gap_once_and_waits_for_actual_reward(self):
        for gap, marker in ((5.3717, None), (5.6226, None), (4.2562, None),
                            (19.65, 5.50), (14.70, 5.22), (10.94, 4.19)):
            with self.subTest(yards=gap), host.Store(self.folder / str(gap)) as store:
                runner = self.member_at_marker(store, gap, marker) if marker else self.formation_member(store, gap)
                first = len(self.rpc.calls)
                with mock.patch.object(time, 'time', return_value=time.time()+11710) as clock:
                    for _ in range(24):
                        runner.tick()
                        if self.count_calls('buddy-quests.claim_reward'): break
                        clock.return_value += 3.2
                    calls = [m for m, _ in self.rpc.calls[first:]]
                    self.assertEqual(calls.count('buddy-actions.travel_to'), 1)
                    self.assertEqual(calls.count('buddy-actions.plan_route_leg'), 1)
                    self.assertEqual(calls.count('buddy-actions.release_interaction'), 1)
                    self.assertFalse(self.rpc.lease)
                    self.assertEqual(calls.count('buddy-quests.offer'), 1)
                    self.assertIn('buddy-quests.discover', calls[calls.index('buddy-actions.release_interaction')+1:
                                                             calls.index('buddy-quests.offer')])
                    self.assertEqual(calls.count('buddy-quests.turn_in'), 1)
                    self.assertEqual(calls.count('buddy-quests.claim_reward'), 1)
                    self.assertNotIn('701', runner.data['memory'].get('completed', {}))
                    self.rpc.confirm_reward()
                    self.until(runner, lambda: '701' in runner.data['memory'].get('completed', {}))
                    self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)

    def test_formation_member_binds_a_longer_step_to_its_own_reported_stop(self):
        for reason in ('foreign', 'wrong point', 'leader elsewhere', 'unreported', 'withdrawn', 'changed', 'stale'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                runner = self.member_at_marker(store, 19.65, 5.50)
                rpc = self.rpc
                pin = runner.data['memory']['poi']['701']
                if reason == 'foreign': pin['sessionId'] = 'other'
                if reason == 'wrong point': pin['turnin']['objectiveIndex'] = 0
                if reason == 'leader elsewhere': self.owner['x'] += 4
                with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                    if reason in ('withdrawn', 'changed', 'stale'):
                        self.until(runner, lambda: rpc.lease)
                        memory = runner.data['memory']
                        if reason == 'changed': memory['poi']['701']['turnin']['x'] += .5
                        if reason == 'withdrawn': memory['toldParty']['701']['kind'] = 'DONE'
                        if reason == 'stale': memory['toldParty']['701']['at'] -= 301
                        self.until(runner, lambda: not rpc.lease)
                        self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                    else:
                        for _ in range(10):
                            if reason == 'unreported':
                                runner.data['memory']['toldParty']['701'] = dict(kind='DONE', at=clock.return_value)
                            runner.tick()
                        self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)

    def test_formation_member_requires_its_exact_written_marker_but_keeps_report_pacing(self):
        for mode in ('refused', 'uncertain', 'phase only', 'flag only', 'other visit', 'replaced', 'moved', 'lost'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                runner = self.member_at_marker(store, 19.65, 5.50)
                rpc, call = self.rpc, self.rpc.call
                sends = 0

                def changed(method, params, timeout=5):
                    nonlocal sends
                    if method != 'buddy-actions.send_party_message' or not params['body'].startswith('TURNIN|'):
                        return call(method, params, timeout)
                    sends += 1
                    if mode == 'refused':
                        raise host.RPCRejected(method, 'offline', 1, -32000, 'scope changed',
                            dict(module='buddy-actions', method='send_party_message', grpc_status='FailedPrecondition'))
                    result = call(method, params, timeout)
                    if mode == 'lost': raise host.Error('rpc_result_unconfirmed')
                    if mode == 'uncertain': result.update(phase='transport_unconfirmed', transportWritten=False)
                    if mode == 'phase only': result.pop('transportWritten')
                    if mode == 'flag only': result.pop('phase')
                    if mode == 'other visit': result['visitId'] = '6'
                    if mode == 'replaced': result['selfGuid'] = '99'
                    return result

                rpc.call = changed
                with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                    self.until(runner, lambda: sends)
                    runner.tick()
                    if mode == 'moved':
                        runner.data['memory']['poi']['701']['turnin']['x'] -= .4
                    pending = copy.deepcopy(runner.data['pending'])
                    for _ in range(10):
                        clock.return_value += 3.2
                        runner.tick()
                    self.assertEqual(sends, 1)
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                    self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                    self.assertEqual(bool(pending), mode == 'lost')
                    self.assertEqual(runner.data['pending'], pending)

    def test_formation_member_waits_briefly_for_a_fresh_leader_before_the_first_plan(self):
        for refresh in (6, 8, None, 'age only', 'too late'):
            with self.subTest(refresh=refresh), host.Store(self.folder / str(refresh)) as store:
                runner = self.formation_member(store, 5.3717) if refresh == 6 else self.member_at_marker(store, 19.65, 5.5)
                refresh_tick = {'age only': 6, 'too late': 10}.get(refresh, refresh)
                with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                    for i in range(24):
                        age = i
                        if refresh_tick and i >= refresh_tick:
                            if refresh != 'age only': self.owner['positionRevision'] = str(9+i//4)
                            age = i % 4
                        self.owner['positionAgeMs'] = 500+3200*age
                        runner.tick()
                        clock.return_value += 3.2
                        if self.count_calls('buddy-quests.claim_reward'): break
                expected = int(refresh in (6, 8))
                for method in ('plan_route_leg', 'acquire_interaction', 'travel_to', 'release_interaction'):
                    self.assertEqual(self.count_calls('buddy-actions.' + method), expected)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1+expected)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), expected)
                if not expected:
                    self.assertFalse(runner.data['memory']['movementHold'].get('token'))
                    self.assertEqual(len(runner.data['pending']), 0)

    def test_formation_member_keeps_the_approved_step_across_the_preplan_cutoff(self):
        # The refresh is received at +12.8 s. Only the plan reply straddles
        # +14 s. Simulate normal follow the instant the hold is released.
        for mode in ('before', 'after', 'slow', 'plan changed', 'grant changed'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                runner = self.member_at_marker(store, 19.65, 5.50)
                rpc, call = self.rpc, self.rpc.call
                expiry = None

                def timed(method, params, timeout=5):
                    nonlocal expiry
                    reply = call(method, params, timeout)
                    if method == 'buddy-actions.acquire_movement':
                        expiry = clock.return_value + 30
                    if method == 'buddy-actions.status' and reply.get('movementOwner', {}).get('active'):
                        remaining = expiry - clock.return_value
                        if remaining > 0: reply['movementOwner']['remainingMs'] = round(1000*remaining)
                        else: reply['movementOwner'] = dict(revision='2')
                    if method == 'buddy-actions.release_movement' and self.count_calls('buddy-actions.travel_to'):
                        rpc.pose.update(x=4, y=0, z=5, revision='17')
                    return reply

                rpc.call = timed
                with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                    for i in range(24):
                        self.owner['positionAgeMs'] = 500+3200*(i if i<8 else i-8)
                        if i >= 8: self.owner['positionRevision'] = '10'
                        runner.tick()
                        if (i,mode) in ((8,'plan changed'),(9,'grant changed')):
                            leg = runner.data['memory']['stack'][-1]
                            self.assertEqual(leg['kind'], 'travel')
                            leg['localScope'] = 'replaced'
                        clock.return_value += {('before',8):1.19, ('after',8):1.21}.get((mode,i),3.2)
                        if self.count_calls('buddy-quests.claim_reward'): break
                success = int(mode in ('before','after','slow'))
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(mode != 'plan changed'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), success)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), success)
                self.assertFalse(rpc.lease or runner.data['pending'])

    def test_formation_member_needs_range_only_refusal_and_a_stationary_meeting(self):
        for cause in ('too far', 'another refusal', 'moving', 'old sighting', 'off floor', 'no witness'):
            with self.subTest(cause=cause), host.Store(self.folder / cause) as store:
                runner = self.formation_member(store, 6.01 if cause == 'too far' else 5.3717)
                rpc = self.rpc
                if cause == 'moving': self.owner.update(movementFlags=1)
                if cause == 'old sighting': self.owner.update(positionAgeMs=15001)
                if cause == 'off floor': self.owner.update(z=9)
                discover = rpc.discover

                def observed():
                    discover()
                    if cause == 'another refusal':
                        rpc.quest['nearby'][0]['blockedReason'] = 'moving_questgiver_position_stale'
                    if cause == 'no witness': rpc.nearby_creatures = []

                rpc.discover = observed
                with mock.patch.object(time, 'time', return_value=time.time()+65):
                    for _ in range(9): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                self.assertIn('missed', runner.data['memory']['browsed'][rpc.npc])

    def test_formation_member_failed_plan_spends_only_the_walk_not_a_later_local_inquiry(self):
        with host.Store(self.folder / 'blocked') as store:
            runner = self.formation_member(store, 5.3717)
            rpc, call = self.rpc, self.rpc.call

            def blocked(method, params, timeout=5):
                value = call(method, params, timeout)
                if method == 'buddy-actions.plan_route_leg':
                    value['unwalkedEdge'] = dict(rise=2)
                return value

            rpc.call = blocked
            with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg'))
                for _ in range(12):
                    runner.tick()
                    clock.return_value += 3.2
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                rpc.pose.update(x=8, revision='9')
                rpc.discover()
                for _ in range(16):
                    runner.tick()
                    if self.count_calls('buddy-quests.offer') == 2: break
                    clock.return_value += 3.2
                self.assertEqual(self.count_calls('buddy-quests.offer'), 2)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_formation_member_rechecks_before_walking_and_releases_unused_custody(self):
        for reason in ('edge', 'long', 'visit', 'leader', 'roster', 'moved', 'quest', 'expired',
                       'hold replaced', 'in combat', 'lost flag', 'spline', 'stale mover', 'leader stale'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                runner = self.formation_member(store, 5.6226)
                rpc = self.rpc
                call = rpc.call

                def changed(method, params, timeout=5):
                    value = call(method, params, timeout)
                    if method == 'buddy-actions.plan_route_leg':
                        if reason == 'edge': value.update(unwalkedEdge=dict(rise=2))
                        if reason == 'long': value.update(pathLength=13)
                        if reason == 'visit': rpc.visit_id = '6'
                    if method == 'buddy-actions.acquire_interaction':
                        if reason == 'leader': self.owner.update(x=10.5, positionRevision='9')
                        if reason == 'roster': rpc.extra_members[-1] = '92'
                        if reason == 'moved': rpc.pose.update(revision='9')
                        if reason == 'quest': rpc.quest['questLog'][0] = {}
                        if reason == 'expired': clock.return_value += 20
                        if reason == 'in combat': rpc.nearby_creatures[0]['unitFlags'] = 0x80000
                        if reason == 'lost flag': rpc.nearby_creatures[0]['npcFlags'] = 0
                        if reason == 'spline': rpc.nearby_creatures[0]['movementFlags'] = 0x08000000
                        if reason == 'stale mover': rpc.nearby_creatures[0].update(movementFlags=1, positionAgeMs=1501)
                        if reason == 'leader stale': self.owner['positionAgeMs'] = 19600
                    if reason == 'hold replaced' and method == 'buddy-actions.status' and rpc.lease:
                        value['movementOwner']['revision'] = '18'
                    return value

                rpc.call = changed
                with mock.patch.object(time, 'time', return_value=time.time()+65) as clock:
                    self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg'))
                    self.until(runner, lambda: len(runner.data['memory']['stack']) == 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'),
                                 int(reason not in ('edge', 'long', 'visit')))
                self.assertFalse(rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)

    def test_formation_member_does_not_repeat_a_partial_or_lost_approach(self):
        for cause in ('partial', 'lost', 'rediscovery', 'claim'):
            directory = self.folder / cause
            with self.subTest(cause=cause), host.Store(directory) as store:
                runner = self.formation_member(store, 4.2562)
                rpc = self.rpc
                call = rpc.call

                def interrupted(method, params, timeout=5):
                    value = call(method, params, timeout)
                    if method == 'buddy-actions.travel_to':
                        if cause == 'partial':
                            rpc.pose.update(x=9)
                            value.update(position=copy.deepcopy(rpc.pose), reason='exploration_navigation_unavailable')
                        if cause == 'lost': raise host.Error('rpc_result_unconfirmed')
                    if method == 'buddy-quests.discover' and self.count_calls('buddy-actions.travel_to'):
                        if cause == 'rediscovery': value['nearby'] = []
                    if method == 'buddy-quests.turn_in' and cause == 'claim': rpc.group_guid = '901'
                    return value

                rpc.call = interrupted
                with mock.patch.object(time, 'time', return_value=time.time()+65):
                    self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
                    if cause == 'lost': reservation = runner.data['pending'][0]['id']
                    for _ in range(12): runner.tick()
                if cause == 'partial':
                    rpc.discover()
                    with mock.patch.object(time, 'time', return_value=time.time()+130):
                        for _ in range(12): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(cause != 'lost'))
                self.assertEqual(self.count_calls('buddy-quests.offer'), 2 if cause == 'claim' else 1)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
            if cause == 'lost':
                with host.Store(directory) as store:
                    rpc.visit_id = '9'
                    runner = self.runner(store)
                    for _ in range(3): runner.tick()
                    self.assertEqual(runner.data['pending'][0]['id'], reservation)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)

    def test_member_revisits_an_unsubmitted_hand_in_only_after_a_fresh_offer(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.member_offer_gap(store)
            rpc = self.rpc
            self.hide_offering_giver(runner)
            now = time.time()
            with mock.patch.object(time, 'time', return_value=now + 25):
                for _ in range(6): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
            with mock.patch.object(time, 'time', return_value=now + 61):
                for _ in range(21):
                    runner.tick()
                    if self.count_calls('buddy-quests.turn_in'): break
                self.assertEqual(self.count_calls('buddy-quests.offer'), 2)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 1)
                self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'))
                self.assertNotIn('701', runner.data['memory'].get('completed', {}))
                rpc.confirm_reward()
                self.until(runner, lambda: '701' in runner.data['memory'].get('completed', {}))
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)
                self.until(runner, lambda: any(m.startswith('DONE|701|') for m in rpc.sent_messages))
            self.assertGreaterEqual(len([m for m in rpc.sent_messages if m.startswith('TURNIN|701|')]), 2)

    def test_interrupted_offer_cannot_infer_a_hand_in_or_send_a_third_inquiry(self):
        for change in ('negative', 'unrelated_pickup', 'stale_reply', 'visit_changed', 'lost_again'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                runner = self.member_offer_gap(store)
                self.hide_offering_giver(runner)
                now = time.time()
                if change == 'negative':
                    self.rpc.offer_quests = [dict(questId=703, icon=4, available=False)]
                elif change == 'unrelated_pickup':
                    self.rpc.offer_quests = [dict(questId=702, icon=2, available=True)]
                elif change == 'stale_reply':
                    self.rpc.new_revision = '8'
                with mock.patch.object(time, 'time', return_value=now + 61):
                    self.until(runner, lambda: self.count_calls('buddy-quests.offer') == 2)
                    if change == 'visit_changed':
                        self.rpc.visit_id = '7'
                    if change == 'lost_again':
                        self.until(runner, lambda: runner.data['memory'].get('autoTodo'))
                        self.hide_offering_giver(runner)
                    for _ in range(6): runner.tick()
                with mock.patch.object(time, 'time', return_value=now + 130):
                    for _ in range(12): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.offer'), 2)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
                self.assertEqual(self.count_calls('buddy-quests.accept'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_interrupted_offer_needs_proof_and_an_eligible_local_meeting(self):
        for change in ('legacy', 'wrong_read', 'new_visit', 'away', 'leader_gone'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                runner = self.member_offer_gap(store)
                memory = runner.data['memory']
                if change == 'legacy':
                    memory['autoTodo'][0].pop('list', None)
                elif change == 'wrong_read':
                    memory['browsed'][self.rpc.npc]['offerRevision'] = '21'
                self.hide_offering_giver(runner)
                if change == 'new_visit':
                    self.rpc.visit_id = '6'
                elif change == 'away':
                    self.rpc.giver_x = 18
                    self.rpc.discover()
                elif change == 'leader_gone':
                    self.owner.update(present=False)
                with mock.patch.object(time, 'time', return_value=time.time() + 65):
                    for _ in range(11): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_interrupted_offer_keeps_an_uncertain_inquiry_across_reopen(self):
        directory = self.folder / 'state'
        with host.Store(directory) as store:
            runner = self.member_offer_gap(store)
            self.hide_offering_giver(runner)
            call = self.rpc.call

            def unknown(method, params, timeout=5):
                reply = call(method, params, timeout)
                if method == 'buddy-quests.offer':
                    raise host.Error('rpc_result_unconfirmed')
                return reply

            self.rpc.call = unknown
            with mock.patch.object(time, 'time', return_value=time.time() + 65):
                self.until(runner, lambda: runner.data['pending'])
                receipt = runner.data['pending'][0]['id']
        with host.Store(directory) as store, mock.patch.object(time, 'time', return_value=time.time() + 150):
            runner = self.runner(store)
            for _ in range(5): runner.tick()
            self.assertEqual(runner.data['pending'][0]['id'], receipt)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 2)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_local_recheck_keeps_every_discovery_bound_before_the_next_press(self):
        cases = [(stage, change) for stage in ('browse', 'hand_in')
                 for change in ('visit', 'leader', 'group', 'guid', 'move')]
        for stage, change in cases + [('panel', 'visit'), ('panel', 'move')]:
            with self.subTest(stage=stage, change=change), host.Store(self.folder / (stage + change)) as store:
                runner = self.member_offer_gap(store)
                rpc = self.rpc
                self.hide_offering_giver(runner)
                rpc.direct_panel = stage == 'panel'
                before = 1 if stage == 'browse' else 2
                with mock.patch.object(time, 'time', return_value=time.time() + 65):
                    self.until(runner, lambda: runner.data['phase'] == 'discovering_actual_giver'
                               and self.count_calls('buddy-quests.offer') == before, limit=28)
                    if change == 'visit':
                        rpc.visit_id = '6'
                    elif change == 'leader':
                        self.owner.update(present=False)
                    elif change == 'group':
                        rpc.group_guid = '901'
                    elif change == 'guid':
                        rpc.npc = str(int(rpc.npc) + 1)
                        rpc.discover()
                    else:
                        rpc.giver_x = 18
                        rpc.discover()
                    runner.tick()
                    self.assertEqual(self.count_calls('buddy-quests.offer'), before)
                    self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                    self.assertEqual(len(runner.data['memory']['stack']), 1)
                    # A different visible giver remains eligible through a
                    # separate ordinary discovery, never the old child.
                    start = len(rpc.calls)
                    for _ in range(2): runner.tick()
                    if change == 'guid':
                        fresh = [(m, p.get('npcGuid')) for m, p in rpc.calls[start:]
                                 if m in ('buddy-quests.discover', 'buddy-quests.offer')]
                        self.assertEqual(fresh, [('buddy-quests.discover', None), ('buddy-quests.offer', rpc.npc)])
                        self.assertNotIn('localOffer', runner.data['memory']['stack'][-1]['data'])
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-quests.offer'), before + int(change == 'guid'))
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)

    def test_missed_recheck_cannot_erase_the_original_read(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.member_offer_gap(store)
            self.hide_offering_giver(runner)
            now = time.time()
            with mock.patch.object(time, 'time', return_value=now + 65):
                self.until(runner, lambda: runner.data['phase'] == 'discovering_actual_giver')
                self.rpc.quest['nearby'] = []
                runner.tick()
            for elapsed in (136, 207, 420):
                with mock.patch.object(time, 'time', return_value=now + elapsed):
                    self.rpc.discover()
                    for _ in range(10): runner.tick()
                    self.assertEqual(runner.data['memory']['browsed'][self.rpc.npc]['offerRevision'], '8')
                    self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                    self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            # A genuinely changed log still makes the giver interesting.
            self.rpc.quest['questLogRevision'] = '2'
            with mock.patch.object(time, 'time', return_value=now + 425):
                self.until(runner, lambda: self.count_calls('buddy-quests.offer') == 2)

    def test_local_recheck_keeps_a_claim_already_sent_when_ownership_changes(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.member_offer_gap(store)
            self.hide_offering_giver(runner)
            self.rpc.direct_panel = self.rpc.fail_claim = True
            with mock.patch.object(time, 'time', return_value=time.time() + 65):
                self.until(runner, lambda: runner.data['pending'], limit=35)
                receipt = runner.data['pending'][0]['id']
                self.rpc.leader = '90'
                for _ in range(5): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 1)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)
                self.assertEqual(runner.data['pending'][0]['id'], receipt)
                self.assertNotIn('701', runner.data['memory'].get('completed', {}))

    def test_local_recheck_requires_its_actual_discovery_and_turn_in_replies(self):
        for change in ('foreign', 'absent', 'wrong_body', 'old_panel', 'refusal'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                runner = self.member_offer_gap(store)
                self.hide_offering_giver(runner)
                rpc = self.rpc
                call = rpc.call

                def changed(method, params, timeout=5):
                    reply = call(method, params, timeout)
                    # Current state still displays an eligible NPC and a valid
                    # panel. Only the reply to this new action is inconsistent.
                    if method == 'buddy-quests.discover' and self.count_calls('buddy-quests.offer') == 2:
                        if change == 'foreign':
                            reply['sessionId'] = 'other'
                        elif change == 'absent':
                            reply['nearby'] = []
                    if method == 'buddy-quests.turn_in':
                        if change == 'wrong_body':
                            reply['state']['sessionId'] = 'other'
                        elif change == 'old_panel':
                            reply['state']['turnInOffer']['revision'] = '2'
                        elif change == 'refusal':
                            reply['transportWritten'] = reply['serverResponseReceived'] = False
                    return reply

                rpc.call = changed
                with mock.patch.object(time, 'time', return_value=time.time() + 65):
                    self.until(runner, lambda: self.count_calls('buddy-quests.offer') == 2)
                    for _ in range(9): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), int(change not in ('foreign', 'absent')))
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_auto_leader_skips_inapplicable_giver_work_for_other_trip(self):
        for change in ('remote', 'incomplete', 'deferred'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.rpc = Endpoint()
                runner = self.browsed_giver_with_other_trip(store)
                if change == 'remote':
                    self.rpc.giver_x = 200
                    self.rpc.discover()
                elif change == 'deferred':
                    runner.data['memory']['deferredQuests'] = {'hand_in:701': dict(retryAfter=time.time() + 60)}
                else:
                    self.rpc.quest['questLog'][0]['complete'] = False
                self.until(runner, lambda: self.rpc.pose['x'] == -60, limit=25)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def final_turnin(self, source):
        self.rpc = Endpoint()
        self.auto_goal()
        if source == 'reported':
            self.rpc.quest['questLog'] = [{} for _ in range(25)]
            self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=0,
                fields=['TURNIN', '54', '0', '-60', '0', '5'])]
        else:
            self.rpc.quest['questLog'][0] = dict(questId=7, complete=True)
            if source == 'solo':
                self.rpc.group_guid = None

    def member_turnin_stop(self, change=None):
        self.final_turnin('reported')
        rpc = self.rpc
        rpc.party_messages[0]['ageMs'] = 500
        rpc.party_messages.append(dict(senderGuid='88', sequence='2', ageMs=1500,
                                       fields=['TURNIN', '55', '0', '-190', '0', '5']))
        rpc.member_pose = dict(guid='88', present=True, positionKnown=True, x=-74, y=0, z=5)
        if change:
            rpc.member_pose.update(change)
        base = rpc.call

        def call(method, params, timeout=5):
            reply = base(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['nearbyPlayers'] = [rpc.member_pose.copy()]
            return reply
        rpc.call = call

    def paid_marker(self, store):
        self.member_turnin_stop()
        rpc = self.rpc
        rpc.member_pose.update(mapKnown=True, mapId=0, x=-65.222, y=0, z=5,
                               aliveKnown=True, alive=True, positionRevision='8', positionAgeMs=2000)
        runner = self.runner(store)
        self.until(runner, lambda: runner.data['memory'].get('turninVisit'))
        visit = runner.data['memory']['turninVisit']
        self.assertEqual(rpc.pose['x'], -60)
        rpc.giver_x = -60 + 14.427
        rpc.quest['nearby'] = []
        rpc.discover()
        body = rpc.quest['nearby'][0]['creature']
        rpc.nearby_creatures = [copy.deepcopy(body)]
        base = rpc.call

        def reply(method, params, timeout=5):
            out = base(method, params, timeout)
            if method == 'buddy-actions.encounter_observation':
                out['party']['group'] = base('buddy-party.state', {})['group']
            if method == 'buddy-actions.plan_route_leg':
                out.update(guidanceStatus='complete_corridor')
                if getattr(rpc, 'bad_route', False):
                    out.update(unwalkedEdge={'rise': 2})
            if method == 'buddy-quests.discover':
                for row in out['nearby'] + rpc.quest['nearby']:
                    if not row['canInteract']:
                        row['blockedReason'] = 'questgiver_outside_conservative_range'
            return out
        rpc.call = reply
        memory = runner.data['memory']
        memory['completed'] = {'54': dict(status='REWARD_CONFIRMED', questId=54, npcGuid=rpc.npc,
                                          serverRewardObserved=True, logRemovalConfirmed=True)}
        memory['discoveredAt'] = visit['at']-11
        memory['browsed'] = {rpc.npc: dict(offerRevision='7', revision=rpc.quest['questLogRevision'],
                                          level=0, complete='0:0:0')}
        return runner, visit['at']

    def test_paid_marker_brings_followers_to_the_seen_giver_once_inside_original_wait(self):
        with host.Store(self.folder / 'seen') as store:
            runner, at = self.paid_marker(store)
            with mock.patch.object(time, 'time', return_value=at) as clock:
                for i in range(21):
                    clock.return_value = at + i*3.2
                    runner.tick()
                self.assertEqual([round(p['x'], 3) for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'],
                                 [-60, -45.573])
                self.assertEqual(runner.data['memory']['turninVisit']['at'], at)
                self.assertFalse(self.rpc.lease or runner.data['pending'])
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
                clock.return_value = at + 75
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3, limit=5)
                self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'][-1], -190)

    def test_paid_marker_rechecks_before_movement_and_releases_unused_lease(self):
        for mode in ('changed visit', 'group', 'npc', 'changed request', 'done', 'release age',
                     'peer close', 'gone', 'busy', 'foreign pose', 'npc flag', 'expired'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                runner, at = self.paid_marker(store)
                rpc = self.rpc
                with mock.patch.object(time, 'time', return_value=at+2) as clock:
                    self.until(runner, lambda: bool(rpc.lease), limit=6)
                    if mode == 'changed visit': rpc.visit_id = '6'
                    if mode == 'group': rpc.extra_members = ['89']
                    if mode == 'npc': rpc.nearby_creatures[0]['x'] += .5
                    if mode in ('changed request', 'done'): rpc.party_messages[0].update(sequence='3', ageMs=0)
                    if mode == 'changed request': rpc.party_messages[0]['fields'][3] = '-100'
                    if mode == 'done': rpc.party_messages[0]['fields'] = ['DONE', '54', '0']
                    if mode == 'release age': rpc.member_pose['positionAgeMs'] = 15001
                    if mode == 'peer close': rpc.member_pose['x'] = rpc.giver_x
                    if mode == 'gone': rpc.member_pose['present'] = False
                    if mode == 'busy': rpc.quest['actionInFlight'] = True
                    if mode == 'foreign pose': rpc.pose['revision'] = '7'
                    if mode == 'npc flag': rpc.nearby_creatures[0]['npcFlags'] = 0
                    if mode == 'expired': clock.return_value = at + 75
                    runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertFalse(rpc.lease or runner.data['pending'])
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)

    def test_paid_marker_needs_reward_discovery_and_complete_route(self):
        for mode in ('quest', 'giver', 'removal', 'reward', 'roster', 'edge', 'stale', 'floor'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                runner, at = self.paid_marker(store)
                receipt = runner.data['memory']['completed']['54']
                if mode == 'quest': receipt['questId'] = 53
                if mode == 'giver': receipt['npcGuid'] = '411'
                if mode == 'removal': receipt['logRemovalConfirmed'] = False
                if mode == 'reward': receipt['serverRewardObserved'] = False
                if mode == 'roster': self.rpc.member_offline = True
                if mode == 'edge': self.rpc.bad_route = True
                if mode == 'stale': self.rpc.member_pose['positionInferred'] = True
                if mode == 'floor': self.rpc.nearby_creatures[0]['z'] += 3
                if mode == 'roster': self.rpc.party_messages.pop()
                with mock.patch.object(time, 'time', return_value=at+1):
                    for _ in range(6): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1+int(mode=='edge'))
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_paid_marker_keeps_unconfirmed_travel_across_reload_and_withdrawal(self):
        with host.Store(self.folder / 'lost') as store:
            runner, at = self.paid_marker(store)
            rpc, orig = self.rpc, self.rpc.call

            def lost(method, params, timeout=5):
                result = orig(method, params, timeout)
                if method == 'buddy-actions.travel_to': raise host.Error('rpc_result_unconfirmed')
                return result
            rpc.call = lost
            with mock.patch.object(time, 'time', return_value=at+2) as clock:
                self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 2)
                pending = copy.deepcopy(runner.data['pending'])
                self.assertEqual(len(pending), 1)
                runner = self.runner(store)
                rpc.party_messages.clear()
                clock.return_value = at+80
                for _ in range(3): runner.tick()
                self.assertEqual(runner.data['pending'], pending)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertTrue(rpc.lease)

    def test_wait_at_members_turnin_ends_on_done_or_changed_report(self):
        for case in ('done', 'corrected', 'departed', 'offline', 'visit', 'group', 'moved', 'elapsed'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.member_turnin_stop()
                runner = self.runner(store)
                self.until(runner, lambda: runner.data['memory'].get('turninVisit'), limit=30)
                arrival = runner.data['memory']['turninVisit']['at']
                clocks = {key: runner.data['memory'][key]['since'] for key in ('progress', 'parentProgress')}
                runner = self.runner(store)
                with mock.patch.object(time, 'time', return_value=arrival + 55):
                    # A repeat is not a new arrival. Allow time for the actual
                    # member to walk from the map marker, browse and claim.
                    self.rpc.party_messages[0].update(sequence='3', ageMs=0)
                    for _ in range(4):
                        runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                    self.assertEqual(runner.data['phase'], 'waiting_for_member_turnin')
                    self.assertEqual(runner.data['memory']['parentProgress']['status'], 'paused')
                    for key, since in clocks.items():
                        self.assertEqual(runner.data['memory'][key]['since'], since)
                    self.assertFalse(runner.data['memory'].get('health'))
                    self.assertFalse(self.rpc.lease)
                    self.assertFalse(runner.data['pending'])
                if case == 'done':
                    self.rpc.party_messages.append(dict(senderGuid='88', sequence='4', ageMs=0,
                                                         fields=['DONE', '54', '0']))
                elif case == 'corrected':
                    self.rpc.party_messages[0].update(sequence='4', fields=['TURNIN', '54', '0', '-210', '0', '5'])
                elif case == 'departed':
                    self.rpc.member_pose.update(present=False)
                elif case == 'offline':
                    self.rpc.member_offline = True
                elif case == 'visit':
                    self.rpc.visit_id = '2'
                elif case == 'group':
                    self.rpc.group_guid = '777'
                elif case == 'moved':
                    self.rpc.pose['x'] = -85
                with mock.patch.object(time, 'time', return_value=arrival + (75 if case == 'elapsed' else 56)):
                    runner.tick()
                    self.assertNotEqual(runner.data['phase'], 'waiting_for_member_turnin')
                    if case in ('done', 'corrected', 'elapsed'):
                        self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
                        plan = [p for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'][-1]
                        self.assertEqual(plan['x'], -210 if case == 'corrected' else -190)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)

    def test_giver_discovery_during_member_turnin_preserves_progress_clocks(self):
        for case in ('elapsed', 'departed', 'unverified'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.member_turnin_stop()
                runner = self.runner(store)
                self.until(runner, lambda: runner.data['memory'].get('turninVisit'), limit=30)
                memory = runner.data['memory']
                arrival = memory['turninVisit']['at']
                clocks = {key: memory[key]['since'] for key in ('progress', 'parentProgress')}

                def check(offset, phase, status, fault=None):
                    with mock.patch.object(time, 'time', return_value=arrival + offset):
                        runner.tick()
                    m = runner.data['memory']
                    self.assertEqual(runner.data['phase'], phase)
                    self.assertEqual(m['parentProgress']['status'], status)
                    self.assertEqual((m.get('health') or {}).get('code'), fault)
                    for key, since in clocks.items():
                        self.assertEqual(m[key]['since'], since)

                check(32, 'discovering_nearby_givers', 'dispatch')
                check(34, 'nearby_givers_discovered', 'waiting')
                check(36, 'waiting_for_member_turnin', 'paused')
                if case == 'unverified':
                    uncertain = dict(self.rpc.actions(), motionUnconfirmed=True)
                    with mock.patch.object(self.rpc, 'actions', return_value=uncertain):
                        check(48, 'discovering_nearby_givers', 'unverified', 'stalled')
                        check(50, 'nearby_givers_discovered', 'unverified', 'stalled')
                else:
                    check(74, 'discovering_nearby_givers', 'dispatch')
                    if case == 'departed':
                        self.rpc.member_pose['present'] = False
                    check(75 if case == 'elapsed' else 74.5, 'nearby_givers_discovered', 'waiting', 'stalled')

    def test_member_turnin_requires_a_nearby_member_on_the_same_floor(self):
        for i, change in enumerate((dict(positionKnown=False), dict(present=False), dict(z=65), dict(guid='90'))):
            with self.subTest(change=change), host.Store(self.folder / str(i)) as store:
                self.member_turnin_stop(change)
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2, limit=30)
                self.assertFalse(self.rpc.lease)

    def mine_leg(self, mode='partial'):
        # A long lead objective, distinct from both a turn-in and a regroup.
        self.rpc = rpc = Endpoint()
        rpc.extra_members = ['89', '90', '91']
        rpc.pose.update(x=-9600.539, y=136.03954, z=56.484245)
        rpc.quest['questLog'][0] = dict(questId=60)
        self.goal['params'].update(targetQuestIds=[60], objectives=[
            dict(questId=60, mapId=0, x=-9821.469, y=215.5862, z=16.341442, radiusYards=34, entries=[40, 475])])
        rpc.plan_endpoints = [dict(x=-9736.79, y=191.84952, z=50.33678)]
        if mode == 'detour':
            rpc.plan_endpoints = [dict(x=-9510, y=135, z=56)]
        rpc.moving = False
        call = rpc.call

        def corrected(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-actions.status':
                value['moving'] = rpc.moving
            if method == 'buddy-world.snapshot':
                value['self']['mapId'] = getattr(rpc, 'world_map', 0)
            if method == 'buddy-actions.plan_route_leg':
                rpc.path_length = value['pathLength']
                rpc.endpoint_distance = math.sqrt(sum((value['start'][k] - value['endpoint'][k])**2 for k in ('x', 'y', 'z')))
            if method == 'buddy-actions.travel_to' and self.count_calls(method) == 1:
                if mode == 'unknown':
                    raise host.Error('rpc_result_unconfirmed')
                if mode != 'arrived':
                    rpc.pose.update(x=-9734.58, y=191.18, z=50.34)
                    if mode == 'stationary':
                        rpc.pose.update(x=-9600.539, y=136.03954, z=56.484245)
                    if mode == 'detour':
                        rpc.pose.update(x=-9520, y=135, z=56)
                    value = dict(rpc.actions(), reason='exploration_movement_prewrite_refused')
                    if mode == 'foreign':
                        value['selfGuid'] = '99'
                    if mode == 'uncertain':
                        value['motionUnconfirmed'] = True
            if method == 'buddy-actions.release_interaction' and self.count_calls(method) == 1 and self.count_calls('buddy-actions.travel_to'):
                rpc.pose.update(x=-9730.9, y=189.7, z=50.5, revision='7')
                if mode == 'detour':
                    rpc.pose.update(x=-9525, y=135, z=56)
                if mode == 'no progress':
                    rpc.pose.update(x=-9600.539, y=136.03954, z=56.484245)
                if mode == 'stale':
                    rpc.pose.update(revision='5')
            return value

        rpc.call = corrected

    def test_mission_keeps_partial_progress_through_settlement(self):
        # Travel 958 stopped 2.31 yd short, then corrected to 6.27 yd short.
        for mode in ('partial', 'arrived'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.mine_leg(mode)
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                self.rpc.moving = True
                for _ in range(2):
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'travel_waiting_for_safe_idle')
                    self.assertFalse(self.rpc.lease or runner.data['pending'])
                    self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                self.rpc.moving = False
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
                plans = [params for method, params in self.rpc.calls if method == 'buddy-actions.plan_route_leg']
                self.assertEqual([(p['expectedPositionRevision'], p['x']) for p in plans], [('5', -9821.469), ('7', -9821.469)])
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(runner.data['memory']['verifiedPartialLegs'], 1)
                self.assertFalse(runner.data['memory'].get('completed'))
                self.until(runner, lambda: self.rpc.events)
                self.assertEqual(self.rpc.events[0]['value']['entries'], [40, 475])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)

    def test_mission_declines_stale_unknown_or_unchanged_motion(self):
        for mode in ('foreign', 'uncertain', 'stationary', 'no progress', 'detour', 'stale', 'unknown'):
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.mine_leg(mode)
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
                if mode == 'unknown':
                    pending = copy.deepcopy(runner.data['pending'])
                    self.assertTrue(pending)
                    runner = self.runner(store)
                    for _ in range(3):
                        runner.tick()
                    self.assertEqual(runner.data['pending'], pending)
                    self.assertTrue(self.rpc.lease)
                else:
                    self.until(runner, lambda: (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:60'))
                    self.assertFalse(self.rpc.lease)
                self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                self.assertFalse(self.rpc.events)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_mission_keeps_the_original_party_visit_and_quest(self):
        for when in ('acquire', 'settle'):
            for change in ('leader', 'group', 'roster', 'visit', 'world map', 'complete'):
                with self.subTest(when=when, change=change), host.Store(self.folder / when / change) as store:
                    self.mine_leg()
                    runner = self.runner(store)
                    self.until(runner, lambda: self.rpc.lease)
                    token = self.rpc.lease
                    if when == 'settle':
                        self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                        self.rpc.moving = True
                        runner.tick()
                        self.assertEqual(runner.data['phase'], 'travel_waiting_for_safe_idle')
                        self.rpc.moving = False
                    if change == 'leader':
                        self.rpc.leader = '88'
                    elif change == 'group':
                        self.rpc.group_guid = '901'
                    elif change == 'roster':
                        self.rpc.extra_members.pop()
                    elif change == 'visit':
                        self.rpc.visit_id = '6'
                    elif change == 'world map':
                        self.rpc.world_map = 1
                    else:
                        self.rpc.quest['questLog'][0]['complete'] = True
                    self.until(runner, lambda: runner.data['phase'] == 'objective_changed', limit=3)
                    self.assertEqual([p['token'] for m, p in self.rpc.calls if m == 'buddy-actions.release_interaction'], [token])
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), int(when == 'settle'))
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                    self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                    self.assertFalse(self.rpc.events)

    def test_mission_wait_has_a_deadline_after_release(self):
        for late_idle in (False, True):
            with self.subTest(late_idle=late_idle), host.Store(self.folder / str(late_idle)) as store:
                self.mine_leg()
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                self.rpc.moving = True
                runner.tick()
                self.assertEqual(runner.data['phase'], 'travel_waiting_for_safe_idle')
                self.rpc.moving = not late_idle
                with mock.patch.object(time, 'time', return_value=time.time() + 16):
                    self.until(runner, lambda: (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:60'), limit=4)
                self.assertEqual(runner.data['memory']['deferredQuests']['quest_objective:60']['reason'], 'travel_settle_timeout')
                self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                self.assertFalse(self.rpc.lease or self.rpc.events)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_mission_keeps_only_a_current_report_when_leader_lacks_the_quest(self):
        for change in ('current', 'withdrawn', 'new point'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.mine_leg()
                self.auto_goal()
                self.rpc.quest['questLog'] = [{} for _ in range(25)]
                fields = ['NEED', '60', '4', '0', '-9821.469', '215.5862', '16.341442', '34', '40', '475']
                self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=fields)]
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1, limit=40)
                self.rpc.moving = True
                runner.tick()
                self.assertEqual(runner.data['phase'], 'travel_waiting_for_safe_idle')
                self.rpc.moving = False
                if change == 'current':
                    self.until(runner, lambda: self.rpc.events)
                    self.assertEqual(self.rpc.events[0]['value']['entries'], [40, 475])
                    self.assertEqual(runner.data['memory']['verifiedPartialLegs'], 1)
                else:
                    updated = ['DONE', '60', '4'] if change == 'withdrawn' else fields[:4] + ['-9876'] + fields[5:]
                    self.rpc.party_messages.append(dict(senderGuid='88', sequence='2', ageMs=0, fields=updated))
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'objective_changed')
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                    self.assertFalse(self.rpc.events)

    def test_mission_preserves_plan_and_acquire_revision_and_strict_leg_bound(self):
        for change in ('rounding', 'plan revision', 'acquire revision'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.mine_leg()
                if change == 'rounding':
                    self.rpc.pose.update(x=-9466.31, y=24.9355, z=56.52882)
                    self.rpc.plan_endpoints = []
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 1)
                if change == 'rounding':
                    self.assertEqual(self.rpc.path_length, 180)
                    self.assertGreater(self.rpc.endpoint_distance, 180)  # Fake planner rounded the computed endpoint up.
                else:
                    if change == 'acquire revision':
                        self.until(runner, lambda: self.rpc.lease)
                    self.rpc.pose['revision'] = '6'
                self.until(runner, lambda: (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:60'))
                reason = 'travel_guard_changed' if change == 'acquire revision' else 'travel_route_plan_binding_invalid'
                self.assertEqual(runner.data['memory']['deferredQuests']['quest_objective:60']['reason'], reason)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(change == 'acquire revision'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertFalse(self.rpc.lease or self.rpc.events)

    def test_mission_orders_reported_and_settled_positions_before_credit(self):
        for change in ('partial rollback', 'partial conflict', 'partial same', 'arrived rollback',
                       'arrived old', 'arrived missing', 'arrived conflict', 'arrived detour',
                       'release earlier', 'release conflict', 'release later'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                arrived = change.startswith('arrived')
                self.mine_leg('arrived' if arrived else 'partial')
                rpc = self.rpc
                if change == 'arrived detour':
                    rpc.plan_endpoints = [dict(x=-9500, y=135, z=56)]  # Legitimate full leg away from final goal.
                call, stop = rpc.call, {}

                def observed(method, params, timeout=5):
                    value = call(method, params, timeout)
                    if method == 'buddy-actions.travel_to':
                        stop.update(value['position'])
                        if change.endswith('rollback'):
                            stop['revision'] = '9'
                        if change == 'arrived old':
                            stop['revision'] = '5'
                        if change == 'arrived missing':
                            stop.pop('revision')
                        value['position'] = dict(stop)
                    elif method == 'buddy-actions.release_interaction':
                        rpc.pose.update(stop)
                        if change.endswith('rollback'):
                            rpc.pose['revision'] = '7'
                        if change == 'release earlier':
                            value['position']['revision'] = '5'
                        elif change == 'release conflict':
                            value['position']['x'] += .25
                        elif change == 'release later':
                            value['position']['revision'] = '8'
                        elif change.endswith('conflict'):
                            rpc.pose['x'] += .25
                    return value

                rpc.call = observed
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                runner = self.runner(store)
                runner.tick()
                if change == 'arrived detour':
                    self.assertEqual(runner.data['phase'], 'travel_leg_arrived')
                elif change == 'partial same':
                    self.assertEqual(runner.data['phase'], 'partial_progress_replan')
                else:
                    self.assertEqual(runner.data['phase'], 'quest_child_deferred')
                self.assertEqual(runner.data['memory'].get('verifiedPartialLegs', 0), int(change == 'partial same'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertFalse(self.rpc.lease or runner.data['pending'] or self.rpc.events)

    def town_departure(self, mode=None):
        self.rpc = rpc = Endpoint()
        rpc.extra_members = ['89', '90', '91']
        rpc.quest['questLog'][0] = dict(questId=60)
        self.goal['params'].update(targetQuestIds=[60], objectives=[
            dict(questId=60, mapId=0, x=-9730.9, y=189.7, z=50.5, radiusYards=34, entries=[40, 475])])
        rpc.pose.update(x=-9484.037, y=48.176693, z=56.9352)
        rpc.plan_endpoints = [dict(x=-9603.7, y=118, z=55)] * 2
        rpc.nearby_creatures = [dict(guid='403', entry=241, present=True, aliveKnown=True, alive=True,
            positionKnown=True, mapKnown=True, npcFlagsKnown=True, npcFlags=2, x=-9496.32, y=72.8264, z=56.598)]
        rpc.peer = dict(guid='88', present=True, aliveKnown=True, alive=True, positionKnown=True, mapKnown=True,
                        positionRevision='28', positionAgeMs=1200, movementFlagsKnown=True,
                        x=-9496.3, y=72.8, z=56.6)
        call = rpc.call

        def sighting(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-actions.travel_to' and mode == 'unknown':
                raise host.Error('rpc_result_unconfirmed')
            if method == 'buddy-world.snapshot':
                value['nearbyPlayers'] = [copy.deepcopy(rpc.peer)] + [
                    dict(guid=g, present=True, mapKnown=True, positionKnown=True,
                         x=rpc.pose['x'] - 4, y=rpc.pose['y'], z=rpc.pose['z'])
                    for g in rpc.extra_members]
            return value

        rpc.call = sighting

    def test_departure_gives_a_visible_member_at_a_giver_one_short_grace(self):
        for when in ('before planning', 'plan reply', 'lease reply'):
            with self.subTest(when=when), host.Store(self.folder / when) as store:
                self.town_departure()
                runner = self.runner(store)
                if when != 'before planning':
                    self.rpc.peer['movementFlags'] = 1
                    self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 1)
                    if when == 'lease reply':
                        self.until(runner, lambda: self.rpc.lease)
                    self.rpc.peer['movementFlags'] = 0
                self.until(runner, lambda: runner.data['phase'] == 'waiting_for_member_at_giver', limit=5)
                self.assertFalse(self.rpc.lease or runner.data['pending'])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(when == 'lease reply'))
                self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
                self.assertFalse(runner.data['memory'].get('completed'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                runner = self.runner(store)
                now = time.time()
                with mock.patch.object(time, 'time', return_value=now + 8):
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'waiting_for_member_at_giver')
                    self.assertFalse(self.rpc.lease or runner.data['pending'])
                self.rpc.pose['revision'] = '8'
                if when == 'plan reply':
                    self.rpc.peer.update(x=-9480, y=50)  # Back in formation, can leave early.
                with mock.patch.object(time, 'time', return_value=now + (10 if when == 'plan reply' else 16)):
                    self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1, limit=4)
                plans = [p for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
                self.assertEqual(plans[-1]['expectedPositionRevision'], '8')
                self.assertEqual(len(plans), 1 + int(when != 'before planning'))

    def test_departure_needs_a_fresh_stationary_online_member_beside_a_real_giver(self):
        for change in ('unknown flags', 'moving', 'old', 'outside', 'foreign', 'offline', 'other map', 'no giver'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.town_departure()
                peer = self.rpc.peer
                if change == 'unknown flags':
                    peer.pop('movementFlagsKnown')
                elif change == 'moving':
                    peer['movementFlags'] = 1
                elif change == 'old':
                    peer['positionAgeMs'] = '25000'
                elif change == 'outside':
                    peer['z'] += 6
                elif change == 'foreign':
                    peer['guid'] = '999'
                elif change == 'offline':
                    self.rpc.member_offline = True
                elif change == 'other map':
                    peer['mapId'] = 1
                else:
                    self.rpc.nearby_creatures[0]['npcFlags'] = 128
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1, limit=7)
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 1)

    def test_departure_does_not_touch_an_uncertain_movement_or_cross_a_handoff(self):
        for change in ('unknown', 'handoff'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.town_departure(change)
                runner = self.runner(store)
                if change == 'unknown':
                    self.rpc.peer['movementFlags'] = 1
                    self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
                    self.rpc.peer['movementFlags'] = 0
                    pending = copy.deepcopy(runner.data['pending'])
                    self.assertTrue(pending)
                    runner = self.runner(store)
                    for _ in range(3):
                        runner.tick()
                    self.assertEqual(runner.data['pending'], pending)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertTrue(self.rpc.lease)
                else:
                    self.until(runner, lambda: runner.data['phase'] == 'waiting_for_member_at_giver', limit=5)
                    self.rpc.leader = '88'
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'objective_changed')
                    self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
                    self.assertFalse(self.rpc.events)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)

    def test_departure_idle_sightings_do_not_extend_until_the_group_is_ready(self):
        self.town_departure()
        self.rpc.plan_endpoints.insert(1, dict(x=-9500, y=50, z=57))
        now = [time.time()]
        with host.Store(self.folder / 'idle') as store, mock.patch.object(time, 'time', side_effect=lambda: now[0]):
            self.rpc.peer['movementFlags'] = 1
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.lease)
            token = self.rpc.lease
            self.rpc.peer['movementFlags'] = 0
            self.until(runner, lambda: runner.data['phase'] == 'waiting_for_member_at_giver')
            self.assertEqual([p['token'] for m, p in self.rpc.calls if m == 'buddy-actions.release_interaction'], [token])
            for rev in range(29, 32):
                now[0] += 4
                self.rpc.peer['positionRevision'] = str(rev)
                runner.tick()
                self.assertEqual(runner.data['phase'], 'waiting_for_member_at_giver')
                self.assertFalse(runner.data['pending'] or self.rpc.lease)
            runner = self.runner(store)
            now[0] += 3
            # Still idle by the giver, including on the next short leg. No
            # second grace, even if we receive another position revision.
            self.rpc.peer['positionRevision'] = '32'
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 2, limit=10)
            self.rpc.peer['present'] = False
            self.rpc.lead_phase = 'waiting_for_party_readiness'
            self.rpc.readiness = dict(context={'88': 'member_observation_missing'})
            self.until(runner, lambda: runner.data['phase'] == 'leading_objective:waiting_for_party_readiness')
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'], [-9500, -9603.7, -9730.9])
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 4)
            self.assertFalse(self.rpc.lease or runner.data['pending'] or runner.data['memory'].get('verifiedPartialLegs'))
            self.assertTrue(runner.data['memory']['stack'][-1]['missingSince'])
            self.rpc.peer.update(present=True, x=-9728, y=188, z=51)
            self.rpc.lead_phase, self.rpc.readiness = 'waiting_for_objective_candidates', None
            runner.tick()
            self.assertEqual(runner.data['phase'], 'leading_objective:waiting_for_objective_candidates')
            self.assertNotIn('missingSince', runner.data['memory']['stack'][-1])
            self.assertEqual(runner.data['memory']['regroup']['x'], -9730.9)
            self.assertEqual([e['value']['task'] for e in self.rpc.events], ['lead_objective'])

    def test_departure_grace_preserves_both_progress_clocks(self):
        self.town_departure()
        self.rpc.peer['movementFlags'] = 1
        start = time.time()
        with host.Store(self.folder / 'slow-read') as store, mock.patch.object(time, 'time', return_value=start) as clock:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 1)
            clock.return_value = start + 24
            self.rpc.peer['movementFlags'] = 0
            runner.tick()
            self.assertEqual(runner.data['phase'], 'waiting_for_member_at_giver')
            clock.return_value = start + 32
            runner.tick()
            memory = runner.data['memory']
            self.assertEqual(runner.data['phase'], 'waiting_for_member_at_giver')
            self.assertNotIn('health', memory)
            self.assertEqual(memory['parentProgress']['status'], 'paused')
            self.assertEqual((memory['progress']['since'], memory['parentProgress']['since']), (start, start))
            self.assertFalse(self.rpc.lease or runner.data['pending'])
            clock.return_value = start + 39
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 2)
            memory = runner.data['memory']
            self.assertEqual((memory['progress']['since'], memory['parentProgress']['since']), (start, start))
            self.assertEqual(memory['parentProgress']['status'], 'dispatch')

    def test_departure_grace_rechecks_the_peer_after_confirmed_release(self):
        for change in ('expired', 'returned'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.town_departure()
                self.rpc.peer['movementFlags'] = 1
                runner = self.runner(store)
                self.until(runner, lambda: self.rpc.lease)
                self.rpc.peer['movementFlags'] = 0
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                if change == 'returned':
                    self.rpc.peer.update(x=-9480, y=50)
                self.rpc.pose['revision'] = '8'
                with mock.patch.object(time, 'time', return_value=time.time() + (16 if change == 'expired' else 2)):
                    runner.tick()
                self.assertEqual(runner.data['phase'], 'planning_verified_native_route_leg')
                self.assertEqual([p['expectedPositionRevision'] for m, p in self.rpc.calls
                                  if m == 'buddy-actions.plan_route_leg'], ['5', '8'])
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertFalse(self.rpc.lease or runner.data['pending'])

    def road_turnins(self, at_giver=False):
        self.final_turnin('reported')
        rpc = self.rpc
        rpc.extra_members = ['89', '90', '91']
        south, north = ['0', '-9463', '16', '64'], ['0', '-8869', '-163', '80.4']
        reports = [('91', '18', ['0', '-8934', '-137', '83.6']), ('91', '5261', north), ('89', '33', north)]
        reports += [(str(i), '2158', south) for i in range(88, 92)]
        rpc.pose.update(x=-9468.83, y=28.81, z=56.44)
        if at_giver:
            rpc.pose.update(x=-9463, y=16, z=64)
            reports = [reports[i] for i in (3, 2, 4, 5, 6, 1, 0)]
        rpc.party_messages = [dict(senderGuid=s, sequence=str(7-i), ageMs=i*1000,
                                   fields=['TURNIN', q] + point) for i, (s, q, point) in enumerate(reports)]
        original = rpc.call
        rpc.moving = False

        def call(method, params, timeout=5):
            before = rpc.pose.copy()
            if method == 'buddy-actions.plan_route_leg':
                # The two actual road endpoints, then ordinary bounded legs.
                index = self.count_calls(method)
                if index < 2 and not at_giver:
                    endpoint = [(-9334.31, 8.25, 62.51), (-9258.58, -21.38, 72.81)][index]
                    rpc.plan_endpoints = [dict(zip('xyz', endpoint))]
                else:
                    delta = [params[k] - before[k] for k in 'xyz']
                    scale = min(1, 150 / max(1, math.hypot(*delta)))
                    rpc.plan_endpoints = [{k: before[k]+d*scale for k, d in zip('xyz', delta)}]
            reply = original(method, params, timeout)
            if method == 'buddy-actions.status':
                reply['moving'] = rpc.moving
            if method == 'buddy-actions.travel_to':
                move = self.count_calls(method)
                if move == 1 and not at_giver:
                    rpc.pose.update(x=-9334.64, y=8.33, z=62.50)
                    return dict(rpc.actions(), reason='exploration_within_distance')
                if move == 2:
                    if at_giver:
                        rpc.pose.update(before)
                        return dict(rpc.actions(), reason='exploration_step_limit')
                    rpc.pose.update(x=-9292.08, y=-4.63, z=68.91)
                    return dict(rpc.actions(), reason='exploration_movement_prewrite_refused')
            if method == 'buddy-actions.release_interaction' and self.count_calls(method) == 1 and not at_giver:
                # The release succeeded. A separate retreat then moved the body.
                rpc.pose.update(x=-9399.79, y=21.76, z=59.14, revision='7')
            return reply
        rpc.call = call

    def test_reported_trip_rebinds_after_release_and_verified_partial_stop(self):
        self.road_turnins()
        with host.Store(self.folder / 'road') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 2, limit=25)
            self.rpc.moving = True
            for _ in range(2):
                runner.tick()
            self.assertFalse(self.rpc.lease)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 2)
            self.rpc.moving = False
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 3, limit=12)
            plans = [p for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
            self.assertEqual([p['x'] for p in plans], [-8934, -8934, -8934])
            self.assertEqual([p['expectedPositionRevision'] for p in plans], ['5', '7', '8'])
            self.assertEqual(runner.data['memory']['verifiedPartialLegs'], 2)
            self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 3)
            self.until(runner, lambda: abs(self.rpc.pose['x'] + 8934) < .01 and not self.rpc.lease, limit=30)
            self.assertFalse(runner.data['pending'])
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_shared_turnin_destination_is_visited_once_for_four_reports(self):
        self.road_turnins(at_giver=True)
        with host.Store(self.folder / 'cohort') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 3, limit=30)
            plans = [p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
            self.assertEqual(plans, [-8869, -8869, -8869])
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.assertFalse(runner.data['memory'].get('completed'))
            self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))

    def test_shared_turnin_checks_the_witness_and_the_latest_request(self):
        # A is 2.9 yd west of the observed stop. B can be 2.9 yd from A
        # but 5.8 yd from the body. A different report sends us north.
        for case in ('opposite', 'vertical', 'inside', 'changed', 'missing', 'map', 'visit', 'group'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.road_turnins(at_giver=True)
                first, north, other = self.rpc.party_messages[:3]
                first['ageMs'], north['ageMs'] = 1000, 3000
                self.rpc.party_messages = [first, north]
                self.rpc.pose.update(x=-9460.1)
                runner = self.runner(store)
                self.until(runner, lambda: runner.data['memory'].get('turninVisit'))
                # A new message can correct the same sender's quest destination.
                if case in ('changed', 'visit', 'group'):
                    other = copy.deepcopy(first)
                other.update(sequence='9', ageMs=0)
                if case in ('opposite', 'changed'):
                    other['fields'][3] = '-9465.9'
                elif case == 'vertical':
                    other['fields'][5] = '66'
                elif case == 'inside':
                    other['fields'][3] = '-9457.2'
                elif case == 'missing':
                    runner.data['memory']['turninVisit'].pop('pose', None)
                    other['fields'][3] = '-9462'
                elif case == 'map':
                    self.rpc.pose['mapId'] = 1
                    other['fields'][2] = '1'
                elif case == 'group':
                    self.rpc.group_guid = '901'
                else:
                    self.rpc.visit_id = '6'
                self.rpc.party_messages = [other, north]
                if case != 'opposite':
                    self.rpc.pose.update(x=-9440, revision='6')
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg'))
                plan = next(p for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg')
                expected = north if case == 'inside' else other
                self.assertEqual([plan.get(k, 0) for k in ('mapId', 'x', 'y', 'z')], list(map(float, expected['fields'][2:])))
                self.assertFalse(runner.data['memory'].get('completed'))
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_turnin_ring_arrival_covers_only_identical_or_witnessed_stops(self):
        self.final_turnin('reported')
        self.rpc.extra_members = ['89', '90', '91']
        for i, x in enumerate((-60, -62, -100), start=1):
            self.rpc.party_messages.append(dict(senderGuid=str(88+i), sequence=str(i+1), ageMs=i*1000,
                fields=['TURNIN', '54', '0', str(x), '0', '5']))
        with host.Store(self.folder / 'ring') as store:
            runner = self.runner(store)
            self.rpc.plan_error = expedition_test.ExpeditionTests.OFF_GROUND
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 1)
            self.rpc.plan_error = None
            # The actual floor beside the giver is 3.5 yd above the request.
            self.rpc.plan_endpoints = [dict(x=-58, y=0, z=8.5)]
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3)
            plans = [p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
            self.assertEqual(plans, [-60, -58, -62])
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.assertFalse(runner.data['memory'].get('completed'))

    def test_turnin_rebind_yields_to_nearby_own_hand_in(self):
        self.road_turnins()
        with host.Store(self.folder / 'nearby') as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'partial_progress_replan')
            self.rpc.quest['questLog'][0] = dict(questId=701, complete=True)
            p = self.rpc.pose
            self.rpc.giver_x = p['x']
            discover = self.rpc.discover
            def nearby():
                discover()
                self.rpc.quest['nearby'][0]['creature'].update(y=p['y'], z=p['z'])
            self.rpc.discover = nearby
            self.rpc.discover()
            memory = runner.data['memory']
            memory['discoveredAt'] = time.time()
            memory['autoTodo'] = [dict(kind='hand_in', data=dict(questId=701, npcEntry=1234, mapId=0,
                                                                  x=p['x'], y=p['y'], z=p['z']))]
            self.until(runner, lambda: self.count_calls('buddy-quests.turn_in') or self.rpc.lease)
            self.assertEqual([p['questId'] for m, p in self.rpc.calls if m == 'buddy-quests.turn_in'], [701])
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_turnin_rebind_yields_to_nearby_objective(self):
        self.road_turnins()
        self.goal['params']['objectives'] = [dict(questId=7, mapId=0, x=-9400, y=22, z=59, radiusYards=30)]
        with host.Store(self.folder / 'objective') as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'partial_progress_replan')
            self.rpc.quest['questLog'][0] = dict(questId=7)
            self.rpc.quest['questLogRevision'] = '2'
            runner.data['memory']['poi'] = {'7': dict(sessionId=self.rpc.sid, state='located')}
            self.until(runner, lambda: self.rpc.events or self.rpc.lease)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.rpc.events[0]['value']['task'], 'lead_objective')

    def test_turnin_rebind_requires_retained_progress(self):
        self.road_turnins()
        start = self.rpc.pose.copy()
        with host.Store(self.folder / 'retreat') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
            self.rpc.pose.update(start, revision='8')
            runner.tick()
            memory = runner.data['memory']
            self.assertFalse(memory.get('verifiedPartialLegs'))
            self.assertFalse(memory.get('turninVisit'))
            self.assertNotIn('travel', [frame['kind'] for frame in memory['stack']])
            self.assertFalse(self.rpc.lease)
            self.assertFalse(runner.data['pending'])

    def test_turnin_rebind_stops_on_withdrawal_or_handoff_and_keeps_unknown(self):
        for change in ('done', 'correction', 'handoff', 'unknown'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.road_turnins()
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.acquire_interaction') == 2)
                if change == 'done':
                    self.rpc.party_messages.append(dict(senderGuid='91', sequence='8', ageMs=0, fields=['DONE', '18', '0']))
                elif change == 'correction':
                    self.rpc.party_messages[0].update(sequence='8', fields=['TURNIN', '18', '0', '-8935', '-137', '83.6'])
                elif change == 'handoff':
                    self.rpc.leader = '88'
                else:
                    original = self.rpc.call
                    def uncertain(method, params, timeout=5):
                        if method == 'buddy-actions.travel_to':
                            self.rpc.calls.append((method, copy.deepcopy(params)))
                            raise host.Error('rpc_result_unconfirmed')
                        return original(method, params, timeout)
                    self.rpc.call = uncertain
                    runner.tick()
                    receipt = runner.data['pending'][0]['id']
                    for _ in range(3):
                        runner.tick()
                    self.assertEqual([p['id'] for p in runner.data['pending']], [receipt])
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
                    continue
                self.until(runner, lambda: not self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
                self.assertFalse(runner.data['pending'])
                if change == 'correction':
                    self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3)
                    plans = [p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
                    self.assertEqual(plans, [-8934, -8934, -8935])

    def test_final_turnin_rechecks_party_and_visit_after_acquire(self):
        for source in ('own', 'reported'):
            for change in ('leader', 'disband', 'regroup', 'visit', 'source'):
                with self.subTest(source=source, change=change), host.Store(self.folder / (source + change)) as store:
                    self.final_turnin(source)
                    runner = self.runner(store)
                    self.until(runner, lambda: self.rpc.lease, limit=30)
                    token = self.rpc.lease
                    if change == 'leader':
                        self.rpc.leader = '88'
                    elif change == 'disband':
                        self.rpc.group_guid = None
                    elif change == 'regroup':
                        self.rpc.group_guid = '901'  # Still the leader, different party.
                    elif change == 'visit':
                        self.rpc.visit_id = '6'
                    elif source == 'reported':
                        self.rpc.member_offline = True
                    else:
                        self.rpc.quest['questLog'][0]['complete'] = False
                    self.until(runner, lambda: not self.rpc.lease)
                    self.assertEqual([p['token'] for m,p in self.rpc.calls if m == 'buddy-actions.release_interaction'], [token])
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                    self.assertFalse(runner.data['pending'])

    def test_final_turnin_solo_and_another_members_quest_still_travel(self):
        for source in ('solo', 'initial', 'reported'):
            with self.subTest(source=source), host.Store(self.folder / source) as store:
                self.final_turnin(source)
                if source == 'initial':
                    self.rpc.group_override = {}  # NewService before the first group update.
                runner = self.runner(store)
                self.until(runner, lambda: self.rpc.pose['x'] == -60 and not self.rpc.lease, limit=35)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_final_turnin_requires_a_consistent_group_before_scheduling(self):
        unknown = [dict(inGroup=True, groupGuid='900', leaderGuid=self.rpc.guid),
                   dict(groupGuid='900'), dict(leaderGuid='88'), dict(members=[dict(guid='88')])]
        for i, group in enumerate(unknown):
            with self.subTest(group=group), host.Store(self.folder / str(i)) as store:
                self.final_turnin('own')
                self.rpc.group_override = group
                runner = self.runner(store)
                for _ in range(17): runner.tick()
                self.assertFalse(runner.data.get('policyError'))
                self.assertIn('turnin', runner.data['memory']['poi']['7'])
                self.assertNotIn('7', runner.data['memory'].get('turninTrips', {}))
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_final_turnin_rechecks_join_or_lost_group_evidence_at_acquire(self):
        for change in ('join', 'missing_known', 'missing_in_group', 'partial_roster'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.final_turnin('own')
                if change in ('join', 'partial_roster'):
                    self.rpc.group_override = {}
                runner = self.runner(store)
                self.until(runner, lambda: self.rpc.lease, limit=30)
                token = self.rpc.lease
                if change == 'join':
                    del self.rpc.group_override  # Newly grouped, even with self as leader.
                elif change == 'missing_known':
                    self.rpc.group_override = dict(inGroup=True, groupGuid='900', leaderGuid=self.rpc.guid)
                elif change == 'missing_in_group':
                    self.rpc.group_override = dict(groupGuid='900', leaderGuid=self.rpc.guid)
                else:
                    self.rpc.group_override = dict(members=[dict(guid='88')])
                self.until(runner, lambda: not self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual([p['token'] for m,p in self.rpc.calls if m == 'buddy-actions.release_interaction'], [token])
                self.assertFalse(runner.data['pending'])

    def distant_turnin(self):
        self.rpc = Endpoint()
        self.auto_goal()
        rpc = self.rpc
        rpc.extra_members = ['89', '90', '91']
        rpc.pose.update(x=-8870.666, y=-188.53288, z=90.15462)
        rpc.quest['questLog'] = [dict(questId=54, complete=True)] + [{} for _ in range(24)]
        goal = dict(x=-9466, y=74)
        rpc.poi_blocks = [dict(mapId=0, objectiveIndex=-1, points=[goal])]
        distance = lambda p: ((p['x'] - goal['x'])**2 + (p['y'] - goal['y'])**2)**0.5
        self.remaining = [distance(rpc.pose)]
        self.over_budget = []
        self.planned = []
        call = rpc.call

        def observe(method, params, timeout=5):
            if method == 'buddy-actions.ground_layers':
                rpc.calls.append((method, copy.deepcopy(params)))
                columns = []
                for point in params['points']:
                    d = ((point['x'] - rpc.pose['x'])**2 + (point['y'] - rpc.pose['y'])**2)**0.5
                    if d > 240:
                        self.over_budget.append(point)
                        columns.append(dict(point=point, error='navigation endpoints exceed 240 yard route budget'))
                    else:
                        columns.append(dict(point=point, heights=[] if getattr(rpc, 'no_floor', False) else [83.6]))
                return dict(sessionId=rpc.sid, selfGuid=rpc.guid, mapId=0, visitId='5', columns=columns)
            if method == 'buddy-actions.travel_to' and getattr(rpc, 'unknown_travel', False):
                rpc.calls.append((method, copy.deepcopy(params)))
                raise host.Error('rpc_result_unconfirmed')
            reply = call(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                reply['visitId'] = getattr(rpc, 'route_visit', '5')
                self.planned.append(reply['endpoint'])
            if method == 'buddy-actions.travel_to':
                self.remaining.append(distance(rpc.pose))
            return reply

        rpc.call = observe

    def test_priority_uses_verified_dry_leg_then_original_marker(self):
        self.dry_leg(False)

    def test_priority_changed_revision_releases_before_detour(self):
        self.dry_leg(True)

    def dry_leg(self, changed):
        self.auto_goal()
        self.source.write_text(bundle.compose(priority_quest=7))
        self.rpc.quest['questLog'][0].update(complete=True)
        self.rpc.poi_blocks = [dict(mapId=0,objectiveIndex=-1,points=[dict(x=140,y=0)])]
        call = self.rpc.call
        plans = []
        def plan(method, params, timeout):
            if method == 'buddy-actions.plan_route_leg':
                plans.append(params)
                if len(plans) == 1:
                    raise host.Error('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = '
                                     'no verified recovery leg: navigation water depth exceeds shallow wading limit')
            reply = call(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                reply['guidanceStatus'] = 'complete_corridor'
            if changed and method == 'buddy-actions.acquire_interaction':
                self.rpc.pose['revision'] = '6'
            if method == 'buddy-actions.ground_layers':
                reply['visitId'] = self.rpc.visit_id
            return reply
        self.rpc.call = plan
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            if changed:
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'),limit=32)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'),0)
                return
            self.until(runner, lambda: self.rpc.pose['x']==140 and not self.rpc.lease,limit=45)
            self.assertEqual((plans[0]['x'],plans[-1]['x']), (140,140))
            self.assertNotEqual(plans[1]['y'],0)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'),2)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'),2)

    def test_priority_turnin_detours_around_a_zero_length_rise(self):
        self.rise_detour('short')

    def test_priority_rise_requires_fresh_binding_and_walkable_route(self):
        for mode in ('blocked', 'different visit', 'drift', 'normal', 'mismatch', 'lost'):
            with self.subTest(mode=mode):
                self.rise_detour(mode)

    def rise_detour(self, mode):
        self.rpc = Endpoint()
        self.auto_goal()
        self.source.write_text(bundle.compose(priority_quest=None if mode == 'normal' else 7))
        rpc = self.rpc
        rpc.quest['questLog'][0].update(complete=True)
        rpc.poi_blocks = [dict(mapId=0, objectiveIndex=-1, points=[dict(x=140, y=0)])]
        call = rpc.call
        plans, surveys = [], []

        def ledge(method, params, timeout):
            reply = call(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                plans.append(params)
                reply['guidanceStatus'] = 'complete_corridor'
                if mode == 'blocked' or len(plans) <= (3 if mode == 'short' else 1):
                    start = {k: rpc.pose[k] for k in 'xyz'}
                    reply.pop('pathLength')
                    reply.pop('goalReached')
                    reply.update(guidanceStatus='partial_corridor', pointCount=1, plannedPoints=[start],
                        endpoint=dict(known=True, mapKnown=True, **start),
                        unwalkedEdge={'from': start, 'to': dict(start, x=start['x']+.0137, z=start['z']+1.4104767),
                                      'rise': 1.4104767, 'run': 1 if mode == 'mismatch' else .0137})
            if method == 'buddy-actions.ground_layers' and plans:
                surveys.append(params)
                reply['visitId'] = '6' if mode == 'different visit' else rpc.visit_id
            if mode == 'drift' and method == 'buddy-actions.acquire_interaction':
                rpc.pose['revision'] = '6'
            if mode == 'lost' and method == 'buddy-actions.travel_to':
                raise host.Error('rpc_result_unconfirmed')
            return reply

        rpc.call = ledge
        with host.Store(self.folder / mode) as store:
            runner = self.runner(store)
            if mode == 'short':
                self.until(runner, lambda: rpc.pose['x']==140 and not rpc.lease, limit=40)
                self.assertEqual([plans[0]['x'], plans[-1]['x']], [140, 140])
                self.assertLess(abs(plans[3]['y']), abs(plans[1]['y']))
                self.assertGreater(abs(plans[3]['y']), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
            else:
                for _ in range(18):
                    runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), int(mode == 'lost'))
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(mode == 'drift'))
                self.assertEqual(len(runner.data['pending']), int(mode == 'lost'))
                if mode == 'blocked':
                    self.assertEqual(len(plans), 5)
            self.assertEqual(len(surveys), int(mode not in ('normal', 'mismatch')))

    def test_priority_returns_before_same_quest_party_hunt(self):
        self.distant_turnin()
        self.source.write_text(bundle.compose(priority_quest=54))
        self.rpc.party_messages = [dict(senderGuid='88',sequence='1',ageMs=1000,
            fields=['NEED','54','0','0','150','0','5','40','299'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.remaining[-1] < 3 and not self.rpc.lease, limit=80)
            self.assertFalse(self.rpc.events)

    def test_priority_party_need_probes_a_verified_detour_at_a_rise(self):
        self.party_rise('walk')

    def test_priority_party_rise_requires_current_report_and_visit(self):
        for mode in ('visit', 'withdrawn', 'lost'):
            with self.subTest(mode=mode):
                self.rpc = Endpoint()
                self.party_rise(mode)

    def party_rise(self, mode):
        self.auto_goal()
        self.source.write_text(bundle.compose(priority_quest=33))
        self.rpc.extra_members = ['89']
        self.rpc.party_messages = [dict(senderGuid=sender,sequence=str(i),ageMs=1000,
            fields=['NEED',quest,'0','0','150','0','5','40',entry])
            for i,(sender,quest,entry) in enumerate([('88','33','299'),('89','7','123')],1)]
        rpc = self.rpc
        call, plans = rpc.call, []

        def ledge(method, params, timeout):
            reply = call(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                plans.append(params)
                reply['guidanceStatus'] = 'complete_corridor'
                if len(plans) == 1:
                    start = {k: rpc.pose[k] for k in 'xyz'}
                    reply.pop('pathLength')
                    reply.pop('goalReached')
                    reply.update(guidanceStatus='partial_corridor', pointCount=1, plannedPoints=[start],
                        endpoint=dict(known=True, mapKnown=True, **start),
                        unwalkedEdge={'from': start, 'to': dict(start, x=start['x']+.01438, z=start['z']+1.23953),
                                      'rise': 1.23953, 'run': .01438})
            if method == 'buddy-actions.ground_layers':
                reply['visitId'] = '6' if mode == 'visit' else rpc.visit_id
            if method == 'buddy-actions.acquire_interaction' and mode == 'withdrawn':
                rpc.extra_members = []
            if method == 'buddy-actions.travel_to' and mode == 'lost':
                raise host.Error('rpc_result_unconfirmed')
            return reply

        rpc.call = ledge
        with host.Store(self.folder / mode) as store:
            runner = self.runner(store)
            if mode != 'walk':
                for _ in range(16):
                    runner.tick()
                self.assertGreaterEqual(self.count_calls('buddy-actions.ground_layers'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), int(mode == 'lost'))
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(mode == 'withdrawn'))
                self.assertEqual(len(runner.data['pending']), int(mode == 'lost'))
                return
            self.until(runner, lambda: rpc.events, limit=38)
            self.assertEqual(rpc.events[0]['value']['entries'], [299])
            self.assertEqual([plans[0]['x'], plans[-1]['x']], [150, 150])
            self.assertLess(plans[1]['y'], -1)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)

    def test_priority_resumes_matching_party_need_after_removal(self):
        self.auto_goal()
        self.source.write_text(bundle.compose(priority_quest=33))
        self.rpc.extra_members = ['89']
        self.rpc.party_messages = [dict(senderGuid=sender,sequence=str(i),ageMs=1000,
            fields=['NEED',quest,'0','0','150','0','5','40',entry])
            for i,(sender,quest,entry) in enumerate([('88','33','299'),('89','7','123')],1)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events,limit=45)
            self.assertEqual(self.rpc.events[0]['value']['entries'],[299])
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'),0)

    def test_distant_turnin_does_not_undo_each_leg_at_a_known_rendezvous(self):
        self.distant_turnin()
        self.goal['params']['rendezvous'] = dict(known=True, mapId=0,
            **{k: self.rpc.pose[k] for k in ('x','y','z')})
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            with mock.patch.object(time, 'time', return_value=time.time()) as clock:
                for _ in range(80):
                    clock.return_value += 2.4
                    runner.tick()
                    if self.remaining[-1] < 3 and not self.rpc.lease:
                        break
            self.assertLess(self.remaining[-1], 3, self.remaining)
            self.assertTrue(all(a > b for a, b in zip(self.remaining, self.remaining[1:])), self.remaining)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_distant_turnin_uses_verified_legs_then_resolves_actual_floor(self):
        self.distant_turnin()
        # A partial route may end short of the sampled floor. Only its own
        # validated endpoint may reach the transport.
        self.rpc.plan_endpoints = [dict(x=-8950, y=-161, z=86)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: len(self.remaining) > 1, limit=32)
            row = runner.data['memory']['poi']['54']
            self.assertNotIn('turnin', row)
            self.assertNotIn('54', runner.data['memory'].get('turninTrips', {}))
            self.until(runner, lambda: self.remaining[-1] < 3 and not self.rpc.lease, limit=85)
            self.assertEqual(self.over_budget, [])
            self.assertTrue(all(a > b for a, b in zip(self.remaining, self.remaining[1:])), self.remaining)
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 2)
            self.assertEqual([(p['x'], p['y'], p['z']) for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'],
                             [(p['x'], p['y'], p['z']) for p in self.planned])
            self.assertEqual(runner.data['memory']['poi']['54']['turnin']['x'], -9466)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.assertFalse(runner.data['done'])

    def test_distant_turnin_withholds_movement_for_missing_floor_or_wrong_way_endpoint(self):
        for reason in ('floor', 'direction', 'member', 'visit'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                self.distant_turnin()
                self.rpc.no_floor = reason == 'floor'
                self.rpc.leader = '88' if reason == 'member' else None
                if reason == 'visit': self.rpc.route_visit = '8'
                if reason == 'direction': self.rpc.plan_endpoints = [dict(x=-8800, y=-180, z=86)] * 4
                runner = self.runner(store)
                for _ in range(23):
                    runner.tick()
                self.assertFalse(runner.data.get('policyError'))
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), {'direction': 3, 'visit': 1}.get(reason, 0))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
                self.assertNotIn('turnin', runner.data['memory']['poi']['54'])
                self.assertFalse(any(body.startswith('TURNIN|54|') for body in self.rpc.sent_messages))

    def test_distant_turnin_preserves_uncertain_travel_without_replay(self):
        self.distant_turnin()
        self.rpc.unknown_travel = True
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['pending'], limit=24)
            receipt = runner.data['pending'][0]['id']
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'][0]['id'], receipt)
            self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
            self.assertNotIn('54', runner.data['memory'].get('turninTrips', {}))

    def test_distant_turnin_releases_lease_if_leadership_or_pose_changes(self):
        for reason in ('handoff', 'pose'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                self.distant_turnin()
                runner = self.runner(store)
                self.until(runner, lambda: self.rpc.lease, limit=24)
                if reason == 'handoff':
                    self.rpc.leader = '88'
                else:
                    self.rpc.pose.update(x=-9110, y=-90, revision='6')
                self.until(runner, lambda: not self.rpc.lease)
                for _ in range(4): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertNotIn('54', runner.data['memory'].get('turninTrips', {}))
                self.assertFalse(runner.data['pending'])

    def test_auto_leader_treats_an_empty_quest_map_answer_as_no_hint_not_done(self):
        self.auto_goal(); self.rpc.poi_blocks = []
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (runner.data['memory'].get('poi') or {}).get('7', {}).get('state') == 'no_map_hint', limit=40)
            for _ in range(3): runner.tick()
            self.assertEqual(self.rpc.events, [])
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 1)  # Not re-asked at once...
            runner.data['memory']['poi']['7']['at'] = 0
            self.until(runner, lambda: self.count_calls('buddy-quests.query_quest_poi') == 2, limit=10)  # ...but later.
            self.assertIn(7, [r.get('questId') for r in self.rpc.quest['questLog'] if r])  # Still held, not "done".

    def test_auto_leader_moves_to_the_next_area_when_an_objective_finishes(self):
        self.auto_goal()
        square = lambda cx: [dict(x=cx - 10, y=-10), dict(x=cx + 10, y=-10), dict(x=cx + 10, y=10), dict(x=cx - 10, y=10)]
        self.rpc.poi_blocks = [dict(id=2, objectiveIndex=0, mapId=0, points=square(100)),
                               dict(id=3, objectiveIndex=1, mapId=0, points=square(200))]
        self.rpc.journal_targets = [dict(kind='CREATURE', index=0, targetId=6, requiredCount=10, currentKnown=True, currentCount=3),
                                    dict(kind='CREATURE', index=1, targetId=9, requiredCount=5, currentKnown=True, currentCount=0)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            first = self.rpc.events[0]['value']
            self.assertEqual(first['anchor'], dict(x=100, y=0, z=5))
            self.rpc.journal_targets[0]['currentCount'] = 10  # Objective 0 done; the quest is not complete.
            self.until(runner, lambda: len(self.rpc.events) >= 3, limit=40)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=first['id']))
            second = self.rpc.events[2]['value']
            self.assertEqual((second['task'], second['anchor']), ('lead_objective', dict(x=200, y=0, z=5)))
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (200, 0))

    def two_same_index_areas(self, first_x, second_x, second_index=0):
        # Two same-map polygons for one objective index, as the live quest 47
        # map answer: the first polygon in server order is not necessarily the
        # walkable one.
        square = lambda cx: [dict(x=cx-10, y=-10), dict(x=cx+10, y=-10), dict(x=cx+10, y=10), dict(x=cx-10, y=10)]
        self.rpc.poi_blocks = [dict(id=2, objectiveIndex=0, mapId=0, points=square(first_x)),
                               dict(id=3, objectiveIndex=second_index, mapId=0, points=square(second_x))]

    def fail_floors_beyond(self, beyond):
        # Mirror the Go-side column error for points outside the local window.
        call = self.rpc.call

        def distant(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-actions.ground_layers':
                for col in value['columns']:
                    if abs(col['point']['x']) > beyond:
                        col.update(error='ground layer point is outside the navigation tile window', heights=[])
            return value

        self.rpc.call = distant

    def test_auto_leader_falls_back_to_a_same_index_sibling_when_the_first_area_has_no_floor(self):
        # Live 20 Dec: quest 47's first same-index polygon was ~1022 yards
        # away and the second ~35 yards away; only the first polygon's points
        # were ever probed, so the leader looped on no_floor.
        self.auto_goal()
        self.two_same_index_areas(-5000, 120)
        self.fail_floors_beyond(1000)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['task'], lead['anchor'], lead['radiusYards']),
                             ('lead_objective', dict(x=120, y=0, z=5), 20))
            row = runner.data['memory']['poi']['7']
            self.assertEqual((row['state'], row['objective']['x'], row['objective']['objectiveIndex']),
                             ('located', 120, 0))
            self.assertNotIn('objectiveUnresolved', row)
            probes = [p for m, p in self.rpc.calls if m == 'buddy-actions.ground_layers']
            self.assertEqual([p['points'][0]['x'] for p in probes], [-5000, 120])

    def test_auto_leader_keeps_no_floor_when_every_same_index_area_lacks_a_floor(self):
        self.auto_goal()
        self.two_same_index_areas(-5000, -5200)
        self.fail_floors_beyond(1000)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            row = lambda: (runner.data['memory'].get('poi') or {}).get('7', {})
            self.until(runner, lambda: row().get('state') == 'no_floor', limit=40)
            self.assertTrue(row()['objectiveUnresolved'])
            probes = [p for m, p in self.rpc.calls if m == 'buddy-actions.ground_layers']
            self.assertEqual([p['points'][0]['x'] for p in probes], [-5000, -5200])
            self.assertEqual(self.rpc.events, [])  # An unresolved objective is never led.
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 1)  # Not re-asked at once.

    def test_auto_leader_stops_at_the_first_area_with_a_floor(self):
        self.auto_goal()
        self.two_same_index_areas(100, 300)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            self.assertEqual(self.rpc.events[0]['value']['anchor'], dict(x=100, y=0, z=5))
            probes = [p for m, p in self.rpc.calls if m == 'buddy-actions.ground_layers']
            self.assertEqual([p['points'][0]['x'] for p in probes], [100])  # The sibling is never probed.

    def test_auto_leader_does_not_fall_back_to_another_objective_index(self):
        self.auto_goal()
        self.two_same_index_areas(-5000, 120, second_index=1)
        self.fail_floors_beyond(1000)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            row = lambda: (runner.data['memory'].get('poi') or {}).get('7', {})
            self.until(runner, lambda: row().get('state') == 'no_floor', limit=40)
            self.assertTrue(row()['objectiveUnresolved'])
            probes = [p for m, p in self.rpc.calls if m == 'buddy-actions.ground_layers']
            self.assertEqual([p['points'][0]['x'] for p in probes], [-5000])  # Index 1 is not a sibling.
            self.assertEqual(self.rpc.events, [])

    def test_auto_member_tells_the_party_its_need_and_does_not_lead(self):
        # Known problem K17: objectives are led by the leader, so a member says what it needs.
        self.auto_goal(); self.rpc.leader = '88'
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.sent_messages, limit=40)
            need = self.rpc.sent_messages[0].split('|')
            self.assertEqual((need[0], need[1], need[2], need[3], need[8:]), ('NEED', '7', '0', '0', ['6']))
            self.assertEqual([float(v) for v in need[4:7]], [100, 0, 5])
            for _ in range(3): runner.tick()
            self.assertEqual(len(self.rpc.sent_messages), 1)  # Told once, not every tick.
            self.assertEqual(self.rpc.events, [])  # A member never leads.
            self.assertNotEqual((self.rpc.pose['x'], self.rpc.pose['y']), (100, 0))  # Nor hunts alone.
            self.rpc.quest['questLog'][0] = dict(questId=7, complete=True)
            self.until(runner, lambda: len(self.rpc.sent_messages) >= 3, limit=20)
            self.assertEqual(self.rpc.sent_messages[1], 'DONE|7|0')
            self.assertEqual(self.rpc.sent_messages[2].split('|')[:3], ['TURNIN', '7', '0'])

    def test_auto_member_tells_an_item_objective_as_an_area_need(self):
        # Live 14 Dec: 18 (bandanas) and 33 (wolf pelts) name only items, so
        # no NEED was sent and the leader never led the party to them.
        self.auto_goal(); self.rpc.leader = '88'
        self.rpc.journal_targets = [dict(kind='ITEM', index=0, targetId=752, requiredCount=8, currentKnown=True, currentCount=0)]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.sent_messages, limit=40)
            need = self.rpc.sent_messages[0].split('|')
            self.assertEqual((need[0], need[1], need[2], need[3], need[8:]), ('NEED', '7', '0', '0', []))
            self.assertEqual([float(v) for v in need[4:7]], [100, 0, 5])

    def item_member(self):
        self.auto_goal()
        self.rpc.leader = '88'
        self.rpc.poi_blocks[1]['objectiveIndex'] = 4  # Item slot zero in an actual quest POI.
        self.rpc.journal_targets = [dict(kind='ITEM', targetId=50432, requiredCount=8)]
        self.rpc.loot_state = dict(sessionId=self.rpc.sid, phase='idle', recentItems=[])

    def distant_item(self, store, case=''):
        self.rpc = rpc = Endpoint()
        self.item_member()
        rpc.extra_members, rpc.leader = ['89', '90', '91'], None
        rpc.pose.update(x=10, y=0, z=5, estimated=False)
        rpc.discover = lambda: rpc.quest.update(nearby=[])
        rpc.discover()

        # Two areas for the first item slot and a separate turn-in, as on
        # the client's quest map. Only the turn-in has a local floor.
        def area(x, n):
            return dict(id=n, objectiveIndex=4, mapId=0, points=[
                dict(x=x+round(20*math.cos(2*i*math.pi/n)), y=round(20*math.sin(2*i*math.pi/n))) for i in range(n)])
        rpc.poi_blocks = [area(900, 8), area(480, 9), dict(id=3, objectiveIndex=-1, mapId=0, points=[dict(x=10, y=0)])]
        if case == 'wrong_slot':
            for b in rpc.poi_blocks[:2]: b['objectiveIndex'] = 5
        if case == 'missing_area': rpc.poi_blocks = rpc.poi_blocks[2:]
        if case == 'truncated':
            for b in rpc.poi_blocks[:2]: b['pointsTruncated'] = True
        if case == 'far': rpc.poi_blocks = [area(1800, 8)]
        if case == 'short': rpc.plan_endpoints = [dict(x=90, y=0, z=5)]
        if case == 'away': rpc.plan_endpoints = [dict(x=-30, y=0, z=5)]*3
        call = rpc.call

        def observe(method, params, timeout=5):
            if method == 'buddy-actions.travel_to' and case == 'unknown':
                rpc.calls.append((method, copy.deepcopy(params)))
                raise host.Error('rpc_result_unconfirmed')
            if method == 'buddy-actions.travel_to' and case in ('partial', 'progress', 'unsafe'):
                if case == 'unsafe':
                    rpc.nav_reason = 'exploration_character_unsafe_or_in_combat'
                else:
                    rpc.nav_reason = 'exploration_navigation_unavailable'
                    rpc.pose.update(x=rpc.pose['x']+4, revision=str(int(rpc.pose['revision'])+1))
                if case != 'progress': rpc.poi_blocks[1]['points'] = [dict(x=680, y=0)]
            reply = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['self'].update(rpc.pose)
                reply['nearbyPlayers'] = [dict(guid=g, present=True, aliveKnown=True, alive=True, mapKnown=True,
                    positionKnown=True, positionRevision='3', x=rpc.pose['x']-6, y=0, z=5)
                    for g in ['88']+rpc.extra_members if case != 'missing' or g != '90']
                if rpc.pose['x'] >= 420:
                    reply['nearbyCreatures'] = [dict(guid='101', entry=201, present=True, aliveKnown=True,
                        alive=True, mapKnown=True, mapId=0, positionKnown=True, x=480, y=0, z=5, npcFlags=0)]
            if method == 'buddy-actions.encounter_observation' and rpc.pose['x'] >= 420:
                reply['targets'] = {'101': dict(attackable=True, factionTemplateHostileToSelf=True,
                                              factionTemplateFriendlyToSelf=False)}
            if method == 'buddy-quests.quest_poi':
                self.assertEqual(params['questIds'], [7])
                if case == 'foreign': reply['sessionId'] = 'other'
                if case == 'changed' and rpc.pose['x'] > 10: reply['quests'][0]['blocks'] = [area(600, 9)]
            if method == 'buddy-actions.ground_layers':
                reply['visitId'] = '6' if case == 'stale' else rpc.visit_id
                for col in reply['columns']:
                    point = col['point']
                    self.assertLessEqual(math.hypot(point.get('x', 0)-rpc.pose['x'], point.get('y', 0)-rpc.pose['y']), 240)
                    if case == 'no_floor': col.update(heights=[])
            if method == 'buddy-actions.acquire_interaction':
                if case == 'handoff': rpc.leader = '88'
                if case == 'complete': rpc.quest['questLog'][0]['complete'] = True
                if case == 'replaced': rpc.journal_targets[0]['targetId'] += 1
            return reply

        rpc.call = observe
        runner = self.runner(store)
        at = time.time()
        runner.data['memory'] = dict(stack=[dict(kind='journal_sync', stage='start', data={})],
            poi={'7': dict(state='located', sessionId=rpc.sid, at=at-44000, turnin=dict(mapId=0, x=10, y=0, z=5))},
            haveSent=dict(body='HAVE|7', key='87|5|87|88|89|90|91', at=at), discoveredAt=at)
        return runner

    def item_area_walk(self, store, case):
        # Translated map. The first receipt is inside the hunt by less than
        # a yard in 3D. A further attempt at the center cannot advance.
        runner = self.distant_item(store)
        rpc = self.rpc
        rpc.pose.update(x=354.9, z=37.588)
        runner.data['memory']['poi']['7']['objective'] = dict(
            mapId=0, x=540, y=0, z=5, radiusYards=100, objectiveIndex=4)
        if case == 'switched_slot': rpc.journal_targets[0]['index'] = 1
        stop = dict(x=451.74, y=0, z=37.588)
        rpc.plan_endpoints = [stop if case == 'full' else dict(x=510, y=0, z=18)]
        call = rpc.call

        def move(method, params, timeout=5):
            if method == 'buddy-actions.travel_to':
                if self.count_calls(method):
                    rpc.nav_reason = 'exploration_navigation_unavailable'
                elif case != 'full':
                    rpc.pose.update(stop, revision='6')
                    rpc.nav_reason = 'exploration_lease_changed_or_expiring'
            if method == 'buddy-actions.release_interaction':
                if case == 'correction':
                    rpc.pose.update(z=42, revision='7')
                if case == 'leader':
                    rpc.leader = '88'
                if case == 'replaced':
                    rpc.journal_targets[0]['targetId'] += 1
                if case == 'switched_slot': rpc.journal_targets[0]['index'] = 0
                if case == 'slot':
                    rpc.journal_targets[0]['index'] = 1
                if case == 'complete':
                    rpc.quest['questLog'][0]['complete'] = True
            reply = call(method, params, timeout)
            if method == 'buddy-actions.travel_to' and case == 'unknown':
                raise host.Error('rpc_result_unconfirmed')
            if method == 'buddy-actions.encounter_observation':
                group = dict(known=True, inGroup=True, groupGuid=rpc.group_guid, leaderGuid=rpc.guid,
                             members=[dict(guid=g, online=True) for g in [rpc.guid, '88']+rpc.extra_members])
                reply['party']['group'] = group
                if case == 'other_leader': group['leaderGuid'] = '88'
                if case == 'group': group['groupGuid'] = '911'
                if case == 'roster': group['members'][-1]['guid'] = '99'
                target = reply.get('targets', {}).get('101')
                if target:
                    target.update(guid='101', entry=201, present=True, aliveKnown=True, alive=True,
                                  positionKnown=True, x=480, y=0, z=5, mapKnown=True, mapId=0)
                    if case == 'empty': reply['targets'] = {}
                    if case == 'protected': target['protected'] = True
                    if case == 'friendly': target['factionTemplateFriendlyToSelf'] = True
                    if case == 'outside': target['x'] = 655
                    if case == 'unknown_position': target['positionKnown'] = False
                    if case == 'other_entry': target['entry'] = 203
            return reply

        rpc.call = move
        return runner

    def edge_crossing(self, store, clock, case=''):
        # Translated axes. The leader left a three-dimensional hunt at
        # 101.4 yards. Returning 98 yards horizontally to its lower center
        # could not advance, but the party had just been at radius 89.36.
        runner = self.distant_item(store)
        rpc = self.rpc
        runner.data['memory']['poi']['7']['objective'] = dict(
            mapId=0, x=540, y=0, z=5, radiusYards=100, objectiveIndex=4)
        def pose(radius):
            rpc.pose.update(x=540-math.sqrt(radius**2-26.54**2), z=31.54,
                            estimated=True, revision=str(int(rpc.pose['revision'])+1))
        pose(53.33)
        original = rpc.call
        def call(method, params, timeout=5):
            if method == 'buddy-actions.travel_to' and params['x'] > 500:
                rpc.nav_reason = 'exploration_navigation_unavailable'
            result = original(method, params, timeout)
            if method == 'buddy-actions.plan_route_leg':
                result['guidanceStatus'] = 'complete_corridor'
                if case == 'gap': result['unwalkedEdge'] = dict(reason='gap')
                if case == 'partial': result['guidanceStatus'] = 'partial_corridor'
                if case == 'long': result['pathLength'] = 55
                if case == 'snapped': result['endpoint']['z'] += 3
            if method == 'buddy-actions.encounter_observation':
                result['party']['group'] = dict(known=True, inGroup=True, groupGuid=rpc.group_guid,
                    leaderGuid=rpc.guid, members=[dict(guid=g, online=True) for g in [rpc.guid, '88']+rpc.extra_members])
            if method == 'buddy-actions.travel_to' and case == 'lost':
                raise host.Error('rpc_result_unconfirmed')
            return result
        rpc.call = call
        self.until(runner, lambda: rpc.events)
        rpc.lead_phase = 'waiting_for_action_receipt'
        for radius in (89.36, 96.57):
            pose(radius)
            clock.return_value += 3.2
            runner.tick()
        pose(101.4)
        rpc.lead_phase = 'waiting_for_objective_area'
        rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
        clock.return_value += 3.2
        return runner

    def test_short_hunt_return_plans_to_recent_ground_and_keeps_the_lead_once(self):
        with host.Store(self.folder / 'edge') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.edge_crossing(store, clock)
            rpc = self.rpc
            self.until(runner, lambda: rpc.lease)
            runner = self.runner(store)
            rpc.lead_phase, rpc.notice = 'waiting_for_body', {}
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'))
            rpc.lead_phase = 'waiting_for_action_receipt'
            self.until(runner, lambda: len(runner.data['memory']['stack']) == 2)
            self.assertAlmostEqual(rpc.pose['x'], 540-math.sqrt(89.36**2-26.54**2), places=4)
            self.assertEqual(len(rpc.events), 1)
            self.assertNotIn('7', runner.data['memory'].get('completed', {}))
            self.assertFalse(runner.data['pending'] or rpc.lease)
            rpc.pose.update(x=442, revision='90')
            rpc.lead_phase = 'waiting_for_objective_area'
            rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            self.until(runner, lambda: len(rpc.events) == 2, limit=4)
            self.assertEqual(rpc.events[1]['value'], dict(task='cancel_task', id=rpc.events[0]['value']['id']))
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_short_hunt_return_is_not_a_distant_departure_from_a_giver(self):
        with host.Store(self.folder / 'local') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.edge_crossing(store, clock)
            rpc = self.rpc
            original = rpc.call
            def nearby(method, *args, **kwargs):
                value = original(method, *args, **kwargs)
                if method == 'buddy-world.snapshot':
                    point = dict(x=rpc.pose['x']+13, y=rpc.pose['y'], z=rpc.pose['z'])
                    value['nearbyPlayers'][0].update(**point, movementFlagsKnown=True, movementFlags=0)
                    value['nearbyCreatures'].append(dict(guid='108', mapKnown=True, mapId=0, positionKnown=True,
                        present=True, aliveKnown=True, alive=True, npcFlagsKnown=True, npcFlags=2, **point))
                return value
            rpc.call = nearby
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
            self.until(runner, lambda: rpc.lease, limit=2)
            rpc.lead_phase, rpc.notice = 'waiting_for_body', {}
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'), limit=3)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(len(rpc.events), 1)
            self.assertFalse(rpc.lease or runner.data['pending'])

    def test_short_hunt_return_does_not_spend_an_idle_notice_during_pursuit(self):
        for case in ('moving', 'missing', 'uncertain', 'combat', 'map'):
            with self.subTest(case=case), host.Store(self.folder / case) as store, \
                    mock.patch.object(time, 'time', return_value=time.time()) as clock:
                runner = self.edge_crossing(store, clock)
                rpc = self.rpc
                original = rpc.call
                def chasing(method, *args, **kwargs):
                    value = original(method, *args, **kwargs)
                    if method == 'buddy-actions.status':
                        if case == 'moving': value['moving'] = True
                        if case == 'missing': value.pop('position', None)
                        if case == 'uncertain': value.update(position=dict(known=False), motionUnconfirmed=True)
                        if case == 'map': value['position'] = dict(rpc.pose, mapId=1)
                    if method == 'buddy-world.snapshot' and case == 'combat':
                        value['self']['unitFlags'] = 0x80000
                    return value
                rpc.call = chasing
                runner.tick()
                rpc.call = original
                notice = rpc.notice
                rpc.lead_phase, rpc.notice = 'waiting_for_action_receipt', {}
                clock.return_value += 1.1
                runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                self.assertEqual(len(rpc.events), 1)
                rpc.lead_phase, rpc.notice = 'waiting_for_objective_area', notice
                clock.return_value += 1.1
                self.until(runner, lambda: rpc.lease, limit=3)
                rpc.lead_phase, rpc.notice = 'waiting_for_body', {}
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'), limit=3)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(len(rpc.events), 1)
                self.assertFalse(rpc.lease or runner.data['pending'])

    def test_short_hunt_return_requires_fresh_evidence_and_an_intact_corridor(self):
        for case in ('gap', 'partial', 'long', 'snapped', 'expired', 'item', 'marker', 'revision', 'receipt'):
            with self.subTest(case=case), host.Store(self.folder / case) as store, \
                    mock.patch.object(time, 'time', return_value=time.time()) as clock:
                runner = self.edge_crossing(store, clock, case)
                rpc = self.rpc
                if case in ('expired', 'item', 'marker', 'revision', 'receipt'):
                    self.until(runner, lambda: rpc.lease)
                    if case == 'expired': clock.return_value += 21
                    if case == 'item': rpc.journal_targets[0]['targetId'] += 1
                    if case == 'marker': runner.data['memory']['poi']['7']['objective']['x'] += 9
                    if case == 'revision': rpc.pose['revision'] = '1'
                    if case == 'receipt': rpc.lead_phase = 'waiting_for_action_receipt'
                    self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'))
                else:
                    self.until(runner, lambda: len(rpc.events) == 2, limit=4)
                    self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertFalse(rpc.lease)

    def test_short_hunt_return_lost_walk_never_repeats_after_reopen(self):
        with host.Store(self.folder / 'lost') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.edge_crossing(store, clock, 'lost')
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
            held = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(held), 1)
            clock.return_value += 40
            self.rpc.leader = '88'
            runner = self.runner(store)
            for _ in range(3): runner.tick()
            self.assertEqual(runner.data['pending'], held)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)

    def test_item_area_reconsiders_the_hunt_inside_the_verified_radius(self):
        for case in ('partial', 'full'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.item_area_walk(store, case)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                runner = self.runner(store)
                self.until(runner, lambda: self.rpc.events or self.count_calls('buddy-actions.plan_route_leg') == 2)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertFalse(runner.data['pending'] or self.rpc.lease)
                lead = self.rpc.events[0]['value']
                self.assertEqual((lead['task'], lead['entries']), ('lead_objective', [201]))
                self.assertEqual((lead['radiusYards'], lead['anchor']['x']), (100, 540))
                self.assertNotIn('7', runner.data['memory'].get('completed', {}))

    def test_item_area_preserves_corrections_and_scope_changes(self):
        for case in ('correction', 'leader', 'complete', 'empty', 'friendly', 'other_source', 'slot', 'replaced',
                     'outside', 'unknown_position', 'other_entry', 'other_leader', 'group', 'roster', 'switched_slot', 'protected'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.item_area_walk(store, case)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                if case == 'other_source':
                    runner.data['memory']['dropSources'] = {'50432': {'202': 1}}
                self.until(runner, lambda: self.rpc.events or self.count_calls('buddy-actions.plan_route_leg') == 2
                           or len(runner.data['memory']['stack']) == 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1 if case in ('leader', 'complete') else 2)
                self.assertFalse(self.rpc.events or self.rpc.lease or runner.data['pending'])

    def test_item_area_observed_inside_cannot_settle_unknown_walk(self):
        with host.Store(self.folder / 'unknown') as store:
            runner = self.item_area_walk(store, 'unknown')
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertTrue(self.rpc.lease)
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
            self.assertFalse(self.rpc.events)

    def test_distant_item_uses_current_map_without_sending_a_new_quest_query(self):
        for case, first in (('full', 150), ('short', 90)):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.distant_item(store, case)
                self.until(runner, lambda: self.rpc.events, limit=45)
                moves = [p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to']
                self.assertEqual(moves[:2], [first, first+140])
                self.assertTrue(all(x < y for x, y in zip(moves, moves[1:])))
                self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 0)
                self.assertGreaterEqual(self.count_calls('buddy-quests.quest_poi'), 3)
                pin = runner.data['memory']['poi']['7']
                self.assertEqual(pin['turnin']['x'], 10)
                self.assertAlmostEqual(pin['objective']['x'], 480, delta=1)
                lead = self.rpc.events[0]['value']
                self.assertEqual((lead['task'], lead['entries']), ('lead_objective', [201]))
                self.assertNotIn('7', runner.data['memory'].get('completed', {}))

    def focused_party(self, store, case=''):
        self.source.write_text(bundle.compose(priority_quest=7))
        runner = self.distant_item(store, case)
        rpc, memory = self.rpc, runner.data['memory']
        if case == 'member':
            rpc.leader = '88'
            memory['poi']['7']['objectiveUnresolved'] = True
        else:
            rpc.quest['questLog'][0] = {}
            memory['poi'] = {}
            memory['completed'] = {'7': dict(status='REWARD_CONFIRMED', questId=7,
                                              serverRewardObserved=True, logRemovalConfirmed=True)}
            rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000,
                                       fields='SEEK|7|4|50432|0|900,87,88,89,90,91|87'.split('|'))]
            if case == 'withdraw': rpc.party_messages[0]['ageMs'] = 0
        return runner

    def test_focus_member_without_floor_reports_then_locally_grounds(self):
        with host.Store(self.folder / 'member') as store:
            runner = self.focused_party(store, 'member')
            self.until(runner, lambda: runner.data['phase'] == 'survey_distant')
            self.assertEqual(self.rpc.sent_messages, ['SEEK|7|4|50432|0|900,87,88,89,90,91|88'])
            self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 0)
            self.rpc.pose.update(x=300, revision='6')
            with mock.patch.object(time, 'time', return_value=time.time()+33):
                self.until(runner, lambda: len(self.rpc.sent_messages)>1)
            need = self.rpc.sent_messages[1].split('|')
            self.assertEqual(need[:4], ['NEED', '7', '4', '0'])
            self.assertAlmostEqual(float(need[4]), 480, delta=1)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
            self.assertFalse(self.rpc.events)
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 0)

    def test_focus_rewarded_leader_uses_cache_until_member_has_ground(self):
        with host.Store(self.folder / 'leader') as store:
            runner = self.focused_party(store)
            self.until(runner, lambda: runner.data['phase']=='awaiting_member_area', limit=36)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
            self.assertEqual(self.count_calls('buddy-quests.quest_poi'), 3)
            self.assertFalse(self.rpc.events or self.rpc.lease or runner.data['pending'])
            self.assertNotIn('7', runner.data['memory'].get('poi', {}))
            self.rpc.party_messages.append(dict(senderGuid='88', sequence='2', ageMs=0,
                fields='NEED|7|4|0|480|0|5|20|201'.split('|')))
            self.until(runner, lambda: self.rpc.events)
            self.assertEqual(self.rpc.events[0]['value']['entries'], [201])
            self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 0)

    def test_focus_survey_withdrawal_before_walk_releases_once(self):
        for case in ('withdraw', 'turnin', 'group', 'visit', 'replace'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.focused_party(store, case)
                self.until(runner, lambda: self.rpc.lease)
                if case == 'group': self.rpc.group_guid = '901'
                elif case == 'visit': self.rpc.visit_id = '6'
                else:
                    msg = {'withdraw':'DONE|7|4', 'turnin':'TURNIN|7|0|10|0|5',
                           'replace':'SEEK|7|4|50433|0|900,87,88,89,90,91|87'}[case]
                    self.rpc.party_messages.append(dict(senderGuid='89' if case=='turnin' else '88',
                        sequence='2', ageMs=0, fields=msg.split('|')))
                self.until(runner, lambda: not self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertFalse(self.rpc.events)

    def test_focus_survey_needs_bound_receipt_report_and_local_cache(self):
        for case in ('unpaid', 'missing_area', 'foreign', 'wrong_slot', 'roster', 'expired', 'malformed'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.focused_party(store, case)
                msg = self.rpc.party_messages[0]
                if case == 'unpaid': runner.data['memory']['completed']['7']['logRemovalConfirmed'] = False
                if case == 'roster': msg['fields'][5] = '900,87,88'
                if case == 'expired': msg['ageMs'] = 300000
                if case == 'malformed': msg['ageMs'] = 'stale'
                for _ in range(5): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.quest_poi'), int(case in ('missing_area','foreign','wrong_slot')))
                self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 0)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                self.assertFalse(self.rpc.lease or self.rpc.events)

    def test_focus_survey_unknown_walk_stays_pending_on_withdrawal(self):
        with host.Store(self.folder / 'unknown') as store:
            runner = self.focused_party(store, 'unknown')
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
            self.rpc.party_messages = [dict(senderGuid='88', sequence='2', ageMs=0, fields=['DONE','7','4'])]
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
            self.assertFalse(self.rpc.events)

    def test_distant_item_defers_unbound_or_unreachable_areas_and_rechecks_after_acquire(self):
        for case in ('foreign', 'missing_area', 'truncated', 'wrong_slot', 'stale', 'no_floor', 'away',
                     'missing', 'handoff', 'complete', 'replaced'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.distant_item(store, case)
                for _ in range(15):
                    runner.tick()
                    if runner.data['phase'] in ('survey_no_area', 'survey_no_floor', 'survey_stopped', 'survey_changed'): break
                self.assertFalse(self.rpc.lease or self.rpc.events)
                self.assertFalse(runner.data['memory']['poi']['7'].get('objective'))
                self.assertEqual(self.count_calls('buddy-quests.query_quest_poi'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(case in ('handoff', 'complete', 'replaced')))
                if case == 'away':
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 3)
                    for _ in range(5): runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 3)

    def test_distant_item_changed_area_or_leg_cap_stops_without_a_hunt(self):
        for case, walks in (('changed', 1), ('far', 6)):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.distant_item(store, case)
                self.until(runner, lambda: runner.data['phase'] in ('survey_leg_limit', 'survey_changed'), limit=56)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), walks)
                self.assertFalse(self.rpc.lease or self.rpc.events)
                self.assertFalse(runner.data['memory']['poi']['7'].get('objective'))

    def test_distant_item_refreshes_after_partial_progress_and_stops_on_interruption(self):
        for case, moves, reads in (('partial', 1, 2), ('unsafe', 1, 1), ('progress', 6, 7)):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.distant_item(store, case)
                self.until(runner, lambda: runner.data['phase'] in (
                    'survey_changed', 'survey_leg_limit', 'survey_stopped'), limit=56)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), moves)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), moves)
                self.assertEqual(self.count_calls('buddy-quests.quest_poi'), reads)
                self.assertFalse(self.rpc.lease or self.rpc.events or runner.data['pending'])
                self.assertFalse(runner.data['memory']['poi']['7'].get('objective'))

    def test_distant_item_unknown_approach_retains_the_same_pending_call(self):
        with host.Store(self.folder / 'unknown') as store:
            runner = self.distant_item(store, 'unknown')
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
            runner = self.runner(store)
            self.rpc.leader = '88'
            for _ in range(4): runner.tick()
            self.assertTrue(self.rpc.lease)
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
            self.assertFalse(self.rpc.events)

    def test_distant_item_survey_expires_after_five_minutes_even_mid_acquire(self):
        for seconds in (256, 300):
            with self.subTest(seconds=seconds), host.Store(self.folder / str(seconds)) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.distant_item(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                clock.return_value += seconds-1
                self.until(runner, lambda: bool(self.rpc.lease))
                clock.return_value += 1
                self.until(runner, lambda: not self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1 + int(seconds < 300))
                self.assertFalse(self.rpc.events)

    def member_drop(self, runner, entry, item=50432):
        loot = self.rpc.loot_state
        window = int(loot.get('lootWindowsObserved', 0)) + 1
        guid = str(5000 + window)
        self.rpc.lootable_corpses = [dict(guid=guid, entry=entry)]
        loot.update(phase='window_ready', pendingCorpseGuid=guid, lootWindowsObserved=str(window))
        runner.tick()
        loot.update(phase='idle', lastCorpseGuid=guid, pendingCorpseGuid='0',
                    itemsStoredConfirmed=str(int(loot.get('itemsStoredConfirmed', 0)) + 1))
        loot['recentItems'] = (loot['recentItems'] + [dict(itemId=item, count=1)])[-16:]
        runner.tick()

    def next_need(self, runner):
        if self.rpc.sent_messages:
            self.until(runner, lambda: '7' in runner.data['memory'].get('toldParty', {}))
            runner.data['memory']['toldParty']['7']['at'] = 0
        before = len(self.rpc.sent_messages)
        self.until(runner, lambda: len(self.rpc.sent_messages) > before, limit=40)
        return self.rpc.sent_messages[-1].split('|')

    def test_member_item_need_carries_only_witnessed_sources_to_the_leader(self):
        self.item_member()
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            area = self.next_need(runner)
            self.assertEqual(area[:3], ['NEED', '7', '4'])
            self.assertEqual(area[8:], [])
            self.member_drop(runner, 299)
            self.member_drop(runner, 721, item=123)  # Rolling loot still includes the older item.
            self.member_drop(runner, 69)
            self.member_drop(runner, 299)
            self.assertEqual(len(self.rpc.sent_messages), 1)
            need = self.next_need(runner)
            self.assertEqual(need, area + ['69', '299'])
            self.assertFalse(self.rpc.events)
        self.rpc = Endpoint()
        self.auto_goal()
        self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=100, fields=need)]
        with host.Store(self.folder / 'leader') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['task'], lead['entries'], lead['anchor']),
                             ('lead_objective', [69, 299], dict(x=100, y=0, z=5)))

    def test_member_need_does_not_attribute_old_or_ambiguous_item_receipts(self):
        self.item_member()
        loot = self.rpc.loot_state
        item = dict(itemId=50432, count=1)
        self.rpc.lootable_corpses = [dict(guid='41', entry=101), dict(guid='42', entry=102)]
        loot.update(lastCorpseGuid='41', lootWindowsObserved='1', itemsStoredConfirmed='1', recentItems=[item])
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            runner.data['memory']['dropSources'] = {'50432': {'101': 4}}  # Old, unbound local hints.
            area = self.next_need(runner)
            self.assertEqual(area[8:], [])
            loot.update(lastCorpseGuid='42', lootWindowsObserved='3', itemsStoredConfirmed='2', recentItems=[item, item])
            runner.tick()  # Two missed windows. Neither last corpse nor receipt order proves the source.
            loot.update(phase='window_ready', pendingGameObjectGuid='43', lootWindowsObserved='4')
            runner.tick()
            loot.update(phase='idle', pendingGameObjectGuid='0', itemsStoredConfirmed='3', recentItems=[item]*3)
            runner.tick()  # A gather can add to exactly the same receipt tail.
            loot.update(phase='waiting_item', pendingCorpseGuid='41', lootWindowsObserved='5')
            runner.tick()
            loot.update(phase='idle', pendingCorpseGuid='0', itemsStoredConfirmed='20', recentItems=[item]*16)
            runner.tick()  # The increment no longer fits the retained tail.
            self.assertEqual(self.next_need(runner), area)
            loot.update(phase='window_ready', pendingCorpseGuid='42', lootWindowsObserved='6',
                        itemsStoredConfirmed='23', recentItems=[item]*15 + [dict(item, count=3)])
            runner.tick()  # A single new open window, with an observed three-unit slot.
            self.assertEqual(self.next_need(runner), area + ['102'])
            self.assertEqual(runner.data['memory']['dropSources']['50432'], {'102': 3})
            loot.update(phase='idle', pendingCorpseGuid='0', lootWindowsObserved='5', itemsStoredConfirmed='20')
            runner.tick()  # A counter regression cannot reattribute the old push to a later corpse.
            loot.update(phase='window_ready', pendingCorpseGuid='41', lootWindowsObserved='6', itemsStoredConfirmed='23')
            self.assertEqual(self.next_need(runner), area + ['102'])

    def test_member_need_binds_exact_quest_item_and_limits_source_entries(self):
        self.item_member()
        sid = self.rpc.sid
        source = ('local tasks=(function()\n' + (ROOT / 'behaviors/task-stack.lua').read_text() +
                  '\nend)()\nlocal policy=(function()\n' + self.source.read_text() +
                  '\nend)()\nreturn {decide=policy.questing.member_message}')
        item = self.rpc.journal_targets[0]
        journal = self.rpc.call('buddy-quests.journal', {})
        scope = dict(sessionId=sid, selfGuid='87', visitId='5', mapId=0)
        state = dict(body=dict(sessionId=sid, selfGuid='87'), now=100,
                     observations=dict(quests=self.rpc.quest, journal=journal, party=self.rpc.call('buddy-party.state', {}),
                                       world=dict(self=dict(guid='87', present=True, mapKnown=True)),
                                       encounter=scope.copy(), loot=self.rpc.loot_state),
                     memory=dict(lootSample=scope, dropSources={'50432': {'299': 1}, '99': {'721': 1}},
                                 poi={'7': dict(sessionId=sid, objective=dict(objectiveIndex=4, radiusYards=100))}))

        def entries():
            return self.bridge.evaluate(source, state)['body'].split('|')[8:]

        row = journal['entries'][0]
        self.assertEqual(entries(), ['299'])
        for targets, expected in [
                ([dict(item, targetId=100)], []),
                ([dict(item, kind='SOURCE_ITEM')], []),
                ([dict(item, index=1)], []),
                ([dict(item, currentKnown=True, currentCount=8)], []),
                ([item, dict(item, index=1, targetId=99)], []),
                ([item, dict(kind='CREATURE', targetId=6)], ['6'])]:
            row['targets'] = targets
            self.assertEqual(entries(), expected, targets)
        row['targets'] = [item]
        journal['entries'].insert(0, dict(row, questId=8, targets=[dict(item, targetId=99)]))
        self.assertEqual(entries(), ['299'])
        journal['entries'][0]['questId'] = 7
        self.assertEqual(entries(), [])
        journal['entries'].pop(0)
        journal['questLogRevision'] = '0'
        self.assertEqual(entries(), [])
        journal['questLogRevision'] = self.rpc.quest['questLogRevision']
        journal['sessionId'] = 'other'
        self.assertEqual(entries(), [])
        journal['sessionId'] = sid
        for key in ('sessionId', 'selfGuid', 'visitId'):
            state['observations']['encounter'][key] = 'other'
            self.assertEqual(entries(), [], key)
            state['observations']['encounter'][key] = scope[key]
        self.rpc.loot_state['sessionId'] = 'other'
        self.assertEqual(entries(), [])
        self.rpc.loot_state['sessionId'] = sid
        state['memory']['dropSources']['50432'] = {'0': 1, '-1': 1, '1.5': 1, '1e300': 1,
                                                   '4294967296': 1, 'bad': 1, '2': 0, '3': -5, '4': 1}
        self.assertEqual(entries(), ['4'])
        state['memory']['dropSources']['50432'] = {str(4000000000 + i): 1 for i in range(10)}
        bounded = entries()
        self.assertEqual(bounded, [str(4000000000 + i) for i in range(8)])
        self.assertLessEqual(len(self.bridge.evaluate(source, state)['body'].encode()), 200)
        state['memory'].pop('lootSample')
        self.assertEqual(entries(), [])

    def test_member_need_does_not_rebind_a_window_across_visits_or_gathers(self):
        self.item_member()
        loot = self.rpc.loot_state
        item = dict(itemId=50432, count=1)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            area = self.next_need(runner)
            self.member_drop(runner, 299)
            self.assertEqual(self.next_need(runner), area + ['299'])
            self.rpc.lootable_corpses = [dict(guid='44', entry=721)]
            loot.update(phase='window_ready', pendingCorpseGuid='44', lootWindowsObserved='2')
            runner.tick()
            self.rpc.visit_id = '6'
            self.rpc.lootable_corpses = []
            loot.update(phase='idle', pendingCorpseGuid='0', lastCorpseGuid='44',
                        itemsStoredConfirmed='2', recentItems=[item]*2)
            self.assertEqual(self.next_need(runner), area)  # Neither old pick nor crossing push.
            self.rpc.lootable_corpses = [dict(guid='45', entry=69)]
            loot.update(phase='window_ready', pendingCorpseGuid='45', pendingGameObjectGuid='46',
                        lootWindowsObserved='3', itemsStoredConfirmed='3', recentItems=[item]*3)
            runner.tick()  # Contradictory source evidence must not teach the party a drop.
            loot.update(phase='idle', pendingCorpseGuid='0', pendingGameObjectGuid='0')
            runner.tick()
            self.assertEqual(self.next_need(runner), area)
            self.member_drop(runner, 69)
            self.assertEqual(self.next_need(runner), area + ['69'])
            loot.update(lastGather=dict(questId=7, itemId=50432))
            self.assertEqual(self.next_need(runner), area)

    def test_member_drop_requires_the_same_world_character_and_map(self):
        for mode, mismatch in [('character', dict(guid='999')), ('map', dict(mapKnown=True, mapId=1))]:
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                self.rpc = Endpoint()
                self.item_member()
                runner = self.runner(store)
                area = self.next_need(runner)
                call = self.rpc.call

                def other_world(method, params, timeout=5):
                    reply = call(method, params, timeout)
                    if method == 'buddy-world.snapshot':
                        reply['self'].update(mismatch)
                    return reply

                with mock.patch.object(self.rpc, 'call', other_world):
                    self.member_drop(runner, 299)
                self.assertEqual(self.next_need(runner), area)
                self.member_drop(runner, 69)
                self.assertEqual(self.next_need(runner), area + ['69'])

    def configured_member(self):
        self.item_member()
        self.rpc.poi_blocks = self.rpc.poi_blocks[:1]  # A real turn-in block and no hunting pin.
        self.goal['params']['objectives'] = [dict(questId=7, objectiveIndex=4, mapId=0, x=91, y=7, z=5,
                                                  radiusYards=28, entries=[40, 475])]

    def test_member_keeps_configured_item_need_after_leader_finishes_first(self):
        self.configured_member()
        with host.Store(self.folder / 'member') as store:
            runner = self.runner(store)
            need = self.next_need(runner)
            self.assertEqual(need, ['NEED', '7', '4', '0', '91', '7', '5', '28'])
            self.assertNotIn('objective', runner.data['memory']['poi']['7'])
            self.member_drop(runner, 40)
            for _ in range(3):
                runner.tick()
            self.assertEqual(len(self.rpc.sent_messages), 1)  # No spurious DONE, no repeated NEED.
            need = self.next_need(runner)
            self.assertEqual(need[8:], ['40'])  # The configured candidate 475 has no witnessed drop.
            self.assertFalse(self.rpc.events)
            self.rpc.quest['questLog'][0]['complete'] = True
            self.until(runner, lambda: len(self.rpc.sent_messages) >= 4)
            done = self.rpc.sent_messages[2].split('|')
            self.assertEqual(done, ['DONE', '7', '4'])
            self.assertEqual(self.rpc.sent_messages[3].split('|')[:4], ['TURNIN', '7', '0', '-60'])

        self.rpc = Endpoint()
        self.auto_goal()
        self.rpc.quest['questLog'][0]['complete'] = True
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=100, fields=need)]
        with host.Store(self.folder / 'leader') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['task'], lead['entries'], lead['anchor']),
                             ('lead_objective', [40], dict(x=91, y=7, z=5)))
            self.rpc.party_messages.append(dict(senderGuid='88', sequence='2', ageMs=10, fields=done))
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead['id']))

    def test_configured_member_matches_one_current_journal_target_and_preserves_unknowns(self):
        self.configured_member()
        sid = self.rpc.sid
        source = ('local tasks=(function()\n' + (ROOT / 'behaviors/task-stack.lua').read_text() +
                  '\nend)()\nlocal policy=(function()\n' + self.source.read_text() +
                  '\nend)()\nreturn {decide=function(s) local r=policy.questing.member_message(s); '
                  'return {body=r and r.body or "",scope=s.memory.toldKey} end}')
        base = dict(body=dict(sessionId=sid, selfGuid='87'), goal=self.goal, now=150,
                    observations=dict(quests=self.rpc.quest, journal=self.rpc.call('buddy-quests.journal', {}),
                        party=self.rpc.call('buddy-party.state', {}), world=self.rpc.call('buddy-world.snapshot', {}),
                        encounter=self.rpc.call('buddy-actions.encounter_observation', {}), actions=self.rpc.actions()),
                    memory=dict(poi={'7': dict(sessionId=sid, state='no_map_hint', at=145)}))
        area = base['goal']['params']['objectives'][0]
        area.pop('objectiveIndex')  # A one-target goal need not repeat the slot.
        expected = 'NEED|7|4|0|91|7|5|28'
        sample = self.bridge.evaluate(source, base)
        self.assertEqual(sample['body'], expected)
        self.assertNotIn('objectiveIndex', area)
        state = copy.deepcopy(base)
        state['observations']['journal']['entries'][0]['targets'] = [
            dict(kind='CREATURE', index=1, targetId=6, requiredCount=3)]
        self.assertEqual(self.bridge.evaluate(source, state)['body'], 'NEED|7|1|0|91|7|5|28|6')
        state['memory']['poi']['7'].update(state='located', objective=dict(objectiveIndex=1, mapId=0, x=130, y=2, z=6, radiusYards=44))
        self.assertEqual(self.bridge.evaluate(source, state)['body'], 'NEED|7|1|0|130|2|6|44|6')

        for change in ('old journal', 'foreign journal', 'other quest', 'duplicate', 'targets', 'slot', 'unsupported',
                       'two areas', 'invalid area', 'old map', 'no reply', 'read error', 'no floor', 'unknown group',
                       'foreign encounter', 'other map', 'foreign world', 'offline leader', 'bad visit', 'torn log'):
            with self.subTest(change=change):
                state = copy.deepcopy(base)
                obs = state['observations']
                journal, row = obs['journal'], obs['journal']['entries'][0]
                rows = state['goal']['params']['objectives']
                poi = state['memory']['poi']['7']
                if change == 'old journal':
                    journal['questLogRevision'] = '2'
                elif change == 'foreign journal':
                    journal['sessionId'] = 'foreign'
                elif change == 'other quest':
                    row['questId'] = 8
                elif change == 'duplicate':
                    journal['entries'].append(dict(row))
                elif change == 'targets':
                    row['targets'].append(dict(kind='ITEM', index=1, targetId=20, requiredCount=3))
                elif change == 'slot':
                    rows[0]['objectiveIndex'] = 1
                elif change == 'unsupported':
                    row['targets'][0]['kind'] = 'GAMEOBJECT'
                elif change == 'two areas':
                    rows.append(dict(rows[0], x=100))
                elif change == 'invalid area':
                    rows[0]['radiusYards'] = 101
                elif change == 'old map':
                    poi['sessionId'] = 'old'
                elif change in ('no reply', 'no floor', 'read error'):
                    poi['state'] = change.replace(' ', '_')
                elif change == 'unknown group':
                    obs['party']['group'].pop('known')
                elif change == 'foreign encounter':
                    obs['encounter']['selfGuid'] = '88'
                elif change == 'other map':
                    obs['encounter']['mapId'] = 1
                elif change == 'foreign world':
                    obs['world']['self']['guid'] = '88'
                elif change == 'offline leader':
                    obs['party']['group']['members'][1]['online'] = False
                elif change == 'bad visit':
                    obs['encounter']['visitId'] = '0'
                else:
                    obs['quests']['questLog'].pop()
                self.assertEqual(self.bridge.evaluate(source, state)['body'], '')
                state['memory'].update(toldKey=sample['scope'], toldParty={'7': dict(kind='NEED', objectiveIndex=4, at=50)})
                self.assertEqual(self.bridge.evaluate(source, state)['body'], '')  # Neither resend nor spurious DONE.

        for change in ('complete', 'abandoned'):
            # The two reads can straddle a log update. A newer journal
            # still has this quest open, so a stale DONE would mislead the party.
            state = copy.deepcopy(base)
            state['memory'].update(toldKey=sample['scope'], toldParty={'7': dict(kind='NEED', objectiveIndex=4, at=149)})
            quests, journal = state['observations']['quests'], state['observations']['journal']
            quests['questLog'][0] = dict(questId=7, complete=True) if change == 'complete' else {}
            journal['questLogRevision'] = '2'
            self.assertEqual(self.bridge.evaluate(source, state)['body'], '', change)
            quests['questLogRevision'] = '2'
            quests['questLog'][0] = dict(questId=7)
            self.assertEqual(self.bridge.evaluate(source, state)['body'], '', change)
            quests['questLogRevision'] = '3'
            quests['questLog'][0] = dict(questId=7, complete=True) if change == 'complete' else {}
            self.assertEqual(self.bridge.evaluate(source, state)['body'], 'DONE|7|4', change)
            journal['questLogRevision'] = '3'
            if change == 'complete':
                journal['entries'][0]['complete'] = True
            else:
                journal['entries'] = []
            self.assertEqual(self.bridge.evaluate(source, state)['body'], 'DONE|7|4', change)

        for change in ('complete', 'failed', 'abandoned', 'finished target', 'withdrawn area'):
            state = copy.deepcopy(base)
            state['memory'].update(toldKey=sample['scope'], toldParty={'7': dict(kind='NEED', objectiveIndex=4, at=149)})
            if change == 'withdrawn area':
                state['goal']['params']['objectives'] = []
            elif change == 'finished target':
                state['observations']['journal']['entries'][0]['targets'][0].update(currentKnown=True, currentCount=8)
            elif change == 'abandoned':
                state['observations']['quests']['questLog'][0] = {}
            else:
                state['observations']['quests']['questLog'][0][change] = True
            self.assertEqual(self.bridge.evaluate(source, state)['body'], 'DONE|7|4', change)

    def test_configured_member_does_not_replace_a_failed_objective_floor_with_a_guess(self):
        self.item_member()
        self.goal['params']['objectives'] = [dict(questId=7, mapId=0, x=91, y=7, z=5, radiusYards=28)]
        call = self.rpc.call

        def no_floor(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-actions.ground_layers' and params['points'][0]['x'] > 0:
                value['columns'] = []
            return value

        self.rpc.call = no_floor
        with host.Store(self.folder / 'no floor') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.have_messages, limit=35)
            for _ in range(4):
                runner.tick()
            located = runner.data['memory']['poi']['7']
            self.assertTrue(located['turnin'] and located['objectiveUnresolved'])
            self.assertFalse(self.rpc.sent_messages or self.rpc.events)

    def test_configured_member_preserves_unknown_need_and_done_after_handoff(self):
        for kind in ('NEED', 'DONE'):
            with self.subTest(kind=kind), host.Store(self.folder / kind) as store:
                self.rpc = Endpoint()
                self.configured_member()
                call = self.rpc.call

                def uncertain(method, params, timeout=5):
                    value = call(method, params, timeout)
                    if method == 'buddy-actions.send_party_message' and params['body'].startswith(kind + '|'):
                        raise host.Error('rpc_result_unconfirmed')
                    return value

                self.rpc.call = uncertain
                runner = self.runner(store)
                if kind == 'DONE':
                    self.next_need(runner)
                    self.rpc.quest['questLog'][0]['complete'] = True
                self.until(runner, lambda: any(m.startswith(kind + '|') for m in self.rpc.sent_messages), limit=35)
                pending = copy.deepcopy(runner.data['pending'])
                self.assertTrue(pending)
                self.rpc.leader = self.rpc.guid
                runner = self.runner(store)
                for _ in range(3):
                    runner.tick()
                self.assertEqual(runner.data['pending'], pending)
                self.assertEqual(sum(m.startswith(kind + '|') for m in self.rpc.sent_messages), 1)
                self.assertFalse(self.rpc.events)

    def test_auto_leader_takes_up_an_area_need_that_names_no_creature(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000,
                                        fields=['NEED', '33', '4', '0', '150.0', '0.0', '5.0', '100'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: 'quest_objective:33' in (runner.data['memory'].get('deferredQuests') or {})
                       or self.rpc.events, limit=40)
            # No creature in the area to offer (before #801 none are looked
            # for), so the leader takes the need up and defers it, not ignores it.
            row = (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:33') or {}
            self.assertIn(row.get('reason'), ('objective_entries_unknown', 'objective_sources_unobserved'))
            self.assertEqual(row.get('data', {}).get('radiusYards'), 100)

    def test_auto_member_says_its_needs_again_to_a_new_leader(self):
        self.auto_goal(); self.rpc.leader = '88'
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.sent_messages, limit=40)
            for _ in range(3): runner.tick()
            self.assertEqual(len(self.rpc.sent_messages), 1)
            self.rpc.leader = '89'  # Leadership passed on: the new leader has not heard it.
            self.until(runner, lambda: len(self.rpc.sent_messages) == 2, limit=10)
            self.assertEqual(self.rpc.sent_messages[1], self.rpc.sent_messages[0])

    def test_auto_leader_leads_a_members_need_until_it_is_done(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]  # Nothing of its own left.
        need = dict(senderGuid='88', sequence='1', ageMs=1000, fields=['NEED', '33', '0', '0', '150.0', '0.0', '5.0', '40', '299', '69'])
        self.rpc.party_messages = [need]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']
            self.assertEqual((lead['task'], lead['entries'], lead['anchor'], lead['radiusYards']),
                             ('lead_objective', [299, 69], dict(x=150, y=0, z=5), 40))
            self.rpc.party_messages = [need, dict(senderGuid='88', sequence='2', ageMs=10, fields=['DONE', '33', '0'])]
            self.until(runner, lambda: len(self.rpc.events) >= 2, limit=20)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=lead['id']))

    def test_auto_leader_leads_a_need_again_after_it_lapsed_and_came_back(self):
        # Live 14 Dec: the need lapsed while the member was busy, the lead was
        # canceled, and when the need came back the frame waited forever.
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        need = dict(senderGuid='88', sequence='1', ageMs=1000, fields=['NEED', '33', '0', '0', '150.0', '0.0', '5.0', '40', '299'])
        self.rpc.party_messages = [need]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            first = self.rpc.events[0]['value']['id']
            self.rpc.party_messages = []
            real = time.time
            with mock.patch.object(time, 'time', lambda: real() + 301):  # Lapsed: not said for five minutes.
                self.until(runner, lambda: len(self.rpc.events) >= 2, limit=20)
                self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=first))
                self.rpc.party_messages = [dict(need, sequence='2')]  # Said again.
                self.until(runner, lambda: len(self.rpc.events) >= 3, limit=20)
                again = self.rpc.events[2]['value']
                self.assertEqual((again['task'], again['entries']), ('lead_objective', [299]))
                self.assertNotEqual(again['id'], first)

    def test_auto_leader_keeps_a_need_the_client_no_longer_holds(self):
        # Live 14 Dec: the client keeps a party message for a minute; members
        # busy at givers resend later, so the leader ended and retook its lead.
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['NEED', '33', '0', '0', '150.0', '0.0', '5.0', '40', '299'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            self.rpc.party_messages = []  # Aged out of the client's window.
            for _ in range(20): runner.tick()
            self.assertEqual([e['value']['task'] for e in self.rpc.events], ['lead_objective'])

    def test_auto_leader_ignores_stale_or_non_member_needs(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=900000, fields=['NEED', '33', '0', '0', '150', '0', '5', '40', '299']),
                                   dict(senderGuid='4242', sequence='2', ageMs=10, fields=['NEED', '34', '0', '0', '150', '0', '5', '40', '299'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for _ in range(15): runner.tick()
    def test_member_waiting_for_a_leader_gives_its_movement_hold_back(self):
        # Review of #771: a member's objective waiting in not_party_leader must not hold movement.
        self.rpc.leader = '88'
        self.goal['params']['holdMovementWhileBusy'] = True  # The bundle goal already allows and selects the hold.
        rpc, hold, base_actions, base_call = self.rpc, {}, self.rpc.actions, self.rpc.call
        def actions():
            value = base_actions()
            value['movementOwner'] = dict(active=True, owner='expedition_member_work', remainingMs=30000) if hold.get('token') else {}
            return value
        def call(method, params, timeout=5):
            if method == 'buddy-actions.acquire_movement':
                rpc.calls.append((method, copy.deepcopy(params))); hold['token'] = 't1'
                return dict(token='t1', state=actions())
            if method == 'buddy-actions.release_movement':
                rpc.calls.append((method, copy.deepcopy(params))); hold['token'] = None
                return actions()
            return base_call(method, params, timeout)
        rpc.actions, rpc.call = actions, call
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            # K17: a member no longer takes the objective itself; it neither
            # walks off nor holds movement, so it keeps following.
            for _ in range(15): runner.tick()
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (10, 0))
            self.assertEqual(self.count_calls('buddy-actions.acquire_movement'), 0)
            self.assertEqual(self.rpc.events, [])

    def test_auto_giver_legacy_browse_without_offer_evidence_is_read_once(self):
        # Dec 17 runner shape: same level, log and complete set even though
        # no offer query for this giver was ever recorded.
        self.auto_goal()
        self.rpc.group_guid = None
        self.rpc.quest['questLogRevision'] = '9'
        self.rpc.quest['questLog'][:5] = [dict(questId=i, complete=i in (33, 54, 2158))
                                          for i in (6, 33, 54, 2158, 60)]
        self.rpc.offer_quests = [dict(questId=6, available=False)]
        self.rpc.poi_blocks = []
        call = self.rpc.call
        def level_five(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot': value['self'].update(levelKnown=True, level=5)
            return value
        self.rpc.call = level_five
        for x in (10, 80):
            with self.subTest(giver_x=x), host.Store(self.folder / str(x)) as store:
                self.rpc.calls.clear()
                self.rpc.giver_x = x
                self.rpc.discover()
                runner = self.runner(store)
                runner.data['memory']['browsed'] = {self.rpc.npc: dict(revision='9', level=5,
                    complete='3:2245:4660969', at=time.time() - 420)}
                self.until(runner, lambda: self.count_calls('buddy-quests.offer') == 1, limit=25)
                runner.tick()
                read = runner.data['memory']['browsed'][self.rpc.npc]
                self.assertEqual(read['offerRevision'], '8')
                self.assertEqual(read['complete'], '3:2245:4660969')
                with mock.patch('time.time', return_value=time.time() + 700):
                    for _ in range(6): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-quests.accept'), 0)

    def arrived_with_another_hunt(self, store, clock):
        now = clock.return_value
        self.item_member()
        rpc = self.rpc
        self.goal['params']['nearbyGiverYards'] = 30
        rpc.extra_members, rpc.leader = ['89', '90', '91'], None
        rpc.pose.update(x=10, y=0, z=5, estimated=False)
        rpc.quest['questLog'][:2] = [dict(questId=701, complete=True), dict(questId=7)]
        rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        # The giver is visible after a walk to the marker, but not yet in reach.
        rpc.giver_x = 114.4
        rpc.discover()
        runner = self.runner(store)
        runner.data['memory'] = dict(stack=[dict(kind='journal_sync', stage='start', data={})],
            poi={'701': dict(state='located', sessionId=rpc.sid, at=now-40, turnin=dict(mapId=0, x=100, y=0, z=5)),
                 '7': dict(state='located', sessionId=rpc.sid, at=now-40,
                           objective=dict(mapId=0, x=670, y=0, z=5, objectiveIndex=4, radiusYards=100))},
            browsed={rpc.npc: dict(offerRevision='3', level=0, revision=rpc.quest['questLogRevision'], complete='0:0:0')},
            haveSent=dict(body='HAVE|7|701', key='87|5|87|88|89|90|91', at=now),
            deferredQuests={'quest_objective:7': dict(reason='travel_arrival_not_observed', retryAfter=now+99)},
            discoveredAt=now-2)
        for _ in range(14):
            runner.tick()
            clock.return_value += 3.1
            if runner.data['memory'].get('turninVisit'):
                break
        self.assertTrue(runner.data['memory']['turninVisit']['afterTravel'])
        self.assertEqual(rpc.pose['x'], 100)
        runner.data['memory']['deferredQuests'].pop('quest_objective:7', None)
        self.until(runner, lambda: runner.data['phase'] == 'nearby_givers_discovered')
        return runner

    def test_own_marker_allows_one_nearby_inquiry_before_new_hunt(self):
        with host.Store(self.folder / 'arrival') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.arrived_with_another_hunt(store, clock)
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'], [100, 114.4])
            self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'))
            self.assertEqual([self.count_calls('buddy-quests.' + k) for k in ('offer', 'turn_in', 'claim_reward')], [1, 1, 1])
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))
            self.rpc.confirm_reward()
            self.until(runner, lambda: '701' in runner.data['memory'].get('completed', {}))
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'][-1], 670)


    def test_own_marker_requires_one_current_visit_and_available_giver(self):
        for change in ('already_used', 'stale', 'before', 'old_read', 'missing_pose', 'moved', 'not_traveled',
                       'not_complete', 'visit', 'group', 'no_giver', 'remote', 'other_floor', 'member',
                       'stale_pose', 'inconsistent_pose', 'wrong_map', 'unknown_position'):
            with self.subTest(change=change), host.Store(self.folder / change) as store, \
                    mock.patch.object(time, 'time', return_value=time.time()) as clock:
                self.rpc = rpc = Endpoint()
                runner = self.arrived_with_another_hunt(store, clock)
                m = runner.data['memory']
                visit = m['turninVisit']
                if change == 'stale_pose': rpc.pose['revision'] = '1'
                if change == 'inconsistent_pose': rpc.pose['x'] += 1
                if change == 'wrong_map': visit['pose']['mapId'] = 1
                if change == 'unknown_position': visit['pose']['known'] = False
                if change == 'already_used': visit['inquiry'] = True
                if change == 'stale': visit['at'] = clock.return_value - 75
                if change == 'before': visit['at'] = clock.return_value + 1
                if change == 'old_read': m['discoveredAt'] = visit['at'] - 1
                if change == 'missing_pose': visit.pop('pose')
                if change == 'moved': rpc.pose.update(y=4)
                if change == 'not_traveled': visit['afterTravel'] = False
                if change == 'not_complete': rpc.quest['questLog'][0]['complete'] = False
                if change == 'visit': visit['point']['turnin']['visitId'] = '4'
                if change == 'group': rpc.group_guid = '901'
                if change == 'no_giver': rpc.quest['nearby'] = []
                if change == 'remote': rpc.quest['nearby'][0]['creature']['x'] = 131
                if change == 'other_floor': rpc.quest['nearby'][0]['creature']['z'] = 37
                if change == 'member': visit['point']['turnin']['member'] = '88'
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') > 1, limit=5)
                self.assertEqual([p['x'] for method, p in rpc.calls if method == 'buddy-actions.plan_route_leg'], [100, 670])
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)

    def test_own_marker_rechecks_unissued_walk_and_releases_only_its_lease(self):
        for change in ('visit', 'group', 'replaced', 'gone', 'new_floor', 'expired', 'marker', 'quest', 'leadership'):
            with self.subTest(change=change), host.Store(self.folder / change) as store, \
                    mock.patch.object(time, 'time', return_value=time.time()) as clock:
                self.rpc = rpc = Endpoint()
                runner = self.arrived_with_another_hunt(store, clock)
                taken = change in ('quest', 'visit', 'leadership')
                boundary = 'acquire_interaction' if taken else 'plan_route_leg'
                self.until(runner, lambda: self.count_calls('buddy-actions.' + boundary) == 2)
                m = runner.data['memory']
                if change == 'visit': rpc.visit_id = '6'
                if change == 'group': rpc.group_guid = '902'
                if change == 'replaced': rpc.quest['nearby'][0]['creature']['guid'] = '993'
                if change == 'gone': rpc.quest['nearby'] = []
                if change == 'new_floor': rpc.quest['nearby'][0]['creature']['z'] += 4
                if change == 'expired': clock.return_value = m['turninVisit']['at'] + 75
                if change == 'marker': m['poi']['701']['turnin']['x'] += 10
                if change == 'quest': rpc.quest['questLog'][0] = {}
                if change == 'leadership': rpc.leader = '88'
                terminal = 'following_leader' if change == 'leadership' else 'quest_child_deferred'
                self.until(runner, lambda: runner.data['phase'] == terminal, limit=6)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1 + taken)
                self.assertFalse(rpc.lease)
                self.assertFalse(runner.data.get('pending'))
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)

    def test_own_marker_asks_again_on_arrival_and_requires_the_same_giver(self):
        for change in ('foreign', 'guid', 'floor', 'visit', 'quest'):
            with self.subTest(change=change), host.Store(self.folder / change) as store, \
                    mock.patch.object(time, 'time', return_value=time.time()) as clock:
                self.rpc = rpc = Endpoint()
                runner = self.arrived_with_another_hunt(store, clock)
                self.until(runner, lambda: runner.data['phase'] == 'discovering_actual_giver')
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
                reply = runner.data['last']['response']
                if change == 'foreign': reply['sessionId'] = 'elsewhere'
                if change == 'guid': reply['nearby'][0]['creature']['guid'] = '991'
                if change == 'floor': reply['nearby'][0]['creature']['z'] += 1
                if change == 'visit': rpc.visit_id = '9'
                if change == 'quest': rpc.quest['questLog'][0] = {}
                self.until(runner, lambda: runner.data['phase'] == 'quest_child_deferred', limit=2)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertFalse(rpc.lease)

    def test_own_marker_does_not_turn_unrelated_offer_into_credit(self):
        with host.Store(self.folder / 'empty') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.arrived_with_another_hunt(store, clock)
            self.rpc.offer_quests = [dict(questId=999, available=False)]
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'], [100, 114.4, 670])
            self.assertEqual([self.count_calls('buddy-quests.' + k) for k in ('offer', 'turn_in', 'claim_reward')], [1, 0, 0])
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))

    def test_own_marker_keeps_ambiguous_offer_across_handoff_and_reopen(self):
        path = self.folder / 'unknown'
        with host.Store(path) as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.arrived_with_another_hunt(store, clock)
            call = self.rpc.call

            def unknown(method, params, timeout=5):
                reply = call(method, params, timeout)
                if method == 'buddy-quests.offer':
                    raise host.Error('rpc_result_unconfirmed')
                return reply

            self.rpc.call = unknown
            self.until(runner, lambda: self.count_calls('buddy-quests.offer') == 1)
            pending = runner.data['pending'][0]['id']
        with host.Store(path) as store, mock.patch.object(time, 'time', return_value=time.time() + 150):
            self.rpc.leader = '88'
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'][0]['id'], pending)
            self.assertEqual([self.count_calls('buddy-quests.' + k) for k in ('offer', 'turn_in', 'claim_reward')], [1, 0, 0])
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)

    def floor_giver(self, store):
        self.rpc = rpc = Endpoint()
        self.auto_goal()
        self.goal['params']['nearbyGiverYards'] = 30
        rpc.extra_members = ['89', '90', '91']
        rpc.quest['questLog'][0] = dict(questId=701, complete=True)
        rpc.poi_blocks = [dict(id=1, objectiveIndex=-1, mapId=0, points=[dict(x=10, y=0)])]
        rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        # Translated bell tower observation. The marker is downstairs, the
        # actual giver is 2.33 yards away on the map and 31.30 yards higher.
        self.upstairs = dict(x=10.51, y=2.274, z=36.30)
        discover = rpc.discover

        def observed():
            discover()
            near = rpc.quest['nearby'][0]
            near['creature'].update(self.upstairs)
            distance = math.dist([rpc.pose[k] for k in 'xyz'], [self.upstairs[k] for k in 'xyz'])
            near.update(distance=distance, canInteract=distance <= 4)

        rpc.discover = observed
        observed()
        runner = self.runner(store)
        self.until(runner, lambda: runner.data['memory'].get('turninVisit'), limit=30)
        self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
        self.assertIn('701', runner.data['memory']['turninTrips'])
        return runner

    def test_auto_leader_routes_to_a_witnessed_giver_above_the_visited_marker(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.floor_giver(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg'))
            request = next(p for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg')
            self.assertEqual({k: request[k] for k in 'xyz'}, self.upstairs)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'))
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'), limit=35)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 1)
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))
            self.rpc.confirm_reward()
            self.until(runner, lambda: '701' in runner.data['memory'].get('completed', {}))
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)

    def test_arrival_reads_an_interactable_giver_before_returning_to_a_due_marker(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.floor_giver(store)
            rpc = self.rpc
            # The independently measured staircase corridor starts at this landing.
            rpc.pose.update(x=7.04, y=25.52, revision='6')
            rpc.discover()
            rpc.plan_endpoints = [dict(self.upstairs, z=36.22)]
            call = rpc.call

            def corridor(method, params, timeout=5):
                value = call(method, params, timeout)
                if method == 'buddy-actions.plan_route_leg' and self.count_calls(method) == 1:
                    value.update(pathLength=144.38, pointCount=159, goalReached=True)
                return value

            rpc.call = corridor
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'))
            self.assertAlmostEqual(rpc.pose['z'], 36.22)
            # During the arrival discovery the old downstairs marker comes due.
            runner.data['memory']['discoveredAt'] = time.time()
            self.until(runner, lambda: rpc.quest['nearby'][0]['canInteract'])
            runner.data['memory']['turninTrips']['701'] = time.time() - 301
            self.until(runner, lambda: self.count_calls('buddy-quests.offer')
                       or self.count_calls('buddy-actions.plan_route_leg') > 1)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
            self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'))
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))

    def test_floor_route_requires_a_unique_current_witness_and_leader(self):
        for reason in ('absent', 'ambiguous', 'map', 'handoff', 'visit', 'moved'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                runner = self.floor_giver(store)
                near = self.rpc.quest['nearby']
                if reason in ('absent', 'ambiguous', 'map'):
                    if reason == 'absent':
                        near.clear()
                    elif reason == 'map':
                        near[0]['creature']['mapId'] = 1
                    else:
                        near.append(copy.deepcopy(near[0]))
                        near[-1]['creature']['guid'] = '222'
                    self.rpc.discover = lambda: None
                    for _ in range(8): runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                else:
                    self.until(runner, lambda: self.rpc.lease)
                    if reason == 'handoff':
                        self.rpc.leader = '88'
                    elif reason == 'visit':
                        self.rpc.visit_id = '6'
                    else:
                        near[0]['creature']['z'] += 1
                    self.until(runner, lambda: not self.rpc.lease)
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)

    def test_floor_route_rejects_invalid_corridors_and_keeps_the_trip_budget(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.floor_giver(store)
            call = self.rpc.call

            def invalid(method, params, timeout=5):
                reply = call(method, params, timeout)
                if method == 'buddy-actions.plan_route_leg':
                    reply['pathLength'] = 181
                return reply

            self.rpc.call = invalid
            plans = lambda: self.count_calls('buddy-actions.plan_route_leg')
            self.until(runner, lambda: plans() == 1)
            for n in (1, 2, 3):
                trip = runner.data['memory']['givers'][self.rpc.npc]
                self.assertEqual(trip['trips'], n)
                with mock.patch.object(time, 'time', return_value=trip['tripAt'] + 899):
                    for _ in range(12): runner.tick()
                    self.assertEqual(plans(), n)
                with mock.patch.object(time, 'time', return_value=trip['tripAt'] + 900):
                    if n < 3:
                        self.until(runner, lambda: plans() > n)
                    else:
                        for _ in range(12): runner.tick()
                        self.assertEqual(plans(), 3)
            self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)

    def test_floor_arrival_needs_an_offer_and_never_replays_an_uncertain_call(self):
        for outcome in ('no_match', 'unknown_travel', 'unknown_offer', 'unknown_claim'):
            with self.subTest(outcome=outcome), host.Store(self.folder / outcome) as store:
                runner = self.floor_giver(store)
                rpc = self.rpc
                if outcome == 'no_match':
                    rpc.offer_quests = [dict(questId=999, icon=4, available=False)]
                    self.until(runner, lambda: rpc.npc in runner.data['memory'].get('browsed', {}))
                    for _ in range(8): runner.tick()
                    self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                    self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                else:
                    target = dict(unknown_travel='buddy-actions.travel_to', unknown_offer='buddy-quests.offer',
                                  unknown_claim='buddy-quests.claim_reward')[outcome]
                    call = rpc.call

                    def uncertain(method, params, timeout=5):
                        result = call(method, params, timeout)
                        if method == target:
                            raise host.Error('rpc_result_unconfirmed')
                        return result

                    rpc.call = uncertain
                    self.until(runner, lambda: runner.data['pending'], limit=40)
                    receipt = runner.data['pending'][0]['id']
                    for _ in range(4): runner.tick()
                    self.assertEqual(runner.data['pending'][0]['id'], receipt)
                    self.assertEqual(self.count_calls(target), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                self.assertNotIn('701', runner.data['memory'].get('completed', {}))

    def test_arrival_skips_a_stale_cooling_or_inaccessible_giver_for_a_due_trip(self):
        for reason in ('cooling', 'out_of_reach', 'stale', 'unavailable'):
            with self.subTest(reason=reason), host.Store(self.folder / reason) as store:
                runner = self.floor_giver(store)
                rpc = self.rpc
                self.until(runner, lambda: rpc.quest['nearby'][0]['canInteract'])
                self.until(runner, lambda: not runner.data['memory']['stack'][0].get('waiting'))
                memory = runner.data['memory']
                memory['turninTrips']['701'] = time.time() - 301
                if reason == 'cooling':
                    memory['browseRetryAfter'] = {rpc.npc: time.time() + 25}
                elif reason == 'out_of_reach':
                    rpc.pose.update(x=16, revision='7')  # The older read still says interactable.
                elif reason == 'stale':
                    memory['discoveredAt'] = time.time() - 11
                else:
                    rpc.quest['nearby'][0]['canInteract'] = False
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') > 1
                           or self.count_calls('buddy-quests.offer'))
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
                requests = [p for m, p in rpc.calls if m == 'buddy-actions.plan_route_leg']
                self.assertEqual(requests[-1]['z'], 5)

    def test_floor_route_never_uses_cached_nearby_from_a_previous_visit(self):
        for stage in ('marker', 'arrival', 'read'):
            with self.subTest(stage=stage), host.Store(self.folder / stage) as store:
                runner = self.floor_giver(store)
                rpc = self.rpc
                if stage != 'marker':
                    self.until(runner, lambda: rpc.quest['nearby'][0]['canInteract'])
                    if stage == 'arrival':
                        self.until(runner, lambda: not runner.data['memory']['stack'][0].get('waiting'))
                    runner.data['memory']['turninTrips']['701'] = time.time() - 301
                rpc.visit_id = '6'
                # State retains the old list until the next successful discovery.
                rpc.discover = lambda: rpc.quest.update(nearby=[])
                for _ in range(14): runner.tick()
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
                moves = [p for m, p in rpc.calls if m == 'buddy-actions.travel_to']
                if stage == 'marker':
                    self.assertEqual(len(moves), 0)
                else:
                    self.assertEqual([p['z'] for p in moves], [36.3, 5])

    def test_floor_route_rechecks_offers_when_completion_or_revision_changes(self):
        for change in ('complete', 'revision', 'unchanged'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                runner = self.floor_giver(store)
                read = dict(offerRevision='3', revision='1', level=0, complete='1:701:491401')
                if change == 'complete':
                    read['complete'] = '0:0:0'
                elif change == 'revision':
                    self.rpc.quest['questLogRevision'] = '2'
                runner.data['memory']['browsed'] = {self.rpc.npc: read}
                if change == 'unchanged':
                    for _ in range(12): runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
                else:
                    self.until(runner, lambda: self.count_calls('buddy-quests.offer'))
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_floor_arrival_replaces_cached_discovery_and_prefers_a_usable_giver(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.floor_giver(store)
            rpc = self.rpc
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
            # The previous scan is from another place. Arrive, then rediscover.
            rpc.quest['nearby'] = []
            runner.data['memory']['discoveredAt'] = time.time()
            self.until(runner, lambda: rpc.quest['nearby'] and rpc.quest['nearby'][0]['canInteract'])
            self.until(runner, lambda: not runner.data['memory']['stack'][0].get('waiting'))
            runner.data['memory']['turninTrips']['701'] = time.time() - 301
            rpc.pose['x'] += 1.3
            rpc.pose['revision'] = '7'
            near = rpc.quest['nearby'][0]
            near.update(distance=1.3)
            blocked = copy.deepcopy(near)
            blocked['creature'].update(guid=str(int(rpc.npc) + 1), entry=2345, x=rpc.pose['x'],
                                       movementFlags=1, positionAgeMs='1700')
            blocked.update(canInteract=False, distance=0, blockedReason='moving_questgiver_position_stale')
            rpc.quest['nearby'].insert(0, blocked)
            self.until(runner, lambda: self.count_calls('buddy-quests.offer')
                       or self.count_calls('buddy-actions.plan_route_leg') > 1)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
            self.assertEqual([p['npcGuid'] for m, p in rpc.calls if m == 'buddy-quests.offer'], [rpc.npc])

    def test_auto_leader_walks_to_a_giver_it_saw_and_reads_it_once(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.goal['params']['townScanMax'] = 0  # Not this test's concern.
        self.rpc.giver_x = 200; self.rpc.discover()  # Seen, 200 yards off, never read.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-quests.offer') >= 1, limit=60)
            self.assertLessEqual(abs(self.rpc.pose['x'] - 200), 20)  # Walked over, then read it.
            for _ in range(10): runner.tick()
            self.assertEqual(self.count_calls('buddy-quests.offer'), 1)  # Read: not visited again at this level.

    def test_auto_leader_with_nothing_left_walks_to_the_nearest_unvisited_town(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.goal['params']['townScanMax'] = 4
        self.rpc.discover = lambda: self.rpc.quest.update(nearby=[])
        self.rpc.quest['nearby'] = []
        self.rpc.town_nodes = {1: dict(nodeId=1, mapId=0, x=-300, y=0, z=5, name='Near Town', mapReferenceKnown=True),
                               2: dict(nodeId=2, mapId=1, x=-20, y=0, z=5, name='Other Map', mapReferenceKnown=True),
                               3: dict(nodeId=3, mapId=0, x=900, y=0, z=5, name='Far Town', mapReferenceKnown=True)}
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (self.rpc.pose['x'], self.rpc.pose['y']) == (-300, 0), limit=60)
            self.assertEqual([p['nodeId'] for m, p in self.rpc.calls if m == 'buddy-actions.flightpath_reference'], [1, 2, 3, 4])
            # Then the next, 1200 yards on: beyond one native plan bound, so in hops.
            self.until(runner, lambda: (self.rpc.pose['x'], self.rpc.pose['y']) == (900, 0), limit=80)
            self.assertEqual(self.count_calls('buddy-actions.flightpath_reference'), 4)  # Read once.

    def test_auto_leader_passes_a_nearer_town_whose_creatures_are_too_high(self):
        self.auto_goal(); self.rpc.quest['questLog'] = [{} for _ in range(25)]
        self.goal['params']['townScanMax'] = 2
        self.rpc.discover = lambda: self.rpc.quest.update(nearby=[])
        self.rpc.quest['nearby'] = []
        self.rpc.town_nodes = {1: dict(nodeId=1, mapId=0, x=-200, y=0, z=5, name='Too High', mapReferenceKnown=True),
                               2: dict(nodeId=2, mapId=0, x=350, y=0, z=5, name='Right Level', mapReferenceKnown=True)}
        # Seen from here: level-20 creatures around the nearer town.
        self.rpc.targets = {str(i): dict(guid=str(i), attackable=True, levelKnown=True, level=20, positionKnown=True, npcFlags=0,
                                         mapId=0, x=-200 + i, y=10, z=5) for i in range(4)}
        call = self.rpc.call
        def fake(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot': value['self'].update(levelKnown=True, level=3)
            return value
        self.rpc.call = fake
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (self.rpc.pose['x'], self.rpc.pose['y']) == (350, 0), limit=60)
            self.assertTrue(all(p['x'] >= 10 for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'))  # Never toward it.

    def count_calls(self, method):
        return len([m for m, _ in self.rpc.calls if m == method])

    def test_item_objective_leads_area_hostiles_excluding_vendor_and_outside(self):
        self.rpc.journal_targets = [dict(kind='ITEM', targetId=50432, requiredCount=8)]
        creature = lambda guid, entry, x, npcFlags=0: dict(
            guid=guid, entry=entry, present=True, aliveKnown=True, alive=True,
            mapKnown=True, mapId=0, positionKnown=True, x=x, y=0, z=5, npcFlags=npcFlags)
        # Two hostiles in the area (entries 201, 202), a vendor (npcFlags=2), and one out of radius.
        self.rpc.nearby_creatures = [creature('101', 201, 100), creature('102', 202, 105),
                                     creature('103', 203, 100, npcFlags=2), creature('104', 204, 200)]
        self.rpc.targets = {'101': dict(attackable=True, factionTemplateHostileToSelf=True, factionTemplateFriendlyToSelf=False),
                                      '102': dict(attackable=True, factionTemplateHostileToSelf=True, factionTemplateFriendlyToSelf=False)}
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            lead = self.rpc.events[0]['value']
            self.assertEqual(lead['task'], 'lead_objective')
            self.assertEqual(lead['entries'], [201, 202])  # Vendor 203 and out-of-radius 204 excluded.

    def test_item_objective_accepts_neutral_and_rejects_friendly_or_unknown_faction(self):
        # Gazlowe PR 804 semantics: a neutral creature is hostile=false and
        # friendly=false, a friendly one is friendly=true, and an absent field
        # is unknown. Only attackable creatures with friendly==false are candidates.
        self.rpc.journal_targets = [dict(kind='ITEM', targetId=50432, requiredCount=8)]
        creature = lambda guid, entry, x: dict(
            guid=guid, entry=entry, present=True, aliveKnown=True, alive=True,
            mapKnown=True, mapId=0, positionKnown=True, x=x, y=0, z=5, npcFlags=0)
        # All three attackable and in the area: a neutral wolf, a friendly critter, an unknown.
        self.rpc.nearby_creatures = [creature('101', 201, 100), creature('102', 202, 105), creature('103', 203, 110)]
        self.rpc.targets = {'101': dict(attackable=True, factionTemplateHostileToSelf=False, factionTemplateFriendlyToSelf=False),
                                      '102': dict(attackable=True, factionTemplateHostileToSelf=False, factionTemplateFriendlyToSelf=True),
                                      '103': dict(attackable=True)}
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            lead = self.rpc.events[0]['value']
            self.assertEqual(lead['entries'], [201])  # Neutral only; friendly and unknown are not candidates.

    def test_learned_drop_source_replaces_area_candidates_on_reissue(self):
        self.goal['params']['objectives'][0]['reissueSeconds'] = 5
        self.rpc.journal_targets = [dict(kind='ITEM', targetId=50432, requiredCount=8)]
        creature = lambda guid, entry, x: dict(
            guid=guid, entry=entry, present=True, aliveKnown=True, alive=True,
            mapKnown=True, mapId=0, positionKnown=True, x=x, y=0, z=5, npcFlags=0)
        self.rpc.nearby_creatures = [creature('101', 201, 100), creature('102', 202, 105)]
        self.rpc.targets = {'101': dict(attackable=True, factionTemplateHostileToSelf=True, factionTemplateFriendlyToSelf=False),
                                      '102': dict(attackable=True, factionTemplateHostileToSelf=True, factionTemplateFriendlyToSelf=False)}
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.assertEqual(self.rpc.events[0]['value']['entries'], [201, 202])  # Area candidates first.
            # A loot from corpse guid '5001' (entry 301) yields the quest item.
            self.rpc.lootable_corpses = [dict(guid='5001', entry=301)]
            self.rpc.loot_state = dict(phase='looting', lastCorpseGuid='5001',
                recentItems=[dict(itemId=50432, count=1)], lastGather={})
            for _ in range(2): runner.tick()  # learn_drop_sources records the source.
            self.rpc.lead_phase = 'observed_guardians_defeated_pylon_unverified'
            runner.data['memory']['stack'][-1]['sentAt'] -= 10
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertEqual(self.rpc.events[1]['value']['entries'], [301])  # Learned source only.

    def test_item_objective_with_no_observed_sources_blocks_and_defers(self):
        self.rpc.journal_targets = [dict(kind='ITEM', targetId=50432, requiredCount=8)]
        # No nearby creatures, no encounter targets, no learned drops.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (runner.data['memory'].get('deferredQuests') or {}).get('quest_objective:7'), limit=40)
            self.assertEqual(self.rpc.events, [])  # No lead was sent.
            deferred = runner.data['memory']['deferredQuests']['quest_objective:7']
            self.assertEqual(deferred['reason'], 'objective_sources_unobserved')

    def test_ended_lead_is_reissued_with_a_new_id(self):
        self.goal['params']['objectives'][0]['reissueSeconds'] = 5
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'observed_guardians_defeated_pylon_unverified'
            runner.data['memory']['stack'][-1]['sentAt'] -= 10
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertNotEqual(self.rpc.events[1]['value']['id'], self.rpc.events[0]['value']['id'])
            self.assertEqual(self.rpc.events[1]['value']['task'], 'lead_objective')

    def regroup_on_road(self, store):
        # Goldshire, Dec 18. The leader turned around for one unseen member.
        # The party crossed paths between the second acquire and movement.
        self.rpc = rpc = Endpoint()
        rpc.extra_members = ['89', '90', '91']
        rpc.pose.update(x=-8941.23, y=-142.81, z=83.41)
        rpc.plan_endpoints = [dict(x=-9086.29, y=-136.32, z=105.50),
                              dict(x=-9207.95, y=-69.61, z=74.56)]
        rpc.party_messages = [dict(senderGuid='91', sequence='1', ageMs=0,
            fields=['NEED', '33', '4', '0', '-8859', '-147.4', '80.8', '100'])]
        rpc.events = [dict(value=dict(task='lead_objective', id='lead'))]
        rpc.lead_phase = 'waiting_for_party_readiness'
        rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
        rpc.visible = rpc.extra_members[:]
        call = rpc.call

        def observe(method, params, timeout=5):
            if method == getattr(rpc, 'uncertain', None):
                rpc.calls.append((method, copy.deepcopy(params)))
                raise host.Error('rpc_result_unconfirmed')
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['nearbyPlayers'] = [dict(guid=g, present=True) for g in rpc.visible]
            return value

        rpc.call = observe
        runner = self.runner(store)
        now = time.time()
        runner.data['memory'] = dict(regroup=dict(mapId=0, x=-9464.903, y=28.31, z=56.34, at=now-600),
            stack=[dict(kind='journal_sync', stage='start', data={}),
                   dict(kind='quest_objective', stage='start', leadId='lead', sentAt=now-47, missingSince=now-46,
                        data=dict(source='party_need', questId=33, objectiveIndex=4,
                                  mapId=0, x=-8859, y=-147.4, z=80.8, radiusYards=100))])
        runner.tick()
        self.assertEqual(rpc.events[-1]['value'], dict(task='cancel_task', id='lead'))
        return runner

    def test_reunion_after_acquire_releases_without_another_regroup_leg(self):
        with host.Store(self.folder / 'meeting') as store:
            runner = self.regroup_on_road(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.acquire_interaction') == 2)
            token = self.rpc.lease
            runner = self.runner(store)  # Reopen the waiting frame after acquisition.
            self.rpc.visible.append('88')
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            releases = [p for m, p in self.rpc.calls if m == 'buddy-actions.release_interaction']
            self.assertEqual(len(releases), 2)
            self.assertEqual(releases[-1], dict(owner='exploration', token=token))
            runner.tick()
            self.assertFalse(self.rpc.lease)
            self.assertEqual(runner.data['phase'], 'party_reunited')
            self.assertNotIn('completed', runner.data['memory'])
            self.assertFalse(runner.data['pending'])
            self.assertEqual(self.rpc.pose['x'], -9086.29)
            self.assertEqual(len(self.rpc.events), 2)
            # The party need is still fresh. Plan toward the actual objective.
            runner.tick()
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'],
                             [-9464.903, -9464.903, -8859])

    def test_reunion_before_the_first_acquire(self):
        for stage in ('cancel', 'plan'):
            with self.subTest(stage=stage), host.Store(self.folder / stage) as store:
                runner = self.regroup_on_road(store)
                if stage == 'plan':
                    runner.tick()
                    self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.rpc.visible.append('88')
                runner.tick()
                self.assertEqual(runner.data['phase'], 'party_reunited')
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_unseen_member_is_not_a_reunion(self):
        with host.Store(self.folder / 'still-missing') as store:
            runner = self.regroup_on_road(store)
            self.until(runner, lambda: self.rpc.lease)
            # The old location is refreshed even when the missing peer is offline.
            self.rpc.member_offline = True
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertNotEqual(runner.data['phase'], 'party_reunited')

    def test_regroup_retires_on_handoff_after_acquire(self):
        for change in ('leader', 'disband', 'regroup', 'roster', 'visit', 'unknown'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                runner = self.regroup_on_road(store)
                self.until(runner, lambda: self.rpc.lease)
                token = self.rpc.lease
                if change == 'leader':
                    self.rpc.leader = '88'
                elif change == 'disband':
                    self.rpc.group_guid = None
                elif change == 'regroup':
                    self.rpc.group_guid = '901'
                elif change == 'roster':
                    self.rpc.extra_members.append('92')
                elif change == 'visit':
                    self.rpc.visit_id = '6'
                else:
                    self.rpc.group_override = dict(inGroup=True, leaderGuid='87', members=[])
                for _ in range(3):
                    runner.tick()
                self.assertEqual([p['token'] for m, p in self.rpc.calls if m == 'buddy-actions.release_interaction'], [token])
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(runner.data['phase'], 'regroup_changed')
                self.assertEqual([f['kind'] for f in runner.data['memory']['stack']], ['journal_sync'])

    def test_reunion_settles_dispatched_leg_and_cleanup_before_retiring(self):
        with host.Store(self.folder / 'settle') as store:
            runner = self.regroup_on_road(store)
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
            self.rpc.visible.append('88')
            actions = self.rpc.actions
            self.rpc.actions = lambda: dict(actions(), moving=True)
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
            for _ in range(2):
                runner.tick()
                self.assertEqual(runner.data['phase'], 'travel_cleanup_unconfirmed')
            self.rpc.actions = actions
            runner.tick()
            self.assertEqual(runner.data['phase'], 'party_reunited')
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_reunion_preserves_unknown_calls(self):
        for step in ('acquire_interaction', 'travel_to', 'release_interaction'):
            with self.subTest(step=step), host.Store(self.folder / step) as store:
                runner = self.regroup_on_road(store)
                self.rpc.uncertain = 'buddy-actions.' + step
                if step == 'release_interaction':
                    self.until(runner, lambda: self.rpc.lease)
                    self.rpc.visible.append('88')
                self.until(runner, lambda: runner.data['pending'])
                pending = copy.deepcopy(runner.data['pending'])
                self.rpc.visible = self.rpc.extra_members + ['88']
                for _ in range(3):
                    runner.tick()
                    self.assertEqual(runner.data['pending'], pending)
                    self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
                self.assertEqual(self.count_calls(self.rpc.uncertain), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), int(step == 'travel_to'))
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(step == 'release_interaction'))

    def waiting_lead_without_group_id(self, store):
        runner = self.runner(store)
        self.until(runner, lambda: self.rpc.events)
        self.rpc.lead_phase = 'waiting_for_party_readiness'
        self.rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
        self.rpc.group_override = dict(known=True, inGroup=True, leaderGuid='87',
            members=[dict(guid='87', self=True, online=True), dict(guid='88', online=True)])
        frame = runner.data['memory']['stack'][-1]
        frame['sentAt'] = frame['missingSince'] = time.time() - 52
        runner.tick()
        self.assertEqual(runner.data['phase'], 'regroup_scope_unknown')
        self.assertEqual(len(self.rpc.events), 1)
        self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)  # Only the outbound walk.
        return runner, self.rpc.events[0]['value']['id']

    def test_route_exhaustion_yields_to_next_quest(self):
        self.goal['params']['objectives'].append(dict(questId=8, mapId=0, x=100, y=0, z=5,
                                                       radiusYards=30, entries=[88]))
        self.rpc.quest['questLog'][1] = dict(questId=8)
        with host.Store(self.folder / 'routes') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'remaining_targets_route_unavailable'
            self.until(runner, lambda: len(self.rpc.events) > 1, limit=12)
            self.assertEqual([(v['value']['task'], v['value']['entries']) for v in self.rpc.events],
                             [('lead_objective', [6]), ('lead_objective', [88])])
            row = runner.data['memory']['deferredQuests']['quest_objective:7']
            self.assertEqual(row['reason'], 'remaining_targets_route_unavailable')
            self.assertGreater(row['retryAfter'], time.time())

    def test_no_target_wait_is_bounded_and_reset_by_work(self):
        with host.Store(self.folder / 'candidates') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            lead = self.rpc.events[0]['value']['id']
            now = time.time()
            for offset, phase in [(0, 'waiting_for_fresh_objective_target'), (19, 'waiting_for_authorized_guardians'),
                                  (20, 'defending_current_encounter'), (25, 'waiting_for_action_receipt'),
                                  (29, 'guardian_selected'), (31, 'waiting_for_fresh_objective_target'),
                                  (50, 'waiting_for_objective_candidates')]:
                self.rpc.lead_phase = phase
                with mock.patch.object(time, 'time', return_value=now + offset):
                    runner.tick()
                self.assertEqual(len(self.rpc.events), 1)
            runner = self.runner(store)
            with mock.patch.object(time, 'time', return_value=now + 51):
                runner.tick()
                self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))
                self.until(runner, lambda: 'quest_objective:7' in (runner.data['memory'].get('deferredQuests') or {}))
            self.assertEqual(len(self.rpc.events), 2)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_lost_lead_cancellation_unknown_survives_reopen(self):
        with host.Store(self.folder / 'lost') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            lead = self.rpc.events[0]['value']['id']
            self.rpc.lead_phase = 'waiting_for_fresh_objective_target'
            runner.tick()
            call = self.rpc.call

            def uncertain(method, params, timeout=5):
                value = call(method, params, timeout)
                if method == 'session.send_event':
                    raise host.Error('rpc_result_unconfirmed')
                return value

            self.rpc.call = uncertain
            with mock.patch.object(time, 'time', return_value=time.time() + 22):
                runner.tick()
                self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))
                pending = copy.deepcopy(runner.data['pending'])
                self.assertTrue(pending)
                self.rpc.lead_phase = 'canceled'
                runner = self.runner(store)
                for _ in range(3):
                    runner.tick()
                    self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
                    self.assertEqual(runner.data['pending'], pending)
                self.assertEqual(len(self.rpc.events), 2)
                self.assertFalse(runner.data['memory'].get('deferredQuests'))

    def test_regroup_temporary_identity_gap_keeps_the_lead(self):
        with host.Store(self.folder / 'transient') as store:
            runner, lead = self.waiting_lead_without_group_id(store)
            del self.rpc.group_override
            runner.tick()
            self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))
            self.until(runner, lambda: self.rpc.pose['x'] == 10)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)

    def test_regroup_persistent_identity_gap_cancels_before_deferring(self):
        with host.Store(self.folder / 'persistent') as store:
            runner, lead = self.waiting_lead_without_group_id(store)
            runner.data['memory']['stack'][-1]['missingSince'] = time.time() - 70
            runner.tick()
            self.assertEqual(runner.data['phase'], 'ending_lead_before_deferral')
            self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))
            runner = self.runner(store)
            self.until(runner, lambda: 'quest_objective:7' in (runner.data['memory'].get('deferredQuests') or {}))
            row = runner.data['memory']['deferredQuests']['quest_objective:7']
            self.assertEqual(row['reason'], 'regroup_scope_unknown')
            self.assertGreater(row['retryAfter'], time.time())
            self.assertEqual(len(self.rpc.events), 2)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_regroup_unknown_cancel_keeps_the_original_reservation(self):
        with host.Store(self.folder / 'uncertain') as store:
            runner, lead = self.waiting_lead_without_group_id(store)
            runner.data['memory']['stack'][-1]['missingSince'] = time.time() - 600
            call = self.rpc.call

            def uncertain(method, params, timeout=5):
                value = call(method, params, timeout)
                if method == 'session.send_event':
                    raise host.Error('rpc_result_unconfirmed')
                return value

            self.rpc.call = uncertain
            runner.tick()
            self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))
            pending = copy.deepcopy(runner.data['pending'])
            self.assertTrue(pending)
            del self.rpc.group_override
            runner = self.runner(store)
            for _ in range(2):
                runner.tick()
                self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
                self.assertEqual(runner.data['pending'], pending)
                self.assertEqual(runner.data['memory']['stack'][-1]['leadId'], lead)
                self.assertFalse(runner.data['memory'].get('deferredQuests'))
            self.assertEqual(len(self.rpc.events), 2)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_lead_blocked_on_unseen_member_walks_back_to_where_all_were_seen(self):
        self.goal['params']['objectives'][0]['regroupSeconds'] = 1
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.assertEqual(self.rpc.pose['x'], 100)
            for _ in range(2): runner.tick()
            self.assertEqual(len(self.rpc.events), 1)  # Readiness waits on its own; no regroup yet.
            self.rpc.lead_phase = 'waiting_for_party_readiness'
            self.rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
            self.until(runner, lambda: self.rpc.pose['x'] < 50, limit=40, pause=0.1)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=self.rpc.events[0]['value']['id']))
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (10, 0))  # Last place the leader saw every member.

    def test_without_any_sighting_the_known_rendezvous_is_the_regroup_point(self):
        self.goal['params']['objectives'][0]['regroupSeconds'] = 1
        self.goal['params']['rendezvous'] = dict(known=True, mapId=0, x=40, y=0, z=5)
        self.rpc.visible_below = -1000  # Never seen together since this runner started.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'waiting_for_party_readiness'
            self.rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
            self.until(runner, lambda: self.rpc.pose['x'] < 50, limit=40, pause=0.1)
            self.assertEqual((self.rpc.pose['x'], self.rpc.pose['y']), (40, 0))

    def test_live_lead_chasing_past_the_edge_is_not_canceled(self):
        self.goal['params']['objectives'][0]['reissueSeconds'] = 5
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'defending_current_encounter'
            self.rpc.pose.update(x=160, revision=str(int(self.rpc.pose['revision']) + 1))  # Chased a creature out.
            for _ in range(3): runner.tick()
            self.assertEqual(len(self.rpc.events), 1)
            self.assertEqual(self.rpc.pose['x'], 160)  # No walk back while the lead fights.
            self.rpc.lead_phase = 'canceled'
            runner.data['memory']['stack'][-1]['sentAt'] -= 10
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertEqual(self.rpc.pose['x'], 100)  # Ended lead: walk back in, then lead again.
            self.assertEqual(self.rpc.events[1]['value']['task'], 'lead_objective')

    def outside_hunt(self, store):
        self.goal['params']['objectives'][0]['radiusYards'] = 100
        self.rpc.pose.update(x=53.33, y=0, z=5, estimated=False)
        self.rpc.extra_members = ['89', '90', '91']
        runner = self.runner(store)
        self.until(runner, lambda: self.rpc.events)
        rpc = self.rpc
        rpc.pose.update(x=201.91, revision=str(int(rpc.pose['revision']) + 1))
        rpc.lead_phase = 'waiting_for_objective_area'
        rpc.notice = {}
        return runner

    def test_hunt_reentry_needs_a_positive_idle_notice(self):
        # The encounter reports the same phase while a target stride is
        # active. It marks only a settled, idle leader as navigation-blocked.
        with host.Store(self.folder / 'area') as store:
            runner = self.outside_hunt(store)
            for notice in ({}, dict(goalStatus='blocked'), dict(reason='leader_outside_authorized_objective_area')):
                self.rpc.notice = notice
                runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
            self.rpc.pose.update(x=179, revision='20')
            self.rpc.lead_phase = 'waiting_for_action_receipt'
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
            self.assertEqual(len(self.rpc.events), 1)
            self.rpc.pose.update(x=201.91, revision='21')
            self.rpc.lead_phase = 'waiting_for_objective_area'
            self.rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            self.until(runner, lambda: self.rpc.lease)
            self.rpc.lead_phase, self.rpc.notice = 'waiting_for_body', {}
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
            self.assertEqual(len(self.rpc.events), 1)

    def test_hunt_reentry_requires_the_party_before_planning(self):
        with host.Store(self.folder / 'left') as store:
            runner = self.outside_hunt(store)
            self.rpc.group_guid = None
            self.rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)
            self.assertEqual(self.rpc.events[-1]['value'],
                             dict(task='cancel_task', id=self.rpc.events[0]['value']['id']))

    def test_hunt_reentry_cannot_transfer_a_lead_to_a_new_group_or_visit(self):
        for change in ('group', 'visit', 'roster', 'fault', 'movement_owner'):
            with self.subTest(change=change), host.Store(self.folder / change) as store:
                self.rpc = rpc = Endpoint()
                runner = self.outside_hunt(store)
                rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
                if change == 'group': rpc.group_guid = '901'
                if change == 'visit': rpc.visit_id = '6'
                if change == 'roster': rpc.extra_members[-1] = '92'
                call = rpc.call
                def changed(method, *args, **kwargs):
                    result = call(method, *args, **kwargs)
                    if method == 'session.policy_state' and change == 'fault':
                        result['fault'] = 'unavailable'
                    if method == 'buddy-actions.status' and change == 'movement_owner':
                        result['movementOwner'] = dict(active=True, owner='other')
                    return result
                rpc.call = changed
                runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 0)

    def test_hunt_reentry_rejects_pre_reload_decisions(self):
        for stale in ('pre', 'grant', 'never'):
            with self.subTest(stale=stale), host.Store(self.folder / stale) as store:
                self.rpc = rpc = Endpoint()
                runner = self.outside_hunt(store)
                rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
                call = rpc.call
                def nested(method, *args, **kwargs):
                    result = call(method, *args, **kwargs)
                    if method == 'session.policy_state':
                        result['latestDecision'] = dict(output=result['latestDecision'], generation='1')
                        if stale == 'pre' or (stale == 'grant' and rpc.lease): result['generation'] = '2'
                    return result
                rpc.call = nested
                for _ in range(4):
                    if rpc.lease: rpc.lead_phase, rpc.notice = 'waiting_for_body', {}
                    runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), int(stale != 'pre'))
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), int(stale == 'never'))
                self.assertFalse(rpc.lease)

    def test_hunt_reentry_never_acquires_a_hold_that_masks_its_own_notice(self):
        with host.Store(self.folder / 'hold') as store:
            self.goal['params']['holdMovementWhileBusy'] = True
            runner = self.outside_hunt(store)
            self.rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            self.until(runner, lambda: self.rpc.lease)
            self.rpc.lead_phase, self.rpc.notice = 'waiting_for_body', {}
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction'))
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.acquire_movement'), 0)

    def test_hunt_reentry_yields_before_an_unissued_step(self):
        for timing in ('plan', 'lease', 'reentered', 'changed', 'unconfirmed', 'fault', 'foreign'):
            with self.subTest(timing=timing), host.Store(self.folder / timing) as store:
                self.rpc = rpc = Endpoint()
                runner = self.outside_hunt(store)
                rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
                if timing == 'plan':
                    self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg'))
                else:
                    self.until(runner, lambda: rpc.lease)
                if timing == 'reentered':
                    rpc.pose.update(x=179, revision='20')
                elif timing == 'changed':
                    rpc.notice['id'] = 'unrelated'
                elif timing == 'unconfirmed':
                    rpc.notice = {}
                elif timing in ('fault', 'foreign'):
                    rpc.lead_phase, rpc.notice = 'waiting_for_body', {}
                    call = rpc.call
                    def occupied(method, *args, **kw):
                        value = call(method, *args, **kw)
                        if method == 'session.policy_state' and timing == 'fault': value['fault'] = 'unavailable'
                        if method == 'buddy-actions.status' and timing == 'foreign':
                            value['movementOwner'] = dict(active=True, owner='other')
                        return value
                    rpc.call = occupied
                else:
                    rpc.lead_phase, rpc.notice = 'waiting_for_action_receipt', {}
                self.until(runner, lambda: len(runner.data['memory']['stack']) == 2, limit=4)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), int(timing != 'plan'))
                self.assertFalse(rpc.lease)
                self.assertEqual(len(rpc.events), 1)

    def test_hunt_reentry_retires_a_refused_grant_but_keeps_an_unknown_one(self):
        for refused in (True, False):
            with self.subTest(refused=refused), host.Store(self.folder / str(refused)) as store:
                self.rpc = rpc = Endpoint()
                runner = self.outside_hunt(store)
                rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
                call = rpc.call
                def grant(method, params, timeout=5):
                    if method == 'buddy-actions.acquire_interaction':
                        if refused:
                            rpc.calls.append((method, params))
                            raise host.RPCRejected(method, rpc.url, 1, -32000, 'busy',
                                dict(module='buddy-actions', method='acquire_interaction', grpc_status='FailedPrecondition'))
                        call(method, params, timeout)
                        raise host.Error('rpc_result_unconfirmed')
                    return call(method, params, timeout)
                rpc.call = grant
                self.until(runner, lambda: self.count_calls('buddy-actions.acquire_interaction'))
                previous = copy.deepcopy(runner.data['pending'])
                runner = self.runner(store)
                if not refused: rpc.visit_id = '8'
                for _ in range(4): runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
                if refused:
                    self.assertEqual(runner.data['memory']['deferredQuests']['quest_objective:7']['reason'],
                                     'hunt_reentry_refused')
                else:
                    self.assertEqual(len(previous), 1)
                    self.assertEqual(runner.data['pending'], previous)

    def test_hunt_reentry_preserves_unknown_walk_on_phase_change(self):
        with host.Store(self.folder / 'lost') as store:
            runner = self.outside_hunt(store)
            rpc = self.rpc
            rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            original = rpc.call
            def lose(method, *a, **kw):
                value = original(method, *a, **kw)
                if method == 'buddy-actions.travel_to':
                    raise host.Error('rpc_result_unconfirmed')
                return value
            rpc.call = lose
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to'))
            held = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(held), 1)
            rpc.lead_phase, rpc.notice = 'waiting_for_action_receipt', {}
            runner = self.runner(store)
            for _ in range(3):
                runner.tick()
            self.assertEqual(runner.data['pending'], held)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)

    def test_live_lead_waiting_outside_its_area_walks_in_and_keeps_the_lead(self):
        # Live, a lead reported leader_outside_authorized_objective_area and
        # the runner waited instead of walking the last few yards in.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'waiting_for_objective_area'
            self.rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            self.rpc.pose.update(x=160, revision=str(int(self.rpc.pose['revision']) + 1))
            self.until(runner, lambda: self.rpc.pose['x'] == 100, limit=20, pause=0.1)
            self.assertEqual(len(self.rpc.events), 1)  # Same lead: not canceled or reissued.

    def test_a_lead_is_ended_before_its_objective_defers(self):
        # Live 15 Dec: the walk back into a lead's area failed, the objective
        # deferred, and lead 618 stayed open while the leader went elsewhere.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            lead = self.rpc.events[0]['value']['id']
            self.rpc.lead_phase = 'waiting_for_objective_area'
            self.rpc.notice = dict(goalStatus='blocked', reason='leader_outside_authorized_objective_area')
            self.rpc.plan_error = 'rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = no ground route'
            self.rpc.pose.update(x=160, revision=str(int(self.rpc.pose['revision']) + 1))
            self.until(runner, lambda: 'quest_objective:7' in (runner.data['memory'].get('deferredQuests') or {}), limit=60, pause=0.1)
            self.assertEqual(self.rpc.events[-1]['value'], dict(task='cancel_task', id=lead))

    def test_one_regroup_trip_per_sighting_then_a_distinct_phase(self):
        self.goal['params']['objectives'][0]['regroupSeconds'] = 1
        self.goal['params']['rendezvous'] = dict(known=True, mapId=0, x=40, y=0, z=5)
        self.rpc.visible_below = -1000  # The missing member is never seen again (dead, released, stuck).
        self.rpc.lead_phase = 'waiting_for_party_readiness'
        self.rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.pose['x'] == 40, limit=40, pause=0.1)  # The one trip.
            self.until(runner, lambda: runner.data['phase'] == 'regroup_point_reached_members_missing', limit=40, pause=0.1)
            self.assertEqual(self.rpc.pose['x'], 100)  # Back in the area, leading, not walking back again.
            for _ in range(3): runner.tick()
            self.assertEqual(self.rpc.pose['x'], 100)
            self.assertEqual(sum(e['value']['task'] == 'cancel_task' for e in self.rpc.events), 1)

    def optional_road(self, store, mode='giver'):
        self.auto_goal()
        self.goal['params']['rendezvous'] = dict(known=True, mapId=0, x=610, y=0, z=5)
        rpc = self.rpc
        rpc.extra_members = ['89', '90', '91']
        rpc.pose.update(x=10, estimated=False)
        rpc.discover = lambda: rpc.quest.update(nearby=[])
        rpc.discover()
        rpc.hidden, rpc.steps = set(), []
        call = rpc.call

        def sight(method, params, timeout=5):
            if method == 'buddy-actions.travel_to':
                rpc.steps.append(params['x'])
                rpc.hidden = {'88'} if len(rpc.steps) == 1 else rpc.hidden
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['self'].update(rpc.pose)
                value['nearbyPlayers'] = [dict(guid=g, present=True, aliveKnown=True, alive=True,
                    mapKnown=True, positionKnown=True, positionRevision='3', x=rpc.pose['x'] - 6, y=0, z=5)
                    for g in ['88'] + rpc.extra_members if g not in rpc.hidden]
            return value

        rpc.call = sight
        runner = self.runner(store)
        memory = runner.data['memory'] = dict(poi={'7': dict(state='located', sessionId=rpc.sid,
            at=time.time(), turnin=dict(mapId=0, x=5, y=0, z=5))})
        memory['stack'] = [dict(kind='journal_sync', stage='start', data={})]
        memory['haveSent'] = dict(body='HAVE|7', key='87|5|87|88|89|90|91', at=time.time())
        if mode == 'giver':
            memory['givers'] = {rpc.npc: dict(trips=0, entry=1234, mapId=0, x=610, y=0, z=5, seen=time.time())}
        return runner

    def inn_stairs(self, store, reported=False, movement=False):
        # Two live targets viewed from the inn floor, the member's pin and
        # the nearby giver herself. Only the test supplies map observations.
        self.rpc = rpc = Endpoint()
        self.auto_goal()
        rpc.pose.update(x=-9468.828, y=28.810352, z=56.443657, estimated=False)
        rpc.extra_members = ['89', '90', '91']
        rpc.leader = rpc.guid if reported else '88'
        rpc.quest['questLog'][0] = dict(questId=701, complete=True)
        rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        actual = dict(mapId=0, x=-9460.75, y=33.1338, z=63.9038)
        original, discover = rpc.call, rpc.discover

        def refresh():
            discover()
            near = rpc.quest['nearby'][0]
            near['creature'].update(actual)
            distance = math.dist([rpc.pose[k] for k in 'xyz'], [actual[k] for k in 'xyz'])
            near.update(distance=distance, canInteract=distance <= 4)

        rpc.discover = refresh
        refresh()
        rpc.nearby_creatures = [copy.deepcopy(rpc.quest['nearby'][0]['creature'])]
        rpc.target = dict(mapId=0, x=-9461, y=33, z=64.1) if reported else actual
        rpc.layers = {3: 57.696, 10: 57.886, 16: 57.767, 27: 60.315}

        def observe(method, params, timeout=5):
            reply = original(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['self'].update(rpc.pose)
                reply['nearbyPlayers'] = [dict(guid=g, present=True, positionKnown=True, positionRevision='3',
                    **rpc.pose) for g in ['88'] + rpc.extra_members]
            if method == 'buddy-actions.ground_layers':
                self.assertEqual(len(params['points']), 32)
                reply['visitId'] = rpc.visit_id
                for i, column in enumerate(reply['columns']):
                    column['heights'] = [rpc.layers[i]] if i in rpc.layers else []
            if method == 'buddy-actions.plan_route_leg':
                reply['guidanceStatus'] = 'complete_corridor'
                # The nearest column snaps to a lower floor despite complete
                # guidance. The other two landings are within tolerance.
                projected = {57.696: 56.563, 57.886: 57.659, 60.315: 60.189}
                if params['z'] in projected: reply['endpoint']['z'] = projected[params['z']]
                if params['z'] == rpc.target['z'] and rpc.pose['z'] < 60:
                    point = {k: rpc.pose[k] for k in 'xyz'}
                    # The native response omits zero path length and false goalReached.
                    reply.pop('pathLength')
                    reply.pop('goalReached')
                    reply.update(guidanceStatus='partial_corridor', pointCount=1, plannedPoints=[point],
                        endpoint=dict(known=True, mapKnown=True, **point),
                        unwalkedEdge={'from': point, 'to': dict(point, x=point['x']+0.02, z=point['z']+1.343),
                                      'rise': 1.343, 'run': 0.02})
            return reply

        rpc.call = observe
        if movement:
            self.held = expedition_test.ExpeditionTests.movement_hold(self)
            self.goal['allow'] = list(dict.fromkeys(self.goal['allow']))
            actions = self.goal['observations']['actions']
            actions['select'] = list(dict.fromkeys(actions['select']))
        runner = self.runner(store)
        stack = [dict(kind='journal_sync', stage='start', data={})]
        runner.data['memory'] = dict(stack=stack, giverScope=rpc.sid+'|87|5|0', discoveredAt=time.time())
        if movement:
            runner.data['memory'].update(poi={'701': dict(sessionId=rpc.sid, state='located', at=time.time())},
                haveSent=dict(body='HAVE|701', key='88|5|87|88|89|90|91', at=time.time()))
        trip = dict(rpc.target)
        if reported:
            rpc.quest['questLog'][0] = {}
            rpc.quest['nearby'] = []
            rpc.party_messages = [dict(senderGuid='89', sequence='1', ageMs=1000,
                fields=['TURNIN', '701', '0', '-9461', '33', '64.1'])]
            trip.update(questId=701, turnin=dict(member='89', grouped=True, groupGuid='900', visitId='5'))
            runner.data['memory']['partyTurninTrips'] = {'89:701': dict(
                at=time.time(), point=rpc.target, groupGuid='900', visitId='5')}
        else:
            stack.append(dict(kind='browse', data=dict(actual, guid=rpc.npc, npcEntry=1234), stage='start'))
        stack.append(dict(kind='travel', data=trip, stage='start'))
        return runner

    def test_stairs_hold_renewal_does_not_spend_an_unissued_landing_or_final_route(self):
        for final in (False, True):
            with self.subTest(final=final), host.Store(self.folder / str(final)) as store:
                runner = self.inn_stairs(store, movement=True)
                rpc = self.rpc
                rpc.layers = {10: 57.886, 27: 60.315}
                self.until(runner, lambda: runner.data['phase'] == ('travel_leg_arrived' if final else 'checking_alternate_floor')
                           and (not final or rpc.pose['z'] > 60), limit=24)
                before = copy.deepcopy(runner.data['memory']['stack'][-1]['climb'])
                count = self.count_calls('buddy-actions.plan_route_leg')
                original = rpc.actions

                def expiring():
                    value = original()
                    value['movementOwner']['remainingMs'] = 12250
                    return value

                with mock.patch.object(rpc, 'actions', expiring):
                    runner.tick()
                self.assertEqual(runner.data['phase'], 'holding_movement_for_own_task')
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), count)
                self.assertEqual(runner.data['memory']['stack'][-1]['climb'], before)
                runner = self.runner(store)
                self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 3)
                self.assertEqual([p['z'] for m, p in rpc.calls if m == 'buddy-actions.travel_to'], [57.659, 60.189, 63.9038])
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 1)

    def test_stairs_nested_browse_keeps_current_hold_for_one_scoped_handin(self):
        intervals = [3.234, 3.946, 5.473, 3.919, 3.168, 4.106, 3.401, 3.757, 3.482, 3.205, 4.096, 3.947]
        # The leader may already have taken the stairs. The member still
        # has a short walk on the same floor to reach her own giver.
        last_walk = [4.2, 2.85, 3.3, 3.78, 3.55, 3.55, 3.34, 3.27, 3.75, 3.15]
        for i, cadence in enumerate(([2], [2.18], [3.3], intervals, [4.5], [2.18], last_walk)):
            expire = i == 5
            short = cadence is last_walk
            with self.subTest(interval=cadence[0], expire=expire), host.Store(self.folder / str(i)) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.inn_stairs(store, movement=True)
                rpc, held = self.rpc, self.held
                if short:
                    rpc.pose.update(x=rpc.target['x']+1.35, y=rpc.target['y']-6, z=63.82)
                    rpc.discover()
                call, start = rpc.call, rpc.pose.copy()
                end = 0
                delayed = False

                def timed(method, params, timeout=5):
                    nonlocal end
                    if method == 'buddy-actions.acquire_movement':
                        self.assertEqual(params.get('token'), held.get('token'))
                    value = call(method, params, timeout)
                    if method == 'buddy-actions.acquire_movement': end = clock.return_value + 30
                    if method == 'buddy-actions.status' and held.get('token'):
                        value['movementOwner']['remainingMs'] = round((end-clock.return_value)*1000)
                    return value

                rpc.call = timed
                for step in range(42):
                    # A late settlement can observe an expired token at the
                    # verified landing before ordinary follow moves us.
                    landed = expire and not delayed and self.count_calls('buddy-actions.release_interaction') == 3
                    if landed:
                        delayed = True
                        clock.return_value = max(clock.return_value, end + 0.1)
                    if clock.return_value >= end: held['token'] = None
                    # Ordinary follow can pull the member downstairs as soon
                    # as custody ends, even on the tick after a real offer.
                    if (not landed and not held.get('token') and rpc.pose['z'] > 60
                            and self.count_calls('buddy-actions.travel_to') and not self.count_calls('buddy-quests.claim_reward')):
                        rpc.pose.update(start, revision=str(int(rpc.pose['revision'])+1))
                        rpc.discover()
                    runner.tick()
                    if self.count_calls('buddy-quests.claim_reward') and not rpc.quest.get('lastReward'):
                        self.assertNotIn('701', runner.data['memory'].get('completed', {}))
                        rpc.confirm_reward()
                    if '701' in runner.data['memory'].get('completed', {}) and not held.get('token'): break
                    clock.return_value += cadence[step % len(cadence)]
                self.assertEqual(delayed, expire)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1 if short else 3)
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 0 if short else 1)
                for method in ('buddy-quests.offer', 'buddy-quests.turn_in', 'buddy-quests.claim_reward'):
                    self.assertEqual(self.count_calls(method), 1)
                self.assertEqual(runner.data['memory']['completed']['701']['status'], 'REWARD_CONFIRMED')
                self.assertFalse(held.get('token'))

    def test_short_browse_requires_the_original_giver_and_visit_at_arrival(self):
        for case in ('leader', 'visit', 'changed_giver', 'missing'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.inn_stairs(store, movement=True)
                rpc = self.rpc
                rpc.pose.update(x=rpc.target['x']+1.35, y=rpc.target['y']-6, z=63.82)
                rpc.discover()
                self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 1)
                if case == 'leader': rpc.leader = '89'
                if case == 'visit': rpc.visit_id = '6'
                if case == 'changed_giver': rpc.nearby_creatures[0]['guid'] = '2001'
                if case == 'missing': rpc.nearby_creatures = []
                runner = self.runner(store)
                runner.tick()
                self.assertFalse(runner.data['memory']['movementHold'].get('travelGiver'))
                self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)

    def test_stairs_expiring_or_foreign_hold_cannot_consume_the_trip_in_a_renewal_loop(self):
        for foreign in (True, False):
            with self.subTest(foreign=foreign), host.Store(self.folder / str(foreign)) as store:
                runner = self.inn_stairs(store, movement=True)
                rpc = self.rpc
                self.until(runner, lambda: runner.data['phase'] == 'checking_alternate_floor')
                original = rpc.actions
                if foreign: self.held['refuse'] = 10

                def unavailable():
                    value = original()
                    if foreign:
                        value['movementOwner'] = dict(active=True, owner='other', remainingMs=29000)
                    else:
                        value['movementOwner']['remainingMs'] = 12500
                    return value

                rpc.actions = unavailable
                count = self.count_calls('buddy-actions.acquire_movement')
                runner.tick()
                self.assertEqual(self.count_calls('buddy-actions.acquire_movement'), count+1)
                grant = next(p for m, p in reversed(rpc.calls) if m == 'buddy-actions.acquire_movement')
                self.assertEqual(grant.get('token'), None if foreign else self.held['token'])
                runner = self.runner(store)
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel', limit=5)
                self.assertEqual(self.count_calls('buddy-actions.acquire_movement'), count+1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertFalse(runner.data['pending'])
                if foreign: self.assertEqual(self.count_calls('buddy-actions.release_movement'), 0)

    def test_stairs_hold_handoff_rechecks_leader_and_keeps_unknown_claim_after_reopen(self):
        for lost in (True, False):
            with self.subTest(lost=lost), host.Store(self.folder / str(lost)) as store:
                runner = self.inn_stairs(store, movement=True)
                rpc = self.rpc
                rpc.fail_claim = True
                self.until(runner, lambda: runner.data['phase'] == 'giver_quest_list_read', limit=32)
                if lost:
                    rpc.leader = '89'
                    self.until(runner, lambda: not self.held.get('token'))
                    self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                    self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
                    continue
                self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward') > 0)
                pending = copy.deepcopy(runner.data['pending'])
                self.assertEqual(len(pending), 1)
                self.held['token'], rpc.leader = None, '89'
                runner = self.runner(store)
                for _ in range(4): runner.tick()
                self.assertEqual(runner.data['pending'], pending)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)
                self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
                self.assertNotIn('701', runner.data['memory'].get('completed', {}))

    def test_stairs_one_survey_and_independent_routes_to_giver_and_member_pin(self):
        for reported in (False, True):
            with self.subTest(reported=reported), host.Store(self.folder / str(reported)) as store:
                runner = self.inn_stairs(store, reported)
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel', limit=24)
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 1)
                moves = [p for m, p in self.rpc.calls if m == 'buddy-actions.travel_to']
                self.assertEqual([p['z'] for p in moves], [57.659, 60.189, self.rpc.target['z']])
                starts = [p['expectedPositionRevision'] for m,p in self.rpc.calls if m == 'buddy-actions.plan_route_leg']
                self.assertEqual(starts, ['5', '5', '5', '6', '6', '7'])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 3)
                self.assertFalse(self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
                self.assertEqual(bool(runner.data['memory'].get('turninVisit')), reported)

    def test_stairs_witnessed_giver_arrival_requires_fresh_discovery_when_nearby_expires(self):
        with host.Store(self.folder / 'giver') as store:
            runner = self.inn_stairs(store)
            rpc = self.rpc
            rpc.leader = rpc.guid
            stack = runner.data['memory']['stack']
            del stack[1]
            stack[-1]['data'].update(entry=1234, giverGuid=rpc.npc,
                giverTrip=dict(grouped=True, groupGuid='900', visitId='5'))
            self.until(runner, lambda: self.count_calls('buddy-actions.release_interaction') == 3, limit=24)
            rpc.quest['nearby'] = []
            rpc.nearby_creatures = []
            self.until(runner, lambda: self.count_calls('buddy-quests.discover'), limit=6)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 3)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 0)
            self.assertNotIn('turninVisit', runner.data['memory'])

    def test_stairs_requires_actual_blocked_edge_current_party_and_matching_columns(self):
        cases = ('no edge', 'small lip', 'moving start', 'foreign visit', 'shifted column', 'no floors',
                 'missing giver', 'withdrawn', 'original budget')
        for case in cases:
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.inn_stairs(store, reported=case == 'withdrawn')
                rpc, call = self.rpc, self.rpc.call
                if case == 'original budget':
                    runner.data['memory']['stack'][-1]['legs'] = 31

                def changed(method, params, timeout=5):
                    reply = call(method, params, timeout)
                    if method == 'buddy-actions.plan_route_leg':
                        if case == 'no edge': reply.pop('unwalkedEdge')
                        if case == 'small lip':
                            edge = reply['unwalkedEdge']
                            edge['rise'] = 0.8
                            edge['to']['z'] = edge['from']['z'] + 0.8
                        if case == 'moving start': rpc.pose['revision'] = '6'
                    if method == 'buddy-actions.ground_layers':
                        if case == 'foreign visit': reply['visitId'] = '6'
                        if case == 'shifted column': reply['columns'][3]['point']['x'] += 2
                        if case == 'no floors':
                            for c in reply['columns']: c['heights'] = [56.4, 64.1]
                        if case == 'missing giver': rpc.nearby_creatures = []
                        if case == 'withdrawn':
                            rpc.party_messages = [dict(senderGuid='89', sequence='2', ageMs=0, fields=['DONE', '701', '4'])]
                    return reply

                rpc.call = changed
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel', limit=7)
                expected = int(case not in ('no edge', 'small lip', 'moving start', 'original budget'))
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), expected)
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertNotIn('turninVisit', runner.data['memory'])

    def test_stairs_a_survey_alone_does_not_prove_travel_to_a_reported_stop(self):
        with host.Store(self.folder / 'arrival') as store:
            runner = self.inn_stairs(store, reported=True)
            self.until(runner, lambda: runner.data['phase'] == 'checking_alternate_floor')
            self.rpc.pose.update(self.rpc.target, revision='8')
            runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
            self.assertFalse(runner.data['memory']['turninVisit'].get('afterTravel'))
            self.assertNotEqual(runner.data['phase'], 'waiting_for_member_turnin')

    def test_stairs_incomplete_landings_consume_the_original_budget_without_a_step(self):
        for legs, attempts in [(0, 6), (29, 2)]:
            with self.subTest(legs=legs), host.Store(self.folder / str(legs)) as store:
                runner = self.inn_stairs(store)
                runner.data['memory']['stack'][-1]['legs'] = legs
                rpc, call = self.rpc, self.rpc.call
                rpc.layers = {i: 58 for i in range(32)}

                def partial(method, params, timeout=5):
                    reply = call(method, params, timeout)
                    if method == 'buddy-actions.plan_route_leg' and params['z'] == 58:
                        reply.update(unwalkedEdge=dict(rise=2, run=0.25))
                    return reply

                rpc.call = partial
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel', limit=18)
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1 + attempts)
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 0)

    def test_stairs_skip_landings_outside_local_range_including_arrival_tolerance(self):
        for x, alternative in [(-9496, False), (-9496, True), (-9487.5, True)]:
            with self.subTest(x=x, alternative=alternative), host.Store(self.folder / f'{x}-{alternative}') as store:
                runner = self.inn_stairs(store, reported=True)
                rpc = self.rpc
                rpc.target.update(x=x)
                runner.data['memory']['stack'][-1]['data'].update(x=x)
                rpc.party_messages[0]['fields'][3] = str(x)
                # The lowest landing to the east ends 39.9 or 31.5 yd from
                # the goal. Only the western landing leaves a full 0.75 yd.
                rpc.layers = {0: 58, 8: 60.315} if alternative else {0: 58}
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel')
                moves = [p for m, p in rpc.calls if m == 'buddy-actions.travel_to']
                self.assertEqual([p['z'] for p in moves], [60.189, 64.1] if alternative else [])
                self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), len(moves))
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), len(moves))
                self.assertEqual(bool(runner.data['memory'].get('turninVisit')), alternative)

    def test_stairs_only_a_definite_off_ground_read_retires_a_failed_candidate(self):
        off_ground = expedition_test.ExpeditionTests.OFF_GROUND
        for i, error in enumerate((off_ground, off_ground+' extra', 'rpc_result_unconfirmed')):
            with self.subTest(error=error), host.Store(self.folder / str(i)) as store:
                runner = self.inn_stairs(store, reported=True)
                self.until(runner, lambda: runner.data['phase'] == 'checking_alternate_floor')
                self.rpc.plan_error = error
                runner.tick()
                self.rpc.plan_error = ''
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel', limit=23)
                self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 6 if i == 0 else 2)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 3 if i == 0 else 0)
                self.assertEqual(bool(runner.data['memory'].get('turninVisit')), i == 0)
                self.assertFalse(self.rpc.lease)

    def test_stairs_rechecks_scope_pose_and_goal_after_acquiring(self):
        for case in ('leader', 'visit', 'pose', 'moved giver', 'withdrawal'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                runner = self.inn_stairs(store, reported=case == 'withdrawal')
                rpc = self.rpc
                self.until(runner, lambda: rpc.lease)
                if case == 'leader': rpc.leader = '89'
                if case == 'visit': rpc.visit_id = '6'
                if case == 'pose': rpc.pose['revision'] = '6'
                if case == 'moved giver': rpc.nearby_creatures[0]['z'] += 2
                if case == 'withdrawal':
                    rpc.party_messages = [dict(senderGuid='89', sequence='2', ageMs=0, fields=['DONE', '701', '4'])]
                self.until(runner, lambda: runner.data['memory']['stack'][-1]['kind'] != 'travel')
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertFalse(rpc.lease)
                self.assertNotIn('turninVisit', runner.data['memory'])

    def test_stairs_unknown_movement_survives_reopen_and_handoff(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.inn_stairs(store)
            rpc, call = self.rpc, self.rpc.call

            def uncertain(method, params, timeout=5):
                reply = call(method, params, timeout)
                if method == 'buddy-actions.travel_to': raise host.Error('rpc_result_unconfirmed')
                return reply

            rpc.call = uncertain
            self.until(runner, lambda: self.count_calls('buddy-actions.travel_to') == 1)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
            rpc.leader = '89'
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
            self.assertEqual(self.count_calls('buddy-actions.ground_layers'), 1)

    def reported_road(self, store, x=470):
        runner = self.optional_road(store, 'rendezvous')
        # 89 requests a hand-in. A different companion, 88, falls behind.
        self.rpc.party_messages = [dict(senderGuid='89', sequence='1', ageMs=0,
                                        fields=['TURNIN', '701', '0', str(x), '0', '5'])]
        return runner

    def test_member_handin_returns_after_sustained_loss_without_recording_arrival(self):
        with host.Store(self.folder / 'road') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.reported_road(store)
            # The absence becomes sustained during acquisition. Release the
            # unused outbound lease before considering the trip back.
            for _ in range(22):
                runner.tick()
                if len(self.rpc.steps) == 2:
                    break
                clock.return_value += 2.18
            self.assertEqual(self.rpc.steps, [190, 10])
            self.rpc.hidden.clear()
            self.until(runner, lambda: runner.data['phase'] == 'party_reunited')
            self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 3)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 3)
            self.assertFalse(self.rpc.lease)
            memory = runner.data['memory']
            self.assertEqual(memory['partyTurninTrips']['89:701']['point']['x'], 470)
            self.assertNotIn('turninVisit', memory)
            for _ in range(6): runner.tick()
            self.assertEqual(self.rpc.steps, [190, 10])
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)

    def test_member_handin_return_rechecks_report_and_group_after_acquire(self):
        for change in ('done', 'replaced', 'leader', 'visit'):
            self.rpc = Endpoint()
            with self.subTest(change=change), host.Store(self.folder / change) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.reported_road(store)
                self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
                clock.return_value += 8
                self.until(runner, lambda: self.rpc.lease)
                self.assertEqual(runner.data['memory']['stack'][-1]['data']['x'], 10)
                if change == 'done':
                    self.rpc.party_messages[0].update(sequence='2', fields=['DONE', '701', '0'])
                if change == 'replaced':
                    self.rpc.party_messages[0].update(sequence='2', fields=['TURNIN', '701', '0', '475', '0', '5'])
                if change == 'leader': self.rpc.leader = '89'
                if change == 'visit': self.rpc.visit_id = '6'
                self.until(runner, lambda: not self.rpc.lease)
                self.assertEqual(self.rpc.steps, [190])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
                self.assertNotIn('turninVisit', runner.data['memory'])
                if change == 'replaced':
                    self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 3)
                    self.assertEqual([p['x'] for m,p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'], [470, 10, 475])

    def test_member_handin_return_keeps_unknown_after_done_and_reopen(self):
        with host.Store(self.folder / 'unsettled') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.reported_road(store)
            self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
            clock.return_value += 8
            call = self.rpc.call

            def lost(method, params, timeout=5):
                if method == 'buddy-actions.travel_to':
                    self.assertEqual(params['x'], 10)
                    self.rpc.calls.append((method, dict(params)))
                    raise host.Error('rpc_result_unconfirmed')
                return call(method, params, timeout)

            self.rpc.call = lost
            self.until(runner, lambda: runner.data['pending'])
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual([p['method'] for p in pending], ['buddy-actions.travel_to'])
            self.rpc.party_messages[0].update(sequence='2', fields=['DONE', '701', '0'])
            clock.return_value += 600
            runner = self.runner(store)
            for _ in range(3): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertTrue(self.rpc.lease)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)

    def test_member_handin_return_requires_a_fresh_meeting_and_a_distant_stop(self):
        for case in ('close', 'unseen', 'expired', 'reunited'):
            self.rpc = Endpoint()
            with self.subTest(case=case), host.Store(self.folder / case) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.reported_road(store, 227 if case == 'close' else 470)
                if case == 'unseen': self.rpc.hidden = {'88'}
                self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
                if case == 'reunited': self.rpc.hidden.clear()
                clock.return_value += 121 if case == 'expired' else 8
                self.until(runner, lambda: len(self.rpc.steps) == 2)
                self.assertEqual(self.rpc.steps, [190, 227 if case == 'close' else 370])
                self.assertNotIn('roadReturn', runner.data['memory'])

    def test_optional_trip_returns_once_on_sustained_member_loss(self):
        for mode in ('giver', 'rendezvous'):
            self.rpc = Endpoint()
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.optional_road(store, mode)
                self.until(runner, lambda: self.rpc.steps)
                self.assertEqual(bool(runner.data['memory']['stack'][-1]['data'].get('giverGuid')), mode == 'giver')
                self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
                self.assertFalse(self.rpc.lease)
                clock.return_value += 8
                self.until(runner, lambda: len(self.rpc.steps) == 2)
                self.assertEqual(self.rpc.steps, [190, 10])
                self.rpc.hidden.clear()
                self.until(runner, lambda: runner.data['phase'] == 'party_reunited')
                self.assertFalse(self.rpc.lease)
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
                self.assertFalse(self.rpc.events)
                self.assertNotIn('turninVisit', runner.data['memory'])
                for _ in range(9): runner.tick()
                self.assertEqual(self.rpc.steps, [190, 10])
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 2)

    def leave_optional_road(self, store, clock, mode='giver'):
        runner = self.optional_road(store, mode)
        self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
        self.assertFalse(self.rpc.lease)
        self.assertEqual(self.rpc.steps, [190])
        clock.return_value += 8
        return runner

    def test_optional_return_requires_the_same_sustained_absence_and_fresh_meeting(self):
        for mode in ('brief', 'different', 'old', 'unseen', 'uncertain', 'no_world'):
            self.rpc = Endpoint()
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.optional_road(store)
                if mode == 'unseen':
                    self.rpc.hidden = {'88'}
                    runner.data['memory']['regroup'] = dict(x=-50, y=0, z=5, mapId=0, at=time.time())
                self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
                clock.return_value += 121 if mode == 'old' else 8
                if mode == 'brief': self.rpc.hidden.clear()
                if mode == 'different': self.rpc.hidden = {'89'}
                if mode == 'uncertain':
                    actions = self.rpc.actions
                    self.rpc.actions = lambda: dict(actions(), motionUnconfirmed=True)
                if mode == 'no_world':
                    call = self.rpc.call
                    self.rpc.call = lambda m, p, timeout=5: ({} if m == 'buddy-world.snapshot' else call(m, p, timeout))
                if mode in ('uncertain', 'no_world'):
                    for _ in range(3): runner.tick()
                    self.assertEqual(self.rpc.steps, [190])
                else:
                    self.until(runner, lambda: len(self.rpc.steps) == 2)
                    self.assertEqual(self.rpc.steps, [190, 370])
                self.assertNotIn('roadReturn', runner.data['memory'])

    def test_optional_return_rechecks_group_pose_and_deadline_after_acquire(self):
        for change in ('leader', 'visit', 'group', 'roster', 'offline', 'clock', 'pose', 'reunion'):
            self.rpc = Endpoint()
            with self.subTest(change=change), host.Store(self.folder / change) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.leave_optional_road(store, clock)
                self.until(runner, lambda: self.rpc.lease)
                self.assertEqual(runner.data['memory']['stack'][-1]['data']['x'], 10)
                if change == 'leader': self.rpc.leader = '88'
                if change == 'visit': self.rpc.visit_id = '6'
                if change == 'group': self.rpc.group_guid = '903'
                if change == 'roster': self.rpc.extra_members[-1] = '95'
                if change == 'offline': self.rpc.member_offline = True
                if change == 'clock': clock.return_value += 45
                if change == 'pose': self.rpc.pose['revision'] = '11'
                if change == 'reunion': self.rpc.hidden.clear()
                self.until(runner, lambda: not self.rpc.lease)
                runner.tick()
                self.assertEqual(self.rpc.steps, [190])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)
                if change == 'reunion':
                    self.assertEqual(runner.data['phase'], 'party_reunited')

    def test_optional_return_keeps_uncertain_movement_on_handoff_and_reopen(self):
        with host.Store(self.folder / 'lost') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock)
            call = self.rpc.call

            def uncertain(method, params, timeout=5):
                if method == 'buddy-actions.travel_to':
                    self.assertEqual(params['x'], 10)
                    self.rpc.calls.append((method, dict(params)))
                    raise host.Error('rpc_result_unconfirmed')
                return call(method, params, timeout)

            self.rpc.call = uncertain
            self.until(runner, lambda: runner.data['pending'])
            pending = copy.deepcopy(runner.data['pending'])
            self.rpc.leader = '88'
            clock.return_value += 600
            runner = self.runner(store)
            for _ in range(3):
                runner.tick()
                self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'), 2)
            self.assertTrue(self.rpc.lease)
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)

    def test_empty_optional_return_keeps_a_fixed_deadline_and_one_attempt(self):
        with host.Store(self.folder / 'empty') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock, 'rendezvous')
            self.until(runner, lambda: self.rpc.steps == [190, 10])
            self.until(runner, lambda: runner.data['phase'] == 'rendezvous_blocked')
            memory = runner.data['memory']
            deadline = memory['rendezvous']['retryAfter']
            tried = copy.deepcopy(memory['roadReturn'])
            self.assertLessEqual(deadline, time.time() + 60)
            clock.return_value = deadline - 1
            self.rpc.hidden.clear()
            for _ in range(5): runner.tick()
            self.assertEqual(self.rpc.steps, [190, 10])
            self.assertEqual(runner.data['memory']['rendezvous']['retryAfter'], deadline)
            clock.return_value = deadline
            self.until(runner, lambda: len(self.rpc.steps) == 3)
            self.rpc.hidden = {'88'}
            self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
            clock.return_value += 8
            self.until(runner, lambda: len(self.rpc.steps) == 4)
            self.assertEqual(self.rpc.steps, [190, 10, 190, 370])
            self.assertEqual(runner.data['memory']['roadReturn'], tried)

    def test_optional_return_waits_out_combat_and_rechecks_the_plan_visit(self):
        with host.Store(self.folder / 'fight') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock)
            call = self.rpc.call
            combat = True

            def guard(method, params, timeout=5):
                value = call(method, params, timeout)
                if method == 'buddy-world.snapshot' and combat: value['self']['unitFlags'] = 0x80000
                if method == 'buddy-actions.plan_route_leg': value['visitId'] = '77'
                return value

            self.rpc.call = guard
            for _ in range(3):
                runner.tick()
                self.assertEqual(runner.data['phase'], 'travel_waiting_for_safe_idle')
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)
            combat = False
            self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
            self.assertEqual([p['x'] for m,p in self.rpc.calls if m == 'buddy-actions.plan_route_leg'], [610, 10])
            for _ in range(4): runner.tick()
            self.assertEqual(self.count_calls('buddy-actions.acquire_interaction'), 1)
            self.assertEqual(self.rpc.steps, [190])

    def test_optional_return_does_not_cool_a_member_turnin(self):
        with host.Store(self.folder / 'priority') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock, 'rendezvous')
            self.until(runner, lambda: len(self.rpc.steps) == 2)
            self.rpc.hidden.clear()
            self.until(runner, lambda: runner.data['phase'] == 'party_reunited')
            self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=0,
                                            fields=['TURNIN','701','0','-24','0','5'])]
            self.until(runner, lambda: len(self.rpc.steps) == 3)
            self.assertEqual(self.rpc.steps, [190, 10, -24])
            self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)

    def test_optional_return_aborts_when_a_different_member_goes_missing(self):
        with host.Store(self.folder / 'changed') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock, 'rendezvous')
            self.until(runner, lambda: self.rpc.lease)
            self.rpc.hidden = {'89'}
            self.until(runner, lambda: not self.rpc.lease)
            runner.tick()
            self.assertEqual(self.rpc.steps, [190])
            self.assertEqual(runner.data['phase'], 'missing_member_found')
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 2)

    def test_optional_return_rechecks_loss_after_plan_acquire_and_release(self):
        for during in ('plan', 'acquire', 'reunion'):
            self.rpc = Endpoint()
            with self.subTest(during=during), host.Store(self.folder / during) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.optional_road(store, 'rendezvous')
                self.goal['params']['rendezvous']['x'] = 310
                self.until(runner, lambda: runner.data['phase'] == 'travel_leg_arrived')
                clock.return_value += 7
                self.until(runner, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
                if during != 'plan':
                    self.until(runner, lambda: self.rpc.lease)
                clock.return_value += 2
                if during == 'reunion':
                    self.until(runner, lambda: not self.rpc.lease)
                    self.assertEqual(self.rpc.steps, [190])
                    self.rpc.hidden.clear()
                self.until(runner, lambda: len(self.rpc.steps) == 2)
                self.assertEqual(self.rpc.steps, [190, 310 if during == 'reunion' else 10])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1 if during == 'plan' else 2)

    def test_interrupted_outbound_cannot_restart_as_follower_or_on_a_lost_snapshot(self):
        for change in ('leader', 'world'):
            self.rpc = Endpoint()
            with self.subTest(change=change), host.Store(self.folder / change) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner = self.leave_optional_road(store, clock, 'rendezvous')
                original = self.rpc.call
                if change == 'leader':
                    self.rpc.leader = '88'
                else:
                    self.rpc.call = lambda m, p, timeout=5: ({} if m == 'buddy-world.snapshot' else original(m, p, timeout))
                runner.tick()
                self.rpc.call = original
                for _ in range(8): runner.tick()
                if change == 'leader':
                    clock.return_value += 120
                    for _ in range(9): runner.tick()
                self.assertEqual(self.rpc.steps, [190])
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)

    def test_slow_optional_return_cools_at_the_settled_boundary(self):
        with host.Store(self.folder / 'slow') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.leave_optional_road(store, clock, 'rendezvous')
            self.until(runner, lambda: len(self.rpc.steps) == 2)
            clock.return_value += 65
            self.rpc.hidden.clear()
            self.until(runner, lambda: not self.rpc.lease)
            for _ in range(8): runner.tick()
            self.assertEqual(self.rpc.steps, [190, 10])
            self.assertGreater(runner.data['memory']['rendezvous']['retryAfter'], time.time())
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 2)

    def test_optional_leadership_change_releases_even_without_a_meeting(self):
        for mode in ('giver', 'rendezvous'):
            self.rpc = Endpoint()
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store:
                runner = self.optional_road(store, mode)
                self.rpc.hidden = {'89'}
                self.until(runner, lambda: self.rpc.lease)
                self.assertNotIn('meeting', runner.data['memory']['stack'][-1])
                self.rpc.leader = '88'
                self.until(runner, lambda: not self.rpc.lease)
                for _ in range(6): runner.tick()
                self.assertEqual(self.rpc.steps, [])
                self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)

    def test_optional_leadership_change_preserves_an_already_sent_outbound_call(self):
        with host.Store(self.folder / 'waiting') as store:
            runner = self.optional_road(store, 'rendezvous')
            self.rpc.hidden = {'89'}
            self.until(runner, lambda: self.rpc.steps)
            self.rpc.leader = '88'
            self.until(runner, lambda: not self.rpc.lease)
            for _ in range(6): runner.tick()
            self.assertEqual(self.rpc.steps, [190])
            self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'), 1)

    def stepped_arrival(self, store, mode='list'):
        self.auto_goal()
        held = expedition_test.ExpeditionTests.movement_hold(self)
        self.goal['allow'] = list(dict.fromkeys(self.goal['allow']))
        actions = self.goal['observations']['actions']
        actions['select'] = list(dict.fromkeys(actions['select']))
        rpc = self.rpc
        rpc.leader, rpc.extra_members = '88', ['89', '90', '91']
        rpc.quest['questLog'] = [dict(questId=701, complete=True)] + [{} for _ in range(24)]
        rpc.offer_quests = [dict(questId=701, icon=4, available=False)]
        if mode == 'no match': rpc.offer_quests[0]['questId'] = 702
        rpc.poi_blocks, rpc.giver_x = [], 20
        old_discover, old_call = rpc.discover, rpc.call

        def discover():
            old_discover()
            if mode == 'gone' or rpc.pose['z'] < 10:
                rpc.quest['nearby'] = []
                return
            row = rpc.quest['nearby'][0]
            row['creature']['z'] = 12
            row.update(distance=0, canInteract=mode != 'unavailable')

        def call(method, params, timeout=5):
            if method == 'buddy-quests.offer' and mode == 'unknown':
                rpc.calls.append((method, dict(params)))
                raise host.Error('rpc_result_unconfirmed')
            value = old_call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['self'].update(rpc.pose)
                value['owner'] = dict(guid=rpc.leader, present=True, positionKnown=True,
                                      x=200 if mode == 'far' else 10, y=0, z=5)
            elif method == 'buddy-quests.discover':
                if mode == 'visit': rpc.visit_id = '8'
                if mode == 'leader': rpc.leader = '89'
                if mode == 'foreign': value['sessionId'] = 'other'
            elif method == 'buddy-quests.offer' and mode == 'direct':
                rpc.quest.pop('offer', None)
                rpc.quest['turnInOffer'] = dict(revision='3', questId=701, npcGuid=rpc.npc, source='reward_offer',
                    canComplete=True, expiresInMs='30000', choices=[])
                value['state'] = copy.deepcopy(rpc.quest)
            elif method == 'buddy-actions.release_movement' and not self.count_calls('buddy-quests.claim_reward'):
                # Formation takes the member back downstairs as soon as follow resumes.
                rpc.pose.update(x=10, z=5, revision='7')
                discover()
            return value

        rpc.call, rpc.discover = call, discover
        discover()
        runner = self.runner(store)
        runner.data['memory'] = dict(stack=[dict(kind='journal_sync', stage='start', data={}),
            dict(kind='travel', stage='start', data=dict(mapId=0, x=20, y=0, z=12))],
            poi={'701': dict(sessionId=rpc.sid, state='located', at=time.time())},
            haveSent=dict(body='HAVE|701', key='88|5|87|88|89|90|91', at=time.time()))
        return runner, held

    def test_member_keeps_its_travel_hold_into_a_fresh_local_handin(self):
        for mode in ('list', 'direct'):
            self.rpc = Endpoint()
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner, held = self.stepped_arrival(store, mode)
                for _ in range(24):
                    runner.tick()
                    if self.count_calls('buddy-quests.claim_reward') and not self.rpc.quest.get('lastReward'):
                        self.rpc.confirm_reward()
                    if self.count_calls('buddy-actions.release_movement'): break
                    clock.return_value += 2.18
                for method in ('buddy-actions.acquire_movement', 'buddy-actions.release_movement',
                               'buddy-quests.offer', 'buddy-quests.turn_in', 'buddy-quests.claim_reward'):
                    self.assertEqual(self.count_calls(method), 1, method)
                self.assertFalse(held.get('token'))
                self.assertFalse(self.rpc.lease)

    def test_member_releases_the_hold_if_no_current_inquiry_or_matching_handin(self):
        for mode in ('gone', 'far', 'unavailable', 'visit', 'leader', 'foreign', 'no match'):
            self.rpc = Endpoint()
            with self.subTest(mode=mode), host.Store(self.folder / mode) as store, mock.patch.object(
                    time, 'time', return_value=time.time()) as clock:
                runner, held = self.stepped_arrival(store, mode)
                for _ in range(18):
                    runner.tick()
                    if self.count_calls('buddy-actions.release_movement'): break
                    clock.return_value += 2.18
                self.assertFalse(held.get('token'))
                self.assertEqual(self.count_calls('buddy-actions.release_movement'), 1)
                self.assertEqual(self.count_calls('buddy-quests.offer'), int(mode == 'no match'))
                self.assertEqual(self.count_calls('buddy-quests.turn_in'), 0)

    def test_member_movement_hold_cannot_replay_an_unconfirmed_giver_offer(self):
        with host.Store(self.folder / 'unknown') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner, held = self.stepped_arrival(store, 'unknown')
            for _ in range(18):
                runner.tick()
                if runner.data['pending']: break
                clock.return_value += 2.18
            pending = copy.deepcopy(runner.data['pending'])
            self.assertTrue(pending)
            held['token'] = None  # Native lease expiry.
            clock.return_value += 60
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
            self.assertEqual(self.count_calls('buddy-actions.acquire_movement'), 1)

    def test_member_local_handoff_keeps_the_original_giver_and_party_through_claim(self):
        for mode in ('list', 'direct'):
            for phase, change in (('queue', 'guid'), ('queue', 'leader'), ('discover', 'visit'), ('query', 'leader'),
                                  ('query', 'panel')):
                self.rpc = Endpoint()
                label = mode + phase + change
                with self.subTest(label=label), host.Store(self.folder / label) as store, mock.patch.object(
                        time, 'time', return_value=time.time()) as clock:
                    runner, held = self.stepped_arrival(store, mode)
                    for _ in range(18):
                        runner.tick()
                        clock.return_value += 2.18
                        m = runner.data['memory']
                        if not m['movementHold'].get('keptOffer'): continue
                        if phase == 'queue' or (phase == 'discover' and runner.data['phase'] == 'discovering_actual_giver'
                            or phase == 'query' and self.count_calls('buddy-quests.turn_in')): break
                    else:
                        self.fail(label)
                    if change == 'guid':
                        self.rpc.npc = str(int(self.rpc.npc) + 1)
                        self.rpc.offer_quests = []  # A fresh inquiry here is fine.
                        self.rpc.discover()
                    if change == 'panel': self.rpc.quest['turnInOffer']['revision'] = '4'
                    if change == 'visit': self.rpc.visit_id = '8'
                    if change == 'leader': self.rpc.leader = '89'
                    for _ in range(5):
                        runner.tick()
                        clock.return_value += 2.18
                        if not held.get('token'): break
                    self.assertFalse(held.get('token'))
                    offered = [p['npcGuid'] for m, p in self.rpc.calls if m == 'buddy-quests.offer']
                    if change == 'guid' and len(offered) == 2:
                        self.assertEqual(offered[1], self.rpc.npc)
                    else:
                        self.assertEqual(len(offered), 1)
                    self.assertEqual(self.count_calls('buddy-quests.turn_in'), int(phase == 'query'))
                    self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)

    def test_when_the_regroup_point_is_empty_the_leader_walks_to_a_missing_members_last_sighting(self):
        # Live 14 Dec: two members fell out of sight behind the regroup point;
        # the leader waited there for good.
        self.goal['params']['objectives'][0]['regroupSeconds'] = 1
        self.rpc.lead_phase = 'waiting_for_party_readiness'
        self.rpc.readiness = dict(ready=False, context={'88': 'member_observation_missing'})
        gone = {'v': False}
        call = self.rpc.call
        def fake(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                if self.rpc.pose['x'] >= 100: gone['v'] = True  # Left behind once the leader reached the area.
                value['nearbyPlayers'] = [] if gone['v'] else [dict(guid='88', present=True, positionKnown=True, x=-30, y=0, z=5)]
            return value
        self.rpc.call = fake
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.pose['x'] == -30, limit=80, pause=0.1)
            cancels = [e for e in self.rpc.events if e['value']['task'] == 'cancel_task']
            self.assertGreaterEqual(len(cancels), 1)

    def test_a_fresh_runner_never_reuses_an_earlier_runners_lead_id(self):
        # Live 14 Dec: a restarted runner sent quest:7:2 again; the attached
        # policy had retired that id and never reported on the new lead.
        ids = []
        for folder in ('first', 'second'):
            self.rpc.pose.update(x=10, y=0, z=5)  # Same start: the same calls, so the same serial.
            with host.Store(self.folder / folder) as store:
                runner = self.runner(store)
                self.until(runner, lambda: len(self.rpc.events) > len(ids))
                ids.append(self.rpc.events[-1]['value']['id'])
            time.sleep(1.1)
        self.assertNotEqual(ids[0], ids[1])

    def shares(self, method='buddy-quests.share_quest'):
        return [p for m, p in self.rpc.calls if m == method]

    def test_auto_member_says_what_it_holds_and_shares_a_quest_a_member_lacks(self):
        # Khadgar 14 Dec: two members held quest 15, two did not; people share.
        self.auto_goal(); self.rpc.leader = '88'
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=10, fields=['HAVE', '33'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.shares(), limit=40)
            self.assertEqual(self.rpc.have_messages[0], 'HAVE|7')
            share = self.shares()[0]
            self.assertEqual((share['questId'], share['questLogRevision']), (7, self.rpc.quest['questLogRevision']))
            self.assertRegex(share['requestId'], r'^[A-Za-z0-9_-]{1,64}$')  # buddy-quests refuses anything else.
            for _ in range(5): runner.tick()
            self.assertEqual(len(self.shares()), 1)  # Once per quest per five minutes.

    def test_only_the_lowest_holder_shares_and_nobody_shares_with_a_silent_member(self):
        self.auto_goal(); self.rpc.leader = '88'
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for _ in range(15): runner.tick()
            self.assertEqual(self.shares(), [])  # 88 never said HAVE: it may be a person.
            self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=10, fields=['HAVE', '7'])]
            for _ in range(10): runner.tick()
            self.assertEqual(self.shares(), [])  # 88 holds it too; nobody lacks it.

    def test_auto_member_accepts_a_share_from_a_party_member_only(self):
        self.auto_goal(); self.rpc.leader = '88'
        self.rpc.quest['sharedQuestsEnabled'] = True
        self.rpc.quest['pendingShare'] = dict(sequence='4', sharerGuid='99', quest=dict(questId=15), kind='SHARED_DETAILS')
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for _ in range(15): runner.tick()
            self.assertEqual(self.shares('buddy-quests.accept_shared'), [])  # 99 is not in the party.
            self.rpc.quest['pendingShare'] = dict(sequence='5', sharerGuid='88', quest=dict(questId=15), kind='SHARED_DETAILS')
            self.until(runner, lambda: self.shares('buddy-quests.accept_shared'), limit=20)
            self.assertEqual(self.shares('buddy-quests.accept_shared')[0],
                             dict(sessionId=self.rpc.sid, shareSequence='5', sharerGuid='88', questId=15))
            for _ in range(5): runner.tick()
            self.assertEqual(len(self.shares('buddy-quests.accept_shared')), 1)

    def test_a_full_log_accepts_no_share(self):
        self.auto_goal(); self.rpc.leader = '88'
        self.rpc.quest['questLog'] = [dict(questId=1000 + i) for i in range(25)]
        self.rpc.quest['sharedQuestsEnabled'] = True
        self.rpc.quest['pendingShare'] = dict(sequence='5', sharerGuid='88', quest=dict(questId=15), kind='SHARED_DETAILS')
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for _ in range(15): runner.tick()
            self.assertEqual(self.shares('buddy-quests.accept_shared'), [])

    def vendor_goal(self, free, junk=True):
        # Bags with `free` empty slots and one junk item; a vendor 60 yards east.
        self.auto_goal()
        self.goal = bundle.goal('questing-test', dict(self.goal['params'], vendorTrips=True))
        inv = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid, revision='5', inventoryKnown=True, inventoryRevision='7',
            copperKnown=True, copperRevision='2', inventoryBags=[dict(bag=0, contentsKnown=True,
                slots=[dict(itemGuid='1')] * (16 - free) + [dict()] * free)],
            items=[dict(item=dict(bag=0, slot=3, itemGuid='400', entry=755, stackCount=1), metadataKnown=True,
                        safeJunkSaleEligible=True, unitSellPriceCopper=1)] if junk else [])
        call = self.rpc.call
        def fake(method, params, timeout=5):
            if method == 'buddy-inventory.discover':
                self.rpc.calls.append((method, params))
                return dict(state=copy.deepcopy(inv), nearby=[dict(creature=dict(guid='5000', entry=152, present=True,
                    positionKnown=True, alive=True, mapId=0, x=60, y=0, z=5, npcFlags=0x80), distance=60, interactable=False)])
            return call(method, params, timeout)
        self.rpc.call = fake

    def test_auto_member_short_of_bag_room_tells_the_party(self):
        self.vendor_goal(free=0); self.rpc.leader = '88'
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: any(m.startswith('BAGS') for m in self.rpc.sent_messages), limit=40)
            self.assertIn('BAGS|0|1', self.rpc.sent_messages)

    def hunt_with_full_member(self, store, free=8):
        self.vendor_goal(free=free)
        rpc = self.rpc
        call = rpc.call

        def discover(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-inventory.discover':
                result['nearby'] = []
                if getattr(rpc, 'shop_open', False) and abs(rpc.pose['x'] + 60) < 3:
                    result['nearby'] = [dict(creature=dict(guid='5001', entry=152, present=True, alive=True,
                        positionKnown=True, mapId=0, x=-72, y=0, z=5, npcFlags=0x80))]
            return result
        rpc.call = discover
        runner = self.runner(store)
        # The leader is staying for a member on the same objective after
        # finishing it. The seller disappeared from the hour-long list.
        rpc.pose.update(x=100, y=0, z=5, estimated=False)
        rpc.quest['questLog'][0] = dict(questId=7, complete=True)
        rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000,
            fields=['NEED', '7', '4', '0', '100', '0', '5', '20', '6'])]
        now = time.time()
        memory = runner.data['memory'] = dict(stack=[dict(kind='journal_sync', stage='start', data={})],
            poi={}, haveSent=dict(body='HAVE|7', key='87|5|87|88', at=now), discoveredAt=now-2)
        memory['poi']['7'] = dict(state='located', sessionId=rpc.sid, at=now-80000,
                                  turnin=dict(mapId=0, x=-60, y=0, z=5, objectiveIndex=-1))
        self.until(runner, lambda: rpc.events, limit=10)
        self.assertEqual(rpc.events[0]['value']['task'], 'lead_objective')
        self.until(runner, lambda: not runner.data['pending'])
        memory = runner.data['memory']
        memory['vendors'] = {}
        memory['vendorVisits'] = {'5000': dict(status='sold', sold=2, at=now-44000)}
        memory.setdefault('givers', {})['5000'] = dict(entry=151, mapId=0, x=-77.55, y=0, z=5, seen=now-38000)
        rpc.party_messages.append(dict(senderGuid='88', sequence='2', ageMs=1000, fields=['BAGS', '0', '3']))
        return runner

    def missed_start(self, store, own=False):
        r = self.full_leader_hint(store) if own else self.hunt_with_full_member(store)
        if own:
            r.data['memory']['bagState']['at'] -= 445
            r.data['memory']['vendorsScannedAt'] = time.time()-445
        rpc = self.rpc
        rpc.plan_error = ('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = '
                          'complete recovery corridor: start: sample is outside ground polygon')
        rpc.peer = dict(guid='88', present=True, positionKnown=True, positionRevision='12', positionAgeMs=700,
                        mapKnown=True, mapId=0, x=92, y=0, z=1.4, movementFlagsKnown=True, aliveKnown=True, alive=True)
        rpc.phase = dict(phase='complete', kind='go_to')
        method_call = rpc.call
        def call(method, params, timeout=5):
            if method == 'buddy-actions.ground_layers' and len(params['points'])==32:
                rpc.calls.append((method,copy.deepcopy(params)))
                self.assertEqual(len(params['points']),32)
                cols = [dict(point=q,heights=[]) for q in params['points']]
                if getattr(rpc, 'edge', False):
                    cols[0]['heights'] = [5+2.95]
                    cols[8]['heights'] = [5-getattr(rpc,'drop',.48), 12]
                    cols[19]['heights'] = [1]
                if getattr(rpc, 'broken', False):
                    cols[24]['error'] = 'partial query'
                return dict(sessionId=rpc.sid,selfGuid=rpc.guid,visitId=rpc.visit_id,mapId=0,columns=cols)
            value = method_call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['nearbyPlayers'] = [copy.deepcopy(rpc.peer)]
                value['self'].update(guid=rpc.guid,positionKnown=True,positionRevision='23',mapKnown=True,mapId=0,x=100,y=0,z=5)
            if method == 'session.policy_state':
                value = dict(generation='1', fault='', latestDecision=dict(generation='1', output=dict(
                    leadObjective=value['latestDecision']['leadObjective'], task=copy.deepcopy(rpc.phase))))
                if len(rpc.events) >= 2:
                    value['latestDecision']['output']['leadObjective']['phase'] = 'canceled'
            if method == 'session.send_event' and params['value']['task'] == 'regain_floor':
                if getattr(rpc, 'lost', False):
                    raise host.Error('rpc_result_unconfirmed')
                return dict(status='queued', sequence='5', sessionId=rpc.sid, characterGuid=rpc.guid)
            return value
        rpc.call = call
        self.until(r, lambda: r.data['phase']=='confirming_refused_start')
        return r

    def test_return_footing_downhill(self):
        for case,drop,actual in [('observed',2.48757,2.791),('deep',3.01,3.01),('wrong',2.48757,1.9),('rise',-1.01,0),('over',2.9,3.01)]:
            with self.subTest(case=case),host.Store(self.folder/case) as store:
                self.rpc=Endpoint()
                r=self.missed_start(store,own=True)
                self.rpc.edge=True
                self.rpc.drop=drop
                self.until(r,lambda:r.data['phase']=='measuring_return_footing')
                r.tick()
                if case in ('deep','rise'):
                    self.assertEqual(len(self.rpc.events),2)
                    continue
                event=self.rpc.events[-1]['value']
                self.assertNotIn('offmesh',event)
                self.assertAlmostEqual(event['toward']['z'],5-drop)
                self.rpc.phase=dict(id=event['id'],kind='regain_floor',phase='complete',steps=1,reason='arrived')
                self.rpc.pose.update(y=1.39,z=5-actual,revision='99')
                r.tick()
                self.assertEqual(r.data['phase'],'replanning_from_observed_ground_step' if case=='observed' else 'floor_step_unconfirmed')
                self.assertEqual(len(self.rpc.events),3)

    def test_return_footing_own_distant(self):
        for case in ('step','no_floor','moved_hint','lost_scope','withdraw_seller'):
            with self.subTest(case=case),host.Store(self.folder/case) as store:
                self.rpc=Endpoint()
                r=self.missed_start(store,own=True)
                self.rpc.edge=case!='no_floor'
                self.until(r,lambda:r.data['phase']=='measuring_return_footing')
                if case=='moved_hint':r.data['memory']['poi']['7']['turninHint']['x']-=1
                if case=='lost_scope':self.rpc.group_guid='901'
                if case=='withdraw_seller':r.data['memory']['bagState']['free']=3
                r.tick()
                if case!='step':
                    self.assertEqual(len(self.rpc.events),2)
                    continue
                event=self.rpc.events[-1]['value']
                self.assertEqual(event['task'],'regain_floor')
                self.assertNotIn('offmesh',event)
                self.assertEqual(event['singleStep'],dict(groupGuid='900',leaderGuid=self.rpc.guid,
                    sessionId=self.rpc.sid,selfGuid=self.rpc.guid,visitId=self.rpc.visit_id,mapId=0,
                    x=100,y=0,z=5,positionRevision='23'))
                self.rpc.plan_error=''
                self.rpc.phase=dict(id=event['id'],kind='regain_floor',phase='complete',steps=1,reason='arrived')
                self.rpc.pose.update(y=1.39,revision='99')
                self.until(r,lambda:self.rpc.pose['x']==-180,limit=40)
                self.assertEqual(len(self.rpc.events),3)

    def test_return_footing_uses_one_measured_short_step_then_replans(self):
        with host.Store(self.folder/'measured') as store:
            r=self.missed_start(store)
            self.rpc.edge=True
            self.until(r,lambda:self.count_calls('buddy-actions.ground_layers')==1)
            r=self.runner(store)
            self.until(r,lambda:len(self.rpc.events)==3)
            event=self.rpc.events[-1]['value']
            self.assertNotIn('offmesh',event)
            self.assertEqual(event['singleStep']['positionRevision'],'23')
            self.assertEqual(event['task'],'regain_floor')
            self.assertAlmostEqual(event['toward']['x'],100)
            self.assertAlmostEqual(event['toward']['y'],1.4)
            self.assertAlmostEqual(event['toward']['z'],4.52)
            self.rpc.plan_error=''
            self.rpc.phase=dict(id=event['id'],kind='regain_floor',phase='complete',steps=1,reason='arrived')
            self.rpc.pose.update(y=1.39,revision='99')
            self.until(r,lambda:self.rpc.pose['x']==-60)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'),3)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'),1)
            self.assertEqual(len(self.rpc.events),3)

    def test_return_footing_revalidates_survey_and_landing(self):
        for case in ('shift','stale','visit','partial','footing','wrong_way','not_written','lost'):
            with self.subTest(case=case),host.Store(self.folder/case) as store:
                self.rpc=Endpoint()
                r=self.missed_start(store)
                self.rpc.edge=True
                self.rpc.broken=case=='partial'
                self.until(r,lambda:self.count_calls('buddy-actions.ground_layers')==1)
                if case=='shift': self.rpc.pose['revision']='99'
                if case=='stale': self.rpc.peer['positionAgeMs']=15001
                if case=='visit': self.rpc.visit_id='6'
                self.rpc.lost=case=='lost'
                r.tick()
                if case in ('shift','stale','visit','partial'):
                    self.assertEqual(len(self.rpc.events),2)
                else:
                    self.assertEqual(len(self.rpc.events),3)
                    event=self.rpc.events[-1]['value']
                    pending=copy.deepcopy(r.data['pending'])
                    self.rpc.pose.update(y=-1.39 if case=='wrong_way' else 1.39,
                                         z=2.52 if case=='footing' else 5, revision='99')
                    self.rpc.phase=dict(id=event['id'],kind='regain_floor',phase='complete',steps=1,
                                        reason='floor_move_body_refused' if case=='not_written' else 'arrived')
                    if case=='lost':
                        self.assertEqual(len(pending),1)
                        r=self.runner(store)
                    for _ in range(3): r.tick()
                    if case=='lost': self.assertEqual(r.data['pending'],pending)
                    self.assertEqual(sum(e['value']['task']=='regain_floor' for e in self.rpc.events),1)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'),2)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'),0)

    def test_full_bag_origin_step_rechecks_before_replanning(self):
        with host.Store(self.folder / 'recover') as store:
            r = self.missed_start(store)
            self.until(r, lambda: len(self.rpc.events)==3)
            event = self.rpc.events[-1]['value']
            self.assertEqual(event, dict(task='regain_floor',id=event['id'],offmesh=True,
                                         toward=dict(x=92,y=0,z=1.4)))
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'),2)
            self.assertFalse(self.rpc.lease)
            r.tick()
            self.assertEqual(r.data['phase'], 'waiting_for_ground_recovery')
            self.rpc.plan_error = ''
            self.rpc.phase = dict(id=event['id'], kind='regain_floor', phase='complete',
                                  reason='offmesh_step_observed', steps=1)
            self.rpc.pose.update(x=96.5, z=4, revision='99')
            self.until(r,lambda:self.rpc.pose['x']==-60)
            self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'),3)
            self.assertEqual(self.count_calls('buddy-actions.travel_to'),1)
            self.assertEqual(len(self.rpc.events),3)

    def test_full_bag_origin_requires_unchanged_departure_and_eligible_peer(self):
        for case in ('member_offline','visit','active','stale','moving','pose','goal','read'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.rpc = Endpoint()
                r = self.missed_start(store)
                self.until(r, lambda: self.count_calls('buddy-actions.plan_route_leg') == 2)
                if case == 'member_offline': self.rpc.member_offline = True
                if case == 'visit': self.rpc.visit_id = '6'
                if case == 'active': self.rpc.phase['phase'] = 'in_progress'
                if case == 'stale': self.rpc.peer['positionAgeMs'] = 15001
                if case == 'moving': self.rpc.peer['movementFlags'] = 1
                if case == 'pose': self.rpc.pose['revision'] = '99'
                if case == 'goal': self.rpc.quest['questLog'][0]['complete'] = False
                if case == 'read':
                    # The first proof alone is insufficient.
                    r.data['last']['error'] = 'rpc_result_unconfirmed'
                r.tick()
                self.assertNotIn('regain_floor',[e['value']['task'] for e in self.rpc.events])
                self.assertEqual(self.count_calls('buddy-actions.travel_to'),0)

    def test_full_bag_origin_waits_for_a_matching_observed_step(self):
        for case in ('refusal','unmoved','wrong','lost','same'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.rpc = Endpoint()
                r = self.missed_start(store)
                self.rpc.lost = case=='lost'
                self.until(r,lambda:len(self.rpc.events)==3)
                pending = copy.deepcopy(r.data['pending'])
                event = self.rpc.events[-1]['value']
                self.rpc.phase = dict(id=event['id'],kind='regain_floor',phase='complete',steps=1,
                                      reason='offmesh_step_observed')
                if case!='unmoved': self.rpc.pose.update(x=96,z=4,revision='99')
                if case=='refusal': self.rpc.phase['reason']='offmesh_path_unsafe'
                if case=='wrong': self.rpc.phase['id']='foreign'
                if case=='lost':
                    self.assertEqual(len(pending),1)
                    r=self.runner(store)
                for _ in range(4): r.tick()
                self.assertEqual(sum(e['value']['task']=='regain_floor' for e in self.rpc.events),1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'),0)
                self.assertEqual(self.count_calls('buddy-actions.plan_route_leg'),3 if case=='same' else 2)
                if case=='lost': self.assertEqual(r.data['pending'],pending)

    def full_leader(self, store):
        runner = self.hunt_with_full_member(store, free=0)
        mem = runner.data['memory']
        mem.update(givers={}, vendorVisits={}, vendors={},
                   bagState=dict(free=0, pressure=True, sales=1, at=time.time()))
        self.rpc.party_messages.pop()  # The leader's own inventory is the only sale evidence.
        return runner

    def full_leader_hint(self, store):
        runner = self.full_leader(store)
        pin = runner.data['memory']['poi']['7']
        del pin['turnin']
        pin['turninHint'] = dict(mapId=0, x=-180, y=0)
        self.rpc.poi_blocks = [dict(mapId=0, objectiveIndex=-1, points=[dict(x=-180, y=0)])]
        call = self.rpc.call
        def ground(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-actions.ground_layers':
                result['visitId'] = self.rpc.visit_id
            return result
        self.rpc.call = ground
        return runner

    def test_full_leader_keeps_partial_return_during_brief_backoff(self):
        with host.Store(self.folder / 'return') as store:
            r=self.full_leader_hint(store)
            call=self.rpc.call
            def stop(method, params, timeout=5):
                result=call(method, params, timeout)
                if method=='buddy-actions.travel_to':
                    self.rpc.pose.update(x=25)
                    result.update(reason='exploration_movement_prewrite_refused',position=copy.deepcopy(self.rpc.pose))
                return result
            self.rpc.call=stop
            self.until(r,lambda:r.data['phase']=='travel_arrival_not_confirmed',limit=26)
            self.rpc.call=call
            attempts=self.count_calls('buddy-actions.travel_to')
            for _ in range(8): r.tick()
            self.assertEqual(self.count_calls('buddy-actions.travel_to'),attempts)
            self.assertEqual(len(self.rpc.events),2)
            r.data['memory']['poi']['7']['retryAfter']=time.time()-1
            self.until(r,lambda:self.count_calls('buddy-actions.travel_to')==attempts+1)
            self.assertLess(self.rpc.pose['x'],25)

    def test_full_leader_resolves_distant_handin(self):
        with host.Store(self.folder / 'hint') as store:
            runner = self.full_leader_hint(store)
            self.until(runner, lambda: self.rpc.pose['x'] == -180, limit=40)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'], [-40, -180])
            self.assertGreaterEqual(self.count_calls('buddy-actions.ground_layers'), 2)
            self.assertEqual(self.count_calls('buddy-inventory.sell'), 0)

    def test_full_leader_refreshes_stale_pressure_before_long_approach(self):
        with host.Store(self.folder / 'stale') as store:
            runner = self.full_leader_hint(store)
            memory = runner.data['memory']
            memory['bagState']['at'] -= 445
            memory['vendorsScannedAt'] = time.time() - 445
            memory['poi']['7']['turninHint']['x'] = -320
            self.rpc.poi_blocks[0]['points'][0]['x'] = -320
            scans = self.count_calls('buddy-inventory.discover')
            self.until(runner, lambda: self.count_calls('buddy-inventory.discover') > scans, limit=5)
            self.assertEqual(len(self.rpc.events), 1)
            self.until(runner, lambda: self.rpc.pose['x'] == -320, limit=55)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'], [-40, -180, -320])
            self.assertGreaterEqual(self.count_calls('buddy-actions.ground_layers'), 3)
            self.assertEqual(self.count_calls('buddy-inventory.sell'), 0)

    def test_full_leader_rechecks_before_approach(self):
        for case in ('room', 'stale', 'withdrawn', 'marker', 'visit', 'roster', 'unknown'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.rpc = Endpoint()
                runner = self.full_leader_hint(store)
                self.until(runner, lambda: self.rpc.lease)
                mem = runner.data['memory']
                if case == 'room': mem['bagState']['free'] = 1
                if case == 'stale': mem['bagState']['at'] = time.time() - 70
                if case == 'withdrawn': self.rpc.quest['questLog'][0] = {}
                if case == 'marker': mem['poi']['7']['turninHint']['x'] += 4
                if case == 'visit': self.rpc.visit_id = '6'
                if case == 'roster': self.rpc.extra_members = ['89']
                if case == 'unknown':
                    call = self.rpc.call
                    def lost(method, params, timeout=5):
                        if method == 'buddy-actions.travel_to':
                            self.rpc.calls.append((method, params))
                            raise host.Error('rpc_result_unconfirmed')
                        return call(method, params, timeout)
                    self.rpc.call = lost
                    runner.tick()
                    pending = copy.deepcopy(runner.data['pending'])
                    self.assertTrue(pending)
                    runner = self.runner(store)
                    for _ in range(3): runner.tick()
                    self.assertEqual(pending, runner.data['pending'])
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 0)
                else:
                    self.until(runner, lambda: not self.rpc.lease, limit=4)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)

    def test_full_leader_prefers_own_handin_without_sale_history(self):
        with host.Store(self.folder / 'no-shop') as store:
            runner = self.full_leader(store)
            self.until(runner, lambda: self.rpc.pose['x'] == -60, limit=20)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=self.rpc.events[0]['value']['id']))
            self.until(runner, lambda: not self.rpc.lease)
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'], [-60])
            self.assertEqual(self.count_calls('buddy-inventory.sell'), 0)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 0)
            self.assertFalse(runner.data['memory'].get('vendors'))

    def test_full_member_reaches_own_handin_then_rediscovers_a_different_seller(self):
        with host.Store(self.folder / 'resupply') as store:
            runner = self.hunt_with_full_member(store)
            self.rpc.shop_open = True
            self.until(runner, lambda: self.rpc.pose['x'] == -60, limit=20)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=self.rpc.events[0]['value']['id']))
            self.until(runner, lambda: '5001' in runner.data['memory']['vendors'])
            self.assertNotIn('5000', runner.data['memory']['vendors'])
            self.assertEqual([p['x'] for m, p in self.rpc.calls if m == 'buddy-actions.travel_to'], [-60])
            self.assertEqual(self.count_calls('buddy-inventory.sell'), 0)
            self.assertFalse(self.rpc.lease)

    def test_full_member_requires_real_handin_and_usable_sale_history(self):
        for case in ('no_sale', 'offline', 'declined', 'room', 'wrong_map', 'wrong_session', 'far', 'recent'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.rpc = Endpoint()
                runner = self.hunt_with_full_member(store)
                mem = runner.data['memory']
                report = self.rpc.party_messages[-1]
                if case == 'no_sale': mem['vendorVisits']['5000']['sold'] = 0
                if case == 'offline': self.rpc.member_offline = True
                if case == 'declined': report['fields'].extend(['OTHER', '5000'])
                if case == 'room': report['fields'][1] = '1'
                if case == 'wrong_map': mem['givers']['5000']['mapId'] = 1
                if case == 'wrong_session': mem['poi']['7']['sessionId'] = 'old'
                if case == 'far': mem['givers']['5000']['x'] = -180
                if case == 'recent': mem['turninTrips'] = {'7': time.time() - 10}
                for _ in range(3): runner.tick()
                self.assertEqual(len(self.rpc.events), 1)
                self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)

    def test_full_member_rechecks_marker_and_owner_before_walking(self):
        for case in ('visit', 'withdrawn', 'changed', 'roster', 'offline', 'gone', 'room', 'declined', 'unknown'):
            with self.subTest(case=case), host.Store(self.folder / case) as store:
                self.rpc = Endpoint()
                runner = self.hunt_with_full_member(store)
                self.until(runner, lambda: self.rpc.lease)
                if case == 'visit': self.rpc.visit_id = '6'
                if case == 'withdrawn': self.rpc.quest['questLog'][0] = {}
                if case == 'changed': runner.data['memory']['poi']['7']['turnin']['x'] += 3
                if case == 'roster': self.rpc.extra_members = ['89']
                if case == 'offline': self.rpc.member_offline = True
                if case == 'gone': runner.data['memory']['givers'].pop('5000')
                if case in ('room', 'declined'):
                    fields = ['BAGS', '4', '0'] if case == 'room' else ['BAGS', '0', '3', 'OTHER', '5000']
                    self.rpc.party_messages.append(dict(senderGuid='88', sequence='3', ageMs=0, fields=fields))
                if case == 'unknown':
                    call = self.rpc.call
                    def lost(method, params, timeout=5):
                        if method == 'buddy-actions.travel_to':
                            self.rpc.calls.append((method, params))
                            raise host.Error('rpc_result_unconfirmed')
                        return call(method, params, timeout)
                    self.rpc.call = lost
                    runner.tick()
                    pending = copy.deepcopy(runner.data['pending'])
                    self.assertTrue(pending)
                    self.rpc.visit_id = '6'
                    runner = self.runner(store)
                    for _ in range(3): runner.tick()
                    self.assertEqual(pending, runner.data['pending'])
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 1)
                    self.assertTrue(self.rpc.lease)
                else:
                    self.until(runner, lambda: not self.rpc.lease, limit=4)
                    self.assertEqual(self.count_calls('buddy-actions.travel_to'), 0)
                    self.assertEqual(self.count_calls('buddy-actions.release_interaction'), 1)

    def test_auto_leader_takes_the_party_to_a_vendor_when_a_member_is_short_of_room(self):
        # Live 15 Dec (K25): full backpacks refused quest 18's reward. The
        # leader walks the party to a vendor together; members sell there.
        self.vendor_goal(free=8)
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['BAGS', '0', '6'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: abs(self.rpc.pose['x'] - 60) <= 12, limit=60)
            for _ in range(10): runner.tick()
            self.assertLessEqual(abs(self.rpc.pose['x'] - 60), 12)  # Waits there while members sell.
            self.assertEqual(self.rpc.events, [])  # No objective lead while the party goes to sell.

    def test_auto_leader_ends_its_lead_when_a_member_runs_out_of_room(self):
        # Live 15 Dec: Hollin kept leading wolf pelts (quest 33) while every
        # member's bags were full, so nobody could loot a pelt.
        self.vendor_goal(free=8)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            lead = self.rpc.events[0]['value']['id']
            self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['BAGS', '0', '6'])]
            self.until(runner, lambda: any(e['value'] == dict(task='cancel_task', id=lead) for e in self.rpc.events), limit=20)
            self.until(runner, lambda: abs(self.rpc.pose['x'] - 60) <= 12, limit=60)
            deferred = runner.data['memory'].get('deferredQuests') or {}
            self.assertNotIn('quest_objective:7', deferred)  # The quest is not cooled down.

    def test_auto_leader_waits_at_the_vendor_until_members_report_done(self):
        # Khadgar 15 Dec: members followed the leader away before selling
        # everything. The leader waits until each member says it is done.
        self.vendor_goal(free=8, junk=False)
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['BAGS', '0', '6'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: abs(self.rpc.pose['x'] - 60) <= 12, limit=60)
            # Room again but junk left: still selling, so the leader stays.
            self.rpc.party_messages = [dict(senderGuid='88', sequence='2', ageMs=500, fields=['BAGS', '5', '3'])]
            for _ in range(25): runner.tick()
            self.assertLessEqual(abs(self.rpc.pose['x'] - 60), 12)
            self.assertEqual(self.rpc.events, [])
            self.rpc.party_messages = [dict(senderGuid='88', sequence='3', ageMs=100, fields=['BAGS', '9', '0'])]
            self.until(runner, lambda: self.rpc.events, limit=60)  # Done: back to the objective.

    def test_auto_member_reports_junk_left_until_it_is_all_sold(self):
        sent = []
        state = dict(memory=dict(bagState=dict(free=0, sales=6, pressure=True)), now=100)
        message = self.lua_bags(state)
        self.assertEqual(message['body'], 'BAGS|0|6')
        state['memory']['bagsTold'] = dict(pressure=True, sales=6, at=100)
        state['memory']['bagState'] = dict(free=4, sales=3, pressure=False)  # Room, junk left.
        self.assertEqual(self.lua_bags(state)['body'], 'BAGS|4|3')
        state['memory']['bagsTold'] = dict(pressure=True, sales=3, at=100)
        state['memory']['bagState'] = dict(free=7, sales=0, pressure=False)
        self.assertEqual(self.lua_bags(state)['body'], 'BAGS|7|0')

    def test_the_wait_at_the_vendor_is_bounded_from_arrival(self):
        # Live 15 Dec: a slow walk to the vendor used up the whole trip, and
        # Hollin left while three members still had junk.
        at = dict(known=True, mapKnown=True, mapId=0, x=60, y=0, z=5)
        state = dict(now=1000, observations=dict(actions=dict(position=at), party=dict(group=dict(inGroup=True, members=[dict(guid='88')]))),
                     memory=dict(vendors={'5000': dict(guid='5000', mapId=0, x=60, y=0, z=5)}, vendorTrip=dict(started=710, vendor='5000'),
                                 partyHeard={'88:bags': dict(sender='88', at=999, sequence='1', fields=['BAGS', '4', '3'])}))
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))  # 290 s on the way.
        state['now'] = 1239; state['memory']['vendorTrip'] = dict(started=710, arrived=1000, vendor='5000')
        state['memory']['partyHeard']['88:bags']['at'] = 1238
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))
        state['now'] = 1241
        self.assertEqual(self.lua_call('party_vendor_trip', state), {})  # 241 s waited: on with questing.

    def interrupted_vendor(self, store, lose_reply=False, native=None, unchanged=False):
        # Use the real sell child and service policy. One junk item goes away,
        # another remains, and the vendor is out of reach on the next read.
        sold, vendor, junk = expedition_test.ExpeditionTests.vendor_body(self)
        self.rpc.leader, self.rpc.giver_x = '88', 1000
        call = self.rpc.call

        def rpc(method, params, timeout=5):
            reply = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['owner'] = dict(guid='88', present=True, positionKnown=True, x=10, y=0, z=5)
            if method == 'buddy-inventory.sell':
                if lose_reply: raise host.Error('rpc_result_unconfirmed')
                if native is not None:
                    native.update(requestId=params['requestId'], kind='sell', source=junk,
                                  vendorGuid=vendor, status='REQUESTED')
                    reply.update(active=True, operation=copy.deepcopy(native))
            if method == 'buddy-inventory.discover' and sold:
                reply['nearby'][0]['interactable'] = False
                inv = reply['state']
                if native is not None:
                    inv.update(active=native['status'] == 'REQUESTED', operation=copy.deepcopy(native))
                if unchanged:
                    reply['nearby'][0]['interactable'] = True
                    inv['inventoryBags'][0]['slots'] = [dict(itemGuid='1')] * 16
                    inv['items'] = [dict(item=junk, metadataKnown=True, safeJunkSaleEligible=True, unitSellPriceCopper=1)]
                    return reply
                inv['inventoryBags'][0]['slots'] = [dict(itemGuid='1')] * 10 + [{}] * 6
                inv['items'] = [dict(item=dict(junk, itemGuid='401', slot=4), metadataKnown=True,
                                     safeJunkSaleEligible=True, unitSellPriceCopper=1)]
            return reply

        self.rpc.call = rpc
        runner = self.runner(store)
        runner.data['memory'] = dict(bagsTold=dict(pressure=True, sales=1, at=time.time()))
        self.until(runner, lambda: sold, limit=40)
        return runner, vendor, sold

    def test_member_defers_unavailable_vendor_even_with_same_sale_count(self):
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner, vendor, sold = self.interrupted_vendor(store)
            self.until(runner, lambda: runner.data['phase'] == 'quest_child_deferred')
            memory = runner.data['memory']
            self.assertEqual(memory['vendorVisits'][vendor]['reason'], 'vendor_not_interactable')
            self.assertEqual((memory['bagState']['pressure'], memory['bagState']['sales']), (False, 1))
            self.until(runner, lambda: any(m.startswith('BAGS') for m in self.rpc.sent_messages))
            self.assertIn('BAGS|6|1|DEFER|' + vendor, self.rpc.sent_messages)
            self.until(runner, lambda: not runner.data['memory']['bagsTold']['pressure'])
            clock.return_value += 65
            for _ in range(12): runner.tick()
            self.assertEqual(len(sold), 1)
            self.assertEqual([m for m in self.rpc.sent_messages if m.startswith('BAGS')], ['BAGS|6|1|DEFER|' + vendor])

    def test_unconfirmed_vendor_sale_never_signals_a_deferral(self):
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner, vendor, sold = self.interrupted_vendor(store, lose_reply=True)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual([p['method'] for p in pending], ['buddy-inventory.sell'])
            clock.return_value += 700
            runner = self.runner(store)
            for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(len(sold), 1)
            self.assertNotIn(vendor, runner.data['memory'].get('vendorVisits', {}))
            self.assertFalse(any(m.startswith('BAGS') for m in self.rpc.sent_messages))

    def test_native_sale_in_progress_or_unknown_does_not_release_the_party(self):
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            native = {}
            runner, vendor, sold = self.interrupted_vendor(store, native=native)
            self.until(runner, lambda: runner.data['phase'] == 'quest_child_deferred')
            self.assertFalse(runner.data['pending'])  # The RPC replied. The operation has not settled.
            self.assertNotIn(vendor, runner.data['memory'].get('vendorVisits', {}))
            runner = self.runner(store)
            for change in (dict(status='OUTCOME_UNCONFIRMED', leaseReleased=True),
                           dict(status='CONFIRMED', requestId='foreign'), dict(requestId=sold[0]['requestId'], leaseReleased=False)):
                native.update(change)
                clock.return_value += 70
                for _ in range(10): runner.tick()
                self.assertEqual(len(sold), 1)
                self.assertEqual(runner.data['memory']['vendorSale']['requestId'], sold[0]['requestId'])
                self.assertFalse(any(m.startswith('BAGS') for m in self.rpc.sent_messages))
            native.update(leaseReleased=True, inventoryConfirmed=True, copperConfirmed=True)
            clock.return_value += 70
            self.until(runner, lambda: 'vendorSale' not in runner.data['memory'])
            self.assertEqual(len(sold), 1)

    def test_delayed_vendor_rejection_cools_the_same_vendor_before_ranking(self):
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            native = {}
            runner, vendor, sold = self.interrupted_vendor(store, native=native, unchanged=True)
            self.until(runner, lambda: runner.data['phase'] == 'quest_child_deferred')
            self.assertIn('vendorSale', runner.data['memory'])
            native.update(status='SERVER_REJECTED', leaseReleased=True)
            clock.return_value += 70
            for _ in range(20): runner.tick()
            self.assertEqual(len(sold), 1)
            self.assertNotIn('vendorSale', runner.data['memory'])
            self.assertEqual(runner.data['memory']['vendorVisits'][vendor]['status'], 'blocked')
            self.assertIn('BAGS|0|1|OTHER|' + vendor, self.rpc.sent_messages)

    def test_member_can_retire_old_pressure_after_missing_the_vendor_cooldown(self):
        # A retained journal has kept sending its unchanged count every minute.
        state = dict(now=1844, memory=dict(bagState=dict(at=1840, free=6, sales=1, pressure=False),
                     bagsTold=dict(pressure=True, sales=1, at=1824),
                     vendorVisits={'5000': dict(at=1000, status='blocked', reason='vendor_not_interactable')}))
        self.assertEqual(self.lua_bags(state).get('body'), 'BAGS|6|1|DEFER|5000')
        state['memory']['bagsTold']['started'] = 1200  # A subsequent new shortage.
        self.assertEqual(self.lua_bags(state), {})

    def test_native_unconfirmed_sale_from_a_legacy_frame_blocks_withdrawal(self):
        with host.Store(self.folder / 'state') as store:
            native = {}
            runner, vendor, sold = self.interrupted_vendor(store, native=native)
            runner.data['memory'].pop('vendorSale')  # Older bundles persisted only the task frame.
            runner.persist()
            runner = self.runner(store)
            native.update(status='OUTCOME_UNCONFIRMED', leaseReleased=True)
            for _ in range(16): runner.tick()
            self.assertEqual(len(sold), 1)
            self.assertEqual(runner.data['memory']['vendorSale']['requestId'], sold[0]['requestId'])
            self.assertNotIn(vendor, runner.data['memory'].get('vendorVisits', {}))
            self.assertFalse(any(m.startswith('BAGS') for m in self.rpc.sent_messages))

    def test_leader_leaves_after_a_bounded_vendor_deferral_without_restarting(self):
        self.vendor_goal(free=5, junk=False)
        self.rpc.extra_members = ['89', '90', '91']
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['BAGS', '0', '2'])]
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()) as clock:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'waiting_for_party_vendor_sales', limit=50)
            clock.return_value += 44
            self.rpc.party_messages = [dict(senderGuid='88', sequence='2', ageMs=50,
                                            fields=['BAGS', '6', '1', 'DEFER', '17379390965227856435'])]
            runner.tick()
            self.assertIn(runner.data['phase'], ('waited_at_vendor', 'waiting_for_party_vendor_sales'))
            clock.return_value += 14
            self.rpc.party_messages[0]['sequence'] = '3'
            runner.tick()
            self.assertEqual(self.rpc.events, [])
            clock.return_value += 1
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)
            self.assertEqual(self.rpc.events[0]['value']['task'], 'lead_objective')
            clock.return_value += 65
            self.rpc.party_messages[0]['sequence'] = '4'
            for _ in range(5): runner.tick()
            self.assertEqual(len(self.rpc.events), 1)
            self.assertEqual(self.rpc.pose['x'], 100)

    def test_a_blocked_seller_does_not_end_another_members_work(self):
        state = dict(now=1020, observations=dict(actions=dict(position=dict(known=True, mapKnown=True, mapId=0, x=5)),
                     party=dict(group=dict(inGroup=True, members=[dict(guid='88'), dict(guid='89')]))),
                     memory=dict(vendors={'5000': dict(guid='5000', mapId=0, x=5)},
                                 vendorTrip=dict(started=910, arrived=990, vendor='5000', deferredAt=1000),
                                 partyHeard={'88:bags': dict(sender='88', at=1019, fields=['BAGS', '6', '1', 'DEFER', '5000']),
                                             '89:bags': dict(sender='89', at=1019, fields=['BAGS', '5', '2'])}))
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))
        state['memory']['partyHeard']['89:bags']['fields'] = ['BAGS', '7', '0']
        self.assertEqual(self.lua_call('party_vendor_trip', state), {})
        state['memory'].pop('vendorTrip')
        state['memory']['partyHeard']['88:bags']['fields'] = ['BAGS', '0', '1', 'OTHER', '5000']
        self.assertEqual(self.lua_call('party_vendor_trip', state), {})
        state['memory']['vendors'] = {'6000': dict(guid='6000', mapId=0, x=5)}
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))

    def test_urgent_member_and_leader_skip_only_the_cooling_vendor(self):
        state = dict(now=1500, memory=dict(bagState=dict(free=0, sales=1, pressure=True),
                     bagsTold=dict(pressure=True, sales=1, at=1490),
                     vendorVisits={'5000': dict(at=1000, status='blocked', reason='vendor_not_interactable')},
                     vendors={'5000': dict(guid='5000', mapId=0, x=5)}),
                     observations=dict(actions=dict(position=dict(known=True, mapKnown=True, mapId=0, x=5))))
        self.assertEqual(self.lua_bags(state).get('body'), 'BAGS|0|1|OTHER|5000')
        self.assertEqual(self.lua_call('party_vendor_trip', state), {})
        state['memory']['bagsTold'].update(at=1598, deferred='|OTHER|5000')
        state['now'] = 1600
        self.assertEqual(self.lua_bags(state)['body'], 'BAGS|0|1')
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=True))

    def test_multiple_blocked_vendors_cannot_send_the_party_back_and_forth(self):
        member = dict(now=1050, memory=dict(bagState=dict(free=0, sales=2, pressure=True),
                      bagsTold=dict(pressure=True, sales=2, at=1025, deferred='|OTHER|5000', started=960),
                      vendorVisits={'5000': dict(at=1000, status='blocked'), '6000': dict(at=1040, status='blocked')}))
        report = self.lua_bags(member)['body']
        leader = dict(now=1052, observations=dict(actions=dict(position=dict(known=True, mapKnown=True, mapId=0, x=5)),
                      party=dict(group=dict(inGroup=True, members=[dict(guid='88')]))),
                      memory=dict(partyHeard={'88:bags': dict(sender='88', at=1051, fields=report.split('|'))}))
        for guid in ('5000', '6000', '7000'):
            leader['memory']['vendors'] = {guid: dict(guid=guid, mapId=0, x=105)}
            self.assertEqual('travel' in self.lua_call('party_vendor_trip', leader), guid == '7000')
        member['memory']['vendorVisits'] = {str(2**64-i): dict(at=1000+i, status='blocked') for i in range(1, 12)}
        self.assertLessEqual(len(self.lua_bags(member)['body']), 200)

    def test_arrived_vendor_keeps_active_seller_by_a_closer_blocked_vendor(self):
        near, here = '17379390965227856435', '17379390965227856436'
        report = dict(sender='88', at=1519, fields=['BAGS', '0', '1', 'OTHER', near])
        state = dict(now=1520, observations=dict(actions=dict(position=dict(known=True, mapKnown=True, mapId=0, x=5)),
                     party=dict(group=dict(inGroup=True, members=[dict(guid='88')]))),
                     memory=dict(vendors={near: dict(guid=near, mapId=0, x=5), here: dict(guid=here, mapId=0, x=9)},
                                 partyHeard={'88:bags': report},
                                 vendorTrip=dict(vendor=here, started=1460, arrived=1490, deferredAt=1500)))
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))
        state['now'], report['at'] = 1730, 1729
        self.assertEqual(self.lua_call('party_vendor_trip', state), {})  # The original arrival deadline still wins.

    def test_new_vendor_trip_chooses_nearest_available_for_remaining_work(self):
        here, other, far = (str(17379390965227856435 + i) for i in range(3))
        state = dict(now=1052, observations=dict(actions=dict(position=dict(known=True, mapKnown=True, mapId=0, x=5)),
                     party=dict(group=dict(inGroup=True, members=[dict(guid='88'), dict(guid='89')]))),
                     memory=dict(vendors={key: dict(guid=key, mapId=0, x=x, y=0, z=5)
                                          for key, x in ((here, 5), (other, 117), (far, 180))},
                                 partyHeard={'88:bags': dict(sender='88', at=1051, fields=['BAGS', '0', '1', 'OTHER', here])}))
        memory = state['memory']
        self.assertEqual(self.lua_call('party_vendor_trip', state).get('travel', {}).get('x'), 117)
        memory['partyHeard']['89:bags'] = dict(sender='89', at=1051, fields=['BAGS', '0', '1'])
        self.assertEqual(self.lua_call('party_vendor_trip', state), dict(wait=True, sellOwn=False))
        memory['partyHeard'].clear()
        memory.update(bagState=dict(pressure=True, sales=1), vendorVisits={here: dict(status='blocked', at=1010)})
        self.assertEqual(self.lua_call('party_vendor_trip', state).get('travel', {}).get('x'), 117)
        memory['vendorVisits'][other] = dict(status='blocked', at=1011)
        self.assertEqual(self.lua_call('party_vendor_trip', state).get('travel', {}).get('x'), 180)

    def test_two_empty_leader_scans_yield_until_fresh_bag_work(self):
        self.vendor_goal(free=0)
        with host.Store(self.folder / 'state') as store, mock.patch.object(time, 'time', return_value=time.time()):
            runner = self.runner(store)
            runner.data['memory'] = dict(stack=[dict(kind='journal_sync', stage='start', data={})],
                poi={'7': dict(state='located', sessionId=self.rpc.sid, at=time.time(),
                               objective=dict(mapId=0, x=100, y=0, z=5, radiusYards=20))},
                vendors={'5000': dict(guid='5000', mapId=0, x=10, y=0, z=5, at=time.time())},
                vendorTrip=dict(vendor='5000', arrived=time.time()-20, started=time.time()-40, ownScans=2),
                bagState=dict(free=0, sales=1, pressure=True), bagFacts=dict(inventoryRevision='7'),
                vendorsScannedAt=time.time())
            self.until(runner, lambda: self.rpc.events, limit=24)
            self.assertEqual(self.rpc.events[0]['value']['task'], 'lead_objective')
            runner.data['memory']['bagFacts']['inventoryRevision'] = '8'
            self.until(runner, lambda: len(self.rpc.events) == 2)
            self.assertEqual(self.rpc.events[1]['value']['task'], 'cancel_task')

    def lua_bags(self, state): return self.lua_call('bags_message', state)

    def lua_call(self, name, state):
        source = ('local M=(function()\n' + bundle.compose() + '\nend)()\n'
                  'return {decide=function(input) return M.questing.' + name + '(input) or {} end}\n')
        return host.Bridge(BINARY, ROOT / 'modules', source_bytes=4 * 1024 * 1024, execution_ms=3000).evaluate(source, state)

    def test_auto_leader_with_no_member_short_of_room_keeps_questing(self):
        self.vendor_goal(free=8)
        self.rpc.party_messages = [dict(senderGuid='88', sequence='1', ageMs=1000, fields=['BAGS', '8', '0'])]
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events, limit=40)

    def test_runtime_refuses_foreign_identity_or_non_command_events(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for params in (dict(kind='command', value={}, sessionId='other'), dict(kind='move', value={}), dict(kind='command', value=[])):
                with self.assertRaises(host.Error): runner.session_params('session.send_event', params)
            with self.assertRaises(host.Error): runner.session_params('session.policy_state', dict(characterGuid='1'))


if __name__ == '__main__':
    unittest.main()
