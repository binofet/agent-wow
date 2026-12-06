#!/usr/bin/env python3
"""Warcraft adaptation of the maintained ICE-family trusted native-review gate.

No PR source checkout/import, merge, release or gameplay capability. A trusted
account's structured review attests whole-change independent-agent review;
GitHub account identity alone cannot distinguish agents sharing that account.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess

REPO = 'binofet/agent-wow'
REPO_ID = 1439124548
CONTEXT = 'reviewed-head'
MARKER = '<!-- ice-family-native-review-v1\n'
OID = re.compile(r'[0-9a-f]{40}\Z')


def need(value, reason):
    if not value:
        raise ValueError(reason)


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def decode(raw):
    def unique(pairs):
        out = {}
        for key, value in pairs:
            need(key not in out, 'duplicate_json_key')
            out[key] = value
        return out
    return json.loads(raw, object_pairs_hook=unique,
                      parse_constant=lambda _: (_ for _ in ()).throw(ValueError("nonfinite_json")))


def record(number, head, base, text, decision):
    return dict(format='ice-family-native-review-v1', repository=REPO,
                repository_id=REPO_ID, pr=number, head=head, base=base,
                decision=decision, review_sha256=sha(text.strip().encode()))


def review_body(number, head, base, text, decision='approved'):
    need(type(number) is int and number > 0 and OID.fullmatch(head) and OID.fullmatch(base)
         and decision in ('approved', 'rejected') and text.strip() and MARKER not in text,
         'invalid_review_payload')
    body = text.strip() + '\n\n' + MARKER + json.dumps(record(number, head, base, text, decision),
             sort_keys=True, separators=(',', ':')) + '\n-->\n'
    need(len(body.encode()) <= 32768, 'review_body_too_large')
    return body


def identity(pr):
    need(pr.get('state') == 'open' and pr.get('draft') is False and
         type(pr.get('number')) is int and pr['number'] > 0, 'open_nondraft_pr_required')
    for side in ('head', 'base'):
        part = pr.get(side) or {}
        repo = part.get('repo') or {}
        need(repo.get('id') == REPO_ID and repo.get('full_name') == REPO and
             repo.get('fork') is True and isinstance(part.get('sha'), str) and OID.fullmatch(part['sha']),
             'same_repository_exact_source_required')
    need(pr['base'].get('ref') == 'main', 'wrong_target_branch')
    return dict(number=pr['number'], head=pr['head']['sha'], base=pr['base']['sha'])


def native_review(rows, current):
    # As in the maintained family gate, latest trusted review wins even if
    # edited, dismissed, negative, stale or stripped of its structured marker.
    need(isinstance(rows, list) and all(isinstance(r, dict) for r in rows), 'invalid_native_reviews')
    rows = [r for r in rows if isinstance(r.get('user'), dict) and
            r['user'].get('login') == 'binofet' and r['user'].get('type') == 'User']
    need(rows and all(type(r.get('id')) is int for r in rows), 'independent_review_missing')
    latest = max(rows, key=lambda r: r['id'])
    need(latest.get('state') in ('COMMENTED', 'APPROVED') and latest.get('commit_id') == current['head']
         and latest.get('pull_request_url') == 'https://api.github.com/repos/' + REPO + '/pulls/' + str(current['number']),
         'latest_review_withdrawn_negative_or_wrong_head')
    body = latest.get('body')
    need(isinstance(body, str) and len(body.encode()) <= 32768 and body.count(MARKER) == 1
         and body.endswith('\n-->\n'), 'latest_review_marker_invalid')
    text, encoded = body.split(MARKER)
    need(text.strip() and decode(encoded[:-5]) == record(current['number'], current['head'], current['base'], text, 'approved'),
         'latest_review_rejected_stale_or_edited')
    return dict(id=latest['id'], body_sha256=sha(body.encode()))


class API:
    def call(self, path, data=None):
        args = ['gh', 'api', path]
        if data is not None:
            args += ['--method', 'POST', '--input', '-']
        done = subprocess.run(args, input=None if data is None else json.dumps(data),
                              text=True, capture_output=True, check=True, timeout=60)
        return decode(done.stdout)

    def pages(self, path):
        rows = []
        for page in range(1, 11):
            batch = self.call(path + ('&' if '?' in path else '?') + f'per_page=100&page={page}')
            need(isinstance(batch, list), 'invalid_provider_page')
            rows.extend(batch)
            if len(batch) < 100:
                return rows
        raise ValueError('provider_pagination_limit')


def gate(api, number, publish=False):
    need(type(number) is int and number > 0, 'invalid_pr_number')
    prefix = 'repos/' + REPO
    def current():
        value = identity(api.call(prefix + f'/pulls/{number}'))
        need(value['number'] == number, 'wrong_pr_identity')
        main = api.call(prefix + '/git/ref/heads/main')['object']['sha']
        need(value['base'] == main, 'current_protected_base_required')
        return value
    initial = identity(api.call(prefix + f'/pulls/{number}'))
    def status(state, description):
        if publish:
            api.call(prefix + '/statuses/' + initial['head'], dict(context=CONTEXT, state=state,
                     description=description[:140], target_url='https://github.com/' + REPO + f'/pull/{number}'))
    status('pending', 'Authenticating whole-change independent review of current head/base')
    try:
        need(current() == initial, 'pr_changed_during_review')
        reviews = lambda: native_review(api.pages(prefix + f'/pulls/{number}/reviews'), initial)
        evidence = reviews()
        need(current() == initial and reviews() == evidence, 'review_or_source_changed_before_publication')
        status('success', 'Exact current whole-change independent review verified')
        # Revoke a success if a withdrawal/head/base change raced publication.
        need(current() == initial and reviews() == evidence, 'review_or_source_changed_during_publication')
        return dict(pr=number, head=initial['head'], state='success', review=evidence)
    except (ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        status('failure', str(error))
        return dict(pr=number, head=initial['head'], state='failure', reason=str(error))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    body = sub.add_parser('review-body', help='Prepare an attestation ONLY after genuine independent whole-source review')
    body.add_argument('--pr', type=int, required=True)
    body.add_argument('--head', required=True)
    body.add_argument('--base', required=True)
    body.add_argument('--text-file', type=Path, required=True)
    body.add_argument('--decision', choices=['approved', 'rejected'], default='approved')
    refresh = sub.add_parser('refresh')
    refresh.add_argument('--publish', action='store_true')
    refresh.add_argument('--pr', type=int)
    args = parser.parse_args()
    if args.command == 'review-body':
        print(review_body(args.pr, args.head, args.base, args.text_file.read_text(), args.decision), end='')
        return
    need(os.environ.get('GITHUB_REPOSITORY', REPO) == REPO, 'wrong_repository')
    # Publishing runs only from trusted default-branch workflow source; no PR
    # input is used as a path, program, shell command or imported artifact.
    if args.publish:
        need(os.environ.get('GITHUB_EVENT_NAME') in ('pull_request_target', 'workflow_run', 'push', 'workflow_dispatch'),
             'trusted_workflow_event_required')
        expected = API().call('repos/' + REPO + '/git/ref/heads/main')['object']['sha']
        actual = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
        need(actual == expected and not subprocess.check_output(
            ['git', 'status', '--porcelain', '--untracked-files=no'], text=True).strip(),
            'trusted_clean_current_default_branch_checkout_required')
    api = API()
    numbers = [args.pr] if args.pr else [p['number'] for p in api.pages('repos/' + REPO + '/pulls?state=open&base=main')
                                       if not p.get('draft') and (p.get('head', {}).get('repo') or {}).get('id') == REPO_ID]
    for number in numbers:
        print(json.dumps(gate(api, number, args.publish), sort_keys=True))


if __name__ == '__main__':
    main()
