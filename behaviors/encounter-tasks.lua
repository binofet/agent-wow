-- Temporary script tasks. The host transports structured intent and finite
-- movement ownership; this module owns the task's conditions and lifecycle.
local M = {tuning={rooted_owner_aura_types={[7]=true,[12]=true,[26]=true},hold_escape_ms=7000,hold_escape_health=35,lease_ms=3000,renew_below_ms=1500,response_yards=10,anchor_yards=2,pull_regroup_yards=10,pull_min_range_yards=8,pull_range_padding=2,contact_age_ms=5000,ambush_ready_health=95,ambush_ready_mana=80}}
local return_step_settled
local state = {retired={}}
local explore_observe
local plan_owns_child,owner_end_chain
local instance_entry = encounter_instance_entry
local summoning = encounter_party_summon
local spell_request = encounter_spell_invocation
local function destination_task(kind) return kind=="enter_instance" or kind=="go_to" end
function M.supports(kind)
    return kind=="wait_here" or kind=="wait_for_pull" or destination_task(kind) or kind=="rally_to" or
        kind=="party_summon" or kind=="pull_back" or kind=="ranged_pull" or kind=="use_owned_key" or
        kind=="party_pull" or kind=="clear_area" or kind=="cancel_plan" or kind=="regain_floor" or kind=="boss_pull" or
        kind=="heal_reach"
end
local function number(n) return type(n)=="number" and n==n and n>-math.huge and n<math.huge end
local function id(s) return type(s)=="string" and #s>0 and #s<=80 end
local function guid(s)
    if not id(s) or #s>20 or byte_at(s,1)==48 then return end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return end end
    if #s<20 or s<="18446744073709551615" then return s end
end
local function alive(p) return p and p.present==true and p.aliveKnown==true and p.alive==true end
local function revision(s) return s=="0" or guid(s) end
local function newer_revision(a,b)
    return revision(a) and revision(b) and (#a>#b or #a==#b and a>b)
end
local function key_task_id(s)
    if not id(s) or #s>48 then return false end
    for i=1,#s do local b=byte_at(s,i);if not (b>=48 and b<=57 or b>=65 and b<=90 or b>=97 and b<=122 or b==45 or b==95) then return false end end
    return true
end
local function position(p,map)
    if not p or p.present~=true or p.positionKnown~=true or p.mapKnown~=true or p.mapId~=map then return end
    local x,y,z=p.x or 0,p.y or 0,p.z or 0
    if number(x) and number(y) and number(z) then return {x=x,y=y,z=z} end
end
local function near(a,b,r)
    return a and b and (a.x-b.x)^2+(a.y-b.y)^2+(a.z-b.z)^2<=r*r
end
local function witnessed_position(player,map)
    if player and player.positionEstimated~=true and player.positionInferred~=true then return position(player,map) end
end
local function uint32(n) return number(n) and n>0 and n<=4294967295 and n%1==0 end
local function ranged_anchor(a)
    return type(a)=="table" and id(a.sessionId) and guid(a.selfGuid) and guid(a.visitId) and
        number(a.mapId) and a.mapId>=0 and a.mapId%1==0 and guid(a.positionRevision) and
        number(a.x) and number(a.y) and number(a.z)
end
local function same_anchor(a,b)
    return ranged_anchor(a) and ranged_anchor(b) and a.sessionId==b.sessionId and a.selfGuid==b.selfGuid and
        a.visitId==b.visitId and a.mapId==b.mapId and a.positionRevision==b.positionRevision and near(a,b,0)
end
-- Input must name the current stopped own pose, not arbitrary return XYZ.
-- Preserve received versus client-written provenance without inventing a route.
-- Moving flags set while the position has not changed for frozen_moving_ms.
local function frozen_moving(self)
    local age=type(self)=="table" and self.moving==true and tonumber(self.positionAgeMs)
    return age and age>=(M.tuning.frozen_moving_ms or 5000) or false
end
-- Grommash, review of 945: a new copy of an instance gets the same creature
-- guids on AzerothCore (each InstanceMap's guid generator starts at 1 and
-- loads the same spawns), so what was learned in the old copy must not carry
-- into a fresh one. Entering a map from a different known map forgets that
-- map's remembered skips, dead anchors, blocked spots and fight anchors. A
-- relog inside the instance only passes through an unknown map: it keeps them.
local function forget_map_memory(mapId)
    local function keep(list)
        if type(list)~="table" then return list end
        local kept={}
        for _,e in ipairs(list) do if type(e)=="table" and e.mapId~=mapId then kept[#kept+1]=e end end
        return kept
    end
    if type(state.unreachable)=="table" then
        local kept={}
        for g,e in pairs(state.unreachable) do if type(e)=="table" and e.mapId~=mapId then kept[g]=e end end
        state.unreachable=kept
    end
    state.deadAnchors=keep(state.deadAnchors);state.blockedAnchors=keep(state.blockedAnchors);state.fightAnchors=keep(state.fightAnchors)
end
-- Grommash, review of 922 (the 04:21 lesson): a relog only with the self
-- and every observed member alive and out of combat, and no recovery.
local function relog_party_safe(o)
    local me=(o.players or {})[o.selfGuid]
    if not alive(me) or me.inCombat==true or (o.recovery or {}).active==true then return false end
    for _,q in pairs(o.players or {}) do
        if type(q)=="table" and q.present==true and (q.aliveKnown~=true or q.alive~=true or q.combatKnown~=true or q.inCombat==true) then return false end
    end
    return true
end
local function witness_anchor(o,sequence)
    local self=(o.players or {})[o.selfGuid];local nav=o.navigation or {}
    local p=position(self,o.mapId)
    if not alive(self) or not p or self.guid~=o.selfGuid or not guid(self.positionRevision) or
       self.positionInferred==true or self.movementKnown~=true or self.moving==true or self.swimming==true or
       nav.motionUnconfirmed==true or nav.bodyMovementSupported~=true then return end
    p.sessionId,p.selfGuid,p.visitId,p.mapId=o.sessionId,o.selfGuid,o.visitId,o.mapId
    p.positionRevision,p.sequence=self.positionRevision,sequence
    p.positionSource=self.positionEstimated==true and "client_written" or "received"
    if ranged_anchor(p) then return p end
end
local function finish(task,reason) task.finishing=task.finishing or reason end
-- Nothing in flight at the host. pending_active counts reserved and accepted
-- actions; retained UNKNOWN history stays listed in frame.pending for good
-- (907), so counting frame.pending would wait forever behind it. An older
-- host without pending_active is read conservatively.
local function host_ledger_idle(frame)
    if type(frame)~="table" then return false end
    if frame.pending_active~=nil then return tostring(frame.pending_active)=="0" end
    return type(frame.pending)=="table" and next(frame.pending)==nil and
        tostring(frame.pending_total or "0")=="0" and frame.pending_truncated~=true
end
local pose_escalate -- never-stop ladder for an unwitnessed own pose, defined before on_event
local go_to_leg -- a refused go_to walks in legs, defined before step
local flank_anchor -- the never-stop flank rung's anchor, defined before ladder_rung
local plan_request,plan_receipt -- leader pull plan, defined with the plan below
-- The authored slot stays fixed across the exploration release and the fresh
-- movement lease. Accept a current own written pose and reject inferred splines.
local function arrival_slot_problem(task,obs)
    if obs.sessionId~=task.sessionId or obs.selfGuid~=task.selfGuid then return "body_changed" end
    if obs.visitId~=task.visitId or obs.mapId~=task.mapId then return "visit_changed" end
    local self=(obs.players or {})[obs.selfGuid]
    if self and self.aliveKnown==true and self.alive==false then return "dead" end
    local p=position(self,task.mapId)
    if not p or not alive(self) or self.guid~=task.selfGuid or self.movementKnown~=true or
       self.positionInferred==true or not guid(self.positionRevision) or type(obs.navigation)~="table" or
       obs.navigation.motionUnconfirmed==true then return "arrival_hold_position_unverified" end
    if self.moving==true or not near(p,task.routeGoal or task.anchor,task.arrivalDistance) then return "arrival_hold_position_changed" end
end
local function pop(task,status)
    state.last=status or {id=task.id,kind=task.kind,phase="complete",reason=task.finishing,
        routeError=task.routeError,
        targetGuid=task.targetGuid,tankGuid=task.tankGuid,spellId=task.spellId,contact=task.contact,cast=task.cast,
        anchor=task.returnAnchor or task.pullAnchor,maxOutwardYards=task.maxOutwardYards,parentId=task.parentId,arrival=task.arrival,
        firingPoint=task.firingPoint,routeRefused=task.routeRefused,shotRefused=task.shotRefused,
        standRefused=task.standRefused}
    if task.kind=="enter_instance" or task.kind=="go_to" and task.travelCleanup or task.kind=="party_summon" and task.pending then state.retired[task.id]={reason=task.finishing,task=task}
    else state.retired[task.id]=task.finishing end
    if task.lastMotionRecovery then state.lastMotionRecovery=task.lastMotionRecovery end
    state.current=nil
end
-- Patrol ambush: the tank holds at its cubby anchor until the named patrol
-- member is observed within triggerYards of the firing point (or the anchor)
-- and every named companion patroller is at least avoidYards away from it.
-- Only then does the ordinary ranged pull walk out, cast and return.
local function ambush_valid(a,target)
    if type(a)~="table" or not number(a.triggerYards) or a.triggerYards<1 or a.triggerYards>45 or
       not number(a.maxPositionAgeMs) or a.maxPositionAgeMs<100 or a.maxPositionAgeMs>10000 or
       type(a.avoidGuids)~="table" or #a.avoidGuids>8 or
       #a.avoidGuids>0 and (not number(a.avoidYards) or a.avoidYards<=0 or a.avoidYards>80) or
       a.fired~=nil and type(a.fired)~="boolean" or a.closing~=nil and type(a.closing)~="boolean" or
       a.lastDistance~=nil and (not number(a.lastDistance) or a.lastDistance<0) or
       a.approaching~=nil and type(a.approaching)~="boolean" then return false end
    for i,g in ipairs(a.avoidGuids) do if not guid(g) or g==target then return false end end
    return true
end
local function ambush_request(v,target)
    if type(v)~="table" then return end
    local a={triggerYards=v.triggerYards,avoidYards=v.avoidYards,maxPositionAgeMs=v.maxPositionAgeMs or 2500,closing=v.closing,avoidGuids={}}
    if v.avoidGuids~=nil then
        if type(v.avoidGuids)~="table" then return end
        for i,g in ipairs(v.avoidGuids) do a.avoidGuids[i]=g end
    end
    if ambush_valid(a,target) then return a end
end
-- Optional no-go circles (x, y, radius) for the outbound walk only: a planned
-- corner or the straight line between corners inside one turns the pull back.
-- A written step is over, whether written in full or ended early by the
-- module (body, lease or authoritative position changed mid-step); the
-- observed pose decides its progress. UNKNOWN or reconciliation stays pending.
-- Also applied to a receipt already held, so a reload settles it.
-- A step the module ended before writing anything (transport_written=false on a
-- settled, non-UNKNOWN receipt) is over too: nothing can still arrive, so it
-- settles as noWrite and is never replayed. UNKNOWN, a gRPC error, a required
-- reconciliation or an uncertain/ambiguous write keeps its custody.
return_step_settled=function(op)
    local r=op.receipt;local p=r and r.payload or {}
    if r and (r.outcome=="confirmed" or r.outcome=="settled_unverified") and
       not p.grpc_status and not p.reconciliationRequired then
        if p.transport_written==true then op.settled=true
        elseif p.transport_written==false and not p.transport_outcome_unknown and not p.correlation_ambiguous and
               not p.write_unconfirmed and not p.writeUnconfirmed then op.settled=true;op.noWrite=true end
    end
    return op.settled
end
-- The local pull lane: how far a ranged pull may walk from its anchor, and how
-- far its floor may differ in height. Tuning, not a Go permission.
local function lane_yards() return number(M.tuning.ranged_pull_lane_yards) and M.tuning.ranged_pull_lane_yards or 30 end
local function floor_yards() return number(M.tuning.ranged_pull_floor_yards) and M.tuning.ranged_pull_floor_yards or 1 end
-- A line-of-sight pull (nothing in the normal lane can see the target: walk
-- out until it can, shoot, run back around the corner) may ask for a longer
-- lane and more height difference, bounded by these.
local function max_lane_yards() return number(M.tuning.los_pull_max_lane_yards) and M.tuning.los_pull_max_lane_yards or 45 end
local function max_floor_yards() return number(M.tuning.los_pull_max_floor_yards) and M.tuning.los_pull_max_floor_yards or 3 end
local function task_lane(task) return number(task.laneYards) and task.laneYards or lane_yards() end
local function task_floor(task) return number(task.floorYards) and task.floorYards or floor_yards() end
local function avoid_zones(list)
    if type(list)~="table" or #list>32 then return end
    local out={}
    for i,z in ipairs(list) do
        if type(z)~="table" or not number(z.x) or not number(z.y) or not number(z.r) or z.r<=0 or z.r>60 then return end
        out[i]={x=z.x,y=z.y,r=z.r}
    end
    return out
end
-- Exact closest approach of the segment a-b to each circle centre: this runs
-- for every candidate walk, so it must not sample along the line.
local function avoid_hit(a,b,zones)
    local dx,dy=b.x-a.x,b.y-a.y;local len2=dx*dx+dy*dy
    for _,z in ipairs(zones) do
        local t=len2>0 and ((z.x-a.x)*dx+(z.y-a.y)*dy)/len2 or 0
        if t<0 then t=0 elseif t>1 then t=1 end
        local ex,ey=a.x+t*dx-z.x,a.y+t*dy-z.y
        if ex*ex+ey*ey<z.r*z.r then return true end
    end
end
local function request(v)
    if not id(v.id) or v.ownerGuid~=nil and not guid(v.ownerGuid) or
       v.responseYards~=nil and (not number(v.responseYards) or v.responseYards<=0) or
       v.deadlineMonotonicMs~=nil and (not number(v.deadlineMonotonicMs) or v.deadlineMonotonicMs<0) then return end
    if v.task=="heal_reach" then
        -- Grommash, review of 932: a healer's spot at spell reach of a tank
        -- standing in a pack's clearance is validated before any walk:
        -- floor at the patient's height under it, then sight to him.
        if not state.observed or not guid(v.patientGuid) or type(v.points)~="table" or #v.points<1 or #v.points>16 or
           type(v.patient)~="table" or not number(v.patient.x) or not number(v.patient.y) or not number(v.patient.z) then return end
        local pts={}
        for _,q in ipairs(v.points) do
            if type(q)~="table" or not number(q.x) or not number(q.y) or not number(q.z) then return end
            pts[#pts+1]={x=q.x,y=q.y,z=q.z}
        end
        return {id=v.id,kind=v.task,healStage="floor",patientGuid=v.patientGuid,
            patient={x=v.patient.x,y=v.patient.y,z=v.patient.z},points=pts}
    end
    if v.task=="regain_floor" then
        if not state.observed then return end
        if v.singleStep~=nil then
            local b,w=v.singleStep,v.toward
            if type(b)~="table" or type(w)~="table" or state.current or state.next or state.plan or
               v.offmesh or v.unstick or v.relog or v.witness or v.walkable or
               not id(b.sessionId) or not guid(b.selfGuid) or not guid(b.visitId) or not number(b.mapId) or
               not guid(b.groupGuid) or b.leaderGuid~=b.selfGuid or not guid(b.positionRevision) or
               not number(b.x) or not number(b.y) or not number(b.z) or not number(state.clockMs) or
               not number(w.x) or not number(w.y) or not number(w.z) or w.z-b.z>1 or b.z-w.z>3 or
               math.abs(math.sqrt((w.x-b.x)^2+(w.y-b.y)^2)-1.4)>.03 then return end
            return {id=v.id,kind=v.task,floorStage="step",floorSteps=0,singleStep=b,
                    stepAt=state.clockMs,floorTarget={x=w.x,y=w.y,z=w.z}}
        end
        if v.toward~=nil then
            -- Straight walk: bounded observed steps toward a point, for a
            -- short hop the route verifier refuses (a step it calls a ledge).
            local w=v.toward
            if type(w)~="table" or not number(w.x) or not number(w.y) or not number(w.z) then return end
            return {id=v.id,kind=v.task,floorStage="step",floorSteps=0,toward={x=w.x,y=w.y,z=w.z},floorTarget={x=w.x,y=w.y,z=w.z},unstick=v.unstick==true or nil,
                    offmesh=v.offmesh==true or nil}
        end
        if v.witness==true then return {id=v.id,kind=v.task,floorStage="witness",floorSteps=0,unstick=v.unstick==true or nil} end
        if v.walkable~=nil then
            local r=type(v.walkable)=="table" and v.walkable.radius
            if not number(r) or r<1 or r>60 then return end
            return {id=v.id,kind=v.task,floorStage="walkable",floorSteps=0,walkRadius=r,unstick=v.unstick==true or nil}
        end
        if v.relog~=nil then
            if type(v.relog)~="string" or #v.relog==0 or #v.relog>200 then return end
            return {id=v.id,kind=v.task,floorStage="relog",floorSteps=0,relogReason=v.relog,unstick=v.unstick==true or nil}
        end
        return {id=v.id,kind=v.task,floorStage="survey",floorSteps=0,unstick=v.unstick==true or nil}
    end
    if v.task=="use_owned_key" then
        if not state.observed or not key_task_id(v.id) or not guid(v.keyGuid) or not guid(v.objectGuid) or
           not uint32(v.keyEntry) or not uint32(v.objectEntry) or not uint32(v.spellId) then return end
        return {id=v.id,kind=v.task,keyGuid=v.keyGuid,keyEntry=v.keyEntry,objectGuid=v.objectGuid,objectEntry=v.objectEntry,spellId=v.spellId}
    end
    if v.task=="pull_back" then
        if not guid(v.targetGuid) or not guid(v.tankGuid) or not uint32(v.spellId) or
           v.maxOutwardYards~=nil and (not number(v.maxOutwardYards) or v.maxOutwardYards<=0) or
           not v.deadlineMonotonicMs or v.targetGuid==v.tankGuid then return end
        return {id=v.id,kind=v.task,targetGuid=v.targetGuid,tankGuid=v.tankGuid,spellId=v.spellId,
            childId="pull:"..v.id,guideGuid=v.tankGuid,destinationGuid=v.tankGuid,maxOutwardYards=v.maxOutwardYards,
            responseYards=v.responseYards or M.tuning.pull_regroup_yards,deadline=v.deadlineMonotonicMs}
    end
    if v.task=="ranged_pull" then
        if not guid(v.targetGuid) or not uint32(v.spellId) or not ranged_anchor(v.anchor) or
           v.targetGuid==v.anchor.selfGuid or not state.observed or
           v.anchor.sessionId~=state.observed.sessionId or v.anchor.selfGuid~=state.observed.selfGuid or
           v.anchor.visitId~=state.observed.visitId or v.anchor.mapId~=state.observed.mapId or
           v.arrivalYards~=nil and (not number(v.arrivalYards) or v.arrivalYards<.5 or v.arrivalYards>3) then return end
        local a=state.observed.anchor
        if not same_anchor(a,v.anchor) then return end
        local ambush=v.ambush~=nil and ambush_request(v.ambush,v.targetGuid)
        if v.ambush~=nil and not ambush then return end
        if v.laneYards~=nil and (not number(v.laneYards) or v.laneYards<lane_yards() or v.laneYards>max_lane_yards()) then return end
        if v.floorYards~=nil and (not number(v.floorYards) or v.floorYards<floor_yards() or v.floorYards>max_floor_yards()) then return end
        local lane,flr=v.laneYards or lane_yards(),v.floorYards or floor_yards()
        local f=v.firingPoint
        if f~=nil and (type(f)~="table" or not number(f.x) or not number(f.y) or not number(f.z) or
           not near(a,f,lane) or math.abs(a.z-f.z)>flr) then return end
        -- Optional explicit return point (the safe spot) when firing from a post the tank already holds.
        local r=v.returnPoint
        if r~=nil and (type(r)~="table" or not number(r.x) or not number(r.y) or not number(r.z) or
           not near(a,r,lane) or math.abs(a.z-r.z)>flr) then return end
        local back=a
        if r then back={};for k,val in pairs(a) do back[k]=val end;back.x,back.y,back.z=r.x,r.y,r.z end
        local avoid=v.avoid~=nil and avoid_zones(v.avoid)
        if v.avoid~=nil and (not avoid or f==nil) then return end
        return {id=v.id,kind=v.task,targetGuid=v.targetGuid,spellId=v.spellId,childId="ranged:"..v.id,
            sessionId=a.sessionId,selfGuid=a.selfGuid,visitId=a.visitId,mapId=a.mapId,returnAnchor=back,
            firingPoint=f and {x=f.x,y=f.y,z=f.z} or nil,outbound=f~=nil,ambush=ambush or nil,avoid=avoid or nil,
            arrivalYards=v.arrivalYards or 1.5,deadline=v.deadlineMonotonicMs,
            -- Patrol pulls: wait at the firing point until the target walks into this range.
            awaitRange=number(v.awaitRangeYards) and v.awaitRangeYards>=5 and v.awaitRangeYards<=35 and v.awaitRangeYards or nil,
            awaitMs=number(v.awaitMs) and v.awaitMs>0 and v.awaitMs or 120000,
            backpedal=v.backpedal==true or nil,laneYards=v.laneYards,floorYards=v.floorYards}
    end
    if v.task=="rally_to" then
        if not guid(v.guideGuid) or not v.deadlineMonotonicMs or
           v.destinationGuid~=nil and not guid(v.destinationGuid) then return end
        return {id=v.id,kind=v.task,guideGuid=v.guideGuid,destinationGuid=v.destinationGuid,
                responseYards=v.responseYards or 5,deadline=v.deadlineMonotonicMs}
    end
    if v.task=="wait_here" then
        if v.deadlineMonotonicMs~=nil or v.assist~=nil and type(v.assist)~="boolean" then return end
        return {id=v.id,kind=v.task,assist=v.assist}
    end
    return {id=v.id,kind="wait_for_pull",ownerGuid=v.ownerGuid,responseYards=v.responseYards,
            deadline=v.deadlineMonotonicMs,stage="requested"}
end

-- One jumping move_body press toward goal, with no clearance route (the
-- off-mesh step, offmesh_step): bearing relative to the body's facing,
-- offmesh_step_ms long.
local function offmesh_press(obs,sequence,goal)
    local self=(obs.players or {})[obs.selfGuid];local nav=obs.navigation or {}
    if not self or self.present~=true or self.aliveKnown~=true or self.alive~=true or self.positionKnown~=true or
       nav.bodyMovementSupported~=true or type(nav.movementOwner)=="table" and nav.movementOwner.active==true or
       (obs.interaction or {}).owner and obs.interaction.owner~="" or (obs.recovery or {}).active or
       not number(goal.x) or not number(goal.y) then return end
    local dx,dy=goal.x-(self.x or 0),goal.y-(self.y or 0)
    local d=math.sqrt(dx*dx+dy*dy)
    if d<.5 then return end
    -- atan2 by bisection, as encounter_movement.anchor_step does.
    local lo,hi=0,1.5707963267948966
    local ratio=math.abs(dx)/d
    for _=1,24 do local mid=(lo+hi)/2;if math.cos(mid)>ratio then lo=mid else hi=mid end end
    local heading=(lo+hi)/2
    if dx<0 then heading=3.141592653589793-heading end
    if dy<0 then heading=-heading end
    local bearing=heading-(number(self.orientation) and self.orientation or 0)
    while bearing>3.141592653589793 do bearing=bearing-6.283185307179586 end
    while bearing< -3.141592653589793 do bearing=bearing+6.283185307179586 end
    return {capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,sequenceId=sequence,bearingRadians=bearing,
        durationMs=(M.plan_tuning or {}).offmesh_step_ms or 500,jump=true}
end
-- Regain walkable floor: the route planner refuses a start with no navmesh
-- floor under it (a body nudged into a mesh gap by a step or a fight). Survey
-- the floor around the body; if none is under it but some is within reach,
-- take one bounded body step onto it, observe, and survey again. At most
-- max_floor_steps steps; every end names its reason. No step is replayed.
-- Grommash, review of 954: a walkable point is random navmesh with no
-- creature clearances. Keep only points (and straight steps to them) outside
-- every unengaged hostile's reach (the level-adjusted clearance plus a body
-- edge, else aggro_base+aggro_margin) and off every known patrol path;
-- prefer the point nearest the leader. None left: the rung is skipped.
local function walkable_pick(obs,from,cands)
    local T=M.plan_tuning or {}
    local cl=encounter_movement_points and encounter_movement_points.creature_clearances and
        encounter_movement_points.creature_clearances(obs,{}) or {}
    local danger={}
    for g,o in pairs(obs.targets or {}) do
        local op=alive(o) and o.engaged~=true and o.factionTemplateHostileToSelf==true and position(o,obs.mapId)
        if op then
            local r=number(cl[g]) and cl[g]+(T.way_edge_yards or 1.5) or (T.aggro_base or 20)+(T.aggro_margin or 3)
            danger[#danger+1]={p=op,r=r}
        end
    end
    local me=(obs.players or {})[obs.selfGuid]
    local level=me and me.levelKnown==true and number(me.level) and me.level or 60
    local g=(obs.party or {}).group or {}
    local leader=g.leaderGuid and (obs.players or {})[g.leaderGuid]
    local lp=leader and leader.present==true and position(leader,obs.mapId)
    local best,bd
    for _,q in ipairs(type(cands)=="table" and cands or {}) do
        local ok=not (M.patrol_path_at and M.patrol_path_at(obs,q,level))
        local d=math.sqrt((q.x-from.x)^2+(q.y-from.y)^2)
        local n=math.max(1,math.ceil(d/2))
        for i=0,n do
            if not ok then break end
            local t=i/n;local x,y=from.x+(q.x-from.x)*t,from.y+(q.y-from.y)*t
            for _,z in ipairs(danger) do
                if (z.p.x-x)^2+(z.p.y-y)^2<z.r*z.r then ok=false;break end
            end
        end
        if ok then
            local k=lp and math.sqrt((q.x-lp.x)^2+(q.y-lp.y)^2) or d
            if not bd or k<bd then best,bd=q,k end
        end
    end
    return best
end
M.tuning.max_floor_steps=3
M.tuning.max_straight_steps=60
M.tuning.straight_arrival_yards=2
M.tuning.unstick_evidence_waits=20
M.tuning.straight_progress_yards=.3
local floor_rings={1,2,3}
local function floor_event(task,event)
    local op=task and task.floorPending;local r=event.receipt
    if not op or not r then return end
    local p=r.payload or {}
    if p.policy_request_id~=op.id or p.capability~=op.capability then return end
    task.floorReceipt=r
    -- Plain move_body retires the host row even for an unconfirmed
    -- dispatch. The correlated phase still forbids a retry, including
    -- when transport_written only proves an earlier packet in the step.
    local uncertain=r.outcome=="unknown" or p.reconciliationRequired==true or
        op.capability=="move_body" and r.outcome=="settled_unverified" and
        (p.phase=="transport_unconfirmed_no_retry" or p.phase=="witness_pose_unconfirmed_no_retry" or
         p.phase=="dispatch_unconfirmed_no_retry")
    if op.witness and type(state.witnessTry)=="table" and state.witnessTry.taskId==task.id then
        state.witnessTry.outcome=uncertain and "unknown" or
            (r.outcome~="not_dispatched" and r.outcome~="failed" and p.transport_written==true) and "written" or "refused"
    end
    -- End the task without changing custody of any retained host UNKNOWN.
    task.floorPending=nil
    if uncertain then
        local resume=state.clearResume
        if resume and resume.pose==task.id and op.capability=="move_body" then
            resume.uncertainPose={revision=op.positionRevision or (state.witnessTry or {}).revision,
                written=op.clientRevision,actionId=r.action_id,phase=p.phase}
        end
        task.floorUnknown=true;return
    end
    if op.witness then
        -- An older native client lacks the press; stop proposing it there.
        if p.grpc_message=="installed body input lacks witness_pose" then state.witnessUnsupported=true end
        task.witnessDetail=p.detail~="" and p.detail or p.grpc_message
        if r.outcome~="not_dispatched" and r.outcome~="failed" and p.transport_written==true then finish(task,"witnessed")
        else finish(task,"witness_refused") end
        return
    end
    if r.outcome=="not_dispatched" or r.outcome=="failed" then
        task.floorError=type(p.error)=="string" and p.error or type(p.grpc_message)=="string" and p.grpc_message or nil
        finish(task,"floor_"..op.capability.."_refused");return
    end
    if op.capability=="self_relog" then finish(task,"relog_requested");return end
    if op.capability=="walkable_points" then
        local pts=r.outcome=="confirmed" and type(p.result)=="table" and p.result.points
        local from=op.from;local cands={}
        for _,q in ipairs(type(pts)=="table" and pts or {}) do
            if type(q)=="table" and number(q.x) and number(q.y) and number(q.z) and
               math.sqrt((q.x-from.x)^2+(q.y-from.y)^2)>=1.5 and math.abs(q.z-from.z)<=3 then cands[#cands+1]={x=q.x,y=q.y,z=q.z} end
        end
        if #cands==0 then finish(task,"no_walkable_point");return end
        -- Chosen with the next observation (walkable_pick): the read has no
        -- creature clearances (Grommash, review of 954).
        task.walkPoints,task.walkFrom,task.floorStage=cands,{x=from.x,y=from.y,z=from.z},"walkpick"
        return
    end
    if op.capability=="ground_layers" then
        local cols=r.outcome=="confirmed" and type(p.result)=="table" and p.result.columns
        if type(cols)~="table" or #cols~=op.points then finish(task,"floor_survey_unreadable");return end
        local from=op.from;local best,bestd
        for i,col in ipairs(cols) do
            local ok=type(col)=="table" and (col.error==nil or col.error=="") and type(col.heights)=="table" and type(col.point)=="table"
            for _,h in ipairs(ok and col.heights or {}) do
                -- Unsticking stale moving flags needs one real step, even
                -- from floor: the column under the body is passed over.
                local skip=i==1 and task.unstick and (task.floorSteps or 0)==0
                if number(h) and math.abs(h-from.z)<=1 and not skip then
                    if i==1 then finish(task,"on_floor");return end
                    local d=math.sqrt((col.point.x-from.x)^2+(col.point.y-from.y)^2)
                    if not bestd or d<bestd then best,bestd={x=col.point.x,y=col.point.y,z=h},d end
                end
            end
        end
        if not best then finish(task,"no_floor_nearby");return end
        task.floorTarget=best;task.floorStage="step"
    elseif task.singleStep and (r.outcome~="settled_unverified" or p.phase~="body_input_written" or
           p.sequence_id~=tostring(op.sequence) or p.visit_id~=task.visitId or p.self_guid~=task.selfGuid or
           p.transport_outcome_unknown or p.correlation_ambiguous or p.motion_unconfirmed) then
        task.floorUnknown=true
    elseif p.transport_written==true and not p.grpc_status then
        task.floorStage="observe";task.floorStepFrom=op
    else finish(task,"floor_step_not_written") end
end

-- heal_reach: two reads, then the validated points (nearest first as given).
M.tuning.heal_reach_floor_yards=3
local function heal_reach_event(task,event)
    local op=task and task.healPending;local r=event.receipt
    if not op or not r then return end
    local p=r.payload or {}
    if p.policy_request_id~=op.id or p.capability~=op.capability then return end
    task.healPending=nil
    if r.outcome~="confirmed" then finish(task,"heal_reach_"..op.capability.."_"..tostring(r.outcome));return end
    local res=type(p.result)=="table" and p.result or {}
    if op.capability=="ground_layers" then
        local cols=res.columns
        if type(cols)~="table" or #cols~=#task.points then finish(task,"heal_reach_floor_unreadable");return end
        local kept,band={},M.tuning.heal_reach_floor_yards
        for i,col in ipairs(cols) do
            local best
            local ok=type(col)=="table" and (col.error==nil or col.error=="") and type(col.heights)=="table"
            for _,h in ipairs(ok and col.heights or {}) do
                if number(h) and math.abs(h-task.patient.z)<=band and (not best or math.abs(h-task.patient.z)<math.abs(best-task.patient.z)) then best=h end
            end
            if best then local q=task.points[i];kept[#kept+1]={x=q.x,y=q.y,z=best} end
        end
        if #kept==0 then task.valid={};finish(task,"no_floor_point");return end
        task.points=kept;task.healStage="sight"
    else
        local rows=res.results
        if type(rows)~="table" or #rows~=#task.points then finish(task,"heal_reach_sight_unreadable");return end
        local kept={}
        for i,row in ipairs(rows) do if type(row)=="table" and row.clear==true then kept[#kept+1]=task.points[i] end end
        task.valid=kept
        finish(task,#kept>0 and "validated" or "no_sight_point")
    end
end
-- A task's state for a caller that started it: "running", or its end reason
-- and final status.
function M.outcome(tid)
    if state.current and state.current.id==tid or state.next and state.next.id==tid then return "running" end
    local last=state.last
    if type(last)=="table" and last.id==tid then return last.reason or last.phase,last end
    local r=state.retired[tid]
    if type(r)=="table" then return r.reason end
    return r
end

-- Explicit owned-key use shares the existing task slot and action ledger.
local function key_event(task,event)
    local op=task and task.keyPending;local r=event.receipt
    if not op or not r then return end
    local p=r.payload or {}
    if p.policy_request_id~=op.id or p.capability~=op.capability then return end
    task.keyReceipt=r
    if op.capability=="use_item_on_object" and type(p.result)=="table" then task.keyUse=p.result end
    if r.outcome=="unknown" or p.reconciliationRequired==true then task.keyUnknown=true;return end
    task.keyPending=nil
    if r.outcome=="not_dispatched" or r.outcome=="failed" then
        if op.capability=="release_interaction" then
            if r.outcome=="not_dispatched" then task.keyReleaseRefused=true;task.keyReleaseAfter=event.sequence or (state.observed or {}).sequence
            else task.keyUnknown=true end
        else finish(task,"key_operation_not_dispatched") end
        return
    end
    local result=p.result or {}
    if op.capability=="acquire_idle_interaction" then
        if r.outcome=="confirmed" and type(result.token)=="string" and result.token~="" and
           (result.state or {}).interactionOwner=="exploration" then task.token=result.token;task.keyStage="use"
        else task.keyUnknown=true end
    elseif op.capability=="release_interaction" then
        if p.phase=="interaction_released" and p.self_guid==task.selfGuid and p.visit_id==task.visitId then task.token=nil
        else task.keyUnknown=true end
    elseif op.capability=="use_item_on_object" then
        task.keyUse=result
        if result.transportWritten==true and result.writeUnconfirmed~=true then task.keyStage="receipt"
        else task.keyUnknown=true end
    elseif op.capability=="item_on_object_receipt" then
        task.keyUse=result
        if result.writeUnconfirmed==true then task.keyUnknown=true
        elseif result.serverFailureCode~=nil then finish(task,"key_realm_refused")
        else task.keyStage="observe_effect" end
    elseif op.capability=="owned_item_observation" then
        local w,k=result.world or {},result.keyring or {}
        if k.selfGuid~=task.selfGuid or k.visitRevision~=task.visitId or w.visitRevision~=task.visitId then finish(task,"key_observation_changed");return end
        local object
        for _,g in ipairs(w.requestedGameObjects or {}) do if g.guid==task.objectGuid then object=g end end
        if not object or object.entry~=task.objectEntry or object.present~=true or object.typeKnown~=true or object.gameObjectType~=0 or
           object.mapKnown~=true or object.mapId~=task.mapId or object.stateKnown~=true or object.flagsKnown~=true then finish(task,"key_door_unavailable");return end
        if task.keyStage=="observe_effect" then
            if object.state==0 and tonumber(k.worldPacketCount or "0")>tonumber(task.keyObservedPackets or "0") then
                task.keyEffect={kind="door_open_observed",objectGuid=object.guid,worldPacketCount=k.worldPacketCount}
                finish(task,"door_open_observed")
            else task.keyStage="receipt" end
            return
        end
        if object.state==0 then finish(task,"door_already_open");return end
        if object.state~=1 or k.known~=true or not guid(k.inventoryRevision) then finish(task,"key_inventory_unavailable");return end
        local source
        for _,i in ipairs(k.slots or {}) do
            if i.itemGuid==task.keyGuid and i.entry==task.keyEntry and i.metadataKnown==true and i.bag==255 and
               number(i.slot) and i.slot>=0 and i.slot<32 and number(i.stackCount) and i.stackCount>0 then source=i end
        end
        if not source or not guid(object.positionRevision) then finish(task,"selected_key_unavailable");return end
        task.keySource={bag=source.bag,slot=source.slot,itemGuid=source.itemGuid,entry=source.entry,count=source.stackCount}
        task.keyInventoryRevision=k.inventoryRevision;task.keyObjectRevision=object.positionRevision
        task.keyObservedPackets=k.worldPacketCount;task.keyStage="lease"
    end
end

local function clear_ranged_route(task)
    task.route,task.routeStatus,task.routeArrivalReady=nil,nil,nil
    if task.routeRead then task.routeRead.superseded=true end
end
-- A refused outbound walk never strands the body away from its anchor: it
-- walks back the way it came and ends there with the refusal as its reason.
local function turn_back(task,from,reason)
    if task.outbound and not near(from,task.returnAnchor,task.arrivalYards) then
        task.outbound,task.handoffToShot,task.routeRefused=nil,nil,reason;clear_ranged_route(task)
    else finish(task,reason) end
end
local function ranged_read_event(task,event)
    if event.kind=="encounter_observation" and type(event.value)=="table" then
        local o=event.value;local p=(o.players or {})[o.selfGuid]
        -- The outer scheduler may suppress a replaced body's decide call.
        -- Latch a known replacement in event order before any unknown gap.
        if id(o.sessionId) and o.sessionId~=task.sessionId or guid(o.selfGuid) and o.selfGuid~=task.selfGuid then
            finish(task,"body_changed")
        elseif guid(o.visitId) and o.visitId~=task.visitId or number(o.mapId) and o.mapId~=task.mapId then
            finish(task,"visit_changed")
        end
        if o.sessionId~=task.sessionId or o.selfGuid~=task.selfGuid or o.visitId~=task.visitId or o.mapId~=task.mapId or
           not alive(p) or not position(p,o.mapId) or p.positionInferred==true or p.movementKnown~=true or
           (o.navigation or {}).motionUnconfirmed==true then clear_ranged_route(task) end
    end
    local so,sr=task.sightRead,event.receipt
    if so and sr and (sr.payload or {}).policy_request_id==so.id and (sr.payload or {}).capability=="line_of_sight" then
        if sr.outcome=="confirmed" or sr.outcome=="failed" or sr.outcome=="not_dispatched" or sr.outcome=="unknown" or sr.outcome=="settled_unverified" then
            task.sightRead=nil
            local res=sr.outcome=="confirmed" and type((sr.payload or {}).result)=="table" and sr.payload.result.results
            local row=type(res)=="table" and res[1]
            local clear=type(row)=="table" and row.clear
            if task.ambush then
                -- Keep positive evidence separate from the usual server fallback.
                task.ambush.sight={to=so.to,at=so.at,clear=clear~=false,
                    verified=clear==true and (row.error==nil or row.error=="") and not sr.payload.reconciliationRequired or nil}
            end
        end
        return
    end
    local op,r=task.routeRead,event.receipt
    if not op or not r or (r.payload or {}).policy_request_id~=op.id or (r.payload or {}).capability~=op.capability then return end
    op.receipt=r
    if r.outcome=="unknown" or r.outcome=="settled_unverified" or (r.payload or {}).reconciliationRequired then
        op.uncertain=true;task.route,task.routeStatus=nil,nil;return
    end
    if r.outcome~="confirmed" and r.outcome~="failed" and r.outcome~="not_dispatched" then return end
    task.lastRouteRead={operation=op,receipt=r};task.routeRead=nil
    if op.superseded or task.finishing then return end
    if r.outcome~="confirmed" then
        -- A failed start-position read or a refused walk home says nothing
        -- about whether we can reach the stand.
        if task.ambush and task.outbound and op.capability=="plan_route_leg" then task.standRefused=true end
        task.routeError=(r.payload or {}).error;finish(task,"route_read_refused");return
    end
    local result=(r.payload or {}).result
    if op.capability=="instance_entry_status" then
        local p=type(result)=="table" and result.position
        if type(result)~="table" or result.sessionId~=task.sessionId or result.selfGuid~=task.selfGuid or
           type(p)~="table" or p.known~=true or p.mapKnown~=true or p.mapId~=task.mapId or
           not guid(p.revision) or not number(p.x or 0) or not number(p.y or 0) or not number(p.z or 0) or
           result.motionUnconfirmed==true or result.moving==true or result.traveling==true then
            finish(task,"route_status_unavailable");return
        end
        task.routeStatus={position={x=p.x or 0,y=p.y or 0,z=p.z or 0,revision=p.revision},
            rawRevision=op.rawRevision,sequence=op.sequence}
    else
        local leg,reason
        if instance_entry and instance_entry.route_leg then leg,reason=instance_entry.route_leg(task,op,result,true) end
        if not leg or leg.serverPositionRevision~=op.rawRevision or not near(leg.start,op.from,.05) then
            task.routeError=reason;finish(task,reason or "route_reply_unbound");return
        end
        local previous=op.from
        for _,point in ipairs(leg.plannedPoints) do
            if not near(point,task.returnAnchor,task_lane(task)) or math.abs(point.z-task.returnAnchor.z)>task_floor(task) then
                turn_back(task,op.from,"route_leaves_local_pull_lane");return
            end
            if task.outbound and task.avoid and avoid_hit(previous,point,task.avoid) then
                turn_back(task,op.from,"route_enters_avoid_zone");return
            end
            previous=point
        end
        task.route={leg=leg,index=1,clientRevision=leg.start.revision,rawRevision=leg.serverPositionRevision,
            expected={x=leg.start.x,y=leg.start.y,z=leg.start.z},sequence=op.sequence,goal=op.goal}
    end
end

-- Party pull signals. The leader's Lua announces a pull with a WBPARTY1
-- addon message; each follower turns it into its own ordinary wait_for_pull
-- (or a cancel) through the same command path. A signal never replaces a task
-- the owner gave directly, and an old message is never acted on.
M.signal_tuning={max_age_ms=10000,response_yards=30,hold_ms=90000}
local function signal_task(t)
    local i=t and t.id
    return type(i)=="string" and #i>4 and byte_at(i,1)==115 and byte_at(i,2)==105 and byte_at(i,3)==103 and byte_at(i,4)==58 -- "sig:"
end
-- A healer whose corpse approach is refused on every rung publishes
-- "rezblock|<patient>|<blocker guid or route>" (support.lua). Any party
-- member may send it, not only the leader. The latest per patient is kept
-- until the patient is observed alive or the message ages out; the leader's
-- plan pulls the named blocker first (plan_step, gather stage).
local function rez_signal(o)
    local party=o.party or {};local group=party.group or {}
    if type(party.messages)~="table" then return end
    local member={}
    for _,m in ipairs(group.members or {}) do if guid(m.guid) then member[m.guid]=true end end
    local seen=state.rezSeen or {};state.rezSeen=seen
    local blocks=state.rezBlocks or {};state.rezBlocks=blocks
    for _,m in ipairs(party.messages) do
        local sequence=tonumber(m.sequence)
        local f=m.fields
        if sequence and guid(m.senderGuid) and m.senderGuid~=o.selfGuid and member[m.senderGuid] and
           type(f)=="table" and f[1]=="rezblock" and #f==3 and guid(f[2]) and (guid(f[3]) or f[3]=="route") then
            if sequence<(seen[m.senderGuid] or 0) then seen[m.senderGuid]=0 end -- module epoch restarted
            if sequence>(seen[m.senderGuid] or 0) then
                seen[m.senderGuid]=sequence
                if (tonumber(m.ageMs) or 0)<=M.signal_tuning.max_age_ms then
                    blocks[f[2]]={patient=f[2],blocker=f[3]~="route" and f[3] or nil,from=m.senderGuid,sequence=sequence}
                end
            end
        end
    end
    for patient in pairs(blocks) do
        local q=(o.players or {})[patient]
        if q and q.present==true and q.aliveKnown==true and q.alive==true then blocks[patient]=nil end
    end
end
-- Grommash, review of 958: a leader's control order (cc/ccp, maintain=true)
-- must not outlive its pull. One order at a time: any later order or signal
-- with another id withdraws it, and it ends by itself after hold_ms (a
-- leader who relogs or drops mid-pull never sends the done/abort).
local function drop_signal_control(o,why)
    local sid=state.signalControl
    if not sid then return end
    if encounter_commands then
        encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
            value={task="control",id=sid,cancel=true}},o)
    end
    state.signalControl=nil;state.signalControlAt=nil
    state.signalControlDropped={id=sid,reason=why}
end
local function party_signal(o,clock)
    local party=o.party or {};local group=party.group or {};local leader=group.leaderGuid
    local now=tonumber(state.clockMs)
    if state.signalControl and now and tonumber(state.signalControlAt) and
       now-state.signalControlAt>=(M.signal_tuning.hold_ms or 90000) then drop_signal_control(o,"deadline") end
    if not guid(leader) or leader==o.selfGuid or type(party.messages)~="table" then return end
    local seen=state.signals or {};state.signals=seen
    -- Sequences are local to the module epoch. If every received sequence is
    -- below the cursor, the module restarted: start counting again. The age
    -- limit still keeps an old message from being acted on.
    local newest=0
    for _,m in ipairs(party.messages) do newest=math.max(newest,tonumber(m.sequence) or 0) end
    if newest>0 and newest<(seen[leader] or 0) then seen[leader]=0 end
    local pick
    for _,m in ipairs(party.messages) do
        local sequence=tonumber(m.sequence)
        if m.senderGuid==leader and sequence and sequence>(seen[leader] or 0) then
            seen[leader]=sequence
            if (tonumber(m.ageMs) or 0)<=M.signal_tuning.max_age_ms then pick=m end
        end
    end
    if not pick or type(pick.fields)~="table" then return end
    local f=pick.fields
    if not key_task_id(f[2] or "") or #f[2]>40 then return end
    local sid="sig:"..f[2]
    if state.signalControl and state.signalControl~=sid and
       (f[1]=="cc" or f[1]=="ccp" or f[1]=="pull" or f[1]=="done" or f[1]=="abort") then
        drop_signal_control(o,"superseded")
    end
    local busy=state.current and not signal_task(state.current) or state.next and not signal_task(state.next)
    if f[1]=="pull" and #f>=3 and guid(f[3]) then
        if busy then state.signalIgnored={id=sid,reason="owner_task_active"};return end
        local yards=tonumber(f[4] or "") or M.signal_tuning.response_yards
        if yards<=0 or yards>40 then yards=M.signal_tuning.response_yards end
        -- Grommash, review of 931: a leader who relogs, crashes or drops
        -- mid-pull may never send the done/abort. A signal hold (not an
        -- owner's own wait_for_pull) ends by hold_ms: a pull and its walk home.
        local d=tonumber(state.clockMs)
        return {task="wait_for_pull",id=sid,ownerGuid=leader,responseYards=yards,
            deadlineMonotonicMs=d and d+(M.signal_tuning.hold_ms or 90000) or nil}
    elseif f[1]=="cc" and #f>=4 and guid(f[3]) and key_task_id(f[4]) and #f[4]<=24 then
        -- The leader orders a crowd control before a boss pull. Whoever's
        -- class has that technique takes it as an ordinary explicit control
        -- request. The class registry knows every class's techniques, so
        -- check this body's own class; nobody else walks at the add.
        local own=encounter_classes and encounter_classes.for_player((o.players or {})[o.selfGuid])
        if encounter_commands and own and type(own.controls)=="table" and own.controls[f[4]] then
            encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
                value={task="control",id=sid,technique=f[4],targetGuid=f[3],maintain=true}},o)
            state.signalControl=sid;state.signalControlAt=tonumber(state.clockMs)
        end
    elseif f[1]=="regroup_home" or f[1]=="regroup_healer" then
        if state.current or state.next or state.plan or state.clearResume or not state.observed.anchor or
           not encounter_death_recovery or not encounter_death_recovery.home_invitation then return end
        local h=encounter_death_recovery.home_invitation(o,pick,(clock or {}).monotonicMs)
        if h then
            local t=instance_entry.request({id=sid,task="go_to",mapId=o.mapId,
                x=tonumber(f[6]),y=tonumber(f[7]),z=tonumber(f[8]),arrivalDistance=3},state.observed)
            if t and not state.retired[sid] then
                t.regroupLeg=h
                state.next=t
            end
        end
    elseif f[1]=="regroup_check" and #f==4 then
        if not busy and not state.plan and not state.clearResume and encounter_death_recovery and encounter_death_recovery.regroup_question then
            encounter_death_recovery.regroup_question(o,pick,(clock or {}).monotonicMs)
        end
    elseif (f[1]=="release" and #f==5 or f[1]=="regroup_release" and #f==7) and f[3]==o.selfGuid and group.known==true and group.inGroup==true then
        if encounter_death_recovery and encounter_death_recovery.fallen_order then
            encounter_death_recovery.fallen_order(o,leader,pick,(clock or {}).monotonicMs,M.signal_tuning.max_age_ms)
        end
    elseif f[1]=="release" and #f==3 and f[3]==o.selfGuid and group.known==true and group.inGroup==true then
        -- The leader orders this dead body's release (see release_due). The
        -- death policy honours a release instruction from the party leader.
        if encounter_death_recovery and encounter_death_recovery.on_event then
            encounter_death_recovery.on_event({kind="release_spirit_request",value={requestedBy=leader}})
        end
    elseif f[1]=="ccp" and #f>=5 then
        -- A pack's crowd control, one message for the whole pack (a second
        -- message in the same poll would be lost): target|technique|member
        -- triplets. This body takes the triplet that names it, if its class
        -- has that technique.
        local own=encounter_classes and encounter_classes.for_player((o.players or {})[o.selfGuid])
        local i=3
        while encounter_commands and own and type(own.controls)=="table" and i+2<=#f do
            local g,tech,who=f[i],f[i+1],f[i+2]
            if who==o.selfGuid and guid(g) and key_task_id(tech) and #tech<=24 and own.controls[tech] then
                encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
                    value={task="control",id=sid,technique=tech,targetGuid=g,maintain=true}},o)
                state.signalControl=sid;state.signalControlAt=tonumber(state.clockMs)
                break
            end
            i=i+3
        end
    elseif f[1]=="goto" and #f>=7 and f[3]==o.selfGuid and number(tonumber(f[4] or "")) and number(tonumber(f[5] or "")) and number(tonumber(f[6] or "")) then
        -- Khadgar, DMW 16 Dec 14:18: a follower whose following stalled
        -- (ready with a goal, no movement) stayed behind when the tank
        -- advanced. The leader names it and the anchor; it walks there with
        -- an ordinary go_to. A refused or short walk is answered once by a
        -- party-safe self relog (see goto_outcome).
        if busy then state.signalIgnored={id=sid,reason="owner_task_active"};return end
        -- Grommash, review of 941: the anchor is on the leader's map; a
        -- member elsewhere would walk to those coordinates on its own map.
        if tonumber(f[7])~=o.mapId then state.signalIgnored={id=sid,reason="map_mismatch"};return end
        state.signalGoto={id=sid,at=tonumber(state.clockMs)}
        return {task="go_to",id=sid,mapId=o.mapId,x=tonumber(f[4]),y=tonumber(f[5]),z=tonumber(f[6]),arrivalDistance=3}
    elseif f[1]=="done" or f[1]=="abort" then
        if state.signalControl==sid then drop_signal_control(o,f[1]) end
        return {task="cancel_task",id=sid}
    end
end

-- Observed patrols. A living hostile creature observed out of combat at
-- positions at least patrol_move_yards apart (or with an observed moving
-- trajectory) is a patrol. The positions it was actually observed at, kept
-- patrol_sample_yards apart (at most patrol_samples per creature and
-- patrol_creatures creatures, oldest dropped first), are its observed path.
-- While it lives, that path plus its aggro range and patrol_margin_yards is a
-- danger zone in the shared spatial plan: a plan never rests, anchors or
-- advances inside it. Nothing here predicts positions it was not seen at.
-- Combat chase and the evade walk home are not patrol evidence: after combat a
-- creature is sampled again only once it is observed standing still.
local function patrol_in_combat(o,g,npc)
    if npc.engaged==true or (o.engagement or {})[g] then return true end
    local a=npc.attackObservation
    if type(a)=="table" and (a.victimKnown==true and guid(a.victimGuid) or a.targetKnown==true and guid(a.targetGuid)) then return true end
    local f=npc.unitFlags
    return npc.unitFlagsKnown==true and number(f) and math.floor(f/524288)%2==1
end
local function patrol_book(o)
    local b=state.patrols
    if type(b)~="table" or b.visitId~=o.visitId or b.mapId~=o.mapId or b.selfGuid~=o.selfGuid or
       type(b.creatures)~="table" or type(b.seen)~="table" then
        b={visitId=o.visitId,mapId=o.mapId,selfGuid=o.selfGuid,creatures={},seen={}};state.patrols=b
    end
    return b
end
local function patrol_sample(row,p,T)
    local spacing=T.patrol_sample_yards or 4
    for _,s in ipairs(row.samples) do if near(s,p,spacing) then return end end
    local cap=T.patrol_samples or 48
    if #row.samples>=cap then
        local kept={}
        for i=#row.samples-cap+2,#row.samples do kept[#kept+1]=row.samples[i] end
        row.samples=kept
    end
    row.samples[#row.samples+1]={x=p.x,y=p.y,z=p.z}
    -- Counts every sample ever added (the list itself is capped), so caches
    -- keyed on it change whenever the samples do.
    row.serial=(number(row.serial) and row.serial or 0)+1
end
local function patrol_observe(o)
    if not guid(o.visitId) or not number(o.mapId) or type(o.targets)~="table" then return end
    local T=M.plan_tuning or {}
    local b=patrol_book(o);local seen,count={},0
    for _ in pairs(b.creatures) do count=count+1 end
    for g,npc in pairs(o.targets) do
        local row=b.creatures[g]
        if row~=nil and (type(row)~="table" or type(row.samples)~="table") then row=nil;b.creatures[g]=nil end
        if type(npc)~="table" then
        elseif npc.present==true and npc.aliveKnown==true and npc.alive==false then
            -- Observed dead: its zone is released.
            if row then b.creatures[g]=nil;count=count-1 end
        elseif npc.player==true then
            -- An enemy player (encounter-players admits them with player=true)
            -- is fought, not walked around: it has no patrol route or aggro
            -- radius. Live WSG 16 Dec: every body stepped away from every
            -- moving enemy, so 27 minutes passed with no attack at all.
            if row then b.creatures[g]=nil;count=count-1 end
        elseif alive(npc) and npc.factionTemplateHostileToSelf==true and npc.positionInferred~=true and
               npc.positionEstimated~=true and position(npc,o.mapId) then
            local p=position(npc,o.mapId);local old=b.seen[g]
            if patrol_in_combat(o,g,npc) then
                seen[g]={x=p.x,y=p.y,z=p.z,settle=true}
            elseif old and old.settle then
                -- Still walking home after combat, or now standing still.
                seen[g]={x=p.x,y=p.y,z=p.z,settle=not near(old,p,.1) or nil}
            else
                local ref=old or {x=p.x,y=p.y,z=p.z}
                local t=npc.trajectory
                local moving=not near(ref,p,T.patrol_move_yards or 2) or type(t)=="table" and t.known==true and t.stopped==false
                if moving and not row and count<(T.patrol_creatures or 16) then
                    row={samples={}};b.creatures[g]=row;count=count+1
                    patrol_sample(row,ref,T)
                end
                if row then
                    row.entry=uint32(npc.entry) and npc.entry or uint32(npc.templateEntry) and npc.templateEntry or row.entry
                    if npc.levelKnown==true and number(npc.level) then row.level=npc.level end
                    patrol_sample(row,p,T)
                    -- Heading of travel, from the last point 2 yd back: the
                    -- intercept tells a companion from a passing patrol by it
                    -- (Grommash, re-review of 951).
                    local hp=row.hp
                    if type(hp)~="table" or not number(hp.x) or not number(hp.y) then row.hp={x=p.x,y=p.y}
                    else
                        local dx,dy=p.x-hp.x,p.y-hp.y;local d=math.sqrt(dx*dx+dy*dy)
                        if d>=(T.patrol_move_yards or 2) then row.heading={x=dx/d,y=dy/d};row.hp={x=p.x,y=p.y} end
                    end
                    -- DMW 15 Dec 20:55: the server's own move packet names the
                    -- waypoints the patroller is walking: its route ahead. A patrol seen
                    -- only on the far side of its loop otherwise looks like
                    -- it never comes near (Ironbark 2408: 1 of 14 samples
                    -- within 40 yd, so no ambush and a failed standing pull).
                    if type(t)=="table" and t.known==true and t.cyclic~=true and t.linearPathKnown==true and type(t.linearPath)=="table" then
                        -- Distinct move packets seen: one random-move spline
                        -- must not qualify a wanderer (patrol_ambush).
                        local last=t.linearPath[#t.linearPath]
                        local key=type(last)=="table" and number(last.x) and number(last.y) and
                            (math.floor(last.x*10)..":"..math.floor(last.y*10)..":"..tostring(t.durationMs)) or nil
                        if key then
                            if type(row.route)~="table" then row.route={samples={}} end
                            if row.route.lastKey~=key then row.route.lastKey=key;row.route.packets=(tonumber(row.route.packets) or 0)+1 end
                        end
                        for _,q in ipairs(t.linearPath) do
                            -- On the creature's own floor only.
                            -- Kept apart from its walked samples: they plan
                            -- its ambush, not its danger zone.
                            if type(q)=="table" and number(q.x) and number(q.y) and number(q.z) and
                               math.abs(q.z-p.z)<=(T.advance_floor_yards or 6) then
                                if type(row.route)~="table" then row.route={samples={}} end
                                patrol_sample(row.route,{x=q.x,y=q.y,z=q.z},{patrol_sample_yards=T.patrol_sample_yards,patrol_samples=T.patrol_route_samples or 160})
                            end
                        end
                    end
                end
                seen[g]={x=ref.x,y=ref.y,z=ref.z}
            end
        end
    end
    b.seen=seen
end
-- The observed patrol whose danger zone covers q, if any: guid, row, sample.
-- A recorded patroller walks a route. DMW 15 Dec 21:45: 12 of 16 recorded
-- "patrols" near the library were random-movement wanderers whose observed
-- positions spanned only 15-19 yd; their danger zones and avoid rules held a
-- real patrol's ambush for minutes. A row is a patrol only once its walked
-- samples span patrol_min_span_yards; a wanderer keeps its ordinary aggro
-- range as a standing creature.
-- A row observed moving: enough for safety zones (patrol_hit, patrol_due_at).
-- A slow real patrol early in observation is still a danger (Grommash's
-- review of 869): its observed points and route ahead stay zones.
local function patrol_moving(row)
    return type(row)=="table" and type(row.samples)=="table" and #row.samples>=(M.plan_tuning.patrol_min_samples or 3)
end
-- A recorded patroller (classification: ambush target, avoid list, summary,
-- boss handling). Cached per row until its samples or route change.
local function is_patrol(row)
    local T=M.plan_tuning
    if not patrol_moving(row) then return false end
    local r=type(row.route)=="table" and row.route
    local key=(row.serial or #row.samples)..":"..(r and (r.serial or (type(r.samples)=="table" and #r.samples)) or 0)..
        ":"..tostring(r and r.packets or 0)..":"..tostring(T.patrol_min_span_yards)..":"..tostring(T.patrol_route_min_packets)
    if row.isPatrolKey==key then return row.isPatrol==true end
    row.isPatrolKey=key;row.isPatrol=false
    local need=T.patrol_min_span_yards or 35
    -- Walked samples, plus the server's route ahead once two or more distinct
    -- move packets named it (patrol_observe, where recorded).
    local s={}
    for _,q in ipairs(row.samples) do s[#s+1]=q end
    local r=type(row.route)=="table" and row.route
    if r and type(r.samples)=="table" and (tonumber(r.packets) or 0)>=(T.patrol_route_min_packets or 2) then
        for _,q in ipairs(r.samples) do s[#s+1]=q end
    end
    for i=1,#s do for j=i+1,#s do
        if (s[i].x-s[j].x)^2+(s[i].y-s[j].y)^2>=need*need then row.isPatrol=true;return true end
    end end
    return false
end
-- The widest distance between two of a patrol row's samples, squared.
-- O(n^2) over the samples, so cached per row until a sample is added
-- (Grommash, 880: every patrol_hit recomputed it, within the 50 ms decide).
local function patrol_span2(row)
    local key=(number(row.serial) and row.serial or 0)..":"..#row.samples
    if row.spanKey==key and number(row.span2) then return row.span2 end
    local span=0
    for i=1,#row.samples do for j=i+1,#row.samples do
        local a,c=row.samples[i],row.samples[j];local d=(a.x-c.x)^2+(a.y-c.y)^2
        if d>span then span=d end
    end end
    row.spanKey=key;row.span2=span
    return span
end
-- A short walk alone can be a wanderer. Distinct movement packets may
-- already have established a longer route before the walk reaches 20 yd.
local function patrol_wanderer(row,T)
    return patrol_span2(row)<(T.patrol_zone_min_span_yards or 20)^2 and not is_patrol(row)
end
local function patrol_point_in_range(s,q,r,floor)
    local dz=math.abs(s.z-q.z)
    return dz<=floor and dz<r and (s.x-q.x)^2+(s.y-q.y)^2<r*r-dz*dz
end
-- Recorded patrols an advance may route past after its hold expired
-- (plan.patrolPassed); set only while that advance is planned.
local patrol_skip
local function patrol_aggro(row,level,T)
    local l=number(row.level) and row.level or level
    return math.min(45,math.max(5,T.aggro_base+(l-level)))+T.aggro_margin
end
local function patrol_hit(obs,q,level,nearby,passedOnly)
    local b=state.patrols
    if not q or type(b)~="table" or b.visitId~=obs.visitId or b.mapId~=obs.mapId or type(b.creatures)~="table" then return end
    local T=M.plan_tuning
    for g,row in pairs(b.creatures) do
        local npc=(obs.targets or {})[g]
        local dead=type(npc)=="table" and npc.present==true and npc.aliveKnown==true and npc.alive==false
        -- On the landing check, test only the paths omitted in transit.
        local passed=patrol_skip and patrol_skip[g]
        local check=passedOnly and passed or not passedOnly and not passed
        if check and (not nearby or nearby[row]) and not dead and patrol_moving(row) then
            local aggro=patrol_aggro(row,level,T)
            local floor=T.patrol_floor_yards or 10
            local cp=type(npc)=="table" and alive(npc) and position(npc,obs.mapId)
            local wanderer=cp and patrol_wanderer(row,T)
            local r=aggro+(wanderer and 0 or T.patrol_margin_yards)
            if cp and patrol_point_in_range(cp,q,r,floor) then return g,row,cp end
            -- A distant end of a loop cannot block the whole advance. Without
            -- a current position keep the full observed path on this floor.
            if not wanderer then
                local h=T.patrol_horizon_yards or 45
                for _,s in ipairs(row.samples) do
                    if patrol_point_in_range(s,q,r,floor) and
                       (not cp or (s.x-cp.x)^2+(s.y-cp.y)^2+(s.z-cp.z)^2<=h*h) then return g,row,s end
                end
            end
        end
    end
end
-- A patrol can cross the advance before any of its walked samples reach
-- the lane. Build the remaining ground segments once per route. A received
-- turn takes precedence over continuing the old heading through that turn.
local function patrol_legs(obs,level)
    local book=state.patrols
    if type(book)~="table" or book.visitId~=obs.visitId or book.mapId~=obs.mapId or type(book.creatures)~="table" then return end
    local T=M.plan_tuning
    local legs={}
    local function add(g,r,a,b,from)
        local dx,dy,dz=b.x-a.x,b.y-a.y,b.z-a.z
        local dd=dx*dx+dy*dy+dz*dz
        if dd>0 then legs[#legs+1]={g=g,r2=r*r,a=a,dx=dx,dy=dy,dz=dz,dd=dd,from=from or 0} end
    end
    for g,row in pairs(book.creatures) do
        local npc=(obs.targets or {})[g]
        local at=alive(npc) and position(npc,obs.mapId)
        if at and not (patrol_skip and patrol_skip[g]) and not patrol_in_combat(obs,g,npc) and is_patrol(row) then
            local r=patrol_aggro(row,level,T)+T.patrol_margin_yards
            local t,h=npc.trajectory,row.heading
            local d=T.patrol_leg_yards or 60
            local heading=type(h)=="table" and number(h.x) and number(h.y)
            if type(t)~="table" or t.known~=true then
                if heading then
                    add(g,r,at,{x=at.x+h.x*d,y=at.y+h.y*d,z=at.z})
                end
            elseif t.linearPathKnown==true and type(t.linearPath)=="table" and t.stopped~=true and
                   t.cyclic~=true and t.transportRelative~=true and number(t.durationMs) and t.durationMs>0 then
                local age=tonumber(t.ageMs or 0)
                if age and age>=0 and age<t.durationMs then
                    -- The received path includes its start. Discard elapsed
                    -- distance along the polyline, never draw a chord back.
                    local pts,total={},0
                    for i,w in ipairs(t.linearPath) do
                        if type(w)~="table" or not number(w.x or 0) or not number(w.y or 0) or not number(w.z or 0) then break end
                        local p={x=w.x or 0,y=w.y or 0,z=w.z or 0}
                        if i>1 then
                            local a=pts[i-1]
                            p.length=math.sqrt((p.x-a.x)^2+(p.y-a.y)^2+(p.z-a.z)^2)
                            total=total+p.length
                        end
                        pts[i]=p
                    end
                    local elapsed=total*age/t.durationMs
                    -- A long straight patrol arrives in separate short
                    -- moves. The packet ending short of our lane is not a
                    -- stop. Keep only the unused part of the heading horizon
                    -- and only while the path agrees with that heading.
                    local extra=d-(total-elapsed)
                    local straight=heading and extra>0 and total>0
                    for i=2,#pts do
                        if straight then
                            local dx,dy=pts[i].x-pts[i-1].x,pts[i].y-pts[i-1].y
                            if dx*h.x+dy*h.y<0.9*pts[i].length then straight=false end
                        end
                        local len=pts[i].length
                        if len>elapsed then add(g,r,pts[i-1],pts[i],elapsed/len) end
                        elapsed=math.max(0,elapsed-len)
                    end
                    if straight then
                        local last=pts[#pts]
                        add(g,r,last,{x=last.x+h.x*extra,y=last.y+h.y*extra,z=last.z})
                    end
                end
            end
        end
    end
    return legs
end
local function patrol_leg_hit(legs,q)
    local floor=M.plan_tuning.patrol_floor_yards or 10
    for _,s in ipairs(legs or {}) do
        local x,y,z=q.x-s.a.x,q.y-s.a.y,q.z-s.a.z
        -- Clip a sloping segment to the route's floor before measuring its
        -- closest approach. An upper balcony alone cannot block the lane.
        local lo,hi=s.from,1
        if s.dz~=0 then
            local a,b=(z-floor)/s.dz,(z+floor)/s.dz
            lo=math.max(lo,math.min(a,b));hi=math.min(hi,math.max(a,b))
        end
        if lo<=hi and (s.dz~=0 or math.abs(z)<=floor) then
            local t=math.max(lo,math.min(hi,(x*s.dx+y*s.dy+z*s.dz)/s.dd))
            if (x-t*s.dx)^2+(y-t*s.dy)^2+(z-t*s.dz)^2<s.r2 then return s.g end
        end
    end
end
-- For the session's proximity guard: the patrol whose path reaches q.
function M.patrol_path_at(obs,q,level) return patrol_hit(obs,q,level) end
-- Patrol zones for status: creature, entry and observed sample count.
local function patrol_summary(obs)
    local b=state.patrols;local out={}
    if type(b)~="table" or b.visitId~=obs.visitId or b.mapId~=obs.mapId or type(b.creatures)~="table" then return end
    for g,row in pairs(b.creatures) do
        local n=type(row)=="table" and type(row.samples)=="table" and #row.samples or 0
        if is_patrol(row) then out[#out+1]={guid=g,entry=row.entry,samples=n} end
    end
    if #out>0 then return out end
end

-- Explore memory is keyed to the map, not the visit: a relog starts a new
-- visitId inside the same instance (DMW 16 Dec 05:48). It is cleared when the
-- body is observed on another map. The first position witnessed on the map
-- after being elsewhere is the arrival point: the entrance's area trigger is
-- behind it, and exploring must not walk the party back out (Grommash's
-- review of 915).
-- Boss-script facts: the last boss of each dungeon wing. Wings can share a
-- map (Dire Maul's three are all map 429, joined through the library), so the
-- arrival point alone does not keep explore in one wing (DMW 16 Dec 05:37-
-- 07:00: after the Prince the clear explored into Gordok Commons). Once a
-- final boss is seen dead on this map, the clear is complete: no explore.
M.final_bosses={[429]={[11486]="Prince Tortheldrin",[11492]="Alzzin the Wildshaper",[11501]="King Gordok"}}
function explore_observe(o)
    if not number(o.mapId) then return end
    local m=state.explored
    if type(m)~="table" or m.mapId~=o.mapId then
        local cameFrom=type(m)=="table" and m.mapId or nil
        m={mapId=o.mapId,points={}}
        m.fromOtherMap=cameFrom~=nil
        state.explored=m
    end
    local finals=M.final_bosses[o.mapId]
    if finals and not m.finalBossDead then
        for _,n in pairs(o.targets or {}) do
            if type(n)=="table" and finals[n.entry] and n.aliveKnown==true and n.alive~=true then m.finalBossDead=n.entry end
        end
    end
    -- Khadgar, 17 Dec 00:41 (DMW: the Prince, seen earlier, was never
    -- reached; every later plan ended nothing_left_to_advance_toward 220 yd
    -- away): enemies actually observed alive and attackable on this visit to
    -- the map, by guid, at their last observed position. Never an invented
    -- spawn. Dropped on an observed death, or when this body stands within
    -- the search radius on the same floor and the enemy is no longer there.
    -- Leaving the map (a fresh instance) starts a new record.
    -- Enemy players are never remembered (they move; 963). At most
    -- remembered_max enemies; the one seen longest ago goes first.
    m.enemies=type(m.enemies)=="table" and m.enemies or {}
    m.enemySeq=number(m.enemySeq) and m.enemySeq or 0
    local T0=M.plan_tuning or {}
    for g,n in pairs(o.targets or {}) do
        if type(n)=="table" and n.present==true then
            if n.aliveKnown==true and n.alive~=true then m.enemies[g]=nil
            elseif alive(n) and n.player~=true and n.attackable==true and n.protected~=true and n.factionTemplateHostileToSelf==true then
                local p=position(n,o.mapId)
                if p then
                    m.enemySeq=m.enemySeq+1
                    m.enemies[g]={entry=n.entry,templateEntry=n.templateEntry,x=p.x,y=p.y,z=p.z,visitId=o.visitId,seq=m.enemySeq,
                        levelKnown=n.levelKnown==true or nil,level=n.levelKnown==true and number(n.level) and n.level or nil}
                end
            end
        end
    end
    -- Grommash, review of 971: gone means not in view while this body stands
    -- within remembered_gone_yards of the last-seen spot, whatever the
    -- coverage flag says (release 18 never reports full coverage, and a
    -- patrol that walked off or a mob that died out of view stayed forever).
    do
        local me=(o.players or {})[o.selfGuid]
        local mp=alive(me) and me.positionInferred~=true and me.positionEstimated~=true and position(me,o.mapId)
        -- Grommash, 971: gone is measured from where a remembered walk
        -- stops (its aggro range plus advance_clear_yards), plus
        -- remembered_gone_yards.
        if mp then
            local lv=me.levelKnown==true and number(me.level) and me.level or 1
            for g,e in pairs(m.enemies) do
                local l=e.levelKnown and number(e.level) and e.level or lv
                local aggro=math.min(45,math.max(5,(T0.aggro_base or 20)+(l-lv)))+(T0.aggro_margin or 3)
                local gone=aggro+(T0.advance_clear_yards or 8)+(T0.remembered_gone_yards or 5)
                -- Looking down from a balcony cannot clear the room below.
                if not alive((o.targets or {})[g]) and math.abs(e.z-mp.z)<=(T0.advance_floor_yards or 6) and
                   (e.x-mp.x)^2+(e.y-mp.y)^2+(e.z-mp.z)^2<=gone*gone then m.enemies[g]=nil end
            end
        end
    end
    -- A single observation can reveal a whole room. Evict all overflow in
    -- this observation, after dropping the dead and missing creatures.
    local limit=math.max(0,T0.remembered_max or 128)
    local count=0
    for _ in pairs(m.enemies) do count=count+1 end
    while count>limit do
        local oldest,og
        for g,e in pairs(m.enemies) do
            if not oldest or (e.seq or 0)<oldest then oldest,og=e.seq or 0,g end
        end
        m.enemies[og]=nil
        count=count-1
    end
    if m.fromOtherMap and not m.arrival then
        local me=(o.players or {})[o.selfGuid]
        local p=alive(me) and me.positionInferred~=true and position(me,o.mapId)
        -- An instance's entry point faces into it (the teleport's target
        -- orientation): the entrance trigger is behind.
        -- A zero orientation arrives omitted (as for frozenMoving above).
        local face=me and number(me.orientation) and me.orientation or 0
        if p then m.arrival={x=p.x,y=p.y,z=p.z,fx=math.cos(face),fy=math.sin(face)} end
    end
end
-- Within explore_entry_yards of the arrival point and behind its facing: the
-- entrance side, where an explore walk could leave the instance.
local function entrance_side(arrival,q)
    if type(arrival)~="table" or not number(arrival.fx) then return false end
    local dx,dy=q.x-arrival.x,q.y-arrival.y
    return dx*dx+dy*dy<(M.plan_tuning.explore_entry_yards or 30)^2 and dx*arrival.fx+dy*arrival.fy<0
end
-- Never-stop ladder for an own pose that cannot be witnessed: stale
-- "moving" flags (known-problems row 14) or an inferred pose left by a
-- settled realm self spline (row 15, DMW 16 Dec 05:36). Grommash, review of
-- 921: each failure of the same body and visit escalates, never repeating
-- one step. Rungs: a zero-distance witness_pose press, then a one-yard step
-- along the facing, then +90, +180 and
-- +270 degrees; a random walkable point inside the cleared area; a fault
-- report and a self relog, after which the restored policy resumes the
-- order. Past half the 60 s budget it goes straight to the report and relog.
-- A relog needs a safe party (relog_party_safe), at least 120 s since the
-- last one and fewer than three in the rolling window. While deferred,
-- the ladder keeps cycling the step and walkable rungs and reports why.
M.pose_ladder_tuning={budget_ms=60000,walkable_radius=8,relog_min_interval_ms=120000,max_relogs=3,relog_window_ms=1800000,relog_gap_ms=600000}
local pose_rungs={"witness","step","step","step","step","walkable","relog"}
local function relog_blocked(ob,gapMs)
    if ob.partySafe~=true then return "relog_deferred_party_unsafe" end
    local R=state.poseRelogs
    if type(R)=="table" and R.selfGuid==ob.selfGuid then
        -- The monotonic clock restarts on login. For older checkpoints,
        -- conservatively age all prior attempts from the last known relog
        -- (or the first wall time we can observe). Migrate only once.
        local n,now=0,state.clockUnixMs
        if type(R.times)~="table" and number(now) then
            local at=number(state.relogAtUnixMs) and state.relogAtUnixMs or now
            R.times={}
            for i=1,math.min(number(R.count) and R.count or 0,M.pose_ladder_tuning.max_relogs) do R.times[i]=at end
        end
        if type(R.times)=="table" and number(now) then
            for _,at in ipairs(R.times) do if number(at) and now-at<M.pose_ladder_tuning.relog_window_ms then n=n+1 end end
        else n=number(R.count) and R.count or 0 end
        if n>=M.pose_ladder_tuning.max_relogs then return "relog_limit_reached" end
        local last=type(R.times)=="table" and R.times[#R.times]
        if number(last) and number(now) and now-last<M.pose_ladder_tuning.relog_min_interval_ms then
            return "relog_deferred_interval"
        end
    end
    -- Grommash, review of 954: one relog record per body for every ladder
    -- (never_stop, the pose ladder, unrouted), on the wall clock: a relog
    -- restarts the session's monotonic clock and starts a new visit. The
    -- pose ladder keeps its own spacing (relog_min_interval_ms, review of
    -- 921); the others wait relog_gap_ms after any relog of this body.
    local at,now=state.relogAtUnixMs,state.clockUnixMs
    local gap=number(gapMs) and gapMs or M.pose_ladder_tuning.relog_min_interval_ms
    if number(at) and number(now) and now>=at and now-at<gap then return "relog_deferred_gap" end
end
local function pose_fault(ob,stuck,v,L,elapsed)
    local f=type(state.poseFault)=="table" and state.poseFault or {count=0}
    f.count=(number(f.count) and f.count or 0)+1
    f.last={orderId=v.id,sequence=ob.sequence,positionRevision=stuck.positionRevision,positionAgeMs=stuck.positionAgeMs,
        inferred=stuck.inferred,estimated=stuck.estimated,unconfirmed=stuck.unconfirmed,moving=stuck.moving,rungsTried=L.rung,elapsedMs=elapsed}
    state.poseFault=f
    return f
end
pose_escalate=function(v,resume)
    local ob=state.observed;local stuck=ob and ob.stuckPose
    -- An order that arrives while the proactive witness press is in flight
    -- replays when that press ends, whatever its outcome.
    local c=state.current
    if c and c.kind=="regain_floor" and c.floorStage=="witness" and not c.after and not state.next and key_task_id(v.id) and #v.id<=26 then
        local again={};for k,x in pairs(v) do again[k]=x end
        c.after,c.unstick=again,true
        state.inputError="waiting_for_witness_press"
        return
    end
    if not stuck or state.current or state.next or not key_task_id(v.id) or not resume and #v.id>26 then
        if v.unstuck==true then state.inputError="anchor_not_witnessed_after_unstick" end
        return
    end
    local L=state.poseLadder
    -- Khadgar, 17 Dec 02:5x: keyed on the frozen pose (session, body, visit
    -- and the pose revision), so a re-issued order continues the same
    -- ladder at its next rung, and only a new freeze starts it again.
    if type(L)~="table" or L.sessionId~=ob.sessionId or L.selfGuid~=ob.selfGuid or L.visitId~=ob.visitId or
       L.positionRevision~=stuck.positionRevision then
        L={sessionId=ob.sessionId,selfGuid=ob.selfGuid,visitId=ob.visitId,positionRevision=stuck.positionRevision,rung=0,
           startMs=state.clockMs,startSequence=ob.sequence}
        state.poseLadder=L
    end
    local now,budget=state.clockMs,M.pose_ladder_tuning.budget_ms
    local elapsed=number(now) and number(L.startMs) and now-L.startMs or nil
    local rung=L.rung+1
    if rung>#pose_rungs then rung=1 end
    if elapsed and elapsed>=budget/2 and L.rung<#pose_rungs then rung=#pose_rungs end
    local kind=pose_rungs[rung]
    if kind=="relog" then
        -- A restored clear has its own one-shot host proof. Keep the safe
        -- pose steps, never hand its order to a different relog lifecycle.
        local why=resume and "relog_deferred_clear_resume" or relog_blocked(ob)
        if why then
            -- Keep cycling the step and walkable rungs; report why.
            local f=pose_fault(ob,stuck,v,L,elapsed)
            f.last.relog=why
            if why=="relog_limit_reached" then f.relogsExhausted=true end
            L.deferred=(number(L.deferred) and L.deferred or 0)+1
            rung=(L.deferred-1)%(#pose_rungs-1)+1;kind=pose_rungs[rung]
        end
    end
    state.poseSerial=(number(state.poseSerial) and state.poseSerial or 0)+1
    local cmd={task="regain_floor",id=v.id..".u"..state.poseSerial,unstick=true}
    if kind=="witness" then
        -- A waiting clear already had the proactive witness opportunity
        -- for this revision. Never press that witness again here.
        if resume or state.witnessUnsupported then rung,kind=2,"step" else cmd.witness=true end
    end
    if kind=="step" then
        local a=stuck.face+(rung-2)*1.5707963267948966
        cmd.toward={x=stuck.x+math.cos(a),y=stuck.y+math.sin(a),z=stuck.z}
    elseif kind=="walkable" then
        local r=number(v.areaYards) and math.min(v.areaYards,M.pose_ladder_tuning.walkable_radius) or M.pose_ladder_tuning.walkable_radius
        cmd.walkable={radius=math.max(r,3)}
    else
        pose_fault(ob,stuck,v,L,elapsed)
        cmd.relog="own pose never witnessed: "..(stuck.inferred and "inferred" or stuck.unconfirmed and "motion unconfirmed" or stuck.estimated and "estimated" or "frozen moving").." revision "..tostring(stuck.positionRevision)
    end
    M.on_event({kind="command",value=cmd},resume)
    if not (state.next and state.next.id==cmd.id) then
        if v.unstuck==true then state.inputError="anchor_not_witnessed_after_unstick" end
        return
    end
    L.rung,L.orderId=rung,v.id
    -- Only resume_clear may rebuild the order after a fresh observation.
    if resume then state.next.clearPose=true;return end
    local again={};for k,x in pairs(v) do again[k]=x end;again.unstuck=true
    state.next.after=again
    if kind=="relog" then L.order=again end
    state.inputError=kind=="relog" and "relogging_unwitnessed_pose" or kind=="witness" and "witnessing_inferred_pose" or stuck.moving and "unsticking_frozen_moving" or "rewitnessing_inferred_pose"
    local u=type(state.frozenUnsticks)=="table" and state.frozenUnsticks or {count=0}
    u.count=(number(u.count) and u.count or 0)+1
    u.last={orderId=v.id,sequence=ob.sequence,positionAgeMs=stuck.positionAgeMs,moving=stuck.moving,inferred=stuck.inferred,rung=rung,kind=kind}
    state.frozenUnsticks=u
end
-- A self relog starts another host session. The first event alone can
-- attest that the old policy's own request actually completed.
local restored_clear
local function completed_clear_relog(r,e)
    if type(e)~="table" or e.requestedBy~="lua" or e.reason~="never_stop_ladder" or e.outcome~="completed" or
       e.phase~="policy_restored" or e.logoutConfirmed~=true or e.stateRestored~=true or e.previousSessionId~=r.from or
       e.policyCommandsCommitted~=true or
       not guid(e.requestActionId) or not key_task_id(e.relogId) or e.actionsRetained or e.abandonedActionsTruncated~=false or
       type(e.abandonedActions)~="table" or #e.abandonedActions~=e.abandonedActionsTotal then return end
    -- Capture can precede application of the admission receipt. In that
    -- case the old ledger must identify the exact reserved relog. Retained
    -- UNKNOWN history is never an admission or an instruction to replay.
    local reserved=false
    for _,row in ipairs(e.abandonedActions) do
        if type(row)~="table" then return end
        if row.actionId==e.requestActionId then
            if reserved or row.capability~="self_relog" or row.outcome~="reserved" then return end
            reserved=true
        elseif row.outcome~="unknown" then return end
    end
    if r.actionId then
        if reserved or e.requestActionId~=r.actionId or e.relogId~=r.relogId then return end
    elseif not reserved then return end
    local fresh="c-"..e.relogId
    if #fresh>32 or fresh==r.previous or fresh==r.goalId or state.retired[fresh] then return end
    r.command.id=fresh
    r.from,r.actionId,r.relogId=nil,nil,nil
    return r
end
local function clear_resume_event(event)
    if restored_clear then
        local r=restored_clear;restored_clear=nil
        if event.sequence=="1" and event.kind=="self_relog" then state.clearResume=completed_clear_relog(r,event.value) end
    end
    local r=state.clearResume
    if not r or type(event.value)~="table" then return end
    local v=event.value
    if event.kind=="command" then
        if v.task=="cancel_plan" or v.task=="cancel_task" then
            if v.expectedRunId and v.expectedRunId~=r.runId then return end
            if v.id==nil or v.id==r.goalId or v.id==r.previous or v.id==r.command.id or v.id==r.child or v.id==r.pose then state.clearResume=nil end
        elseif r.runId then
            -- The goal owner sends scoped cancellation on actual replacement.
            -- A rejected command must not drop its restore candidate.
            return
        elseif M.supports(v.task) or v.task=="resume_follow" or v.supersedes==r.previous or v.supersedes==r.goalId then
            state.clearResume=nil
        end
    elseif event.kind=="encounter_observation" then
        local me=(v.players or {})[r.body]
        local g=(v.party or {}).group or {}
        -- Pin the first new-session visit even if the group or anchor is
        -- still unknown. A later visit on the same map is a replacement.
        local visit=guid(v.visitId)
        r.visit=r.visit or visit
        if visit and visit~=r.visit or v.sessionId and v.sessionId~=r.session or v.selfGuid and v.selfGuid~=r.body or number(v.mapId) and v.mapId~=r.map or
           me and me.aliveKnown==true and me.alive~=true or (v.interaction or {}).owner=="recovery" or (v.recovery or {}).active==true or
           g.known==true and (g.inGroup~=true or guid(g.leaderGuid) and g.leaderGuid~=r.body or guid(g.groupGuid) and g.groupGuid~=r.group) then
            state.clearResume=nil
        end
    end
end
function M.task_request(v)
    local task=state.current
    local next_task
    if v.task=="party_summon" then next_task=summoning and summoning.request(v)
    elseif destination_task(v.task) then
        next_task=instance_entry and instance_entry.request(v,state.observed)
        if next_task and v.task=="go_to" and v.onArrival~=nil then
            local h=v.onArrival
            if type(h)=="table" and h.task=="wait_here" and id(h.id) and h.id~=v.id and not state.retired[h.id] and
               (not task or h.id~=task.id) and (not state.next or h.id~=state.next.id) and
               (v.deadlineMonotonicMs==nil or number(v.deadlineMonotonicMs) and v.deadlineMonotonicMs>=0) then
                next_task.holdId=h.id;next_task.deadline=v.deadlineMonotonicMs
            else next_task=nil end
        end
    else next_task=request(v) end
    return next_task
end
-- Only a newer inventory or selection can resolve a rejected shot.
-- This notice has no effect on the bounded retry or fallback choice.
function M.observe_ammunition(p,v)
    if not (p and p.kind=="clear_area" and v.sessionId==p.sessionId and
       v.selfGuid==p.selfGuid and v.worldVisitRevision==p.visitId) then return end
    if v.inventoryKnown and guid(v.inventoryRevision) and
       (not p.supplyRevision or newer_revision(v.inventoryRevision,p.supplyRevision)) then
        p.supplyRevision=v.inventoryRevision
    end
    if v.ammoKnown~=true or not guid(v.ammoRevision) then return end
    if not p.ammoRevision or newer_revision(v.ammoRevision,p.ammoRevision) then
        if p.ammoRevision and uint32(v.ammoEntry) then p.noAmmoAt=nil end
        p.ammoRevision=v.ammoRevision
    end
    local a=p.supplyAlert
    if not a or not uint32(v.ammoEntry) or v.ammoRevision~=p.ammoRevision or
       v.inventoryKnown~=true or not p.supplyRevision or v.inventoryRevision~=p.supplyRevision or
       not (newer_revision(v.ammoRevision,a.ammoRevision) or
            newer_revision(v.inventoryRevision,a.inventoryRevision)) then return end
    for _,row in ipairs(v.items or {}) do
        local item=row.item or {}
        if row.metadataKnown==true and row.ammoSelectEligible==true and
           item.entry==v.ammoEntry and guid(item.itemGuid) and uint32(item.stackCount) then
            p.supplyAlert=nil
            return
        end
    end
end
function M.supply_alert(o)
    local p=state.plan
    if p and p.supplyAlert and o and p.visitId==o.visitId and p.sessionId==o.sessionId and
       p.selfGuid==o.selfGuid and p.mapId==o.mapId then return p.supplyAlert end
end
function M.on_event(event,poseOwner)
    -- A newer selected stack can restore the same active clear's shot.
    -- This consumes a scoped observation, never a proposed equipment swap.
    if event.kind=="inventory_observation" and type(event.value)=="table" then
        M.observe_ammunition(state.plan,event.value)
    end
    -- Only the two internal pose requests pass this exact Lua table.
    -- An owner-issued regain_floor (even with the same ID) supersedes.
    if poseOwner and poseOwner==state.clearResume then poseOwner.pose=event.value.id
    else clear_resume_event(event) end
    if event.kind=="self_relog" and type(event.value)=="table" then
        -- The relog's own receipt settled in the old VM; the restored task
        -- would wait on it forever.
        local c=state.current
        if c and c.kind=="regain_floor" and c.floorStage=="relog" then c.floorPending=nil;finish(c,"relog_requested") end
        local L=state.poseLadder
        if event.value.outcome=="completed" and type(L)=="table" and type(L.order)=="table" then
            local again={};for k,x in pairs(L.order) do again[k]=x end;again.unstuck=nil
            state.poseResume,state.poseLadder=again,nil
        end
    end
    if event.kind=="encounter_observation" and type(event.value)=="table" then
        local o=event.value
        if number(o.mapId) then
            if number(state.lastMapId) and state.lastMapId~=o.mapId then forget_map_memory(o.mapId) end
            state.lastMapId=o.mapId
        end
        for _,c in pairs({state.current,state.next}) do
            if c.singleStep and not M.stride_valid(c,o) then c.stepInterrupted=true end
        end
        state.observed={sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,mapId=o.mapId,
                        followRevision=(o.navigation or {}).followRevision,sequence=event.sequence}
        state.observed.anchor=witness_anchor(o,event.sequence)
        if state.plan and state.plan.sub and state.plan.sub.pullTeam then M.observe_fallback(state.plan.sub,o) end
        if state.plan then M.watch_origin(state.plan,state.current or state.next,o) end
        if state.plan then
            local p=state.plan
            local r=p.rampWalk or (p.current or {}).ramp
            if r and not M.ramp_valid(p,o,r) then r.lost=true end
        end
        if state.plan and state.plan.returnPocket then M.observe_return(state.plan,o) end
        if state.plan and (state.plan.capWalk or state.plan.capped) then M.cap_observe(state.plan,o) end
        if state.plan then M.watch_turn(state.plan,o) end
        -- Off this map, Joel's idle clock ends: a new copy starts its own
        -- (Grommash, review of 953; the 17:48 fresh instance).
        if type(state.idle)=="table" and number(o.mapId) and state.idle.mapId~=o.mapId then state.idle=nil end
        -- Where the rest of the party was last seen (see regroup_unseen):
        -- the nearest LIVING member's own spot, a place someone stood.
        -- Grommash, review of 952: bodies and ghosts never feed it (a leader
        -- revived alone must not walk back to the corpse pile), and this
        -- body's own death forgets it.
        do
            local function living(q)
                return type(q)=="table" and q.aliveKnown==true and q.alive==true and
                    not (number(q.playerFlags) and math.floor(q.playerFlags/16)%2==1)
            end
            local self=(o.players or {})[o.selfGuid]
            local mine=self and position(self,o.mapId)
            -- The member it came from, seen dead or a ghost since, is no
            -- place to walk to: its body and its killer (Grommash, 952).
            local ps=state.partySeen
            local was=type(ps)=="table" and ps.guid and (o.players or {})[ps.guid]
            if was and was.present==true and not living(was) then state.partySeen=nil end
            if self and self.aliveKnown==true and not living(self) then state.partySeen=nil
            else
                local best,bd,n,bg=nil,math.huge,0,nil
                for _,m in ipairs(((o.party or {}).group or {}).members or {}) do
                    local q=m.guid~=o.selfGuid and (o.players or {})[m.guid]
                    local qp=q and q.present==true and living(q) and position(q,o.mapId)
                    if qp then
                        n=n+1
                        local d=mine and math.sqrt((mine.x-qp.x)^2+(mine.y-qp.y)^2) or 0
                        if d<bd then best,bd,bg=qp,d,m.guid end
                    end
                end
                local now=event.clock and event.clock.monotonicMs
                if best and number(o.mapId) then
                    state.partySeen={mapId=o.mapId,visitId=o.visitId,guid=bg,x=best.x,y=best.y,z=best.z,members=n,at=number(now) and now or nil}
                end
            end
        end
        local me=(o.players or {})[o.selfGuid]
        local mp=frozen_moving(me) and position(me,o.mapId)
        -- One yard ahead of a body stuck "moving" on stale flags: its unstick step.
        state.observed.frozenAgeMs=mp and tonumber(me.positionAgeMs) or nil
        local face=number(me and me.orientation) and me.orientation or 0
        state.observed.frozenMoving=mp and {x=mp.x+math.cos(face),y=mp.y+math.sin(face),z=mp.z} or nil
        -- DMW 16 Dec 05:36-05:48: a realm-driven self spline (the Prince's
        -- effect) settled at its destination as an inferred pose. The realm
        -- never echoes own movement, so a body standing still stays inferred
        -- and unwitnessed: ten clear_area orders ended anchor_not_witnessed.
        -- One yard ahead is its re-witnessing step: the pose written from it
        -- binds to the current revision. Not in combat.
        local ip=alive(me) and me.positionInferred==true and me.moving~=true and me.inCombat~=true and position(me,o.mapId)
        state.observed.inferredStill=ip and {x=ip.x+math.cos(face),y=ip.y+math.sin(face),z=ip.z} or nil
        -- DMW 15 Dec 18:36 and 20:30 (tank), 16 Dec 23:41 (all five): an
        -- own pose left client-written (positionEstimated) at rest, its
        -- revision frozen, was never witnessed; every clear_area start was
        -- refused anchor_not_witnessed until a client restart. Khadgar
        -- (known-problems row, Joel's 60 s rule): it climbs the same pose
        -- ladder, whose relog rung clears it.
        -- Gazlowe, 17 Dec 00:1x: on release 19 a MoveBody sent in melee
        -- (23:41:44) left navigation.motionUnconfirmed set at rest, since the
        -- realm never echoes the body's own move; witness_anchor refuses it.
        -- Khadgar: that state climbs the ladder too, estimated or not.
        local unconfirmed=(o.navigation or {}).motionUnconfirmed==true
        local ep=not mp and not ip and alive(me) and (me.positionEstimated==true or unconfirmed) and me.moving~=true and me.inCombat~=true and position(me,o.mapId)
        local sp=mp or ip or ep
        state.observed.stuckPose=sp and {x=sp.x,y=sp.y,z=sp.z,face=face,moving=mp and true or nil,inferred=ip and true or nil,
            estimated=ep and me.positionEstimated==true or nil,unconfirmed=ep and unconfirmed or nil,positionRevision=me.positionRevision,positionAgeMs=tonumber(me.positionAgeMs)} or nil
        -- Khadgar, 16 Dec: press witness_pose proactively whenever the own
        -- pose reads inferred while standing, alive and with control held,
        -- so no order is refused for it. Once per position revision; a
        -- refused press is pressed again after 20 observations.
        local nav=o.navigation or {}
        local wr=alive(me) and me.positionInferred==true and me.moving~=true and nav.motionUnconfirmed~=true and
            nav.bodyMovementSupported==true and not state.witnessUnsupported and me.positionRevision
        local seq=tonumber(event.sequence) or 0
        local last=state.witnessTry
        -- Grommash, review of 923: never an automatic second press after an
        -- UNKNOWN (or a written press) for the same revision; only a press
        -- known to be refused, or one that never reached the host, is
        -- pressed again, after 20 observations.
        local again=type(last)=="table" and (last.outcome=="refused" or last.outcome==nil and last.ended) and seq-(tonumber(last.sequence) or 0)>=20
        local uncertain=state.clearResume and state.clearResume.uncertainPose
        if wr and (not state.clearResume or me.movementKnown==true and position(me,o.mapId) and guid(wr)) and
           (not uncertain or newer_revision(wr,uncertain.revision)) and not state.current and not state.next and
           (type(last)~="table" or last.revision~=wr or last.sessionId~=o.sessionId or again) then
            state.poseSerial=(number(state.poseSerial) and state.poseSerial or 0)+1
            local wid="witness"..state.poseSerial
            state.witnessTry={revision=wr,sessionId=o.sessionId,sequence=seq,taskId=wid}
            M.on_event({kind="command",value={task="regain_floor",id=wid,witness=true}},state.clearResume)
        end
        state.observed.partySafe=relog_party_safe(o) or nil
        -- A witnessed pose ends the never-stop ladder and its relog count.
        if state.observed.anchor and type(state.poseLadder)=="table" then
            state.poseRecovered={rung=state.poseLadder.rung,orderId=state.poseLadder.orderId,sequence=event.sequence};state.poseLadder=nil
        end
        -- Only a body that has moved since its relog has recovered: one still
        -- on a ledge is witnessed every tick (Grommash, review of 954).
        local R=state.poseRelogs;local an=state.observed.anchor
        if an and type(R)=="table" and (not number(R.x) or not number(an.x) or math.sqrt((an.x-R.x)^2+(an.y-R.y)^2)>5) then state.poseRelogs=nil end
        -- After a self relog the restored policy resumes the order once.
        if type(state.poseResume)=="table" and o.sessionId and not state.current and not state.next and not state.plan then
            local again=state.poseResume;state.poseResume=nil
            M.on_event({kind="command",value=again})
        end
        patrol_observe(o)
        explore_observe(o)
        rez_signal(o)
        local leg=state.current or state.next
        if leg and leg.regroupLeg and not M.regroup_step(leg,o,(event.clock or {}).monotonicMs) then
            finish(leg,"canceled")
        end
        local signal=party_signal(o,event.clock)
        if signal then M.on_event({kind="command",value=signal}) end
        local sg=state.signalGoto
        if type(sg)=="table" and not sg.done then
            local cur,nx=state.current,state.next
            local ret=(state.retired or {})[sg.id]
            local r=type(ret)=="table" and ret.reason or ret
            if not (cur and cur.id==sg.id or nx and nx.id==sg.id) and (ret~=nil or number(sg.at) and number(state.clockMs) and state.clockMs-sg.at>5000) then
                sg.done=true;sg.reason=r
                local gap=number(state.ladderRelogAt) and number(state.clockMs) and state.clockMs>=state.ladderRelogAt and
                    state.clockMs-state.ladderRelogAt<(M.plan_tuning.ladder_relog_gap_ms or 600000)
                if gap then sg.relogDeferred="relog_gap" end
                -- At most one relog per ladder_relog_gap_ms, shared with the
                -- never-stop ladder: repeated nudges never chain relogs.
                if r~="destination_observed" and r~="destination_at_client_estimate" and r~="canceled" and r~="superseded" and not gap and relog_party_safe(o) and not state.current and not state.next then
                    sg.relog=true;state.ladderRelogAt=state.clockMs
                    M.on_event({kind="command",value={task="regain_floor",id=sg.id..".relog",relog="leader_goto_"..tostring(r or "ended")}})
                end
            end
        end
    end
    local task=state.current
    if task and (task.parentId or task.holdId and task.arrivalPending) and event.kind=="encounter_observation" and
       type(event.value)=="table" then
        finish(task,arrival_slot_problem(task,event.value))
    end
    if task and task.kind=="use_owned_key" then key_event(task,event) end
    if state.plan and state.plan.originAwait and event.receipt then M.origin_outcome(state.plan,event) end
    if task and task.kind=="regain_floor" then floor_event(task,event) end
    if task and task.kind=="heal_reach" then heal_reach_event(task,event) end
    if summoning then summoning.on_event(task and task.kind=="party_summon" and task or nil,event) end
    if task and task.kind=="go_to" and state.plan and event.receipt then
        M.origin_receipt(state.plan,task,event.receipt)
    end
    if task and destination_task(task.kind) and instance_entry then instance_entry.on_event(task,event) end
    if task and task.kind=="ranged_pull" then ranged_read_event(task,event) end
    local receipt=event.receipt
    if receipt and state.plan then
        plan_receipt(event)
        if task and task.kind=="ranged_pull" and task.childQueued and not task.ammoRefusal then
            M.shot_result(state.plan,task,event)
        end
    end
    if task and task.kind=="ranged_pull" and task.returnPending and receipt then
        local p=receipt.payload or {};local op=task.returnPending
        if p.policy_request_id==op.id and p.capability=="move_body" and
           (p.self_guid==task.selfGuid and p.visit_id==task.visitId and p.sequence_id==op.sequence or
            receipt.outcome=="not_dispatched" and p.admissionRejected==true and p.transport_written==false) then
            op.receipt=receipt
            if not p.reconciliationRequired and (receipt.outcome=="failed" or receipt.outcome=="not_dispatched") then
                if p.phase=="local_physics_refused" and (task.returnHops or 0)<4 then
                    -- One refused ground step never abandons a pull: hop the lip and replan the leg.
                    task.returnHops=(task.returnHops or 0)+1;task.hopNext=true;task.returnPending=nil;clear_ranged_route(task)
                else op.refused=true;finish(task,"return_step_refused") end
            else return_step_settled(op) end
        end
    end
    if task and task.aimRequest and receipt then
        local p=receipt.payload or {}
        if p.policy_request_id==task.aimRequest and p.capability=="approach_target" and guid(receipt.action_id) and
           (not task.aimReceipt or task.aimReceipt.action_id==receipt.action_id) and
           (p.self_guid==task.selfGuid and p.target_guid==task.targetGuid and p.visit_id==task.visitId or
            receipt.outcome=="not_dispatched" and p.admissionRejected==true and p.transport_written==false) then
            task.aimReceipt=receipt
            if task.maxOutwardYards then
                task.aimReceiptSequence=event.sequence
                local raw=task.aimFrom and task.aimFrom.revision
                if p.transport_written==true and (not task.pullWrittenRevision or newer_revision(raw,task.pullWrittenRevision)) then
                    task.pullWrittenRevision=raw
                end
            end
            if receipt.outcome=="not_dispatched" and p.transport_written==false then finish(task,"pull_aim_not_dispatched") end
        end
    end
    if task and not destination_task(task.kind) and task.operation and receipt then
        local p=receipt.payload or {}
        local op=task.operation
        if p.capability=="movement_owner" and p.owner==op.owner and p.mode==op.mode and
           (not task.parentId or p.policy_request_id==op.requestId) then
            if receipt.outcome=="confirmed" then
                local result=p.result or {}
                if op.mode=="release" then
                    if task.parentId and (result.sessionId~=task.sessionId or result.selfGuid~=task.selfGuid or
                       not result.movementOwner or result.movementOwner.active==true or
                       not newer_revision(result.movementOwner.revision,task.holdRevision)) then
                        task.uncertain=true
                    else
                        task.token=nil
                        if op.handoff then task.aimReleased=true else task.released=true end
                    end
                elseif type(result.token)=="string" and #result.token>0 then
                    if task.parentId then
                        local body=result.state or {}
                        local lease=body.movementOwner or {}
                        if body.sessionId~=task.sessionId or body.selfGuid~=task.selfGuid or lease.active~=true or
                           lease.owner~=op.owner or not guid(lease.revision) or
                           op.mode=="renew" and (result.token~=task.token or lease.revision~=task.holdRevision) then
                            task.uncertain=true
                        else
                            task.holdRevision=lease.revision
                            if (body.interactionOwner or "")~="" then finish(task,"arrival_hold_interaction_occupied") end
                        end
                    end
                    if not task.uncertain then task.token=result.token;task.granted=true end
                else task.uncertain=true end
                task.operation=nil
            elseif receipt.outcome=="not_dispatched" or receipt.outcome=="failed" and not task.parentId then
                task.operation=nil;task.refusal=p.error or receipt.outcome
                if task.parentId then
                    if op.mode=="release" then task.holdReleaseRefused=true end
                    finish(task,"arrival_hold_"..op.mode.."_refused")
                end
                if op.mode=="renew" and not task.parentId then task.token=nil end
            elseif receipt.outcome=="settled_unverified" or receipt.outcome=="unknown" or task.parentId and receipt.outcome=="failed" then
                task.operation=nil;task.uncertain=true;task.uncertainUntil=nil
            end
            if task.parentId and task.uncertain then task.unconfirmedOwnership={operation=op,receipt=receipt} end
        end
    end
    if task and task.kind=="pull_back" and task.childQueued and spell_request and spell_request.request_status then
        task.cast=spell_request.request_status(task.childId) or task.cast
    end
    if event.kind~="command" or type(event.value)~="table" then return true end
    local v=event.value
    if v.task=="resume_follow" then
        if task and (task.kind=="wait_here" or task.kind=="wait_for_pull" or task.holdId) then finish(task,"follow_requested") end
        if state.next and (state.next.kind=="wait_here" or state.next.kind=="wait_for_pull" or state.next.holdId) then
            state.retired[state.next.id]="follow_requested";state.next=nil
        end
    elseif v.task=="cancel_task" or v.task=="wait_for_pull" and v.cancel==true then
        -- Naming the leader plan or its boss step cancels both, as cancel_plan.
        local named=v.task=="cancel_task" and v.id~=nil and state.plan
        while named and named.id~=v.id and named.goalId~=v.id and named.resumedFrom~=v.id do named=named.sub end
        if named then owner_end_chain("canceled",true) end
        if task and (v.id==nil or v.id==task.id or v.id==task.parentId) then
            finish(task,"canceled")
            if not task.sessionId and not task.operation then pop(task) end
        end
        if state.next and (v.id==nil or v.id==state.next.id) then
            state.retired[state.next.id]="canceled";state.next=nil
        end
    elseif v.task=="party_pull" or v.task=="clear_area" or v.task=="boss_pull" then
        if state.plan or state.clearResume and state.clearResume.runId then state.inputError="plan_already_active"
        else
            local plan,err=plan_request(v)
            if plan then state.plan,state.inputError=plan,nil else state.inputError=err or "invalid_"..v.task.."_intent" end
            -- WORKAROUND pending the Go fixes (known-problems rows 14 and
            -- 15): an own pose that can never be witnessed (stale "moving"
            -- flags, or an inferred settled spline) climbs pose_escalate's
            -- never-stop ladder; each rung replays this order once.
            if err=="anchor_not_witnessed" then pose_escalate(v) end
        end
    elseif v.task=="cancel_plan" then
        if v.expectedRunId and (not state.plan or v.expectedRunId~=state.plan.runId) then return true end
        local named=state.plan
        while named and v.id~=nil and named.id~=v.id and named.goalId~=v.id and named.resumedFrom~=v.id do named=named.sub end
        if named then owner_end_chain("canceled",true) end
    elseif M.supports(v.task) then
        local next_task=M.task_request(v)
        if not next_task then state.inputError="invalid_"..v.task.."_intent"
        elseif not state.retired[next_task.id] and (not task or task.id~=next_task.id) then
            if task then finish(task,"superseded") end
            if state.next then state.retired[state.next.id]="superseded_before_start" end
            next_task.requested=state.observed
            state.next=next_task;state.inputError=nil
            -- An owner's own travel order (not this plan's child) replaces the
            -- plan: it ends where the owner sends the body, never back at its
            -- old anchor, and still releases an announced party hold.
            local plan=state.plan
            if plan and plan.current and (plan.current.floorContinuation or plan.current.flank) and
               not plan_owns_child(next_task.id) then
                plan.current.interrupted=true
            end
            if plan and destination_task(v.task) and not plan_owns_child(next_task.id) and not plan.ownerEnded then
                owner_end_chain("superseded_by_owner_task",false)
            end
        end
    elseif task and (v.supersedes==task.id or task.parentId and v.supersedes==task.parentId) then finish(task,"superseded") end
    return true
end

local function action(obs,task,mode)
    return {capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
            owner="task:"..task.id,mode=mode,token=mode~="acquire" and task.token or nil,
            leaseMs=mode~="release" and M.tuning.lease_ms or nil}
end
local function status(task,phase)
    return {id=task.id,kind=task.kind,phase=phase,ownerGuid=task.ownerGuid,assist=task.assist,
            guideGuid=task.guideGuid,destinationGuid=task.destinationGuid,
            targetGuid=task.targetGuid,tankGuid=task.tankGuid,spellId=task.spellId,contact=task.contact,cast=task.cast,
            anchor=task.returnAnchor or task.anchor or task.pullAnchor,maxOutwardYards=task.maxOutwardYards,responseYards=task.responseYards,reason=task.finishing,
            firingPoint=task.firingPoint,ambush=task.ambush,deadlineMonotonicMs=task.deadline,
            routeRefused=task.routeRefused,shotRefused=task.shotRefused,error=task.refusal,parentId=task.parentId,arrival=task.arrival,
            routeError=task.routeError,route=task.route and {pointIndex=task.route.index,pointCount=task.route.leg.pointCount,
                plannedNextPoint=task.route.leg.plannedPoints[task.route.index],rawPositionRevision=task.route.rawRevision,
                clientPositionRevision=task.route.clientRevision,visitId=task.route.leg.visitId}}
end
local function fresh_position(npc,map,max_age)
    local age=npc and tonumber(npc.positionAgeMs)
    if not age or age>max_age then return end
    return position(npc,map)
end
-- Where an observed creature will be lead_ms from now, from its server path
-- (trajectory: linearPath walked over durationMs, ageMs already elapsed).
-- Nil without a known, moving path. Past the path's end: its destination.
local function predict_position(npc,lead_ms)
    local t=type(npc)=="table" and npc.trajectory
    -- A cyclic spline would wrap; it is not estimated here (Grommash, 859).
    if type(t)~="table" or t.known~=true or t.stopped==true or t.cyclic==true or t.linearPathKnown~=true or type(t.linearPath)~="table" or
       #t.linearPath<2 or not number(t.durationMs) or t.durationMs<=0 then return end
    local age=tonumber(t.ageMs or "0") or 0
    local pts,total=t.linearPath,0
    for i=2,#pts do total=total+math.sqrt((pts[i].x-pts[i-1].x)^2+(pts[i].y-pts[i-1].y)^2+(pts[i].z-pts[i-1].z)^2) end
    local want=total*math.min(1,math.max(0,(age+lead_ms)/t.durationMs))
    for i=2,#pts do
        local a,b=pts[i-1],pts[i]
        local seg=math.sqrt((b.x-a.x)^2+(b.y-a.y)^2+(b.z-a.z)^2)
        if want<=seg and seg>0 then local f=want/seg;return {x=a.x+(b.x-a.x)*f,y=a.y+(b.y-a.y)*f,z=a.z+(b.z-a.z)*f},total/t.durationMs*1000 end
        want=want-seg
    end
    local e=pts[#pts];return {x=e.x,y=e.y,z=e.z},total/t.durationMs*1000
end
M.predict_position=predict_position
-- The ambush fires only for a rested party: every observed, present member
-- alive, out of combat and topped up. Unobserved members stay unknown.
local function ambush_unready(obs)
    local group=(obs.party or {}).group or {}
    local members=group.known==true and group.inGroup==true and group.members or {{guid=obs.selfGuid}}
    for _,m in ipairs(members) do
        local p=m.online~=false and (obs.players or {})[m.guid]
        if p and p.present==true and (m.guid==obs.selfGuid or p.mapKnown~=true or p.mapId==obs.mapId) then
            if p.aliveKnown==true and p.alive~=true or p.combatKnown==true and p.inCombat==true or
               p.healthKnown==true and (p.maxHealth or 0)>0 and (p.health or 0)*100<p.maxHealth*M.tuning.ambush_ready_health or
               p.powerKnown==true and (p.powerType or 0)==0 and (p.maxPower or 0)>0 and (p.power or 0)*100<p.maxPower*M.tuning.ambush_ready_mana then
                return m.guid
            end
        end
    end
end
-- Any observed party member dead or in combat (every member, not the first).
local function party_down_or_fighting(obs)
    local group=(obs.party or {}).group or {}
    local members=group.known==true and group.inGroup==true and group.members or {{guid=obs.selfGuid}}
    for _,m in ipairs(members) do
        local p=(obs.players or {})[m.guid]
        if p and p.present==true and (m.guid==obs.selfGuid or p.mapKnown~=true or p.mapId==obs.mapId) then
            if p.aliveKnown==true and p.alive~=true or p.combatKnown==true and p.inCombat==true then return m.guid end
        end
    end
end
local function ambush_wait(task,obs,in_combat,frame,can_act)
    local a=task.ambush
    if in_combat then finish(task,"combat_before_ambush");return end
    local npc=(obs.targets or {})[task.targetGuid]
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    -- A patroller walks out of view and back; only an observed death or an
    -- observed unattackable target ends the ambush.
    if npc and npc.present==true and npc.aliveKnown==true and npc.alive==false then finish(task,"pull_target_dead");return end
    if alive(npc) and (npc.attackable~=true or npc.protected==true) then finish(task,"pull_target_unavailable");return end
    if not alive(npc) then a.distance,a.lastDistance,a.approaching=nil,nil,nil;return waiting("waiting_for_patrol_position") end
    if npc.engaged==true then finish(task,"ambush_target_already_engaged");return end
    local from=task.firingPoint or task.returnAnchor
    -- DMW 15 Dec 20:19: patrollers' positions arrive with each server path
    -- segment, every ~6 s, so the reading is usually older than
    -- maxPositionAgeMs. Its known path says where it is now.
    local p=fresh_position(npc,obs.mapId,a.maxPositionAgeMs)
    a.positionSource,a.positionAgeMs="observed",tonumber(npc and npc.positionAgeMs)
    if not p and position(npc,obs.mapId) then
        -- Bounded: past the path's end by more than maxPositionAgeMs, a
        -- missed move packet could keep a stale point alive; wait instead.
        local t=npc.trajectory
        local age=type(t)=="table" and tonumber(t.ageMs or 0)
        if age and number(t.durationMs) and age<=t.durationMs+a.maxPositionAgeMs then
            p=predict_position(npc,0)
            if p then a.positionSource,a.positionAgeMs="path_estimate",age end
        end
    end
    if not p then a.distance,a.positionSource,a.positionAgeMs=nil,nil,nil;return waiting("waiting_for_patrol_position") end
    local d=math.sqrt((p.x-from.x)^2+(p.y-from.y)^2+(p.z-from.z)^2)
    -- A patroller already walking away leaves range while the tank walks out:
    -- with closing=true only a patroller whose last changed reading was nearer
    -- fires. Repeated or briefly stale readings keep the observed direction;
    -- losing sight of it forgets the direction.
    local prev=a.lastDistance
    if prev==nil or math.abs(d-prev)>=.25 then
        a.approaching=prev~=nil and d<prev or nil
        a.lastDistance=d
    end
    a.distance=math.floor(d+.5)
    a.unready=ambush_unready(obs)
    if a.unready then return waiting("waiting_for_party_ready") end
    -- Joel, DMW 15 Dec: time the shot. With the patroller's server path known,
    -- judge where it will be when the shot lands (cast time + lead), not where
    -- it stands now: press the cast so it goes off with the patroller inside
    -- range and walking in. Joel's 12 Shoots (captures, 15 Dec): the server
    -- cast took 1.4-1.5 s against an observed 1.0 s castTimeMs, hence the
    -- 500 ms lead; Ironbarks walk 2.78 yd/s.
    local sp=(obs.spells or {})[tostring(task.spellId)]
    local lead=(type(sp)=="table" and number(sp.castTimeMs) and sp.castTimeMs or 0)+(M.tuning.ambush_lead_ms or 500)
    -- Plus the walk from where the tank waits to where it shoots.
    local me=(obs.players or {})[obs.selfGuid]
    local mp=me and position(me,obs.mapId)
    local run=me and number(me.groundRunSpeed) and me.groundRunSpeed>0 and me.groundRunSpeed or 7
    if mp and task.firingPoint then lead=lead+math.sqrt((mp.x-from.x)^2+(mp.y-from.y)^2)/run*1000 end
    local hit,speed=predict_position(npc,lead)
    if hit then
        local dh=math.sqrt((hit.x-from.x)^2+(hit.y-from.y)^2+(hit.z-from.z)^2)
        a.predicted=math.floor(dh+.5);a.speed=speed and math.floor(speed*10+.5)/10 or nil
        if dh>a.triggerYards then return waiting("waiting_for_patrol_in_range") end
        if a.closing==true and dh>=d-.05 then return waiting("waiting_for_patrol_closing") end
    else
        a.predicted,a.speed=nil,nil
        if d>a.triggerYards then return waiting("waiting_for_patrol_in_range") end
        if a.closing==true and a.approaching~=true then return waiting("waiting_for_patrol_closing") end
    end
    for _,g in ipairs(a.avoidGuids) do
        local other=(obs.targets or {})[g]
        if alive(other) then
            local q=fresh_position(other,obs.mapId,a.maxPositionAgeMs)
            -- A visible companion with no fresh position is unknown, not clear.
            if not q or (q.x-from.x)^2+(q.y-from.y)^2+(q.z-from.z)^2<a.avoidYards^2 then
                a.blockedBy=g;return waiting("waiting_for_patrol_separation")
            end
        end
    end
    a.blockedBy=nil
    -- Grommash, review of 925: firing on distance and closing alone still
    -- met cover (SPELL_FAILED_LINE_OF_SIGHT, 47). Before the press, read
    -- line of sight from the firing point (eye height) to where the shot
    -- lands; fire only on a clear reading for this hit point, re-read at
    -- most every ambush_sight_ms. A read that cannot run keeps the old
    -- behaviour: the server still decides the shot.
    local PT=M.plan_tuning or {}
    local aim=hit or p
    local now=frame and frame.clock and tonumber(frame.clock.monotonicMs)
    if M.tuning.ambush_sight~=false and now then
        local sight=a.sight
        local fresh=type(sight)=="table" and number(sight.at) and now-sight.at<=(M.tuning.ambush_sight_ms or 1500) and
            type(sight.to)=="table" and (sight.to.x-aim.x)^2+(sight.to.y-aim.y)^2<=(M.tuning.ambush_sight_yards or 3)^2
        if not (fresh and sight.clear~=false) then
            if task.sightRead then return waiting("checking_patrol_sight") end
            if fresh and sight.clear==false then return waiting("waiting_for_patrol_in_sight") end
            local pair={from={x=from.x,y=from.y,z=from.z+(PT.eye_yards or 1.7)},to={x=aim.x,y=aim.y,z=aim.z+(PT.target_sight_yards or 1.5)}}
            local view=waiting("checking_patrol_sight")
            view.sightQuery={to={x=aim.x,y=aim.y,z=aim.z},at=now}
            view.action=can_act and {capability="line_of_sight",sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId,mapId=task.mapId,pairs={pair}} or nil
            return view
        end
    end
    a.fired=true
end

-- Generic learned shot, once. GO starts withdrawal; contact/effect are separate
-- evidence. No facing/range refusal, timeout or UNKNOWN authorizes another shot.
local function ranged_route_step(task,obs,sequence,destination,p,can_act)
    local self=(obs.players or {})[obs.selfGuid]
    local view={task=task,hold=true,status=status(task,task.outbound and "routing_to_authored_firing_point" or "routing_to_anchor")}
    local route=task.route
    if route and (route.rawRevision~=self.positionRevision or not near(route.expected,p,.05) or
       self.positionEstimated==true and self.writtenPositionRevision~=route.clientRevision or not near(route.goal,destination,0)) then
        clear_ranged_route(task);route=nil
    end
    if route then
        if sequence==route.sequence then view.status.phase="waiting_for_route_observation";return view end
        local points=route.leg.plannedPoints
        -- Consume only corners actually reached by this body. Dense/duplicate
        -- geometry may share a point; no endpoint lookahead cuts a corner.
        -- A body standing on a later corner (another step, such as a straight
        -- backpedal, landed there) has passed every corner before it.
        for j=#points,route.index,-1 do
            local q=points[j]
            local dx,dy=p.x-q.x,p.y-q.y
            if dx*dx+dy*dy<=.05*.05 and math.abs(p.z-q.z)<=1 then route.index=j+1;break end
        end
        if route.index>#points then
            clear_ranged_route(task)
            task.routeArrivalReady=near(p,destination,task.arrivalYards)==true or nil
            if near(route.leg.start,p,.05) and not task.routeArrivalReady then finish(task,"route_leg_no_progress") end
            view.status.phase="replanning_route_leg";return view
        end
        local aim=points[route.index]
        -- A backpedal return whose remaining planned corners all lie on the straight line to the
        -- anchor steps at the anchor itself: full-length steps instead of one per dense corner.
        if not task.outbound and task.backpedal and destination then
            local sx,sy=destination.x-p.x,destination.y-p.y
            local len2=sx*sx+sy*sy
            local straight=len2>0
            for i=route.index,#points do
                local q=points[i]
                local t=len2>0 and math.max(0,math.min(1,((q.x-p.x)*sx+(q.y-p.y)*sy)/len2)) or 0
                local ex,ey=p.x+t*sx-q.x,p.y+t*sy-q.y
                if ex*ex+ey*ey>1 or math.abs(q.z-(p.z+t*(destination.z-p.z)))>1 then straight=false;break end
            end
            if straight then aim=destination;view.status.phase="backpedal_straight_to_anchor" end
        end
        -- Run, do not tap. One press goes to the farthest planned point that one
        -- held key press can reach with every skipped point within 0.25 yd of the
        -- straight line to it, so no corner is cut.
        local legMs=M.tuning.ranged_leg_step_ms or 2000
        if not task.outbound and M.tuning.ranged_return_step_ms then legMs=M.tuning.ranged_return_step_ms end
        if aim==points[route.index] then
            local reach=(tonumber(self.groundRunSpeed) or 7)*(task.backpedal and not task.outbound and .642857 or 1)*legMs/1000
            local last=route.index
            while last<#points do
                local n=points[last+1]
                local ax,ay=n.x-p.x,n.y-p.y
                local len=math.sqrt(ax*ax+ay*ay)
                if len>reach or len<.001 or math.abs(n.z-p.z)>1 then break end
                local straight=true
                for k=route.index,last do
                    local m=points[k]
                    if math.abs((m.x-p.x)*ay-(m.y-p.y)*ax)/len>.25 then straight=false;break end
                end
                if not straight then break end
                last=last+1
            end
            aim=points[last]
        end
        if can_act then
            view.action=encounter_movement.anchor_step(obs,sequence,aim,
                {token=task.token,owner="task:"..task.id,sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId,mapId=task.mapId},
                {maxMs=legMs,backpedal=not task.outbound and task.backpedal or nil})
            -- Never stand still against a refused step. A step issued twice from
            -- the same spot was refused there (a floor lip or a physics-probe
            -- disagreement with the route): hop it and replan from the landing.
            local stepKey=math.floor(p.x*10)..":"..math.floor(p.y*10)
            if task.stepKey==stepKey then task.stepStuck=(task.stepStuck or 0)+1 else task.stepKey=stepKey;task.stepStuck=0 end
            if view.action and (task.hopNext or task.stepStuck>=2) then
                -- Bounded: after ranged_stuck_hops hops from stuck spots the task
                -- keeps issuing ordinary steps and reports the stall instead.
                task.stuckHops=(task.stuckHops or 0)+1
                if task.stuckHops<=(M.tuning.ranged_stuck_hops or 6) then
                    -- A jump lands on ground or water: the harness refuses a
                    -- backpedal landing with a jump, so the hop faces forward.
                    view.action.jump=true;view.action.durationMs=math.min(view.action.durationMs,500);view.action.landing=nil
                else view.status.phase="route_step_stalled" end
                task.hopNext=nil;task.stepStuck=0
            end
            view.from,view.positionRevision,view.clientRevision=p,self.positionRevision,route.clientRevision
            if not view.action then view.status.phase="route_corner_ground_step_unavailable" end
        end
        view.status=status(task,view.status.phase)
        return view
    end
    if not instance_entry or not instance_entry.route_leg then finish(task,"route_waypoint_mechanic_unavailable");return view end
    local known=task.routeStatus
    if known and (known.rawRevision~=self.positionRevision or not near(known.position,p,.05) or
       self.positionEstimated==true and self.writtenPositionRevision~=known.position.revision) then
        task.routeStatus=nil;known=nil
    end
    local a={capability=known and "plan_route_leg" or "instance_entry_status",sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId}
    if known then
        a.expectedPositionRevision=known.position.revision;a.mapId=task.mapId
        a.x,a.y,a.z=destination.x,destination.y,destination.z
    end
    view.status.phase=known and "planning_current_route_leg" or "reading_route_start"
    view.routeQuery={capability=a.capability,sequence=sequence,rawRevision=self.positionRevision,
        expectedPositionRevision=a.expectedPositionRevision,from=known and known.position or nil,
        goal={x=destination.x,y=destination.y,z=destination.z}}
    view.action=can_act and a or nil
    return view
end

local function ranged_pull_step(task,obs,frame,can_act)
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    -- A return that stops closing on the anchor in combat (rooted, stunned, blocked) must not hold
    -- the tank idle: release it to fight where it stands.
    if task.returning then
        local now=frame.clock and tonumber(frame.clock.monotonicMs)
        local me=(obs.players or {})[obs.selfGuid];local here=position(me,obs.mapId)
        if now and here and me.inCombat==true then
            local d=math.sqrt((here.x-task.returnAnchor.x)^2+(here.y-task.returnAnchor.y)^2)
            if not task.returnBest or d<task.returnBest-1 then task.returnBest,task.returnBestAt=d,now
            elseif now-task.returnBestAt>(M.tuning.ranged_return_stall_ms or 6000) then
                finish(task,"return_stalled_in_combat");return
            end
        end
    end
    if not spell_request then finish(task,"pull_spell_mechanic_unavailable");return end
    if task.outbound or task.routeRefused then return end
    if task.childQueued then
        task.cast=spell_request.request_status(task.childId) or task.cast
        local c=task.cast;local r=c and c.receipt
        local npc=(obs.targets or {})[task.targetGuid]
        if c and c.current and not c.issued and (not alive(npc) or npc.attackable~=true or npc.protected==true) then
            finish(task,"pull_target_unavailable");return
        end
        if r and r.effectObserved==true and r.targetGuid==task.targetGuid then
            task.contact={kind="observed_spell_effect",targetGuid=task.targetGuid,actionId=r.actionId}
        end
        if c and (c.current or c.pendingCleanup) or #frame.pending~=0 then
            return waiting(c and c.phase=="outcome_unknown" and "pull_cast_outcome_unknown" or "waiting_for_pull_cast_custody")
        end
        if not r or r.serverCastGo~=true then
            -- A shot from the anchor itself reports its refusal too: its 97
            -- (out of range) re-plans the firing point (DMW 16 Dec 18:45).
            task.shotRefused=task.shotRefused or {outcome=r and r.outcome,phase=r and r.phase,error=r and r.error,serverFailure=r and r.serverFailure}
            if not task.firingPoint then finish(task,"pull_cast_without_observed_go");return end
        end
        if not task.returning then clear_ranged_route(task);task.routeRequired=nil;task.returning=true end
        return
    end
    if task.awaitRange then
        local now=frame.clock and tonumber(frame.clock.monotonicMs)
        task.awaitStart=task.awaitStart or now
        if now and task.awaitStart and now-task.awaitStart>task.awaitMs then finish(task,"await_target_timeout");return end
        local unit=(obs.targets or {})[task.targetGuid]
        if unit and unit.present==true and unit.aliveKnown==true and unit.alive==false then finish(task,"pull_target_unavailable");return end
        local me=position((obs.players or {})[obs.selfGuid],obs.mapId);local there=position(unit,obs.mapId)
        if not (me and there and near(me,there,task.awaitRange)) then return waiting("waiting_for_target_in_range") end
    end
    local self=(obs.players or {})[obs.selfGuid];local npc=(obs.targets or {})[task.targetGuid]
    local rank=(obs.spells or {})[tostring(task.spellId)];local nav=obs.navigation or {}
    if not alive(npc) or npc.attackable~=true or npc.protected==true then finish(task,"pull_target_unavailable");return end
    if not alive(self) or not position(self,obs.mapId) or self.positionInferred==true or
       self.movementKnown~=true or nav.motionUnconfirmed==true then return waiting("waiting_for_pull_body_witness") end
    if not near(position(self,obs.mapId),task.returnAnchor,task_lane(task)) then finish(task,"return_anchor_outside_local_lane");return end
    if not rank or rank.known~=true or rank.metadataKnown~=true or rank.ready~=true or rank.available~=true then
        return waiting("waiting_for_learned_pull_spell")
    end
    if not can_act or spell_request.pending() then return waiting("waiting_for_spell_custody") end
    -- An ambush from the anchor has no outbound walk to turn the
    -- body toward the target: ask the cast for range, sight and facing first.
    -- The server refuses a shot behind the caster (SPELL_FAILED_UNIT_NOT_INFRONT).
    local req={stationary=true}
    if task.ambush and not task.firingPoint and number(rank.maxRange) and rank.maxRange>M.tuning.pull_min_range_yards+M.tuning.pull_range_padding then
        req.position={minRangeYards=math.max(1,rank.minRange or 0),maxRangeYards=rank.maxRange-M.tuning.pull_range_padding}
    end
    spell_request.on_event({kind="command",value={task="cast_spell",id=task.childId,spellId=task.spellId,
        targets={mask=2,objectGuid=task.targetGuid},requirements=req}})
    local child=spell_request.request_status(task.childId)
    if not child or not child.current or child.spellId~=task.spellId or
       not child.targets or child.targets.objectGuid~=task.targetGuid then finish(task,"pull_child_not_admitted");return end
    task.childQueued=true;task.cast=child
    return waiting("waiting_for_pull_cast_custody")
end
-- An Ironbark-style root (Entangling Roots 28858: dispel type none) strands the
-- tank short of the anchor; nobody can remove it. When the owner carries a
-- harmful root aura while an engaged enemy is alive, the hold ends and the
-- party resumes ordinary following/combat at the rooted owner.
local function owner_rooted_in_combat(obs,task,targets)
    local owner=task.ownerGuid or (obs.navigation or {}).ownerGuid
    if not guid(owner) then return end
    local rooted
    for _,set in ipairs((obs.support or {}).playerAuras or {}) do
        if set.targetGuid==owner then
            for _,aura in ipairs(set.auras or {}) do
                if aura.negative==true then
                    for _,kind in ipairs(aura.auraTypes or {}) do
                        if M.tuning.rooted_owner_aura_types[kind] then rooted=true end
                    end
                end
            end
        end
    end
    if not rooted then return end
    for target,npc in pairs(targets or {}) do
        if npc.engaged==true and alive(npc) then return target end
    end
end
-- Grommash, review of 931: a root is not the only way a tank ends up fighting
-- out of the party's reach (fear, stun, a knockback, walks home that failed).
-- The owner observed in combat beyond responseYards of the hold anchor for
-- hold_escape_ms, or at once below hold_escape_health percent, ends the hold:
-- the party resumes ordinary following and healing at the owner.
local function owner_out_of_reach(obs,task,targets,now)
    local owner=task.ownerGuid or (obs.navigation or {}).ownerGuid
    local q=guid(owner) and (obs.players or {})[owner]
    local op=alive(q) and task.anchor and position(q,obs.mapId)
    local fighting=q and q.combatKnown==true and q.inCombat==true
    if not fighting then
        for _,npc in pairs(targets or {}) do if npc.engaged==true and alive(npc) then fighting=true;break end end
    end
    if not (op and fighting) or near(task.anchor,op,task.responseYards or M.tuning.response_yards) then task.outOfReachSince=nil;return end
    local hp=q.healthKnown==true and number(q.health) and number(q.maxHealth) and q.maxHealth>0 and q.health*100/q.maxHealth
    if hp and hp<(M.tuning.hold_escape_health or 35) then return "owner_low_out_of_reach" end
    if not number(now) then return end
    -- An owner still closing on the anchor (a pull being walked home) is
    -- not stuck: the clock restarts whenever he is 2 yd nearer than before.
    local d=math.sqrt((task.anchor.x-op.x)^2+(task.anchor.y-op.y)^2)
    if not task.outOfReachSince or not number(task.outOfReachBest) or d<=task.outOfReachBest-2 then
        task.outOfReachSince,task.outOfReachBest=now,d
    end
    if now-task.outOfReachSince>=(M.tuning.hold_escape_ms or 7000) then return "owner_out_of_reach" end
end
local function pulled_to_anchor(obs,task,targets)
    for target,npc in pairs(targets or {}) do
        -- Raw task observations carry the attack on each target, not the
        -- encounter's derived engagement table; read either.
        local raw=(obs.targets or {})[target]
        local attack=(obs.engagement or {})[target] or
            (raw and type(raw.attackObservation)=="table" and raw.attackObservation.victimKnown==true and raw.attackObservation)
        -- Any engaged attacker reaching the anchor ends the wait, whoever it is
        -- attacking: a pulled enemy on the healer is still the owner's pull.
        if npc.engaged==true and alive(npc) and attack and
           near(task.anchor,position((obs.targets or {})[target],obs.mapId),task.responseYards) then return target end
    end
end

-- Directed one-shot pull: exact observed target/rank, then ordinary movement
-- back toward the witnessed tank. No retry is inferred from GO, ACK or a
-- timeout. Spacing and evidence horizons are editable policy, not host rules.
local function attack_victim(obs,target)
    local npc=(obs.targets or {})[target]
    local a=npc and npc.attackObservation
    local age=a and tonumber(a.ageMs or "0")
    if not alive(npc) or not a or a.victimKnown~=true or not guid(a.victimGuid) or
       not number(age) or age<0 or age>M.tuning.contact_age_ms or
       a.targetKnown==true and a.targetGuid~=a.victimGuid then return end
    return a.victimGuid
end
local function returned_pull_aim(task)
    local r=task.aimReceipt
    local p=type(r)=="table" and r.payload
    return type(p)=="table" and r.outcome=="settled_unverified" and not p.grpc_status and not p.reconciliationRequired and
        (p.phase=="transport_written" and p.transport_written==true or
         p.phase=="dispatch_unconfirmed_no_retry" and p.transport_written==false or
         p.phase=="movement_checkpoint_pending" and p.native_movement_phase=="approaching" and p.transport_written==false and
             not p.transport_outcome_unknown and not p.correlation_ambiguous)
end
local function pull_position_after_aim(task,self,sequence)
    if not task.maxOutwardYards or not task.aimRequest then return true end
    if not returned_pull_aim(task) or not newer_revision(sequence,task.aimReceiptSequence) then return false end
    -- A written stride has no coordinates in its receipt. A subsequent own
    -- written pose or a newer received World position supplies the endpoint.
    return self.positionEstimated==true or not task.pullWrittenRevision or
        newer_revision(self.positionRevision,task.pullWrittenRevision)
end
local function pull_aim(task,obs,sequence,self,rank,from,to)
    local range=math.max(M.tuning.pull_min_range_yards,rank.maxRange-M.tuning.pull_range_padding)
    -- The ready row names the target and range but has no endpoint revisions.
    -- SET_FACING preserves both LOS endpoints. A changed endpoint needs a new check.
    local moved=not near(task.aimFrom,from,0) or not near(task.aimTo,to,0)
    local check=(self.positionEstimated==true or task.aimReceipt~=nil) and (not returned_pull_aim(task) or
        (obs.targetMovement or {}).phase~="in_position" or moved) or task.maxOutwardYards and task.childQueued and moved
    return encounter_movement.for_spell(obs,sequence,task.targetGuid,rank,
        {rangeYards=range,requireFacing=true,recheck=check})
end
local function pull_lane_allows(task,tank,tankAt,from,to,rank,step)
    local limit=task.maxOutwardYards
    if not limit then return true end
    local anchor=task.pullAnchor
    if tank.guid~=task.tankGuid or tank.movementKnown~=true or tank.moving==true or not near(anchor,tankAt,0) or
       not rank or not number(rank.maxRange) or not near(anchor,to,limit+rank.maxRange) then return false end
    if step then
        -- A stopped finite-owner ground approach advances at most 0.2 s at
        -- 14 yd/s. Reserve three yards in every direction, including detours.
        -- Other recovery moves do not have that same bound.
        if step.capability~="approach_target" or step.targetGuid~=task.targetGuid then return false end
        limit=limit-3
    end
    return limit>=0 and near(anchor,from,limit)
end
local function pull_step(task,obs,frame,sequence,can_act)
    task.pullReady=nil
    local players=obs.players or {}
    local self,tank=players[obs.selfGuid],players[task.tankGuid]
    local npc=(obs.targets or {})[task.targetGuid]
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    if not spell_request or not spell_request.request_status then finish(task,"pull_spell_mechanic_unavailable");return end
    if task.tankGuid==obs.selfGuid or task.targetGuid==obs.selfGuid then finish(task,"self_target");return end
    local nav=obs.navigation or {}
    local from=position(self,obs.mapId)
    if not alive(self) or not from or self.positionInferred==true or
       task.maxOutwardYards and (self.guid~=obs.selfGuid or not guid(self.positionRevision)) or self.positionEstimated==true and
       (self.guid~=obs.selfGuid or not guid(self.positionRevision) or self.movementKnown~=true or nav.motionUnconfirmed==true) then
        return waiting("waiting_for_pull_body_witness")
    end
    if task.maxOutwardYards then from.revision=self.positionRevision end
    local tankAt=witnessed_position(tank,obs.mapId)
    if not alive(tank) or not tankAt then
        if task.sessionId then finish(task,"tank_witness_lost");return end
        return waiting("waiting_for_visible_tank")
    end
    local to=witnessed_position(npc,obs.mapId)
    if not alive(npc) or not to or npc.attackable~=true or task.maxOutwardYards and npc.guid~=task.targetGuid then
        finish(task,"pull_target_unavailable");return
    end
    if not task.sessionId then
        if task.maxOutwardYards then
            if tank.guid~=task.tankGuid or tank.movementKnown~=true or tank.moving==true then
                return waiting("waiting_for_stationary_pull_tank")
            end
            task.pullAnchor=tankAt
        end
        task.sessionId,task.selfGuid,task.visitId,task.mapId=obs.sessionId,obs.selfGuid,obs.visitId,obs.mapId
    end
    local victim=attack_victim(obs,task.targetGuid)
    local unengaged=npc.engaged~=true and type(npc.attackObservation)=="table" and npc.attackObservation.victimKnown~=true
    task.pullReady=true
    if task.childQueued then
        task.cast=spell_request.request_status(task.childId) or task.cast
        local receipt=task.cast and task.cast.receipt
        if not task.contact and task.cast and (task.cast.issued or receipt) and (victim==obs.selfGuid or victim==task.tankGuid) then
            task.contact={kind="observed_attack",targetGuid=task.targetGuid,victimGuid=victim}
        elseif not task.contact and receipt and receipt.effectObserved==true and receipt.targetGuid==task.targetGuid then
            task.contact={kind="observed_spell_effect",targetGuid=task.targetGuid,actionId=receipt.actionId}
        end
        if task.cast and task.cast.current or task.cast and task.cast.pendingCleanup or #frame.pending~=0 then
            local view=waiting(task.cast and task.cast.phase=="outcome_unknown" and "pull_cast_outcome_unknown" or "waiting_for_pull_cast_custody")
            if can_act and task.cast and task.cast.current and not task.cast.issued and self.movementKnown==true and
               self.moving~=true and nav.motionUnconfirmed~=true and unengaged and npc.protected~=true then
                local rank=(obs.spells or {})[tostring(task.spellId)]
                if not pull_position_after_aim(task,self,sequence) then return view end
                if not pull_lane_allows(task,tank,tankAt,from,to,rank) then finish(task,"pull_outward_lane_unavailable");return end
                if not task.maxOutwardYards and self.positionEstimated~=true and not task.aimReceipt and not task.childAim then
                    view.pullCastReady=true
                elseif (returned_pull_aim(task) or task.maxOutwardYards and not task.aimRequest) and rank and rank.ready==true and number(rank.maxRange) and
                       not near(from,to,math.max(rank.minRange or 0,M.tuning.pull_min_range_yards)) then
                    local result=pull_aim(task,obs,sequence,self,rank,from,to)
                    view.pullCastReady=result.ready
                    local prep=task.cast.preparation
                    -- The bounded recheck can only replace the child's actual
                    -- proposed cast in pull_spell_proposal, after its lease check.
                    if not result.ready and (task.maxOutwardYards or prep and prep.phase=="stationary_cast_ready") and
                       (not near(task.aimFrom,from,0) or not near(task.aimTo,to,0) or task.maxOutwardYards and not task.aimRequest) then
                        if not pull_lane_allows(task,tank,tankAt,from,to,rank,result.action) then finish(task,"pull_outward_lane_unavailable");return end
                        view.aimRecheck,view.aimFrom,view.aimTo=result.action,from,to
                    end
                end
            end
            return view
        end
        if not task.cast then finish(task,"pull_cast_state_unavailable");return end
        if not task.contact then
            if receipt and (receipt.outcome=="failed" or receipt.outcome=="not_dispatched") then finish(task,"pull_cast_refused");return end
            return waiting("waiting_for_real_pull_contact")
        end
        task.pullReady=true
        if victim==task.tankGuid then finish(task,"tank_handoff_observed") end
        return -- Return through the same ordinary rally/lease path below, even in combat.
    end
    if spell_request.request_status(task.childId) then finish(task,"pull_child_id_already_used");return end
    if npc.protected==true then finish(task,"pull_target_protected");return end
    if not unengaged then
        finish(task,"pull_requires_unengaged_target");return
    end
    local rank=(obs.spells or {})[tostring(task.spellId)]
    if not rank or rank.known~=true or rank.metadataKnown~=true or rank.capability~="offense" or
       rank.weaponStrike==true or not number(rank.directDamage) or rank.directDamage<=0 or
       not number(rank.maxRange) or rank.maxRange<=M.tuning.pull_min_range_yards then
        finish(task,"known_single_ranged_damage_spell_required");return
    end
    if rank.ready~=true then return waiting("waiting_for_exact_pull_spell") end
    if spell_request.pending() then return waiting("waiting_for_existing_spell_request") end
    task.pullReady=true
    local owner=nav.movementOwner or {}
    if nav.motionUnconfirmed==true then return waiting("waiting_for_pull_motion_confirmation") end
    if ((self.positionEstimated==true or task.maxOutwardYards) and task.aimRequest or task.aimReceipt) and not returned_pull_aim(task) then
        return waiting("waiting_for_pull_aim_receipt")
    end
    if not pull_position_after_aim(task,self,sequence) then return waiting("waiting_for_pull_position_after_aim") end
    if task.maxOutwardYards and (self.movementKnown~=true or self.moving==true) then return waiting("waiting_for_stationary_pull_position") end
    local result=pull_aim(task,obs,sequence,self,rank,from,to)
    if not pull_lane_allows(task,tank,tankAt,from,to,rank,result.action) then finish(task,"pull_outward_lane_unavailable");return end
    if not result.ready then
        if not task.token then
            if owner.active==true then return waiting("movement_owned_elsewhere") end
            local view=waiting("acquiring_pull_aim_ownership");view.action=can_act and action(obs,task,"acquire") or nil;return view
        end
        if (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            local view=waiting("renewing_pull_aim_ownership");view.action=can_act and action(obs,task,"renew") or nil;return view
        end
        local view=waiting("positioning_exact_pull_spell")
        view.action,view.aimFrom,view.aimTo=can_act and result.action or nil,from,to
        return view
    end
    if near(from,to,math.max(rank.minRange or 0,M.tuning.pull_min_range_yards)) then
        finish(task,"pull_target_too_close");return
    end
    if self.movementKnown~=true or self.moving==true then return waiting("waiting_for_stationary_pull_position") end
    if task.token then
        local view=waiting("releasing_pull_aim_for_spell");view.releaseForCast=true
        view.action=can_act and action(obs,task,"release") or nil;return view
    end
    if owner.active==true then return waiting("waiting_for_pull_aim_release") end
    if can_act then
        spell_request.on_event({kind="command",value={task="cast_spell",id=task.childId,spellId=task.spellId,
            targets={mask=2,objectGuid=task.targetGuid},requirements={stationary=true}}})
        local child=spell_request.request_status(task.childId)
        local b=child and child.binding
        if not child or child.current~=true or child.spellId~=task.spellId or
           not child.targets or child.targets.objectGuid~=task.targetGuid or child.targets.mask~=2 or
           not b or b.sessionId~=obs.sessionId or b.selfGuid~=obs.selfGuid or b.visitId~=obs.visitId then
            finish(task,"pull_child_request_not_accepted");return
        end
        task.childQueued=true;task.cast=child
        -- An already-ready raw lane can arm the child without a task-owned
        -- approach. Keep the endpoints so a moving patrol must recheck LOS.
        if task.maxOutwardYards and not task.aimRequest then task.aimFrom,task.aimTo=from,to end
    end
    return waiting("arming_one_pull_cast")
end

local function heal_reach_step(task,obs,can_act)
    task.sessionId,task.selfGuid,task.visitId,task.mapId=task.sessionId or obs.sessionId,task.selfGuid or obs.selfGuid,task.visitId or obs.visitId,task.mapId or obs.mapId
    local view={task=task,status=status(task,"heal_reach_"..task.healStage)}
    if task.sessionId~=obs.sessionId or task.selfGuid~=obs.selfGuid or task.visitId~=obs.visitId or task.mapId~=obs.mapId then
        finish(task,"body_or_visit_changed")
    end
    if task.healPending and not task.finishing then return view end
    if task.finishing then
        pop(task,{id=task.id,kind=task.kind,phase="complete",reason=task.finishing,points=task.valid})
        return {status=state.last}
    end
    if not can_act then return view end
    if task.healStage=="floor" then
        view.action={capability="ground_layers",sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId,mapId=task.mapId,points=task.points}
    else
        local PT=M.plan_tuning or {}
        local list={}
        for _,q in ipairs(task.points) do
            list[#list+1]={from={x=q.x,y=q.y,z=q.z+(PT.eye_yards or 1.7)},
                to={x=task.patient.x,y=task.patient.y,z=task.patient.z+(PT.target_sight_yards or 1.5)}}
        end
        view.action={capability="line_of_sight",sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId,mapId=task.mapId,pairs=list}
    end
    view.healOp={capability=view.action.capability}
    return view
end
local offmesh_clear
-- The caller supplies a measured adjacent floor column. This is one
-- ordinary clearance-checked stride, never a straight walk or a jump.
function M.stride_valid(t,o)
    local b,n,g=t.singleStep,o.navigation or {},(o.party or {}).group or {}
    local u,h=(o.players or {})[o.selfGuid],o.selfMovementHealth or {}
    local ia=o.interaction or {}
    if t.stepInterrupted or o.sessionId~=b.sessionId or o.selfGuid~=b.selfGuid or
       o.visitId~=b.visitId or o.mapId~=b.mapId or not o.hostOwned or not o.hostRequested or
       n.independent~=true or n.following or (n.movementOwner or {}).active or n.motionUnconfirmed or
       ia.active or ia.owner and ia.owner~="" or (o.recovery or {}).active or h.ownFalling or h.knockbackUnlanded or
       not g.known or not g.inGroup or g.groupGuid~=b.groupGuid or g.leaderGuid~=b.leaderGuid or
       not alive(u) or u.combatKnown~=true or u.inCombat or party_down_or_fighting(o) then return end
    if t.floorSerial then return true end
    return state.clockMs>=t.stepAt and state.clockMs-t.stepAt<=2500 and u.movementKnown==true and not u.moving and
        u.positionKnown==true and not u.positionInferred and not u.positionEstimated and u.positionRevision==b.positionRevision and
        number(u.x) and number(u.y) and number(u.z) and (u.x-b.x)^2+(u.y-b.y)^2+(u.z-b.z)^2<=.0001
end

local function floor_step(task,obs,sequence,can_act)
    local bound=task.requested or obs
    task.sessionId,task.selfGuid,task.visitId,task.mapId=task.sessionId or bound.sessionId,task.selfGuid or bound.selfGuid,task.visitId or bound.visitId,task.mapId or bound.mapId
    local view={task=task,hold=true,stationary=true,status=status(task,task.floorUnknown and "floor_outcome_unknown" or "regaining_floor_"..task.floorStage)}
    if task.unstick and type(state.poseFault)=="table" then
        view.status.poseFault,view.status.relogsExhausted=state.poseFault.last,state.poseFault.relogsExhausted
    end
    local self=(obs.players or {})[obs.selfGuid]
    if task.sessionId~=obs.sessionId or task.selfGuid~=obs.selfGuid or task.visitId~=obs.visitId or task.mapId~=obs.mapId then
        finish(task,"body_or_visit_changed")
    elseif self and self.aliveKnown==true and self.alive==false then finish(task,"dead") end
    if task.floorUnknown and not task.finishing then finish(task,"floor_outcome_unknown") end
    if task.floorPending then return view end
    if task.singleStep and not task.finishing then
        if not M.stride_valid(task,obs) or task.floorStage=="step" and (task.floorSerial or not can_act) then
            finish(task,"stride_interrupted")
        elseif task.floorStage=="observe" then
            local b,w,op=task.singleStep,task.floorTarget,task.floorStepFrom
            local q=position(self,obs.mapId)
            if op and state.clockMs-task.stepAt<5000 and sequence~=op.sequence and q and not self.positionInferred and self.movementKnown and not self.moving and
               (self.positionEstimated and guid(self.writtenPositionRevision) and
                (not op.clientRevision or newer_revision(self.writtenPositionRevision,op.clientRevision)) or
                not self.positionEstimated and guid(self.positionRevision) and newer_revision(self.positionRevision,b.positionRevision)) and
               (q.x-b.x)^2+(q.y-b.y)^2>=.25 and (q.x-w.x)^2+(q.y-w.y)^2<=.25 and
               ((math.abs(q.z-b.z)<=1 and b.z-w.z<=1) or
                (b.z-w.z>1 and b.z-q.z<=3 and math.abs(q.z-w.z)<=.5)) then
                task.floorSteps=1
                finish(task,"arrived")
            elseif state.clockMs-task.stepAt>=5000 then finish(task,"floor_step_evidence_missing")
            else return view end
        end
    end
    if task.finishing then
        pop(task,{id=task.id,kind=task.kind,phase="complete",reason=task.finishing,steps=task.floorSteps,target=task.floorTarget,error=task.floorError})
        local after=task.after
        local why=task.finishing
        local wt=state.witnessTry
        if type(wt)=="table" and wt.taskId==task.id then wt.ended=true end
        local climb=task.unstick and why~="body_or_visit_changed" and why~="dead" and why~="canceled" and why~="relog_requested" and why~="floor_outcome_unknown"
        -- DMW 16 Dec 20:31-20:44: Arlen, revived at the entrance, stood for
        -- 13 min: her go_to's route was refused, the floor survey found her
        -- already on the floor (0 steps), and the retry was dropped. On the
        -- floor, the go_to still resumes; a refused retry walks in legs
        -- (go_to_leg below).
        if type(after)=="table" and (why=="on_floor" and ((task.floorSteps or 0)>0 or after.task=="go_to") or climb) and not state.next then
            M.on_event({kind="command",value=after})
            if state.next and state.next.id==after.id then state.next.floorRetry=true end
        end
        return {status=state.last}
    end
    local p=position(self,obs.mapId)
    -- DMW 15 Dec 20:30: the server sent the tank's own movement flags as
    -- forward+falling (0x1001) after a jump; standing still, nothing ever
    -- clears them, so "moving" with a frozen position is a stale flag, not
    -- motion. A step is the only thing that ends it.
    -- An unstick may step from an inferred pose: that step is what writes a
    -- witnessed one (DMW 16 Dec 05:36, after the Prince's self spline).
    if not p or self.positionInferred==true and not task.unstick and task.floorStage~="witness" or self.moving==true and not frozen_moving(self) then
        view.status=status(task,"waiting_for_stopped_body");return view
    end
    if task.floorStage=="observe" then
        local op=task.floorStepFrom
        if task.originGuard then
            local plan=state.plan
            if plan and plan.originAwait and plan.originAwait.id==task.id and M.origin_landing(plan,obs,sequence) then
                task.floorSteps=1;task.floorStepFrom=nil
                finish(task,"offmesh_step_observed")
            else view.status=status(task,"waiting_for_travel_origin_landing") end
            return view
        end
        local written=self.positionEstimated==true and guid(self.writtenPositionRevision) and guid(op.clientRevision) and
            newer_revision(self.writtenPositionRevision,op.clientRevision)
        local received=self.positionEstimated~=true and guid(op.positionRevision) and newer_revision(self.positionRevision,op.positionRevision)
        -- DMW 15 Dec 18:49: a stopped body never advances its position
        -- revision, so a step that settled with the body observed on its
        -- target is the evidence (it waited forever otherwise).
        local rp=task.floorReceipt and task.floorReceipt.payload or {}
        local t=task.floorTarget
        local landed=rp.policy_request_id==op.id and rp.transport_written==true and type(t)=="table" and
            math.sqrt((p.x-t.x)^2+(p.y-t.y)^2)<=.5
        if sequence==op.sequence or not written and not received and not landed then
            -- An unstick never waits forever on a step that left no evidence:
            -- the ladder climbs instead. DMW 15 Dec 18:45 and 17 Dec
            -- 00:15-00:25: neither does the never-stop ladder's step child
            -- (no unstick), which held its plan with no pull for ten minutes.
            -- Every floor step's wait is bounded; the plan's ladder moves on.
            if sequence~=op.sequence then
                task.evidenceWaits=(task.evidenceWaits or 0)+1
                if task.evidenceWaits>=M.tuning.unstick_evidence_waits then task.floorStepFrom=nil;finish(task,"floor_step_evidence_missing");return view end
            end
            view.status=status(task,"waiting_for_floor_step_evidence");return view
        end
        task.evidenceWaits=nil
        task.floorSteps=task.floorSteps+1;task.floorStepFrom=nil
        -- Recheck the route after one observed jump. A teammate supplies
        -- a direction, not permission to chase it without a clearance route.
        if task.offmesh then finish(task,"offmesh_step_observed");return view end
        if task.toward then
            local w=task.toward
            local d=math.sqrt((p.x-w.x)^2+(p.y-w.y)^2)
            if d<=M.tuning.straight_arrival_yards then finish(task,"arrived");return view end
            if task.straightBest and d>task.straightBest-M.tuning.straight_progress_yards then
                task.straightStalls=(task.straightStalls or 0)+1
                if task.straightStalls>=3 then finish(task,"no_progress");return view end
            else task.straightStalls=0 end
            task.straightBest=math.min(task.straightBest or d,d)
            if task.floorSteps>=M.tuning.max_straight_steps then finish(task,"steps_exhausted");return view end
            task.floorStage="step"
        else
        if task.floorSteps>=M.tuning.max_floor_steps then finish(task,"floor_not_reached");return view end
        task.floorStage="survey"
        end
    end
    if task.floorStage=="walkpick" then
        local best=walkable_pick(obs,task.walkFrom or p,task.walkPoints)
        task.walkPoints=nil
        if not best then finish(task,"no_safe_walkable_point");return view end
        task.toward,task.floorTarget,task.floorStage=best,{x=best.x,y=best.y,z=best.z},"step"
    end
    if not can_act then
        -- Grommash, review of 923: a held unstick or witness task never waits
        -- forever on the host; after 20 observations it ends and the ladder
        -- climbs.
        if (task.unstick or task.floorStage=="witness") and sequence~=task.ledgerWaitSequence then
            task.ledgerWaitSequence=sequence;task.ledgerWaits=(task.ledgerWaits or 0)+1
            if task.ledgerWaits>=M.tuning.unstick_evidence_waits then
                finish(task,task.floorStage=="witness" and "witness_waiting_on_pending" or "floor_waiting_on_pending")
            end
        end
        return view
    end
    task.ledgerWaits=nil
    local a
    if task.floorStage=="witness" then
        a=encounter_movement.witness_press(obs,sequence)
        if not a then finish(task,"witness_unavailable");return view end
        view.floorOp={capability="move_body",witness=true,positionRevision=self.positionRevision,
            clientRevision=self.writtenPositionRevision}
    elseif task.floorStage=="relog" then
        local long=task.relogReason=="unroutable_to_leader" or task.relogReason=="never_stop_ladder"
        local why=relog_blocked({partySafe=relog_party_safe(obs) or nil,selfGuid=obs.selfGuid},long and M.pose_ladder_tuning.relog_gap_ms or nil)
        if why then finish(task,why);return view end
        a={capability="self_relog",sessionId=obs.sessionId,selfGuid=obs.selfGuid,reason=task.relogReason}
        local group=(obs.party or {}).group or {}
        if task.relogReason=="never_stop_ladder" and group.known==true and group.inGroup==true and group.leaderGuid==obs.selfGuid then
            task.relogGroup=guid(group.groupGuid)
        end
        view.floorOp={capability="self_relog"}
        -- Counted when pressed (the press settles in a VM the relog ends).
        if not task.relogCounted then
            local R=type(state.poseRelogs)=="table" and state.poseRelogs.selfGuid==obs.selfGuid and state.poseRelogs or {selfGuid=obs.selfGuid,count=0}
            R.count,R.lastMs=(number(R.count) and R.count or 0)+1,state.clockMs
            -- Wall-clock times for relog_blocked's rolling window (the last
            -- max_relogs kept).
            local kept={}
            if type(R.times)=="table" then
                for i=math.max(1,#R.times-M.pose_ladder_tuning.max_relogs+2),#R.times do kept[#kept+1]=R.times[i] end
            end
            if number(state.clockUnixMs) then kept[#kept+1]=state.clockUnixMs end
            R.times=kept
            R.x,R.y=p.x,p.y
            state.poseRelogs,task.relogCounted=R,true
            state.relogAtUnixMs=state.clockUnixMs
        end
    elseif task.floorStage=="walkable" then
        -- DMW 16 Dec: without visitId the host refuses the read ("current
        -- canonical session body and observed visit required"), so the
        -- never-stop step rung and the pose walkable rung never stepped.
        a={capability="walkable_points",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,mapId=obs.mapId,
           minRadius=2,maxRadius=task.walkRadius,count=8,seed=tostring(math.floor(number(state.poseSerial) and state.poseSerial or 0))}
        view.floorOp={capability="walkable_points",from=p}
    elseif task.floorStage=="survey" then
        local pts={{x=p.x,y=p.y,z=p.z}}
        for _,r in ipairs(floor_rings) do
            for k=0,7 do local ang=k*3.141592653589793/4;pts[#pts+1]={x=p.x+r*math.cos(ang),y=p.y+r*math.sin(ang),z=p.z} end
        end
        a={capability="ground_layers",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,mapId=obs.mapId,points=pts}
        view.floorOp={capability="ground_layers",from=p,points=#pts}
    else
        local goal=task.floorTarget
        -- The straight walk's height check is per step: a step down or up a
        -- short rise is the server's to resolve, so the goal height is the
        -- body's own, nudged toward the point by at most a yard.
        if task.toward or task.singleStep then goal={x=goal.x,y=goal.y,z=p.z+math.max(-.9,math.min(.9,goal.z-p.z))} end
        -- A body stuck "moving" on stale flags may step: that step clears them.
        if task.offmesh then
            -- DMW 17 Dec 01:52-02:03: from a body off the ground mesh every
            -- route read, floor survey and clearance-checked step was
            -- refused ("start: sample is outside ground polygon"); a plain
            -- jumping move_body press toward a teammate (bearing, duration,
            -- jump; no clearance route) was accepted and put the body back
            -- on the mesh.
            -- A queued child can outlive the observation that chose it.
            if task.originGuard and (not state.plan or state.plan.child~=task.id or
                not M.same_origin(task.originGuard,M.origin_pose(state.plan,obs,task))) then
                finish(task,"travel_origin_changed");return view
            end
            if party_down_or_fighting(obs) or not offmesh_clear(obs,p,task.floorTarget) then
                finish(task,"offmesh_path_unsafe");return view
            end
            a=offmesh_press(obs,sequence,goal)
        else
            a=encounter_movement.anchor_step(obs,sequence,goal,nil,{frozenMovingMs=M.tuning.frozen_moving_ms or 5000,inferredPose=task.unstick})
        end
        if not a then finish(task,"floor_step_unavailable");return view end
        view.floorOp={capability="move_body",from=p,sequence=sequence,clientRevision=self.writtenPositionRevision,positionRevision=self.positionRevision}
    end
    view.action=a
    return view
end

local function key_step(task,obs,frame,can_act)
    local bound=task.requested or obs
    task.sessionId,task.selfGuid,task.visitId,task.mapId=task.sessionId or bound.sessionId,task.selfGuid or bound.selfGuid,task.visitId or bound.visitId,task.mapId or bound.mapId
    local view={task=task,hold=true,stationary=true,status=status(task,task.keyUnknown and "key_outcome_unknown" or task.keyStage or "observing_owned_key")}
    if task.keyPending or task.keyUnknown then return view end
    local self=(obs.players or {})[obs.selfGuid]
    if task.sessionId~=obs.sessionId or task.selfGuid~=obs.selfGuid or task.visitId~=obs.visitId or task.mapId~=obs.mapId then
        finish(task,"key_body_or_visit_changed");task.token=nil
    elseif self and self.aliveKnown==true and self.alive==false then finish(task,"dead") end
    local a={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId}
    if task.finishing and task.token and task.keyReleaseRefused then
        local current=state.observed or {};local after=task.keyReleaseAfter;local now=current.sequence
        local fresh=guid(after) and guid(now) and (#now>#after or #now==#after and now>after)
        local lease=obs.interaction
        if fresh and current.sessionId==task.sessionId and current.selfGuid==task.selfGuid and current.visitId==task.visitId and current.mapId==task.mapId and
           type(lease)=="table" and type(lease.owner)=="string" and type(lease.token)=="string" and
           (lease.owner~="exploration" or lease.token~=task.token) then task.token=nil
        else view.status=status(task,"waiting_for_key_lease_release");return view end
    end
    if task.finishing then
        if task.token then a.capability="release_interaction";a.owner="exploration";a.token=task.token
        else pop(task,{id=task.id,kind=task.kind,phase="complete",reason=task.finishing,use=task.keyUse,effect=task.keyEffect});return {status=state.last} end
    elseif task.keyStage=="lease" then
        a.capability="acquire_idle_interaction";a.owner="exploration";a.leaseMs=30000
    elseif task.keyStage=="receipt" then
        a.capability="item_on_object_receipt";a.requestId="key_"..task.id
    elseif task.keyStage=="use" then
        a.capability="use_item_on_object";a.requestId="key_"..task.id;a.source=task.keySource;a.spellId=task.spellId
        a.expectedInventoryRevision=task.keyInventoryRevision;a.objectGuid=task.objectGuid;a.objectEntry=task.objectEntry
        a.expectedObjectPositionRevision=task.keyObjectRevision;a.interactionToken=task.token
    else a.capability="owned_item_observation";a.objectEntry=task.objectEntry end
    if can_act and type(frame.pending)=="table" and #frame.pending==0 then view.action=a end
    return view
end

-- Called once per current observation. Proposals do not reserve an operation:
-- commit() is called only if the encounter scheduler actually selects it.
-- A return step cut short by the realm (a root, stun or knockback) can leave the harness with
-- unconfirmed motion. That is a fact for Lua, not a reason to stand idle: press a distinct explicit
-- STOP against the pull target, at most once a second, so the tank can fight. Nothing is replayed.
local function ranged_unsettled_stop(task,obs,frame,sequence,can_act)
    local nav=obs.navigation or {}
    local now=frame.clock and tonumber(frame.clock.monotonicMs)
    if task.kind~="ranged_pull" or not can_act or nav.motionUnconfirmed~=true or not now or
       type(frame.pending)~="table" or #frame.pending~=0 or not guid(task.targetGuid) or
       task.unsettledStopAt and now-task.unsettledStopAt<(M.tuning.ranged_unsettled_stop_ms or 1000) then return end
    task.unsettledStopAt=now;task.unsettledStops=(task.unsettledStops or 0)+1
    return {capability="stop_movement",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,targetGuid=task.targetGuid,rangeYards=0}
end
local function step(obs,frame,sequence,targets,in_combat,can_act,pause_rally,resumedPose)
    local pf=state.packFault
    if type(pf)=="table" and (pf.mapId~=obs.mapId or pf.visitId~=obs.visitId) then state.packFault=nil end
    local unix=frame and frame.clock and tonumber(frame.clock.unixMs)
    if unix then state.clockUnixMs=unix end
    if not state.current and state.next then state.current,state.next=state.next,nil end
    local task=state.current
    if not task then
        local st=state.inputError and {phase=state.inputError} or state.last
        -- The frozen-moving unstick count rides on the idle status too.
        if type(st)=="table" and type(state.frozenUnsticks)=="table" then
            local c={};for k,x in pairs(st) do c[k]=x end;c.frozenUnsticks=state.frozenUnsticks.count
            if type(state.poseFault)=="table" then
                c.poseFault=state.poseFault.last;c.poseFaults=state.poseFault.count;c.relogsExhausted=state.poseFault.relogsExhausted
            end
            if type(state.poseRelogs)=="table" then c.poseRelogs=state.poseRelogs.count end
            st=c
        end
        return {status=st}
    end
    if destination_task(task.kind) then
        if task.kind=="go_to" then task.pausedForEncounter=pause_rally==true or nil end
        if task.holdId and task.deadline then
            local now=frame.clock and frame.clock.monotonicMs
            if not number(now) then return {status=status(task,"task_clock_unavailable"),hold=true,task=task} end
            if now>=task.deadline then finish(task,"deadline") end
        end
        if task.holdId and task.arrivalPending and not task.token and not task.lastLease and
           ((task.actions or {}).interactionOwner or "")~="" then finish(task,"arrival_hold_interaction_occupied") end
        if task.regroupLeg and not task.finishing then
            local h=task.regroupLeg
            if in_combat or not M.regroup_step(task,obs,(frame.clock or {}).monotonicMs) or
               not h.sent and not task.operation and (#frame.pending~=0 or frame.pending_active~="0" or frame.pending_truncated) or
               task.route and not h.sent and not M.regroup_path(task,obs) then finish(task,"canceled") end
        end
        local ramp=state.plan and state.plan.rampWalk
        if ramp and ramp.child==task.id and not task.finishing and not task.operation and not task.uncertain and task.stage=="travel" then
            local route=task.route
            local points=route and route.plannedPoints
            local ok=not ramp.sentTravel and not ramp.lost and points and route.goalReached==true and
                not route.unwalkedEdge and #points==#ramp.points and near(route.endpoint,ramp.points[#points],.001)
            if ok then
                for i,p in ipairs(points) do if not near(p,ramp.points[i],.001) then ok=false;break end end
            end
            if not ok then finish(task,"canceled") end
        end
        local view=instance_entry and instance_entry.step(task,obs,frame,sequence,in_combat,can_act)
        if not view then return {status={phase="instance_entry_handler_unavailable"},hold=true,task=task} end
        if view.done then
            pop(task,view.status)
            -- An owner's go_to whose route planner refused may be standing off
            -- the navmesh (after a chase, on a lip). Once per go_to: survey
            -- the floor; if that moves the body onto it, send the same
            -- destination again. A body already on the floor is not retried.
            if task.kind=="go_to" and not task.regroupLeg and view.status.phase=="blocked" and view.status.blockedBy=="plan_route_leg" and
               not task.floorRetry and not task.holdId and not state.next and #task.id<=70 and
               not plan_owns_child(task.id) then
                local g=task.routeGoal
                M.on_event({kind="command",value={task="regain_floor",id=task.id..".floor"}})
                if state.next and state.next.id==task.id..".floor" then
                    state.next.after={task="go_to",id=task.id..".retry",mapId=task.mapId,x=g.x,y=g.y,z=g.z,arrivalDistance=task.arrivalDistance}
                    return step(obs,frame,sequence,targets,in_combat,can_act,pause_rally)
                end
            end
            -- A retry refused again, or a leg that ended: go_to_leg keeps the
            -- body walking toward the same destination.
            if task.kind=="go_to" and not task.regroupLeg and not task.holdId and not state.next and not plan_owns_child(task.id) and
               (task.legGoal or task.floorRetry and view.status.phase=="blocked" and view.status.blockedBy=="plan_route_leg") then
                if go_to_leg(task,obs,view.status) then return step(obs,frame,sequence,targets,in_combat,can_act,pause_rally) end
            end
            if task.holdId and view.status.phase=="complete" and view.status.position and not state.next and
               not state.retired[task.holdId] and not arrival_slot_problem(task,obs) then
                state.current={kind="wait_here",id=task.holdId,parentId=task.id,sessionId=task.sessionId,selfGuid=task.selfGuid,
                    visitId=task.visitId,mapId=task.mapId,requested=task.requested,deadline=task.deadline,
                    anchor=task.routeGoal,arrivalDistance=task.arrivalDistance,arrival=view.status}
                return step(obs,frame,sequence,targets,in_combat,can_act,pause_rally)
            end
        end
        return view
    end
    if task.kind=="use_owned_key" then return key_step(task,obs,frame,can_act) end
    if task.kind=="regain_floor" then
        return floor_step(task,obs,sequence,can_act and (task==resumedPose or host_ledger_idle(frame)))
    end
    if task.kind=="heal_reach" then return heal_reach_step(task,obs,can_act) end
    local players=obs.players or {}
    local self=players[obs.selfGuid]
    local bound=task.sessionId and task or task.requested
    if task.kind=="ranged_pull" then
        -- Missing context cannot hide a positively observed replacement.
        if id(obs.sessionId) and obs.sessionId~=bound.sessionId or guid(obs.selfGuid) and obs.selfGuid~=bound.selfGuid then
            finish(task,"body_changed");pop(task)
            if state.next then state.retired[state.next.id]="body_changed";state.next=nil end
            return {status=state.last}
        end
        if guid(obs.visitId) and obs.visitId~=bound.visitId or number(obs.mapId) and obs.mapId~=bound.mapId then finish(task,"visit_changed") end
        if not id(obs.sessionId) or not guid(obs.selfGuid) or not guid(obs.visitId) or not number(obs.mapId) then
            clear_ranged_route(task)
            return {status=status(task,"waiting_for_ranged_pull_context"),task=task,hold=true}
        end
    end
    if task.parentId and (task.uncertain or task.operation) then
        local phase=task.uncertain and "reconciling_movement_ownership" or "waiting_for_movement_ownership"
        return {status=status(task,phase),hold=true,task=task,action=ranged_unsettled_stop(task,obs,frame,sequence,can_act)}
    end
    if bound and (bound.sessionId~=obs.sessionId or bound.selfGuid~=obs.selfGuid) then
        finish(task,"body_changed");pop(task)
        if state.next then state.retired[state.next.id]="body_changed";state.next=nil end
        return {status=state.last}
    end
    -- The recipient can legitimately change visit after accepting its exact
    -- offer. The ritual checks that transition and observes arrival itself.
    local ritual=task.kind=="party_summon" and summoning and summoning.step(task,obs,frame,sequence,in_combat,can_act)
    local clock=frame.clock
    local nav=obs.navigation or {}
    if type(clock)~="table" or not number(clock.monotonicMs) then return {status=status(task,"task_clock_unavailable")} end
    local now=clock.monotonicMs
    local owner=nav.movementOwner
    if type(owner)~="table" then return {status=status(task,"movement_owner_unavailable")} end
    if bound and not ritual and (bound.visitId~=obs.visitId or bound.mapId~=obs.mapId) then finish(task,"visit_changed") end
    if self and self.aliveKnown==true and self.alive==false then finish(task,"dead") end
    local here=task.kind=="wait_here"
    if here and revision(nav.followRevision) then
        local previous=task.followRevision or (task.requested or {}).followRevision
        if not revision(previous) then task.followRevision=nav.followRevision
        elseif #nav.followRevision>#previous or #nav.followRevision==#previous and nav.followRevision>previous then
            if nav.following==true then finish(task,"follow_requested") end
            task.followRevision=nav.followRevision
        end
    end
    if task.deadline and now>=task.deadline then finish(task,"deadline") end
    if task.ownerGuid and players[task.ownerGuid] and players[task.ownerGuid].aliveKnown==true and
       players[task.ownerGuid].alive==false then finish(task,"owner_dead") end
    -- Grommash, review of 931: a signal hold also ends when its leader is
    -- observed offline or out of the group.
    if signal_task(task) and task.ownerGuid then
        local group=(obs.party or {}).group or {}
        if group.known==true and group.inGroup==true then
            local member
            for _,m in ipairs(group.members or {}) do if m.guid==task.ownerGuid then member=m end end
            if not member then finish(task,"owner_left_group") elseif member.online~=true then finish(task,"owner_offline") end
        end
    end
    if task.uncertain then
        task.uncertainUntil=task.uncertainUntil or now+M.tuning.lease_ms
        if now<task.uncertainUntil or owner.active==true or (here or ritual) and
           (type(frame.pending)~="table" or #frame.pending~=0 or nav.motionUnconfirmed==true or
            not self or self.movementKnown~=true or self.moving==true) then
            return {status=status(task,"reconciling_movement_ownership"),hold=not ritual or ritual.hold,task=task,
                action=ranged_unsettled_stop(task,obs,frame,sequence,can_act)}
        end
        task.uncertain,task.uncertainUntil,task.token,task.granted=nil,nil,nil,nil
    end
    if task.released and not ritual then
        if task.kind=="ranged_pull" and task.handoffToShot and not task.finishing then
            task.released,task.granted,task.outbound,task.handoffToShot=nil,nil,nil,nil
            clear_ranged_route(task);task.routeRequired=nil
        elseif task.pausedForEncounter and not task.finishing then
            task.released,task.granted,task.approached,task.stopIssued=nil,nil,nil,nil
        else pop(task);return {status=state.last} end
    end
    task.observationSequence=sequence
    if task.operation then
        local op=task.operation
        -- A lost/malformed custody receipt is not permission to replay it.
        -- Only fresh observations of an empty native ledger and absent lease,
        -- across the entire finite lease horizon, can retire this orphan.
        local pending=frame.pending
        local quiet=type(pending)=="table" and #pending==0 and owner.active~=true and
            nav.motionUnconfirmed~=true and self and self.movementKnown==true and self.moving~=true
        if not quiet or op.observationSequence==sequence or
           op.orphanedAt and (not number(op.orphanedAt) or now<op.orphanedAt) then
            op.orphanedAt,op.orphanedSequence=nil,nil
        elseif not op.orphanedAt then
            op.orphanedAt,op.orphanedSequence=now,sequence
        elseif sequence~=op.orphanedSequence and now-op.orphanedAt>=
               (number(op.leaseMs) and op.leaseMs>0 and op.leaseMs or M.tuning.lease_ms) then
            task.operation,task.token,task.granted=nil,nil,nil
            task.refusal="movement_lease_absence_observed_after_orphaned_receipt"
        end
        if task.operation then return {status=status(task,"waiting_for_movement_ownership"),hold=not ritual or ritual.hold,task=task} end
    end
    if task.parentId and task.token and (owner.active~=true or owner.owner~="task:"..task.id or owner.revision~=task.holdRevision) then
        finish(task,"arrival_hold_lease_changed");task.token,task.granted=nil,nil
    end
    if task.token and (owner.active~=true or owner.owner~="task:"..task.id) then
        task.token,task.granted=nil,nil
    end
    if task.parentId then finish(task,arrival_slot_problem(task,obs)) end
    if not here and task.anchor and not task.finishing then
        local current=position(self,obs.mapId)
        if current and not near(task.anchor,current,M.tuning.anchor_yards) then finish(task,"anchor_abandoned")
        elseif pulled_to_anchor(obs,task,targets) then finish(task,"pull_arrived")
        elseif task.kind=="wait_for_pull" and owner_rooted_in_combat(obs,task,targets) then finish(task,"owner_rooted_join")
        elseif task.kind=="wait_for_pull" and owner_out_of_reach(obs,task,targets,now) then finish(task,"owner_out_of_reach_join") end
    end
    if task.kind=="pull_back" and not task.finishing then
        local view=pull_step(task,obs,frame,sequence,can_act)
        if view then return view end
    end
    if task.kind=="ranged_pull" and task.ambush and task.ambush.fired~=true and not task.finishing then
        local view=ambush_wait(task,obs,in_combat,frame,can_act)
        if view then return view end
    end
    if task.kind=="ranged_pull" and not task.finishing then
        local view=ranged_pull_step(task,obs,frame,can_act)
        if view then return view end
    end
    local rally=task.kind=="rally_to" or task.kind=="pull_back"
    if rally and not task.finishing then
        local guide=players[task.guideGuid]
        local destination=players[task.destinationGuid or task.guideGuid]
        if in_combat and task.kind~="pull_back" then finish(task,"combat")
        elseif task.guideGuid==obs.selfGuid or task.destinationGuid==obs.selfGuid then finish(task,"self_target")
        elseif guide and guide.aliveKnown==true and guide.alive==false then finish(task,"guide_dead")
        elseif alive(self) and self.movementKnown==true and self.moving~=true and alive(destination) and
               near(witnessed_position(self,obs.mapId),witnessed_position(destination,obs.mapId),task.responseYards) then
            finish(task,"rendezvous_observed")
        end
    end
    if task.kind=="rally_to" and not task.finishing then task.pausedForEncounter=pause_rally==true or nil end
    if task.finishing or task.pausedForEncounter then
        if ritual and task.pending then
            -- The ritual's exact unsettled channel still owns its stationary
            -- token. Unrelated historical UNKNOWNs do not enter this guard.
            local view={status=status(task,task.token and "releasing_movement_ownership" or
                "finishing_with_unsettled_"..task.pending.stage),task=task,hold=true}
            view.status.unsettledActionId=task.pending.actionId
            view.status.unsettledStage=task.pending.stage
            return view
        end
        if (task.kind=="pull_back" or task.kind=="ranged_pull") and task.childQueued and spell_request then
            local child=spell_request.request_status(task.childId)
            if child and child.current and child.issued~=true and not task.cancelChild then
                spell_request.on_event({kind="command",value={task="cancel_spell_request",id=task.childId}});task.cancelChild=true
                child=spell_request.request_status(task.childId)
            end
            if #frame.pending~=0 or child and (child.current or child.pendingCleanup) then
                return {status=status(task,"finishing_with_pull_cast_unsettled"),task=task,hold=true}
            end
        end
        if task.kind=="ranged_pull" and task.routeRead then
            return {status=status(task,"finishing_with_route_read_unsettled"),task=task,hold=true}
        end
        if task.kind=="ranged_pull" and task.returnPending and not task.returnPending.settled and
           not (task.returnPending.receipt and return_step_settled(task.returnPending)) and not task.returnPending.refused then
            -- A missing receipt must not hold the tank forever: once the harness reports the body
            -- confirmed and at rest, the step is reconciled by observation (nothing is replayed).
            local me=(obs.players or {})[obs.selfGuid] or {}
            -- An explicit UNKNOWN receipt keeps its custody; only an absent receipt is reconciled.
            if not task.returnPending.receipt and (obs.navigation or {}).motionUnconfirmed~=true and me.movementKnown==true then
                task.returnPending.settled=true;task.returnPending.reconciled="body_observed_at_rest"
            else
                return {status=status(task,"finishing_with_return_step_unsettled"),task=task,hold=true,
                    action=ranged_unsettled_stop(task,obs,frame,sequence,can_act)}
            end
        end
        if task.token and owner.active==true and owner.owner=="task:"..task.id then
            if task.parentId and (bound.visitId~=obs.visitId or bound.mapId~=obs.mapId or task.holdReleaseRefused) then
                return {status=status(task,"waiting_for_owned_lease_expiry"),task=task}
            end
            local motion=obs.targetMovement or {}
            local staging=ritual and task.approached and motion.visitId==obs.visitId and
                motion.targetGuid==task.approachGuid and task.approachRange and math.abs((motion.rangeYards or 0)-task.approachRange)<=.00001
            if (rally or staging) and bound and bound.visitId==obs.visitId and
               (ritual or bound.mapId==obs.mapId) then
                if nav.motionUnconfirmed==true or not self or self.movementKnown~=true then
                    return {status=status(task,"waiting_for_motion_confirmation"),task=task}
                end
                if self.moving==true then
                    local own=task.approached and not task.stopIssued and motion.targetGuid==(task.approachGuid or task.guideGuid) and motion.visitId==obs.visitId
                    return {status=status(task,"waiting_for_stopped_rally"),task=task,
                            action=can_act and own and encounter_movement.stop(obs,sequence,task.approachGuid or task.guideGuid) or nil}
                end
            end
            return {status=status(task,"releasing_movement_ownership"),task=task,
                    action=can_act and action(obs,task,"release") or nil}
        end
        if owner.active==true and owner.owner=="task:"..task.id then
            return {status=status(task,"waiting_for_owned_lease_expiry"),task=task}
        end
        if task.pausedForEncounter and not task.finishing then
            return {status=status(task,"paused_for_nearby_hazard"),task=task,hold=true}
        end
        if ritual and task.pending then
            return {status=status(task,"finishing_with_unsettled_"..task.pending.stage),task=task}
        end
        pop(task,ritual and ritual.status);return {status=state.last}
    end
    if ritual and (not ritual.hold or nav.motionUnconfirmed==true) then return ritual end
    if not alive(self) or not position(self,obs.mapId) then
        return {status=status(task,"waiting_for_body_observation"),task=task,hold=true}
    end
    if not task.sessionId then
        if in_combat and not here then return {status=status(task,"waiting_for_current_encounter")} end
        if not rally and not here then
            task.ownerGuid=task.ownerGuid or guid(nav.ownerGuid)
            if not task.ownerGuid then return {status=status(task,"waiting_for_owner_observation")} end
        end
        if not alive(self) or not position(self,obs.mapId) then return {status=status(task,"waiting_for_body_observation")} end
        task.sessionId,task.selfGuid,task.visitId,task.mapId=obs.sessionId,obs.selfGuid,obs.visitId,obs.mapId
        task.responseYards=task.responseYards or M.tuning.response_yards
        if here and self.movementKnown==true and self.moving~=true and nav.motionUnconfirmed~=true then
            task.anchor=position(self,obs.mapId)
        end
    end
    if owner.active==true and owner.owner~="task:"..task.id then
        return {status=status(task,"movement_owned_elsewhere"),task=task}
    end
    if ritual and task.pending then
        -- Only renew the token that already holds this caster stationary.
        -- Acquiring an expired token could send a STOP during the channel.
        local cast=task.pending
        local row=#frame.pending==1 and frame.pending[1]
        if task.selfGuid==task.warlockGuid and cast.stage=="cast" and cast.actionId and
           row and row.action_id==cast.actionId and row.outcome=="transport_accepted" and
           self.movementKnown==true and self.moving==false and task.token and owner.active==true and
           (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            ritual.castLeaseRenewal=action(obs,task,"renew")
        end
        return ritual
    end
    if rally and (not alive(players[task.guideGuid]) or not witnessed_position(players[task.guideGuid],obs.mapId)) then
        if task.token then finish(task,"guide_lost") end
        return {status=status(task,"waiting_for_visible_guide"),task=task,hold=true}
    end
    if task.kind=="ranged_pull" and task.routeRead then
        return {status=status(task,task.routeRead.uncertain and "route_read_outcome_unknown" or "waiting_for_route_read"),task=task,hold=true}
    end
    if not task.token then
        if owner.active==true then return {status=status(task,"waiting_for_owned_lease_expiry"),task=task} end
        return {status=status(task,"acquiring_movement_ownership"),task=task,hold=true,
                action=can_act and action(obs,task,"acquire") or nil}
    end
    if task.kind=="ranged_pull" then
        local destination=task.outbound and task.firingPoint or task.returnAnchor
        local view={status=status(task,task.outbound and "walking_to_authored_firing_point" or "withdrawing_to_anchor"),task=task,hold=true}
        if nav.motionUnconfirmed==true or self.movementKnown~=true or self.moving==true then
            view.status.phase="waiting_for_return_motion_confirmation";return view
        end
        local p=position(self,obs.mapId)
        if not p or self.positionInferred==true or not guid(self.positionRevision) then
            view.status.phase="waiting_for_return_position";return view
        end
        local op=task.returnPending
        if op and not op.settled and op.receipt then return_step_settled(op) end
        if op and op.settled and op.noWrite then
            -- Nothing was written: no pose evidence can follow. Replan the leg from the
            -- observed pose as a fresh step, a bounded number of times.
            task.lastReturnReceipt=op.receipt;task.returnPending=nil;clear_ranged_route(task)
            task.returnNoWrites=(task.returnNoWrites or 0)+1
            if task.returnNoWrites>4 then finish(task,"return_step_wrote_nothing") end
            op=nil
        end
        if op then
            local written=self.positionEstimated==true and guid(self.writtenPositionRevision) and
                guid(op.clientRevision) and newer_revision(self.writtenPositionRevision,op.clientRevision)
            local received=self.positionEstimated~=true and newer_revision(self.positionRevision,op.positionRevision)
            if not op.settled or sequence==op.sequence or not written and not received then
                view.status.phase="waiting_for_return_step_evidence";return view
            end
            task.lastReturnReceipt=op.receipt;task.returnPending=nil
            if near(p,op.from,.001) then clear_ranged_route(task);finish(task,"route_step_no_progress")
            elseif task.route and written and self.positionRevision==task.route.rawRevision then
                task.route.expected=p;task.route.clientRevision=self.writtenPositionRevision
            else clear_ranged_route(task) end
        end
        if task.finishing then
            view.status=status(task,"releasing_movement_ownership")
            view.action=can_act and action(obs,task,"release") or nil
        elseif task.handoffToShot then
            view.status.phase="releasing_for_single_shot"
            view.action=can_act and action(obs,task,"release") or nil
        elseif task.outbound and near(p,destination,task.arrivalYards) and (not task.routeRequired or task.routeArrivalReady) then
            task.handoffToShot=true
            view.status.phase="releasing_for_single_shot"
            view.action=can_act and action(obs,task,"release") or nil
        elseif not task.outbound and near(p,destination,task.arrivalYards) and (not task.routeRequired or task.routeArrivalReady) then
            task.arrival={position=p,positionRevision=self.positionRevision,observationSequence=sequence,
                positionSource=self.positionEstimated==true and "client_written" or "received",realmArrivalConfirmed=false}
            finish(task,task.routeRefused or task.shotRefused and "pull_cast_without_observed_go" or "anchor_arrival_observed")
            view.status=status(task,"releasing_movement_ownership")
            view.action=can_act and action(obs,task,"release") or nil
        elseif (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            view.action=can_act and action(obs,task,"renew") or nil
        else
            -- Fight while backing in: an engaged enemy in melee reach gets the tick for the encounter
            -- policy (start the swing at once, then Sunder/Heroic Strike/Taunt each global cooldown);
            -- otherwise keep stepping. Steps and presses stay distinct; nothing is replayed.
            local now=frame.clock and tonumber(frame.clock.monotonicMs)
            if not task.outbound and now and in_combat then
                for g,npc in pairs(obs.targets or {}) do
                    if M.engaged_npc(obs,g,npc) and alive(npc) and near(position(npc,obs.mapId),p,5) then
                        -- The encounter's own melee start waits for 3.5 yd and facing, and the hold
                        -- blocks its approach, so the task presses these itself while backing in:
                        -- the swing first, then Sunder each global cooldown while rage allows.
                        local swinging=obs.activeMeleeTargetGuid==g
                        local function press(kind,spell)
                            return {capability=kind,sessionId=obs.sessionId,selfGuid=obs.selfGuid,targetGuid=g,
                                spellId=spell,visitId=obs.visitId,observationSequence=sequence}
                        end
                        if can_act and not swinging and (not task.swingPressAt or now-task.swingPressAt>=400) then
                            task.swingPressAt=now;task.fightYields=(task.fightYields or 0)+1
                            view.status.phase="swing_while_withdrawing";view.action=press("melee_start")
                            return view
                        end
                        if can_act and swinging and (not task.fightYieldAt or now-task.fightYieldAt>=(M.tuning.ranged_return_fight_ms or 1500)) then
                            local me=(obs.players or {})[obs.selfGuid] or {}
                            local sunder
                            for id,row in pairs(obs.spells or {}) do
                                if type(row)=="table" and row.known==true and row.familyId==7386 then
                                    local n=tonumber(id)
                                    if n and (not sunder or n>sunder) then sunder=n end
                                end
                            end
                            if sunder and (tonumber(me.power) or 0)>=150 then
                                task.fightYieldAt=now;task.fightYields=(task.fightYields or 0)+1
                                view.status.phase="sunder_while_withdrawing";view.action=press("offense",sunder)
                                return view
                            end
                        end
                        break
                    end
                end
            end
            return ranged_route_step(task,obs,sequence,destination,p,can_act)
        end
        return view
    end
    if ritual then
        if (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            return {status=status(task,"renewing_movement_ownership"),task=task,hold=true,
                    action=can_act and action(obs,task,"renew") or nil}
        end
        return ritual
    end
    if rally then
        local view={status=status(task,"walking_to_guide"),task=task,hold=true}
        if nav.motionUnconfirmed==true then view.status.phase="waiting_for_motion_confirmation";return view end
        local remaining=tonumber(owner.remainingMs)
        if not number(remaining) or remaining<=M.tuning.renew_below_ms then
            if can_act then view.action=action(obs,task,"renew") end
        elseif near(position(self,obs.mapId),position(players[task.guideGuid],obs.mapId),task.responseYards)
               and self.movementKnown==true and self.moving~=true then
            view.status.phase=witnessed_position(self,obs.mapId) and "waiting_with_guide" or "waiting_for_position_witness"
        elseif can_act then
            view.action=encounter_movement.decide(obs,sequence,task.guideGuid,
                {target=players[task.guideGuid],rangeYards=task.responseYards}).action
        end
        return view
    end
    if not task.anchor or here then
        if self.movementKnown~=true or self.moving==true or here and nav.motionUnconfirmed==true then
            local target=(obs.targetMovement or {}).targetGuid
            local stop=can_act and (not here or nav.motionUnconfirmed~=true and not task.stopIssued) and guid(target) and {capability="stop_movement",sessionId=obs.sessionId,
                selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,targetGuid=target,rangeYards=0} or nil
            if here and not stop and can_act and nav.motionUnconfirmed~=true and
               (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then stop=action(obs,task,"renew") end
            return {status=status(task,"waiting_for_stopped_anchor"),task=task,hold=true,action=stop}
        end
        task.anchor=task.anchor or position(self,obs.mapId)
    end
    local remaining=tonumber(owner.remainingMs)
    local renew=not number(remaining) or remaining<=M.tuning.renew_below_ms
    local phase="waiting_for_owner_pull"
    if here then phase=near(task.anchor,position(self,obs.mapId),M.tuning.anchor_yards) and "waiting_here" or "displaced_from_anchor" end
    local reported=status(task,phase)
    if task.parentId then
        reported.phase="verifying_arrival_hold"
        if can_act and task.granted and not renew then
            reported.phase="waiting_here";reported.arrivalHoldReady=true
        end
    end
    return {status=reported,task=task,hold=true,action=can_act and renew and action(obs,task,"renew") or nil}
end

-- Leader pull plan. The tank's own Lua runs the whole pull cycle at a cleared
-- anchor: wait until the party is gathered there and rested, choose the target
-- (named, or the nearest observed hostile in the area), choose firing points
-- whose straight walk stays outside every observed creature's aggro range,
-- mark the target, tell the party to hold (pull|id|target|yards), run the
-- ordinary ranged_pull child, fight at the anchor, then send done|id. A pull
-- that cannot be made sends abort|id. Signals are distinct presses; a lost
-- receipt is recorded, never replayed. A clear_area with maxAdvances > 0 may
-- move its anchor when nothing in its area can be pulled: toward the nearest
-- observed hostile on the anchor's floor, along the navmesh route the walk
-- would actually take, to the farthest route point reached without any route
-- point entering an observed creature's aggro range plus advance_clear_yards.
-- A straight lane is not used: walls make it unwalkable, and the real route
-- can detour past other packs. The party follows the tank there natively.
M.plan_tuning={
    gather_yards=10,
    home_yards=3,
    settle_ms=1500,
    engage_wait_ms=8000,
    shot_margin=.5,
    lane_yards=29,
    aggro_base=20,
    aggro_margin=3,
    pack_yards=15,
    max_pack=3,
    max_firing_points=5,
    survey_columns=32,
    overhead_yards=3,
    max_attempts=2,
    retry_skip_limit=1,
    mark_icon=8,
    response_yards=30,
    area_yards=50,
    eye_yards=1.6,
    target_sight_yards=1.5,
    max_pulls=40,
    history=12,
    advance_yards=100,
    min_advance_yards=5,
    pull_child_ms=45000,
    ambush_child_ms=50000,
    patrol_wait_ms=50000,
    idle_budget_ms=60000,
    idle_reserve_ms=15000,
    rest_cap_ms=30000,
    release_order_ms=60000,
    release_unseen_ms=120000,
    rez_check_ms=30000,
    rez_check_area_yards=30,
    ladder_start_ms=30000,
    ladder_rung_ms=15000,
    ladder_repeat_max=3,
    ladder_reset_ms=45000,
    flank_candidates=6,
    ladder_intercept_ms=20000,
    ladder_go_get_ms=45000,
    intercept_meet_yards=27,
    intercept_walks=4,
    intercept_miss_ms=180000,
    way_step_yards=3,
    ladder_relog_ms=300000,
    ladder_relog_gap_ms=600000,
    never_stop_step_yards=8,
    patrol_ambush_first=true,
    patrol_ambush_min_passes=2,
    ambush_retries=1,
    patrol_wait_retry_ms=5000,
    patrol_ambush_yards=40,
    patrol_ambush_max_yards=100,
    patrol_ambush_avoid_yards=30,
    straggler_ms=45000,
    blocked_anchor_yards=5,
    advance_clear_yards=8,
    advance_floor_yards=6,
    advance_floor_max_yards=300,
    end_home_ms=30000,
    advance_sample_yards=1,
    advance_other_floors=true,
    gather_walk_yps=5,
    home_progress_yards=2,
    timeout_skip_ms=120000,
    regroup_unseen_ms=20000,
    regroup_retry_ms=60000,
    regroup_seen_max_ms=300000,
    unreachable_memory_ms=1200000,
    dead_anchor_ms=120000,
    straggler_block_ms=1200000,
    fight_anchor_reuse_ms=600000,
    cycle_fail_limit=2,
    explore_when_empty=true,
    explore_yards=60,
    explore_directions=12,
    explore_max=12,
    explore_new_yards=30,
    remembered_tries=3,
    remembered_gone_yards=5,
    remembered_max=128,
    explore_entry_yards=30,
    straggler_nudge_ms=20000,
    straggler_nudge_grace_ms=150000,
    straggler_nudges=3,
    boss_control_wait_ms=12000,
    boss_quiet_ms=15000,
    boss_engage_wait_ms=45000,
    -- clear_area boss handoff: a body pull waits until every observed member is
    -- alive, out of combat and at boss_ready_health, and every observed member
    -- of a boss_mana_classes class (or of unknown class) at boss_ready_mana.
    -- A target skipped for a body_pull_reasons reason is body pulled; each
    -- boss step is tried at most boss_step_attempts times per visit.
    boss_ready_health=90,
    boss_ready_mana=90,
    boss_mana_classes={[2]=true,[5]=true,[7]=true,[11]=true},
    boss_stop_yards=5,
    boss_step_attempts=2,
    refused_shot_limit=2,ammo_recheck_ms=120000,
    -- DMW 16 Dec 20:57-21:07: ten minutes with no fight in the courtyard,
    -- every target skipped for want of a floor firing point; those reasons
    -- body pull too, guarded by body_pull_unsafe (pack size, party reach).
    body_pull_reasons={no_sight_firing_point=true,no_firing_point_worked=true,
        no_floor_firing_point=true,no_floor_point_in_shot_range_outside_aggro=true},
    -- A pack larger than max_pack: a learned crowd control in the party takes
    -- the extra members first; without one, a pack of at most
    -- body_pull_max_pack is pulled only with the party ready at the anchor,
    -- and a larger one is skipped with a pack fault. A pull waiting for the
    -- party to gather gives up after body_pull_gather_wait_ms.
    body_pull_max_pack=4,
    body_pull_gather_wait_ms=45000,
    pack_control_order={"sap","shackle","banish","polymorph","hibernate","hex","scare_beast","turn_evil"},
    body_pull_patrol_path_yards=20,
    body_pull_patrol_clear_yards=80,
    boss_unseen_ms=20000,
    -- Observed patrols (see patrol_observe): a creature observed
    -- patrol_move_yards from where it was first seen out of combat is a
    -- patrol once it has been observed at patrol_min_samples distinct
    -- positions (one jump is a correction, not a walk); its path is kept as
    -- samples patrol_sample_yards apart, at most
    -- patrol_samples per creature and patrol_creatures creatures. No anchor,
    -- rest spot or advance point lies within its aggro range plus
    -- patrol_margin_yards of nearby samples on this floor. A patrol registered as a boss step
    -- whose observed path comes within patrol_boss_yards of the anchor (nil:
    -- the plan's areaYards) is started before anything else is cleared.
    patrol_evade_yards=20,
    patrol_evade_retry_ms=4000,
    patrol_evade_regroup_yards=8,
    patrol_move_yards=2,
    patrol_leg_yards=60,
    patrol_min_samples=3,
    patrol_min_span_yards=35,
    patrol_sample_yards=4,
    patrol_samples=48,
    patrol_route_samples=160,
    patrol_creatures=16,
    patrol_margin_yards=10,
    patrol_horizon_yards=45,
    patrol_floor_yards=10,
    patrol_zone_min_span_yards=20,
    max_known_anchors=8,
    -- clear_area frontier (maxAdvances > 0, nothing pullable in areaYards):
    -- every observed live hostile is a candidate, however far. Entries listed
    -- here (mapId nil: any map), registered boss steps and registered boss
    -- scripts are objectives, preferred over nearer plain trash while
    -- frontier_prefer_objectives. Candidates within pack_yards of the chosen
    -- one are its group: a refused advance skips the whole group. When the
    -- walked route toward it enters a pullable creature's aggro range before
    -- any clear advance, that observed creature is pulled from the anchor
    -- first (frontier_pull_blockers).
    objective_entries={
        {entry=11480,mapId=429}, -- Dire Maul West pylon guard: Arcane Aberration
        {entry=11483,mapId=429}, -- Dire Maul West pylon guard: Mana Remnant
    },
    frontier_prefer_objectives=true,
    frontier_pull_blockers=true,
    patrol_pass_wait_ms=30000,
    boss_wait_idle_ms=45000,
    boss_wait_min_ms=10000,
    boss_idle_cut_ms=120000,
    boss_wait_progress_yards=2,
    boss_wait_cap_ms=30000,
    way_blocker_depth=3,
    offmesh_evidence=2,
    offmesh_steps=3,
    offmesh_step_ms=500,
    ladder_child_ms=30000,
    ladder_relog_child_ms=60000,
}
-- Boss entries a clear_area body pulls instead of shooting from a firing
-- point, with the yards short of the boss the tank walks to after its forced
-- engage order. Registered boss_scripts (encounter-commands) come first.
M.boss_steps={
    [11489]={mapId=429,stopYards=29}, -- Dire Maul West: Tendris Warpwood
}
local function flat(a,b) return math.sqrt((a.x-b.x)^2+(a.y-b.y)^2) end
-- Grommash, reviews of 928/929/930: one danger check for every walk the
-- plan sends a body on. The straight way from..to, sampled every
-- way_step_yards, stays outside radius (aggro_base+aggro_margin by default)
-- of every unengaged hostile at its current position, other patrols
-- included, except those in skip. A body already standing inside a radius
-- may walk on, but never closer to that creature than where it starts.
-- Returns true, or false and the blocker.
local function way_clear(obs,from,to,skip,radius,jumpLevel,route,nearby)
    local T=M.plan_tuning
    local r=(T.aggro_base or 20)+(T.aggro_margin or 3)
    -- One danger policy (AGENTS.md; Gazlowe, 931 follow-up): the routes use
    -- the level-adjusted creature clearances, so this check reads the same
    -- regions. A creature without one (no observed level) keeps the default.
    local cl=encounter_movement_points and encounter_movement_points.creature_clearances and
        encounter_movement_points.creature_clearances(obs,{}) or {}
    local danger={}
    for g,o in pairs(obs.targets or {}) do
        local op=not (skip and skip[g]) and alive(o) and o.engaged~=true and o.factionTemplateHostileToSelf==true and position(o,obs.mapId)
        -- AzerothCore measures aggro between bounding edges: the centre
        -- distance that pulls is the clearance plus about a body radius
        -- (Grommash, review of 932). Only this check adds it; the routes
        -- keep their own clearance.
        local edge=number(cl[g]) and cl[g]+(T.way_edge_yards or 1.5)
        local rg=edge or r
        if radius then rg=math.max(radius,edge or 0) end
        if op then danger[#danger+1]={g=g,p=op,r2=math.min(rg*rg,(op.x-from.x)^2+(op.y-from.y)^2-1)} end
    end
    local legs=jumpLevel and patrol_legs(obs,jumpLevel)
    local d=flat(from,to);local step=T.way_step_yards or 3
    local n=route and #route-1 or math.max(1,math.ceil(d/step))
    for k=0,n do
        local f=k/n
        local q=route and route[k+1] or {x=from.x+(to.x-from.x)*f,y=from.y+(to.y-from.y)*f,z=from.z+(to.z-from.z)*f}
        if k>0 and jumpLevel then
            local g=patrol_hit(obs,q,jumpLevel,nearby) or patrol_leg_hit(legs,q)
            if g then return false,g end
        end
        for _,a in ipairs(danger) do
            if (a.p.x-q.x)^2+(a.p.y-q.y)^2<a.r2 and math.abs(a.p.z-q.z)<=10 then return false,a.g end
        end
    end
    return true
end
local function dist3(a,b) return math.sqrt((a.x-b.x)^2+(a.y-b.y)^2+(a.z-b.z)^2) end
-- A sphere of radius r around p cut by the horizontal plane at height z.
local function floor_radius(p,r,z)
    local dz=math.abs(p.z-z)
    if dz>=r then return end
    return math.sqrt(r*r-dz*dz)
end
local function plan_aggro(npc,level)
    local l=npc.levelKnown==true and number(npc.level) and npc.level or level
    return math.min(45,math.max(5,M.plan_tuning.aggro_base+(l-level)))+M.plan_tuning.aggro_margin
end
-- A boss pull is a leader plan with its own stages: wait for the boss (and an
-- optional patrol point) and a rested party, order an optional crowd control
-- on a named add by party message and wait for it to land, then give the
-- ordinary forced engage order, whose approach walks the tank to the boss
-- (keeping clear of other packs but not of the boss's own).
--   {task="boss_pull",id=...,entry=11488,
--    control={entry=14308,technique="polymorph"},near={x=80,y=546.5,yards=35}}
local function boss_request(v)
    local T=M.plan_tuning
    if not key_task_id(v.id) or #v.id>32 or not uint32(v.entry) or v.entry==0 or not state.observed then return end
    local a=state.observed.anchor
    if not a then return nil,"anchor_not_witnessed" end
    local p={id=v.id,kind="boss_pull",entry=v.entry,stage="boss_wait",serial=0,pulls=0,attempts={},skipped={},history={},exclude={},
        sessionId=a.sessionId,selfGuid=a.selfGuid,visitId=a.visitId,mapId=a.mapId,anchor={x=a.x,y=a.y,z=a.z}}
    -- Optional exact creature, for an entry several creatures share.
    if v.targetGuid~=nil then
        if not guid(v.targetGuid) then return end
        p.bossGuid=v.targetGuid
    end
    if v.control~=nil then
        local c=v.control
        if type(c)~="table" or not uint32(c.entry) or c.entry==0 or not key_task_id(c.technique) or #c.technique>24 then return end
        p.control={entry=c.entry,technique=c.technique}
    end
    if v.near~=nil then
        local n=v.near
        if type(n)~="table" or not number(n.x) or not number(n.y) or not number(n.yards) or n.yards<=0 or n.yards>200 then return end
        p.near={x=n.x,y=n.y,yards=n.yards}
    end
    return p
end
function plan_request(v)
    local T=M.plan_tuning
    if v.task=="boss_pull" then return boss_request(v) end
    if not key_task_id(v.id) or #v.id>32 or not uint32(v.spellId) or not state.observed then return end
    local a=state.observed.anchor
    if not a then return nil,"anchor_not_witnessed" end
    local p={id=v.id,kind=v.task,spellId=v.spellId,stage="gather",serial=0,pulls=0,attempts={},skipped={},history={},
        sessionId=a.sessionId,selfGuid=a.selfGuid,visitId=a.visitId,mapId=a.mapId,anchor={x=a.x,y=a.y,z=a.z},
        icon=v.markIcon==nil and T.mark_icon or v.markIcon,responseYards=v.responseYards or T.response_yards,exclude={},
        settleMs=v.settleMs==nil and T.settle_ms or v.settleMs,dryRun=v.dryRun==true or nil,
        bossUnseenMs=v.bossUnseenMs==nil and T.boss_unseen_ms or v.bossUnseenMs}
    if not number(p.bossUnseenMs) or p.bossUnseenMs<1 or p.bossUnseenMs>120000 then return end
    -- Anchors the party actually reached (the cleared area), oldest first.
    p.anchors={{x=a.x,y=a.y,z=a.z}}
    if p.icon~=0 and not (uint32(p.icon) and p.icon<=8) or not number(p.responseYards) or p.responseYards<=0 or p.responseYards>40 or
       not number(p.settleMs) or p.settleMs<0 or p.settleMs>10000 then return end
    if v.excludeEntries~=nil then
        if type(v.excludeEntries)~="table" or #v.excludeEntries>32 then return end
        for _,e in ipairs(v.excludeEntries) do if not uint32(e) then return end;p.exclude[#p.exclude+1]=e end
    end
    if v.task=="party_pull" then
        if not guid(v.targetGuid) or v.targetGuid==a.selfGuid then return end
        p.targetGuid=v.targetGuid;p.maxPulls=1
    else
        p.areaYards=v.areaYards or T.area_yards;p.maxPulls=v.maxPulls or T.max_pulls
        p.maxAdvances=v.maxAdvances or 0;p.advances=0;p.frontierSkipped={}
        if not number(p.areaYards) or p.areaYards<=0 or p.areaYards>150 or not uint32(p.maxPulls) or
           not number(p.maxAdvances) or p.maxAdvances<0 or p.maxAdvances%1~=0 or p.maxAdvances>20 then return end
    end
    return p
end
-- Refusals a body off the ground mesh draws (offmesh_step), counted per plan
-- as they are noted, since the history keeps only the latest entries.
-- Grommash, review of 975: only the route reader's start-ground refusal
-- (pkg/buddynav errOutsideGroundPolygon / errNoGroundPolygon at "start:"),
-- by exact text, since policy Lua has no string methods; a destination,
-- partial or ledge refusal is not evidence. A confirmed route read or a
-- pull's contact resets the count.
local offmesh_errors={}
for _,prefix in ipairs({"","complete recovery corridor: ","client navmesh planner: ","ground access at ",
                        "find navigation path: ","client navmesh planner: find navigation path: "}) do
    for _,e in ipairs({"start: sample is outside ground polygon","start: no nearby ground polygon"}) do
        offmesh_errors[prefix..e]=true
        offmesh_errors["rpc error: code = FailedPrecondition desc = "..prefix..e]=true
    end
end
local function plan_note(plan,entry)
    if offmesh_errors[entry.routeError] or offmesh_errors[entry.error] or offmesh_errors[entry.reason] then
        plan.offMeshEvidence=(plan.offMeshEvidence or 0)+1
    elseif entry.event=="advance_route" or entry.event=="anchor_advanced" or entry.contact==true or
           entry.reason=="offmesh_step_observed" or entry.event=="floor_survey" and entry.error==nil then
        plan.offMeshEvidence=nil
    end
    -- A published pack fault ends with a kill, an anchor move or the pack's
    -- target pulled (Grommash, review of 958).
    local pf=state.packFault
    if type(pf)=="table" and (entry.event=="pull_done" and entry.targetDead==true or entry.event=="anchor_advanced" or
       entry.event=="anchor_back_to_fight" or entry.event=="pull_planned" and entry.targetGuid==pf.targetGuid or
       entry.event=="boss_step_started" and entry.targetGuid==pf.targetGuid) then state.packFault=nil end
    entry.pull=plan.pulls
    local h=plan.history;h[#h+1]=entry
    if #h>M.plan_tuning.history then
        local kept={}
        for i=#h-M.plan_tuning.history+1,#h do kept[#kept+1]=h[i] end
        plan.history=kept
    end
end
-- Wrath NO_AMMO (75) describes this shot, not its geometry. The spell
-- module has already correlated the receipt with the exact issued request.
-- Start the bound here, before a walk home or an intervening resupply.
function M.shot_result(plan,task,event)
    local now=(event.clock or {}).monotonicMs
    if plan.kind~="clear_area" or plan.child~=task.id or not number(now) or
       task.spellId~=plan.spellId or task.targetGuid~=(plan.current or {}).targetGuid or
       task.sessionId~=plan.sessionId or task.selfGuid~=plan.selfGuid or task.visitId~=plan.visitId or
       event.receipt.outcome~="failed" or (event.receipt.payload or {}).server_failure~=75 then return end
    local cast=spell_request.request_status(task.childId)
    local r=cast and cast.receipt
    if r and cast.id=="ranged:"..task.id and cast.spellId==plan.spellId and
       r.actionId==event.receipt.action_id and r.targetGuid==task.targetGuid and
       r.outcome=="failed" and r.phase=="server_rejected_no_replay" and r.serverFailure==75 and
       r.transportWritten==true and r.transportOutcomeUnknown==false and
       r.correlationAmbiguous==false and r.serverCastGo==false and r.effectObserved==false then
        task.ammoRefusal=true
        plan.noAmmoAt=now
        plan.supplyAlert={reason="NO_AMMO",serverFailure=75,actionId=r.actionId,
            spellId=task.spellId,targetGuid=task.targetGuid,observedAtMs=now,
            ammoRevision=plan.ammoRevision,inventoryRevision=plan.supplyRevision}
        plan_note(plan,{event="pull_ammunition_unavailable",targetGuid=task.targetGuid,
            spellId=task.spellId,actionId=r.actionId,serverFailure=75})
    end
end
-- The innermost active plan: a clear_area's boss step runs as its sub plan.
local function plan_top(plan)
    while plan and plan.sub do plan=plan.sub end
    return plan
end
-- A boss step's engage order or boss script must not outlive it.
local function boss_step_release(p,obs)
    if not encounter_commands or not p then return end
    local seq=state.observed and state.observed.sequence
    if p.kind=="boss_pull" and p.current and p.current.engagedAt and not p.released then
        p.released=true
        encounter_commands.on_event({kind="command",sequence=seq,value={task="engage",id=p.id,cancel=true}},obs)
    elseif p.kind=="boss_script" and p.started and not p.released then
        p.released=true
        encounter_commands.on_event({kind="command",sequence=seq,value={task="boss_script",id=p.id,cancel=true}},obs)
    end
end
-- Khadgar, DMW 16 Dec 15:06-15:20: drive2 cancels a plan after 5 min with
-- no pull, and each new plan started in the ledge pocket with empty skips:
-- it re-failed the same ~8 unreachable packs and never lived to see "all
-- skipped", so it never advanced out. What a plan learned at its anchor is
-- kept in state for later plans on this map. Keyed to the map, not the visit:
-- drive2 relogs the tank after two idle plans, and a relog starts a new
-- visitId in the same instance. unreachable_memory_ms bounds it, and after
-- an instance reset the creature guids differ.
-- * state.unreachable: each target it skipped, with the anchor it was
--   skipped from. A later plan at that anchor (within gather_yards) starts
--   with it skipped. An entry lapses once an advance has been tried after
--   it (state.lastAdvanceTriedAt) or after unreachable_memory_ms.
-- * state.deadAnchors: an anchor where a plan ran dead_anchor_ms with no
--   pull, no advance and no way back, with nothing left to pull there
--   (no target, every one skipped) for that long. A later plan starting there advances
--   first; the way back never picks it.
local function memory_live(e,now)
    if type(e)~="table" or not number(e.at) then return false end
    if number(now) and (now<e.at or now-e.at>=(M.plan_tuning.unreachable_memory_ms or 1200000)) then return false end
    if number(state.lastAdvanceTriedAt) and state.lastAdvanceTriedAt>e.at then return false end
    return true
end
local function remember_unreachable(plan)
    local now=number(plan.lastNow) and plan.lastNow or number(state.clockMs) and state.clockMs
    if plan.kind~="clear_area" or not now or not plan.anchor or not plan.mapId then return end
    local book=type(state.unreachable)=="table" and state.unreachable or {}
    local kept,n={},0
    for g,e in pairs(book) do if memory_live(e,now) then kept[g]=e;n=n+1 end end
    for g,why in pairs(plan.skipped or {}) do
        if n<32 and not kept[g] then
            kept[g]={mapId=plan.mapId,visitId=plan.visitId,x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,at=now,reason=why};n=n+1
        end
    end
    state.unreachable=kept
    if (plan.pulls or 0)==0 and (plan.advances or 0)==0 and not plan.anchorBack and number(plan.noTargetSince) and
       now-plan.noTargetSince>=(M.plan_tuning.dead_anchor_ms or 120000) then
        local list={}
        for _,e in ipairs(type(state.deadAnchors)=="table" and state.deadAnchors or {}) do
            if memory_live(e,now) and not near(e,plan.anchor,M.plan_tuning.gather_yards) then list[#list+1]=e end
        end
        list[#list+1]={mapId=plan.mapId,visitId=plan.visitId,x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,at=now}
        while #list>8 do local k2={};for i=2,#list do k2[#k2+1]=list[i] end;list=k2 end
        state.deadAnchors=list
    end
end
local function dead_anchor_at(plan,q,now)
    for _,e in ipairs(type(state.deadAnchors)=="table" and state.deadAnchors or {}) do
        if e.mapId==plan.mapId and memory_live(e,now) and near(e,q,M.plan_tuning.gather_yards) then return e end
    end
end
-- Ending a sub plan pops it: its parent reads the result and resumes.
local function plan_end(plan,reason)
    plan.result=reason;plan.stage="ended"
    local parent=state.plan
    while parent and parent.sub and parent.sub~=plan do parent=parent.sub end
    if parent and parent~=plan and parent.sub==plan then
        parent.sub=nil
        parent.subResult={id=plan.id,kind=plan.kind,reason=reason,entry=plan.entry,script=plan.script,
            targetGuid=plan.bossGuid or plan.targetGuid or plan.current and plan.current.targetGuid,patrolDue=plan.patrolDue,
            wayBlocker=plan.wayBlocker}
        return
    end
    -- A parent that ends first never leaves its step's orders behind.
    local sub=plan.sub
    while sub do boss_step_release(sub);sub=sub.sub end
    plan.sub=nil
    remember_unreachable(plan)
    state.lastPlan=plan;state.plan=nil
end
-- An owner's cancel (or travel order) ends the whole chain: each plan sends
-- its own abort, cancels its own child and withdraws its own orders.
function owner_end_chain(reason,cancel_children)
    local p=state.plan
    local group=p and p.runGroup
    while p do
        p.abortReason=reason;p.stage="end";p.ownerEnded=reason
        -- An unsubmitted proposal is not a reservation. Only an abort
        -- for a previously announced pull may leave the ending run.
        if group then p.pendingSignal=nil;p.abortGroup=group end
        if p.current and p.current.announced and p.current.pullId then
            p.pendingSignal={capability="send_party_message",fields={body="abort|"..p.current.pullId},pullTeam=p.current.pullTeam}
        end
        if cancel_children and p.child then M.on_event({kind="command",value={task="cancel_task",id=p.child}}) end
        boss_step_release(p)
        p=p.sub
    end
end
function plan_owns_child(id_)
    local p=state.plan
    while p do if p.child==id_ then return true end;p=p.sub end
end
local function excluded(plan,npc)
    for _,e in ipairs(plan.exclude) do if npc.entry==e or npc.templateEntry==e then return true end end
end
local function party_fighting(obs)
    if (obs.players or {})[obs.selfGuid] and obs.players[obs.selfGuid].inCombat==true then return true end
    for _,npc in pairs(obs.targets or {}) do if npc.engaged==true and alive(npc) then return true end end
    local group=(obs.party or {}).group or {}
    for _,m in ipairs(group.inGroup==true and group.members or {}) do
        local q=(obs.players or {})[m.guid]
        if q and q.present==true and q.combatKnown==true and q.inCombat==true then return true end
    end
end
-- Invalidate even on an observation batched between decisions. Only this
-- skip has a sighting scope. An unrelated refusal keeps its own lifetime.
function M.reset_cap(plan)
    local c=plan.capped
    if c and plan.frontierSkipped[c.guid]=="repeated_capped_advance" then plan.frontierSkipped[c.guid]=nil end
    for g in pairs(c and c.stale or {}) do
        if plan.frontierSkipped[g]=="repeated_capped_advance" then plan.frontierSkipped[g]=nil end
    end
    plan.capped=nil;plan.capWalk=nil
end
function M.cap_observe(plan,obs)
    local c=plan.capWalk or plan.capped
    local targets=obs.targets or {}
    local n=targets[c.guid]
    local age=n and tonumber(n.positionAgeMs)
    if party_fighting(obs) or n and (not alive(n) or n.positionRevision~=c.revision or
       not near(position(n,obs.mapId),c.goal,.1) or c.age and (not age or age<c.age)) then
        M.reset_cap(plan)
        return
    end
    -- Check every observation, including those between decisions. The
    -- elapsed age belongs to the latest sample of each original sighting.
    if age then c.age=age end
    for g,old in pairs(c.stale or {}) do
        local other=targets[g]
        if other then
            if M.same_old_cap(old,other,obs.mapId) then
                old.age=tonumber(other.positionAgeMs)
            else
                c.stale[g]=nil
                if plan.frontierSkipped[g]=="repeated_capped_advance" then plan.frontierSkipped[g]=nil end
            end
        end
    end
end
-- Joel, 15 Dec: "As soon as combat ends you start a timer. If it hits 60
-- seconds and you aren't attacking the next thing, you fucked up." One idle
-- clock for the whole plan (Grommash, review of 870): started at plan start
-- or combat end, restarted by the plan's own shot, stopped while the party
-- fights. Every wait ends idle_reserve_ms before the budget so the next action
-- still lands inside it.
-- Grommash, review of 900: the clock is kept in state, keyed by visit and
-- map, and runs whether a plan exists or not, so a rebuilt plan does not
-- restart the 30 s rest cap or the 60 s budget. plan.idleSince mirrors it.
local function plan_idle_clock(obs,frame,in_combat)
    local plan=state.plan
    local now=frame.clock and frame.clock.monotonicMs
    if not number(now) then return end
    if in_combat or party_fighting(obs) then
        if plan then M.reset_cap(plan) end
        state.idle=nil
        if state.explored then state.explored.floorMisses=0 end
        if plan then plan.idleSince=nil;plan.floorDetours=nil end
        return
    end
    -- Keyed by map, not visit: drive2's tank relog starts a new visit in the
    -- same instance, and must not restart Joel's clock (Khadgar, 17:19).
    -- Leaving the map clears it (the observation handler), so a fresh copy
    -- starts fresh.
    local k=state.idle
    if type(k)~="table" or k.mapId~=obs.mapId or not number(k.since) then
        state.idle={visitId=obs.visitId,mapId=obs.mapId,since=now,at=now,idleMs=0};k=state.idle
    end
    -- Grommash, review of 953: a restored session's clock starts again near
    -- zero, so a carried start would be ahead of now (idle about -1 h, the
    -- ladder off). A clock that went backwards resumes from the idle time
    -- already counted.
    if not number(k.at) or now<k.at or k.since>now then
        local since=k.since
        k.since=now-(number(k.idleMs) and math.max(k.idleMs,0) or 0)
        -- The same idle period keeps its recovery attempts after a relog.
        if type(state.ladder)=="table" and state.ladder.since==since then state.ladder.since=k.since end
    end
    k.at=now;k.idleMs=now-k.since
    if plan then plan.idleSince=k.since end
end
local function idle_left_ms(now)
    local plan=state.plan;local T=M.plan_tuning
    if not plan or not number(plan.idleSince) or not number(now) then return math.huge end
    return plan.idleSince+(T.idle_budget_ms or 60000)-(T.idle_reserve_ms or 15000)-now
end
-- Who is not ready: away from the anchor, dead, fighting or not rested.
local function plan_unready(plan,obs)
    local group=(obs.party or {}).group or {}
    -- An unknown group (the observation was unavailable this tick) is not a
    -- fact about leadership: wait for the next one (DMW 15 Dec 12:17, load
    -- ~160, two plans ended not_party_leader while Joel led the party).
    if group.known~=true then return "party_unknown" end
    if group.inGroup~=true or group.leaderGuid~=obs.selfGuid then return "not_party_leader" end
    for _,m in ipairs(group.members or {}) do
        local q=m.online~=false and (obs.players or {})[m.guid]
        if m.online~=false and (not q or q.present~=true) then return m.guid,"unobserved" end
        local p=q and position(q,obs.mapId)
        -- A body observed dead cannot walk to the anchor: its corpse lies
        -- where it fell. It still holds the pull (ambush_unready names it
        -- not_rested), where a healer's rezblock can be acted on.
        local dead=q and q.aliveKnown==true and q.alive~=true
        if q and q.present==true and not dead then
            if not p or not near(p,plan.anchor,M.plan_tuning.gather_yards) then return m.guid,"away_from_anchor" end
        end
    end
    local who=ambush_unready(obs)
    if who then return who,"not_rested" end
end
-- The early fallback must still be for the party that held this pull.
function M.pull_team(obs)
    local g=(obs.party or {}).group or {}
    if g.known~=true or g.inGroup~=true or g.leaderGuid~=obs.selfGuid or not guid(g.groupGuid) then return end
    local ids,seen={},{}
    for _,m in ipairs(g.members or {}) do
        if not guid(m.guid) or seen[m.guid] then return end
        seen[m.guid]=true
        local i=#ids+1
        while i>1 and ids[i-1]>m.guid do ids[i]=ids[i-1];i=i-1 end
        ids[i]=m.guid
    end
    if not seen[obs.selfGuid] then return end
    local key=g.groupGuid
    for _,g in ipairs(ids) do key=key..":"..g end
    return key
end
function M.fallback_ready(plan,obs,deployed)
    if party_fighting(obs) or ambush_unready(obs) then return false end
    for _,m in ipairs(obs.party.group.members or {}) do
        local q=(obs.players or {})[m.guid]
        if m.online~=true or not alive(q) or q.mapKnown~=true or q.mapId~=obs.mapId or
           q.healthKnown==true and q.health==0 then return false end
        if not (deployed and m.guid==obs.selfGuid) and
           not near(position(q,obs.mapId),plan.anchor,M.plan_tuning.gather_yards) then return false end
    end
    return true
end
local function shot_range(plan,obs,npc)
    local self=(obs.players or {})[obs.selfGuid] or {}
    local rank=(obs.spells or {})[tostring(plan.spellId)] or {}
    local reach=(number(self.combatReach) and self.combatReach or 1.5)+(number(npc.combatReach) and npc.combatReach or 1.5)
    return (number(rank.maxRange) and rank.maxRange>0 and rank.maxRange or 30)+reach-M.plan_tuning.shot_margin
end
-- A received movement path can outlive its duration with the old position
-- still at the path's start. Neither endpoint is a new position observation.
-- If one shot cannot cover both, prefer another observed target. This filter
-- is only for planning ordinary pulls. Keep the original danger observations.
local function old_path_origin(plan,obs,npc)
    local t=npc and npc.trajectory
    if plan.kind~="clear_area" or plan.targetGuid or type(t)~="table" or not guid(npc.positionRevision) or
       t.known~=true or t.linearPathKnown~=true or t.destinationKnown~=true or t.cyclic==true or t.transportRelative==true or
       t.stopped==true or (t.flags or 0)~=0 or type(t.linearPath)~="table" or not uint32(t.nodeCount) or
       #t.linearPath~=t.nodeCount+1 or not uint32(t.durationMs) then return false end
    local age,pose=tonumber(t.ageMs),tonumber(npc.positionAgeMs)
    if not number(age) or not number(pose) or age<t.durationMs or math.abs(age-pose)>2 then return false end
    local p=position(npc,obs.mapId)
    local first,last=t.linearPath[1],t.linearPath[#t.linearPath]
    local dest={x=t.destinationX,y=t.destinationY,z=t.destinationZ}
    if type(first)~="table" or type(last)~="table" or not number(first.x) or not number(first.y) or not number(first.z) or
       not number(last.x) or not number(last.y) or not number(last.z) or not number(dest.x) or not number(dest.y) or
       not number(dest.z) or not near(p,first,.01) or not near(last,dest,.01) then return false end
    return dist3(p,dest)>2*shot_range(plan,obs,npc)
end
local patrol_ambush
local function choose_target(plan,obs)
    local T=M.plan_tuning
    if plan.targetGuid then
        local npc=(obs.targets or {})[plan.targetGuid]
        if npc and npc.present==true and npc.aliveKnown==true and npc.alive==false then return nil,"target_dead" end
        if not alive(npc) or not position(npc,obs.mapId) then return nil,"target_not_observed" end
        return plan.targetGuid
    end
    -- Khadgar, 16 Dec: an unsafe way is a different action, not a wait. A
    -- pack a refused walk named (boss_way_blocked, intercept_no_safe_way) is
    -- pulled from this anchor first; then the way is open.
    if plan.wayBlocker and not old_path_origin(plan,obs,(obs.targets or {})[plan.wayBlocker]) then
        local g=plan.wayBlocker;local npc=(obs.targets or {})[g]
        if alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
           npc.engaged~=true and not plan.skipped[g] and not excluded(plan,npc) and position(npc,obs.mapId) then return g end
        plan.wayBlocker=nil
    end
    local best,bestd
    -- Joel, DMW 15 Dec: patrols first. A live patroller whose observed loop
    -- comes into shot range of this anchor is ambushed before anything else:
    -- with the patrols dead the standing packs are pulled at leisure, and no
    -- standing pull is cut off by a patrol walking into it. Its own walk
    -- decides when it is in range, wherever it is on the loop now.
    if T.patrols_first~=false then
        for g,npc in pairs(obs.targets or {}) do
            local p=alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
                npc.engaged~=true and not plan.skipped[g] and not excluded(plan,npc) and position(npc,obs.mapId)
            if p and patrol_ambush(plan,obs,g) then
                local d=dist3(p,plan.anchor)
                if not bestd or d<bestd then best,bestd=g,d end
            end
        end
        if best then return best end
    end
    -- A patrol that kept a body pull waiting (patrol_never_passes) is pulled
    -- before anything else.
    if plan.pullFirst and not old_path_origin(plan,obs,(obs.targets or {})[plan.pullFirst]) then
        local g=plan.pullFirst;local npc=(obs.targets or {})[g]
        if alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
           npc.engaged~=true and not excluded(plan,npc) and position(npc,obs.mapId) and not plan.skipped[g] then return g end
        plan_note(plan,{event="pull_first_dropped",targetGuid=g,present=npc and npc.present,alive=npc and alive(npc) or nil,
            engaged=npc and npc.engaged,excluded=npc and excluded(plan,npc) or nil})
        -- Unseen rather than dead: it stops holding the blocked pull too.
        if not (npc and npc.present==true and npc.aliveKnown==true and npc.alive==false) then
            plan.patrolPassed=plan.patrolPassed or {};plan.patrolPassed[g]=true
            plan_note(plan,{event="pull_first_unseen_passed",targetGuid=g,reason="not_observed"})
        end
        plan.pullFirst=nil
    end
    for g,npc in pairs(obs.targets or {}) do
        local p=alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
            npc.engaged~=true and not plan.skipped[g] and not excluded(plan,npc) and position(npc,obs.mapId)
        if p and not old_path_origin(plan,obs,npc) then
            local d=dist3(p,plan.anchor)
            local inArea=d<=plan.areaYards
            -- Short of rest: fewer pack mates first, then the nearest.
            if inArea and plan.restShort then
                for o,other in pairs(obs.targets or {}) do
                    local q=o~=g and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
                    if q and dist3(q,p)<=T.pack_yards then d=d+1000 end
                end
            end
            if inArea and (not bestd or d<bestd) then best,bestd=g,d end
        end
    end
    -- An observed creature blocking the walk toward the frontier is pulled
    -- from this anchor, wherever it stands.
    if not best and plan.frontierPull and not old_path_origin(plan,obs,(obs.targets or {})[plan.frontierPull]) then
        local g=plan.frontierPull;local npc=(obs.targets or {})[g]
        if alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
           npc.engaged~=true and not plan.skipped[g] and not excluded(plan,npc) and position(npc,obs.mapId) then return g end
        plan.frontierPull=nil
    end
    if not best then return nil,"no_observed_target_in_area" end
    return best
end
-- Advance: the nearest observed hostile on the anchor's floor, then the longest
-- straight lane toward it whose every sample stays outside each observed
-- creature's aggro range plus advance_clear_yards. Candidates along that lane,
-- farthest first, go to a floor survey; nothing here moves the body.
local function remember_anchor(plan,q,floorMiss)
    local list=type(plan.anchors)=="table" and plan.anchors or {}
    list[#list+1]={x=q.x,y=q.y,z=q.z}
    local cap=M.plan_tuning.max_known_anchors
    if #list>cap then
        -- The plan's own start stays: it is where the owner began.
        local kept={list[1]}
        for i=#list-cap+2,#list do kept[#kept+1]=list[i] end
        list=kept
    end
    plan.anchors=list
    -- Every anchor reached on this visit, across plans: where the party has
    -- already been, for exploring when nothing is observed.
    local seen=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored or
        {mapId=plan.mapId,points={}}
    seen.floorMisses=floorMiss and math.min(2,(seen.floorMisses or 0)+1) or 0
    plan.floorDetours=nil
    seen.points=type(seen.points)=="table" and seen.points or {}
    seen.points[#seen.points+1]={x=q.x,y=q.y,z=q.z}
    if #seen.points>64 then local kept={};for i=#seen.points-63,#seen.points do kept[#kept+1]=seen.points[i] end;seen.points=kept end
    state.explored=seen
end
-- Joel, 15 Dec: companions never stop. With nothing observed to pull or
-- advance toward, the clear explores: a point explore_yards away on the
-- anchor's floor, in the direction farthest from everywhere the party has
-- been on this visit. A goal the route planner refuses is not tried again.
local function explore_goal(plan,obs)
    local T=M.plan_tuning;local a=plan.anchor
    if not a or (plan.explores or 0)>=(T.explore_max or 12) then return end
    local been={{x=a.x,y=a.y}}
    local mem=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored or {}
    local seen=type(mem.points)=="table" and mem.points or {}
    for _,q in ipairs(seen) do been[#been+1]=q end
    local arrival=type(mem.arrival)=="table" and mem.arrival or nil
    for _,q in ipairs(plan.anchors or {}) do been[#been+1]=q end
    local best,score
    for k=0,(T.explore_directions or 12)-1 do
        local ang=6.283185307179586*k/(T.explore_directions or 12)
        local q={x=a.x+math.cos(ang)*(T.explore_yards or 60),y=a.y+math.sin(ang)*(T.explore_yards or 60),z=a.z}
        local tried=false
        for _,t in ipairs(plan.exploreTried or {}) do if flat(t,q)<10 then tried=true;break end end
        -- Tried by an earlier plan on this visit (Khadgar, 17 Dec).
        for _,t in ipairs(type(mem.tried)=="table" and mem.tried or {}) do if flat(t,q)<10 then tried=true;break end end
        -- Never toward the entrance: no goal within explore_entry_yards of
        -- the arrival point.
        if arrival and entrance_side(arrival,q) then tried=true end
        if not tried then
            local d
            for _,b in ipairs(been) do local e=flat(b,q);if not d or e<d then d=e end end
            -- Ties (all 12 directions from the entry anchor) go away from
            -- the arrival point.
            if arrival and number(arrival.fx) then d=d+.01*((q.x-arrival.x)*arrival.fx+(q.y-arrival.y)*arrival.fy) end
            if not score or d>score then best,score=q,d end
        end
    end
    if best then return best end
    -- Khadgar, 17 Dec: the anchor's ring exhausted is not explored out.
    -- Explore from the frontier: rings of explore_yards and twice that around
    -- every point the party reached on this visit, farthest from the arrival
    -- point first, for a goal at least explore_new_yards from everywhere the
    -- party has been.
    local ny=T.explore_new_yards or 30
    local centers={a}
    for _,q in ipairs(seen) do if number(q.x) and number(q.y) then centers[#centers+1]=q end end
    local ref=arrival or a
    for i=2,#centers do
        local c=centers[i];local j=i-1
        while j>=1 and flat(centers[j],ref)<flat(c,ref) do centers[j+1]=centers[j];j=j-1 end
        centers[j+1]=c
    end
    local tried=type(mem.tried)=="table" and mem.tried or {}
    for _,c in ipairs(centers) do
        for _,r in ipairs({T.explore_yards or 60,2*(T.explore_yards or 60)}) do
            for k=0,(T.explore_directions or 12)-1 do
                local ang=6.283185307179586*k/(T.explore_directions or 12)
                local q={x=c.x+math.cos(ang)*r,y=c.y+math.sin(ang)*r,z=number(c.z) and c.z or a.z}
                local skip=arrival and entrance_side(arrival,q)
                for _,t in ipairs(plan.exploreTried or {}) do if flat(t,q)<10 then skip=true;break end end
                for _,t in ipairs(tried) do if flat(t,q)<10 then skip=true;break end end
                if not skip then
                    local d
                    for _,b in ipairs(been) do local e=flat(b,q);if not d or e<d then d=e end end
                    if d>=ny and (not score or d>score) then best,score=q,d end
                end
            end
            if best then best.frontier=true;return best end
        end
    end
end
-- Khadgar, 17 Dec: with nothing observed, the nearest enemy remembered alive
-- on this visit (explore_observe), before exploring. Each is walked toward at
-- most remembered_tries times a map visit (a long way is several advances).
local function remembered_goal(plan,obs)
    local T=M.plan_tuning;local a=plan.anchor
    local mem=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored
    if not a or not mem or type(mem.enemies)~="table" or T.explore_when_empty==false or
       (plan.explores or 0)>=(T.explore_max or 12) then return end
    local best,bd,other
    for g,e in pairs(mem.enemies) do
        -- Only an enemy out of view: one in view is the frontier's to judge
        -- (and a skipped or refused one stays skipped).
        local seen=(obs.targets or {})[g]
        if number(e.x) and number(e.y) and number(e.z) and not excluded(plan,e) and not (plan.skipped or {})[g] and
           not (plan.frontierSkipped or {})[g] and not (seen and seen.present==true) and
           (number(e.tries) and e.tries or 0)<(T.remembered_tries or 3) then
            local different=math.abs(e.z-a.z)>T.advance_floor_yards
            local d=dist3(e,a)
            if (not different or T.advance_other_floors==true) and (not bd or d<bd or d==bd and g<best) then
                best,bd,other=g,d,different
            end
        end
    end
    if best then
        local e=mem.enemies[best]
        return best,{x=e.x,y=e.y,z=e.z},other
    end
end
-- The nearest anchor this plan's party already reached (or its start) that is
-- outside every observed patrol zone and not a blocked anchor.
local function patrol_safe_anchor(plan,obs,level)
    local T=M.plan_tuning
    local known={}
    for _,q in ipairs(type(plan.anchors)=="table" and plan.anchors or {}) do known[#known+1]=q end
    if plan.prevAnchor then known[#known+1]=plan.prevAnchor end
    for _,h in ipairs(plan.history or {}) do if h.event=="anchor_advanced" and type(h.from)=="table" then known[#known+1]=h.from end end
    local best,bestd
    for _,q in ipairs(known) do
        local blocked=flat(q,plan.anchor)<T.home_yards or M.rejected_origin(plan,q)
        for _,b in ipairs(plan.blockedAnchors or {}) do if flat(b,q)<T.blocked_anchor_yards then blocked=true end end
        if not blocked and number(q.x) and number(q.y) and number(q.z) and not patrol_hit(obs,q,level) then
            local d=dist3(q,plan.anchor)
            if not bestd or d<bestd then best,bestd=q,d end
        end
    end
    return best and {x=best.x,y=best.y,z=best.z} or nil
end
-- A requested living objective competes on the same terms as a scripted
-- boss or a configured objective. This only ranks fresh route reads.
function M.requested_entry(requested,entry)
    for _,e in ipairs(requested or {}) do if e==entry then return true end end
end
local function frontier_objective(npc,mapId,requested)
    local e=uint32(npc.entry) and npc.entry or uint32(npc.templateEntry) and npc.templateEntry or nil
    if not e then return false end
    if M.requested_entry(requested,npc.entry) then return true end
    for _,o in ipairs(type(M.plan_tuning.objective_entries)=="table" and M.plan_tuning.objective_entries or {}) do
        if type(o)=="table" and o.entry==e and (o.mapId==nil or o.mapId==mapId) then return true end
    end
    local reg=M.boss_steps[e]
    if type(reg)=="table" and (reg.mapId==nil or reg.mapId==mapId) then return true end
    if encounter_commands and encounter_commands.boss_script_for and encounter_commands.boss_script_for(e,mapId) then return true end
    return false
end
function M.frontier_hostile(plan,obs,npc)
    return alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
        npc.engaged~=true and not excluded(plan,npc) and not old_path_origin(plan,obs,npc) and position(npc,obs.mapId)
end
local function frontier_candidate(plan,obs,g,npc)
    return not plan.frontierSkipped[g] and M.frontier_hostile(plan,obs,npc)
end
-- The frontier: the nearest observed live hostile, objectives first, then this
-- floor before other floors (other floors only with advance_other_floors; the
-- navmesh route decides whether a ramp or stair reaches it, and an unreachable
-- one is skipped like any other refused advance). Returns its guid, position,
-- whether it is on another floor, and its group (candidates within pack_yards).
-- A live patrol with no safe firing point now (it is far along its path):
-- ambush it from the anchor when its observed path passes within
-- patrol_ambush_yards. The ranged pull holds until the patrol is that close
-- and every other observed patroller is patrol_ambush_avoid_yards away, then
-- steps into shot range, shoots and returns.
function patrol_ambush(plan,obs,target)
    local T=M.plan_tuning;local b=state.patrols
    local book=type(b)=="table" and b.visitId==obs.visitId and b.mapId==obs.mapId and type(b.creatures)=="table" and b.creatures
    local row=book and book[target]
    if not is_patrol(row) then return end
    -- Khadgar, DMW 16 Dec 03:24: three ambushes on an Ironbark 153 yd out
    -- each timed out (it never came round within the child's bound). A
    -- patrol observed farther than patrol_ambush_max_yards from the anchor
    -- is not ambushed: it is pulled where it stands, or another target goes.
    local seen=(obs.targets or {})[target]
    local at=seen and seen.present==true and position(seen,obs.mapId)
    if at and flat(at,plan.anchor)>(T.patrol_ambush_max_yards or 100) then return end
    -- The path must pass within range more than once: a single close sample
    -- can be the creature chasing someone, not its route. DMW 15 Dec 07:14:
    -- a wanderer 60-71 yd out with one 35 yd sample held four plans in an
    -- ambush that never triggered.
    -- Walked samples and the server's route ahead (patrol_observe) both
    -- count, each reported apart. The route counts only from two or more
    -- distinct move packets.
    local function near(list)
        local n=0
        for _,s in ipairs(list) do
            if math.abs(s.z-plan.anchor.z)<=T.advance_floor_yards and flat(s,plan.anchor)<=T.patrol_ambush_yards then n=n+1 end
        end
        return n
    end
    local walked=near(row.samples)
    local r=type(row.route)=="table" and row.route
    local routed=(r and type(r.samples)=="table" and (tonumber(r.packets) or 0)>=(T.patrol_route_min_packets or 2)) and near(r.samples) or 0
    local passes=walked+routed
    if passes<(T.patrol_ambush_min_passes or 1) then return end
    local by=walked>0 and routed>0 and "both" or walked>0 and "walked" or "server_route"
    local avoid={}
    for g,other in pairs(book) do
        if g~=target and #avoid<8 and is_patrol(other) then avoid[#avoid+1]=g end
    end
    -- Joel, DMW 15 Dec 19:45: wait where the patrol's loop comes into shot
    -- range and fire as it walks toward you. The trigger was 40 yd with a
    -- 30 yd Shoot, and fired on a patroller walking away: the server refused
    -- the shot (code 47) and the pull never happened. Trigger inside the
    -- learned shot's observed max range, and only while it closes.
    local trigger=T.patrol_ambush_yards
    local sp=(obs.spells or {})[tostring(plan.spellId)]
    local maxr=type(sp)=="table" and number(sp.maxRange) and sp.maxRange
    if maxr and maxr>(T.ambush_range_margin or 3)+1 then trigger=math.min(trigger,maxr-(T.ambush_range_margin or 3)) end
    return {triggerYards=trigger,closing=true,avoidGuids=avoid,avoidYards=#avoid>0 and T.patrol_ambush_avoid_yards or nil,
            passesWalked=walked,passesRoute=routed,qualifiedBy=by}
end
-- Joel, DMW 15 Dec: "STOP MAKING RIGID ANCHORS ... I move dynamically."
-- Where to shoot an ambushed patroller from: step from the anchor toward the
-- nearest same-floor point of its observed loop until that point is
-- ambush_stand_yards away, then the anchor itself as the fallback point. The
-- walk out and back is the ranged pull's own navmesh-checked route.
local function ambush_points(plan,obs,target,ambush)
    local T=M.plan_tuning;local b=state.patrols
    local row=type(b)=="table" and type(b.creatures)=="table" and b.creatures[target]
    local stand=math.max(5,(ambush and ambush.triggerYards or 27)-(T.ambush_stand_margin or 5))
    local route=type(row)=="table" and type(row.route)=="table" and type(row.route.samples)=="table" and
        (tonumber(row.route.packets) or 0)>=(T.patrol_route_min_packets or 2) and row.route.samples or {}
    local best,bestd,src
    ambush.standSource="anchor"
    -- Keep the nearest stand without a refusal in one pass over the loop.
    -- If the loop already comes close enough, shoot from the anchor.
    for i,list in ipairs({type(row)=="table" and type(row.samples)=="table" and row.samples or {},route}) do
        for _,q in ipairs(list) do
            if math.abs(q.z-plan.anchor.z)<=T.advance_floor_yards then
                local d=flat(q,plan.anchor)
                if d<=stand+1 then return {{anchor=true}} end
                if d-stand<=lane_yards()-1 and (not bestd or d<bestd) then
                    local f=(d-stand)/d
                    local pt={x=plan.anchor.x+(q.x-plan.anchor.x)*f,y=plan.anchor.y+(q.y-plan.anchor.y)*f,z=plan.anchor.z}
                    local refused=false
                    for _,bad in ipairs(plan.badStands or {}) do
                        if near(bad,pt,T.bad_stand_yards or 3) then refused=true;break end
                    end
                    if not refused then best,bestd,src=pt,d,i==1 and "walked" or "server_route" end
                end
            end
        end
    end
    if not best then return {{anchor=true}} end
    ambush.standSource=src
    return {best,{anchor=true}}
end
local function plan_frontier(plan,obs)
    local T=M.plan_tuning;local best,bestr,bestd,bp
    for g,npc in pairs(obs.targets or {}) do
        local p=frontier_candidate(plan,obs,g,npc)
        local same=p and math.abs(p.z-plan.anchor.z)<=T.advance_floor_yards
        if p and (same or T.advance_other_floors==true) then
            local r=same and 1 or 2
            if T.frontier_prefer_objectives~=false and frontier_objective(npc,obs.mapId,plan.frontierEntries) then r=r-2 end
            local d=same and flat(p,plan.anchor) or dist3(p,plan.anchor)
            if not bestr or r<bestr or r==bestr and d<bestd then best,bestr,bestd,bp=g,r,d,p end
        end
    end
    if not best then return end
    local group={best}
    for g,npc in pairs(obs.targets or {}) do
        local p=g~=best and frontier_candidate(plan,obs,g,npc)
        if p and dist3(p,bp)<=T.pack_yards then group[#group+1]=g end
    end
    return best,bp,(bestr==0 or bestr==2) or nil,group
end
-- A creature the advance may pull first instead: observed, live, pullable.
local function frontier_blocker(plan,obs,g)
    local npc=g and (obs.targets or {})[g]
    return npc and alive(npc) and npc.attackable==true and npc.protected~=true and npc.factionTemplateHostileToSelf==true and
        npc.engaged~=true and not plan.skipped[g] and not excluded(plan,npc) and not old_path_origin(plan,obs,npc) and position(npc,obs.mapId) and true or false
end
-- A spot a straggler_revert blocked for later plans on this map is blocked
-- for straggler_block_ms (Khadgar, DMW 16 Dec 14:37: the 14:18 revert for a
-- healer whose own pose was stale blocked the one advance that left a dead
-- pocket, for every later plan). An entry is timed from when it is first
-- read if it carries no time; a clock that went back restarts it.
local function map_block_live(b)
    local now=number(state.clockMs) and state.clockMs
    if not now then return true end
    if not number(b.atMs) or b.atMs>now then b.atMs=now end
    return now-b.atMs<(M.plan_tuning.straggler_block_ms or 1200000)
end
-- DMW 16 Dec 13:59: the party stood beside a ledge step, already inside a
-- pack's radius across a wall and unaggroed; every route's first step was
-- refused, so no advance could leave. A creature whose radius the start
-- already lies in only refuses the points closer to it than the start.
-- Grommash, review of 939: the start was unaggroed because a wall broke line
-- of sight, not by distance alone. A route that lingers inside the radius
-- can step past the wall's end and pull. So an exempted point must be
-- leaving: never closer than the last exempted point of the same walk
-- (leaving[g], kept by the caller across the walk's points), and no farther
-- from the start than the radius itself. Any straight walk that keeps
-- leaving exits within that (at most sqrt(r^2-d0^2) <= r); a route that
-- slides along the inside of the radius does not, and is refused there.
local function advance_clear(obs,level,q,start,leaving,nearby)
    for g,other in pairs(obs.targets or {}) do
        local p=(not nearby or nearby[other]) and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
        local r=p and floor_radius(p,plan_aggro(other,level)+M.plan_tuning.advance_clear_yards,q.z)
        if r and flat(p,q)<r then
            local d0=start and flat(p,start)
            local last=leaving and leaving[g] or d0
            if not (d0 and d0<r and flat(p,q)>=last and flat(q,start)<=r) then return false,g end
            if leaving then leaving[g]=flat(p,q) end
        end
    end
    return true
end
local function advance_blocked(plan,q)
    if M.rejected_origin(plan,q) then return true end
    local yards=M.plan_tuning.blocked_anchor_yards
    for _,b in ipairs(plan.blockedAnchors or {}) do if flat(b,q)<yards then return true end end
    for _,b in ipairs(state.blockedAnchors or {}) do
        if b.mapId==plan.mapId and flat(b,q)<yards and map_block_live(b) then return true end
    end
end

-- West R3 alternated a capped same-floor walk with a missed climb.
-- The two different targets reset consecutive floor misses on every lap.
-- Require two returns, the same capped landing and unchanged target proof.
-- A new sighting, another advance or actual combat starts fresh.
-- West R3: the very next enemy had a different final destination but
-- walked back to within half a yard of the same spot. Compare only the
-- checked part we would actually walk. Store distance along the prefix
-- at each validated vertex (at most 256), independent of vertex density.
function M.cap_trace(points,to)
    local trace={}
    local length=0
    for i=1,to.index do
        local q=points[i]
        if i>1 then length=length+dist3(points[i-1],q) end
        trace[i]={x=q.x,y=q.y,z=q.z,s=length/to.walked}
    end
    return trace
end
-- Check all vertices in both directions. Between successive vertices
-- the difference is linear, so its maximum distance is at an endpoint.
-- Fixed samples can miss a short bend on the other side of an obstacle.
function M.cap_vertices(a,b)
    local j=2
    for _,p in ipairs(a) do
        while j<#b and b[j].s<p.s do j=j+1 end
        local q,r=b[j-1],b[j]
        local u=r.s>q.s and (p.s-q.s)/(r.s-q.s) or 0
        if not near(p,{x=q.x+(r.x-q.x)*u,y=q.y+(r.y-q.y)*u,z=q.z+(r.z-q.z)*u},1) then return false end
    end
    return true
end
function M.same_old_cap(old,n,map)
    return old and alive(n) and n.positionRevision==old.revision and
        (tonumber(n.positionAgeMs) or -1)>=old.age and near(position(n,map),old,.1)
end
-- A fallback can leave an exhausted anchor on the same floor. The
-- route reader then clips a leg back to it just outside the exclusion
-- radius. That last eligible point does not prove a new approach.
function M.observe_return(plan,obs)
    local r=plan.returnPocket
    local reset=party_fighting(obs) or not near(plan.anchor,r.back,M.plan_tuning.home_yards)
    for g,old in pairs(r.skips) do
        local n=(obs.targets or {})[g]
        if reset or not M.same_old_cap(old,n,obs.mapId) then
            if plan.frontierSkipped[g]=="abandoned_floor_return" then plan.frontierSkipped[g]=nil end
            r.skips[g]=nil
        else old.age=tonumber(n.positionAgeMs) end
    end
    if reset then plan.returnPocket=nil end
end
function M.abandoned_return(plan,obs,cur,leg,to,stop)
    local r,T=plan.returnPocket,M.plan_tuning
    if not r or stop or cur.explore or not cur.otherFloor or cur.floorContinuation or
       not guid(cur.targetGuid) or plan.advanceToward~=cur.targetGuid or party_fighting(obs) or
       leg.goalReached~=false or leg.unwalkedEdge or not near(plan.anchor,r.back,T.home_yards) or
       not near(leg.endpoint,r.from,T.blocked_anchor_yards) or to.index>=#leg.plannedPoints or
       flat(to,cur.goal)<=flat(plan.anchor,cur.goal) then return end
    local n=(obs.targets or {})[cur.targetGuid]
    local age=n and tonumber(n.positionAgeMs)
    local p=position(n,obs.mapId)
    if not alive(n) or not age or age<=M.tuning.contact_age_ms or not guid(n.positionRevision) or
       not near(p,cur.goal,.1) or math.abs(p.z-plan.anchor.z)<=T.advance_floor_yards then return end
    for _,q in ipairs(leg.plannedPoints) do
        if math.abs(q.z-plan.anchor.z)>T.advance_floor_yards then return end
    end
    p.age,p.revision=age,n.positionRevision
    r.skips[cur.targetGuid]=p
    return true
end
function M.same_cap_walk(prev,plan,obs,cur,leg,n,trace,to)
    if not prev or not prev.returned or not near(prev.from,plan.anchor,1) or not near(prev.to,to,1) or
       not number(prev.walked) or math.abs(to.walked-prev.walked)>1 or
       not prev.trace or #prev.trace<2 or not number(prev.trace[1].s) then return false end
    if not M.cap_vertices(trace,prev.trace) or not M.cap_vertices(prev.trace,trace) then return false end
    if prev.guid==cur.targetGuid then
        return prev.revision==n.positionRevision and near(prev.goal,cur.goal,.1) and
            near(prev.endpoint,leg.endpoint,1) and math.abs(prev.length-leg.pathLength)<=1
    end
    -- Each target gets a fresh route. A different destination beyond the
    -- cap matters only on a later leg. Require both old sightings first.
    local seen=prev.stale or {}
    if not M.same_old_cap(seen[prev.guid],obs.targets[prev.guid],obs.mapId) then return false end
    return M.same_old_cap(seen[cur.targetGuid],n,obs.mapId)
end
function M.repeated_cap(plan,obs,cur,leg,to,stop)
    plan.capWalk=nil
    if stop~="advance_yards" or cur.otherFloor or cur.explore or plan.targetGuid or
       math.abs(to.z-plan.anchor.z)>M.plan_tuning.advance_floor_yards then return end
    local n=(obs.targets or {})[cur.targetGuid]
    if not alive(n) or not guid(n.positionRevision) or not near(position(n,obs.mapId),cur.goal,.1) then return end
    local prev=plan.capped
    local trace=M.cap_trace(leg.plannedPoints,to)
    local again=M.same_cap_walk(prev,plan,obs,cur,leg,n,trace,to)
    if again and prev.twice then return true end
    local stale=again and prev.stale or {}
    if not again then
        for g,other in pairs(obs.targets or {}) do
            local age=tonumber(other.positionAgeMs)
            local q=age and age>=M.plan_tuning.idle_budget_ms and alive(other) and
                guid(other.positionRevision) and position(other,obs.mapId)
            if q and math.abs(q.z-plan.anchor.z)<=M.plan_tuning.advance_floor_yards then
                q.age=age;q.revision=other.positionRevision;stale[g]=q
            end
        end
    end
    plan.capWalk={from=plan.anchor,to=to,guid=cur.targetGuid,revision=n.positionRevision,goal=cur.goal,
        endpoint=leg.endpoint,length=leg.pathLength,walked=to.walked,trace=trace,
        age=tonumber(n.positionAgeMs),stale=stale,twice=again or nil}
end

-- A failed climb can send the next attempt back to the original anchor.
-- Reject only a freshly checked leg that repeats that round trip, not a
-- different detour or an advance that now gains a floor or closes the gap.
local function repeats_floor_leg(plan,obs,cur,to)
    local T=M.plan_tuning;local m=state.explored
    if not cur.otherFloor or math.abs(to.z-plan.anchor.z)>T.advance_floor_yards or
       not m or m.mapId~=plan.mapId or (m.floorMisses or 2)<2 then return false end
    local goal=position((obs.targets or {})[cur.targetGuid],obs.mapId) or cur.goal
    if flat(to,goal)<=flat(plan.anchor,goal)-T.min_advance_yards then return false end
    -- Older checkpoints only have reached positions. Require two complete
    -- round trips there. New observations count consecutive floor misses.
    local needed=m.floorMisses and 3 or 5
    local points=#(plan.anchors or {})>=needed and plan.anchors or m.points or {}
    for i=0,needed-1 do
        if not near(points[#points-i],i%2==0 and plan.anchor or to,T.home_yards) then return false end
    end
    return true
end

-- A reached position is a lead for a new route read, never a walk order.
-- Prefer the nearest other level with an observed hostile. Keep checked
-- landings apart, so a refused point cannot monopolise the next attempt.
local function floor_detour(plan,obs,verify)
    local T=M.plan_tuning;local m=state.explored
    local tried=plan.floorDetours or {}
    if #tried>=T.max_known_anchors then return end
    local me=(obs.players or {})[obs.selfGuid] or {}
    local level=me.levelKnown==true and number(me.level) and me.level or 1
    local legs=patrol_legs(obs,level)
    local function useful(q)
        if math.abs(q.z-plan.anchor.z)<=T.advance_floor_yards or entrance_side(m.arrival,q) or
           dead_anchor_at(plan,q,state.clockMs) or advance_blocked(plan,q) then return false end
        for _,p in ipairs(tried) do if near(p,q,T.home_yards) then return false end end
        for g,npc in pairs(obs.targets or {}) do
            local p=position(npc,obs.mapId)
            if p and math.abs(p.z-q.z)<=T.advance_floor_yards and frontier_blocker(plan,obs,g) then
                return advance_clear(obs,level,q) and not patrol_hit(obs,q,level) and not patrol_leg_hit(legs,q)
            end
        end
    end
    if verify then return useful(verify) end
    local best,bd
    for _,q in ipairs(m.points or {}) do
        local d=dist3(q,plan.anchor)
        if (not bd or d<bd) and useful(q) then best,bd=q,d end
    end
    if not best then return end
    local goal={x=best.x,y=best.y,z=best.z}
    tried[#tried+1]=goal;plan.floorDetours=tried
    return goal
end

-- A ramp may start farther away in the horizontal plane. A verified
-- arrival at that turn earns at most one extra route check per clear.
-- Keep the ordinary skip in place and bind the check to the same sighting.
function M.same_turn(plan,obs,hint)
    local t=hint.turn
    local n=(obs.targets or {})[hint.targetGuid]
    -- A failed shot from the ledge can forbid another pull there. It
    -- does not forbid reading the ramp. Leave all pull skips untouched.
    local why=plan.skipped[hint.targetGuid]
    if why~=t.refusal or why and why~="no_firing_point_worked" and why~="no_safe_firing_point" and
       why~="no_floor_firing_point" then return false end
    return plan.sessionId==obs.sessionId and plan.visitId==obs.visitId and plan.mapId==obs.mapId and
        plan.selfGuid==obs.selfGuid and t.team and t.team==M.pull_team(obs) and
        n and n.entry==t.entry and n.positionRevision==t.sighting and
        near(witnessed_position(n,obs.mapId),hint.goal,.05) and M.frontier_hostile(plan,obs,n) and true or false
end
function M.turn_gathered(plan,obs,hint)
    local a=state.observed and state.observed.anchor
    if not a or a.positionRevision~=hint.revision or not near(a,plan.anchor,M.plan_tuning.home_yards) or
       not M.fallback_ready(plan,obs) then return false end
    for _,m in ipairs(obs.party.group.members or {}) do
        if obs.players[m.guid].positionInferred==true then return false end
    end
    return true
end
function M.watch_turn(plan,obs)
    local h=plan.floorHint or plan.turnProbe or plan.current
    if h and h.turn and (party_fighting(obs) or not M.same_turn(plan,obs,h) or
       h==plan.current and not M.turn_gathered(plan,obs,h)) then
        if h==plan.current then h.interrupted=true else plan.floorHint=nil;plan.turnProbe=nil end
    end
end
-- The landing is a hint for one fresh read, never a route to replay.
-- Recheck the same stopped pose, party and landing through both replies.
local function floor_ready(plan,obs,hint)
    local a=state.observed and state.observed.anchor
    local self=(obs.players or {})[obs.selfGuid]
    local from=hint.from
    return plan.stage~="end" and plan.advances<plan.maxAdvances and not plan_unready(plan,obs) and
        a and a.positionRevision==hint.revision and near(a,plan.anchor,M.plan_tuning.home_yards) and
        (not from or near(a,from,.05) and (not self.positionEstimated or self.writtenPositionRevision==from.revision)) and
        not party_fighting(obs) and (not hint.turn and floor_detour(plan,obs,hint.goal) or
            hint.turn and M.requested_entry(plan.frontierEntries,hint.turn.entry) and
            M.same_turn(plan,obs,hint) and M.turn_gathered(plan,obs,hint))
end

-- A 256-point scan of the whole patrol history exceeded the 50 ms
-- callback budget. Exclude only hazards outside the box around every
-- waypoint. Rebuild on each observation. Keep patrol legs independent
-- because a segment with both ends outside the box can still cross it.
local function advance_nearby(obs,level,points)
    local a=points[1];if not a then return end
    local x0,y0,z0,x1,y1,z1=a.x,a.y,a.z,a.x,a.y,a.z
    for _,p in ipairs(points) do
        x0,y0,z0=math.min(x0,p.x),math.min(y0,p.y),math.min(z0,p.z)
        x1,y1,z1=math.max(x1,p.x),math.max(y1,p.y),math.max(z1,p.z)
    end
    local function touches(p,r,h)
        return p and p.x>=x0-r and p.x<=x1+r and p.y>=y0-r and p.y<=y1+r and p.z>=z0-h and p.z<=z1+h
    end
    local T,nearby=M.plan_tuning,{}
    for _,npc in pairs(obs.targets or {}) do
        local p=type(npc)=="table" and position(npc,obs.mapId)
        if p then
            local r=plan_aggro(npc,level)+T.advance_clear_yards
            if touches(p,r,r) then nearby[npc]=true end
        end
    end
    local b=state.patrols
    if type(b)=="table" and b.visitId==obs.visitId and b.mapId==obs.mapId and type(b.creatures)=="table" then
        local h=T.patrol_floor_yards or 10
        for g,row in pairs(b.creatures) do
            if patrol_moving(row) then
                local r=patrol_aggro(row,level,T)+math.max(0,T.patrol_margin_yards)
                if touches(position((obs.targets or {})[g],obs.mapId),r,h) then nearby[row]=true
                else
                    for _,s in ipairs(row.samples) do if touches(s,r,h) then nearby[row]=true;break end end
                end
            end
        end
    end
    return nearby
end

-- The farthest point along a validated route leg toward the frontier whose
-- walk from the anchor stays outside every observed creature's aggro range plus
-- advance_clear_yards, within advance_yards of path, at least min_advance_yards
-- along it and off every blocked anchor. Route points are navmesh floor.
-- Toward another floor (otherFloor), advance_yards counts only once the
-- route has left the anchor's floor, up to advance_floor_max_yards in all:
-- DMW 16 Dec 02:03-02:10 and 02:56-03:05, the ramp lay ~150 yd along the
-- route, every 100 yd advance ended on the same floor (floorNotReached), and
-- the plan cycled between same-floor anchors with no pull.
-- A lower ramp can pass under an occupied ledge. Check the same eye
-- rays as GroundClearance before allowing a single upward prefix. The
-- actuator independently checks its actual path with the full radii.
function M.ramp_valid(plan,o,r)
    local walking=r.sentTravel
    if r.lost or o.sessionId~=plan.sessionId or o.selfGuid~=plan.selfGuid or o.mapId~=plan.mapId or o.visitId~=plan.visitId or
       not r.team or M.pull_team(o)~=r.team or party_fighting(o) or o.hostOwned~=true then return false end
    local nav=o.navigation or {}
    if not nav.creatureClearancesSupported or not nav.movementPointsSupported or nav.motionUnconfirmed then return false end
    local me=o.players[o.selfGuid]
    if not alive(me) or not me.levelKnown or me.level~=r.level or me.positionInferred or not position(me,o.mapId) then return false end
    for _,m in ipairs(o.party.group.members) do
        local u=o.players[m.guid]
        if not m.online or not alive(u) or u.positionInferred or not position(u,o.mapId) then return false end
    end
    if not walking and (not near(position(me,o.mapId),r.from,.05) or me.positionRevision~=r.rev or
       me.movementKnown~=true or me.moving or not M.fallback_ready(plan,o)) then return false end
    local n=o.targets[r.guid]
    if not alive(n) or n.positionRevision~=r.revision or not near(position(n,o.mapId),r.goal,.1) or
       n.engaged or n.protected or n.attackable~=true then return false end
    for g,p in pairs(r.hazards) do
        local u=o.targets[g]
        if not alive(u) or u.guid~=g or u.positionRevision~=p.revision or u.level~=p.level or not u.levelKnown or
           u.trajectory or u.engaged or u.protected or u.attackable~=true or u.factionTemplateHostileToSelf~=true or
           u.positionInferred or not near(position(u,o.mapId),p,.001) or patrol_moving(((state.patrols or {}).creatures or {})[g]) then return false end
    end
    if r.points and not walking then
        local nearby=advance_nearby(o,r.level,r.points)
        for g in pairs(r.hazards) do nearby[o.targets[g]]=nil end
        local leaving={}
        local legs=patrol_legs(o,r.level)
        for i=2,#r.points do
            local q=r.points[i]
            if not advance_clear(o,r.level,q,r.from,leaving,nearby) or patrol_hit(o,q,r.level,nearby) or
               patrol_leg_hit(legs,q) then return false end
        end
    end
    return true
end
function M.ramp_projection(view,action,input)
    local r=state.plan and state.plan.rampWalk
    if r and view.task and view.task.id==r.child and action and action.capability=="travel_to" then
        for g,u in pairs(r.hazards) do
            local radius=input and (input.creatureClearances or {})[g]
            if r.lost or not number(radius) or radius<u.radius then
                r.lost=true
                finish(view.task,"canceled")
                return false
            end
        end
    end
    return true
end
function M.ramp_points(input,o)
    local p=state.plan
    local r=p and p.rampWalk
    if r and r.child==p.child and input and o and not r.lost and
       o.sessionId==p.sessionId and o.selfGuid==p.selfGuid and o.visitId==p.visitId and o.mapId==p.mapId then
        for g,u in pairs(r.hazards) do input[g]=math.max(input[g] or 0,u.radius) end
    end
end
function M.ramp_read(plan,o,cur,leg,now)
    local T=M.plan_tuning
    local me=o.players[o.selfGuid]
    local n=o.targets[cur.targetGuid]
    if not number(now) or not cur.otherFloor or cur.floorContinuation or cur.explore or leg.unwalkedEdge or
       not n or not guid(n.positionRevision) or not guid(me.positionRevision) or
       cur.goal.z-plan.anchor.z<=T.advance_floor_yards or not near(cur.from,leg.plannedPoints[1],.1) then return end
    local r={from=cur.from,rev=me.positionRevision,team=M.pull_team(o),level=me.level,
        guid=cur.targetGuid,revision=n.positionRevision,goal=cur.goal,hazards={},rays={},at=now}
    if not M.ramp_valid(plan,o,r) then return end
    local list={}
    local path=leg.plannedPoints
    local nearby=advance_nearby(o,me.level,path)
    for g,u in pairs(o.targets) do
        local p=nearby[u] and alive(u) and u.factionTemplateHostileToSelf~=false and position(u,o.mapId)
        if p then
            p.radius=plan_aggro(u,me.level)+T.advance_clear_yards
            p.revision,p.level=u.positionRevision,u.level
            list[g]=p
        end
    end
    local distance=0
    for i=2,math.min(#path,96) do
        local a,b=path[i-1],path[i]
        local d=dist3(a,b)
        distance=distance+d
        -- The native walkable path may descend locally. Require net floor
        -- gain at the endpoint and check every exposed segment along the way.
        if distance>T.advance_yards or d>2 then return end
        local outside=true
        for g,p in pairs(list) do
            if near(b,p,p.radius+3) then outside=false end
            if d>0 and near(a,p,p.radius+d) then
                local dx,dy,dz=b.x-a.x,b.y-a.y,b.z-a.z
                local t=math.max(0,math.min(1,((p.x-a.x)*dx+(p.y-a.y)*dy+(p.z-a.z)*dz)/(d*d)))
                for _,f in ipairs({0,.5,1,t}) do
                    local q={x=a.x+f*dx,y=a.y+f*dy,z=a.z+f*dz}
                    if near(q,p,p.radius) then
                        if p.z-q.z<=T.advance_floor_yards or not guid(p.revision) or #r.rays>=384 then return end
                        r.hazards[g]=p
                        q.z=q.z+1.5
                        r.rays[#r.rays+1]={from=q,to={x=p.x,y=p.y,z=p.z+1.5}}
                    end
                end
            end
        end
        if outside and #r.rays>0 and b.z-r.from.z>T.advance_floor_yards and not advance_blocked(plan,b) then
            r.through=i;r.points={}
            for j=1,i do r.points[j]=path[j] end
            if M.ramp_valid(plan,o,r) then return r end
            return
        end
    end
end
function M.ramp_batch(plan,o,cur,now)
    local r=cur.ramp
    if not M.ramp_valid(plan,o,r) or now<r.at or now-r.at>8000 or cur.sightError or cur.sightUncertain then return end
    if r.sent then
        if not cur.sight or #cur.sight~=r.sent-r.done then return end
        for i,x in ipairs(cur.sight) do
            local p=r.rays[r.done+i]
            if x.clear~=false or x.error~="" or not x.pair or
               not near(x.pair.from,p.from,.001) or not near(x.pair.to,p.to,.001) then return end
        end
        cur.sight=nil;r.done=r.sent
    end
    r.done=r.done or 0
    if r.done==#r.rays then return true end
    local rays={}
    r.sent=math.min(r.done+32,#r.rays)
    for i=r.done+1,r.sent do rays[#rays+1]=r.rays[i] end
    return false,rays
end
local function advance_along_route(plan,obs,points,otherFloor,ramp)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid] or {}
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local legs=patrol_legs(obs,level)
    local nearby=advance_nearby(obs,level,points)
    if ramp then for g in pairs(ramp.hazards) do nearby[obs.targets[g]]=nil end end
    local to,walked,prev,stop,blocker=nil,0,nil,nil,nil
    local z0=points[1] and points[1].z
    local leftAt
    local leaving={}
    for i,q in ipairs(points) do
        if prev then walked=walked+dist3(prev,q) end
        if otherFloor and not leftAt and number(z0) and math.abs(q.z-z0)>T.advance_floor_yards then leftAt=walked end
        local cap=T.advance_yards
        if otherFloor then cap=leftAt and math.min(leftAt+T.advance_yards,T.advance_floor_max_yards or 300) or (T.advance_floor_max_yards or 300) end
        if walked>cap then stop="advance_yards";break end
        -- The start is where the tank already stands.
        if i>1 then
            local clear,g=advance_clear(obs,level,q,points[1],leaving,nearby)
            if not clear then stop="aggro_range";blocker=g;break end
            -- Grommash, 971: a walk toward a remembered enemy stops outside
            -- its aggro range plus advance_clear_yards even when the client
            -- does not report it (release 18 coverage): its remembered spot
            -- stands in for it.
            local rg=plan.current and plan.current.remembered
            local mem=rg and type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored
            local e=mem and type(mem.enemies)=="table" and mem.enemies[rg]
            if e and not alive((obs.targets or {})[rg]) and number(e.z) then
                local r=floor_radius(e,plan_aggro(e,level)+T.advance_clear_yards,q.z)
                if r and flat(e,q)<r then stop="aggro_range";blocker=rg;break end
            end
        end
        -- Never across, or into, an observed patrol's path.
        local pg=i>1 and patrol_hit(obs,q,level,nearby)
        if pg then stop="patrol_path";blocker=pg;break end
        local lg=i>1 and patrol_leg_hit(legs,q)
        if lg then stop="patrol_leg";blocker=lg;break end
        -- An explore walk stops before unwalked ground near the arrival point
        -- (the entrance's area trigger is there).
        local mem=plan.current and plan.current.explore and type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored
        if i>1 and mem and entrance_side(mem.arrival,q) then
            local walkedHere=flat(q,plan.anchor)<=T.home_yards
            for _,b in ipairs(mem.points or {}) do if flat(b,q)<=T.home_yards then walkedHere=true end end
            if not walkedHere then stop="entrance";break end
        end
        -- Expiry permits crossing an unseen patrol's path. Gather still
        -- retreats from a landing inside it, even if a second patrol or
        -- the distance cap cuts the walk short. Keep the last safe stop.
        if i>1 and walked>=T.min_advance_yards and not advance_blocked(plan,q) and
           not (patrol_skip and patrol_hit(obs,q,level,nearby,true)) then
            to={x=q.x,y=q.y,z=q.z,walked=walked,index=i}
        end
        prev=q
    end
    return to,stop,blocker
end

-- Firing points: the anchor itself when the target is in shot range, else ring
-- points on the anchor's floor inside shot range and outside the target's
-- aggro range, whose straight walk from the anchor avoids every observed
-- creature's aggro range. Shot range and aggro are 3D: a creature on a ledge
-- above is cut by the floor plane into a smaller circle, or none. Shot range
-- adds both combat reaches, as the realm does. Pack members (near the target)
-- get at least the target's radius. ranged_pull checks the navmesh route
-- against the same circles. Candidates are XY columns: the anchor's floor
-- plane is only a guess, so floor_points keeps a column only where the navmesh
-- has walkable floor within the lane's floor tolerance of the anchor.
-- Khadgar, DMW 16 Dec 18:45 wipe: an 11471 wandering 63-75,542-552 was
-- shot at from (99,522) and (95,518), planned from one snapshot of it, and
-- the server refused both shots out of range (97). A firing point must be in
-- shot range of every place the target was observed to wander to: its
-- position now, its recorded samples and its current move's destination.
-- A recorded patroller keeps its own handling (ambush timing, path checks).
local function wander_extent(obs,target,npc,tp)
    local W={tp}
    local b=state.patrols
    local row=type(b)=="table" and b.visitId==obs.visitId and b.mapId==obs.mapId and type(b.creatures)=="table" and b.creatures[target]
    -- A wanderer: observed moving (patrol_moving) but no patroller. Its
    -- samples near where it is now are its wander; one far jump is not.
    if is_patrol(row) or not patrol_moving(row) then return W end
    local far=M.plan_tuning.wander_max_yards or 20
    for _,q in ipairs(row.samples) do
        if type(q)=="table" and number(q.x) and number(q.y) and number(q.z) and dist3(q,tp)<=far then W[#W+1]=q end
    end
    local t=npc.trajectory
    local last=type(t)=="table" and t.known==true and type(t.linearPath)=="table" and t.linearPath[#t.linearPath]
    if type(last)=="table" and number(last.x) and number(last.y) and number(last.z) and dist3(last,tp)<=far then W[#W+1]=last end
    return W
end
local function in_shot(W,q,shot)
    for _,w in ipairs(W) do if dist3(w,q)>shot then return false end end
    return true
end
local function firing_points(plan,obs,target,laneYards)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid] or {}
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local npc=obs.targets[target];local tp=position(npc,obs.mapId);local z=plan.anchor.z
    local shot=shot_range(plan,obs,npc)
    local lane=(laneYards or lane_yards())-1
    local rt=plan_aggro(npc,level)
    -- The target's pack: creatures within pack_yards of it (3D, so another
    -- floor is not counted). A pack of at most max_pack comes with the pull
    -- anyway, so its members' aggro ranges do not block a firing point or the
    -- walk to it; they are fought together at the anchor. A larger pack keeps
    -- every range, as before.
    local pack,mates={},0
    for g,other in pairs(obs.targets or {}) do
        local p=g~=target and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
        if p and dist3(p,tp)<=T.pack_yards then pack[g]=true;mates=mates+1 end
    end
    if mates+1>T.max_pack then pack={} end
    local zones={}
    for g,other in pairs(obs.targets or {}) do
        local p=g~=target and not pack[g] and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
        if p then
            local r=plan_aggro(other,level)
            if dist3(p,tp)<=T.pack_yards then r=math.max(r,rt) end
            local fr=floor_radius(p,r,z)
            local d=fr and flat(p,plan.anchor)
            -- A circle around the anchor is already behind us; one beyond the
            -- lane cannot touch any walk inside it.
            if fr and d>=fr and d<=lane+fr then zones[#zones+1]={x=p.x,y=p.y,r=fr-.5} end
        end
    end
    local all={}
    local trf=floor_radius(tp,rt,z)
    if trf then all[1]={x=tp.x,y=tp.y,r=trf-.5} end
    for _,q in ipairs(zones) do all[#all+1]=q end
    local out={}
    local W=wander_extent(obs,target,npc,tp)
    if in_shot(W,plan.anchor,shot) then out[1]={anchor=true,x=plan.anchor.x,y=plan.anchor.y,z=z} end
    local hmax=floor_radius(tp,shot,z)
    local hmin=(trf or 0)+.5
    if not hmax or hmax-.5<hmin then
        if #out==0 then return nil,"no_floor_point_in_shot_range_outside_aggro" end
        return out,nil,all,{shot=shot,aggro=rt,target=tp,pack=pack,packSize=mates+1}
    end
    local ring={}
    for step=0,35 do
        local ang=step*3.141592653589793/18
        -- Every radius: walls hide some of them from the target, and sight
        -- is checked only after the floor survey.
        for _,r in ipairs(#W>1 and {hmax-.5,hmin+(hmax-hmin)*.75,(hmin+hmax)/2,hmin+(hmax-hmin)*.25,hmin} or {hmax-.5,(hmin+hmax)/2,hmin}) do
            local q={x=tp.x+r*math.cos(ang),y=tp.y+r*math.sin(ang),z=z}
            if flat(q,plan.anchor)<=lane and not avoid_hit(plan.anchor,q,all) and (#W==1 or in_shot(W,q,shot)) then
                ring[#ring+1]={x=q.x,y=q.y,z=z,d=flat(q,plan.anchor)}
            end
        end
    end
    for i=2,#ring do -- insertion sort: the sandbox has no table library
        local q,j=ring[i],i-1
        while j>=1 and ring[j].d>q.d do ring[j+1]=ring[j];j=j-1 end
        ring[j+1]=q
    end
    for _,q in ipairs(ring) do
        if #out>=T.survey_columns then break end
        out[#out+1]={x=q.x,y=q.y,z=q.z,column=true}
    end
    if #out==0 then return nil,#W>1 and "no_firing_point_reaches_its_wander" or "no_safe_firing_point" end
    return out,nil,all,{shot=shot,aggro=rt,target=tp,wander=W,pack=pack,packSize=mates+1,lane=laneYards}
end
-- A go_to whose route the planner refused from where the body stands walks
-- in legs: a point on the straight line toward the destination at most
-- leg_yards[depth] away (80, 40, 20), then the same destination again from
-- the leg's end. A refused leg tries the next shorter one; a leg that ends
-- resumes the destination at depth 0. At most max_legs legs per go_to, so a
-- destination no leg gets nearer to ends blocked (and the never-stop ladder
-- takes over) instead of looping.
M.go_to_leg_tuning={leg_yards={80,40,20},max_legs=12}
go_to_leg=function(task,obs,st)
    local T=M.go_to_leg_tuning
    local self=(obs.players or {})[obs.selfGuid]
    local p=alive(self) and position(self,obs.mapId)
    local g=task.legGoal or task.routeGoal
    if not p or type(g)~="table" or not number(g.x) then return false end
    local legs=(task.legs or 0)+1
    if legs>T.max_legs then return false end
    local base=task.legBase or task.id
    local cmd
    if task.legGoal and st.phase=="complete" then
        -- The leg ended: the destination again, from here.
        cmd={task="go_to",id=base..".r"..legs,mapId=task.mapId,x=g.x,y=g.y,z=g.z,arrivalDistance=task.legArrival}
        M.on_event({kind="command",value=cmd})
        if state.next and state.next.id==cmd.id then
            state.next.floorRetry,state.next.legBase,state.next.legs=true,base,legs
            return true
        end
        return false
    end
    if st.phase~="blocked" or st.blockedBy~="plan_route_leg" then return false end
    local depth=(task.legGoal and task.legDepth or 0)+1
    local cap=T.leg_yards[depth]
    if not cap then return false end
    local d=math.sqrt((g.x-p.x)^2+(g.y-p.y)^2)
    local len=math.min(cap,d/2)
    if len<2 then return false end
    local f=len/d
    cmd={task="go_to",id=base..".l"..legs,mapId=task.mapId,x=p.x+(g.x-p.x)*f,y=p.y+(g.y-p.y)*f,z=p.z+(g.z-p.z)*f,arrivalDistance=3}
    M.on_event({kind="command",value=cmd})
    if state.next and state.next.id==cmd.id then
        state.next.floorRetry,state.next.legBase,state.next.legs=true,base,legs
        state.next.legGoal,state.next.legDepth={x=g.x,y=g.y,z=g.z},depth
        state.next.legArrival=task.legArrival or task.arrivalDistance
        return true
    end
    return false
end
-- Keep the anchor and each surveyed column with real floor near the anchor's
-- height, rechecked in 3D at that floor, nearest first, at most
-- survey_columns; the sight check keeps the nearest max_firing_points that
-- can see the target. A column the survey could not read is dropped.
local function floor_points(plan,obs,target,points,columns,limits)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid] or {}
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local out,c={},0
    for _,q in ipairs(points) do
        if #out>=T.survey_columns then break end
        if not q.column then out[#out+1]=q
        else
            c=c+1
            local col=type(columns)=="table" and columns[c]
            local best
            -- The typed receipt carries every field: no error is "".
            local ok=type(col)=="table" and (col.error==nil or col.error=="") and type(col.heights)=="table"
            for _,h in ipairs(ok and col.heights or {}) do
                if number(h) and math.abs(h-plan.anchor.z)<=(limits.lane and max_floor_yards() or floor_yards()) and
                   (not best or math.abs(h-plan.anchor.z)<math.abs(best-plan.anchor.z)) then best=h end
            end
            local f=best and {x=q.x,y=q.y,z=best}
            -- A floor overhead, above the shooter and no higher than the
            -- target's feet, is a slab the shot would pass through.
            for _,h in ipairs(f and col.heights or {}) do
                if number(h) and h>best+T.overhead_yards and h<=limits.target.z+.5 then f=nil;break end
            end
            if f and dist3(f,limits.target)<=limits.shot and dist3(f,limits.target)>=limits.aggro and
               in_shot(limits.wander or {limits.target},f,limits.shot) then
                local safe=true
                for g,other in pairs(obs.targets or {}) do
                    local p=g~=target and not (limits.pack or {})[g] and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
                    if p and dist3(p,f)<plan_aggro(other,level) then safe=false;break end
                end
                if safe then out[#out+1]=f end
            end
        end
    end
    if #out==0 then return nil,"no_floor_firing_point" end
    return out
end
-- Body pull readiness: who is dead, fighting, hurt or (a healer class) low on mana.
local function boss_unready(obs)
    local T=M.plan_tuning
    local group=(obs.party or {}).group or {}
    local members=group.known==true and group.inGroup==true and group.members or {{guid=obs.selfGuid}}
    for _,m in ipairs(members) do
        local p=m.online~=false and (obs.players or {})[m.guid]
        -- Unobserved members and members elsewhere are unknown, not unready.
        if p and p.present==true and (m.guid==obs.selfGuid or p.mapKnown~=true or p.mapId==obs.mapId) then
            if p.aliveKnown==true and p.alive~=true then return m.guid,"member_dead" end
            if p.combatKnown==true and p.inCombat==true then return m.guid,"member_in_combat" end
            if p.healthKnown==true and (p.maxHealth or 0)>0 and (p.health or 0)*100<p.maxHealth*T.boss_ready_health then
                return m.guid,"member_low_health"
            end
            local healer=p.classKnown~=true or (T.boss_mana_classes or {})[p.classId]
            if healer and p.powerKnown==true and (p.powerType or 0)==0 and (p.maxPower or 0)>0 and
               (p.power or 0)*100<p.maxPower*T.boss_ready_mana then return m.guid,"healer_low_mana" end
        end
    end
end
local function npc_entry(npc)
    return uint32(npc.entry) and npc.entry or uint32(npc.templateEntry) and npc.templateEntry or nil
end
-- A body pull walks the tank out to its target. Joel, DMW 15 Dec: the Ironbark
-- patrol walked into two such fights. An observed patrol whose path passes
-- within its reach (+ body_pull_patrol_path_yards) of the target, and which is
-- now nearer the target than body_pull_patrol_clear_yards, holds the walk.
local function patrol_due_at(obs,q,level,skip)
    local b=state.patrols
    local T=M.plan_tuning
    if not q or type(b)~="table" or b.visitId~=obs.visitId or b.mapId~=obs.mapId or type(b.creatures)~="table" then return end
    for g,row in pairs(b.creatures) do
        local npc=(obs.targets or {})[g]
        local dead=type(npc)=="table" and npc.present==true and npc.aliveKnown==true and npc.alive==false
        local engaged=type(npc)=="table" and npc.engaged==true
        if not (type(skip)=="table" and skip[g] or g==skip) and not dead and not engaged and
           patrol_moving(row) and not patrol_wanderer(row,T) then
            local l=number(row.level) and row.level or level
            local reach=math.min(45,math.max(5,T.aggro_base+(l-level)))+T.aggro_margin+(T.body_pull_patrol_path_yards or 20)
            local now=position(npc,obs.mapId) or row.samples[#row.samples]
            if now and flat(now,q)<(T.body_pull_patrol_clear_yards or 80) then
                for _,smp in ipairs(row.samples) do
                    if math.abs(smp.z-q.z)<=(T.patrol_floor_yards or 10) and flat(smp,q)<=reach then return g end
                end
            end
        end
    end
end
-- The boss step for a clear_area's chosen target, if it is one: the registered
-- boss script for its entry (while that script's boss is observed alive), else
-- a registered body pull, else a body pull of a target that would be skipped
-- for one of body_pull_reasons. Each step has its own attempt budget.
-- Boss step attempts per visit, not per plan: a driver starting plan after
-- plan must not restart a script that keeps ending boss_not_engaged (DMW 16
-- Dec 00:02-00:07, dmw_illyanna started in four plans running and nothing
-- was pulled). A new visit (instance reset, re-entry) starts again.
local function boss_tries(obs)
    local b=state.bossTries
    if type(b)~="table" or b.visitId~=obs.visitId or b.mapId~=obs.mapId or type(b.tries)~="table" then
        b={visitId=obs.visitId,mapId=obs.mapId,tries={}};state.bossTries=b
    end
    -- Progress elsewhere gives every spent boss step one more try, so a boss
    -- is never skipped for good (Grommash, 889): each creature observed alive
    -- and later observed dead decays the counts by one.
    if type(b.seenAlive)~="table" then b.seenAlive={} end
    for g,npc in pairs(obs.targets or {}) do
        if type(npc)=="table" and npc.present==true and npc.aliveKnown==true then
            if npc.alive~=false then b.seenAlive[g]=true
            elseif b.seenAlive[g] then
                b.seenAlive[g]=nil
                for k,n in pairs(b.tries) do if number(n) and n>0 then b.tries[k]=n-1 end end
            end
        end
    end
    return b.tries
end
local function body_pull_unsafe(plan,obs,g,npc)
    local T=M.plan_tuning
    local tp=position(npc,obs.mapId)
    if not tp then return "target_position_unknown" end
    -- West-05: a 26 yd horizontal pull held the healer upstairs while the
    -- tank walked 33 yd down. Use the ordinary advance and gather between
    -- floors. A refused shot does not turn a staircase into a pull lane.
    if math.abs(tp.z-plan.anchor.z)>T.advance_floor_yards then return "body_pull_other_floor" end
    local self=(obs.players or {})[obs.selfGuid] or {}
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local assist=T.body_pull_assist_yards or T.pack_yards
    local pack={{p=tp,npc=npc}}
    for og,other in pairs(obs.targets or {}) do
        local p=og~=g and alive(other) and other.factionTemplateHostileToSelf==true and other.engaged~=true and position(other,obs.mapId)
        if p and dist3(p,tp)<=assist then pack[#pack+1]={p=p,npc=other} end
    end
    -- Grommash, review of 955: a pack above max_pack is walked into only up
    -- to body_pull_max_pack and with the party ready at the anchor (else the
    -- pull waits for the gather); a larger one is a pack fault.
    if #pack>(T.body_pull_max_pack or T.max_pack) then return "pack_too_big",#pack end
    if #pack>T.max_pack and plan_unready(plan,obs) then return "pack_waits_for_party",#pack end
    for _,m in ipairs(((obs.party or {}).group or {}).members or {}) do
        local q=m.guid~=obs.selfGuid and (obs.players or {})[m.guid]
        local qp=q and q.present==true and alive(q) and position(q,obs.mapId)
        -- At the anchor is where the pull comes home to: only a member away
        -- from it and inside the pack's reach makes the walk unsafe.
        if qp and plan.anchor and not near(qp,plan.anchor,T.gather_yards) then
            for _,c in ipairs(pack) do
                if dist3(qp,c.p)<plan_aggro(c.npc,level)+(T.body_pull_party_yards or 5) then return "party_in_reach" end
            end
        end
    end
end
-- The early body pull keeps the original party hold. Authority and target
-- evidence can change during a read, before an admitted child presses travel.
function M.observe_fallback(plan,obs)
    if plan.stage=="end" or plan.interrupted or plan.current and plan.current.fought then return end
    local g=plan.bossGuid
    local n=(obs.targets or {})[g]
    local deployed=plan.stage=="boss_fight"
    if deployed and (party_fighting(obs) or n and n.engaged==true) then return end
    if plan.pullTeam~=M.pull_team(obs) or not M.fallback_ready(plan,obs,deployed) or
       not alive(n) or n.attackable~=true or n.protected==true or n.factionTemplateHostileToSelf~=true or
       npc_entry(n)~=plan.entry or body_pull_unsafe(plan,obs,g,n) then plan.interrupted=true end
end
-- A pack fault: a pack no pull the party has can take. Published for a
-- recovery host or a person (state.packFault) and noted in the plan.
local function pack_fault(plan,obs,g,size,reason)
    state.packFault={targetGuid=g,pack=size,reason=reason,mapId=obs.mapId,visitId=obs.visitId,at=state.clockMs,planId=plan.id}
    plan_note(plan,{event="pack_fault",targetGuid=g,pack=size,reason=reason})
end
-- A body pull that waits for the party to gather (a member inside the pack's
-- reach, or a big pack and a party not ready at the anchor), at most
-- body_pull_gather_wait_ms per target; then it is refused as before.
local function body_pull_wait(plan,g,why)
    local T=M.plan_tuning
    local now=state.clockMs
    local w=plan.bodyPullWait
    if type(w)~="table" or w.targetGuid~=g then w={targetGuid=g,since=now};plan.bodyPullWait=w end
    if number(now) and number(w.since) and now-w.since>=(T.body_pull_gather_wait_ms or 45000) then
        plan.bodyPullWait=nil;return false
    end
    w.reason=why
    return true
end
local function body_pull_waiting(plan,g)
    local w=plan.bodyPullWait
    return type(w)=="table" and w.targetGuid==g and w.reason or nil
end
-- The pack around a pull's target (creatures within pack_yards, 3D, as
-- firing_points counts it), with a learned crowd control in the party for
-- enough of them that at most max_pack come with the pull. A technique is
-- what a present, living member's class offers (the class registry's
-- controls), on a creature the control catalog does not refuse. One
-- technique per member; at most 3 controls. Nil when the party has too few.
local function pack_control_plan(plan,obs,target,size)
    local T=M.plan_tuning
    local need=size-T.max_pack
    if need<=0 then return {} end
    if need>3 or not encounter_classes then return nil end
    local npc=(obs.targets or {})[target]
    local tp=npc and position(npc,obs.mapId)
    if not tp then return nil end
    local mates={}
    for g,other in pairs(obs.targets or {}) do
        local p=g~=target and alive(other) and other.factionTemplateHostileToSelf~=false and other.engaged~=true and position(other,obs.mapId)
        if p and dist3(p,tp)<=T.pack_yards then
            local i=#mates+1
            mates[i]={guid=g,npc=other}
            while i>1 and mates[i-1].guid>g do mates[i]=mates[i-1];i=i-1 end
            mates[i]={guid=g,npc=other}
        end
    end
    local members={}
    for _,m in ipairs(((obs.party or {}).group or {}).members or {}) do
        local q=m.guid~=obs.selfGuid and m.online~=false and (obs.players or {})[m.guid]
        local cls=q and q.present==true and alive(q) and (q.mapKnown~=true or q.mapId==obs.mapId) and encounter_classes.for_player(q)
        if cls and type(cls.controls)=="table" then members[#members+1]={guid=m.guid,controls=cls.controls} end
    end
    local cc=type(encounter_creature_control)=="table" and encounter_creature_control or nil
    local used,out={},{}
    for _,mate in ipairs(mates) do
        if #out>=need then break end
        local done=false
        for _,tech in ipairs(T.pack_control_order or {}) do
            if done then break end
            local ok=true
            if cc and cc.can then ok=cc.can(tech,npc_entry(mate.npc),mate.npc.template)~=false end
            if ok then
                for _,m in ipairs(members) do
                    if not used[m.guid] and m.controls[tech] then
                        used[m.guid]=true;out[#out+1]={targetGuid=mate.guid,technique=tech,memberGuid=m.guid};done=true;break
                    end
                end
            end
        end
    end
    if #out<need then return nil end
    return out
end
local function control_held(obs,g)
    if ((obs.targets or {})[g] or {}).protected==true then return true end
    for _,aura in ipairs(obs.protectedAuras or {}) do if aura.targetGuid==g then return true end end
    return false
end
local function boss_step_for(plan,obs,g,why)
    local T=M.plan_tuning
    local npc=(obs.targets or {})[g]
    local entry=alive(npc) and npc_entry(npc)
    if not entry or plan.kind~="clear_area" or excluded(plan,npc) then return end
    local tries=boss_tries(obs)
    local def=encounter_commands and encounter_commands.boss_script_for and encounter_commands.boss_script_for(entry,obs.mapId)
    if def then for _,e in ipairs(plan.exclude) do if e==def.entry then def=nil;break end end end
    if def and (tries["script:"..def.name] or 0)<T.boss_step_attempts then
        for bg,b in pairs(obs.targets or {}) do
            if npc_entry(b)==def.entry and alive(b) and position(b,obs.mapId) then
                return {kind="boss_script",script=def.name,entry=def.entry,targetGuid=bg,key="script:"..def.name}
            end
        end
    end
    if (tries[g] or 0)>=T.boss_step_attempts then return end
    local cut=type(state.bossIdleCut)=="table" and state.bossIdleCut[g]
    local cnow=state.clockMs
    if number(cut) and number(cnow) and cnow-cut<(T.boss_idle_cut_ms or 120000) then return end
    local reg=M.boss_steps[entry]
    if type(reg)=="table" and (reg.mapId==nil or reg.mapId==obs.mapId) then
        return {kind="boss_pull",entry=entry,targetGuid=g,key=g,
            stopYards=reg.stopYards==nil and T.boss_stop_yards or reg.stopYards}
    end
    if why and ((T.body_pull_reasons or {})[why] or g==plan.pullFirst) then
        -- DMW 15 Dec 19:02: the target no shot reached was the Ironbark
        -- patrol; walking out to a moving patrol is what a patrol catches.
        -- An observed patrol keeps its own handling (ambush, path checks).
        local b=state.patrols
        local row=type(b)=="table" and b.visitId==obs.visitId and type(b.creatures)=="table" and b.creatures[g]
        -- Except the patrol that kept another body pull waiting
        -- (plan.pullFirst): no shot reaches it, so the tank goes to it.
        if is_patrol(row) and g~=plan.pullFirst then return end
        -- Khadgar, DMW 16 Dec 18:45 wipe: the fallback walked into six
        -- creatures (the pull allowed max_pack) with the party 25 yd away.
        -- Re-check before walking: the observed creatures within assist
        -- reach of the target, and the party's distance to them.
        local why_not,size=body_pull_unsafe(plan,obs,g,npc)
        if (why_not=="party_in_reach" or why_not=="pack_waits_for_party") and body_pull_wait(plan,g,why_not) then
            if not plan.bodyPullWait.noted then
                plan.bodyPullWait.noted=true
                plan_note(plan,{event="body_pull_waits",targetGuid=g,reason=why_not})
            end
            return
        end
        if why_not then
            if why_not=="body_pull_other_floor" and body_pull_waiting(plan,g) then plan.bodyPullWait=nil end
            if why_not=="pack_too_big" then pack_fault(plan,obs,g,size,why_not) end
            plan_note(plan,{event="body_pull_refused",targetGuid=g,reason=why_not})
            return
        end
        plan.bodyPullWait=nil
        return {kind="boss_pull",entry=entry,targetGuid=g,key=g,stopYards=T.boss_stop_yards,returnHome=true}
    end
end
-- The boss step of an observed, living patrol whose observed path comes within
-- patrol_boss_yards (default: the plan's areaYards) of the anchor.
local function patrol_boss_near(plan,obs)
    local b=state.patrols
    if plan.kind~="clear_area" or type(b)~="table" or b.visitId~=obs.visitId or b.mapId~=obs.mapId or type(b.creatures)~="table" then return end
    local reach=M.plan_tuning.patrol_boss_yards or plan.areaYards
    for g,row in pairs(b.creatures) do
        local close=false
        local samples=type(row)=="table" and type(row.samples)=="table" and row.samples or {}
        if not is_patrol(row) then samples={} end
        -- A patrol on another floor (DMW 15 Dec 22:52: Ironbark 4041 at z 29
        -- over an anchor at z -4) does not walk into this one's fights.
        local floor=M.plan_tuning.patrol_floor_yards or 10
        for _,s in ipairs(samples) do
            if number(reach) and math.abs(s.z-plan.anchor.z)<=floor and dist3(s,plan.anchor)<=reach then close=true end
        end
        local npc=(obs.targets or {})[g]
        if close and alive(npc) and position(npc,obs.mapId) then
            local bstep=boss_step_for(plan,obs,g,"patrol_path")
            if bstep then return bstep end
        end
    end
end
local function plan_signal(plan,obs,capability,fields)
    local group=(obs.party or {}).group or {}
    local a={capability=capability,sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,expectedGroupGuid=group.groupGuid}
    if capability=="ground_layers" or capability=="line_of_sight" or capability=="instance_entry_status" or capability=="plan_route_leg" then a.expectedGroupGuid=nil end
    for k,v in pairs(fields) do a[k]=v end
    return a
end
local plan_status
function plan_status(plan)
    return {id=plan.id,kind=plan.kind,goalId=plan.goalId,resumedFrom=plan.resumedFrom,stage=plan.stage,phase=plan.phase,targetGuid=plan.current and plan.current.targetGuid,
        pullId=plan.current and plan.current.pullId,firingPoint=plan.current and plan.current.points and plan.current.points[plan.current.index],
        supplyAlert=plan.supplyAlert,unready=plan.unready,rezBlocked=plan.rezBlocked,ladder=plan.ladder,pulls=plan.pulls,idleSince=plan.idleSince,signal=plan.signal,result=plan.result,history=plan.history,anchor=plan.anchor,
        advances=plan.advances,advanceTo=plan.advanceTo,frontierPull=plan.frontierPull,entry=plan.entry,script=plan.script,parentId=plan.parentId,
        patrols=state.observed and plan.kind=="clear_area" and patrol_summary(state.observed) or nil,
        boss=plan.sub and plan_status(plan.sub) or nil}
end
-- Joel, 15 Dec: companions never stop. DMW 16 Dec 06:11-06:55: the healer
-- died with nobody alive able to resurrect; by the party-healer rule she waits
-- for recovery until the leader instructs a release, nobody did, and every
-- plan waited in gather for 44 min. The leader orders the release of a member
-- dead release_order_ms while no online resurrector is known to be alive.
local function release_due(plan,obs,now)
    local T=M.plan_tuning
    if not number(now) or not number(T.release_order_ms) then return end
    local players=obs.players or {};local group=(obs.party or {}).group or {}
    if group.known~=true or group.inGroup~=true or group.leaderGuid~=obs.selfGuid or not guid(group.groupGuid) then return end
    if state.releaseGroup~=group.groupGuid or state.releaseMap~=obs.mapId or state.releaseVisit~=obs.visitId then
        state.releaseVisit=obs.visitId
        state.rezzerSeenAt,state.rezUnseen,state.rezChecked=nil,nil,nil
        state.releaseGroup,state.releaseMap=group.groupGuid,obs.mapId
        state.deadSince,state.releaseOrdered,state.rezzers=nil,nil,nil
    end
    local ds=type(state.deadSince)=="table" and state.deadSince or {};state.deadSince=ds
    local ro=type(state.releaseOrdered)=="table" and state.releaseOrdered or {};state.releaseOrdered=ro
    local rz=type(state.rezzers)=="table" and state.rezzers or {};state.rezzers=rz
    -- Where each resurrector was last observed, and since when it is unseen.
    local seenAt=type(state.rezzerSeenAt)=="table" and state.rezzerSeenAt or {};state.rezzerSeenAt=seenAt
    local unseen=type(state.rezUnseen)=="table" and state.rezUnseen or {};state.rezUnseen=unseen
    local checked=type(state.rezChecked)=="table" and state.rezChecked or {};state.rezChecked=checked
    -- Grommash, review of 924: the clock is the client process's. After a
    -- relog with restored state it starts again below the stored times; keep
    -- the elapsed time, as death-recovery does.
    if number(state.releaseClock) and now<state.releaseClock then
        for g,t in pairs(ds) do if number(t) then ds[g]=now-math.max(0,state.releaseClock-t) end end
        for g,t in pairs(ro) do if number(t) then ro[g]=now-math.max(0,state.releaseClock-t) end end
        for g,t in pairs(unseen) do if number(t) then unseen[g]=now-math.max(0,state.releaseClock-t) end end
    end
    state.releaseClock=now
    local online={[obs.selfGuid]=true}
    for _,m in ipairs(group.members or {}) do if guid(m.guid) and m.guid~=obs.selfGuid then online[m.guid]=m.online==true end end
    for g in pairs(ds) do if online[g]==nil then ds[g]=nil;ro[g]=nil end end
    for g in pairs(rz) do
        if online[g]==nil then rz[g],seenAt[g],unseen[g],checked[g]=nil,nil,nil,nil end
    end
    local rescuer=false;local candidates={};local check
    for g,on in pairs(online) do
        local q=players[g]
        -- Match death-recovery's class policy, including druid Revive.
        local c=encounter_classes and encounter_classes.for_player(q)
        if c then rz[g]=c.can_resurrect==true or nil end
        local seen=type(q)=="table" and q.present==true and q.aliveKnown==true
        local dead=seen and q.alive~=true
        if seen and q.alive==true then ds[g]=nil;ro[g]=nil end
        -- A sighting resets the wait even when the ally's position is
        -- missing. Preserve only a position observed on this map and visit.
        if rz[g] and seen then
            unseen[g],checked[g]=nil,nil
            local qp=position(q,obs.mapId)
            if qp then seenAt[g]={x=qp.x,y=qp.y,z=qp.z} end
        end
        if rz[g] and on and not dead then
            if not seen then unseen[g]=unseen[g] or now end
            if seen or now-unseen[g]<(T.release_unseen_ms or 120000) then
                rescuer=true
            elseif seenAt[g] and not checked[g] and (not check or g<check) then
                -- A missing position for one member cannot bypass another
                -- member's outstanding check. Visit one known spot at a time.
                check=g
            end
        end
        if dead then
            ds[g]=ds[g] or now
            -- Re-sent while still dead and unrescued, at most once per
            -- release_order_ms: a message that never arrived is not a stall.
            if on and g~=obs.selfGuid and now-ds[g]>=T.release_order_ms and (not number(ro[g]) or now-ro[g]>=T.release_order_ms) then
                candidates[#candidates+1]=g
            end
        end
    end
    if rescuer then return end
    local best
    for _,g in ipairs(candidates) do if not best or g<best then best=g end end
    if best and check then
        local at=seenAt[check]
        return nil,{guid=check,x=at.x,y=at.y,z=at.z}
    end
    return best
end
local function next_signal(plan,stage,capability,fields,extra)
    plan.stage=stage;plan.pendingSignal={capability=capability,fields=fields}
    local cur=plan.current
    if cur and cur.pullTeam and cur.pullId and fields.body=="abort|"..cur.pullId then
        plan.pendingSignal.pullTeam=cur.pullTeam
    end
    for k,v in pairs(extra or {}) do plan.pendingSignal[k]=v end
end
-- A reload between proposing an advance read and reserving it fences
-- even its rejection. Nothing can answer that read. Use the same quiet
-- interval as travel, and never retire a write or invent a receipt.
local function waiting_for_plan_signal(plan,frame)
    local op=plan.signal
    if not op or op.settled then return false end
    if op.uncertain or op.capability~="instance_entry_status" and op.capability~="plan_route_leg" then return true end
    local now=frame.clock and frame.clock.monotonicMs
    if not number(now) or not host_ledger_idle(frame) then op.quietSinceMs=nil;return true end
    if not number(op.quietSinceMs) or now<op.quietSinceMs then op.quietSinceMs=now end
    local tuning=instance_entry and instance_entry.tuning
    if now-op.quietSinceMs<(tuning and tuning.unanswered_read_ms or 3000) then return true end
    plan_note(plan,{event="advance_read_unanswered",requestId=op.requestId,capability=op.capability,ms=now-op.quietSinceMs})
    plan.signal=nil
    if plan.current and plan.current.advance then plan.current.readUnanswered=true end
    return false
end
-- One decision for the plan while no ordinary task owns the slot.
local plan_step,fallback_anchor
-- Push a boss step as this clear_area's child plan; plan_step awaits it and
-- pops its result. The child keeps the parent's body, visit and anchor binding.
local function push_boss_step(plan,obs,bstep,why,frame,sequence,in_combat,can_act)
    local tries=boss_tries(obs)
    tries[bstep.key]=(tries[bstep.key] or 0)+1
    plan.serial=plan.serial+1
    local sub={id=plan.id.."-b"..plan.serial,kind=bstep.kind,parentId=plan.id,entry=bstep.entry,serial=0,pulls=0,
        attempts={},skipped={},history={},exclude={},sessionId=plan.sessionId,selfGuid=plan.selfGuid,visitId=plan.visitId,
        mapId=plan.mapId,anchor={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z},patrolPassed=plan.patrolPassed}
    sub.pullTeam=bstep.pullTeam
    if bstep.kind=="boss_script" then sub.script=bstep.script;sub.targetGuid=bstep.targetGuid;sub.stage="script_walk"
    else sub.bossGuid=bstep.targetGuid;sub.stopYards=bstep.stopYards;sub.stage="boss_wait";sub.returnHome=bstep.returnHome;sub.unseenMs=plan.bossUnseenMs
        sub.meet,sub.meetYards,sub.goGetMs=bstep.meet,bstep.meetYards,bstep.goGetMs
        sub.meetAvoidYards,sub.meetFloor=bstep.avoidYards,bstep.floorYards end
    plan_note(plan,{event="boss_step_started",kind=sub.kind,id=sub.id,targetGuid=bstep.targetGuid,entry=bstep.entry,
        script=sub.script,stopYards=sub.stopYards,reason=why})
    plan.current=nil;plan.stage="gather"
    if plan.dryRun then plan_end(plan,"dry_run");return end
    plan.sub=sub
    return plan_step(plan,obs,frame,sequence,in_combat,can_act)
end
-- Joel, 15 Dec: companions never stop. "As soon as combat ends you start a
-- timer. If it hits 60 seconds and you aren't attacking the next thing, you
-- fucked up." Khadgar, DMW 16 Dec 09:46-10:01 (c1127-c1129): fifteen minutes
-- with no pull while every plan kept "trying" (LOS-refused shots, advances
-- refused at patrol paths, plans ended at anchor_in_patrol_path). Trying is
-- not attacking. From ladder_start_ms after combat end (inside the 60 s) the
-- plan climbs a ladder, reported in plan.ladder:
--   1 retry: forget this plan's skips so choose_target pulls at once;
--   2 intercept: go and get the nearest observed patrol (walk to its path,
--     engage it, bring it home), bounded by ladder_go_get_ms;
--   3 step: a random walkable step (regain_floor walkable);
--   4 relog: a self relog when the party is safe (regain_floor relog).
-- A rung that cannot act falls through to the next at once; one that acts
-- holds the next for ladder_rung_ms. Then rung 1 again. Combat (the idle
-- clock) resets it. Grommash, review of 926: starting at 60 s guaranteed the
-- breach, and a 120 s intercept put the first attack near 195 s.
local ladder_rungs={"retry","flank","intercept","step","relog"}
local function flank_range(plan,obs)
    local rank=(obs.spells or {})[tostring(plan.spellId)] or {}
    return (number(rank.maxRange) and rank.maxRange>0 and rank.maxRange or 30)-M.plan_tuning.shot_margin
end
-- Height surveys and route reads can outlive the target's position.
-- Recheck the same standoff and neighboring packs at the observed height.
local function flank_clear(plan,obs,g,q,level)
    local T=M.plan_tuning
    local npc=(obs.targets or {})[g]
    local tp=alive(npc) and position(npc,obs.mapId)
    if not tp then return false end
    local shot,inner=flank_range(plan,obs),plan_aggro(npc,level)+2
    if shot-2<=inner or flat(q,tp)<=inner or not near(q,tp,shot) then return false end
    for og,other in pairs(obs.targets or {}) do
        local p=og~=g and alive(other) and other.factionTemplateHostileToSelf~=false and position(other,obs.mapId)
        local r=p and floor_radius(p,plan_aggro(other,level)+T.advance_clear_yards,q.z)
        if r and flat(p,q)<r then return false end
    end
    if M.rejected_origin(plan,q) then return false end
    for _,b in ipairs(plan.blockedAnchors or {}) do if flat(b,q)<T.blocked_anchor_yards then return false end end
    return not patrol_hit(obs,q,level)
end
-- Flank candidates for the nearest target a retry cleared and the next pass
-- skipped again (with anySkipped: any skipped target; once per target per
-- plan): points beside the target, off
-- the line from the anchor (90 degrees first, then 60, 120, 30, 150, either
-- side), between the target's aggro and the pull spell's range, on the
-- anchor's floor height. It must lie within the plan's area of the anchor,
-- outside every other creature's aggro plus advance_clear_yards, off the
-- blocked anchors, outside every observed patrol's path (patrol_hit), and the
-- straight way to it must be clear (way_clear). Up to flank_candidates
-- points for that target, best first; their floor is surveyed before one is
-- taken (flank_survey).
flank_anchor=function(plan,obs,anySkipped)
    local T=M.plan_tuning
    if not plan.anchor or not anySkipped and type(plan.retried)~="table" then return end
    local self=(obs.players or {})[obs.selfGuid] or {}
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local a=plan.anchor
    local cands={}
    for g in pairs(plan.skipped or {}) do
        local npc=(anySkipped or plan.retried[g]) and not (plan.flanked or {})[g] and (obs.targets or {})[g]
        local tp=npc and alive(npc) and position(npc,obs.mapId)
        if tp then
            local d=flat(tp,a);local k=#cands+1
            while k>1 and cands[k-1].d>d do cands[k]=cands[k-1];k=k-1 end
            cands[k]={g=g,npc=npc,p=tp,d=d}
        end
    end
    local shot=flank_range(plan,obs)
    local area=number(plan.areaYards) and plan.areaYards or 60
    local angles={90,-90,60,-60,120,-120,30,-30,150,-150}
    local out
    for _,c in ipairs(cands) do
        local rt=plan_aggro(c.npc,level)
        if shot-2>rt+2 then
            local R=rt+(shot-rt)*.6
            local ux,uy=a.x-c.p.x,a.y-c.p.y
            local n=math.sqrt(ux*ux+uy*uy)
            if n<.01 then ux,uy=1,0 else ux,uy=ux/n,uy/n end
            for _,deg in ipairs(angles) do
                local t=deg*0.017453292519943295
                local cs,sn=math.cos(t),math.sin(t)
                local q={x=c.p.x+R*(ux*cs-uy*sn),y=c.p.y+R*(ux*sn+uy*cs),z=a.z}
                local ok=flat(q,a)<=area and flat(q,a)>=(T.gather_yards or 10)
                if ok and flank_clear(plan,obs,c.g,q,level) and way_clear(obs,a,q) then
                    out=out or {};out[#out+1]={x=q.x,y=q.y,z=q.z,angle=deg}
                    if #out>=(T.flank_candidates or 6) then return out,c.g end
                end
            end
            if out then return out,c.g end
        end
    end
end
-- Start a flank: survey the candidates' floor (stage flank_survey).
local function start_flank(plan,obs,anySkipped)
    local cands,g=flank_anchor(plan,obs,anySkipped)
    if not cands then return end
    plan.flanked=plan.flanked or {};plan.flanked[g]=true
    local pts={}
    for _,q in ipairs(cands) do pts[#pts+1]={x=q.x,y=q.y,z=q.z} end
    plan.current={flank=true,targetGuid=g,cands=cands,flankGroup=((obs.party or {}).group or {}).groupGuid}
    next_signal(plan,"flank_survey","ground_layers",{mapId=plan.mapId,points=pts})
    return true
end
-- Every floor recovery, including an off-mesh jump, shares the same
-- watchdog. A pending press keeps its own receipt after the plan moves on.
local function start_ladder_child(plan,cmd,now)
    plan.serial=plan.serial+1;plan.child=cmd.id;plan.childKind="regain_floor"
    plan.ladderChild=cmd.id
    plan.ladderSince=number(now) and {id=cmd.id,at=now,relog=cmd.relog and true or nil} or nil
    M.on_event({kind="command",value=cmd})
    if not state.next or state.next.id~=plan.child then plan.child=nil;plan.ladderChild=nil;plan.ladderSince=nil;return end
    return "child"
end
local function ladder_rung(plan,obs,rung,now)
    local T=M.plan_tuning
    if rung=="retry" then
        local any=next(plan.skipped or {})~=nil or next(plan.frontierSkipped or {})~=nil or
            type(plan.ambushFailures)=="table" and next(plan.ambushFailures)~=nil or plan.patrolWait~=nil
        if not any then return end
        -- Remember what this retry cleared: the flank rung acts on a target
        -- the next pass skips again.
        -- Khadgar, DMW 17 Dec 03:54-04:12 (c1504, c1505): Eldreth with no
        -- navmesh within 60 yd and no sight firing point were skipped, the
        -- retry cleared the skips, and the same survey skipped them again,
        -- for 17 min with no pull. From one anchor a target is retried at
        -- most retry_skip_limit times; after that it stays skipped (and is
        -- remembered as unreachable at the plan's end), and a retry with
        -- nothing else to clear falls through to the next rung.
        local T=M.plan_tuning
        local key=plan.anchor and number(plan.anchor.x) and number(plan.anchor.y) and
            (math.floor(plan.anchor.x+.5)..":"..math.floor(plan.anchor.y+.5)) or "none"
        if plan.retryAnchor~=key or type(plan.retryCounts)~="table" then plan.retryAnchor,plan.retryCounts=key,{} end
        local keep,cleared={},false
        for g,why in pairs(plan.skipped or {}) do
            local n=(plan.retryCounts[g] or 0)+1
            if n>(T.retry_skip_limit or 1) then keep[g]=why else plan.retryCounts[g]=n;cleared=true end
        end
        if not cleared and next(plan.frontierSkipped or {})==nil and
           not (type(plan.ambushFailures)=="table" and next(plan.ambushFailures)~=nil) and plan.patrolWait==nil then return end
        plan.retried={}
        for g in pairs(plan.skipped or {}) do plan.retried[g]=true end
        plan.skipped=keep;plan.frontierSkipped={};plan.timeoutSkips=nil;plan.ambushFailures=nil;plan.patrolWait=nil
        return "retry"
    elseif rung=="flank" then
        -- Khadgar, DMW 16 Dec 20:57-21:07: retry, step and intercept were
        -- all no-ops: a retry only cleared the skips, and the same survey
        -- from the same anchor skipped the same targets again. The flank
        -- rung changes the inputs: the anchor moves to the side of the
        -- nearest target skipped again after a retry, so the survey, sight
        -- and firing points are judged from somewhere else.
        if not start_flank(plan,obs) then return end
        return "child"
    elseif rung=="intercept" then
        -- Khadgar, DMW 16 Dec 10:30: waiting for patrols that never come
        -- put 3-5 min between pulls. The tank goes and gets the nearest
        -- observed patrol: it walks to the point where the patrol's observed
        -- path (its server route ahead first, then where it walked) comes
        -- nearest the anchor on this floor and clear of other packs, engages
        -- it there and brings it home. The party holds at the anchor.
        -- DMW 16 Dec 16:18 wipe: with the plan's own pull on one patrol
        -- unresolved, the intercept went for a second patrol, and both came.
        -- A meet point is refused while another observed patrol's path, or
        -- an unresolved pull, comes within that creature's reach as way_clear
        -- measures it (level-adjusted clearance plus a body edge); the next
        -- nearest patrol is tried instead.
        local b=state.patrols
        local book=type(b)=="table" and b.visitId==obs.visitId and b.mapId==obs.mapId and type(b.creatures)=="table" and b.creatures or {}
        local function path_of(row)
            local out={}
            local route=type(row.route)=="table" and type(row.route.samples)=="table" and (tonumber(row.route.packets) or 0)>=(T.patrol_route_min_packets or 2) and row.route.samples or {}
            for _,list in ipairs({route,type(row.samples)=="table" and row.samples or {}}) do
                for _,q in ipairs(list) do if number(q.x) and number(q.y) and number(q.z) then out[#out+1]=q end end
            end
            return out
        end
        local cands={}
        for g,row in pairs(book) do
            local npc=(obs.targets or {})[g];local q=npc and position(npc,obs.mapId)
            local miss=type(state.interceptMiss)=="table" and state.interceptMiss[g]
            if number(miss) and number(now) and now>=miss and now-miss<(T.intercept_miss_ms or 180000) then q=nil end
            if is_patrol(row) and q and alive(npc) and npc.attackable==true and npc.protected~=true and npc.engaged~=true and
               npc.factionTemplateHostileToSelf==true and not excluded(plan,npc) then
                local d=dist3(q,plan.anchor);local k=#cands+1
                while k>1 and cands[k-1].d>d do cands[k]=cands[k-1];k=k-1 end
                cands[k]={g=g,d=d}
            end
        end
        if #cands==0 then return end
        local unresolved={}
        for g in pairs(type(plan.ambushFailures)=="table" and plan.ambushFailures or {}) do unresolved[g]=true end
        -- The plan's own pending target counts too, by position and path:
        -- 16:18, the intercept went for a second patrol while this one was
        -- still unpulled, and both came (nit, 951).
        if plan.targetGuid and (plan.pulls or 0)==0 then unresolved[plan.targetGuid]=true end
        if type(plan.patrolWait)=="table" and plan.patrolWait.guid then unresolved[plan.patrolWait.guid]=true end
        local danger=(T.aggro_base or 20)+(T.aggro_margin or 3)
        -- way_clear's reach: the level-adjusted creature clearance plus a
        -- body edge, else the default danger radius.
        local cl=encounter_movement_points and encounter_movement_points.creature_clearances and
            encounter_movement_points.creature_clearances(obs,{}) or {}
        local function reach_of(g) return number(cl[g]) and cl[g]+(T.way_edge_yards or 1.5) or danger end
        for _,c in ipairs(cands) do
            local best=c.g
            local row=book[best];local npc=obs.targets[best]
            -- Other creatures whose reach a meet point must keep clear of.
            -- Creatures walking with this patrol come with it anyway: part of
            -- the same pull, not a second one (DMW 16 Dec 17:09: a group of
            -- four patrollers each blocked the others' meet points for good).
            -- Walking with it means beside it now AND heading the same way:
            -- a separate patrol passing close in another direction still
            -- blocks (Grommash, re-review of 951; the 16:18 shape).
            local here=position(npc,obs.mapId)
            local hd=row and type(row.heading)=="table" and row.heading
            local others={}
            for g,o in pairs(obs.targets or {}) do
                local op0=position(o,obs.mapId)
                local oh=book[g] and type(book[g].heading)=="table" and book[g].heading
                local with=hd and oh and here and op0 and flat(here,op0)<=(T.pack_with_yards or 12) and math.abs(here.z-op0.z)<=(T.patrol_floor_yards or 10) and
                    hd.x*oh.x+hd.y*oh.y>=(T.pack_with_heading or 0.7)
                if g~=best and not with and alive(o) and o.engaged~=true and o.factionTemplateHostileToSelf==true then
                    local reach=reach_of(g)
                    local pts={}
                    local op=position(o,obs.mapId)
                    if op then pts[1]=op end
                    if book[g] and is_patrol(book[g]) or unresolved[g] then
                        for _,q in ipairs(book[g] and path_of(book[g]) or {}) do pts[#pts+1]=q end
                        others[#others+1]={g=g,reach=reach,pts=pts,path=true}
                    elseif op then
                        others[#others+1]={g=g,reach=reach,pts=pts}
                    end
                end
            end
            local function safe(q)
                for _,o in ipairs(others) do
                    for _,op in ipairs(o.pts) do
                        if (op.x-q.x)^2+(op.y-q.y)^2<o.reach^2 and math.abs(op.z-q.z)<=(T.patrol_floor_yards or 10) then return false,o.g end
                    end
                end
                return true
            end
            local meet,meetd,blocker
            local route=type(row.route)=="table" and type(row.route.samples)=="table" and (tonumber(row.route.packets) or 0)>=(T.patrol_route_min_packets or 2) and row.route.samples or {}
            for _,list in ipairs({route,type(row.samples)=="table" and row.samples or {}}) do
                for _,q in ipairs(list) do
                    if number(q.x) and number(q.y) and number(q.z) and math.abs(q.z-plan.anchor.z)<=T.advance_floor_yards then
                        local ok,why=safe(q)
                        if ok then
                            local d=flat(q,plan.anchor)
                            if not meetd or d<meetd then meet,meetd={x=q.x,y=q.y,z=q.z},d end
                        else blocker=blocker or why end
                    end
                end
                if meet then break end
            end
            if meet then
                plan.skipped[best]=nil;plan.frontierSkipped[best]=nil
                return "push",{kind="boss_pull",entry=npc_entry(npc),targetGuid=best,key="intercept:"..best,stopYards=T.boss_stop_yards,
                    returnHome=true,meet=meet,meetYards=T.intercept_meet_yards or 27,goGetMs=T.ladder_go_get_ms or 45000,
                    avoidYards=danger,floorYards=T.advance_floor_yards}
            end
            -- Noted when the blocker changes, not on every rung pass, so a
            -- patrol-heavy area does not push older history out (nit, 951).
            plan.interceptBlockers=type(plan.interceptBlockers)=="table" and plan.interceptBlockers or {}
            if plan.interceptBlockers[best]~=blocker then
                plan.interceptBlockers[best]=blocker
                plan_note(plan,{event="intercept_skipped",targetGuid=best,blocker=blocker})
            end
        end
        return
    end
    local cmd={task="regain_floor",id=plan.id.."-n"..(plan.serial+1)}
    if rung=="step" then cmd.walkable={radius=T.never_stop_step_yards or 8}
    else
        -- DMW 16 Dec 10:12 and 10:16: the relog came at 102-219 s idle,
        -- twice in four minutes, while targets were in reach and only the
        -- pulls missed; each relog cost about 30 s. A relog is the last
        -- resort: after ladder_relog_ms idle, at most once per
        -- ladder_relog_gap_ms.
        local idle=number(now) and number(plan.idleSince) and now-plan.idleSince or 0
        if idle<(T.ladder_relog_ms or 300000) then return end
        if number(state.ladderRelogAt) and number(now) and now>=state.ladderRelogAt and now-state.ladderRelogAt<(T.ladder_relog_gap_ms or 600000) then return end
        if not relog_party_safe(obs) then return end
        state.ladderRelogAt=now
        cmd.relog="never_stop_ladder"
    end
    return start_ladder_child(plan,cmd,now)
end
-- PlanBodyMotionContext traces a jump to first support within its
-- 1.1 s BodyMotionHorizon. The press duration and a close teammate
-- do not stop the body in mid-air. Check the whole reachable path.
offmesh_clear=function(obs,p,q)
    local T=M.plan_tuning
    local self=obs.players[obs.selfGuid]
    local d=flat(p,q)
    if d<.5 or math.abs(q.z-p.z)>(T.advance_floor_yards or 6) then return false end
    local speed=number(self.groundRunSpeed) and self.groundRunSpeed>0 and self.groundRunSpeed or 7
    local f=speed*1.1/d
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    return way_clear(obs,p,{x=p.x+(q.x-p.x)*f,y=p.y+(q.y-p.y)*f,z=p.z},nil,nil,level)
end
-- A verified plan_route_leg can cross a short connector onto the mesh.
-- TravelTo checks its own start. Count only separate, stopped, no-write
-- replies from this clear's actual advance children, never its route reads
-- or the individual replans inside the native travel stall ladder.
function M.origin_pose(plan,o,task,landed)
    local me=(o.players or {})[o.selfGuid]
    local nav,ia=o.navigation or {},o.interaction or {}
    local h=o.selfMovementHealth or {}
    if h.knockbackUnlanded or h.ownFalling then return end
    if plan.kind~="clear_area" or plan.ownerEnded or plan.stage=="end" or
       plan.sessionId~=o.sessionId or plan.selfGuid~=o.selfGuid or plan.visitId~=o.visitId or plan.mapId~=o.mapId or
       o.hostOwned~=true or o.hostRequested~=true or nav.independent~=true or nav.following==true or
       (nav.movementOwner or {}).active==true or nav.motionUnconfirmed==true or (o.recovery or {}).active==true or
       (o.recovery or {}).motionPending==true or not alive(me) or me.movementKnown~=true or me.moving==true or
       me.combatKnown~=true or me.inCombat==true or not guid(me.positionRevision) or party_fighting(o) then return end
    if ia.owner and ia.owner~="" and (ia.owner~="exploration" or not task or task.id~=plan.child or
       not task.token or ia.token~=task.token) then return end
    local q=landed and position(me,o.mapId) or witnessed_position(me,o.mapId)
    local team=M.pull_team(o)
    if not q or not team then return end
    for _,m in ipairs(o.party.group.members) do
        local p=o.players[m.guid]
        if not m.online or not alive(p) or p.healthKnown and p.health==0 or not position(p,o.mapId) or
           p.combatKnown~=true or p.inCombat==true then return end
    end
    q.team,q.revision,q.written=team,me.positionRevision,me.writtenPositionRevision
    q.owner,q.follow=nav.ownerGuid,nav.followRevision
    return q
end
function M.same_origin(a,b)
    return a and b and a.revision==b.revision and a.written==b.written and
        a.owner==b.owner and a.follow==b.follow and a.team==b.team and near(a,b,.0001)
end
function M.watch_origin(plan,task,o)
    local op=task and task.operation
    local pending=plan.originAwait
    if pending then
        local nav,g=o.navigation or {},pending.from
        local group=(o.party or {}).group or {}
        -- Never adopt an old landing under another controller, visit or
        -- membership. Transient combat/lease gaps require fresh evidence.
        if plan.sessionId~=o.sessionId or plan.selfGuid~=o.selfGuid or plan.visitId~=o.visitId or
           plan.mapId~=o.mapId or nav.following or nav.independent==false or
           nav.ownerGuid and g.owner~=nav.ownerGuid or nav.followRevision and g.follow~=nav.followRevision or
           (nav.movementOwner or {}).active or group.known and M.pull_team(o)~=g.team then pending.replaced=true end
        if pending.first and not M.same_origin(pending.first,M.origin_sample(plan,o,state.observed.sequence)) then
            pending.first=nil
        end
    end
    local guard=task and task.originGuard and not task.originIssued
    if not (plan.originMiss or op and op.origin or guard) then return end
    local p=M.origin_pose(plan,o,task)
    if not M.same_origin(p,plan.originMiss) then plan.originMiss=nil end
    if op and op.origin and not M.same_origin(p,op.origin) then op.origin=nil end
    if guard and not M.same_origin(p,task.originGuard) then finish(task,"travel_origin_changed") end
end
-- Match the emitted, length-bounded diagnostic in full. A failure at the
-- destination, a creature clearance or an arbitrary suffix is not evidence.
function M.origin_error(message)
    local replan="replan(after exploration_navigation_unavailable)=exploration_navigation_unavailable > "
    return message=="client navmesh planner: find navigation path: start: sample is outside ground polygon; stall_recovery: "..
        replan..replan..replan.."sidestep_left(after exploration_navigation_unavailable)=exploration_navigation_unavailable > replan(after sidestep)=exp"
end
function M.origin_receipt(plan,task,r)
    local op=task.operation
    local p=r.payload or {}
    if not op or op.capability~="travel_to" or p.capability~="travel_to" or
       plan.childKind~="advance" or plan.child~=task.id then return end
    local last,x=plan.originMiss,op.origin
    plan.originMiss=nil
    if not x or not guid(r.action_id) or r.outcome~="settled_unverified" or p.policy_request_id~=x.request or
       p.phase~="travel_to_returned" or p.transport_written~=false or p.effect_observed~=false or
       p.reconciliationRequired or p.transport_outcome_unknown or p.correlation_ambiguous or p.grpc_status or p.error or
       task.finishing or task.uncertain or plan.advanceBlocked or not op.token or op.token~=task.token or task.leaseVisit~=plan.visitId or
       op.sessionId~=plan.sessionId or op.selfGuid~=plan.selfGuid or op.visitId~=plan.visitId or op.mapId~=plan.mapId then return end
    local s=p.result or {}
    local q=s.position or {}
    if s.sessionId~=plan.sessionId or s.selfGuid~=plan.selfGuid or s.interactionOwner~="exploration" or
       s.moving~=false or s.traveling~=false or s.motionUnconfirmed~=false or s.navAvailable~=false or
       s.reason~="exploration_navigation_unavailable" or not M.origin_error(s.navReason) or
       q.known~=true or q.mapKnown~=true or q.mapId~=plan.mapId or q.revision~=x.client or q.estimated~=false or
       not number(q.x) or not number(q.y) or not number(q.z) or not near(q,x,.0001) then return end
    x.action,x.child=r.action_id,task.id
    x.twice=M.same_origin(x,last) and last.client==x.client and newer_revision(x.action,last.action) and
        x.request~=last.request and x.child~=last.child or nil
    plan.originMiss=x
end
-- The clear, not the short-lived ladder child, owns this one input's
-- receipt. A watchdog or defense may retire the child before its landing.
function M.origin_outcome(plan,event)
    local a=plan.originAwait
    local r=event.receipt
    local p=r.payload or {}
    if a.phase or p.policy_request_id~=a.request or p.capability~="move_body" or
       not guid(r.action_id) or not newer_revision(r.action_id,a.from.action) or
       a.action and a.action~=r.action_id then return end
    a.action=r.action_id
    if p.transport_outcome_unknown or p.correlation_ambiguous or p.reconciliationRequired or p.motion_unconfirmed then return end
    local bound=p.self_guid==plan.selfGuid and p.visit_id==plan.visitId and p.sequence_id==a.sequence
    -- Host rejection happens before the body RPC and has no motion
    -- sequence. Inside the RPC only explicit pre-write refusals qualify.
    local rpc=p.phase=="admission_rejected" and (p.grpc_status=="FailedPrecondition" or
        p.grpc_status=="InvalidArgument" or p.grpc_status=="NotFound" or p.grpc_status=="PermissionDenied")
    local preflight=p.phase=="policy_spell_bridge_unavailable" or p.phase=="missing_action_origin"
    local refused=not p.grpc_status and (p.phase=="local_physics_refused" or p.phase=="body_scope_not_dispatched")
    if r.outcome=="not_dispatched" and p.transport_written==false and
       (p.admissionRejected==true and not p.phase and not p.effect_observed and
        not p.sequence_id and not p.self_guid and not p.visit_id or
        bound and p.effect_observed==false and (refused or rpc or preflight)) then
        if not a.replaced then plan.originAwait=nil end
    elseif bound and r.outcome=="settled_unverified" and p.transport_written==true and not p.grpc_status and
           not p.error and (p.phase=="body_input_written" or p.phase=="body_settled_written") then
        a.phase=p.phase;a.received=event.sequence
    end
end
function M.origin_sample(plan,o,seq)
    local a=plan.originAwait
    if a.replaced or not a.phase or not newer_revision(seq,a.received) then return end
    local me=(o.players or {})[o.selfGuid]
    local body=(o.navigation or {}).bodyMovement or {}
    local p=M.origin_pose(plan,o,nil,true)
    local g=a.from
    if not p or p.team~=g.team or p.owner~=g.owner or p.follow~=g.follow or me.positionInferred or
       body.sequenceId~=a.sequence or body.visitId~=plan.visitId or body.phase~=a.phase or
       body.transportWritten~=true or body.positionEstimated~=true or not number(body.x) or not number(body.y) or
       not number(body.z) or not near(p,body,.0001) or
       not (me.positionEstimated and p.revision==g.revision and newer_revision(p.written,g.client) or
           not me.positionEstimated and newer_revision(p.revision,g.revision)) then return end
    local T=M.plan_tuning
    if not near(plan.anchor,g,T.home_yards) or math.abs(p.z-g.z)>T.advance_floor_yards then return end
    -- Native physics may settle a short vertical gap in place instead
    -- of jumping. Require actual descent in that distinct outcome.
    local d=flat(p,g)
    if a.phase=="body_settled_written" then
        if d>.01 or p.z>=g.z-.0001 then return end
    else
        local f=flat(a.toward,g)
        if d<=.5 or f<.5 or d>a.limit or
           math.abs((p.x-g.x)-(a.toward.x-g.x)*d/f)>.05 or
           math.abs((p.y-g.y)-(a.toward.y-g.y)*d/f)>.05 then return end
    end
    local level=me.levelKnown and me.level or 1
    if not advance_blocked(plan,p) and advance_clear(o,level,p) and way_clear(o,g,p,nil,nil,level) then return p end
end
-- The start, previous advances and fight history can all name the
-- same bad point. Keep that history, but never choose the rejected
-- pose as a retreat. A five-yard blocked zone would include good ground.
function M.rejected_origin(plan,q)
    if not plan.rejectedOrigins or not q then return end
    for _,p in ipairs(plan.rejectedOrigins) do
        if near(p,q,.0001) then return true end
    end
end
function M.reject_origin(plan,from)
    if M.rejected_origin(plan,from) then return end
    plan.rejectedOrigins=plan.rejectedOrigins or {}
    local list=plan.rejectedOrigins
    list[#list+1]={x=from.x,y=from.y,z=from.z}
    if #list>M.plan_tuning.max_known_anchors then
        -- remember_anchor keeps the original start across all rolls.
        -- Preserve its rejection too, even when it was not the first.
        local drop=near(list[1],(plan.anchors or {})[1],.0001) and 2 or 1
        for i=drop+1,#list do list[i-1]=list[i] end
        list[#list]=nil
    end
end
function M.origin_landing(plan,o,seq)
    local a=plan.originAwait
    local p=M.origin_sample(plan,o,seq)
    if not p then a.first=nil;return end
    if not M.same_origin(a.first,p) then p.sequence=seq;a.first=p;return end
    if not newer_revision(seq,a.first.sequence) then return end
    -- Replace only the failed local anchor. No frontier credit, timer
    -- reset or route authority. The next route is planned afresh.
    M.reject_origin(plan,a.from)
    plan.anchor={x=p.x,y=p.y,z=p.z}
    if M.rejected_origin(plan,plan.prevAnchor) then plan.prevAnchor=nil end
    M.reset_cap(plan)
    plan.originAwait=nil
    return true
end

-- Khadgar, DMW 17 Dec 01:52-02:03: eleven minutes with no pull. The tank
-- stood off the ground mesh: every pull's route read, the floor survey and
-- the ladder's clearance-checked steps were refused ("start: sample is
-- outside ground polygon"), plan after plan. A hand-sent jumping move_body
-- step toward the party fixed it. Off-mesh evidence is offmesh_evidence (2)
-- start-ground refusals noted in this plan since its last confirmed route
-- (plan_note); then, first on the ladder, a
-- straight jumping step (regain_floor toward, offmesh) toward the nearest
-- living teammate observed 3-40 yd away (they stand on walkable ground),
-- else the anchor. At most offmesh_steps (3) per pose: the count starts
-- again once the body has moved 2 yd.
local function offmesh_step(plan,obs,now)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid];local p=self and position(self,obs.mapId)
    if not p then return end
    local origin=plan.originMiss
    if not (origin and origin.twice and near(origin,plan.anchor,T.home_yards) and
       M.same_origin(origin,M.origin_pose(plan,obs))) then origin=nil end
    if not origin and (plan.offMeshEvidence or 0)<(T.offmesh_evidence or 2) then return end
    local S=state.offMesh
    if type(S)~="table" or S.visitId~=obs.visitId or flat(S,p)>2 then S={visitId=obs.visitId,x=p.x,y=p.y,n=0};state.offMesh=S end
    if S.n>=(T.offmesh_steps or 3) or origin and S.originUsed then return end
    if number(S.at) and number(now) and now>=S.at and now-S.at<(T.ladder_rung_ms or 15000) then return end
    local best,bd
    for _,m in ipairs(((obs.party or {}).group or {}).members or {}) do
        local pl=m.guid~=obs.selfGuid and (obs.players or {})[m.guid]
        local q=alive(pl) and witnessed_position(pl,obs.mapId)
        local d=q and flat(q,p)
        if d and d>=3 and d<=40 and (not bd or d<bd) and offmesh_clear(obs,p,q) then best,bd=q,d end
    end
    if not best and plan.anchor then
        local d=flat(plan.anchor,p)
        if d>=2 and offmesh_clear(obs,p,plan.anchor) then best=plan.anchor end
    end
    if not best then return end
    local cmd={task="regain_floor",id=plan.id.."-o"..(plan.serial+1),toward={x=best.x,y=best.y,z=best.z},offmesh=true}
    if not start_ladder_child(plan,cmd,now) then return end
    if origin then
        origin.limit=(number(self.groundRunSpeed) and self.groundRunSpeed>0 and self.groundRunSpeed or 7)*1.1+.05
        state.next.originGuard=origin;plan.originMiss=nil
    end
    S.n=S.n+1;S.at=now
    -- never_stop's caller reports plan.ladder.rung for a started child.
    plan.ladder={rung="offmesh_step",n=S.n,idleMs=number(now) and number(plan.idleSince) and now-plan.idleSince or nil}
    plan_note(plan,{event="never_stop",rung="offmesh_step",n=S.n,idleMs=number(now) and number(plan.idleSince) and now-plan.idleSince or nil,
        to={x=best.x,y=best.y,z=best.z}})
    return "child"
end
-- Returns "child" when a rung started a child, "retry" when the plan should
-- go on choosing now, nil when nothing happened.
local function never_stop(plan,obs,now,can_act)
    local T=M.plan_tuning
    if T.never_stop==false or not number(now) or not number(plan.idleSince) then return end
    local start=T.ladder_start_ms or 30000
    if now-plan.idleSince<start then plan.ladder=nil;return end
    if party_down_or_fighting(obs) then return end
    if plan.child or plan.current or not can_act then return end
    if offmesh_step(plan,obs,now) then return "child" end
    local L=state.ladder
    if type(L)~="table" or L.since~=plan.idleSince then L={since=plan.idleSince,n=0};state.ladder=L end
    if number(L.at) and now-L.at<(T.ladder_rung_ms or 15000) then return end
    -- Khadgar, DMW 16 Dec 21:49-23:14: the step rung fired 94 times with no
    -- fight between. A rung other than relog acts at most ladder_repeat_max
    -- times per idle period (no pull or fight since), so the ladder moves on
    -- to the next rung. With every rung spent, the counts start again after
    -- ladder_reset_ms.
    L.acts=type(L.acts)=="table" and L.acts or {}
    if L.exhaustedAt and now-L.exhaustedAt>=(T.ladder_reset_ms or 45000) then L.acts={};L.exhaustedAt=nil end
    local cap=T.ladder_repeat_max or 3
    for _=1,#ladder_rungs do
        L.n=L.n+1
        local rung=ladder_rungs[(L.n-1)%#ladder_rungs+1]
        local acted,bstep
        if rung=="relog" or (L.acts[rung] or 0)<cap then acted,bstep=ladder_rung(plan,obs,rung,now) end
        if acted then
            L.acts[rung]=(L.acts[rung] or 0)+1
            L.at=now
            plan.ladder={rung=rung,n=L.n,idleMs=now-plan.idleSince}
            plan_note(plan,{event="never_stop",rung=rung,n=L.n,idleMs=now-plan.idleSince,targetGuid=bstep and bstep.targetGuid or nil})
            return acted,bstep
        end
    end
    if not L.exhaustedAt then
        L.exhaustedAt=now
        plan_note(plan,{event="ladder_exhausted",n=L.n,acts=L.acts,idleMs=now-plan.idleSince})
        -- Gazlowe, review of 967 (Joel's 60 s rule): the counts start again
        -- after ladder_reset_ms (45 s), so a rung acts within a minute. No
        -- early relog here: DMW 16 Dec 10:12 relogs before ladder_relog_ms
        -- cost about 30 s each while targets were in reach.
    end
    L.at=now
end
-- A known-safe anchor to go back to (see anchor_back_to_fight), other than the
-- current one and not blocked: the latest fight anchor, the nearest reached
-- anchor (explore memory), or the arrival point.
-- Grommash, review of 938: a spot used as a way back in the last
-- fight_anchor_reuse_ms (backUsedAt) is skipped, so a new plan does not
-- return to the same spot and try the same targets again.
function fallback_anchor(plan,obs,now)
    local T=M.plan_tuning
    local function ok(q)
        if type(q)~="table" or not number(q.x) or not number(q.y) or not number(q.z) then return false end
        if plan.anchor and near(q,plan.anchor,T.gather_yards) then return false end
        if number(q.backUsedAt) and number(now) and now>=q.backUsedAt and now-q.backUsedAt<(T.fight_anchor_reuse_ms or 600000) then return false end
        if dead_anchor_at(plan,q,state.clockMs) then return false end
        if M.rejected_origin(plan,q) then return false end
        for _,b in ipairs(plan.blockedAnchors or {}) do if flat(b,q)<T.blocked_anchor_yards then return false end end
        for _,b in ipairs(state.blockedAnchors or {}) do
            if b.mapId==plan.mapId and number(b.x) and number(b.y) and flat(b,q)<T.blocked_anchor_yards and map_block_live(b) then return false end
        end
        return true
    end
    local list=type(state.fightAnchors)=="table" and state.fightAnchors or {}
    for i=#list,1,-1 do
        local q=list[i]
        if type(q)=="table" and q.mapId==plan.mapId and ok(q) then return q,"fight" end
    end
    local m=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored or nil
    if m and type(m.points)=="table" and plan.anchor then
        local best,bd
        for _,q in ipairs(m.points) do
            if ok(q) then
                local d=flat(q,plan.anchor)
                if not bd or d<bd then best,bd=q,d end
            end
        end
        if best then return best,"reached" end
    end
    if m and ok(m.arrival) then return m.arrival,"arrival" end
end
local plan_route_or_pull
function plan_step(plan,obs,frame,sequence,in_combat,can_act)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid]
    local now=frame.clock and frame.clock.monotonicMs
    local function wait(phase) plan.phase=phase;return {status={id=plan.id,kind=plan.kind,phase=phase,plan=plan_status(plan)}} end
    if number(now) then plan.lastNow=now end
    -- Remember where the party fought and won (an anchor with pulls that
    -- worked), across plans: an area whose targets all prove unreachable
    -- sends the plan back to one of these (anchor_back_to_fight). Keyed to
    -- the map, like explore memory: a relog starts a new visitId in the same
    -- instance, and the task state (this list with it) is exported.
    -- Grommash, review of 938: only after a kill there; never a wipe (a
    -- party member dead when the fight ends) or a patrol ambush.
    if in_combat or party_fighting(obs) then
        plan.fightSeen=type(plan.fightSeen)=="table" and plan.fightSeen or {}
        for g,npc in pairs(obs.targets or {}) do if type(npc)=="table" and npc.engaged==true then plan.fightSeen[g]=true end end
        if plan.anchor and not plan.fightAt then plan.fightAt={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z} end
        if type(plan.current)=="table" and plan.current.ambush then plan.fightAmbush=true end
    elseif type(plan.fightSeen)=="table" then
        local killed,wiped=false,false
        for g in pairs(plan.fightSeen) do
            local npc=(obs.targets or {})[g]
            if type(npc)=="table" and npc.present==true and npc.aliveKnown==true and npc.alive==false then killed=true end
        end
        for _,q in pairs(obs.players or {}) do
            if type(q)=="table" and q.present==true and q.aliveKnown==true and q.alive==false then wiped=true end
        end
        local at=plan.fightAt
        if killed and not wiped and not plan.fightAmbush and at and plan.mapId then
            local list=type(state.fightAnchors)=="table" and state.fightAnchors or {}
            local kept={}
            for _,q in ipairs(list) do
                if type(q)=="table" and number(q.x) and number(q.y) and number(q.z) and q.mapId==plan.mapId and
                   not near(q,at,T.home_yards*2) then kept[#kept+1]=q end
            end
            kept[#kept+1]={mapId=plan.mapId,visitId=plan.visitId,x=at.x,y=at.y,z=at.z,at=number(now) and now or nil}
            while #kept>(T.fight_anchor_memory or 6) do
                local k2={};for i=2,#kept do k2[#k2+1]=kept[i] end;kept=k2
            end
            state.fightAnchors=kept
            plan_note(plan,{event="fight_anchor_recorded",at=at})
        end
        plan.fightSeen=nil;plan.fightAt=nil;plan.fightAmbush=nil
    end
    -- A boss step runs as this plan's child (push/await/pop): step it while it
    -- lasts, then read its own result and resume clearing.
    -- Khadgar, DMW 16 Dec 11:55-12:04 and 12:07-12:16: a body pull's step
    -- waited out of combat for minutes (its own waits: party ready, patrol
    -- point, patrol to pass) while the parent's never-stop ladder could not
    -- run. A step still waiting to engage once the plan has been idle
    -- boss_wait_idle_ms (and the step boss_wait_min_ms) ends; its target is
    -- not stepped again for boss_idle_cut_ms, and the ladder acts.
    -- Grommash, review of 933: a step whose patrol is walking in is not
    -- cut. Every boss_wait_progress_yards the creature it waits on (the
    -- passing patrol, else its own target) closes on the pull point
    -- (plan.near, else the anchor) restarts
    -- the step's clock (931's progress rule); boss_wait_cap_ms after the
    -- step's own idle wait began ends it anyway, so a looping patrol cannot
    -- hold it. DMW 16 Dec 13:09-13:12: measured from the plan's idle time,
    -- the cap cut every step on its first tick once the plan had been idle
    -- for minutes. The clocks restart whenever the plan is not idle.
    local sb=plan.sub
    local idleNow=sb and sb.stage=="boss_wait" and not sb.meet and not in_combat and not party_down_or_fighting(obs) and
        number(now) and number(plan.idleSince)
    if sb and not idleNow then sb.waitSince=nil;sb.waitBest=nil;sb.waitFirst=nil end
    if idleNow and now-plan.idleSince>=(T.boss_wait_idle_ms or 45000) then
        sb.waitSince=sb.waitSince or now
        sb.waitFirst=sb.waitFirst or now
        -- The creature it waits on: the passing patrol, else its own target
        -- (a patrol target walking in toward the anchor).
        local pg=sb.phase=="waiting_for_patrol_to_pass" and sb.patrolDue or sb.bossGuid
        local ref=type(sb.near)=="table" and sb.near or sb.anchor
        local pp=guid(pg) and position((obs.targets or {})[pg],obs.mapId)
        if pp and type(ref)=="table" and number(ref.x) and number(ref.y) then
            local dd=math.sqrt((pp.x-ref.x)^2+(pp.y-ref.y)^2)
            if not number(sb.waitBest) or sb.waitBest-dd>=(T.boss_wait_progress_yards or 2) then
                if number(sb.waitBest) then sb.waitSince=now end
                sb.waitBest=dd
            end
        end
        local capped=now-sb.waitFirst>=(T.boss_wait_cap_ms or 30000)
        if capped or now-sb.waitSince>=(T.boss_wait_min_ms or 10000) then
            state.bossIdleCut=type(state.bossIdleCut)=="table" and state.bossIdleCut or {}
            if sb.bossGuid then state.bossIdleCut[sb.bossGuid]=now end
            plan_note(plan,{event="boss_wait_cut",id=sb.id,targetGuid=sb.bossGuid,phase=sb.phase,unready=sb.unready,
                idleMs=now-plan.idleSince,capped=capped or nil})
            boss_step_release(sb,obs)
            plan_end(sb,"boss_wait_idle")
        end
    end
    if plan.sub or plan.subResult then
        if plan.sub then
            local r=plan_step(plan.sub,obs,frame,sequence,in_combat,can_act)
            if plan.sub then
                if r and r.status then r.status.plan=plan_status(plan) end
                return r
            end
        end
        local res=plan.subResult or {};plan.subResult=nil
        if res.targetGuid and res.targetGuid==plan.pullFirst and res.reason~="patrol_never_passes" then
            local pn=(obs.targets or {})[res.targetGuid]
            if not (pn and pn.present==true and pn.aliveKnown==true and pn.alive==false) then
                -- DMW 16 Dec 00:26-00:29: the patrol walked out of sight
                -- (boss_not_observed) and the blocked pull waited on it again,
                -- looping. While unseen it no longer holds that pull.
                plan.patrolPassed=plan.patrolPassed or {};plan.patrolPassed[res.targetGuid]=true
                plan_note(plan,{event="pull_first_unseen_passed",targetGuid=res.targetGuid,reason=res.reason})
            end
            plan.pullFirst=nil
        end
        if res.reason=="patrol_never_passes" then
            plan_note(plan,{event="pull_patrol_first",targetGuid=res.patrolDue,blockedTarget=res.targetGuid})
            if guid(res.patrolDue) then plan.pullFirst=res.patrolDue end
        end
        if guid(res.wayBlocker) then
            -- Grommash, review of 933: a blocker's own way can be blocked in
            -- turn. The chain is counted per original target; past
            -- way_blocker_depth links the original is skipped for
            -- timeout_skip_ms and the chain ends.
            plan.wayChain=type(plan.wayChain)=="table" and plan.wayChain or {}
            local link=res.targetGuid and plan.wayChain[res.targetGuid]
            local origin=link and link.origin or res.targetGuid
            local depth=(link and link.depth or 0)+1
            if origin and depth>(T.way_blocker_depth or 3) then
                plan.skipped[origin]="way_blocker_chain"
                plan.timeoutSkips=type(plan.timeoutSkips)=="table" and plan.timeoutSkips or {}
                plan.timeoutSkips[origin]=now
                plan.wayBlocker=nil
                plan_note(plan,{event="way_blocker_chain_ended",targetGuid=origin,depth=depth,lastBlocker=res.wayBlocker})
            else
                plan.wayChain[res.wayBlocker]={origin=origin,depth=depth}
                plan.wayBlocker=res.wayBlocker
                plan_note(plan,{event="way_blocker_first",targetGuid=res.wayBlocker,blockedTarget=res.targetGuid,
                    origin=origin,depth=depth,reason=res.reason})
            end
        end
        local npc=res.targetGuid and (obs.targets or {})[res.targetGuid]
        local dead=npc and npc.present==true and npc.aliveKnown==true and npc.alive==false
        plan_note(plan,{event="boss_step_ended",kind=res.kind,id=res.id,targetGuid=res.targetGuid,entry=res.entry,
            script=res.script,reason=res.reason,targetDead=dead or nil})
        -- Khadgar, DMW 16 Dec 12:42-12:48: the same target cycled (shot
        -- refused, body pull ended without a fight) every 30-45 s for six
        -- minutes; bossTries decays on every death seen, so it never held.
        -- The second failed body pull step on a target in this plan skips
        -- it (decaying, timeout_skip_ms) and the clear takes another one.
        if res.targetGuid and not dead and res.kind=="boss_pull" and res.reason~="boss_dead" and res.reason~="boss_fight_ended" then
            plan.cycleFails=type(plan.cycleFails)=="table" and plan.cycleFails or {}
            local n=(plan.cycleFails[res.targetGuid] or 0)+1
            plan.cycleFails[res.targetGuid]=n
            if n>=(T.cycle_fail_limit or 2) and not plan.skipped[res.targetGuid] then
                plan.skipped[res.targetGuid]="repeat_cycle_failed"
                plan.timeoutSkips=type(plan.timeoutSkips)=="table" and plan.timeoutSkips or {}
                plan.timeoutSkips[res.targetGuid]=now
                plan_note(plan,{event="target_cycle_skipped",targetGuid=res.targetGuid,cycles=n,reason=res.reason})
            end
        end
        plan.current=nil
        if plan.stage~="end" then plan.stage="gather" end
    end
    if obs.sessionId~=plan.sessionId or obs.selfGuid~=plan.selfGuid then boss_step_release(plan,obs);plan_end(plan,"body_changed");return end
    if obs.visitId~=plan.visitId or obs.mapId~=plan.mapId then boss_step_release(plan,obs);plan_end(plan,"visit_changed");return end
    if self and self.aliveKnown==true and self.alive==false then
        -- A dead leader's boss pull is over: once resurrected in place he
        -- must not walk back at the boss on the old forced order.
        boss_step_release(plan,obs)
        plan_end(plan,"dead");return
    end
    local cur=plan.current
    local continuation
    -- A finished child: read its own report, then decide.
    if plan.child and not (state.current and state.current.id==plan.child) and not (state.next and state.next.id==plan.child) then
        local child=plan.child;local report=state.last and state.last.id==child and state.last or {reason=state.retired[child]}
        plan.child=nil
        if plan.childKind=="advance" then
            local p=position(self,obs.mapId);local to=plan.advanceTo
            local blocked=plan.advanceBlocked
            local hint=plan.floorHint;plan.floorHint=nil
            local cap,last=plan.capWalk,plan.capped
            plan.capWalk=nil;plan.capped=nil
            plan.advanceTo=nil;plan.advanceRoute=nil;plan.advanceBlocked=nil;plan.rampWalk=nil
            -- Stopped mid-walk by a newly observed creature or patrol zone on
            -- the remaining route: the point reached was clear on a validated
            -- route, so it is the new anchor, and an observed pullable
            -- blocker is pulled from there next.
            if blocked and p and flat(p,plan.anchor)>=T.min_advance_yards then
                to={x=p.x,y=p.y,z=p.z}
                plan_note(plan,{event="advance_stopped_mid_walk",stop=blocked.stop,blocker=blocked.blocker,at=to})
                if blocked.stop=="aggro_range" and guid(blocked.blocker) and frontier_blocker(plan,obs,blocked.blocker) then
                    plan.frontierPull=blocked.blocker
                end
            end
            if p and to and near(p,to,T.home_yards) then
                -- An advance toward another floor that ends on this floor
                -- (the route reaches no ramp) has not gained that floor: what
                -- could not be pulled or reached on the other floor still
                -- cannot. Forgetting it made DMW 15 Dec 12:00-14:20 walk
                -- between two ground-floor anchors with 0 pulls.
                local same=plan.advanceOtherFloor and math.abs(to.z-plan.anchor.z)<=T.advance_floor_yards
                -- Chained: cut short by the leg, but closer to the target by
                -- at least min_advance_yards. The target stays in the
                -- frontier; maxAdvances bounds the chain.
                local tq=same and plan.advanceCut and plan.advanceToward and position((obs.targets or {})[plan.advanceToward],obs.mapId)
                local chained=tq and flat(to,tq)<=flat(plan.anchor,tq)-T.min_advance_yards or nil
                plan_note(plan,{event="anchor_advanced",from=plan.anchor,to=to,towards=plan.advanceToward,floorNotReached=same and not chained or nil,chained=chained})
                plan.lastAdvanceYards=plan.advanceWalked;plan.advanceWalked=nil;plan.advanceCut=nil
                local skipped,frontier={},{}
                if same and chained then
                    skipped,frontier=plan.skipped or {},plan.frontierSkipped or {}
                elseif same then
                    local function elsewhere(g)
                        local q=position((obs.targets or {})[g],obs.mapId)
                        return q and math.abs(q.z-to.z)>T.advance_floor_yards
                    end
                    for g,why in pairs(plan.skipped or {}) do if elsewhere(g) then skipped[g]=why end end
                    for g in pairs(plan.frontierSkipped or {}) do if elsewhere(g) then frontier[g]=true end end
                    if plan.advanceToward then frontier[plan.advanceToward]=true end
                    for _,g in ipairs(plan.advanceGroup or {}) do frontier[g]=true end
                end
                if not blocked and report.phase=="complete" and report.position and not report.position.inferred and
                   self.positionInferred~=true and plan.childDefended~=child then
                    if same and not chained and last and not last.returned and
                       near(plan.anchor,last.to,1) and near(to,last.from,1) then
                        last.returned=true;plan.capped=last
                    else plan.capped=cap end
                end
                plan.prevAnchor=plan.anchor;plan.advancedToward=plan.advanceToward;plan.stragglerSince=nil
                local halt=not blocked and plan.advanceHalt
                if halt and frontier_blocker(plan,obs,halt) then
                    plan.frontierPull=halt
                    plan_note(plan,{event="advance_halt_pull",targetGuid=halt})
                else halt=nil end
                plan.advanceHalt=nil
                local fp=(blocked or halt) and plan.frontierPull or nil
                plan.anchor=to;plan.advances=plan.advances+1;plan.skipped=skipped;plan.frontierSkipped=frontier;plan.attempts={};plan.frontierPull=fp
                remember_anchor(plan,to,same and not chained and not fp)
                -- A cut detour has no live GUID to chain. Spend its hint on
                -- this gather only, after an actual improving arrival.
                -- A stopped pose may close an uncertain trip, but that
                -- trip does not earn another leg ahead of recovery.
                if hint and hint.child==child and same and not blocked and not halt and plan.childDefended~=child and
                   (state.lastMotionRecovery or {}).id~=child and
                   report.phase=="complete" and report.position and not report.position.inferred and
                   (hint.turn or flat(p,hint.goal)<=flat(plan.prevAnchor,hint.goal)-T.min_advance_yards) and
                   can_act and not in_combat and plan.stage=="gather" then
                    hint.revision=report.position.worldPositionRevision
                    if hint.turn then
                        -- Followers may still be finishing the first walk.
                        if not chained and self.positionInferred~=true and M.same_turn(plan,obs,hint) then
                            plan.turnProbe=hint
                        end
                    elseif (host_ledger_idle(frame) or frame.onlyExpiredAbilities) and floor_ready(plan,obs,hint) then continuation=hint end
                end
            else
                if plan.originMiss and plan.originMiss.child==child and
                   (blocked or plan.childDefended==child or report.phase~="blocked" or
                    report.reason~="exploration_navigation_unavailable" or not M.origin_error(report.navReason)) then
                    plan.originMiss=nil
                end
                plan_note(plan,{event="advance_failed",reason=report.reason,towards=plan.advanceToward})
                if plan.advanceToward then plan.frontierSkipped[plan.advanceToward]=true end
                for _,g in ipairs(plan.advanceGroup or {}) do plan.frontierSkipped[g]=true end
            end
            plan.advanceToward=nil;plan.advanceGroup=nil;plan.advanceOtherFloor=nil
        elseif plan.childKind=="regain_floor" then
            plan_note(plan,{event="regain_floor",reason=report.reason,steps=report.steps,error=report.error})
        elseif plan.childKind=="rez_check" then
            plan_note(plan,{event="rezzer_check_ended",reason=report.reason})
        elseif plan.childKind=="boss_walk" or plan.childKind=="script_walk" or plan.childKind=="boss_return" then
            -- The boss step reads where the body is; the walk's report is history.
            plan_note(plan,{event=plan.childKind.."_ended",reason=report.reason,phase=report.phase})
            if plan.childKind=="boss_walk" and plan.current then plan.current.walkEnded=true end
        elseif plan.childKind=="go_to" then
            local p=position(self,obs.mapId)
            if plan.childDefended==child then
                plan_note(plan,{event="return_home_paused_for_defense"})
            elseif not p or not near(p,plan.anchor,T.home_yards) then
                plan_note(plan,{event="return_home_failed",reason=report.reason,phase=report.phase})
                plan.homeFailed=(plan.homeFailed or 0)+1
            end
        else
            local reason=report.reason
            -- The plan's own watchdog cancel is not an owner cancel.
            if plan.childTimedOut and reason=="canceled" then reason="pull_child_timed_out" end
            plan.childTimedOut=nil
            plan_note(plan,{event="pull_child_ended",targetGuid=cur and cur.targetGuid,reason=reason,
                firingPoint=report.firingPoint,routeRefused=report.routeRefused,shotRefused=report.shotRefused,routeError=report.routeError,
                contact=report.contact and true or nil,go=report.cast and report.cast.receipt and report.cast.receipt.serverCastGo})
            local go=report.contact or report.cast and report.cast.receipt and report.cast.receipt.serverCastGo==true
            if plan.ownerEnded then plan.stage="end"
            elseif reason=="pull_child_timed_out" and not go and not in_combat and cur and not plan.targetGuid and
                   (not cur.ambush or type(plan.ambushFailures)=="table" and (plan.ambushFailures[cur.targetGuid] or 0)>=1) then
                -- Khadgar, DMW 16 Dec 03:24: one timed-out pull child on a
                -- target is enough; the plan goes to its next target rather
                -- than retrying this one (each retry cost 50 s). A first
                -- timed-out ambush still gets its one pull where the patrol
                -- stands (c419).
                plan.skipped[cur.targetGuid]="pull_child_timed_out"
                -- Khadgar, review of 903: the skip decays (timeout_skip_ms),
                -- like bossTries, so the target is tried again later.
                plan.timeoutSkips=type(plan.timeoutSkips)=="table" and plan.timeoutSkips or {}
                plan.timeoutSkips[cur.targetGuid]=now
                plan_note(plan,{event="target_skipped_after_timeout",targetGuid=cur.targetGuid})
                next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId})
                plan.current=nil
            elseif reason=="dead" or reason=="body_changed" or reason=="visit_changed" or reason=="canceled" or reason=="superseded" then
                plan.abortReason="pull_"..tostring(reason)
                if reason=="dead" or reason=="body_changed" or reason=="visit_changed" then plan_end(plan,plan.abortReason);return end
                next_signal(plan,"end","send_party_message",{body="abort|"..cur.pullId})
            elseif go or in_combat then
                -- Khadgar, DMW 16 Dec 17:09-17:19: an ambush whose patrol never
                -- came ended "go" with no fight, and restarting the idle clock
                -- here hid ten idle minutes from the ladder. Joel's idle is
                -- time since combat ended; combat itself clears the clock
                -- (plan_idle_clock), so a shot that lands needs no reset here.
                cur.shotAt=now;plan.stage="fight"
            else
                -- A route to a patrol stand can fail even on a temporary
                -- read error. Remember it only for this plan. Try another
                -- stand before the anchor, using a fresh child id. Surveyed
                -- firing points already have their own list of alternatives.
                if report.standRefused and cur.ambush and cur.ambush.standSource and report.firingPoint then
                    plan.badStands=plan.badStands or {}
                    plan.badStandIndex=(plan.badStandIndex or #plan.badStands)%16+1
                    plan.badStands[plan.badStandIndex]=report.firingPoint
                    if cur.index<T.max_firing_points then
                        local points=ambush_points(plan,obs,cur.targetGuid,cur.ambush)
                        for i,q in ipairs(points) do cur.points[cur.index+i]=q end
                    end
                end
                cur.index=cur.index+1;plan.stage="pull"
                -- Khadgar, DMW 16 Dec 11:20: a treant's shot was refused from
                -- five firing points in turn, each walk out and back costing
                -- the time between pulls. After refused_shot_limit refused
                -- shots at one target the plan stops trying firing points: the
                -- target gets the body pull (or the skip) at once.
                if report.shotRefused and cur.points and not cur.ambush then
                    cur.refusedShots=(cur.refusedShots or 0)+1
                    -- 97 is SPELL_FAILED_OUT_OF_RANGE: the plan's picture of
                    -- the target was wrong, not the idea of a shot.
                    if report.shotRefused.serverFailure==97 then cur.rangeRefused=(cur.rangeRefused or 0)+1 end
                    if cur.refusedShots>=(T.refused_shot_limit or 2) and cur.index<=#cur.points then
                        plan_note(plan,{event="firing_points_abandoned",targetGuid=cur.targetGuid,refused=cur.refusedShots,
                            serverFailure=report.shotRefused.serverFailure})
                        cur.index=#cur.points+1
                    end
                end
            end
        end
    end
    -- Combat or an owner change while a read is outstanding invalidates
    -- the continuation, even if conditions recover before the reply.
    if cur and cur.floorContinuation and (in_combat or not floor_ready(plan,obs,cur)) then cur.interrupted=true end
    if cur and cur.flank and (in_combat or party_fighting(obs) or plan_unready(plan,obs) or
       ((obs.party or {}).group or {}).groupGuid~=cur.flankGroup) then cur.interrupted=true end
    if waiting_for_plan_signal(plan,frame) then return wait("waiting_for_signal_receipt") end
    if plan.child then return end
    if cur and cur.flank and plan.stage=="end" then
        -- Drop only a proposed read that lost to a higher-priority action.
        -- A submitted read is still in plan.signal and an abort may be due.
        local cap=(plan.pendingSignal or {}).capability
        if cap=="ground_layers" or cap=="instance_entry_status" or cap=="plan_route_leg" then plan.pendingSignal=nil end
    elseif cur and cur.flank and (cur.interrupted or cur.readUnanswered or
       (plan.signal or {}).uncertain or not can_act or not (host_ledger_idle(frame) or frame.onlyExpiredAbilities)) then
        plan.pendingSignal=nil;plan.current=nil;plan.stage="gather"
        plan_note(plan,{event="flank_skipped",reason="flank_interrupted"})
        return wait("flank_interrupted")
    end
    if cur and cur.floorContinuation and (cur.interrupted or not can_act or
       not (host_ledger_idle(frame) or frame.onlyExpiredAbilities) or (plan.signal or {}).uncertain) then
        plan.pendingSignal=nil;plan.current=nil
        if plan.stage~="end" then
            plan.stage="gather"
            plan_note(plan,{event="advance_skipped",reason="floor_continuation_interrupted"})
            return wait("floor_continuation_interrupted")
        end
    end
    -- A path can age out during a route or sight read or after the last
    -- failed shot. Wait for actual receipts and children above. Retire
    -- only the proposal, never the target or its group.
    if cur and cur==plan.current and cur.targetGuid and not cur.ambush and
       (plan.stage=="advance_status" or plan.stage=="advance_route" or plan.stage=="flank_survey" or
        plan.stage=="survey" or plan.stage=="sight" or plan.stage=="planned" or plan.stage=="pack_control" or
        plan.stage=="announce" or plan.stage=="settle" or plan.stage=="pull") and
       old_path_origin(plan,obs,(obs.targets or {})[cur.targetGuid]) and not in_combat and not party_fighting(obs) then
        local release=cur.pullId and (cur.announced and not plan.pendingSignal or
            cur.control and (not plan.pendingSignal or plan.stage~="pack_control"))
        plan_note(plan,{event="pull_origin_expired",targetGuid=cur.targetGuid})
        if cur.advance then plan.advanceToward=nil;plan.advanceGroup=nil;plan.advanceOtherFloor=nil end
        plan.current=nil;plan.pendingSignal=nil;plan.stage="gather"
        if release then next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId}) end
        return wait("pull_origin_expired")
    end
    -- Pending signal presses.
    local ps=plan.pendingSignal
    if ps and ps.pullTeam and ps.pullTeam~=M.pull_team(obs) then ps=nil;plan.pendingSignal=nil end
    if plan.pullTeam and plan.pullTeam~=M.pull_team(obs) then
        plan.pendingSignal=nil
        boss_step_release(plan,obs)
        plan_end(plan,"party_changed");return
    end
    if plan.pullTeam then M.observe_fallback(plan,obs) end
    if plan.pullTeam and plan.stage~="end" and plan.interrupted and
       not (plan.stage=="boss_fight" and (in_combat or party_fighting(obs))) then
        boss_step_release(plan,obs)
        plan.pendingSignal=nil
        if cur and cur.announced and not ps then
            next_signal(plan,"end","send_party_message",{body="abort|"..cur.pullId},{pullTeam=plan.pullTeam})
            plan.endReason="body_pull_waits_for_party"
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        else plan_end(plan,"body_pull_waits_for_party") end
        return wait("body_pull_waits_for_party")
    end
    if ps and plan.abortGroup then
        local group=(obs.party or {}).group or {}
        if obs.visitId~=plan.visitId or obs.sessionId~=plan.sessionId or obs.mapId~=plan.mapId or
           group.known~=true or group.groupGuid~=plan.abortGroup or group.leaderGuid~=obs.selfGuid then
            ps=nil;plan.pendingSignal=nil
        end
    end
    -- A higher-priority action can replace an uncommitted proposal. Never
    -- deliver a deferred release order after a rescuer returns.
    if ps and ps.releasePatient and (in_combat or party_fighting(obs) or release_due(plan,obs,now)~=ps.releasePatient) then
        ps=nil;plan.pendingSignal=nil
    end
    if ps then
        if not can_act then return wait("waiting_to_signal") end
        local group=(obs.party or {}).group or {}
        if ps.capability~="ground_layers" and ps.capability~="line_of_sight" and ps.capability~="instance_entry_status" and ps.capability~="plan_route_leg" and not guid(group.groupGuid) then plan.pendingSignal=nil;plan_note(plan,{event="signal_skipped",capability=ps.capability,reason="no_group"})
        else
            local v=wait(ps.capability=="set_raid_mark" and "marking_target" or ps.capability=="ground_layers" and "surveying_floor" or ps.capability=="line_of_sight" and "checking_sight" or
                ps.capability=="instance_entry_status" and "reading_route_start" or ps.capability=="plan_route_leg" and "planning_advance_route" or "signaling_party")
            v.action=plan_signal(plan,obs,ps.capability,ps.fields);v.planSignal=ps
            return v
        end
    end
    local ended=plan.abortReason or plan.endReason or "complete"
    if plan.kind=="boss_script" then
        -- A registered boss script (encounter-commands) run as a child step:
        -- walk to its wait anchor, start it, then await its pull and fight.
        if plan.stage=="end" then plan_end(plan,ended);return end
        local def=encounter_commands and encounter_commands.boss_script_for and encounter_commands.boss_script_for(plan.entry,plan.mapId)
        if not def or def.name~=plan.script or not encounter_commands.boss_script_status then plan_end(plan,"boss_script_unavailable");return end
        if plan.stage=="script_walk" then
            if in_combat or party_fighting(obs) then return wait("waiting_for_combat_to_end") end
            local p=position(self,obs.mapId);local a=def.waitAnchor
            if not p then return wait("waiting_for_body_observation") end
            if a and (flat(p,a)>(def.anchorYards or 8)-1 or math.abs(p.z-a.z)>(def.anchorFloorYards or 6)) then
                if plan.walked then plan_end(plan,"wait_anchor_unreachable");return end
                if not can_act then return wait("walking_to_wait_anchor") end
                plan.walked=true
                plan.serial=plan.serial+1;plan.child=plan.id.."-w"..plan.serial;plan.childKind="script_walk"
                M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=a.x,y=a.y,z=a.z,arrivalDistance=2}})
                if not state.next or state.next.id~=plan.child then plan.child=nil;plan_end(plan,"wait_anchor_walk_not_admitted");return end
                return wait("walking_to_wait_anchor")
            end
            plan.stage="script_start"
        end
        if plan.stage=="script_start" then
            encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
                value={task="boss_script",id=plan.id,script=plan.script}},obs)
            local st=encounter_commands.boss_script_status()
            if not st or st.id~=plan.id or st.active~=true then plan_end(plan,"boss_script_not_admitted");return end
            plan.started=true;plan.stage="script_wait"
            plan_note(plan,{event="boss_script_started",script=plan.script})
        end
        if plan.stage=="script_wait" then
            local st=encounter_commands.boss_script_status()
            if not st or st.id~=plan.id then plan.released=true;plan_end(plan,"boss_script_replaced");return end
            if st.active==true and st.phase~="pulled" then return wait("boss_script_"..tostring(st.phase)) end
            if not number(now) then return wait("task_clock_unavailable") end
            plan.current=plan.current or {pullId=plan.id,targetGuid=st.bossGuid or plan.targetGuid}
            cur=plan.current;cur.engagedAt=cur.engagedAt or now
            local row=(obs.targets or {})[cur.targetGuid]
            if row and row.present==true and row.aliveKnown==true and row.alive==false then
                if in_combat or party_fighting(obs) then return wait("fighting_after_boss") end
                plan_note(plan,{event="boss_dead",targetGuid=cur.targetGuid})
                boss_step_release(plan,obs);plan_end(plan,"boss_dead");return
            end
            if in_combat or party_fighting(obs) then cur.fought=true;cur.quietSince=nil;return wait("fighting_boss") end
            if st.active~=true then plan_end(plan,cur.fought and "boss_fight_ended" or tostring(st.phase));return end
            cur.quietSince=cur.quietSince or now
            if now-cur.quietSince<(cur.fought and T.boss_quiet_ms or T.boss_engage_wait_ms) then
                return wait(cur.fought and "waiting_for_boss_outcome" or "waiting_for_boss_engagement")
            end
            boss_step_release(plan,obs)
            plan_end(plan,cur.fought and "boss_fight_ended" or "boss_not_engaged");return
        end
        return wait("boss_script_stage_unknown")
    end
    if plan.kind=="boss_pull" then
        if plan.stage=="end" then plan_end(plan,ended);return end
        -- The nearest living creature of that entry (trash can share one).
        local function find(entry,except,from)
            local here=from or position(self,obs.mapId);local best,bestd
            for g,npc in pairs(obs.targets or {}) do
                local q=g~=except and (npc.entry==entry or npc.templateEntry==entry) and alive(npc) and position(npc,obs.mapId)
                if q then
                    local d=here and dist3(here,q) or 0
                    if not bestd or d<bestd or d==bestd and g<best then best,bestd=g,d end
                end
            end
            if best then return best,obs.targets[best] end
        end
        local function finish_with(reason,word)
            -- A pull that never became a fight must not leave the tank
            -- chasing the boss after the plan has ended.
            if word=="abort" and cur and cur.engagedAt and encounter_commands then
                encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
                    value={task="engage",id=plan.id,cancel=true}},obs)
            end
            plan.endReason=reason
            if cur and cur.announced then next_signal(plan,"end","send_party_message",{body=word.."|"..plan.id})
            else plan.stage="end" end
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        if not number(now) then return wait("task_clock_unavailable") end
        local group=(obs.party or {}).group or {}
        local boss,npc=find(plan.entry)
        if plan.bossGuid then
            npc=(obs.targets or {})[plan.bossGuid]
            boss=npc and (npc.entry==plan.entry or npc.templateEntry==plan.entry) and alive(npc) and position(npc,obs.mapId) and plan.bossGuid or nil
        end
        -- A clear's body pull step does not wait forever on a target out of
        -- sight and out of combat (DMW 15 Dec 19:02: it held the clear for
        -- 5 minutes on an unseen patrol). An observed death is handled below.
        local seenDead=npc and npc.present==true and npc.aliveKnown==true and npc.alive==false
        if plan.parentId and plan.kind=="boss_pull" and not boss and not seenDead and not in_combat and number(now) then
            plan.unseenSince=plan.unseenSince or now
            if now-plan.unseenSince>=(plan.unseenMs or T.boss_unseen_ms or 20000) then plan_end(plan,"boss_not_observed");return end
        else plan.unseenSince=nil end
        if plan.stage=="boss_wait" then
            if group.known==true and group.inGroup==true and group.leaderGuid~=obs.selfGuid then plan_end(plan,"not_party_leader");return end
            -- A clear_area's boss step whose boss is already observed dead is over.
            if not boss and plan.parentId and npc and npc.present==true and npc.aliveKnown==true and npc.alive==false then
                plan_end(plan,"boss_dead");return
            end
            if not boss then return wait("waiting_for_boss_observation") end
            if npc.engaged==true then
                plan.current={pullId=plan.id,targetGuid=boss};plan.stage="boss_fight"
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
            if plan.meet then
                -- A never-stop intercept: walk out to the meet point on the
                -- patrol's path, then engage it as it comes within meetYards
                -- of the body. Bounded by goGetMs from the start.
                plan.meetSince=plan.meetSince or now
                if number(now) and number(plan.goGetMs) and now-plan.meetSince>=plan.goGetMs then
                    -- Not this patrol again for intercept_miss_ms: it walks
                    -- where the tank cannot meet it (DMW 16 Dec 11:02-11:05).
                    state.interceptMiss=type(state.interceptMiss)=="table" and state.interceptMiss or {}
                    state.interceptMiss[boss]=now
                    plan_end(plan,"intercept_timed_out");return
                end
                local p=position(self,obs.mapId);local q=position(npc,obs.mapId)
                local inRange=p and q and (p.x-q.x)^2+(p.y-q.y)^2<=(plan.meetYards or 27)^2
                -- Already within reach of the body: engage now, no walk.
                if inRange then plan.meetIssued=true end
                -- A walk that ended with the patrol still out of reach re-aims,
                -- up to intercept_walks walks.
                if plan.meetIssued and not plan.child and not inRange and (plan.meetWalks or 0)<(T.intercept_walks or 4) then plan.meetIssued=nil end
                if not plan.meetIssued then
                    if not can_act then return wait("starting_intercept") end
                    plan.meetIssued=true;plan.meetWalks=(plan.meetWalks or 0)+1
                    -- Aim where the patrol will be when the tank gets there:
                    -- its server path ahead, the first point the body reaches
                    -- no later than the patrol, clear of other packs and on
                    -- the anchor's floor. Else the nearest observed path point.
                    -- Grommash, review of 928: every other unengaged hostile,
                    -- other patrols included, at its position now; the aim
                    -- and the way out to it stay outside its danger radius.
                    local function ok(m)
                        if math.abs(m.z-plan.anchor.z)>(plan.meetFloor or 6) then return false end
                        return (way_clear(obs,p or m,m,{[boss]=true},plan.meetAvoidYards))
                    end
                    local speed=number(self and self.groundRunSpeed) and self.groundRunSpeed>0 and self.groundRunSpeed or 7
                    local aim
                    if p then
                        for lead=0,20 do
                            local m=predict_position(npc,lead*1000)
                            if m and ok(m) and flat(p,m)/speed<=lead then aim=m;break end
                        end
                    end
                    -- No server path to predict (a patrol paused at a waypoint):
                    -- walk straight at it, stopping inside reach, if that
                    -- spot is safe.
                    if not aim and p and q then
                        local d=flat(p,q);local r=(plan.meetYards or 27)-5
                        if d>r then
                            local f=(d-r)/d;local m={x=p.x+(q.x-p.x)*f,y=p.y+(q.y-p.y)*f,z=q.z}
                            if ok(m) then aim=m end
                        end
                    end
                    if not aim and plan.meet and ok(plan.meet) then aim=plan.meet end
                    -- No way out clear of other packs: the step ends.
                    if not aim then
                        state.interceptMiss=type(state.interceptMiss)=="table" and state.interceptMiss or {}
                        state.interceptMiss[boss]=now
                        if p and q then
                            local _,b=way_clear(obs,p,q,{[boss]=true},plan.meetAvoidYards)
                            plan.wayBlocker=b
                        end
                        plan_note(plan,{event="intercept_no_safe_way",targetGuid=boss});plan_end(plan,"intercept_no_safe_way");return
                    end
                    -- Already standing there: wait for the patrol, no walk.
                    if p and flat(p,aim)<3 then return wait("waiting_for_patrol_at_intercept") end
                    plan.serial=plan.serial+1;plan.child=plan.id.."-w"..plan.serial;plan.childKind="boss_walk"
                    M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=aim.x,y=aim.y,z=aim.z,arrivalDistance=2}})
                    if not state.next or state.next.id~=plan.child then
                        plan_note(plan,{event="intercept_walk_not_admitted",error=state.inputError});plan.child=nil;plan_end(plan,"intercept_walk_not_admitted");return
                    end
                    plan_note(plan,{event="intercept_walk",targetGuid=boss,to={x=aim.x,y=aim.y,z=aim.z},walk=plan.meetWalks})
                    return wait("walking_to_intercept")
                end
                if not inRange then return wait("waiting_for_patrol_at_intercept") end
            end
            if plan.near and (npc.x-plan.near.x)^2+(npc.y-plan.near.y)^2>plan.near.yards^2 then return wait("waiting_for_patrol_point") end
            if plan.returnHome and not plan.meet and not in_combat then
                if math.abs((npc.z or 0)-plan.anchor.z)>T.advance_floor_yards then
                    return finish_with("body_pull_other_floor","abort")
                end
                -- A patrol body pulled is not waited on for its own path.
                local skip={}
                if plan.bossGuid then skip[plan.bossGuid]=true end
                -- A patrol the parent tried to pull first and could not see
                -- is not waited on again while it stays unseen.
                for pg in pairs(plan.patrolPassed or {}) do
                    if not ((obs.targets or {})[pg] and (obs.targets[pg]).present==true) then skip[pg]=true end
                end
                local due=patrol_due_at(obs,position(npc,obs.mapId),number(self and self.level) and self.level or 60,skip)
                if due then
                    -- Joel, 15 Dec: never stop. DMW 22:34: an Ironbark loop
                    -- that never leaves the 80 yd window held this wait for
                    -- minutes. After patrol_pass_wait_ms the patrol itself is
                    -- pulled first instead (the parent's pullFirst).
                    -- DMW 16 Dec 01:33: with several patrols due, which one
                    -- patrol_due_at names first changes between ticks; the
                    -- wait is timed from its start, not per patrol.
                    if not plan.patrolDueSince then plan.patrolDueSince=now end
                    plan.patrolDue=due
                    if number(now) and number(plan.patrolDueSince) and now-plan.patrolDueSince>=(T.patrol_pass_wait_ms or 30000) then
                        plan_end(plan,"patrol_never_passes");return
                    end
                    return wait("waiting_for_patrol_to_pass")
                end
                plan.patrolDue=nil;plan.patrolDueSince=nil
            end
            local who,why
            if in_combat then who,why=obs.selfGuid,"in_combat"
            elseif plan.parentId then who,why=boss_unready(obs)
            else who=ambush_unready(obs);why=who and "not_rested" end
            plan.unready=who and {guid=who,reason=why} or nil
            if who then return wait("waiting_for_party_ready") end
            plan.current={pullId=plan.id,targetGuid=boss}
            cur=plan.current
            -- The add to control is the one standing nearest the boss.
            local add=plan.control and find(plan.control.entry,boss,position(npc,obs.mapId))
            if plan.control and not add then plan_note(plan,{event="control_target_not_observed",entry=plan.control.entry}) end
            if add and guid(group.groupGuid) then
                cur.controlGuid=add;cur.announced=true
                plan_note(plan,{event="control_ordered",targetGuid=add,technique=plan.control.technique})
                next_signal(plan,"boss_control","send_party_message",{body="cc|"..plan.id.."|"..add.."|"..plan.control.technique})
            elseif plan.returnHome and guid(group.groupGuid) then
                -- DMW 16 Dec 11:33: a body pull sent no hold, so the healer
                -- followed the tank out into the packs and stood 40 yd off,
                -- out of reach, as the tank died coming home. The pull-back
                -- rule: the party holds at the anchor (the same pull signal
                -- as a shot pull), the tank brings the pull back to it.
                cur.announced=true
                plan_note(plan,{event="party_hold_announced",targetGuid=boss})
                next_signal(plan,"boss_engage","send_party_message",
                    {body="pull|"..plan.id.."|"..boss.."|"..math.floor(T.response_yards or 30)},{announce=true,pullId=plan.id})
            else plan.stage="boss_engage" end
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        if plan.stage=="boss_control" then
            cur.ccAt=cur.ccAt or now
            local held=((obs.targets or {})[cur.controlGuid] or {}).protected==true
            for _,aura in ipairs(obs.protectedAuras or {}) do if aura.targetGuid==cur.controlGuid then held=true end end
            if not held and now-cur.ccAt<T.boss_control_wait_ms and not in_combat then return wait("waiting_for_control") end
            plan_note(plan,{event=held and "control_observed" or "control_not_observed",targetGuid=cur.controlGuid,waitedMs=now-cur.ccAt})
            plan.stage="boss_engage"
        end
        if plan.stage=="boss_engage" then
            if not boss then return finish_with("boss_gone","abort") end
            if not can_act and not in_combat then return wait("starting_boss_pull") end
            local p=position(self,obs.mapId)
            if not p then return wait("waiting_for_own_position") end
            -- Grommash, review of 929: the body pull's walk to stopYards is
            -- checked like any other way out. Creatures within pack_yards of
            -- the target come with the pull; any other pack beside the way
            -- refuses the pull before it is engaged.
            local bp0=number(plan.stopYards) and position(npc,obs.mapId)
            -- The target can change floors after the party heard the hold.
            if bp0 and plan.returnHome and math.abs(bp0.z-plan.anchor.z)>T.advance_floor_yards then
                return finish_with("body_pull_other_floor","abort")
            end
            if bp0 and flat(p,bp0)>plan.stopYards+T.home_yards then
                local skip={[boss]=true}
                for g,o in pairs(obs.targets or {}) do
                    local op=position(o,obs.mapId)
                    if op and flat(op,bp0)<=(T.pack_yards or 15) then skip[g]=true end
                end
                local f=(flat(p,bp0)-plan.stopYards)/flat(p,bp0)
                local ok,blocker=way_clear(obs,p,{x=p.x+(bp0.x-p.x)*f,y=p.y+(bp0.y-p.y)*f,z=bp0.z},skip)
                if not ok then
                    plan_note(plan,{event="boss_way_blocked",targetGuid=boss,blockerGuid=blocker})
                    plan.wayBlocker=blocker
                    return finish_with("boss_way_blocked","abort")
                end
            end
            cur.targetGuid=boss;plan.pulls=plan.pulls+1
            if encounter_commands then
                encounter_commands.on_event({kind="command",sequence=state.observed and state.observed.sequence,
                    value={task="engage",id=plan.id,targetGuid=boss,pull=true,force=true}},obs)
            end
            plan_note(plan,{event="boss_engaged",targetGuid=boss,yards=math.floor(math.sqrt((npc.x-p.x)^2+(npc.y-p.y)^2)+.5)})
            plan.stage="boss_fight";cur.engagedAt=now
            -- A body pull then walks the tank to stopYards short of the boss,
            -- on the straight line toward it, at the boss's height.
            local bp=number(plan.stopYards) and position(npc,obs.mapId)
            local d=bp and flat(p,bp)
            if d and d>plan.stopYards+T.home_yards then
                local f=(d-plan.stopYards)/d
                plan.serial=plan.serial+1;plan.child=plan.id.."-w"..plan.serial;plan.childKind="boss_walk"
                M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,
                    x=p.x+(bp.x-p.x)*f,y=p.y+(bp.y-p.y)*f,z=bp.z,arrivalDistance=2}})
                if not state.next or state.next.id~=plan.child then
                    plan_note(plan,{event="boss_walk_not_admitted",error=state.inputError});plan.child=nil
                else return wait("walking_to_boss") end
            end
        end
        if plan.stage=="boss_fight" then
            local row=(obs.targets or {})[cur.targetGuid]
            if row and row.present==true and row.aliveKnown==true and row.alive==false then
                plan_note(plan,{event="boss_dead",targetGuid=cur.targetGuid})
                return finish_with("boss_dead","done")
            end
            -- A body pull (no firing point could see the target) brings its
            -- pull home: once engaged, the tank runs back to the anchor so the
            -- enemies follow into the party's chosen ground (around the corner).
            -- Khadgar, 16 Dec (pull-back rule): every body pull comes back,
            -- into the healer's reach at the anchor. A walk home that ended
            -- short (blocked, cancelled, knocked back) is sent again, up to
            -- boss_return_tries walks per pull.
            if plan.returnHome and (cur.returns or 0)<(T.boss_return_tries or 3) and (in_combat or row and row.engaged==true) and plan.anchor then
                local p=position(self,obs.mapId)
                if p and not near(p,plan.anchor,T.home_yards) then
                    cur.returnIssued=true;cur.returns=(cur.returns or 0)+1
                    if cur.returns>1 then plan_note(plan,{event="boss_return_again",n=cur.returns,yards=math.floor(flat(p,plan.anchor)+.5)}) end
                    plan.serial=plan.serial+1;plan.child=plan.id.."-r"..plan.serial;plan.childKind="boss_return"
                    M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,
                        x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,arrivalDistance=2}})
                    if not state.next or state.next.id~=plan.child then
                        plan_note(plan,{event="boss_return_not_admitted",error=state.inputError});plan.child=nil
                    else
                        plan_note(plan,{event="boss_return_home",targetGuid=cur.targetGuid})
                        cur.fought=true;cur.quietSince=nil
                        return wait("returning_with_pull")
                    end
                end
            end
            -- DMW 16 Dec 16:18 wipe: the party was already fighting while the
            -- tank's walk ended short, and the step ended boss_unreachable 3 s
            -- into the fight, sending the plan back to gather. A fight the
            -- party is in is this step's fight.
            if in_combat or party_fighting(obs) or row and row.engaged==true then cur.fought=true;cur.quietSince=nil;return wait("fighting_boss") end
            -- DMW 16 Dec 00:42 and 00:58: the walk to the target ended blocked
            -- (no route the creature clearances allow) 40-50 yd short, and the
            -- step then waited boss_engage_wait_ms for an engagement that could
            -- not come. A body pull whose walk ended far from its target and
            -- drew no fight ends at once, so the clear takes another target.
            if cur.walkEnded and not cur.fought then
                local p,bp=position(self,obs.mapId),row and position(row,obs.mapId)
                -- DMW 16 Dec 13:22: the walk's goal, stopYards short of the
                -- target on the straight line at its height, lay off the
                -- ground mesh at a ledge ("sample is outside ground polygon").
                -- The target stands on walkable ground: one more walk goes to
                -- the target itself (arrivalDistance 3) before giving up.
                if bp and plan.returnHome and math.abs(bp.z-plan.anchor.z)>T.advance_floor_yards then
                    return finish_with("body_pull_other_floor","abort")
                end
                if p and bp and not cur.walkRetargeted and flat(p,bp)>(number(plan.stopYards) and plan.stopYards or 5)+T.home_yards+3 then
                    cur.walkRetargeted=true;cur.walkEnded=nil
                    plan.serial=plan.serial+1;plan.child=plan.id.."-w"..plan.serial;plan.childKind="boss_walk"
                    M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=bp.x,y=bp.y,z=bp.z,arrivalDistance=3}})
                    if state.next and state.next.id==plan.child then
                        plan_note(plan,{event="boss_walk_retarget",targetGuid=cur.targetGuid,yards=math.floor(flat(p,bp)+.5)})
                        return wait("walking_to_boss")
                    end
                    plan.child=nil
                end
                if p and bp and flat(p,bp)>(number(plan.stopYards) and plan.stopYards or 5)+T.home_yards+3 then
                    plan_note(plan,{event="boss_walk_fell_short",targetGuid=cur.targetGuid,yards=math.floor(flat(p,bp)+.5),retargeted=cur.walkRetargeted or nil})
                    return finish_with("boss_unreachable","abort")
                end
            end
            cur.quietSince=cur.quietSince or now
            if now-cur.quietSince<(cur.fought and T.boss_quiet_ms or T.boss_engage_wait_ms) then
                return wait(cur.fought and "waiting_for_boss_outcome" or "waiting_for_boss_engagement")
            end
            return finish_with(cur.fought and "boss_fight_ended" or "boss_not_engaged",cur.fought and "done" or "abort")
        end
        return wait("boss_pull_stage_unknown")
    end
    local home=position(self,obs.mapId)
    -- A finished plan first walks back to its anchor (below), unless it cannot.
    -- An owner-ended plan (cancel, or the owner's own travel order) ends where
    -- the body stands.
    if plan.stage=="end" and (plan.ownerEnded or not home or near(home,plan.anchor,T.home_yards)) then plan_end(plan,ended);return end
    if plan.stage=="fight" then
        if party_fighting(obs) or in_combat then cur.engaged=true;return wait("fighting_at_anchor") end
        if not cur.engaged and number(now) and number(cur.shotAt) and now-cur.shotAt<T.engage_wait_ms then return wait("waiting_for_pulled_enemy") end
        local npc=(obs.targets or {})[cur.targetGuid]
        local dead=npc and npc.present==true and npc.aliveKnown==true and npc.alive==false
        plan_note(plan,{event="pull_done",targetGuid=cur.targetGuid,engaged=cur.engaged,targetDead=dead or nil})
        if not cur.engaged and not dead then
            plan.attempts[cur.targetGuid]=(plan.attempts[cur.targetGuid] or 0)+1
            if plan.attempts[cur.targetGuid]>=T.max_attempts then plan.skipped[cur.targetGuid]="never_engaged" end
        end
        plan.pulls=plan.pulls+1
        local finished=plan.targetGuid and (dead or plan.skipped[cur.targetGuid]) or plan.pulls>=plan.maxPulls
        if finished then plan.endReason=plan.targetGuid and (dead and "target_dead" or "target_skipped") or "max_pulls" end
        next_signal(plan,finished and "end" or "gather","send_party_message",{body="done|"..cur.pullId})
        plan.current=nil
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if in_combat or party_fighting(obs) then
        if cur and cur.announced then cur.shotAt,cur.engaged=now,true;plan.stage="fight";return wait("fighting_at_anchor") end
        return wait("waiting_for_combat_to_end")
    end
    if state.current or state.next then return wait("waiting_for_owner_task") end
    -- The child watchdog can release the task slot. It cannot prove that
    -- an issued jump landed or authorize another walk from its old origin.
    if plan.originAwait then
        if plan.originAwait.replaced then plan_end(plan,"superseded_by_owner_task");return end
        if not M.origin_landing(plan,obs,sequence) then return wait("travel_origin_landing_unverified") end
        return wait("travel_origin_support_observed")
    end
    -- DMW 16 Dec 16:33: the tank was revived at the entrance, 500 yd from
    -- the party; neither saw the other, so the plan gathered at the entrance
    -- for ever and no member could follow an unseen leader. A leader that
    -- observes no party member for regroup_unseen_ms walks to where the party
    -- was last seen on this map and anchors there.
    if plan.stage=="gather" and plan.kind=="clear_area" then
        local seen=false
        for _,m in ipairs(((obs.party or {}).group or {}).members or {}) do
            local q=m.guid~=obs.selfGuid and (obs.players or {})[m.guid]
            if q and q.present==true and position(q,obs.mapId) then seen=true end
        end
        if seen then plan.unseenSince=nil
        elseif number(now) then
            plan.unseenSince=plan.unseenSince or now
            local ps=state.partySeen;local me=position(self,obs.mapId)
            -- One walk per sighting: a walk that did not find them leaves
            -- the rest to the never_stop ladder (nit, review of 952).
            local key=type(ps)=="table" and number(ps.x) and math.floor(ps.x)..":"..math.floor(ps.y) or nil
            if now-plan.unseenSince>=(T.regroup_unseen_ms or 20000) and type(ps)=="table" and ps.mapId==obs.mapId and ps.visitId==obs.visitId and
               not M.rejected_origin(plan,ps) and
               number(ps.at) and now-ps.at<=(T.regroup_seen_max_ms or 300000) and me and key and plan.regroupKey~=key and
               flat(me,ps)>T.gather_yards and (not number(plan.regroupAt) or now-plan.regroupAt>=(T.regroup_retry_ms or 60000)) and can_act then
                plan.regroupAt=now;plan.regroupKey=key;plan.serial=plan.serial+1
                local id=plan.id.."-rg"..plan.serial
                M.on_event({kind="command",value={task="go_to",id=id,mapId=obs.mapId,x=ps.x,y=ps.y,z=ps.z,arrivalDistance=3}})
                if state.next and state.next.id==id then
                    plan_note(plan,{event="regroup_walk",to={x=ps.x,y=ps.y,z=ps.z},unseenMs=now-plan.unseenSince,members=ps.members})
                    plan.anchor={x=ps.x,y=ps.y,z=ps.z};plan.prevAnchor=nil;plan.stragglerSince=nil;plan.unseenSince=nil
                    return wait("regrouping_out_of_sight")
                end
                plan_note(plan,{event="regroup_walk_not_admitted",error=state.inputError})
            end
        end
    end
    -- One chance before the next rung. No change to its clock or counts.
    if plan.stage=="gather" and not continuation then
        local acted,bstep=never_stop(plan,obs,now,can_act)
        if acted=="push" then return push_boss_step(plan,obs,bstep,"never_stop",frame,sequence,in_combat,can_act) end
        if acted=="child" then
            if plan.current then return plan_step(plan,obs,frame,sequence,in_combat,can_act) end
            return wait("never_stop_"..plan.ladder.rung)
        end
    end
    -- Never rest at an anchor inside an observed patrol's path: go back to the
    -- nearest safe anchor the party already reached. A patrol registered as a
    -- boss step is started instead when there is none.
    if plan.stage=="gather" then
        local self_=self or {}
        local level=self_.levelKnown==true and number(self_.level) and self_.level or 1
        local pg,prow,ps=patrol_hit(obs,plan.anchor,level)
        if pg then
            continuation=nil
            local back=patrol_safe_anchor(plan,obs,level)
            if back then
                plan_note(plan,{event="patrol_anchor_retreat",patrolGuid=pg,entry=prow.entry,from=plan.anchor,to=back,
                    sample={x=ps.x,y=ps.y,z=ps.z}})
                if plan.advancedToward then plan.frontierSkipped[plan.advancedToward]=true end
                plan.anchor=back;plan.prevAnchor=nil;plan.stragglerSince=nil;plan.advancedToward=nil
            else
                local bstep=boss_step_for(plan,obs,pg,"patrol_path")
                if bstep and not in_combat then return push_boss_step(plan,obs,bstep,"patrol_path",frame,sequence,in_combat,can_act) end
                plan_note(plan,{event="anchor_in_patrol_path",patrolGuid=pg,entry=prow.entry,sample={x=ps.x,y=ps.y,z=ps.z}})
                -- The patrol comes to us: ambush it at the anchor instead of
                -- ending (DMW 15 Dec 16:28, the Ironbark Protectors' path
                -- reaches the entrance cubby; the ended plans left the party
                -- standing in the open with nothing watching them).
                local T_=M.plan_tuning
                local failed=type(plan.ambushFailures)=="table" and (plan.ambushFailures[pg] or 0)>0
                local ambush=not in_combat and T_.patrol_ambush_first~=false and not failed and patrol_ambush(plan,obs,pg)
                if ambush then
                    plan.pullSerial=(plan.pullSerial or 0)+1
                    plan_note(plan,{event="patrol_ambush_planned",targetGuid=pg,reason="anchor_in_patrol_path",triggerYards=ambush.triggerYards,passesWalked=ambush.passesWalked,passesRoute=ambush.passesRoute,qualifiedBy=ambush.qualifiedBy})
                    plan.current={targetGuid=pg,pullId=plan.id.."-"..plan.pullSerial,points=ambush_points(plan,obs,pg,ambush),zones={},ambush=ambush,index=1}
                    plan.stage="planned"
                    return plan_step(plan,obs,frame,sequence,in_combat,can_act)
                end
                plan_end(plan,"anchor_in_patrol_path");return
            end
        end
    end
    -- Back to the anchor before anything else, but never while the party
    -- fights: the tank stays on the attackers (see plan_child_defend).
    if party_fighting(obs) then return wait("defending_party") end
    -- Back to the anchor before anything else.
    local p=position(self,obs.mapId)
    if not p then return wait("waiting_for_body_observation") end
    if not near(p,plan.anchor,T.home_yards) then
        if (plan.homeFailed or 0)>=3 then plan_end(plan,plan.stage=="end" and ended or "anchor_unreachable");return end
        if not can_act then return wait("returning_to_anchor") end
        -- A refused walk home may mean the body stands in a navmesh gap:
        -- regain floor once before the next attempt.
        if (plan.homeFailed or 0)>0 and not plan.floorTried then
            plan.floorTried=true
            plan.serial=plan.serial+1;plan.child=plan.id.."-f"..plan.serial;plan.childKind="regain_floor"
            M.on_event({kind="command",value={task="regain_floor",id=plan.child}})
            if not state.next or state.next.id~=plan.child then plan.child=nil
            else return wait("regaining_floor") end
        end
        -- Routes refused even after regaining floor, and the anchor is a short
        -- clear lane away: walk straight to it in observed steps.
        if (plan.homeFailed or 0)>0 and plan.floorTried and not plan.straightTried then
            local self_=(obs.players or {})[obs.selfGuid] or {}
            local level=self_.levelKnown==true and number(self_.level) and self_.level or 1
            local clear=flat(p,plan.anchor)<=T.advance_yards
            local d=T.advance_sample_yards;local D=flat(p,plan.anchor)
            while clear and d<D do
                local f=d/D
                if not advance_clear(obs,level,{x=p.x+(plan.anchor.x-p.x)*f,y=p.y+(plan.anchor.y-p.y)*f,z=p.z+(plan.anchor.z-p.z)*f}) then clear=false end
                d=d+T.advance_sample_yards
            end
            if clear then
                plan.straightTried=true
                plan.serial=plan.serial+1;plan.child=plan.id.."-w"..plan.serial;plan.childKind="regain_floor"
                M.on_event({kind="command",value={task="regain_floor",id=plan.child,toward=plan.anchor}})
                if not state.next or state.next.id~=plan.child then plan.child=nil
                else return wait("walking_straight_to_anchor") end
            end
        end
        plan.serial=plan.serial+1;plan.child=plan.id.."-h"..plan.serial;plan.childKind="go_to";plan.homeChild=plan.child
        M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,arrivalDistance=2}})
        if not state.next or state.next.id~=plan.child then plan.child=nil;plan_end(plan,"return_home_not_admitted");return end
        return wait("returning_to_anchor")
    end
    plan.homeFailed=nil;plan.floorTried=nil;plan.straightTried=nil
    if plan.stage=="end" then plan_end(plan,ended);return end
    if plan.stage=="gather" and type(plan.timeoutSkips)=="table" and number(now) then
        for g,at in pairs(plan.timeoutSkips) do
            -- Khadgar, DMW 16 Dec 14:30-14:37: each skip expired before the
            -- last target was skipped, so the area never ran empty and the
            -- plan never advanced out of a pocket no pull worked from. A
            -- timed skip lasts until an advance has been tried after it
            -- (or none is left).
            local advanceTried=(plan.advances or 0)>=(plan.maxAdvances or 0) or number(plan.advanceTriedAt) and number(at) and plan.advanceTriedAt>=at
            if (not number(at) or now-at>=(T.timeout_skip_ms or 120000)) and advanceTried then
                plan.timeoutSkips[g]=nil
                if type(plan.cycleFails)=="table" then plan.cycleFails[g]=nil end
                if plan.skipped[g]=="pull_child_timed_out" or plan.skipped[g]=="way_blocker_chain" or plan.skipped[g]=="repeat_cycle_failed" then plan.skipped[g]=nil;plan_note(plan,{event="timeout_skip_expired",targetGuid=g}) end
            end
        end
    end
    if plan.stage=="gather" then
        local who,why=plan_unready(plan,obs)
        if who=="not_party_leader" then plan_end(plan,"not_party_leader");return end
        if who=="party_unknown" then return wait("party_unknown") end
        local rel,look=release_due(plan,obs,now)
        if look and can_act and not plan.child then
            state.rezChecked[look.guid]=now
            -- Grommash, review of 930: the look walks only inside the cleared
            -- area (near an anchor the party reached) and only on a way clear
            -- of every unengaged pack; otherwise it counts as checked unwalked.
            local p=position(self,obs.mapId)
            local inside=false
            for _,a in ipairs(plan.anchors or {plan.anchor}) do
                if flat(a,look)<=(T.rez_check_area_yards or 30) and math.abs(a.z-look.z)<=10 then inside=true;break end
            end
            local clear,blocker=false,nil
            if p and inside then clear,blocker=way_clear(obs,p,look) end
            if not (p and inside and clear) then
                plan_note(plan,{event="rezzer_check_skipped",rezzerGuid=look.guid,blockerGuid=blocker,
                    reason=not p and "own_position_unknown" or not inside and "outside_cleared_area" or "way_blocked"})
                look=nil
            end
        end
        if look and can_act and not plan.child then
            plan.serial=plan.serial+1;plan.child=plan.id.."-k"..plan.serial;plan.childKind="rez_check"
            M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=look.x,y=look.y,z=look.z,arrivalDistance=2}})
            if state.next and state.next.id==plan.child then
                plan_note(plan,{event="rezzer_check_walk",rezzerGuid=look.guid,to={x=look.x,y=look.y,z=look.z}})
                return wait("checking_unseen_resurrector")
            end
            plan_note(plan,{event="rezzer_check_not_admitted",rezzerGuid=look.guid,error=state.inputError});plan.child=nil
        end
        if rel and can_act then
            next_signal(plan,"gather","send_party_message",{body="release|"..plan.id.."|"..rel},{releasePatient=rel})
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        -- A dead member whose healer cannot reach the corpse: every pull
        -- waits for that member, so the named blocker is pulled first. Only
        -- when nobody else is dead, fighting or away; the blocker must be
        -- observed and pullable. Otherwise the plan keeps waiting and says why.
        plan.rezBlocked=nil
        if who and why=="not_rested" and not plan.pullFirst then
            local rb
            for patient,b in pairs(state.rezBlocks or {}) do
                local q=(obs.players or {})[patient]
                if q and q.present==true and q.aliveKnown==true and q.alive~=true then rb=rb or b end
            end
            if rb then
                local other
                for _,m in ipairs(((obs.party or {}).group or {}).members or {}) do
                    local q=m.guid~=rb.patient and (obs.players or {})[m.guid]
                    if q and q.present==true and (q.aliveKnown==true and q.alive~=true or q.combatKnown==true and q.inCombat==true) then other=m.guid end
                end
                local g=rb.blocker;local npc=g and (obs.targets or {})[g]
                local pullable=npc and alive(npc) and npc.attackable==true and npc.protected~=true and
                    npc.factionTemplateHostileToSelf==true and npc.engaged~=true and not excluded(plan,npc) and position(npc,obs.mapId)
                if not other and pullable then
                    plan_note(plan,{event="rezblock_pull",targetGuid=g,patientGuid=rb.patient,from=rb.from})
                    plan.pullFirst=g;plan.skipped[g]=nil;who,why=nil,nil
                else
                    plan.rezBlocked={patientGuid=rb.patient,blockerGuid=g,from=rb.from,
                        reason=other and "other_member_down" or not g and "route" or not npc and "blocker_not_observed" or "blocker_not_pullable"}
                end
            end
        end
        -- Joel's rule: the next pull within 60 s of combat end. DMW 16 Dec
        -- 02:50-02:52: the plan held 109 s for Arlen's mana alone. Resting
        -- holds the pull only for rest_cap_ms after combat ends; then the
        -- plan pulls anyway, preferring the target with the fewest pack
        -- mates (plan.restShort, see choose_target).
        -- Grommash, review of 900: ambush_unready names only the first unready
        -- member. The cap applies only when no observed member is dead or in
        -- combat: a death keeps death recovery and the healer's resurrection
        -- ahead of any pull, whoever else is low.
        if who and why=="not_rested" and party_down_or_fighting(obs) then
            plan.restShort=nil
        elseif who and why=="not_rested" and number(now) and number(plan.idleSince) and now-plan.idleSince>=(T.rest_cap_ms or 30000) then
            if not plan.restShort then plan_note(plan,{event="rest_cap_pull",guid=who}) end
            plan.restShort=true;who=nil;why=nil
        elseif not who then plan.restShort=nil end
        plan.unready=who and {guid=who,reason=why} or nil
        -- A member who cannot reach an advanced anchor (a ledge the route
        -- planner refuses, say) is not waited for forever: after
        -- straggler_ms, go back to the anchor everyone reached and never
        -- advance to this spot again.
        -- Khadgar, DMW 16 Dec 14:18: Arlen's following stalled (ready with a
        -- goal, no movement) and she stayed in the pocket when the tank
        -- advanced. After straggler_nudge_ms the leader names the straggler
        -- (never the owner) and the anchor: it walks there itself, or
        -- relogs. Once per straggler per anchor.
        local wp=who and (obs.players or {})[who]
        local onMap=type(wp)=="table" and wp.mapKnown==true and wp.mapId==obs.mapId
        if who and why=="away_from_anchor" and onMap and number(now) and who~=guid((obs.navigation or {}).ownerGuid) then
            plan.nudgeSince=type(plan.nudgeSince)=="table" and plan.nudgeSince.guid==who and plan.nudgeSince or {guid=who,at=now}
            plan.nudged=type(plan.nudged)=="table" and plan.nudged or {}
            local prior=plan.nudged[who]
            local same=type(prior)=="table" and near(prior.to,plan.anchor,3)
            -- The spot it would revert to may be a dead pocket (Khadgar, 16
            -- Dec): the straggler is nudged again after each grace, up to
            -- straggler_nudges times, before the party goes back for it.
            local again=same and number(prior.at) and now-prior.at>=(T.straggler_nudge_grace_ms or 150000) and
                (prior.count or 1)<(T.straggler_nudges or 3)
            if now-plan.nudgeSince.at>=(T.straggler_nudge_ms or 20000) and (not same or again) then
                plan.nudged[who]={at=now,to={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z},count=again and (prior.count or 1)+1 or 1}
                plan.serial=plan.serial+1
                local function r1(v) return math.floor(v*10+.5)/10 end
                plan_note(plan,{event="straggler_nudged",guid=who,to=plan.anchor,count=plan.nudged[who].count})
                next_signal(plan,"gather","send_party_message",{body="goto|"..plan.id.."-n"..plan.serial.."|"..who.."|"..
                    tostring(r1(plan.anchor.x)).."|"..tostring(r1(plan.anchor.y)).."|"..tostring(r1(plan.anchor.z)).."|"..tostring(obs.mapId)})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
        elseif not who then plan.nudgeSince=nil end
        local back=who and why=="away_from_anchor" and plan.prevAnchor
        if not back and who and why=="away_from_anchor" and (plan.advances or 0)>0 then
            for i=#plan.history,1,-1 do
                local h=plan.history[i]
                if h.event=="anchor_advanced" and not M.rejected_origin(plan,h.from) then back=h.from;plan.advancedToward=plan.advancedToward or h.towards;break end
            end
        end
        if back and number(now) then
            if not plan.stragglerSince or plan.stragglerSince.guid~=who then plan.stragglerSince={guid=who,at=now} end
            -- Khadgar, review of 901: an advance toward another floor leads
            -- by up to a route leg (180 yd), past advance_yards (which
            -- straggler_ms was sized for). The party is given the walk time
            -- for the yards beyond it (gather_walk_yps yd/s) on top.
            local extra=number(plan.lastAdvanceYards) and math.max(0,plan.lastAdvanceYards-T.advance_yards) or 0
            local limit=T.straggler_ms+extra/(T.gather_walk_yps or 5)*1000
            -- A nudged straggler is given time to walk or relog before the
            -- party goes back for it (the old spot may be a dead pocket).
            local nd=type(plan.nudged)=="table" and plan.nudged[who]
            if type(nd)=="table" and number(nd.at) then
                limit=math.max(limit,nd.at-plan.stragglerSince.at+(T.straggler_nudge_grace_ms or 150000))
            end
            if now-plan.stragglerSince.at>=limit then
                plan_note(plan,{event="straggler_revert",guid=who,from=plan.anchor,to=back,towards=plan.advancedToward})
                plan.blockedAnchors=plan.blockedAnchors or {}
                plan.blockedAnchors[#plan.blockedAnchors+1]={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z}
                -- Later plans on this map avoid it too.
                state.blockedAnchors=state.blockedAnchors or {}
                local list=state.blockedAnchors;list[#list+1]={mapId=plan.mapId,x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,atMs=number(now) and now or nil}
                if #list>16 then local kept={};for i=#list-15,#list do kept[#kept+1]=list[i] end;state.blockedAnchors=kept end
                if plan.advancedToward then plan.frontierSkipped[plan.advancedToward]=true end
                plan.anchor={x=back.x,y=back.y,z=back.z};plan.prevAnchor=nil;plan.stragglerSince=nil;plan.advancedToward=nil
                return wait("returning_for_straggler")
            end
        elseif who and why=="away_from_anchor" and number(now) and not plan.regrouped and
               who~=guid((obs.navigation or {}).ownerGuid) then
            -- DMW 16 Dec 12:49-12:58: after a relog the new plan's anchor was
            -- the tank's spot, a floor below the party, whose routes to it
            -- exceeded 240 yd. With no anchor to go back to it waited for
            -- them for good (4 min, then a relog, then again). The tank
            -- regroups instead: after straggler_ms the anchor moves to the
            -- straggler, and the ordinary walk home takes the tank there.
            -- Grommash, review of 935: once per plan (then the never-stop
            -- ladder), never onto the owner (Joel moves on purpose), and only
            -- onto a spot outside every creature clearance (plus its edge)
            -- and not a blocked anchor.
            if not plan.stragglerSince or plan.stragglerSince.guid~=who then plan.stragglerSince={guid=who,at=now} end
            local q=position((obs.players or {})[who],obs.mapId)
            local unsafe
            if q then
                local cl=encounter_movement_points and encounter_movement_points.creature_clearances and
                    encounter_movement_points.creature_clearances(obs,{}) or {}
                for g,r in pairs(cl) do
                    local u=position((obs.targets or {})[g],obs.mapId)
                    if u and number(r) and math.abs(u.z-q.z)<=10 and flat(u,q)<r+(T.way_edge_yards or 1.5) then unsafe="inside_clearance";break end
                end
                if M.rejected_origin(plan,q) then unsafe="blocked_anchor" end
                for _,b in ipairs(plan.blockedAnchors or {}) do if flat(b,q)<T.blocked_anchor_yards then unsafe="blocked_anchor" end end
                for _,b in ipairs(state.blockedAnchors or {}) do
                    if b.mapId==plan.mapId and number(b.x) and number(b.y) and flat(b,q)<T.blocked_anchor_yards then unsafe="blocked_anchor" end
                end
            end
            if q and unsafe and now-plan.stragglerSince.at>=T.straggler_ms then
                if plan.stragglerUnsafe~=who then
                    plan.stragglerUnsafe=who
                    plan_note(plan,{event="straggler_spot_unsafe",guid=who,reason=unsafe,at={x=q.x,y=q.y,z=q.z}})
                end
            elseif q and now-plan.stragglerSince.at>=T.straggler_ms then
                plan.regrouped=true
                plan_note(plan,{event="straggler_regroup",guid=who,from=plan.anchor,to={x=q.x,y=q.y,z=q.z}})
                plan.blockedAnchors=plan.blockedAnchors or {}
                plan.blockedAnchors[#plan.blockedAnchors+1]={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z}
                plan.anchor={x=q.x,y=q.y,z=q.z};plan.prevAnchor=nil;plan.stragglerSince=nil;plan.advancedToward=nil
                return wait("regrouping_on_party")
            end
        elseif not who then plan.stragglerSince=nil end
        if who and not plan.dryRun then return wait("waiting_for_party_ready") end
        -- A boss that patrols near this area is started before clearing near its path.
        local pboss=patrol_boss_near(plan,obs)
        if pboss then return push_boss_step(plan,obs,pboss,"patrol_path",frame,sequence,in_combat,can_act) end
        -- What earlier plans learned at this anchor (remember_unreachable):
        -- once per plan, its unreachable targets start skipped, and a dead
        -- anchor sends the plan straight to its advance.
        if plan.kind=="clear_area" and not plan.memoryRead then
            plan.memoryRead=true
            local n=0
            for g,e in pairs(type(state.unreachable)=="table" and state.unreachable or {}) do
                if e.mapId==plan.mapId and memory_live(e,now) and near(e,plan.anchor,T.gather_yards) and
                   not plan.skipped[g] and alive((obs.targets or {})[g]) then plan.skipped[g]=e.reason or "remembered";n=n+1 end
            end
            local dead=dead_anchor_at(plan,plan.anchor,now)
            if n>0 or dead then plan_note(plan,{event="anchor_memory_read",skipped=n,deadAnchor=dead and true or nil}) end
            if dead and (plan.maxAdvances or 0)>(plan.advances or 0) then plan.deadStart=true end
        end
        local target,reason=choose_target(plan,obs)
        local turn=plan.turnProbe;plan.turnProbe=nil
        if turn and not target and can_act and not in_combat and (host_ledger_idle(frame) or frame.onlyExpiredAbilities) and
           floor_ready(plan,obs,turn) then continuation=turn end
        if plan.deadStart then
            -- Nothing pulled from here last time: advance before trying again.
            plan.deadStart=nil;target=nil;reason="no_observed_target_in_area"
            plan_note(plan,{event="dead_anchor_advance"})
        end
        -- Grommash, review of 945: "dead" counts only time with nothing left
        -- to pull here, never time spent gathering, resting or waiting.
        if target then plan.noTargetSince=nil elseif number(now) then plan.noTargetSince=plan.noTargetSince or now end
        -- Khadgar, DMW 16 Dec 13:33: after a regroup the party stood beside a
        -- ledge step; every pack near it proved unreachable (shot routes
        -- 150 yd around, walks off the ground mesh) and was skipped, and no
        -- fight came for 50 minutes. With hostiles still observed but every
        -- one skipped, the plan goes back to the latest other anchor where
        -- the party fought, once per plan, and judges its targets afresh.
        if not target and reason=="no_observed_target_in_area" and not plan.anchorBack then
            local skippedAlive,otherFloor=0,false
            for g in pairs(plan.skipped or {}) do
                local npc=(obs.targets or {})[g]
                if alive(npc) then
                    skippedAlive=skippedAlive+1
                    -- Try the fresh route before abandoning this anchor.
                    -- Existing skips and the advance limit still apply.
                    local q=T.advance_other_floors==true and (plan.advances or 0)<(plan.maxAdvances or 0) and
                        frontier_candidate(plan,obs,g,npc)
                    if q and math.abs(q.z-plan.anchor.z)>T.advance_floor_yards then otherFloor=true end
                end
            end
            -- Khadgar: with no fight recorded yet, the known-safe anchors in
            -- order: the latest fight anchor, then the nearest anchor the
            -- party already reached on this map (explore memory), then the
            -- instance arrival point.
            local back,source
            if skippedAlive>0 and not otherFloor then back,source=fallback_anchor(plan,obs,now) end
            if back then
                back.backUsedAt=number(now) and now or nil
                plan_note(plan,{event="anchor_back_to_fight",source=source,from=plan.anchor,to={x=back.x,y=back.y,z=back.z},skipped=skippedAlive})
                plan.blockedAnchors=plan.blockedAnchors or {}
                plan.blockedAnchors[#plan.blockedAnchors+1]={x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z}
                -- The spot it leaves stays blocked for later plans on this
                -- map and visit too.
                state.blockedAnchors=type(state.blockedAnchors)=="table" and state.blockedAnchors or {}
                local list=state.blockedAnchors
                list[#list+1]={mapId=plan.mapId,visitId=plan.visitId,x=plan.anchor.x,y=plan.anchor.y,z=plan.anchor.z,atMs=number(now) and now or nil,reason="anchor_back"}
                if #list>16 then local kept={};for i=#list-15,#list do kept[#kept+1]=list[i] end;state.blockedAnchors=kept end
                if source=="reached" then plan.returnPocket={from=plan.anchor,back=back,skips={}} end
                plan.anchorBack=true
                plan.anchor={x=back.x,y=back.y,z=back.z};plan.prevAnchor=nil;plan.advancedToward=nil
                plan.skipped={};plan.timeoutSkips=nil;plan.cycleFails=nil;plan.attempts={}
                return wait("returning_to_fight_anchor")
            end
        end
        local pw=plan.patrolWait
        if not target and pw and number(now) and now-pw.at<T.patrol_wait_retry_ms then return wait("waiting_for_blocking_patrol") end
        if not target and reason=="no_observed_target_in_area" and (plan.advances or 0)<(plan.maxAdvances or 0) then
            local remembered
            local toward,tp,other,group
            if continuation then
                toward,tp,other=continuation.targetGuid,continuation.goal,true
                plan_note(plan,{event="floor_continuation",child=continuation.child,from=plan.anchor,goal=tp})
            else
                -- Try a different observed pack after a spent search.
                -- Keep the old target available if it is the only option.
                local previous=plan.previousFrontier
                if previous then
                    plan.previousFrontier=nil
                    local skip=plan.frontierSkipped
                    local prior=position((obs.targets or {})[previous],obs.mapId)
                    local mask={}
                    for k,v in pairs(skip) do mask[k]=v end
                    mask[previous]=true
                    if prior then
                        for k,npc in pairs(obs.targets or {}) do
                            if near(position(npc,obs.mapId),prior,T.pack_yards) then mask[k]=true end
                        end
                    end
                    plan.frontierSkipped=mask
                    toward,tp,other,group=plan_frontier(plan,obs)
                    plan.frontierSkipped=skip
                    if toward then plan_note(plan,{event="alternative_frontier",previous=previous,towards=toward}) end
                end
                if not toward then toward,tp,other,group=plan_frontier(plan,obs) end
            end
            if plan.runId and guid(toward) then plan.lastFrontier=toward end
            if not toward then
                local mem=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored
                if not plan.runId and mem and mem.finalBossDead then
                    plan_note(plan,{event="final_boss_dead",entry=mem.finalBossDead})
                    plan_end(plan,"instance_complete");return
                end
                local rg,rp,otherFloor=remembered_goal(plan,obs)
                if rg then
                    -- Tries count per map visit, on the memory entry (a
                    -- new sighting writes a fresh entry): a ghost is not
                    -- walked again by every new plan (Grommash, 971).
                    local e=state.explored.enemies[rg]
                    e.tries=(number(e.tries) and e.tries or 0)+1
                    plan.explores=(plan.explores or 0)+1
                    toward="remembered:"..rg;tp=rp;other=otherFloor;remembered=rg
                    plan_note(plan,{event="advance_to_remembered",guid=rg,entry=e.entry,goal=rp,n=e.tries})
                else
                    local goal=T.explore_when_empty~=false and explore_goal(plan,obs)
                    if not goal then
                        -- The plan's explore budget spent is not the wing
                        -- explored out: the next plan explores on.
                        plan_end(plan,(plan.explores or 0)>=(T.explore_max or 12) and "explore_budget_spent" or "nothing_left_to_advance_toward");return
                    end
                    plan.explores=(plan.explores or 0)+1
                    plan.exploreTried=plan.exploreTried or {}
                    plan.exploreTried[#plan.exploreTried+1]=goal
                    -- Every explore goal is remembered for the map visit
                    -- (mem.tried), so a later plan does not walk it again.
                    local mem=type(state.explored)=="table" and state.explored.mapId==plan.mapId and state.explored
                    if mem then
                        local tried=type(mem.tried)=="table" and mem.tried or {}
                        tried[#tried+1]={x=goal.x,y=goal.y}
                        if #tried>128 then local kept={};for i=#tried-127,#tried do kept[#kept+1]=tried[i] end;tried=kept end
                        mem.tried=tried
                    end
                    toward="explore:"..plan.explores;tp=goal;other=false;group=nil
                    plan_note(plan,{event="explore",towards=toward,goal=goal,frontier=goal.frontier})
                end
            end
            -- Read the body's current position first: a route leg binds to
            -- its exact revision.
            plan.current={advance=true,targetGuid=toward,goal={x=tp.x,y=tp.y,z=tp.z},otherFloor=other}
            plan.advanceToward=toward;plan.advanceGroup=group;plan.advanceOtherFloor=other
            -- An explore goal is not a creature: a refused one is in
            -- exploreTried, never in frontierSkipped (that turned on the
            -- walk back to a known anchor, and the plan ping-ponged between
            -- two anchors, DMW 16 Dec 05:04-05:07).
            if continuation then
                plan.current.floorContinuation=true;plan.current.revision=continuation.revision
                plan.current.turn=continuation.turn
            end
            if continuation and not continuation.turn or remembered or plan.explores and toward=="explore:"..plan.explores then
                plan.advanceToward=nil;plan.current.explore=true;plan.current.remembered=remembered
            end
            plan.advanceTriedAt=number(now) and now or nil;state.lastAdvanceTriedAt=plan.advanceTriedAt
            next_signal(plan,"advance_status","instance_entry_status",{})
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        -- Khadgar, review of 961: a plan whose targets are all skipped
        -- tries a flank of the nearest one before it ends (the next plan
        -- would start with them skipped by unreachable memory).
        if not target and reason=="no_observed_target_in_area" and next(plan.skipped or {})~=nil and start_flank(plan,obs,true) then
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        if not target then plan_end(plan,reason);return end
        local bstep=boss_step_for(plan,obs,target)
        if bstep then return push_boss_step(plan,obs,bstep,nil,frame,sequence,in_combat,can_act) end
        -- A creature recorded walking a path that passes the anchor is
        -- ambushed there: firing points planned against where it stands now
        -- are out of range or sight by the time the tank reaches them.
        -- After an ambush that failed (the patroller never came within
        -- trigger range), pull it where it now stands. The ambush stays the
        -- fallback when no firing point reaches it (stage "planned"), and
        -- ambush_retries bounds those.
        local failed=type(plan.ambushFailures)=="table" and (plan.ambushFailures[target] or 0)>0
        local ambush=T.patrol_ambush_first~=false and not failed and patrol_ambush(plan,obs,target)
        if ambush then
            plan.pullSerial=(plan.pullSerial or 0)+1
            plan_note(plan,{event="patrol_ambush_planned",targetGuid=target,reason="recorded_patrol",triggerYards=ambush.triggerYards,passesWalked=ambush.passesWalked,passesRoute=ambush.passesRoute,qualifiedBy=ambush.qualifiedBy})
            cur={targetGuid=target,pullId=plan.id.."-"..plan.pullSerial,points=ambush_points(plan,obs,target,ambush),zones={},ambush=ambush,index=1}
            plan.current=cur;plan.stage="planned"
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        local points,why2,zones,limits=firing_points(plan,obs,target)
        plan.pullSerial=(plan.pullSerial or 0)+1
        cur={targetGuid=target,pullId=plan.id.."-"..plan.pullSerial,points=points,zones=zones,limits=limits,why=why2,index=1}
        plan.current=cur
        local cols={}
        for _,q in ipairs(points or {}) do if q.column then cols[#cols+1]={x=q.x,y=q.y,z=q.z} end end
        if #cols>0 then
            next_signal(plan,"survey","ground_layers",{mapId=plan.mapId,points=cols})
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        plan.stage="planned"
    end
    return plan_route_or_pull(plan,obs,frame,sequence,in_combat,can_act,cur,wait)
end

-- Keep these stages in a sibling function. The complete bundle also captures
-- its module locals and Lua 5.1 allows only 60 upvalues per function.
-- Continue the same decision with the selected target and its wait status.
function plan_route_or_pull(plan,obs,frame,sequence,in_combat,can_act,cur,wait)
    local T=M.plan_tuning
    local self=(obs.players or {})[obs.selfGuid]
    local now=frame.clock and frame.clock.monotonicMs
    local function advance_skipped(reason)
        if cur and cur.flank then
            plan_note(plan,{event="flank_skipped",reason=reason,targetGuid=cur.targetGuid,to=cur.goal})
            plan.current=nil;plan.stage="gather"
            return wait("flank_skipped")
        end
        plan_note(plan,{event="advance_skipped",towards=plan.advanceToward,reason=reason})
        if plan.advanceToward then
            plan.frontierSkipped[plan.advanceToward]=(reason=="repeated_capped_advance" or reason=="abandoned_floor_return") and reason or true
        end
        for _,g in ipairs(plan.advanceGroup or {}) do plan.frontierSkipped[g]=true end
        plan.advanceToward=nil;plan.advanceGroup=nil;plan.current=nil;plan.stage="gather"
        return wait(reason)
    end
    if cur and cur.advance and cur.readUnanswered then
        -- Recheck the body before asking for any route, even if only the
        -- leg was lost. A second interruption skips this advance as usual.
        if cur.floorContinuation or cur.readRestarted then return advance_skipped("advance_read_unanswered") end
        cur.readRestarted=true;cur.readUnanswered=nil;cur.from=nil
        next_signal(plan,"advance_status","instance_entry_status",{})
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if plan.stage=="advance_status" then
        local st=cur.status;cur.status=nil
        local q=type(st)=="table" and st.position
        if cur.routeError then return advance_skipped("route_start_"..tostring(cur.routeError)) end
        if type(st)~="table" or st.sessionId~=plan.sessionId or st.selfGuid~=plan.selfGuid or type(q)~="table" or
           q.known~=true or q.mapKnown~=true or q.mapId~=plan.mapId or not guid(q.revision) or
           st.motionUnconfirmed==true or st.moving==true or st.traveling==true then
            return advance_skipped("route_start_unavailable")
        end
        cur.from={x=q.x or 0,y=q.y or 0,z=q.z or 0,revision=q.revision}
        if cur.flank and not near(cur.from,plan.anchor,T.home_yards) then return advance_skipped("flank_off_anchor") end
        next_signal(plan,"advance_route","plan_route_leg",
            {expectedPositionRevision=q.revision,mapId=plan.mapId,x=cur.goal.x,y=cur.goal.y,z=cur.goal.z})
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if plan.stage=="advance_route" then
        local leg,why=nil,cur.routeError and ("route_"..tostring(cur.routeError)) or nil
        if not why then
            if not instance_entry or not instance_entry.route_leg then why="route_waypoint_mechanic_unavailable"
            else
                leg,why=instance_entry.route_leg({kind="clear_area",sessionId=plan.sessionId,selfGuid=plan.selfGuid,
                    visitId=plan.visitId,mapId=plan.mapId},{expectedPositionRevision=cur.from.revision},cur.route,true)
            end
        end
        if cur.flank then
            -- West-04 committed a surveyed height as home, then the same
            -- corridor was refused three times. A floor is not a path.
            -- Preserve the old anchor through both reads. After a definite
            -- refusal try one distinct point with a new start and route.
            local a=state.observed and state.observed.anchor
            if not a or a.positionRevision~=cur.revision or not near(a,cur.from,.05) or
               self.positionEstimated and self.writtenPositionRevision~=cur.from.revision then
                return advance_skipped("flank_origin_changed")
            end
            if not leg and (plan.signal or {}).outcome=="failed" and cur.alternate then
                plan_note(plan,{event="flank_refused",targetGuid=cur.targetGuid,reason=why,to=cur.goal})
                cur.goal,cur.angle=cur.alternate.q,cur.alternate.angle
                cur.alternate,cur.routeError,cur.from=nil,nil,nil
                next_signal(plan,"advance_status","instance_entry_status",{})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
            if not leg then return advance_skipped(why or "route_unavailable") end
            if leg.goalReached~=true or leg.unwalkedEdge or leg.serverPositionRevision~=cur.revision or
               not near(leg.start,cur.from,.05) or not near(leg.endpoint,cur.goal,.5) or
               leg.pathLength>T.advance_yards then return advance_skipped("flank_incomplete") end
            local level=self.levelKnown==true and number(self.level) and self.level or 1
            if not flank_clear(plan,obs,cur.targetGuid,cur.goal,level) or
               not flank_clear(plan,obs,cur.targetGuid,leg.endpoint,level) or
               not way_clear(obs,plan.anchor,cur.goal) or
               not way_clear(obs,a,cur.goal,nil,nil,level,leg.plannedPoints,advance_nearby(obs,level,leg.plannedPoints)) then
                return advance_skipped("flank_unsafe")
            end
            plan_note(plan,{event="anchor_flanked",targetGuid=cur.targetGuid,from=plan.anchor,to=cur.goal,angle=cur.angle})
            plan.anchor=cur.goal;plan.prevAnchor=nil;plan.advancedToward=nil
            plan.skipped={};plan.timeoutSkips=nil;plan.cycleFails=nil;plan.attempts={};plan.retried=nil
            plan.current=nil;plan.stage="gather"
            return wait("flanking")
        end
        if not leg then return advance_skipped(why or "route_unavailable") end
        if flat(leg.plannedPoints[1],plan.anchor)>T.home_yards then return advance_skipped("route_start_off_anchor") end
        local to,stop,blocker=advance_along_route(plan,obs,leg.plannedPoints,cur.otherFloor)
        if cur.ramp and cur.ramp.destination then
            -- The shorter destination can have a different approach. Screen the
            -- complete new path before requesting rays, never splice the two.
            local prior=cur.ramp
            if stop~="aggro_range" or not M.ramp_valid(plan,obs,prior) or not now or
               now<prior.at or now-prior.at>8000 or leg.goalReached~=true or
               not near(leg.endpoint,prior.destination,.001) then return advance_skipped("ramp_changed") end
            cur.ramp=M.ramp_read(plan,obs,cur,leg,prior.at)
            if not cur.ramp or cur.ramp.through~=#leg.plannedPoints then return advance_skipped("ramp_changed") end
        elseif stop=="aggro_range" and not cur.ramp then
            cur.ramp=M.ramp_read(plan,obs,cur,leg,now)
            if cur.ramp then
                local q=leg.plannedPoints[cur.ramp.through]
                cur.ramp.destination=q
                cur.route=nil
                next_signal(plan,"advance_route","plan_route_leg",
                    {expectedPositionRevision=cur.from.revision,mapId=plan.mapId,x=q.x,y=q.y,z=q.z})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
        end
        if cur.ramp then
            local ok,batch=M.ramp_batch(plan,obs,cur,now)
            if batch then
                next_signal(plan,"advance_route","line_of_sight",{mapId=plan.mapId,pairs=batch})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
            if ok then
                local prefix={}
                for i=1,cur.ramp.through do prefix[i]=leg.plannedPoints[i] end
                local q,halt=advance_along_route(plan,obs,prefix,true,cur.ramp)
                if not q or halt or q.index~=#prefix then return advance_skipped("ramp_interrupted") end
                to,stop,blocker=q,nil,nil
            else
                cur.ramp=nil
            end
        end
        plan_note(plan,{event="advance_route",towards=cur.targetGuid,otherFloor=cur.otherFloor,pathLength=leg.pathLength,points=#leg.plannedPoints,
            walked=to and to.walked,stop=stop,blocker=blocker,to=to and {x=to.x,y=to.y,z=to.z}})
        if stop then cur.floorDetour=nil end
        -- The extra leg must gain the floor on a fresh, complete route.
        -- For a hostile objective use only the ordinary clear prefix up to
        -- its own aggro boundary. Never walk to the creature itself.
        if cur.floorContinuation then
            local reached=not stop and near(to,leg.endpoint,.05) and near(to,cur.goal,T.home_yards)
            if cur.turn then
                reached=stop=="aggro_range" and blocker==cur.targetGuid and
                    leg.guidanceStatus=="complete_corridor" and near(leg.endpoint,cur.goal,2) and
                    to and math.abs(to.z-cur.goal.z)<=T.advance_floor_yards
            end
            if not reached or leg.unwalkedEdge or leg.goalReached~=true or
               leg.serverPositionRevision~=cur.revision or not near(leg.start,cur.from,.05) or
               math.abs(to.z-plan.anchor.z)<=T.advance_floor_yards or
               flat(to,cur.goal)>flat(plan.anchor,cur.goal)-T.min_advance_yards then
                return advance_skipped(stop or "floor_continuation_incomplete")
            end
        end
        -- A patrol's leg ahead blocks the walk as its walked path does: the
        -- same pull, ambush or wait follows.
        if stop=="patrol_leg" then stop="patrol_path" end
        if not to and (stop=="aggro_range" or stop=="patrol_path") and T.frontier_pull_blockers~=false and frontier_blocker(plan,obs,blocker) then
            -- The walk enters this observed creature's range, or the observed
            -- path of this live patrol, before any clear step: pull it from
            -- here as usual, then look again.
            plan_note(plan,{event="frontier_blocked",towards=cur.targetGuid,blocker=blocker})
            plan.frontierPull=blocker;plan.advanceToward=nil;plan.advanceGroup=nil;plan.current=nil;plan.stage="gather"
            return wait("pulling_frontier_blocker")
        end
        if not to and stop=="patrol_path" and guid(blocker) and not (obs.targets or {})[blocker] and number(now) and idle_left_ms(now)>0 and
           (not plan.patrolWait or plan.patrolWait.guid~=blocker or now-plan.patrolWait.since<T.patrol_wait_ms) then
            -- The recorded patrol is out of sight on its loop: it cannot be
            -- pulled now, and nothing behind it can be reached. Hold at the
            -- anchor and look again; after patrol_wait_ms skip as before.
            if not plan.patrolWait or plan.patrolWait.guid~=blocker then
                plan.patrolWait={guid=blocker,since=now}
                plan_note(plan,{event="waiting_for_blocking_patrol",towards=cur.targetGuid,blocker=blocker})
            end
            plan.patrolWait.at=now
            plan.advanceToward=nil;plan.advanceGroup=nil;plan.current=nil;plan.stage="gather"
            return wait("waiting_for_blocking_patrol")
        end
        if not to and stop=="patrol_path" and guid(blocker) and not (obs.targets or {})[blocker] then
            -- The hold ran out (Grommash, review of 870: never a skip that can
            -- end the plan). The patrol is still out of sight, so the walk
            -- goes on past its recorded path; the mid-walk check stops it
            -- where the patrol shows up, and the frontier pull takes it.
            plan.patrolPassed=plan.patrolPassed or {};plan.patrolPassed[blocker]=true
            plan_note(plan,{event="patrol_hold_expired",towards=cur.targetGuid,blocker=blocker})
            plan.patrolWait=nil
            patrol_skip=plan.patrolPassed
            to,stop,blocker=advance_along_route(plan,obs,leg.plannedPoints)
            patrol_skip=nil
            plan_note(plan,{event="advance_route",towards=cur.targetGuid,pathLength=leg.pathLength,points=#leg.plannedPoints,
                walked=to and to.walked,stop=stop,blocker=blocker,to=to and {x=to.x,y=to.y,z=to.z},pastUnseenPatrol=true})
        end
        if not to then return advance_skipped("no_clear_route") end
        if M.abandoned_return(plan,obs,cur,leg,to,stop) then
            plan.advanceGroup=nil
            return advance_skipped("abandoned_floor_return")
        end
        if M.repeated_cap(plan,obs,cur,leg,to,stop) then
            -- Defer only that stale focus, not an untried neighbor. The
            -- ordinary frontier scan still requires new status and route reads.
            plan.advanceGroup=nil
            return advance_skipped("repeated_capped_advance")
        end
        local through=to.index;to.index=nil
        if repeats_floor_leg(plan,obs,cur,to) and not (stop=="aggro_range" and frontier_blocker(plan,obs,blocker)) then
            local goal=floor_detour(plan,obs)
            if not goal then return advance_skipped("repeated_floor_leg") end
            plan_note(plan,{event="floor_detour",towards=cur.targetGuid,from=plan.anchor,repeated=to,goal=goal})
            plan.current={advance=true,targetGuid="floor:"..#plan.floorDetours,goal=goal,otherFloor=true,explore=true,floorDetour=true}
            plan.advanceToward=nil;plan.advanceGroup=nil;plan.advanceOtherFloor=true
            next_signal(plan,"advance_status","instance_entry_status",{})
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        -- Khadgar, review of 901: the walk is one route leg (at most 180 yd).
        -- Toward another floor, an advance cut short by the leg or by the
        -- yard cap is chained: the next advance goes on toward the same
        -- target from the new anchor (plan_advance arrival below).
        plan.advanceCut=cur.otherFloor and (stop=="advance_yards" or leg.goalReached~=true) or nil
        plan.advanceWalked=to.walked
        to.walked=nil
        -- route_leg validated and copied at most 256 XYZ samples. Watch
        -- every point through the chosen index, even if the route passes
        -- near the endpoint earlier. Leave the unselected suffix out.
        local route={}
        for i=1,through do route[i]=leg.plannedPoints[i] end
        plan.advanceRoute=route;plan.advanceBlocked=nil
        -- Khadgar, DMW 16 Dec 21:49-23:14: an advance that halts at a
        -- creature's aggro edge stops beside the next pull. On arrival that
        -- creature is pulled from there (frontierPull), even beyond
        -- areaYards, instead of advancing again into the same edge.
        plan.advanceHalt=stop=="aggro_range" and guid(blocker) and blocker or nil
        plan.current=nil
        plan.stage="gather";plan.advanceTo=to
        plan.serial=plan.serial+1;plan.child=plan.id.."-a"..plan.serial;plan.childKind="advance"
        M.on_event({kind="command",value={task="go_to",id=plan.child,mapId=plan.mapId,x=to.x,y=to.y,z=to.z,arrivalDistance=2}})
        if not state.next or state.next.id~=plan.child then
            plan.child=nil;plan.advanceTo=nil;plan_end(plan,"advance_not_admitted");return
        end
        if cur.ramp then
            cur.ramp.rays=nil;cur.ramp.child=plan.child;plan.rampWalk=cur.ramp
        end
        if cur.floorDetour and not stop and leg.goalReached~=true and not leg.unwalkedEdge and
           near(to,leg.endpoint,.05) and math.abs(to.z-plan.anchor.z)<=T.advance_floor_yards and
           flat(to,cur.goal)<=flat(plan.anchor,cur.goal)-T.min_advance_yards then
            plan.floorHint={child=plan.child,goal=cur.goal,targetGuid=cur.targetGuid}
        elseif cur.otherFloor and not cur.explore and not cur.floorContinuation and not plan.turnUsed and
               not stop and not leg.unwalkedEdge and leg.guidanceStatus=="complete_corridor" and leg.goalReached~=true and
               near(to,leg.endpoint,.05) and math.abs(to.z-plan.anchor.z)<=T.advance_floor_yards and
               flat(to,cur.goal)>flat(plan.anchor,cur.goal)-T.min_advance_yards then
            local n=(obs.targets or {})[cur.targetGuid]
            if n and guid(n.positionRevision) and M.requested_entry(plan.frontierEntries,n.entry) then
                local hint={child=plan.child,goal=cur.goal,targetGuid=cur.targetGuid,
                    turn={entry=n.entry,sighting=n.positionRevision,team=M.pull_team(obs),refusal=plan.skipped[cur.targetGuid]}}
                if M.same_turn(plan,obs,hint) then plan.floorHint=hint;plan.turnUsed=true end
            end
        end
        return wait("advancing_anchor")
    end
    if plan.stage=="flank_survey" then
        -- Khadgar, review of 961: the flank anchor stands on surveyed floor
        -- (the nearest layer within advance_floor_yards of the anchor's
        -- height), re-checked against observed patrol paths at that height.
        local self_=self or {}
        local level=self_.levelKnown==true and number(self_.level) and self_.level or 1
        local pick,alternate
        for i,q in ipairs(cur.cands or {}) do
            local col=type(cur.columns)=="table" and cur.columns[i]
            local ok=type(col)=="table" and (col.error==nil or col.error=="") and type(col.heights)=="table"
            local best
            for _,h in ipairs(ok and col.heights or {}) do
                if number(h) and math.abs(h-plan.anchor.z)<=(T.advance_floor_yards or 6) and
                   (not best or math.abs(h-plan.anchor.z)<math.abs(best-plan.anchor.z)) then best=h end
            end
            local f=best and {x=q.x,y=q.y,z=best}
            if f and flank_clear(plan,obs,cur.targetGuid,f,level) and way_clear(obs,plan.anchor,f) then
                if not pick then pick={q=f,angle=q.angle}
                elseif not near(f,pick.q,T.home_yards) then alternate={q=f,angle=q.angle};break end
            end
        end
        local g=cur.targetGuid
        plan.current=nil;plan.stage="gather"
        if not pick then
            plan_note(plan,{event="flank_no_floor",targetGuid=g,candidates=#(cur.cands or {}),error=cur.surveyError})
            return wait("flank_no_floor")
        end
        local a=state.observed and state.observed.anchor
        if not a or not near(a,plan.anchor,T.home_yards) then return wait("flank_off_anchor") end
        plan.current={flank=true,advance=true,targetGuid=g,goal=pick.q,angle=pick.angle,alternate=alternate,
            revision=a.positionRevision,flankGroup=cur.flankGroup}
        next_signal(plan,"advance_status","instance_entry_status",{})
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if plan.stage=="survey" then
        local target=cur.targetGuid
        if cur.surveyError then cur.points,cur.why=nil,"floor_survey_failed"
        else cur.points,cur.why=floor_points(plan,obs,target,cur.points,cur.columns,cur.limits) end
        plan_note(plan,{event="floor_survey",targetGuid=target,columns=cur.columns and #cur.columns or nil,
            points=cur.points and #cur.points or 0,error=cur.surveyError})
        cur.columns=nil;plan.stage="planned"
        -- Line of sight from each firing point (eye height) to the target:
        -- the realm refuses a shot it cannot see (SPELL_FAILED_LINE_OF_SIGHT).
        local tp=cur.limits and cur.limits.target
        if cur.points and #cur.points>0 and tp then
            local pairs_={}
            for _,q in ipairs(cur.points) do
                pairs_[#pairs_+1]={from={x=q.x,y=q.y,z=q.z+T.eye_yards},to={x=tp.x,y=tp.y,z=tp.z+T.target_sight_yards}}
            end
            next_signal(plan,"sight","line_of_sight",{mapId=plan.mapId,pairs=pairs_})
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
    end
    if plan.stage=="sight" then
        -- Keep the points static collision does not block. A query that could
        -- not run keeps them all: the server still decides each shot.
        local kept,blocked,sighted={},0,{}
        for i,q in ipairs(cur.points or {}) do
            local r=cur.sight and cur.sight[i]
            local tested=type(r)=="table" and (r.error==nil or r.error=="")
            if cur.sight and tested and r.clear~=true then blocked=blocked+1
            elseif #kept<M.plan_tuning.max_firing_points then
                kept[#kept+1]=q
                sighted[#kept]=tested and r.clear==true and not cur.sightUncertain or false
            end
        end
        plan_note(plan,{event="sight_check",targetGuid=cur.targetGuid,points=#kept,blocked=blocked,error=cur.sightError})
        cur.points=#kept>0 and kept or nil
        cur.sighted=sighted
        cur.sight,cur.sightError,cur.sightUncertain=nil,nil,nil;plan.stage="planned"
        -- Nothing in the normal lane sees it (around a corner): search again
        -- farther out, once. The tank walks out until it sees the target,
        -- shoots, and runs back so the pull comes around the corner to us.
        if not cur.points and not cur.widened and max_lane_yards()>lane_yards() then
            cur.widened=true
            local points,_,zones,limits=firing_points(plan,obs,cur.targetGuid,max_lane_yards())
            local cols,keep={},{}
            for _,q in ipairs(points or {}) do
                if q.column and flat(q,plan.anchor)>lane_yards()-1 then cols[#cols+1]={x=q.x,y=q.y,z=q.z};keep[#keep+1]=q end
            end
            plan_note(plan,{event="sight_search_widened",targetGuid=cur.targetGuid,laneYards=max_lane_yards(),columns=#cols})
            if #cols>0 and limits then
                cur.points,cur.zones,cur.limits=keep,zones,limits
                next_signal(plan,"survey","ground_layers",{mapId=plan.mapId,points=cols})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
        end
        if not cur.points then cur.why="no_sight_firing_point" end
    end
    if plan.stage=="planned" then
        local target,points,why2,zones=cur.targetGuid,cur.points,cur.why,cur.zones
        if not points then
            local ambush=patrol_ambush(plan,obs,target)
            if ambush then
                plan_note(plan,{event="patrol_ambush_planned",targetGuid=target,reason=why2 or "no_safe_firing_point",triggerYards=ambush.triggerYards,passesWalked=ambush.passesWalked,passesRoute=ambush.passesRoute,qualifiedBy=ambush.qualifiedBy})
                cur.ambush=ambush;cur.points=ambush_points(plan,obs,target,ambush);cur.zones={};cur.why=nil
                points,why2,zones=cur.points,nil,cur.zones
            end
        end
        -- DMW 16 Dec 09:47-09:53 (c1127): four Ironbark patrols were shot
        -- from firing points sighted against where each stood at planning;
        -- by the shot it had walked on, and the realm refused every shot
        -- (SPELL_FAILED_LINE_OF_SIGHT, 47). A patrol is shot from those
        -- points as a closing ambush: hold at the point and fire when it walks
        -- toward the body inside the shot's range.
        if points and not cur.ambush and T.patrol_static_ambush~=false then
            local b=state.patrols
            local row=type(b)=="table" and b.visitId==obs.visitId and b.mapId==obs.mapId and type(b.creatures)=="table" and b.creatures[target]
            if is_patrol(row) then
                local trigger=T.patrol_ambush_yards
                local sp=(obs.spells or {})[tostring(plan.spellId)]
                local maxr=type(sp)=="table" and number(sp.maxRange) and sp.maxRange
                if maxr and maxr>(T.ambush_range_margin or 3)+1 then trigger=math.min(trigger,maxr-(T.ambush_range_margin or 3)) end
                local avoid={}
                for g,other in pairs(b.creatures) do
                    if g~=target and #avoid<8 and is_patrol(other) then avoid[#avoid+1]=g end
                end
                cur.ambush={triggerYards=trigger,closing=true,avoidGuids=avoid,avoidYards=#avoid>0 and T.patrol_ambush_avoid_yards or nil,qualifiedBy="firing_points"}
                plan_note(plan,{event="patrol_ambush_planned",targetGuid=target,reason="patrol_target",triggerYards=trigger,qualifiedBy="firing_points"})
            end
        end
        if not points then
            why2=why2 or "no_safe_firing_point"
            local bstep=boss_step_for(plan,obs,target,why2)
            if bstep then plan.current=nil;return push_boss_step(plan,obs,bstep,why2,frame,sequence,in_combat,can_act) end
            if body_pull_waiting(plan,target) then plan.current=nil;plan.stage="gather";return wait("body_pull_waits_for_party") end
            plan.skipped[target]=why2;plan_note(plan,{event="target_skipped",targetGuid=target,reason=why2});plan.current=nil
            if plan.targetGuid then plan.endReason=why2;plan.stage="end";return plan_step(plan,obs,frame,sequence,in_combat,can_act) end
            -- One firing point search per decision: the next target waits for
            -- the next decision so a long skip list cannot exhaust the budget.
            plan.stage="gather";return wait(why2)
        end
        if plan.dryRun then
            plan_note(plan,{event="dry_run",targetGuid=target,firingPoints=points,zones=#zones,unready=plan.unready})
            plan.current=nil;plan_end(plan,"dry_run");return
        end
        -- DMW 16 Dec 20:24: a shot pulled a pack of five home to the
        -- anchor; two went to the healer and killed her. A crowd above
        -- max_pack has its extra members crowd-controlled first by learned
        -- controls in the party; without enough, it is shot with the party
        -- ready at the anchor. The crowd is a proximity guess, not an
        -- observed pack (AGENTS.md): skipping it as too big left the
        -- Highborne room unpulled for 80 minutes (DMW 16 Dec 21:49-23:10).
        -- The shot pulls the target and whatever the server sends with it.
        local size=cur.limits and cur.limits.packSize or 1
        if size>T.max_pack then
            local control=pack_control_plan(plan,obs,target,size)
            if control and #control>0 then
                cur.control=control
                plan_note(plan,{event="pack_control_planned",targetGuid=target,pack=size,controls=#control})
                local body="ccp|"..cur.pullId
                for _,c in ipairs(control) do body=body.."|"..c.targetGuid.."|"..c.technique.."|"..c.memberGuid end
                next_signal(plan,"pack_control","send_party_message",{body=body})
                return plan_step(plan,obs,frame,sequence,in_combat,can_act)
            end
            if plan_unready(plan,obs) and body_pull_wait(plan,target,"pack_waits_for_party") then
                plan.current=nil;plan.stage="gather";return wait("pack_waits_for_party")
            end
            plan_note(plan,{event="crowd_unconfirmed",targetGuid=target,pack=size,partyReady=not plan_unready(plan,obs)})
            plan.bodyPullWait=nil
        end
        plan_note(plan,{event="pull_planned",targetGuid=target,points=#points,pack=cur.limits and cur.limits.packSize or nil})
        if plan.icon~=0 then next_signal(plan,"announce","set_raid_mark",{icon=plan.icon,targetGuid=target})
        else plan.stage="announce" end
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if plan.stage=="pack_control" then
        -- Wait to observe every ordered control land, as a boss pull's
        -- control does; then pull. A control not observed skips the target
        -- (its order is cancelled by the abort); a fight that starts meanwhile
        -- is fought, the controls kept.
        if not number(now) then return wait("task_clock_unavailable") end
        -- The target died or left (a fight that started meanwhile, which the
        -- plan fights before any stage): the pull is over; withdraw the order.
        local tn=(obs.targets or {})[cur.targetGuid]
        if not alive(tn) or tn.attackable~=true then
            plan_note(plan,{event="target_gone",targetGuid=cur.targetGuid})
            if plan.targetGuid then plan.endReason="target_gone" end
            next_signal(plan,plan.targetGuid and "end" or "gather","send_party_message",{body="abort|"..cur.pullId})
            plan.current=nil;return wait("target_gone")
        end
        cur.ccAt=cur.ccAt or now
        local held=0
        for _,c in ipairs(cur.control or {}) do if control_held(obs,c.targetGuid) then held=held+1 end end
        local all=held==#(cur.control or {})
        if not all and not in_combat and now-cur.ccAt<T.boss_control_wait_ms then return wait("waiting_for_pack_control") end
        plan_note(plan,{event=all and "pack_control_observed" or "pack_control_not_observed",targetGuid=cur.targetGuid,held=held,waitedMs=now-cur.ccAt})
        if all then
            plan_note(plan,{event="pull_planned",targetGuid=cur.targetGuid,points=#cur.points,pack=cur.limits and cur.limits.packSize or nil,controlled=held})
            if plan.icon~=0 then next_signal(plan,"announce","set_raid_mark",{icon=plan.icon,targetGuid=cur.targetGuid})
            else plan.stage="announce" end
            return plan_step(plan,obs,frame,sequence,in_combat,can_act)
        end
        local target=cur.targetGuid
        plan.skipped[target]="pack_control_not_observed"
        plan_note(plan,{event="target_skipped",targetGuid=target,reason="pack_control_not_observed"})
        -- Grommash, review of 958: the abort goes out in combat too, so no
        -- member keeps a maintained control on a pack nobody pulls; a control
        -- already holding breaks no later than the fight needs it to.
        if in_combat then
            next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId})
            plan.current=nil;return wait("pack_control_not_observed")
        end
        if plan.targetGuid then plan.endReason="pack_control_not_observed" end
        next_signal(plan,plan.targetGuid and "end" or "gather","send_party_message",{body="abort|"..cur.pullId})
        plan.current=nil;return wait("pack_control_not_observed")
    end
    if plan.stage=="announce" then
        if plan.kind=="clear_area" then cur.pullTeam=M.pull_team(obs) end
        cur.announced=true
        next_signal(plan,"settle","send_party_message",{body="pull|"..cur.pullId.."|"..cur.targetGuid.."|"..math.floor(plan.responseYards)},
            {announce=true,pullId=cur.pullId})
        return plan_step(plan,obs,frame,sequence,in_combat,can_act)
    end
    if plan.stage=="settle" then
        if not number(now) then return wait("task_clock_unavailable") end
        cur.settleFrom=cur.settleFrom or now
        if now-cur.settleFrom<plan.settleMs then return wait("waiting_for_party_hold") end
        plan.stage="pull"
    end
    if plan.stage=="pull" then
        local npc=(obs.targets or {})[cur.targetGuid]
        if not alive(npc) or npc.attackable~=true or plan.noAmmoAt and npc.protected==true then
            plan_note(plan,{event="target_gone",targetGuid=cur.targetGuid})
            next_signal(plan,plan.targetGuid and "end" or "gather","send_party_message",{body="abort|"..cur.pullId})
            if plan.targetGuid then plan.endReason="target_gone" end
            plan.current=nil;return wait("target_gone")
        end
        -- Retain the normal gather, control and hold checks. An unavailable
        -- shot may use only the ordinary guarded fallback for exhausted points.
        -- A fresh plan, resupply or finite expiry permits a new intentional shot.
        if plan.noAmmoAt and (not number(now) or now<plan.noAmmoAt or
           now-plan.noAmmoAt>=T.ammo_recheck_ms) then plan.noAmmoAt=nil end
        local noAmmo=plan.kind=="clear_area" and plan.noAmmoAt~=nil
        local point=cur.points[cur.index]
        if noAmmo then
            local team=cur.pullTeam
            if not team or team~=M.pull_team(obs) or in_combat or not M.fallback_ready(plan,obs) then
                plan.current=nil;plan.stage="gather"
                if team and team==M.pull_team(obs) and cur.announced then
                    next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId},{pullTeam=team})
                end
                return wait("body_pull_waits_for_party")
            end
            point=nil
        end
        if not point and not noAmmo and cur.ambush and not plan.targetGuid then
            -- A failed ambush is not a fact about the patrol: the next
            -- attempt pulls it where it stands, or ambushes its next pass when
            -- no firing point reaches it. Up to ambush_retries, then skip.
            plan.ambushFailures=type(plan.ambushFailures)=="table" and plan.ambushFailures or {}
            local n=(plan.ambushFailures[cur.targetGuid] or 0)+1
            plan.ambushFailures[cur.targetGuid]=n
            if n<=(T.ambush_retries or 0) then
                plan_note(plan,{event="ambush_retry",targetGuid=cur.targetGuid,failures=n})
                next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId})
                plan.current=nil;return wait("ambush_retry")
            end
        end
        -- Khadgar, DMW 16 Dec 18:45 wipe: two shots refused out of range (97)
        -- re-plan the firing point from what has been observed since (the
        -- target's wander, wander_extent), once per target; never a body pull
        -- on that pass.
        if not point and not noAmmo and (cur.rangeRefused or 0)>=math.min(T.refused_shot_limit or 2,math.max(1,#(cur.points or {}))) then
            plan.rangeReplans=type(plan.rangeReplans)=="table" and plan.rangeReplans or {}
            if not plan.rangeReplans[cur.targetGuid] then
                plan.rangeReplans[cur.targetGuid]=true
                plan_note(plan,{event="firing_point_replanned",targetGuid=cur.targetGuid,refused=cur.rangeRefused,serverFailure=97})
                next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId})
                plan.current=nil;return wait("firing_point_replanned")
            end
        end
        if not point then
            -- DMW 15 Dec iteration 3b: every firing point's shot drew no GO
            -- and the plan ended with the target alive 74 yd out. A target no
            -- shot reaches gets the body pull (patrol-timed, brought home).
            local bstep=boss_step_for(plan,obs,cur.targetGuid,"no_firing_point_worked")
            if bstep then
                if noAmmo and bstep.returnHome then bstep.pullTeam=cur.pullTeam end
                next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId},{pullTeam=bstep.pullTeam})
                plan.current=nil;return push_boss_step(plan,obs,bstep,"no_firing_point_worked",frame,sequence,in_combat,can_act)
            end
            if body_pull_waiting(plan,cur.targetGuid) then
                -- The failed shots stay counted: the next pass body pulls.
                next_signal(plan,"gather","send_party_message",{body="abort|"..cur.pullId})
                plan.current=nil;return wait("body_pull_waits_for_party")
            end
            plan.skipped[cur.targetGuid]="no_firing_point_worked"
            plan_note(plan,{event="target_skipped",targetGuid=cur.targetGuid,reason="no_firing_point_worked"})
            if plan.targetGuid then plan.endReason="no_firing_point_worked" end
            next_signal(plan,plan.targetGuid and "end" or "gather","send_party_message",{body="abort|"..cur.pullId})
            plan.current=nil;return wait("no_firing_point_worked")
        end
        local a=state.observed and state.observed.anchor
        if not a or not near(a,plan.anchor,T.home_yards) then return wait("waiting_for_stopped_anchor") end
        if not can_act then return wait("starting_pull") end
        plan.serial=plan.serial+1;plan.child=cur.pullId.."-"..cur.index;plan.childKind="ranged_pull"
        local v={task="ranged_pull",id=plan.child,targetGuid=cur.targetGuid,spellId=plan.spellId,anchor=a,backpedal=true,ambush=cur.ambush}
        if not point.anchor then
            v.firingPoint={x=point.x,y=point.y,z=point.z}
            if cur.widened and cur.limits and cur.limits.lane then v.laneYards,v.floorYards=max_lane_yards(),max_floor_yards() end
            if #cur.zones>0 then v.avoid=cur.zones end
        end
        M.on_event({kind="command",value=v})
        if not state.next or state.next.id~=plan.child then
            plan_note(plan,{event="pull_not_admitted",targetGuid=cur.targetGuid,index=cur.index,error=state.inputError})
            plan.child=nil;cur.index=cur.index+1;return wait("pull_not_admitted")
        end
        -- Pin the whole survey to its first admitted child. A point
        -- already waiting at the cutoff cannot buy time on the next one.
        if cur.index==1 and cur.ambush and cur.ambush.qualifiedBy=="firing_points" then
            cur.closingSince=now
        end
        return wait("pulling")
    end
    return wait(plan.stage)
end
function plan_receipt(event)
    local plan=plan_top(state.plan);local r=event.receipt
    local op=plan and plan.signal
    if not op or op.settled or not r then return end
    local p=r.payload or {}
    if p.policy_request_id~=op.requestId or p.capability~=op.capability then return end
    op.outcome=r.outcome;op.phase=p.phase;op.error=p.error
    if r.outcome=="unknown" or p.reconciliationRequired==true then op.uncertain=true end
    if op.capability=="line_of_sight" then
        if r.outcome=="unknown" or r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or r.outcome=="settled_unverified" then
            op.settled=true
            local cur=plan.current
            local res=r.outcome=="confirmed" and type(p.result)=="table" and p.result.results
            if cur and cur.ramp and (p.phase~="line_of_sight_returned" or not res or
               p.result.selfGuid~=plan.selfGuid or p.result.sessionId~=plan.sessionId or
               p.result.mapId~=plan.mapId or p.result.visitId~=plan.visitId) then res=nil end
            if cur then
                if type(res)=="table" and #res==op.pairs then cur.sight=res;cur.sightUncertain=op.uncertain
                else cur.sightError=p.error or ("sight_"..tostring(r.outcome)) end
            end
        end
        return
    end
    if op.capability=="instance_entry_status" or op.capability=="plan_route_leg" then
        if r.outcome=="unknown" or r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or r.outcome=="settled_unverified" then
            op.settled=true
            local cur=plan.current
            if cur then
                if r.outcome=="confirmed" and type(p.result)=="table" then
                    if op.capability=="instance_entry_status" then cur.status=p.result else cur.route=p.result end
                else cur.routeError=p.error or tostring(r.outcome) end
            end
        end
        return
    end
    if op.capability=="ground_layers" then
        if r.outcome=="unknown" or r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or r.outcome=="settled_unverified" then
            op.settled=true
            local cur=plan.current
            local cols=r.outcome=="confirmed" and type(p.result)=="table" and p.result.columns
            if cur then
                if type(cols)=="table" and #cols==op.columns then cur.columns=cols
                else cur.surveyError=p.error or ("survey_"..tostring(r.outcome)) end
            end
        end
        return
    end
    if r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or r.outcome=="settled_unverified" or op.uncertain then
        op.settled=true
        plan_note(plan,{event="signal",capability=op.capability,body=op.body,outcome=r.outcome,error=p.error})
        -- A signal is a mutation: a written one settles unverified with its
        -- transport write, never "confirmed". Without a written hold message
        -- the party would follow the tank out.
        op.written=(r.outcome=="confirmed" or r.outcome=="settled_unverified") and p.transport_written==true and
            p.reconciliationRequired~=true or nil
        if op.capability=="send_party_message" and op.announce and not op.written then
            plan.abortReason="pull_announcement_not_confirmed";plan.stage="end"
            if r.outcome~="not_dispatched" then plan.pendingSignal={capability="send_party_message",fields={body="abort|"..op.pullId}} end
        end
    end
end

-- Whether any task is running or queued; the session keeps deciding every
-- tick while one is.
function M.busy() return state.current~=nil or state.next~=nil end
-- The body's current and next task and its own plan, for callers that must
-- not supersede them (a new command finishes the current task).
function M.active()
    local c,n,pl=state.current,state.next,state.plan
    if not c and not n and not pl then return nil end
    return {current=c and {id=c.id,kind=c.kind} or nil,next=n and {id=n.id,kind=n.kind} or nil,plan=pl and pl.id or nil}
end

function M.withholds_assistance()
    local current,queued=state.current,state.next
    return current and current.kind=="wait_here" and current.assist==false or
           queued and queued.kind=="wait_here" and queued.assist==false or false
end

local function with_plan(s,plan)
    local out={}
    for k,v in pairs(type(s)=="table" and s or {}) do out[k]=v end
    out.plan=plan_status(plan)
    return out
end
-- A plan's pull child that never finishes (a confirmed shot whose target never
-- comes, a return that never settles) is canceled after pull_child_ms; the
-- plan then fights what came or tries its next firing point.
local function plan_child_watchdog(plan,frame,obs)
    local now=frame.clock and frame.clock.monotonicMs
    -- Grommash, review of 930: the look for an unseen resurrector is bounded
    -- by rez_check_ms. It is cancelled there and counts as checked (the
    -- resurrector was marked checked when the walk started).
    if plan and plan.child and plan.childKind=="rez_check" and number(now) then
        plan.rezSince=plan.rezSince and plan.rezSince.id==plan.child and plan.rezSince or {id=plan.child,at=now}
        local timer=plan.rezSince
        if now<(timer.last or timer.at) then timer.at=now-math.max(0,(timer.last or timer.at)-timer.at) end
        timer.last=now
        if now-timer.at>=(M.plan_tuning.rez_check_ms or 30000) then
            local child=plan.child
            plan_note(plan,{event="rezzer_check_timed_out",child=child})
            plan.child=nil;plan.childKind=nil
            M.on_event({kind="command",value={task="cancel_task",id=child}})
            return
        end
    end
    -- Grommash, review of 928: the intercept's go-get bound holds while a meet
    -- walk runs. At goGetMs the walk is cancelled; the next tick ends the step
    -- intercept_timed_out.
    -- The meet walk is this step's own go_to child, named <id>-w<serial>.
    local walk=plan and plan.meet and plan.stage=="boss_wait" and number(plan.serial) and plan.child==plan.id.."-w"..plan.serial and plan.child
    if walk and plan.meetCancel~=walk and (state.current and state.current.id==walk or state.next and state.next.id==walk) and number(now) and
       number(plan.meetSince) and number(plan.goGetMs) and now-plan.meetSince>=plan.goGetMs then
        plan_note(plan,{event="intercept_walk_cancelled",child=walk,elapsedMs=now-plan.meetSince})
        plan.meetCancel=walk
        M.on_event({kind="command",value={task="cancel_task",id=walk}})
        return
    end
    -- Khadgar, 17 Dec 00:26 (DMW 00:15-00:25, and 15 Dec 18:45): the
    -- never-stop ladder's step child sat in waiting_for_floor_step_evidence
    -- and held the plan, so no other rung could act. Every ladder child has
    -- a hard deadline, ladder_child_ms from its start on the frame clock: on
    -- expiry the plan stops waiting on it (ladder_child_deadline), cancels
    -- it, and the ladder moves on.
    if plan and plan.child and plan.ladderChild==plan.child and number(now) then
        plan.ladderSince=plan.ladderSince and plan.ladderSince.id==plan.child and plan.ladderSince or {id=plan.child,at=now}
        local limit=plan.ladderSince.relog and (M.plan_tuning.ladder_relog_child_ms or 60000) or (M.plan_tuning.ladder_child_ms or 30000)
        if now-plan.ladderSince.at>=limit then
            local child=plan.child
            plan_note(plan,{event="ladder_child_deadline",child=child,ms=now-plan.ladderSince.at,idleMs=number(plan.idleSince) and now-plan.idleSince or nil})
            plan.child=nil;plan.childKind=nil;plan.ladderChild=nil;plan.ladderSince=nil
            M.on_event({kind="command",value={task="cancel_task",id=child}})
        end
        return
    end
    -- DMW 16 Dec 03:21-03:32: an ended plan's walk home whose body input was
    -- refused every time never finished, and the plan sat at stage "end" for
    -- 11 minutes (the driver waits for no plan). A walk home is bounded by
    -- end_home_ms: the plan cancels it and stops waiting on it. An ended plan
    -- then retires where the body stands; otherwise it counts a failed return.
    if plan and plan.child and plan.childKind=="go_to" and plan.homeChild==plan.child and number(now) then
        plan.homeSince=plan.homeSince and plan.homeSince.id==plan.child and plan.homeSince or {id=plan.child,at=now}
        -- Khadgar, review of 903: a walk home still closing on the anchor is
        -- not stalled (901 allows ~180 yd). The clock restarts whenever the
        -- distance to the anchor has shrunk by home_progress_yards.
        local self=obs and (obs.players or {})[obs.selfGuid]
        local p=self and plan.anchor and position(self,obs.mapId)
        local d=p and flat(p,plan.anchor)
        if d and (not number(plan.homeSince.best) or d<=plan.homeSince.best-(M.plan_tuning.home_progress_yards or 2)) then
            plan.homeSince.best=d;plan.homeSince.at=now
        end
        if now-plan.homeSince.at>=(M.plan_tuning.end_home_ms or 30000) then
            local child=plan.child
            plan_note(plan,{event="end_home_timed_out",child=child,stage=plan.stage})
            plan.child=nil;plan.childKind=nil;plan.homeChild=nil
            M.on_event({kind="command",value={task="cancel_task",id=child}})
            if plan.stage=="end" then plan_end(plan,plan.abortReason or plan.endReason or "complete")
            else plan.homeFailed=(plan.homeFailed or 0)+1 end
        end
        return
    end
    if not plan or not plan.child or plan.childKind~="ranged_pull" or not number(now) then return end
    plan.childSince=plan.childSince and plan.childSince.id==plan.child and plan.childSince or {id=plan.child,at=now}
    -- An ambush child waits for its patrol to come round. Joel, 15 Dec: "As
    -- soon as combat ends you start a timer. If it hits 60 seconds and you
    -- aren't attacking the next thing, you fucked up." DMW 21:41-21:55: two
    -- ambushes waited until the plan froze. After ambush_child_ms the ambush
    -- counts as failed and the next attempt shoots the patrol where it stands.
    local cur=plan.current or {}
    local ambush=cur.ambush
    local limit=ambush and M.plan_tuning.ambush_child_ms or M.plan_tuning.pull_child_ms
    -- A never-stop intercept runs after the budget by design: its own bound.
    local intercept=cur.intercept
    if intercept then limit=M.plan_tuning.ladder_intercept_ms or 20000 end
    local at=plan.childSince.at
    local expired=ambush and not intercept and idle_left_ms(now)<=0
    -- DMW: a fresh survey found five clear points after 326 s idle. The
    -- watchdog canceled every closing check before its first observation.
    -- Share one sight interval across the whole survey to check a closing
    -- shot. Only a verified hit-point sight and a fired ambush can use the
    -- rest of the reserve. Preserve any earlier deadline and the idle clock.
    if expired and ambush.qualifiedBy=="firing_points" and number(cur.closingSince) and idle_left_ms(cur.closingSince)<=0 then
        local child=state.current or state.next
        local a=child and child.id==plan.child and child.ambush
        if cur.sighted and cur.sighted[cur.index] and a and a.closing and M.tuning.ambush_sight~=false and
           (a.sight and a.sight.verified or not a.sight and not a.fired) then
            local reserve=M.plan_tuning.idle_reserve_ms or 15000
            local left=idle_left_ms(cur.closingSince)+reserve
            local window=left>0 and left or reserve
            if not a.fired then window=math.min(window,M.tuning.ambush_sight_ms or 1500) end
            expired=now<cur.closingSince or now-cur.closingSince>=window
        end
    end
    if not plan.childTimedOut and (now-at>=limit or expired) then
        plan.childTimedOut=true
        plan_note(plan,{event="pull_child_watchdog",child=plan.child})
        M.on_event({kind="command",value={task="cancel_task",id=plan.child}})
    end
end
-- A successful last position write does not prove the character stopped.
-- When a STOP is refused, the native projection deliberately withdraws
-- movementKnown until a new input settles it. Time a lack of progress on
-- this body instead of requiring that missing proof to issue the input.
M.tuning.motion_stop_after_ms=5000
M.tuning.motion_stop_retry_ms=5000
M.tuning.motion_stop_max=3
local function stale_motion_stop(obs,frame,sequence,can_act)
    local nav=obs.navigation or {};local self=(obs.players or {})[obs.selfGuid]
    local now=frame.clock and frame.clock.monotonicMs
    if nav.motionUnconfirmed~=true or not number(now) or not alive(self) or
       not guid(obs.selfGuid) or not guid(obs.visitId) or obs.sessionId~=frame.session_id then
        state.motionWatch=nil;return
    end
    local w=state.motionWatch
    if type(w)~="table" or not number(w.since) or not number(w.count) or
       w.lastAt~=nil and not number(w.lastAt) or w.point and (type(w.point)~="table" or not number(w.point.x) or not number(w.point.y) or not number(w.point.z)) or
       w.session~=obs.sessionId or w.guid~=obs.selfGuid or w.visit~=obs.visitId or
       w.map~=obs.mapId or now<w.since then
        w={session=obs.sessionId,guid=obs.selfGuid,visit=obs.visitId,map=obs.mapId,since=now,count=0}
        state.motionWatch=w
    end
    -- Never compete with the walk's own cancellation STOP, a live host
    -- operation, a vehicle or a server-controlled spline. A retained unknown
    -- in history is not an active write.
    local task=state.current
    local p=position(self,obs.mapId)
    local hidden=self.movementKnown~=true
    local surface=nav.movingSurface or {}
    local recovery=obs.recovery or {}
    local held=(obs.interaction or {}).owner=="recovery"
    local cancel=task and task.kind=="go_to" and (task.finishing=="canceled" or task.finishing=="superseded")
       and task.uncertain and task.uncertain.capability=="travel_to" and not held
    if not (host_ledger_idle(frame) or frame.motionLedgerIdle) or self.moving==true or
       cancel and not (task.travelCleanup or {}).entered or
       self.guid~=obs.selfGuid or self.positionInferred==true or
       (nav.movementOwner or {}).active==true or guid(surface.selfTransportGuid) or guid(surface.selfWrittenTransportGuid) or
       hidden and (not p or self.positionEstimated~=true or
          held and not (recovery.reason=="waiting_for_owned_stop" and recovery.motionPending==true)) then
        w.since,w.point,w.observed=now,nil,nil
        return
    end
    if not w.observed or w.hidden~=hidden or p and not near(w.point,p,.05) or not p and w.point then
        w.since,w.point,w.observed,w.hidden=now,p,sequence,hidden
        return
    end
    -- Back off after the first burst. Exhausting an attempt counter must
    -- never turn a refused STOP into a permanent idle state.
    local retry=M.tuning.motion_stop_retry_ms
    if w.count>=M.tuning.motion_stop_max then retry=math.max(retry,20000) end
    if not can_act or now-w.since<M.tuning.motion_stop_after_ms or
       not newer_revision(sequence,w.observed) or w.lastAt and now-w.lastAt<retry then return end
    return {motionStop=true,now=now,status={phase="stopping_stale_unconfirmed_motion",attempt=w.count+1,
        stalledMs=now-w.since,movementKnown=not hidden},
        action={capability="stop_movement",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
            observationSequence=sequence,targetGuid=obs.selfGuid,rangeYards=0}}
end
-- The session yields every decision while native death-recovery custody is
-- held. A living body whose recovery only waits for a stop it cannot write
-- (revived and moved mid corpse run) would stay wedged, so the session asks
-- for this one press even then.
function M.stale_motion_stop(obs,frame,sequence)
    return stale_motion_stop(obs,frame,sequence,true)
end
-- The tank's place is between the enemy and the party. A plan walk that is
-- not itself a pull (the walk home, regaining floor, a scripted wait walk)
-- yields the moment anyone in the party fights: cancel it so the encounter
-- policy can put the tank on the attackers. DMW run 4, 15 Dec 15:58: Joel
-- kept walking home to the entrance anchor while a second pack killed the
-- four others 40 yd behind him.
local defend_yields={go_to=true,regain_floor=true,script_walk=true,rez_check=true}
local function plan_child_defend(plan,obs)
    if not plan or not plan.child or plan.childDefended==plan.child then return end
    -- A body pull's walk out ends as soon as the pull is engaged: it returns home with it.
    if not (defend_yields[plan.childKind] or plan.childKind=="boss_walk" and plan.returnHome) then return end
    if not party_fighting(obs) then return end
    plan.childDefended=plan.child
    plan_note(plan,{event="walk_yields_to_defense",child=plan.child,kind=plan.childKind})
    M.on_event({kind="command",value={task="cancel_task",id=plan.child}})
end
-- Every body, every decision out of combat (Joel, 15 Dec: "every person
-- should be thinking that"): standing inside an observed patrol's path with
-- the patrol within its aggro range plus patrol_evade_yards, move now: a
-- follower regroups on the party leader (the tank takes the hits; at the
-- cubby the plan ambushes the patrol), a leader without a plan steps to the
-- nearest point outside every observed patrol path that is not closer to
-- the patrol. A leader running a plan is left to the plan's ambush. patrol_evade_yards=false turns it off.
-- Review 853: an escape point must also stay out of every unengaged hostile's
-- aggro reach (the session guard's check), not only out of patrol paths.
local function standing_reach(obs,c,level)
    for g,npc in pairs(obs.targets or {}) do
        if alive(npc) and npc.factionTemplateHostileToSelf==true and npc.engaged~=true and npc.player~=true then
            local q=position(npc,obs.mapId)
            if q and dist3(q,c)<plan_aggro(npc,level) then return g end
        end
    end
end
local function patrol_evade(obs,frame,in_combat,can_act)
    local T=M.plan_tuning
    -- A restored clear still owns its goal between pose checks. An idle
    -- evade go_to would supersede it and discard an uncertain witness.
    if not number(T.patrol_evade_yards) or in_combat or not can_act or
       state.current or state.next or state.plan or state.clearResume then return end
    local now=frame and frame.clock and frame.clock.monotonicMs
    if number(now) and number(state.evadeAt) and now-state.evadeAt<(T.patrol_evade_retry_ms or 4000) then return end
    local self=(obs.players or {})[obs.selfGuid]
    local p=alive(self) and position(self,obs.mapId)
    if not p then return end
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local g,row=patrol_hit(obs,p,level)
    if not g then return end
    local npc=(obs.targets or {})[g]
    local q=alive(npc) and npc.engaged~=true and position(npc,obs.mapId)
    if not q then return end
    local l=number(row.level) and row.level or level
    local r=math.min(45,math.max(5,T.aggro_base+(l-level)))+T.aggro_margin+T.patrol_evade_yards
    if (q.x-p.x)^2+(q.y-p.y)^2>r*r then return end
    local best
    local group=(obs.party or {}).group or {}
    local lead=group.inGroup==true and group.leaderGuid~=obs.selfGuid and (obs.players or {})[group.leaderGuid]
    local lp=alive(lead) and position(lead,obs.mapId)
    if lp then
        -- With the tank already: he takes the hits there.
        if flat(p,lp)<=(T.patrol_evade_regroup_yards or 8) then return end
        best=lp
    end
    if not best then
        local far=flat(p,q)
        for _,rad in ipairs({12,20,28}) do
            for i=0,7 do
                local a=i*0.7853981633974483
                local c={x=p.x+rad*math.cos(a),y=p.y+rad*math.sin(a),z=p.z}
                if not best and not patrol_hit(obs,c,level) and not standing_reach(obs,c,level) and flat(c,q)>=far then best=c end
            end
        end
    end
    if not best then return end
    state.evadeSerial=(state.evadeSerial or 0)+1;state.evadeAt=now
    local id="evade-"..tostring(obs.selfGuid).."-"..state.evadeSerial
    M.on_event({kind="command",value={task="go_to",id=id,mapId=obs.mapId,x=best.x,y=best.y,z=best.z,arrivalDistance=3}})
    state.evaded={id=id,patrolGuid=g,to={x=best.x,y=best.y,z=best.z}}
end
-- Grommash's review of 868: a 100 yd advance runs ~14 s. Each observation
-- re-checks the route still ahead of the body against observed creatures'
-- aggro and patrol zones; a newly blocked point cancels the walk where it is.
-- Admit only one verified leg of a current party invitation. This order
-- names the leader's witnessed anchor, never the member's actual location.
function M.regroup_anchor(o,seq,goal)
    local p=(state.observed or {}).anchor
    if not p or p.sequence~=seq or state.current or state.next or party_fighting(o) then return end
    local plan=state.plan
    if not plan then
        if not goal and p.positionSource=="received" then return p end
        return
    end
    -- A surviving leader can be gathering at the frontier while the
    -- released healer walks back through the instance entrance. Keep the
    -- current clear and its witnessed anchor. No coordinates from a peer.
    if not goal or not goal.child or plan.kind~="clear_area" or plan.runId~=goal.id or
       (plan.goalId or plan.id)~=goal.child.id or plan.runGroup~=goal.instance.groupGuid or
       plan.id~=goal.instance.currentId or plan.stage~="gather" or plan.phase~="waiting_for_party_ready" or
       plan.child or plan.sub or plan.ownerEnded or plan.abortReason or plan.endReason or
       plan.pendingSignal or plan.signal and (not plan.signal.settled or plan.signal.uncertain) or
       plan.sessionId~=o.sessionId or plan.selfGuid~=o.selfGuid or plan.visitId~=o.visitId or plan.mapId~=o.mapId or
       not near(p,plan.anchor,2) or M.rejected_origin(plan,p) then return end
    local self=o.players[o.selfGuid]
    if p.positionSource~="received" and not guid(self.writtenPositionRevision) then return end
    local who,why=plan_unready(plan,o)
    if why~="unobserved" or not plan.unready or plan.unready.guid~=who or plan.unready.reason~=why then return end
    for _,m in ipairs(o.party.group.members or {}) do
        if m.guid~=who then
            local peer=o.players[m.guid]
            if not alive(peer) or peer.positionInferred or
               not near(position(peer,o.mapId),plan.anchor,M.plan_tuning.gather_yards) then return end
        end
    end
    return p,who,plan.id
end
function M.regroup_step(t,o,now)
    local h=t.regroupLeg
    local g=(o.party or {}).group or {}
    local nav=o.navigation or {}
    local r=o.recovery or {}
    local lease=o.interaction or {}
    local foreign=lease.active or (lease.owner or "")~="" or (lease.token or "")~=""
    local own=lease.owner=="exploration" and t.token and t.token==lease.token
    -- Status can precede the acquisition reply. Never act on an old
    -- token after another interaction has taken the movement lease.
    local acquiring=t.operation and t.operation.capability=="acquire_idle_interaction" and lease.owner=="exploration"
    if not own and not acquiring and (foreign or not h.sent and t.route) then return end
    local me=(o.players or {})[o.selfGuid]
    if o.sessionId~=t.sessionId or o.selfGuid~=t.selfGuid or o.visitId~=t.visitId or o.mapId~=t.mapId or
       not g.known or not g.inGroup or g.groupGuid~=h.group or g.leaderGuid~=h.leader or
       o.hostRequested~=true or o.hostOwned~=true or nav.independent~=false or nav.ownerGuid~=h.leader or
       nav.followRevision~=h.followRevision or nav.motionUnconfirmed or (nav.movementOwner or {}).active or
       not r.enabled or r.active or r.deathEpoch~=h.epoch or r.motionPending or r.resurrectionOffer or
       r.ghostObserved and not r.aliveObserved or
       not number(now) or now<h.observedAt or not h.sent and now>h.expires or
       not alive(me) or not position(me,o.mapId) or me.positionInferred or not me.movementKnown or
       not me.combatKnown or party_fighting(o) or
       (o.players[h.leader] or {}).present or (nav.followOwner or {}).present then return end
    local seen={}
    for _,m in ipairs(g.members or {}) do
        if seen[m.guid] or not m.online or not h.members[m.guid] then return end
        seen[m.guid]=true
        local p=o.players[m.guid]
        if p and p.present then
            local class=encounter_classes and encounter_classes.for_player(p)
            if not alive(p) or not p.mapKnown or p.mapId~=o.mapId or p.guid~=m.guid or not p.healthKnown or
               not number(p.health) or p.health<=0 or not p.combatKnown or p.inCombat or not class or
               m.guid==h.patient and not class.can_resurrect or
               h.classes[m.guid] and h.classes[m.guid]~=class.id then return end
            h.classes[m.guid]=class.id
        end
    end
    for id in pairs(h.members) do if not seen[id] then return end end
    return true
end
function M.regroup_path(t,o)
    local r=t.route
    if not r or r.guidanceStatus~="complete_corridor" or r.unwalkedEdge or
       dist3(r.start,t.routeGoal)<=dist3(r.endpoint,t.routeGoal)+1 then return end
    local me=o.players[o.selfGuid]
    local level=me.levelKnown and number(me.level) and me.level or 1
    local pts=r.plannedPoints
    if not pts or #pts<2 or #pts>256 then return end
    local nearby=advance_nearby(o,level,pts)
    local legs=patrol_legs(o,level)
    -- Travel runs asynchronously. Limit exposure to a short checked prefix
    -- even if the party disappears just after dispatch. Still reject a
    -- known obstruction anywhere on the planned corridor.
    local walked=dist3(pts[1],r.start)
    local stop
    for i=2,#pts do
        walked=walked+dist3(pts[i],pts[i-1])
        if walked<=32 and dist3(pts[i],t.routeGoal)+1<dist3(r.start,t.routeGoal) then stop=i end
        local p=pts[i]
        if not advance_clear(o,level,p,nil,nil,nearby) or patrol_hit(o,p,level,nearby) or
           patrol_leg_hit(legs,p) then return end
    end
    if not stop then return end
    t.regroupLeg.stopIndex=stop
    return true
end
local function plan_advance_watch(plan,obs)
    if not plan or plan.childKind~="advance" or not plan.child or plan.advanceBlocked or type(plan.advanceRoute)~="table" then return end
    local ramp=plan.rampWalk
    if ramp and (ramp.child~=plan.child or not M.ramp_valid(plan,obs,ramp) or not ramp.sentTravel and
       (not number(state.clockMs) or state.clockMs<ramp.at or state.clockMs-ramp.at>8000)) then
        ramp.lost=true;plan.advanceBlocked={stop="ramp_interrupted"}
        M.on_event({kind="command",value={task="cancel_task",id=plan.child}})
        return
    end
    if not (state.current and state.current.id==plan.child) then return end
    local self=(obs.players or {})[obs.selfGuid]
    local p=position(self,obs.mapId)
    if not p then return end
    local level=self.levelKnown==true and number(self.level) and self.level or 1
    local route=plan.advanceRoute
    local nearby=advance_nearby(obs,level,route)
    if ramp then for g in pairs(ramp.hazards) do nearby[obs.targets[g]]=nil end end
    local at,best=1,nil
    for i,q in ipairs(route) do
        local d=dist3(q,p)
        if not best or d<best then at,best=i,d end
    end
    local leaving={}
    for i=2,at do advance_clear(obs,level,route[i],route[1],leaving,nearby) end
    for i=at+1,#route do
        local q=route[i]
        local clear,g=advance_clear(obs,level,q,route[1],leaving,nearby)
        local stop=not clear and "aggro_range" or nil
        if clear then
            -- A patrol this advance is walking past unseen (870) stays passed
            -- while it is not observed; otherwise this check cancels the walk.
            local skip
            for pg in pairs(plan.patrolPassed or {}) do
                if not (obs.targets or {})[pg] then skip=skip or {};skip[pg]=true end
            end
            patrol_skip=skip
            local pg=patrol_hit(obs,q,level,nearby)
            patrol_skip=nil
            if pg then stop,g="patrol_path",pg end
        end
        if stop then
            plan.advanceBlocked={stop=stop,blocker=g,index=i}
            plan_note(plan,{event="advance_blocked_mid_walk",stop=stop,blocker=g,at={x=p.x,y=p.y,z=p.z}})
            M.on_event({kind="command",value={task="cancel_task",id=plan.child}})
            return
        end
    end
end
-- DMW 16 Dec 17:21: Immol'thar's portal (spell 22950) put Arlen on a ledge
-- off the walkable mesh. Her follow then reported "first contact does not
-- connect" for 17 min while the plan waited for her: a stop state. A member
-- whose follow to its leader keeps failing climbs its own ladder (find the
-- floor, a walkable step at 10 then 30 yd, one relog), then cycles the
-- steps and publishes state.routeFault for a GM recovery host to act on.
M.unrouted_tuning={start_ms=20000,rung_ms=15000,near_yards=40,progress_yards=5,clear_ms=10000}
local unrouted_phases={last_seen_follow_replan_wait=true,last_seen_follow_route_unavailable=true,follow_navigation_replan_wait=true}
local function member_unrouted(obs,frame,in_combat)
    local T=M.unrouted_tuning
    local now=frame and frame.clock and frame.clock.monotonicMs
    local nav=obs.navigation or {}
    local g=(obs.party or {}).group or {}
    local me=(obs.players or {})[obs.selfGuid]
    local leader=g.leaderGuid and (obs.players or {})[g.leaderGuid]
    local mine=alive(me) and position(me,obs.mapId)
    local lp=alive(leader) and position(leader,obs.mapId)
    local failing=number(now) and mine and g.leaderGuid and g.leaderGuid~=obs.selfGuid and nav.ownerGuid==g.leaderGuid and
        unrouted_phases[nav.phase]==true and not in_combat and not party_fighting(obs) and
        not (lp and math.sqrt((lp.x-mine.x)^2+(lp.y-mine.y)^2)<=T.near_yards)
    -- One episode per body and map, kept across a relog (a new visit and a
    -- restarted clock). It ends on real progress (moved progress_yards from
    -- where it started) or after clear_ms of a working follow, not on the
    -- brief good ticks after an entry (Grommash, review of 954).
    local U=state.unrouted
    if type(U)=="table" and (U.selfGuid~=obs.selfGuid or U.mapId~=obs.mapId) then U=nil;state.unrouted=nil end
    if type(U)=="table" and number(now) and (not number(U.at) or now<U.at) then
        -- Restored session: the clock restarted; keep the elapsed time.
        local was=number(U.at) and number(U.since) and U.at-U.since or 0
        U.since=now-was;U.lastAt=nil
    end
    if type(U)=="table" then U.at=now end
    -- Progress is getting closer to the leader, not moving: the ladder's own
    -- steps along a ledge must not end the episode (Grommash, re-review of
    -- 954). With the leader unseen, nothing counts as progress.
    local lead=mine and lp and math.sqrt((lp.x-mine.x)^2+(lp.y-mine.y)^2)
    local moved=type(U)=="table" and lead and number(U.lead) and lead<U.lead-(T.progress_yards or 5)
    if not failing or moved then
        if type(U)=="table" then
            U.goodSince=U.goodSince or now
            if moved or not number(now) or now-U.goodSince>=(T.clear_ms or 10000) then
                if U.rung>0 then state.unroutedRecovered={rung=U.rung,at=now} end
                state.unrouted=nil;state.routeFault=nil
                -- Its own rung still running ends with it.
                local c=state.current
                if type(c)=="table" and c.kind=="regain_floor" and c.id==U.taskId then
                    M.on_event({kind="command",value={task="cancel_task",id=c.id}})
                end
            end
        end
        return
    end
    if type(U)~="table" then
        U={selfGuid=obs.selfGuid,mapId=obs.mapId,visitId=obs.visitId,since=now,at=now,rung=0,relogs=0,start={x=mine.x,y=mine.y},lead=lead};state.unrouted=U
    end
    U.goodSince=nil
    if now-U.since<T.start_ms or state.current or state.next or (number(U.lastAt) and now-U.lastAt<T.rung_ms) then return end
    U.rung=U.rung+1;U.lastAt=now
    state.poseSerial=(number(state.poseSerial) and state.poseSerial or 0)+1
    local cmd={task="regain_floor",id="unrouted.u"..state.poseSerial,unstick=true}
    local k=(U.rung-1)%3+1
    local why=U.rung==4 and U.relogs==0 and relog_blocked(state.observed or {},M.pose_ladder_tuning.relog_gap_ms) or nil
    if why then U.relogBlocked=why end
    if U.rung==4 and U.relogs==0 and not why then
        cmd.relog="unroutable_to_leader";U.relogs=1
    elseif k==2 then cmd.walkable={radius=10}
    elseif k==3 then cmd.walkable={radius=30} end
    if U.rung>=4 then
        state.routeFault={since=U.since,rung=U.rung,mapId=obs.mapId,visitId=obs.visitId,x=mine.x,y=mine.y,z=mine.z,
            phase=nav.phase,detail=nav.detail,leaderGuid=g.leaderGuid,relogs=U.relogs,relogBlocked=U.relogBlocked}
    end
    U.taskId=cmd.id
    M.on_event({kind="command",value=cmd})
end

-- Encounter observations keep arriving while a restored goal waits. Report
-- one fault per stalled wait. Time alone never proves a pose or a write.
local function resume_pose_wait(r,w,reason,frame,me)
    local now=frame.clock and frame.clock.monotonicMs
    if w.fault or not number(now) then return end
    w.since=w.since or now
    local elapsed=now-w.since
    if elapsed<M.pose_ladder_tuning.budget_ms then return end
    local o=state.observed or {}
    local q=w==r.uncertainPose and o.stuckPose or {}
    local fault=pose_fault(o,q,r.command,state.poseLadder or {rung=0},elapsed).last
    fault.positionKnown,fault.movementKnown=me.positionKnown==true,me.movementKnown==true
    fault.reason,fault.positionRevision,fault.actionId,fault.phase=reason,w.revision,w.actionId,w.phase
    w.fault=fault
end

local function resume_clear(obs,frame,sequence,in_combat,can_act)
    local r=state.clearResume
    local c=state.current or state.next
    if not r then
        if c and c.clearPose then finish(c,"canceled") end
        return
    end
    if state.plan or c and (c.id~=r.pose or c.kind~="regain_floor") then state.clearResume=nil;return end
    local g=(obs.party or {}).group or {}
    local o=state.observed
    local ready=not in_combat and obs.hostOwned==true and frame.session_id==r.session and
        obs.sessionId==r.session and obs.selfGuid==r.body and obs.mapId==r.map and guid(obs.visitId) and obs.visitId==r.visit and
        o and o.sequence==sequence and g.known==true and g.inGroup==true and g.leaderGuid==r.body and g.groupGuid==r.group and
        relog_party_safe(obs) and (obs.interaction or {}).active~=true
    local me=(obs.players or {})[r.body] or {}
    local u=r.uncertainPose
    if u then
        local fresh=position(me,r.map) and (newer_revision(me.positionRevision,u.revision) or
            me.positionEstimated==true and newer_revision(me.writtenPositionRevision,u.written))
        if not fresh or not ready then
            resume_pose_wait(r,u,"floor_outcome_unknown",frame,me)
            -- Other automatic steps need the same pose evidence, even for
            -- a retired receipt. Defense and owner commands remain free.
            if not fresh then return u.actionId end
            return
        end
        r.uncertainPose=nil
    end
    if c then
        -- Let the task settle its own receipt. A canceled or interrupted
        -- step cannot continue walking, nor replay an uncertain move.
        if c.clearPose and not ready then finish(c,"canceled") end
        -- Only this exact clear's pose child can use the ability expiry
        -- proof this tick. An owner task or another relog still waits.
        if ready and frame.onlyExpiredAbilities and (c.clearPose or c.floorStage=="witness") then return nil,c end
        return
    end
    if not ready or not can_act or not (host_ledger_idle(frame) or frame.onlyExpiredAbilities) then return end
    local q=o.stuckPose
    if not o.anchor and not (me.movementKnown==true and q and guid(q.positionRevision)) then
        -- Missing movement flags cannot establish that the body is at rest.
        -- Alternating gaps still belong to the same unavailable anchor.
        local why=me.positionKnown~=true and "position_unknown" or me.movementKnown~=true and "movement_unknown" or "anchor_not_witnessed"
        r.missingPose=r.missingPose or {}
        resume_pose_wait(r,r.missingPose,why,frame,me)
        return
    end
    r.missingPose=nil
    if not o.anchor then
        pose_escalate(r.command,r)
        if frame.onlyExpiredAbilities and state.next and state.next.clearPose then return nil,state.next end
        return
    end
    if o.anchor.sessionId~=r.session or o.anchor.visitId~=r.visit then return end
    -- Rebuild from the new witnessed anchor. No old child, route, signal,
    -- engagement, lease or receipt can become an action in this session.
    state.clearResume=nil
    local plan=plan_request(r.command)
    if not plan then return end
    plan.pulls,plan.advances,plan.explores=r.pulls,r.advances,r.explores
    plan.goalId,plan.resumedFrom,plan.runId=r.goalId,r.previous,r.runId
    plan.lastFrontier,plan.previousFrontier=r.lastFrontier,r.previousFrontier
    if r.runId then plan.runGroup=r.group end
    plan_note(plan,{event="clear_resumed",previous=r.previous,advances=r.advances})
    state.plan=plan
end

-- A whole-wing purpose owns a series of bounded searches. Only an
-- explicitly commissioned purpose can mint a new child. A stand-alone
-- clear_area retains exactly the limits the owner supplied.
function M.instance_order(v,o)
    local c=v.clearArea
    local group=(o.party or {}).group or {}
    if type(c)~="table" or not key_task_id(v.id) or #v.id>18 or not uint32(c.mapId) or c.mapId~=o.mapId or
       not uint32(c.maxAdvances) or c.maxAdvances>20 or not uint32(c.maxPulls) or not uint32(c.spellId) or
       not number(c.areaYards) or c.areaYards<=0 or c.areaYards>150 or state.plan or state.clearResume or state.current or state.next or
       group.known~=true or group.inGroup~=true or not guid(group.groupGuid) or group.leaderGuid~=o.selfGuid then return end
    for k in pairs(c) do
        if k~="mapId" and k~="spellId" and k~="maxAdvances" and k~="maxPulls" and k~="areaYards" then return end
    end
    return {mapId=c.mapId,groupGuid=group.groupGuid,spellId=c.spellId,areaYards=c.areaYards,
        maxAdvances=c.maxAdvances,maxPulls=c.maxPulls,children=0,pulls=0,advances=0,relogs=0,phase="commissioned"}
end
function M.instance_override(g,v)
    if v.task=="cancel_plan" or v.task=="cancel_task" then
        local p=state.plan
        local r=state.clearResume
        return v.id==nil or v.id==g.id or g.child and (v.id==g.child.id or p and (v.id==p.id or v.id==p.child or
            p.sub and (v.id==p.sub.id or v.id==p.sub.child)) or r and (v.id==r.command.id or v.id==r.pose))
    end
    if v.task=="resume_follow" then return true end
    if not M.supports(v.task) or v.task=="wait_for_pull" and v.cancel or not id(v.id) or state.retired[v.id] or
       state.current and state.current.id==v.id then return false end
    if v.task=="party_pull" or v.task=="boss_pull" or v.task=="clear_area" then
        -- A rejected plan_already_active is not a replacement.
        return not state.plan and not state.clearResume and plan_request(v)~=nil
    end
    return M.task_request(v)~=nil
end
function M.rebind_instance(g,o)
    local r=state.clearResume
    return r and r.runId==g.id and g.child and r.goalId==g.child.id and r.group==g.instance.groupGuid and
        r.body==g.selfGuid and r.map==g.instance.mapId and r.session==o.sessionId
end
function M.instance_step(g,obs,frame,sequence,in_combat,can_act)
    local run=g.instance
    if run.recovery then return end
    local now=(frame.clock or {}).monotonicMs
    if not number(now) or not can_act or frame.session_id~=g.sessionId or obs.sessionId~=g.sessionId or
       obs.visitId~=g.visitId or obs.mapId~=run.mapId or obs.selfGuid~=g.selfGuid or obs.hostOwned~=true or
       not state.observed or state.observed.sequence~=sequence then return end
    local function wait(reason) run.phase=reason end
    if state.clearResume then return wait("restoring_clear") end
    local p=state.plan
    if p then
        if p.runId~=g.id or not g.child or (p.goalId or p.id)~=g.child.id then
            g.phase="cancelled";return wait("owner_replaced")
        end
        run.currentId=p.id
        return wait("clearing")
    end
    if g.child then
        local last=state.lastPlan
        if not last or last.runId~=g.id or (last.goalId or last.id)~=g.child.id then
            g.phase="cancelled";return wait("child_replaced")
        end
        run.last={id=last.id,result=last.result,pulls=last.pulls,advances=last.advances,frontier=last.lastFrontier}
        run.pulls=run.pulls+last.pulls;run.advances=run.advances+last.advances
        g.child=nil;run.currentId=nil
        local returned=run.returnFrom and last.visitId==run.returnFrom and last.mapId==run.mapId and last.sessionId==g.sessionId
        if last.ownerEnded or last.result=="canceled" or last.result=="body_changed" or last.result=="visit_changed" and not returned or
           last.result=="not_party_leader" or last.result=="superseded_by_owner_task" then
            g.phase="cancelled";return wait(last.result)
        end
        -- Back off on empty plans, without restarting the shared idle clock
        -- or the recovery ladder. No elapsed time can prove a kill.
        if last.pulls==0 and last.advances==0 then
            run.empty=math.min(5,(run.empty or 0)+1)
            run.retryAt=now+run.empty*1000
        else run.empty=nil end
    end
    if run.retryAt and now<run.retryAt then return wait("waiting_for_fresh_search") end
    if state.current or state.next or in_combat or party_fighting(obs) then return wait("waiting_for_idle_party") end
    local group=(obs.party or {}).group or {}
    if group.known~=true or group.inGroup~=true or group.groupGuid~=run.groupGuid or group.leaderGuid~=g.selfGuid then return wait("waiting_for_leader") end
    if not (host_ledger_idle(frame) or frame.onlyExpiredAbilities) then return wait("waiting_for_receipt") end
    if (obs.recovery or {}).active or (obs.interaction or {}).active or (obs.interaction or {}).owner=="recovery" or
       (obs.navigation or {}).motionUnconfirmed or ((obs.navigation or {}).movementOwner or {}).active then return wait("waiting_for_body") end
    if not state.observed.anchor then return wait("waiting_for_anchor") end
    if run.regroup then
        run.regroupSince=run.regroupSince or now
        for _,m in ipairs(group.members or {}) do
            local q=(obs.players or {})[m.guid]
            if m.online~=true or not alive(q) or not position(q,run.mapId) then
                run.waitingFor=m.guid
                return wait(now-run.regroupSince>=60000 and "regroup_stalled" or "regrouping")
            end
        end
    end
    local id=g.id.."-"..(run.children+1)
    local c=plan_request({id=id,task="clear_area",spellId=run.spellId,areaYards=run.areaYards,
        maxPulls=run.maxPulls,maxAdvances=run.maxAdvances})
    if not c or state.retired[id] then g.phase="cancelled";return wait("child_not_admitted") end
    c.runId=g.id;c.runGroup=run.groupGuid;c.idleSince=state.idle and state.idle.since
    c.previousFrontier=run.last and run.last.frontier
    run.children=run.children+1;run.currentId=id;run.retryAt=nil
    run.regroup,run.returnFrom,run.waitingFor,run.regroupSince=nil,nil,nil,nil
    g.child={id=id,kind="task",dungeon=g.id,commandSequence=sequence}
    state.plan=c
    wait("clearing")
end
function M.step(obs,frame,sequence,targets,in_combat,can_act,pause_rally,goal)
    local uncertainPoseAction,resumedPose=resume_clear(obs,frame,sequence,in_combat,can_act)
    -- Evasion can record a retry before a movement stop returns early.
    local clock=frame and frame.clock and tonumber(frame.clock.monotonicMs)
    if clock then state.clockMs=clock end
    plan_idle_clock(obs,frame,in_combat)
    if goal then M.instance_step(goal,obs,frame,sequence,in_combat,can_act) end
    member_unrouted(obs,frame,in_combat)
    -- Seen-alive and seen-dead creatures for the boss step decay, every step.
    if guid(obs.visitId) and number(obs.mapId) and state.bossTries then boss_tries(obs) end
    plan_child_watchdog(plan_top(state.plan),frame,obs)
    plan_advance_watch(plan_top(state.plan),obs)
    local leg=state.current
    if leg and leg.regroupLeg and leg.regroupLeg.sent and leg.route and not leg.finishing then
        local prefix={}
        for i=1,leg.regroupLeg.stopIndex do prefix[i]=leg.route.plannedPoints[i] end
        plan_advance_watch({childKind="advance",child=leg.id,advanceRoute=prefix,history={}},obs)
    end
    plan_child_defend(plan_top(state.plan),obs)
    local body=plan_top(state.plan)
    if body and body.pullTeam and body.interrupted and body.childKind=="boss_walk" and
       body.child==body.id.."-w"..body.serial and body.childDefended~=body.child and
       (state.current and state.current.id==body.child or state.next and state.next.id==body.child) then
        body.childDefended=body.child
        boss_step_release(body,obs)
        M.on_event({kind="command",value={task="cancel_task",id=body.child}})
    end
    patrol_evade(obs,frame,in_combat,can_act)
    local recovery=stale_motion_stop(obs,frame,sequence,can_act)
    if recovery then
        recovery.active=state.current~=nil or state.next~=nil or state.plan~=nil
        if state.plan then recovery.status=with_plan(recovery.status,state.plan) end
        return recovery
    end
    local view=step(obs,frame,sequence,targets,in_combat,can_act,pause_rally,resumedPose)
    view.uncertainPoseAction=uncertainPoseAction
    local r=state.clearResume
    local wait=r and (r.uncertainPose or r.missingPose)
    if wait and wait.fault and not state.current and not state.next then
        view.status={kind=r.uncertainPose and "regain_floor" or "clear_area",id=r.uncertainPose and r.pose or r.command.id,
            phase=wait.fault.reason,poseFault=wait.fault}
    end
    local plan=state.plan
    local top=plan_top(plan)
    if plan and not state.current and not state.next then
        -- Bind the commission only for this decision, never to an imported
        -- or subsequent clear. The goal still owns all death witnesses.
        if goal and goal.phase=="playing" and goal.child and plan.kind=="clear_area" and
           plan.runId==goal.id and (plan.goalId or plan.id)==goal.child.id and
           goal.instance.currentId==plan.id and goal.instance.phase=="clearing" and
           goal.sessionId==obs.sessionId and goal.selfGuid==obs.selfGuid and goal.visitId==obs.visitId then
            plan.frontierEntries=(goal.completion or {}).creatureEntries
        end
        local planned=plan_step(plan,obs,frame,sequence,in_combat,can_act and not view.action)
        plan.frontierEntries=nil
        if planned then view=planned
        elseif not state.plan and state.lastPlan then view.status=with_plan(view.status,state.lastPlan) end
    elseif plan and top.ownerEnded and not (top.child and (state.current and state.current.id==top.child or state.next and state.next.id==top.child)) then
        -- The owner's task keeps the slot; the ended plan only sends its abort
        -- on a decision that task leaves free, then is gone.
        local planned=plan_step(plan,obs,frame,sequence,in_combat,can_act and not view.action)
        if planned and planned.action then view=planned
        elseif state.plan then view.status=with_plan(view.status,plan)
        elseif state.lastPlan then view.status=with_plan(view.status,state.lastPlan) end
    elseif plan then view.status=with_plan(view.status,plan) end
    view.active=state.current~=nil or state.next~=nil or state.plan~=nil
    if state.current and state.current.kind=="wait_here" then
        view.stationary,view.hold,view.task=true,true,state.current
    end
    if state.current and state.current.kind=="ranged_pull" then view.hold,view.task=true,state.current end
    if view.action and view.action.capability=="travel_to" and view.task and plan and
       plan.childKind=="advance" and plan.child==view.task.id and not in_combat and host_ledger_idle(frame) then
        local t=view.task
        local start=t.route and t.route.start
        local q=M.origin_pose(plan,obs,t)
        if q and start and start.estimated~=true and guid(start.revision) and near(q,start,.0001) and
           t.token and (obs.interaction or {}).token==t.token and obs.interaction.owner=="exploration" then
            q.client=start.revision
            q.request="advance:"..t.id..":"..sequence
            view.origin=q
        end
    end
    return view
end

function M.commit(view,chosen)
    if view and view.motionStop then
        local w=state.motionWatch
        if w and chosen and chosen==view.action then
            w.count,w.lastAt,w.observed=w.count+1,view.now,chosen.observationSequence
            local request="motion-stop:"..w.visit..":"..chosen.observationSequence..":"..w.count
            local task=state.current
            if task and task.kind=="go_to" and task.uncertain and task.uncertain.capability=="travel_to" and
               task.sessionId==chosen.sessionId and task.visitId==chosen.visitId and task.selfGuid==chosen.selfGuid then
                task.motionStop={request=request,sequence=chosen.observationSequence}
            end
            return request
        end
        return
    end
    local top=plan_top(state.plan)
    if view and view.planSignal and chosen and chosen==view.action and top and top.pendingSignal==view.planSignal then
        local plan,ps=top,view.planSignal
        if ps.releasePatient then
            state.releaseOrdered[ps.releasePatient]=plan.lastNow
            plan_note(plan,{event="release_ordered",patientGuid=ps.releasePatient})
        end
        plan.serial=plan.serial+1
        plan.signal={requestId="plan:"..plan.id..":"..plan.serial,capability=ps.capability,body=ps.fields.body,
            icon=ps.fields.icon,targetGuid=ps.fields.targetGuid,announce=ps.announce,pullId=ps.pullId,
            columns=ps.fields.points and #ps.fields.points or nil,pairs=ps.fields.pairs and #ps.fields.pairs or nil}
        plan.pendingSignal=nil
        return plan.signal.requestId
    end
    if view and view.task and view.task.kind=="ranged_pull" and view.sightQuery and chosen and chosen==view.action then
        local task=view.task;task.sightSerial=(task.sightSerial or 0)+1
        local op=view.sightQuery;op.id="sight:"..task.id..":"..task.sightSerial
        task.sightRead=op
        return op.id
    end
    if view and view.task and view.task.kind=="ranged_pull" and view.routeQuery and chosen and chosen==view.action then
        local task=view.task;task.routeSerial=(task.routeSerial or 0)+1
        local op=view.routeQuery;op.id="route:"..task.id..":"..task.routeSerial
        clear_ranged_route(task);task.routeRequired=true;task.routeRead=op
        return op.id
    end
    if view and view.task and view.task.kind=="ranged_pull" and chosen and chosen==view.action and chosen.capability=="move_body" then
        local task=view.task;task.returnSerial=(task.returnSerial or 0)+1
        local request="return:"..task.id..":"..task.returnSerial
        task.returnPending={id=request,sequence=task.observationSequence,positionRevision=view.positionRevision,clientRevision=view.clientRevision,from=view.from}
        return request
    end
    if view and view.task and view.task.kind=="regain_floor" and view.floorOp and chosen and chosen==view.action then
        local task=view.task;task.floorSerial=(task.floorSerial or 0)+1
        local op=view.floorOp;op.id="floor:"..task.id..":"..task.floorSerial
        task.floorPending=op
        if task.originGuard and state.plan then
            task.originIssued=true
            state.plan.originAwait={id=task.id,from=task.originGuard,toward=task.floorTarget,
                request=op.id,sequence=op.sequence,limit=task.originGuard.limit}
            state.offMesh.originUsed=true
        end
        return op.id
    end
    if view and view.task and view.task.kind=="heal_reach" and view.healOp and chosen and chosen==view.action then
        local task=view.task;task.healSerial=(task.healSerial or 0)+1
        local op=view.healOp;op.id="heal:"..task.id..":"..task.healSerial
        task.healPending=op
        return op.id
    end
    if view and view.task and view.task.kind=="use_owned_key" and chosen and chosen==view.action then
        local task=view.task;task.keySerial=(task.keySerial or 0)+1
        local request="key_"..task.id.."_"..task.keySerial
        task.keyPending={id=request,capability=chosen.capability}
        return request
    end
    if view and view.stationary and chosen and chosen==view.action and chosen.capability=="stop_movement" then
        view.task.stopIssued=true
    end
    if view and view.stage and view.task and view.task.kind=="party_summon" and summoning then
        return summoning.commit(view,chosen)
    end
    if view and view.task and (view.task.kind=="rally_to" or view.task.kind=="pull_back" or view.task.kind=="party_summon") and chosen==view.action and chosen then
        if chosen.capability=="approach_target" then
            view.task.approached=true;view.task.approachGuid=chosen.targetGuid;view.task.stopIssued=nil
            if view.task.kind=="party_summon" then view.task.approachRange=chosen.rangeYards end
            if view.task.kind=="pull_back" and view.aimFrom and view.aimTo and chosen.targetGuid==view.task.targetGuid then
                view.task.aimRequest="pull-aim:"..view.task.id..":"..view.task.observationSequence
                view.task.aimReceipt,view.task.aimFrom,view.task.aimTo=nil,view.aimFrom,view.aimTo
                view.task.childAim=view.task.childQueued
                return view.task.aimRequest
            end
        elseif chosen.capability=="stop_movement" then view.task.stopIssued=true end
    end
    if view and view.task and destination_task(view.task.kind) and instance_entry then
        -- Defense may win the scheduler while this task retains travel
        -- uncertainty. Its separate press is not the destination's operation.
        if chosen and chosen==view.action and view.task.regroupLeg and chosen.capability=="travel_to" then
            if encounter_movement and encounter_movement.retire_regroup_sighting then
                encounter_movement.retire_regroup_sighting(view.task)
            end
            view.task.regroupLeg.sent=true
            view.task.arrivalDistance=chosen.arrivalDistance
            view.task.routeGoal={x=chosen.x,y=chosen.y,z=chosen.z}
        end
        if chosen==view.action then
            local ramp=state.plan and state.plan.rampWalk
            if ramp and ramp.child==view.task.id and chosen and chosen.capability=="travel_to" then ramp.sentTravel=true end
            local request=instance_entry.commit(view.task,chosen)
            if chosen and chosen.capability=="travel_to" and view.origin then
                view.task.operation.origin=view.origin
                return view.origin.request
            end
            return request
        end
        return
    end
    if view and view.task and chosen and chosen.capability=="movement_owner" and chosen.owner=="task:"..view.task.id then
        view.task.operation={mode=chosen.mode,owner=chosen.owner,leaseMs=chosen.leaseMs,
            observationSequence=view.task.observationSequence,handoff=view.releaseForCast==true}
        if view.task.parentId then
            local requestId=view.task.id..":"..chosen.mode..":"..view.task.observationSequence
            view.task.operation.requestId=requestId
            return requestId
        end
    end
end

-- An enemy is engaged when the realm shows it attacking someone (engagement or the
-- target's own attack observation). Target rows carry no separate engaged field.
local function engaged_npc(obs,g,npc)
    if not npc or npc.protected==true then return false end
    if npc.engaged==true or (obs.engagement or {})[g] then return true end
    local a=npc.attackObservation
    return type(a)=="table" and a.victimKnown==true and guid(a.victimGuid) or false
end
M.engaged_npc=engaged_npc
M.ladder_rung=ladder_rung
-- Healing and actual attacks on a player at the anchor remain ordinary
-- encounter decisions. A distant pull is allowed to come to the held area.
function M.allow(view,obs,proposed,ordered_control)
    if not proposed or not view or not view.hold then return true end
    local cap=proposed.capability
    if view.task and view.task.kind=="ranged_pull" then
        if proposed==view.action or proposed==view.pullSpellAction then return true end
        if cap=="movement_owner" then return proposed.mode=="release" end
        if cap=="approach_target" then
            local patient=(obs.players or {})[proposed.targetGuid]
            if patient and (patient.aliveKnown==true and patient.alive==false or
               patient.healthKnown==true and number(patient.health) and number(patient.maxHealth) and patient.health<patient.maxHealth) then return true end
            for _,row in ipairs((obs.healing or {}).patients or {}) do
                if row.guid==proposed.targetGuid and number(row.health) and number(row.maxHealth) and row.health<row.maxHealth then return true end
            end
        end
        if cap=="approach_target" or cap=="move_body" or cap=="movement_points_step" or cap=="travel_to" or cap=="cast_spell" then return false end
        if cap=="offense" or cap=="melee_start" then
            local npc=(obs.targets or {})[proposed.targetGuid]
            -- Taunt (355) carries its own range check; it peels an engaged enemy off an ally mid-return.
            if cap=="offense" and tonumber(proposed.spellId)==355 then
                return engaged_npc(obs,proposed.targetGuid,npc)
            end
            return engaged_npc(obs,proposed.targetGuid,npc) and
                near(position(npc,obs.mapId),position((obs.players or {})[obs.selfGuid],obs.mapId),5) or false
        end
        return true
    end
    if view.stationary then
        if proposed==view.action then return true end
        if cap=="movement_owner" then return proposed.mode=="release" end
        return cap~="approach_target" and cap~="move_body" and cap~="movement_points_step" and cap~="travel_to"
    end
    if view.task and view.task.kind=="party_summon" then return view.action==proposed end
    if view.task and (view.task.kind=="rally_to" or view.task.kind=="pull_back") and
       (view.action==proposed or view.task.kind=="rally_to" and view.task.pausedForEncounter and view.rangedWithdrawal==proposed) then return true end
    if view.task and view.task.kind=="pull_back" and proposed==view.pullSpellAction then return true end
    if view.task and view.task.kind=="pull_back" and
       (cap=="offense" or cap=="melee_start" or cap=="cast_spell" or cap=="polymorph" or cap=="sap") then return false end
    if view.task and destination_task(view.task.kind) then
        if view.action==proposed then return true end
        -- Entry owns voluntary travel only; current defense and healing retain
        -- their ordinary scheduler and native custody checks.
        if view.task.kind=="go_to" and (cap=="travel_to" or cap=="movement_points_step" or cap=="movement_owner" and proposed.mode~="release") then return false end
        return cap~="approach_target" and cap~="move_body" or false
    end
    if cap=="movement_owner" or cap=="heal" or cap=="cleanse" or cap=="cast_self" or cap=="resurrect" or cap=="interrupt" or
       cap=="melee_stop" or cap=="stop_movement" then return true end
    local task=view.task
    -- A wait-for-pull hold keeps voluntary movement at the anchor, but a
    -- control the owner or leader ordered by name is part of the pull plan:
    -- its approach and cast may leave the response area.
    if ordered_control==true and task and task.kind=="wait_for_pull" then return true end
    local anchor=task and (task.anchor or position((obs.players or {})[obs.selfGuid],obs.mapId))
    local patient=(obs.players or {})[proposed.targetGuid]
    if cap=="approach_target" and patient and (patient.alive==false or
       patient.healthKnown==true and number(patient.health) and number(patient.maxHealth) and patient.health<patient.maxHealth) then return true end
    if cap=="approach_target" then
        for _,row in ipairs((obs.support or {}).resurrections or {}) do
            if proposed.targetGuid==row.patientGuid or proposed.targetGuid==row.castTargetGuid then return true end
        end
        for _,row in ipairs((obs.healing or {}).patients or {}) do
            if proposed.targetGuid==row.guid and number(row.health) and number(row.maxHealth) and row.health<row.maxHealth then return true end
        end
    end
    local npc=(obs.targets or {})[proposed.targetGuid]
    local range=task and (task.responseYards or M.tuning.response_yards)
    if anchor and near(anchor,position(npc,obs.mapId),range) then return true end
    local attack=(obs.engagement or {})[proposed.targetGuid]
    local victim=attack and (obs.players or {})[attack.victimGuid]
    if cap=="move_body" and anchor then
        for _,incoming in pairs(obs.engagement or {}) do
            local patient=(obs.players or {})[incoming.victimGuid]
            if alive(patient) and near(anchor,position(patient,obs.mapId),range) then return true end
        end
    end
    return anchor and alive(victim) and near(anchor,position(victim,obs.mapId),range) or false
end

-- Explicit same-Lua handoff: the ranged module releases only its OWN hold;
-- this task still obtains its own normal finite lease, never a foreign token.
function M.pull_context(obs)
    local task=state.current
    if task and (task.kind=="pull_back" and (task.pullReady or task.finishing) or task.kind=="ranged_pull") and
       task.sessionId==obs.sessionId and task.selfGuid==obs.selfGuid and task.visitId==obs.visitId and task.mapId==obs.mapId then
        return {id=task.id,targetGuid=task.targetGuid,tankGuid=task.tankGuid}
    end
end
function M.pull_spell_proposal(view,proposed,spell)
    if view and view.task and view.task.kind=="ranged_pull" and proposed and spell and spell.id==view.task.childId then
        view.pullSpellAction=proposed
    end
    if view and view.task and view.task.kind=="pull_back" and proposed and spell and spell.id==view.task.childId then
        if proposed.capability~="cast_spell" or view.pullCastReady then view.pullSpellAction=proposed
        elseif view.aimRecheck then
            -- The child has checked its own finite lease and is ready to cast.
            -- Keep that lease and child while the same native actuator rechecks LOS.
            view.action=view.aimRecheck
            return view.action
        end
    end
end
function M.export_state() return {version=1,data=state} end
local function valid_route_checkpoint(task)
    local function point(p) return type(p)=="table" and number(p.x) and number(p.y) and number(p.z) end
    local serial=task.routeSerial
    if serial~=nil and (not number(serial) or serial<0 or serial%1~=0 or serial>9007199254740991) or
       task.routeRequired~=nil and type(task.routeRequired)~="boolean" or
       task.routeArrivalReady~=nil and type(task.routeArrivalReady)~="boolean" then return false end
    local read=task.routeRead
    if read~=nil and (type(read)~="table" or read.id~="route:"..task.id..":"..tostring(serial) or
       (read.capability~="instance_entry_status" and read.capability~="plan_route_leg") or
       not guid(read.sequence) or not guid(read.rawRevision) or not point(read.goal) or
       read.capability=="plan_route_leg" and (not guid(read.expectedPositionRevision) or not point(read.from)) or
       read.uncertain~=nil and type(read.uncertain)~="boolean" or read.superseded~=nil and type(read.superseded)~="boolean") then return false end
    local current=task.routeStatus
    if current~=nil and (type(current)~="table" or not point(current.position) or not guid(current.position.revision) or
       not guid(current.rawRevision) or not guid(current.sequence)) then return false end
    local route=task.route
    if route~=nil then
        if type(route)~="table" or type(route.leg)~="table" or not instance_entry or not instance_entry.route_leg or
           not guid(route.clientRevision) or not guid(route.rawRevision) or not guid(route.sequence) or
           not point(route.expected) or not point(route.goal) or not number(route.index) or route.index%1~=0 then return false end
        local leg=instance_entry.route_leg(task,{expectedPositionRevision=(route.leg.start or {}).revision},route.leg,true)
        local goal=task.outbound and task.firingPoint or task.returnAnchor
        if not leg or route.rawRevision~=leg.serverPositionRevision or route.index<1 or route.index>#leg.plannedPoints+1 or
           not near(route.goal,goal,0) or not (route.clientRevision==leg.start.revision or newer_revision(route.clientRevision,leg.start.revision)) then return false end
    end
    return true
end

-- Only a restored session gets a new monotonic origin. Carry the age of
-- each cross-plan retry at the last decision, without charging offline time.
-- A future stamp in an older, already restored checkpoint predates this
-- session. Its uptime is the minimum known age, even on a plain Lua reload.
local function restore_pull_cooldowns(s,restored)
    local last=s.clockMs
    if not number(last) then return end
    local function stamp(at)
        if not number(at) then return at end
        if at>last then at=0 end
        return restored and at-last or at
    end
    for _,book in pairs({s.bossIdleCut,s.interceptMiss}) do
        if type(book)=="table" then
            for g,at in pairs(book) do book[g]=stamp(at) end
        end
    end
    s.evadeAt=stamp(s.evadeAt)
    s.ladderRelogAt=stamp(s.ladderRelogAt)
    if type(s.offMesh)=="table" then s.offMesh.at=stamp(s.offMesh.at) end
    local ladder=s.ladder
    if type(ladder)=="table" then
        ladder.at,ladder.exhaustedAt=stamp(ladder.at),stamp(ladder.exhaustedAt)
    end
    if restored then s.clockMs=0 end
end

-- Detach only the old clear's own relog child. The restored VM cannot
-- receive its predecessor's action receipts. Keep just a one-shot candidate
-- until the host's start event arrives, never the old execution state.
local function detach_relogging_clear(from,session)
    state.clearResume=nil
    local p,c=state.plan,state.current
    if not p or p.kind~="clear_area" or not c or c.kind~="regain_floor" or c.floorStage~="relog" or
       c.relogReason~="never_stop_ladder" or p.child~=c.id or p.ladderChild~=c.id or p.childKind~="regain_floor" then return end
    state.retired[c.id]="body_changed"
    state.current,state.plan=nil,nil
    state.lastPlan={id=p.id,kind=p.kind,stage="ended",result="body_changed",pulls=p.pulls,advances=p.advances}
    if not id(from) or not id(session) or from==session or p.sessionId~=from or c.sessionId~=from or
       type(p.ladderSince)~="table" or p.ladderSince.id~=c.id or p.ladderSince.relog~=true or c.relogCounted~=true or
       not guid(p.selfGuid) or p.selfGuid~=c.selfGuid or p.visitId~=c.visitId or p.mapId~=c.mapId or not guid(c.relogGroup) or
       p.stage~="gather" or p.ownerEnded or p.abortReason or p.endReason or p.dryRun or p.sub or p.current or
       p.pendingSignal or p.signal and not p.signal.settled or state.next or c.floorUnknown or not uint32(c.floorSerial) or
       not number(p.pulls) or not number(p.maxPulls) or p.pulls>=p.maxPulls or not number(p.advances) or not number(p.maxAdvances) or p.advances>p.maxAdvances then return end
    local request="floor:"..c.id..":"..tostring(c.floorSerial)
    local op,receipt=c.floorPending,c.floorReceipt
    local payload=type(receipt)=="table" and receipt.payload
    if op then
        if type(op)~="table" or op.capability~="self_relog" or op.id~=request or c.finishing or receipt then return end
    elseif c.finishing~="relog_requested" or type(payload)~="table" or payload.policy_request_id~=request or payload.capability~="self_relog" or
           receipt.outcome~="settled_unverified" or payload.phase~="relog_requested" or payload.reason~=c.relogReason or
           not guid(receipt.action_id) or not id(payload.relogId) then return end
    restored_clear={from=from,session=session,body=p.selfGuid,map=p.mapId,group=c.relogGroup,child=c.id,
        runId=p.runId,lastFrontier=p.lastFrontier,previousFrontier=p.previousFrontier,
        actionId=receipt and receipt.action_id,relogId=payload and payload.relogId,previous=p.id,goalId=p.goalId or p.id,
        pulls=p.pulls,advances=p.advances,explores=p.explores,
        command={task="clear_area",spellId=p.spellId,areaYards=p.areaYards,maxPulls=p.maxPulls,maxAdvances=p.maxAdvances,
            markIcon=p.icon,responseYards=p.responseYards,settleMs=p.settleMs,bossUnseenMs=p.bossUnseenMs,excludeEntries=p.exclude}}
end

function M.import_state(checkpoint,restored,session)
    if type(checkpoint)~="table" or checkpoint.version~=1 or type(checkpoint.data)~="table" or
       type(checkpoint.data.retired)~="table" then return false end
    for _,task in pairs({checkpoint.data.current,checkpoint.data.next}) do
        local pull=type(task)=="table" and task.kind=="pull_back" and id(task.id) and guid(task.targetGuid) and guid(task.tankGuid) and
            uint32(task.spellId) and task.childId=="pull:"..task.id and number(task.deadline) and
            task.guideGuid==task.tankGuid and task.destinationGuid==task.tankGuid and
            (task.childQueued==nil or type(task.childQueued)=="boolean") and
            (task.maxOutwardYards==nil and task.pullAnchor==nil or
             number(task.maxOutwardYards) and task.maxOutwardYards>0 and
             (task.sessionId==nil and task.pullAnchor==nil or task.sessionId and type(task.pullAnchor)=="table" and
              number(task.pullAnchor.x) and number(task.pullAnchor.y) and number(task.pullAnchor.z))) and
            number(task.responseYards) and task.responseYards>0
        local rally=type(task)=="table" and task.kind=="rally_to" and guid(task.guideGuid) and
            (task.destinationGuid==nil or guid(task.destinationGuid)) and number(task.responseYards) and
            task.responseYards>0 and number(task.deadline)
        local ranged=type(task)=="table" and task.kind=="ranged_pull" and guid(task.targetGuid) and uint32(task.spellId) and
            task.childId=="ranged:"..task.id and ranged_anchor(task.returnAnchor) and task.targetGuid~=task.selfGuid and
            task.sessionId==task.returnAnchor.sessionId and task.selfGuid==task.returnAnchor.selfGuid and
            task.visitId==task.returnAnchor.visitId and task.mapId==task.returnAnchor.mapId and
            number(task.arrivalYards) and task.arrivalYards>=.5 and task.arrivalYards<=3 and
            valid_route_checkpoint(task) and
            (task.childQueued==nil or type(task.childQueued)=="boolean") and
            (task.outbound==nil or type(task.outbound)=="boolean") and
            (task.ambush==nil or ambush_valid(task.ambush,task.targetGuid)) and
            (task.firingPoint==nil or type(task.firingPoint)=="table" and number(task.firingPoint.x) and number(task.firingPoint.y) and
                number(task.firingPoint.z) and near(task.returnAnchor,task.firingPoint,task_lane(task)) and math.abs(task.returnAnchor.z-task.firingPoint.z)<=task_floor(task)) and
            (task.laneYards==nil or number(task.laneYards) and task.laneYards>=lane_yards() and task.laneYards<=max_lane_yards()) and
            (task.floorYards==nil or number(task.floorYards) and task.floorYards>=floor_yards() and task.floorYards<=max_floor_yards()) and
            (task.returnPending==nil or type(task.returnPending)=="table" and id(task.returnPending.id) and
                guid(task.returnPending.sequence) and guid(task.returnPending.positionRevision) and
                (task.returnPending.clientRevision==nil or guid(task.returnPending.clientRevision)) and
                type(task.returnPending.from)=="table" and number(task.returnPending.from.x) and number(task.returnPending.from.y) and number(task.returnPending.from.z))
        local key=type(task)=="table" and task.kind=="use_owned_key" and key_task_id(task.id) and guid(task.keyGuid) and guid(task.objectGuid) and uint32(task.keyEntry) and uint32(task.objectEntry) and uint32(task.spellId)
        local summon=summoning and summoning.validate(task)
        local floor=type(task)=="table" and task.kind=="regain_floor" and id(task.id) and
            (task.floorStage=="survey" or task.floorStage=="step" or task.floorStage=="observe" or
             task.floorStage=="witness" or task.floorStage=="walkable" and number(task.walkRadius) or task.floorStage=="relog" and type(task.relogReason)=="string") and number(task.floorSteps)
        local heal=type(task)=="table" and task.kind=="heal_reach" and id(task.id) and guid(task.patientGuid) and
            type(task.points)=="table" and type(task.patient)=="table" and (task.healStage=="floor" or task.healStage=="sight")
        if type(task)~="table" or not id(task.id) or (task.kind~="wait_here" and task.kind~="wait_for_pull" and not rally and not pull and not ranged and not summon and not key and not floor and not heal and (not instance_entry or not instance_entry.validate(task))) or
           task.pausedForEncounter~=nil and type(task.pausedForEncounter)~="boolean" or
           task.assist~=nil and (task.kind~="wait_here" or type(task.assist)~="boolean") or
           task.holdId~=nil and (task.kind~="go_to" or not id(task.holdId) or task.holdId==task.id) or
           task.parentId~=nil and (task.kind~="wait_here" or not id(task.parentId) or task.parentId==task.id or
               not guid(task.selfGuid) or not guid(task.visitId) or type(task.sessionId)~="string" or not number(task.mapId) or
               type(task.anchor)~="table" or not number(task.anchor.x) or not number(task.anchor.y) or not number(task.anchor.z) or
               not number(task.arrivalDistance) or task.arrivalDistance<.5 or task.arrivalDistance>3 or
               type(task.arrival)~="table" or task.arrival.id~=task.parentId or task.arrival.phase~="complete" or
               task.token~=nil and (task.granted~=true or not guid(task.holdRevision))) or
           task.kind=="wait_here" and (task.deadline~=nil and not task.parentId or task.followRevision~=nil and not revision(task.followRevision)) or
           task.token~=nil and (type(task.token)~="string" or #task.token==0) or
           task.deadline~=nil and (not number(task.deadline) or task.deadline<0) then return false end
    end
    local plan,depth=checkpoint.data.plan,0
    while plan~=nil do
        -- A boss step is a clear_area's child: one level, boss kinds only.
        local step=depth>0
        if depth>1 or type(plan)~="table" or not key_task_id(plan.id) or type(plan.anchor)~="table" or
           not number(plan.anchor.x) or not number(plan.anchor.y) or not number(plan.anchor.z) or
           step and (plan.kind~="boss_pull" and plan.kind~="boss_script" or not key_task_id(plan.parentId)) or
           plan.kind=="boss_script" and (not step or type(plan.script)~="string" or not uint32(plan.entry)) or
           plan.kind~="boss_pull" and plan.kind~="boss_script" and not uint32(plan.spellId) or
           plan.kind=="boss_pull" and not uint32(plan.entry) or
           plan.sub~=nil and plan.kind~="clear_area" then return false end
        plan,depth=plan.sub,depth+1
    end
    state=checkpoint.data
    -- Visit numbers restart with the world session. Retain the patrol
    -- book across policy reloads, never across a confirmed session change.
    if type(restored)=="string" and restored~="" and type(session)=="string" and session~="" and
       restored~=session then state.patrols=nil end
    restore_pull_cooldowns(state,restored)
    if restored then detach_relogging_clear(restored,session) end
    return true
end
return M
