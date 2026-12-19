"""Priority quest selection using the real questing bridge with inert observations."""
import copy
import unittest

import test_questing_policy as fixture


@unittest.skipUnless(fixture.BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class FocusTests(unittest.TestCase):
    runner = fixture.QuestingTests.runner
    until = fixture.QuestingTests.until
    count_calls = fixture.QuestingTests.count_calls

    def setUp(self):
        fixture.QuestingTests.setUp(self)
        fixture.QuestingTests.auto_goal(self)
        self.source.write_text(fixture.bundle.compose(priority_quest=701))
        self.goal['params'].update(rendezvous=dict(known=True, x=100, y=0, z=5, mapId=0))
        rpc = self.rpc
        rpc.leader = '88'
        rpc.quest['questLog'][:2] = [dict(questId=i, complete=True) for i in (701, 703)]
        rpc.giver_x = 16
        rpc.poi_blocks = [dict(id=1, objectiveIndex=-1, mapId=0, points=[dict(x=16, y=0)])]
        rpc.offer_quests = [dict(questId=702, available=True), dict(questId=703, icon=4),
                            dict(questId=701, icon=4)]
        original = rpc.call

        def observe(method, params, timeout=5):
            reply = original(method, params, timeout)
            if method == 'buddy-world.snapshot':
                reply['owner'] = dict(guid='88', present=True, positionKnown=True, x=16, y=0, z=5)
            if method == 'buddy-quests.state' and reply.get('nearby'):
                other = copy.deepcopy(reply['nearby'][0])
                other['creature'].update(guid='987654', entry=1235, x=10)
                other.update(distance=abs(10-rpc.pose['x']), canInteract=abs(10-rpc.pose['x'])<=4)
                reply['nearby'].insert(0, other)
            return reply
        rpc.call = observe

    def test_follower_selects_own_marker_and_retains_unknown_claim(self):
        self.rpc.fail_claim = True
        with fixture.host.Store(self.folder/'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'), limit=32)
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(len(pending), 1)
            self.assertEqual(self.rpc.active_quest, 701)
            self.assertEqual(self.rpc.pose['x'], 16)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 1)
            self.assertFalse(runner.data['memory'].get('autoTodo'))
        with fixture.host.Store(self.folder/'state') as store:
            runner = self.runner(store)
            for _ in range(3):
                runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)
            self.assertEqual(self.count_calls('buddy-quests.accept'), 0)

    def test_revisit_after_refused_walk_uses_new_offer(self):
        with fixture.host.Store(self.folder/'state') as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['memory'].get('autoTodo'), limit=32)
            memory = runner.data['memory']
            row = memory.pop('autoTodo')[0]
            memory['deferredQuests'] = {'hand_in:701':dict(taskKind='hand_in', data=row['data'],
                reason='travel_route_plan_binding_invalid', retryAfter=runner.data['updatedAt'], attempts=1)}
            self.until(runner, lambda: self.count_calls('buddy-quests.claim_reward'), limit=32)
            self.assertEqual(self.count_calls('buddy-quests.offer'), 2)
            self.assertEqual(self.count_calls('buddy-quests.claim_reward'), 1)

    def test_missing_priority_skips_queue_pickups_and_camp(self):
        self.rpc.quest['questLog'][0] = {}
        self.goal['params'].update(targetQuestIds=[702], pickups=[dict(questId=702, npcEntry=1234)],
                                   handIns=[dict(questId=703, npcEntry=1234)])
        self.rpc.discover()
        with fixture.host.Store(self.folder/'state') as store:
            runner = self.runner(store)
            runner.data['memory']['autoTodo'] = [
                dict(kind='hand_in', data=dict(questId=703, npcEntry=1234)),
                dict(kind='followup', data=dict(questId=702, npcEntry=1234))]
            for _ in range(10):
                runner.tick()
            for method in ('buddy-quests.offer', 'buddy-quests.turn_in', 'buddy-quests.accept',
                           'buddy-actions.plan_route_leg'):
                self.assertEqual(self.count_calls(method), 0, method)
