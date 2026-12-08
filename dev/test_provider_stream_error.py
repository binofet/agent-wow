"""In-band provider stream errors: bounded evidence and same-request overflow recovery.

Real DirectModel HTTP worker, SSE parser and generate custody against a fake
connection; no provider, model, native client or game is contacted.
"""
import copy
import hashlib
import json
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import direct_model
from direct_model import DirectModel, ModelError
from test_direct_model import MESSAGES, SCHEMA
import test_direct_model_telemetry as telemetry
from test_direct_model_telemetry import event

OVERFLOW = b'data: {"error":{"code":500,"message":"Context size has been exceeded."}}\n\n'
TOOLS = [dict(type='function', function=dict(name=name, description=name,
    parameters=dict(type='object', properties=dict(key=dict(type='string')), required=['key'],
                    additionalProperties=False))) for name in ('observe', 'mutate')]


def tool_round(identifier, name, key):
    return (event(dict(tool_calls=[dict(index=0, id=identifier, type='function',
        function=dict(name=name, arguments=json.dumps(dict(key=key))))]))
        + event({}, 'tool_calls') + b'data: [DONE]\n\n')


FINAL = event(dict(content='Planned.'), 'stop') + b'data: [DONE]\n\n'


class ProviderStreamErrorTests(unittest.TestCase):
    def test_overflow_event_keeps_bounded_provider_message_and_dispatches_nothing(self):
        client = DirectModel('local', 'fixture', 'http://127.0.0.1:1/v1'); calls = []
        partial = event(dict(tool_calls=[dict(index=0, id='never', type='function',
            function=dict(name='observe', arguments='{"what":"self"}'))]))
        with self.assertRaises(ModelError) as caught:
            self.run_stream(partial + OVERFLOW, client, lambda *a: calls.append(a))
        self.assertEqual(caught.exception.reason, 'provider_stream_error')
        self.assertEqual(calls, [])
        self.assertEqual(client.last_receipt['toolCalls'], 0)
        self.assertEqual(client.last_receipt['httpStatus'], 200)
        self.assertEqual(client.last_receipt['providerError'],
            dict(code=500, message='Context size has been exceeded.'))
        self.assertEqual(direct_model.retryable_provider_failure('provider_stream_error', client.last_receipt),
            'context_overflow')

    def test_unrecognised_stream_error_text_is_kept_as_digest_only(self):
        client = DirectModel('local', 'fixture', 'http://127.0.0.1:1/v1')
        detail = 'SYNTHETIC_PRIVATE_PROVIDER_DETAIL ' + 'x' * 5000
        stream = b'data: ' + json.dumps(dict(error=dict(type='server_error', message=detail))).encode() + b'\n\n'
        with self.assertRaises(ModelError):
            self.run_stream(stream, client)
        error = client.last_receipt['providerError']
        self.assertNotIn('SYNTHETIC_PRIVATE_', json.dumps(client.last_receipt))
        self.assertEqual(error, dict(type='server_error', messageSHA256=hashlib.sha256(detail.encode()).hexdigest(),
                                     messageBytes=len(detail)))
        self.assertIsNone(direct_model.retryable_provider_failure('provider_stream_error', client.last_receipt))

    def test_capacity_message_is_bounded_and_redacted(self):
        message = 'Context size has been exceeded. token=SYNTHETIC_SECRET ' + 'y' * 4000
        error = direct_model._stream_provider_error(dict(error=dict(message=message)))
        self.assertNotIn('SYNTHETIC_SECRET', json.dumps(error))
        self.assertLessEqual(len(error['message'].encode()), 384)

    def test_stream_overflow_recovers_in_same_request_with_smaller_projection_without_redispatch(self):
        writes, reads = [], []
        def dispatch(name, args):
            if name == 'mutate':
                writes.append(args)
                return dict(ok=True, operationId='physical-write-1', commandWritten=True,
                            outcomeUnknown=False, replayAllowed=False)
            reads.append(args)
            return dict(ok=True, result=dict(raw=args['key'] * 4000))
        stream = [tool_round('r0', 'observe', 'old'), tool_round('r1', 'observe', 'middle'),
                  tool_round('r2', 'observe', 'recent'), tool_round('w', 'mutate', 'once'), OVERFLOW, FINAL]
        client = DirectModel('local', 'fixture', 'http://127.0.0.1:1/v1', local_prompt_budget_bytes=400000)
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'canonical.json'
            result, requests = self.run_stream(stream, client, dispatch, transcript_path=path,
                conversation_key='body:91:owner', request_id='planner-attempt', read_only_tools={'observe'})
            self.assertEqual(result['text'], 'Planned.')
            self.assertEqual(writes, [dict(key='once')])
            self.assertEqual(len(reads), 3)
            self.assertEqual(len(requests), 6)
            recovery = client.last_receipt['contextOverflowRecovery']
            self.assertEqual(recovery['httpStatus'], 200)
            self.assertEqual(recovery['providerError']['message'], 'Context size has been exceeded.')
            self.assertTrue(recovery['retryStarted']); self.assertTrue(recovery['recovered'])
            self.assertLess(len(json.dumps(requests[5])), len(json.dumps(requests[4])))
            self.assertTrue(json.loads(path.read_text())['compactHistoricalReads'])

    def test_non_capacity_stream_error_is_not_retried_in_turn(self):
        client = DirectModel('local', 'fixture', 'http://127.0.0.1:1/v1', local_prompt_budget_bytes=400000)
        stream = b'data: {"error":{"message":"Invalid tool schema"}}\n\n'
        with tempfile.TemporaryDirectory() as folder, self.assertRaises(ModelError) as caught:
            self.run_stream([stream], client, transcript_path=Path(folder) / 'c.json',
                conversation_key='k', request_id='r', read_only_tools={'observe'})
        self.assertEqual(caught.exception.reason, 'provider_stream_error')
        self.assertNotIn('contextOverflowRecovery', client.last_receipt)

    def run_stream(self, stream, client=None, dispatch=None, **options):
        # Same real fixture, with this file's observe/mutate tool pair.
        saved = telemetry.TOOLS
        telemetry.TOOLS = copy.deepcopy(TOOLS)
        try: return telemetry.StreamBoundaryTests.run_stream(self, stream, client, dispatch, **options)
        finally: telemetry.TOOLS = saved


class RetryableClassificationTests(unittest.TestCase):
    def test_only_provider_capacity_refusals_classify(self):
        classify = direct_model.retryable_provider_failure
        overflow = dict(providerError=dict(message='Context size has been exceeded.'))
        self.assertEqual(classify('provider_stream_error', overflow), 'context_overflow')
        self.assertEqual(classify('provider_http_error', dict(httpStatus=400, **overflow)), 'context_overflow')
        self.assertEqual(classify('local_context_overflow_no_safe_reduction', overflow), 'context_overflow')
        self.assertEqual(classify('provider_http_error', dict(httpStatus=503, providerError={})), 'provider_unavailable')
        self.assertEqual(classify('provider_stream_error', dict(providerError=dict(message='Server busy, no free slots'))),
                         'provider_contention')
        for reason, api in [('provider_http_error', dict(httpStatus=500, providerError=dict(message='fixture failure'))),
                            ('provider_transport_unconfirmed', overflow), ('timeout', overflow),
                            ('provider_stream_error', dict(providerError=dict(messageSHA256='0' * 64))),
                            ('provider_stream_error', None)]:
            with self.subTest(reason=reason, api=api): self.assertIsNone(classify(reason, api))


if __name__ == '__main__':
    unittest.main()
