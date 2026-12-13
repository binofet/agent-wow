import unittest
import ci_flakes as flaky


# Canned gh output mirroring the real log shapes: every line carries a GitHub
# timestamp prefix, Go failures use "--- FAIL:" + "file_test.go:NN:", and
# Python unittest failures use "FAIL:/ERROR: test_x (__main__.C.x)" + traceback.

GO_50MS_LOG = '\n'.join([
    '2026-12-13T02:22:55.0000000Z === RUN   TestAutoEquipment',
    '2026-12-13T02:22:56.6256059Z --- FAIL: TestAutoEquipment (0.05s)',
    '2026-12-13T02:22:56.6257693Z     auto_equipment_policy_test.go:24: load session policy: '
    'Lua execution budget exhausted (50ms configured): context deadline exceeded',
    '2026-12-13T02:22:56.6258000Z FAIL',
])

PY_5MS_LOG = '\n'.join([
    '2026-12-13T07:38:35.4039326Z ERROR: test_consumed_claim_reconciliation_waits_until_exact_60_second_boundary '
    '(__main__.StarterRewardsPolicyTests.test_consumed_claim_reconciliation_waits_until_exact_60_second_boundary)',
    '2026-12-13T07:38:35.4039400Z ----------------------------------------------------------------------',
    '2026-12-13T07:38:35.4039500Z Traceback (most recent call last):',
    '2026-12-13T07:38:35.4039600Z   File "/home/runner/work/agent-wow/agent-wow/dev/test_starter_rewards_policy.py", '
    'line 100, in test_consumed_claim_reconciliation_waits_until_exact_60_second_boundary',
    '2026-12-13T07:38:35.4039700Z     self.run_claim()',
    '2026-12-13T07:38:35.4049970Z starter_rewards_policy_runtime.BridgeFailure: typed_bridge_rejected: '
    'chunk_initialize: Lua execution budget exhausted (5ms configured): context deadline exceeded',
    '2026-12-13T07:38:35.4050000Z FAILED (failures=1)',
])

PY_OTHER_LOG = '\n'.join([
    '2026-12-13T03:48:56.5677891Z FAIL: test_stop_during_trainer_route_releases_exact_token_without_intent_toggles '
    '(__main__.MaintenanceTests.test_stop_during_trainer_route_releases_exact_token_without_intent_toggles)',
    '2026-12-13T03:48:56.5679311Z ----------------------------------------------------------------------',
    '2026-12-13T03:48:56.5679950Z Traceback (most recent call last):',
    '2026-12-13T03:48:56.5681247Z   File "/home/runner/work/agent-wow/agent-wow/dev/test_party_maintenance.py", '
    'line 659, in test_stop_during_trainer_route_releases_exact_token_without_intent_toggles',
    '2026-12-13T03:48:56.5681300Z     self.assertTrue(token.released)',
    '2026-12-13T03:48:56.5682000Z AssertionError: False is not true',
    '2026-12-13T03:48:56.5686536Z FAILED (failures=1)',
])

GO_LUA_VOTE_LOG = '\n'.join([
    '2026-12-13T08:15:00.0000000Z --- FAIL: TestPackagedInventoryObservedLuaRoll/Mira (60.40s)',
    '2026-12-13T08:15:00.1000000Z     policy_roll_integration_test.go:358: no Lua vote reached native callback',
])

GO_10S_LOG = '\n'.join([
    '2026-12-13T02:22:56.6256059Z --- FAIL: TestSessionBudgetLatchRecoversAFullQueuePerCallback (10.13s)',
    '2026-12-13T02:22:56.6257693Z     session_event_budget_test.go:281: full queue did not recover: '
    'on_event: Lua execution budget exhausted (10s configured): context deadline exceeded',
])


class FakeAPI:
    """Stand-in for API that serves canned data; no network, no gh."""

    def __init__(self, workflows, runs, jobs_by_run, logs):
        self.workflows = workflows
        self.runs = runs
        self.jobs_by_run = jobs_by_run
        self.logs = logs
        self.job_log_calls = []

    def call(self, path):
        # Mirror the real gh/GitHub list responses, which are wrapped objects.
        if '/actions/workflows?' in path:
            return {'total_count': len(self.workflows), 'workflows': self.workflows}
        if '/actions/workflows/' in path and '/runs' in path:
            return {'total_count': len(self.runs), 'workflow_runs': self.runs}
        if '/actions/runs/' in path and '/jobs' in path:
            rid = int(path.split('/actions/runs/')[1].split('/')[0])
            jobs = self.jobs_by_run.get(rid, [])
            return {'total_count': len(jobs), 'jobs': jobs}
        raise AssertionError('unexpected api path: ' + path)

    def log(self, job_id):
        self.job_log_calls.append(job_id)
        return self.logs.get(job_id, '')


def job(jid, name, conclusion, attempt=1):
    return {'id': jid, 'name': name, 'conclusion': conclusion, 'run_attempt': attempt}


class ClassifyTests(unittest.TestCase):
    def test_budget_signatures(self):
        self.assertEqual(flaky.classify('Lua execution budget exhausted (50ms configured): x'),
                         flaky.CLASS_50MS)
        self.assertEqual(flaky.classify('Lua execution budget exhausted (5ms configured): x'),
                         flaky.CLASS_5MS)
        # A deliberate non-50/5ms budget is still a timing flake, not "unknown".
        self.assertEqual(flaky.classify('Lua execution budget exhausted (10s configured): x'),
                         flaky.CLASS_OTHER)

    def test_known_timing_hints(self):
        self.assertEqual(flaky.classify('policy_roll_integration_test.go:358: no Lua vote reached native callback'),
                         flaky.CLASS_OTHER)
        self.assertEqual(flaky.classify('x: context deadline exceeded'), flaky.CLASS_OTHER)

    def test_unknown_when_no_signature(self):
        self.assertEqual(flaky.classify('AssertionError: False is not true'), flaky.CLASS_UNKNOWN)
        self.assertEqual(flaky.classify(''), flaky.CLASS_UNKNOWN)


class ParseTests(unittest.TestCase):
    def test_go_failure_parsed_and_classified(self):
        rows = flaky.parse_failures(GO_50MS_LOG)
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]['test'], 'TestAutoEquipment')
        self.assertEqual(rows[0]['class'], flaky.CLASS_50MS)
        self.assertIn('auto_equipment_policy_test.go:24', rows[0]['line'])

    def test_python_failure_parsed_and_classified(self):
        rows = flaky.parse_failures(PY_5MS_LOG)
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]['test'], 'test_consumed_claim_reconciliation_waits_until_exact_60_second_boundary')
        self.assertEqual(rows[0]['class'], flaky.CLASS_5MS)
        self.assertIn('BridgeFailure', rows[0]['line'])

    def test_python_banner_with_extra_suffix_not_misread(self):
        ts = '2026-12-13T00:00:00.0000000Z '
        log = (ts + 'ERROR: test_x (__main__.M.test_x) (bound=[\'session\', \'123\'])\n'
               + ts + 'Traceback (most recent call last):\n'
               + ts + '  File "f.py", line 1, in test_x\n'
               + ts + 'module.BridgeFailure: typed_bridge_rejected: decide: '
               'Lua execution budget exhausted (5ms configured): context deadline exceeded\n'
               + ts + 'FAILED (failures=1)\n')
        rows = flaky.parse_failures(log)
        self.assertEqual([r['test'] for r in rows], ['test_x'])
        self.assertEqual(rows[0]['class'], flaky.CLASS_5MS)

    def test_go_fail_line_not_double_counted_as_python(self):
        # The "--- FAIL:" Go banner must not also register as a Python banner,
        # and a subtest path collapses to its base test name.
        rows = flaky.parse_failures(GO_LUA_VOTE_LOG)
        self.assertEqual([r['test'] for r in rows], ['TestPackagedInventoryObservedLuaRoll'])
        self.assertEqual(rows[0]['class'], flaky.CLASS_OTHER)

    def test_parent_and_subtest_merge_into_one_row(self):
        # A parent container "--- FAIL:" plus its subtest line collapse to the
        # base name and merge into a single table row (count stays one per job).
        ts = '2026-12-13T08:15:00.0000000Z '
        log = (ts + '--- FAIL: TestPackagedInventoryObservedLuaRoll (60.40s)\n'
               + ts + '    --- FAIL: TestPackagedInventoryObservedLuaRoll/Mira_disenchants (60.40s)\n'
               + ts + '        policy_roll_integration_test.go:358: no Lua vote reached native callback\n'
               + ts + 'FAIL\n')
        rows = flaky.parse_failures(log)
        self.assertTrue(rows and all(r['test'] == 'TestPackagedInventoryObservedLuaRoll' for r in rows))
        table = flaky.build_table([{'id': 1}], {1: [job(1, 'Native checks (runtime)', 'failure')]}, {1: log})
        self.assertEqual(len(table), 1)
        self.assertEqual(table[0]['count'], 1)
        self.assertEqual(table[0]['class'], flaky.CLASS_OTHER)

    def test_empty_log(self):
        self.assertEqual(flaky.parse_failures(''), [])
        self.assertEqual(flaky.parse_failures(None), [])


class AnalyzeTests(unittest.TestCase):
    def _api(self, runs, jobs_by_run, logs):
        return FakeAPI([{'id': 401261250, 'name': 'CI'}, {'id': 1, 'name': 'Other'}],
                       runs, jobs_by_run, logs)

    def test_end_to_end_counts_and_classes(self):
        # Run 1: one failing Host job with a Go 50ms failure.
        # Run 2: same Python test failing in attempt 1 and attempt 2 (count=2),
        #        plus a "Check and build" cascade failure that must be ignored.
        runs = [{'id': 100}, {'id': 200}]
        jobs_by_run = {
            100: [job(1001, 'Host checks (core)', 'failure'),
                  job(1002, 'Check and build', 'failure')],
            200: [job(2001, 'Host checks (core)', 'failure', attempt=1),
                  job(2002, 'Host checks (core)', 'failure', attempt=2),
                  job(2003, 'Check and build', 'failure')],
        }
        logs = {1001: GO_50MS_LOG, 1002: 'cascade noise, no tests\n',
                2001: PY_5MS_LOG, 2002: PY_5MS_LOG, 2003: 'cascade\n'}
        rows = flaky.analyze(self._api(runs, jobs_by_run, logs), 60)
        by_test = {r['test']: r for r in rows}
        self.assertEqual(by_test['TestAutoEquipment']['count'], 1)
        self.assertEqual(by_test['TestAutoEquipment']['class'], flaky.CLASS_50MS)
        self.assertEqual(by_test['TestAutoEquipment']['job'], 'Host checks (core)')
        py = by_test['test_consumed_claim_reconciliation_waits_until_exact_60_second_boundary']
        self.assertEqual(py['count'], 2)  # distinct failed jobs, not lines
        self.assertEqual(py['class'], flaky.CLASS_5MS)
        # Cascade job logs are never fetched.
        api = self._api(runs, jobs_by_run, logs)
        flaky.analyze(api, 60)
        self.assertNotIn(1002, api.job_log_calls)
        self.assertNotIn(2003, api.job_log_calls)

    def test_cascade_only_run_yields_empty_table(self):
        runs = [{'id': 300}]
        jobs_by_run = {300: [job(3001, 'Check and build', 'failure')]}
        rows = flaky.analyze(self._api(runs, jobs_by_run, {3001: GO_50MS_LOG}), 60)
        self.assertEqual(rows, [])

    def test_sorted_by_count_then_name(self):
        runs = [{'id': 400}]
        jobs_by_run = {400: [job(4001, 'Host checks (core)', 'failure'),
                             job(4002, 'Host checks (core)', 'failure', attempt=2)]}
        logs = {4001: GO_50MS_LOG + '\n' + PY_5MS_LOG, 4002: GO_50MS_LOG}
        rows = flaky.analyze(self._api(runs, jobs_by_run, logs), 60)
        # TestAutoEquipment appears in both jobs (count 2); the python test once (count 1).
        self.assertEqual(rows[0]['test'], 'TestAutoEquipment')
        self.assertEqual(rows[0]['count'], 2)
        self.assertEqual(rows[1]['count'], 1)


class RenderTests(unittest.TestCase):
    def test_render_table_header_and_rows(self):
        rows = [{'test': 'TestX', 'job': 'Host checks (core)', 'count': 2,
                 'class': flaky.CLASS_50MS, 'line': 'x_test.go:1: budget'}]
        out = flaky.render_table(rows)
        lines = out.splitlines()
        self.assertEqual(lines[0], '| Test | Job | Count | Class | Error line |')
        self.assertEqual(lines[1], '|---|---|---|---|---|')
        self.assertIn('`TestX`', lines[2])
        self.assertIn('| 2 |', lines[2])
        self.assertIn(flaky.CLASS_50MS, lines[2])

    def test_render_long_line_truncated(self):
        rows = [{'test': 'T', 'job': 'J', 'count': 1, 'class': 'c', 'line': 'z' * 250}]
        out = flaky.render_table(rows)
        self.assertIn('z' * 100, out)
        self.assertNotIn('z' * 101, out)


class MissingLogTest(unittest.TestCase):
    """A log that cannot be fetched is reported, never a silently short table."""

    class _Refusing(FakeAPI):
        def log(self, job_id):
            raise flaky.LogUnavailable(job_id, 'refused')

    def _api(self):
        return self._Refusing([{'id': 1, 'name': flaky.WORKFLOW}], [{'id': 7}],
                              {7: [job(70, 'Native checks (world)', 'failure')]}, {})

    def test_unfetched_log_is_collected_when_a_list_is_given(self):
        missing = []
        self.assertEqual(flaky.analyze(self._api(), 60, missing), [])
        self.assertEqual([(m[0], m[1]) for m in missing], [(7, 'Native checks (world)')])

    def test_unfetched_log_raises_without_a_list(self):
        with self.assertRaises(flaky.LogUnavailable):
            flaky.analyze(self._api(), 60)


class PagingTest(unittest.TestCase):
    def test_jobs_beyond_the_first_page_are_read(self):
        calls = []

        class Paged:
            def call(self, path):
                calls.append(path)
                page = int(path.split('page=')[-1])
                return {'jobs': [{'id': n} for n in range(flaky.PAGE)] if page == 1 else [{'id': -1}]}

        got = flaky._paged(Paged(), 'x/jobs?filter=all', flaky._jobs)
        self.assertEqual(len(got), flaky.PAGE + 1)
        self.assertIn('per_page=100&page=2', calls[-1])
        self.assertTrue(calls[0].startswith('x/jobs?filter=all&'))


if __name__ == '__main__':
    unittest.main()