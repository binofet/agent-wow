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


def capture_party_chat(read_party, messages):
    class Wire:
        sock = True
        def __init__(self, rpc): pass
        def close(self): pass
        def call(self, method, params, request_id):
            if method == "buddy-party.state":
                return read_party()
            if method != "buddy-chat.send":
                raise AssertionError(method)
            messages.append(params["text"])
            return dict(transportWritten=True)
    return patch("recount_host._PartyChannel", Wire)


class PartyTransportTest(unittest.TestCase):
    def test_stock_lines_stay_with_their_observer_and_original_write_across_restart(self):
        for outcome in ("written", "lost_reply", "group_replaced", "replaced_by_raid", "session_replaced", "closed_after_read"):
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
                            elif outcome == "replaced_by_raid" and len(requests) == 1:
                                result["group"] = dict(party["group"], groupGuid="43", typeFlags=2,
                                    members=party["group"]["members"]+[dict(guid=str(g)) for g in (4,5,6,7)])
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
                        db.execute("CREATE TABLE IF NOT EXISTS input (id INTEGER PRIMARY KEY)")
                        host.guid, host.sid, host.meter = "1", SID, SimpleNamespace(db=db, input_id=0)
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
                                "replaced_by_raid": (0,"party_changed"),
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
                messages = []
                party = None
                def poll(s, rows):
                    nonlocal party
                    party = s["party"]
                    page = dict(s["head"], nextSequence=s["head"]["latestSequence"], events=rows)
                    host.update(proxy, s["world"], party, page, s["beforeUnixMs"], s["afterUnixMs"])
                try:
                    with capture_party_chat(lambda:party, messages):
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
                            self.assertEqual(messages, LINES)
                            # A later sub-three-second encounter leaves the same stock LastFightData.
                            poll(scoped_sample(10, 113500, False), [swing(10,113000,9)])
                            self.assertEqual(host.view["completedFights"], 1)
                            self.assertEqual(host.view["partyReport"]["fight"], 1)
                            self.assertEqual(messages, LINES)
                        else:
                            self.assertEqual(messages, [])
                finally:
                    host.close()

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_unentered_lines_remain_eligible_only_while_the_original_fight_and_party_are_current(self):
        for next_event in ("combat_started", "last_fight_replaced", "party_changed", "restart_after_close"):
            with self.subTest(next_event=next_event), tempfile.TemporaryDirectory() as tmp:
                config = Path(tmp)/"config.json"
                config.write_text(json.dumps(dict(lua=LUA, addonDir=ADDON, partyReports={"1":"COMMON"})))
                host = RecountHost("1", Path(tmp), "Priest", config)
                host.bind(SID)
                messages, party_available = [], False
                def read_party():
                    if not party_available:
                        raise TimeoutError("roster read failed before chat")
                    return scoped_sample(9,112000,False)["party"]
                def poll(head, at, busy, rows=(), group=GROUP):
                    s = scoped_sample(head,at,busy,group)
                    page = dict(s["head"],nextSequence=str(head),events=list(rows))
                    host.update(None,s["world"],s["party"],page,at,at)
                    self.assertTrue(host.view["available"],host.view)
                try:
                    with capture_party_chat(read_party, messages):
                        poll(7,99500,True)
                        poll(9,112000,False,capture()["pages"][0]["events"])
                        self.assertEqual(host.view["partyReport"]["delivery"]["phase"],"awaiting_party_observation")
                        if next_event == "combat_started":
                            party_available = True
                            poll(10,115000,True,[swing(10,114000,8)])
                            self.assertTrue(host.view["inCombat"])
                            self.assertEqual(messages, LINES)
                            phase = "written"
                        elif next_event == "last_fight_replaced":
                            poll(10,115000,True,[swing(10,114000,8)])
                            party_available = True
                            poll(11,125000,False,[swing(11,121000,10)])
                            self.assertEqual(host.view["completedFights"],2)
                            self.assertEqual(messages,host.view["partyReport"]["lines"])
                            self.assertNotIn(LINES[1],messages)
                            phase = next_event
                        elif next_event == "restart_after_close":
                            # The original durable input closed fight 2 before the host could record retirement.
                            host.meter.events([swing(10,114000,8)])
                            host.meter.observe(scoped_sample(10,123000,False))
                            host.close()
                            host = RecountHost("1",Path(tmp),"Priest",config)
                            host.bind(SID)
                            party_available = True
                            poll(11,137000,False,[swing(11,128000,19)])
                            self.assertEqual(host.view["completedFights"],3)
                            self.assertEqual(messages,host.view["partyReport"]["lines"])
                            self.assertNotIn(LINES[1],messages)
                            phase = "last_fight_replaced"
                        else:
                            poll(9,113000,False,group="43")
                            party_available = True
                            poll(9,114000,False)
                            self.assertEqual(messages,[])
                            phase = next_event
                        self.assertEqual(list(host.meter.db.execute("SELECT phase FROM party_line WHERE fight=1")),[(phase,)]*3)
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
