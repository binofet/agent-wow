"""One launcher operation to return a selected companion to its current owner."""
import contextlib
import fcntl
import importlib.machinery
import importlib.util
import math
import os
from pathlib import Path
import re
import shutil
import stat
import time
import types
import uuid

import gm_tasks
import policy_binding as files

MISSING_SUMMON_CURSOR = "Named summon requires the current GM Chat feedback cursor"


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def load_launcher(root, name):
    loader = importlib.machinery.SourceFileLoader("recovery_" + name.replace("-", "_"), str(root / "dev" / name))
    module = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
    loader.exec_module(module)
    return module


def identity(rpc, guid):
    result = rpc.call("session.describe", {})
    sid = result.get("sessionId")
    require(str(result.get("characterGuid")) == str(guid) and isinstance(sid, str)
            and re.fullmatch(r"aw-[0-9]+", sid), "Current character session required")
    return dict(sessionId=sid, characterGuid=str(guid))


def roster(party):
    group = party.get("group") or {}
    require(group.get("known") is True and group.get("inGroup") is True, "Current original party is unknown")
    members = sorted((str(p["guid"]), p["name"]) for p in group["members"])
    require(len({g for g, _ in members}) == len(members) and int(group.get("groupGuid", 0)) > 0
            and str(group.get("leaderGuid")) in dict(members), "Incomplete party membership")
    return dict(group=str(group["groupGuid"]), leader=str(group["leaderGuid"]), members=[list(m) for m in members])


def current(rpc, who):
    party = rpc.call("buddy-party.state", {})
    world = rpc.call("buddy-world.snapshot", {})
    actions = rpc.call("buddy-actions.status", {})
    require(party.get("sessionId") == actions.get("sessionId") == who["sessionId"]
            and str(actions.get("selfGuid")) == str(world.get("self", {}).get("guid")) == who["characterGuid"]
            and world["self"].get("present") is True and int(world.get("visitRevision", 0)) > 0,
            "World, party and movement must belong to the current body")
    after = rpc.call("buddy-world.snapshot", {})
    require(after.get("visitRevision") == world.get("visitRevision")
            and str(after.get("self",{}).get("guid")) == who["characterGuid"], "World visit changed during observation")
    return world, actions, party


def require_alive(world, reason):
    # The realm releases an unreleased dead body to the graveyard when it logs
    # out (AzerothCore WorldSession::LogoutPlayer). This logout/summon path is
    # only for a living stuck companion; dead ones use in-instance GM recovery.
    own = world.get("self") or {}
    require(own.get("aliveKnown") is True and own.get("alive") is True, reason)


def player(world, guid):
    for row in [world.get("self") or {}, world.get("owner") or {}, *world.get("nearbyPlayers", [])]:
        if str(row.get("guid")) == str(guid) and row.get("present") is True:
            return row
    return {}

def release_bytes(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(fd)
        require(stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid() and not info.st_mode & 0o022,
                "Owned selected release required")
        raw=stream.read(1024*1024+1)
        require(len(raw)<=1024*1024, "Invalid release metadata")
        return raw


def point(p, observed=False):
    if not p.get("mapKnown") or not p.get("positionKnown" if observed else "known"):
        return None
    if observed and (p.get("positionInferred") or int(p.get("positionRevision", 0)) <= 0):
        return None
    xyz = [p.get(k, 0) for k in ("x", "y", "z")]
    if any(type(v) not in (int, float) or not math.isfinite(v) for v in xyz):
        return None
    return (int(p.get("mapId", 0)), xyz)


def near(a, b):
    # The maintained GM recovery policy's player-destination tolerance.
    return bool(a and b and a[0] == b[0] and math.dist(a[1], b[1]) <= 7)


def own_point(world, actions):
    own = world["self"]
    position=actions.get("position") or {}
    if actions.get("motionUnconfirmed") or own.get("positionInferred") or int(position.get("revision",0))<=0:
        return None
    pos = point(position)
    if not own.get("mapKnown") or not pos or int(own.get("mapId", 0)) != pos[0]:
        return None
    return pos


def owner_goal(state, guid):
    goal = (state.get("checkpoint") or {}).get("data", {}).get("movement", {}).get("followGoal") or {}
    return (goal.get("kind") == "follow" and goal.get("active") is True
            and str(goal.get("selfGuid")) == str(guid) and str(goal.get("targetGuid")) == "3")


def named_offline(row, name):
    # English LANG_SUMMONING with LANG_OFFLINE. Only accept the intended player link.
    text = re.sub(r"\|c[0-9A-Fa-f]{8}|\|r", "", row.get("text", "")).strip()
    escaped = re.escape(name)
    target = rf"(?:\|Hplayer:{escaped}(?::[^|]*)?\|h\[{escaped}\]\|h|\[{escaped}\]|{escaped})"
    return (row.get("channel", 0) in (0,"CHANNEL_UNSPECIFIED") and str(row.get("senderGuid", 0)) == "0"
            and str(row.get("receiverGuid", 0)) in ("0", "87") and not row.get("language", 0)
            and not row.get("self") and
            re.fullmatch(rf"You are summoning {target} \(offline\)\.", text) is not None)


def wait_read(read, seconds=30):
    end = time.monotonic() + seconds
    while True:
        value = read()
        if value:
            return value
        if time.monotonic() >= end:
            raise ValueError("Waiting for a current observation; the prior operation is preserved")
        time.sleep(.25)


def confirmed_step(state, persist, name, action, settled, before=None):
    """Keep the original write. After its return, only its missing observations may resume."""
    past = state["steps"].get(name)
    if past and past["phase"] == "complete":
        return
    if past is None:
        if before:
            before()
        past = state["steps"][name] = dict(phase="reserved")
        persist()
        try:
            past["receipt"] = action()
        except Exception as error:
            past.update(phase="unconfirmed", reason=str(error))
            if hasattr(error, "gm_receipt"):
                past["receipt"] = error.gm_receipt
            persist()
            raise
        past["phase"] = "returned"
        persist()
    require(past["phase"] == "returned", f"{name} outcome {past['phase']}; no repeated write")
    proof = settled(past["receipt"])
    require(proof, f"{name} has no confirmed result; original receipt retained")
    past.update(phase="complete", proof=proof)
    persist()


class Recovery:
    def __init__(self, launcher, actor, operation, actors, gm_url):
        self.launcher, self.actor, self.op = launcher, actor, operation
        self.root = Path(actor["host"]["root"])
        self.buddy = load_launcher(self.root, "buddy")
        self.tools = load_launcher(self.root, "team-body")
        self.args = types.SimpleNamespace(profile=actor["native_profile"], character_guid=actor["guid"],
            character_name=actor["name"], rpc_port=actor["native_port"], **{
                key: Path(launcher.path_at(self.root, actor["native"][key])) if key in actor["native"] else None
                for key in ("binary", "config", "config_dir", "data_dir", "module_dir")})
        self.buddy.configure(self.args)
        self.body = self.tools.Body(actor["guid"], self.buddy, configured_core=self.tools.digest(self.buddy.BINARY))
        self.rpc = gm_tasks.task_rpc(f"http://127.0.0.1:{actor['native_port']}/rpc")
        def local_rpc(p):
            return gm_tasks.task_rpc(f"http://127.0.0.1:{p['native_port']}/rpc")
        if not gm_url:
            gm = next((p for p in actors if p["guid"] == 87 and p["host"]["id"] == actor["host"]["id"]), None)
            if gm:
                gm_url = f"http://127.0.0.1:{gm['native_port']}/rpc"
            else:
                rows = [p for p in gm_tasks.bindings(self.root) if str(p["guid"]) == "87" and p["name"] == "Lotharen"]
                urls = {p["rpc_url"] for p in rows}
                require(len(urls) == 1, "Choose the authenticated GM endpoint with --gm-rpc")
                gm_url = urls.pop()
        self.gm = gm_tasks.task_rpc(gm_url)
        self.peers = [(str(p["guid"]), local_rpc(p)) for p in actors
                      if p["guid"] not in (actor["guid"], 87) and p["host"]["id"] == actor["host"]["id"]]
        self.runner = launcher.Runner()

    def capture(self, folder, expected_sid):
        who = identity(self.rpc, self.actor["guid"])
        require(not expected_sid or who["sessionId"] == expected_sid, "Selected companion session changed")
        world, actions, party = current(self.rpc, who)
        group = roster(party)
        require_alive(world, "Logout recovery is only for a living companion; a dead body would be released")
        require(dict(group["members"]).get(who["characterGuid"]) == self.actor["name"]
                and dict(group["members"]).get("3") == "Joel"
                and any(str(p["guid"])=="3" and p.get("online") is True for p in party["group"]["members"]),
                "Selected companion or current owner changed")
        old = self.body.status()
        require(old["state"] == "trackedReady" and old["sessionId"] == who["sessionId"], "Owned launcher body changed")
        prior_operation=old.get("lifecycleOperation")
        require(not prior_operation or prior_operation.get("phase")=="complete", "Earlier lifecycle operation is unsettled")
        gm = identity(self.gm, 87)
        self.transport_config()
        self.chat_poll(dict(after_sequence="0",limit=1),latest_baseline=True)
        source = self.rpc.call("session.policy_source", who)
        state = self.rpc.call("session.policy_state", who)
        raw = source["source"].encode("utf-8")
        revision = files.sha(raw)
        require(all(s.get(k) == v for s in (source, state) for k, v in who.items())
                and source.get("revision") == state.get("revision") == revision and not state.get("swapping")
                and owner_goal(state, self.actor["guid"]), "Current Lua source and owner follow goal required")
        listener = self.launcher.chat_status(self.actor, self.runner)
        if listener["running"]:
            require(self.launcher.listener_bound(listener, self.actor, who["sessionId"])
                    and self.launcher.selection_matches(listener, self.actor["model"]), "Listener or selection changed")
        release = self.buddy.PID_FILE.parent / "runtime-release.json"
        prior = release_bytes(release)
        require("policyFile" in files.object_json(prior), "Existing selected release policy required")
        files.write(folder/"original-release.json", prior)
        files.write(folder/"owner.lua", raw)
        files.write(folder/"old-checkpoint.json", files.packed(state))
        files.write(folder/"old-actions.json", files.packed(actions))
        return dict(operationId=self.op, body=who, gm=gm, visit=str(world["visitRevision"]),
                    originalRoster=group, old=old, listener=listener["running"],
                    revision=revision, releaseSHA256=files.sha(prior), steps={})

    def anchor(self):
        w, a, _ = current(self.gm, self.state["gm"])
        goal = point(player(w, 3), True)
        if near(own_point(w, a), goal):
            return dict(visit=str(w["visitRevision"]), mapId=goal[0],
                        ownerPositionRevision=str(player(w, 3)["positionRevision"]))

    def chat_poll(self, args, *, latest_baseline=False, deadline=None):
        params = dict(afterSequence=args["after_sequence"], limit=args["limit"])
        if not latest_baseline:
            params["sessionId"] = self.gm_chat
        result = self.gm.call("buddy-chat.poll", params)
        if latest_baseline:
            require(isinstance(result.get("sessionId"), str) and result["sessionId"], "Current GM Chat required")
            gm_tasks._feedback_cursor(result)
            self.gm_chat = result["sessionId"]
        require(result.get("sessionId") == self.gm_chat, "GM Chat session changed")
        return result

    def transport_config(self):
        config_path = Path(gm_tasks.tools(self.root, 87, self.gm.url)["transportConfig"])
        return files.object_json(release_bytes(config_path))

    def gm_command(self, text, guard):
        self.gm_chat = None
        def before_write():
            if text==".summon "+self.actor["name"]:
                require(self.gm_chat, MISSING_SUMMON_CURSOR)
            guard()
        return gm_tasks.execute_command(self.gm, self.transport_config(), text, root=self.root,
            expected_session=self.state["gm"]["sessionId"], feedback_reader=self.chat_poll, final_authorise=before_write)

    def party_witness(self, online, wanted=None):
        target = self.state["body"]["characterGuid"]
        for guid, rpc in self.peers:
            if wanted and guid != wanted["guid"]:
                continue
            try:
                sid = identity(rpc, guid)
                party = rpc.call("buddy-party.state", {})
                if party.get("sessionId") != sid["sessionId"] or roster(party) != self.state["originalRoster"]:
                    continue
                row = next(p for p in party["group"]["members"] if str(p["guid"]) == target)
                if (row.get("online", False) is True) == online:
                    result=dict(guid=guid, sessionId=sid["sessionId"], revision=int(party["revision"]))
                    if not online:
                        w, _, _=current(rpc,sid)
                        result.update(visit=str(w["visitRevision"]),targetAbsent=not player(w,target))
                    return result
            except (OSError, ValueError, KeyError, StopIteration, gm_tasks.runtime.Error):
                continue

    def offline(self):
        self.body.startable(files.object_json(self.tools.private_read(self.body.path(self.op))))
        anchor = self.anchor()
        require(anchor and anchor["visit"] == self.state["steps"]["anchor"]["proof"]["visit"], "GM left the owner or World visit")
        world, _, _ = current(self.gm, self.state["gm"])
        if player(world, self.actor["guid"]):
            return None
        before = self.state["onlinePeer"]
        offline = self.party_witness(False, before)
        if offline and offline["guid"] == before["guid"] and offline["sessionId"] == before["sessionId"] and offline["revision"] > before["revision"]:
            return offline

    def stop(self):
        old = self.state["old"]
        require(self.body.status()["fingerprint"] == old["fingerprint"], "Selected body changed before logout")
        with files.locked(self.root/"data/self-edit", self.actor["guid"]):
            who = self.state["body"]
            latest = self.rpc.call("session.policy_state", who)
            require(all(latest.get(k) == v for k,v in who.items()) and latest.get("revision") == self.state["revision"]
                    and owner_goal(latest, self.actor["guid"]) and not latest.get("swapping"), "Accepted policy or intent changed before logout")
            files.write(self.folder/"logout-checkpoint.json", files.packed(latest))
            world, actions, _ = current(self.rpc,who)
            require_alive(world, "Companion is no longer observed alive; logout would release the body")
            files.write(self.folder/"logout-actions.json",files.packed(actions))
            return self.body.mutate("stop", dict(operationId=self.op, expectedFingerprint=old["fingerprint"]))

    def pin_and_start(self):
        wait_read(self.offline)
        # dev/buddy truncates its native log at startup. Retain the entire prior log.
        b, folder = self.buddy, self.folder
        old = self.state["old"]
        with os.fdopen(b.private_file(b.LOG_FILE, os.O_RDONLY), "rb") as log:
            stat = os.fstat(log.fileno())
            require((stat.st_dev,stat.st_ino)==(old["logDevice"],old["logInode"]), "Old native log changed")
            with os.fdopen(os.open(folder/"old-native.log",os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600),"wb") as archive:
                shutil.copyfileobj(log, archive)
                archive.flush();os.fsync(archive.fileno())
        release = b.PID_FILE.parent/"runtime-release.json"
        prior = release_bytes(release)
        require(files.sha(prior) == self.state["releaseSHA256"], "Selected release changed during recovery")
        revision = self.state["revision"]
        require(files.sha(files.read(folder/"owner.lua")) == revision, "Captured policy changed")
        selected = files.object_json(prior)
        selected.update(policyFile=str(folder/"owner.lua"), policyRevision=revision, policySHA256=revision)
        files.write(release, files.packed(selected))
        b.configure(self.args)
        # This launcher process serializes selected bodies. Supply the same
        # configured auth endpoint as the ordinary dev/companions native start.
        env=self.actor["native_env"]
        original={key:os.environ.get(key) for key in env}
        try:
            os.environ.update(env)
            return self.body.mutate("start", dict(operationId=self.op, stopReceiptRef=self.op))
        finally:
            for key, value in original.items():
                if value is None:os.environ.pop(key,None)
                else:os.environ[key]=value

    def confirm(self):
        who = self.state["newBody"]
        world, a, party = current(self.rpc, who)
        gmworld, ga, _ = current(self.gm, self.state["gm"])
        require(str(gmworld["visitRevision"]) == self.state["steps"]["anchor"]["proof"]["visit"], "GM changed visit after summoning")
        if roster(party) != self.state["originalRoster"]:
            return None
        their_gm, their_owner = point(player(world,87),True), point(player(world,3),True)
        gm_target, gm_owner = point(player(gmworld,self.actor["guid"]),True), point(player(gmworld,3),True)
        state = self.rpc.call("session.policy_state", who)
        require(state.get("revision") == self.state["revision"] and all(state.get(k)==v for k,v in who.items()), "Restart loaded a different own source/body")
        if not (near(own_point(world,a),their_owner) and near(own_point(gmworld,ga),gm_target)
                and their_owner[0]==gm_target[0] and near(gm_target,gm_owner) and owner_goal(state,self.actor["guid"])
                and a.get("reason") in ("following_formation","within_follow_formation","within_personal_follow_space")):
            return None
        reciprocal="87"
        if not near(their_gm,their_owner):
            # An invisible GM can still summon. Accept an actual reciprocal
            # sighting by the original party member who saw the old body leave.
            p=self.state["offlinePeer"]
            if not p.get("targetAbsent") or not near(point(player(world,p["guid"]),True),their_owner):
                return None
            rpc=dict(self.peers)[p["guid"]]
            pw, pa, pg=current(rpc,dict(sessionId=p["sessionId"],characterGuid=p["guid"]))
            if (str(pw["visitRevision"])!=p["visit"] or roster(pg)!=self.state["originalRoster"]
                    or not near(point(player(pw,who["characterGuid"]),True),own_point(pw,pa))
                    or not near(point(player(pw,3),True),own_point(pw,pa))):
                return None
            reciprocal=p["guid"]
        return dict(newVisit=str(world["visitRevision"]),gmVisit=str(gmworld["visitRevision"]),ownerGuid="3",
                    reciprocalGuid=reciprocal,gmSawSelf=True,ownerSeenByBoth=True,ordinaryFollow=a["reason"])

    def run(self, folder, state, save):
        self.folder,self.state = folder,state
        def anchor_command():
            require(self.body.status()["fingerprint"]==state["old"]["fingerprint"],"Selected body changed before recovery")
            current_anchor = self.anchor()
            if current_anchor:
                return dict(alreadyBesideOwner=True)
            return self.gm_command(".appear Joel", lambda: require(identity(self.gm,87)==state["gm"],"GM body changed"))
        def anchored(r):
            require(r.get("alreadyBesideOwner") or r.get("commandTransportWritten") is True, "GM appearance unresolved")
            return wait_read(self.anchor)
        def stop_chat():
            if state["listener"]:
                listener = self.launcher.chat_status(self.actor, self.runner)
                require(self.launcher.listener_bound(listener,self.actor,state["body"]["sessionId"]), "Listener body changed before stop")
                self.runner.run(self.launcher.with_command(self.launcher.commands(self.actor)["conversation"],"stop"), self.actor)
            return dict(wasRunning=state["listener"])
        def check_stopped(r):
            return self.launcher.wait_chat(self.actor,self.runner,False)["running"] is False
        def summon_guard():require(self.offline(), "Fresh offline and owner anchor required before summon")
        def observe_offline():state["offlinePeer"]=wait_read(self.offline)
        def summon_reply(r):
            require(r.get("commandTransportWritten") is True, "Original named summon was refused or is unconfirmed")
            feedback=r.get("feedback") or {}
            require(not feedback.get("cursorLost") and feedback.get("chatSessionId"), "Original GM feedback window unavailable")
            name=self.actor["name"]
            found=next((m for m in feedback.get("systemMessages",[]) if named_offline(m,name)),None)
            if found:return dict(sequence=found["sequence"],offlineName=name)
            self.gm_chat=feedback["chatSessionId"]
            cursor=feedback["afterSequence"]
            def later():
                nonlocal cursor
                page=self.chat_poll(dict(after_sequence=cursor,limit=256))
                require(not page.get("cursorLost"), "Original GM feedback expired; no command replay")
                for m in page.get("messages",[]):
                    if int(cursor)<int(m["sequence"]) and named_offline(m,name):
                        return dict(sequence=m["sequence"],offlineName=name)
                cursor=page.get("nextSequence",cursor)
            return wait_read(later)
        def start_ready(r):
            require(r.get("outcome")=="started","Same-profile start unresolved")
            who=identity(self.rpc,self.actor["guid"])
            require(who["sessionId"]==r.get("sessionId") and who!=state["body"],"Receiving body is not the new session")
            src=self.rpc.call("session.policy_source",who)
            require(all(src.get(k)==v for k,v in who.items()) and src.get("revision")==state["revision"]
                    and files.sha(src["source"].encode())==state["revision"],"Restart policy differs from captured bytes")
            state["newBody"]=who
            return who
        def chat_start():
            if not state["listener"]:return dict(wasRunning=False)
            planned=self.launcher.commands(self.actor)
            argv=self.launcher.with_command(planned["run"],"run")
            for p in self.actor.get("roster",[]):
                argv+=["--party-agent",f"{p['name']}:{p['guid']}"]
            return dict(pid=self.runner.spawn(argv,self.actor,folder.parent.parent/"converse.log"))
        def chat_ready(r):
            if not state["listener"]:return True
            return self.launcher.wait_chat(self.actor,self.runner,True,state["newBody"]["sessionId"])["running"]
        def step(name, action, confirm, before=None):
            confirmed_step(state,save,name,action,confirm,before)
        step("anchor",anchor_command,anchored)
        step("listenerStop",stop_chat,check_stopped)
        step("logout",self.stop,lambda r: all(r.get(k) is True for k in
             ("normalLogoutObserved","oldPidGone","rpcClosed","sessionContainersGone")))
        previous=state["steps"].get("summon",{})
        receipt=previous.get("receipt") or {}
        if (previous.get("phase")=="returned" and receipt.get("completion")=="command_not_dispatched"
                and receipt.get("commandTransportWritten") is False and receipt.get("commandError")==MISSING_SUMMON_CURSOR):
            # A new invocation may continue this exact unentered step once a
            # cursor is available. Keep the original native failure receipt.
            self.chat_poll(dict(after_sequence="0",limit=1),latest_baseline=True)
            observe_offline()
            state.setdefault("unenteredSummons",[]).append(state["steps"].pop("summon"))
            save()
        step("summon",lambda:self.gm_command(".summon "+self.actor["name"],summon_guard),
             summon_reply,observe_offline)
        step("start",self.pin_and_start,start_ready,lambda:wait_read(self.offline))
        step("listenerStart",chat_start,chat_ready)
        step("verify",lambda:{},lambda _:wait_read(self.confirm))
        state["complete"]=True
        save()


def recover(launcher, actor, actors, operation_id=None, expected_sid=None, gm_url=None):
    op=str(uuid.UUID(operation_id)) if operation_id else str(uuid.uuid4())
    require(not operation_id or op==operation_id and uuid.UUID(op).version==4,"Canonical recovery UUID required")
    recovery=Recovery(launcher,actor,op,actors,gm_url)
    b=recovery.buddy
    with launcher.journal(actor) as (record,save_owner,base), os.fdopen(b.private_file(b.LOCK_FILE,os.O_RDWR|os.O_CREAT),"r+") as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        root=base/"recoveries"; files.private(root)
        old=record.get("ownerRecovery")
        if old and old!=op:
            previous=files.object_json(files.read(root/old/"receipt.json",gm_tasks.STATE_BYTES))
            require(previous.get("complete"),f"Existing recovery {old} is unsettled")
        folder=root/op; files.private(folder)
        path=folder/"receipt.json"
        if path.exists():
            state=files.object_json(files.read(path,gm_tasks.STATE_BYTES))
            require(state["body"]["characterGuid"]==str(actor["guid"]) and state["operationId"]==op
                    and (not expected_sid or state["body"]["sessionId"]==expected_sid),"Recovery body mismatch")
        else:
            state=recovery.capture(folder,expected_sid)
            recovery.state=state
            state["onlinePeer"]=recovery.party_witness(True)
            require(state["onlinePeer"],"An online peer in the original roster must witness this logout")
            files.write(path,files.packed(state))
        if not state.get("complete"):
            save_owner(ownerRecovery=op)
            try:
                recovery.run(folder,state,lambda:files.write(path,files.packed(state)))
            except Exception as error:
                raise ValueError(f"Recovery {op} preserved in {path}: {error}") from None
        if record.get("ownerRecovery")==op:
            restored=state["steps"]["listenerStart"]["receipt"]
            save_owner(phase="running",sessionId=state["newBody"]["sessionId"],
                       **({"childPid":restored["pid"]} if state["listener"] else {}))
        return dict(operationId=op,complete=state.get("complete",False),oldSessionId=state["body"]["sessionId"],
                    newSessionId=state.get("newBody",{}).get("sessionId"),evidence=state["steps"]["verify"]["proof"])
