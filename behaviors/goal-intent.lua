-- A durable purpose above the existing encounter/task stack. This module
-- requests planning; it never chooses a target, route or gameplay action.
local M={}
local state={version=1}
local observation,local_session
local function text(v,n) return type(v)=="string" and #v>0 and #v<=n end
local function guid(v)
    if not text(v,20) or byte_at(v,1)==48 then return false end
    for i=1,#v do local c=byte_at(v,i);if c<48 or c>57 then return false end end
    return #v<20 or v<="18446744073709551615"
end
local function digest(v)
    if not text(v,64) or #v~=64 then return false end
    for i=1,#v do local c=byte_at(v,i);if not (c>=48 and c<=57 or c>=97 and c<=102) then return false end end
    return true
end
local function completion(v)
    if v==nil then return true end
    if type(v)~="table" or v.kind~="observed_deaths" then return false end
    local count=0
    for _,name in ipairs({"targetGuids","creatureEntries"}) do
        local rows=v[name] or {};if type(rows)~="table" then return false end
        local seen={}
        for index,id in pairs(rows) do
            if type(index)~="number" or index%1~=0 or index<1 or index>#rows or seen[id] then return false end
            if name=="targetGuids" and not guid(id) or name=="creatureEntries" and
               (type(id)~="number" or id%1~=0 or id<=0 or id>4294967295) then return false end
            seen[id]=true;count=count+1
        end
    end
    return count>0 and count<=256
end
local function bound(g,o)
    return o and g.sessionId==o.sessionId and g.selfGuid==o.selfGuid and guid(o.visitId)
end
local function request(g,reason)
    g.serial=(g.serial or 0)+1
    g.plannerRequest={id="goal:"..g.id..":"..g.serial,reason=reason}
    g.phase="planning"
end
local function forwarded(event,value)
    return {kind="command",value=value,sequence=event.sequence,clock=event.clock}
end
local function terminal(g) return g.phase=="cancelled" or g.phase=="complete" or g.phase=="body_changed" end
local function same_party_context(a,b)
    if type(a)~="table" or type(b)~="table" then return false end
    for id,reason in pairs(a) do if b[id]~=reason then return false end end
    for id in pairs(b) do if a[id]==nil then return false end end
    return true
end
local function child_view(g,out)
    return g.child and (g.child.kind=="objective" and out.leadObjective or g.child.kind=="spell" and out.spellInvocation or
        g.child.kind=="engage" and out.engageIntent or out.task)
end
local internal_cleanup={}
local function cleanup(event,g)
    if not g.child then return end
    local engage=g.child.kind=="engage"
    local child=forwarded(event,{task=g.child.dungeon and "cancel_plan" or engage and "engage" or g.child.kind=="spell" and "cancel_spell_request" or "cancel_task",id=g.child.id,
        cancel=engage or nil,expectedCommandSequence=g.child.commandSequence,expectedRunId=g.child.dungeon,
        sessionId=g.sessionId,selfGuid=g.selfGuid,visitId=g.visitId})
    if g.child.dungeon then child.origin=internal_cleanup end
    return child
end
-- A wipe sends the party back to the instance entrance. Remember where the
-- leader last stood alive and out of combat on this map. After the death is
-- recovered and every online member stands alive again, walk back there with
-- the ordinary go_to task before asking for a new plan, so ground the party
-- already cleared is not replanned from the entrance.
local wipe_return_yards=25
local function finite(n) return type(n)=="number" and n==n and n-n==0 end
local function point(v)
    return type(v)=="table" and finite(v.mapId) and v.mapId%1==0 and v.mapId>=0 and finite(v.x) and finite(v.y) and finite(v.z)
end
local function standing(o,id)
    local p=(o.players or {})[id]
    if p and p.present==true and p.aliveKnown==true and p.alive==true and p.mapKnown==true and p.mapId==o.mapId then return p end
end
local function party_standing(o)
    local group=(o.party or {}).group
    if type(group)~="table" or group.known~=true then return false end
    for _,member in ipairs(group.inGroup==true and group.members or {}) do
        if member.online~=false and not standing(o,member.guid) then return false end
    end
    return true
end
-- Every online member dead: a wipe, not one fallen member. A member seen dead
-- who then leaves the observation (released to the graveyard outside) still
-- counts; one seen standing again does not.
local function party_members(o,self_guid)
    local group=(o.party or {}).group
    if type(group)~="table" or group.known~=true then return end
    return group.inGroup==true and group.members or {{guid=self_guid}}
end
local function note_dead(g,o)
    g.deadSeen=type(g.deadSeen)=="table" and g.deadSeen or {}
    for id,p in pairs(o.players or {}) do
        if guid(id) and p.present==true and p.aliveKnown==true then g.deadSeen[id]=p.alive==false or nil end
    end
end
local function party_dead(g,o)
    local members=party_members(o,g.selfGuid)
    if not members then return false end
    for _,member in ipairs(members) do
        local p=(o.players or {})[member.guid]
        local dead=p and p.present==true and p.aliveKnown==true and p.alive==false or
            not (p and p.present==true) and (g.deadSeen or {})[member.guid]==true
        if member.online~=false and not dead then return false end
    end
    return true
end
local function wipe_return(event,g,o)
    if not bound(g,o) or not finite(o.mapId) then return end
    local recovery=o.recovery or {}
    note_dead(g,o)
    if guid(recovery.deathEpoch) and recovery.deathEpoch~=g.deathEpoch then
        -- A death this goal has not handled: keep the point from before it
        -- and the pull it interrupted until the rest of the party is seen.
        g.deathEpoch=recovery.deathEpoch
        local pull=g.pullCommand
        g.wipePending={progress=g.progress,pull=pull and g.child and g.child.id==pull.id and pull or nil}
        g.resumeDue=nil
    end
    if g.wipePending then
        if party_dead(g,o) then
            -- A wipe: walk back, then the interrupted pull resumes by itself.
            g.wipeReturn=g.wipePending.progress
            g.wipeResume=g.wipePending.pull or g.wipeResume
            g.wipePending=nil
        elseif standing(o,g.selfGuid) then
            -- Revived where it fell while the party lived: no wipe, no return.
            g.wipePending=nil
        end
    end
    local self=standing(o,g.selfGuid)
    local placed=self and recovery.active~=true and self.positionKnown==true and self.positionInferred~=true and
        finite(self.x) and finite(self.y) and finite(self.z) and self.combatKnown==true and self.inCombat~=true
    local r=g.wipeReturn
    local function resume()
        local c=g.wipeResume
        g.wipeResume,g.resumeDue=nil,nil
        if type(c)~="table" or not guid(o.visitId) then return end
        local again={}
        for k,v in pairs(c) do again[k]=v end
        g.wipeSerial=(g.wipeSerial or 0)+1
        again.id="resume-"..g.deathEpoch.."-"..g.wipeSerial
        again.visitId=o.visitId
        local prior=g.child and cleanup(event,g) or nil
        g.lastPlannerRequest=g.plannerRequest or g.lastPlannerRequest
        g.plannerRequest=nil;g.phase="awaiting_child_observation";g.visitId=o.visitId
        g.child={id=again.id,kind=g.resumeKind or "engage",commandSequence=event.sequence,resumed=true}
        g.pullCommand=again
        return forwarded(event,again),prior
    end
    if not r and g.resumeDue and g.wipeResume then
        if not placed or not party_standing(o) then return end
        return resume()
    end
    if r then
        if not placed or o.mapId~=r.mapId or not party_standing(o) then return end
        g.wipeReturn=nil
        local dx,dy,dz=self.x-r.x,self.y-r.y,self.z-r.z
        if dx*dx+dy*dy+dz*dz<=wipe_return_yards*wipe_return_yards then
            if g.wipeResume then return resume() end
            return
        end
        g.wipeSerial=(g.wipeSerial or 0)+1
        local id="wipe-return-"..g.deathEpoch.."-"..g.wipeSerial
        local prior=g.child and cleanup(event,g) or nil
        g.lastPlannerRequest=g.plannerRequest or g.lastPlannerRequest
        g.plannerRequest=nil;g.phase="awaiting_child_observation";g.visitId=o.visitId
        g.child={id=id,kind="task",commandSequence=event.sequence,wipeReturn=true}
        return forwarded(event,{task="go_to",id=id,sessionId=g.sessionId,selfGuid=g.selfGuid,visitId=o.visitId,
            mapId=r.mapId,x=r.x,y=r.y,z=r.z,arrivalDistance=3}),prior
    end
    if placed then g.progress={mapId=o.mapId,x=self.x,y=self.y,z=self.z} end
end
-- A whole instance is an explicit owner commission. A standalone
-- clear_area, even one using the same ID, never commissions another plan.
function M.instance()
    local g=state.goal
    if g and g.instance and g.phase=="playing" then return g end
end
-- Keep actual deaths across an attested handoff, never an old living
-- sighting. The original body and visit remain attached to every proof.
local function carry_deaths(g)
    local run=g.instance
    for entry,w in pairs(g.observedCreatureEntries or {}) do
        if w.sessionId==g.sessionId and w.visitId==g.visitId and w.targetGuid==(g.seenBodies or {})[entry] then
            run.carried=run.carried or {}
            run.carried[entry]={sessionId=g.sessionId,visitId=g.visitId,targetGuid=w.targetGuid,runId=g.id}
        end
    end
    g.completionVisit=nil;g.seenBodies={}
end
local function roster(group)
    local ids={}
    for _,m in ipairs(group.members or {}) do
        if not guid(m.guid) or ids[m.guid] then return end
        ids[m.guid]=true
    end
    if ids[group.leaderGuid] then return ids end
end
local function adjacent(a,b)
    return guid(a) and guid(b) and tonumber(a)<9007199254740991 and tonumber(b)==tonumber(a)+1
end
local function current_visit(g)
    local r=g.instance.recovery
    return r and (r.inside or r.outside) or g.visitId
end
-- A released ghost is still on the same assignment. Bind each edge of
-- the trip to this body's death, its own queried corpse and a normal entry.
-- No movement proposal, acknowledgement alone or elapsed time proves life.
local function corpse_return(g,o,group,known,visit)
    local run=g.instance
    local r=run.recovery
    local facts=o.recovery or {}
    local me=(o.players or {})[g.selfGuid]
    if not visit or not finite(o.mapId) then return end
    if guid(facts.deathEpoch) and facts.deathEpoch~=r.epoch then return false end
    if known and not same_party_context(run.roster,roster(group)) then return false end
    if o.mapId~=run.mapId then
        if r.inside or not adjacent(g.visitId,visit) or r.exteriorMap and o.mapId~=r.exteriorMap or
           facts.deathEpoch~=r.epoch or facts.releaseAttempted~=true or facts.releaseWritten~=true or
           facts.aliveObserved==true or standing(o,g.selfGuid) then return false end
        -- The graveyard world can load before the ghost flag arrives.
        -- Pin that edge for scoped stops, without accepting a query,
        -- crediting a kill or resuming a child on this observation.
        if facts.ghostObserved~=true then
            if r.outside and not r.awaitingGhost or not me or me.present~=true or me.mapKnown~=true or
               me.mapId~=o.mapId or me.aliveKnown~=true or me.alive~=false or
               me.healthKnown~=true or (me.health or 0)~=0 then return false end
            r.outside,r.exteriorMap,r.awaitingGhost=visit,o.mapId,true
            run.phase="waiting_for_ghost"
            return
        end
        r.outside,r.exteriorMap,r.awaitingGhost=visit,o.mapId,nil
        run.phase="returning_to_instance"
        if facts.corpseQueryKnown==true and facts.corpseFound==true then
            local loc=facts.corpseLocation or {}
            if facts.corpseMapId~=run.mapId or not guid(facts.corpseQueryRevision) or
               loc.known~=true or loc.mapKnown~=true or loc.mapId~=o.mapId or
               r.query and r.query~=facts.corpseQueryRevision then return false end
            r.query=facts.corpseQueryRevision
        end
        return
    end
    if r.outside then
        if not adjacent(r.outside,visit) or not r.query or facts.deathEpoch~=r.epoch or facts.corpseMapId~=run.mapId or
           facts.corpseEntryAttempted~=true or facts.corpseEntryWritten~=true or facts.corpseEntryUnknown==true or
           not r.inside and facts.corpseQueryRevision~=r.query and facts.corpseEntryDestinationObserved~=true then return false end
        r.inside=visit;run.phase="waiting_for_life"
    elseif visit~=g.visitId then return false end
    if not known or facts.deathEpoch~=r.epoch or facts.aliveObserved~=true or not standing(o,g.selfGuid) or
       me.healthKnown~=true or not finite(me.health) or me.health<=0 then return end
    if r.inside then
        carry_deaths(g)
        run.returnFrom=g.visitId
        g.visitId=visit
        run.returns=(run.returns or 0)+1
        run.regroup=true;run.regroupSince=nil
    end
    run.recovery=nil
    return true
end
local function instance_scope(g,o,tasks)
    local run=g.instance
    if not o or not run then return end
    local group=(o.party or {}).group or {}
    if not o.selfGuid or not o.sessionId then return end
    if o.selfGuid~=g.selfGuid or
       group.known==true and (group.inGroup~=true or guid(group.groupGuid) and group.groupGuid~=run.groupGuid or
       guid(group.leaderGuid) and group.leaderGuid~=g.selfGuid) then return false end
    if o.sessionId~=g.sessionId then
        -- Only a matching restored self-relog can rebind this purpose.
        if run.recovery or not tasks or not tasks.rebind_instance(g,o) then return false end
        carry_deaths(g)
        g.sessionId=o.sessionId;g.visitId=nil
        run.relogs=run.relogs+1
    end
    local visit=guid(o.visitId) and o.visitId or nil
    local known=group.known==true and group.leaderGuid==g.selfGuid and group.groupGuid==run.groupGuid
    if run.recovery then return corpse_return(g,o,group,known,visit) end
    if o.mapId and o.mapId~=run.mapId then return false end
    g.visitId=g.visitId or visit
    if visit and visit~=g.visitId then return false end
    if not visit or o.mapId~=run.mapId then return end
    if known and run.regroup and not same_party_context(run.roster,roster(group)) then return false end
    local me=(o.players or {})[g.selfGuid]
    local facts=o.recovery or {}
    if g.phase=="playing" and me and me.present==true and me.mapKnown==true and me.mapId==run.mapId and
       me.aliveKnown==true and me.alive==false and me.healthKnown==true and (me.health or 0)==0 and
       guid(facts.deathEpoch) and facts.aliveObserved~=true and run.roster and (not known or same_party_context(run.roster,roster(group))) then
        run.recovery={epoch=facts.deathEpoch}
        run.order=nil
        run.phase="recovering"
        return
    end
    return known or nil
end

local function observed_completion(g,o)
    if not g.completion or terminal(g) or g.completionObserved or not bound(g,o) then return false end
    if g.completionVisit~=o.visitId then
        g.completionVisit=o.visitId;g.observedDeaths={};g.seenBodies={};g.completionWitnessLimited=nil
        if not g.instance or not g.observedCreatureEntries then g.observedCreatureEntries={} end
    end
    local required={}
    for _,entry in ipairs(g.completion.creatureEntries or {}) do required[entry]=true end
    if g.instance then
        -- A live contradiction overrides an earlier death of that boss.
        for id,npc in pairs(o.targets or {}) do
            if required[npc.entry] and guid(id) and npc.present==true and npc.mapKnown==true and
               npc.mapId==o.mapId and npc.aliveKnown==true and npc.alive==true then
                local key=tostring(npc.entry)
                g.observedCreatureEntries[key]=nil;g.seenBodies[key]=id
                if g.instance.carried then g.instance.carried[key]=nil end
            end
        end
    end
    for id,npc in pairs(o.targets or {}) do
        local key=tostring(npc.entry)
        if guid(id) and npc.present==true and npc.mapKnown==true and npc.mapId==o.mapId and required[npc.entry] and not g.observedCreatureEntries[key] then
            -- One retained living body per criterion, never every actor with
            -- that template. Missing/stale sighting does not retire its proof.
            if npc.aliveKnown==true and npc.alive==true then
                if not g.seenBodies[key] then g.seenBodies[key]=id
                elseif g.seenBodies[key]~=id then g.completionWitnessLimited=true end
            end
            if npc.aliveKnown==true and npc.alive==false and g.seenBodies[key]==id then
                g.observedCreatureEntries[key]={targetGuid=id,visitId=o.visitId,sessionId=g.instance and g.sessionId or nil}
            end
        end
    end
    for _,id in ipairs(g.completion.targetGuids or {}) do
        local npc=(o.targets or {})[id]
        if npc and npc.mapKnown==true and npc.mapId==o.mapId and npc.aliveKnown==true and npc.alive==false then g.observedDeaths[id]=true end
    end
    for _,id in ipairs(g.completion.targetGuids or {}) do if not g.observedDeaths[id] then return false end end
    for _,entry in ipairs(g.completion.creatureEntries or {}) do if not g.observedCreatureEntries[tostring(entry)] then return false end end
    g.completionObserved=true;g.plannerRequest=nil;g.phase=g.child and "completing" or "complete"
    return true
end
function M.on_event(event,child_kind,tasks)
    if event.origin==internal_cleanup then return false end
    if event.kind=="encounter_observation" then
        observation=event.value;state.sequence=event.sequence
        local g=state.goal
        if g and g.instance then
            if terminal(g) then return false end
            local current=instance_scope(g,observation,tasks)
            g.instance.scopeKnown=current==true
            if current==false then
                g.phase="body_changed";g.instance.phase="instance_scope_changed"
                return false,cleanup(event,g)
            end
            if not current and g.phase~="completing" and g.observedCreatureEntries and
               observation and observation.selfGuid==g.selfGuid and observation.sessionId==g.sessionId and
               observation.mapId==g.instance.mapId then
                -- A missing party read cannot grant positive credit. A
                -- directly observed live boss still disproves a kill.
                for _,npc in pairs(observation.targets or {}) do
                    local key=tostring(npc.entry)
                    if g.observedCreatureEntries[key] and npc.present==true and npc.mapKnown==true and
                       npc.mapId==g.instance.mapId and npc.aliveKnown==true and npc.alive==true then
                        g.observedCreatureEntries[key]=nil;g.seenBodies[key]=nil
                        if g.instance.carried then g.instance.carried[key]=nil end
                    end
                end
            end
            if g.phase=="completing" then
                -- A return to life during cleanup contradicts the proof.
                -- Keep the original release in custody. Never count a
                -- disputed kill or use it to authorize another command.
                for _,npc in pairs((observation or {}).targets or {}) do
                    local key=tostring(npc.entry)
                    if g.observedCreatureEntries[key] and npc.present==true and npc.mapKnown==true and
                       npc.mapId==g.instance.mapId and npc.aliveKnown==true and npc.alive==true then
                        g.observedCreatureEntries[key]=nil;g.completionObserved=nil
                        g.phase="cancelled";g.instance.phase="completion_contradicted"
                        break
                    end
                end
                return false
            end
            if current and observed_completion(g,observation) then
                g.instance.phase="objectives_observed"
                return false,cleanup(event,g)
            end
            return false
        end
        if g and observation and (text(observation.sessionId,128) and observation.sessionId~=g.sessionId or
           guid(observation.selfGuid) and observation.selfGuid~=g.selfGuid) then g.phase="body_changed";g.plannerRequest=nil end
        if g and observed_completion(g,observation) then return false,cleanup(event,g) end
        if g and not terminal(g) and g.phase~="completing" then
            local child,prior=wipe_return(event,g,observation)
            if child then return false,child,prior end
        end
        return false
    end
    local v=event.kind=="command" and event.value
    local active=M.instance()
    local order=active and active.instance.order
    local receipt=event.receipt
    local p=receipt and receipt.payload
    if order and p and p.policy_request_id==order.id and p.capability=="send_party_message" and not order.outcome then
        -- Only a positively unentered write can be considered again.
        order.outcome=receipt.outcome=="not_dispatched" and p.transport_written==false and "unsent" or "held"
    end
    if not active and state.goal and state.goal.instance and state.goal.phase=="completing" then active=state.goal end
    -- The checkpoint can load before the first World observation. A
    -- matching stop must still fence both that session and the attested
    -- restoration candidate before it can start.
    if active and type(v)=="table" and v.goalId==active.id and
       (v.task=="goal_stop" or v.task=="goal_handoff" and text(v.reason,256) or
        v.task=="goal_feedback" and text(v.feedbackId,80) and guid(v.feedbackSequence) and guid(event.sequence)) and
       v.originalRequestRef==active.originalRequestRef and v.selfGuid==active.selfGuid and
       v.sessionId==(local_session or active.sessionId) and
       (v.visitId==nil or active.sessionId==v.sessionId and v.visitId==current_visit(active)) and
       (active.sessionId==v.sessionId or tasks and tasks.rebind_instance(active,v)) then
        active.phase="cancelled";active.instance.phase=v.task=="goal_stop" and "owner_stop" or "owner_handoff"
        return true,cleanup(event,active)
    end
    if active and type(v)=="table" and tasks and
       (v.task=="cancel_task" or v.task=="resume_follow" or tasks.supports(v.task)) and
       (v.expectedRunId~=nil and v.expectedRunId~=active.id or v.sessionId~=nil and v.sessionId~=(local_session or active.sessionId) or v.selfGuid~=nil and v.selfGuid~=active.selfGuid or
        v.visitId~=nil and v.visitId~=current_visit(active)) then return true end
    if active and type(v)=="table" and tasks and tasks.instance_override(active,v) then
        active.phase="cancelled";active.instance.phase="owner_override"
        return false,cleanup(event,active)
    end
    if type(v)~="table" or (v.task~="goal_intent" and v.task~="goal_plan" and v.task~="goal_stop" and v.task~="goal_handoff" and v.task~="goal_planner_result" and v.task~="goal_feedback") then return false end
    if v.task=="goal_intent" then
        local old=state.goal
        if old and (not terminal(old) or old.id==v.id and old.sessionId==v.sessionId and old.selfGuid==v.selfGuid) or
           not text(v.id,80) or not text(v.originalRequestRef,1024) or not digest(v.originalRequestSHA256) or not text(v.purpose,4096) or
           not text(v.sessionId,128) or not guid(v.selfGuid) or not bound(v,observation) then return true end
        if not completion(v.completion) then return true end
        local run
        if v.clearArea~=nil then
            if v.visitId~=nil and v.visitId~=observation.visitId or not v.completion or #(v.completion.creatureEntries or {})==0 or #(v.completion.targetGuids or {})>0 or
               not tasks or not tasks.instance_order then return true end
            run=tasks.instance_order(v,observation)
            if not run then return true end
        end
        state.previousGoal=old
        state.goal={id=v.id,originalRequestRef=v.originalRequestRef,originalRequestSHA256=v.originalRequestSHA256,purpose=v.purpose,sessionId=v.sessionId,
            selfGuid=v.selfGuid,completion=v.completion,visitId=observation.visitId}
        if run then
            run.roster=roster(observation.party.group)
            state.goal.instance=run;state.goal.serial=1;state.goal.phase="playing"
        else request(state.goal,"initial_purpose") end
        return true
    end
    local g=state.goal
    if not g or v.goalId~=g.id or v.originalRequestRef~=g.originalRequestRef or v.sessionId~=g.sessionId or
       v.selfGuid~=g.selfGuid or not bound(g,observation) then return true end
    -- The instance owner controls and their scope were handled above.
    -- No delayed planner reply can make a second child of this run.
    if g.instance then return true end
    if v.task=="goal_stop" then
        if g.phase=="cancelled" then return true end
        g.phase="cancelled";g.plannerRequest=nil
        return true,cleanup(event,g)
    end
    if terminal(g) or g.phase=="completing" then return true end
    if v.task=="goal_feedback" then
        if not text(v.feedbackId,80) or not guid(v.feedbackSequence) or not guid(event.sequence) then return true end
        local old=g.feedback
        -- The caller's inbox counter is identity, not native queue ordering.
        -- Legacy feedback has no commandSequence; retain it without allowing
        -- its unrelated counter domain to veto a later native command.
        if old and old.commandSequence and (#event.sequence<#old.commandSequence or
           #event.sequence==#old.commandSequence and event.sequence<=old.commandSequence) then return true end
        if old and old.id==v.feedbackId and old.sequence==v.feedbackSequence then
            old.commandSequence=event.sequence
            return true
        end
        g.lastPlannerRequest=g.plannerRequest or g.lastPlannerRequest
        g.feedback={id=v.feedbackId,sequence=v.feedbackSequence,commandSequence=event.sequence}
        request(g,"external_owner_feedback")
        return true
    end
    if v.task=="goal_planner_result" then
        if g.plannerRequest and g.plannerRequest.id==v.plannerRequestId and v.outcome=="returned" then
            g.lastPlannerRequest=g.plannerRequest;request(g,"planner_returned_without_lua_plan")
        end
        return true
    end
    if v.task=="goal_handoff" then
        if not g.plannerRequest and text(v.reason,256) then request(g,v.reason) end
        -- An explicit handoff withdraws this goal's standing engage producer.
        -- Other task/spell custody remains until normal replacement/cleanup.
        return true,text(v.reason,256) and g.child and g.child.kind=="engage" and cleanup(event,g) or nil
    end
    local p,c=g.plannerRequest,v.command
    if p and v.plannerRequestId==p.id and v.continueChild==true and g.child then
        -- A new explicit continuation consumes the prior notice, not the child
        -- or its unresolved operation. A still-blocked child may request one
        -- fresh plan on its next observed view.
        g.child.plannerNotice=nil
        g.lastPlannerRequest=p;g.plannerRequest=nil;g.phase="playing";return true
    end
    if not p or v.plannerRequestId~=p.id then return true end
    local refused=(type(c)~="table" or not text(c.task,80) or not text(c.id,80)) and "malformed_command" or
       (c.task=="goal_plan" or c.task=="goal_intent" or c.task=="goal_stop" or c.task=="goal_handoff" or c.task=="goal_planner_result" or c.task=="goal_feedback") and "nested_goal_command" or
       c.sessionId~=nil and c.sessionId~=g.sessionId and "session_mismatch" or c.selfGuid~=nil and c.selfGuid~=g.selfGuid and "self_mismatch" or
       c.visitId~=nil and c.visitId~=(observation or {}).visitId and "visit_mismatch" or nil
    if refused then
        -- The planner is told why its answer was not used, with the current
        -- visit, instead of the request staying open with no reply.
        g.lastPlannerRequest=p
        g.lastRejectedChild={id=text(type(c)=="table" and c.id,80) and c.id or "invalid",task=text(type(c)=="table" and c.task,80) and c.task or "invalid",
            commandSequence=event.sequence,reason=refused,currentVisitId=guid((observation or {}).visitId) and observation.visitId or nil}
        request(g,"goal_plan_refused_"..refused);return true
    end
    -- Standalone callers historically supply their own child views/handlers.
    -- Keep that interface; the canonical session passes its actual resolver
    -- so unsupported commands cannot partly execute in that composition.
    local kind
    if child_kind then kind=child_kind(c)
    else kind=c.task=="lead_objective" and "objective" or c.task=="cast_spell" and "spell" or "task" end
    if not kind then
        g.lastPlannerRequest=p;g.lastRejectedChild={id=c.id,task=c.task,commandSequence=event.sequence}
        request(g,"unsupported_goal_child");return true
    end
    local prior=g.child and g.child.kind=="engage" and cleanup(event,g) or nil
    g.lastPlannerRequest=p;g.plannerRequest=nil;g.phase="awaiting_child_observation"
    g.child={id=c.id,kind=kind,commandSequence=event.sequence}
    if kind=="engage" or kind=="objective" then g.pullCommand=c;g.resumeKind=kind end
    return true,forwarded(event,c),prior
end
-- A child holding an UNKNOWN write waits in reconcile_<capability>.
local unknown_result={}
for _,cap in ipairs({"travel_to","plan_route_leg","move_body","stop_movement","melee_stop","acquire_idle_interaction",
    "release_interaction","instance_entry_status","notify_area_trigger","area_trigger_observation"}) do
    unknown_result["reconcile_"..cap]=true
end
function M.decorate(frame,o,out,child_retained)
    local g=state.goal
    if not g then
        if o and guid(o.selfGuid) and guid(o.visitId) and frame.session_id==o.sessionId and
           frame.input.kind=="encounter" and frame.input.observationSequence==state.sequence then
            out.goalIntent={available=true,phase="uncommissioned",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId}
        end
        return
    end
    if bound(g,o) and frame.input.kind=="encounter" and frame.session_id==g.sessionId and frame.input.observationSequence==state.sequence then
        local dead=out.deathRecovery
        if g.instance then
            -- Its bounded child is the leader plan, whose own task, boss
            -- step and movement receipt can each have a different ID.
        elseif (g.phase=="playing" or g.phase=="awaiting_child_observation") and type(dead)=="table" and
           dead.phase=="corpse_route_unavailable" and guid(dead.deathEpoch) and g.corpseRouteNotice~=dead.deathEpoch then
            -- Wake the planner once per death: the ghost cannot route to its
            -- corpse/entrance. The planner chooses GM recovery or another plan.
            g.corpseRouteNotice=dead.deathEpoch
            request(g,"self_corpse_route_unavailable")
        elseif g.phase=="playing" or g.phase=="awaiting_child_observation" then
            if g.visitId~=o.visitId then g.visitId=o.visitId;request(g,"visit_changed")
            else
                local child=child_view(g,out)
                if child and child.id==g.child.id and (g.child.kind~="engage" or child.commandSequence==g.child.commandSequence) then
                    g.phase="playing";g.child.observedPhase=child.phase
                    local readiness=g.child.kind=="objective" and child.partyReadiness
                    -- Continuing the same child is not a new party incident.
                    -- Rearm only after positive current context recovery.
                    if readiness and readiness.scopeKnown==true and readiness.requiresPlanner==false then
                        g.child.partyReadinessNotice=nil
                    end
                    if child.phase=="complete" or child.phase=="observed_guardians_defeated_pylon_unverified" or
                       g.child.kind=="spell" and (child.phase=="cast_receipt" or child.phase=="canceled_before_dispatch" or child.phase=="body_or_visit_changed") then
                        if g.child.wipeReturn and g.wipeResume then g.resumeDue=true
                        else request(g,g.child.wipeReturn and "wipe_return_arrived" or "child_finished_mission_unverified") end
                    elseif g.child.kind=="engage" and child.active==false then
                        request(g,"child_intent_retired")
                    elseif g.child.kind=="objective" and (child.partyReadiness or {}).requiresPlanner==true and
                       type(child.partyReadiness.context)=="table" and
                       not same_party_context(g.child.partyReadinessNotice,child.partyReadiness.context) then
                        g.child.partyReadinessNotice=child.partyReadiness.context
                        request(g,"child_party_context_needs_plan")
                    elseif (child.goalStatus=="blocked" or child.phase=="blocked") and g.child.plannerNotice~=child.phase then
                        g.child.plannerNotice=child.phase;request(g,"child_navigation_blocked")
                    elseif child.uncertain==true and unknown_result[child.phase] and g.child.plannerNotice~=child.phase then
                        -- The child keeps its UNKNOWN write and never replays it.
                        -- The planner decides on a distinct next press.
                        g.child.plannerNotice=child.phase;request(g,"child_result_unknown")
                    elseif g.child.kind=="objective" and g.child.plannerNotice~=child.phase and
                       (child.phase=="waiting_for_observed_pull_geometry" or child.phase=="waiting_for_alternative_pull_geometry" or
                        child.phase=="waiting_for_ranged_lane_change" or child.phase=="scope_changed" or
                        child.phase=="canceled" or child.phase=="superseded") then
                        g.child.plannerNotice=child.phase;request(g,"child_context_or_geometry_needs_plan")
                    elseif g.child.kind=="engage" and child.phase=="waiting_for_target_observation" then
                        -- An engage child whose target is absent from this visit's
                        -- current observation cannot progress. After a bounded wait
                        -- the goal raises a fresh plan instead of waiting forever.
                        local clock=frame.clock or {}
                        local now=clock.monotonicMs or clock.unixMs
                        if type(now)=="number" then
                            g.child.absentSince=g.child.absentSince or now
                            if now-g.child.absentSince>=15000 and g.child.plannerNotice~="engage_target_absent" then
                                g.child.plannerNotice="engage_target_absent"
                                request(g,"child_engage_target_absent")
                            end
                        end
                    elseif g.child.kind=="engage" and child.phase=="engage_requested" then
                        -- A native approach that never dispatches (for example a
                        -- creature-clearance route refusal) leaves the child in
                        -- engage_requested forever. Far approaches legitimately take
                        -- longer than any fixed bound, so the timer advances only
                        -- while the body is idle; a moving approach never trips it.
                        -- After a bounded idle wait the goal raises a fresh plan so
                        -- the captain can retarget.
                        local clock=frame.clock or {}
                        local now=clock.monotonicMs or clock.unixMs
                        local body=(o.players or {})[g.selfGuid]
                        local moving=body and body.moving==true or false
                        if type(now)=="number" and not moving then
                            g.child.requestedSince=g.child.requestedSince or now
                            if now-g.child.requestedSince>=20000 and g.child.plannerNotice~="engage_route_refused" then
                                g.child.plannerNotice="engage_route_refused"
                                request(g,"engage_route_refused")
                            end
                        else
                            g.child.requestedSince=now
                        end
                    else
                        g.child.absentSince=nil
                        g.child.requestedSince=nil
                        g.child.plannerNotice=nil
                    end
                elseif not ((g.child.wipeReturn or g.child.resumed) and g.phase=="awaiting_child_observation" and g.child.commandSequence==state.sequence) then
                    -- A return started on this very observation is seen on the next one.
                    request(g,"child_intent_not_observed")
                end
            end
        end
        if g.phase=="completing" and (not g.instance or g.instance.scopeKnown and g.visitId==o.visitId and g.instance.mapId==o.mapId) then
            local child=child_view(g,out)
            local owner=(o.navigation or {}).movementOwner or {}
            local ownLease=owner.active==true and g.child and (owner.owner=="task:"..g.child.id or owner.owner=="spell:"..g.child.id)
            local retained=child_retained and child_retained(g.child)
            local terminal_view=child and child.id==g.child.id and
                (child.phase=="complete" or child.phase=="canceled" or g.child.kind=="spell" and
                 (child.phase=="cast_receipt" or child.phase=="canceled_before_dispatch" or child.phase=="body_or_visit_changed"))
            if not ownLease and retained~=true and (terminal_view or retained==false) then
                g.child.observedPhase=terminal_view and child.phase or "canonical_child_absence_observed";g.phase="complete"
            end
        end
    end
    out.goalIntent={id=g.id,sessionId=g.sessionId,selfGuid=g.selfGuid,originalRequestRef=g.originalRequestRef,
        originalRequestSHA256=g.originalRequestSHA256,purpose=g.purpose,phase=g.phase,feedback=g.feedback,child=g.child,plannerRequest=g.plannerRequest,instance=g.instance,
        lastRejectedChild=g.lastRejectedChild,completion=g.completion,completionObserved=g.completionObserved,completionWitnessLimited=g.completionWitnessLimited,observedDeaths=g.observedDeaths,observedCreatureEntries=g.observedCreatureEntries,completionVisit=g.completionVisit,missionCompletionVerified=g.phase=="complete"}
end
function M.export_state() return state end
function M.import_state(saved,session)
    if type(saved)~="table" or saved.version~=1 then return false end
    local g=saved.goal
    if type(g)=="table" and g.instance~=nil then
        local r=g.instance
        if type(r)~="table" then return false end
        local trip=r.recovery
        if r.roster~=nil then
            if type(r.roster)~="table" or r.roster[g.selfGuid]~=true then return false end
            for id,v in pairs(r.roster) do if not guid(id) or v~=true then return false end end
        end
        if trip and (type(trip)~="table" or not r.roster or not guid(trip.epoch) or
           trip.outside and (not adjacent(g.visitId,trip.outside) or not finite(trip.exteriorMap) or trip.exteriorMap==r.mapId) or
           trip.awaitingGhost and (trip.awaitingGhost~=true or not trip.outside or trip.query) or
           trip.query and (not trip.outside or not guid(trip.query)) or
           trip.inside and (not trip.query or not adjacent(trip.outside,trip.inside))) then return false end
        if not guid(r.groupGuid) or not finite(r.mapId) or not finite(r.relogs) or
           g.completionVisit~=nil and g.completionVisit~=g.visitId or
           not finite(r.children) or not finite(r.advances) or not finite(r.pulls) or not finite(r.spellId) or
           not finite(r.maxPulls) or not finite(r.maxAdvances) or not finite(r.areaYards) or
           r.carried~=nil and type(r.carried)~="table" or type(g.completion)~="table" or
           type(g.completion.creatureEntries)~="table" or #g.completion.creatureEntries<1 then return false end
    end
    if g~=nil and (type(g)~="table" or not text(g.id,80) or not text(g.originalRequestRef,1024) or
       not digest(g.originalRequestSHA256) or not text(g.purpose,4096) or not text(g.sessionId,128) or not guid(g.selfGuid) or
       not guid(g.visitId) and not (g.instance and g.visitId==nil and g.instance.relogs>0) or type(g.serial)~="number" or g.serial<1 or g.serial>9007199254740991 or g.serial%1~=0 or not completion(g.completion) or
       g.observedDeaths~=nil and type(g.observedDeaths)~="table" or g.observedCreatureEntries~=nil and type(g.observedCreatureEntries)~="table" or
       g.seenBodies~=nil and type(g.seenBodies)~="table" or g.corpseRouteNotice~=nil and not guid(g.corpseRouteNotice) or
       g.progress~=nil and not point(g.progress) or g.wipeReturn~=nil and not point(g.wipeReturn) or
       g.deathEpoch~=nil and not guid(g.deathEpoch) or
       g.deadSeen~=nil and type(g.deadSeen)~="table" or
       g.wipePending~=nil and (type(g.wipePending)~="table" or g.wipePending.progress~=nil and not point(g.wipePending.progress) or
           g.wipePending.pull~=nil and (type(g.wipePending.pull)~="table" or not text(g.wipePending.pull.task,80) or not text(g.wipePending.pull.id,80))) or
       g.pullCommand~=nil and (type(g.pullCommand)~="table" or not text(g.pullCommand.task,80) or not text(g.pullCommand.id,80)) or
       g.wipeResume~=nil and (type(g.wipeResume)~="table" or not text(g.wipeResume.task,80) or not text(g.wipeResume.id,80)) or
       g.resumeDue~=nil and g.resumeDue~=true or g.resumeKind~=nil and g.resumeKind~="engage" and g.resumeKind~="objective" or g.wipeSerial~=nil and (not finite(g.wipeSerial) or g.wipeSerial<1 or g.wipeSerial%1~=0) or
       (g.phase=="playing" or g.phase=="awaiting_child_observation") and g.child==nil and not g.instance or g.phase=="planning" and g.plannerRequest==nil or
       (g.phase~="planning" and g.phase~="playing" and g.phase~="awaiting_child_observation" and g.phase~="completing" and g.phase~="cancelled" and g.phase~="complete" and g.phase~="body_changed") or
       g.plannerRequest~=nil and (type(g.plannerRequest)~="table" or g.plannerRequest.id~="goal:"..g.id..":"..g.serial or not text(g.plannerRequest.reason,256)) or
       g.feedback~=nil and (type(g.feedback)~="table" or not text(g.feedback.id,80) or not guid(g.feedback.sequence) or
           g.feedback.commandSequence~=nil and not guid(g.feedback.commandSequence)) or
       g.lastRejectedChild~=nil and (type(g.lastRejectedChild)~="table" or not text(g.lastRejectedChild.id,80) or
           not text(g.lastRejectedChild.task,80) or not guid(g.lastRejectedChild.commandSequence) or
           g.lastRejectedChild.reason~=nil and not text(g.lastRejectedChild.reason,80) or
           g.lastRejectedChild.currentVisitId~=nil and not guid(g.lastRejectedChild.currentVisitId)) or
       g.child~=nil and (type(g.child)~="table" or not text(g.child.id,80) or
           (g.child.kind~="objective" and g.child.kind~="task" and g.child.kind~="spell" and g.child.kind~="engage") or
           g.child.kind=="engage" and not guid(g.child.commandSequence) or
           g.child.wipeReturn~=nil and (g.child.wipeReturn~=true or g.child.kind~="task") or
           g.child.resumed~=nil and g.child.resumed~=true)) then return false end
    if g then
        local entries,targets={},{}
        for _,entry in ipairs((g.completion or {}).creatureEntries or {}) do entries[tostring(entry)]=true end
        for _,target in ipairs((g.completion or {}).targetGuids or {}) do targets[target]=true end
        if g.completionObserved~=nil and type(g.completionObserved)~="boolean" or
           g.completionWitnessLimited~=nil and type(g.completionWitnessLimited)~="boolean" or
           g.completionVisit~=nil and not guid(g.completionVisit) then return false end
        for entry,target in pairs(g.seenBodies or {}) do if not entries[entry] or not guid(target) then return false end end
        for target,value in pairs(g.observedDeaths or {}) do if not targets[target] or value~=true then return false end end
        for entry,witness in pairs(g.observedCreatureEntries or {}) do
            if not entries[entry] or type(witness)~="table" or not guid(witness.targetGuid) then return false end
            local previous=g.instance and (witness.sessionId~=g.sessionId or witness.visitId~=g.visitId)
            if previous then
                local carried=(g.instance.carried or {})[entry]
                if type(carried)~="table" or carried.runId~=g.id or carried.sessionId~=witness.sessionId or
                   carried.visitId~=witness.visitId or carried.targetGuid~=witness.targetGuid then return false end
            end
            if
               not previous and
               (witness.targetGuid~=(g.seenBodies or {})[entry] or witness.visitId~=g.completionVisit) or
               g.instance and (not text(witness.sessionId,128) or not guid(witness.visitId)) then return false end
        end
        if g.phase=="completing" and (g.completionObserved~=true or not g.child) then return false end
    end
    if g and (g.phase=="complete" or g.instance and g.phase=="completing") then
        if not g.completion or type(g.observedDeaths)~="table" then return false end
        for _,id in ipairs(g.completion.targetGuids or {}) do if g.observedDeaths[id]~=true then return false end end
        for _,entry in ipairs(g.completion.creatureEntries or {}) do if not (g.observedCreatureEntries or {})[tostring(entry)] then return false end end
    end
    state=saved;observation=nil;local_session=session;return true
end
return M
