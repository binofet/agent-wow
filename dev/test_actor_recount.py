import base64
import json
import os
from pathlib import Path
import struct
import subprocess
import tempfile
import unittest

from actor_recount import Scene, command, replay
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
