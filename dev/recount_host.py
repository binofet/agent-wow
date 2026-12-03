"""Feed the optional, actor-local Recount from the existing combat poll."""
import os
import json
import sqlite3
import http.client
from contextlib import closing
from pathlib import Path
from urllib.parse import urlsplit

from actor_recount import ObserverMeter, faction_rows, report_party
from combat_context import decimal


def current_party(observation, sid, guid, original):
    if not observation.get("sessionId"):
        return "awaiting_party_observation"
    if observation["sessionId"] != sid:
        return "party_changed"
    group = observation.get("group", {})
    if group.get("known") is not True:
        return "awaiting_party_observation"
    if not group.get("inGroup"):
        return "party_changed"
    group_id = decimal(group.get("groupGuid", 0))
    if group_id != "0" and (group_id != original.partition("/")[0] or group.get("typeFlags", 0)&2):
        return "party_changed"
    scope = report_party(guid, group)
    if not scope:
        return "awaiting_party_observation"
    return "current" if scope == original else "party_changed"


class _PartyChannel(http.client.HTTPConnection):
    """Check the party and write its one chat line on the same native connection."""
    def __init__(self, rpc):
        url = urlsplit(rpc.url)
        if (url.scheme != "http" or url.hostname != "127.0.0.1" or not url.port or url.path != "/rpc"
                or url.username or url.password or url.query or url.fragment):
            raise ValueError("missing the actor's local RPC binding")
        super().__init__(url.hostname, url.port, timeout=rpc.timeout)
        self.connect()
        self.auto_open = 0  # A reconnect might attach to a different physical character session.

    def call(self, method, params, request_id):
        body = json.dumps(dict(jsonrpc="2.0", id=request_id, method=method, params=params)).encode()
        self.request("POST", "/rpc", body, {"Content-Type":"application/json"})
        response = self.getresponse()
        raw = response.read(256*1024+1)
        if response.status != 200 or len(raw) > 256*1024:
            raise ValueError("party RPC response unavailable")
        result = json.loads(raw)
        if (result.get("jsonrpc") != "2.0" or result.get("id") != request_id or result.get("error")
                or not isinstance(result.get("result"), dict)):
            raise ValueError("party RPC failed: " + str(result.get("error"))[:180])
        return result["result"]


class RecountHost:
    def __init__(self, guid, state_dir, name, config):
        self.guid, self.name = str(guid), name
        self.state_dir = Path(os.environ.get("BUDDY_RECOUNT_STATE_DIR") or state_dir)/"recount"
        self.meter, self.sid = None, None
        self.view = dict(available=False, addon="Recount", reason="awaiting_owned_body")
        self.config_error = None
        self.report_error, self.report_language = None, None
        try:
            options = json.loads(config.read_text()) if config.is_file() else {}
            if not isinstance(options, dict):
                raise ValueError("Recount config must contain an object")
            def binding(key, env):
                if os.environ.get(env): return os.environ[env]
                value = options.get(key)
                if value is None: return None
                if not isinstance(value,str) or not value: raise ValueError("invalid Recount config binding: "+key)
                return str(config.parent / value)
            self.lua = binding("lua", "BUDDY_RECOUNT_LUA")
            self.addon = binding("addonDir", "BUDDY_RECOUNT_ADDON_DIR")
            self.faction_path = binding("factions", "BUDDY_RECOUNT_FACTIONS")
            # This config may be shared by several profiles. Opt in each sender.
            reports = options.get("partyReports", {})
            if not isinstance(reports, dict):
                self.report_error = "partyReports must map character GUIDs to languages"
            elif reports.get(self.guid) not in (None, "COMMON", "ORCISH"):
                self.report_error = "partyReports requires the sending character's COMMON or ORCISH language"
            else:
                self.report_language = reports.get(self.guid)
            if not self.lua or not self.addon:
                raise ValueError("Recount requires lua and addonDir bindings")
        except (OSError, ValueError) as error:
            self.config_error = str(error)[:200]
            self.unavailable(self.config_error)

    def bind(self, sid):
        if sid != self.sid:
            self.close()
            self.sid = sid
            self.unavailable("awaiting_current_combat_observation")

    def close(self):
        if self.meter is not None:
            self.meter.close()
            self.meter = None

    def unavailable(self, reason):
        if self.meter is not None:
            try:
                self.meter.forget_scene()
            except (OSError, ValueError, sqlite3.Error) as error:
                reason = reason + "; prior scene invalidation unconfirmed: " + str(error)[:120]
                self.close()
        self.view = dict(available=False, addon="Recount", selfGuid=self.guid, sessionId=self.sid, reason=reason)

    def update(self, rpc, world, party, response, before_ms, after_ms):
        try:
            if self.config_error:
                raise ValueError(self.config_error)
            sid = self.sid
            if response.get("sessionId") != sid or decimal(response.get("selfGuid", 0)) != self.guid:
                raise ValueError("combat page from another body")
            head = int(decimal(response.get("latestSequence", 0)))
            if not self.meter:
                self.meter = ObserverMeter(self.guid, sid, head, self.lua, self.addon,
                                           faction_rows(self.faction_path), self.state_dir, self.name, self.report_language)
            meter = self.meter
            if head < meter.cursor:
                raise ValueError("journal head behind stored Recount cursor")
            if meter.cursor < head:
                rows = response.get("events", [])
                if not rows or int(decimal(rows[0].get("sequence",0))) != meter.cursor+1:
                    # Recover at most one saved-position page per normal poll
                    # using the last sampled scene of this exact observer.
                    response = rpc.call("buddy-world.combat_events",
                        dict(sessionId=sid, afterSequence=str(meter.cursor), limit=min(128,head-meter.cursor)))
                    meter.check_body(response)
                    rows = response.get("events", [])
                if not rows or int(decimal(response.get("nextSequence",0))) != int(decimal(rows[-1]["sequence"])):
                    raise ValueError("received incomplete Recount page")
                meter.events([r for r in rows if int(decimal(r["sequence"])) <= head])
            if meter.cursor == head:
                meter.observe(dict(beforeUnixMs=before_ms,afterUnixMs=after_ms,head=dict(
                    sessionId=sid,selfGuid=self.guid,latestSequence=str(head)),world=world,party=party))
            self.view = dict(meter.snapshot(), pendingJournalEvents=head-meter.cursor)
            self.view["party"] = ([dict(guid=g, name=u[1]) for g,u in meter.scene.units.items() if u[2]&7]
                                  if meter.scene is not None else [])
            if self.report_error or (self.report_language and not meter.lua.report_hash):
                self.view["partyReporting"] = dict(phase="unavailable", reason=self.report_error or "Recount GUI_Main.lua missing")
            report = self.view.get("partyReport")
            retired = self.view.get("retiredPartyReport")
            if self.report_language and head == meter.cursor:
                try:
                    if meter.db.execute("SELECT 1 FROM sqlite_master WHERE name='party_line'").fetchone():
                        with meter.db:
                            if retired:
                                meter.db.execute("UPDATE party_line SET phase=? WHERE fight=? AND phase='ready'",
                                                 (retired["reason"], retired["fight"]))
                            # A restart can replay more than one completed fight before this read.
                            meter.db.execute("UPDATE party_line SET phase='last_fight_replaced' WHERE fight<? AND phase='ready'",
                                             (self.view["completedFights"],))
                    if report and report["language"] == self.report_language:
                        report["delivery"] = self.deliver_report(rpc, report)
                except (OSError, ValueError, sqlite3.Error) as error:
                    self.view["partyReporting"] = dict(phase="receipt_unavailable", reason=str(error)[:200])
        except Exception as error:
            # These observers can fail independently of all gameplay/control and
            # the legacy combat read. Replay durable inputs after a partial send.
            self.unavailable(str(error)[:200])
            self.close()

    def deliver_report(self, rpc, report):
        # This database belongs to the meter's exact observer and native session.
        db, fight = self.meter.db, report["fight"]
        expected = json.dumps(report, sort_keys=True)
        with db:
            db.execute("CREATE TABLE IF NOT EXISTS party_report (fight INTEGER PRIMARY KEY, original TEXT NOT NULL)")
            db.execute("CREATE TABLE IF NOT EXISTS party_line (fight INTEGER, line INTEGER, phase TEXT, detail TEXT,"
                       " PRIMARY KEY (fight,line))")
            if db.execute("INSERT OR IGNORE INTO party_report VALUES (?,?)", (fight, expected)).rowcount:
                db.executemany("INSERT INTO party_line VALUES (?,?,'ready','')",
                               [(fight, index) for index in range(len(report["lines"]))])
            elif db.execute("SELECT original FROM party_report WHERE fight=?", (fight,)).fetchone()[0] != expected:
                return dict(phase="original_report_differs")
        for index, text in enumerate(report["lines"]):
            phase, detail = db.execute("SELECT phase,detail FROM party_line WHERE fight=? AND line=?",
                                       (fight, index)).fetchone()
            if phase == "written":
                continue
            if phase != "ready":
                return dict(phase=phase, line=index+1, detail=detail)
            entered = False
            try:
                with closing(_PartyChannel(rpc)) as channel:
                    party = channel.call("buddy-party.state", {}, 1)
                    if channel.sock is None:
                        raise ValueError("party read closed the native connection")
                    membership = current_party(party, self.sid, self.guid, report["party"])
                    if membership != "current":
                        if membership == "party_changed":
                            with db:
                                db.execute("UPDATE party_line SET phase='party_changed' WHERE fight=? AND phase='ready'", (fight,))
                        return dict(phase=membership, line=index+1)
                    with db:
                        entered = db.execute("UPDATE party_line SET phase='entered' WHERE fight=? AND line=? AND phase='ready'"
                                             " AND (SELECT COALESCE(MAX(id),0) FROM input)=?", (fight,index,self.meter.input_id)).rowcount
                    if not entered:
                        return dict(phase="reservation_changed", line=index+1)
                    try:
                        response = channel.call("buddy-chat.send", dict(channel="PARTY", language=report["language"], text=text), 2)
                        if response.get("transportWritten") is not True:
                            raise ValueError("chat transport write unconfirmed")
                        phase, detail = "written", ""
                    except Exception as error:
                        phase, detail = "unknown", str(error)[:200]
            except Exception as error:
                if not entered:
                    return dict(phase="awaiting_party_observation", line=index+1, detail=str(error)[:200])
                phase, detail = "unknown", str(error)[:200]
            with db:
                db.execute("UPDATE party_line SET phase=?,detail=? WHERE fight=? AND line=? AND phase='entered'",
                           (phase, detail, fight, index))
            if phase != "written":
                return dict(phase=phase, line=index+1, detail=detail)
        return dict(phase="transport_written", lines=len(report["lines"]))
