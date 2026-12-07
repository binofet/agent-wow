"""Provider telemetry fixtures: no actual model, native client or game calls."""
import copy
from http.server import BaseHTTPRequestHandler,ThreadingHTTPServer
import json
from pathlib import Path
import sys
import threading
import tempfile
import time
import unittest
sys.path.insert(0,str(Path(__file__).resolve().parent))
from direct_model import DirectModel,ModelError,Cancelled
from test_direct_model import TOOLS,MESSAGES,SCHEMA


def event(delta=None,finish=None,usage=None):
    value=dict(model='qwen-fixture',choices=[] if delta is None else [dict(index=0,delta=delta,finish_reason=finish)])
    if usage is not None:value['usage']=usage
    return b'data: '+json.dumps(value,ensure_ascii=False).encode()+b'\n\n'


class StreamServer:
    def __init__(self,replies):self.replies=list(replies);self.requests=[]
    def __enter__(self):
        owner=self
        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                owner.requests.append(json.loads(self.rfile.read(int(self.headers['Content-Length']))))
                response=owner.replies.pop(0)
                streaming=isinstance(response,list)
                self.send_response(200);self.send_header('Content-Type','text/event-stream' if streaming else 'application/json');self.end_headers()
                try:
                    if not streaming:self.wfile.write(json.dumps(response).encode());return
                    for part in response:
                        if callable(part):part();continue
                        self.wfile.write(part);self.wfile.flush()
                except (BrokenPipeError,ConnectionResetError):pass
            def log_message(self,*_):pass
        self.server=ThreadingHTTPServer(('127.0.0.1',0),Handler)
        self.thread=threading.Thread(target=self.server.serve_forever,daemon=True);self.thread.start()
        self.url=f'http://127.0.0.1:{self.server.server_port}/v1';return self
    def __exit__(self,*_):self.server.shutdown();self.server.server_close();self.thread.join(2)


class TelemetryTests(unittest.TestCase):
    def generate(self,client,dispatch=lambda *_:{},**options):
        return client.generate('PRIVATE_PROMPT_NOT_FOR_TELEMETRY',copy.deepcopy(MESSAGES),copy.deepcopy(SCHEMA),copy.deepcopy(TOOLS),dispatch,natural=True,**options)

    def test_real_stream_reasoning_fragmented_tool_and_usage_with_json_fallback(self):
        seen=[];calls=[];early=[];owner_thread=threading.get_ident();threads=[]
        def telemetry(row):seen.append(row);threads.append(threading.get_ident())
        usage=dict(prompt_tokens=17,completion_tokens=9,total_tokens=26,prompt_tokens_details=dict(cached_tokens=4),completion_tokens_details=dict(reasoning_tokens=3))
        stream=[event(dict(role='assistant',reasoning_content='Check the supplied facts.')),
                lambda:time.sleep(.15),lambda:early.append(any(x['kind']=='provider_reasoning' for x in seen)),
                event(dict(tool_calls=[dict(index=0,id='tc1',type='function',function=dict(name='obser',arguments='{"what":'))])),
                event(dict(tool_calls=[dict(index=0,function=dict(name='ve',arguments='"self"}'))])),
                event({},'tool_calls'),event(usage=usage),b'data: [DONE]\n\n']
        final=dict(model='qwen-fixture',usage=dict(prompt_tokens=21,completion_tokens=5,total_tokens=26),choices=[dict(finish_reason='stop',message=dict(role='assistant',content='Observed.'))])
        with StreamServer([stream,final]) as server:
            client=DirectModel('local','fixture',server.url)
            result=self.generate(client,lambda n,a:calls.append((n,a)) or dict(actual='fixture'),telemetry=telemetry,request_id='telemetry-1')
        self.assertEqual(result['text'],'Observed.');self.assertEqual(early,[True])
        self.assertEqual(calls,[('observe',dict(what='self'))])
        self.assertTrue(all(t==owner_thread for t in threads))
        self.assertTrue(server.requests[0]['stream']);self.assertEqual(server.requests[0]['stream_options'],dict(include_usage=True))
        self.assertEqual([x['text'] for x in seen if x['kind']=='provider_reasoning'],['Check the supplied facts.'])
        counts=[x for x in seen if x['kind']=='provider_usage']
        self.assertEqual(counts[0]['tokens'],dict(inputTokens=17,outputTokens=9,totalTokens=26,cachedInputTokens=4,reasoningOutputTokens=3))
        self.assertEqual(counts[0]['turnTokens']['cachedInputTokens'],4)
        self.assertIsNone(counts[-1]['turnTokens']['cachedInputTokens'])
        self.assertEqual(counts[-1]['turnTokens']['inputTokens'],38)
        self.assertIsNone(counts[-1]['tokens']['cachedInputTokens'])
        self.assertNotIn('PRIVATE_PROMPT_NOT_FOR_TELEMETRY',json.dumps(seen))
        self.assertEqual([x['sequence'] for x in seen],list(range(1,len(seen)+1)))

    def test_unknown_reasoning_metadata_does_not_veto_valid_provider_text(self):
        seen=[]
        stream=[event(dict(reasoning={'unsupported':'metadata'},content='Actual text.')),
                event({},'stop'),b'data: [DONE]\n\n']
        with StreamServer([stream]) as server:
            client=DirectModel('local','fixture',server.url)
            self.assertEqual(self.generate(client,telemetry=seen.append)['text'],'Actual text.')
        self.assertEqual([x for x in seen if x['kind']=='provider_reasoning'],[])

    def test_truncated_tool_stream_never_dispatches_or_retries(self):
        stream=[event(dict(tool_calls=[dict(index=0,id='partial',type='function',function=dict(name='observe',arguments='{"what":"self"}'))])),event({},'tool_calls')]
        calls=[]
        with StreamServer([stream]) as server:
            client=DirectModel('local','fixture',server.url)
            with self.assertRaises(ModelError):self.generate(client,lambda *a:calls.append(a),telemetry=lambda _:None)
        self.assertEqual(calls,[]);self.assertEqual(len(server.requests),1)

    def test_cancel_after_real_reasoning_is_responsive_and_never_dispatches(self):
        cancelled=threading.Event();seen=[];calls=[]
        stream=[event(dict(reasoning='A real provider fragment.')),lambda:time.sleep(.3),event({},'stop'),b'data: [DONE]\n\n']
        def telemetry(row):
            seen.append(row)
            if row['kind']=='provider_reasoning':cancelled.set()
        with StreamServer([stream]) as server:
            client=DirectModel('local','fixture',server.url)
            with self.assertRaises(Cancelled):self.generate(client,lambda *a:calls.append(a),telemetry=telemetry,cancelled=cancelled.is_set)
        self.assertEqual(calls,[]);self.assertEqual(len(server.requests),1)
        self.assertEqual(client.last_receipt['outcome'],'cancelled')

    def test_missing_tokens_remain_unknown_and_callback_failure_is_diagnostic(self):
        result=dict(choices=[dict(finish_reason='stop',message=dict(role='assistant',content='Done.'))])
        seen=[]
        with tempfile.TemporaryDirectory() as directory,StreamServer([result]) as server:
            client=DirectModel('local','fixture',server.url,local_prompt_token_limit=1000,local_token_counter=lambda _:37)
            self.generate(client,telemetry=seen.append,transcript_path=Path(directory)/'conversation.json',conversation_key='fixture-binding')
        context=[x for x in seen if x['kind']=='provider_context'][0]
        self.assertEqual(context['contextUsedTokens'],37);self.assertEqual(context['configuredLimitTokens'],1000)
        self.assertIsNone(context['contextWindowTokens']);self.assertEqual(context['requestIndex'],1)
        self.assertTrue(all(v is None for v in [x for x in seen if x['kind']=='provider_usage'][0]['tokens'].values()))
        with StreamServer([result]) as server:
            client=DirectModel('local','fixture',server.url)
            def broken(_):raise RuntimeError('display-only failure')
            self.assertEqual(self.generate(client,telemetry=broken)['text'],'Done.')
            self.assertGreater(client.last_receipt['telemetryErrors'],0)


if __name__=='__main__':unittest.main()
