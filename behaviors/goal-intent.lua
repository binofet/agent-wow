-- A durable purpose above the existing encounter/task stack. This module
-- requests planning; it never chooses a target, route or gameplay action.
local M={}
local state={version=1}
local observation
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
function M.on_event(event)
    if event.kind=="encounter_observation" then
        observation=event.value;state.sequence=event.sequence
        local g=state.goal
        if g and observation and (text(observation.sessionId,128) and observation.sessionId~=g.sessionId or
           guid(observation.selfGuid) and observation.selfGuid~=g.selfGuid) then g.phase="body_changed";g.plannerRequest=nil end
        return false
    end
    local v=event.kind=="command" and event.value
    if type(v)~="table" or (v.task~="goal_intent" and v.task~="goal_plan" and v.task~="goal_stop" and v.task~="goal_handoff" and v.task~="goal_planner_result") then return false end
    if v.task=="goal_intent" then
        if state.goal or not text(v.id,80) or not text(v.originalRequestRef,1024) or not digest(v.originalRequestSHA256) or not text(v.purpose,4096) or
           not text(v.sessionId,128) or not guid(v.selfGuid) or not bound(v,observation) then return true end
        if not completion(v.completion) then return true end
        state.goal={id=v.id,originalRequestRef=v.originalRequestRef,originalRequestSHA256=v.originalRequestSHA256,purpose=v.purpose,sessionId=v.sessionId,
            selfGuid=v.selfGuid,completion=v.completion,visitId=observation.visitId}
        request(state.goal,"initial_purpose")
        return true
    end
    local g=state.goal
    if not g or v.goalId~=g.id or v.originalRequestRef~=g.originalRequestRef or v.sessionId~=g.sessionId or
       v.selfGuid~=g.selfGuid or not bound(g,observation) then return true end
    if v.task=="goal_stop" then
        if g.phase=="cancelled" then return true end
        g.phase="cancelled";g.plannerRequest=nil
        return true,g.child and forwarded(event,{task="cancel_task",id=g.child.id}) or nil
    end
    if g.phase=="cancelled" or g.phase=="complete" or g.phase=="body_changed" then return true end
    if v.task=="goal_planner_result" then
        if g.plannerRequest and g.plannerRequest.id==v.plannerRequestId and v.outcome=="returned" then
            g.lastPlannerRequest=g.plannerRequest;request(g,"planner_returned_without_lua_plan")
        end
        return true
    end
    if v.task=="goal_handoff" then
        if not g.plannerRequest and text(v.reason,256) then request(g,v.reason) end
        return true
    end
    local p,c=g.plannerRequest,v.command
    if p and v.plannerRequestId==p.id and v.continueChild==true and g.child then
        g.lastPlannerRequest=p;g.plannerRequest=nil;g.phase="playing";return true
    end
    if not p or v.plannerRequestId~=p.id or type(c)~="table" or not text(c.task,80) or not text(c.id,80) or
       c.task=="goal_plan" or c.task=="goal_intent" or c.task=="goal_stop" or c.task=="goal_handoff" or c.task=="goal_planner_result" or
       c.sessionId~=nil and c.sessionId~=g.sessionId or c.selfGuid~=nil and c.selfGuid~=g.selfGuid or
       c.visitId~=nil and c.visitId~=observation.visitId then return true end
    g.lastPlannerRequest=p;g.plannerRequest=nil;g.phase="playing"
    g.child={id=c.id,kind=c.task=="lead_objective" and "objective" or "task"}
    return true,forwarded(event,c)
end
function M.decorate(frame,o,out)
    local g=state.goal
    if not g then
        if o and guid(o.selfGuid) and guid(o.visitId) and frame.session_id==o.sessionId and
           frame.input.kind=="encounter" and frame.input.observationSequence==state.sequence then
            out.goalIntent={available=true,phase="uncommissioned",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId}
        end
        return
    end
    if bound(g,o) and frame.input.kind=="encounter" and frame.session_id==g.sessionId and frame.input.observationSequence==state.sequence then
        if g.phase=="playing" then
            if g.visitId~=o.visitId then g.visitId=o.visitId;request(g,"visit_changed")
            else
                local child=g.child and (g.child.kind=="objective" and out.leadObjective or out.task)
                if child and child.id==g.child.id then
                    g.child.observedPhase=child.phase
                    if child.phase=="complete" or child.phase=="observed_guardians_defeated_pylon_unverified" then
                        request(g,"child_finished_mission_unverified")
                    elseif #frame.pending==0 and (child.goalStatus=="blocked" or child.phase=="blocked") and g.child.plannerNotice~=child.phase then
                        g.child.plannerNotice=child.phase;request(g,"child_navigation_blocked")
                    elseif #frame.pending==0 and g.child.kind=="objective" and g.child.plannerNotice~=child.phase and
                       (child.phase=="waiting_for_observed_pull_geometry" or child.phase=="waiting_for_alternative_pull_geometry" or
                        child.phase=="waiting_for_ranged_lane_change" or child.phase=="scope_changed" or
                        child.phase=="canceled" or child.phase=="superseded") then
                        g.child.plannerNotice=child.phase;request(g,"child_context_or_geometry_needs_plan")
                    end
                end
            end
        end
        if g.completion and g.phase~="cancelled" and g.phase~="body_changed" then
            if g.completionVisit~=o.visitId then
                g.completionVisit=o.visitId;g.observedDeaths={};g.observedCreatureEntries={};g.seenBodies={}
            end
            local required={}
            for _,entry in ipairs(g.completion.creatureEntries or {}) do required[entry]=true end
            for id,npc in pairs(o.targets or {}) do
                if guid(id) and npc.present==true and npc.mapKnown==true and npc.mapId==o.mapId and required[npc.entry] then
                    if npc.aliveKnown==true and npc.alive==true then g.seenBodies[id]=npc.entry end
                    if npc.aliveKnown==true and npc.alive==false and g.seenBodies[id]==npc.entry then
                        g.observedCreatureEntries[tostring(npc.entry)]={targetGuid=id,visitId=o.visitId}
                    end
                end
            end
            for _,id in ipairs(g.completion.targetGuids or {}) do
                local npc=(o.targets or {})[id]
                if npc and npc.mapKnown==true and npc.mapId==o.mapId and npc.aliveKnown==true and npc.alive==false then g.observedDeaths[id]=true end
            end
            local complete=true
            for _,id in ipairs(g.completion.targetGuids or {}) do if not g.observedDeaths[id] then complete=false end end
            for _,entry in ipairs(g.completion.creatureEntries or {}) do if not g.observedCreatureEntries[tostring(entry)] then complete=false end end
            if complete then g.phase="complete";g.plannerRequest=nil end
        end
    end
    out.goalIntent={id=g.id,sessionId=g.sessionId,selfGuid=g.selfGuid,originalRequestRef=g.originalRequestRef,
        originalRequestSHA256=g.originalRequestSHA256,purpose=g.purpose,phase=g.phase,child=g.child,plannerRequest=g.plannerRequest,
        completion=g.completion,observedDeaths=g.observedDeaths,observedCreatureEntries=g.observedCreatureEntries,completionVisit=g.completionVisit,missionCompletionVerified=g.phase=="complete"}
end
function M.export_state() return state end
function M.import_state(saved)
    if type(saved)~="table" or saved.version~=1 then return false end
    local g=saved.goal
    if g~=nil and (type(g)~="table" or not text(g.id,80) or not text(g.originalRequestRef,1024) or
       not digest(g.originalRequestSHA256) or not text(g.purpose,4096) or not text(g.sessionId,128) or not guid(g.selfGuid) or
       not guid(g.visitId) or type(g.serial)~="number" or g.serial<1 or g.serial>9007199254740991 or g.serial%1~=0 or not completion(g.completion) or
       g.observedDeaths~=nil and type(g.observedDeaths)~="table" or g.observedCreatureEntries~=nil and type(g.observedCreatureEntries)~="table" or
       g.seenBodies~=nil and type(g.seenBodies)~="table" or
       g.phase=="playing" and g.child==nil or g.phase=="planning" and g.plannerRequest==nil or
       (g.phase~="planning" and g.phase~="playing" and g.phase~="cancelled" and g.phase~="complete" and g.phase~="body_changed") or
       g.plannerRequest~=nil and (type(g.plannerRequest)~="table" or g.plannerRequest.id~="goal:"..g.id..":"..g.serial or not text(g.plannerRequest.reason,256)) or
       g.child~=nil and (type(g.child)~="table" or not text(g.child.id,80) or (g.child.kind~="objective" and g.child.kind~="task"))) then return false end
    if g and g.phase=="complete" then
        if not g.completion or type(g.observedDeaths)~="table" then return false end
        for _,id in ipairs(g.completion.targetGuids or {}) do if g.observedDeaths[id]~=true then return false end end
        for _,entry in ipairs(g.completion.creatureEntries or {}) do if not (g.observedCreatureEntries or {})[tostring(entry)] then return false end end
    end
    state=saved;observation=nil;return true
end
return M
