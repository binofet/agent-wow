"""Exercise the real loopback HTTP boundary with an isolated inbox adapter."""
import importlib.machinery
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import shutil
import subprocess
import threading
import types
import unittest
from unittest.mock import patch
import urllib.error
import urllib.request
import uuid


class InboxError(ValueError):
    pass


class ConsoleTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.calls = []
        self.submit_error = None
        self.context_calls=[]
        self.context_error=None
        self.view = {
            'binding': {'sessionId': 'aw-123', 'selfGuid': '91', 'goalId': 'test-goal'},
            'messages': [], 'activity': {'phase': 'thinking', 'tools': ['policy_show']},
            'status': {'running': True, 'phase': 'thinking'},
        }
        def submit(folder, text, request_id, sid):
            if self.submit_error:
                raise self.submit_error
            self.calls.append((folder, text, request_id, sid))
            return {'requestId': request_id, 'sessionId': sid, 'status': 'queued', 'text': text}
        adapter = types.ModuleType('owner_inbox')
        adapter.InboxError = InboxError
        adapter.public_view = lambda folder: self.view
        adapter.submit_prompt = submit
        def context(folder,run_id,offset=0,limit=16384):
            self.context_calls.append((folder,run_id,offset,limit))
            if self.context_error:raise self.context_error
            text='Prepared fixture input'
            end=min(len(text),offset+limit)
            return dict(runId=run_id,source='captain_prepared_input',offset=offset,nextOffset=end,totalChars=len(text),
                        text=text[offset:end],hasMore=end<len(text),snapshotBytes=len(text),redactions=[],omissions=[])
        adapter.public_context=context
        loader = importlib.machinery.SourceFileLoader('tested_companion_console', str(Path(__file__).with_name('companion-console')))
        spec = importlib.util.spec_from_loader(loader.name, loader)
        module = importlib.util.module_from_spec(spec)
        with patch.dict(sys.modules, {'owner_inbox': adapter}):
            loader.exec_module(module)
        self.server = module.ConsoleServer(self.folder.name)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.url = self.server.origin

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()
        self.folder.cleanup()

    def request(self, path, body=None, headers=None, token=True):
        values = {'Origin': self.url}
        if token:
            values['X-Companion-Console-Token'] = self.server.token
        if body is not None:
            values['Content-Type'] = 'application/json'
        values.update(headers or {})
        raw = json.dumps(body).encode() if body is not None else None
        request = urllib.request.Request(self.url + path, data=raw, headers=values)
        try:
            response = urllib.request.urlopen(request, timeout=3)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            return response.status, response.headers, response.read()

    def test_page_binds_private_token_and_blocks_external_scripts(self):
        status, headers, body = self.request('/', token=False)
        self.assertEqual(status, 200)
        self.assertNotIn(b'__CONSOLE_TOKEN_JSON__', body)
        self.assertIn(self.server.token.encode(), body)
        self.assertIn("frame-ancestors 'none'", headers['Content-Security-Policy'])
        self.assertEqual(headers['Cache-Control'], 'no-store')
        self.assertEqual(self.calls, [])

    def test_status_is_only_the_public_adapter_projection(self):
        status, _, body = self.request('/api/state')
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body), self.view)
        self.assertEqual(self.calls, [])

    def test_token_is_required_for_status_and_submission(self):
        self.assertEqual(self.request('/api/state', token=False)[0], 403)
        self.assertEqual(self.request('/api/prompts', {}, token=False)[0], 403)
        self.assertEqual(self.calls, [])

    def test_cross_origin_and_rebound_hosts_are_rejected(self):
        self.assertEqual(self.request('/api/prompts', {}, {'Origin': 'https://unrelated.invalid'})[0], 403)
        self.assertEqual(self.request('/', headers={'Host': 'unrelated.invalid'})[0], 403)
        self.assertEqual(self.calls, [])

    def test_context_is_lazy_authenticated_and_delegates_only_exact_page(self):
        self.request('/');self.request('/api/state')
        self.assertEqual(self.context_calls,[])
        self.assertEqual(self.request('/api/context?runId=run-1',token=False)[0],403)
        status,_,raw=self.request('/api/context?runId=run-1&offset=3&limit=8')
        self.assertEqual(status,200);self.assertEqual(json.loads(raw)['text'],'pared fi')
        self.assertEqual(self.context_calls,[(Path(self.folder.name),'run-1',3,8)])
        self.assertEqual(self.calls,[])

    def test_invalid_context_pages_do_not_read_and_binding_errors_are_explicit(self):
        for query in ('','runId=','runId=x&offset=-1','runId=x&limit=0','runId=x&limit=65537',
                      'runId=x&offset=no','runId=x&runId=y','runId=x&other=field'):
            with self.subTest(query=query):self.assertEqual(self.request('/api/context?'+query)[0],400)
        self.assertEqual(self.context_calls,[])
        self.context_error=InboxError('context_binding_changed')
        status,_,raw=self.request('/api/context?runId=old')
        self.assertEqual(status,409);self.assertEqual(json.loads(raw)['error'],'context_binding_changed')
        self.assertEqual(self.calls,[])

    @unittest.skipUnless(shutil.which('node'),'Node runtime unavailable')
    def test_frontend_runs_real_script_with_fixture_data_and_keeps_retry_identity(self):
        # No browser dependency: execute the actual production script against a
        # small DOM/fetch fixture, not a second implementation of its behavior.
        program=r"""
const fs=require('fs'),vm=require('vm'),assert=require('assert');
class E{constructor(tag='div'){this.tagName=tag;this.children=[];this.dataset={};this.style={};this.listeners={};this.attrs={};this.value='';this.scrollTop=0;this.clientHeight=500;this.className='';this._text='';this.classList={toggle:(c,on)=>{let set=new Set(this.className.split(' '));let yes=on===undefined?!set.has(c):on;yes?set.add(c):set.delete(c);this.className=[...set].join(' ');return yes},remove:c=>{this.className=this.className.split(' ').filter(x=>x!==c).join(' ')}}}
set textContent(v){this._text=String(v);this.children=[]}get textContent(){return this._text+this.children.map(x=>x.textContent||'').join('')}
append(...xs){this.children.push(...xs)}replaceChildren(...xs){this.children=xs;this._text=''}get childNodes(){return this.children}get scrollHeight(){return this.textContent.length}
addEventListener(k,fn){this.listeners[k]=fn}setAttribute(k,v){this.attrs[k]=v}removeAttribute(k){delete this.attrs[k]}focus(){}showModal(){this.open=true}close(){this.open=false;this.listeners.close?.()}
querySelectorAll(){let all=[];for(let c of this.children){if(c.dataset?.detailKey)all.push(c);all.push(...(c.querySelectorAll?.()||[]))}return all}}
const html=fs.readFileSync(process.argv[1],'utf8'),ids=new Map([...html.matchAll(/\bid="([^"]+)"/g)].map(x=>[x[1],new E()]));
const document={body:new E(),getElementById:id=>ids.get(id),createElement:t=>new E(t),createTextNode:t=>{let e=new E('#text');e.textContent=t;return e},createDocumentFragment:()=>new E('fragment'),addEventListener(){}};
const state={binding:{sessionId:'fixture-aw',selfGuid:'91'},status:{running:true},activity:{phase:'thinking',tools:['shell_execute']},messages:[{id:'user',role:'user',text:'Fixture owner input',createdAtUnixMs:1}],run:{id:'run-fixture',phase:'running',context:{purpose:'Fixture only',model:{identifier:'Qwen fixture'},snapshot:{available:true}},usage:{lastRequest:{inputTokens:120,outputTokens:null,cachedInputTokens:0},context:{tokens:120,configuredInputLimit:1000,actualModelCapacity:null,tokenCountKnown:true}},timeline:[{id:'1',runId:'run-fixture',kind:'provider_reasoning',atUnixMs:2,text:'**Actual fixture** <img src=x onerror=bad()> [unsafe](javascript:bad)'},{id:'2',runId:'run-fixture',kind:'shell_start',operationId:'op',atUnixMs:3,command:'python3 fixture.py',cwd:'/fixture'},{id:'3',runId:'run-fixture',kind:'shell_output',operationId:'op',atUnixMs:4,stream:'stdout',text:'actual fixture output\n'},{id:'4',runId:'run-fixture',kind:'shell_exit',operationId:'op',atUnixMs:5,exitStatus:0,outcome:'completed'}]}};
state.run.timeline.push({id:'5',runId:'run-fixture',kind:'provider_request',atUnixMs:6,requestIndex:1},
{id:'6',runId:'run-fixture',kind:'provider_usage',atUnixMs:7,tokens:{inputTokens:120}},
{id:'7',runId:'run-fixture',kind:'tool_start',operationId:'observation',name:'read_observation',atUnixMs:8,arguments:{module:'buddy-world'}},
{id:'8',runId:'run-fixture',kind:'tool_end',operationId:'observation',name:'read_observation',atUnixMs:9,result:{scene:'large observation '.repeat(10000)}},
{id:'9',runId:'run-fixture',kind:'tool_start',operationId:'policy',name:'policy_input',atUnixMs:10,arguments:{task:'fixture-task'}},
{id:'10',runId:'run-fixture',kind:'tool_end',operationId:'policy',name:'policy_input',atUnixMs:11,result:{queued:true}});
const calls=[],posts=[],pretty=[];let uuid=0;const text='x'.repeat(20000),trackedJSON=Object.create(JSON);
trackedJSON.stringify=(value,replacer,space)=>{if(space===2)pretty.push(value);return JSON.stringify(value,replacer,space)};
const fetch=async(path,options)=>{calls.push(path);if(path==='/api/state')return{ok:true,json:async()=>state};if(path.startsWith('/api/context')){let q=new URLSearchParams(path.split('?')[1]),offset=+q.get('offset'),limit=+q.get('limit'),end=Math.min(offset+limit,text.length);return{ok:true,json:async()=>({runId:q.get('runId'),text:text.slice(offset,end),nextOffset:end,totalChars:text.length,hasMore:end<text.length,snapshotBytes:text.length,redactions:[],omissions:[]})}}if(path==='/api/prompts'){posts.push(JSON.parse(options.body));if(posts.length===1)throw Error('fixture lost reply');return{ok:true,json:async()=>({status:'queued'})}}throw Error(path)};
const context=vm.createContext({document,fetch,URLSearchParams,Intl,Date,Map,Set,Math,JSON:trackedJSON,Number,String,Promise,crypto:{randomUUID:()=>String(++uuid)},navigator:{clipboard:{writeText:async()=>{}}},setTimeout:()=>{}});
const script=html.split('<script nonce="__CONSOLE_NONCE__">')[1].split('</script>')[0].replace('__CONSOLE_TOKEN_JSON__','"fixture-token"');vm.runInContext(script,context);
const settle=async()=>{for(let i=0;i<6;i++)await new Promise(setImmediate)};
(async()=>{await settle();assert.equal(ids.get('input-tokens').textContent,'120');assert.equal(ids.get('output-tokens').textContent,'—');assert.equal(ids.get('cached-tokens').textContent,'Cached: 0');assert.equal(ids.get('context-percent').textContent,'12.0%');assert(ids.get('messages').textContent.includes('actual fixture output'));assert(ids.get('messages').textContent.includes('Exit 0'));assert(!calls.some(x=>x.startsWith('/api/context')));
let tags=[];function collect(e){tags.push(e.tagName);for(let c of e.children)collect(c)}collect(ids.get('messages'));assert(!tags.includes('img'));assert(!tags.includes('script'));
const detail=key=>ids.get('messages').querySelectorAll().find(e=>e.dataset.detailKey===key);
const observation=detail('tool:run-fixture:observation');assert.strictEqual(observation.open,false,'Read Observation starts closed');assert.equal(observation.children[1].childNodes.length,0,'Closed observation has no materialized body');
const policy=detail('tool:run-fixture:policy');assert.strictEqual(policy.open,false,'Policy Input starts closed');assert.equal(policy.children[1].childNodes.length,0,'Closed policy input has no materialized body');
assert.equal(pretty.length,0,'Closed observation and policy arguments/result were not pretty-serialized');
assert.strictEqual(detail('tool:run-fixture:op').open,true,'Other tool defaults stay open');
ids.get('run-tab').listeners.click();const provider=detail('event:run-fixture:5'),usage=detail('event:run-fixture:6');
assert.strictEqual(provider.open,false,'Provider Request starts closed');assert.strictEqual(usage.open,false,'Provider Usage starts closed');
assert.equal(provider.children[1].childNodes.length,0);assert.equal(usage.children[1].childNodes.length,0);
const currentObservation=detail('tool:run-fixture:observation');currentObservation.open=true;currentObservation.listeners.toggle();
assert(currentObservation.textContent.includes('large observation'));policy.open=true;policy.listeners.toggle();assert(policy.textContent.includes('fixture-task'),'Policy Input expands normally');const rendered=pretty.length;
state.run.timeline[0].text+=' another streamed chunk';await vm.runInContext('refresh()',context);
assert.strictEqual(detail('tool:run-fixture:observation'),currentObservation,'Unrelated poll preserves the expanded observation DOM');assert.equal(pretty.length,rendered,'Unchanged expanded payload is not rematerialized');
assert.strictEqual(detail('tool:run-fixture:policy'),policy,'Unrelated poll preserves expanded Policy Input DOM');
currentObservation.open=false;currentObservation.listeners.toggle();policy.open=false;policy.listeners.toggle();state.run.timeline[0].text+=' next chunk';await vm.runInContext('refresh()',context);
assert.strictEqual(detail('tool:run-fixture:observation'),currentObservation);assert.strictEqual(currentObservation.open,false,'Polling preserves user collapse');
assert.strictEqual(detail('tool:run-fixture:policy'),policy);assert.strictEqual(policy.open,false,'Polling preserves Policy Input collapse');
provider.open=true;provider.listeners.toggle();usage.open=true;usage.listeners.toggle();assert(provider.textContent.includes('provider_request'));assert(usage.textContent.includes('inputTokens'));
state.run.timeline[7].result={scene:'updated observation'};await vm.runInContext('refresh()',context);
const changed=detail('tool:run-fixture:observation');assert.strictEqual(changed.open,false);changed.open=true;changed.listeners.toggle();assert(changed.textContent.includes('updated observation'),'Changed payload is rendered when expanded');
ids.get('inspect-context').listeners.click();await settle();assert.equal(ids.get('context-body').textContent.length,16384);ids.get('context-more').listeners.click();await settle();assert.equal(ids.get('context-body').textContent.length,20000);
const original='  Keep this draft\nverbatim.  ';ids.get('prompt').value=original;await ids.get('composer').listeners.submit({preventDefault(){}});assert.equal(ids.get('prompt').value,original);await ids.get('composer').listeners.submit({preventDefault(){}});assert.equal(posts[0].requestId,posts[1].requestId);assert.equal(posts[0].text,original);assert.equal(ids.get('prompt').value,'');console.log('DOM fixture passed: closed/lazy details, stable polling, timeline, unknown metrics, lazy context, safe text, verbatim retry');})().catch(e=>{console.error(e);process.exitCode=1});
"""
        result=subprocess.run([shutil.which('node'),'-e',program,str(Path(__file__).with_name('companion_console.html'))],capture_output=True,text=True,timeout=10)
        self.assertEqual(result.returncode,0,result.stdout+result.stderr)

    def test_user_text_and_request_identity_pass_through_verbatim(self):
        text = '  Please recover first.\nThen explain your next step.  '
        request_id = str(uuid.uuid4())
        status, _, raw = self.request('/api/prompts', {'text': text, 'requestId': request_id, 'sessionId': 'aw-123'})
        self.assertEqual(status, 202)
        self.assertEqual(json.loads(raw)['text'], text)
        self.assertEqual(self.calls, [(Path(self.folder.name), text, request_id, 'aw-123')])

    def test_binding_conflict_has_no_success_acknowledgement(self):
        self.submit_error = InboxError('The captain session changed')
        status, _, raw = self.request('/api/prompts', {'text': 'hello', 'requestId': str(uuid.uuid4()), 'sessionId': 'aw-old'})
        self.assertEqual(status, 409)
        self.assertIn('session changed', json.loads(raw)['error'])
        self.assertEqual(self.calls, [])

    def test_storage_failure_is_reported_as_unconfirmed(self):
        self.submit_error = OSError('disk unavailable')
        status, _, raw = self.request('/api/prompts', {'text': 'hello', 'requestId': str(uuid.uuid4()), 'sessionId': 'aw-123'})
        self.assertEqual(status, 503)
        self.assertIn('could not be confirmed', json.loads(raw)['error'])

    def test_invalid_input_and_unknown_routes_do_not_submit(self):
        self.assertEqual(self.request('/api/prompts', {'text': 5, 'requestId': 'id', 'sessionId': 'aw-123'})[0], 400)
        self.assertEqual(self.request('/api/unknown', {})[0], 404)
        self.assertEqual(self.calls, [])


if __name__ == '__main__':
    unittest.main()
