"""Same DirectBrain and durable journals, fixture HTTP/RPC only."""
import copy
import fcntl
import json
import os
import uuid
import unittest
import owner_inbox as inbox
import test_owner_goal as goal_fixture
fixture=goal_fixture.fixture
converse=fixture.converse


class FeedbackRPC(goal_fixture.GoalRPC):
    def call(self,method,params,timeout=None):
        if method=='session.send_event' and params['value']['task']=='goal_feedback':
            value=params['value'];self.goal.update(phase='planning',feedback=dict(id=value['feedbackId'],sequence=value['feedbackSequence']),
                plannerRequest=dict(id='goal:dm-purpose:2',reason='external_owner_feedback'))
        return super().call(method,params,timeout=timeout)


class OwnerInboxConversationTests(unittest.TestCase):
    setUp=goal_fixture.OwnerGoalTests.setUp
    plan=goal_fixture.OwnerGoalTests.plan
    def loop(self,http):
        self.rpc=FeedbackRPC()
        loop=goal_fixture.OwnerGoalTests.loop(self,http)
        self.host_lock=open(self.state/'lock','w+');os.chmod(self.state/'lock',0o600)
        fcntl.flock(self.host_lock,fcntl.LOCK_EX);self.addCleanup(self.host_lock.close)
        loop.owner_inbox_enabled=True
        def status(**kw):
            self.statuses.append(copy.deepcopy(kw))
            converse.write_json(self.state/'status.json',dict(converse.read_json(self.state/'status.json'),**kw))
        loop._status_callback=status;loop.status(phase='listening')
        return loop
    def submit(self,text):return inbox.submit_prompt(self.state,text,str(uuid.uuid4()),self.rpc.core)
    def test_feedback_reaches_same_model_verbatim_and_natural_reply_is_visible(self):
        text='Please explain your next goal.\n  Keep my exact feedback.'
        with fixture.FakeHTTP([fixture.chat(('new-plan','policy_input',dict(value=self.plan(1,'feedback-child')))),fixture.spoken('I will hold here and inspect the next goal.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();receipt=self.submit(text)
            self.assertTrue(loop.service_owner_goal())
            self.assertEqual(self.rpc.goal['child']['id'],'feedback-child')
            payload=json.dumps(http.requests[0]['body'],ensure_ascii=False)
            self.assertIn(text.replace('\n','\\n'),payload)
            self.assertNotIn('senderGuid',json.dumps(http.requests[0]['body']['messages'][0]))
            view=inbox.public_view(self.state)
            self.assertEqual(view['messages'][0]['status'],'processed')
            self.assertEqual(view['messages'][1]['replyTo'],receipt['requestId'])
            self.assertIn('hold here',view['messages'][1]['text'])
            self.assertEqual(self.rpc.replies,[]);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_new_feedback_interrupts_original_turn_without_stop_or_old_tool_replay(self):
        received=[]
        def owner_arrives(_):
            received.append(self.submit('New owner feedback takes priority.'))
            return fixture.chat(('never-run-old-tool','policy_input',dict(value=self.plan(1,'old-child'))))
        with fixture.FakeHTTP([owner_arrives,fixture.chat(('fresh-tool','policy_input',dict(value=self.plan(1,'new-child')))),fixture.spoken('Using your new feedback.')]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            with self.assertRaises(converse.OwnerInputPending):loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['phase'],'planning')
            self.assertFalse(any(row['value']['task'] in ('goal_stop','goal_plan') for row in self.rpc.commands))
            original=list((self.state/'external-goal-turns').rglob('*.json'))
            self.assertTrue(any(any(row.get('outcome')=='unknown' for row in converse.read_json(path).get('claims',[])) for path in original))
            loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['child']['id'],'new-child')
            self.assertEqual(len(http.requests),3);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
    def test_console_reply_never_requires_a_goal_feedback_delivery(self):
        with fixture.FakeHTTP([fixture.spoken('I hear the owner without a Lua acknowledgement.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('Observe this once.')
            original=self.rpc.call;attempts=[]
            def unavailable(method,params,timeout=None):
                if method=='session.send_event' and params['value']['task']=='goal_feedback':
                    self.assertEqual(len(http.requests),1)
                    self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
                    attempts.append(copy.deepcopy(params));raise converse.ConversationError('fixture unavailable Lua delivery')
                return original(method,params,timeout=timeout)
            self.rpc.call=unavailable
            self.assertTrue(loop.service_owner_goal());self.assertEqual(len(attempts),1);self.assertEqual(len(http.requests),1)
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_completion_disables_submission_and_marks_only_queued_feedback_undelivered(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            entered=self.submit('Original entered human request')
            inbox.mark(self.state,loop.inbox_binding(),[entered['requestId']],'processing','original-turn')
            queued=self.submit('Not entered before completion')
            self.rpc.goal.update(phase='completing',plannerRequest=None)
            self.assertFalse(loop.service_owner_goal())
            messages=inbox.public_view(self.state)['messages']
            self.assertEqual([r['status'] for r in messages],['processing','undelivered'])
            with self.assertRaisesRegex(inbox.InboxError,'not_accepting'):self.submit('Too late')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(http.requests,[])
    def test_terminal_state_on_host_recreation_does_not_accept_or_strand_queued_prompts(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('Not consumed before terminal checkpoint')
            path=self.state/'external-owner-goal.json'
            converse.write_json(path,dict(converse.read_json(path),phase='cancelled'))
            loop.status(phase='listening')
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'undelivered')
            with self.assertRaisesRegex(inbox.InboxError,'not_accepting'):self.submit('New feedback after terminal state')
            self.assertFalse(loop.service_owner_goal());self.assertEqual(http.requests,[])
    def test_actual_model_context_tool_timeline_and_provider_usage_reach_console(self):
        first=fixture.chat(('observed-plan','policy_input',dict(value=self.plan(1,'observed-child'))))
        first['choices'][0]['message']['reasoning_content']='Provider-supplied reasoning for this local model.'
        first['usage']=dict(prompt_tokens=11,completion_tokens=5,total_tokens=16)
        second=fixture.spoken('Public answer after the actual tool result.')
        second['usage']=dict(prompt_tokens=13,completion_tokens=2,total_tokens=15)
        with fixture.FakeHTTP([first,second]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('Actual owner context question.')
            loop.service_owner_goal()
            view=inbox.public_view(self.state);run=view['run'];kinds=[r['kind'] for r in run['timeline']]
            for kind in ('provider_request','provider_reasoning','provider_usage','tool_start','tool_end','run_end'):self.assertIn(kind,kinds)
            self.assertEqual(run['phase'],'completed')
            self.assertEqual(run['usage']['lastRequest']['inputTokens'],13)
            self.assertEqual(run['usage']['turnTotals']['inputTokens'],24)
            self.assertEqual(run['usage']['turnTotals']['outputTokens'],7)
            self.assertIsNone(run['context']['limits']['contextCapacityTokens'])
            pages=[];offset=0
            while True:
                page=inbox.public_context(self.state,run['id'],offset,65536);pages.append(page['text'])
                if not page['hasMore']:break
                offset=page['nextOffset']
            actual=''.join(pages)
            self.assertIn('Actual owner context question.',actual);self.assertIn('preserve-me',actual)
            status=converse.read_json(self.state/'status.json')
            self.assertEqual(status['brainProgress']['api']['usage']['prompt_tokens'],24)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(self.rpc.replies,[])
    def test_diagnostic_failure_cannot_veto_or_replay_an_actual_model_tool(self):
        class UnavailableDisplay:
            def start(self,*args):pass
            def emit(self,*args):raise OSError('fixture unavailable display')
        with fixture.FakeHTTP([fixture.chat(('still-entered','policy_input',dict(value=self.plan(1,'still-plays')))),fixture.spoken('Still completed.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();loop.owner_run=UnavailableDisplay()
            loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['child']['id'],'still-plays')
            self.assertEqual(len(http.requests),2);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
            self.assertEqual(converse.read_json(self.state/'status.json')['ownerRunError'],'diagnostic_publication_unavailable')
    def test_console_feedback_reaches_same_model_when_lua_goal_output_is_unavailable(self):
        for mode in ('held_output','missing_handler','read_failure','empty_goal','partial_goal','blank_fields'):
            with self.subTest(mode=mode),fixture.FakeHTTP([fixture.spoken('I can inspect and repair while Lua is held.')]) as http:
                loop=self.loop(http);original=self.rpc.call
                def held(method,params,timeout=None):
                    if method=='session.policy_state':
                        if mode=='read_failure':raise converse.ConversationError('fixture unavailable Lua observation')
                        data={} if mode=='missing_handler' else dict(goalIntent=dict(version=1))
                        goal_output={} if mode=='empty_goal' else dict(id=self.spec['id'],phase='cancelled') if mode=='partial_goal' else dict(id='',sessionId='',selfGuid='')
                        output=dict(goalIntent=goal_output) if mode in ('empty_goal','partial_goal','blank_fields') else dict(phase='gm_recovery_hold')
                        return dict(sessionId=self.rpc.core,characterGuid=self.rpc.guid,checkpoint=dict(data=data),latestDecision=dict(output=output),pendingActionIds=list(self.rpc.pending))
                    return original(method,params,timeout=timeout)
                self.rpc.call=held
                receipt=self.submit('Can you still hear me while the policy is held?')
                self.assertTrue(loop.service_owner_goal());self.assertEqual(len(http.requests),1)
                self.assertIn('Can you still hear me while the policy is held?',json.dumps(http.requests[0]['body']))
                self.assertEqual(inbox.public_view(self.state)['messages'][0]['id'],receipt['requestId'])
                self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
                self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(self.rpc.commands,[])
                self.host_lock.close()
                import shutil
                shutil.rmtree(self.state);self.state.mkdir(mode=0o700)
    def test_console_feedback_still_rejects_known_foreign_lua_goal(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            self.rpc.goal.update(id='known-different-commission')
            self.submit('Do not overwrite a positively different commission.')
            with self.assertRaisesRegex(converse.ConversationError,'differs'):loop.service_owner_goal()
            self.assertEqual(http.requests,[]);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_unavailable_lua_does_not_replay_an_entered_console_turn(self):
        with fixture.FakeHTTP([(500,dict(error='fixture model failure'))]) as http:
            loop=self.loop(http);original=self.rpc.call
            def held(method,params,timeout=None):
                if method=='session.policy_state':return dict(sessionId=self.rpc.core,characterGuid=self.rpc.guid,checkpoint=dict(data={}),latestDecision=dict(output={}))
                return original(method,params,timeout=timeout)
            self.rpc.call=held;self.submit('Original console input, once.')
            with self.assertRaises(converse.ConversationError):loop.service_owner_goal()
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'unknown')
            self.assertFalse(loop.service_owner_goal());self.assertEqual(len(http.requests),1)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_console_feedback_never_uses_a_replacement_policy_actor(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);original=self.rpc.call
            def replaced(method,params,timeout=None):
                if method=='session.policy_state':return dict(sessionId='aw-replaced',characterGuid=self.rpc.guid,checkpoint=dict(data={}),latestDecision=dict(output={}))
                return original(method,params,timeout=timeout)
            self.rpc.call=replaced;self.submit('Do not cross the actor boundary.')
            with self.assertRaisesRegex(converse.ConversationError,'body changed'):loop.service_owner_goal()
            self.assertEqual(http.requests,[]);self.assertEqual(self.rpc.commands,[])
    def test_two_original_prompt_ids_bypass_retained_prior_planner_without_replay(self):
        with fixture.FakeHTTP([fixture.spoken('I received both original owner messages.')]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            original_key=converse.request_key(loop.owner_goal,'goal:dm-purpose:1')
            folder=self.state/'external-goal-turns'
            self.assertEqual(converse.reserve_mission_fault(folder,4,self.rpc.url,original_key),'reserved')
            converse.finish_mission_fault(folder,4,self.rpc.url,original_key,'not_started')
            ids=['c149ed82-b8ea-4d0c-a00a-6d8b0201e313','6a2b53cf-93da-4e98-a4a9-c809982715ad']
            for number,request_id in enumerate(ids):inbox.submit_prompt(self.state,'Synthetic queued owner text '+str(number),request_id,self.rpc.core)
            self.assertTrue(loop.service_owner_goal());self.assertEqual(len(http.requests),1)
            prompts=[r for r in inbox.public_view(self.state)['messages'] if r['role']=='user']
            self.assertEqual([r['id'] for r in prompts],ids);self.assertEqual([r['status'] for r in prompts],['processed','processed'])
            claims=[r for file in folder.rglob('*.json') for r in converse.read_json(file).get('claims',[])]
            self.assertEqual(next(r for r in claims if r['key']==original_key)['outcome'],'not_started')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def retained_planner(self,loop):
        key=converse.request_key(loop.owner_goal,'goal:dm-purpose:1')
        folder=self.state/'external-goal-turns'
        self.assertEqual(converse.reserve_mission_fault(folder,4,self.rpc.url,key),'reserved')
        converse.finish_mission_fault(folder,4,self.rpc.url,key,'unknown')
        return key
    def test_known_returned_owner_feedback_advances_fresh_lua_planner_without_replaying_unknown(self):
        with fixture.FakeHTTP([fixture.spoken('Known owner reply.'),fixture.chat(('next-plan','policy_input',dict(value=self.plan(2,'fresh-child')))),fixture.spoken('Fresh continuation.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();old=self.retained_planner(loop)
            receipt=self.submit('Continue the same purpose after answering.')
            loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['plannerRequest']['id'],'goal:dm-purpose:2')
            self.assertEqual(self.rpc.goal['feedback']['id'],receipt['requestId'])
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
            loop.service_owner_goal();self.assertEqual(self.rpc.goal['child']['id'],'fresh-child')
            rows=converse.mission_fault_attempts(self.state/'external-goal-turns',4,self.rpc.url)
            self.assertEqual(next(r for r in rows if r['key']==old)['outcome'],'unknown')
            self.assertEqual(len(http.requests),3);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_already_returned_f29_prompt_reconciles_one_metadata_handoff(self):
        with fixture.FakeHTTP([fixture.spoken('Already returned owner reply.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();old=self.retained_planner(loop)
            receipt=self.submit('Original completed owner input.')
            handoff=loop.handoff_returned_owner_feedback;loop.handoff_returned_owner_feedback=lambda output=None:False
            loop.service_owner_goal();self.assertEqual(self.rpc.goal['plannerRequest']['id'],'goal:dm-purpose:1')
            loop.handoff_returned_owner_feedback=handoff
            self.assertTrue(loop.service_owner_goal())
            self.assertEqual(self.rpc.goal['plannerRequest']['id'],'goal:dm-purpose:2')
            before=len(self.rpc.commands)
            self.assertFalse(handoff(self.rpc.goal));self.assertEqual(len(self.rpc.commands),before)
            key=converse.request_key(loop.owner_goal,'feedback-returned:'+receipt['requestId'])
            deliveries=converse.mission_fault_attempts(self.state/'external-goal-deliveries',4,self.rpc.url)
            self.assertEqual(next(r for r in deliveries if r['key']==key)['outcome'],'model_returned')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_unknown_metadata_delivery_never_undoes_known_reply_or_replays_after_recreation(self):
        with fixture.FakeHTTP([fixture.spoken('A known returned conversation.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.retained_planner(loop)
            child=self.active_child_without_planner('playing')
            receipt=self.submit('Keep this known conversation result.')
            original=self.rpc.call;attempts=[]
            def lost(method,params,timeout=None):
                if method=='session.send_event' and params['value']['task']=='goal_feedback':
                    attempts.append(copy.deepcopy(params));raise converse.ConversationError('fixture lost metadata reply')
                return original(method,params,timeout=timeout)
            self.rpc.call=lost;loop.service_owner_goal()
            self.assertEqual(len(attempts),1);self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
            returned_key=converse.request_key(loop.owner_goal,'owner-inbox:'+receipt['requestId'])
            rows=converse.mission_fault_attempts(self.state/'external-goal-turns',4,self.rpc.url)
            self.assertEqual(next(r for r in rows if r['key']==returned_key)['outcome'],'model_returned')
            goal=copy.deepcopy(self.rpc.goal);self.host_lock.close();second=self.loop(http);self.rpc.goal=goal
            self.assertFalse(second.service_owner_goal());self.assertEqual(len(http.requests),1)
            self.assertEqual(self.rpc.commands,[])
            self.assertEqual(self.rpc.goal['child'],child)
            self.assertEqual(len(attempts),1);self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_processed_prompt_without_matching_known_model_return_cannot_create_handoff(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.retained_planner(loop)
            receipt=self.submit('Only journal metadata is insufficient.')
            inbox.mark(self.state,loop.inbox_binding(),[receipt['requestId']],'processed','unproven-turn')
            before=len(self.rpc.commands)
            self.assertFalse(loop.service_owner_goal());self.assertEqual(len(self.rpc.commands),before)
            self.assertEqual(http.requests,[])
    def active_child_without_planner(self,phase):
        child=dict(id='original-blocked-go-to',kind='task',observedPhase='blocked')
        self.rpc.goal.update(phase=phase,plannerRequest=None,child=copy.deepcopy(child))
        return child
    def assert_completed_feedback_hands_back_active_child(self,phase):
        with fixture.FakeHTTP([fixture.spoken('Known completed owner feedback.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();child=self.active_child_without_planner(phase)
            receipt=self.submit('Inspect the existing blocked child and continue.')
            self.assertTrue(loop.service_owner_goal())
            self.assertEqual(self.rpc.goal.get('feedback',{}).get('id'),receipt['requestId'])
            self.assertEqual(self.rpc.goal['child'],child)
            self.assertEqual(self.rpc.goal['plannerRequest']['id'],'goal:dm-purpose:2')
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(len(http.requests),1)
    def test_completed_feedback_hands_back_playing_child_without_native_planner(self):
        self.assert_completed_feedback_hands_back_active_child('playing')
    def test_completed_feedback_hands_back_awaiting_child_without_native_planner(self):
        self.assert_completed_feedback_hands_back_active_child('awaiting_child_observation')
    def assert_feedback_handoff_requires_exact_identity_and_inbox_sequence(self,mismatch):
        with fixture.FakeHTTP([fixture.spoken('Known returned owner input.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();child=self.active_child_without_planner('playing')
            receipt=self.submit('A new input must reach the existing child without replay.')
            self.rpc.goal['feedback']=dict(
                id=receipt['requestId'] if mismatch=='same_id_higher_sequence' else 'retained-feedback',
                sequence=str(receipt['sequence']) if mismatch=='different_id_same_sequence' else '81400')
            self.assertTrue(loop.service_owner_goal())
            handoffs=[row['value'] for row in self.rpc.commands if row['value']['task']=='goal_feedback']
            self.assertEqual(len(handoffs),1)
            self.assertEqual(handoffs[0]['feedbackId'],receipt['requestId'])
            self.assertEqual(handoffs[0]['feedbackSequence'],str(receipt['sequence']))
            self.assertEqual(self.rpc.goal['child'],child)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
            before=len(self.rpc.commands)
            self.assertFalse(loop.handoff_returned_owner_feedback(self.rpc.goal))
            self.assertEqual(len(self.rpc.commands),before)
            self.assertEqual(len(http.requests),1)
    def test_feedback_handoff_different_id_higher_sequence(self):
        self.assert_feedback_handoff_requires_exact_identity_and_inbox_sequence('different_id_higher_sequence')
    def test_feedback_handoff_same_id_wrong_sequence(self):
        self.assert_feedback_handoff_requires_exact_identity_and_inbox_sequence('same_id_higher_sequence')
    def test_feedback_handoff_different_id_same_sequence(self):
        self.assert_feedback_handoff_requires_exact_identity_and_inbox_sequence('different_id_same_sequence')
    def test_idle_recreation_reconciles_latest_processed_feedback_without_planner_or_replay(self):
        with fixture.FakeHTTP([fixture.spoken('First known reply.'),fixture.spoken('Latest known reply.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();child=self.active_child_without_planner('playing')
            handoff=loop.handoff_returned_owner_feedback;loop.handoff_returned_owner_feedback=lambda output=None:False
            first=self.submit('Earlier completed owner message.');loop.service_owner_goal()
            latest=self.submit('Latest completed owner message.');loop.service_owner_goal()
            self.rpc.goal['feedback']=dict(id=first['requestId'],sequence=str(first['sequence']))
            goal=copy.deepcopy(self.rpc.goal);self.host_lock.close()
            second=self.loop(http);self.rpc.goal=goal
            self.assertIsNone(second.owner_goal_turn)
            self.assertTrue(second.service_owner_goal())
            self.assertEqual(self.rpc.goal['feedback']['id'],latest['requestId'])
            self.assertEqual(self.rpc.goal['feedback']['sequence'],str(latest['sequence']))
            self.assertEqual(self.rpc.goal['child'],child)
            self.assertEqual(len(http.requests),2)
            before=len(self.rpc.commands);self.assertFalse(second.handoff_returned_owner_feedback(self.rpc.goal))
            self.assertEqual(len(self.rpc.commands),before)
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
    def test_idle_no_planner_handoff_never_revives_completing_or_canceled_goal(self):
        with fixture.FakeHTTP([fixture.spoken('Known reply before completion or stop.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.active_child_without_planner('playing')
            loop.handoff_returned_owner_feedback=lambda output=None:False
            self.submit('Original known returned owner input.');loop.service_owner_goal()
            del loop.handoff_returned_owner_feedback
            self.rpc.goal['phase']='completing'
            before=len(self.rpc.commands);self.assertFalse(loop.service_owner_goal())
            self.assertEqual(len(self.rpc.commands),before)
            self.rpc.goal['phase']='playing'
            converse.write_json(self.path,dict(self.spec,status='cancelled'))
            self.assertTrue(loop.service_owner_goal())
            self.assertEqual(self.rpc.commands[-1]['value']['task'],'goal_stop')
            self.assertFalse(any(row['value']['task']=='goal_feedback' for row in self.rpc.commands))
            self.assertEqual(self.rpc.pending,['original-UNKNOWN-action']);self.assertEqual(len(http.requests),1)
    def test_explicit_cancel_cannot_be_revived_by_feedback(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('New feedback must not revive a canceled purpose.')
            loop.stop_owner_goal('explicit_owner_stop');loop.service_owner_goal()
            before=len(self.rpc.commands);self.assertFalse(loop.service_owner_goal())
            self.assertEqual(len(self.rpc.commands),before);self.assertEqual(self.rpc.goal['phase'],'cancelled')
            self.assertEqual(http.requests,[])
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'undelivered')
            with self.assertRaisesRegex(inbox.InboxError,'not_accepting'):self.submit('After cancel')

if __name__=='__main__':unittest.main()
