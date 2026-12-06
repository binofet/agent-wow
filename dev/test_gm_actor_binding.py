"""Configured GM issuers use the same native writer and retained custody."""
import contextlib
import io
import json
from pathlib import Path
import struct
import tempfile
import types
import unittest
from unittest.mock import patch

import gm_tasks as gm
from direct_tools import DirectTools, ToolOutcomeUnknown
from test_direct_tools import RPC


class ActorRPC(RPC):
    url = 'http://127.0.0.1:8615/rpc'

    def __init__(self, guid='96'):
        super().__init__(guid)
        self.reflected_guid = guid
        self.reflected_sid = self.sid
        self.target = '0'

    def catalog(self):
        return dict(super().catalog(), characterGuid=self.reflected_guid, sessionId=self.reflected_sid)

    def call(self, method, params, **kwargs):
        if method == 'buddy-party.state':
            return dict(sessionId=self.sid)
        return super().call(method, params, **kwargs)


class GMActorBindingTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name).resolve()
        self.rpc = ActorRPC()
        self.config = dict(gmGuid='96', writerRoot=str(self.root/'writers'))

    def packet(self, *args, **kwargs):
        wire=kwargs['input']
        if wire[5:8] == b'\x08\xbd\x02':
            self.rpc.target=str(struct.unpack('<Q', wire[-8:])[0])
        return types.SimpleNamespace(returncode=0,stdout=b'grpc-status: 0\r\n')

    def tools(self):
        profile=self.root/'data/converse/gm-96'
        profile.mkdir(parents=True,exist_ok=True)
        (profile/'gm-transport.json').write_text('{}')
        return DirectTools(self.rpc,self.rpc.sid,'96',self.root,self.root,
            gm_guid='96',allowed=lambda:True,gm_allowed=lambda:True,
            request_id='owned-level-request',helpers={'gm_tasks':gm})

    def test_new_gm_selects_and_sends_on_its_own_native_session(self):
        with patch.object(gm.subprocess,'run',side_effect=self.packet) as send:
            result=gm.execute_command(self.rpc,self.config,'.learn 6673',self.root,
                expected_session=self.rpc.sid,select_guid='91')
        self.assertEqual(send.call_count,2)
        self.assertEqual(result['selection']['selfGuid'],'96')
        self.assertTrue(result['commandTransportWritten'])
        self.assertFalse(result['gameEffectClaimed'])
        self.assertIn('/tmp/aw-123/0/session.sock',send.call_args.args[0])

    def test_mismatched_status_catalog_or_session_never_sends(self):
        for field,value in [('guid','87'),('reflected_guid','87'),('reflected_sid','aw-other')]:
            with self.subTest(field=field),patch.object(gm.subprocess,'run') as send:
                old=getattr(self.rpc,field);setattr(self.rpc,field,value)
                with self.assertRaises(ValueError):
                    gm.execute_command(self.rpc,self.config,'.help',self.root,expected_session=self.rpc.sid)
                setattr(self.rpc,field,old)
                send.assert_not_called()

    def test_replaced_reflected_body_at_final_boundary_never_sends(self):
        transport=gm.SessionTransport(self.rpc,self.config)
        self.rpc.reflected_guid='87'
        with patch.object(gm.subprocess,'run') as send:
            with self.assertRaises(ValueError) as error:transport.gm('.help',self.rpc.sid)
        self.assertIs(error.exception.packet_dispatched,False)
        send.assert_not_called()

    def test_body_changed_by_final_callback_never_sends(self):
        transport=gm.SessionTransport(self.rpc,self.config,before_send=lambda:setattr(self.rpc,'reflected_guid','87'))
        with patch.object(gm.subprocess,'run') as send:
            with self.assertRaises(ValueError) as error:transport.gm('.help',self.rpc.sid)
        self.assertIs(error.exception.packet_dispatched,False)
        send.assert_not_called()

    def test_actor_config_conflict_and_invalid_guid_are_rejected(self):
        with self.assertRaises(ValueError):gm.actor_config(self.config,'87')
        for guid in ('0','-1','096',str(2**48),True):
            with self.subTest(guid=guid),self.assertRaises(ValueError):gm.actor_guid(guid)

    def test_cli_forwards_explicit_issuer_without_changing_recipient(self):
        config=self.root/'transport.json';config.write_text('{}')
        with patch.object(gm,'task_rpc'),patch.object(gm,'execute_command',return_value={}) as execute,contextlib.redirect_stdout(io.StringIO()):
            gm.main(['execute','--rpc-url',self.rpc.url,'--transport',str(config),
                '--gm-guid','96','--session-id',self.rpc.sid,'--select-guid','91','--gm-command','.learn 6673'])
        self.assertEqual(execute.call_args.args[1]['gmGuid'],'96')
        self.assertEqual(execute.call_args.kwargs['select_guid'],'91')

    def test_direct_tool_receipts_remain_bound_to_new_issuer_and_are_not_replayed(self):
        tools=self.tools()
        with patch.object(gm.subprocess,'run',side_effect=self.packet) as send:
            result=tools.dispatch('gm_execute',dict(command='.help'))
            self.assertTrue(result['ok'],result)
            repeated=self.tools().dispatch('gm_execute',dict(command='.help'))
        self.assertTrue(repeated['result']['historicalReceipt'],repeated)
        self.assertEqual(send.call_count,1)
        receipts=list((self.root/'data/converse/gm-96/gm-commands').glob('*/state.json'))
        self.assertEqual(json.loads(receipts[0].read_text())['identity']['guid'],'96')
        self.assertFalse((self.root/'data/converse/lotharen').exists())

    def test_direct_tool_unknown_is_retained_across_recreation(self):
        with patch.object(gm.subprocess,'run',return_value=types.SimpleNamespace(returncode=1,stdout=b'')) as send:
            with self.assertRaises(ToolOutcomeUnknown):
                self.tools().dispatch('gm_execute',dict(command='.help'))
            with self.assertRaises(ToolOutcomeUnknown):
                self.tools().dispatch('gm_execute',dict(command='.help'))
        self.assertEqual(send.call_count,1)

    def test_background_resume_retains_explicit_actor_and_session(self):
        (self.root/'task').mkdir(mode=0o700)
        store=gm.task_store(self.root/'task')
        invocation=dict(rpcUrl=self.rpc.url,goal=str(self.root/'goal.json'),
            transport=str(self.root/'transport.json'),policy=str(self.root/'policy.lua'),
            policyBinary='/owned/luapolicy',gmGuid='96',sessionId=self.rpc.sid)
        with patch.object(gm,'task_rpc'),patch.object(gm.subprocess,'Popen',return_value=types.SimpleNamespace(pid=123)) as launch:
            gm.launch_task(store,invocation)
        command=launch.call_args.args[0]
        self.assertEqual(command[command.index('--gm-guid')+1],'96')
        self.assertEqual(command[command.index('--session-id')+1],self.rpc.sid)
        self.assertEqual(gm.load_invocation(store),invocation)

    def test_configured_native_language_covers_both_gm_packet_routes(self):
        transport=gm.SessionTransport(self.rpc,dict(self.config,chatLanguage=1))
        with patch.object(transport,'send',return_value={}) as send:
            transport.gm('.account',self.rpc.sid)
            self.assertEqual(struct.unpack('<II',send.call_args.args[1][:8]),(1,1))
            transport.gm_selected_player('.setskill 186 230 300',self.rpc.sid,{})
            self.assertEqual(struct.unpack('<II',send.call_args.args[1][:8]),(1,1))
        self.assertEqual(gm.SessionTransport(self.rpc,{}).chat_language,7)
        for invalid in (0,-1,True,'1',2**32-1,2**32):
            with self.subTest(language=invalid),self.assertRaises(ValueError):
                gm.SessionTransport(self.rpc,dict(self.config,chatLanguage=invalid))

    def test_default_87_does_not_grant_new_gm_tools(self):
        tools=DirectTools(self.rpc,self.rpc.sid,'96',self.root,self.root,
            allowed=lambda:True,gm_allowed=lambda:True,request_id='owner')
        self.assertNotIn('gm_execute',{r['function']['name'] for r in tools.tool_schemas()})
        self.assertEqual(gm.actor_folder(self.root,'87'),self.root/'data/converse/lotharen')
        self.assertIsNone(gm.tools(self.root,'96',self.rpc.url))
        self.assertIn('--gm-guid',gm.tools(self.root,'96',self.rpc.url,gm_guid='96')['execute'])


if __name__ == '__main__':unittest.main()
