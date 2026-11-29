import base64
import json
import os
from pathlib import Path
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from actor_recount import ObserverMeter, Scene, command, replay
from combat_context import CombatContext
from direct_context import ordinary_context
from recount_events import damage_args, hex_guid


NPC = 0xf1300003e9000001
SID = "test-recount-a"
LUA = os.environ.get("BUDDY_RECOUNT_LUA")
ADDON = os.environ.get("BUDDY_RECOUNT_ADDON_DIR")


def packed(g):
    raw = g.to_bytes(8, "little")
    return bytes([sum(1<<i for i,v in enumerate(raw) if v)]) + bytes(v for v in raw if v)


def swing(seq, at, amount, flags=0):
    body = struct.pack("<I", flags) + packed(3) + packed(NPC)
    body += struct.pack("<IiBIfIBII", amount, -1, 1, 1, float(amount), amount, 1, 0, 0)
    return dict(kind="melee_damage", amountKnown=True, amount=amount, opcode=0x14a, receivedAtUnixMs=str(at),
                sequence=str(seq), sourceGuid="3", targetGuid=str(NPC), rawPayload=base64.b64encode(body).decode())


def sample(head, before, after, busy, timed=False):
    group = dict(known=True, inGroup=True, members=[
        dict(guid="1",self=True,name="Priest",online=True),dict(guid="3",name="Warrior",online=True)])
    def unit(g):
        return dict(guid=g,present=True,levelKnown=True,level=55,classKnown=True,classId=5)
    npc = dict(guid=str(NPC),present=True,unitFlagsKnown=True)
    base = dict(beforeUnixMs=before,afterUnixMs=after)
    if timed:
        base["encounter"] = dict(sessionId=SID,selfGuid="1",party=dict(group=group),
            players={g:dict(unit(g),combatKnown=True,inCombat=busy) for g in ("1","3")},
            targets={str(NPC):dict(npc,attackObservation=dict(victimKnown=True,victimGuid="3"))})
    else:
        base["head"] = dict(sessionId=SID,selfGuid="1",latestSequence=str(head))
        base["party"] = dict(sessionId=SID,group=group)
        base["world"] = dict(self=dict(unit("1"),unitFlagsKnown=True,unitFlags=0x80000 if busy else 0),
            owner=dict(unit("3"),unitFlagsKnown=True,unitFlags=0x80000 if busy else 0),
            nearbyCreatures=[dict(npc,attackVictimKnown=True,attackVictimGuid="3")])
    return base


def capture(timed=False):
    return dict(selfGuid="1",sessionId=SID,startAfterSequence="7",frozenThroughSequence="9",
                samples=[sample(7,99500,99999 if timed else 100100,True,timed),sample(9,112000,112100,False,timed)],
                pages=[dict(sessionId=SID,selfGuid="1",latestSequence="9",nextSequence="9",
                            events=[swing(8,100000,100),swing(9,103000,50)])])


class RecountTest(unittest.TestCase):
    def test_projected_party_rows_keep_their_observed_input_coverage(self):
        coverage = dict(inputCounts={"SWING_DAMAGE":27,"effect_missing_observed_unit_or_reaction":16},
                        inputCoverage="classified effects only",petOwnership="unavailable",timeSource="receive clock")
        row = dict(guid="3",name="Warrior",damage=4082,dps=103.0)
        recount = dict(available=True,completedFights=1,sets={"LastFightData":[row]},
                       party=[dict(guid="3",name="Warrior")],**coverage)
        state = dict(combat=dict(recount=recount),irrelevant="x"*28000)
        brief = ordinary_context(state)[0]["combat"]["recount"]
        self.assertEqual(brief["party"], [row])
        self.assertEqual({key:brief[key] for key in coverage}, coverage)

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_restart_before_pending_rows_restores_last_npc_sample_and_its_absence(self):
        for present in (True,False):
            with self.subTest(present=present), tempfile.TemporaryDirectory() as directory:
                def attach(): return ObserverMeter("1",SID,7,LUA,ADDON,{},directory)
                def sighting(sees):
                    s = sample(7,99500,99999,True)
                    if not sees: s["world"]["nearbyCreatures"] = []
                    return s
                old = attach()
                old.observe(sighting(not present))
                old.observe(sighting(present))  # Same journal head and every party UNIT call unchanged.
                old.close()
                restored = attach()
                try:
                    restored.events(capture()["pages"][0]["events"])
                    restored.observe(sample(9,112000,112000,False))
                    result = restored.snapshot()
                    self.assertEqual(result["throughSequence"],"9")
                    if present:
                        self.assertEqual(result["sets"]["LastFightData"],
                                         [dict(guid="3",name="Warrior",damage=150,dps=150/6.5)])
                    else:
                        self.assertEqual(result["sets"]["LastFightData"],[])
                        self.assertEqual(result["inputCounts"]["effect_missing_observed_unit_or_reaction"],2)
                finally:
                    restored.close()

    def test_raw_effect_fields_declared_and_known(self):
        for flags, expected in ((0x10000, [False,True,False]), (0x20000,[False,False,True]), (0x200,[True,False,False])):
            (event, args), reason = damage_args(swing(1,10000,30,flags), {})
            self.assertEqual((event, reason, args[-3:]), ("SWING_DAMAGE", None, expected))
        self.assertEqual(damage_args(dict(swing(1,10000,30),targetGuid="2"),{})[1], "invalid_or_disagreeing_wire_effect")
        self.assertEqual(damage_args(dict(kind="cast_go"), {})[1], "cast_go")

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_actual_collector_uses_received_source_clock_and_switches_fights(self):
        for timed in (False,True):
            view = replay(capture(timed), LUA, ADDON, {})
            self.assertEqual(view["completedFights"], 1)
            self.assertFalse(view["inCombat"])
            for name in ("LastFightData", "OverallData"):
                self.assertEqual(view["sets"][name], [dict(guid="3",name="Warrior",damage=150,dps=150/6.5)])
            self.assertEqual(view["inputCounts"]["SWING_DAMAGE"], 2)
            self.assertNotIn("monotonicReceiveClockAdjustments", view["inputCounts"])
            self.assertEqual(view["inputCounts"]["timedEncounterSamples" if timed else "partySamples"], 2)

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_stock_tracker_classifies_glancing_and_crushing(self):
        # Inspect the actual AddDamageData arguments at entry without replacing the collector.
        hook = """debug.sethook(function()
          if Recount and debug.getinfo(2,'f').func==Recount.AddDamageData then
            for i=1,15 do local k,v=debug.getlocal(2,i);if k=='hittype' then io.stderr:write(v,'\\n') end end
          end end,'c')"""
        scene = Scene("1",SID,sample(0,10000,10000,True),{})
        wire = scene.commands
        for i,flags in enumerate((0x10000,0x20000)):
            (event,args),_ = damage_args(swing(i+1,11000+i,30,flags),{})
            wire += command("EVENT",11000+i,event,*scene.units["3"],*scene.units[str(NPC)],*args)
        proc = subprocess.run([LUA,"-e",hook,str(Path(__file__).with_name("recount_collector.lua")),
                               ADDON,hex_guid("1")],input=wire,text=True,capture_output=True,check=True)
        self.assertEqual(proc.stderr.splitlines(), ["Glancing","Crushing"])

    @unittest.skipUnless(LUA and ADDON, "configure installed public Recount and Lua 5.1")
    def test_live_host_reads_own_meter_and_recovers_once_without_rewriting_history(self):
        source = capture()
        class RPC:
            phase = 0
            def call(self,method,args):
                if method == "buddy-world.snapshot":
                    return source["samples"][self.phase]["world"]
                if method != "buddy-world.combat_events":
                    raise AssertionError(method)
                graph = source["samples"][self.phase]["head"]
                after = int(args["afterSequence"])
                if after == 0:
                    return dict(graph,nextSequence="1",events=[dict(sequence="1",kind="cast_go")])
                rows = [r for r in source["pages"][0]["events"] if int(r["sequence"])>after]
                return dict(graph,nextSequence=graph["latestSequence"],events=rows)
        rpc = RPC()
        actions = dict(sessionId=SID,selfGuid="1")
        ticks = [99.5]
        with tempfile.TemporaryDirectory() as state, patch.dict(os.environ), \
                patch("combat_context.__file__",str(Path(state)/"host/dev/combat_context.py")), \
                patch("combat_context.time.time_ns",side_effect=lambda:int(ticks[0]*1e9)):
            config = Path(state)/"host/data/recount/config.json"
            config.parent.mkdir(parents=True)
            config.write_text(json.dumps(dict(lua=LUA,addonDir=ADDON)))
            for key in ("BUDDY_RECOUNT_STATE_DIR","BUDDY_RECOUNT_LUA","BUDDY_RECOUNT_ADDON_DIR","BUDDY_RECOUNT_FACTIONS"):
                os.environ.pop(key, None)
            def attach():
                return CombatContext("1",state_dir=Path(state)/"own-profile",character_name="Priest",clock=lambda:ticks[0])
            def poll(host):
                host.poll(rpc,actions,source["samples"][rpc.phase]["party"])
                return host.context()["recount"]
            host = attach()
            self.assertEqual(poll(host)["throughSequence"], "7")
            rpc.phase, ticks[0] = 1, 112.0
            observed = poll(host)
            self.assertEqual(observed["sets"]["LastFightData"][0]["damage"], 150)
            full = dict(combat=host.context(),irrelevant="x"*28000)
            projected, _ = ordinary_context(full)
            brief = projected["combat"]["recount"]
            self.assertEqual(brief["contextPath"], ["combat","recount"])
            self.assertEqual(brief["dataset"], "LastFightData")
            self.assertEqual(brief["party"][0],dict(guid="1",name="Priest",hasRecountRow=False))
            self.assertEqual(brief["party"][1]["dps"], 150/6.5)
            host.recount.close()
            fresh = attach()
            restored = poll(fresh)
            self.assertEqual(restored["sets"], observed["sets"])
            self.assertEqual(restored["inputCounts"]["SWING_DAMAGE"],2)
            self.assertEqual(restored["afterSequence"],"7")
            fresh.recount.close()
