"""Questing objective hunting on the actual Go Lua bridge with a fake public-client endpoint."""
import copy
import importlib.machinery
import importlib.util
from pathlib import Path
import tempfile
import time
import unittest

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
        self.leader, self.party_messages, self.sent_messages = None, [], []

    def call(self, method, params, timeout=5):
        if method == 'buddy-quests.journal':
            self.calls.append((method, copy.deepcopy(params)))
            targets = getattr(self, 'journal_targets', None) or [dict(kind='CREATURE', targetId=6, requiredCount=10),
                                                                 dict(kind='ITEM', targetId=50432, requiredCount=8)]
            return dict(sessionId=self.sid, questLogRevision=self.quest['questLogRevision'], entries=[dict(questId=7, templateKnown=True,
                targets=copy.deepcopy(targets))])
        if method == 'buddy-party.state':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(sessionId=self.sid, group=dict(known=True, inGroup=True, groupGuid='900', leaderGuid=self.leader or self.guid,
                members=[dict(guid=self.guid, self=True, online=True), dict(guid='88', online=True)]))
        if method == 'buddy-world.snapshot':
            value = super().call(method, params, timeout)
            # The follower stays behind: visible only until the leader leaves x < 50.
            value['nearbyPlayers'] = [dict(guid='88', present=True)] if self.pose['x'] < self.visible_below else []
            value['nearbyCreatures'] = copy.deepcopy(getattr(self, 'nearby_creatures', []))
            value['lootableCorpses'] = copy.deepcopy(getattr(self, 'lootable_corpses', []))
            return value
        if method == 'buddy-actions.encounter_observation':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(sessionId=self.sid, selfGuid=self.guid, visitId='5', mapId=0,
                        party=dict(messages=copy.deepcopy(self.party_messages)), targets=copy.deepcopy(getattr(self, 'targets', {})))
        if method == 'buddy-actions.send_party_message':
            self.calls.append((method, copy.deepcopy(params)))
            assert (params['visitId'], params['expectedGroupGuid']) == ('5', '900') and len(params['body']) <= 200
            self.sent_messages.append(params['body'])
            return dict(sessionId=self.sid, selfGuid=self.guid, visitId='5', transportWritten=True, phase='party_message_written')
        if method == 'buddy-loot.state':
            self.calls.append((method, copy.deepcopy(params)))
            return copy.deepcopy(getattr(self, 'loot_state',
                dict(phase='idle', lastCorpseGuid='0', recentItems=[], lastGather={})))
        if method == 'session.policy_state':
            self.calls.append((method, copy.deepcopy(params)))
            assert params == dict(sessionId=self.sid, characterGuid=self.guid)
            lead = self.events[-1]['value'] if self.events else {}
            report = dict(id=lead.get('id'), phase=self.lead_phase)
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
        if method == 'buddy-actions.ground_layers':
            self.calls.append((method, copy.deepcopy(params)))
            return dict(sessionId=self.sid, selfGuid=self.guid, mapId=params.get('mapId', 0),
                        columns=[dict(point=p, heights=[2.0, 5.0, 40.0]) for p in params['points']])
        if method == 'buddy-actions.flightpath_reference':
            self.calls.append((method, copy.deepcopy(params)))
            node = getattr(self, 'town_nodes', {}).get(params['nodeId'])
            return dict(referenceOnly=True, nodeFound=bool(node), node=copy.deepcopy(node or {}))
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

    def test_auto_leader_takes_a_complete_quest_to_its_turn_in_area(self):
        self.auto_goal()
        self.rpc.quest['questLog'][0] = dict(questId=7, complete=True)
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: (self.rpc.pose['x'], self.rpc.pose['y']) == (-60, 0), limit=40)
            self.assertEqual(self.rpc.events, [])  # No objective lead for a complete quest.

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
            self.rpc.party_messages = []  # Lapsed.
            self.until(runner, lambda: len(self.rpc.events) >= 2, limit=20)
            self.assertEqual(self.rpc.events[1]['value'], dict(task='cancel_task', id=first))
            self.rpc.party_messages = [need]  # Said again.
            self.until(runner, lambda: len(self.rpc.events) >= 3, limit=20)
            again = self.rpc.events[2]['value']
            self.assertEqual((again['task'], again['entries']), ('lead_objective', [299]))
            self.assertNotEqual(again['id'], first)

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

    def test_live_lead_waiting_outside_its_area_walks_in_and_keeps_the_lead(self):
        # Live, a lead reported leader_outside_authorized_objective_area and
        # the runner waited instead of walking the last few yards in.
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.events)
            self.rpc.lead_phase = 'waiting_for_objective_area'
            self.rpc.pose.update(x=160, revision=str(int(self.rpc.pose['revision']) + 1))
            self.until(runner, lambda: self.rpc.pose['x'] == 100, limit=20, pause=0.1)
            self.assertEqual(len(self.rpc.events), 1)  # Same lead: not canceled or reissued.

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

    def test_runtime_refuses_foreign_identity_or_non_command_events(self):
        with host.Store(self.folder / 'state') as store:
            runner = self.runner(store)
            for params in (dict(kind='command', value={}, sessionId='other'), dict(kind='move', value={}), dict(kind='command', value=[])):
                with self.assertRaises(host.Error): runner.session_params('session.send_event', params)
            with self.assertRaises(host.Error): runner.session_params('session.policy_state', dict(characterGuid='1'))


if __name__ == '__main__':
    unittest.main()
