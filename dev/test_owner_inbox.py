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
    def test_invalid_prompt_and_request_are_not_journaled(self):
        for text in ('','   ','x'*32769):
            with self.assertRaises(inbox.InboxError):self.submit(text)
        with self.assertRaises(inbox.InboxError):self.submit(request='not-uuid')
        self.assertEqual(inbox.pending(self.state,self.binding),[])

if __name__=='__main__':unittest.main()
