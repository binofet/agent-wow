"""Explicit captain delegation stays tied to real sender/body/party facts."""
import copy
import types
import unittest
from unittest.mock import patch
from test_converse import converse, poll, message

NAMES={91:'Eviljoel',92:'Evilarlen',93:'Evilmira',94:'Evilrook',95:'Evilnixwick'}

class CaptainRPC:
    def __init__(self,guid=92):
        self.guid,self.sid,self.chat=guid,'body-'+str(guid),'chat-'+str(guid)
        self.url='http://127.0.0.1:8611/rpc'
        self.rows,self.sent,self.calls=[],[],[]
        self.group=dict(known=True,inGroup=True,groupGuid='700',leaderGuid='91',members=[
            dict(guid=str(g),name=n,online=True,self=g==guid) for g,n in NAMES.items()])
    def call(self,method,params,timeout=None):
        self.calls.append((method,copy.deepcopy(params)))
        if method=='buddy-chat.poll':
            after=int(params.get('afterSequence',0))
            return poll([r for r in self.rows if int(r['sequence'])>after],latest=len(self.rows),sessionId=self.chat)
        if method=='buddy-party.state':return dict(sessionId=self.sid,group=copy.deepcopy(self.group))
        if method=='buddy-actions.status':return dict(sessionId=self.sid,selfGuid=str(self.guid))
        if method=='session.describe':return dict(sessionId=self.sid,characterGuid=str(self.guid))
        if method=='buddy-chat.send':self.sent.append(copy.deepcopy(params));return dict(transportWritten=True)
        raise AssertionError(method)
    def add(self,text,sender=91,channel='WHISPER',**values):
        self.rows.append(message(len(self.rows)+1,text,sender=sender,channel=channel,**values))

class CaptainBrain(converse.DirectBrain):
    developer_workspace=converse.ROOT
    def __init__(self):self.states=[];self.histories=[];self.authority=[];self.during=None;self.reply_action="NONE"
    def generate(self,history,control_state=None,**kwargs):
        self.states.append(copy.deepcopy(control_state));self.histories.append(copy.deepcopy(history))
        self.generation_cancelled=kwargs.get('cancelled')
        check=self._generation_context.get('ownerAllowed')
        self.authority.append(check() if check else False)
        if self.during:self.during()
        return dict(text='Ready with the current Lua.',action=self.reply_action,emote='NONE')

class DelegatedCaptainTests(unittest.TestCase):
    def setUp(self):
        guard=patch('urllib.request.OpenerDirector.open',side_effect=AssertionError('no live RPC in tests'))
        guard.start();self.addCleanup(guard.stop)
    def make_loop(self,guid=92,delegated=True):
        rpc=CaptainRPC(guid);brain=CaptainBrain()
        controls=types.SimpleNamespace(party=rpc.call('buddy-party.state',{}),party_session=rpc.sid,
            actions=rpc.call('buddy-actions.status',{}),actions_available=True,party_available=True,
            events=[],executed=[],refresh=lambda:None,context=lambda:{})
        controls.execute=lambda action,**kw: controls.executed.append((action,kw))
        loop=converse.Conversation(rpc,brain,controls=controls,character_guid=guid,character_name=NAMES[guid],
            character_class='priest',party_agents={g:n for g,n in NAMES.items() if g!=guid},
            delegated_captain=91 if delegated else None)
        loop.tick()
        return loop,rpc,brain,controls
    def test_configured_captain_reaches_follower_without_owner_in_roster(self):
        loop,rpc,brain,_=self.make_loop()
        rpc.add('Evilarlen, use your Lua to hold with the team.')
        loop.tick()
        self.assertEqual(len(brain.states),1,'configured current leader was silently ignored because human3 is absent')
        request=brain.states[0]['current_request']
        self.assertEqual(request['senderGuid'],'91')
        self.assertEqual(request['source'],'party_agent')
        self.assertTrue(request['verifiedPeer'])
        self.assertTrue(request['delegatedCaptain'])
        self.assertTrue(request['controls_allowed'])
        self.assertEqual(brain.states[0]['development']['ownerGuid'],'3')
        self.assertEqual(brain.authority,[True])
        self.assertTrue(all(s['recipient']=='Eviljoel' for s in rpc.sent))

    def test_party_captain_request_uses_existing_addressing_not_banter_budget(self):
        loop,rpc,brain,_=self.make_loop()
        rpc.add('Evilarlen, maintain the group with your Lua.',channel='PARTY_LEADER')
        loop.tick()
        self.assertEqual(len(brain.states),1)
        self.assertTrue(brain.states[0]['current_request']['delegatedCaptain'])
        self.assertEqual(brain.authority,[True])
        self.assertEqual(rpc.sent[0]['channel'],'PARTY')

    def test_outsiders_incomplete_or_wrong_current_bindings_never_enter_model(self):
        for case in ('not_configured','outsider','wrong_leader','offline_captain','offline_self','missing_captain',
                     'unknown_group','wrong_name','duplicate_member','wrong_native_body','wrong_chat_body','foreign_recipient'):
            with self.subTest(case=case):
                loop,rpc,brain,controls=self.make_loop(delegated=case!='not_configured')
                sender=91;fields={}
                if case=='outsider':sender=99
                elif case=='wrong_leader':rpc.group['leaderGuid']='93'
                elif case=='offline_captain':rpc.group['members'][0]['online']=False
                elif case=='offline_self':rpc.group['members'][1]['online']=False
                elif case=='missing_captain':rpc.group['members']=rpc.group['members'][1:]
                elif case=='unknown_group':rpc.group['known']=False
                elif case=='wrong_name':rpc.group['members'][0]['name']='Joel'
                elif case=='duplicate_member':rpc.group['members'].append(copy.deepcopy(rpc.group['members'][0]))
                elif case=='wrong_native_body':rpc.sid='replacement-body'
                elif case=='wrong_chat_body':rpc.chat='replacement-chat'
                elif case=='foreign_recipient':fields['receiverGuid']='95'
                rpc.add('Evilarlen, apply this request.',sender=sender,**fields)
                loop.tick()
                self.assertEqual(brain.states,[])
                self.assertEqual(rpc.sent,[])

    def test_group_or_leader_change_during_generation_prevents_old_reply_and_authority(self):
        for case in ('group','leader','body','chat'):
            with self.subTest(case=case):
                loop,rpc,brain,_=self.make_loop()
                authority=[]
                def change():
                    if case=='group':rpc.group['groupGuid']='701'
                    elif case=='leader':rpc.group['leaderGuid']='93'
                    elif case=='chat':loop.session_id=rpc.chat='replacement-chat'
                    else:rpc.sid='replacement-body'
                    authority.append(brain._generation_context['ownerAllowed']())
                brain.during=change
                rpc.add('Evilarlen, respond using the current team.')
                loop.tick()
                self.assertEqual(brain.authority,[True])
                self.assertEqual(authority,[False])
                self.assertEqual(rpc.sent,[])

    def test_human_owner_overrides_captain_even_outside_roster(self):
        loop,rpc,brain,_=self.make_loop()
        rpc.add('Evilarlen, keep moving.')
        rpc.add('Stop here.',sender=3)
        loop.tick()
        request=brain.states[0]['current_request']
        self.assertEqual(request['source'],'owner')
        self.assertEqual(request['senderGuid'],'3')
        self.assertNotIn('delegatedCaptain',request)
        self.assertNotIn('keep moving',str(brain.histories))
        self.assertTrue(all(row['recipient']=='Joel' for row in rpc.sent))

    def test_team_development_reply_is_bidirectional_without_granting_follower_captain_authority(self):
        loop,rpc,brain,_=self.make_loop(guid=91)
        rpc.add('The priest Lua is ready.',sender=92)
        loop.tick()
        self.assertEqual(len(brain.states),1)
        request=brain.states[0]['current_request']
        self.assertEqual(request['senderGuid'],'92')
        self.assertFalse(request['controls_allowed'])
        self.assertNotIn('delegatedCaptain',request)
        self.assertEqual(brain.authority,[False])
        self.assertTrue(all(s['recipient']=='Evilarlen' for s in rpc.sent))
        count=len(brain.states)
        rpc.add('[dev-reply] Done; no new request.',sender=92)
        loop.tick()
        self.assertEqual(len(brain.states),count)

    def test_explicit_configuration_requires_a_known_exact_identity(self):
        roster={91:'Eviljoel',93:'Evilmira'}
        self.assertEqual(converse.parse_delegated_captain('Eviljoel:91',roster,92,'Evilarlen',3),91)
        self.assertEqual(converse.parse_delegated_captain('Evilarlen:92',roster,92,'Evilarlen',3),92)
        for value in ('Joel:3','Outsider:99','Wrong:91','Eviljoel:0','Eviljoel:91:extra'):
            with self.subTest(value=value),self.assertRaises(converse.ConversationError):
                converse.parse_delegated_captain(value,roster,92,'Evilarlen',3)
        args=types.SimpleNamespace(profile='priest',character_name='Evilarlen',character_class='priest',
            character_guid=92,player_name='Joel',player_guid=3,state_dir=None,rpc_url='http://127.0.0.1:8611/rpc',
            party_agent=['Eviljoel:91','Evilmira:93'],delegated_captain='Eviljoel:91')
        _,identity,_=converse.conversation_profile(args)
        self.assertEqual(args.delegated_captain_guid,91)
        self.assertEqual(identity['owner_guid'],3)


    def test_captain_structured_control_is_not_granted_to_follower_or_outsider(self):
        for own,sender,expected in ((92,91,'FOLLOW'),(91,92,None),(92,99,None)):
            with self.subTest(own=own,sender=sender):
                loop,rpc,brain,controls=self.make_loop(guid=own)
                brain.reply_action='FOLLOW'
                rpc.add(NAMES[own]+', use your existing Lua intent.',sender=sender)
                loop.tick()
                actions=[action for action,_ in controls.executed if action!='NONE']
                self.assertEqual(actions,[] if expected is None else [expected])


    def test_reply_marker_does_not_interrupt_but_new_peer_request_does(self):
        for text,sender,want in (('[dev-reply] Ready with my Lua.',93,False),
                                 ('Evilarlen, use the new route.',91,True),
                                 ('Stop here.',3,True)):
            with self.subTest(text=text):
                loop,rpc,brain,_=self.make_loop()
                outcomes=[]
                def incoming():
                    rpc.add(text,sender=sender)
                    outcomes.append(brain.generation_cancelled())
                brain.during=incoming
                rpc.add('Evilarlen, inspect your current Lua.')
                loop.tick()
                self.assertEqual(outcomes,[want])
                self.assertEqual(len(brain.states),1)


if __name__=='__main__':unittest.main()
