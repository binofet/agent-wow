"""Launcher/config tests with fake children and endpoint replies only."""
import contextlib
import copy
import importlib.machinery
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

loader = importlib.machinery.SourceFileLoader("companions_launcher", str(Path(__file__).with_name("companions")))
spec = importlib.util.spec_from_loader(loader.name, loader)
app = importlib.util.module_from_spec(spec)
loader.exec_module(app)


def settings(root):
    return dict(version=1, default_host="test", hosts={"test": dict(root=str(root), local=True)},
                actors={"mira": dict(name="Mira", guid=4, **{"class": "mage"}, profile="mira", native_port=8087)})


def body(sid="aw-fake"):
    return dict(sessionId=sid, characterGuid="4", catalogRevision="b"*64,
                methods=["buddy-actions.cast_spell", "buddy-actions.cancel_spell"], policyRevision="a"*64, policyHealthy=True)


class FakeChildren:
    def __init__(self, actor, native=False, chat=False):
        self.actor, self.native, self.chat = actor, native, chat
        self.calls, self.spawns = [], []
        self.sid = "aw-fake"
        self.fail_start = False
        self.selection = dict(execution="direct_api", provider=actor["model"]["provider"],
                              requestedModel=actor["model"]["model"], baseURL=actor["model"]["base_url"])

    def run(self, argv, actor, env=None):
        self.calls.append((list(argv), env))
        if argv[-1] == "--help":
            return " ".join(app.PROVIDER_FLAGS) + " --model-provider {codex,local,openai,claude,gemini} --continue-owner-whisper"
        kind, command = Path(argv[2]).name, argv[3]
        if kind == "buddy":
            if command == "start":
                if self.fail_start:
                    raise app.Error("Startup unconfirmed; native may still exist")
                self.native = True
            elif command == "stop":
                self.native = False
            return "Running: " + ("yes" if self.native else "no") + "\nBoot ready event: " + ("observed (historical)" if self.native else "not observed") + "\nRealm connection: unverified\n"
        if command == "stop":
            self.chat = False
            return "Conversation stop requested"
        return json.dumps(dict(running=self.chat, coreSessionId=self.sid, coreCharacterGuid=str(actor["guid"]),
            chatSessionId="chat-module-session", phase="listening", updated=10, modelSelection=self.selection,
            character_identity=dict(profile=actor["profile"], name=actor["name"], **{"class": actor["class"]},
                                    guid=actor["guid"], owner_guid=3, rpc_url=f"http://127.0.0.1:{actor['native_port']}/rpc")))

    def spawn(self, argv, actor, log):
        self.spawns.append(list(argv))
        self.chat = True
        self.selection = dict(execution="direct_api", provider=actor["model"]["provider"],
                              requestedModel=actor["model"]["model"], baseURL=actor["model"]["base_url"])
        return 12345

    def commands(self, kind, command):
        return [row for row, _ in self.calls if len(row)>3 and Path(row[2]).name==kind and row[3]==command]


class LauncherTests(unittest.TestCase):
    def test_opt_in_local_token_byte_output_settings_reach_normal_launcher(self):
        self.raw['model']=dict(provider='local',model='loaded-exact',base_url='http://127.0.0.1:1234/v1',
            local_sdk_url='ws://127.0.0.1:1234',local_prompt_token_limit=24000,
            local_max_output_tokens=4096,local_prompt_budget_bytes=100000,
            local_prompt_meter_timeout=40,local_prompt_meter_sdk_timeout=15)
        actor=app.normalize(self.raw)[0];command=app.commands(actor)['run']
        for key in ('local_sdk_url','local_prompt_token_limit','local_max_output_tokens','local_prompt_budget_bytes',
                    'local_prompt_meter_timeout','local_prompt_meter_sdk_timeout'):
            self.assertEqual(command[command.index('--'+key.replace('_','-'))+1],str(actor['model'][key]))
        status=dict(modelSelection=dict(self.runner.selection,requestedModel='loaded-exact',baseURL=actor['model']['base_url']))
        self.assertFalse(app.selection_matches(status,actor['model']))
        status['modelSelection']['localPromptLimits']={k:v for k,v in actor['model'].items() if k.startswith('local_')}
        self.assertTrue(app.selection_matches(status,actor['model']))
        for change in (dict(local_prompt_token_limit=True),dict(local_sdk_url='ws://remote.invalid:1234'),
                       dict(local_max_output_tokens=0),dict(local_prompt_meter_timeout=61),
                       dict(local_prompt_meter_sdk_timeout=40),dict(local_prompt_meter_sdk_timeout=True),
                       dict(provider='openai',api_key_env='FIXTURE')):
            with self.subTest(change=change),self.assertRaises(app.Error):
                app.normalize(dict(self.raw,model=dict(self.raw['model'],**change)))
        # An older host cannot silently ignore the requested knobs or restart a body.
        with self.assertRaisesRegex(app.Error,'lacks configured local prompt'):
            app.operate(actor,'start',self.runner)
        self.assertFalse(self.runner.spawns)

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        self.raw = settings(self.root)
        self.actor = app.normalize(self.raw)[0]
        self.runner = FakeChildren(self.actor)
        self.identity = mock.patch.object(app, "native_identity", return_value=body())
        self.identity.start(); self.addCleanup(self.identity.stop)
        self.discover = mock.patch.object(app, "models", return_value=dict(advertised=True, inferenceVerified=False))
        self.discover.start(); self.addCleanup(self.discover.stop)

    def test_default_local_plan_and_no_reasoning_override(self):
        model = self.actor["model"]
        self.assertEqual((model["provider"], model["base_url"], model["model"]),
                         ("local", "http://127.0.0.1:18765/v1", app.LOCAL_MODEL))
        planned = app.dry_plan(self.actor, "start")
        self.assertNotIn("--reasoning-effort", planned["listener_run_if_unowned"])
        self.assertNotIn("--resume-whispers", planned["listener_run_if_unowned"])
        self.assertEqual(planned["native_start_if_stopped"][3], "start")
        command = planned["listener_run_if_unowned"]
        self.assertEqual(command[command.index("--banter-seconds") + 1], "0")
        self.assertNotIn("--codex", command)
        self.assertNotIn("--local-provider", command)
        self.assertNotIn("--included-usage-only", command)

    def test_each_direct_provider_forwards_exact_account_model_without_cli_or_gateway(self):
        for provider, base in (("local", "http://127.0.0.1:18765/v1"), ("openai", "https://api.example/v1"),
                               ("claude", "https://api.anthropic.com/v1"),
                               ("gemini", "https://generativelanguage.googleapis.com/v1beta")):
            with self.subTest(provider=provider):
                self.raw["model"] = dict(provider=provider, base_url=base, model="account-model-fixture")
                if provider != "local":
                    self.raw["model"]["api_key_env"] = "TEST_ACCOUNT_KEY"
                actor = app.normalize(self.raw)[0]
                command = app.commands(actor)["run"]
                self.assertEqual(command[command.index("--model-provider") + 1], provider)
                self.assertEqual(command[command.index("--model-base-url") + 1], base)
                self.assertEqual(command[command.index("--model") + 1], "account-model-fixture")
                self.assertFalse({"--codex", "--local-provider", "--included-usage-only"} & set(command))
                self.assertFalse(any("/Applications/" in argument for argument in command))

    def test_peer_banter_is_opt_in_validated_and_forwarded_without_changing_model(self):
        actor=app.normalize(self.raw)[0]
        self.assertFalse(actor['peer_banter'])
        self.assertNotIn('--peer-banter',app.commands(actor)['run'])
        row=self.raw['actors']['mira']
        row['banter_seconds']=180
        before=app.commands(app.normalize(self.raw)[0])['run']
        row['peer_banter']=True
        after=app.commands(app.normalize(self.raw)[0])['run']
        self.assertEqual(after.count('--peer-banter'),1)
        self.assertEqual([v for v in after if v!='--peer-banter'],before)
        for value in (None,0,1,'true','false',[],{}):
            row['peer_banter']=value
            with self.subTest(value=value),self.assertRaisesRegex(app.Error,'peer_banter'):
                app.normalize(self.raw)
        row['peer_banter']=True;row['banter_seconds']=0
        with self.assertRaisesRegex(app.Error,'peer_banter'):app.normalize(self.raw)
        self.assertFalse(self.runner.calls or self.runner.spawns)

    def test_banter_is_explicit_and_validated_before_child_changes(self):
        self.raw["actors"]["mira"]["banter_seconds"] = 240
        command = app.commands(app.normalize(self.raw)[0])["run"]
        self.assertEqual(command[command.index("--banter-seconds") + 1], "240")
        for value in (True, -1, 1, 119, 3601, float("nan"), float("inf")):
            self.raw["actors"]["mira"]["banter_seconds"] = value
            with self.subTest(value=value), self.assertRaisesRegex(app.Error, "banter_seconds"):
                app.normalize(self.raw)
        self.assertFalse(self.runner.calls or self.runner.spawns)

    def test_transport_validation_precedes_models_or_any_child(self):
        invalid = [dict(provider="openai", base_url=url, model="account-model-fixture", api_key_env="TEST_KEY")
                   for url in ("http://gateway.example/v1", "http://127.0.0.2/v1", "http://127.0.0.1:0/v1",
                               "http://127.0.0.1:65536/v1", "https://gateway.example/with space", "https://:bad/v1")]
        invalid += [dict(model="two words"), dict(model="a" * 129), dict(model="/bad"),
                    dict(base_url="http://127.0.0.2/v1"), dict(api_key_env="TEST_KEY")]
        with mock.patch.object(app, "get_json", side_effect=AssertionError("no endpoint request")), \
             mock.patch.object(app.subprocess, "run", side_effect=AssertionError("no child")):
            for model in invalid:
                raw = copy.deepcopy(self.raw)
                raw["model"] = model
                with self.subTest(model=model), self.assertRaises(app.Error):
                    app.normalize(raw)
        self.assertFalse(self.runner.calls or self.runner.spawns)

    def test_supported_loopback_and_https_endpoints_keep_exact_transport(self):
        for url in ("http://127.0.0.1:18765/v1", "http://localhost:18765/v1", "http://[::1]:18765/v1"):
            with self.subTest(url=url):
                self.assertEqual(app.model_settings({}, dict(base_url=url))["base_url"], url)
        model = app.model_settings({}, dict(provider="gemini", base_url="https://generativelanguage.googleapis.com/v1beta",
                                           model="account-model-fixture", api_key_env="TEST_KEY"))
        self.assertEqual(model["provider"], "gemini")
        self.assertEqual(model["base_url"], "https://generativelanguage.googleapis.com/v1beta")

    def test_start_once_then_repeated_start_reuses_both_owners(self):
        first = app.operate(self.actor, "start", self.runner)
        second = app.operate(self.actor, "start", self.runner)
        self.assertTrue(first["launcherInitialized"] and first["controlPlaneAttached"] and second["listenerInitialized"])
        self.assertNotIn("nativeReady", first)
        self.assertNotIn("listenerReady", second)
        self.assertEqual(first["realmConnection"], "unverified")
        self.assertEqual(second["chatDelivery"], "unverified")
        self.assertEqual(second["modelInference"], "unverified")
        self.assertFalse(first["inferenceVerified"])
        self.assertEqual(len(self.runner.commands("buddy", "start")), 1)
        self.assertEqual(len(self.runner.spawns), 1)
        self.assertFalse(self.runner.commands("buddy", "stop"))

    def test_model_change_is_explicit_chat_restart_without_native_reconnect(self):
        app.operate(self.actor, "start", self.runner)
        changed = copy.deepcopy(self.actor)
        changed["model"]["model"] = "another-loaded-local-model"
        with self.assertRaisesRegex(app.Error, "restart-chat"):
            app.operate(changed, "start", self.runner)
        previous = len(self.runner.commands("buddy", "start"))
        result = app.operate(changed, "restart-chat", self.runner)
        self.assertEqual(result["body"]["sessionId"], "aw-fake")
        self.assertEqual(len(self.runner.commands("buddy", "start")), previous)
        self.assertFalse(self.runner.commands("buddy", "stop"))
        self.assertEqual(len(self.runner.spawns), 2)
        self.assertEqual(len(self.runner.commands("converse", "stop")), 1)

    def test_exact_owner_continuation_uses_only_one_managed_chat_restart(self):
        app.operate(self.actor, 'start', self.runner)
        original = copy.deepcopy(self.actor)
        binding = ['aw-fake', 'chat-module-session', '109', 'a'*32]
        result = app.operate(self.actor, 'restart-chat', self.runner, continue_owner_whisper=binding)
        self.assertEqual(self.runner.spawns[-1][-5:], ['--continue-owner-whisper', *binding])
        self.assertTrue(result['listenerInitialized'])
        self.assertEqual(len(self.runner.commands('buddy', 'start')), 1)
        self.assertFalse(self.runner.commands('buddy', 'stop'))
        self.assertEqual(len(self.runner.commands('converse', 'stop')), 1)
        self.assertEqual(self.actor, original) # Never persist automatic replay in settings.

    def test_continuation_rejects_wrong_body_or_unsupported_host_before_chat_stop(self):
        self.runner.native = self.runner.chat = True
        for binding in (['aw-foreign', 'chat-module-session', '109', 'a'*32], ['aw-fake', 'chat-old', '109', 'a'*32]):
            with self.subTest(binding=binding), self.assertRaisesRegex(app.Error, 'body differs'):
                app.operate(self.actor, 'restart-chat', self.runner, continue_owner_whisper=binding)
        original = self.runner.run
        def old_host(argv, actor, env=None):
            return original(argv, actor, env).replace('--continue-owner-whisper', '')
        self.runner.run = old_host
        with self.assertRaisesRegex(app.Error, 'lacks exact owner continuation'):
            app.operate(self.actor, 'restart-chat', self.runner, continue_owner_whisper=['aw-fake','chat-module-session','109','a'*32])
        self.assertFalse(self.runner.commands('converse', 'stop') or self.runner.spawns)

    def test_continuation_cli_is_explicit_one_actor_and_dry_plan_preserves_exact_flag(self):
        import contextlib
        source = self.root / 'settings.json'
        source.write_text(json.dumps(self.raw))
        flag = ['--continue-owner-whisper','aw-fake','chat-module-session','109','a'*32]
        with contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertEqual(app.main(['restart-chat','--settings',str(source),'--actor','mira','--dry-run',*flag]),0)
        plan = json.loads(output.getvalue())[0]['commands']
        self.assertEqual(plan['listener_run_if_unowned'][-5:], flag)
        self.assertNotIn('native_start_if_stopped',plan)
        with mock.patch.object(app, 'operate', return_value={}) as operate, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(app.main(['restart-chat','--settings',str(source),'--actor','mira',*flag]),0)
            self.assertEqual(operate.call_args.kwargs['continue_owner_whisper'],flag[1:])
        with mock.patch.object(app, 'operate') as operate, contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(app.main(['start','--settings',str(source),'--actor','mira',*flag]),1)
            operate.assert_not_called()

    def test_native_start_unknown_is_not_replayed_and_old_journals_remain(self):
        self.runner.fail_start = True
        with self.assertRaisesRegex(app.Error, "unconfirmed"):
            app.operate(self.actor, "start", self.runner)
        self.runner.fail_start = False
        with self.assertRaisesRegex(app.Error, "unresolved"):
            app.operate(self.actor, "start", self.runner)
        self.assertEqual(len(self.runner.commands("buddy", "start")), 1)
        record = json.loads((self.root / "data/companions/4/owner.json").read_text())
        self.assertEqual(record["phase"], "native_starting")

    def test_stop_requests_owned_chat_first_then_managed_native_stop(self):
        app.operate(self.actor, "start", self.runner)
        result = app.operate(self.actor, "stop", self.runner)
        self.assertTrue(result["stopped"])
        commands = [(Path(row[2]).name, row[3]) for row, _ in self.runner.calls if len(row)>3 and row[-1]!="--help"]
        self.assertLess(commands.index(("converse", "stop")), commands.index(("buddy", "stop")))
        self.assertEqual(len(self.runner.commands("buddy", "stop")), 1)

    def test_stop_failure_keeps_native_and_preserves_operation_record(self):
        app.operate(self.actor, "start", self.runner)
        original = self.runner.run
        def refusing(argv, actor, env=None):
            if Path(argv[2]).name == "converse" and argv[3] == "stop":
                raise app.Error("owned listener stop unavailable")
            return original(argv, actor, env)
        self.runner.run = refusing
        with self.assertRaisesRegex(app.Error, "unavailable"):
            app.operate(self.actor, "stop", self.runner)
        self.assertTrue(self.runner.native)
        self.assertFalse(self.runner.commands("buddy", "stop"))

    def test_direct_vendor_missing_key_does_not_stop_running_chat(self):
        changed = copy.deepcopy(self.actor)
        changed["model"] = app.model_settings({}, dict(provider="claude", base_url="https://api.anthropic.com/v1",
                                                        model="account-model-fixture", api_key_env="MISSING_TEST_ACCOUNT_KEY"))
        self.runner.native = self.runner.chat = True
        self.discover.stop()
        with mock.patch.dict(os.environ, {}, clear=True), self.assertRaisesRegex(app.Error, "MISSING_TEST_ACCOUNT_KEY"):
            app.operate(changed, "restart-chat", self.runner)
        self.assertFalse(self.runner.commands("converse", "stop"))
        self.assertFalse(self.runner.spawns)

    def test_models_uses_only_selected_direct_endpoint_without_generation_or_fallback(self):
        self.discover.stop()
        for provider in ("local", "openai"):
            model = dict(self.actor["model"], provider=provider)
            if provider == "openai":
                model.update(base_url="https://api.example/v1", api_key_env="TEST_ACCOUNT_KEY")
            with self.subTest(provider=provider), mock.patch.object(app, "get_json", return_value=dict(
                    data=[dict(id=app.LOCAL_MODEL)])) as request:
                result = app.models(model)
                request.assert_called_once_with(model["base_url"] + "/models", key_env=model.get("api_key_env"))
                self.assertTrue(result["advertised"])
                self.assertFalse(result["inferenceVerified"])
        for provider in ("claude", "gemini"):
            model = app.model_settings({}, dict(provider=provider, base_url="https://api.example/v1",
                                               model="account-model-fixture", api_key_env="TEST_ACCOUNT_KEY"))
            with self.subTest(provider=provider), mock.patch.dict(os.environ, {"TEST_ACCOUNT_KEY": "fixture-only"}), \
                 mock.patch.object(app, "get_json", side_effect=AssertionError("no vendor model request")):
                result = app.models(model)
                self.assertEqual(result["provider"], provider)
                self.assertIsNone(result["advertised"])
                self.assertFalse(result["inferenceVerified"])
        self.assertFalse(self.runner.calls or self.runner.spawns)

    def test_old_cli_only_host_is_refused_before_native_or_model_mutation(self):
        original = self.runner.run
        def old_host(argv, actor, env=None):
            if argv[-1] == "--help":
                return " ".join(app.PROVIDER_FLAGS) + " --model-provider {codex,local,responses}"
            return original(argv, actor, env)
        self.runner.run = old_host
        with mock.patch.object(app, "models") as discover:
            with self.assertRaisesRegex(app.Error, "direct model API interface"):
                app.operate(self.actor, "start", self.runner)
            discover.assert_not_called()
        self.assertFalse(self.runner.spawns or self.runner.commands("buddy", "start"))

    def test_old_same_model_cli_listener_requires_explicit_chat_only_restart(self):
        self.runner.native = self.runner.chat = True
        self.runner.selection.pop("execution")
        with self.assertRaisesRegex(app.Error, "restart-chat"):
            app.operate(self.actor, "start", self.runner)
        self.assertFalse(self.runner.spawns or self.runner.commands("converse", "stop"))
        result = app.operate(self.actor, "restart-chat", self.runner)
        self.assertEqual(result["body"]["sessionId"], "aw-fake")
        self.assertEqual(len(self.runner.spawns), 1)
        self.assertEqual(self.runner.selection["execution"], "direct_api")
        self.assertFalse(self.runner.commands("buddy", "start") or self.runner.commands("buddy", "stop"))

    def test_unknown_listener_start_is_not_replayed_by_start_or_restart_chat(self):
        self.runner.native = True
        def stalled_spawn(argv, actor, log):
            self.runner.spawns.append(argv)
            return 12345
        self.runner.spawn = stalled_spawn
        with mock.patch.object(app, "wait_chat", side_effect=app.Error("unconfirmed")), self.assertRaisesRegex(app.Error, "unconfirmed"):
            app.operate(self.actor, "start", self.runner)
        for command in ("start", "restart-chat"):
            with mock.patch.object(app, "child_exited", return_value=False), self.assertRaisesRegex(app.Error, "unresolved"):
                app.operate(self.actor, command, self.runner)
        self.assertEqual(len(self.runner.spawns), 1)
        self.assertFalse(self.runner.commands("buddy", "start") or self.runner.commands("buddy", "stop"))

    def test_listener_session_change_during_chat_stop_never_reconnects_native(self):
        self.runner.native = self.runner.chat = True
        self.identity.stop()
        with mock.patch.object(app, "native_identity", side_effect=[body(), body("replacement-session")]), \
             self.assertRaisesRegex(app.Error, "session changed"):
            app.operate(self.actor, "restart-chat", self.runner)
        self.assertFalse(self.runner.spawns)
        self.assertFalse(self.runner.commands("buddy", "start") or self.runner.commands("buddy", "stop"))

    def test_legacy_or_foreign_listener_identity_never_becomes_ready_or_restarts(self):
        self.runner.native = self.runner.chat = True
        original = self.runner.run
        for change in (lambda value: value.pop("coreSessionId"),
                       lambda value: value.update(coreSessionId="aw-foreign"),
                       lambda value: value.update(coreCharacterGuid="8"),
                       lambda value: value.update(chatSessionId=None)):
            def status(argv, actor, env=None):
                output = original(argv, actor, env)
                if len(argv) > 3 and Path(argv[2]).name == "converse" and argv[3] == "status":
                    value = json.loads(output)
                    value["sessionId"] = "aw-fake"  # Old invented field must not establish readiness.
                    change(value)
                    return json.dumps(value)
                return output
            self.runner.run = status
            with self.subTest(change=change), self.assertRaisesRegex(app.Error, "initialization/exit"):
                app.wait_chat(self.actor, self.runner, True, "aw-fake", timeout=0)
            with self.assertRaisesRegex(app.Error, "older native session"):
                app.operate(self.actor, "restart-chat", self.runner)
        self.assertFalse(self.runner.spawns or self.runner.commands("converse", "stop"))
        self.assertFalse(self.runner.commands("buddy", "start") or self.runner.commands("buddy", "stop"))

    def test_public_identity_reads_bind_body_session_contract_and_policy(self):
        self.identity.stop()
        methods = [dict(name=value) for value in body()["methods"]]
        catalog = dict(sessionId="aw-fake", characterGuid="4", revision="b"*64, methods=methods)
        values = {"session.describe": catalog, "buddy-world.snapshot": dict(self=dict(guid="4", present=True,
                  observationAgeMs="900000", positionAgeMs="800000")),
                  "buddy-party.state": dict(sessionId="aw-fake"),
                  "session.attach": dict(catalog, policy=dict(revision="a"*64))}
        observed = []
        def reply(url, data=None, key_env=None):
            observed.append((data["method"], data["params"]))
            return dict(jsonrpc="2.0", id=1, result=copy.deepcopy(values[data["method"]]))
        with mock.patch.object(app, "get_json", side_effect=reply):
            result = app.native_identity(self.actor)
            self.assertEqual(result["sessionId"], "aw-fake")
            self.assertTrue(result["rpcIdentityAvailable"])
            self.assertIsInstance(result["rpcIdentityReadAtUnixMs"], int)
            self.assertEqual(result["identityEvidence"], "retained_world_party_and_attached_policy")
            self.assertEqual(result["worldObservation"]["observationAgeMs"], "900000")
            self.assertEqual(result["worldObservation"]["positionAgeMs"], "800000")
            self.assertEqual(result["realmConnection"], "unverified")
            self.assertEqual(observed[-1], ("session.attach", dict(sessionId="aw-fake", characterGuid="4")))
            values["buddy-party.state"]["sessionId"] = "foreign"
            with self.assertRaisesRegex(app.Error, "identity changed"):
                app.native_identity(self.actor)
            values["buddy-party.state"]["sessionId"] = "aw-fake"
            values["session.describe"]["methods"] = methods[:1]
            with self.assertRaisesRegex(app.Error, "missing required"):
                app.native_identity(self.actor)

    def test_old_and_new_boot_event_formats_are_initialization_not_connection_proof(self):
        for line in ("Readiness: matching ready event observed", "Boot ready event: observed (historical)"):
            runner = mock.Mock()
            runner.run.return_value = "Running: yes\n" + line + "\n"
            with self.subTest(line=line):
                result = app.native_status(self.actor, runner)
                self.assertTrue(result["running"] and result["readyEventObserved"] and result["launcherInitialized"])
                self.assertEqual(result["realmConnection"], "unverified")
                self.assertNotIn("ready", result)

    def test_stale_listener_and_retained_identity_never_claim_delivery_or_inference(self):
        self.runner.native = self.runner.chat = True
        with mock.patch.object(app.time, "time", return_value=3610):
            result = app.operate(self.actor, "status", self.runner)
        self.assertTrue(result["native"]["running"] and result["native"]["readyEventObserved"])
        self.assertTrue(result["controlPlaneAttached"] and result["listenerInitialized"])
        self.assertTrue(result["modelConfigMatches"])
        self.assertEqual(result["listener"]["phase"], "listening")
        self.assertEqual(result["listener"]["phaseSource"], "saved_listener_status")
        self.assertEqual(result["listener"]["statusAgeSeconds"], 3600)
        for key in ("realmConnection", "chatDelivery", "modelInference"):
            self.assertEqual(result[key], "unverified")
        self.assertFalse(self.runner.spawns)
        self.assertTrue(all(argv[3] == "status" for argv, _ in self.runner.calls))

    def test_unavailable_rpc_reports_identity_failure_without_inventing_realm_failure(self):
        self.runner.native = self.runner.chat = True
        with mock.patch.object(app, "native_identity", side_effect=app.Error(
                "Configured endpoint is unavailable or returned invalid JSON; no fallback")):
            result = app.operate(self.actor, "status", self.runner)
        self.assertTrue(result["native"]["running"] and result["native"]["launcherInitialized"])
        self.assertFalse(result["controlPlaneAttached"] or result["listenerInitialized"])
        self.assertIsNone(result["body"])
        self.assertIn("endpoint is unavailable", result["identityReadError"])
        self.assertEqual(result["realmConnection"], "unverified")
        self.assertFalse(self.runner.spawns)
        self.assertTrue(all(argv[3] == "status" for argv, _ in self.runner.calls))

    def test_busy_real_body_lock_and_foreign_journal_never_spawn(self):
        with app.journal(self.actor):
            with self.assertRaisesRegex(app.Error, "owns this body"):
                app.operate(self.actor, "start", self.runner)
        with app.journal(self.actor) as (_, save, _):
            save(phase="running")
        changed = copy.deepcopy(self.actor)
        changed["state_dir"] += "-other"
        with self.assertRaisesRegex(app.Error, "different settings"):
            app.operate(changed, "start", self.runner)
        self.assertFalse(self.runner.calls or self.runner.spawns)

    def test_invalid_or_secret_settings_fail_closed(self):
        for override in (dict(provider="unknown"), dict(provider="claude", model="claude"),
                         dict(provider="responses", model="route", api_key_env="KEY"),
                         dict(provider="codex"), dict(codex="/opt/bin/codex"), dict(local_provider="lmstudio"),
                         dict(provider="claude", base_url="https://api.anthropic.com/v1", model="REPLACE_WITH_YOUR_CLAUDE_MODEL_ID", api_key_env="KEY"),
                         dict(api_key="DO_NOT_PRINT_SECRET"), dict(base_url="http://example.com/v1")):
            with self.subTest(override=override), self.assertRaises(app.Error) as error:
                app.model_settings({}, override)
            self.assertNotIn("DO_NOT_PRINT_SECRET", str(error.exception))

    def test_duplicate_body_port_profile_or_state_never_launches(self):
        for key, value in (("guid", 4), ("native_port", 8087), ("native_profile", "mira"),
                           ("state_dir", "data/converse/mira")):
            raw = copy.deepcopy(self.raw)
            peer = dict(name="Rook", guid=5, **{"class": "rogue"}, profile="rook", native_port=8088)
            peer[key] = value
            raw["actors"]["rook"] = peer
            with self.subTest(key=key), self.assertRaisesRegex(app.Error, "one owner"):
                app.normalize(raw)

    def test_dry_run_is_pure_and_accepts_json_settings(self):
        source = self.root / "settings.json"
        source.write_text(json.dumps(self.raw))
        before = sorted(str(p.relative_to(self.root)) for p in self.root.rglob("*"))
        with mock.patch.object(app.subprocess, "run", side_effect=AssertionError("no child")), \
             mock.patch.object(app, "get_json", side_effect=AssertionError("no endpoint")), \
             mock.patch.object(app, "journal", side_effect=AssertionError("no files")), contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertEqual(app.main(["start", "--settings", str(source), "--dry-run"]), 0)
        planned = json.loads(output.getvalue())
        self.assertFalse(planned[0]["network"] or planned[0]["mutation"])
        self.assertEqual(before, sorted(str(p.relative_to(self.root)) for p in self.root.rglob("*")))

    def test_example_toml_targets_four_distinct_bodies_on_explicit_local_host(self):
        source = Path(__file__).resolve().parent.parent / "config/companions.example.toml"
        actors = app.normalize(app.tomllib.loads(source.read_text()))
        self.assertEqual([row["guid"] for row in actors], [1, 4, 5, 8])
        self.assertEqual(actors[-1]["native_profile"], "alliance-nixwick")
        self.assertTrue(all(row["model"]["provider"] == "local" for row in actors))
        for row in actors:
            self.assertFalse({"codex", "local_provider"} & row["model"].keys())
        self.assertTrue(all(row["native_env"]["AGENT_WOW_AUTHSERVER_HOST"] == "127.0.0.1" for row in actors))


if __name__ == "__main__":
    unittest.main()
