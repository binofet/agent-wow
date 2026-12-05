"""Actual public Lua evaluator and mock HTTP; no live actor or game operation."""
import copy
import hashlib
import importlib.machinery
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import types
import unittest
from unittest import mock

from profession_policy import bundle_source

loader = importlib.machinery.SourceFileLoader("secondary_professions_test", str(Path(__file__).with_name("secondary-professions")))
spec = importlib.util.spec_from_loader(loader.name, loader)
m = importlib.util.module_from_spec(spec)
loader.exec_module(m)
URL = "http://127.0.0.1:8192/rpc"
ROOT = Path(__file__).resolve().parent.parent
BINARY = Path(os.environ.get("BUDDY_LUAPOLICY_BINARY",
    os.environ.get("BUDDY_LUAPOLICY_TEST_BINARY", ROOT / "data/bin/luapolicy")))


def accepted_source():
    # An actor publication fixture, not a fallback used by the consumer.
    gathering = (ROOT / "behaviors/gathering.lua").read_text()
    return bundle_source(ROOT / "behaviors") + ("local gathering=(function()\n" + gathering + "\nend)()\n"
            "return {decide=function() return {} end, "
            "profession_practice_choice=gathering.practice_choice}\n")


def initial_state():
    return {"sessionId": "body1", "selfGuid": "7", "revision": "5", "skillsKnown": True,
            "skillsRevision": "8", "skills": [{"skillId": skill, "rank": 1, "maximum": 75} for skill in (129, 185, 356, 393, 182, 333)],
            "spellsKnown": True, "backpackKnown": True, "backpackRevision": "11",
            "inventoryKnown": True, "inventoryRevision": "23", "recipes": [
                {"skillId": skill, "spellId": spell, "known": True, "ready": True, "requirementsVerified": True}
                for spell, skill in ((3275, 129), (2538, 185), (2540, 185), (7620, 356),
                                    (8613, 393), (2366, 182), (13262, 333))]}


class Clock:
    def __init__(self):
        self.value, self.sleeps = 100.0, []

    def now(self):
        return self.value

    def sleep(self, delay):
        self.sleeps.append(delay)
        self.value += delay


class MockHTTP:
    def __init__(self):
        self.state, self.calls, self.timeouts, self.read_bounds = initial_state(), [], [], []
        self.on_state, self.on_attempt, self.on_cancel, self.raw_reply = None, None, None, None
        self.source, self.generation, self.faulted = accepted_source(), "1", False
        self.on_source, self.on_attach = None, None
        self.source_fields, self.attach_fields = {}, {}
        self.on_response = None

    @property
    def source_revision(self):
        return hashlib.sha256(self.source.encode()).hexdigest()

    def publish(self, source):
        self.source, self.generation = source, str(int(self.generation) + 1)

    def operation(self, request, status="COMPLETED"):
        baseline = m.number(request.get("expectedInventoryRevision", self.state["inventoryRevision"]))
        return {"operationId": "op-" + request["requestId"], "requestId": request["requestId"],
                "skillId": request["skillId"], "spellId": request["spellId"], "status": status,
                "ownGoObserved": True, "outputInventoryObserved": True, "reagentsConsumedObserved": True,
                "beforeRank": 1, "afterRank": 1, "skillIncreased": False, "leaseReleased": status in m.TERMINAL,
                "baselineInventoryRevision": str(baseline),
                "observedInventoryRevision": str(baseline + 1 if status == "COMPLETED" else 0),
                "baselineBackpackRevision": self.state["backpackRevision"],
                "observedBackpackRevision": self.state["backpackRevision"]}

    def open(self, request, timeout):
        payload = json.loads(request.data)
        self.calls.append(copy.deepcopy(payload)); self.timeouts.append(timeout)
        method, params = payload["method"], payload["params"]
        if self.raw_reply is not None:
            raw = self.raw_reply(payload)
        else:
            result = self.state
            if method == "buddy-professions.state":
                if self.on_state:
                    self.on_state(self)
            elif method == "buddy-professions.attempt":
                self.state["operation"] = self.operation(params)
                self.state["inventoryRevision"] = self.state["operation"]["observedInventoryRevision"]
                self.state["revision"] = str(m.number(self.state["revision"]) + 1)
                self.state["active"] = False
                if self.on_attempt:
                    self.on_attempt(self)
            elif method == "buddy-professions.cancel":
                if self.on_cancel:
                    self.on_cancel(self)
                else:
                    self.state["operation"]["status"] = "CANCELLED"
                    self.state["operation"]["leaseReleased"] = True
                    self.state["active"] = False
            elif method == "session.policy_source":
                if params != dict(sessionId="body1", characterGuid="7"):
                    raise AssertionError("accepted source read must bind this exact actor")
                if self.on_source:
                    self.on_source(self)
                result = dict(sessionId="body1", characterGuid="7", source=self.source,
                    revision=self.source_revision, generation=self.generation,
                    sourceLimitBytes=8 * 1024 * 1024)
                result.update(copy.deepcopy(self.source_fields))
            elif method == "session.attach":
                if params != dict(sessionId="body1", characterGuid="7"):
                    raise AssertionError("attachment read must bind this exact actor")
                if self.on_attach:
                    self.on_attach(self)
                result = dict(sessionId="body1", characterGuid="7", policy=dict(
                    revision=self.source_revision, generation=self.generation, faulted=self.faulted))
                result.update(copy.deepcopy(self.attach_fields))
            else:
                raise AssertionError(method)
            raw = json.dumps({"jsonrpc": "2.0", "id": payload["id"], "result": result}).encode()
        if self.on_response:
            raw = self.on_response(payload, raw)
        owner = self

        class Response:
            def __enter__(self):
                return self

            def __exit__(self, *args):
                pass

            def read(self, bound):
                owner.read_bounds.append(bound)
                return raw[:bound]

        return Response()

    def methods(self):
        return [request["method"] for request in self.calls]

    def profession_methods(self):
        return [method for method in self.methods() if method.startswith("buddy-professions.")]


@unittest.skipUnless(BINARY.is_file(), "provide the existing public luapolicy evaluator")
class SecondaryProfessionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.path = Path(temporary.name) / "receipts" / "practice.json"
        self.clock, self.http = Clock(), MockHTTP()

    def rpc(self, seconds=30):
        return m.RPC(URL, self.clock.now() + seconds, now=self.clock.now, opener=self.http)

    def practice(self, maximum=1, seconds=30, skills=(129, 185, 356)):
        with m.Journal(self.path, URL, 7) as journal:
            return m.Worker(self.rpc(seconds), 7, journal, skills, sleep=self.clock.sleep).practice(maximum)

    def stop(self, operation_id=None, seconds=30):
        with m.Journal(self.path, URL, 7) as journal:
            return m.Worker(self.rpc(seconds), 7, journal, sleep=self.clock.sleep).stop(operation_id)

    def pending(self, http):
        http.state["operation"]["status"], http.state["active"] = "WAITING_CAST", True
        http.state["operation"]["leaseReleased"] = False

    def test_cli_requires_explicit_endpoint_character_and_stop_identity(self):
        for args in (["status"], ["status", "--rpc-url", URL], ["status", "--character-guid", "7"]):
            with self.subTest(args=args), mock.patch("sys.stderr"):
                with self.assertRaises(SystemExit):
                    m.main(args)
        with self.assertRaisesRegex(m.Error, "stop_requires_explicit"):
            m.main(["stop", "--rpc-url", URL, "--character-guid", "7"])
        for value in ("0", "4", "-1"):
            with self.assertRaisesRegex(m.Error, "bound_invalid"):
                m.main(["practice", "--rpc-url", URL, "--character-guid", "7", "--max-casts", value])
        for seconds in ("nan", "inf", "0", "90.1"):
            with self.assertRaisesRegex(m.Error, "bound_invalid"):
                m.main(["practice", "--rpc-url", URL, "--character-guid", "7", "--seconds", seconds])

    def test_pinned_loopback_url_and_fixed_method_allowlist(self):
        for url in ("http://localhost:8192/rpc", "http://127.0.0.2:8192/rpc", "https://127.0.0.1:8192/rpc",
                    "http://127.0.0.1/rpc", "http://127.0.0.1:8192/rpc/", "http://127.0.0.1:8192/rpc?x=1",
                    "http://user@127.0.0.1:8192/rpc", "http://127.0.0.1:8192/rpc#x", "http://[::1]:8192/rpc"):
            with self.subTest(url=url), self.assertRaises(m.Error):
                m.rpc_url(url)
        with self.assertRaisesRegex(m.Error, "method_not_allowed"):
            self.rpc().call("buddy-training.buy", {})
        self.assertEqual(self.http.calls, [])

    def test_transport_has_no_proxy_cookie_or_redirect_authority(self):
        with mock.patch.object(m.urllib.request, "build_opener", return_value=self.http) as build:
            rpc = m.RPC(URL, self.clock.now() + 1, now=self.clock.now)
            rpc.call("buddy-professions.state", {})
        handlers = build.call_args.args
        self.assertIsInstance(handlers[0], m.urllib.request.ProxyHandler)
        self.assertEqual(handlers[0].proxies, {})
        self.assertIsInstance(handlers[1], m.NoRedirect)
        with self.assertRaisesRegex(m.Error, "redirect_refused"):
            handlers[1].redirect_request(None, None, 302, "", {}, "http://other/rpc")
        self.assertLessEqual(self.http.timeouts[0], 1)
        self.assertEqual(self.http.read_bounds, [m.MAX_RESPONSE + 1])

    def test_response_shape_id_size_and_json_ambiguity_fail_closed(self):
        for reply in (b'[]', b'{', b'NaN', b'{"jsonrpc":"2.0","id":true,"result":{}}',
                      b'{"jsonrpc":"2.0","id":2,"result":{}}', b'{"jsonrpc":"2.0","id":1,"result":{},"error":{}}',
                      b'{"jsonrpc":"2.0","id":1,"id":1,"result":{}}', b'x' * (m.MAX_RESPONSE + 1)):
            with self.subTest(reply=reply[:80]):
                self.http.raw_reply = lambda request, reply=reply: reply
                with self.assertRaises(m.Error):
                    self.rpc().call("buddy-professions.state", {})

    def test_exact_fresh_attempt_binding_uuid_and_private_receipt(self):
        result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        self.assertEqual(self.http.profession_methods(), ["buddy-professions.state", "buddy-professions.state", "buddy-professions.attempt"])
        request = next(row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt")
        self.assertEqual(request, {"sessionId": "body1", "requestId": request["requestId"], "expectedRevision": "5",
                                  "skillId": 129, "spellId": 3275, "expectedSkillsRevision": "8", "expectedBackpackRevision": "11",
                                  "expectedInventoryRevision": "23"})
        self.assertEqual(str(m.uuid.UUID(request["requestId"])), request["requestId"])
        self.assertEqual(self.path.stat().st_mode & 0o777, 0o600)
        receipt = json.loads(self.path.read_text())["attempts"][0]
        self.assertEqual(receipt["request"], request)
        self.assertEqual(receipt["operation"]["status"], "COMPLETED")
        self.assertFalse(receipt["operation"]["skillIncreased"])

    def test_three_cast_limit_uses_unique_ids_and_current_selected_skill(self):
        result = self.practice(maximum=3, skills=(185,))
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempts = [row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt"]
        self.assertEqual(len(attempts), 3)
        self.assertEqual(len({row["requestId"] for row in attempts}), 3)
        self.assertTrue(all(row["skillId"] == 185 for row in attempts))

    def test_balancing_and_ties_come_from_the_same_accepted_lua(self):
        self.http.state["skills"].reverse()
        self.http.state["recipes"].reverse()
        result = self.practice(maximum=3, skills=(356, 185, 129))
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempts = [row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt"]
        self.assertEqual([(row["skillId"], row["spellId"]) for row in attempts],
                         [(129, 3275), (185, 2538), (356, 7620)])
        self.assertIn("session.policy_source", self.http.methods())
        self.assertIn("session.attach", self.http.methods())

    def test_same_body_accepted_lua_edit_changes_the_exact_selected_recipe(self):
        original, revision = self.http.source, self.http.source_revision
        self.assertEqual(self.practice()["phase"], "bounded_practice_finished")
        tuned = original
        for spell in (3275, 2538, 2540):
            prefix = f'["{spell}"] = {{mode = "craft", practice = '
            self.assertIn(prefix + "true", tuned)
            tuned = tuned.replace(prefix + "true", prefix + "false", 1)
        self.assertNotEqual(tuned, original)
        self.http.publish(tuned)
        with mock.patch.object(m.Path, "read_text", side_effect=AssertionError("FILE chooser fallback is forbidden")):
            result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempts = [row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt"]
        self.assertEqual([(row["sessionId"], row["skillId"], row["spellId"]) for row in attempts],
                         [("body1", 129, 3275), ("body1", 356, 7620)])
        self.assertNotEqual(self.http.source_revision, revision)
        self.assertEqual(self.http.generation, "2")
        rows = json.loads(self.path.read_text())["attempts"]
        self.assertEqual([row["phase"] for row in rows], ["terminal", "terminal"])

    def test_pure_choice_rejects_malformed_facts_and_validates_without_reranking(self):
        policy = m.AcceptedPracticePolicy(self.rpc(), "body1", 7)
        facts = dict(sessionId="body1", selfGuid="7", professionState=initial_state(),
                     requestedSkills=[129, 185, 356], attempts=[], mode="choose")
        changes = (
            lambda value: value["professionState"].update(recipes="unknown"),
            lambda value: value["professionState"]["recipes"].__setitem__(1,
                copy.deepcopy(value["professionState"]["recipes"][0])),
            lambda value: value.update(requestedSkills=[129, 129]),
            lambda value: value.update(requestedSkills=["129"]),
            lambda value: value["professionState"].update(inventoryKnown=1),
        )
        for change in changes:
            with self.subTest(change=change):
                malformed = copy.deepcopy(facts)
                change(malformed)
                self.assertEqual(policy.evaluate(malformed),
                    dict(status="blocked", reason="invalid_practice_facts"))
        facts["attempts"] = [dict(skillId=129, spellId=3275)]
        self.assertEqual(policy.evaluate(facts), dict(status="selected", skillId=185, spellId=2538))
        facts.update(mode="validate", selected=dict(skillId=129, spellId=3275))
        self.assertEqual(policy.evaluate(facts), dict(status="ready", skillId=129, spellId=3275))
        facts["professionState"]["recipes"][0]["ready"] = False
        self.assertEqual(policy.evaluate(facts),
            dict(status="blocked", reason="no_currently_ready_known_recipe"))

    def test_additional_unconfigured_native_recipe_preserves_ready_practice(self):
        self.http.state["recipes"].append(
            dict(skillId=186, spellId=44444, known=True, ready=True, requirementsVerified=True))
        result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempts = [row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt"]
        self.assertEqual([(row["skillId"], row["spellId"]) for row in attempts], [(129, 3275)])

    def test_edited_policy_cannot_dispatch_an_unready_native_recipe(self):
        self.http.state["recipes"][0]["ready"] = False
        self.http.publish("""
return {profession_practice_choice=function()
    return {status="selected",skillId=129,spellId=3275}
end}
""")
        result = self.practice()
        self.assertEqual(result["phase"], "blocked")
        self.assertEqual(result["reason"], "accepted_profession_choice_not_current_recipe")
        self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_full_maintained_encounter_bundle_exports_the_same_practice_choice(self):
        self.http.source = subprocess.check_output(
            [sys.executable, "-B", str(ROOT / "dev/encounter-bundle")], text=True)
        self.assertGreater(len(self.http.source.encode()), m.MAX_RESPONSE)
        result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempt = next(row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt")
        self.assertEqual((attempt["skillId"], attempt["spellId"]), (129, 3275))
        self.assertIn(m.MAX_SOURCE_RESPONSE + 1, self.http.read_bounds)
        self.assertIn(m.MAX_RESPONSE + 1, self.http.read_bounds)

    @staticmethod
    def reflected_catalog():
        # Real CatalogMessage/CatalogField shape, entirely synthetic identities.
        return {f"fixture.Message{index}": dict(protobufName=f"fixture.Message{index}", syntax="proto3",
            fields=[dict(name=f"value{field}", number=field+1, kind="string", type="string",
                repeated=False, map=False, optional=True, required=False) for field in range(10)])
            for index in range(512)}

    def test_full_reflected_attachment_uses_its_own_bound_and_allows_one_attempt(self):
        self.http.attach_fields = dict(messages=self.reflected_catalog())
        encoded = json.dumps(self.http.attach_fields).encode()
        self.assertGreater(len(encoded), m.MAX_RESPONSE)
        self.assertLess(len(encoded), m.MAX_ATTACH_RESPONSE)
        result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)
        for call, bound in zip(self.http.calls, self.http.read_bounds, strict=True):
            expected = {"session.attach": m.MAX_ATTACH_RESPONSE,
                "session.policy_source": m.MAX_SOURCE_RESPONSE}.get(call["method"], m.MAX_RESPONSE)
            self.assertEqual(bound, expected+1)

    def test_attachment_response_retains_a_finite_method_specific_limit(self):
        self.http.attach_fields = dict(messages=self.reflected_catalog())
        with mock.patch.object(m, "MAX_ATTACH_RESPONSE", m.MAX_RESPONSE):
            with self.assertRaisesRegex(m.Error, "rpc_response_too_large"):
                self.rpc().call("session.attach", dict(sessionId="body1", characterGuid="7"))
        self.assertEqual(self.http.read_bounds, [m.MAX_RESPONSE+1])
        self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_large_final_attachment_faults_preserve_the_no_write_reservation(self):
        for fault in ("oversize", "truncated", "session", "character", "revision", "generation", "faulted"):
            with self.subTest(fault=fault), tempfile.TemporaryDirectory() as directory:
                self.path, self.http, self.clock = Path(directory)/"receipt.json", MockHTTP(), Clock()
                self.http.attach_fields = dict(messages=self.reflected_catalog())
                final = []
                def change_final_attachment(http):
                    if not self.path.exists() or not json.loads(self.path.read_text())["attempts"][-1].get("request"):
                        return
                    final.append(http.calls[-1]["id"])
                    if fault == "oversize":
                        http.attach_fields["messages"]["fixture.Oversize"] = dict(protobufName="fixture.Oversize",
                            syntax="proto3", fields=[dict(name="value", number=1, kind="string", type="string",
                                repeated=False, map=False, optional=True, required=False,
                                hasDefault=True, default="x"*m.MAX_ATTACH_RESPONSE)])
                    elif fault == "session": http.attach_fields["sessionId"] = "replaced-body"
                    elif fault == "character": http.attach_fields["characterGuid"] = "8"
                    elif fault in ("revision", "generation", "faulted"):
                        policy = dict(revision=http.source_revision, generation=http.generation, faulted=False)
                        policy[fault] = {"revision": "0"*64, "generation": str(int(http.generation)+1), "faulted": True}[fault]
                        http.attach_fields["policy"] = policy
                self.http.on_attach = change_final_attachment
                self.http.on_response = lambda request, raw: raw[:-1] if final and fault == "truncated" and request["method"] == "session.attach" else raw
                result = self.practice(maximum=3)
                self.assertEqual(len(final), 1)
                self.assertEqual(result["phase"], "blocked")
                self.assertEqual(result["reason"], "accepted_profession_policy_changed_or_unhealthy")
                self.assertNotIn("buddy-professions.attempt", self.http.methods())
                self.assertEqual(self.http.methods()[-1], "session.attach")
                rows = json.loads(self.path.read_text())["attempts"]
                self.assertEqual(len(rows), 1)
                self.assertEqual(rows[0]["phase"], "preflight_blocked")
                self.assertNotIn("operationId", rows[0])
                self.assertFalse(any(row["method"] == "buddy-professions.cancel" for row in self.http.calls))

    def test_source_response_has_its_own_finite_bound_without_widening_native_reads(self):
        with mock.patch.object(m, "MAX_SOURCE_RESPONSE", 128):
            result = self.practice()
        self.assertEqual(result["phase"], "blocked")
        self.assertNotIn("buddy-professions.attempt", self.http.methods())
        self.assertEqual(self.http.read_bounds, [m.MAX_RESPONSE + 1, 129])

    def test_foreign_or_invalid_publication_fails_closed_before_reservation(self):
        for fields in ({"sessionId": "body2"}, {"characterGuid": "8"},
                       {"revision": "0" * 64}, {"generation": "0"},
                       {"sourceLimitBytes": 1}):
            with self.subTest(fields=fields), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                self.http.source_fields = fields
                result = self.practice()
                self.assertEqual(result["phase"], "blocked")
                self.assertNotIn("buddy-professions.attempt", self.http.methods())
                self.assertFalse(self.path.exists())

    def test_missing_export_and_faulted_attachment_never_fall_back_or_attempt(self):
        for kind in ("missing_export", "faulted"):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                if kind == "missing_export":
                    self.http.source = "return {decide=function() return {} end}"
                else:
                    self.http.faulted = True
                with mock.patch.object(m.Path, "read_text", side_effect=AssertionError("FILE chooser fallback is forbidden")):
                    result = self.practice()
                self.assertEqual(result["phase"], "blocked")
                self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_source_change_during_last_durable_preflight_prevents_attempt(self):
        original = m.Journal.save
        changed = []

        def save_and_edit(journal):
            original(journal)
            if not changed and any(row.get("request") for row in journal.data["attempts"]):
                changed.append(True)
                self.http.publish(self.http.source + "\n-- accepted owner edit after reservation\n")

        with mock.patch.object(m.Journal, "save", save_and_edit):
            result = self.practice()
        self.assertEqual(changed, [True])
        self.assertEqual(result["phase"], "blocked")
        self.assertNotIn("buddy-professions.attempt", self.http.methods())
        row = json.loads(self.path.read_text())["attempts"][0]
        self.assertEqual(row["phase"], "preflight_blocked")

    def test_local_refusal_after_final_attach_is_known_no_send_until_next_invocation(self):
        for refusal in ("call_cap", "deadline"):
            with self.subTest(refusal=refusal), tempfile.TemporaryDirectory() as directory:
                self.path, self.http, self.clock = Path(directory) / "receipt.json", MockHTTP(), Clock()
                final_attach, deadline_armed, deadline_advanced = [], [], []

                def now():
                    current = self.clock.value
                    # The final attach's post-read deadline check still sees
                    # the just-observed time; the next RPC preparation does not.
                    if deadline_armed and not deadline_advanced:
                        deadline_advanced.append(True)
                        self.clock.value = 130.0
                    return current

                self.clock.now = now

                def refuse_after_final_attach(http):
                    if not self.path.exists():
                        return
                    rows = json.loads(self.path.read_text())["attempts"]
                    if not rows[-1].get("request"):
                        return
                    final_attach.append(http.calls[-1]["id"])
                    if refusal == "call_cap":
                        # This successful attachment is the last allowed read.
                        m.MAX_CALLS = http.calls[-1]["id"]
                    else:
                        deadline_armed.append(True)

                self.http.on_attach = refuse_after_final_attach
                with mock.patch.object(m, "MAX_CALLS", 128):
                    result = self.practice(maximum=3)
                self.assertEqual(len(final_attach), 1)
                self.assertEqual(self.http.methods()[-1], "session.attach")
                self.assertEqual(result["phase"], "blocked")
                self.assertEqual(result["reason"], "rpc_call_limit_reached" if refusal == "call_cap" else "rpc_deadline_expired")
                self.assertNotIn("buddy-professions.attempt", self.http.methods())
                first = json.loads(self.path.read_text())["attempts"]
                self.assertEqual(len(first), 1)
                self.assertEqual(first[0]["phase"], "preflight_blocked")
                self.assertNotIn("operationId", first[0])

                # No inline retry: only a later normal invocation may make a
                # fresh request after reconciling that durable no-send receipt.
                self.http.on_attach = None
                self.assertEqual(self.practice()["phase"], "bounded_practice_finished")
                rows = json.loads(self.path.read_text())["attempts"]
                self.assertEqual([row["phase"] for row in rows], ["preflight_blocked", "terminal"])
                self.assertNotEqual(rows[0]["requestId"], rows[1]["requestId"])
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)

    def test_prior_unknown_reconciliation_does_not_require_a_new_choice_export(self):
        def ambiguous(http):
            self.pending(http)
            raise OSError("ambiguous transport")

        self.http.on_attempt = ambiguous
        self.assertEqual(self.practice()["phase"], "outcome_unconfirmed")
        self.http.on_attempt = None
        self.http.state["active"] = False
        self.http.state["operation"]["status"] = "COMPLETED"
        self.http.source = "return {decide=function() return {} end}"
        before = self.http.methods().count("session.policy_source")
        result = self.practice(maximum=3)
        self.assertEqual(result["phase"], "prior_attempt_reconciled_no_new_cast")
        self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)
        self.assertEqual(self.http.methods().count("session.policy_source"), before)

    def test_carried_bag_only_revisions_authorize_fresh_requests_and_receipts(self):
        def bag_only_change(http):
            if http.methods().count("buddy-professions.state") == 2:
                http.state["inventoryRevision"] = "24"
        self.http.on_state = bag_only_change
        result = self.practice(maximum=2)
        self.assertEqual(result["phase"], "bounded_practice_finished")
        attempts = [row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt"]
        self.assertEqual([r["expectedInventoryRevision"] for r in attempts], ["24", "25"])
        self.assertEqual([r["expectedBackpackRevision"] for r in attempts], ["11", "11"])
        receipts = json.loads(self.path.read_text())["attempts"]
        self.assertEqual([r["operation"]["baselineInventoryRevision"] for r in receipts], [24, 25])
        self.assertEqual([r["operation"]["observedInventoryRevision"] for r in receipts], [25, 26])

    def test_inventory_regression_or_unknown_frame_blocks_despite_legacy_backpack(self):
        for change in (lambda state: state.update(inventoryRevision="22"),
                       lambda state: state.update(inventoryKnown=False)):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                reads = [0]
                def mutate(http):
                    reads[0] += 1
                    if reads[0] == 2:
                        change(http.state)
                self.http.on_state = mutate
                result = self.practice()
                self.assertIn(result["phase"], ("outcome_unconfirmed", "blocked"))
                self.assertNotIn("buddy-professions.attempt", self.http.methods())
                self.assertEqual(self.http.state["backpackRevision"], "11")
                self.assertTrue(self.http.state["backpackKnown"])

    def test_authoritative_inventory_does_not_depend_on_legacy_backpack_knownness(self):
        self.http.state.update(backpackKnown=False, backpackRevision="0")
        result = self.practice()
        self.assertEqual(result["phase"], "bounded_practice_finished")
        request = next(row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt")
        self.assertEqual((request["expectedInventoryRevision"], request["expectedBackpackRevision"]), ("23", "0"))

    def test_carried_inventory_state_fields_are_explicit_and_strict(self):
        for change in (lambda state: state.pop("inventoryKnown"), lambda state: state.pop("inventoryRevision"),
                       lambda state: state.update(inventoryKnown=1), lambda state: state.update(inventoryRevision=True),
                       lambda state: state.update(inventoryRevision="0")):
            with self.subTest(change=change):
                state = initial_state(); change(state)
                with self.assertRaises(m.Error):
                    m.checked_state(state, 7)

    def test_wrong_or_stale_inventory_receipt_never_completes_or_repeats(self):
        for change in ({"baselineInventoryRevision": "11"}, {"observedInventoryRevision": "23"},
                       {"observedInventoryRevision": "25"}):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                self.http.on_attempt = lambda http, change=change: http.state["operation"].update(change)
                result = self.practice(maximum=3)
                self.assertEqual(result["phase"], "stopped_after_attempt")
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)
                self.practice(maximum=3)
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)

    def test_gathering_recipes_are_readable_but_never_selected_for_practice(self):
        state = m.checked_state(initial_state(), 7)
        self.assertEqual(len(state["recipes"]), 7)
        self.assertEqual(next(r for r in state["recipes"] if r["spellId"] == 8613)["skillId"], 393)
        for spell, skill in ((8613, 393), (2366, 182), (13262, 333)):
            self.assertEqual(next(r for r in state["recipes"] if r["spellId"] == spell)["skillId"], skill)
            for recipe in self.http.state["recipes"]:
                recipe["ready"] = recipe["spellId"] == spell
            self.assertEqual(self.practice(maximum=3, skills=(129, 185, 356, 393, 182, 333))["phase"], "blocked")
            self.assertEqual(self.practice(maximum=3, skills=(skill,))["phase"], "blocked")
            self.assertNotIn("buddy-professions.attempt", self.http.methods())
            with mock.patch("sys.stderr"), self.assertRaises(SystemExit):
                m.main(["practice", "--rpc-url", URL, "--character-guid", "7", "--skill", str(skill)])

    def test_empty_fishing_completes_without_inventory_delta_only_with_exact_actual_proof(self):
        def empty_window(http):
            http.state["inventoryRevision"] = "23"
            http.state["operation"].update(reason="own_fishing_window_empty_no_catch_items",
                observedInventoryRevision="0", outputInventoryObserved=False, ownBobberObserved=True,
                splashObserved=True, channelStartObserved=True, channelStopObserved=True,
                lootWindowObserved=True, lootReleaseObserved=True, bobberGuid=str(0xf110008b07000001))
        self.http.on_attempt = empty_window
        self.assertEqual(self.practice(skills=(356,))["phase"], "bounded_practice_finished")
        row = json.loads(self.path.read_text())["attempts"][0]
        self.assertEqual((row["operation"]["baselineInventoryRevision"], row["operation"]["observedInventoryRevision"]), (23, 0))
        changes = [{field: False} for field in ("ownGoObserved", "ownBobberObserved", "splashObserved",
            "channelStartObserved", "channelStopObserved", "lootWindowObserved", "lootReleaseObserved")]
        changes += [{"reason": "completed"}, {"bobberGuid": "0"}, {"ownLootedItemsObserved": 1},
                    {"lootSlotsRemoved": 1}, {"outputInventoryObserved": True}, {"observedInventoryRevision": "22"}]
        for change in changes:
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                def incomplete(http, change=change):
                    empty_window(http)
                    http.state["operation"].update(change)
                self.http.on_attempt = incomplete
                self.assertEqual(self.practice(maximum=3, skills=(356,))["phase"], "stopped_after_attempt")
                self.practice(maximum=3, skills=(356,))
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)

    def test_actual_material_focus_and_learning_blockers_are_retained(self):
        for recipe in self.http.state["recipes"]:
            recipe.update(ready=False, reason="own_material_missing" if recipe["skillId"] == 129 else "observed_focus_missing")
        result = self.practice()
        self.assertEqual(result["phase"], "blocked")
        self.assertEqual({row["reason"] for row in result["blockers"]}, {"own_material_missing", "observed_focus_missing"})
        self.assertNotIn("buddy-professions.attempt", self.http.methods())
        self.assertFalse(self.path.exists())

    def test_bad_identity_session_revision_or_recipe_change_forbids_write(self):
        for change in (lambda state: state.update(selfGuid="8"), lambda state: state.update(sessionId="body2"),
                       lambda state: state.update(revision="4"), lambda state: state["recipes"][0].update(ready=False)):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                reads = [0]

                def mutate(http):
                    reads[0] += 1
                    if reads[0] == 2:
                        change(http.state)

                self.http.on_state = mutate
                result = self.practice()
                self.assertIn(result["phase"], ("outcome_unconfirmed", "blocked"))
                self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_save_failure_prevents_attempt(self):
        with mock.patch.object(m.Journal, "save", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                self.practice()
        self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_reservation_directory_barrier_precedes_every_attempt_and_cancel(self):
        events = []
        original_replace, original_fsync = m.os.replace, m.os.fsync

        def replace(*args):
            events.append("replace")
            return original_replace(*args)

        def fsync(descriptor):
            events.append("directory_sync" if m.stat.S_ISDIR(os.fstat(descriptor).st_mode) else "file_sync")
            return original_fsync(descriptor)

        def verify_barrier(http):
            self.assertEqual(events[-2:], ["replace", "directory_sync"])
            self.pending(http)
            events.append("attempt")

        def verify_cancel_barrier(http):
            self.assertEqual(events[-2:], ["replace", "directory_sync"])
            events.append("cancel")
            http.state["operation"]["status"], http.state["active"] = "CANCELLED", False

        self.http.on_attempt, self.http.on_cancel = verify_barrier, verify_cancel_barrier
        with mock.patch.object(m.os, "replace", side_effect=replace), mock.patch.object(m.os, "fsync", side_effect=fsync):
            self.practice(seconds=3)
        self.assertEqual(events.count("attempt"), 1)
        self.assertEqual(events.count("cancel"), 1)

    def test_failed_directory_barrier_forbids_mutation(self):
        self.path.parent.mkdir(mode=0o700)
        original_fsync = m.os.fsync

        def fail_directory(descriptor):
            if m.stat.S_ISDIR(os.fstat(descriptor).st_mode):
                raise OSError("directory barrier failed")
            return original_fsync(descriptor)

        with mock.patch.object(m.os, "fsync", side_effect=fail_directory):
            with self.assertRaisesRegex(OSError, "directory barrier failed"):
                self.practice()
        self.assertNotIn("buddy-professions.attempt", self.http.methods())

    def test_uncertain_attempt_is_not_replayed_on_next_invocation(self):
        def ambiguous(http):
            self.pending(http)
            raise OSError("ambiguous transport")

        self.http.on_attempt = ambiguous
        self.assertEqual(self.practice()["phase"], "outcome_unconfirmed")
        self.http.on_attempt = None
        self.http.state["active"] = False
        self.http.state["operation"]["status"] = "COMPLETED"
        result = self.practice(maximum=3)
        self.assertEqual(result["phase"], "prior_attempt_reconciled_no_new_cast")
        self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)

    def test_duplicate_outcome_stops_without_third_fresh_id(self):
        prior = [None]

        def repeated(http):
            if prior[0] is None:
                prior[0] = copy.deepcopy(http.state["operation"])
            else:
                http.state["operation"] = copy.deepcopy(prior[0])

        self.http.on_attempt = repeated
        result = self.practice(maximum=3)
        self.assertEqual(result["phase"], "stopped_after_attempt")
        self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 2)
        self.assertNotIn("buddy-professions.cancel", self.http.methods())

    def test_same_request_with_other_catalog_recipe_cannot_complete_or_be_cancelled(self):
        for status in ("COMPLETED", "WAITING_CAST"):
            with self.subTest(status=status), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()

                def wrong_recipe(http):
                    http.state["operation"].update(skillId=185, spellId=2538, status=status)
                    http.state["active"] = status == "WAITING_CAST"

                self.http.on_attempt = wrong_recipe
                result = self.practice(maximum=3)
                self.assertEqual(result["phase"], "stopped_after_attempt")
                self.assertEqual(result["reason"], "owned_operation_identity_unconfirmed")
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)
                self.assertNotIn("buddy-professions.cancel", self.http.methods())

    def test_unconfirmed_terminal_or_cleanup_never_continues_cycle(self):
        for change in (lambda operation: operation.update(status="OUTCOME_UNCONFIRMED"),
                       lambda operation: operation.update(cleanupUnconfirmed=True)):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                self.path, self.http = Path(directory) / "receipt.json", MockHTTP()
                self.http.on_attempt = lambda http: change(http.state["operation"])
                self.practice(maximum=3)
                self.assertEqual(self.http.methods().count("buddy-professions.attempt"), 1)
                self.assertNotIn("buddy-professions.cancel", self.http.methods())

    def test_cleanup_reserves_once_and_cancels_only_own_fresh_operation_inside_budget(self):
        self.http.on_attempt = self.pending
        result = self.practice(maximum=3, seconds=3)
        self.assertEqual(result["phase"], "stopped_after_attempt")
        self.assertEqual(self.http.methods().count("buddy-professions.cancel"), 1)
        request = next(row["params"] for row in self.http.calls if row["method"] == "buddy-professions.attempt")
        cancel = next(row["params"] for row in self.http.calls if row["method"] == "buddy-professions.cancel")
        self.assertEqual(cancel, {"sessionId": "body1", "operationId": "op-" + request["requestId"]})
        self.assertLessEqual(self.clock.value, 103)
        receipt = json.loads(self.path.read_text())["attempts"][0]
        self.assertTrue(receipt["cancelReserved"])
        self.assertEqual(receipt["operation"]["status"], "CANCELLED")

    def test_uncertain_cancel_is_never_automatically_retried(self):
        self.http.on_attempt = self.pending
        self.http.on_cancel = lambda http: (_ for _ in ()).throw(OSError("uncertain cancel"))
        self.practice(seconds=3)
        operation_id = self.http.state["operation"]["operationId"]
        result = self.stop(operation_id)
        self.assertEqual(result["phase"], "stop_unconfirmed")
        self.assertEqual(self.http.methods().count("buddy-professions.cancel"), 1)

    def test_foreign_operation_or_expired_budget_cannot_receive_cleanup(self):
        for late in (False, True):
            with self.subTest(late=late), tempfile.TemporaryDirectory() as directory:
                self.path, self.http, self.clock = Path(directory) / "receipt.json", MockHTTP(), Clock()
                self.http.on_attempt = self.pending

                def changed(http):
                    if self.clock.value >= 101 and http.state.get("active"):
                        if late:
                            self.clock.value = 103
                        else:
                            http.state["operation"]["requestId"] = "foreign-request"
                            http.state["operation"]["operationId"] = "foreign-operation"

                self.http.on_state = changed
                self.practice(seconds=3)
                self.assertNotIn("buddy-professions.cancel", self.http.methods())

    def test_explicit_stop_refuses_other_id_and_uses_exact_owned_id(self):
        request = {"requestId": "external-request", "skillId": 129, "spellId": 3275}
        self.http.state.update(active=True, operation=self.http.operation(request, "WAITING_CAST"))
        with self.assertRaisesRegex(m.Error, "explicit_operation_not_current"):
            self.stop("wrong-operation")
        self.assertNotIn("buddy-professions.cancel", self.http.methods())
        result = self.stop(self.http.state["operation"]["operationId"])
        self.assertEqual(result["phase"], "stop_observed")
        self.assertEqual(self.http.methods().count("buddy-professions.cancel"), 1)

    def test_readonly_call_limit_is_finite_and_no_late_dispatch_occurs(self):
        self.http.on_attempt = self.pending
        with mock.patch.object(m, "MAX_CALLS", 5):
            result = self.practice(seconds=30)
        self.assertEqual(result["rpcCalls"], 5)
        self.assertNotIn("buddy-professions.cancel", self.http.methods())
        rpc = self.rpc(seconds=1)
        self.clock.value += 1
        before = len(self.http.calls)
        with self.assertRaisesRegex(m.Error, "deadline_expired"):
            rpc.call("buddy-professions.attempt", {})
        self.assertEqual(len(self.http.calls), before)

    def test_private_journal_cannot_follow_symlink_or_change_actor_identity(self):
        self.practice()
        original = self.path.read_bytes()
        self.path.chmod(0o644)
        with self.assertRaisesRegex(m.Error, "mode0600"):
            self.practice()
        self.path.chmod(0o600)
        with self.assertRaisesRegex(m.Error, "identity_or_bound"):
            with m.Journal(self.path, URL, 8):
                pass
        target = self.path.with_name("target.json")
        target.write_bytes(original); target.chmod(0o600)
        self.path.unlink(); self.path.symlink_to(target)
        with self.assertRaises(OSError):
            self.practice()


if __name__ == "__main__":
    unittest.main(verbosity=2)
