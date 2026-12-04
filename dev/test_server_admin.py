"""One fake-only capability/Unstuck integration check; no SSH or console runs."""
import importlib.machinery
import importlib.util
import os
import json
import subprocess
import sys
from pathlib import Path
import tempfile
import types
import unittest
from unittest.mock import patch

loader=importlib.machinery.SourceFileLoader('server_admin_tested',str(Path(__file__).with_name('server-admin')))
spec=importlib.util.spec_from_loader(loader.name,loader);admin=importlib.util.module_from_spec(spec)
with patch.dict(os.environ,{"AGENT_WOW_SERVER_SSH_HOST":"realm.example.invalid","AGENT_WOW_SERVER_ROOT":"/srv/warcraft-buddy"}):
    loader.exec_module(admin)


class ServerAdminTests(unittest.TestCase):
    def test_general_access_and_authenticated_unstuck_use_existing_transport_without_fake_success(self):
        self.assertEqual(admin.TRANSPORT,admin.ROOT/'dev/realm-console')
        self.assertTrue(admin.TRANSPORT.is_file())
        self.assertNotIn('/private/tmp',admin.TRANSPORT.read_text())
        calls=[]
        def run(argv,**kwargs):calls.append(argv);return types.SimpleNamespace(returncode=0,stdout='console response',stderr='')
        with tempfile.TemporaryDirectory() as folder:
            transport=Path(folder)/'existing.py';transport.write_text('# public console transport fixture')
            with patch.object(admin,'TRANSPORT',transport),patch.object(admin.subprocess,'run',run):
                self.assertTrue(admin.console(['help','lookup quest Elmore'])['transportCompleted'])
                self.assertEqual(calls[-1][2:],['help','lookup quest Elmore'])
                ssh_result=admin.ssh(['uname -a; pwd'])
                self.assertTrue(ssh_result['transportCompleted'])
                self.assertEqual(ssh_result['channel'],'configured_ssh')
                self.assertEqual(calls[-1][-1],'cd /srv/warcraft-buddy && uname -a; pwd')
                admin.rescue(3);self.assertEqual(calls[-1][-1],'tele name Joel Goldshire')
                admin.rescue(8);self.assertEqual(calls[-1][-1],'tele name Nixwick Goldshire')
                self.assertFalse(admin.capabilities()['connectionVerified'])
        from dev.test_team_control import TeamTests
        host,rpc,_,_,row,_=TeamTests().rig();row['action']='UNSTUCK';rpc.requests[0]['action']='UNSTUCK';rescued=[]
        rpc.scene['world']['self']['positionRevision']='1'
        def rescue(guid):
            rescued.append(guid);rpc.scene['world']['self'].update(x=-9465.,y=65.,z=56.,positionRevision='2')
            return dict(transportCompleted=True)
        host.rescue=rescue;host.execute(row)
        self.assertEqual(rescued,[1]);self.assertEqual(row['phase'],'COMPLETE')
        self.assertEqual([w['kind'] for w in row['writes']],['public_server_rescue'])
        self.assertFalse(any(method=='buddy-actions.travel_to' for method,_ in rpc.calls))
        host.execute(row);self.assertEqual(rescued,[1])
        self.assertEqual(row['phase'],'OUTCOME_UNCONFIRMED')

    def test_unconfigured_ssh_cannot_start_a_remote_process(self):
        with patch.object(admin,"HOST",""),patch.object(admin.subprocess,"run") as run:
            with self.assertRaisesRegex(ValueError,"AGENT_WOW_SERVER_SSH_HOST"):
                admin.ssh(["pwd"])
            run.assert_not_called()

    def test_console_configuration_and_shell_quoting_with_fake_ssh_only(self):
        with tempfile.TemporaryDirectory() as folder:
            root=Path(folder); record=root/"called.json"
            fake=root/"ssh"
            fake.write_text("#!"+sys.executable+"\nimport json,os,sys\nfrom pathlib import Path\nPath(os.environ['SSH_TEST_RECORD']).write_text(json.dumps(dict(argv=sys.argv[1:],body=sys.stdin.read())))\n")
            fake.chmod(0o700)
            env={k:v for k,v in os.environ.items() if not k.startswith("AGENT_WOW_SERVER_")}
            env.update(PATH=folder+os.pathsep+os.defpath,SSH_TEST_RECORD=str(record))
            denied=subprocess.run([sys.executable,str(admin.TRANSPORT),"help"],env=env,capture_output=True,text=True)
            self.assertNotEqual(denied.returncode,0);self.assertFalse(record.exists())
            env.update(AGENT_WOW_SERVER_SSH_HOST="realm.example.invalid",AGENT_WOW_SERVER_ROOT="/srv/project space")
            sent=subprocess.run([sys.executable,str(admin.TRANSPORT),"help"],env=env,capture_output=True,text=True)
            self.assertEqual(sent.returncode,0,sent.stderr)
            wire=json.loads(record.read_text())
            self.assertEqual(wire["argv"][-2:], ["realm.example.invalid","cd '/srv/project space' && python3 -"])
            self.assertIn("commands=['help']",wire["body"])
