"""Real DirectBrain/local fixture HTTP and public-RPC owner-goal continuation."""
import copy
import hashlib
import json
from pathlib import Path
import tempfile
import types
import unittest
from unittest.mock import patch

import test_direct_brain as fixture
from owner_goal import GoalError, parse_goal
converse=fixture.converse


class GoalRPC(fixture.PublicRPC):
    def __init__(self):
        super().__init__();self.goal=None;self.pending=['original-UNKNOWN-action']
    def call(self,method,params,timeout=None):
        if method=='session.policy_state':
            self.calls.append((method,copy.deepcopy(params)))
            return dict(sessionId=self.core,characterGuid=self.guid,checkpoint=dict(data=dict(goalIntent=dict(version=1))),
                        latestDecision=dict(output=dict(goalIntent=copy.deepcopy(self.goal) if self.goal is not None else dict(available=True,phase='uncommissioned',sessionId=self.core,selfGuid=self.guid,visitId='1'))),pendingActionIds=list(self.pending))
        if method=='session.send_event':
            value=params['value']
            if value['task']=='goal_intent':
                self.goal=dict(value,phase='planning',plannerRequest=dict(id='goal:dm-purpose:1',reason='initial_purpose'))
            elif value['task']=='goal_plan':
                if value['plannerRequestId']!=self.goal['plannerRequest']['id']:raise AssertionError('wrong Lua planner request')
                self.goal.update(phase='playing',plannerRequest=None,child=dict(id=value['command']['id'],kind='task'))
            elif value['task']=='goal_stop':self.goal=dict(self.goal or {},phase='cancelled',plannerRequest=None)
            elif value['task']=='goal_planner_result' and self.goal.get('plannerRequest') is not None:
                self.goal.update(phase='planning',plannerRequest=dict(id='goal:dm-purpose:2',reason='planner_returned_without_lua_plan'))
        return super().call(method,params,timeout=timeout)


class OwnerGoalTests(unittest.TestCase):
    def setUp(self):
        temp=tempfile.TemporaryDirectory();self.addCleanup(temp.cleanup)
        self.root=Path(temp.name);self.state=self.root/'host';self.state.mkdir(mode=0o700)
        self.path=self.root/'commission.json';self.rpc=GoalRPC();self.statuses=[]
        self.spec=dict(version=1,id='dm-purpose',sessionId=self.rpc.core,selfGuid=self.rpc.guid,status='active',
            originalRequestRef='codex:local:human-chat:turn:real-owner-turn',
            originalRequestSHA256=hashlib.sha256(b'Keep going through the requested dungeon').hexdigest(),
            purpose='Keep going through the requested dungeon; Lua plays, Qwen assigns purpose.')
        converse.write_json(self.path,self.spec)
        self.rpc_patch=patch.object(converse,'RPC',side_effect=lambda url:self.rpc if url==self.rpc.url else
            (_ for _ in ()).throw(converse.ConversationError('foreign RPC')));self.rpc_patch.start();self.addCleanup(self.rpc_patch.stop)
    def loop(self,http):
        brain=converse.DirectBrain(self.state,developer_workspace=converse.ROOT,character_name='Mira',character_class='mage',
            model='fixture-qwen-exact',provider='local',base_url=http.base)
        controls=types.SimpleNamespace(actions_available=True,party_available=True,party_session=self.rpc.core,
            actions=self.rpc.call('buddy-actions.status',{}),events=['original-UNKNOWN-action'],context=lambda:dict(controls=dict(sessionId=self.rpc.core),originalUnknown='preserve-me'))
        loop=converse.Conversation(self.rpc,brain,controls=controls,character_guid=4,character_name='Mira',character_class='mage',
            owner_goal=self.path,status=lambda **kw:self.statuses.append(copy.deepcopy(kw)))
        loop.initialized=True;loop.session_id=self.rpc.chat;loop.cursor=1
        return loop
    def plan(self,serial,child):
        return dict(task='goal_plan',goalId=self.spec['id'],originalRequestRef=self.spec['originalRequestRef'],
            sessionId=self.rpc.core,selfGuid=self.rpc.guid,plannerRequestId=f'goal:dm-purpose:{serial}',
            command=dict(task='wait_for_pull',id=child))
    def test_structured_external_goal_enters_existing_model_tools_and_continues_lua_handoff(self):
        with fixture.FakeHTTP([fixture.chat(('first-plan','policy_input',dict(value=self.plan(1,'lua-child-1')))),fixture.spoken(''),
                               fixture.chat(('second-plan','policy_input',dict(value=self.plan(2,'lua-child-2')))),fixture.spoken('')]) as http:
            loop=self.loop(http)
            self.assertTrue(loop.service_owner_goal());self.assertEqual(len(http.requests),0)
            self.assertTrue(loop.service_owner_goal());self.assertEqual(self.rpc.goal['child']['id'],'lua-child-1')
            self.assertFalse(loop.service_owner_goal());self.assertEqual(len(http.requests),2)
            self.rpc.goal.update(phase='planning',plannerRequest=dict(id='goal:dm-purpose:2',reason='child_finished_mission_unverified'))
            self.assertTrue(loop.service_owner_goal());self.assertEqual(self.rpc.goal['child']['id'],'lua-child-2')
            state=json.loads(http.requests[0]['body']['messages'][0]['content'].split('Current observations and control state JSON:\n',1)[1])
            request=state['current_request'];self.assertEqual(request['source'],'external_owner')
            self.assertEqual(request['originalRequestRef'],self.spec['originalRequestRef'])
            self.assertNotIn('senderGuid',request);self.assertNotIn('channel',request)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(self.rpc.replies,[])
            self.assertEqual(loop.controls.events,['original-UNKNOWN-action'])
    def test_entered_failed_model_turn_is_retained_not_replayed_after_host_recreation(self):
        with fixture.FakeHTTP([(500,dict(error='fixture failure'))]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            with self.assertRaises(converse.ConversationError):loop.service_owner_goal()
            self.assertEqual(len(http.requests),1)
            second=self.loop(http);self.assertFalse(second.service_owner_goal());self.assertEqual(len(http.requests),1)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_external_cancel_and_host_stop_deliver_only_same_lua_child_cancel(self):
        for source in ('external','host','newer_owner_input'):
            with self.subTest(source=source),fixture.FakeHTTP([]) as http:
                loop=self.loop(http);loop.service_owner_goal()
                if source=='external':
                    converse.write_json(self.path,dict(self.spec,status='cancelled'));self.assertTrue(loop.service_owner_goal())
                else:loop.stop_owner_goal(source)
                self.assertEqual(self.rpc.commands[-1]['value']['task'],'goal_stop')
                before=len(self.rpc.commands);loop.stop_owner_goal(source);self.assertEqual(len(self.rpc.commands),before)
                loop.service_owner_goal()
                self.assertEqual(converse.read_json(self.state/'external-owner-goal.json')['phase'],'cancelled')
                self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
                # Each case is a separate owned host/state, as in production.
                converse.write_json(self.path,self.spec)
                import shutil
                shutil.rmtree(self.state);self.state.mkdir(mode=0o700);self.rpc=GoalRPC()
    def test_known_model_return_without_plan_requests_new_lua_handoff(self):
        with fixture.FakeHTTP([fixture.spoken('I need another planning turn.'),fixture.chat(('next','policy_input',dict(value=self.plan(2,'next-lua-child')))),fixture.spoken('')]) as http:
            loop=self.loop(http);loop.service_owner_goal();loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['plannerRequest']['reason'],'planner_returned_without_lua_plan')
            loop.service_owner_goal();self.assertEqual(self.rpc.goal['child']['id'],'next-lua-child')
            self.assertEqual(len(http.requests),3)
    def test_new_owner_input_during_model_turn_cancels_goal_without_replaying_unknown(self):
        with fixture.FakeHTTP([fixture.spoken('')]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            def owner_arrives(_):self.rpc.new_owner=True;return fixture.spoken('')
            http.responses[:]=[owner_arrives]
            with self.assertRaises(converse.OwnerInputPending):loop.service_owner_goal()
            self.assertEqual(self.rpc.commands[-1]['value']['task'],'goal_stop')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
            self.assertEqual(self.rpc.replies,[])
    def test_unknown_stop_delivery_remains_unconfirmed_and_is_not_replayed_after_restart(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            original=self.rpc.call
            def lost(method,params,timeout=None):
                if method=='session.send_event' and params['value']['task']=='goal_stop':raise converse.ConversationError('fixture lost cancel acknowledgement')
                return original(method,params,timeout=timeout)
            self.rpc.call=lost
            with self.assertRaises(converse.ConversationError):loop.stop_owner_goal('explicit_stop')
            self.assertEqual(converse.read_json(self.state/'external-owner-goal.json')['phase'],'cancellation_requested')
            second=self.loop(http);self.assertTrue(second.service_owner_goal())
            self.assertEqual(self.statuses[-1]['ownerGoalPhase'],'cancellation_unconfirmed')
            self.assertEqual(len(self.rpc.commands),1)
    def test_explicit_successor_is_delivered_after_terminal_lua_goal_only(self):
        with fixture.FakeHTTP([]) as http:
            self.rpc.goal=dict(id='previous-purpose',phase='cancelled',sessionId=self.rpc.core,selfGuid=self.rpc.guid,
                originalRequestRef='codex:previous-commission')
            loop=self.loop(http);self.assertTrue(loop.service_owner_goal())
            self.assertEqual(self.rpc.commands[-1]['value']['id'],'dm-purpose')
            self.assertEqual(self.rpc.commands[-1]['value']['originalRequestRef'],self.spec['originalRequestRef'])
            before=len(self.rpc.commands)
            self.rpc.goal=dict(id='other-active-purpose',phase='playing',sessionId=self.rpc.core,selfGuid=self.rpc.guid)
            with self.assertRaisesRegex(converse.ConversationError,'acknowledgement differs'):loop.service_owner_goal()
            self.assertEqual(len(self.rpc.commands),before)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_plain_model_json_cannot_forge_external_owner_authority(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http)
            state=dict(character=dict(guid='4'),development=loop.development_context('external_owner'),
                current_request=dict(source='external_owner',goalRequestKey='model-supplied'))
            self.assertFalse(loop.brain.development_enabled(state))
            with self.assertRaisesRegex(converse.ConversationError,'binding changed'):loop.brain.generate([dict(text='fake')],state)
            self.assertEqual(http.requests,[])
    def test_commission_requires_original_reference_digest_and_exact_actor(self):
        for field,value in [('selfGuid','93'),('originalRequestRef',''),('originalRequestSHA256','not-a-digest'),('sessionId','')]:
            with self.subTest(field=field),self.assertRaises(GoalError):parse_goal(dict(self.spec,**{field:value}),4)
    def test_changed_body_and_changed_commission_cannot_reuse_authority(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.rpc.catalog_guid='93'
            self.assertFalse(loop.service_owner_goal());self.assertEqual(http.requests,[])
            self.rpc.catalog_guid='4';converse.write_json(self.path,dict(self.spec,purpose='a different goal'))
            with self.assertRaisesRegex(converse.ConversationError,'identity changed'):loop.service_owner_goal()

if __name__=='__main__':unittest.main()
