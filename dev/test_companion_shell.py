import http.server
import signal
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

from companion_shell import CompanionShell, ShellError, ShellUnknown
from direct_tools import DirectTools, ToolOutcomeUnknown
from test_direct_tools import RPC


class ShellTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.folder = Path(self.temporary.name)
        self.source = self.folder/'source'; self.source.mkdir(mode=0o700)
        (self.source/'policy.lua').write_text('return {}\n')
        (self.source/'program.py').write_text('print(7)\n')
        self.receipts = self.folder/'receipts'
        self.shell = CompanionShell(self.source,self.receipts,'aw-1','4')

    def execute_python(self, code, operation='op1', current=lambda:None):
        # Fixed fixture exercises exact-once custody independently of bash.
        with mock.patch.object(self.shell,'argv',return_value=[sys.executable,'-B','-c',code]):
            return self.shell.execute(code,'.','request1',operation,current)

    def test_developer_persona_uses_current_team_and_gm_bindings(self):
        from test_direct_brain import converse
        persona=converse.character_persona('Eviljoel','warrior',developer=True)
        self.assertNotIn('The realm is on joelmax',persona)
        self.assertNotIn('GM commands use Lotharen (GUID87)',persona)
        self.assertNotIn('Arlen1, Mira4',persona)
        self.assertIn('current host-supplied team bindings',persona)
        self.assertIn('acting model body',persona)
        self.assertIn('shell_execute',persona)

    def test_actual_workspace_new_files_and_real_cwd(self):
        self.assertEqual(self.shell.workspace,self.source)
        self.assertFalse(self.shell.view()['sandboxed'])
        result=self.shell.execute("python3 -c \"from pathlib import Path; Path('new.py').write_text('print(42)')\"; python3 new.py",'.','request1','actual',lambda:None)
        self.assertEqual(result['exitStatus'],0,result)
        self.assertEqual(result['stdout'],'42\n')
        self.assertTrue((self.source/'new.py').exists())
        self.assertEqual(self.shell.location('..'),self.folder)
        self.assertEqual(self.shell.location(str(self.folder)),self.folder)

    def test_exit_status_output_and_exact_once_distinct_operations(self):
        code="import sys; print('OUT'); print('ERR',file=sys.stderr); sys.exit(7)"
        result=self.execute_python(code)
        self.assertEqual((result['exitStatus'],result['stdout'],result['stderr']),(7,'OUT\n','ERR\n'))
        with mock.patch('companion_shell.subprocess.Popen',side_effect=AssertionError('replayed')):
            again=self.execute_python(code)
        self.assertTrue(again['historicalReceipt'])
        self.assertFalse(self.execute_python(code,'op2').get('historicalReceipt',False))
        with self.assertRaisesRegex(ShellError,'arguments_changed'):self.execute_python('print(99)')

    def test_output_limit_is_honest_and_command_finishes(self):
        result=self.execute_python("print('x'*40000)")
        self.assertEqual(result['exitStatus'],0)
        self.assertTrue(result['stdoutTruncated']); self.assertEqual(result['stdoutBytes'],40001)
        self.assertEqual(len(result['stdout']),self.shell.OUTPUT_BYTES)

    def test_interrupt_kills_child_and_never_replays_entered_effects(self):
        marker=self.shell.workspace/'entered'; after=self.shell.workspace/'after'
        code=f"from pathlib import Path; import time; Path({str(marker)!r}).write_text('entered'); time.sleep(8); Path({str(after)!r}).write_text('bad')"
        def current():
            if marker.exists():raise RuntimeError('owner_input_waiting')
        with self.assertRaises(ShellUnknown) as error:self.execute_python(code,current=current)
        self.assertEqual(error.exception.receipt['outcome'],'unknown')
        self.assertTrue(marker.exists()); self.assertFalse(after.exists())
        with mock.patch('companion_shell.subprocess.Popen',side_effect=AssertionError('replayed')):
            with self.assertRaises(ShellUnknown):self.execute_python(code)

    def test_interrupt_terminates_term_resistant_descendant_after_leader_exits(self):
        ready=self.source/'descendant-ready'; after=self.source/'late-effect'
        child=("import signal,time; from pathlib import Path; "
               "signal.signal(signal.SIGTERM,signal.SIG_IGN); "
               f"Path({str(ready)!r}).write_text('ready'); time.sleep(2.4); "
               f"Path({str(after)!r}).write_text('survived')")
        code=f"import subprocess,time,sys; subprocess.Popen([sys.executable,'-c',{child!r}]); time.sleep(8)"
        def current():
            if ready.exists():raise RuntimeError('owner_input_waiting')
        with self.assertRaises(ShellUnknown):self.execute_python(code,current=current)
        time.sleep(2.5)
        self.assertFalse(after.exists(),'descendant continued after owner interruption')

    def test_lost_spawn_result_stays_unknown_across_host_instance(self):
        with mock.patch('companion_shell.subprocess.Popen',side_effect=OSError('lost boundary')):
            with self.assertRaises(ShellUnknown):self.execute_python('print(7)')
        self.shell=CompanionShell(self.source,self.receipts,'aw-1','4')
        with mock.patch('companion_shell.subprocess.Popen',side_effect=AssertionError('replayed')):
            with self.assertRaises(ShellUnknown):self.execute_python('print(7)')

    def test_direct_tools_opt_in_current_actor_and_same_editable_tree(self):
        rpc=RPC(); enabled=[True]
        def tools():
            return DirectTools(rpc,rpc.sid,rpc.guid,self.source,self.folder,
                allowed=lambda:enabled[0],receipt_root=self.receipts,request_id='request1')
        with mock.patch.dict(os.environ,{'BUDDY_COMPANION_SHELL':'0'}):
            self.assertNotIn('shell_execute',[r['function']['name'] for r in tools().tool_schemas()])
        with mock.patch.dict(os.environ,{'BUDDY_COMPANION_SHELL':'1'}):
            actor=tools(); view=actor.dispatch('shell_workspace',{})
            self.assertTrue(view['ok'])
            self.assertEqual(actor.workspace,Path(view['result']['workspace']))
            executed=actor.dispatch('shell_execute',dict(command="printf 'return {created=true}' > new.lua"),operation_id='write-lua')
            self.assertTrue(executed['ok']); self.assertEqual(executed['result']['exitStatus'],0)
            self.assertEqual(actor.dispatch('workspace_read',dict(path='new.lua'))['result']['content'],'return {created=true}')
            rpc.sid='aw-replaced'
            with mock.patch('companion_shell.subprocess.Popen') as start:
                result=actor.dispatch('shell_execute',dict(command='true'),operation_id='op1')
            self.assertFalse(result['ok']); start.assert_not_called()
            enabled[0]=False
            self.assertNotIn('shell_execute',[r['function']['name'] for r in actor.tool_schemas()])

    @unittest.skipUnless(os.environ.get('BUDDY_TEST_SHELL_HTTP')=='1','host HTTP fixture explicitly selected')
    def test_real_python_http_and_inherited_tool_environment(self):
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200); self.end_headers(); self.wfile.write(b'http-ok')
            def log_message(self,*_):pass
        server=http.server.ThreadingHTTPServer(('127.0.0.1',0),Handler)
        thread=threading.Thread(target=server.serve_forever,daemon=True); thread.start()
        self.addCleanup(server.server_close); self.addCleanup(server.shutdown)
        code=("import os, pathlib, urllib.request; "
              "assert os.environ['COMPANION_TEST_TOOL_MARKER']=='fixture'; "
              "pathlib.Path('new.py').write_text('print(42)'); "
              f"print(urllib.request.urlopen('http://127.0.0.1:{server.server_port}',timeout=3).read().decode()); "
              "print(os.getcwd())")
        import shlex
        with mock.patch.dict(os.environ,{'COMPANION_TEST_TOOL_MARKER':'fixture'}):
            result=self.shell.execute('python3 -c '+shlex.quote(code)+'; python3 new.py','.','request1','real',lambda:None)
        self.assertEqual(result['exitStatus'],0,result)
        self.assertEqual(result['stdout'],f'http-ok\n{self.source}\n42\n')
        self.assertTrue((self.source/'new.py').exists())



if __name__=='__main__':unittest.main()
