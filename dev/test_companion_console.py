"""Exercise the real loopback HTTP boundary with an isolated inbox adapter."""
import importlib.machinery
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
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
