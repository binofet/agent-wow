#!/usr/bin/env python3
"""Reproduce the overnight CI flake table for the last N runs of a workflow.

Given a number of recent runs, fetch them with the ``gh`` CLI, pull every
attempt's jobs (``actions/runs/{id}/jobs?filter=all``), fetch each failed job's
log, parse the failing test lines, classify them by budget signature, and print
the same table as the overnight flake report::

    | Test | Job | Count | Class | Error line |

Classes: ``50ms session budget``, ``5ms evaluator budget``, ``other timing``,
``unknown``. (``real failure`` is reserved for a human who has read the test
source; this tool cannot tell a genuine bug from a timing flake automatically,
so non-budget flakes that match no known timing signature are marked
``unknown``.)

Standard library plus the ``gh`` CLI only. The unit test (dev/test_ci_flakes.py)
feeds canned ``gh`` output through the injectable :class:`API`, so it runs in CI
with no network.
"""
import argparse
import json
import re
import subprocess
import sys

REPO = 'binofet/agent-wow'
WORKFLOW = 'CI'
# The final aggregator job fails only as a cascade (needs: [host, native],
# if: always()); its log carries no test failures of its own.
CASCADE_JOBS = frozenset({'Check and build'})

CLASS_50MS = '50ms session budget'
CLASS_5MS = '5ms evaluator budget'
CLASS_OTHER = 'other timing'
CLASS_UNKNOWN = 'unknown'

# GitHub log lines carry a "<ISO8601>Z " prefix; strip it before matching.
TS = re.compile(r'^\d{4}-\d{2}-\d{2}T[\d:.]+Z\s?')
# Go test outcome / run markers; these bound a single failure's block.
GO_MARKER = re.compile(r'---\s+(?:FAIL|PASS|SKIP):|===\s+(?:RUN|PAUSE|CONT)')
GO_FAIL = re.compile(r'---\s+FAIL:\s+([^\s(]+)')
GO_LINE = re.compile(r'([\w./-]+_test\.go:\d+):\s*(.*)')
# Python unittest banner, anchored at the line start so a Go "--- FAIL:" or an
# in-message "FAIL:" is never mistaken for one: "FAIL: test_x (__main__.C.x)".
PY_BANNER = re.compile(r'(FAIL|ERROR):\s+(\S+)\s+\(([^)]*)\)')
PY_MSG = re.compile(r'(?:Error|Failure|Exception|Warning)\s*:|budget exhausted|typed_bridge_rejected')
PY_STOP = re.compile(r'\bFAILED\b|\bRan \d+ tests?\b')
SUMMARY = re.compile(r'(?:FAIL|PASS|ok)\b')
# Any Lua execution-budget exhaustion; the configured value picks the class.
BUDGET = re.compile(r'Lua execution budget exhausted \(([^)]*)\)')
# Known wall-clock/async flake shapes that are not a 50 ms / 5 ms budget line.
TIMING_HINTS = ('context deadline exceeded', 'deadline exceeded',
                'no Lua vote reached native callback', 'timed out', 'timeout')


def _content(line):
    return TS.sub('', line)


def _is_summary(line):
    return bool(SUMMARY.match(_content(line).strip()))


def classify(line):
    """Classify one error line (or a whole failure block) by signature."""
    m = BUDGET.search(line)
    if m:
        budget = m.group(1).strip()
        if budget.startswith('50ms'):
            return CLASS_50MS
        if budget.startswith('5ms'):
            return CLASS_5MS
        return CLASS_OTHER  # e.g. a deliberate 10s budget: still a timing flake
    for hint in TIMING_HINTS:
        if hint in line:
            return CLASS_OTHER
    return CLASS_UNKNOWN


def _go_error_line(block):
    """Join a Go failure's ``file_test.go:NN:`` line with its continuations."""
    parts, started = [], False
    for ln in block:
        c = _content(ln).strip()
        if not c:
            continue
        if not started:
            if GO_LINE.search(c):
                started = True
                parts.append(c)
        else:
            parts.append(c)
    return ' '.join(parts)


def parse_failures(log_text):
    """Return one row per failing test found in a single job log.

    Each row is ``{'test', 'line', 'class'}``. A log may contain several
    failures; lines that cannot be tied to a test (build noise) are skipped.
    Go failures are classified over their whole block so a budget signature that
    lands on a wrapped continuation line is still seen.
    """
    rows = []
    if not log_text:
        return rows
    lines = log_text.splitlines()
    n = len(lines)
    i = 0
    while i < n:
        line = lines[i]
        gf = GO_FAIL.search(line)
        if gf:
            # Collapse "TestParent/Sub" to the base test name, as the report
            # does; a parent container line and its subtest lines then merge in
            # build_table (count stays one per failed job).
            test = gf.group(1).split('/', 1)[0]
            j, block = i + 1, []
            while j < n:
                nl = lines[j]
                if GO_MARKER.search(nl) or PY_BANNER.match(_content(nl)) \
                        or PY_STOP.search(_content(nl)) or _is_summary(nl):
                    break
                block.append(nl)
                j += 1
            block_text = '\n'.join(_content(b) for b in block)
            rows.append({'test': test, 'line': _go_error_line(block),
                         'class': classify(block_text)})
            i = j
            continue
        bm = PY_BANNER.match(_content(line))
        if bm:
            test = bm.group(2)
            j, msg = i + 1, ''
            while j < n:
                nl = lines[j]
                c = _content(nl)
                if GO_MARKER.search(nl) or PY_BANNER.match(c) \
                        or PY_STOP.search(c) or _is_summary(nl):
                    break
                if PY_MSG.search(c):
                    msg = c.strip()
                    break
                j += 1
            rows.append({'test': test, 'line': msg, 'class': classify(msg)})
            i = j
            continue
        i += 1
    return rows


def build_table(runs, jobs_by_run, logs):
    """Aggregate parsed failures into the report table.

    ``count`` is the number of distinct failed jobs (run + attempt + job) in
    which the test's failure appeared, so one job contributes at most one to a
    given test even if its log holds several lines for that test.
    """
    agg = {}
    for run in runs:
        rid = run.get('id')
        for job in jobs_by_run.get(rid, []):
            if job.get('conclusion') != 'failure' or job.get('name') in CASCADE_JOBS:
                continue
            jid, name = job.get('id'), job.get('name', '')
            counted = set()
            for row in parse_failures(logs.get(jid, '')):
                key = (row['test'], name)
                entry = agg.setdefault(key, {'test': row['test'], 'job': name,
                                             'count': 0, 'class': row['class'],
                                             'line': row['line']})
                if key not in counted:
                    counted.add(key)
                    entry['count'] += 1
                if entry['class'] == CLASS_UNKNOWN and row['class'] != CLASS_UNKNOWN:
                    entry['class'] = row['class']
                    entry['line'] = row['line']
    return sorted(agg.values(), key=lambda r: (-r['count'], r['test']))


class LogUnavailable(Exception):
    """A failed job's log could not be fetched, so its tests are unknown."""

    def __init__(self, job_id, reason):
        super().__init__(f'job {job_id}: {reason}')
        self.job_id = job_id


PAGE = 100  # GitHub's largest page for these list endpoints.


def _paged(api, path, unwrap, limit=None):
    """Read a list endpoint page by page until a short page or ``limit``."""
    out, page = [], 1
    sep = '&' if '?' in path else '?'
    while True:
        items = unwrap(api.call(f'{path}{sep}per_page={PAGE}&page={page}'))
        out.extend(items)
        if len(items) < PAGE or (limit is not None and len(out) >= limit):
            return out if limit is None else out[:limit]
        page += 1


class API:
    """Thin wrapper over the gh CLI. Injectable so tests need no network."""

    def call(self, path):
        done = subprocess.run(['gh', 'api', path], text=True,
                              capture_output=True, check=True, timeout=60)
        return json.loads(done.stdout)

    def log(self, job_id):
        """Return one job's log text, or raise LogUnavailable.

        Newer gh refuses to print a log that contains terminal escape
        sequences unless told to, and older gh does not know that flag, so
        try the plain call first and the flagged one second.
        """
        path = f'repos/{REPO}/actions/jobs/{job_id}/logs'
        errors = []
        for extra in ([], ['--allow-escape-sequences']):
            done = subprocess.run(['gh', 'api', path] + extra,
                                  text=True, capture_output=True, timeout=120)
            if done.returncode == 0:
                return done.stdout
            errors.append((done.stderr or '').strip().splitlines()[-1:] or ['exit %d' % done.returncode])
        raise LogUnavailable(job_id, '; '.join(e[0] for e in errors))


def resolve_workflow(api, name=WORKFLOW):
    data = api.call(f'repos/{REPO}/actions/workflows?per_page=100')
    for wf in data.get('workflows', data if isinstance(data, list) else []):
        if wf.get('name') == name:
            return wf.get('id')
    raise ValueError('workflow not found: ' + name)


def _runs(data):
    return data.get('workflow_runs', []) if isinstance(data, dict) else data


def _jobs(data):
    return data.get('jobs', []) if isinstance(data, dict) else data


def analyze(api, count, missing=None):
    """Build the flake table for the ``count`` most recent runs.

    A failed job whose log cannot be fetched is appended to ``missing`` as
    ``(run id, job name, reason)``; with no ``missing`` list the error is
    raised, so a shorter table is never returned silently.
    """
    wf = resolve_workflow(api)
    runs = _paged(api, f'repos/{REPO}/actions/workflows/{wf}/runs', _runs, limit=count)
    jobs_by_run, logs = {}, {}
    for run in runs:
        rid = run.get('id')
        jobs = _paged(api, f'repos/{REPO}/actions/runs/{rid}/jobs?filter=all', _jobs)
        jobs_by_run[rid] = jobs
        for job in jobs:
            if job.get('conclusion') == 'failure' and job.get('name') not in CASCADE_JOBS:
                try:
                    logs[job.get('id')] = api.log(job.get('id'))
                except LogUnavailable as err:
                    if missing is None:
                        raise
                    missing.append((rid, job.get('name'), str(err)))
    return build_table(runs, jobs_by_run, logs)


def render_table(rows):
    out = ['| Test | Job | Count | Class | Error line |',
           '|---|---|---|---|---|']
    for r in rows:
        out.append(f"| `{r['test']}` | {r['job']} | {r['count']} | {r['class']} | `{r['line'][:100]}` |")
    return '\n'.join(out)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('count', nargs='?', type=int, default=60,
                        help='number of recent CI runs to analyse (default 60)')
    args = parser.parse_args(argv)
    missing = []
    print(render_table(analyze(API(), args.count, missing)))
    for rid, name, reason in missing:
        print(f'ci_flakes: log not fetched for run {rid} job {name!r}: {reason}', file=sys.stderr)
    if missing:
        print(f'ci_flakes: {len(missing)} failed job log(s) missing; the table above is incomplete',
              file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())