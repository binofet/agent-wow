"""Feed the optional, actor-local Recount from the existing combat poll."""
import os
from pathlib import Path

from actor_recount import ObserverMeter, faction_rows
from combat_context import decimal


class RecountHost:
    def __init__(self, guid, state_dir, name):
        self.guid, self.name = str(guid), name
        self.state_dir = Path(os.environ.get("BUDDY_RECOUNT_STATE_DIR") or state_dir)/"recount"
        self.lua = os.environ.get("BUDDY_RECOUNT_LUA")
        self.addon = os.environ["BUDDY_RECOUNT_ADDON_DIR"]
        self.faction_path = os.environ.get("BUDDY_RECOUNT_FACTIONS")
        self.meter, self.sid = None, None
        self.view = dict(available=False, addon="Recount", reason="awaiting_owned_body")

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
        if self.meter is not None: self.meter.scene = None
        self.view = dict(available=False, addon="Recount", selfGuid=self.guid, sessionId=self.sid, reason=reason)

    def update(self, rpc, world, party, response, before_ms, after_ms):
        try:
            if not self.lua:
                raise ValueError("BUDDY_RECOUNT_LUA is required")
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
                    # Recover at most one saved-position page per normal poll. A
                    # replacement worker has no newly observed roster in a gap.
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
            self.close()
            self.unavailable(str(error)[:200])
