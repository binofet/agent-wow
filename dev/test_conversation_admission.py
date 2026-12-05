"""Real accepted Lua social admission with the maintained host and fake chat RPC."""
import copy
import hashlib
import os
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch
import test_converse as fixtures
converse=fixtures.converse

ROOT=Path(__file__).resolve().parent.parent
SOURCE='local m=(function()\n'+(ROOT/'behaviors/conversation-admission.lua').read_text()+'\nend)()\nreturn {conversation_admission=m.decide}'
BINARY=Path(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY',ROOT/'data/bin/luapolicy'))
EVALUATE=converse.evaluate_conversation_admission

class ConversationAdmissionTests(unittest.TestCase):
    def setUp(self):
        self.clock=[0]
        self.clock_patch=patch.object(converse.time,'monotonic',side_effect=lambda:self.clock[0]);self.clock_patch.start();self.addCleanup(self.clock_patch.stop)
        self.eval_patch=patch.object(converse,'evaluate_conversation_admission',side_effect=lambda *a,**kw:EVALUATE(*a,**kw,binary=BINARY));self.eval_patch.start();self.addCleanup(self.eval_patch.stop)
        self.helper=fixtures.PeerBanterTests()
        original=fixtures.PeerBanterTests.RPC.call
        def call(rpc,method,params,timeout=None):
            source=getattr(rpc,'source',SOURCE)
            if method in ('session.policy_source','session.attach'):
                revision=hashlib.sha256(source.encode()).hexdigest()
                result=dict(sessionId=rpc.sid,characterGuid=str(rpc.guid),revision=revision,generation='1',sourceLimitBytes=2000000)
                if method=='session.attach':result['policy']=dict(revision=revision,generation='1')
                else:result['source']=source
                return result
            return original(rpc,method,params,timeout)
        self.rpc_patch=patch.object(fixtures.PeerBanterTests.RPC,'call',call);self.rpc_patch.start();self.addCleanup(self.rpc_patch.stop)
    def setup(self,reply=None):return self.helper.setup_social(reply=reply)
    def test_missing_export_fails_closed_but_human_reply_is_immediate(self):
        loop,rpc,brain,_=self.setup();rpc.source='return {}'
        self.clock[0]=1;rpc.add('Mira, hello');loop.tick()
        self.assertEqual(rpc.sent,[])
        rpc.add('Mira, what happened?',sender=3);loop.tick()
        self.assertEqual(len(rpc.sent),1)
        self.assertEqual(brain.states[-1]['current_request']['source'],'owner')
    def test_real_named_opening_one_reply_no_owner_window_or_chain(self):
        loop,rpc,brain,_=self.setup(reply=dict(text='That wall won the damage meter.',emote='NONE',action='NONE'))
        self.clock[0]=1;rpc.add('Mira, how was that?');loop.tick()
        self.assertEqual(len(rpc.sent),1)
        # Human addressing someone else does not mint free recursive AI turns.
        self.clock[0]=2;rpc.add('Arlen, tell us something',sender=3);loop.tick()
        self.clock[0]=33;rpc.add('Mira, again?');loop.tick()
        self.assertEqual(len(rpc.sent),1)
        self.assertIn('optional context',brain.states[0]['current_request']['conversationGuidance'])
        self.assertEqual(brain.states[0]['current_request']['controls_allowed'],False)
    def test_silence_is_valid_no_transport_and_reservation_survives(self):
        loop,rpc,brain,_=self.setup(reply=dict(text='',emote='NONE',action='NONE'))
        self.clock[0]=1;rpc.add('Mira, hello');loop.tick()
        self.assertEqual(len(brain.histories),1);self.assertEqual(rpc.sent,[])
        self.clock[0]=2;rpc.add('Mira, hello again');loop.tick()
        self.assertEqual(len(brain.histories),1)
        self.assertEqual(loop.social_stamp,1)
    def test_late_party_message_or_policy_change_suppresses_generated_output(self):
        for kind in ('chat','source','body','owner'):
            with self.subTest(kind=kind):
                loop,rpc,brain,_=self.setup(reply=dict(text='A grounded joke.',emote='NONE',action='NONE'))
                def change():
                    if kind=='chat':rpc.add('A new public party remark',sender=1)
                    if kind=='source':rpc.source='return {}'
                    if kind=='body':rpc.guid=99
                    if kind=='owner':rpc.add('Mira, stop',sender=3)
                brain.during=change
                self.clock[0]+=1;rpc.add('Mira, hello');loop.tick()
                self.assertEqual(rpc.sent,[])
    def test_full_bundle_export_and_party_speaker_election(self):
        source=subprocess.check_output(['python3',str(ROOT/'dev/encounter-bundle')],text=True)
        peers=[dict(guid=str(i)) for i in (1,4,5,8)]
        frame=dict(kind='initiative',enabled=True,nowMs=180000,intervalMs=180000,peers=peers,messages=[])
        admitted=[]
        for guid in (1,4,5,8):
            result=EVALUATE(source,dict(frame,selfGuid=str(guid)),len(source.encode())+4096,binary=BINARY)
            if result['decision']['allow']:admitted.append(guid)
        self.assertEqual(admitted,[4])
        frame.update(selfGuid='4',messages=[dict(sequence=1,agent=True,receivedAtMs=179999,textKey='same joke')])
        self.assertFalse(EVALUATE(source,frame,len(source.encode())+4096,binary=BINARY)['decision']['allow'])
    def test_exact_repeat_and_multiple_addressees_are_not_a_new_opening(self):
        loop,rpc,brain,_=self.setup(reply=dict(text='Same joke',emote='NONE',action='NONE'))
        self.clock[0]=1;rpc.add('Same joke',sender=3);loop.tick();rpc.sent.clear()
        self.clock[0]=61;rpc.add('Mira, your turn');loop.tick()
        self.assertEqual(rpc.sent,[])
        self.clock[0]=121;rpc.add('Mira, Arlen, your turn');loop.tick()
        self.assertEqual(rpc.sent,[])

if __name__=='__main__':unittest.main()
