"""Hosted camera-owner checks. No real observer, game, encoder or sender."""
from contextlib import ExitStack, contextmanager
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import select
import socket
import subprocess
import sys
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, Mock, patch

from spectator import gpu_audio, scene_delivery, warcraft_camera as camera
from spectator.scene_blocks import Coverage


class WarcraftCameraTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.row = dict(source="WarcraftBuddy", sessionId="spc1-" + "a"*32, characterGuid="9",
                        port=13001, mapId=489)
        self.identity = dict(sessionId=self.row["sessionId"], characterGuid="9",
                             observationOnly=True, pid=os.getpid())
        self.actor = dict(guid="9", present=True, mapKnown=True, positionKnown=True, mapId=489)

    def test_explicit_selection_only(self):
        raw = json.dumps(self.row)
        self.assertEqual(camera.binding(raw), self.row)
        for change in (dict(source="PVP"), dict(sessionId="auto"), dict(mapId=1),
                       dict(mapId=2597), dict(mapId="30"), dict(mapId=True), dict(mapId=529.0),
                       dict(characterGuid=str(1 << 48)), dict(characterGuid=9),
                       dict(mapId=489.0), dict(port=True), dict(port=65536), dict(extra=1)):
            with self.subTest(change=change), self.assertRaises(RuntimeError):
                camera.binding(json.dumps(self.row | change))
        with self.assertRaises(ValueError):
            camera.binding(raw[:-1] + ',"mapId":489}')

    def test_no_snapshot_on_wrong_identity_and_no_acceptance_after_switch(self):
        for change in (dict(pid=True), dict(observationOnly=False), dict(characterGuid="10"),
                       dict(sessionId="replaced")):
            with patch.object(camera, "_rpc", return_value=self.identity | change) as rpc:
                with self.assertRaises(RuntimeError):
                    camera._describe(self.row, None)
                rpc.assert_called_once_with(self.row["port"], "session.describe", None)
        for actor, identity in ((self.actor | {"mapId": 529}, self.identity),
                                (self.actor | {"present": False}, self.identity),
                                (self.actor, self.identity | {"pid": os.getpid() + 1})):
            with patch.object(camera, "_rpc", side_effect=[{"self": actor}, identity]):
                with self.assertRaises(RuntimeError):
                    camera._verify(self.row, os.getpid(), None)

    def test_filtered_pve_discovery_anchor(self):
        from spectator.scene_media import Inputs
        from spectator.world_views import View

        view = View(13001, "9", "aw-12")
        identity = dict(sessionId=view.session, characterGuid=view.body, observationOnly=True)
        # The filter omits zero-valued pose fields, including World map zero.
        actor = dict(guid="9", present=True, positionKnown=True, mapKnown=True,
                     x=2, positionRevision="17", visiblePartyCount=1)
        anchor = dict(selfGuid="9", estimated=True, serverPositionRevision="17", x=5.5)
        observed = {"self": actor}
        scene = observed | {"discoveryAnchor": anchor}
        losses = []

        def snapshot(row, lane="WORLD", after=None):
            source = self.identity if lane == "PVP" else identity
            selected = View(view.port, view.body, source["sessionId"])
            sample = Coverage(lane, "generation", 1, True, True, "owner-stop", {},
                              map_id={"WORLD": 0, "INSTANCE": 429, "PVP": 489}[lane],
                              west_verified=lane == "INSTANCE", view=selected, bridge_pid=source.get("pid"))
            with patch("spectator.scene_media._checked"):
                inputs = Inputs(sample, None, losses.append)
            token = inputs.pending = object()
            with patch.object(View, "_read", side_effect=[source, row, after or source]) as read:
                result = inputs._snapshot(token)
            self.assertEqual([c.args[0] for c in read.call_args_list],
                             ["session.describe", "buddy-world.snapshot", "session.describe"])
            return result

        self.assertEqual(snapshot(scene), observed)
        self.assertEqual(snapshot(observed), observed)
        west = {"self": actor | dict(mapId=429, visiblePartyCount=3)}
        self.assertEqual(snapshot(west | dict(discoveryAnchor=anchor | dict(mapId=429)), "INSTANCE"), west)
        self.assertIsNone(snapshot(west | dict(discoveryAnchor=anchor), "INSTANCE"))
        warsong = {"self": self.actor | dict(positionRevision="17")}
        self.assertEqual(snapshot(warsong, "PVP"), warsong)
        self.assertIsNone(snapshot(warsong | dict(discoveryAnchor=anchor | dict(mapId=489)), "PVP"))
        for change in (dict(selfGuid="8"), dict(estimated=1), dict(mapId=False), dict(mapId=1),
                       dict(serverPositionRevision="16"), dict(x=True), dict(z=40001),
                       dict(y=float("nan")), dict(orientation="1"), dict(extra=1)):
            self.assertIsNone(snapshot(observed | dict(discoveryAnchor=anchor | change)))
        for revision in (None, 17, "0", "01", str(1 << 64)):
            self.assertIsNone(snapshot({"self": actor | dict(positionRevision=revision),
                                         "discoveryAnchor": anchor | dict(serverPositionRevision=revision)}))
        self.assertIsNone(snapshot(scene | dict(extra=1)))
        self.assertIsNone(snapshot(observed | dict(discoveryAnchor=None)))
        self.assertFalse(losses)
        self.assertIsNone(snapshot(scene, after=identity | dict(sessionId="aw-13")))
        self.assertEqual(len(losses), 1)

        def response(row, cache="no-store"):
            reply = Mock(status=200)
            reply.getheader.return_value = cache
            reply.read.return_value = json.dumps(dict(jsonrpc="2.0", id=1, result=row)).encode()
            return reply

        with patch("spectator.world_views.http.client.HTTPConnection") as connect:
            replies = connect.return_value.getresponse
            replies.side_effect = [response(identity), response(scene), response(identity)]
            self.assertEqual(view.scene(), observed)
            replies.side_effect = [response(identity), response(scene, None)]
            with self.assertRaisesRegex(ValueError, "unavailable filtered input"):
                view.scene()

    def test_exact_offscreen_recorder(self):
        (self.root / "record_view.py").write_bytes(b"fixture")
        manifest = self.root / "manifest.json"
        manifest.write_text(json.dumps({"launcher": {"sha256": sha256(b"fixture").hexdigest()}}))
        manifest.chmod(0o600)
        with patch.object(scene_delivery.subprocess, "Popen") as start:
            start.return_value.pid = 1234
            camera._record(self.root, self.root / "data", "127.0.0.77", self.row, self.root / "take")
            start.assert_called_once()
            args = start.call_args.args[0]
            self.assertEqual(args[3:8], ["PvP", "13001", "9", self.row["sessionId"], "offscreen"])
            self.assertTrue({"--select-observation", "--observation-only", "1280x720", camera.DEVICE}
                            <= set(args))
            self.assertIn("--full-game-ui", args)
            self.assertEqual(args[args.index("--audio")+1], "none")
            self.assertNotIn("--scene-audio", args)
            self.assertFalse({"--ui-source", "--party-chat", "--event-feed", "--observed-packets",
                              "--record-desktop", "--detach", "--capture-viewer-wire"} & set(args))
            # An optional request cannot turn on a shared device, force a
            # new flag into an older kit or label another map as Warsong.
            outer = self.root / "outer"
            outer.mkdir()
            files = {"record_view.py": b"fixture", "gpu_audio.py": b"adapter", "audio_capture.py": b"helper"}
            for name, data in files.items():
                (outer / name).write_bytes(data)
                (self.root / name).write_bytes(data)
            native = self.root / "scene-audio"
            native.write_bytes(b"fixture reader")
            native.chmod(0o700)
            helpers = {n: sha256(data).hexdigest() for n, data in files.items() if n != "record_view.py"}
            helpers[native.name] = sha256(native.read_bytes()).hexdigest()
            manifest.write_text(json.dumps({
                "launcher": {"sha256": sha256(files["record_view.py"]).hexdigest()},
                "launcherFiles": helpers
            }))

            class Adapter:
                revoked = False
                attach = cut = current = wait_revoked = Mock()

                @classmethod
                def from_recorder(cls, sock, pid):
                    obj = cls()
                    obj.sock, obj.pid = sock, pid
                    return obj

                def invalidate(self):
                    self.sock.close()

            with patch.object(scene_delivery, "__file__", str(outer / "scene_delivery.py")), \
                    patch.object(gpu_audio, "SceneAudio", Adapter, create=True):
                def expect(map_id, enabled, *, attached=True):
                    start.reset_mock()
                    child, sound = camera._record(self.root, self.root / "data", "127.0.0.77",
                                                  self.row | {"mapId": map_id}, self.root / "take",
                                                  scene_audio=True)
                    start.assert_called_once()
                    self.assertIs(child, start.return_value)
                    args = start.call_args.args[0]
                    self.assertEqual(args[args.index("--audio")+1], "none")
                    self.assertEqual("--scene-audio" in args, enabled)
                    self.assertEqual("--scene-audio-fd" in args, enabled)
                    if enabled:
                        fd = int(args[args.index("--scene-audio-fd")+1])
                        self.assertEqual(start.call_args.kwargs["pass_fds"], (fd,))
                        with self.assertRaises(OSError):
                            os.fstat(fd)
                    else:
                        self.assertNotIn("pass_fds", start.call_args.kwargs)
                    if enabled and attached:
                        self.addCleanup(sound.invalidate)
                        self.assertEqual(sound.pid, child.pid)
                        self.assertEqual(sound.sock.family, socket.AF_UNIX)
                        self.assertEqual(sound.sock.type, socket.SOCK_SEQPACKET)
                        self.assertTrue(sound.sock.getsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED))
                        self.assertFalse(sound.sock.get_inheritable())
                    else:
                        self.assertIsNone(sound)

                for map_id in (489, 529, 30, 429, 529.0):
                    expect(map_id, type(map_id) is int and map_id in (489, 529, 30))
                for alias in ("World", "West"):
                    filtered = [alias, "13001", "9", "aw-12", "offscreen", "127.0.0.77", *args[9:]]
                    child, sound = scene_delivery.launch_recorder(self.root, filtered, env={}, scene_audio=True)
                    self.addCleanup(sound.invalidate)
                    self.assertEqual(sound.pid, child.pid)
                    self.assertEqual(start.call_args.args[0][3], alias)
                with patch.object(socket, "socketpair", side_effect=OSError):
                    expect(489, False)
                with patch.object(Adapter, "from_recorder", side_effect=OSError):
                    expect(30, True, attached=False)
                start.side_effect = OSError
                with self.assertRaises(OSError):
                    expect(489, True)
                start.assert_called_once()
                start.side_effect = None
                native.write_bytes(b"stale")
                expect(489, False)
                native.write_bytes(b"fixture reader")
                for location in (self.root, outer):
                    for name in ("gpu_audio.py", "audio_capture.py"):
                        with self.subTest(copy=location.name, helper=name):
                            (location / name).write_bytes(b"stale")
                            expect(529, False)
                            (location / name).write_bytes(files[name])
                (outer / "record_view.py").write_bytes(b"stale")
                expect(30, False)

        # Entry can fail before stage owns the adapter. Preserve the
        # reservation on an unknown cleanup but still revoke sound.
        sound, child = Mock(), Mock(pid=1234)
        spec = SimpleNamespace(package=self.root, shared_data=self.root, address="127.0.0.77", scene_audio=True)
        with patch.object(camera, "_record", return_value=(child, sound)), self.assertRaises(FileNotFoundError):
            with camera._recorder(self.root, self.root, spec, self.row):
                pass
        sound.invalidate.assert_called_once_with()
        child.wait.assert_called_once_with()
        self.assertTrue((self.root / "active").exists())

    def test_entry_and_snapshot_must_both_match_the_selected_map(self):
        maps = {489: "Warsong Gulch", 529: "Arathi Basin", 30: "Alterac Valley"}
        log = self.root / ".viewer-playback.log"
        for selected in maps:
            b = camera.binding(json.dumps(self.row | {"mapId": selected}))
            for actual, name in maps.items():
                with self.subTest(selected=selected, actual=actual):
                    log.write_text(f"Viewer attached live to PvP in {name}\n")
                    snapshot = {"self": self.actor | {"mapId": actual}}
                    with patch.object(camera, "_rpc", side_effect=[snapshot, self.identity]):
                        if selected == actual:
                            camera._entry(self.root, selected)
                            camera._verify(b, os.getpid(), None)
                        else:
                            with self.assertRaises(RuntimeError):
                                camera._entry(self.root, selected)
                            with self.assertRaises(RuntimeError):
                                camera._verify(b, os.getpid(), None)

    def test_warsong_only_reader_refuses_extended_maps_before_claim(self):
        spec = SimpleNamespace(receivers=self.root)
        camera.cli.Host(self.root).state.parent.mkdir(mode=0o700, parents=True)
        path = self.root / "PVP.json"
        with patch.object(Path, "home", return_value=self.root), \
                patch.object(camera.cli, "EXTENDED_PVP_MAPS", (), create=True), \
                patch.object(camera, "_claim") as claim:
            for map_id in (529, 30):
                path.write_text(json.dumps(self.row | {"mapId": map_id}))
                path.chmod(0o600)
                with self.subTest(map_id=map_id), self.assertRaisesRegex(RuntimeError, "incompatible"):
                    camera._serve(spec, {}, Mock(), Mock(), Mock())
            claim.assert_not_called()

    def test_latched_process_death_and_owner_stop(self):
        for death in (True, False):
            with ExitStack() as stack:
                loss = camera._Loss(stack)
                child = stack.enter_context(subprocess.Popen([sys.executable, "-c", "pass"]))
                if death:
                    loss.watch(stack, child.pid)
                    child.wait()
                else:
                    loss.withdraw()
                for _ in range(2):
                    self.assertTrue(select.select([loss.events.fileno()], [], [], 0)[0])
                    with self.assertRaises(RuntimeError):
                        loss.check()

    def test_stage_only_for_pinned_selection_and_revoke_on_replacement(self):
        with patch.object(camera.cli, "EXTENDED_PVP_MAPS", (529, 30), create=True):
            for index, (selected, name) in enumerate(((489, "Warsong Gulch"), (529, "Arathi Basin"),
                                                      (30, "Alterac Valley"), (489, "Warsong Gulch"))):
                with self.subTest(selected=selected, index=index):
                    self._stage_take(selected, name, f"spc1-{index:032x}", audio=index != 0)

    def _stage_take(self, selected, name, session, *, audio):
        receivers = self.root / session
        host = camera.cli.Host(self.root)
        output = self.root / "PVP"
        for path in (receivers, host.assets, host.state, output):
            path.mkdir(mode=0o700, parents=True, exist_ok=True)
        original = receivers / "PVP.json"
        original.write_text(json.dumps(self.row | {"mapId": selected, "sessionId": session}))
        original.chmod(0o600)
        identity = self.identity | {"sessionId": session}
        actor = self.actor | {"mapId": selected}
        aliases = {"WORLD": "World", "INSTANCE": "West"}
        receiver = MagicMock(host=host, output=output)
        factory = Mock(return_value=receiver)
        recorder = SimpleNamespace(pid=os.getpid())
        adapter = Mock() if audio else None
        status = dict(character="PvP", launcherPid=recorder.pid, sceneThroughUtcNs=123,
                      observationOnly=True, source="filtered_scene", audio={"mode": "none"},
                      privateEntry=dict(login="character_list", selection="confirmed"),
                      video=dict(captureBackend="gpu", renderBackend="dxvk",
                                 renderDeviceFilter=camera.DEVICE, presentationSurface=False,
                                 captureHealth=dict(gameUI="full-ui-720p-idr-v1")))

        @contextmanager
        def launch(state, directory, spec, b):
            work = directory / "take/view-pvp"
            work.mkdir(mode=0o700)
            path = work / "recording-status.json"
            path.write_text('{"phase":"recording"}')
            path.chmod(0o600)
            (work / ".viewer-playback.log").write_text(f"Viewer attached live to PvP in {name}\n")
            yield recorder, adapter

        def stage(directory, inputs, target, *, attest, loss_fd, offer, withdraw, report_gap, sound=None):
            self.assertEqual((inputs, target, aliases["PVP"]), (receivers, output, "PvP"))
            self.assertEqual(withdraw, receiver.withdraw)
            target = output / "new"
            block = SimpleNamespace(sequence=3)
            verify = Mock()
            revoke = (loss_fd, Mock())
            offer(block, target, verify, revoke)
            receiver.offer.assert_called_once_with(block, target, verify, revoke)
            evidence = camera.read(directory / "source.json")
            generation, map_id = factory.call_args.kwargs["warcraftbuddy"]
            self.assertEqual((generation, map_id), (sha256(session.encode()).hexdigest(), selected))
            sample = attest(evidence, status)
            if audio:
                self.assertIs(sound, adapter)
                self.assertEqual((sample.map_id, sample.bridge_pid), (selected, identity["pid"]))
                self.assertEqual(sample.view, camera.View(self.row["port"], self.row["characterGuid"], session))
                self.assertFalse(sample.allows_panel())
            else:
                self.assertIsNone(sound)
                self.assertEqual(sample, Coverage("PVP", generation, 123, True, True, "owner-stop", status))
            for change in (dict(audio={"mode": "game"}), dict(launcherPid=-1), dict(privateEntry={}),
                           dict(video=status["video"] | {"captureHealth": {}}),
                           dict(video=status["video"] | {"captureHealth": dict(preEncodeMask="filtered-720p-idr-v2")}),
                           dict(video=status["video"] | {"captureHealth": dict(gameUI="full-ui-720p-idr-v1",
                                                                               preEncodeMask=None)}),
                           dict(discardThroughSequence=1)):
                with self.assertRaises(RuntimeError):
                    attest(evidence, status | change)
            moved = receivers / "old"
            original.rename(moved)
            moved.rename(original)
            with self.assertRaises(RuntimeError):
                attest(evidence, status)
            report_gap("delivery withdrawn", 1, 1)
            self.assertTrue(select.select([loss_fd], [], [], 0)[0])

        (receivers / "manifest.json").write_text("{}")
        (receivers / "manifest.json").chmod(0o600)
        spec = SimpleNamespace(receivers=receivers, package=receivers, scene_audio=audio,
                               team_stats=selected != 489)
        with patch.object(Path, "home", return_value=self.root), patch.object(camera, "_recorder", launch), \
                patch.object(camera, "_rpc", side_effect=lambda port, method, loss:
                             identity if method == "session.describe" else {"self": actor}):
            mock_stage = Mock(side_effect=stage)
            camera._serve(spec, aliases, Coverage, mock_stage, factory)
            self.assertEqual(aliases, {"WORLD": "World", "INSTANCE": "West"})
            with self.assertRaises(FileExistsError):
                camera._serve(spec, aliases, tuple, mock_stage, factory)
            mock_stage.assert_called_once()

    def test_stop_cancels_stalled_post_entry_headers(self):
        self._blocked_reply(replace=False)

    def test_replaced_binding_cancels_partial_post_entry_body(self):
        self._blocked_reply(replace=True)

    def _blocked_reply(self, *, replace):
        receivers = self.root / "receivers"
        host = camera.cli.Host(self.root)
        output = self.root / "PVP"
        for path in (receivers, host.assets, host.state, output):
            path.mkdir(mode=0o700, parents=True)
        source = receivers / "PVP.json"
        state = host.state.parent / "wb-spc1"
        stage = Mock()
        recorder = Mock(pid=os.getpid())
        recorder.poll.return_value = None
        receiver = MagicMock(host=host, output=output)
        identity, actor = self.identity, self.actor
        requests = []
        stalled, release = threading.Event(), threading.Event()

        class Observer(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                method = json.loads(self.rfile.read(int(self.headers["Content-Length"])))["method"]
                requests.append(method)
                result = identity if method == "session.describe" else {"self": actor}
                raw = json.dumps(dict(jsonrpc="2.0", id=1, result=result)).encode()
                if not replace and len(requests) == 4:
                    stalled.set()
                    (state / "STOP").touch()
                    release.wait()
                    return
                self.send_response_only(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                if replace and len(requests) == 5:
                    self.wfile.write(raw[:1])
                    stalled.set()
                    source.rename(receivers / "old")
                    release.wait()
                    return
                self.wfile.write(raw)

        Observer.protocol_version = "HTTP/1.1"

        def record(package, shared, address, b, root):
            work = root / "view-pvp"
            work.mkdir(mode=0o700)
            status = work / "recording-status.json"
            status.write_text('{"phase":"recording"}')
            status.chmod(0o600)
            (work / ".viewer-playback.log").write_text("Viewer attached live to PvP in Warsong Gulch\n")

            def terminate():
                self.assertTrue(stalled.is_set())
                self.assertFalse(release.is_set())
                cleanup = dict(final_media=dict(action="withdrawn"), gpu_finalize=dict(outputClosed=True))
                status.write_text(json.dumps(dict(phase="stopped", launcherPid=recorder.pid, cleanup=cleanup)))

            recorder.terminate.side_effect = terminate
            return recorder, None

        with HTTPServer(("127.0.0.1", 0), Observer) as server:
            source.write_text(json.dumps(self.row | {"port": server.server_port}))
            source.chmod(0o600)
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            spec = SimpleNamespace(receivers=receivers, package=None, shared_data=None, address=None)
            try:
                with patch.object(Path, "home", return_value=self.root), patch.object(camera, "_record", record):
                    with self.assertRaises(RuntimeError):
                        camera._serve(spec, {}, tuple, stage, Mock(return_value=receiver))
                recorder.terminate.assert_called_once_with()
                recorder.wait.assert_called_once_with()
                self.assertFalse((state / "active").exists())
                self.assertEqual(len(requests), 5 if replace else 4)
                stage.assert_not_called()
                receiver.offer.assert_not_called()
            finally:
                release.set()
                server.shutdown()
                worker.join()


if __name__ == "__main__":
    unittest.main()
