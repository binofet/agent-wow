"""Provider telemetry fixtures: no actual model, native client or game calls."""
import copy
import io
from http.server import BaseHTTPRequestHandler,ThreadingHTTPServer
import json
from pathlib import Path
import sys
import threading
import tempfile
import time
import unittest
from unittest import mock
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


class StreamBoundaryTests(unittest.TestCase):
    def run_stream(self, stream, client=None, dispatch=None, **options):
        requests=[]; replies=list(stream) if isinstance(stream,list) else [stream]
        class Response:
            status=200
            def __init__(self,body):self.body=io.BytesIO(body)
            def getheader(self,*_):return 'text/event-stream'
            def readline(self,n):return self.body.readline(n)
        class Connection:
            sock=None
            def __init__(self,*_,**__):pass
            def connect(self):pass
            def request(self,*args,**kw):requests.append(json.loads(kw['body']))
            def getresponse(self):
                reply=replies.pop(0)
                if isinstance(reply,Exception):raise reply
                return Response(reply)
            def close(self):pass
        client=client or DirectModel('local','fixture','http://127.0.0.1:1/v1')
        with mock.patch('direct_model.http.client.HTTPConnection',Connection):
            # The fixture uses the real HTTP worker, queues, parser and generate
            # custody; no socket, provider, model or game connection is opened.
            result=client.generate('fixture',copy.deepcopy(MESSAGES),copy.deepcopy(SCHEMA),
                copy.deepcopy(TOOLS),dispatch or (lambda *_:{}),natural=True,
                telemetry=lambda _:None,**options)
        return result,requests

    def test_valid_stream_framing_is_separate_from_assembled_payload_bound(self):
        def framed(delta,finish=None):
            value=dict(id='chatcmpl-'+'a'*32,object='chat.completion.chunk',created=1796637302,
                model='qwen/qwen4-35b-a3b',system_fingerprint='local-fixture',
                choices=[dict(index=0,delta=delta,finish_reason=finish)])
            return b'data: '+json.dumps(value).encode()+b'\n\n'
        stream=framed(dict(reasoning_content='step'))*4096+framed(dict(content='Observed.'),'stop')+b'data: [DONE]\n\n'
        self.assertGreater(len(stream),1024*1024)
        client=DirectModel('local','fixture','http://127.0.0.1:1/v1')
        result,requests=self.run_stream(stream,client)
        self.assertEqual(result['text'],'Observed.')
        self.assertEqual(len(requests),1)
        self.assertLess(len(('step'*4096).encode()),client.max_response_bytes)
        self.assertEqual(client.last_receipt['providerStream']['wireBytes'],len(stream))
        self.assertLess(client.last_receipt['providerStream']['assembledBytes'],client.max_response_bytes)

    def test_known_parser_reason_is_not_reported_as_transport_failure(self):
        stream=b'data: {"error":{"message":"SYNTHETIC_PRIVATE_PROVIDER_BODY"}}\n\n'
        client=DirectModel('local','fixture','http://127.0.0.1:1/v1');calls=[]
        with self.assertRaises(ModelError) as caught:
            self.run_stream(stream,client,lambda *a:calls.append(a))
        self.assertEqual(caught.exception.reason,'provider_stream_error')
        self.assertEqual(calls,[])
        self.assertEqual(client.last_receipt['httpRequests'],1)
        self.assertEqual(client.last_receipt['httpStatus'],200)
        self.assertNotIn('transportErrorType',client.last_receipt)
        self.assertNotIn('SYNTHETIC_PRIVATE_PROVIDER_BODY',json.dumps(client.last_receipt))

    def test_assembled_bound_includes_all_retained_fields_and_encoding(self):
        cases=[dict(content='x'*260),dict(reasoning_content='x'*260),
            dict(content='\"'*160),dict(content='猫'*100),
            dict(tool_calls=[dict(index=0,id='x'*260,function=dict(name='observe',arguments='{}'))]),
            dict(tool_calls=[dict(index=0,id='t',function=dict(name='x'*260,arguments='{}'))]),
            dict(tool_calls=[dict(index=0,id='t',function=dict(name='observe',arguments='x'*260))])]
        streams=[event(delta)*2+event({},'stop')+b'data: [DONE]\n\n' for delta in cases]
        streams.extend([b'data: '+json.dumps(dict(model='x'*550,choices=[])).encode()+b'\n\n',
            event(dict(content='x'*250))+event(usage=dict(detail='x'*260))])
        for stream in streams:
            with self.subTest(streamBytes=len(stream)):
                client=DirectModel('local','fixture','http://127.0.0.1:1/v1',max_response_bytes=600)
                # Two fragments are each legal events but cannot assemble into
                # a legal retained response. This exercises the body boundary.
                self.assertLessEqual(max(map(len,stream.splitlines())),608)
                calls=[]
                with self.assertRaises(ModelError) as caught:self.run_stream(stream,client,lambda *a:calls.append(a))
                self.assertEqual(caught.exception.reason,'provider_response_bound')
                self.assertEqual(calls,[]);self.assertEqual(client.last_receipt['httpRequests'],1)

    def test_wire_line_and_multiline_event_bounds_remain_finite(self):
        cases=[(b': heartbeat\n\n'*100,128,500,'provider_stream_wire_bound'),
            (b'data: '+b' '*700,128,5000,'provider_stream_line_bound'),
            ((b'data: '+b' '*2+b'1'*80+b'\n')*3+b'\n',128,5000,'provider_stream_event_bound')]
        for stream,limit,wire,reason in cases:
            with self.subTest(reason=reason):
                client=DirectModel('local','fixture','http://127.0.0.1:1/v1',
                    max_response_bytes=limit,max_stream_bytes=wire)
                with self.assertRaises(ModelError) as caught:self.run_stream(stream,client)
                self.assertEqual(caught.exception.reason,reason)
                self.assertEqual(client.last_receipt['httpRequests'],1)

    def test_malformed_or_incomplete_stream_never_dispatches_partial_tools(self):
        cases=[(b'data: {bad}\n\n','provider_stream_invalid_json'),
            (b'data: \xff\n\n','provider_stream_invalid_encoding'),
            (event(dict(tool_calls=[dict(index=0,id='t',function=dict(name='observe',arguments='{}'))]))+
                event({},'tool_calls'),'provider_incomplete_stream')]
        for stream,reason in cases:
            with self.subTest(reason=reason):
                client=DirectModel('local','fixture','http://127.0.0.1:1/v1');calls=[]
                with self.assertRaises(ModelError) as caught:self.run_stream(stream,client,lambda *a:calls.append(a))
                self.assertEqual(caught.exception.reason,reason);self.assertEqual(calls,[])
                self.assertEqual(client.last_receipt['httpRequests'],1)

    def test_failed_later_response_keeps_returned_tools_and_allows_distinct_turn(self):
        tools=event(dict(tool_calls=[dict(index=0,id='original-tool',
            function=dict(name='observe',arguments='{"what":"self"}'))]))+event({},'tool_calls')+b'data: [DONE]\n\n'
        failures=[(ConnectionResetError('SYNTHETIC_PRIVATE_SOCKET_DETAIL'),'provider_transport_unconfirmed'),
            (b'data: {"error":{"message":"SYNTHETIC_PRIVATE_PROVIDER_DETAIL"}}\n\n','provider_stream_error')]
        for failure,reason in failures:
            with self.subTest(reason=reason),tempfile.TemporaryDirectory() as directory:
                path=Path(directory)/'conversation.json';client=DirectModel('local','fixture','http://127.0.0.1:1/v1');calls=[]
                options=dict(transcript_path=path,conversation_key='same-body',request_id='original-failed')
                with self.assertRaises(ModelError) as caught:
                    self.run_stream([tools,failure],client,lambda *a:calls.append(a) or dict(actual='returned'),**options)
                self.assertEqual(caught.exception.reason,reason)
                self.assertEqual(client.last_receipt['httpRequests'],2)
                before=json.loads(path.read_text());self.assertIsNone(before['pending']);self.assertEqual(before['unknown'],{})
                if isinstance(failure,Exception):
                    self.assertNotIn('httpStatus',client.last_receipt)
                    self.assertNotIn('providerStream',client.last_receipt)
                    self.assertEqual(client.last_receipt['transportErrorType'],'ConnectionResetError')
                self.assertNotIn('SYNTHETIC_PRIVATE_',json.dumps(client.last_receipt))
                final=event(dict(content='Fresh observation turn.'),'stop')+b'data: [DONE]\n\n'
                options['request_id']='distinct-new-turn'
                result,requests=self.run_stream(final,client,lambda *a:calls.append(a),**options)
                self.assertEqual(result['text'],'Fresh observation turn.')
                self.assertEqual(len(requests),1);self.assertEqual(len(calls),1)
                after=json.loads(path.read_text())
                self.assertEqual(before['seen']['original-failed'],after['seen']['original-failed'])
                self.assertEqual(after['seen']['distinct-new-turn'],{})
                self.assertEqual(before['unknown'],after['unknown']);self.assertIsNone(after['pending'])


if __name__=='__main__':unittest.main()
