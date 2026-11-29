"""Feed the optional, actor-local Recount from the existing combat poll."""
import os
import json
import sqlite3
from pathlib import Path

from actor_recount import ObserverMeter, faction_rows
from combat_context import decimal


class RecountHost:
    def __init__(self, guid, state_dir, name, config):
        self.guid, self.name = str(guid), name
        self.state_dir = Path(os.environ.get("BUDDY_RECOUNT_STATE_DIR") or state_dir)/"recount"
        self.meter, self.sid = None, None
        self.view = dict(available=False, addon="Recount", reason="awaiting_owned_body")
        self.config_error = None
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
                                           faction_rows(self.faction_path), self.state_dir, self.name)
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
        except Exception as error:
            # These observers can fail independently of all gameplay/control and
            # the legacy combat read. Replay durable inputs after a partial send.
            self.unavailable(str(error)[:200])
            self.close()
