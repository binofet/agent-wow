"""Battleground lifecycle through the real Lua bridge; every game RPC below is a fake."""
import copy
import importlib.machinery
import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent
loader = importlib.machinery.SourceFileLoader('battleground_host_tested', str(ROOT/'dev/task-runtime'))
spec = importlib.util.spec_from_loader(loader.name, loader)
host = importlib.util.module_from_spec(spec); loader.exec_module(host)
BINARY = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
ALLOW = ['buddy-actions.status', 'buddy-battleground.state', 'buddy-battleground.queue_join',
         'buddy-battleground.port', 'buddy-battleground.leave']


class Endpoint:
    """A realm that only changes state when the test says so: a press alone proves nothing."""
    url = 'http://127.0.0.1:8090/rpc'

    def __init__(self):
        self.guid, self.sid = '97', 'aw-battleground-test'
        self.slots, self.join, self.board, self.revision = [], None, None, 1
        self.calls, self.ambiguous, self.auto = [], '', True

    def presses(self, method):
        return [p for m, p in self.calls if m == 'buddy-battleground.'+method]

    def state(self):
        out = dict(sessionId=self.sid, revision=str(self.revision), slots=copy.deepcopy(self.slots))
        if self.join is not None: out['lastJoinResult'] = copy.deepcopy(self.join)
        if self.board is not None: out['scoreboard'] = copy.deepcopy(self.board)
        return out

    def set_slot(self, status):
        self.revision += 1
        self.slots = [] if status is None else [dict(status=status, bgTypeId=2, minLevel=10, maxLevel=80,
                                                    observedRevision=str(self.revision))]

    def call(self, method, params, timeout=5):
        self.calls.append((method, copy.deepcopy(params)))
        if method == 'buddy-actions.status': return dict(sessionId=self.sid, selfGuid=self.guid)
        if method == 'buddy-battleground.state': return self.state()
        assert params['sessionId'] == self.sid and params['operationId'] and params['bgTypeId'] == 2
        if method == self.ambiguous: raise host.Error('rpc_result_unconfirmed')
        if self.auto:
            if method == 'buddy-battleground.queue_join': self.set_slot('WAIT_QUEUE')
            if method == 'buddy-battleground.port':
                assert params['enter'] is True
                self.set_slot('IN_PROGRESS')
            if method == 'buddy-battleground.leave': self.set_slot(None)
        return dict(transportWritten=True, attemptSequence=str(len(self.calls)))


@unittest.skipUnless(BINARY, 'set BUDDY_LUAPOLICY_TEST_BINARY to the compiled local bridge')
class BattlegroundLifecycleTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(); self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name); self.rpc = Endpoint(); self.clock = 1700000000.
        self.bridge = host.Bridge(BINARY, ROOT/'modules')
        self.source = ROOT/'behaviors/battleground.lua'

    def runner(self, **params):
        goal = dict(id='wsg-test', kind='battleground_cycle', params=dict(bgTypeId=2, **params), allow=ALLOW,
                    observations=dict(bg=dict(method='buddy-battleground.state', params={},
                        select=['sessionId', 'revision', 'slots', 'lastJoinResult', 'scoreboard'])))
        store = host.Store(self.root/'state'); store.__enter__(); self.addCleanup(store.__exit__, None, None, None)
        return host.Runner(store, self.bridge, self.rpc,
                           int(self.rpc.guid), self.rpc.sid, goal, self.source, ROOT/'behaviors/task-stack.lua', rpc_timeout=5)

    def tick(self, runner, seconds=1):
        self.clock += seconds
        with patch.object(host.time, 'time', return_value=self.clock): return runner.tick()

    def test_full_cycle_then_queues_again(self):
        runner = self.runner()
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        self.assertEqual(self.rpc.presses('queue_join')[0]['operationId'], 'wsg-test:queue:1')
        self.assertEqual(self.tick(runner)['phase'], 'in_queue')
        self.rpc.set_slot('WAIT_JOIN')
        self.assertEqual(self.tick(runner)['phase'], 'accepting_invitation')
        self.assertEqual(self.tick(runner)['phase'], 'in_match')
        self.rpc.board = dict(known=True, ended=True, winner=1, observedRevision='40')
        self.assertEqual(self.tick(runner)['phase'], 'leaving_finished_match')
        self.assertEqual(len(self.rpc.presses('leave')), 1)
        # The slot is gone: the match counts, and the same finished scoreboard does not end the next one.
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        self.assertEqual(len(self.rpc.presses('queue_join')), 2)
        self.rpc.set_slot('IN_PROGRESS')
        self.assertEqual(self.tick(runner)['phase'], 'in_match')
        self.assertEqual(len(self.rpc.presses('leave')), 1)

    def test_max_matches_completes(self):
        runner = self.runner(maxMatches=1)
        self.tick(runner); self.rpc.set_slot('IN_PROGRESS'); self.tick(runner)
        self.rpc.set_slot(None)
        data = self.tick(runner)
        self.assertTrue(data['done']); self.assertEqual(data['phase'], 'battleground_cycle_complete')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)

    def test_written_press_without_slot_is_pressed_again_as_new_operation(self):
        self.rpc.auto = False
        runner = self.runner(pressAgainSeconds=5)
        self.tick(runner)
        for _ in range(4): self.assertEqual(self.tick(runner)['phase'], 'waiting_for_queue_slot')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.assertEqual(self.tick(runner)['phase'], 'queueing')
        ids = [p['operationId'] for p in self.rpc.presses('queue_join')]
        self.assertEqual(ids, ['wsg-test:queue:1', 'wsg-test:queue:2'])

    def test_realm_refusal_backs_off_then_tries_again(self):
        self.rpc.auto = False
        runner = self.runner(pressAgainSeconds=2, refusalBackoffSeconds=10)
        self.tick(runner)
        self.rpc.join = dict(known=True, result=-2, observedRevision='7')
        for _ in range(9): self.assertEqual(self.tick(runner)['phase'], 'queue_refused_backing_off')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.tick(runner); self.tick(runner)
        self.assertEqual(len(self.rpc.presses('queue_join')), 2)

    def test_unconfirmed_queue_write_is_not_replayed_and_resolves_on_observed_slot(self):
        self.rpc.ambiguous = 'buddy-battleground.queue_join'
        runner = self.runner(pressAgainSeconds=1)
        self.tick(runner)
        for _ in range(5): self.assertEqual(self.tick(runner)['phase'], 'blocked_on_ambiguous_call')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)
        self.rpc.set_slot('WAIT_QUEUE')
        self.assertEqual(self.tick(runner)['phase'], 'observed_pending_resolution')
        self.assertEqual(self.tick(runner)['phase'], 'in_queue')
        self.assertEqual(len(self.rpc.presses('queue_join')), 1)


if __name__ == '__main__':
    unittest.main()
