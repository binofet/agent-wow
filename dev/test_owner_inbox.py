"""Bounded private owner journal checks; no game/model endpoints."""
import fcntl
import json
import os
from pathlib import Path
import tempfile
import unittest
import uuid
from concurrent.futures import ThreadPoolExecutor
import owner_inbox as inbox


class OwnerInboxTests(unittest.TestCase):
    def setUp(self):
        temp=tempfile.TemporaryDirectory();self.addCleanup(temp.cleanup)
        self.state=Path(temp.name);self.state.chmod(0o700)
        self.binding=dict(sessionId='aw-owned-test',selfGuid='91',goalId='owned-purpose')
        self.lock=open(self.state/'lock','w+');os.chmod(self.state/'lock',0o600)
        fcntl.flock(self.lock,fcntl.LOCK_EX);self.addCleanup(self.lock.close)
        inbox.initialize(self.state,self.binding)
        goal=self.state/'external-owner-goal.json';goal.write_text(json.dumps(dict(phase='active')));goal.chmod(0o600)
        self.publish()
    def publish(self,**kw):
        row=dict(ownerInboxEnabled=True,phase='listening',coreSessionId=self.binding['sessionId'],
            coreCharacterGuid='91',ownerGoalId=self.binding['goalId'],**kw)
        path=self.state/'status.json';path.write_text(json.dumps(row));path.chmod(0o600)
    def submit(self,text='Keep this exact text.\n  Including spaces. ',request=None,sid=None):
        return inbox.submit_prompt(self.state,text,request or str(uuid.uuid4()),sid or self.binding['sessionId'])
    def test_verbatim_durable_idempotence_and_conflicts(self):
        request=str(uuid.uuid4());receipt=self.submit(request=request)
        self.assertEqual(self.submit(request=request),receipt)
        self.assertEqual(len(inbox.pending(self.state,self.binding)),1)
        self.assertEqual(inbox.public_view(self.state)['messages'][0]['text'],receipt['text'])
        with self.assertRaisesRegex(inbox.InboxError,'conflict'):self.submit('changed',request)
        with self.assertRaisesRegex(inbox.InboxError,'session_changed'):self.submit(sid='aw-replaced')
        self.assertEqual(len(inbox.pending(self.state,self.binding)),1)
    def test_concurrent_same_uuid_has_one_original(self):
        request=str(uuid.uuid4())
        with ThreadPoolExecutor(max_workers=4) as pool:results=list(pool.map(lambda _:self.submit(request=request),range(4)))
        self.assertEqual(results,[results[0]]*4)
        self.assertEqual(len(inbox.pending(self.state,self.binding)),1)
    def test_current_lock_and_private_scope_required(self):
        fcntl.flock(self.lock,fcntl.LOCK_UN)
        with self.assertRaisesRegex(inbox.InboxError,'not_running'):self.submit()
        self.assertFalse(inbox.public_view(self.state)['status']['running'])
        fcntl.flock(self.lock,fcntl.LOCK_EX)
        self.state.chmod(0o755)
        with self.assertRaisesRegex(inbox.InboxError,'private'):self.submit()
    def test_symlink_or_unflushed_journal_is_explicit_unknown_never_rewritten(self):
        path=self.state/'owner-inbox'/'events.ndjson'
        original=path.read_bytes();path.write_bytes(original+b'{"torn":');path.chmod(0o600)
        with self.assertRaisesRegex(inbox.InboxError,'reconciliation'):self.submit()
        self.assertEqual(path.read_bytes(),original+b'{"torn":')
        path.unlink();target=self.state/'protected';target.write_text('untouched');target.chmod(0o600);path.symlink_to(target)
        with self.assertRaises(inbox.InboxError):self.submit()
        self.assertEqual(target.read_text(),'untouched')
    def test_recovery_never_requeues_an_entered_prompt_or_new_body(self):
        receipt=self.submit();request=receipt['requestId']
        inbox.mark(self.state,self.binding,[request],'processing','original-turn')
        inbox.initialize(self.state,self.binding,recover=True)
        self.assertEqual(inbox.pending(self.state,self.binding),[])
        self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'unknown')
        second=dict(self.binding,sessionId='aw-new-body',goalId='new-purpose')
        inbox.initialize(self.state,second,recover=True)
        self.assertEqual(inbox.pending(self.state,second),[])
        with self.assertRaises(inbox.InboxError):self.submit()
    def test_rebinding_retains_old_uncertain_prompt_without_rebinding_to_its_history(self):
        receipt=self.submit()
        inbox.mark(self.state,self.binding,[receipt['requestId']],'processing','original-turn')
        newer=dict(self.binding,sessionId='aw-new-body',goalId='new-purpose')
        inbox.initialize(self.state,newer,recover=True)
        self.binding=newer;self.publish()
        self.assertEqual(inbox.public_view(self.state)['binding'],newer)
        self.assertEqual(inbox.public_view(self.state)['messages'][0]['status'],'unknown')
        self.assertEqual(self.submit('A genuinely new request.')['sessionId'],'aw-new-body')
        self.assertEqual(len(inbox.pending(self.state,newer)),1)
    def test_public_view_only_natural_reply_and_safe_activity(self):
        receipt=self.submit();inbox.reply(self.state,self.binding,'<think>private internal text</think>My public plan.','turn:reply',receipt['requestId'])
        inbox.reply(self.state,self.binding,'duplicate','turn:reply')
        self.publish(brainProgress=dict(lastTool='policy_input',arguments='SECRET'),brainFailure=dict(reason='public_error',private='SECRET'),reasoning='SECRET',chat='SECRET')
        view=inbox.public_view(self.state)
        self.assertEqual(view['messages'][1]['text'],'My public plan.')
        self.assertEqual(view['messages'][1]['replyTo'],receipt['requestId'])
        self.assertEqual(view['activity'],dict(phase='listening',tools=['policy_input'],error='public_error'))
        self.assertNotIn('SECRET',json.dumps(view));self.assertNotIn('private internal',json.dumps(view))
    def test_public_activity_accepts_observed_tool_record_name_without_private_fields(self):
        actual=dict(itemId='observed-tool-item',type='function',name='shell_execute',status='completed',arguments='PRIVATE_COMMAND')
        for row,expected in ((actual,['shell_execute']),('policy_input',['policy_input']),
                (dict(actual,name='<script>'),[]),(dict(actual,name={'nested':'shell_execute'}),[]),
                (dict(itemId='missing-name',status='completed'),[]),(['shell_execute'],[])):
            with self.subTest(lastTool=row):
                self.publish(brainProgress=dict(lastTool=row))
                view=inbox.public_view(self.state)
                self.assertEqual(view['activity']['tools'],expected)
                self.assertNotIn('PRIVATE_COMMAND',json.dumps(view))
                self.assertNotIn('observed-tool-item',json.dumps(view))
    def test_terminal_durable_goal_and_completing_status_reject_even_while_host_listens(self):
        for phase in ('complete','cancelled','body_changed','cancellation_requested'):
            (self.state/'external-owner-goal.json').write_text(json.dumps(dict(phase=phase)))
            with self.subTest(phase=phase),self.assertRaisesRegex(inbox.InboxError,'not_accepting'):self.submit()
        (self.state/'external-owner-goal.json').write_text(json.dumps(dict(phase='active')))
        self.publish(ownerGoalPhase='completing')
        with self.assertRaisesRegex(inbox.InboxError,'not_accepting'):self.submit()
        self.assertEqual(inbox.pending(self.state,self.binding),[])
    def test_run_timeline_usage_and_lazy_actual_context_are_safely_projected(self):
        publisher=inbox.RunPublisher(self.state,self.binding)
        publisher.start('run-one',dict(purpose='Actual purpose',model=dict(identifier='actual-model')))
        publisher.emit(dict(kind='context_snapshot',value=dict(mission='Actual purpose',actor=dict(guid='91',health=2557),
            privateChat=[dict(senderGuid='3',text='PRIVATE_GAME_CHAT')],authorization='Bearer SECRET_TOKEN',
            ownerConsoleMessages=[dict(role='user',text='Owner question')],publicInstructions='Actual instruction')))
        publisher.emit(dict(kind='tool_start',operationId='original-operation',name='shell_execute',arguments=dict(command='printf hello')))
        publisher.emit(dict(kind='shell_output',operationId='original-operation',stream='stdout',text='hello'))
        publisher.emit(dict(kind='provider_usage',requestIndex=1,source='provider',usage=dict(inputTokens=123,outputTokens=7,totalTokens=130)))
        publisher.emit(dict(kind='provider_context',tokens=123,configuredInputLimit=1000,actualModelCapacity=None,source='exact_prompt_meter'))
        publisher.emit(dict(kind='run_end',outcome='completed'))
        run=inbox.public_view(self.state)['run']
        self.assertEqual([r['kind'] for r in run['timeline']],['run_start','tool_start','shell_output','provider_usage','provider_context','run_end'])
        self.assertEqual(run['usage']['lastRequest']['inputTokens'],123)
        self.assertEqual(run['usage']['context']['fill'],.123)
        self.assertIsNone(run['usage']['context']['actualModelCapacity'])
        page=inbox.public_context(self.state,'run-one',0,64)
        self.assertTrue(page['hasMore']);self.assertEqual(len(page['text']),64)
        full=inbox.public_context(self.state,'run-one',0,65536)
        self.assertIn('2557',full['text']);self.assertIn('Owner question',full['text'])
        self.assertNotIn('PRIVATE_GAME_CHAT',full['text']);self.assertNotIn('SECRET_TOKEN',full['text'])
        self.assertGreater(len(full['redactions']),0)
    def test_run_debug_absence_is_unknown_and_stream_updates_are_coalesced(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('run-two',{})
        self.assertEqual(inbox.public_view(self.state)['run']['usage'],{})
        for word in ('provider ', 'supplied ', 'reasoning'):
            publisher.emit(dict(kind='provider_reasoning',requestId='real-provider-turn',source='provider',text=word))
        publisher.emit(dict(kind='shell_exit',operationId='original-shell',exitStatus=0,outcome='completed'))
        run=inbox.public_view(self.state)['run'];thought=[r for r in run['timeline'] if r['kind']=='provider_reasoning']
        self.assertEqual(len(thought),1);self.assertEqual(thought[0]['text'],'provider supplied reasoning')
        self.assertEqual(thought[0]['chunks'],3)
        self.assertEqual(run['phase'],'running')
        with self.assertRaises(inbox.InboxError):inbox.public_context(self.state,'run-two',-1,100)
    def test_run_protected_payloads_and_split_secrets_never_enter_public_timeline(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('protected-run',{})
        publisher.emit(dict(kind='tool_start',operationId='chat-op',name='chat_read',arguments={}))
        publisher.emit(dict(kind='tool_end',operationId='chat-op',result=dict(text='PRIVATE_CHAT_BODY')))
        publisher.emit(dict(kind='tool_start',operationId='private-shell',name='shell_execute',arguments=dict(command='cat .ssh/id_test')))
        publisher.emit(dict(kind='shell_output',operationId='private-shell',stream='stdout',text='PRIVATE_CREDENTIAL_BODY'))
        publisher.emit(dict(kind='provider_reasoning',requestId='provider',source='provider',text='Authorization: Bearer first'))
        publisher.emit(dict(kind='provider_reasoning',requestId='provider',source='provider',text='secondthird'))
        publisher.flush()
        public=json.dumps(inbox.public_view(self.state)['run'])
        for secret in ('PRIVATE_CHAT_BODY','PRIVATE_CREDENTIAL_BODY','firstsecondthird'):self.assertNotIn(secret,public)
        self.assertIn('redacted',public)
    def test_provider_usage_missing_reports_remain_unknown_not_zero(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('usage-run',{})
        publisher.emit(dict(kind='provider_request',requestIndex=1))
        publisher.emit(dict(kind='provider_usage',requestIndex=1,tokens=dict(inputTokens=7,outputTokens=2,totalTokens=9),
            turnTokens=dict(inputTokens=7,outputTokens=2,totalTokens=9,cachedInputTokens=None,reasoningOutputTokens=None),usageReports=1,httpRequests=1))
        first=inbox.public_view(self.state)['run']['usage']
        self.assertEqual(first['turnTotals']['inputTokens'],7);self.assertTrue(first['turnTotals']['complete'])
        self.assertIsNone(first['turnTotals']['cachedInputTokens'])
        publisher.emit(dict(kind='provider_request',requestIndex=2))
        pending=inbox.public_view(self.state)['run']['usage']
        self.assertIsNone(pending['lastRequest']['inputTokens']);self.assertFalse(pending['turnTotals']['complete'])
        publisher.emit(dict(kind='provider_usage',requestIndex=2,tokens=dict(inputTokens=None,outputTokens=None,totalTokens=None),
            turnTokens=dict(inputTokens=None,outputTokens=None,totalTokens=None),usageReports=1,httpRequests=2))
        self.assertIsNone(inbox.public_view(self.state)['run']['usage']['turnTotals']['inputTokens'])
        publisher.emit(dict(kind='run_end',outcome='completed'))
        self.assertIsNone(inbox.public_view(self.state)['run']['usage']['turnTotals']['inputTokens'])
        self.assertEqual(inbox.public_view(self.state)['run']['usage']['turnTotals']['source'],'provider_reported')
    def test_run_total_display_budget_is_explicit_and_context_cannot_cross_binding(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('bounded-run',{})
        publisher.context_snapshot(dict(actor={'guid':'91'},publicInstructions='x'*70000))
        for index in range(30):publisher.emit(dict(kind='tool_end',operationId=str(index),result='y'*32768))
        run=inbox.public_view(self.state)['run']
        self.assertLessEqual(len(json.dumps(run['timeline'],ensure_ascii=False).encode()),inbox.RUN_TIMELINE_BYTES)
        self.assertTrue(run['hasEarlier']);self.assertGreater(run['omittedEvents'],0)
        self.assertTrue(inbox.public_context(self.state,'bounded-run')['omissions'])
        inbox.initialize(self.state,dict(self.binding,sessionId='aw-replacement'))
        with self.assertRaisesRegex(inbox.InboxError,'binding_changed'):inbox.public_context(self.state,'bounded-run')
    def test_diagnostic_lock_contention_is_nonblocking_and_authoritative_queue_stays_intact(self):
        import time
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('nonblocking-run',{})
        receipt=self.submit('Original authoritative prompt')
        with open(self.state/'owner-inbox'/'lock','r+') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            start=time.monotonic()
            with self.assertRaisesRegex(inbox.InboxError,'publication_busy'):publisher.emit(dict(kind='tool_start',name='policy_input'))
            self.assertLess(time.monotonic()-start,.5)
        publisher.flush()
        self.assertEqual(inbox.pending(self.state,self.binding)[0]['requestId'],receipt['requestId'])
    def test_environment_and_private_key_streams_are_redacted_before_disk(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('protected-format-run',{})
        publisher.emit(dict(kind='tool_start',operationId='env-op',name='shell_execute',arguments=dict(command='env')))
        publisher.emit(dict(kind='shell_output',operationId='env-op',stream='stdout',text='SYNTHETIC_SESSION_TOKEN=fixture-environment-body'))
        publisher.emit(dict(kind='tool_start',operationId='key-op',name='shell_execute',arguments=dict(command='cat key.pem')))
        publisher.emit(dict(kind='shell_output',operationId='key-op',stream='stdout',text='-----BEGIN '))
        publisher.emit(dict(kind='shell_output',operationId='key-op',stream='stdout',text='PRIVATE KEY-----\nfixture-private-key-body\n-----END PRIVATE KEY-----'))
        publisher.flush()
        stored=(self.state/'owner-inbox'/'run.json').read_text()
        self.assertNotIn('fixture-environment-body',stored);self.assertNotIn('fixture-private-key-body',stored)
        self.assertNotIn('BEGIN PRIVATE KEY',stored);self.assertIn('redacted',stored)
    def test_projection_budget_includes_numeric_values_keys_and_containers(self):
        safe,redactions,omissions=inbox._display_value({str(i):list(range(256)) for i in range(16)},budget=128)
        self.assertLessEqual(len(json.dumps(safe,ensure_ascii=False).encode()),128)
        self.assertTrue(omissions)
    def test_bad_or_fifo_diagnostic_snapshot_cannot_hide_authoritative_chat(self):
        import time
        receipt=self.submit('Chat survives a bad optional display file.')
        path=self.state/'owner-inbox'/'run.json';path.write_text('{bad');path.chmod(0o600)
        view=inbox.public_view(self.state)
        self.assertEqual(view['binding'],self.binding);self.assertEqual(view['messages'][0]['id'],receipt['requestId'])
        self.assertEqual(view['run']['error'],'diagnostic_snapshot_unavailable')
        path.unlink();os.mkfifo(path,0o600)
        start=time.monotonic();view=inbox.public_view(self.state)
        self.assertLess(time.monotonic()-start,.5)
        self.assertEqual(view['binding'],self.binding);self.assertTrue(view['status']['running'])
    def test_private_format_latches_original_operation_across_interleaved_streams(self):
        publisher=inbox.RunPublisher(self.state,self.binding);publisher.start('interleaved-run',{})
        publisher.emit(dict(kind='tool_start',operationId='original-shell',name='shell_execute',arguments=dict(command='python3 analysis.py')))
        for stream,text in (('stdout','-----BEGIN '),('stderr','diagnostic\n'),('stdout','PRIVATE KEY-----\n'),('stderr','different diagnostic\n'),('stdout','interleaved-fixture-key-body\n')):
            publisher.emit(dict(kind='shell_output',operationId='original-shell',stream=stream,text=text))
        publisher.flush();stored=(self.state/'owner-inbox'/'run.json').read_text()
        self.assertNotIn('interleaved-fixture-key-body',stored);self.assertNotIn('BEGIN PRIVATE KEY',stored)
        self.assertIn('redacted protected tool payload',stored)
    def test_invalid_prompt_and_request_are_not_journaled(self):
        for text in ('','   ','x'*32769):
            with self.assertRaises(inbox.InboxError):self.submit(text)
        with self.assertRaises(inbox.InboxError):self.submit(request='not-uuid')
        self.assertEqual(inbox.pending(self.state,self.binding),[])

if __name__=='__main__':unittest.main()
