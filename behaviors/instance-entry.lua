-- An explicit owner destination is intent, never an owner-location witness.
-- This frame belongs to encounter-tasks' existing checkpoint/action ledger.
local pi=3.141592653589793
local M={tuning={canceled_walk_still_ms=3000,lease_ms=30000,renew_below_ms=28000,regroup_yards=20,inward_margin=.25,
    unanswered_read_ms=3000,unanswered_read_steps=60,unanswered_cleanup_reads=2,
    unentered_write_ms=3000,unentered_write_steps=60}}
-- The host has nothing in flight only when its frame says so. pending_active
-- counts reserved and accepted actions; retained UNKNOWN history stays in
-- pending_total for good, so a long-running session never reaches total "0".
-- An older host without pending_active is read conservatively: every row
-- listed, nothing trimmed (fitPendingFrame can trim to zero rows) and
-- pending_total "0".
local function host_ledger_empty(frame)
    if type(frame)~="table" then return false end
    if frame.pending_active~=nil then return tostring(frame.pending_active)=="0" end
    -- A host from before pending_total trimmed nothing: its empty pending is
    -- complete (the same rule as spell-invocation.lua host_idle).
    return type(frame.pending)=="table" and next(frame.pending)==nil and frame.pending_truncated~=true and
        (frame.pending_total==nil or tostring(frame.pending_total)=="0")
end
-- Whether a live pending row shows this operation entered at the host. A
-- retained UNKNOWN row is an earlier operation's history, not this one.
local function pending_shows(frame,op)
    for _,row in ipairs(type(frame)=="table" and type(frame.pending)=="table" and frame.pending or {}) do
        local a=type(row)=="table" and row.outcome~="unknown" and row.action
        if type(a)=="table" and a.capability==op.capability and (a.selfGuid==nil or a.selfGuid==op.selfGuid) and
           (a.visitId==nil or a.visitId==op.visitId) and (a.token==nil or op.token==nil or a.token==op.token) then return true end
    end
    return false
end
local function finite(n) return type(n)=="number" and n==n and n>-math.huge and n<math.huge end
local function uint(n) return finite(n) and n>=0 and n<=4294967295 and n==math.floor(n) end
local function ident(s,zero)
    if type(s)~="string" or #s==0 or #s>20 or #s>1 and byte_at(s,1)==48 then return false end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return false end end
    return (zero or s~="0") and (#s<20 or s<="18446744073709551615")
end
local function later_revision(current,prior)
    return ident(current) and ident(prior) and (#current>#prior or #current==#prior and current>prior)
end
local function taskid(s)
    if type(s)~="string" or #s==0 or #s>80 then return false end
    for i=1,#s do
        local b=byte_at(s,i)
        if not (b>=48 and b<=57 or b>=65 and b<=90 or b>=97 and b<=122 or b==45 or b==46 or b==58 or b==95) then return false end
    end
    return true
end
local function point(p) return type(p)=="table" and finite(p.x) and finite(p.y) and finite(p.z) end
local function contains(v,p,margin)
    if not point(p) then return false end
    local dx,dy,dz=(p.x or 0)-v.x,(p.y or 0)-v.y,(p.z or 0)-v.z
    local m=margin or M.tuning.inward_margin
    if v.radius>0 then return v.radius>m and dx*dx+dy*dy+dz*dz<=(v.radius-m)^2 end
    local c,s=math.cos(v.orientation),math.sin(v.orientation)
    return v.length/2>m and v.width/2>m and v.height/2>m and
        math.abs(dx*c+dy*s)<=v.length/2-m and math.abs(-dx*s+dy*c)<=v.width/2-m and math.abs(dz)<=v.height/2-m
end
-- A portal's center can be above the ground or beyond the walkable mesh.
-- Ask the ordinary planner for the near side on the current approach plane.
local function approach(v,p)
    local center={x=v.x,y=v.y,z=p.z or 0}
    local inset=v.radius>0 and v.radius/4 or math.min(v.length,v.width,v.height)/8
    local margin=math.max(M.tuning.inward_margin,math.min(2,inset))
    if not contains(v,center,margin) then return v end
    local outside,inside=0,1
    for _=1,16 do
        local fraction=(outside+inside)/2
        local q={x=(p.x or 0)+(v.x-(p.x or 0))*fraction,y=(p.y or 0)+(v.y-(p.y or 0))*fraction,z=center.z}
        if contains(v,q,margin) then inside=fraction else outside=fraction end
    end
    return {x=(p.x or 0)+(v.x-(p.x or 0))*inside,y=(p.y or 0)+(v.y-(p.y or 0))*inside,z=center.z}
end
local function allowed(task,id)
    for _,value in ipairs(task.allowedTriggerIds or {}) do if value==id then return true end end
    return false
end

local function bounded_point(p)
    return point(p) and math.abs(p.x)<=40000 and math.abs(p.y)<=40000 and math.abs(p.z)<=40000
end
local function arrival_radius(n) return finite(n) and n>=.5 and n<=3 end
local function distance2(a,b)
    return (a.x-b.x)^2+(a.y-b.y)^2+(a.z-b.z)^2
end
local function at_goal(task,p)
    return point(p) and distance2(task.routeGoal,p)<=task.arrivalDistance^2
end
function M.request(v,observed)
    if not observed or not ident(observed.selfGuid) or not ident(observed.visitId) or type(observed.sessionId)~="string" or
       v.sessionId~=nil and v.sessionId~=observed.sessionId or
       v.selfGuid~=nil and v.selfGuid~=observed.selfGuid or v.visitId~=nil and v.visitId~=observed.visitId then return end
    if v.task=="go_to" then
        if not taskid(v.id) or not uint(v.mapId) or v.mapId~=observed.mapId or not bounded_point(v) or
           v.arrivalDistance~=nil and not arrival_radius(v.arrivalDistance) then return end
        return {id=v.id,kind=v.task,sessionId=observed.sessionId,selfGuid=observed.selfGuid,visitId=observed.visitId,
            mapId=v.mapId,routeGoal={x=v.x,y=v.y,z=v.z},arrivalDistance=v.arrivalDistance or 3,stage="status",serial=0,history={}}
    end
    if not taskid(v.id) or not ident(v.ownerGuid) or not uint(v.destinationMapId) or
       type(v.allowedTriggerIds)~="table" or #v.allowedTriggerIds<1 or #v.allowedTriggerIds>16 or
       v.triggerId~=nil and (not uint(v.triggerId) or v.triggerId==0) then return end
    for _,id in ipairs(v.allowedTriggerIds) do if not uint(id) or id==0 then return end end
    if observed.mapId==v.destinationMapId then return end
    if v.startRecovery~=nil and (type(v.startRecovery)~="table" or not finite(v.startRecovery.absoluteBearingRadians) or
       math.abs(v.startRecovery.absoluteBearingRadians)>pi or not uint(v.startRecovery.durationMs) or
       v.startRecovery.durationMs<1 or v.startRecovery.durationMs>500) then return end
    if v.routeGoal~=nil and not point(v.routeGoal) then return end
    local task={id=v.id,kind="enter_instance",ownerGuid=v.ownerGuid,destinationMapId=v.destinationMapId,
        triggerId=v.triggerId,allowedTriggerIds=v.allowedTriggerIds,requested=observed,sessionId=observed.sessionId,
        selfGuid=observed.selfGuid,visitId=observed.visitId,mapId=observed.mapId,stage="status",serial=0,
        startRecovery=v.startRecovery,routeGoal=v.routeGoal,history={}}
    if task.triggerId and not allowed(task,task.triggerId) then return end
    return task
end
function M.validate(task)
    if task.kind=="go_to" then
        local c=task.travelCleanup
        if c~=nil then
            if type(c)~="table" or type(c.original)~="table" or c.original.travelCleanup~=nil or
               c.original.id~=task.id or c.original.kind~="go_to" or c.original.sessionId~=task.sessionId or
               c.original.selfGuid~=task.selfGuid or c.original.visitId~=task.visitId or c.original.mapId~=task.mapId or
               type(c.original.history)~="table" or type(c.original.uncertain)~="table" or
               c.original.uncertain.capability~="travel_to" or c.original.uncertain.sessionId~=task.sessionId or
               c.original.uncertain.selfGuid~=task.selfGuid or c.original.uncertain.visitId~=task.visitId or
               c.original.uncertain.mapId~=task.mapId or type(c.original.token)~="string" or c.original.token=="" or
               c.original.uncertain.token~=c.original.token or type(task.id)~="string" or c.requestId~=task.id..":cleanup-stop" or
               type(c.receipts)~="table" or c.entered~=nil and c.entered~=true or
               c.actionId~=nil and not ident(c.actionId) or c.writtenSequence~=nil and not ident(c.writtenSequence) or
               c.scopeChanged~=nil and c.scopeChanged~=true or
               not c.entered and (c.receipt~=nil or c.actionId~=nil or c.writtenSequence~=nil or c.proof~=nil) or
               c.proof~=nil and (type(c.proof)~="table" or not later_revision(c.proof.sequence,c.writtenSequence) or
                c.proof.sessionId~=task.sessionId or c.proof.selfGuid~=task.selfGuid or c.proof.visitId~=task.visitId or
                c.proof.mapId~=task.mapId) then return false end
        end
        local detour=task.recoveryLeg
        if detour and (type(detour)~="table" or not bounded_point(detour.from) or not bounded_point(detour.refused)
           or not bounded_point(detour.goal)) then return false end
        return taskid(task.id) and ident(task.selfGuid) and ident(task.visitId) and type(task.sessionId)=="string" and
            uint(task.mapId) and bounded_point(task.routeGoal) and arrival_radius(task.arrivalDistance) and
            type(task.history)=="table" and type(task.serial)=="number" and
            (not task.operation or type(task.operation.capability)=="string")
    end
    local saved=task.canceledApproach
    return task.kind=="enter_instance" and taskid(task.id) and ident(task.selfGuid) and ident(task.visitId) and ident(task.ownerGuid) and
        type(task.sessionId)=="string" and uint(task.destinationMapId) and type(task.allowedTriggerIds)=="table" and
        type(task.history)=="table" and type(task.serial)=="number" and (not task.operation or type(task.operation.capability)=="string") and
        (not saved or type(saved)=="table" and later_revision(saved.observedVisit,task.visitId) and
         (not saved.cleanupVisit and saved.cleanupMapId==nil or
         later_revision(saved.cleanupVisit,saved.observedVisit) and uint(saved.cleanupMapId)))
end
local function base(task,obs,cap)
    return {capability=cap,sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=obs.visitId}
end
local function result_bound(task,r) return r and r.sessionId==task.sessionId and r.selfGuid==task.selfGuid end
local function detached(value)
    if type(value)~="table" then return value end
    local result={};for key,row in pairs(value) do result[key]=detached(row) end
    return result
end
-- Shared receipt validation for ordinary coordinate travel and a task-owned
-- combat route. Planned points never become an observed pose or permission.
function M.route_leg(task,op,r,waypoints)
    if type(r)~="table" or not result_bound(task,r) or r.mapId~=task.mapId or not point(r.endpoint) or
       type(r.start)~="table" or r.start.revision~=op.expectedPositionRevision then return nil,"route_reply_unbound" end
    if task.kind=="go_to" or waypoints then
        if not point(r.start) or not ident(r.serverPositionRevision) then return nil,"route_reply_unbound" end
    end
    local guidance=r.guidanceStatus
    if guidance~=nil and guidance~="" and guidance~="complete_corridor" and guidance~="partial_corridor" or
       guidance=="partial_corridor" and r.goalReached==true then return nil,"route_guidance_inconsistent" end
    -- Go stops a leg at a step a walking body cannot take (unwalkedEdge).
    -- When that step is where the body stands, the leg is the start alone:
    -- nothing to walk, and walking to it would replan the same leg forever.
    if type(r.unwalkedEdge)=="table" and ((r.pointCount or 0)<2 or (r.pathLength or 0)<=0) then
        return nil,"route_leg_starts_at_unwalked_edge"
    end
    if not waypoints then return r end
    if r.visitId~=task.visitId or r.start.known~=true or r.start.mapKnown~=true or r.start.mapId~=task.mapId or
       r.endpoint.known~=true or r.endpoint.mapKnown~=true or r.endpoint.mapId~=task.mapId or
       not finite(r.pathLength) or r.pathLength<0 or r.pathLength>180 then return nil,"route_reply_unbound" end
    local rows=r.plannedPoints
    if type(rows)~="table" or #rows<2 or #rows>256 or r.pointCount~=#rows then return nil,"route_waypoints_unavailable" end
    local count,points,length=0,{},0
    for key in pairs(rows) do
        if not uint(key) or key<1 or key>#rows then return nil,"route_waypoints_malformed" end
        count=count+1
    end
    if count~=#rows then return nil,"route_waypoints_malformed" end
    for i,row in ipairs(rows) do
        if type(row)~="table" then return nil,"route_waypoints_malformed" end
        local q={x=row.x==nil and 0 or row.x,y=row.y==nil and 0 or row.y,z=row.z==nil and 0 or row.z}
        -- A rise up to 1.2 yd between waypoints at any slope, or up to 1.6 yd
        -- on a slope no steeper than 50 degrees (rise <= 1.19 x run), so a
        -- 1.5 yd vertical lip is still refused (Grommash, 886). The DMW
        -- hollow's rim is a 1.11 yd step over 0.06 yd that the tank's body
        -- walked (16 Dec 04:5x, (-1.45,783.46,-33.06) to (-1.39,783.44,-31.95));
        -- a 1 yd limit ended every plan there route_waypoints_malformed.
        -- Drops up to 1.6 yd as before.
        if not bounded_point(q) or i>1 and (distance2(q,points[i-1])>4.00001 or points[i-1].z-q.z>1.60001 or
           q.z-points[i-1].z>1.20001 and (q.z-points[i-1].z>1.60001 or
            q.z-points[i-1].z>1.19*math.sqrt((q.x-points[i-1].x)^2+(q.y-points[i-1].y)^2)+.00001)) then
            return nil,"route_waypoints_malformed"
        end
        if i>1 then length=length+math.sqrt(distance2(q,points[i-1])) end
        points[i]=q
    end
    if length>180 or math.abs(length-r.pathLength)>math.max(.01,length*.00001) then return nil,"route_waypoints_malformed" end
    if distance2(points[1],r.start)>4.00001 or distance2(points[#points],r.endpoint)>0 then return nil,"route_waypoints_malformed" end
    local result={};for key,value in pairs(r) do result[key]=value end
    result.plannedPoints=points
    return result
end

local function destination_self(task,obs)
    if not obs or obs.sessionId~=task.sessionId or obs.selfGuid~=task.selfGuid or
       obs.visitId~=task.visitId or obs.mapId~=task.mapId then return end
    local self=(obs.players or {})[task.selfGuid]
    if self and self.guid==task.selfGuid and self.present==true and self.mapKnown==true and self.mapId==task.mapId then return self end
end
local function living_combat(self)
    if self and self.aliveKnown==true and self.alive==true and self.combatKnown==true then return self.inCombat end
end
-- Older Core exposes its final reservation facts in TransportFailure.error.
-- Match its complete wire-scope comparison, including both independently
-- scoped Core visits; the encounter's World visit has its own counter.
local function motion_only_refusal(task,message)
    if type(message)~="string" then return false end
    local function counter(i)
        local value=""
        for at=i,i+19 do
            local b=byte_at(message,at)
            if not b or b<48 or b>57 then break end
            value=value..tostring(b-48)
        end
        return value
    end
    local prefix="rpc error: code = PermissionDenied desc = body input transport scope is absent or no longer current; reason=scope_mismatch scope_equal=false connection_same=true body_input="
    local route=byte_at(message,#prefix+1)==116 and "true" or "false"
    local tuple="{present:true,connection_present:true,self:"..task.selfGuid..",map:"..task.mapId..",bound:true,visit:"
    prefix=prefix..route.." route_body_input="..route.." diff=motion_revision requested="..tuple
    local visit=counter(#prefix+1)
    prefix=prefix..visit..",motion:"
    local before=counter(#prefix+1)
    local spline_field=",spline_active:false,spline_revision:"
    prefix=prefix..before..spline_field
    local spline=counter(#prefix+1)
    prefix=prefix..spline.."} current="..tuple..visit..",motion:"
    local after=counter(#prefix+1)
    return ident(visit) and ident(spline,true) and later_revision(after,before) and message==prefix..after..spline_field..spline.."}"
end
local function refused_heartbeat(task,r)
    local failure=r.lastTransportFailure
    if r.reason~="exploration_movement_not_dispatched" or not result_bound(task,task.actions) or
       type(failure)~="table" or failure.opcode~=238 or failure.outcomeUnknown~=false or not ident(failure.sequence) then return false end
    -- LastTransportFailure survives successful writes, including the final STOP.
    local prior=task.actions.lastTransportFailure
    if prior~=nil and (type(prior)~="table" or not later_revision(failure.sequence,prior.sequence)) then return false end
    return failure.error=="rpc error: code = PermissionDenied desc = idle motion before write: lease_expiring" or motion_only_refusal(task,failure.error)
end
local unlinked_phase="source_visit_ended_transfer_unconfirmed"
local function ended_source(r,visit)
    return r and r.phase==unlinked_phase and r.pending==true and (r.transportWritten==true or r.transportUnknown==true) and
        later_revision(visit,r.visitId)
end
local function retire_absent_lease(task,refusal)
    task.lastLease={token=task.token,visitId=task.leaseVisit,absentOrReplacedObserved=true,releaseRefusal=refusal}
    task.token,task.leaseVisit=nil,nil
end
local function observe_operation(task,r)
    if not result_bound(task,r) or not ident(r.revision,true) then task.error="trigger_observation_unbound";return end
    task.nativeRevision=r.revision
    if task.notifyId then
        if r.clientRequestId~=task.notifyId or r.visitId~=task.visitId or r.triggerId~=task.volume.triggerId then
            task.error="trigger_operation_identity_unavailable";return
        end
        task.native=r
        if r.destinationObserved==true and r.pending~=true and ident(r.observedVisitId) and r.observedVisitId~=task.visitId then
            task.destinationVisit=r.observedVisitId;task.stage="regroup"
        elseif r.notDispatched==true and r.pending~=true then
            task.error=r.error or "trigger_not_dispatched";task.blocked=true
        else task.stage="observe_trigger" end
    elseif r.pending==true and not ended_source(r,task.visitId) then task.error="another_trigger_attempt_pending";task.blocked=true
    else task.stage="prepare" end
end
-- A travel receipt's result can carry the whole actions status. Archived
-- receipts keep their identity and outcome, plus the few result fields read
-- later, so the checkpoint stays inside its value budget.
local slim_result_keys={"reason","phase","moving","traveling","motionUnconfirmed","sessionId","selfGuid","visitId","mapId","token"}
local function slim_receipt(receipt)
    local p=type(receipt)=="table" and receipt.payload
    local r=type(p)=="table" and p.result
    if type(r)~="table" or r.slimmed==true then return receipt end
    -- Slim in place: the archived receipt keeps its own identity for custody.
    local kept={slimmed=true}
    for _,key in ipairs(slim_result_keys) do kept[key]=r[key] end
    p.result=kept
    return receipt
end
local function slim_task(task)
    if type(task)~="table" then return end
    for _,row in ipairs(type(task.history)=="table" and task.history or {}) do
        if type(row)=="table" then row.receipt=slim_receipt(row.receipt) end
    end
    if type(task.lastTravelInterruption)=="table" then
        task.lastTravelInterruption.receipt=slim_receipt(task.lastTravelInterruption.receipt)
    end
    if type(task.travelCleanup)=="table" then slim_task(task.travelCleanup.original) end
end
local on_event
function on_event(task,event)
    local receipt=event.receipt;local op=task.operation
    if task.kind=="go_to" and event.kind=="encounter_observation" then
        local self=destination_self(task,event.value)
        -- Death can be followed by revival before the next decision. Retire
        -- this intent after reconciling the original operation and lease.
        if self and self.aliveKnown==true and self.alive==false then task.finishing=task.finishing or "dead" end
        local c=task.travelCleanup;local o=event.value or {};local nav=o.navigation;local movement=o.targetMovement
        if c and (type(o.sessionId)=="string" and o.sessionId~="" and o.sessionId~=task.sessionId or
           ident(o.selfGuid) and o.selfGuid~=task.selfGuid or ident(o.visitId) and o.visitId~=task.visitId or
           uint(o.mapId) and o.mapId~=task.mapId) then c.scopeChanged=true end
        if c and not c.scopeChanged and c.writtenSequence and not c.proof and later_revision(event.sequence,c.writtenSequence) and
           self and self.aliveKnown==true and self.alive==true and self.movementKnown==true and self.moving~=true and
           self.positionKnown==true and self.positionInferred~=true and type(nav)=="table" and nav.motionUnconfirmed~=true and
           type(o.recovery)=="table" and o.recovery.motionPending~=true and type(movement)=="table" and
           movement.targetGuid==task.selfGuid and movement.visitId==task.visitId and movement.phase=="stopped" and movement.ready==true then
            c.proof={sequence=event.sequence,sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,mapId=o.mapId,
                movementKnown=true,moving=false,targetMovement=detached(movement)}
            -- Retire only this task's input hold. The original uncertain
            -- operation and its complete frame remain in the cleanup archive.
            task.uncertain=nil;task.error=nil;task.actions=nil;task.cleanupStatus=nil
        end
        local interruption=task.stage=="check_travel_interruption" and task.lastTravelInterruption
        if op and op.capability=="travel_to" then
            op.combatSequence=living_combat(self)==true and event.sequence or nil
        elseif interruption and not task.blocked and not task.finishing and later_revision(event.sequence,interruption.sequence) then
            -- Several encounter events can arrive before decide(). Classify the
            -- original stop in event order so a later fight cannot relabel it.
            if living_combat(self)==true then interruption.combatSequence=event.sequence
            elseif not interruption.combatSequence then task.blocked=true;task.error=interruption.receipt.payload.result.reason end
        end
        return
    end
    -- This is a separate self STOP. It cannot settle the earlier trip,
    -- or consume a different action's receipt. Await new body evidence.
    local press=task.motionStop
    if press and receipt and (receipt.payload or {}).capability=="stop_movement" then
        local p=receipt.payload
        if p.policy_request_id==press.request and p.self_guid==task.selfGuid and p.target_guid==task.selfGuid and
           p.visit_id==task.visitId and ident(receipt.action_id) and later_revision(event.sequence,press.sequence) and
           receipt.outcome=="settled_unverified" and p.phase=="transport_written" and p.transport_written==true and
           p.effect_observed==false and p.reconciliationRequired~=true and p.transport_outcome_unknown~=true and
           p.correlation_ambiguous~=true then
            press.written,press.actionId=event.sequence,receipt.action_id
            return
        end
    end
    local c=task.travelCleanup
    if c and c.entered and receipt and (receipt.payload or {}).capability=="stop_movement" then
        local p=receipt.payload
        if p.policy_request_id~=c.requestId or p.self_guid~=task.selfGuid or p.target_guid~=task.selfGuid or
           p.visit_id~=task.visitId or not ident(receipt.action_id) or c.actionId and c.actionId~=receipt.action_id then return end
        c.actionId=receipt.action_id;c.receipts[#c.receipts+1]=receipt;c.receipt=receipt
        if op and op.cleanupStop then task.operation=nil end
        if (receipt.outcome=="confirmed" or receipt.outcome=="settled_unverified") and p.phase=="transport_written" and
           p.transport_written==true and p.effect_observed==false and p.reconciliationRequired~=true and
           p.transport_outcome_unknown~=true and p.correlation_ambiguous~=true and ident(event.sequence) then
            c.writtenSequence=event.sequence
        end
        return
    end
    if not receipt or not op then return end
    local p=receipt.payload or {};if p.capability~=op.capability then return end
    if op.capability=="melee_stop" then
        if receipt.outcome=="not_dispatched" and p.admissionRejected==true and p.transport_written==false then
            if p.policy_request_id~=op.requestId then return end
        elseif p.expected_start_revision~=op.expectedStartRevision or p.self_guid~=op.selfGuid or
               p.target_guid~=op.targetGuid or p.visit_id~=op.visitId or p.enabled~=false then return end
    end
    local r=p.result;local outcome=receipt.outcome
    local known_trigger=(op.capability=="notify_area_trigger" or op.capability=="area_trigger_observation") and type(r)=="table"
    if outcome=="unknown" or p.reconciliationRequired==true and not known_trigger then
        task.history[#task.history+1]={operation=op,receipt=receipt}
        task.operation=nil
        if op.capability=="notify_area_trigger" then task.stage="observe_trigger"
        else task.uncertain=op;task.error="operation_reply_unknown" end
        return
    end
    -- Grommash, review of 904: a travel_to fenced at reservation (new ingress
    -- between this decision and the writer) was never sent. That is a
    -- scheduling race, not a refusal: propose the same leg again, at most
    -- reservation_fence_retries times, then block as before.
    if outcome=="not_dispatched" and op.capability=="travel_to" and task.kind=="go_to" and not task.regroupLeg and
       p.admissionPhase=="reservation" and p.transport_written==false and task.route and
       (tonumber(task.fenceRetries) or 0)<M.reservation_fence_retries then
        task.operation=nil;task.fenceRetries=(tonumber(task.fenceRetries) or 0)+1
        task.history[#task.history+1]={operation=op,receipt=receipt,fenceRetry=task.fenceRetries}
        task.stage="travel"
        return
    end
    if outcome=="not_dispatched" or outcome=="failed" then
        task.operation=nil;task.error=p.error or p.grpc_message or outcome
        if op.capability=="release_interaction" then
            -- Actions checks the exact token before attempting its physical STOP.
            -- A new exploration lease can have the same public owner label.
            if (task.kind=="go_to" or task.finishing=="canceled" and task.canceledApproach or ended_source(task.native,op.visitId)) and task.token and op.token==task.token and
               op.owner=="exploration" and op.sessionId==task.sessionId and op.selfGuid==task.selfGuid and
               p.self_guid==op.selfGuid and p.visit_id==op.visitId and
               outcome=="not_dispatched" and p.phase=="admission_rejected" and p.transport_written==false and
               p.grpc_status=="FailedPrecondition" and p.grpc_message=="interaction lease does not match" then
                retire_absent_lease(task,receipt)
            else task.releaseRefused=true end
            task.cleanupStatus=nil
        else task.blocked=true;task.blockedBy=op.capability end
        return
    end
    if outcome~="confirmed" and outcome~="settled_unverified" then return end
    task.operation=nil
    if op.capability=="instance_entry_status" then
        if not result_bound(task,r) or type(r.position)~="table" then task.error="status_reply_unbound";task.blocked=true;return end
        task.actions=r
        if op.cleanup then task.cleanupStatus={visitId=op.visitId,state=r} end
        if task.stage=="status" then task.stage=task.kind=="go_to" and "prepare" or "references"
        elseif task.stage=="refresh" then task.stage=task.afterRefresh end
    elseif op.capability=="area_trigger_reference" then
        if not result_bound(task,r) or r.visitId~=task.visitId then task.error="reference_reply_unbound";task.blocked=true;return end
        local chosen,distance
        for _,v in ipairs(r.volumes or {}) do
            if v.referenceOnly==true and v.sourceMapId==task.mapId and v.destinationMapId==task.destinationMapId and
               allowed(task,v.triggerId) and (not task.triggerId or v.triggerId==task.triggerId) and point(v) then
                local pos=task.actions.position
                local d=((pos.x or 0)-v.x)^2+((pos.y or 0)-v.y)^2+((pos.z or 0)-v.z)^2
                if not distance or d<distance then chosen,distance=v,d end
            end
        end
        if not chosen then task.error="allowed_reference_unavailable";task.blocked=true;return end
        task.volume=chosen
        if task.routeGoal and not contains(chosen,task.routeGoal) then task.error="route_goal_outside_reference";task.blocked=true;return end
        task.stage="observe_trigger"
    elseif op.capability=="area_trigger_observation" or op.capability=="notify_area_trigger" then observe_operation(task,r)
    elseif op.capability=="acquire_idle_interaction" then
        if not r or type(r.token)~="string" or r.token=="" or not result_bound(task,r.state) or
           r.state.interactionOwner~="exploration" or op.token and op.token~=r.token then
            task.uncertain=op;task.error="lease_reply_unbound";return
        end
        task.token=r.token;task.leaseVisit=op.visitId;task.actions=r.state;task.cleanupStatus=nil;task.releaseRefused=nil;task.stage=task.afterLease or "prepare"
    elseif op.capability=="melee_stop" then
        task.history[#task.history+1]={operation=op,receipt=receipt}
        if outcome~="settled_unverified" or p.phase~="client_withdrawal_written" or
           p.transport_written~=true or p.effect_observed~=false then
            task.uncertain=op;task.error="melee_withdrawal_unverified";return
        end
        task.stage="refresh";task.afterRefresh="prepare"
    elseif op.capability=="release_interaction" then
        if p.phase~="interaction_released" then task.uncertain=op;task.error="release_reply_unverified";return end
        task.lastLease={token=task.token,visitId=task.leaseVisit};task.token=nil;task.leaseVisit=nil
    elseif op.capability=="plan_route_leg" then
        local route,reason=M.route_leg(task,op,r,task.regroupLeg~=nil)
        if not route then
            task.error=reason;task.blocked=true
            -- The planner stopped at a step where the body stands: the same
            -- refusal as a planner error, so go_to's floor retry applies.
            if reason=="route_leg_starts_at_unwalked_edge" then task.blockedBy="plan_route_leg" end
            return
        end
        task.route=route;task.stage="travel"
    elseif op.capability=="travel_to" then
        if not result_bound(task,r) or r.motionUnconfirmed==true or task.kind=="go_to" and (r.moving==true or r.traveling==true) then
            task.uncertain=op;task.history[#task.history+1]={operation=op,receipt=receipt};task.error="travel_effect_unconfirmed";return
        end
        if task.kind=="go_to" and r.reason~="exploration_within_distance" then
            if r.reason=="exploration_character_unsafe_or_in_combat" and r.motionUnconfirmed==false and
               r.moving==false and r.traveling==false and ident(event.sequence) and task.token and op.token==task.token and
               op.sessionId==task.sessionId and op.selfGuid==task.selfGuid and op.visitId==task.visitId and op.mapId==task.mapId then
                task.lastTravelInterruption={operation=op,receipt=receipt,sequence=event.sequence,combatSequence=op.combatSequence}
                task.route,task.actions,task.cleanupStatus=nil,nil,nil
                task.stage="check_travel_interruption"
                return
            end
            local pos,start=r.position,task.route and task.route.start
            -- A finite lease can end before a long leg. Only a positively
            -- stopped own write is progress, never an UNKNOWN or a new origin.
            if (r.reason=="exploration_lease_changed_or_expiring" or refused_heartbeat(task,r)) and r.moving~=true and r.traveling~=true and
               pos and pos.known==true and
               pos.estimated==true and pos.mapKnown==true and pos.mapId==task.mapId and
               point(start) and later_revision(pos.revision,start.revision) and point(pos) and distance2(pos,start)>0 then
                task.stoppedLeaseProgress=true
            else
                task.error=r.reason or "travel_refused";task.blocked=true
                -- The route planner's own words say why, e.g. a visible clearance region.
                task.navReason=type(r.navReason)=="string" and r.navReason~="" and #r.navReason<=512 and r.navReason or nil
            end
        end
        task.route=nil;task.actions=r;task.stage="refresh";task.afterRefresh="prepare"
    elseif op.capability=="move_body" then
        if p.transport_written~=true or p.phase~="body_input_written" and p.phase~="body_settled_written" then
            task.uncertain=op;task.history[#task.history+1]={operation=op,receipt=receipt};task.error="body_recovery_write_unconfirmed";return
        end
        if p.phase=="body_settled_written" then
            if task.recoverySettled then task.blocked=true;task.error="recovery_requires_another_explicit_input" end
            task.recoverySettled=true
        else task.recoveryDone=true end
        task.stage="refresh";task.afterRefresh="prepare"
    end
end
M.reservation_fence_retries=3
function M.on_event(task,event)
    local a,b,c=on_event(task,event);slim_task(task);return a,b,c
end
function M.commit(task,chosen)
    if not chosen then return end
    local op={};for k,v in pairs(chosen) do op[k]=v end
    if task.cleanupRead and chosen.capability=="instance_entry_status" then op.cleanup=true;task.cleanupRead=nil end
    task.operation=op
    if task.travelCleanup and not task.travelCleanup.entered and chosen.capability=="stop_movement" and
       chosen.sessionId==task.sessionId and chosen.selfGuid==task.selfGuid and chosen.visitId==task.visitId and
       chosen.targetGuid==task.selfGuid and chosen.rangeYards==0 then
        task.travelCleanup.entered=true;op.cleanupStop=true
        return task.travelCleanup.requestId
    end
    if chosen.capability=="melee_stop" and chosen.expectedStartRevision then
        op.requestId=task.id..":withdraw:"..chosen.expectedStartRevision
        return op.requestId
    end
    if chosen.capability=="notify_area_trigger" then task.serial=task.serial+1;task.notifyId=chosen.clientRequestId end
end
local function view(task,phase,action)
    return {task=task,hold=true,action=action,status={id=task.id,kind=task.kind,phase=phase,error=task.error,
        goalStatus=task.blocked and "blocked" or nil,guidanceStatus=task.route and task.route.guidanceStatus,
        destinationMapId=task.destinationMapId or (task.kind=="go_to" and task.mapId or nil),
        destination=task.kind=="go_to" and task.routeGoal or nil,triggerId=task.volume and task.volume.triggerId,
        clientRequestId=task.notifyId,delivery=task.native,uncertain=task.uncertain~=nil,navReason=task.navReason}}
end
local function request(task,obs,cap) return base(task,obs,cap) end
local function release(task,obs)
    local a=request(task,obs,"release_interaction");a.owner="exploration";a.token=task.token;return a
end
local function cleanup(task,obs)
    if not task.token then return nil,true end
    local checked=task.cleanupStatus
    if not checked or checked.visitId~=obs.visitId then
        -- A cancelled or superseded task whose cleanup read went unanswered
        -- twice retires with that fact recorded. Its lease is left exactly as
        -- it is: nothing is released on a guess, and nothing waits forever.
        if (task.finishing=="canceled" or task.finishing=="superseded") and
           (task.cleanupUnanswered or 0)>=M.tuning.unanswered_cleanup_reads then
            task.cleanupUnreconciled="status_read_unanswered";return nil,true
        end
        task.cleanupRead=true
        return request(task,obs,"instance_entry_status"),false
    end
    local owner=checked.state.interactionOwner or ""
    if owner=="" or owner~="exploration" then
        -- An observed absent/replaced lease retires only this local token.
        -- No ambiguous acquisition/release or trigger attempt is cleared.
        retire_absent_lease(task);return nil,true
    end
    if task.releaseRefused then
        task.cleanupStatus=nil;task.cleanupRead=true
        return request(task,obs,"instance_entry_status"),false
    end
    return release(task,obs),false
end
local function regroup(task,obs)
    local a,b=(obs.players or {})[obs.selfGuid],(obs.players or {})[task.ownerGuid]
    if not a or not b or a.present~=true or b.present~=true or a.aliveKnown~=true or a.alive~=true or
       b.aliveKnown~=true or b.alive~=true or a.positionKnown~=true or b.positionKnown~=true or
       a.mapKnown~=true or b.mapKnown~=true or a.mapId~=task.destinationMapId or b.mapId~=task.destinationMapId or
       a.positionAgeKnown~=true or b.positionAgeKnown~=true or a.positionInferred==true or b.positionInferred==true or
       a.positionEstimated==true or b.positionEstimated==true or not ident(a.positionAgeMs,true) or not ident(b.positionAgeMs,true) or tonumber(a.positionAgeMs)>2000 or tonumber(b.positionAgeMs)>2000 then return false end
    return ((a.x or 0)-(b.x or 0))^2+((a.y or 0)-(b.y or 0))^2+((a.z or 0)-(b.z or 0))^2<=M.tuning.regroup_yards^2
end
local function canceled_cleanup_visit(task,obs,self)
    local saved=task.canceledApproach
    if not self or self.present~=true or self.mapKnown~=true or not uint(obs.mapId) or self.mapId~=obs.mapId then return false end
    local prior=saved.cleanupVisit or saved.observedVisit
    if obs.visitId==prior then return obs.mapId==(saved.cleanupMapId or task.destinationMapId) end
    if not later_revision(obs.visitId,prior) then return false end
    -- The original observed arrival stays in history. A later visit must use
    -- its own current status before the task releases its original lease.
    saved.cleanupVisit,saved.cleanupMapId=obs.visitId,obs.mapId
    return true
end
-- Coordinate travel reuses the bound route, lease and movement operations of
-- instance entry. Its arrival also requires a current settled body.
local function coordinate_step(task,obs,self,sequence,in_combat,can_act)
    local function propose(phase,a) return view(task,phase,can_act and a or nil) end
    if obs.visitId~=task.visitId or obs.mapId~=task.mapId then task.finishing=task.finishing or "visit_changed" end
    if self and self.combatKnown==true and self.inCombat==true then in_combat=true end
    local settled=self and self.present==true and self.aliveKnown==true and self.alive==true and
        self.mapKnown==true and self.mapId==task.mapId and self.positionKnown==true and self.movementKnown==true and
        self.moving~=true and ident(self.positionRevision) and (obs.navigation or {}).motionUnconfirmed~=true
    local arrived=task.arrivalPending and settled and at_goal(task,self)
    if task.arrivalPending and not arrived then
        task.arrivalPending=nil;task.cleanupStatus=nil;task.stage="status"
    end
    if task.regroupLeg and task.regroupLeg.sent and task.stoppedLeaseProgress then
        task.finishing=task.finishing or "regroup_leg_stopped_short"
    end
    local interruption=task.stage=="check_travel_interruption" and task.lastTravelInterruption
    if interruption and not task.finishing and not task.blocked then
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_destination_custody",a) end
        if not later_revision(sequence,interruption.sequence) or not later_revision(sequence,interruption.combatSequence) or
           living_combat(destination_self(task,obs))~=false or not settled or in_combat or task.pausedForEncounter then
            local waiting=view(task,interruption.combatSequence and "paused_for_combat" or "checking_travel_interruption")
            waiting.hold=false
            return waiting
        end
        task.stage="status";task.actions=nil
    end
    if task.finishing or task.blocked or arrived or in_combat or task.pausedForEncounter or task.stoppedLeaseProgress then
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_destination_custody",a) end
        if task.finishing or task.blocked or arrived then
            local arrival
            if arrived and not (task.finishing or task.blocked) then
                arrival={mapId=self.mapId,x=self.x,y=self.y,z=self.z,worldPositionRevision=self.positionRevision,
                    estimated=self.positionEstimated==true,inferred=self.positionInferred==true}
                task.finishing=(arrival.estimated or arrival.inferred) and "destination_at_client_estimate" or "destination_observed"
            end
            task.finishing=task.finishing or task.error or "travel_refused"
            local phase=arrival and "complete" or "blocked"
            if task.finishing=="canceled" or task.finishing=="superseded" then phase=task.finishing end
            return {task=task,done=true,status={id=task.id,kind=task.kind,phase=phase,reason=task.finishing,navReason=task.navReason,position=arrival,
                blockedBy=task.blocked and task.blockedBy or nil}}
        end
        local expired=task.stoppedLeaseProgress
        task.stoppedLeaseProgress=nil;task.stage="status";task.route=nil;task.actions=nil
        local waiting=view(task,in_combat and "waiting_for_current_encounter" or
            expired and "reacquiring_destination_after_stopped_progress" or "paused_for_nearby_hazard")
        waiting.hold=false
        return waiting
    end
    if task.stage=="status" or task.stage=="refresh" then
        return propose("reading_current_destination_status",request(task,obs,"instance_entry_status"))
    end
    local status=task.actions
    local p=status and status.position
    if not p or p.known~=true or p.mapKnown~=true or p.mapId~=task.mapId or not ident(p.revision) then
        task.stage="status";return view(task,"current_client_position_required")
    end
    if status.motionUnconfirmed~=true and status.moving~=true and status.traveling~=true and at_goal(task,p) then
        if not settled or not at_goal(task,self) then
            task.stage="status";return view(task,"waiting_for_current_destination_position")
        end
        task.arrivalPending=true;task.cleanupStatus={visitId=obs.visitId,state=status}
        return view(task,"settled_at_destination")
    end
    if task.regroupLeg and task.regroupLeg.sent then
        task.finishing="canceled";return view(task,"waiting_for_fresh_regroup")
    end
    local owner=status.interactionOwner or ""
    if owner~="" and (owner~="exploration" or not task.token) then
        task.stage="status";return view(task,"foreign_interaction_custody")
    end
    if owner=="" and task.token then retire_absent_lease(task);task.route=nil;task.stage="prepare" end
    local start=status.lastMeleeOperation
    if not task.token and settled and self.combatKnown==true and self.inCombat==false and status.autoAttackRequested==true and
       status.autoAttacking~=true and status.autoAttackUnconfirmed~=true and status.moving~=true and status.traveling~=true and
       status.motionUnconfirmed~=true and status.castPending~=true and not (status.movementOwner or {}).active and
       start and start.phase=="outcome_unconfirmed_no_retry" and start.enabled==true and start.transportWritten==true and
       start.selfGuid==task.selfGuid and start.visitId==task.visitId and ident(start.targetGuid) and ident(start.operationRevision) then
        local a=request(task,obs,"melee_stop");a.targetGuid=start.targetGuid;a.expectedStartRevision=start.operationRevision
        return propose("withdrawing_previous_melee_request",a)
    end
    local ms=tonumber(status.interactionLeaseRemainingMs or "0")
    if not task.token or not ms or ms<=M.tuning.renew_below_ms then
        local a=request(task,obs,"acquire_idle_interaction");a.owner="exploration";a.token=task.token;a.leaseMs=M.tuning.lease_ms
        task.afterLease=task.stage;return propose(task.token and "renewing_destination_custody" or "acquiring_destination_custody",a)
    end
    if task.stage=="travel" and task.route then
        local route=task.route
        if not settled or not point(self) or route.serverPositionRevision~=self.positionRevision or route.start.revision~=p.revision or
           distance2(self,route.start)>.05^2 then
            task.route=nil;task.stage="status"
            return view(task,"destination_position_changed_replan")
        end
        local endpoint=route.endpoint
        if task.regroupLeg then
            endpoint=route.plannedPoints[task.regroupLeg.stopIndex]
            if not endpoint then task.finishing="canceled";return view(task,"missing_regroup_leg") end
        end
        -- Native TravelTo can already be within a half yard of a projected
        -- leg endpoint while the requested destination remains out of range.
        local detour=task.recoveryLeg
        if detour and distance2(p,detour.from)<=.05^2 and distance2(endpoint,detour.refused)<=.05^2 then
            task.error="unchanged_interrupted_leg";task.blocked=true
            return view(task,"refused_destination_leg")
        end
        if distance2(p,endpoint)<=.25 then
            task.error="destination_leg_no_progress";task.blocked=true
            return view(task,"refused_destination_leg")
        end
        local a=request(task,obs,"travel_to");a.token=task.token;a.mapId=task.mapId
        a.x,a.y,a.z=endpoint.x,endpoint.y,endpoint.z;a.arrivalDistance=.5
        return propose("traveling_verified_destination_leg",a)
    end
    local a=request(task,obs,"plan_route_leg");a.expectedPositionRevision=p.revision;a.mapId=task.mapId
    local leg=task.recoveryLeg
    if leg and distance2(p,leg.from)>.05^2 then task.recoveryLeg=nil end
    local goal=task.recoveryLeg and task.recoveryLeg.goal or task.routeGoal
    a.x,a.y,a.z=goal.x,goal.y,goal.z
    return propose("planning_verified_destination_leg",a)
end
function M.step(task,obs,frame,sequence,in_combat,can_act)
    slim_task(task)
    local function propose(phase,a) return view(task,phase,can_act and a or nil) end
    if obs.sessionId~=task.sessionId or obs.selfGuid~=task.selfGuid then
        task.finishing="body_changed";return view(task,"body_changed_custody_retained")
    end
    local self=(obs.players or {})[obs.selfGuid]
    if self and self.aliveKnown==true and self.alive==false then task.finishing=task.finishing or "dead" end
    -- DMW 15 Dec 21:23 and 21:27: a go_to's travel_to reply came back
    -- movement_not_dispatched with motionUnconfirmed, and the tank, observed
    -- stopped exactly at the goal, waited in reconcile_travel_to until the plan
    -- was cancelled. The uncertain write is never replayed: a body observed
    -- settled at this go_to's own goal, with nothing pending, closes it. The
    -- receipt stays in history; the status read then confirms arrival. Like
    -- ordinary arrival, the client's own position estimate counts (the tank's
    -- was estimated, 5 min old, while every party member saw him at the goal);
    -- an inferred pose does not. A cancelled walk closes the same way.
    -- Grommash's review of 867: a travel receipt whose own result reported the
    -- body moving or traveling is a walk still under way, not a settled one.
    local function reported_motion(task,u)
        for i=#(task.history or {}),1,-1 do
            local h=task.history[i]
            -- Export/import copies tables. Compare the bound leg as well as
            -- object identity so a reload cannot lose a moving receipt.
            local a=type(h)=="table" and h.operation
            if a==u or type(a)=="table" and a.capability==u.capability and a.sessionId==u.sessionId and
               a.selfGuid==u.selfGuid and a.visitId==u.visitId and a.mapId==u.mapId and a.token==u.token and
               a.x==u.x and a.y==u.y and a.z==u.z then
                local r=type(h.receipt)=="table" and type(h.receipt.payload)=="table" and h.receipt.payload.result
                return type(r)=="table" and (r.moving==true or r.traveling==true)
            end
        end
        return false
    end
    -- A long trip's current endpoint can be far from the final goal.
    -- Settle only the issued leg. Discard its plan and require a fresh
    -- status and route from the stopped pose before another travel press.
    local function leg_reached(u)
        local route=task.route
        return route and point(route.start) and point(route.endpoint) and
            point(u) and arrival_radius(u.arrivalDistance) and distance2(route.endpoint,u)==0 and
            distance2(self,u)<=u.arrivalDistance^2 and distance2(self,route.start)>.05^2
    end
    local u=task.uncertain
    local press,movement=task.motionStop,obs.targetMovement or {}
    local stopped=press and press.written and later_revision(sequence,press.written) and
        movement.targetGuid==task.selfGuid and movement.visitId==task.visitId and
        movement.phase=="stopped" and movement.ready==true and not (obs.recovery or {}).motionPending
    if task.kind=="go_to" and u and not task.operation and u.capability=="travel_to" and
       task.token and u.token==task.token and u.sessionId==task.sessionId and u.selfGuid==task.selfGuid and
       u.visitId==task.visitId and u.mapId==task.mapId and obs.visitId==task.visitId and
       self and self.present==true and self.aliveKnown==true and self.alive==true and self.mapKnown==true and
       self.mapId==task.mapId and self.positionKnown==true and self.positionInferred~=true and
       self.movementKnown==true and self.moving~=true and (obs.navigation or {}).motionUnconfirmed~=true and
       point(self) and (host_ledger_empty(frame) or frame.motionLedgerIdle) and
       (stopped or (at_goal(task,self) or not task.finishing and leg_reached(u)) and not reported_motion(task,u)) then
        local finish=at_goal(task,self)
        local start=(task.route or {}).start
        local reason=finish and "settled_at_goal_after_uncertain_travel" or
            leg_reached(u) and "settled_at_leg_after_uncertain_travel" or "fresh_stop_observed"
        local prev=task.history[#task.history] or {}
        task.lastMotionRecovery={id=task.id,sessionId=task.sessionId,visitId=task.visitId,
            travelAction=(prev.receipt or {}).action_id,outcome=(prev.receipt or {}).outcome,
            stopAction=stopped and press.actionId or nil,reason=reason,observed=sequence}
        task.history[#task.history+1]={reconciled=reason,operation=u,
            position={x=self.x,y=self.y,z=self.z,revision=self.positionRevision}}
        task.uncertain=nil;task.error=nil;task.route=nil;task.actions=nil;task.stage="status";task.motionStop=nil
        task.recoveryLeg=nil
        if stopped and not finish and not task.finishing and (not point(start) or distance2(self,start)<=.05^2) then
            -- No forward heartbeat was written. Ask for a shorter route from
            -- the new pose, keeping the original goal, cancellation ID and
            -- hold deadline. Only a freshly planned leg may produce movement.
            local d=point(u) and math.sqrt(distance2(self,u))
            if d and d>.65 then
                local f=math.max(.55,d/2)/d
                task.recoveryLeg={from={x=self.x,y=self.y,z=self.z},refused={x=u.x,y=u.y,z=u.z},
                    goal={x=self.x+(u.x-self.x)*f,y=self.y+(u.y-self.y)*f,z=self.z+(u.z-self.z)*f}}
            else
                task.blocked,task.error=true,"no_shorter_destination_leg"
            end
        end
    end
    local old=task.uncertain
    if task.kind=="go_to" and old and not task.operation and
       (task.finishing=="canceled" or task.finishing=="superseded") and destination_self(task,obs) and
       self.aliveKnown==true and self.alive==true and
       (task.travelCleanup or host_ledger_empty(frame) or frame.motionLedgerIdle) and
       old.capability=="travel_to" and old.sessionId==task.sessionId and old.selfGuid==task.selfGuid and
       old.visitId==task.visitId and old.mapId==task.mapId and old.token==task.token and task.token then
        local c=task.travelCleanup
        if task.regroupLeg and not (c and c.entered) then
            local owner=obs.interaction or {}
            if owner.owner~="exploration" or owner.token~=task.token or
               ((obs.navigation or {}).movementOwner or {}).active or (obs.recovery or {}).active then
                return view(task,"regroup_cleanup_ownership_changed")
            end
        end
        if not c then
            c={original=detached(task),requestId=task.id..":cleanup-stop",receipts={}}
            task.travelCleanup=c
        end
        if not c.entered and not c.scopeChanged then
            local a=base(task,obs,"stop_movement");a.targetGuid=task.selfGuid;a.rangeYards=0
            return propose("stopping_canceled_uncertain_destination",a)
        end
        -- Joel 15 Dec, no stop states: the stop is sent and the body is seen
        -- standing still. The canceled walk closes; its unknown operation
        -- stays in the history and is never sent again (DMW 23:10: a boss
        -- script's canceled walk waited here for good and held the plan).
        local now=frame.clock and tonumber(frame.clock.monotonicMs)
        local still=c.entered and self.movementKnown==true and self.moving~=true and (obs.navigation or {}).motionUnconfirmed~=true
        if still and now then
            c.stillSince=c.stillSince or now
            if now-c.stillSince>=M.tuning.canceled_walk_still_ms then
                task.history[#task.history+1]={reconciled="canceled_walk_closed_body_still",operation=old,
                    position={x=self.x,y=self.y,z=self.z,revision=self.positionRevision}}
                task.uncertain=nil;task.error=nil;task.route=nil;task.actions=nil;task.travelCleanup=nil
                return view(task,"canceled_walk_closed_body_still")
            end
        elseif c then c.stillSince=nil end
        local waiting=view(task,"destination_cleanup_needs_reconciliation")
        waiting.status.goalStatus="blocked"
        return waiting
    end
    -- A canceled walk on the old map cannot arrive at its old coordinates
    -- after another transfer. Keep its unsettled operation in the checkpoint.
    local walk=task.operation or task.uncertain
    if task.finishing=="canceled" and not task.notifyId and not task.destinationVisit and not task.canceledApproach and
       later_revision(obs.visitId,task.visitId) and
       obs.mapId==task.destinationMapId and self and self.present==true and self.mapKnown==true and self.mapId==obs.mapId and
       host_ledger_empty(frame) and not (task.operation and task.uncertain) and
       (not walk or walk.capability=="travel_to" and walk.sessionId==task.sessionId and walk.selfGuid==task.selfGuid and
        walk.visitId==task.visitId and walk.mapId==task.mapId and walk.token==task.token and task.token) then
        task.canceledApproach={observedVisit=obs.visitId,operation=task.operation,uncertain=task.uncertain}
        task.operation,task.uncertain=nil,nil
    end
    -- A read issued on a visit that has since ended, with nothing pending at
    -- the host, can never be answered. It has no game effect: record it and
    -- read again on the current visit instead of holding the task forever.
    local read=task.operation
    if read and (read.capability=="area_trigger_observation" or read.capability=="instance_entry_status" or
       read.capability=="area_trigger_reference") and not read.cleanup and ident(read.visitId) and later_revision(obs.visitId,read.visitId) and
       host_ledger_empty(frame) then
        task.history[#task.history+1]={operation=read,abandoned="read_visit_ended_without_reply",observedVisit=obs.visitId}
        task.operation=nil
    end
    -- The same holds on the current visit once the host has had nothing
    -- pending for a bounded time: the reply is not coming. Live 2026-12-13
    -- 09:41 a cancelled go_to sat in waiting_for_instance_entry_status until
    -- the client was restarted; cancel could not clear it because the cleanup
    -- read itself was the unanswered operation.
    read=task.operation
    if read and (read.capability=="area_trigger_observation" or read.capability=="instance_entry_status" or
       read.capability=="area_trigger_reference") and host_ledger_empty(frame) then
        local now=type(frame.clock)=="table" and tonumber(frame.clock.monotonicMs)
        read.quietSteps=(read.quietSteps or 0)+1
        if now and not read.quietSinceMs then read.quietSinceMs=now end
        if now and read.quietSinceMs and now-read.quietSinceMs>=M.tuning.unanswered_read_ms or
           not now and read.quietSteps>=M.tuning.unanswered_read_steps then
            task.history[#task.history+1]={operation=read,abandoned="read_unanswered_with_nothing_pending",observedVisit=obs.visitId}
            if read.cleanup then task.cleanupUnanswered=(task.cleanupUnanswered or 0)+1 end
            task.operation=nil
        end
    elseif read then read.quietSteps,read.quietSinceMs=nil,nil end
    -- A committed write the host never entered has no reservation and gets no
    -- receipt: a swap, fault or epoch fence refuses the rejection record too.
    -- Any write the host did enter stays in frame.pending until its receipt is
    -- applied, so a bounded quiet ledger proves it was never sent. End it as
    -- not_dispatched would, visibly, instead of waiting forever (live DMW
    -- 2026-12-16 03:23-03:32, go_to in waiting_for_travel_to).
    -- A write once seen in frame.pending was entered: if the ledger later
    -- empties with no receipt this task matched, its result went elsewhere and
    -- is uncertain, never "not sent".
    local write=task.operation
    if write and not (write.capability=="area_trigger_observation" or write.capability=="instance_entry_status" or
       write.capability=="area_trigger_reference") then
        if not write.seenPending and pending_shows(frame,write) then write.seenPending=true end
        if host_ledger_empty(frame) then
            local now=type(frame.clock)=="table" and tonumber(frame.clock.monotonicMs)
            write.unenteredSteps=(write.unenteredSteps or 0)+1
            if now and not write.unenteredSinceMs then write.unenteredSinceMs=now end
            if now and write.unenteredSinceMs and now-write.unenteredSinceMs>=M.tuning.unentered_write_ms or
               not now and write.unenteredSteps>=M.tuning.unentered_write_steps then
                task.operation=nil
                if write.seenPending then
                    task.history[#task.history+1]={operation=write,abandoned="write_receipt_unmatched",observedVisit=obs.visitId}
                    task.uncertain=write;task.error="operation_receipt_unmatched"
                else
                    task.history[#task.history+1]={operation=write,abandoned="write_never_entered_with_nothing_pending",observedVisit=obs.visitId}
                    task.error="operation_never_entered"
                    if write.capability=="release_interaction" then task.releaseRefused=true;task.cleanupStatus=nil
                    elseif not write.cleanupStop then task.blocked=true;task.blockedBy=write.capability end
                end
            end
        else write.unenteredSteps,write.unenteredSinceMs=nil,nil end
    end
    if task.operation then return view(task,"waiting_for_"..task.operation.capability) end
    if task.uncertain then return view(task,"reconcile_"..task.uncertain.capability) end
    if task.kind=="go_to" then return coordinate_step(task,obs,self,sequence,in_combat,can_act) end
    if task.notifyId and not task.destinationVisit and not (task.native and task.native.notDispatched==true) then
        if ended_source(task.native,obs.visitId) and self and self.present==true and self.mapKnown==true and self.mapId==obs.mapId and
           host_ledger_empty(frame) then
            local a,done=cleanup(task,obs)
            if not done then return propose("reconciling_old_visit_custody",a) end
            -- The native one-shot remains pending. Archive its exact receipt and
            -- yield the new visit without claiming that this trigger caused it.
            task.finishing=task.finishing or unlinked_phase
            return {task=task,done=true,status={id=task.id,kind=task.kind,phase=unlinked_phase,reason=task.finishing,
                clientRequestId=task.notifyId}}
        end
        return propose("observing_trigger_delivery",request(task,obs,"area_trigger_observation"))
    end
    local quiet=host_ledger_empty(frame)
    -- The destination visit itself has ended (a wipe and a teleport out, say)
    -- with nothing pending: this entry is over. Reconcile its own lease on the
    -- current visit and report that, instead of waiting for a visit that
    -- cannot return while a new entry queues behind it.
    if task.destinationVisit and later_revision(obs.visitId,task.destinationVisit) and quiet and
       self and self.present==true and self.mapKnown==true and self.mapId==obs.mapId then
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_old_visit_custody",a) end
        task.finishing=task.finishing or "destination_visit_ended"
        return {task=task,done=true,status={id=task.id,kind=task.kind,phase="complete",reason=task.finishing}}
    end
    if task.destinationVisit or task.canceledApproach then
        if task.destinationVisit and (obs.visitId~=task.destinationVisit or obs.mapId~=task.destinationMapId) or
           task.canceledApproach and not canceled_cleanup_visit(task,obs,self) then return view(task,"waiting_for_destination_observation") end
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_old_visit_custody",a) end
        if task.finishing or regroup(task,obs) then task.finishing=task.finishing or "regroup_observed";return {task=task,done=true,status={id=task.id,kind=task.kind,phase="complete",reason=task.finishing}} end
        local waiting=view(task,"waiting_for_fresh_owner_regroup")
        -- The crossing and parent cleanup are observed. Resume the unchanged
        -- normal follow intent while separately awaiting defensible regroup.
        waiting.hold=false
        return waiting
    end
    if obs.visitId~=task.visitId or obs.mapId~=task.mapId then
        -- A finished, cancelled or refused entry holds no unsettled write
        -- here (those returned above). After its visit ended it can only
        -- reconcile its own lease and retire with that reason.
        if (task.finishing or task.blocked) and later_revision(obs.visitId,task.visitId) and quiet and
           self and self.present==true and self.mapKnown==true and self.mapId==obs.mapId then
            local a,done=cleanup(task,obs)
            if not done then return propose("reconciling_old_visit_custody",a) end
            task.finishing=task.finishing or task.error or "visit_changed"
            return {task=task,done=true,status={id=task.id,kind=task.kind,phase=task.blocked and "blocked" or "complete",
                reason=task.finishing,error=task.error}}
        end
        return view(task,"unlinked_visit_change_custody_retained")
    end
    if task.finishing or in_combat then
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_entry_custody",a) end
        if task.finishing then return {task=task,done=true,status={id=task.id,kind=task.kind,phase="complete",reason=task.finishing}} end
        return view(task,"waiting_for_current_encounter")
    end
    if task.blocked then
        local a,done=cleanup(task,obs)
        if not done then return propose("reconciling_refused_entry_custody",a) end
        -- The refusal stays visible for the owner or planner, but it no
        -- longer holds the body: follow, healing and defense carry on.
        local refused=view(task,"entry_refused_inspect_before_retry")
        refused.hold=false
        return refused
    end
    if task.stage=="status" or task.stage=="refresh" then return propose("reading_current_entry_status",request(task,obs,"instance_entry_status")) end
    if task.stage=="references" then local a=request(task,obs,"area_trigger_reference");a.destinationMapId=task.destinationMapId;return propose("reading_allowed_entry_references",a) end
    if task.stage=="observe_trigger" then return propose("reading_trigger_operation",request(task,obs,"area_trigger_observation")) end
    local state=task.actions or {};local p=state.position or {}
    if state.sessionId~=task.sessionId or state.selfGuid~=task.selfGuid or p.known~=true or p.mapKnown~=true or p.mapId~=task.mapId or not ident(p.revision) then
        task.afterRefresh=task.stage=="travel" and "travel" or "prepare";task.stage="refresh"
        return view(task,"current_client_position_required")
    end
    local owner=state.interactionOwner or "";local ms=tonumber(state.interactionLeaseRemainingMs or "0")
    if owner~="" and (owner~="exploration" or not task.token) then return view(task,"foreign_interaction_custody") end
    if owner=="" and task.token then task.error="owned_lease_lapsed";task.blocked=true;return view(task,"owned_lease_lapsed") end
    if not task.token or not ms or ms<=M.tuning.renew_below_ms then
        local a=request(task,obs,"acquire_idle_interaction");a.owner="exploration";a.token=task.token;a.leaseMs=M.tuning.lease_ms
        task.afterLease=task.stage;return propose(task.token and "renewing_entry_custody" or "acquiring_entry_custody",a)
    end
    if task.startRecovery and not task.recoveryDone then
        local self=(obs.players or {})[obs.selfGuid]
        if not self or not finite(self.orientation) then return view(task,"actual_orientation_required_for_recovery") end
        local bearing=(task.startRecovery.absoluteBearingRadians-self.orientation+pi)%(2*pi)-pi
        local a=request(task,obs,"move_body");a.bearingRadians=bearing;a.durationMs=task.startRecovery.durationMs;a.jump=false
        a.sequenceId=sequence;a.idleToken=task.token
        return propose("executing_explicit_measured_start_recovery",a)
    end
    if contains(task.volume,p) then
        local a=request(task,obs,"notify_area_trigger");a.token=task.token;a.triggerId=task.volume.triggerId
        a.expectedPositionRevision=p.revision;a.expectedRevision=task.nativeRevision
        a.clientRequestId=task.id..":"..(task.serial+1)
        return propose("notifying_actual_actor_in_volume",a)
    end
    if task.stage=="travel" and task.route then
        local endpoint=task.route.endpoint
        local a=request(task,obs,"travel_to");a.token=task.token;a.mapId=task.mapId
        a.x,a.y,a.z=endpoint.x or 0,endpoint.y or 0,endpoint.z or 0;a.arrivalDistance=.5
        return propose("walking_verified_entry_leg",a)
    end
    local a=request(task,obs,"plan_route_leg");a.expectedPositionRevision=p.revision;a.mapId=task.mapId
    local goal=task.routeGoal or approach(task.volume,p);a.x,a.y,a.z=goal.x,goal.y,goal.z
    return propose("planning_verified_ground_entry_leg",a)
end
return M
