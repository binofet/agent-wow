import copy
import json
from pathlib import Path
import unittest
import ci_review as gate

HEAD, BASE = 'a'*40, 'b'*40

def pr():
    repo = dict(id=gate.REPO_ID, full_name=gate.REPO, fork=True)
    return dict(number=7, state='open', draft=False,
                head=dict(sha=HEAD, repo=repo), base=dict(sha=BASE, ref='main', repo=repo))

def review(**changes):
    out = dict(id=100, user=dict(login='binofet', type='User'), state='COMMENTED',
               commit_id=HEAD, pull_request_url='https://api.github.com/repos/'+gate.REPO+'/pulls/7',
               body=gate.review_body(7, HEAD, BASE, 'Independent whole-source review: approved.'))
    out.update(changes)
    return out

class Provider:
    def __init__(self):
        self.pr = pr()
        self.main = BASE
        self.reviews = [review()]
        self.statuses = []
        self.on_success = None
        self.reads = 0
    def call(self, path, data=None):
        if data is not None:
            self.statuses.append(copy.deepcopy(data))
            if data['state'] == 'success' and self.on_success:
                self.on_success(self)
            return {}
        if '/git/ref/' in path: return dict(object=dict(sha=self.main))
        self.reads += 1
        return copy.deepcopy(self.pr)
    def pages(self, path):
        return copy.deepcopy(self.reviews)

class ReviewGateTests(unittest.TestCase):
    def test_shared_account_commented_current_whole_review(self):
        p=Provider();out=gate.gate(p,7,True)
        self.assertEqual(out['state'],'success')
        self.assertEqual([s['state'] for s in p.statuses],['pending','success'])
        self.assertTrue(all(s['context']=='reviewed-head' for s in p.statuses))
    def test_missing_stale_negative_dismissed_removed_and_edited_refuse(self):
        cases=[[],[review(commit_id='c'*40)],[review(state='CHANGES_REQUESTED')],
               [review(state='DISMISSED')],[review(body='Withdrawn')],
               [review(body=review()['body'].replace('approved.','changed.'))],
               [review(body=gate.review_body(7,HEAD,'d'*40,'Independent review.'))],
               [review(body=gate.review_body(7,HEAD,BASE,'Independent rejection.', 'rejected'))]]
        for rows in cases:
            with self.subTest(rows=rows):
                p=Provider();p.reviews=rows
                self.assertEqual(gate.gate(p,7,True)['state'],'failure')
                self.assertNotIn('success',[s['state'] for s in p.statuses])
    def test_latest_review_wins_without_falling_back_to_old_approval(self):
        for state,body in [('DISMISSED',review()['body']),('COMMENTED','CHANGES REQUESTED: regression'),
                           ('COMMENTED','Approval withdrawn'),('CHANGES_REQUESTED',review()['body'])]:
            p=Provider();p.reviews += [review(id=101,state=state,body=body)]
            self.assertEqual(gate.gate(p,7,True)['state'],'failure')
    def test_other_account_bot_and_plain_native_approval_do_not_attest(self):
        for row in [review(user=dict(login='somebody',type='User')),
                    review(user=dict(login='binofet',type='Bot')),review(state='APPROVED',body='LGTM')]:
            p=Provider();p.reviews=[row]
            self.assertEqual(gate.gate(p,7)['state'],'failure')
    def test_family_record_identity_is_exact(self):
        for field,value in [('pr',8),('repository_id',1),('repository','binofet/other'),('head','c'*40)]:
            row=review();text,encoded=row['body'].split(gate.MARKER)
            record=json.loads(encoded[:-5]);record[field]=value
            row['body']=text+gate.MARKER+json.dumps(record)+'\n-->\n'
            with self.subTest(field=field):
                p=Provider();p.reviews=[row]
                self.assertEqual(gate.gate(p,7)['state'],'failure')
    def test_changed_base_requires_new_review_not_old_ci(self):
        p=Provider();p.main='c'*40
        self.assertEqual(gate.gate(p,7,True)['state'],'failure')
        self.assertNotIn('success',[s['state'] for s in p.statuses])
    def test_withdrawal_head_or_base_change_at_publication_revokes_success(self):
        for mutate in [lambda p:p.reviews.append(review(id=101,state='DISMISSED')),
                       lambda p:p.pr['head'].update(sha='c'*40),
                       lambda p:setattr(p,'main','c'*40)]:
            p=Provider();p.on_success=mutate
            self.assertEqual(gate.gate(p,7,True)['state'],'failure')
            self.assertEqual([s['state'] for s in p.statuses],['pending','success','failure'])
    def test_edited_json_duplicate_cannot_be_accepted(self):
        row=review();row['body']=row['body'].replace('"decision":"approved"','"decision":"approved","decision":"approved"')
        p=Provider();p.reviews=[row]
        self.assertEqual(gate.gate(p,7)['state'],'failure')
    def test_review_change_before_success_never_publishes_success(self):
        p=Provider()
        def pages(path):
            rows=copy.deepcopy(p.reviews)
            p.reviews=[review(id=101,body='Approval withdrawn')]
            return rows
        p.pages=pages
        self.assertEqual(gate.gate(p,7,True)['state'],'failure')
        self.assertEqual([s['state'] for s in p.statuses],['pending','failure'])
    def test_fork_project_identity_is_not_foreign_head_identity(self):
        # This maintained project is itself a fork; its own head/base repo IDs
        # match. A contributor's different fork is not the trusted repository.
        self.assertEqual(gate.identity(pr())['head'],HEAD)
        value=pr();value['head']=copy.deepcopy(value['head']);value['head']['repo']['id']=999
        with self.assertRaisesRegex(ValueError,'same_repository'):gate.identity(value)
    def test_shared_family_record_fields_remain_compatible(self):
        self.assertEqual(set(gate.record(7,HEAD,BASE,'text','approved')),
            {'format','repository','repository_id','pr','head','base','decision','review_sha256'})
    def test_family_workflow_never_executes_pr_source(self):
        root=Path(__file__).resolve().parents[1]
        source=(root/'.github/workflows/family-gate.yml').read_text()
        self.assertIn('pull_request_target:',source)
        self.assertIn('workflows: [CI, Family review signal]',source)
        self.assertIn('ref: ${{ github.event.repository.default_branch }}',source)
        self.assertIn('persist-credentials: false',source)
        self.assertNotIn('pull_request.head',source)
        self.assertNotIn('artifacts',source.replace('# PR-head code or import its artifacts with a privileged token.',''))
        signal=(root/'.github/workflows/family-review-signal.yml').read_text()
        self.assertIn('permissions: {}',signal)
        self.assertNotIn('checkout',signal)
        self.assertIn('submitted, edited, dismissed',signal)

if __name__=='__main__':unittest.main()
