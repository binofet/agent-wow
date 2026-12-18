"""Actual Go Lua/descriptor bridge plus a private fake public-client endpoint."""
import copy
import hashlib
import importlib.machinery
import importlib.util
import math
import os
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent
loader = importlib.machinery.SourceFileLoader('expedition_host_tested', str(ROOT / 'dev/task-runtime'))
spec = importlib.util.spec_from_loader(loader.name, loader)
host = importlib.util.module_from_spec(spec); loader.exec_module(host)
BINARY = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')


class Endpoint:
    url = 'http://127.0.0.1:8090/rpc'
    def __init__(self):
        self.calls, self.lease = [], ''
        self.guid, self.sid = '87', 'aw-offline-test'
        self.npc = str((0xf130 << 48) | (1234 << 24) | 99)
        self.pose = dict(known=True, mapKnown=True, mapId=0, x=10, y=0, z=5, revision='5', estimated=True)
        self.quest = dict(sessionId=self.sid, questLogKnown=True, questLogRevision='1', questLog=[dict(questId=701, complete=True)] + [{} for _ in range(24)])
        self.choices, self.nav_reason, self.fail_claim, self.foreign_receipt = [], 'exploration_within_distance', False, False
        self.accept_requested = False
        self.active_quest = 701
        self.active_baseline = '1'
        self.choices_by_quest = {}
        self.no_reward_offer = set()
        self.giver_x,self.plan_endpoints,self.plan_error=10,[],''
        # Server rewarded set (m_RewardedQuests) and whether this client has its full list.
        self.rewarded,self.completed_known,self.query_reply=set(),False,'respond'

    def actions(self):
        return dict(sessionId=self.sid, selfGuid=self.guid, position=copy.deepcopy(self.pose),
                    interactionOwner=self.lease and 'exploration' or '', interactionLeaseRemainingMs=30000 if self.lease else 0)

    def discover(self):
        self.quest['nearby'] = [dict(creature=dict(guid=self.npc, entry=1234, present=True, aliveKnown=True, alive=True,
            mapKnown=True, mapId=0, positionKnown=True, x=self.giver_x, y=0, z=5, positionRevision='6', unitFlagsKnown=True, npcFlags=2),
            distanceKnown=True, distance=abs(self.pose['x'] - self.giver_x), canInteract=abs(self.pose['x'] - self.giver_x) <= 4)]

    def call(self, method, params, timeout=5):
        self.calls.append((method, copy.deepcopy(params)))
        if method == 'buddy-actions.status': return self.actions()
        if method == 'buddy-world.snapshot':
            return {'self': dict(guid=self.guid, present=True, aliveKnown=True, alive=True, mapKnown=True, mapId=0,
                unitFlagsKnown=True, movementFlagsKnown=True, healthKnown=True, health=100, maxHealth=100,
                positionKnown=True, x=-9000, y=90, z=60, classId=2)}
        if method == 'buddy-quests.state': return copy.deepcopy(self.quest)
        if method == 'buddy-quests.discover': self.discover(); return copy.deepcopy(self.quest)
        if method == 'buddy-quests.completed_quests':
            known = sorted(i for i in self.rewarded if self.completed_known)
            return dict(sessionId=self.sid, summary=dict(known=self.completed_known, count=len(known)),
                        questIds=[i for i in known if i in params.get('questIds', [])])
        if method == 'buddy-quests.query_completed_quests':
            assert params['sessionId'] == self.sid and params['requestId']
            if self.query_reply == 'error': raise host.Error('rpc_result_unconfirmed')
            self.completed_known = self.completed_known or self.query_reply == 'respond'
            return dict(transportWritten=True, serverResponseReceived=self.completed_known,
                        receipt=dict(requestId=params['requestId'], transportWritten=True, responseReceived=self.completed_known))
        if method == 'buddy-actions.plan_route_leg':
            assert not self.lease and params['sessionId']==self.sid and params['selfGuid']==self.guid
            assert params['expectedPositionRevision']==self.pose['revision']
            if self.plan_error:raise host.Error(self.plan_error)
            endpoint=self.plan_endpoints.pop(0) if self.plan_endpoints else {key:params.get(key,0) for key in ('x','y','z')}
            length=math.sqrt(sum((self.pose.get(key,0)-endpoint.get(key,0))**2 for key in ('x','y','z')))
            # Fake geometry honors the real planner's per-leg bound too.
            if length>180:
                endpoint={key:self.pose.get(key,0)+(endpoint.get(key,0)-self.pose.get(key,0))*180/length for key in ('x','y','z')}
                length=180
            reached=all(abs(endpoint.get(key,0)-params.get(key,0))<.001 for key in ('x','y','z'))
            return dict(sessionId=self.sid,selfGuid=self.guid,start=copy.deepcopy(self.pose),
                endpoint=dict(known=True,mapKnown=True,**endpoint),pathLength=length,pointCount=math.ceil(length/2)+1,
                goalReached=reached,serverPositionRevision='9')
        if method == 'buddy-actions.acquire_interaction':
            assert not self.lease and params == {'owner': 'exploration', 'leaseMs': 30000}
            self.lease = 'actual-private-token-'+str(sum(name==method for name,_ in self.calls)); return dict(token=self.lease, state=self.actions())
        if method == 'buddy-actions.travel_to':
            assert params['token'] == self.lease
            if self.nav_reason == 'exploration_within_distance':
                self.pose.update(x=params.get('x', 0), y=params.get('y', 0), z=params.get('z', 0), revision=str(int(self.pose['revision']) + 1))
            value = self.actions(); value['reason'] = self.nav_reason
            return value
        if method == 'buddy-actions.release_interaction':
            assert params == {'owner': 'exploration', 'token': self.lease}
            self.lease = ''; return self.actions()
        if method == 'buddy-quests.turn_in':
            assert params['npcGuid'] == self.npc and params['questId'] in (701,703) and params['questLogRevision'] == self.quest['questLogRevision']
            self.active_quest = params['questId']
            self.active_baseline = self.quest['questLogRevision']
            self.quest['turnInOffer'] = {} if self.active_quest in self.no_reward_offer else dict(revision='3', questId=self.active_quest, npcGuid=self.npc, source='reward_offer',
                canComplete=True, expiresInMs='10000', choices=self.choices_by_quest.get(self.active_quest,self.choices))
        elif method == 'buddy-quests.claim_reward':
            assert params['npcGuid'] == self.npc and params['questId'] == self.active_quest and params['offerRevision'] == '3'
            self.quest['turnInOffer']['rewardRequested'] = True
            if self.fail_claim: raise host.Error('rpc_result_unconfirmed')
        elif method == 'buddy-quests.offer':
            self.quest['offer'] = dict(revision='8', npcGuid=self.npc, expiresInMs='10000',
                                       quests=copy.deepcopy(getattr(self, 'offer_quests', None) or [dict(questId=702, available=True)]))
        elif method == 'buddy-quests.accept':
            assert params['npcGuid'] == self.npc and params['questId'] == 702 and params['offerRevision'] == '8'
            self.accept_requested = True; self.quest['offer']['quests'][0]['acceptRequested'] = True
        else: raise AssertionError(method)
        return dict(transportWritten=True, serverResponseReceived=True, state=copy.deepcopy(self.quest))

    def confirm_reward(self):
        self.quest['questLog'] = [row if row.get('questId')!=self.active_quest else {} for row in self.quest['questLog']]
        self.quest['questLogRevision'] = str(int(self.quest['questLogRevision'])+1)
        self.quest['lastReward'] = dict(questId=self.active_quest, npcGuid=self.npc, offerRevision='3', status='REWARD_CONFIRMED',
            baselineLogRevision=self.active_baseline, confirmedLogRevision=self.quest['questLogRevision'], serverRewardObserved=True, logRemovalConfirmed=True)

    def confirm_acceptance(self):
        self.quest['questLog'][0] = dict(questId=702)
        self.quest['questLogRevision'] = '3'
        self.quest['lastAcceptance'] = dict(questId=702, npcGuid=self.npc, offerRevision='8', status='CONFIRMED_IN_LOG',
            baselineLogRevision='2', confirmedLogRevision='3')


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class ExpeditionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name).resolve() / 'state'
        self.rpc = Endpoint(); self.rpc.discover()
        self.bridge = host.Bridge(BINARY, ROOT / 'modules')
        self.source = ROOT / 'behaviors/expedition.lua'
        self.goal = dict(id='generic-expedition', kind='journal_sync', params=dict(targetQuestIds=[702],
            initialHandInQuestIds=[701], handIns=[dict(questId=701, npcEntry=1234, mapId=0, x=10, y=0, z=5, followupQuestId=702)],
            rendezvous={'known': False}), allow=['buddy-actions.status', 'buddy-world.snapshot', 'buddy-quests.state',
            'buddy-quests.discover', 'buddy-quests.turn_in', 'buddy-quests.claim_reward', 'buddy-quests.offer', 'buddy-quests.accept',
            'buddy-actions.acquire_interaction', 'buddy-actions.travel_to', 'buddy-actions.release_interaction'],
            observations=dict(world=dict(method='buddy-world.snapshot', params={}, select=['self']),
                actions=dict(method='buddy-actions.status', params={}, select=['sessionId', 'selfGuid', 'position',
                    'interactionOwner', 'interactionLeaseRemainingMs', 'moving', 'traveling', 'motionUnconfirmed']),
                quests=dict(method='buddy-quests.state', params={}, select=['sessionId', 'questLogKnown', 'questLogRevision',
                    'questLog', 'nearby', 'turnInOffer', 'lastReward', 'offer', 'lastAcceptance', 'actionInFlight'])))
        self.goal['allow'].append('buddy-actions.plan_route_leg')

    def runner(self, store):
        reward_policy = None
        if self.source != ROOT / 'behaviors/expedition.lua':
            reward_policy = ROOT / 'behaviors/quest-rewards.lua'
        return host.Runner(store, self.bridge, self.rpc, 87, self.rpc.sid, self.goal, self.source,
                           ROOT / 'behaviors/task-stack.lua', rpc_timeout=35,
                           reward_policy=reward_policy)

    def count(self, method): return sum(name == method for name, _ in self.rpc.calls)

    def until(self, runner, predicate, limit=12):
        for _ in range(limit):
            runner.tick()
            if predicate(): return
        self.fail(str(host.status(runner.data)))

    def configured_pickup_goal(self):
        self.rpc.quest['questLog']=[{} for _ in range(25)];self.rpc.quest['questLogRevision']='2'
        self.goal['params'].update(handIns=[],initialHandInQuestIds=[],targetQuestIds=[702],
            pickups=[dict(questId=702,npcEntry=1234,mapId=0,x=10,y=0,z=5)])

    def test_refused_or_unknown_movement_hold_is_retired_and_the_task_continues(self):
        self.member_hold_goal(refuse=1)
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.rpc.accept_requested,limit=50)
            self.assertGreaterEqual([m for m,_ in self.rpc.calls].count('buddy-actions.acquire_movement'),2)  # Retried later.
            self.assertNotEqual(runner.data['phase'],'blocked_on_ambiguous_call')

    def member_hold_goal(self,refuse=0):
        self.configured_pickup_goal()
        self.rpc.giver_x=200;self.rpc.discover();self.goal['params']['pickups'][0]['x']=200
        return self.movement_hold(refuse)

    def movement_hold(self,refuse=0):
        self.goal['params']['holdMovementWhileBusy']=True
        self.goal['allow']+=['buddy-actions.acquire_movement','buddy-actions.release_movement']
        self.goal['observations']['actions']['select'].append('movementOwner')
        rpc,hold,base_actions,base_call=self.rpc,{'refuse':refuse},self.rpc.actions,self.rpc.call
        def actions():
            value=base_actions()
            if hold.get('token'): value['movementOwner']=dict(active=True,owner=hold['owner'],remainingMs=30000,revision=str(hold['rev']))
            else: value['movementOwner']=dict(revision=str(hold.get('rev',0)))
            return value
        def call(method,params,timeout=5):
            if method=='buddy-actions.acquire_movement':
                rpc.calls.append((method,copy.deepcopy(params)))
                if hold['refuse']>0:
                    hold['refuse']-=1;raise host.Error('rpc_rejected(-32000): bounded body input still owns movement')
                assert params['owner']=='expedition_member_work' and params['leaseMs']==30000
                if not hold.get('token'): hold.update(token='t1',owner=params['owner'],rev=hold.get('rev',0)+1)
                return dict(token=hold['token'],state=actions())
            if method=='buddy-actions.release_movement':
                rpc.calls.append((method,copy.deepcopy(params)))
                assert params['token']==hold.get('token');hold.update(token=None,rev=hold['rev']+1)
                return actions()
            return base_call(method,params,timeout)
        rpc.actions,rpc.call=actions,call
        return hold

    def test_member_holds_movement_while_its_own_task_runs_and_releases_when_done(self):
        # Known problem K16: native follow formation dragged a member off its own route.
        hold=self.member_hold_goal()
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.rpc.accept_requested,limit=40)
            names=[m for m,_ in self.rpc.calls]
            self.assertLess(names.index('buddy-actions.acquire_movement'),names.index('buddy-actions.plan_route_leg'))
            self.rpc.confirm_acceptance()
            # Idle again (waiting for its rendezvous): the hold is given back, not left to expire.
            self.until(runner,lambda:'buddy-actions.release_movement' in [m for m,_ in self.rpc.calls],limit=20)
            self.assertIsNone(hold.get('token'))
            self.assertEqual([m for m,_ in self.rpc.calls].count('buddy-actions.acquire_movement'),1)  # Held, not re-taken each tick.

    def completed_goal(self):
        # Known problem K6: a fresh runner whose target 702 was already handed
        # in. The giver (far away) no longer offers it.
        self.configured_pickup_goal()
        self.rpc.giver_x=200;self.rpc.discover();self.rpc.offer_quests=[dict(questId=999,available=True)]
        self.goal['params']['pickups'][0]['x']=200
        self.goal['params'].update(queryCompletedQuests=True,rendezvous=dict(known=True,mapId=0,x=10,y=0,z=5))
        self.goal['allow']+=['buddy-quests.completed_quests','buddy-quests.query_completed_quests']
        self.goal['observations']['completed']=dict(method='buddy-quests.completed_quests',params={'questIds':[702]},
            select=['sessionId','summary','questIds'])
        self.rpc.rewarded={702}

    def assert_no_giver_trip(self, runner):
        for method in ('buddy-actions.plan_route_leg','buddy-actions.acquire_interaction','buddy-actions.travel_to',
                       'buddy-quests.offer','buddy-quests.accept'):
            self.assertEqual(self.count(method),0,method)
        self.assertNotIn('pickup:702',runner.data['memory'].get('deferredQuests') or {})

    def test_fresh_runner_treats_server_rewarded_target_as_done(self):
        self.completed_goal()
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:runner.data['phase']=='journal_ids_present_rendezvous_arrived')
            for _ in range(3): runner.tick()
            self.assert_no_giver_trip(runner)
            self.assertEqual(self.count('buddy-quests.query_completed_quests'),1)
            sync=runner.data['memory']['journalSync']
            self.assertEqual(sync['rewardedQuestIds'],[702]);self.assertFalse(sync['missingQuestIds'])
            self.assertEqual(runner.data['phase'],'journal_ids_present_rendezvous_arrived')
            self.assertNotEqual((runner.data['memory'].get('health') or {}).get('code'),'stalled')

    def test_known_rewarded_set_retires_a_saved_pickup_frame_without_query(self):
        self.completed_goal();self.rpc.completed_known=True
        with host.Store(self.folder) as store:
            runner=self.runner(store);runner.tick()
            # An older runner left a pickup on the stack: it is retired, not traveled.
            runner.data['memory']['stack'].append(dict(kind='pickup',data=dict(questId=702,npcEntry=1234,mapId=0,x=200,y=0,z=5),stage='start'))
            self.until(runner,lambda:runner.data['phase']=='journal_ids_present_rendezvous_arrived')
            self.assert_no_giver_trip(runner)
            self.assertEqual(self.count('buddy-quests.query_completed_quests'),0)

    def test_unanswered_or_failed_completed_query_is_bounded_and_keeps_old_behaviour(self):
        for reply in ('silent','error'):
            with self.subTest(reply=reply):
                self.setUp();self.completed_goal();self.rpc.query_reply=reply
                with host.Store(self.folder) as store:
                    runner=self.runner(store)
                    self.until(runner,lambda:runner.data['phase']=='waiting_for_server_completed_quests')
                    self.assertFalse(runner.data['pending'])
                    self.assert_no_giver_trip(runner)
                    runner.data['memory']['completedQuery']['at']-=20  # The bounded wait has elapsed.
                    self.until(runner,lambda:self.count('buddy-actions.plan_route_leg')>0)
                    self.assertEqual(self.count('buddy-quests.query_completed_quests'),1)

    def test_configured_missing_target_pickup_requires_actual_offer_and_exact_own_log_receipt(self):
        self.configured_pickup_goal()
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.rpc.accept_requested)
            request=next(p for name,p in self.rpc.calls if name=='buddy-quests.accept')
            self.assertEqual(request['questId'],702);self.assertEqual(request['npcGuid'],self.rpc.npc)
            self.assertEqual(request['offerRevision'],'8');self.assertFalse(runner.data['done'])
            runner.tick();self.assertNotIn('702',runner.data['memory'].get('accepted',{}))
            self.rpc.confirm_acceptance();good=copy.deepcopy(self.rpc.quest['lastAcceptance'])
            for key,value in (('npcGuid','999'),('questId',999),('offerRevision','7'),('baselineLogRevision','1')):
                self.rpc.quest['lastAcceptance']=dict(good,**{key:value});runner.tick()
                self.assertNotIn('702',runner.data['memory'].get('accepted',{}))
            self.rpc.quest['lastAcceptance']=good;runner.tick()
            self.assertIn('702',runner.data['memory']['accepted'])
            self.assertTrue(runner.data['memory']['journalSync']['targetIdsPresent'])
            self.assertEqual(runner.data['memory']['journalSync']['unfinishedQuestIds'],[702])
            self.assertFalse(runner.data['memory'].get('completed'));self.assertFalse(runner.data['done'])
            self.assertEqual(self.count('buddy-quests.accept'),1)

    def test_member_mode_acts_only_on_a_discovered_giver_within_range(self):
        # A party member picks up beside whoever leads and never walks off to
        # a distant giver; it learns givers only by read-only discovery.
        self.configured_pickup_goal();self.goal['params']['nearbyGiverYards']=20
        self.rpc.giver_x=200;self.rpc.discover()
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            for _ in range(6): runner.tick()
            for method in ('buddy-actions.acquire_interaction','buddy-actions.travel_to','buddy-actions.plan_route_leg',
                           'buddy-quests.offer','buddy-quests.accept'):
                self.assertEqual(self.count(method),0,method)
            self.assertLessEqual(self.count('buddy-quests.discover'),2)
            self.assertFalse(runner.data['done'])
            self.rpc.giver_x=20;runner.data['memory']['discoveredAt']=0
            self.until(runner,lambda:self.rpc.accept_requested)
            self.assertEqual(next(p for name,p in self.rpc.calls if name=='buddy-quests.accept')['questId'],702)

    def auto_goal(self):
        self.goal['params'] = dict(autoQuests=True, nearbyGiverYards=20, rendezvous={'known': False})
        self.goal['allow'].append('buddy-trade.lookup_items')
        # One quest-list read: 701 is in the own log and ends here (icon 4); 702 is offered (icon 2).
        self.rpc.offer_quests = [dict(questId=701, icon=4, available=False), dict(questId=702, icon=2, available=True)]

    def test_leader_near_distance_is_a_goal_parameter(self):
        self.member_with_leader_at(150)  # 140 yards: beyond the default 45.
        self.goal['params']['leaderNearYards'] = 200
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=20)

    def test_auto_member_reads_givers_only_while_its_leader_is_near(self):
        # Live 14 Dec: members kept re-reading abbey givers 130 yards behind
        # their leader, holding movement instead of following.
        leader = self.member_with_leader_at(300)
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            for _ in range(10): runner.tick()
            self.assertEqual(self.count('buddy-quests.offer'), 0)  # Leader 290 yards off: follow, don't read.
            leader['x'] = 20
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=20)

    def test_auto_member_reads_a_giver_again_only_after_its_log_or_level_changes(self):
        # Live 14 Dec: ten abbey givers each re-read every ten minutes kept the
        # members reading while their leader walked off to an objective.
        self.member_with_leader_at(20)
        self.rpc.offer_quests = [dict(questId=703, icon=0, available=False)]  # Nothing for this body.
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.offer') == 1, limit=20)
            for _ in range(15): runner.tick()
            reads = self.count('buddy-quests.offer')
            real = time.time
            with patch('time.time', lambda: real() + 700):  # Same log, same level, later.
                for _ in range(15): runner.tick()
            self.assertEqual(self.count('buddy-quests.offer'), reads)

    def test_auto_member_reads_a_giver_again_when_a_quest_completes(self):
        # Live 15 Dec: the members read Eagan Peltskinner while quest 33 was
        # unfinished. Looting the last wolf meat completed it without changing
        # the quest-log revision, so nobody read him again and 33 waited three
        # hours while the leader walked the party to him and back.
        self.member_with_leader_at(20)
        self.rpc.offer_quests = [dict(questId=701, icon=4, available=False)]  # Eagan: 701 ends here.
        self.rpc.quest['questLog'][0]['complete'] = False
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.offer') == 1, limit=20)
            for _ in range(10): runner.tick()
            self.assertEqual(self.count('buddy-quests.claim_reward'), 0)
            self.rpc.quest['questLog'][0]['complete'] = True  # Same revision, same level.
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=30)

    def test_a_follower_finds_its_leader_as_its_follow_owner(self):
        # Live 14 Dec: buddy-world reports a follower's leader as world.owner,
        # never in nearbyPlayers; the members read no giver at all.
        leader = self.member_with_leader_at(20)
        leader['as'] = 'owner'
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=20)

    def member_with_leader_at(self, x):
        self.auto_goal()
        self.goal['allow'].append('buddy-party.state')
        self.goal['observations']['party'] = dict(method='buddy-party.state', params={}, select=['sessionId', 'group'])
        self.goal['observations']['world']['select'] = ['self', 'owner', 'nearbyPlayers']
        leader = {'x': x, 'as': 'nearbyPlayers'}
        call = self.rpc.call
        def fake(method, params, timeout=5):
            if method == 'buddy-party.state':
                return dict(sessionId=self.rpc.sid, group=dict(known=True, inGroup=True, groupGuid='900', leaderGuid='88',
                    members=[dict(guid='88', online=True), dict(guid=self.rpc.guid, self=True, online=True)]))
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                row = dict(guid='88', present=leader.get('present', True), positionKnown=True, x=leader['x'], y=0, z=5)
                if leader['as'] == 'owner': value['owner'], value['nearbyPlayers'] = row, []
                else: value['nearbyPlayers'] = [row]
            return value
        self.rpc.call = fake
        return leader

    def browsing_member(self):
        leader = self.member_with_leader_at(12)
        self.goal['params']['leaderNearYards'] = 20
        self.rpc.giver_x = 16
        self.rpc.discover()
        return leader, self.movement_hold()

    def test_browse_blocked_giver_yields_to_another_and_retries_only_with_leader(self):
        leader = self.member_with_leader_at(12)
        self.rpc.offer_quests = [dict(questId=999, available=False)]
        other = str(int(self.rpc.npc) + (1 << 24))
        blocked = True
        original = self.rpc.discover
        def discover():
            original()
            first = self.rpc.quest['nearby'][0]
            first['canInteract'] = not blocked
            second = copy.deepcopy(first)
            second['creature'].update(guid=other, entry=1235, x=11)
            second.update(distance=1, canInteract=True)
            self.rpc.quest['nearby'].append(second)
        self.rpc.discover = discover
        discover()
        call = self.rpc.call
        def fake(method, params, timeout=5):
            value = call(method, params, timeout)
            if method == 'buddy-quests.offer':
                self.rpc.quest['offer']['npcGuid'] = value['state']['offer']['npcGuid'] = params['npcGuid']
            return value
        self.rpc.call = fake
        def queried():
            return [p['npcGuid'] for m, p in self.rpc.calls if m == 'buddy-quests.offer']
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'quest_child_deferred')
            self.assertNotIn(self.rpc.npc, runner.data['memory'].get('browsed', {}))
            blocked = False
            self.until(runner, lambda: other in runner.data['memory'].get('browsed', {}))
            self.assertEqual(queried(), [other])
            leader['present'] = False
            with patch('time.time', return_value=time.time() + 61):
                for _ in range(5): runner.tick()
                self.assertEqual(queried(), [other])
                leader['present'] = True
                self.until(runner, lambda: self.rpc.npc in runner.data['memory'].get('browsed', {}))
                self.assertEqual(queried(), [other, self.rpc.npc])

    def test_browse_refused_discovery_cannot_use_old_interaction_range(self):
        self.auto_goal()
        call = self.rpc.call
        def refused(method, params, timeout=5):
            if method == 'buddy-quests.discover' and not self.count(method):
                self.rpc.calls.append((method, params))
                raise host.RPCRejected(method, self.rpc.url, 'discover', -32000, 'refused',
                    dict(module='buddy-quests', method='discover', grpc_status='FailedPrecondition'))
            return call(method, params, timeout)
        self.rpc.call = refused
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            runner.data['memory']['discoveredAt'] = time.time()  # The next read is the interaction check.
            self.until(runner, lambda: self.count('buddy-quests.discover'))
            for _ in range(3): runner.tick()
            self.assertEqual(self.count('buddy-quests.offer'), 0)
            self.assertFalse(runner.data['memory'].get('browsed'))
            with patch('time.time', return_value=time.time() + 61):
                self.until(runner, lambda: self.count('buddy-quests.offer') == 1)

    def test_browse_unconfirmed_offer_never_consumes_stale_list_and_retries(self):
        self.auto_goal()
        for failure in ('absent', 'wrong_giver', 'changed_revision', 'expired', 'no_response', 'refused'):
            with self.subTest(failure=failure), host.Store(self.folder / failure) as store:
                self.rpc = Endpoint()
                self.rpc.discover()
                self.rpc.offer_quests = [dict(questId=701, available=False)]
                # A previous offer for the very same giver may still be visible after a refusal.
                self.rpc.quest['offer'] = dict(npcGuid=self.rpc.npc, revision='8', expiresInMs='4000',
                                               quests=self.rpc.offer_quests)
                call = self.rpc.call
                def fake(method, params, timeout=5):
                    if method != 'buddy-quests.offer' or self.count(method):
                        return call(method, params, timeout)
                    if failure == 'refused':
                        self.rpc.calls.append((method, params))
                        raise host.RPCRejected(method, self.rpc.url, 'offer', -32000, 'refused',
                            dict(module='buddy-quests', method='offer', grpc_status='FailedPrecondition'))
                    result = call(method, params, timeout)
                    if failure == 'absent': self.rpc.quest.pop('offer')
                    if failure == 'wrong_giver': self.rpc.quest['offer']['npcGuid'] = '88'
                    if failure == 'changed_revision': self.rpc.quest['offer']['revision'] = '9'
                    if failure == 'expired': self.rpc.quest['offer']['expiresInMs'] = '0'
                    if failure == 'no_response': result['serverResponseReceived'] = False
                    return result
                self.rpc.call = fake
                runner = self.runner(store)
                self.until(runner, lambda: self.count('buddy-quests.offer') == 1)
                for _ in range(4): runner.tick()
                self.assertFalse(runner.data['pending'])
                self.assertFalse(runner.data['memory'].get('browsed'))
                self.assertFalse(runner.data['memory'].get('autoTodo'))
                self.assertEqual(self.count('buddy-quests.turn_in'), 0)
                self.assertEqual(self.count('buddy-quests.offer'), 1)
                with patch('time.time', return_value=time.time() + 61):
                    self.until(runner, lambda: self.count('buddy-quests.turn_in') == 1)
                self.assertEqual(self.count('buddy-quests.offer'), 2)

    def test_browse_unknown_offer_preserves_reservation_even_with_visible_list(self):
        self.auto_goal()
        call = self.rpc.call
        def uncertain(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-quests.offer': raise host.Error('rpc_result_unconfirmed')
            return result
        self.rpc.call = uncertain
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['pending'])
            pending = copy.deepcopy(runner.data['pending'])
            self.assertEqual(pending[0]['method'], 'buddy-quests.offer')
            with patch('time.time', return_value=time.time() + 600):
                for _ in range(4): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count('buddy-quests.offer'), 1)
            self.assertFalse(runner.data['memory'].get('browsed'))
            self.assertFalse(runner.data['memory'].get('autoTodo'))
            self.assertEqual(self.count('buddy-quests.turn_in'), 0)

    def test_browse_direct_reward_requires_complete_own_quest_and_is_not_a_list(self):
        self.auto_goal()
        call = self.rpc.call
        def panel(method, params, timeout=5):
            result = call(method, params, timeout)
            if method == 'buddy-quests.offer':
                self.rpc.quest.pop('offer')
                self.rpc.quest['turnInOffer'] = dict(npcGuid=self.rpc.npc, revision='9', questId=701,
                    source='reward_offer', canComplete=True, expiresInMs='4000')
                result['state'] = copy.deepcopy(self.rpc.quest)
            return result
        self.rpc.call = panel
        self.rpc.quest['questLog'][0]['complete'] = False
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.offer') == 1)
            for _ in range(4): runner.tick()
            self.assertFalse(runner.data['memory'].get('browsed'))
            self.assertEqual(self.count('buddy-quests.turn_in'), 0)
            self.rpc.quest['questLog'][0]['complete'] = True
            with patch('time.time', return_value=time.time() + 61):
                self.until(runner, lambda: self.count('buddy-quests.turn_in') == 1)
            self.assertEqual(self.count('buddy-quests.offer'), 2)
            self.assertFalse(runner.data['memory'].get('browsed'))
            self.assertFalse(runner.data['memory'].get('completed'))

    def test_browse_follows_leader_who_left_during_acquire(self):
        leader, hold = self.browsing_member()
        leader['as'] = 'owner'
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.lease)
            self.assertTrue(hold['token'])
            leader['x'] = 31
            self.until(runner, lambda: not self.rpc.lease or self.count('buddy-actions.travel_to'))
            self.assertEqual(self.count('buddy-actions.travel_to'), 0)
            leader['x'] = 12  # Already back when the release reply is consumed.
            self.until(runner, lambda: not hold['token'])
            self.assertEqual(self.count('buddy-actions.release_interaction'), 1)
            self.assertEqual(self.count('buddy-actions.release_movement'), 1)
            self.assertFalse(runner.data['memory'].get('browsed'))
            self.assertFalse(runner.data['pending'])

    def test_browse_rechecks_leader_before_accepting_planned_leg(self):
        leader, hold = self.browsing_member()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-actions.plan_route_leg'))
            self.assertTrue(hold['token'])
            leader['present'] = False
            self.until(runner, lambda: not hold['token'])
            self.assertEqual(self.count('buddy-actions.acquire_interaction'), 0)
            self.assertEqual(self.count('buddy-actions.travel_to'), 0)
            self.assertFalse(runner.data['memory'].get('browsed'))

    def test_browse_drops_unissued_offer_on_leader_loss_then_can_revisit(self):
        leader, hold = self.browsing_member()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'discovering_actual_giver', limit=18)
            self.assertTrue(hold['token'])
            leader['present'] = False
            self.until(runner, lambda: not hold['token'] or self.count('buddy-quests.offer'))
            self.assertEqual(self.count('buddy-quests.offer'), 0)
            self.assertFalse(runner.data['memory'].get('browsed'))
            leader['present'] = True
            self.until(runner, lambda: self.count('buddy-quests.offer'))
            leader['present'] = False  # An issued offer still has a result to consume.
            self.until(runner, lambda: runner.data['memory'].get('autoTodo'))
            self.assertEqual(self.count('buddy-quests.offer'), 1)
            self.assertEqual(self.count('buddy-quests.turn_in'), 0)

    def test_browse_leader_loss_preserves_uncertain_travel(self):
        leader, hold = self.browsing_member()
        call = self.rpc.call
        def uncertain(method, params, timeout=5):
            if method == 'buddy-actions.travel_to':
                self.rpc.calls.append((method, copy.deepcopy(params)))
                raise host.Error('rpc_result_unconfirmed')
            return call(method, params, timeout)
        self.rpc.call = uncertain
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['pending'])
            pending = copy.deepcopy(runner.data['pending'])
            leader['present'] = False
            for _ in range(3): runner.tick()
            self.assertEqual(runner.data['pending'], pending)
            self.assertEqual(self.count('buddy-actions.travel_to'), 1)
            self.assertTrue(self.rpc.lease and hold['token'])

    def test_auto_member_reads_nearby_giver_hands_in_then_accepts_like_a_player(self):
        self.auto_goal()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=20)
            self.assertEqual(next(p for name, p in self.rpc.calls if name == 'buddy-quests.turn_in')['questId'], 701)
            self.rpc.confirm_reward()
            self.until(runner, lambda: self.rpc.accept_requested, limit=20)
            self.assertEqual(next(p for name, p in self.rpc.calls if name == 'buddy-quests.accept')['questId'], 702)
            self.rpc.confirm_acceptance()
            for _ in range(4): runner.tick()
            self.assertEqual(self.count('buddy-quests.accept'), 1)
            self.assertEqual(self.count('buddy-quests.claim_reward'), 1)
            self.assertEqual(self.count('buddy-actions.travel_to'), 0)  # Beside the giver: no walk.
            self.assertFalse(runner.data['done'])

    def test_a_hand_in_whose_reward_the_server_offers_again_defers(self):
        # Live 15 Dec: with full backpacks the server re-offered quest 18's
        # reward; Maribel and Corwick then waited 20 minutes for a receipt
        # that could not come. The definite refusal now defers the hand-in.
        self.auto_goal()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=20)
            self.rpc.quest['lastReward'] = dict(questId=701, npcGuid=self.rpc.npc, offerRevision='3', status='REWARD_REJECTED',
                transportWritten=True, baselineLogRevision=self.rpc.active_baseline, failure='server_offered_reward_again')
            deferred = lambda: (runner.data['memory'].get('deferredQuests') or {}).get('hand_in:701') or {}
            self.until(runner, lambda: deferred().get('reason'), limit=20)
            self.assertEqual(deferred()['reason'], 'reward_rejected:server_offered_reward_again')
            self.assertEqual(self.count('buddy-quests.claim_reward'), 1)  # No replay of the refused press.

    def with_giver_marks(self, mark):
        # PR 821's buddy-quests.query_giver_statuses: a full list replaces the marks.
        self.goal['allow'].append('buddy-quests.query_giver_statuses')
        self.goal['params']['giverMarks'] = True
        self.goal['observations']['quests']['select'] += ['giverStatuses', 'giverStatusesSummary']
        marks = {'name': mark}
        call = self.rpc.call
        def fake(method, params, timeout=5):
            if method == 'buddy-quests.query_giver_statuses':
                self.rpc.calls.append((method, copy.deepcopy(params)))
                assert params['sessionId'] == self.rpc.sid and params['requestId']
                self.rpc.quest['giverStatuses'] = {self.rpc.npc: dict(status=0, statusName=marks['name'], source='status_multiple')}
                self.rpc.quest['giverStatusesSummary'] = dict(revision='1', known=1, multipleResponses='1')
                return dict(transportWritten=True, serverResponseReceived=True, receipt=dict(requestId=params['requestId'],
                    transportWritten=True, responseReceived=True), summary=self.rpc.quest['giverStatusesSummary'])
            return call(method, params, timeout)
        self.rpc.call = fake
        return marks

    def test_auto_member_reads_only_a_giver_whose_mark_offers_something(self):
        # Live 15 Dec: after a restart or level-up each body walked to all 12
        # Northshire givers (15 minutes). With quest-giver marks it reads only
        # a giver showing a quest or a reward, as a player looks for "!" and "?".
        self.auto_goal()
        marks = self.with_giver_marks('incomplete')
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            for _ in range(12): runner.tick()
            self.assertEqual(self.count('buddy-quests.query_giver_statuses'), 1)  # Log and level unchanged: one ask.
            self.assertEqual(self.count('buddy-quests.offer'), 0)
            marks['name'] = 'reward'
            self.rpc.quest['questLogRevision'] = '2'  # The log changed: ask again.
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=24)
            self.assertEqual(self.count('buddy-quests.query_giver_statuses'), 2)

    def test_configured_hand_in_also_looks_up_offered_reward_items(self):
        # Live 14 Dec: a hand-written goal deferred quests 18 and 21 forever with
        # reward_choice_requires_selection; only auto mode read the templates.
        self.goal['allow'].append('buddy-trade.lookup_items'); self.goal['params']['lookupRewardItems'] = True
        self.reward_templates()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=24)
            claim = next(p for name, p in self.rpc.calls if name == 'buddy-quests.claim_reward')
            self.assertEqual((claim['expectedItemId'], claim['choiceIndex']), (6070, 1))

    def test_auto_member_looks_up_offered_reward_items_and_chooses_by_class(self):
        self.auto_goal()
        self.reward_templates()
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=24)
            lookup = next(p for name, p in self.rpc.calls if name == 'buddy-trade.lookup_items')
            self.assertEqual(sorted(lookup['itemIds']), [80, 6070])
            claim = next(p for name, p in self.rpc.calls if name == 'buddy-quests.claim_reward')
            self.assertEqual((claim['expectedItemId'], claim['choiceIndex']), (6070, 1))  # Rogue: leather bracers.

    def reward_templates(self):
        self.rpc.choices = [dict(itemId=80, count=1), dict(index=1, itemId=6070, count=1)]
        templates = {80: dict(itemId=80, available=True, name='Shoes', itemClass=4, subclass=1, inventoryType=8, quality=1,
                              itemLevel=5, buyPrice=36, sellPrice=7, armor=7, allowableClass=4294967295,
                              allowableRace=4294967295, damages=[{}, {}]),
                     6070: dict(itemId=6070, available=True, name='Bracers', itemClass=4, subclass=2, inventoryType=9,
                                quality=1, itemLevel=5, buyPrice=31, sellPrice=6, armor=15, allowableClass=4294967295,
                                allowableRace=4294967295, damages=[{}, {}])}
        call = self.rpc.call
        def fake(method, params, timeout=5):
            if method == 'buddy-trade.lookup_items':
                self.rpc.calls.append((method, copy.deepcopy(params)))
                return dict(sessionId=self.rpc.sid, items=[templates[i] for i in params['itemIds']])
            value = call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['self'].update(classKnown=True, classId=4, levelKnown=True, level=2, raceKnown=True, raceId=1)
            return value
        self.rpc.call = fake

    def test_party_pause_holds_after_a_confirmed_pickup_then_resumes(self):
        self.configured_pickup_goal(); self.goal['params']['partyPauseSeconds'] = 30
        self.goal['params']['rendezvous'] = dict(known=True, mapId=0, x=40, y=0, z=5)
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.rpc.accept_requested)
            self.rpc.confirm_acceptance()
            self.until(runner, lambda: runner.data['phase'] == 'waiting_for_party_at_giver')
            travels = self.count('buddy-actions.travel_to')
            for _ in range(3): runner.tick()
            self.assertEqual(self.count('buddy-actions.travel_to'), travels)  # Holds at the giver.
            runner.data['memory']['partyPauseUntil'] = 0
            self.until(runner, lambda: self.count('buddy-actions.travel_to') > travels)  # Then on to the rendezvous.

    def test_configured_target_already_present_is_not_accepted_again_or_marked_complete(self):
        self.configured_pickup_goal();self.rpc.quest['questLog'][0]={'questId':702}
        self.goal['params']['pickups'].append(dict(questId=704,npcEntry=1234,mapId=0,x=10,y=0,z=5))
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            for _ in range(3):runner.tick()
            self.assertEqual(self.count('buddy-quests.offer'),0);self.assertEqual(self.count('buddy-quests.accept'),0)
            self.assertFalse(runner.data['memory']['journalSync']['missingQuestIds'])
            self.assertEqual(runner.data['memory']['journalSync']['unfinishedQuestIds'],[702])
            self.assertFalse(runner.data['memory'].get('accepted'));self.assertFalse(runner.data['memory'].get('completed'))

    def test_blocked_configured_pickup_defers_and_allows_another_target(self):
        for mode in ('missing_giver','not_offered'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();self.configured_pickup_goal()
                self.goal['params']['targetQuestIds']=[704,702]
                self.goal['params']['pickups'].insert(0,dict(questId=704,npcEntry=9999 if mode=='missing_giver' else 1234,mapId=0,x=10,y=0,z=5))
                runner=self.runner(store);self.until(runner,lambda:self.rpc.accept_requested,limit=20)
                self.assertIn('pickup:704',runner.data['memory']['deferredQuests'])
                self.assertEqual(next(p['questId'] for name,p in self.rpc.calls if name=='buddy-quests.accept'),702)
                self.rpc.confirm_acceptance();runner.tick()
                self.assertEqual(runner.data['memory']['journalSync']['missingQuestIds'],[704])
                count=self.count('buddy-quests.offer')
                for _ in range(3):runner.tick()
                self.assertEqual(self.count('buddy-quests.offer'),count)
                self.assertEqual(self.count('buddy-quests.accept'),1)

    def test_unknown_configured_pickup_accept_resolves_only_exact_receipt_without_replay(self):
        self.configured_pickup_goal();original=self.rpc.call
        def call(method,params,timeout=5):
            value=original(method,params,timeout)
            if method=='buddy-quests.accept':raise host.Error('rpc_result_unconfirmed')
            return value
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:bool(runner.data['pending']))
            runner.tick();self.assertEqual(runner.data['phase'],'blocked_on_ambiguous_call')
            self.rpc.confirm_acceptance();runner.tick()
            self.assertFalse(runner.data['pending']);self.assertEqual(self.count('buddy-quests.accept'),1)
            runner.tick();self.assertIn('702',runner.data['memory']['accepted'])
            self.assertFalse(runner.data['memory'].get('completed'))

    def test_expired_offer_refusal_requeries_giver_then_accepts_fresh_offer(self):
        self.configured_pickup_goal();original=self.rpc.call;refused=[]
        def call(method,params,timeout=5):
            if method=='buddy-quests.accept' and not refused:
                refused.append(params)
                raise host.Error('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = '
                                 'quest offer no longer matches this session, revision, NPC and quest')
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:bool(refused))
            self.until(runner,lambda:self.rpc.accept_requested)
            self.assertEqual(self.count('buddy-quests.offer'),2)
            resolved=[r for r in runner.data['attempts'] if r.get('outcome')=='policy_observation_resolution']
            self.assertEqual(resolved[-1]['resolution']['outcome'],'accept_refused_offer_expired_log_unchanged')
            self.rpc.confirm_acceptance();self.until(runner,lambda:'702' in runner.data['memory'].get('accepted',{}))

    def test_rendezvous_uses_existing_verified_legs_and_records_arrival_without_objective_credit(self):
        self.configured_pickup_goal();self.rpc.quest['questLog'][0]={'questId':702}
        self.goal['params']['rendezvous']=dict(known=True,mapId=0,x=220,y=0,z=5)
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='journal_ids_present_rendezvous_arrived',limit=24)
            arrival=runner.data['memory']['rendezvous']
            self.assertEqual(arrival['status'],'arrived');self.assertEqual(arrival['sessionId'],self.rpc.sid)
            self.assertEqual(arrival['positionRevision'],'7');self.assertEqual(arrival['x'],220)
            self.assertTrue(arrival['estimated']);self.assertFalse(runner.data['done'])
            self.assertEqual(runner.data['memory']['journalSync']['unfinishedQuestIds'],[702])
            self.assertEqual(self.count('buddy-actions.travel_to'),2)
            self.assertEqual(self.count('buddy-actions.release_interaction'),2)
            self.assertEqual(self.count('buddy-quests.accept'),0);self.assertEqual(self.count('buddy-quests.claim_reward'),0)
            self.assertFalse(runner.data['memory'].get('completed'))

    def test_rendezvous_block_or_unknown_reference_never_claims_arrival_or_loops_movement(self):
        for mode in ('blocked','invalid_reference'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();self.configured_pickup_goal();self.rpc.quest['questLog'][0]={'questId':702}
                self.goal['params']['rendezvous']=dict(known=True,mapId=0,x=220,y=0,z=5)
                if mode=='blocked':self.rpc.nav_reason='exploration_navigation_unavailable'
                else:self.goal['params']['rendezvous'].pop('z')
                runner=self.runner(store)
                phase='rendezvous_blocked' if mode=='blocked' else 'rendezvous_reference_invalid'
                self.until(runner,lambda:runner.data['phase']==phase,limit=16)
                count=self.count('buddy-actions.travel_to')
                for _ in range(3):runner.tick()
                self.assertEqual(self.count('buddy-actions.travel_to'),count)
                self.assertEqual(count,1 if mode=='blocked' else 0)
                self.assertNotEqual(runner.data['memory'].get('rendezvous',{}).get('status'),'arrived')
                self.assertFalse(runner.data['memory'].get('completed'));self.assertFalse(runner.data['pending'])

    def test_progress_health_short_wait_is_quiet_then_stable_stall_is_fresh_and_observed_progress_clears(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        state=dict(body=dict(sessionId=self.rpc.sid,selfGuid='87'),goal=copy.deepcopy(self.goal),memory={},pending=[],now=100,
                   observations=dict(actions=self.rpc.actions(),world=self.rpc.call('buddy-world.snapshot',{}),
                                     quests=copy.deepcopy(self.rpc.quest)))
        state['observations']['quests']['questLog']=[{} for _ in range(25)]
        def evaluate(now):
            state['now']=now;out=self.bridge.evaluate(source,state);state['memory']=out['memory'];return out
        for now in (100,110,129):
            out=evaluate(now);self.assertNotIn('health',out['memory']);self.assertNotIn('action',out)
        # An old sibling deferral must not relabel the current wait.
        state['memory']['deferredQuests']={'hand_in:999':dict(reason='travel_route_plan_unavailable')}
        stalled=evaluate(130)['memory']['health']
        self.assertEqual(stalled['phase'],'remaining_objectives_rendezvous_unknown')
        again=evaluate(140)['memory']['health']
        self.assertEqual((stalled['code'],stalled['phase']),(again['code'],again['phase']))
        self.assertEqual(stalled['noProgressSince'],100);self.assertEqual(again['since'],140)
        state['observations']['quests']['questLogRevision']='2'  # New actual own-log observation.
        self.assertNotIn('health',evaluate(141)['memory'])
        self.assertNotIn('health',evaluate(170)['memory'])
        self.assertEqual(evaluate(171)['memory']['health']['noProgressSince'],141)

    def parent_diagnostic(self):
        # A real journal_sync tick with no giver and no known rendezvous.
        source = 'local tasks=(function()\n' + (ROOT/'behaviors/task-stack.lua').read_text() + '\nend)();\n' + self.source.read_text()
        self.rpc.pose.update(estimated=False)
        state = dict(body=dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid), goal=copy.deepcopy(self.goal),
                     memory={}, pending=[], observations=dict(actions=self.rpc.actions(),
                     world=self.rpc.call('buddy-world.snapshot', {}), quests=copy.deepcopy(self.rpc.quest)))
        state['observations']['quests']['questLog'] = [{} for _ in range(25)]
        def step(now, lateral=False, arrival=False):
            state['now'] = now
            a = state['observations']['actions']
            a['position'].update(revision=str(now), y=1.5 if lateral and now%20 else -1.5 if lateral else 0)
            if arrival:
                state['last'] = dict(id='arrival-'+str(now), method='buddy-actions.travel_to', effect='mutation',
                                     response=dict(copy.deepcopy(a), reason='exploration_within_distance'))
            pending = copy.deepcopy(state['pending'])
            out = self.bridge.evaluate(source, state)
            self.assertEqual(state['pending'], pending)
            self.assertFalse(out.get('done'))
            self.assertFalse({'action','resolve'} & out.keys())
            state['memory'] = out['memory']
            return out['memory']
        return state, step

    def test_parent_progress_initial_pose_and_one_actual_change_are_not_a_loop(self):
        for mode in ('arrival', 'lateral'):
            with self.subTest(mode=mode):
                _, step = self.parent_diagnostic()
                step(100)
                m = step(131, lateral=mode=='lateral', arrival=mode=='arrival')
                self.assertNotIn('health', m)
                self.assertEqual(m['progress']['since'], 131)
                self.assertEqual(m['parentProgress']['count'], 1)

    def test_parent_progress_repeated_arrivals_or_sideways_motion_are_only_liveness(self):
        for mode in ('arrival', 'lateral'):
            with self.subTest(mode=mode):
                state, step = self.parent_diagnostic()
                for now in (100, 110, 120, 130, 140):
                    m = step(now, lateral=mode=='lateral', arrival=mode=='arrival')
                    self.assertEqual(m['progress']['since'], now)
                    if now < 130:
                        self.assertNotIn('health', m)
                    else:
                        self.assertEqual(m.get('health', {}).get('code'), 'stalled')
                        self.assertEqual(m['health']['scope'], 'parent')
                        self.assertEqual(m['health']['noProgressSince'], 100)
                        self.assertEqual(m['health']['since'], now)
                        self.assertEqual(m['health']['phase'], 'remaining_objectives_rendezvous_unknown')
                # The log can show new work, but this diagnostic cannot credit a reward.
                state['observations']['quests']['questLogRevision'] = '2'
                m = step(141)
                self.assertNotIn('health', m)
                self.assertEqual(m['parentProgress']['since'], 141)
                self.assertFalse(m.get('completed'))

    def test_parent_progress_does_not_turn_waits_or_unknown_actions_into_failed_routes(self):
        for mode in ('pending', 'hold', 'uncertain', 'follower', 'foreign', 'combat', 'missing_party'):
            with self.subTest(mode=mode):
                state, step = self.parent_diagnostic()
                for t in (100, 110, 120):
                    step(t, lateral=True)
                obs = state['observations']
                if mode=='pending':
                    state['pending'] = [dict(id='original', outcome='pending', method='buddy-actions.travel_to', reservedAt=110)]
                    state['last'] = dict(id='original', method='buddy-actions.travel_to', error='rpc_result_unconfirmed')
                elif mode=='hold':
                    state['memory']['partyPauseUntil'] = 160
                elif mode=='uncertain':
                    obs['actions']['motionUnconfirmed'] = True
                elif mode=='follower':
                    obs['party'] = dict(group=dict(inGroup=True, leaderGuid='91'))
                elif mode=='foreign':
                    obs['actions']['sessionId'] = 'other'
                elif mode=='missing_party':
                    state['observationErrors'] = dict(party=dict(error='read failed'))
                else:
                    obs['world']['self']['unitFlags'] = 0x80000
                m = step(130, lateral=True)
                self.assertNotIn('health', m)
                self.assertNotEqual(m['parentProgress']['status'], 'stalled')

    def test_parent_progress_checks_best_observed_approach_to_a_blocked_rendezvous(self):
        state, step = self.parent_diagnostic()
        target = dict(known=True, mapId=0, x=100, y=0, z=5)
        state['goal']['params']['rendezvous'] = target
        state['memory']['rendezvous'] = dict(status='blocked', retryAfter=500)
        # A verified approach can be made between two route attempts.
        for i, x in enumerate((10, 12, 14, 16, 18, 16, 18, 16)):
            state['observations']['actions']['position']['x'] = x
            m = step(100+i*10)
            if i<7:
                self.assertNotIn('health', m)
        self.assertEqual(m['health']['noProgressSince'], 140)
        self.assertEqual(m['health']['phase'], 'rendezvous_blocked')
        self.assertEqual(m['parentProgress']['bestRemaining'], 82)
        self.assertEqual(m['rendezvous']['status'], 'blocked')

    def test_parent_progress_credits_distinct_settled_detours_but_not_a_return_loop(self):
        # Route around an obstacle. The first two legs move farther from the giver.
        self.rpc.giver_x = 310
        self.goal['params']['handIns'][0]['x'] = 310
        self.rpc.discover()
        self.rpc.plan_endpoints = [dict(x=10, y=y, z=5) for y in (15, 35, 15, 35, 15)]
        clock = [100.]
        with patch.object(host.time, 'time', side_effect=lambda:clock[0]), host.Store(self.folder) as store:
            runner = self.runner(store)
            arrivals = []
            for _ in range(25):
                runner.tick()
                m = runner.data['memory']
                if runner.data['phase']=='travel_leg_arrived':
                    self.assertFalse(runner.data['pending'] or self.rpc.lease)
                    arrivals.append((clock[0],copy.deepcopy(m)))
                else:
                    self.assertNotIn('health', m)  # No alert on a dispatch.
                clock[0] += 4
            self.assertEqual(len(arrivals), 5)
            for _, m in arrivals[:3]:
                self.assertNotIn('health', m)
            for now, m in arrivals[3:]:
                self.assertEqual(m.get('health', {}).get('scope'), 'parent')
                self.assertEqual(m['health']['noProgressSince'], arrivals[1][0])
                self.assertEqual(m['health']['since'], now)
                self.assertFalse(m.get('completed'))
            self.assertEqual(self.count('buddy-actions.travel_to'), 5)
            self.assertEqual(self.count('buddy-actions.release_interaction'), 5)

    def test_parent_progress_current_work_and_bounded_party_pause(self):
        state, step = self.parent_diagnostic()
        q = state['observations']['quests']
        q['questLog'][0] = dict(questId=702, complete=False)
        player = state['observations']['world']['self']
        player.update(levelKnown=True, level=5)
        step(100)
        state['memory']['partyPauseUntil'] = 150
        paused = step(140)
        self.assertNotIn('health', paused)
        self.assertEqual(paused['progress']['since'], 100)
        self.assertEqual(paused['parentProgress']['since'], 100)
        self.assertEqual(paused['parentProgress']['status'], 'paused')
        # Completed in the same log revision. No credit for an unobserved reward.
        q['questLog'][0]['complete'] = True
        m = step(155)
        self.assertNotIn('health', m)
        self.assertEqual(m['parentProgress']['since'], 155)
        self.assertNotIn('completed', m)
        player['level'] = 6
        m = step(190)
        self.assertNotIn('health', m)
        self.assertEqual(m['parentProgress']['since'], 190)
        self.assertEqual(step(220)['health']['noProgressSince'], 190)

    def test_parent_progress_needs_two_changes_in_the_current_visit(self):
        for mode in ('arrival', 'lateral'):
            with self.subTest(mode=mode):
                state, step = self.parent_diagnostic()
                obs = state['observations']
                obs['encounter'] = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid, mapId=0, visitId='1')
                for now in (100, 110, 120):
                    step(now, lateral=True)
                obs['encounter']['visitId'] = '2'
                for now, count in ((130, 0), (160, 1)):
                    m = step(now, lateral=mode=='lateral', arrival=mode=='arrival')
                    self.assertNotIn('health', m)
                    self.assertEqual(m['progress']['since'], now)
                    self.assertEqual(m['parentProgress']['since'], 130)
                    self.assertEqual(m['parentProgress']['count'], count)
                m = step(170, lateral=mode=='lateral', arrival=mode=='arrival')
                self.assertEqual(m['health']['noProgressSince'], 130)

    def test_parent_progress_never_silences_a_missing_combat_read(self):
        state, step = self.parent_diagnostic()
        obs = state['observations']
        step(130)
        # Real travel handler waits for safe idle. Missing readiness cannot
        # masquerade as a witnessed fight.
        state['memory']['stack'].append(dict(kind='travel', stage='start', data=dict(mapId=0,x=70,y=0,z=5)))
        obs['world']['self'].update(unitFlagsKnown=False, unitFlags=0x80000)
        step(131, lateral=True)
        m = step(170, lateral=True)
        self.assertEqual(m['health']['phase'], 'travel_waiting_for_safe_idle')
        self.assertNotEqual(m['parentProgress']['status'], 'paused')

    def test_just_deferred_child_health_uses_its_blocker_without_progress(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        source=source.replace('policy.decide=function(state) return progress(state,decide(state)) end',
            'policy.decide=function(state) return progress(state,{memory=state.memory,phase="quest_child_deferred"}) end')
        state=dict(body=dict(sessionId=self.rpc.sid,selfGuid='87'),observations={},pending=[],now=200,
                   memory=dict(progress=dict(since=100,seen={'journal_sync::start':True},count=1),
                               stack=[dict(kind='journal_sync',stage='start',child=dict(status='blocked',reason='travel_route_plan_unavailable'))],
                               deferredQuests={'old':dict(reason='unrelated_old_blocker')}))
        out=self.bridge.evaluate(source,state)
        self.assertEqual(out['memory']['health']['phase'],'travel_route_plan_unavailable')
        self.assertEqual(out['memory']['health']['noProgressSince'],100)
        self.assertEqual(out['memory']['stack'],state['memory']['stack'])
        self.assertNotIn('action',out)

    def test_verified_partial_progress_renews_watchdog_once(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        source=source.replace('policy.decide=function(state) return progress(state,decide(state)) end',
            'policy.decide=function(state) return progress(state,{memory=state.memory,phase="partial_progress_replan"}) end')
        state=dict(body=dict(sessionId=self.rpc.sid,selfGuid='87'),observations={},pending=[],now=200,
                   memory=dict(verifiedPartialLegs=1,progress=dict(since=100,seen={},count=0)))
        out=self.bridge.evaluate(source,state)
        self.assertNotIn('health',out['memory'])
        self.assertEqual(out['memory']['progress']['since'],200)
        state['memory']=out['memory'];state['now']=230
        out=self.bridge.evaluate(source,state)
        self.assertEqual(out['memory']['health']['noProgressSince'],200)

    def test_fresh_dispatch_does_not_inherit_stall_or_renew_progress(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        source=source.replace('policy.decide=function(state) return progress(state,decide(state)) end',
            'policy.decide=function(state) return progress(state,{memory=state.memory,phase="planning_verified_native_route_leg",action=state.testAction}) end')
        for method in ("buddy-actions.plan_route_leg", "buddy-actions.acquire_interaction", "buddy-actions.release_interaction"):
            state=dict(body=dict(sessionId=self.rpc.sid,selfGuid='87'),observations={},pending=[],now=200,
                       memory=dict(progress=dict(since=100,seen={},count=0)),
                       testAction=dict(method=method))
            out=self.bridge.evaluate(source,state)
            self.assertNotIn('health',out['memory'])
            self.assertEqual(out['memory']['progress']['since'],100)
            state['memory']=out['memory'];state['testAction']=None;state['now']=201
            out=self.bridge.evaluate(source,state)
            self.assertEqual(out['memory']['health']['noProgressSince'],100)

    def test_native_travel_grace_is_bounded_and_never_counts_as_progress(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        source=source.replace('policy.decide=function(state) return progress(state,decide(state)) end',
            'policy.decide=function(state) return progress(state,{memory=state.memory,phase="traveling_verified_native_route",action=state.testAction}) end')
        state=dict(body=dict(sessionId=self.rpc.sid,selfGuid='87'),memory=dict(progress=dict(since=100,seen={},count=0)),
                   observations={},now=200,pending=[],testAction=dict(method='buddy-actions.travel_to'))
        out=self.bridge.evaluate(source,state)
        self.assertNotIn('health',out['memory']);self.assertEqual(out['memory']['progress']['since'],100)
        state['testAction']=None
        state['pending']=[dict(id='unchanged',method='buddy-actions.travel_to',outcome='pending',reservedAt=200)]
        original=copy.deepcopy(state['pending'])
        state['now']=239
        self.assertNotIn('health',self.bridge.evaluate(source,state)['memory'])
        state['now']=240
        self.assertEqual(self.bridge.evaluate(source,state)['memory']['health']['noProgressSince'],100)
        self.assertEqual(state['pending'],original)

    def test_route_read_failure_stall_exposes_concrete_deferral_without_retry_and_receipt_clears(self):
        self.rpc.giver_x=310;self.rpc.discover();self.rpc.plan_error='actual_native_no_physical_route'
        self.goal['params']['handIns'][0]['x']=310
        clock=[1000.0]
        with patch.object(host.time,'time',side_effect=lambda:clock[0]),host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
            self.assertNotIn('health',runner.data['memory']);self.assertEqual(self.count('buddy-actions.plan_route_leg'),1)
            clock[0]+=31;runner.tick();health=copy.deepcopy(runner.data['memory']['health'])
            self.assertEqual(health['phase'],'travel_route_plan_unavailable');self.assertEqual(health['code'],'stalled')
            clock[0]+=5;runner.tick()
            self.assertEqual(runner.data['memory']['health']['phase'],health['phase'])
            self.assertEqual(runner.data['memory']['health']['since'],clock[0])
            self.assertEqual(self.count('buddy-actions.plan_route_leg'),1);self.assertFalse(runner.data['pending'])
            # A correlated positive normal arrival is progress, never a new dispatch or quest reward.
            runner.data['last']=dict(id='generic-expedition:arrival-proof',method='buddy-actions.travel_to',effect='mutation',
                                    response=dict(self.rpc.actions(),reason='exploration_within_distance'))
            clock[0]+=1;runner.tick()
            self.assertNotIn('health',runner.data['memory']);self.assertFalse(runner.data['pending'])
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))
            self.assertEqual(self.count('buddy-actions.travel_to'),0)

    OFF_GROUND=('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = complete recovery corridor: '
                'destination: sample is outside ground polygon')

    def test_an_off_ground_giver_spot_is_reached_from_ground_beside_it(self):
        # Live 14 Dec: the Northshire class trainers' quest-map spot lies just
        # off the ground polygon; two members circled other givers for 20 min.
        self.rpc.giver_x=40;self.rpc.discover();self.goal['params']['handIns'][0]['x']=40
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='buddy-actions.plan_route_leg' and params['x']==40 and params.get('y',0)==0:
                self.rpc.calls.append((method,copy.deepcopy(params)))
                raise host.Error(self.OFF_GROUND)
            if method=='buddy-actions.plan_route_leg':
                # The walkable ground beside the giver sits higher than its
                # recorded spot (live: 1-2 yd), so the ring point is >3 yd away in 3D.
                params=dict(params,z=params.get('z',0)+2.5)
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.count('buddy-quests.turn_in')==1,limit=40)
            plans=[(p['x'],p.get('y',0)) for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            self.assertEqual(plans[0],(40,0))
            # Ground beside the giver, nearest the approach side first, inside the 3-yard arrival.
            self.assertAlmostEqual(plans[1][0],38);self.assertAlmostEqual(plans[1][1],0)
            self.assertLessEqual(abs(self.rpc.pose['x']-40),3)

    def test_auto_member_hands_in_at_an_off_ground_giver(self):
        # Live 14 Dec: Tobin read Jorik's list with 3102 complete beside him
        # (ground 1-2 yd above the recorded spot) and never handed it in.
        self.auto_goal();self.goal['params']['nearbyGiverYards']=60
        self.rpc.offer_quests=[dict(questId=701, icon=4)]
        self.rpc.giver_x=40;self.rpc.discover()
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='buddy-actions.plan_route_leg' and params['x']==40 and params.get('y',0)==0:
                self.rpc.calls.append((method,copy.deepcopy(params)))
                raise host.Error(self.OFF_GROUND)
            if method=='buddy-actions.plan_route_leg':
                params=dict(params,z=params.get('z',0)+2.5)
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.count('buddy-quests.turn_in')==1,limit=60)
            self.assertEqual(next(p for name,p in self.rpc.calls if name=='buddy-quests.turn_in')['questId'],701)

    def test_an_off_ground_spot_with_no_ground_nearby_blocks_after_the_ring(self):
        self.rpc.giver_x=40;self.rpc.discover();self.goal['params']['handIns'][0]['x']=40
        self.rpc.plan_error=self.OFF_GROUND
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests',limit=40)
            self.assertEqual(self.count('buddy-actions.plan_route_leg'),9)
            self.assertEqual(self.count('buddy-actions.travel_to'),0)
            self.assertFalse(runner.data['pending'])

    def test_running_mira_policy_shortens_only_definite_rejected_route_query(self):
        self.source=ROOT/'data/tasks/expedition/4/policy.lua'
        self.rpc.giver_x=400;self.rpc.discover()
        self.goal['params']['handIns'][0]['x']=400
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='buddy-actions.plan_route_leg' and params['x']==400:
                self.rpc.calls.append((method,copy.deepcopy(params)))
                raise host.Error('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = no verified recovery leg: find navigation path: navigation polygon path is partial, exhausted, or unavailable')
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.count('buddy-actions.travel_to')==1,limit=20)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            self.assertEqual([p['x'] for p in plans],[400,100])
            self.assertEqual(self.goal['params']['handIns'][0]['x'],400)
            self.assertEqual(self.count('buddy-actions.acquire_interaction'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_running_mira_policy_shorter_query_is_bounded_without_movement(self):
        self.source=ROOT/'data/tasks/expedition/4/policy.lua'
        self.rpc.giver_x=400;self.rpc.discover()
        self.goal['params']['handIns'][0]['x']=400
        self.rpc.plan_error='rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = no verified recovery leg: find navigation path: navigation polygon path is partial, exhausted, or unavailable'
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests',limit=20)
            self.assertEqual(self.count('buddy-actions.plan_route_leg'),5)
            self.assertEqual(self.count('buddy-actions.acquire_interaction'),0)
            self.assertEqual(self.count('buddy-actions.travel_to'),0)
            self.assertFalse(runner.data['pending'])

    def test_running_mira_ground_destination_rejections_use_bounded_shorter_queries(self):
        self.source=ROOT/'data/tasks/expedition/4/policy.lua'
        self.rpc.giver_x=400;self.rpc.discover()
        self.goal['params']['handIns'][0]['x']=400
        for suffix in ('sample is outside ground polygon','no nearby ground polygon'):
            with self.subTest(suffix=suffix),host.Store(self.folder.parent/suffix.replace(' ','_')) as store:
                self.rpc.calls=[]
                self.rpc.plan_error='rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = complete recovery corridor: destination: '+suffix
                runner=self.runner(store)
                self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests',limit=20)
                plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
                self.assertEqual([p['x'] for p in plans],[400,100,55,32.5,21.25])
                self.assertEqual(self.count('buddy-actions.acquire_interaction'),0)
                self.assertEqual(self.count('buddy-actions.travel_to'),0)
                self.assertFalse(runner.data['pending'])

    def test_running_mira_shorter_ground_query_can_find_verified_path(self):
        self.source=ROOT/'data/tasks/expedition/4/policy.lua'
        self.rpc.giver_x=400;self.rpc.discover()
        self.goal['params']['handIns'][0]['x']=400
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='buddy-actions.plan_route_leg' and params['x']>55:
                self.rpc.calls.append((method,copy.deepcopy(params)))
                raise host.Error('rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = complete recovery corridor: destination: no nearby ground polygon')
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:self.count('buddy-actions.travel_to')==1,limit=20)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            self.assertEqual([p['x'] for p in plans],[400,100,55])
            self.assertEqual(self.count('buddy-actions.acquire_interaction'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def distant_anchor_goal(self):
        self.rpc.giver_x=1380;self.rpc.discover();self.goal['params']['handIns'][0]['x']=1380
        self.goal['params']['travelAnchors']=[dict(mapId=0,x=500,y=0,z=5),dict(mapId=0,x=1000,y=0,z=5)]

    def test_distant_goal_uses_best_verified_anchor_then_replans_unchanged_final_goal(self):
        self.distant_anchor_goal()
        self.rpc.plan_endpoints=[dict(x=x,y=0,z=5) for x in (190,370,550,730,910,1090,1270,1380)]
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1,limit=64)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            self.assertEqual([p['x'] for p in plans],[1000]+[1380]*7)
            self.assertEqual([p['expectedPositionRevision'] for p in plans],[str(n) for n in range(5,13)])
            self.assertEqual(self.goal['params']['handIns'][0]['x'],1380)
            self.assertEqual(self.count('buddy-actions.travel_to'),8)
            self.assertEqual(self.count('buddy-actions.release_interaction'),8)
            self.assertFalse(self.rpc.lease);self.assertFalse(runner.data['pending'])
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_distant_anchor_candidates_fail_bounded_or_are_rejected_without_movement(self):
        for mode in ('none_eligible','too_many','all_failed','best_failed_next_verified'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();self.distant_anchor_goal()
                if mode=='none_eligible':self.goal['params']['travelAnchors']=[dict(mapId=1,x=1000,y=0,z=5),dict(mapId=0,x=1200,y=0,z=5),dict(mapId=0,x=50,y=0,z=5),dict(mapId=0,x=900,y=0)]
                elif mode=='too_many':self.goal['params']['travelAnchors']*=9
                original=self.rpc.call
                def call(method,params,timeout=5):
                    if method=='buddy-actions.plan_route_leg' and (mode=='all_failed' or mode=='best_failed_next_verified' and params['x']==1000):
                        self.rpc.calls.append((method,copy.deepcopy(params)));raise host.Error('native_anchor_no_physical_route')
                    return original(method,params,timeout)
                self.rpc.call=call
                if mode=='best_failed_next_verified':self.rpc.plan_endpoints=[dict(x=190,y=0,z=5)]
                runner=self.runner(store)
                if mode=='best_failed_next_verified':
                    self.until(runner,lambda:self.count('buddy-actions.acquire_interaction')==1)
                    plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
                    self.assertEqual([p['x'] for p in plans],[1000,500])
                else:
                    self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
                    self.assertEqual(self.count('buddy-actions.plan_route_leg'),2 if mode=='all_failed' else 0)
                    self.assertEqual(self.count('buddy-actions.acquire_interaction'),0)
                self.assertEqual(self.count('buddy-actions.travel_to'),0)
                self.assertFalse(runner.data['pending'])

    def partial_travel_endpoint(self, mode='progress'):
        self.rpc.pose['x']=-20;self.rpc.discover();original=self.rpc.call;first=True
        def call(method,params,timeout=5):
            nonlocal first
            value=original(method,params,timeout)
            if method=='buddy-actions.travel_to' and first:
                first=False;self.rpc.pose['x']={'no_progress':-20,'wrong_way':-25,'short_progress':-18}.get(mode,-10)
                value=self.rpc.actions();value['reason']='exploration_step_limit'
                if mode=='foreign_reply':value['sessionId']='another-body'
                elif mode=='uncertain_reply':value['motionUnconfirmed']=True
            return value
        self.rpc.call=call

    def test_definite_partial_progress_releases_then_plans_from_fresh_pose_and_arrives(self):
        self.partial_travel_endpoint()
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='partial_progress_replan')
            self.assertFalse(runner.data['pending']);self.assertFalse(self.rpc.lease)
            self.assertEqual(runner.data['memory']['verifiedPartialLegs'],1)
            self.assertEqual(runner.data['memory']['progress']['verifiedPartialLegs'],1)
            self.assertNotIn('health',runner.data['memory'])
            self.assertEqual(self.count('buddy-actions.travel_to'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))
            self.assertEqual(runner.data['memory']['stack'][-1]['stage'],'start')
            self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            self.assertEqual([p['expectedPositionRevision'] for p in plans],['5','6'])
            self.assertEqual([p['x'] for p in plans],[10,10])
            self.assertEqual(self.count('buddy-actions.travel_to'),2)
            self.assertEqual(self.count('buddy-actions.release_interaction'),2)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_partial_without_known_forward_progress_or_known_body_never_replans(self):
        for mode in ('no_progress','wrong_way','short_progress','foreign_reply','uncertain_reply'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();self.partial_travel_endpoint(mode)
                runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
                self.assertEqual(self.count('buddy-actions.plan_route_leg'),1)
                self.assertEqual(self.count('buddy-actions.travel_to'),1)
                self.assertEqual(self.count('buddy-actions.release_interaction'),1)
                self.assertFalse(runner.data['pending']);self.assertFalse(self.rpc.lease)
                self.assertEqual(self.count('buddy-quests.claim_reward'),0)

    def test_definite_combat_interruption_releases_and_waits_without_deferring_or_claiming_progress(self):
        self.rpc.pose['x']=-20;self.rpc.discover()
        self.rpc.nav_reason='exploration_character_unsafe_or_in_combat'
        original=self.rpc.call;combat=[False];clock=[1000.0]
        def call(method,params,timeout=5):
            value=original(method,params,timeout)
            if method=='buddy-actions.travel_to' and value.get('reason')=='exploration_character_unsafe_or_in_combat':combat[0]=True
            if method=='buddy-world.snapshot' and combat[0]:value['self']['unitFlags']=0x80000
            return value
        self.rpc.call=call
        with patch.object(host.time,'time',side_effect=lambda:clock[0]),host.Store(self.folder) as store:
            runner=self.runner(store)
            self.until(runner,lambda:runner.data['phase']=='travel_waiting_for_safe_idle')
            self.assertEqual(self.count('buddy-actions.travel_to'),1)
            self.assertEqual(self.count('buddy-actions.release_interaction'),1)
            self.assertFalse(self.rpc.lease);self.assertFalse(runner.data['pending'])
            self.assertFalse(runner.data['memory'].get('deferredQuests'))
            self.assertFalse(runner.data['memory'].get('verifiedPartialLegs'))
            stop=runner.data['memory']['lastTravelStop']
            self.assertEqual(stop['reason'],'exploration_character_unsafe_or_in_combat')
            self.assertEqual(stop['requestId'],next(row['id'] for row in runner.data['attempts']
                if row['method']=='buddy-actions.travel_to'))
            since=runner.data['memory']['progress']['since']
            clock[0]+=40;runner.tick()
            self.assertEqual(runner.data['phase'],'travel_waiting_for_safe_idle')
            self.assertEqual(runner.data['memory']['progress']['since'],since)
            self.assertNotIn('health',runner.data['memory'])
            self.assertEqual(self.count('buddy-actions.plan_route_leg'),1)
            combat[0]=False;self.rpc.nav_reason='exploration_within_distance'
            self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            self.assertEqual(self.count('buddy-actions.plan_route_leg'),2)
            self.assertEqual(self.count('buddy-actions.travel_to'),2)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_combat_stop_requires_bound_definite_idle_reply_and_cannot_bypass_leg_budget(self):
        for mode in ('foreign_reply','uncertain_reply','moving_reply','traveling_reply','leg_budget'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.pose['x']=-20;self.rpc.discover()
                self.rpc.nav_reason='exploration_character_unsafe_or_in_combat';original=self.rpc.call
                def call(method,params,timeout=5):
                    value=original(method,params,timeout)
                    if method=='buddy-actions.travel_to':
                        if mode=='foreign_reply':value['sessionId']='foreign-body'
                        elif mode=='uncertain_reply':value['motionUnconfirmed']=True
                        elif mode=='moving_reply':value['moving']=True
                        elif mode=='traveling_reply':value['traveling']=True
                    return value
                self.rpc.call=call;runner=self.runner(store)
                self.until(runner,lambda:self.count('buddy-actions.travel_to')==1)
                if mode=='leg_budget':runner.data['memory']['stack'][-1]['legs']=31
                self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
                self.assertEqual(self.count('buddy-actions.travel_to'),1)
                self.assertEqual(self.count('buddy-actions.release_interaction'),1)
                self.assertEqual(self.count('buddy-actions.plan_route_leg'),1)
                self.assertFalse(runner.data['pending']);self.assertFalse(self.rpc.lease)
                self.assertEqual(self.count('buddy-quests.claim_reward'),0)

    def test_native_curved_leg_endpoints_replan_full_goal_with_fresh_pose_before_each_lease(self):
        self.rpc.giver_x=310;self.rpc.discover()
        self.goal['params']['handIns'][0]['x']=310
        endpoints=[dict(x=50,y=80,z=5),dict(x=180,y=80,z=5),dict(x=310,y=0,z=5)]
        self.rpc.plan_endpoints=copy.deepcopy(endpoints)
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1,limit=32)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            travels=[p for name,p in self.rpc.calls if name=='buddy-actions.travel_to']
            self.assertEqual([p['x'] for p in plans],[310,310,310])
            self.assertEqual([p['expectedPositionRevision'] for p in plans],['5','6','7'])
            self.assertEqual([{key:p.get(key,0) for key in ('x','y','z')} for p in travels],endpoints)
            self.assertTrue(all(p['arrivalDistance']==.75 for p in travels))
            effects=[name for name,_ in self.rpc.calls if name in ('buddy-actions.plan_route_leg',
                'buddy-actions.acquire_interaction','buddy-actions.travel_to','buddy-actions.release_interaction')]
            self.assertEqual(effects,['buddy-actions.plan_route_leg','buddy-actions.acquire_interaction',
                'buddy-actions.travel_to','buddy-actions.release_interaction']*3)
            self.assertFalse(self.rpc.lease);self.assertEqual(store.load()['pending'],[])
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def terminal_route_read_state(self):
        self.rpc.pose['x']=-30;self.rpc.pose['revision']='1';self.rpc.discover()
        return dict(body=dict(sessionId=self.rpc.sid,selfGuid=self.rpc.guid),now=200,pending=[],
            goal={key:self.goal[key] for key in ('id','kind','params')},observations=dict(
                actions=self.rpc.actions(),world=self.rpc.call('buddy-world.snapshot',{}),quests=self.rpc.quest),
            last=dict(effect='read',id='old-read-195',method='buddy-actions.plan_route_leg',error='rpc_result_unconfirmed'),
            memory=dict(serial=195,stack=[dict(kind='journal_sync',stage='start',data={}),
                dict(kind='travel',stage='route_query_unconfirmed',data=dict(mapId=0,x=10,y=0,z=5),
                    planStart=dict(known=True,mapKnown=True,x=-30,y=0,z=5,revision='9047'))]))

    def test_failed_read_old_pose_is_archived_then_fresh_body_plans_and_moves(self):
        state=self.terminal_route_read_state()
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        out=self.bridge.evaluate(source,state)
        self.assertEqual(out['phase'],'route_read_replanning_from_fresh_pose');self.assertNotIn('action',out)
        archived=out['memory']['routeReadRecoveries'][0]
        self.assertEqual(archived['planStart']['revision'],'9047');self.assertEqual(archived['last'],state['last'])
        self.assertEqual(archived['outcome'],'read_retired_no_arrival');self.assertEqual(archived['freshPositionRevision'],'1')
        self.assertNotIn('completed',out['memory']);self.assertNotIn('planStart',out['memory']['stack'][-1])
        state['memory']=out['memory'];out=self.bridge.evaluate(source,state)
        self.assertEqual(out['action']['method'],'buddy-actions.plan_route_leg')
        self.assertEqual(out['action']['params']['expectedPositionRevision'],'1')
        with host.Store(self.folder) as store:
            runner=self.runner(store);runner.data['memory']=copy.deepcopy(state['memory']);runner.data['last']=state['last'];runner.persist()
            self.until(runner,lambda:self.count('buddy-actions.travel_to')==1)
            self.assertEqual(self.rpc.pose['x'],10);self.assertEqual(self.count('buddy-actions.release_interaction'),0)
            self.until(runner,lambda:self.count('buddy-actions.release_interaction')==1)
            self.assertFalse(runner.data['memory'].get('completed'))

    def test_failed_read_recovery_rejects_mutation_uncertainty_custody_and_wrong_body(self):
        source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
        for mode in ('mutation','pending','lease','token','moving','wrong_body','wrong_read_id','travel_destination','unknown_pose'):
            state=self.terminal_route_read_state();frame=state['memory']['stack'][-1]
            if mode=='mutation':state['last']['effect']='mutation'
            if mode=='pending':state['pending']=[dict(id='other',method='buddy-actions.travel_to',effect='mutation',outcome='pending')]
            if mode=='lease':state['observations']['actions']['interactionOwner']='exploration'
            if mode=='token':frame['token']='old-token'
            if mode=='moving':state['observations']['actions']['moving']=True
            if mode=='wrong_body':state['observations']['actions']['sessionId']='other-body'
            if mode=='wrong_read_id':frame['routeQueryId']='different-read'
            if mode=='travel_destination':frame['destination']=dict(mapId=0,x=5)
            if mode=='unknown_pose':state['observations']['actions']['position']['known']=False
            with self.subTest(mode=mode):
                out=self.bridge.evaluate(source,state)
                self.assertNotIn('action',out);self.assertNotIn('resolve',out)
                self.assertFalse(out['memory'].get('routeReadRecoveries'));self.assertFalse(out['memory'].get('completed'))

    def test_definite_read_failure_or_stale_foreign_plan_blocks_before_lease_and_cools_down(self):
        for mode in ('read_failure','foreign_body','pose_changed'):
            self.rpc=Endpoint();self.rpc.giver_x=310;self.rpc.discover()
            self.goal['params']['handIns'][0]['x']=310
            if mode=='read_failure':self.rpc.plan_error='actual_native_no_physical_route'
            original=self.rpc.call
            def call(method,params,timeout=5):
                value=original(method,params,timeout)
                if method=='buddy-actions.plan_route_leg':
                    if mode=='foreign_body':value['sessionId']='foreign'
                    if mode=='pose_changed':self.rpc.pose['revision']='6'
                return value
            self.rpc.call=call
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
                for _ in range(2):runner.tick()
                self.assertEqual(self.count('buddy-actions.plan_route_leg'),1)
                self.assertEqual(self.count('buddy-actions.acquire_interaction'),0)
                self.assertEqual(self.count('buddy-actions.travel_to'),0);self.assertFalse(store.load()['pending'])
                self.assertIn('hand_in:701',runner.data['memory']['deferredQuests'])
                if mode=='read_failure':
                    self.assertEqual(store.load()['last']['effect'],'read')
                    self.assertEqual(runner.data['memory']['lastRoutePlanError']['error'],'actual_native_no_physical_route')

    def test_plan_success_does_not_relax_unknown_travel_write_or_cleanup(self):
        self.rpc.pose['x']=-20;self.rpc.discover();original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='buddy-actions.travel_to':
                self.rpc.calls.append((method,copy.deepcopy(params)));raise host.Error('rpc_result_unconfirmed')
            return original(method,params,timeout)
        self.rpc.call=call
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:bool(runner.data['pending']))
            for _ in range(3):runner.tick()
            self.assertEqual(runner.data['phase'],'blocked_on_ambiguous_call')
            self.assertEqual(store.load()['last']['effect'],'mutation')
            self.assertEqual(self.count('buddy-actions.travel_to'),1)
            self.assertEqual(self.count('buddy-actions.release_interaction'),0)
            self.assertEqual(self.count('buddy-quests.claim_reward'),0)
            # Even an absent lease plus a known position is insufficient when
            # the selected observation omits actual native idle status evidence.
            self.rpc.lease='';runner.tick()
            self.assertEqual(len(runner.data['pending']),1)
            self.assertEqual(self.count('buddy-actions.travel_to'),1)

    def test_goal_configured_child_module_returns_to_same_guarded_parent_and_respects_run_bound(self):
        code=self.source.read_text();self.source=self.folder.parent/'composed.lua'
        self.source.write_text('local mission=(function()\n'+code+'\nend)()\n'+'''
mission.attach({handlers={resource_child=function(c,f)
    assert(f.data.marker=="from_goal")
    c.memory.childRuns=(c.memory.childRuns or 0)+1
    tasks.pop(c,{status="no_opportunity",confirmed=0})
end}})
return mission
''')
        self.goal['params']['opportunities']=[dict(kind='resource_child',params=dict(marker='from_goal'),maxRuns=1,cooldownSeconds=60)]
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            self.assertEqual(runner.data['memory']['childRuns'],1)
            self.assertEqual(runner.data['memory']['opportunityTasks']['resource_child']['status'],'no_opportunity')
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))
            self.assertEqual(self.count('buddy-quests.claim_reward'),1)
        # Complete modules exceed the JSON frame budget, but use the distinct
        # bounded source budget rather than trimming reviewed implementation.
        from profession_policy import bundle_source
        raw=(bundle_source(ROOT/'behaviors')+code+(ROOT/'behaviors/gathering.lua').read_text()
             +(ROOT/'behaviors/task-stack.lua').read_text())
        self.assertGreater(len(raw.encode()),host.MAX_INPUT)
        self.assertLess(len(raw.encode()),host.MAX_SOURCE)

    def test_full_reviewed_gathering_module_confirms_materials_then_resumes_parent_handin(self):
        from test_gathering_policy import Endpoint as ResourceEndpoint
        resource=ResourceEndpoint();resource.sid=self.rpc.sid;resource.pose=self.rpc.pose;resource.target['x']=12
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method.startswith('buddy-professions.'):
                self.rpc.calls.append((method,copy.deepcopy(params)));return resource.call(method,params,timeout)
            return original(method,params,timeout)
        self.rpc.call=call
        self.goal['allow']+=['buddy-professions.state','buddy-professions.attempt']
        self.goal['observations']['professions']=dict(method='buddy-professions.state',params={},select=['sessionId','selfGuid',
            'revision','skillsKnown','spellsKnown','skillsRevision','skills','inventoryKnown','inventoryRevision','active',
            'closing','operation','recipes','herbTargets','skinningTargets'])
        self.goal['params']['opportunities']=[dict(kind='gathering',maxRuns=1,cooldownSeconds=60,params=dict(
            resources=[dict(skillId=resource.skill,spellId=resource.spell,targetKind=resource.kind)],maxAttempts=1,
            approachDistance=40,requestPrefix='nested_fixture'))]
        from profession_policy import bundle_source
        code=self.source.read_text();self.source=self.folder.parent/'full-modules.lua'
        self.source.write_text(bundle_source(ROOT/'behaviors') +
            'local mission=(function()\n'+code+'\nend)()\nlocal child=(function()\n'+
            (ROOT/'behaviors/gathering.lua').read_text()+'\nend)()\nreturn mission.attach(child)\n')
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1,limit=20)
            self.assertEqual(self.count('buddy-professions.attempt'),1)
            self.assertEqual(runner.data['memory']['gatheringAttempts'][0]['phase'],'completed')
            self.assertEqual(runner.data['memory']['opportunityTasks']['gathering']['confirmed'],1)
            self.assertEqual(runner.data['memory']['opportunityTasks']['gathering']['status'],'gathered')
            self.assertEqual(self.count('buddy-quests.claim_reward'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_actual_descriptor_zero_choice_handin_receipt_followup_and_resume(self):
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1)
            for _ in range(3): runner.tick()
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))
            self.assertEqual(self.count('buddy-quests.claim_reward'), 1)
            claim = next(p for n, p in self.rpc.calls if n == 'buddy-quests.claim_reward')
            self.assertTrue(claim['noChoice']); self.assertNotIn('expectedItemId', claim)
        # Restart consumes saved frame/call state. No repeated reward write.
        with host.Store(self.folder) as store:
            runner = self.runner(store); self.rpc.confirm_reward()
            self.until(runner, lambda: self.rpc.accept_requested)
            self.assertIn('701', runner.data['memory']['completed'])
            for _ in range(2): runner.tick()
            self.assertNotIn('702', runner.data['memory'].get('accepted', {}))
            self.rpc.confirm_acceptance(); runner.tick()
            self.assertIn('702', runner.data['memory']['accepted'])
            self.assertFalse(runner.data['done'])
            self.assertEqual(runner.data['phase'], 'remaining_objectives_rendezvous_unknown')
            self.assertEqual(runner.data['memory']['remaining'], [dict(questId=702, inLog=True, complete=False)])
        self.assertEqual(self.count('buddy-quests.claim_reward'), 1)
        self.assertEqual(self.count('buddy-quests.accept'), 1)

    def test_single_omitted_zero_choice_and_multiple_choices_block(self):
        self.rpc.choices = [dict(itemId=9001, count=1)]
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1)
        claim = next(p for n, p in self.rpc.calls if n == 'buddy-quests.claim_reward')
        self.assertEqual(claim['expectedItemId'], 9001); self.assertNotIn('choiceIndex', claim)
        self.rpc = Endpoint(); self.rpc.discover(); self.rpc.choices = [dict(itemId=1), dict(index=1, itemId=2)]
        with host.Store(self.folder.parent / 'multiple') as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'waiting_for_deferred_quests')
            self.assertEqual(runner.data['memory']['deferredQuests']['hand_in:701']['reason'],'reward_choice_requires_selection')
            self.assertEqual(self.count('buddy-quests.claim_reward'), 0)

    def reward_catalog(self):
        self.rpc.choices=[dict(itemId=9001,count=1),dict(index=1,itemId=9002,count=3),dict(index=2,itemId=9003,count=1)]
        self.goal['params']['rewardSelection']=dict(mode='vendor_value',items={str(item):dict(itemId=item,available=True,
            sellPriceKnown=True,sellPrice=price) for item,price in ((9001,90),(9002,40),(9003,100))})

    def test_multiple_rewards_choose_actual_index_by_known_total_value_and_wait_exact_receipt(self):
        self.reward_catalog();self.rpc.fail_claim=True
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            claim=next(p for n,p in self.rpc.calls if n=='buddy-quests.claim_reward')
            self.assertEqual((claim['choiceIndex'],claim['expectedItemId']),(1,9002))
            self.assertFalse(claim.get('noChoice',False));self.assertTrue(runner.data['pending'])
            self.assertEqual(runner.data['memory']['rewardSelections']['701']['vendorValueCopper'],120)
            for _ in range(2):runner.tick()
            self.assertEqual(self.count('buddy-quests.claim_reward'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))
            self.rpc.confirm_reward();self.until(runner,lambda:'701' in runner.data['memory'].get('completed',{}))
            self.assertFalse(runner.data['pending']);self.assertIn('701',runner.data['memory']['completed'])
            self.assertEqual(self.count('buddy-quests.claim_reward'),1)

    def test_reward_metadata_unknown_or_malformed_offer_never_claims(self):
        for mode in ('missing','unavailable','price_unknown','negative','wrong_id','duplicate_index','duplicate_item','count_unknown'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();self.reward_catalog()
                items=self.goal['params']['rewardSelection']['items']
                if mode=='missing':del items['9001']
                if mode=='unavailable':items['9001']['available']=False
                if mode=='price_unknown':items['9001']['sellPriceKnown']=False
                if mode=='negative':items['9001']['sellPrice']=-1
                if mode=='wrong_id':items['9001']['itemId']=999
                if mode=='duplicate_index':self.rpc.choices[1]['index']=0
                if mode=='duplicate_item':self.rpc.choices[1]['itemId']=9001
                if mode=='count_unknown':del self.rpc.choices[1]['count']
                runner=self.runner(store);self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
                self.assertEqual(self.count('buddy-quests.claim_reward'),0)
                self.assertFalse(runner.data['memory'].get('completed'))

    def test_reward_value_tie_uses_omitted_zero_index_and_composition_catalog(self):
        self.reward_catalog();self.rpc.choices=[dict(index=2,itemId=9003,count=1),dict(itemId=9001,count=1)]
        config=self.goal['params'].pop('rewardSelection');config['items']['9001']['sellPrice']=100
        import json
        def lua(v):
            if isinstance(v,dict):return '{'+','.join('['+json.dumps(k)+']='+lua(w) for k,w in v.items())+'}'
            if isinstance(v,bool):return 'true' if v else 'false'
            return json.dumps(v)
        self.source=self.folder.parent/'composed.lua'
        self.source.write_text('local mission=(function()\n'+(ROOT/'behaviors/expedition.lua').read_text()+'\nend)()\nreturn mission.configureRewards('+lua(config)+')\n')
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            claim=next(p for n,p in self.rpc.calls if n=='buddy-quests.claim_reward')
            self.assertEqual(claim['expectedItemId'],9001);self.assertNotIn('choiceIndex',claim)
            self.assertEqual(runner.data['memory']['rewardSelections']['701']['reason'],'highest_verified_vendor_value')

    def test_shared_useful_reward_policy_claims_exact_choice_and_keeps_uncertain_receipt(self):
        self.reward_catalog()
        original_call = self.rpc.call
        def call(method, params, timeout=5):
            value = original_call(method, params, timeout)
            if method == 'buddy-world.snapshot':
                value['self'].update(classKnown=True, classId=8, levelKnown=True, level=10, raceKnown=True, raceId=1)
            return value
        self.rpc.call = call
        self.rpc.choices = [dict(itemId=6076, count=1), dict(index=4, itemId=3070, count=1)]
        items = {
            '6076': dict(itemId=6076, available=True, itemClass=4, subclass=2, inventoryType=7, armor=25,
                         allowableClass=0xffffffff, allowableRace=0xffffffff, sellPrice=100),
            '3070': dict(itemId=3070, available=True, itemClass=4, subclass=1, inventoryType=16, armor=6,
                         allowableClass=0xffffffff, allowableRace=0xffffffff, sellPrice=1),
        }
        self.goal['params']['rewardSelection'] = dict(mode='useful', items=items)
        self.rpc.fail_claim = True
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1)
            claim = next(params for method, params in self.rpc.calls if method == 'buddy-quests.claim_reward')
            self.assertEqual((claim['expectedItemId'], claim['choiceIndex'], claim['offerRevision']), (3070, 4, '3'))
            for _ in range(2):
                runner.tick()
            self.assertTrue(runner.data['pending'])
            self.assertNotIn('701', runner.data['memory'].get('completed', {}))
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            runner.tick()
            self.assertEqual(self.count('buddy-quests.claim_reward'), 1)
            self.rpc.confirm_reward()
            self.until(runner, lambda: '701' in runner.data['memory'].get('completed', {}))
            self.assertEqual(self.count('buddy-quests.claim_reward'), 1)

    def test_travel_normal_token_route_cleanup_then_fresh_giver(self):
        self.rpc.pose['x'] = -200; self.rpc.quest['nearby'] = []
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1, limit=16)
            self.assertEqual(self.rpc.lease, '')
            self.assertEqual(self.count('buddy-actions.travel_to'), 2)
            self.assertEqual(self.count('buddy-actions.acquire_interaction'),2)
            self.assertEqual(self.count('buddy-actions.release_interaction'),2)
            plans=[p for name,p in self.rpc.calls if name=='buddy-actions.plan_route_leg']
            travels=[p for name,p in self.rpc.calls if name=='buddy-actions.travel_to']
            releases=[p for name,p in self.rpc.calls if name=='buddy-actions.release_interaction']
            self.assertEqual([p['expectedPositionRevision'] for p in plans],['5','6'])
            self.assertEqual([p['x'] for p in plans],[10,10])
            self.assertEqual([p['x'] for p in travels],[-20,10])
            self.assertEqual([p['token'] for p in travels],[p['token'] for p in releases])
            self.assertEqual(len({p['token'] for p in travels}),2)
            order=[name for name,_ in self.rpc.calls if name in ('buddy-actions.plan_route_leg','buddy-actions.acquire_interaction','buddy-actions.travel_to','buddy-actions.release_interaction')]
            self.assertEqual(order,['buddy-actions.plan_route_leg','buddy-actions.acquire_interaction','buddy-actions.travel_to','buddy-actions.release_interaction']*2)
            self.assertGreaterEqual(self.count('buddy-quests.discover'), 1)
            self.assertEqual(next(p for n, p in self.rpc.calls if n == 'buddy-quests.turn_in')['npcGuid'], self.rpc.npc)

    def test_navigation_block_releases_exact_token_and_does_not_reissue_route(self):
        self.rpc.pose['x'] = -20; self.rpc.quest['nearby'] = []
        self.rpc.nav_reason = 'exploration_navigation_unavailable'
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: runner.data['phase'] == 'waiting_for_deferred_quests')
            for _ in range(3): runner.tick()
            self.assertEqual(self.rpc.lease, '')
            self.assertEqual(self.count('buddy-actions.travel_to'), 1)
            self.assertEqual(self.count('buddy-actions.release_interaction'), 1)
            self.assertEqual(self.count('buddy-quests.turn_in'), 0)

    def two_handins(self, first_entry=1234, first_x=10):
        self.rpc.quest['questLog'][1]=dict(questId=703,complete=True)
        first=self.goal['params']['handIns'][0]
        first.update(npcEntry=first_entry,x=first_x,followupQuestId=0)
        self.goal['params']['handIns'].append(dict(questId=703,npcEntry=1234,mapId=0,x=10,y=0,z=5))
        self.goal['params']['initialHandInQuestIds']=[701,703]

    def test_clean_blocked_route_defers_only_its_quest_and_other_handin_progresses_then_cooldown_survives_restart(self):
        self.two_handins(first_entry=9999,first_x=-20)
        self.rpc.nav_reason='exploration_navigation_unavailable'
        clock=1700000000.
        with patch.object(host.time,'time',side_effect=lambda:clock):
            with host.Store(self.folder) as store:
                runner=self.runner(store)
                self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1,limit=20)
                claim=next(p for name,p in self.rpc.calls if name=='buddy-quests.claim_reward')
                self.assertEqual(claim['questId'],703);self.assertFalse(self.rpc.lease)
                deferred=runner.data['memory']['deferredQuests']['hand_in:701']
                self.assertEqual(deferred['retryAfter'],clock+60)
                self.assertNotIn('701',runner.data['memory'].get('completed',{}))
                self.rpc.confirm_reward();runner.tick()
                self.assertEqual(runner.data['phase'],'waiting_for_deferred_quests')
            clock+=59
            with host.Store(self.folder) as store:
                runner=self.runner(store)
                for _ in range(3):runner.tick()
                self.assertEqual(self.count('buddy-actions.travel_to'),1)
                self.assertTrue(self.rpc.quest['questLog'][0]['complete'])
                clock+=1
                self.until(runner,lambda:self.count('buddy-actions.travel_to')==2)
                self.assertEqual(self.count('buddy-quests.claim_reward'),1)

    def test_missing_giver_or_unusable_reward_offer_does_not_starve_second_ready_handin(self):
        for mode in ('missing_giver','multiple_choices','no_reward_offer','giver_disappears_after_query'):
            with self.subTest(mode=mode):
                self.rpc=Endpoint();self.rpc.discover()
                self.goal['params']['handIns']=self.goal['params']['handIns'][:1]
                self.two_handins(first_entry=9999 if mode=='missing_giver' else 1234)
                if mode=='multiple_choices': self.rpc.choices_by_quest[701]=[dict(itemId=1),dict(index=1,itemId=2)]
                if mode=='no_reward_offer': self.rpc.no_reward_offer.add(701)
                if mode=='giver_disappears_after_query':
                    original=self.rpc.call
                    def call(method,params,timeout=5):
                        value=original(method,params,timeout)
                        if method=='buddy-quests.turn_in' and params['questId']==701:self.rpc.quest['nearby']=[]
                        return value
                    self.rpc.call=call
                with host.Store(self.folder.parent/mode) as store:
                    runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1,limit=20)
                    self.assertEqual(next(p for name,p in self.rpc.calls if name=='buddy-quests.claim_reward')['questId'],703)
                    self.assertIn('hand_in:701',runner.data['memory']['deferredQuests'])
                    self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_ambiguous_route_or_cleanup_never_skips_to_another_quest(self):
        for method in ('buddy-actions.travel_to','buddy-actions.release_interaction'):
            with self.subTest(method=method):
                self.rpc=Endpoint();self.rpc.discover();self.rpc.nav_reason='exploration_navigation_unavailable'
                self.goal['params']['handIns']=self.goal['params']['handIns'][:1]
                self.two_handins(first_entry=9999,first_x=-20)
                original=self.rpc.call
                def fail(name,params,timeout=5):
                    if name==method:
                        self.rpc.calls.append((name,copy.deepcopy(params)));raise host.Error('rpc_result_unconfirmed')
                    return original(name,params,timeout)
                self.rpc.call=fail
                with host.Store(self.folder.parent/method) as store:
                    runner=self.runner(store);self.until(runner,lambda:bool(runner.data['pending']))
                    for _ in range(3):runner.tick()
                    self.assertEqual(runner.data['phase'],'blocked_on_ambiguous_call')
                    self.assertEqual(self.count(method),1);self.assertEqual(self.count('buddy-quests.turn_in'),0)
                    self.assertFalse(runner.data['memory'].get('deferredQuests'))

    def test_blocked_followup_yields_to_ready_handin_and_not_offered_retry_is_not_a_loop(self):
        self.two_handins();self.goal['params']['handIns'][0]['followupQuestId']=702
        clock=1700000000.;original=self.rpc.call;hide_next_discovery=False
        def call(method,params,timeout=5):
            nonlocal hide_next_discovery
            value=original(method,params,timeout)
            if method=='buddy-quests.discover' and hide_next_discovery:
                self.rpc.quest['nearby']=[];hide_next_discovery=False
            if method=='buddy-quests.offer':self.rpc.quest['offer']['quests']=[]
            return value
        self.rpc.call=call
        with patch.object(host.time,'time',side_effect=lambda:clock):
            with host.Store(self.folder) as store:
                runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
                self.rpc.confirm_reward();hide_next_discovery=True
                self.until(runner,lambda:self.count('buddy-quests.claim_reward')==2,limit=20)
                self.assertIn('followup:702',runner.data['memory']['deferredQuests'])
                self.assertEqual(next(p for name,p in reversed(self.rpc.calls) if name=='buddy-quests.claim_reward')['questId'],703)
                self.rpc.confirm_reward();runner.tick();clock+=60
                self.until(runner,lambda:self.count('buddy-quests.offer')==1)
                for _ in range(4):runner.tick()
                self.assertEqual(self.count('buddy-quests.offer'),1);self.assertEqual(self.count('buddy-quests.accept'),0)
                self.assertNotIn('followup:702',runner.data['memory']['deferredQuests'])
                self.assertEqual(runner.data['phase'],'remaining_objectives_rendezvous_unknown')

    def test_exported_handlers_allow_a_nested_child_and_resume_the_same_guarded_handin(self):
        code=self.source.read_text();self.source=self.folder.parent/'derived.lua'
        self.source.write_text('local mission=(function()\n'+code+'\nend)()\n'+'''
local parent=mission.handlers.journal_sync
mission.handlers.example_child=function(c,f) tasks.pop(c,{status="child_done"}) end
mission.handlers.journal_sync=function(c,f)
    if not f.childDone then
        if f.child and f.child.status=="child_done" then
            f.child=nil;f.childDone=true;c.memory.nestedChildResumed=true
        else tasks.push(c,"example_child",{});return end
    end
    return parent(c,f)
end
return mission
''')
        with host.Store(self.folder) as store:
            runner=self.runner(store);self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            self.assertTrue(runner.data['memory']['nestedChildResumed'])
            self.assertEqual(next(p for name,p in self.rpc.calls if name=='buddy-quests.claim_reward')['questId'],701)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def lost_travel_runner(self, store):
        self.rpc.pose['x']=-20;self.rpc.discover();original=self.rpc.call;actions=self.rpc.actions
        for name in ('reason','castPending','autoAttacking','autoAttackRequested','autoAttackUnconfirmed','recovery'):
            if name not in self.goal['observations']['actions']['select']:self.goal['observations']['actions']['select'].append(name)
        def observed():return dict(actions(),reason='explicit_follow_disabled')
        self.rpc.actions=observed
        def call(method,params,timeout=5):
            value=original(method,params,timeout)
            if method=='buddy-actions.travel_to':
                self.rpc.lease=''  # Native route has ended and its token expired.
                raise host.Error('rpc_result_unconfirmed')
            return value
        self.rpc.call=call;runner=self.runner(store)
        self.until(runner,lambda:bool(runner.data['pending']))
        return runner

    def test_quiescent_unknown_navigation_is_abandoned_without_arrival_ack_or_replay(self):
        with host.Store(self.folder) as store:
            runner=self.lost_travel_runner(store);original=copy.deepcopy(runner.data['pending'][0])
            runner.tick();self.assertFalse(runner.data['pending'])
            frame=runner.data['memory']['stack'][-1]
            self.assertEqual((frame['stage'],frame['blocked']),('release','unknown_travel_abandoned'))
            row=next(r for r in runner.data['attempts'] if r['id']==original['id'])
            self.assertEqual(row['error'],original['error']);self.assertEqual(row['params'],original['params'])
            self.assertEqual(row['requestSHA256'],original['requestSHA256'])
            self.assertEqual(row['resolution']['outcome'],'navigation_abandoned_custody_absent_no_arrival')
            self.assertEqual(row['outcome'],'policy_observation_resolution')
            self.until(runner,lambda:runner.data['phase']=='waiting_for_deferred_quests')
            self.assertEqual(runner.data['memory']['deferredQuests']['hand_in:701']['reason'],'unknown_travel_abandoned')
            self.assertEqual(self.count('buddy-actions.travel_to'),1)
            self.assertEqual(self.count('buddy-actions.release_interaction'),0)
            self.assertEqual(self.count('buddy-quests.claim_reward'),0)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_resolution_tick_does_not_report_stall_or_renew_progress(self):
        with host.Store(self.folder) as store:
            runner=self.lost_travel_runner(store)
            original=copy.deepcopy(runner.data['pending'][0])
            seen={f"{f['kind']}:{f.get('data',{}).get('questId','')}:{f['stage']}":True
                  for f in runner.data['memory']['stack']}
            seen['travel::release']=True
            runner.data['memory']['progress']=dict(since=100,seen=seen,count=len(seen),
                                                  questRevision=self.rpc.quest['questLogRevision'])
            with patch.object(host.time,'time',return_value=200):runner.tick()
            self.assertEqual(runner.data['phase'],'observed_pending_resolution')
            self.assertNotIn('health',runner.data['memory'])
            self.assertEqual(runner.data['memory']['progress']['since'],100)
            self.assertEqual(self.count('buddy-actions.travel_to'),1)
            row=next(r for r in runner.data['attempts'] if r['id']==original['id'])
            for key in ('id','method','params','error','requestSHA256'):
                self.assertEqual(row[key],original[key])
            self.assertFalse(runner.data['memory'].get('completed'))
            # The same label without an actual resolution remains diagnosable.
            source='local tasks=(function()\n'+(ROOT/'behaviors/task-stack.lua').read_text()+'\nend)();\n'+self.source.read_text()
            source=source.replace('policy.decide=function(state) return progress(state,decide(state)) end',
                'policy.decide=function(state) return progress(state,{memory=state.memory,phase="observed_pending_resolution"}) end')
            out=self.bridge.evaluate(source,dict(now=201,body=dict(sessionId=self.rpc.sid,selfGuid='87'),
                memory=dict(progress=dict(since=100,seen={},count=0)),observations={},pending=[]))
            self.assertEqual(out['memory']['health']['noProgressSince'],100)

    def test_unknown_navigation_abandonment_requires_exact_current_quiescence_and_request(self):
        for mode in ('body','active_lease','motionUnconfirmed','moving','traveling','castPending','autoAttacking',
                     'recovery','token','destination','map','native_idle_missing'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();runner=self.lost_travel_runner(store);actions=self.rpc.actions
                def observed():
                    a=actions()
                    if mode=='body':a['sessionId']='other-body'
                    elif mode=='active_lease':a.update(interactionOwner='exploration',interactionLeaseRemainingMs=5000)
                    elif mode=='recovery':a['recovery']={'active':True}
                    elif mode=='native_idle_missing':a.pop('reason')
                    elif mode in ('motionUnconfirmed','moving','traveling','castPending','autoAttacking'):a[mode]=True
                    return a
                self.rpc.actions=observed
                if mode=='token':runner.data['pending'][0]['params']['token']='another-token'
                elif mode=='destination':runner.data['pending'][0]['params']['x']+=1
                elif mode=='map':runner.data['pending'][0]['params']['mapId']=1
                if mode=='body':
                    with self.assertRaisesRegex(host.Error,'body_changed'):runner.tick()
                else:runner.tick();self.assertEqual(runner.data['phase'],'blocked_on_ambiguous_call')
                self.assertEqual(len(runner.data['pending']),1)
                self.assertEqual(self.count('buddy-actions.travel_to'),1)
                self.assertEqual(self.count('buddy-actions.release_interaction'),0)
                self.assertEqual(self.count('buddy-quests.claim_reward'),0)

    def lost_release_runner(self, store):
        self.rpc.pose['x']=-20;self.rpc.discover();original=self.rpc.call
        def call(method,params,timeout=5):
            value=original(method,params,timeout)
            if method=='buddy-actions.release_interaction':raise host.Error('rpc_result_unconfirmed')
            return value
        self.rpc.call=call;runner=self.runner(store)
        self.until(runner,lambda:bool(runner.data['pending']))
        self.assertEqual(runner.data['pending'][0]['method'],'buddy-actions.release_interaction')
        return runner

    def test_lost_release_reply_resolves_only_current_absent_custody_and_parent_proceeds(self):
        with host.Store(self.folder) as store:
            runner=self.lost_release_runner(store);original=copy.deepcopy(runner.data['pending'][0])
            runner.tick();self.assertEqual(runner.data['pending'],[])
            row=next(r for r in runner.data['attempts'] if r['id']==original['id'])
            self.assertEqual(row['outcome'],'policy_observation_resolution')
            self.assertEqual(row['error'],original['error']);self.assertEqual(row['params'],original['params'])
            self.assertEqual(row['requestSHA256'],original['requestSHA256'])
            self.assertEqual(row['resolution']['path'],'position.revision')
            self.assertEqual(row['resolution']['outcome'],'custody_absent_observed_no_transport_ack')
            self.assertEqual(self.count('buddy-actions.release_interaction'),1)
            self.until(runner,lambda:self.count('buddy-quests.claim_reward')==1)
            self.assertEqual(self.count('buddy-actions.release_interaction'),1)
            self.assertNotIn('701',runner.data['memory'].get('completed',{}))

    def test_lost_release_cannot_resolve_foreign_body_active_custody_or_motion(self):
        for mode in ('session','guid','active_lease','replacement_lease','remaining_lease','moving','traveling',
                     'motionUnconfirmed','unknown_position','unknown_map','zero_revision','token','wrong_method'):
            with self.subTest(mode=mode),host.Store(self.folder.parent/mode) as store:
                self.rpc=Endpoint();self.rpc.discover();runner=self.lost_release_runner(store)
                actions=self.rpc.actions
                def observed():
                    a=actions()
                    if mode=='session':a['sessionId']='another-body'
                    elif mode=='guid':a['selfGuid']='99'
                    elif mode in ('active_lease','replacement_lease'):a.update(interactionOwner='exploration' if mode=='active_lease' else 'quests',interactionLeaseRemainingMs=1000)
                    elif mode=='remaining_lease':a['interactionLeaseRemainingMs']=1000
                    elif mode in ('moving','traveling','motionUnconfirmed'):a[mode]=True
                    elif mode=='unknown_position':a['position']['known']=False
                    elif mode=='unknown_map':a['position']['mapKnown']=False
                    elif mode=='zero_revision':a['position']['revision']='0'
                    return a
                self.rpc.actions=observed
                if mode=='token':runner.data['pending'][0]['params']['token']='another-token'
                elif mode=='wrong_method':
                    runner.data['pending'][0]['method']='buddy-actions.travel_to'
                    runner.data['memory']['stack'][-1]['waiting']['method']='buddy-actions.travel_to'
                if mode in ('session','guid'):
                    with self.assertRaisesRegex(host.Error,'body_changed'):runner.tick()
                else:
                    runner.tick();self.assertEqual(runner.data['phase'],'blocked_on_ambiguous_call')
                self.assertEqual(len(runner.data['pending']),1)
                self.assertEqual(self.count('buddy-actions.release_interaction'),1)
                self.assertEqual(self.count('buddy-quests.claim_reward'),0)

    def test_lost_claim_reply_stays_pending_until_exact_fresh_reward_receipt(self):
        self.rpc.fail_claim = True
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: bool(runner.data['pending']))
            runner.tick(); self.assertEqual(runner.data['phase'], 'blocked_on_ambiguous_call')
            self.rpc.confirm_reward()
            receipt = self.rpc.quest['lastReward']; receipt['npcGuid'] = '123'
            runner.tick(); self.assertEqual(len(runner.data['pending']), 1)
            receipt['npcGuid'] = self.rpc.npc
            runner.tick(); self.assertEqual(runner.data['pending'], [])
            self.assertEqual(runner.data['attempts'][-1]['outcome'], 'policy_observation_resolution')
            runner.tick(); self.assertIn('701', runner.data['memory']['completed'])
        self.assertEqual(self.count('buddy-quests.claim_reward'), 1)

    def test_unknown_log_dead_giver_and_no_complete_class_quest_cannot_dispatch(self):
        for mode in ('unknown_log', 'dead_giver', 'own_incomplete'):
            with self.subTest(mode=mode):
                self.rpc = Endpoint(); self.rpc.discover()
                if mode == 'unknown_log': self.rpc.quest['questLogKnown'] = False
                if mode == 'dead_giver': self.rpc.quest['nearby'][0]['creature']['alive'] = False
                if mode == 'own_incomplete': self.rpc.quest['questLog'][0]['complete'] = False
                with host.Store(self.folder.parent / mode) as store:
                    runner = self.runner(store); runner.tick()
                    self.assertEqual(self.count('buddy-quests.claim_reward'), 0)
                    self.assertEqual(self.count('buddy-quests.turn_in'), 0)

    def vendor_body(self, free=0):
        # A full backpack with one junk item, a vendor beside the body, and an
        # accepted policy whose service export ranks vendors and picks sales.
        self.auto_goal()
        self.goal['params'].update(vendorTrips=True)
        self.goal['allow'] += ['buddy-inventory.discover', 'buddy-inventory.sell', 'session.policy_service']
        self.rpc.offer_quests = []
        vendor = '17379390965227856435'
        junk = dict(bag=0, slot=3, itemGuid='4611686018427388000', entry=755, stackCount=1)
        inv = dict(sessionId=self.rpc.sid, selfGuid=self.rpc.guid, revision='5', inventoryKnown=True, inventoryRevision='7',
            copper=10, copperKnown=True, copperRevision='2',
            inventoryBags=[dict(bag=0, contentsKnown=True, slots=[dict(entry=1, itemGuid='1')] * (16 - free) + [dict()] * free)],
            items=[dict(item=junk, metadataKnown=True, safeJunkSaleEligible=True, unitSellPriceCopper=1)])
        source = ('local M={} function M.service_destination(input) '
            'if input.kind=="vendor" then return {vendors={input.candidates[1].guid}} end '
            'if #input.saleCandidates>0 then return {choice={kind="sell",source=input.saleCandidates[1],vendorGuid=input.vendors[1].guid}} end '
            'return {choice={kind="finish",phase="complete",reason="no_observed_safe_junk_sale"}} end return M')
        revision = hashlib.sha256(source.encode()).hexdigest()
        sold = []
        call = self.rpc.call
        def fake(method, params, timeout=5):
            if method == 'buddy-inventory.discover':
                self.rpc.calls.append((method, params))
                return dict(nearby=[dict(creature=dict(guid=vendor, entry=152, present=True, positionKnown=True, aliveKnown=True,
                    alive=True, mapKnown=True, mapId=0, x=self.rpc.pose['x'] + 2, y=0, z=5, npcFlags=0x180),
                    distance=2, interactable=True)], state=copy.deepcopy(inv))
            if method == 'session.policy_source':
                return dict(sessionId=self.rpc.sid, characterGuid=str(self.rpc.guid), source=source, revision=revision,
                            generation='1', sourceLimitBytes=1 << 20)
            if method == 'session.attach':
                return dict(sessionId=self.rpc.sid, characterGuid=str(self.rpc.guid), policy=dict(revision=revision, generation='1'))
            if method == 'buddy-inventory.sell':
                self.rpc.calls.append((method, copy.deepcopy(params)))
                sold.append(params); inv['items'] = []; inv['inventoryRevision'] = '8'
                inv['inventoryBags'][0]['slots'] = inv['inventoryBags'][0]['slots'][:-1] + [dict()]
                inv['operation'] = dict(requestId=params['requestId'], kind='sell', source=junk, vendorGuid=vendor,
                                        status='CONFIRMED', inventoryConfirmed=True, copperConfirmed=True, leaseReleased=True)
                return copy.deepcopy(inv)
            return call(method, params, timeout)
        self.rpc.call = fake
        return sold, vendor, junk

    def test_a_full_backpack_sells_its_junk_to_the_vendor_its_policy_picks(self):
        # Live 15 Dec: full backpacks refused quest 18's reward. A body short
        # of room sells safe junk the way its accepted policy decides.
        sold, vendor, junk = self.vendor_body(free=0)
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: sold, limit=40)
            self.assertEqual(sold[0]['vendorGuid'], vendor)
            self.assertRegex(sold[0]['requestId'], r'^[A-Za-z0-9_-]{1,64}$')  # buddy-inventory's request id bound.
            self.assertEqual(sold[0]['source']['itemGuid'], junk['itemGuid'])
            self.assertEqual((sold[0]['expectedInventoryRevision'], sold[0]['expectedUnitSellPriceCopper']), ('7', 1))
            for _ in range(10): runner.tick()
            self.assertEqual(len(sold), 1)  # Room again and no junk left: no more sales.

    def test_a_body_with_room_keeps_its_junk(self):
        sold, _, _ = self.vendor_body(free=6)
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            for _ in range(15): runner.tick()
            self.assertEqual(sold, [])
            self.assertEqual(self.count('buddy-inventory.discover'), 1)  # One look a minute.

    def test_stale_cached_giver_is_refreshed_and_actual_spawn_guid_is_used(self):
        old_guid = self.rpc.npc
        original = self.rpc.call
        def fresh_spawn(method, params, timeout=5):
            if method == 'buddy-quests.discover': self.rpc.npc = str(int(old_guid) + 1)
            return original(method, params, timeout)
        self.rpc.call = fresh_spawn
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1)
        self.assertEqual(self.count('buddy-quests.discover'), 1)
        self.assertTrue(all(p['npcGuid'] == self.rpc.npc for n, p in self.rpc.calls if n in ('buddy-quests.turn_in', 'buddy-quests.claim_reward')))

    def test_transport_or_foreign_reward_receipt_never_counts_as_completion(self):
        with host.Store(self.folder) as store:
            runner = self.runner(store)
            self.until(runner, lambda: self.count('buddy-quests.claim_reward') == 1)
            self.rpc.confirm_reward(); good = copy.deepcopy(self.rpc.quest['lastReward'])
            for key, value in [('questId', 999), ('npcGuid', '999'), ('offerRevision', '99'),
                               ('baselineLogRevision', '99'), ('confirmedLogRevision', '1'),
                               ('serverRewardObserved', False), ('logRemovalConfirmed', False), ('status', 'REWARD_REQUESTED')]:
                self.rpc.quest['lastReward'] = dict(good, **{key: value})
                runner.tick()
                self.assertNotIn('701', runner.data['memory'].get('completed', {}))
                self.assertEqual(self.count('buddy-quests.claim_reward'), 1)
            self.rpc.quest['lastReward'] = good; runner.tick()
            self.assertIn('701', runner.data['memory']['completed'])


if __name__ == '__main__': unittest.main()
