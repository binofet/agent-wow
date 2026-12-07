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
        with fixture.FakeHTTP([fixture.chat(('new-plan','policy_input',dict(value=self.plan(2,'feedback-child')))),fixture.spoken('I will hold here and inspect the next goal.')]) as http:
            loop=self.loop(http);loop.service_owner_goal();receipt=self.submit(text)
            self.assertTrue(loop.service_owner_goal());self.assertEqual(http.requests,[])
            self.assertEqual(self.rpc.commands[-1]['value']['task'],'goal_feedback')
            loop.service_owner_goal()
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
        with fixture.FakeHTTP([owner_arrives,fixture.chat(('fresh-tool','policy_input',dict(value=self.plan(2,'new-child')))),fixture.spoken('Using your new feedback.')]) as http:
            loop=self.loop(http);loop.service_owner_goal()
            with self.assertRaises(converse.OwnerInputPending):loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['phase'],'planning')
            self.assertFalse(any(row['value']['task'] in ('goal_stop','goal_plan') for row in self.rpc.commands))
            original=list((self.state/'external-goal-turns').rglob('*.json'))
            self.assertTrue(any(any(row.get('outcome')=='unknown' for row in converse.read_json(path).get('claims',[])) for path in original))
            loop.service_owner_goal();loop.service_owner_goal()
            self.assertEqual(self.rpc.goal['child']['id'],'new-child')
            self.assertEqual(len(http.requests),3);self.assertEqual(self.rpc.pending,['original-UNKNOWN-action'])
            self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'processed')
    def test_lost_feedback_delivery_is_retained_once_without_replay(self):
        with fixture.FakeHTTP([]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('Observe this once.')
            original=self.rpc.call;attempts=[]
            def lost(method,params,timeout=None):
                if method=='session.send_event' and params['value']['task']=='goal_feedback':
                    attempts.append(copy.deepcopy(params));raise converse.ConversationError('fixture unknown delivery')
                return original(method,params,timeout=timeout)
            self.rpc.call=lost
            with self.assertRaises(converse.ConversationError):loop.service_owner_goal()
            self.assertTrue(loop.service_owner_goal());self.assertEqual(len(attempts),1);self.assertEqual(http.requests,[])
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
        first=fixture.chat(('observed-plan','policy_input',dict(value=self.plan(2,'observed-child'))))
        first['choices'][0]['message']['reasoning_content']='Provider-supplied reasoning for this local model.'
        first['usage']=dict(prompt_tokens=11,completion_tokens=5,total_tokens=16)
        second=fixture.spoken('Public answer after the actual tool result.')
        second['usage']=dict(prompt_tokens=13,completion_tokens=2,total_tokens=15)
        with fixture.FakeHTTP([first,second]) as http:
            loop=self.loop(http);loop.service_owner_goal();self.submit('Actual owner context question.')
            loop.service_owner_goal();loop.service_owner_goal()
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
