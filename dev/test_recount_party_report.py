import hashlib
import http.server
import json
from pathlib import Path
import socket
import sqlite3
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from actor_recount import ObserverMeter, PRE_REPORT_ADAPTER
from recount_host import RecountHost
from test_actor_recount import ADDON, LUA, SID, capture, sample, swing


GROUP = "2256303413312618499"
LINES = ["Recount - Damage Done for Last Fight", "0. Total  150 (23.1 100%)",
         "1. Warrior  150 (23.1, 100%)"]


def scoped_sample(head, at, combat, group=GROUP):
    observed = sample(head, at, at, combat)
    observed["party"]["group"]["groupGuid"] = group
    return observed


class PartyTransportTest(unittest.TestCase):
    def test_stock_lines_stay_with_their_observer_and_original_write_across_restart(self):
        for outcome in ("written", "lost_reply", "group_replaced", "session_replaced", "closed_after_read"):
            with self.subTest(outcome=outcome), tempfile.TemporaryDirectory() as tmp:
                requests, threads = [], []
                party = scoped_sample(9, 112000, False)["party"]
                report = dict(fight=1, party=GROUP+"/1,3", language="COMMON", lines=LINES, formatterSha256="qualified")

                class Endpoint(http.server.BaseHTTPRequestHandler):
                    protocol_version = "HTTP/1.1"
                    def log_message(self, *unused): pass
                    def do_POST(self):
                        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                        method = request["method"]
                        requests.append((self.connection, method, request["params"]))
                        if method == "buddy-party.state":
                            result = dict(party)
                            if outcome == "group_replaced" and len(requests) > 1:
                                result["group"] = dict(party["group"], groupGuid="43")
                            elif outcome == "session_replaced":
                                result["sessionId"] = "another-session"
                        else:
                            if method != "buddy-chat.send":
                                raise AssertionError(method)
                            if outcome == "lost_reply" and request["params"]["text"] == LINES[1]:
                                self.close_connection = True
                                return
                            result = {"transportWritten":True}
                        data = json.dumps(dict(jsonrpc="2.0", id=request["id"], result=result)).encode()
                        self.send_response(200)
                        self.send_header("Content-Length", str(len(data)))
                        if outcome == "closed_after_read":
                            self.send_header("Connection", "close")
                        self.end_headers()
                        self.wfile.write(data)

                def connect(conn):
                    conn.sock, peer = socket.socketpair()
                    def serve():
                        with peer:
                            Endpoint(peer, ("127.0.0.1", 0), None)
                    worker = threading.Thread(target=serve)
                    threads.append(worker)
                    worker.start()

                def post():
                    with sqlite3.connect(Path(tmp)/"observer.sqlite3") as db:
                        host = RecountHost.__new__(RecountHost)
                        host.guid, host.sid, host.meter = "1", SID, SimpleNamespace(db=db)
                        return host.deliver_report(SimpleNamespace(url="http://127.0.0.1:8888/rpc", timeout=2), report)

                with patch("http.client.HTTPConnection.connect", connect):
                    first, second = post(), post()
                for thread in threads:
                    thread.join()
                sends = []
                for index, (connection, method, params) in enumerate(requests):
                    if method == "buddy-chat.send":
                        self.assertEqual(requests[index-1], (connection, "buddy-party.state", {}))
                        self.assertEqual((params["channel"], params["language"]), ("PARTY", "COMMON"))
                        sends.append(params["text"])
                count, phase = {"written": (3,"transport_written"), "lost_reply": (2,"unknown"),
                                "group_replaced": (1,"party_changed"), "session_replaced": (0,"party_changed"),
                                "closed_after_read": (0,"awaiting_party_observation")}[outcome]
                self.assertEqual(sends, LINES[:count], (first, second, requests))
                self.assertEqual((first["phase"], second["phase"]), (phase, phase))

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_real_reportdata_requires_a_new_completed_damage_fight_in_the_observers_party(self):
        for initial, middle, final, amount in ((GROUP, GROUP, GROUP, 150), (GROUP, "43", GROUP, 150),
                                                (None, None, None, 150), (GROUP, GROUP, GROUP, 0)):
            with self.subTest(group=(initial,middle,final), damage=amount), tempfile.TemporaryDirectory() as tmp:
                config = Path(tmp)/"config.json"
                config.write_text(json.dumps(dict(lua=LUA, addonDir=ADDON, partyReports={"1":"COMMON"})))
                host = RecountHost("1", Path(tmp), "Priest", config)
                host.bind(SID)
                proxy = SimpleNamespace()
                def poll(s, rows):
                    page = dict(s["head"], nextSequence=s["head"]["latestSequence"], events=rows)
                    host.update(proxy, s["world"], s["party"], page, s["beforeUnixMs"], s["afterUnixMs"])
                try:
                    with patch.object(host, "deliver_report", return_value={"phase":"observed_test_output"}) as send:
                        poll(scoped_sample(7, 99500, True, initial), [])
                        rows = capture()["pages"][0]["events"]
                        if amount == 0:
                            # Decoded no-effect fields never produce a synthetic zero report.
                            rows = [dict(r, kind="cast_go", rawPayload="") for r in rows]
                        poll(scoped_sample(8, 101000, True, middle), rows[:1])
                        poll(scoped_sample(9, 112000, False, final), rows[1:])
                        self.assertTrue(host.view["available"], host.view)
                        if initial == middle == final == GROUP and amount:
                            report = host.view["partyReport"]
                            self.assertEqual((report["fight"], report["lines"]), (1, LINES))
                            self.assertEqual(report["formatterSha256"], hashlib.sha256((Path(ADDON)/"GUI_Main.lua").read_bytes()).hexdigest())
                            send.assert_called_once()
                            # A later sub-three-second encounter leaves the same stock LastFightData.
                            poll(scoped_sample(10, 113500, False), [swing(10,113000,9)])
                            self.assertEqual(host.view["completedFights"], 1)
                            self.assertNotIn("partyReport",host.view)
                            self.assertEqual(send.call_count, 1)
                        else:
                            send.assert_not_called()
                finally:
                    host.close()

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_exact_legacy_collector_keeps_its_inputs_and_does_not_report_its_old_last_fight(self):
        with tempfile.TemporaryDirectory() as tmp:
            old = ObserverMeter("1", SID, 7, LUA, ADDON, {}, tmp)
            try:
                old.observe(sample(7, 99500, 99500, True))
                old.events(capture()["pages"][0]["events"])
                old.observe(sample(9, 112000, 112000, False))
                previous = old.snapshot()
                with old.db:
                    binding = json.loads(old.db.execute("SELECT body FROM header").fetchone()[0])
                    binding[3] = PRE_REPORT_ADAPTER
                    old.db.execute("UPDATE header SET body=?", (json.dumps(binding),))
                    # The previous collector persisted two ROSTER and three TICK fields.
                    def legacy(commands):
                        result = []
                        for line in commands.splitlines():
                            fields = line.split("\t")
                            length = {"ROSTER":2,"TICK":3}.get(fields[0], len(fields))
                            result.append("\t".join(fields[:length])+"\n")
                        return "".join(result)
                    for key, commands, scene in old.db.execute("SELECT id,commands,scene FROM input").fetchall():
                        if scene:
                            values = json.loads(scene)
                            values[0] = legacy(values[0])
                            scene = json.dumps(values, sort_keys=True, separators=(",",":"))
                        old.db.execute("UPDATE input SET commands=?,scene=? WHERE id=?", (legacy(commands),scene,key))
                    inputs = old.db.execute("SELECT * FROM input ORDER BY id").fetchall()
            finally:
                old.close()
            new = ObserverMeter("1", SID, 9, LUA, ADDON, {}, tmp, report_language="COMMON")
            try:
                restored = new.snapshot()
                self.assertEqual((restored["sets"],restored["inputCounts"]), (previous["sets"],previous["inputCounts"]))
                self.assertNotIn("partyReport",restored)
                self.assertEqual(json.loads(new.db.execute("SELECT body FROM prior_binding").fetchone()[0]), binding)
                self.assertEqual(new.db.execute("SELECT * FROM input ORDER BY id").fetchall(), inputs)
            finally:
                new.close()
