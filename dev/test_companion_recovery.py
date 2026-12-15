"""Offline ordinary launcher/GM observations for the selected-companion recovery."""
import json
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import companion_recovery as recovery


class ReturnToOwner(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.folder=Path(self.tmp.name)
        self.r=r=recovery.Recovery.__new__(recovery.Recovery)
        r.actor=dict(guid=4,name="Mira",model={},roster=[],native_env={"AGENT_WOW_AUTHSERVER_PORT":"4567"})
        r.root=self.folder
        r.folder=self.folder/"history"
        recovery.files.private(r.folder)
        r.op="aee5cb10-83c0-481d-ad9a-7babc823ef07"
        self.raw=b"-- full synthetic character policy\n"
        self.revision=recovery.files.sha(self.raw)
        self.phase="old";self.events=[];self.messages=[]
        self.dead=False;self.delayed=False;self.same_copy=True;self.gm_visible=True;self.gm_x=38;self.unknown_summon=False
        self.roster=[dict(guid="3",name="Joel",online=True),dict(guid="4",name="Mira",online=True),
                     dict(guid="5",name="Rook",online=True)]
        self.release=dict(binary="/existing/core",moduleDir="/existing/full-set",policyFile="original.lua",
                          policyRevision="historical",policySHA256="historical",additionalBindings=dict(opaque=True))
        (self.folder/"runtime-release.json").write_text(json.dumps(self.release))
        (self.folder/"runtime-release.json").chmod(0o600)
        self.log=self.folder/"buddy.log";self.log.write_bytes(b"old owned log\n")
        info=self.log.stat()
        self.old=dict(state="trackedReady",sessionId="aw-4",fingerprint="original",logDevice=info.st_dev,logInode=info.st_ino)
        b=SimpleNamespace(PID_FILE=self.folder/"buddy.pid",LOG_FILE=self.log,
                          private_file=lambda p,flags: os.open(p,flags),configure=lambda _:None)
        r.buddy=b;r.args=object()
        life=self.folder/"life.json"
        r.body=SimpleNamespace(status=lambda:self.old,path=lambda _:life,mutate=self.life,
                               startable=lambda row:self.assertEqual((self.phase,row["phase"]),("offline","stopped")))
        r.tools=SimpleNamespace(private_read=lambda p,*_:p.read_bytes())
        r.launcher=SimpleNamespace(chat_status=lambda *_:dict(running=False),wait_chat=lambda *_:dict(running=False))
        r.runner=object()
        def client(guid):
            return SimpleNamespace(call=lambda method,args:self.rpc(guid,method,args))
        r.rpc=client(4);r.gm=client(87);r.gm.url="http://127.0.0.1:12345/rpc";r.peers=[("5",client(5))]
        config=Path(recovery.gm_tasks.tools(self.folder,87,r.gm.url)["transportConfig"])
        config.parent.mkdir(parents=True);config.write_bytes(b"{}");config.chmod(0o600)
        writer=patch.object(recovery.gm_tasks.subprocess,"run",self.write_packet)
        writer.start();self.addCleanup(writer.stop)
        r.state=r.capture(r.folder,"aw-4")
        r.state["onlinePeer"]=r.party_witness(True)
        self.saved=self.folder/"receipt.json"

    def rpc(self,guid,method,args):
        sid="aw-400" if guid==4 and self.phase=="new" else "aw-"+str(guid)
        if method=="session.describe":
            return dict(sessionId=sid,characterGuid=str(guid))
        if method=="buddy-party.state":
            rows=[dict(m) for m in self.roster]
            rows[1]["online"]=self.phase!="offline" or self.delayed
            return dict(sessionId=sid,revision="3" if self.phase=="offline" else "2",
                        group=dict(known=True,inGroup=True,groupGuid="44",leaderGuid="5",members=rows))
        if method=="session.policy_source":
            self.assertEqual(args,dict(sessionId=sid,characterGuid=str(guid)))
            return dict(args,source=self.raw.decode(),revision=self.revision)
        if method=="session.policy_state":
            return dict(args,revision=self.revision,pendingActionIds=["733"] if self.phase=="old" else [],
                        checkpoint=dict(data=dict(movement=dict(followGoal=dict(selfGuid="4",kind="follow",active=True,targetGuid="3")))))
        def player(g,x):
            return dict(guid=str(g),present=True,mapKnown=True,mapId=209,positionKnown=True,positionRevision="11",x=x,
                        aliveKnown=True,alive=not(g==4 and self.dead))
        if method=="buddy-world.snapshot":
            if guid==87:
                # The GM raw self remains the old login pose after a normal movement write.
                return dict(self=player(87,999),owner=player(3,2),visitRevision="9",
                            nearbyPlayers=[player(4,3)] if self.phase=="new" and self.same_copy else [])
            others=[]
            if self.phase=="new":
                others=[player(5 if guid==4 else 4,3)]
                if self.gm_visible:others.append(player(87,2))
            return dict(self=player(guid,3),owner=player(3,2),visitRevision="1",nearbyPlayers=others)
        if method=="buddy-actions.status":
            return dict(sessionId=sid,selfGuid=str(guid),reason="within_follow_formation",position=
                        dict(known=True,mapKnown=True,mapId=209,x=self.gm_x if guid==87 else 3,estimated=True,revision="25"))
        if method=="buddy-chat.poll":
            self.assertEqual(guid,87)
            after=int(args.get("afterSequence",0))
            rows=[r for r in self.messages if int(r["sequence"])>after][:args["limit"]]
            return dict(sessionId="chat7",latestSequence=str(len(self.messages)),messages=rows,
                        nextSequence=rows[-1]["sequence"] if rows else str(after))
        raise AssertionError(method)

    def write_packet(self,argv,*,input,**_):
        self.assertIn("http://localhost/agentwow.module.v1.Session/SendPacket",argv)
        command=next((c for c in (".appear Joel",".summon Mira") if input.endswith(c.encode()+b"\0")),None)
        self.assertIsNotNone(command)
        self.events.append(command)
        if command==".appear Joel":
            self.gm_x=2
            text="You appear at Joel."
        else:
            self.assertEqual(self.phase,"offline")
            if self.unknown_summon:raise OSError("ambiguous write")
            text="You are summoning |Hplayer:Mira|h[Mira]|h (offline)."
        self.messages.append(dict(sequence=str(len(self.messages)+1),text=text))
        return SimpleNamespace(returncode=0,stdout=b"grpc-status: 0\r\n")

    def life(self,step,receipt):
        self.assertEqual(receipt["operationId"],self.r.op)
        self.events.append(step)
        if step=="stop":
            self.assertEqual(receipt["expectedFingerprint"],"original")
            self.phase="offline"
            self.r.body.path(self.r.op).write_text('{"phase":"stopped"}')
            return dict(normalLogoutObserved=True,oldPidGone=True,rpcClosed=True,sessionContainersGone=True)
        selected=json.loads((self.folder/"runtime-release.json").read_bytes())
        self.assertEqual(os.environ["AGENT_WOW_AUTHSERVER_PORT"],"4567")
        self.assertEqual(Path(selected.pop("policyFile")).read_bytes(),self.raw)
        for k in ("policyRevision","policySHA256"):self.assertEqual(selected.pop(k),self.revision)
        self.assertEqual(selected,{k:v for k,v in self.release.items() if k not in ("policyFile","policyRevision","policySHA256")})
        self.assertEqual((self.r.folder/"old-native.log").read_bytes(),self.log.read_bytes())
        self.phase="new"
        return dict(outcome="started",sessionId="aw-400")

    def perform(self):
        def one_read(function):
            value=function()
            if not value:raise ValueError("observe again")
            return value
        def save():
            self.saved.write_bytes(recovery.files.packed(self.r.state))
        with patch.object(recovery,"wait_read",one_read):
            self.r.run(self.r.folder,self.r.state,save)

    def test_received_offline_and_same_copy_follow_complete_original_operation_once(self):
        self.delayed=True
        with self.assertRaisesRegex(ValueError,"observe again"):self.perform()
        self.assertEqual(self.events,[".appear Joel","stop"])
        self.delayed=False;self.same_copy=False
        self.r.state=json.loads(self.saved.read_bytes())
        with self.assertRaisesRegex(ValueError,"observe again"):self.perform()
        self.assertEqual(self.events,[".appear Joel","stop",".summon Mira","start"])
        self.same_copy=True
        self.r.state=json.loads(self.saved.read_bytes())
        self.perform();self.perform()
        self.assertEqual(self.events,[".appear Joel","stop",".summon Mira","start"])
        self.assertTrue(self.r.state["steps"]["verify"]["proof"]["gmSawSelf"])
        self.assertEqual(json.loads((self.r.folder/"logout-checkpoint.json").read_bytes())["pendingActionIds"],["733"])
        self.assertEqual(self.r.state["newBody"]["sessionId"],"aw-400")
        self.gm_visible=False
        self.assertEqual(self.r.confirm()["reciprocalGuid"],"5")
        self.r.state["offlinePeer"]["targetAbsent"]=False
        self.assertIsNone(self.r.confirm())

    def test_unconfirmed_summon_never_reissued_or_followed_by_start(self):
        self.unknown_summon=True;self.gm_x=2
        with self.assertRaisesRegex(OSError,"ambiguous"):self.perform()
        self.r.state=json.loads(self.saved.read_bytes())
        with self.assertRaisesRegex(ValueError,"unconfirmed"):self.perform()
        self.assertEqual(self.events,["stop",".summon Mira"])

    def test_dead_companion_is_never_logged_out(self):
        # Logging out an unreleased dead body makes the realm release it.
        self.dead=True
        with self.assertRaisesRegex(ValueError,"only for a living companion"):
            self.r.capture(self.folder/"history","aw-4")
        with self.assertRaisesRegex(ValueError,"no longer observed alive"):self.perform()
        self.assertNotIn("stop",self.events)

    def test_missing_gm_chat_before_departure_and_at_summon_sends_no_command(self):
        self.gm_x=2
        original=self.r.gm.call
        def missing(method,params):
            if method=="buddy-chat.poll":raise ValueError("GM Chat unavailable")
            return original(method,params)
        with patch.object(self.r.gm,"call",missing):
            with self.assertRaisesRegex(ValueError,"GM Chat unavailable"):self.r.capture(self.r.folder,"aw-4")
            self.assertEqual(self.events,[])
            with self.assertRaisesRegex(ValueError,"summon was refused"):self.perform()
        self.assertEqual(self.events,["stop"])
        self.assertIs(self.r.state["steps"]["summon"]["receipt"]["commandTransportWritten"],False)
        self.r.state=json.loads(self.saved.read_bytes())
        self.perform()
        self.assertEqual(self.events,["stop",".summon Mira","start"])
        self.assertIs(self.r.state["unenteredSummons"][0]["receipt"]["commandTransportWritten"],False)

    def test_offline_message_requires_named_server_observation(self):
        text="You are summoning |Hplayer:Mira|h[Mira]|h (offline)."
        self.assertTrue(recovery.named_offline(dict(text=text),"Mira"))
        for row in [dict(text=text.replace("(offline)","")),dict(text=text.replace("player:Mira","player:Rook")),
                    dict(text=text,channel="WHISPER"),dict(text=text,senderGuid="3"),dict(text=text,receiverGuid="5")]:
            self.assertFalse(recovery.named_offline(row,"Mira"))


if __name__=="__main__":
    unittest.main()
