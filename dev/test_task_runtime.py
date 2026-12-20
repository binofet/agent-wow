"""Typed-bridge/RPC fakes and private temporary ledgers; no game calls."""
import copy
import concurrent.futures
import hashlib
import importlib.machinery
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

loader = importlib.machinery.SourceFileLoader('task_runtime_tested', str(Path(__file__).with_name('task-runtime')))
spec = importlib.util.spec_from_loader(loader.name, loader)
m = importlib.util.module_from_spec(spec); loader.exec_module(m)


class FakeBridge:
    def __init__(self):
        self.methods = {'buddy-actions.status': 'read', 'vendor.state': 'read', 'vendor.list': 'query',
                        'vendor.buy': 'mutation', 'vendor.unsafe': 'unspecified'}
        self.revision, self.inputs, self.validations, self.sources, self.descriptions = 'a' * 64, [], [], [], 0
        self.decide = lambda value: dict(memory=value['memory'], phase='waiting')
        self.execution_profiles = []

    def describe(self):
        self.descriptions += 1
        return dict(revision=self.revision, methods=[dict(name=k, effect=v) for k, v in self.methods.items()])

    def validate(self, method, params):
        self.validations.append((method, copy.deepcopy(params)))
        if method not in self.methods or not isinstance(params, dict) or params.get('quantity') == 'bad':
            raise m.Error('typed_bridge_rejected')
        return copy.deepcopy(params)

    def evaluate(self, source, value, *, default_execution_profile=None):
        self.execution_profiles.append(default_execution_profile)
        self.inputs.append(copy.deepcopy(value)); self.sources.append(source)
        if 'BROKEN' in source: raise m.Error('typed_bridge_rejected')
        return self.decide(copy.deepcopy(value))


class FakeRPC:
    url = 'http://127.0.0.1:8090/rpc'
    def __init__(self):
        self.sid, self.guid, self.count, self.calls = 'aw-test', '87', 0, []
        self.hook = lambda method, params: None

    def call(self, method, params, timeout=5):
        self.calls.append((method, copy.deepcopy(params)))
        self.hook(method, params)
        if method == 'buddy-actions.status': return dict(sessionId=self.sid, selfGuid=self.guid)
        if method == 'vendor.buy': self.count += 1; return dict(accepted=True, receipt='owned-1')
        return dict(count=self.count, items=[dict(entry=4498, private='omit')], private='not selected')


class FlightpathBundleTests(unittest.TestCase):
    def bundle(self, *args):
        return subprocess.run([sys.executable, '-B', str(m.ROOT / 'dev/flightpath-bundle'), *args],
                              capture_output=True, check=True).stdout.decode('utf-8')

    def test_both_public_modes_match_the_qualified_composition(self):
        behaviors = m.ROOT / 'behaviors'
        tasks = 'local tasks=(function()\n' + (behaviors / 'task-stack.lua').read_text() + '\nend)()\n'
        planner = 'local planner=(function()\n' + (behaviors / 'flightpath-plan.lua').read_text() + '\nend)()\n'
        child = (behaviors / 'flightpath-activation.lua').read_text()
        self.assertEqual(self.bundle(), tasks + planner + child)
        self.assertEqual(self.bundle('--task-runtime'), planner + child)

    def test_missing_child_emits_no_partial_module(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / 'dev').mkdir(); (root / 'behaviors').mkdir()
            helper = root / 'dev/flightpath-bundle'
            helper.write_bytes((m.ROOT / 'dev/flightpath-bundle').read_bytes())
            for name in ('task-stack.lua', 'flightpath-plan.lua'):
                (root / 'behaviors' / name).write_text('return {}')
            result = subprocess.run([sys.executable, '-B', str(helper)], capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stdout, b'')
            self.assertIn(b'flightpath-activation.lua', result.stderr)

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'compiled local typed bridge not requested')
    def test_real_runtime_prefix_exports_child_and_retains_unknown_memory(self):
        bridge = m.Bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'], m.ROOT / 'modules')
        rpc = FakeRPC()
        goal = dict(id='flight', kind='flightpath_activation', params={}, observations={},
                    allow=['buddy-actions.status'])
        waiting = dict(id='flight:7', method='buddy-actions.activate_flightpath')
        memory = dict(serial=7, stack=[dict(kind='flightpath_activation', waiting=waiting,
                                          stage='observe', parentToken='parent-owned')])
        value = dict(goal=goal, body=dict(sessionId='aw-test', selfGuid='87'), now=1,
                     observations={}, memory=memory,
                     pending=[dict(waiting, effect='mutation', outcome='pending')])
        original = copy.deepcopy(value)
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder).resolve()
            source = root / 'child.lua'
            source.write_text(self.bundle('--task-runtime'))
            with m.Store(root / 'state') as store:
                runner = m.Runner(store, bridge, rpc, 87, 'aw-test', goal, source,
                                  m.ROOT / 'behaviors/task-stack.lua')
                result = runner.evaluate(value)
                self.assertEqual(runner.data['goodRevision'], hashlib.sha256(self.bundle().encode()).hexdigest())
                self.assertEqual(result, bridge.evaluate(self.bundle(), value))
        self.assertEqual(result['phase'], 'blocked_on_ambiguous_call')
        self.assertEqual(result['memory'], memory)
        self.assertFalse(result['done'])
        self.assertNotIn('action', result)
        self.assertEqual(value, original)
        self.assertEqual(rpc.calls, [])


class BridgeDiagnosticsTests(unittest.TestCase):
    @staticmethod
    def multi_body_frame():
        return {'observations': [{'guid': str(body), 'items': [
            {'itemGuid': str(0x4000000000000000 + body*1000 + slot),
             'entry': 100, 'stackCount': 1, 'metadataKnown': True}
            for slot in range(100)]} for body in range(8)], 'memory': {'stage': 'observe'}}

    def test_explicit_value_budget_roundtrips_large_frame_and_keeps_default_argv(self):
        value = self.multi_body_frame()
        self.assertGreater(len(m.packed(value, 262144)), m.MAX_INPUT)
        with patch.object(m.subprocess, 'run') as child:
            with self.assertRaisesRegex(m.Error, 'json_size_bound'):
                m.Bridge('/not/executed', '/unused').evaluate('return {}', value)
            child.assert_not_called()
        def echo(command, **kwargs):
            self.assertEqual(command[command.index('--value-bytes')+1], '262144')
            self.assertEqual(command[command.index('--execution-ms')+1], '1000')
            self.assertFalse(kwargs.get('shell', False))
            self.assertEqual(m.decoded(kwargs['input']), value)
            return subprocess.CompletedProcess(command, 0, stdout=kwargs['input']+b'\n', stderr=b'')
        with patch.object(m.subprocess, 'run', side_effect=echo):
            self.assertEqual(m.Bridge('/not/executed', '/unused', value_bytes=262144, execution_ms=1000).evaluate('return {}', value), value)
        with patch.object(m.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, stdout=b'{}\n', stderr=b'')) as child:
            m.Bridge('/not/executed', '/unused').evaluate('return {}', {})
            self.assertNotIn('--value-bytes', child.call_args.args[0])
            self.assertNotIn('--execution-ms', child.call_args.args[0])
        for bad in (0, -1, True, 1.5):
            with self.assertRaisesRegex(m.Error, 'positive_value_budget_required'):
                m.Bridge('/not/executed', '/unused', value_bytes=bad)
        for bad in (0, -1, True, 1.5, 9223372036855):
            with self.assertRaisesRegex(m.Error, 'positive_execution_budget_required'):
                m.Bridge('/not/executed', '/unused', execution_ms=bad)

    def test_bridge_timeout_defaults_to_six_seconds_and_is_configurable(self):
        ok = subprocess.CompletedProcess([], 0, stdout=b'{}\n', stderr=b'')
        with patch.object(m.subprocess, 'run', return_value=ok) as child:
            m.Bridge('/not/executed', '/unused').evaluate('return {}', {})
            self.assertEqual(child.call_args.kwargs['timeout'], 6)
            m.Bridge('/not/executed', '/unused', call_timeout_seconds=30).evaluate('return {}', {})
            self.assertEqual(child.call_args.kwargs['timeout'], 30)
        with patch.object(m.subprocess, 'run', side_effect=subprocess.TimeoutExpired('luapolicy', 30)):
            with self.assertRaisesRegex(m.Error, 'typed_bridge_unavailable'):
                m.Bridge('/not/executed', '/unused', call_timeout_seconds=30).evaluate('return {}', {})
        for bad in (0, -1, float('nan'), float('inf'), 601):
            with self.assertRaisesRegex(m.Error, 'positive_bridge_timeout_required'):
                m.Bridge('/not/executed', '/unused', call_timeout_seconds=bad)

    def test_execution_profile_is_opt_in_and_preserves_explicit_budgets(self):
        ok = subprocess.CompletedProcess([], 0, stdout=b'{}\n', stderr=b'')
        with patch.object(m.subprocess, 'run', return_value=ok) as child:
            bridge = m.Bridge('/not/executed', '/unused', execution_profile='session')
            bridge.evaluate('return {}', {})
            command = child.call_args.args[0]
            self.assertEqual(command[command.index('--execution-profile')+1], 'session')
            self.assertNotIn('--execution-ms', command)
            self.assertNotIn('--value-bytes', command)
            bridge.describe()
            self.assertNotIn('--execution-profile', child.call_args.args[0])
            bridge.validate('module.method', {})
            self.assertNotIn('--execution-profile', child.call_args.args[0])
            generic = m.Bridge('/not/executed', '/unused')
            generic.evaluate('return {}', {}, default_execution_profile='session')
            self.assertIn('--execution-profile', child.call_args.args[0])
            generic.evaluate('return {}', {})
            self.assertNotIn('--execution-profile', child.call_args.args[0])
            explicit = m.Bridge('/not/executed', '/unused', execution_ms=1000)
            explicit.evaluate('return {}', {}, default_execution_profile='session')
            command = child.call_args.args[0]
            self.assertEqual(command[command.index('--execution-ms')+1], '1000')
            self.assertNotIn('--execution-profile', command)
        with self.assertRaisesRegex(m.Error, 'exclusive_execution_budget_required'):
            m.Bridge('/not/executed', '/unused', execution_ms=1000, execution_profile='session')
        with self.assertRaisesRegex(m.Error, 'known_execution_profile_required'):
            m.Bridge('/not/executed', '/unused', execution_profile='unknown')
        bad = subprocess.CompletedProcess([], 1, stdout=b'', stderr=b'unknown execution-profile flag')
        with patch.object(m.subprocess, 'run', return_value=bad) as child:
            with self.assertRaisesRegex(m.BridgeFailure, 'unknown execution-profile'):
                m.Bridge('/not/executed', '/unused', execution_profile='session').evaluate('return {}', {})
            self.assertEqual(child.call_count, 1)

    def test_value_budget_bounds_child_output_and_large_failure_evidence(self):
        value = {'memory': {'text': 'x'*(40*1024)}}
        failure = subprocess.CompletedProcess([], 1, stdout=b'', stderr=b'actual native rejection')
        with patch.object(m.subprocess, 'run', return_value=failure):
            with self.assertRaisesRegex(m.BridgeFailure, 'actual native rejection') as caught:
                m.Bridge('/not/executed', '/unused', value_bytes=131072).evaluate('return {}', value)
            self.assertGreater(caught.exception.evidence['components']['memory']['bytes'], m.MAX_INPUT)
        oversized = subprocess.CompletedProcess([], 0, stdout=b'"'+b'x'*131072+b'"\n', stderr=b'')
        with patch.object(m.subprocess, 'run', return_value=oversized):
            with self.assertRaisesRegex(m.Error, 'typed_bridge_output_bound'):
                m.Bridge('/not/executed', '/unused', value_bytes=131072).evaluate('return {}', {})

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'compiled typed bridge not requested')
    def test_real_configured_bridge_roundtrips_larger_observation_objects(self):
        value = self.multi_body_frame()
        bridge = m.Bridge(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), m.ROOT/'modules', value_bytes=262144, execution_ms=1000)
        self.assertEqual(bridge.evaluate('return {decide=function(frame)return frame end}', value), value)

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'compiled typed bridge not requested')
    def test_long_lived_policy_process_answers_like_forked_calls(self):
        binary = os.environ['BUDDY_LUAPOLICY_TEST_BINARY']
        source = 'local n=0 return {decide=function(f) n=n+1 return {seen=f.x, n=n} end}'
        broken = 'return {decide=function(f) return f.missing.field end}'
        def answers(bridge):
            result = []
            for call in (lambda: bridge.evaluate(source, {'x': 1}),
                         lambda: bridge.evaluate(source, {'x': 'two\nlines'}, default_execution_profile='session'),
                         lambda: bridge.evaluate(broken, {'x': 3}),
                         lambda: bridge.validate('buddy-actions.travel_to', {'x': 1, 'y': 2, 'z': 3}),
                         lambda: bridge.validate('buddy-actions.nope', {}),
                         lambda: sorted(bridge.describe())):
                try: result.append(('ok', call()))
                except m.BridgeFailure as failure: result.append(('failure', str(failure), failure.evidence))
            return result
        forked = answers(m.Bridge(binary, m.ROOT/'modules', execution_ms=1000))
        served = m.Bridge(binary, m.ROOT/'modules', execution_ms=1000, persistent=True)
        try:
            with patch.object(m.subprocess, 'run', side_effect=AssertionError('forked a call')):
                self.assertEqual(answers(served), forked)
            first = served.server.process
            self.assertIsNone(first.poll())
            # A crashed process: this call forks as before, the next starts a new one.
            first.kill(); first.wait()
            self.assertEqual(served.evaluate(source, {'x': 4}), {'seen': 4, 'n': 1})
            self.assertEqual(served.evaluate(source, {'x': 5}), {'seen': 5, 'n': 1})
            self.assertIsNot(served.server.process, first)
            self.assertIsNone(served.server.process.poll())
            # A replaced binary is picked up on the next call.
            with tempfile.TemporaryDirectory() as folder:
                copy_path = Path(folder)/'luapolicy'
                copy_path.write_bytes(Path(binary).read_bytes()); copy_path.chmod(0o700)
                moved = m.Bridge(str(copy_path), m.ROOT/'modules', execution_ms=1000, persistent=True)
                moved.evaluate(source, {'x': 6})
                before = moved.server.process
                replacement = Path(folder)/'luapolicy.new'
                replacement.write_bytes(Path(binary).read_bytes()); replacement.chmod(0o700)
                os.replace(replacement, copy_path)
                moved.evaluate(source, {'x': 7})
                self.assertIsNot(moved.server.process, before)
                self.assertIsNotNone(before.poll())
                moved.close()
        finally:
            served.close()

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'compiled typed bridge not requested')
    def test_long_lived_policy_process_timeout_is_the_typed_failure(self):
        bridge = m.Bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'], m.ROOT/'modules', execution_ms=60000, call_timeout_seconds=0.5, persistent=True)
        try:
            with self.assertRaisesRegex(m.Error, 'typed_bridge_unavailable'):
                bridge.evaluate('return {decide=function(f) while true do end end}', {})
            self.assertIsNone(bridge.__dict__.get('server'))
            self.assertEqual(bridge.evaluate('return {decide=function(f) return {ok=true} end}', {}), {'ok': True})
        finally:
            bridge.close()

    def test_rpc_keeps_bound_server_rejection_distinct_from_unknown_transport(self):
        rpc=m.RPC('http://127.0.0.1:8090/rpc')
        response=io.BytesIO(json.dumps({'jsonrpc':'2.0','id':1,'error':{
            'code':9,'message':'navigation polygon path is partial\n'+'x'*400}}).encode())
        with patch.object(rpc.opener,'open',return_value=response):
            with self.assertRaisesRegex(m.Error,r'rpc_rejected\(9\): navigation polygon path is partial') as caught:
                rpc.call('buddy-actions.plan_route_leg',{})
        self.assertNotIn('\n',str(caught.exception))
        self.assertLessEqual(len(str(caught.exception)),220)
        with patch.object(rpc.opener,'open',side_effect=ConnectionRefusedError):
            with self.assertRaisesRegex(m.Error,'^rpc_result_unconfirmed$'):
                rpc.call('buddy-actions.plan_route_leg',{})

    def test_rpc_rejection_preserves_structured_same_request_provenance(self):
        rpc=m.RPC('http://127.0.0.1:8090/rpc')
        data=dict(module='buddy-actions',method='create_item',grpc_status='FailedPrecondition',
                  grpc_message='stationary caster required',grpc_details=[])
        response=io.BytesIO(json.dumps(dict(jsonrpc='2.0',id=1,error=dict(
            code=-32000,message='native rejection',data=data))).encode())
        with patch.object(rpc.opener,'open',return_value=response):
            with self.assertRaises(m.RPCRejected) as caught:
                rpc.call('buddy-actions.create_item',{})
        error=caught.exception
        self.assertIsInstance(error,m.Error)
        self.assertEqual((error.method,error.url,error.request_id,error.code),
            ('buddy-actions.create_item',rpc.url,1,-32000))
        self.assertEqual(error.data,data)
        self.assertEqual(str(error),'rpc_rejected(-32000): native rejection')

    def test_rpc_does_not_trust_rejection_for_a_different_request(self):
        rpc=m.RPC('http://127.0.0.1:8090/rpc')
        response=io.BytesIO(b'{"jsonrpc":"2.0","id":2,"error":{"code":9,"message":"wrong reply"}}')
        with patch.object(rpc.opener,'open',return_value=response):
            with self.assertRaisesRegex(m.Error,'^rpc_result_unconfirmed$'):
                rpc.call('buddy-actions.plan_route_leg',{})

    def test_rejected_bridge_preserves_bounded_actual_reason_without_success(self):
        reply = subprocess.CompletedProcess([], 1, stdout=b'{"done":true}',
            stderr=b'invalid behavior input: node bound\n'+b'x'*1000+b'\x00')
        with patch.object(m.subprocess, 'run', return_value=reply):
            with self.assertRaisesRegex(m.Error, 'typed_bridge_rejected: invalid behavior input: node bound') as caught:
                m.Bridge('/not/executed', '/unused').evaluate('return {}', {})
        self.assertLessEqual(len(str(caught.exception)), len('typed_bridge_rejected: ')+192)
        self.assertNotIn('\n', str(caught.exception)); self.assertNotIn('\x00', str(caught.exception))

    @unittest.skipUnless((m.ROOT/'data/bin/luapolicy').is_file(), 'local pure bridge unavailable')
    def test_actual_native_node_rejection_is_distinct_from_small_valid_frame(self):
        bridge = m.Bridge(m.ROOT/'data/bin/luapolicy', m.ROOT/'modules')
        source = 'return {decide=function(s) return {phase="valid"} end}'
        self.assertEqual(bridge.evaluate(source, {})['phase'], 'valid')
        value = {'rows': [[1]*128 for _ in range(32)]}
        self.assertLess(len(m.packed(value)), m.MAX_INPUT)
        with self.assertRaisesRegex(m.BridgeFailure, 'policy value exceeds node, byte or depth bounds') as caught:
            bridge.evaluate(source, value)
        self.assertEqual(caught.exception.evidence['inputBytes'], len(m.packed(value, m.MAX_INPUT)))
        self.assertGreater(caught.exception.evidence['conversionNodes'], 4096)
        self.assertEqual(m.decoded(caught.exception.frame), value)


class RuntimeTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory(); self.addCleanup(folder.cleanup)
        self.root = Path(folder.name).resolve()
        self.source, self.library = self.root / 'source.lua', self.root / 'library.lua'
        self.source.write_text('return {decide=function(s) return {} end} --GOOD')
        self.library.write_text('return {}')
        self.bridge, self.rpc = FakeBridge(), FakeRPC()
        self.goal = dict(id='supplies', kind='shopping', params={'entry': 4498},
            observations={'stock': dict(method='vendor.state', params={}, select=['count', 'items.*.entry'])},
            allow=['vendor.state', 'vendor.list', 'vendor.buy'])
        self.folder = self.root / 'state'
        self.shared = m.SharedBoard(self.root / 'shared')

    def runner(self, store, **options):
        return m.Runner(store, self.bridge, self.rpc, 87, 'aw-test', self.goal, self.source, self.library, shared=self.shared, **options)

    def buy(self, request='buy-1'):
        return dict(memory={'attempted': True}, phase='buying', action=dict(id=request, method='vendor.buy', params={'quantity': 1}))

    def purchases(self): return [v for v in self.rpc.calls if v[0] == 'vendor.buy']

    def test_unrelated_task_does_not_read_or_compile_optional_reward_policy(self):
        original_read = m.read_file
        def read(path, *args, **kwargs):
            if Path(path).name == 'quest-rewards.lua':
                raise FileNotFoundError('optional reward policy unavailable')
            return original_read(path, *args, **kwargs)
        with m.Store(self.folder) as store, patch.object(m, 'read_file', side_effect=read):
            runner = self.runner(store)
            runner.tick()
        self.assertEqual(runner.data['phase'], 'waiting')
        self.assertEqual(len(self.bridge.sources), 1)
        self.assertNotIn('quest_rewards', self.bridge.sources[0])
        self.assertEqual(self.purchases(), [])

    def test_reward_composition_defaults_only_its_evaluations_to_session(self):
        with m.Store(self.folder) as store:
            runner = m.Runner(store, self.bridge, self.rpc, 87, 'aw-test', self.goal,
                self.source, self.library, shared=self.shared,
                reward_policy=m.ROOT/'behaviors/quest-rewards.lua')
            runner.tick()
            revision = runner.data['goodRevision']
            self.source.write_text('BROKEN')
            runner.tick()
        self.assertEqual(self.bridge.execution_profiles, ['session', 'session', 'session'])
        self.assertEqual(runner.data['goodRevision'], revision)
        self.assertNotEqual(runner.data['rejectedRevision'], revision)
        self.assertEqual(runner.data['phase'], 'waiting')
        self.assertEqual(self.purchases(), [])

    def test_generic_runner_does_not_select_an_execution_profile(self):
        with m.Store(self.folder) as store:
            self.runner(store).tick()
        self.assertEqual(self.bridge.execution_profiles, [None])

    def test_native_failure_keeps_exact_private_frame_and_preserves_pending(self):
        self.bridge.decide = lambda _: self.buy()
        self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('lost')) if method == 'vendor.buy' else None
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            pending = copy.deepcopy(runner.data['pending'])
            def reject(_source, value):
                raise m.BridgeFailure('evaluate', 'policy value exceeds node, byte or depth bounds',
                                      m.packed(value, m.MAX_INPUT))
            self.bridge.evaluate = reject
            with self.assertRaises(m.BridgeFailure): runner.tick()
            saved = store.load()
            self.assertEqual(saved['pending'], pending)
            evidence = saved['bridgeFailure']
            raw = m.read_file(self.folder/evidence['inputFile'], m.MAX_INPUT, True)
            self.assertEqual(len(raw), evidence['inputBytes'])
            self.assertEqual(m.hashlib.sha256(raw).hexdigest(), evidence['inputSHA256'])
            self.assertEqual(m.decoded(raw)['pending'], pending)
            self.assertIn('observations.stock', evidence['components'])
            self.assertEqual(len(self.purchases()), 1)

    def test_previously_good_source_rechecks_new_frame_without_erasing_rejection(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            revision = runner.data['goodRevision']
            runner.data['rejectedRevision'] = revision
            def decide(value):
                if value['now'] == 1:
                    raise m.BridgeFailure('evaluate', 'input node bound', m.packed(value,m.MAX_INPUT))
                return dict(memory=value['memory'], phase='fresh_frame_valid')
            self.bridge.decide = decide
            frame = dict(memory=runner.data['memory'], now=1)
            with self.assertRaises(m.BridgeFailure): runner.evaluate(frame)
            self.assertEqual(store.load()['bridgeFailure']['stage'], 'fallback')
            result = runner.evaluate(dict(frame, now=2))
            self.assertEqual(result['phase'], 'fresh_frame_valid')
            self.assertEqual(runner.data['rejectedRevision'], revision)
            self.assertEqual(runner.data['pending'], [])
            # A different, invalid source remains quarantined on later frames.
            self.source.write_text('BROKEN')
            runner.evaluate(dict(frame, now=2))
            bad_revision = runner.data['rejectedRevision']
            self.bridge.sources.clear()
            runner.evaluate(dict(frame, now=3))
            self.assertEqual(runner.data['rejectedRevision'], bad_revision)
            self.assertFalse(any('BROKEN' in source for source in self.bridge.sources))

    def enable_run(self, runner, store):
        runner.data['run'] = dict(instance='a'*32, pid=os.getpid(), active=True)
        runner.persist()
        runner.stopped = lambda: m.stop_requested(store, runner.data)

    def audit(self,runner,count):
        import hashlib
        for index in range(count):
            params=dict(quantity=index,note='observed audit evidence '*10)
            row=dict(id='audit-'+str(index),method='vendor.buy',params=params,effect='mutation',
                     requestSHA256=hashlib.sha256(m.packed(dict(method='vendor.buy',params=params))).hexdigest(),
                     reservedAt=100.0,sourceRevision='a'*64,outcome='rpc_result')
            runner.data['attempts'].append(row)
        return runner.data['attempts']

    def test_replace_checks_descriptor_without_reading_target(self):
        with m.Store(self.folder) as store:
            target = self.folder/'record'
            store.write('record', b'old')
            real_fdopen = os.fdopen
            def write_only(fd, mode, **kwargs):
                self.assertEqual(mode, 'wb')
                return real_fdopen(fd, mode, **kwargs)
            with patch.object(os, 'fdopen', side_effect=write_only), patch.object(os, 'read', side_effect=AssertionError):
                store.write('record', b'new')
            self.assertEqual(target.read_bytes(), b'new')
            with self.assertRaises(m.Error): store.write('record', b'x', 2)
            with patch.object(os, 'geteuid', return_value=os.geteuid()+1):
                with self.assertRaises(m.Error): store.write('record', b'x')
            target.chmod(0o644)
            with self.assertRaises(m.Error): store.write('record', b'x')
            target.chmod(0o600)
            os.link(target, self.folder/'other')
            with self.assertRaises(m.Error): store.write('record', b'x')
            target.unlink()
            target.symlink_to(self.folder/'other')
            with self.assertRaises(OSError): store.write('record', b'x')
            target.unlink()
            os.mkfifo(target)
            with self.assertRaises(m.Error): store.write('record', b'x')

    def test_legacy_migration_and_late_query_resolution_keep_dispatch_order(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            rows = self.audit(runner, 12)
            store.save(dict(runner.data, attempts=list(rows)))
            self.assertEqual(json.loads((self.folder/'state.json').read_bytes())['version'], 1)
            runner = self.runner(store)
            def lose(method, params):
                if method == 'vendor.list': raise m.Error('lost')
            self.rpc.hook = lose
            for n in range(2):
                runner.request(dict(id='q'+str(n), method='vendor.list', params=dict(n=n)))
            self.rpc.hook = lambda *_: None
            runner.request(dict(id='later', method='vendor.list', params={}))
            for n in (1, 0):
                runner = self.runner(store)
                self.bridge.decide = lambda _: dict(memory={}, phase='resolved', resolve=dict(
                    id='q'+str(n), observation='stock', path='count', equals=0, outcome='observed'))
                runner.tick()
                self.assertEqual(len(store.load()['pending']), n)
            data = store.load()
            self.assertEqual(data['attempts'][:12], rows)
            self.assertEqual([r['id'] for r in data['attempts'][12:]], ['q0','q1','later'])
            self.assertEqual(data['attempts'][12]['error'], 'lost')
            raw = json.loads((self.folder/'state.json').read_bytes())
            self.assertEqual(raw['version'], 2)
            self.assertNotIn('attempts', raw)
            with self.assertRaisesRegex(m.Error, 'already_attempted'):
                self.runner(store).request(dict(id='audit-0', method='vendor.list', params={}))
            log = self.folder/runner.data['attempts'].filename
            original = log.read_bytes()
            log.write_bytes(original.replace(b'audit-0', b'altered'))
            with self.assertRaisesRegex(m.Error, 'attempt_log_invalid'): store.load()
            log.write_bytes(original[:-1])
            with self.assertRaisesRegex(m.Error, 'attempt_log_short'): store.load()

    def test_unbound_log_collision_never_overwrites_existing_bytes(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            self.audit(runner, 1)
            store.save(dict(runner.data, attempts=list(runner.data['attempts'])))
            collision = m.uuid.uuid4()
            existing = self.folder/('attempts-' + collision.hex + '.jsonl')
            existing.write_bytes(b'unrelated'*200)
            existing.chmod(0o600)
            with patch.object(m.uuid, 'uuid4', return_value=collision):
                with self.assertRaises(FileExistsError):
                    self.runner(store).request(self.buy()['action'])
            self.assertEqual(self.purchases(), [])
            self.assertEqual(existing.read_bytes(), b'unrelated'*200)
            self.runner(store).persist()
            self.assertEqual(len(store.load()['attempts']), 1)
            self.assertEqual(existing.read_bytes(), b'unrelated'*200)

    def test_empty_legacy_and_zero_prefix_checkpoint_ignore_unbound_file(self):
        for legacy in (False, True):
            with m.Store(self.folder/str(legacy)) as store:
                runner = self.runner(store)
                if legacy:
                    store.save(dict(runner.data, attempts=[]))
                else:
                    runner.persist()
                existing = store.folder/'attempts.jsonl'
                existing.write_bytes(b'unbound'*200)
                existing.chmod(0o600)
                self.runner(store).request(self.buy()['action'])
                self.assertEqual(existing.read_bytes(), b'unbound'*200)
                self.assertEqual(store.load()['attempts'][0]['outcome'], 'rpc_result')

    def test_interrupted_first_settlement_keeps_unbound_file_and_pending(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            runner.persist()
            replace = os.replace
            def fail(src, dst):
                if list(self.folder.glob('attempts*.jsonl')): raise OSError('interrupted publication')
                replace(src, dst)
            with patch.object(os, 'replace', fail):
                with self.assertRaises(OSError): runner.request(self.buy()['action'])
            orphan, = self.folder.glob('attempts*.jsonl')
            before = orphan.read_bytes()
            self.assertTrue(before)
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            self.assertEqual(runner.data['pending'][0]['id'], 'buy-1')
            with self.assertRaisesRegex(m.Error, 'already_attempted'): runner.request(self.buy()['action'])
            runner.request(dict(id='later', method='vendor.list', params={}))
            self.assertNotEqual(runner.data['attempts'].filename, orphan.name)
            self.assertEqual(orphan.read_bytes(), before)
            self.assertEqual(len(store.load()['attempts']), 2)
            self.assertEqual(len(self.purchases()), 1)

    def test_failed_publication_recovers_only_committed_prefix(self):
        for after in (False, True):
            folder = self.folder/str(after)
            with m.Store(folder) as store:
                runner = self.runner(store)
                self.audit(runner, 10)
                runner.persist()
                original = folder/runner.data['attempts'].filename
                sync = store.sync_directory
                def fail():
                    if original.stat().st_size > prior: raise OSError('sync')
                    sync()
                prior = original.stat().st_size
                replace = os.replace
                def before(src, dst):
                    if original.stat().st_size > prior: raise OSError('rename')
                    replace(src, dst)
                with patch.object(store, 'sync_directory', fail) if after else patch.object(os, 'replace', before):
                    purchase = self.buy()['action']
                    purchase['params']['note'] = 'long result'*200
                    with self.assertRaises(OSError): runner.request(purchase)
                interrupted = original.read_bytes()
                with self.assertRaisesRegex(m.Error, 'checkpoint_reload_required'): runner.persist()
            with m.Store(folder) as store:
                resumed = self.runner(store)
                self.assertEqual(len(resumed.data['pending']), int(not after))
                with self.assertRaisesRegex(m.Error, 'already_attempted'): resumed.request(self.buy()['action'])
                resumed.request(dict(id='next', method='vendor.list', params={}))
                saved = store.load()
                self.assertEqual(len(saved['attempts']), 12)
                current = folder/saved['attempts'].filename
                if after:
                    self.assertEqual(current, original)
                else:
                    self.assertNotEqual(current, original)
                    self.assertLess(current.stat().st_size, len(interrupted))
                    self.assertEqual(original.read_bytes(), interrupted)
                    self.assertEqual(saved['pending'][0]['id'], 'buy-1')
                    self.assertEqual(saved['attempts'][10]['outcome'], 'pending')
                    self.assertEqual(saved['attempts'][11]['outcome'], 'rpc_result')
        self.assertEqual(len(self.purchases()), 2)

    def test_hot_checkpoint_and_settlement_do_not_traverse_or_rewrite_history(self):
        for count in (10, 4000):
            with m.Store(self.folder/str(count)) as store:
                runner = self.runner(store)
                rows = self.audit(runner, count)
                runner.persist()
                log = store.folder/runner.data['attempts'].filename
                prior = log.read_bytes()
                with patch.object(m.Attempts, '__iter__', side_effect=AssertionError), \
                        patch.object(m.Attempts, '__deepcopy__', side_effect=AssertionError), \
                        patch.object(store, 'write', wraps=store.write) as writes:
                    runner.persist()
                    self.assertEqual(log.stat().st_size, len(prior))
                    runner.request(self.buy()['action'])
                self.assertEqual(writes.call_count, 3)
                self.assertLess(sum(len(call.args[1]) for call in writes.call_args_list), 5000)
                self.assertLess(log.stat().st_size - len(prior), 512)
                self.assertTrue(log.read_bytes().startswith(prior))
                self.assertEqual(store.load()['attempts'], rows)

    def test_audit_budget_includes_log_and_reserves_lifecycle_space(self):
        with m.Store(self.folder, 2*m.LIFECYCLE_HEADROOM) as store:
            runner = self.runner(store)
            self.audit(runner, 300)
            with self.assertRaisesRegex(m.Error, 'controller_storage_budget_reached'): runner.persist()
            self.assertFalse(list(store.folder.glob('attempts*.jsonl')))
            store.save(runner.data, lifecycle=True)
            self.assertEqual(len(store.load()['attempts']), 300)
            with self.assertRaisesRegex(m.Error, 'controller_storage_budget_reached'):
                runner.request(self.buy()['action'])
            self.assertEqual(self.purchases(), [])

    def test_audit_fsync_failure_retains_reservation_and_missing_log_blocks_dispatch(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            self.audit(runner, 5)
            runner.persist()
            log = store.folder/runner.data['attempts'].filename
            sync = os.fsync
            def fail(fd):
                if os.fstat(fd).st_ino == log.stat().st_ino: raise OSError('audit sync')
                sync(fd)
            with patch.object(os, 'fsync', fail):
                with self.assertRaises(OSError): runner.request(self.buy()['action'])
            self.assertEqual(store.load()['pending'][0]['id'], 'buy-1')
            log.rename(self.folder/'moved')
            with self.assertRaises(FileNotFoundError):
                runner.request(dict(id='next', method='vendor.list', params={}))
            self.assertFalse(any(method == 'vendor.list' for method, _ in self.rpc.calls))
            with self.assertRaises(FileNotFoundError): self.runner(store)

    def test_controller_audit_above_64k_resumes_all_165_rows_without_lua_frame_growth_or_replay(self):
        with m.Store(self.folder) as store:
            runner=self.runner(store);rows=self.audit(runner,165)
            rows[-1]['outcome']='pending';runner.data['pending']=[rows[-1]];runner.persist()
            self.assertGreater((self.folder/runner.data['attempts'].filename).stat().st_size,m.MAX_POLICY_STATE)
            before=copy.deepcopy(rows);resumed=self.runner(store);resumed.tick()
            self.assertEqual(resumed.data['attempts'],before);self.assertEqual(resumed.data['pending'],[before[-1]])
            self.assertNotIn('attempts',self.bridge.inputs[-1]);m.packed(self.bridge.inputs[-1],m.MAX_INPUT)
            with self.assertRaisesRegex(m.Error,'already_attempted'):
                resumed.request(dict(id=rows[-1]['id'],method='vendor.buy',params=rows[-1]['params']))
            with self.assertRaisesRegex(m.Error,'pending_outcome_blocks_mutation'):
                resumed.request(dict(id='new-id',method='vendor.buy',params=rows[-1]['params']))
            self.assertEqual(self.purchases(),[]);self.assertEqual(m.MAX_POLICY_STATE,65536)
            with self.assertRaisesRegex(m.Error,'json_size_bound'):m.packed({'large':'x'*65536})

    def test_storage_headroom_and_independent_terminal_record_retire_failed_initial_save_preserving_audit(self):
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.audit(runner,360)
            runner.data['run']=dict(instance='a'*32,pid=os.getpid(),active=True)
            runner.persist();before=copy.deepcopy(runner.data['attempts'])
        goal=self.root/'goal.json';goal.write_text(json.dumps(self.goal));original=m.Store.save
        def save(store,value,lifecycle=False):
            if lifecycle:raise m.Error('controller_storage_budget_reached')
            return original(store,value,lifecycle=lifecycle)
        with patch.object(m,'Bridge',return_value=self.bridge),patch.object(m,'RPC',return_value=self.rpc),\
                patch.object(m.signal,'signal'),patch.object(m.Store,'save',save):
            with self.assertRaisesRegex(m.Error,'controller_storage_budget_reached'):
                m.main(['run','--guid','87','--session-id','aw-test','--rpc-url',self.rpc.url,
                        '--goal',str(goal),'--source',str(self.source),'--state-dir',str(self.folder),
                        '--controller-state-bytes',str(256*1024)])
        data=m.Store(self.folder).load()
        self.assertFalse(data['run']['active']);self.assertNotEqual(data['run']['instance'],'a'*32)
        self.assertEqual(data['hostError'],'controller_storage_budget_reached')
        self.assertEqual(data['attempts'],before);self.assertEqual(self.purchases(),[])
        self.assertLess((self.folder/'run-status.json').stat().st_size,16384)
        self.assertFalse(m.Store(self.folder).held())

    def test_stop_marker_binds_exact_body_instance_and_preserves_all_history(self):
        self.bridge.decide = lambda _: self.buy()
        self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('lost')) if method == 'vendor.buy' else None
        with m.Store(self.folder) as store:
            runner = self.runner(store); self.enable_run(runner, store); runner.tick()
            before = store.load()
            self.assertTrue(m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)['stopRequested'])
            self.assertTrue(m.stop_requested(store, runner.data))
            self.assertEqual(store.load(), before)
            with self.assertRaisesRegex(m.Error,'stopped_or_deadline'): runner.tick()
            for guid,sid,url in ((8,'aw-test',self.rpc.url),(87,'aw-other',self.rpc.url),(87,'aw-test',self.rpc.url+'x')):
                with self.assertRaisesRegex(m.Error,'stop_body_binding'): m.request_stop(store,guid,sid,url)
            runner.data['run']['instance']='b'*32;runner.persist()
            self.assertFalse(m.stop_requested(store,runner.data))
            self.assertEqual(len(self.purchases()),1)
        self.assertFalse(m.Store(self.folder).held())

    def test_stop_during_returned_call_keeps_authenticated_reply_and_never_replays(self):
        self.bridge.decide = lambda _: self.buy()
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.enable_run(runner,store)
            def stop(method,_):
                if method=='vendor.buy':m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)
            self.rpc.hook=stop;runner.tick()
            self.assertEqual(runner.data['last']['response']['receipt'],'owned-1')
            self.assertEqual(runner.data['pending'],[])
            self.assertEqual(runner.data['attempts'][0]['outcome'],'rpc_result')
            with self.assertRaisesRegex(m.Error,'stopped_or_deadline'):runner.tick()
            self.assertEqual(len(self.purchases()),1)

    def test_stop_during_lost_reply_keeps_issued_mutation_pending(self):
        self.bridge.decide=lambda _:self.buy()
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.enable_run(runner,store)
            def lost(method,_):
                if method=='vendor.buy':
                    m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)
                    raise m.Error('rpc_result_unconfirmed')
            self.rpc.hook=lost;runner.tick()
            self.assertEqual(runner.data['pending'][0]['id'],'buy-1')
            self.assertEqual(runner.data['attempts'][0]['outcome'],'pending')
            self.assertNotIn('response',runner.data['last'])
            with self.assertRaisesRegex(m.Error,'stopped_or_deadline'):runner.tick()
            self.assertEqual(len(self.purchases()),1)

    def reject_buy(self, status):
        def hook(method, params):
            if method == 'vendor.buy':
                raise m.RPCRejected(method, self.rpc.url, 1, -32000, 'rpc error: code = ' + status,
                    dict(module='vendor', method='buy', grpc_status=status, grpc_message='refused', grpc_details=[]))
        self.rpc.hook = hook

    def test_module_refusal_before_write_is_a_definite_result_and_the_runner_continues(self):
        # Live 14 Dec: share_quest refused a malformed request_id with
        # InvalidArgument and two questing runners stopped on it for good.
        self.bridge.decide = lambda state: self.buy('buy-2' if (state.get('last') or {}).get('outcome') == 'rejected_before_write' else 'buy-1')
        for status in ('InvalidArgument', 'FailedPrecondition'):
            with self.subTest(status=status), m.Store(self.folder / status) as store:
                self.rpc.calls = []
                self.reject_buy(status)
                runner = self.runner(store); self.enable_run(runner, store)
                runner.tick()
                saved = store.load()
                self.assertEqual(saved['pending'], [])
                self.assertEqual(saved['attempts'][0]['outcome'], 'rejected_before_write')
                self.assertEqual(saved['last']['outcome'], 'rejected_before_write')
                self.rpc.hook = lambda method, params: None
                runner.tick()  # A new, distinct press is admitted; the refused one is not replayed.
                self.assertEqual([p for p in self.purchases()], [('vendor.buy', {'quantity': 1})] * 2)
                self.assertEqual(store.load()['attempts'][1]['outcome'], 'rpc_result')

    def test_transport_or_foreign_rejection_stays_unknown(self):
        self.bridge.decide = lambda _: self.buy()
        for status in ('DeadlineExceeded', 'Unavailable', 'Internal'):
            with self.subTest(status=status), m.Store(self.folder / status) as store:
                self.reject_buy(status)
                runner = self.runner(store); self.enable_run(runner, store)
                runner.tick()
                self.assertEqual(store.load()['attempts'][0]['outcome'], 'pending')
                self.assertEqual(len(store.load()['pending']), 1)
        error = m.RPCRejected('vendor.buy', self.rpc.url, 1, -32000, 'x', dict(module='other', method='buy', grpc_status='InvalidArgument'))
        self.assertFalse(m.rejected_before_write(error, 'vendor.buy'))  # Another module's refusal proves nothing here.

    def test_stop_after_reservation_prevents_write_and_records_no_dispatch_not_success(self):
        self.bridge.decide=lambda _:self.buy()
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.enable_run(runner,store);save=store.save
            def save_and_stop(data):
                save(data)
                if data['pending']:m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)
            with patch.object(store,'save',side_effect=save_and_stop):runner.tick()
            self.assertEqual(self.purchases(),[])
            self.assertEqual(store.load()['pending'],[])
            self.assertEqual(store.load()['attempts'][0]['id'],'buy-1')
            self.assertEqual(store.load()['attempts'][0]['outcome'],'not_dispatched')
            self.assertNotIn('response',store.load()['last'])
            self.runner(store)  # The durable terminal row remains a valid, non-replayable history.

    def test_private_stop_marker_and_crashed_or_inactive_host_cannot_claim_cleanup(self):
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.enable_run(runner,store)
            target=self.folder/('stop-'+'a'*32+'.json')
            outside=self.root/'outside';outside.write_text('{}');outside.chmod(0o600);target.symlink_to(outside)
            with self.assertRaises(OSError):m.request_stop(store,87,'aw-test',self.rpc.url)
            target.unlink();target.write_text('{}');target.chmod(0o600)
            with self.assertRaisesRegex(m.Error,'stop_request_binding'):m.stop_requested(store,runner.data)
            target.unlink();runner.data['run']['active']=False;runner.persist()
            self.assertFalse(m.request_stop(store,87,'aw-test',self.rpc.url)['stopRequested'])
        # An abandoned active flag without a live lock is not a live stop request.
        data=m.Store(self.folder).load();data['run']['active']=True;m.Store(self.folder).save(data)
        self.assertFalse(m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)['stopRequested'])

    def test_cli_cooperative_exit_releases_lock_without_clearing_pending(self):
        self.bridge.decide=lambda _:self.buy()
        self.rpc.hook=lambda method,_:(_ for _ in ()).throw(m.Error('lost')) if method=='vendor.buy' else None
        goal=self.root/'goal.json';goal.write_text(json.dumps(self.goal))
        def stop(_):m.request_stop(m.Store(self.folder),87,'aw-test',self.rpc.url)
        with patch.object(m,'Bridge',return_value=self.bridge),patch.object(m,'RPC',return_value=self.rpc),\
                patch.object(m.signal,'signal'),patch.object(m.time,'sleep',side_effect=stop),patch('sys.stdout',new=io.StringIO()):
            self.assertEqual(m.main(['run','--guid','87','--session-id','aw-test','--rpc-url',self.rpc.url,
                '--goal',str(goal),'--source',str(self.source),'--state-dir',str(self.folder)]),0)
        data=m.Store(self.folder).load()
        self.assertFalse(data['run']['active']);self.assertGreater(data['run']['stoppedAt'],0)
        self.assertEqual(data['run']['sourcePath'],str(self.source.absolute()))
        self.assertEqual(data['pending'][0]['id'],'buy-1');self.assertEqual(len(self.purchases()),1)
        self.assertFalse(m.Store(self.folder).held())

    def test_cli_error_stamps_actual_run_and_normal_restart_retains_old_error_provenance(self):
        self.source.write_text('BROKEN');goal=self.root/'goal.json';goal.write_text(json.dumps(self.goal))
        argv=['run','--guid','87','--session-id','aw-test','--rpc-url',self.rpc.url,
            '--goal',str(goal),'--source',str(self.source),'--state-dir',str(self.folder)]
        with patch.object(m,'Bridge',return_value=self.bridge),patch.object(m,'RPC',return_value=self.rpc),\
                patch.object(m.signal,'signal'),patch('sys.stdout',new=io.StringIO()):
            with self.assertRaisesRegex(m.Error,'no_valid_policy'):m.main(argv)
            failed=m.Store(self.folder).load();old=failed['run']['instance']
            self.assertFalse(failed['run']['active'])
            self.assertEqual(failed['hostErrorInstance'],old);self.assertEqual(failed['policyErrorInstance'],old)
            self.source.write_text('return {} --GOOD')
            self.bridge.decide=lambda value:dict(memory=value['memory'],phase='complete',done=True)
            self.assertEqual(m.main(argv),0)
        current=m.Store(self.folder).load()
        self.assertNotEqual(current['run']['instance'],old);self.assertFalse(current['run']['active'])
        self.assertEqual(current['hostError'],failed['hostError']);self.assertEqual(current['hostErrorInstance'],old)
        self.assertEqual(current['policyError'],'')

    def test_receipt_survives_observation_reads_and_completed_restart(self):
        def decide(value):
            if value['last']:
                self.assertEqual(value['last']['response']['receipt'], 'owned-1')
                return dict(memory={'receipt': value['last']['response']}, phase='complete', done=True)
            return self.buy()
        self.bridge.decide = decide
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            def hook(method, params):
                if method == 'vendor.buy':
                    saved = store.load()
                    self.assertEqual(saved['memory'], {'attempted': True})
                    self.assertEqual(saved['pending'][0]['id'], 'buy-1')
                    self.assertEqual(saved['pending'][0]['params'], params)
            self.rpc.hook = hook
            runner.tick(); runner.tick()
            self.assertTrue(runner.data['done']); self.assertEqual(runner.data['pending'], [])
            self.assertEqual(self.bridge.descriptions, 1)
        with m.Store(self.folder) as store:
            self.runner(store).tick()
        self.assertEqual(len(self.purchases()), 1)
        self.assertEqual(self.bridge.inputs[0]['body'], {'sessionId': 'aw-test', 'selfGuid': '87'})
        self.assertEqual(self.bridge.inputs[0]['observations'], {'stock': {'count': 0, 'items': [{'entry': 4498}]}})

    def test_lost_write_reply_restart_never_replays_same_or_new_id_until_predicate(self):
        self.bridge.decide = lambda _: self.buy()
        def lose(method, params):
            if method == 'vendor.buy': self.rpc.count = 1; raise m.Error('rpc_result_unconfirmed')
        self.rpc.hook = lose
        with m.Store(self.folder) as store: self.runner(store).tick()
        self.rpc.hook = lambda *_: None
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            with self.assertRaisesRegex(m.Error, 'already_attempted'): runner.tick()
            self.bridge.decide = lambda _: self.buy('new-id-cannot-bypass')
            with self.assertRaisesRegex(m.Error, 'pending_outcome_blocks'): runner.tick()
            self.bridge.decide = lambda _: dict(memory={}, phase='resolved', resolve=dict(
                id='buy-1', observation='stock', path='count', equals=1, outcome='actual_inventory_count_observed'))
            runner.tick()
            self.assertEqual(runner.data['pending'], [])
            self.assertEqual(runner.data['attempts'][0]['outcome'], 'policy_observation_resolution')
            self.assertIn('rpc_result_unconfirmed', runner.data['attempts'][0]['error'])
            self.bridge.decide = lambda _: dict(memory={}, phase='complete', done=True)
            runner.tick()
        self.assertEqual(len(self.purchases()), 1)

    def test_ambiguous_query_not_reissued_but_other_fresh_reads_queries_allowed(self):
        self.goal['observations']['catalog'] = dict(method='vendor.list', params={}, select=['items.*.entry'])
        def lose(method, params):
            if method == 'vendor.list': raise m.Error('rpc_result_unconfirmed')
        self.rpc.hook = lose
        with m.Store(self.folder) as store: self.runner(store).tick()
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            self.assertEqual(len(runner.data['pending']), 1)
            self.assertEqual(len([v for v in self.rpc.calls if v[0] == 'vendor.list']), 1)
            self.rpc.hook = lambda *_: None
            self.bridge.decide = lambda _: dict(memory={}, phase='query_other', action=dict(
                id='another-query', method='vendor.list', params={'entry': 1}))
            runner.tick()
            self.assertEqual(len(runner.data['pending']), 1)
            self.assertEqual(len([v for v in self.rpc.calls if v[0] == 'vendor.list']), 2)

    def test_resolution_requires_fresh_selected_exact_value_never_missing_or_boolean_coercion(self):
        self.bridge.decide = lambda _: self.buy()
        self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('lost')) if method == 'vendor.buy' else None
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            self.rpc.hook = lambda *_: None
            for path, expected in [('missing', None), ('count', True), ('count', 99)]:
                self.bridge.decide = lambda _, p=path, e=expected: dict(memory={}, phase='resolve', resolve=dict(
                    id='buy-1', observation='stock', path=p, equals=e))
                with self.assertRaisesRegex(m.Error, 'predicate_not_observed'): runner.tick()
                self.assertEqual(len(runner.data['pending']), 1)
            self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('read_failed')) if method == 'vendor.state' else None
            with self.assertRaisesRegex(m.Error, 'fresh_resolution'): runner.tick()
            self.bridge.decide = lambda _: dict(memory={}, phase='done', done=True)
            with self.assertRaisesRegex(m.Error, 'prevents_done'): runner.tick()
            self.assertFalse(store.load()['done'])

    def test_hot_source_invalid_candidate_falls_back_across_restart_then_new_revision(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick(); old = runner.data['goodRevision']
        self.source.write_text('BROKEN syntax')
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            self.assertEqual(runner.data['goodRevision'], old)
            self.assertTrue(runner.data['policyError'])
            attempts = len([s for s in self.bridge.sources if 'BROKEN' in s])
            runner.tick()
            self.assertEqual(len([s for s in self.bridge.sources if 'BROKEN' in s]), attempts)
            self.source.write_text('return {} --NEW')
            runner.tick(); self.assertNotEqual(runner.data['goodRevision'], old)
            self.assertEqual(runner.data['policyError'], '')
        self.assertEqual(self.purchases(), [])

    def test_changed_body_before_tick_or_final_write_has_no_dispatch(self):
        self.bridge.decide = lambda _: self.buy()
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            self.rpc.sid = 'aw-other'
            with self.assertRaisesRegex(m.Error, 'body_changed'): runner.tick()
            self.assertEqual(self.purchases(), [])
            self.rpc.sid = 'aw-test'
            def decide(_): self.rpc.sid = 'aw-other'; return self.buy()
            self.bridge.decide = decide
            with self.assertRaisesRegex(m.Error, 'body_changed'): runner.tick()
            self.assertEqual(self.purchases(), []); self.assertEqual(store.load()['pending'], [])

    def test_body_change_during_reservation_or_reply_retains_pending_never_claims_result(self):
        self.bridge.decide = lambda _: self.buy()
        with m.Store(self.folder) as store:
            runner = self.runner(store); save = store.save
            def replace_after_reservation(data):
                save(data)
                if data['pending']: self.rpc.sid = 'aw-replacement'
            with patch.object(store, 'save', side_effect=replace_after_reservation):
                with self.assertRaisesRegex(m.Error, 'body_changed'): runner.tick()
            self.assertEqual(self.purchases(), [])
            self.assertEqual(store.load()['pending'][0]['id'], 'buy-1')
        self.rpc.sid = 'aw-test'
        with m.Store(self.root / 'post-reply') as store:
            runner = self.runner(store)
            def replace_during_call(method, _):
                if method == 'vendor.buy': self.rpc.sid = 'aw-replacement'
            self.rpc.hook = replace_during_call
            with self.assertRaisesRegex(m.Error, 'body_changed'): runner.tick()
            self.assertEqual(len(store.load()['pending']), 1)
            self.assertNotIn('response', store.load()['last'])
        self.assertEqual(len(self.purchases()), 1)

    def test_goal_catalog_identity_changes_refuse_resume_and_unknown_effect_denied(self):
        with m.Store(self.folder) as store: self.runner(store).tick()
        with m.Store(self.folder) as store:
            before = (self.folder / 'state.json').read_bytes()
            self.goal['params']['entry'] = 41599
            with self.assertRaisesRegex(m.Error, 'binding_or_shape'): self.runner(store)
            self.goal['params']['entry'] = 4498; self.bridge.revision = 'b' * 64
            with self.assertRaisesRegex(m.Error, 'binding_or_shape'): self.runner(store)
            self.assertEqual((self.folder / 'state.json').read_bytes(), before)
        self.goal['allow'].append('vendor.unsafe')
        with m.Store(self.root / 'other') as store:
            with self.assertRaisesRegex(m.Error, 'method_not_admitted'): self.runner(store)

    def test_descriptor_rejection_and_unallowed_policy_never_invoke_rpc(self):
        for action in [dict(id='x', method='vendor.buy', params={'quantity': 'bad'}),
                       dict(id='x', method='vendor.unsafe', params={}),
                       dict(id='x', method='server.packet', params={})]:
            with self.subTest(action=action), m.Store(self.root / action['method']) as store:
                self.bridge.decide = lambda _, a=action: dict(memory={}, phase='invalid', action=a)
                with self.assertRaisesRegex(m.Error, 'no_valid_policy'): self.runner(store).tick()
        self.assertEqual(self.purchases(), [])
        self.assertTrue(all(method in ('buddy-actions.status', 'vendor.state') for method, _ in self.rpc.calls))

    def test_reservation_save_failure_no_dispatch_and_reply_save_failure_stays_pending(self):
        self.bridge.decide = lambda _: self.buy()
        with m.Store(self.folder) as store:
            runner = self.runner(store); real_save = store.save
            def failed_reservation(value):
                if value['pending']: raise OSError('disk unavailable')
                real_save(value)
            with patch.object(store, 'save', side_effect=failed_reservation):
                with self.assertRaises(OSError): runner.tick()
            self.assertEqual(self.purchases(), [])
        with m.Store(self.folder) as store:
            runner = self.runner(store); real_save = store.save
            def failed_reply(value):
                if value['last'] and 'response' in value['last']: raise OSError('disk unavailable')
                real_save(value)
            with patch.object(store, 'save', side_effect=failed_reply):
                with self.assertRaises(OSError): runner.tick()
            self.assertEqual(store.load()['pending'][0]['id'], 'buy-1')
        with m.Store(self.folder) as store:
            with self.assertRaisesRegex(m.Error, 'already_attempted'): self.runner(store).tick()
        self.assertEqual(len(self.purchases()), 1)

    def test_private_lock_symlink_and_size_bounds(self):
        with m.Store(self.folder) as store:
            with self.assertRaisesRegex(m.Error, 'already_running'):
                with m.Store(self.folder): pass
            runner = self.runner(store)
            self.bridge.decide = lambda _: dict(memory={'large': 'x' * m.MAX_INPUT}, phase='oversize')
            with self.assertRaisesRegex(m.Error, 'no_valid_policy'): runner.tick()
        self.source.unlink(); self.source.symlink_to(self.library)
        with m.Store(self.root / 'symlink') as store:
            with self.assertRaisesRegex(m.Error, 'no_valid_policy'): self.runner(store).tick()
        (self.folder / 'state.json').chmod(0o644)
        with self.assertRaisesRegex(m.Error, 'private_owned'): m.Store(self.folder).load()
        self.assertEqual(self.purchases(), [])

    def test_attempt_capacity_and_corrupt_pending_fail_closed(self):
        self.bridge.decide = lambda _: self.buy()
        self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('lost')) if method == 'vendor.buy' else None
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            data = store.load(); data['pending'] = []
            store.save(data)
            with self.assertRaisesRegex(m.Error, 'pending_invalid'): self.runner(store)
            data['pending'] = [copy.deepcopy(data['attempts'][0])]; store.save(data)
            runner = self.runner(store)
            # Another query can be read while mutation is pending, but capacity
            # exhaustion must refuse it before dispatch and preserve old IDs.
            self.bridge.decide = lambda _: dict(memory={}, phase='query', action=dict(id='query', method='vendor.list', params={}))
            with patch.object(m, 'MAX_ACTIONS', 1):
                with self.assertRaisesRegex(m.Error, 'history_full'): runner.tick()
            self.assertEqual(len(store.load()['attempts']), 1)
            self.assertFalse(any(method == 'vendor.list' for method, _ in self.rpc.calls))

    def test_deadline_or_stop_after_decision_prevents_dispatch(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            def decide(_): runner.stopped = lambda: True; return self.buy()
            self.bridge.decide = decide
            with self.assertRaisesRegex(m.Error, 'stopped_or_deadline'): runner.tick()
            self.assertEqual(self.purchases(), []); self.assertEqual(store.load()['pending'], [])

    def test_generic_rpc_timeout_is_explicit_bounded_and_deadline_capped(self):
        with m.Store(self.folder) as store:
            runner = m.Runner(store, self.bridge, self.rpc, 87, 'aw-test', self.goal, self.source, self.library, rpc_timeout=35)
            with patch.object(self.rpc, 'call', wraps=self.rpc.call) as call:
                runner.bind(); self.assertEqual(call.call_args.kwargs['timeout'], 35)
                runner.deadline = m.time.monotonic() + 2
                runner.bind(); self.assertLessEqual(call.call_args.kwargs['timeout'], 2)
            for timeout in (0, 41, float('nan'), True):
                with self.assertRaisesRegex(m.Error, 'rpc_timeout_bounds'):
                    m.Runner(store, self.bridge, self.rpc, 87, 'aw-test', self.goal, self.source, self.library, rpc_timeout=timeout)

    def test_projection_preserves_nested_arrays_and_resolution_paths_are_present(self):
        raw = {'rows': [{'id': '1', 'nested': {'count': 0}, 'extra': 42}, {'id': '2', 'nested': {'count': 4}}]}
        value = m.project(raw, ['rows.*.id', 'rows.*.nested.count'])
        self.assertEqual(value, {'rows': [{'id': '1', 'nested': {'count': 0}}, {'id': '2', 'nested': {'count': 4}}]})
        self.assertEqual(m.lookup(value, ['rows', '*', 'nested', 'count']), (True, [0, 4]))
        self.assertEqual(m.lookup(value, ['rows', '0', 'nested', 'count']), (True, 0))
        self.assertEqual(m.lookup(value, ['rows', '0', 'missing']), (False, None))
        self.assertNotIn('extra', json.dumps(value))

    def test_pure_observations_bind_each_fresh_read_without_rewriting_controller_state(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            runner.persist()
            before = store.load()
            with patch.object(store, 'save', wraps=store.save) as save:
                for count in range(2):
                    self.rpc.count = count
                    reply = runner.request(dict(id=f'observation:1:read{count}', method='vendor.state', params={}),
                                           observation=True, select=['count'])
                    self.assertEqual(reply, {'count': count})
                save.assert_not_called()
            self.assertEqual([method for method, _ in self.rpc.calls],
                             ['buddy-actions.status', 'vendor.state', 'buddy-actions.status'] * 2)
            self.assertEqual(store.load(), before)
            self.assertEqual(runner.data, before)

    def test_pure_observation_still_rejects_body_change_and_stop_before_lua(self):
        for step in ('before', 'during', 'stop'):
            with self.subTest(step=step), m.Store(self.folder / step) as store:
                self.rpc = FakeRPC()
                stopped = False
                def change(method, _):
                    nonlocal stopped
                    if step == 'during' and method == 'vendor.state':
                        self.rpc.sid = 'aw-replaced'
                    if step == 'stop' and method == 'buddy-actions.status':
                        stopped = True
                self.rpc.hook = change
                runner = self.runner(store, stopped=lambda: stopped)
                if step == 'before':
                    self.rpc.sid = 'aw-replaced'
                with self.assertRaisesRegex(m.Error, 'task_stopped_or_deadline' if step == 'stop' else 'body_changed'):
                    runner.request(dict(id='observation:1:stock', method='vendor.state', params={}),
                                   observation=True, select=['count'])
                self.assertEqual([m for m, _ in self.rpc.calls].count('vendor.state'), int(step == 'during'))
                self.assertEqual(runner.data['attempts'], [])
                self.assertIsNone(runner.data['last'])

    def test_read_as_an_action_still_saves_its_receipt(self):
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            response = runner.request(dict(id='check-stock', method='vendor.state', params={}))
            self.assertEqual(store.load()['last'], dict(id='check-stock', method='vendor.state',
                                                       effect='read', response=response))

    def test_actual_large_read_and_query_observation_are_projected_before_policy_receipt_bound(self):
        raw=dict(count=7,items=[dict(entry=4498)],unselected='x'*56091)
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method in ('vendor.state','vendor.list'):
                self.rpc.calls.append((method,params));return copy.deepcopy(raw)
            return original(method,params,timeout)
        self.rpc.call=call
        for method in ('vendor.state','vendor.list'):
            with self.subTest(method=method),m.Store(self.folder/method) as store:
                self.goal['observations']['stock']['method']=method
                runner=self.runner(store);runner.tick()
                self.assertEqual(self.bridge.inputs[-1]['observations']['stock'],dict(count=7,items=[dict(entry=4498)]))
                self.assertEqual(store.load()['observationErrors'],{})
                self.assertEqual(store.load()['pending'],[]);self.assertIsNone(store.load()['last'])
                self.assertNotIn('unselected',(store.folder/'state.json').read_text())
                if method=='vendor.list':self.assertEqual(store.load()['attempts'][0]['outcome'],'rpc_result')
                else:self.assertEqual(store.load()['attempts'],[])

    def test_observation_failures_are_specific_current_run_evidence_then_clear_on_positive_read(self):
        original=self.rpc.call
        def oversized(method,params,timeout=5):
            if method=='vendor.state':return dict(count=7,items=[dict(entry='x'*m.MAX_INPUT)])
            return original(method,params,timeout)
        with m.Store(self.folder) as store:
            runner=self.runner(store);self.enable_run(runner,store)
            self.rpc.call=oversized;runner.tick()
            self.assertNotIn('stock',self.bridge.inputs[-1]['observations'])
            self.assertEqual(store.load()['observationErrors']['stock'],dict(method='vendor.state',error='json_size_bound'))
            self.assertEqual(store.load()['observationErrorInstance'],'a'*32)
            self.assertIn('stock:json_size_bound',m.status(store.load())['observationError'])
            self.rpc.call=original
            self.rpc.hook=lambda method,_:(_ for _ in ()).throw(m.Error('rpc_result_unconfirmed')) if method=='vendor.state' else None
            runner.tick();self.assertIn('rpc_result_unconfirmed',store.load()['observationError'])
            self.rpc.hook=lambda *_:None;runner.tick()
            self.assertEqual(store.load()['observationErrors'],{});self.assertEqual(store.load()['observationError'],'')
            self.assertIn('stock',self.bridge.inputs[-1]['observations']);self.assertEqual(self.purchases(),[])

    def test_projection_exemption_does_not_relax_direct_query_mutation_receipts_or_transport_cap(self):
        original=self.rpc.call
        def large(method,params,timeout=5):
            if method in ('vendor.list','vendor.buy'):
                self.rpc.calls.append((method,params));return dict(payload='x'*m.MAX_INPUT)
            return original(method,params,timeout)
        self.rpc.call=large
        for method in ('vendor.list','vendor.buy'):
            with self.subTest(method=method),m.Store(self.folder/method) as store:
                runner=self.runner(store)
                self.assertIsNone(runner.request(dict(id='issued',method=method,params={})))
                self.assertEqual(store.load()['pending'][0]['outcome'],'pending')
                self.assertEqual(store.load()['last']['error'],'json_size_bound')
                with self.assertRaisesRegex(m.Error,'already_attempted'):
                    runner.request(dict(id='issued',method=method,params={}))
        rpc=m.RPC(self.rpc.url)
        raw=json.dumps(dict(jsonrpc='2.0',id=1,result=dict(payload='x'*1048576))).encode()
        with patch.object(rpc.opener,'open',return_value=io.BytesIO(raw)):
            with self.assertRaisesRegex(m.Error,'rpc_response_size_bound'):rpc.call('vendor.state',{})

    def test_policy_source_reply_may_exceed_the_ordinary_bound(self):
        # Live 15 Dec: Hollin's accepted policy source is 1.76 MB, so every
        # session.policy_service read failed the 1 MiB reply bound.
        rpc=m.RPC(self.rpc.url)
        raw=json.dumps(dict(jsonrpc='2.0',id=1,result=dict(source='x'*(2*1048576)))).encode()
        wide=rpc.with_response_bytes(m.POLICY_SOURCE_REPLY_BYTES)
        with patch.object(wide.opener,'open',return_value=io.BytesIO(raw)):
            self.assertEqual(len(wide.call('session.policy_source',{})['source']),2*1048576)
        with patch.object(rpc.opener,'open',return_value=io.BytesIO(raw)):
            with self.assertRaisesRegex(m.Error,'rpc_response_size_bound'):rpc.call('vendor.state',{})

    def large_inventory_flow(self):
        gear=[dict(itemGuid=str(2**62+i),entry=100+i,slot=i,stackCount=1,
            metadata=dict(name='reference gear '+str(i),description='x'*1200)) for i in range(17)]
        inventory=dict(revision='17',items=gear,
            bags=[dict(bag=i,itemGuid=str(2**62+100+i),slots=16,items=[]) for i in range(4)])
        reply=dict(confirmed=True,inventory=inventory,equipment=gear)
        self.assertLess(len(m.packed(inventory,131072)),m.MAX_INPUT)
        self.assertGreater(len(m.packed(reply,131072)),m.MAX_INPUT)
        self.goal['observations']['stock']['select']=['inventory']
        original=self.rpc.call
        def call(method,params,timeout=5):
            if method=='vendor.state':
                self.rpc.calls.append((method,copy.deepcopy(params)))
                return dict(inventory=copy.deepcopy(inventory))
            if method=='vendor.buy':
                self.rpc.calls.append((method,copy.deepcopy(params)));self.rpc.count+=1
                return copy.deepcopy(reply)
            return original(method,params,timeout)
        self.rpc.call=call
        def decide(value):
            if value['pending']:return dict(memory=value['memory'],phase='await-original')
            if value['last'] and value['last'].get('response',{}).get('confirmed'):
                return dict(memory=dict(confirmed=True),phase='observed',done=True)
            return self.buy()
        self.bridge.decide=decide
        return inventory,reply

    def test_explicit_policy_budget_keeps_full_inventory_reply_and_combined_next_frame(self):
        inventory,reply=self.large_inventory_flow()
        with m.Store(self.folder) as store:
            runner=self.runner(store,policy_value_bytes=131072)
            runner.tick()
            self.assertEqual(store.load()['last']['response'],reply)
            self.assertEqual(store.load()['pending'],[])
            self.assertEqual(store.load()['attempts'][0]['outcome'],'rpc_result')
            before=store.load()
            with self.assertRaisesRegex(m.Error,'json_size_bound'):self.runner(store)
            self.assertEqual(store.load(),before)
            runner=self.runner(store,policy_value_bytes=131072);runner.tick();runner.tick()
            self.assertTrue(runner.data['done'])
            frame=self.bridge.inputs[-1]
            self.assertGreater(len(m.packed(frame,131072)),m.MAX_INPUT)
            self.assertEqual(frame['observations']['stock']['inventory'],inventory)
            self.assertEqual(frame['last']['response'],reply)
            self.assertEqual(m.status(runner.data)['policyValueBytes'],131072)
        self.assertEqual(len(self.purchases()),1)

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'),'optional compiled local typed bridge')
    def test_real_typed_evaluator_accepts_large_combined_frame_under_same_explicit_budget(self):
        self.large_inventory_flow()
        typed=m.Bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'],m.ROOT/'modules',value_bytes=131072)
        self.bridge.value_bytes=131072
        self.bridge.evaluate=typed.evaluate
        self.source.write_text('return {decide=function(s) '
            'if #s.pending>0 then return {memory=s.memory,phase="await-original"} '
            'elseif s.last and s.last.response and s.last.response.confirmed then '
            'return {memory={confirmed=true},phase="observed",done=true} '
            'else return {memory={},phase="issued",action={id="buy-1",method="vendor.buy",params={quantity=1}}} end end}')
        with m.Store(self.folder) as store:
            runner=self.runner(store,policy_value_bytes=131072)
            runner.tick();runner.tick()
            self.assertTrue(runner.data['done'])
            self.assertEqual(runner.data['memory'],{'confirmed':True})
            self.assertEqual(runner.data['pending'],[])
        self.assertEqual(len(self.purchases()),1)

    def test_default_large_reply_stays_unknown_and_budget_increase_never_replays(self):
        self.large_inventory_flow()
        with m.Store(self.folder) as store:
            runner=self.runner(store);runner.tick()
            pending=copy.deepcopy(store.load()['pending']);identity=store.load()['identity']
            self.assertEqual(len(pending),1)
            self.assertEqual(store.load()['last']['error'],'json_size_bound')
            for options in ({},{'policy_value_bytes':131072}):
                runner=self.runner(store,**options);runner.tick()
                self.assertEqual(runner.data['pending'],pending)
                self.assertEqual(runner.data['identity'],identity)
                with self.assertRaisesRegex(m.Error,'already_attempted'):
                    runner.request(dict(id='buy-1',method='vendor.buy',params={'quantity':1}))
                with self.assertRaisesRegex(m.Error,'pending_outcome_blocks_mutation'):
                    runner.request(dict(id='new-id',method='vendor.buy',params={'quantity':1}))
        self.assertEqual(len(self.purchases()),1)

    def test_large_rejected_frame_and_checkpoint_preserve_original_unknown(self):
        self.bridge.decide=lambda value:dict(memory={'retained':'x'*40000},phase='issued',action=self.buy()['action'])
        self.rpc.hook=lambda method,_:(_ for _ in ()).throw(m.Error('lost')) if method=='vendor.buy' else None
        with m.Store(self.folder) as store:
            runner=self.runner(store,policy_value_bytes=131072);runner.tick()
            pending=copy.deepcopy(runner.data['pending'])
            def reject(_source,value):
                raise m.BridgeFailure('evaluate','actual evaluator rejection',m.packed(value,131072),131072)
            self.bridge.evaluate=reject
            with self.assertRaises(m.BridgeFailure):runner.tick()
            evidence=store.load()['bridgeFailure']
            raw=m.read_file(store.folder/evidence['inputFile'],131072,True)
            self.assertGreater(len(raw),m.MAX_INPUT)
            self.assertEqual(hashlib.sha256(raw).hexdigest(),evidence['inputSHA256'])
            self.assertEqual(store.load()['pending'],pending)
            self.assertEqual(len(self.purchases()),1)

    def test_value_budget_is_bounded_and_does_not_widen_native_params_or_goals(self):
        with m.Store(self.folder) as store:
            for budget in (0,-1,True,m.MAX_POLICY_VALUE+1):
                with self.subTest(budget=budget),self.assertRaisesRegex(m.Error,'policy_value_budget_invalid'):
                    self.runner(store,policy_value_bytes=budget)
            runner=self.runner(store,policy_value_bytes=131072)
            with self.assertRaisesRegex(m.Error,'json_size_bound'):
                runner.request(dict(id='large',method='vendor.buy',params={'payload':'x'*m.MAX_INPUT}))
            self.assertEqual(runner.data['attempts'],[]);self.assertEqual(self.purchases(),[])
            self.goal['params']['large']='x'*m.MAX_INPUT
            with self.assertRaisesRegex(m.Error,'json_size_bound'):self.runner(store,policy_value_bytes=131072)

    def test_cli_uses_same_explicit_value_budget_for_runner_and_typed_bridge(self):
        goal=self.root/'goal.json';goal.write_bytes(m.packed(self.goal,m.MAX_INPUT))
        self.bridge.decide=lambda value:dict(memory={'retained':'x'*40000},phase='complete',done=True)
        with patch.object(m,'Bridge',return_value=self.bridge) as bridge,patch.object(m,'RPC',return_value=self.rpc),patch.object(m.signal,'signal'),patch('sys.stdout',new_callable=io.StringIO):
            self.assertEqual(m.main(['run','--guid','87','--session-id','aw-test','--rpc-url',self.rpc.url,
                '--goal',str(goal),'--source',str(self.source),'--state-dir',str(self.folder),
                '--policy-value-bytes','131072']),0)
        self.assertEqual(bridge.call_args.kwargs['value_bytes'],131072)
        self.assertEqual(m.Store(self.folder).load()['policyValueBytes'],131072)

    def test_mismatched_typed_bridge_budget_is_rejected_before_rpc(self):
        self.bridge.value_bytes=m.MAX_INPUT
        with m.Store(self.folder) as store:
            with self.assertRaisesRegex(m.Error,'policy_bridge_value_budget_mismatch'):
                self.runner(store,policy_value_bytes=131072)
        self.assertEqual(self.rpc.calls,[])

    def test_last_effect_is_catalog_derived_for_read_query_and_mutation_errors_and_success(self):
        for method,effect in (('vendor.state','read'),('vendor.list','query'),('vendor.buy','mutation')):
            with self.subTest(method=method),m.Store(self.folder/method) as store:
                runner=self.runner(store)
                runner.request(dict(id='first',method=method,params={}))
                self.assertEqual(store.load()['last']['effect'],effect)
                self.rpc.hook=lambda name,_:(_ for _ in ()).throw(m.Error('lost')) if name==method else None
                runner.request(dict(id='second',method=method,params={}))
                self.assertEqual(store.load()['last']['effect'],effect)
                self.assertEqual(store.load()['last']['error'],'lost')
                self.assertEqual(len(store.load()['pending']),0 if effect=='read' else 1)
                self.rpc.hook=lambda *_:None

    def test_bounded_module_source_and_retained_fallback_are_separate_from_json_frame_bound(self):
        self.source.write_text('return {} --GOOD\n'+' '*(256*1024))
        with m.Store(self.folder) as store:
            runner=self.runner(store);runner.tick();runner.tick()
            revision=runner.data['goodRevision'];cached=store.folder/('policy-'+revision+'.lua')
            self.assertGreater(cached.stat().st_size,m.MAX_STATE)
            self.assertLess(cached.stat().st_size,m.MAX_SOURCE)
            self.source.write_text('BROKEN');runner.tick()
            self.assertEqual(runner.data['goodRevision'],revision)
            self.assertTrue(runner.data['policyError'])
            with self.assertRaisesRegex(m.Error,'json_size_bound'):m.packed({'large':'x'*m.MAX_INPUT},m.MAX_INPUT)
        self.source.write_text('x'*(m.MAX_SOURCE+1))
        with m.Store(self.folder/'oversize') as store:
            with self.assertRaisesRegex(m.Error,'no_valid_policy'):self.runner(store).tick()

    def shared_claim(self):
        return dict(key='first-qualified', evidence=[
            dict(observation='stock', path='items.0.entry', operator='equals', value=4498),
            dict(observation='stock', path='count', operator='gte', value=10)])

    def test_shared_claim_fresh_predicates_then_immutable_winner_and_next_tick_input(self):
        self.goal['sharedKeys'] = ['first-qualified']
        self.bridge.decide = lambda _: dict(memory={}, phase='claiming', sharedClaim=self.shared_claim())
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            with self.assertRaisesRegex(m.Error, 'predicate_not_observed'): runner.tick()
            self.assertFalse(self.shared.folder.exists())
            self.rpc.count = 10; runner.tick()
            self.assertEqual(self.bridge.inputs[-1]['goal']['sharedKeys'], ['first-qualified'])
            record = self.shared.read('first-qualified')
            self.assertEqual(record['winnerGuid'], '87'); self.assertEqual(record['sessionId'], 'aw-test')
            self.assertEqual(record['goalId'], 'supplies')
            self.assertEqual(record['observationSHA256'], {'stock': m.hashlib.sha256(m.packed(
                {'count': 10, 'items': [{'entry': 4498}]})).hexdigest()})
            path = self.shared.folder / 'first-qualified.json'; before = path.read_bytes()
            runner.tick()
            self.assertEqual(self.bridge.inputs[-1]['shared']['first-qualified'], record)
            self.assertEqual(path.read_bytes(), before)
            self.assertTrue(runner.data['last']['won'])
            with self.assertRaisesRegex(m.Error, 'task_stopped'):
                self.shared.claim('other', 1, 'old', 'goal', [], {}, lambda: (_ for _ in ()).throw(m.Error('task_stopped')))
            self.assertFalse((self.shared.folder / 'other.json').exists())
        self.assertEqual(self.purchases(), [])

    def test_shared_gte_excludes_boolean_string_and_missing_fresh_observations(self):
        self.goal['sharedKeys'] = ['first-qualified']
        self.bridge.decide = lambda _: dict(memory={}, phase='claiming', sharedClaim=self.shared_claim())
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            for count in (True, '10', 9):
                self.rpc.count = count
                with self.assertRaisesRegex(m.Error, 'predicate_not_observed'): runner.tick()
            self.rpc.hook = lambda method, _: (_ for _ in ()).throw(m.Error('read_failed')) if method == 'vendor.state' else None
            with self.assertRaisesRegex(m.Error, 'fresh_shared_observation'): runner.tick()
            self.assertFalse(self.shared.folder.exists())

    def test_shared_competing_claims_exactly_one_winner_no_overwrite_and_private_files(self):
        entered = threading.Barrier(2)
        evidence = [dict(observation='stock', path='count', operator='gte', value=10)]
        def claim(guid):
            entered.wait(timeout=2)
            return self.shared.claim('race', guid, 'aw-' + str(guid), 'goal', evidence, {'stock': {'count': 10}}, lambda: None)
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
            winners = list(pool.map(claim, (1, 4)))
        self.assertEqual(winners[0], winners[1])
        self.assertIn(winners[0]['winnerGuid'], ('1', '4'))
        path = self.shared.folder / 'race.json'; original = path.read_bytes()
        self.shared.claim('race', 8, 'new', 'new-goal', evidence, {'stock': {'count': 99}}, lambda: None)
        self.assertEqual(path.read_bytes(), original)
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        outside = self.root / 'outside'; outside.write_bytes(original); outside.chmod(0o600)
        path.unlink(); path.symlink_to(outside)
        with self.assertRaises((m.Error, OSError)): self.shared.read('race')
        path.unlink(); path.write_bytes(original); path.chmod(0o600)
        self.shared.folder.chmod(0o755)
        with self.assertRaisesRegex(m.Error, 'private_shared'): self.shared.read('race')
        with self.assertRaisesRegex(m.Error, 'shared_key_invalid'): self.shared.read('../escape')

    def test_shared_claim_cannot_mix_game_action_or_survive_body_replacement(self):
        self.goal['sharedKeys'] = ['first-qualified']; self.rpc.count = 10
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            self.bridge.decide = lambda _: dict(self.buy(), sharedClaim=self.shared_claim())
            with self.assertRaisesRegex(m.Error, 'no_valid_policy'): runner.tick()
            self.assertEqual(self.purchases(), [])
            self.source.write_text('return {} --newvalid')
            self.bridge.decide = lambda _: dict(memory={}, phase='claiming', sharedClaim=self.shared_claim())
            save = store.save
            def replace(data):
                save(data)
                if data['phase'] == 'claiming': self.rpc.sid = 'aw-replaced'
            with patch.object(store, 'save', side_effect=replace):
                with self.assertRaisesRegex(m.Error, 'body_changed'): runner.tick()
            self.assertFalse((self.shared.folder / 'first-qualified.json').exists())

    def test_shared_metadata_contention_yields_then_rechecks_fresh_evidence(self):
        self.goal['sharedKeys'] = ['first-qualified']; self.rpc.count = 10
        self.bridge.decide = lambda _: dict(memory={}, phase='claiming', sharedClaim=self.shared_claim())
        with m.Store(self.folder) as store:
            runner = self.runner(store)
            with patch.object(self.shared, 'claim', side_effect=m.Error('task_already_running')):
                runner.tick()
            self.assertEqual(runner.data['phase'], 'shared_claim_waiting_for_lock')
            self.assertFalse(self.shared.folder.exists())
            self.rpc.count = 9
            with self.assertRaisesRegex(m.Error, 'predicate_not_observed'): runner.tick()
            self.assertFalse(self.shared.folder.exists())

    def test_rpc_loopback_only_and_typed_bridge_has_no_shell_or_game_transport(self):
        for url in ('https://127.0.0.1:8/rpc', 'http://localhost:8/rpc', 'http://127.0.0.1/rpc',
                    'http://user@127.0.0.1:8/rpc', 'http://127.0.0.1:8/rpc?forward=yes'):
            with self.assertRaises(m.Error): m.RPC(url)
        bridge = m.Bridge('/fixed/luapolicy', '/fixed/modules')
        with patch.object(m.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, b'{"quantity":1}\n', b'')) as run:
            self.assertEqual(bridge.validate('vendor.buy', {'quantity': 1}), {'quantity': 1})
            self.assertEqual(run.call_args.args[0], ['/fixed/luapolicy', '--mode', 'validate', '--modules', '/fixed/modules', '--method', 'vendor.buy'])
            self.assertNotIn('shell', run.call_args.kwargs)
        self.assertIsNone(m.Store(self.root / 'not-created').load())
        self.assertFalse((self.root / 'not-created').exists())

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'), 'optional compiled local typed bridge')
    def test_real_typed_bridge_wrapper_and_descriptor_with_fake_rpc(self):
        self.library.write_text('return {tag="real-library"}')
        self.source.write_text('return {decide=function(s) assert(tasks.tag=="real-library"); '
                               'return {memory={seen=s.observations.own.selfGuid},phase="observed"} end}')
        self.goal = dict(id='bridge', kind='observe', params={}, allow=['buddy-actions.status'],
            observations={'own': dict(method='buddy-actions.status', params={}, select=['sessionId', 'selfGuid'])})
        self.bridge = m.Bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'], m.ROOT / 'modules')
        with m.Store(self.folder) as store:
            runner = self.runner(store); runner.tick()
            self.assertEqual(runner.data['memory'], {'seen': '87'})
            self.assertEqual(runner.data['phase'], 'observed')
        self.assertTrue(all(method == 'buddy-actions.status' for method, _ in self.rpc.calls))


class ClassDomainProfileTests(unittest.TestCase):
    def _host(self, name, filename):
        spec = importlib.util.spec_from_file_location(name, m.ROOT/'dev'/filename)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def binary(self):
        binary = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
        if not binary or not Path(binary).is_file():
            self.fail('set BUDDY_LUAPOLICY_TEST_BINARY to the compiled Lua evaluator')
        return binary

    def test_standalone_quest_and_starter_hosts_use_named_session_profile(self):
        quest = self._host('profile_quest_rewards', 'quest-rewards.py')
        starter = self._host('profile_starter_objectives', 'starter-objective-policy.py')
        with patch.dict(os.environ, {'BUDDY_LUAPOLICY_BINARY': self.binary()}), \
                patch.object(subprocess, 'run', wraps=subprocess.run) as calls:
            self.assertEqual(quest._evaluate({})['status'], 'invalid')
            self.assertEqual(starter.evaluate({})['status'], 'invalid')
        self.assertEqual(len(calls.call_args_list), 2)
        for call in calls.call_args_list:
            command = call.args[0]
            self.assertEqual(command[command.index('--execution-profile')+1], 'session')
            self.assertNotIn('--execution-ms', command)
            self.assertNotIn('--value-bytes', command)

    def test_old_worker_profile_failure_never_retries_at_the_default_budget(self):
        failure = subprocess.CompletedProcess([], 1, stdout=b'', stderr=b'flag provided but not defined: -execution-profile')
        for filename, entry in [('quest-rewards.py', '_evaluate'), ('starter-objective-policy.py', 'evaluate')]:
            with self.subTest(filename=filename):
                host = self._host('profile_failure_' + entry, filename)
                with patch.object(subprocess, 'run', return_value=failure) as calls:
                    self.assertEqual(getattr(host, entry)({})['status'], 'pending')
                self.assertEqual(calls.call_count, 1)
                self.assertIn('--execution-profile', calls.call_args.args[0])

    def test_reward_runner_preserves_explicit_budget_and_profile(self):
        class CatalogBridge(m.Bridge):
            def describe(self):
                return FakeBridge().describe()
        for settings, flags in [({}, ['--execution-profile', 'session']),
                ({'execution_ms': 1000}, ['--execution-ms', '1000']),
                ({'execution_profile': 'standalone'}, ['--execution-profile', 'standalone'])]:
            with self.subTest(settings=settings), tempfile.TemporaryDirectory() as folder:
                path = Path(folder)
                source, library = path/'source.lua', path/'library.lua'
                source.write_text('return {decide=function(frame)return {memory=frame.memory,phase="waiting"}end}')
                library.write_text('return {}')
                bridge = CatalogBridge(self.binary(), m.ROOT/'modules', **settings)
                goal = dict(id='profile', kind='query', params={}, observations={}, allow=[])
                with m.Store(path/'state') as store:
                    runner = m.Runner(store, bridge, FakeRPC(), 87, 'aw-test', goal,
                        source, library, shared=m.SharedBoard(path/'shared'), reward_policy=m.ROOT/'behaviors/quest-rewards.lua')
                    with patch.object(m.subprocess, 'run', wraps=m.subprocess.run) as calls:
                        result = runner.evaluate({'memory': {}})
                self.assertEqual(result['phase'], 'waiting')
                self.assertEqual(calls.call_count, 1)
                command = calls.call_args.args[0]
                self.assertEqual(command[5:command.index('--source')], flags)
                self.assertNotIn('--value-bytes', command)



from test_item_disposal import ItemDisposalProfileTests
from test_flightpath_parent import FlightpathParentGoalTests, FlightpathParentRuntimeTests

if __name__ == '__main__': unittest.main()
