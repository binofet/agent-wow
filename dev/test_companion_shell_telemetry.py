"""Real fixture-only shell process events; no model or game calls."""
import os
from pathlib import Path
import shlex
import sys
import tempfile
import time
import unittest
from unittest import mock
from companion_shell import CompanionShell,ShellUnknown


class ShellTelemetryTests(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.addCleanup(self.tmp.cleanup)
        self.folder=Path(self.tmp.name);self.source=self.folder/'workspace';self.source.mkdir()
        self.shell=CompanionShell(self.source,self.folder/'state','aw-fixture','91')
    def command(self,code):return shlex.quote(sys.executable)+' -B -c '+shlex.quote(code)

    def test_running_output_before_exit_and_exact_status(self):
        seen=[];early=[];finished=self.source/'finished'
        code=f"from pathlib import Path; import sys,time; print('first',flush=True); print('error',file=sys.stderr,flush=True); time.sleep(.25); Path({str(finished)!r}).write_text('done'); print('last')"
        def telemetry(row):
            seen.append(row)
            if row['kind']=='shell_output':early.append(not finished.exists())
        result=self.shell.execute(self.command(code),'.','req','op',lambda:None,telemetry=telemetry)
        self.assertTrue(any(early));self.assertEqual(result['exitStatus'],0)
        self.assertEqual(seen[0]['kind'],'shell_start');self.assertEqual(seen[-1]['kind'],'shell_exit')
        self.assertEqual(seen[0]['cwd'],str(self.source));self.assertGreater(seen[0]['pid'],0)
        for channel,expected in [('stdout','first\nlast\n'),('stderr','error\n')]:
            self.assertEqual(''.join(x['text'] for x in seen if x['kind']=='shell_output' and x['stream']==channel),expected)
        self.assertTrue(all(x['requestId']=='req' and x['operationId']=='op' and x['characterGuid']=='91' for x in seen))
        self.assertEqual([x['sequence'] for x in seen],list(range(1,len(seen)+1)))
        replay=[]
        with mock.patch('companion_shell.subprocess.Popen',side_effect=AssertionError('replayed')):
            old=self.shell.execute(self.command(code),'.','req','op',lambda:None,telemetry=replay.append)
        self.assertTrue(old['historicalReceipt']);self.assertEqual([x['kind'] for x in replay],['shell_receipt'])

    def test_interruption_keeps_unknown_and_does_not_replay(self):
        seen=[];stop=[False]
        def telemetry(row):
            seen.append(row)
            if row['kind']=='shell_output':stop[0]=True
        def current():
            if stop[0]:raise RuntimeError('owner input waiting')
        code="import time; print('started',flush=True); time.sleep(8)"
        with self.assertRaises(ShellUnknown):self.shell.execute(self.command(code),'.','req','op',current,telemetry=telemetry)
        self.assertEqual(seen[-1]['kind'],'shell_exit');self.assertEqual(seen[-1]['outcome'],'unknown')
        with mock.patch('companion_shell.subprocess.Popen',side_effect=AssertionError('replayed')):
            with self.assertRaises(ShellUnknown):self.shell.execute(self.command(code),'.','req','op',lambda:None,telemetry=lambda _:None)

    def test_callback_failure_and_diagnostic_read_failure_do_not_change_execution(self):
        def broken(_):raise OSError('display unavailable')
        result=self.shell.execute(self.command("print('actual')"),'.','req','op',lambda:None,telemetry=broken)
        self.assertEqual(result['exitStatus'],0);self.assertEqual(result['stdout'],'actual\n')
        original=Path.open
        def open_file(path,*args,**kwargs):
            if args and args[0]=='rb':raise OSError('diagnostic reader unavailable')
            return original(path,*args,**kwargs)
        with mock.patch.object(Path,'open',open_file):
            result=self.shell.execute(self.command("print('still executed')"),'.','req','op2',lambda:None,telemetry=lambda _:None)
        self.assertEqual(result['exitStatus'],0);self.assertEqual(result['stdout'],'still executed\n')


if __name__=='__main__':unittest.main()
