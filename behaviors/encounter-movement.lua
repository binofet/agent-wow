local classes=assert(encounter_classes,"class policy closure required")
-- Spatial policy for a caller-selected action. This module never chooses a
-- combat target or interrupts autoswing. The encounter queue remains the one
-- authority; positioning advances alongside its active attack.
local M = {}
-- Ordinary companion role policy. Temporary waits use encounter tasks and
-- movement ownership, not the legacy Follow toggle. Every goal remains finite.
M.follow_owner_by_default = true
local formation_memory, formation_identity
local follow_goal
local follow_requested
local function portal_revision(value)
    if type(value)~="string" or #value==0 or #value>20 or byte_at(value,1)==48 or
       #value==20 and value>"18446744073709551615" then return false end
    for i=1,#value do
        local digit=byte_at(value,i)
        if digit<48 or digit>57 then return false end
    end
    return true
end
local function portal_uint32(value)
    return type(value)=="number" and value>=0 and value<=4294967295 and value%1==0
end
local function portal_binding_revision(value) return value=="0" or portal_revision(value) end

-- A companion's desired destination survives an expired legacy movement lease,
-- a missing sighting, and a new map. These are policy facts, never permission to
-- reuse an old movement packet or claim the target is currently visible.
local function owner_sighting(obs,owner,target)
    if type(owner)~="table" or owner.guid~=target or owner.present~=true or owner.positionInferred==true or
       owner.positionEstimated==true or not portal_revision(owner.positionRevision) then return end
    return {sessionId=obs.sessionId,visitId=obs.visitId,positionRevision=owner.positionRevision}
end
local function same_sighting(a,b)
    return a and b and a.sessionId==b.sessionId and a.visitId==b.visitId and a.positionRevision==b.positionRevision
end
local function owner_online(obs,nav,target)
    local sighting=owner_sighting(obs,nav.followOwner,target)
    local group=obs.party and obs.party.group
    if type(group)=="table" and group.known==true then
        for _,member in ipairs(group.members or {}) do
            if member.guid==target then return member.online==true,sighting end
        end
    end
    if sighting and not same_sighting(sighting,follow_goal and follow_goal.offlineSighting) then return true,sighting end
end
function M.follow_goal(obs)
    local nav=obs.navigation or {}
    if not portal_revision(obs.selfGuid) then return nil end
    if follow_goal and follow_goal.selfGuid~=obs.selfGuid then follow_goal=nil end
    if M.follow_owner_by_default~=true or nav.independent==true then
        if follow_goal then
            follow_goal.active=false
            follow_goal.phase=nav.independent==true and "independent" or "policy_disabled"
        end
        return follow_goal
    end
    local target=nav.ownerGuid
    if not portal_revision(target) then target=(nav.followOwner or {}).guid end
    if not portal_revision(target) or target==obs.selfGuid or type(obs.sessionId)~="string" or not portal_revision(obs.selfGuid) then return nil end
    if not follow_goal or follow_goal.targetGuid~=target then
        follow_goal={kind="follow",selfGuid=obs.selfGuid,targetGuid=target}
    end
    local goal=follow_goal
    local online,sighting=owner_online(obs,nav,target)
    goal.onlineKnown,goal.ownerOnline=online~=nil,online
    if online~=nil then
        goal.lastKnownOnline=online
        if online then goal.offlineSighting=nil
        else
            local last=goal.lastSeen
            goal.offlineSighting=sighting or last and
                {sessionId=last.sessionId,visitId=last.visitId,positionRevision=last.positionRevision}
        end
    end
    goal.active=goal.lastKnownOnline~=false
    local owner=nav.followOwner
    if type(owner)=="table" and owner.guid==target and owner.present==true and owner.positionKnown==true and
       owner.mapKnown==true and owner.positionInferred~=true and owner.positionEstimated~=true and online~=false and
       portal_revision(owner.positionRevision) then
        goal.lastSeen={mapId=owner.mapId or 0,x=owner.x or 0,y=owner.y or 0,z=owner.z or 0,
            positionRevision=owner.positionRevision,sessionId=obs.sessionId,visitId=obs.visitId}
    end
    if goal.lastKnownOnline==false then goal.phase="owner_offline"
    elseif type(owner)~="table" or owner.present~=true then goal.phase="reacquiring_owner"
    elseif owner.mapKnown~=true or owner.mapId~=obs.mapId then goal.phase="catching_up"
    else goal.phase="owner_visible" end
    goal.navigationPhase=nav.phase
    return goal
end
-- A freshly authorized leg supersedes only the absent leader's old
-- destination. The follow goal stays active for the next actual sighting.
function M.retire_regroup_sighting(task)
    local last=follow_goal and follow_goal.lastSeen
    if last and follow_goal.selfGuid==task.selfGuid and follow_goal.targetGuid==task.regroupLeg.leader and
       last.sessionId==task.sessionId and last.visitId==task.visitId and last.mapId==task.mapId then
        follow_goal.lastSeen=nil
    end
end
follow_requested=function(nav,obs)
    local goal=M.follow_goal(obs)
    if nav.independent==true then return false end
    if M.follow_owner_by_default~=true then return nav.following==true end
    return goal~=nil and goal.active==true
end

local function surface_follow_goal(obs,sequence,owner)
    local nav=obs.navigation or {}
    local surface=nav.movingSurface
    if type(surface)~="table" or surface.supported~=true then return nil,false end
    local passenger=surface.owner
    local info=type(passenger)=="table" and passenger.info
    local ownerShip=type(info)=="table" and type(info.transport)=="table" and info.transport.guid or "0"
    local selfKnown=surface.selfAttachmentKnown==true
    local selfShip=surface.selfTransportGuid or "0"
    if surface.selfWriteKnown==true then selfKnown=true;selfShip=surface.selfWrittenTransportGuid or "0" end
    if ownerShip=="0" and selfShip=="0" then return nil,false end
    local self=(obs.players or {})[obs.selfGuid]
    if not selfKnown or type(info)~="table" or not portal_revision(passenger.revision) or
       passenger.visitRevision~=obs.visitId or not owner or owner.guid~=nav.ownerGuid or
       owner.present~=true or owner.aliveKnown~=true or owner.alive~=true or owner.positionKnown~=true or
       owner.mapKnown~=true or owner.mapId~=obs.mapId or owner.movementKnown~=true or
       type(self)~="table" or self.present~=true or self.aliveKnown~=true or self.alive~=true or
       self.positionKnown~=true or self.mapKnown~=true or self.mapId~=obs.mapId or self.movementKnown~=true or
       not portal_revision(owner.positionRevision) or not portal_binding_revision(nav.followRevision) then return nil,true end
    local mode,ship
    if ownerShip~="0" and selfShip=="0" then mode,ship="board",ownerShip
    elseif ownerShip~="0" and ownerShip==selfShip then mode,ship="ride",ownerShip
    elseif ownerShip=="0" and selfShip~="0" then mode,ship="leave",selfShip end
    if not mode or not portal_revision(ship) then return nil,true end
    local hullKnown=false
    for _,hull in ipairs(surface.transports or {}) do
        if hull.guid==ship and hull.present==true and hull.mapKnown==true and hull.mapId==obs.mapId and
           hull.typeKnown==true and hull.gameObjectType==15 and type(hull.movingTransport)=="table" then
            hullKnown=true;break
        end
    end
    if not hullKnown then return nil,true end
    -- Walk between the dock and deck. A water or airborne departure can
    -- request a jump, which the native path still has to measure.
    local flags=info.flags or 0
    local ownerWater=math.floor(flags/0x200000)%2==1
    local ownerFalling=math.floor(flags/0x1000)%2==1
    return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
        ownerGuid=owner.guid,ownerPositionRevision=owner.positionRevision,followRevision=nav.followRevision,
        x=owner.x or 0,y=owner.y or 0,z=owner.z or 0,orientation=owner.orientation or 0,
        startDistance=3,stopDistance=2,ready=false,hold=false,
        surfaceMode=mode,transportGuid=ship,ownerPassengerRevision=passenger.revision,
        jump=mode=="leave" and (ownerWater or ownerFalling)},true
end
local function portal_age(value)
    if type(value)=="number" or type(value)=="string" then return tonumber(value) end
end
function M.portal_catchup(frame, obs, sequence)
    local nav=obs.navigation or {}
    local portal,self=nav.portal,(obs.players or {})[obs.selfGuid]
    local following=follow_requested(nav,obs)
    if not encounter_formation or not following or nav.groundNavigationConfigured~=true or
       type(portal)~="table" or type(portal.catchingUp)~="boolean" or portal.notified~=false or portal.ownerAbsent~=true or
       not portal_revision(portal.witnessRevision) or not portal_binding_revision(portal.followRevision) or
       not portal_revision(portal.ownerGuid) or not portal_binding_revision(portal.sourceVisitId) or
       not portal_uint32(portal.triggerId) or portal.triggerId==0 or
       not portal_uint32(portal.sourceMapId) or not portal_uint32(portal.destinationMapId) or
       portal.sourceVisitId~=obs.visitId or
       portal.followRevision~=nav.followRevision or portal.sourceMapId~=obs.mapId or
       obs.sessionId~=frame.session_id or not portal_revision(obs.selfGuid) or not portal_revision(sequence) or
       type(self)~="table" or self.present~=true or self.aliveKnown~=true or self.alive~=true or
       self.positionKnown~=true or self.mapKnown~=true or self.mapId~=obs.mapId then return end
    local start,ground=portal.start,portal.ground
    if type(start)~="table" or start.known~=true or start.mapKnown~=true or start.mapId~=obs.mapId or
       not portal_revision(start.revision) or type(ground)~="table" or type(frame.clock)~="table" then return end
    local input={mode="portal_catch_up",nowMs=frame.clock.monotonicMs,
        selfGuid=obs.selfGuid,classId=self.classKnown and self.classId or 0,
        self={x=start.x or 0,y=start.y or 0,z=start.z or 0,moving=self.moving==true},
        owner={x=ground.x or 0,y=ground.y or 0,z=ground.z or 0,o=start.orientation or 0,moving=false,
            playerFlags=(nav.followOwner or {}).playerFlags}}
    -- Older clients omit both knownness fields and retain their native timing
    -- gate. Once either fact is advertised, unknown timing blocks the proposal.
    if portal.sightingAgeKnown~=nil or portal.disappearanceAgeKnown~=nil then
        input.mode="portal_follow"
        input.portal={sightingAgeKnown=portal.sightingAgeKnown,sightingAgeMs=portal_age(portal.sightingAgeMs),
            disappearanceAgeKnown=portal.disappearanceAgeKnown,disappearanceAgeMs=portal_age(portal.disappearanceAgeMs),
            catchingUp=portal.catchingUp,ownerAbsent=portal.ownerAbsent,following=following,
            sourceVisitId=portal.sourceVisitId,currentVisitId=obs.visitId,
            followRevision=portal.followRevision,currentFollowRevision=nav.followRevision}
        local timing=encounter_formation.decide(input)
        if timing.ready~=true then return end
        input.mode="portal_catch_up"
        input.portal=nil
    end
    local planned=encounter_formation.decide(input)
    if type(planned.candidates)~="table" or #planned.candidates==0 then return end
    return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
        witnessRevision=portal.witnessRevision,followRevision=portal.followRevision,ownerGuid=portal.ownerGuid,
        start=start,candidates=planned.candidates}
end
function M.follow_formation(frame, obs, sequence)
    local nav = obs.navigation or {}
    local owner, self = nav.followOwner, (obs.players or {})[obs.selfGuid]
    local following = follow_requested(nav,obs)
    if not following then formation_memory, formation_identity = nil, nil end
    if following then
        local surface,active=surface_follow_goal(obs,sequence,owner)
        if active then return surface end
    end
    if following and nav.followFormationSupported==true and nav.groundNavigationConfigured==true and
       follow_goal and follow_goal.active and follow_goal.lastKnownOnline==true and (not owner or owner.present~=true) then
        local last=follow_goal.lastSeen
        if last and last.sessionId==obs.sessionId and last.visitId==obs.visitId and last.mapId==obs.mapId and
           (not owner or owner.mapKnown~=true or owner.mapId==last.mapId) and nav.motionUnconfirmed~=true and
           self and self.present and self.aliveKnown and self.alive and self.mapKnown and self.mapId==last.mapId and
           self.positionKnown and self.movementKnown then
            local dx,dy,dz=(self.x or 0)-last.x,(self.y or 0)-last.y,(self.z or 0)-last.z
            return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
                ownerGuid=follow_goal.targetGuid,ownerPositionRevision=last.positionRevision,followRevision=nav.followRevision,
                x=last.x,y=last.y,z=last.z,orientation=0,startDistance=1.5,stopDistance=1.5,ready=true,
                hold=dx*dx+dy*dy+dz*dz<=1.5*1.5,phase="following_last_seen_position"}
        end
    end
    if not encounter_formation or nav.followFormationSupported ~= true or not following or
       not owner or not self or owner.present ~= true or owner.aliveKnown ~= true or owner.alive ~= true or
       owner.positionKnown ~= true or owner.mapKnown ~= true or owner.mapId ~= obs.mapId or
       owner.movementKnown ~= true or self.aliveKnown ~= true or self.alive ~= true or
       self.positionKnown ~= true or self.movementKnown ~= true then return end
    local identity = obs.sessionId .. ":" .. obs.selfGuid .. ":" .. obs.visitId .. ":" .. tostring(nav.followRevision)
    if identity ~= formation_identity then formation_memory, formation_identity = nil, identity end
    local planned = encounter_formation.decide({
        mode=nav.groundNavigationConfigured == false and "near_owner" or "formation",
        nowMs=frame.clock.monotonicMs, selfGuid=obs.selfGuid, classId=self.classKnown and self.classId or 0,
        owner={x=owner.x or 0,y=owner.y or 0,z=owner.z or 0,o=owner.orientation or 0,moving=owner.moving == true,playerFlags=owner.playerFlags},
        self={x=self.x or 0,y=self.y or 0,z=self.z or 0,moving=self.moving == true},
        ownerArrival=nav.ownerArrival == true, memory=formation_memory,
    })
    formation_memory = planned.memory
    local target = planned.position
    if not target then return end
    return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
        ownerGuid=owner.guid,ownerPositionRevision=owner.positionRevision,followRevision=nav.followRevision,
        x=target.x,y=target.y,z=target.z,orientation=target.o,
        startDistance=planned.startDistance,stopDistance=planned.stopDistance,
        ready=planned.ready == true,hold=planned.hold == true,phase=planned.phase}
end
local mount_preparation
local proposed_mount
function M.follow_mount(obs,sequence)
    proposed_mount=nil
    local nav=obs.navigation or {}
    local fact=nav.groundMount
    if not follow_requested(nav,obs) or type(fact)~="table" or fact.ready~=true or fact.attemptedForOwnerState==true or
       not portal_revision(nav.ownerGuid) or not portal_binding_revision(nav.followRevision) or
       not portal_revision(fact.ownerMountRevision) or not obs.spellbookKnown then return end
    local spell,score,cap
    if fact.ownerMounted==true and fact.selfMounted==false then
        for id,row in pairs(obs.spells or {}) do
            local speed=row.groundMountSpeedPercent
            local n=tonumber(id)
            if row.known and portal_uint32(n) and n>0 and type(speed)=="number" and speed>0 and
               (not score or speed>score or speed==score and n<spell) then spell,score=n,speed end
        end
        cap="cast_spell"
    elseif fact.ownerMounted==false and fact.ownerDismounted==true and fact.selfMounted==true and
           (fact.selfGroundSpell or 0)>0 then spell,cap=fact.selfGroundSpell,"dismount_ground" end
    if not spell then return end
    local guard={ownerGuid=nav.ownerGuid,followRevision=nav.followRevision,ownerMountRevision=fact.ownerMountRevision}
    local key=obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..nav.followRevision..":"..fact.ownerMountRevision
    if fact.followMoving==true then
        if mount_preparation==key then return end
        local action={capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
                      mode="acquire",owner="ground_mount_follow",leaseMs=3000,visitId=obs.visitId,spellId=spell,followMount=guard}
        proposed_mount={action=action,key=key}
        return action
    end
    return {capability=cap,sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
            observationSequence=sequence,spellId=spell,
            followMount=guard}
end
function M.commit_follow_mount(action)
    if proposed_mount and proposed_mount.action==action then mount_preparation=proposed_mount.key end
    proposed_mount=nil
end

local water_probe,cloud_step,proposed_cloud
function M.export_state()
    return {memory=formation_memory,identity=formation_identity,waterProbe=water_probe,mountPreparation=mount_preparation,followGoal=follow_goal,cloudStep=cloud_step}
end
function M.import_state(saved)
    if type(saved) ~= "table" then return false end
    if saved.mountPreparation~=nil and type(saved.mountPreparation)~="string" then return false end
    local cloud=saved.cloudStep
    if cloud~=nil and (type(cloud)~="table" or type(cloud.sessionId)~="string" or #cloud.sessionId==0 or
       not portal_revision(cloud.selfGuid) or not portal_revision(cloud.visitId) or not portal_revision(cloud.sequence) or
       type(cloud.requestId)~="string" or #cloud.requestId==0 or #cloud.requestId>128 or not portal_uint32(cloud.mapId) or
       type(cloud.from)~="table" or type(cloud.point)~="table" or
       cloud.unknown~=nil and type(cloud.unknown)~="boolean" or cloud.actionId~=nil and not portal_revision(cloud.actionId)) then return false end
    if cloud then
        for _,p in ipairs({cloud.from,cloud.point}) do
            for _,axis in ipairs({"x","y","z"}) do
                local v=p[axis]
                if type(v)~="number" or v~=v or v<=-math.huge or v>=math.huge then return false end
            end
        end
    end
    local goal=saved.followGoal
    if goal~=nil and (type(goal)~="table" or goal.kind~="follow" or not portal_revision(goal.targetGuid) or
       not portal_revision(goal.selfGuid) or
       goal.lastKnownOnline~=nil and type(goal.lastKnownOnline)~="boolean") then return false end
    formation_memory, formation_identity, water_probe, mount_preparation = saved.memory, saved.identity, saved.waterProbe, saved.mountPreparation
    follow_goal=goal
    cloud_step=cloud
    return true
end

M.recovery_tuning = {stalled_observations=3, progress_yards=.3, step_ms=250,
    probes={{0,false},{1.5707963268,false},{0,true},{-1.5707963268,false},
            {3.1415926536,false},{0,true},{1.5707963268,true},{0,false},
            {-1.5707963268,true},{3.1415926536,true},{0,true}}}
local recovery
-- Only the last native positioning result is cached. A rejected cast revokes
-- that spatial evidence until an approach rechecks it; it never changes the
-- encounter target queue or invents a successful cast.
local invalid_target, checked_target, failed_action
function M.on_event(event)
    if event.kind=="encounter_observation" and type(event.value)=="table" then M.follow_goal(event.value) end
    local receipt = event.receipt
    if not receipt then return true end
    local payload = receipt.payload or {}
    local capability, target = payload.capability, payload.target_guid
    if cloud_step and capability=="move_body" and
       (payload.policy_request_id==cloud_step.requestId or
        payload.sequence_id==cloud_step.sequence and payload.self_guid==cloud_step.selfGuid and payload.visit_id==cloud_step.visitId or
        cloud_step.actionId and receipt.action_id==cloud_step.actionId) then
        cloud_step.actionId=receipt.action_id
        cloud_step.unknown=receipt.outcome=="unknown" or payload.reconciliationRequired==true
    end
    if capability == "move_body" and water_probe and payload.sequence_id == water_probe.sequence then
        water_probe.refused = receipt.outcome == "not_dispatched" and payload.phase == "local_physics_refused"
        water_probe.uncertain = payload.reconciliationRequired == true or receipt.outcome == "unknown"
    end
    if capability == "move_body" and recovery and payload.sequence_id == recovery.probeSequence then
        if recovery.rearProposal and (receipt.outcome~="not_dispatched" or payload.phase=="local_physics_refused") then
            recovery.rearAttempt=recovery.rearProposal
        end
        recovery.rearProposal=nil
        if payload.phase == "body_settled_written" then
            -- Falling consumed the input; retry this caller-selected probe
            -- after checking the normal route from the supported position.
            recovery.index = math.max(1,recovery.index-1)
        end
        recovery.checkRoute = true
    end
    if (receipt.outcome == "failed" or receipt.outcome == "not_dispatched") and
       (capability == "offense" or capability == "polymorph" or capability == "sap" or capability == "heal" or capability == "cleanse") and
       type(target) == "string" then
        invalid_target, checked_target, failed_action = target, nil, receipt.action_id
    elseif receipt.outcome=="confirmed" and target==invalid_target and
           (capability=="offense" or capability=="heal" or capability=="cleanse" or capability=="polymorph") then
        failed_action=nil
    elseif capability == "approach_target" and receipt.outcome == "settled_unverified" and target == invalid_target then
        checked_target = target
    end
    return true
end
local function number(value)
    return type(value) == "number" and value == value and value > -math.huge and value < math.huge
end
local function pose(unit)
    if type(unit) ~= "table" or unit.present ~= true or unit.positionKnown ~= true then return end
    local x,y,z,o = unit.x or 0,unit.y or 0,unit.z or 0,unit.orientation or 0
    if not number(x) or not number(y) or not number(z) then return end
    local t = unit.trajectory
    if t and t.known == true and t.stopped ~= true then
        -- Protobuf JSON encodes uint64 ages as decimal strings. Convert this
        -- elapsed-time scalar; keep GUIDs as exact strings throughout policy.
        local age = tonumber(t.ageMs)
        if t.cyclic == true or t.transportRelative == true or t.destinationKnown ~= true or
           not number(t.durationMs) or t.durationMs <= 0 or not number(age) or age < 0 or
           not number(t.destinationX) or not number(t.destinationY) or not number(t.destinationZ) then return end
        local fraction = math.min(1,age/t.durationMs)
        x,y,z = x+(t.destinationX-x)*fraction,y+(t.destinationY-y)*fraction,z+(t.destinationZ-z)*fraction
    end
    return {x=x,y=y,z=z,o=number(o) and o or 0}
end

M.current_pose=pose

-- Generic local adjustment only. The agent owns point production/deduplication
-- in cloud_points; these are current-scope circles, not a native cloud sensor.
-- No route/lease/controller is created. An ordinary bounded body input uses
-- the same writer/physics checks and leaves the normal follow intent enabled.
-- A short anchor-directed ground input reuses the combat body writer. Cleared
-- space and the choice to move belong to encounter-patrol, never this actuator.
function M.anchor_step(obs,sequence,anchor,ownHold,opts)
    opts=type(opts)=="table" and opts or {}
    local self=(obs.players or {})[obs.selfGuid]
    local nav=obs.navigation or {}
    local owns=type(ownHold)=="table" and type(ownHold.token)=="string" and #ownHold.token>0 and
        ownHold.sessionId==obs.sessionId and ownHold.selfGuid==obs.selfGuid and ownHold.visitId==obs.visitId and ownHold.mapId==obs.mapId and
        not ownHold.operation and not ownHold.uncertain and not ownHold.released and type(nav.movementOwner)=="table" and
        nav.movementOwner.active==true and nav.movementOwner.owner==ownHold.owner
    -- opts.inferredPose: a re-witnessing step may start from an inferred own
    -- pose (a settled realm spline); its written pose is the new witness.
    if not self or self.present~=true or self.aliveKnown~=true or self.alive~=true or self.positionKnown~=true or
       self.positionInferred==true and opts.inferredPose~=true or
       self.mapKnown~=true or (self.mapId or 0)~=(obs.mapId or 0) or self.movementKnown~=true or
       self.moving==true and not (opts.frozenMovingMs and (tonumber(self.positionAgeMs) or 0)>=opts.frozenMovingMs) or
       nav.bodyMovementSupported~=true or nav.creatureClearancesSupported~=true or nav.motionUnconfirmed==true or
       type(nav.movementOwner)~="table" or nav.movementOwner.active==true and not owns or
       (obs.interaction or {}).owner and (obs.interaction or {}).owner~="" or (obs.recovery or {}).active or
       not number(self.groundRunSpeed) or self.groundRunSpeed<=0 or not number(self.orientation or 0) or
       not number(anchor.x) or not number(anchor.y) or not number(anchor.z) then return end
    local dx,dy=anchor.x-(self.x or 0),anchor.y-(self.y or 0)
    local d=math.sqrt(dx*dx+dy*dy)
    if d<.05 or math.abs(anchor.z-(self.z or 0))>1 then return end
    -- Constant-time atan2 without opening the Lua string/math libraries.
    local lo,hi=0,1.5707963267948966
    local ratio=math.abs(dx)/d
    for _=1,24 do local mid=(lo+hi)/2;if math.cos(mid)>ratio then lo=mid else hi=mid end end
    local heading=(lo+hi)/2
    if dx<0 then heading=3.141592653589793-heading end
    if dy<0 then heading=-heading end
    local bearing=heading-(self.orientation or 0)
    while bearing>3.141592653589793 do bearing=bearing-6.283185307179586 end
    while bearing< -3.141592653589793 do bearing=bearing+6.283185307179586 end
    -- opts.maxMs: one held key press up to 2500 ms (the move_body limit), so a straight leg is run, not tapped.
    -- opts.backpedal: travel toward the point while keeping the opposite facing
    -- (the run-back rate is ~0.64 of the run rate on this realm).
    local speed=self.groundRunSpeed*(opts.backpedal and .642857 or 1)
    local cap=number(opts.maxMs) and opts.maxMs>=1 and opts.maxMs<=2500 and opts.maxMs or 200
    local duration=math.min(cap,math.floor(d/speed*1000))
    if duration<1 then return end
    local step={capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,sequenceId=sequence,bearingRadians=bearing,durationMs=duration,
        jump=false,respectCreatureClearances=true}
    if opts.backpedal then step.landing="backpedal" end
    return step
end

-- A zero-distance witness_pose press: one heartbeat at the body's current
-- pose, recorded as its written pose. It re-witnesses an own pose the realm
-- left inferred (a settled self spline) without moving. Go reports the real
-- outcome (witness_pose_written, or witness_pose_refused and why).
function M.witness_press(obs,sequence)
    local self=(obs.players or {})[obs.selfGuid];local nav=obs.navigation or {}
    if not self or self.present~=true or self.aliveKnown~=true or self.alive~=true or self.positionKnown~=true or
       self.mapKnown~=true or (self.mapId or 0)~=(obs.mapId or 0) or self.moving==true or
       nav.bodyMovementSupported~=true or nav.motionUnconfirmed==true then return end
    return {capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,sequenceId=sequence,jump=false,witnessPose=true}
end

function M.adjust_cloud_points(frame,obs,sequence,out,points,passivePrior,ownHold)
    proposed_cloud=nil
    if type(points)~="table" or #frame.pending~=0 then return false end
    local self=(obs.players or {})[obs.selfGuid]
    local nav=obs.navigation or {}
    local owns=type(ownHold)=="table" and type(ownHold.token)=="string" and #ownHold.token>0 and
        ownHold.sessionId==obs.sessionId and ownHold.selfGuid==obs.selfGuid and ownHold.visitId==obs.visitId and ownHold.mapId==obs.mapId and
        not ownHold.operation and not ownHold.uncertain and not ownHold.released and type(nav.movementOwner)=="table" and
        nav.movementOwner.active==true and nav.movementOwner.owner==ownHold.owner
    if nav.bodyMovementSupported~=true or nav.motionUnconfirmed==true or
       type(nav.movementOwner)~="table" or nav.movementOwner.active==true and not owns or
       not self or self.present~=true or self.aliveKnown~=true or self.alive~=true or
       self.positionKnown~=true or self.positionInferred==true or self.mapKnown~=true or self.mapId~=obs.mapId or
       self.movementKnown~=true or not number(self.x) or not number(self.y) or not number(self.z) or
       not number(self.orientation or 0) then return false end
    local cap=out.action and out.action.capability
    if cap and cap~="approach_target" and cap~="offense" and cap~="melee_start" then return false end
    local now=frame.clock and frame.clock.unixMs
    if not number(now) then return false end
    local target=out.followFormation or out.action and (obs.targets or {})[out.action.targetGuid]
    local ux,uy=math.cos(self.orientation or 0),math.sin(self.orientation or 0)
    if target and number(target.x) and number(target.y) then
        local dx,dy=target.x-self.x,target.y-self.y
        local d=math.sqrt(dx*dx+dy*dy)
        if d>0 then ux,uy=dx/d,dy/d end
    end
    local length=2.8 -- entire200ms input at the existing native maximum14yd/s
    local rx,ry,nearest,nx,ny,contributor=0,0,nil,nil,nil,nil
    local hit=false
    -- One linear pass, no all-or-nothing point-count cutoff. Cheap local
    -- filtering keeps dense20s emitter output useful, even a late underfoot
    -- point. The ordinary Lua VM's existing execution/memory budgets apply.
    for _,p in ipairs(points) do
        -- Scope and emission/deduplication belong to the agent's producer.
        -- Expiry is absolute Unixms: reading a point never extends it.
        local expires=type(p)=="table" and (p.expiresAtUnixMs or p.expiresAtMs)
        if type(p)=="table" and type(p.x)=="number" and math.abs(p.x-self.x)<7.8 and
           type(p.y)=="number" and math.abs(p.y-self.y)<7.8 and type(p.z)=="number" and math.abs(p.z-self.z)<5 and
           p.radiusYards==5 and number(expires) and expires>now and expires<=now+20000 then
            local dx,dy=self.x-p.x,self.y-p.y
            local projection=math.max(0,math.min(length,-dx*ux-dy*uy))
            local cx,cy=dx+projection*ux,dy+projection*uy
            local dz=self.z-p.z
            local d2=dx*dx+dy*dy
            if d2+dz*dz<25 or cx*cx+cy*cy+dz*dz<25 then
                hit=true
                local d=math.sqrt(d2)
                local vx,vy=dx,dy
                if d2>=25 then
                    vx,vy=-uy,ux
                    if vx*dx+vy*dy<0 then vx,vy=-vx,-vy end
                    d=1
                end
                if d<.000001 then vx,vy=-uy,ux;d=1 end
                local weight=1/math.max(d,.25)
                rx,ry=rx+vx/d*weight,ry+vy/d*weight
                if not nearest or d2+dz*dz<nearest then
                    nearest,nx,ny=d2+dz*dz,vx/d,vy/d
                    contributor={x=p.x,y=p.y,z=p.z,radiusYards=5,expiresAtMs=expires}
                end
            end
        end
    end
    if not hit then return false end
    local prior=cloud_step
    if prior and prior.unknown and prior.sessionId==obs.sessionId and prior.selfGuid==obs.selfGuid and prior.visitId==obs.visitId and prior.mapId==(obs.mapId or 0) and
       prior.from.x==self.x and prior.from.y==self.y and prior.from.z==self.z and
       prior.point.x==contributor.x and prior.point.y==contributor.y and prior.point.z==contributor.z then
        if cap=="approach_target" then out.action=nil;out.actionRequestId=nil end
        out.cloudAdjustment={phase="waiting_for_owned_movement_receipt",actionId=prior.actionId}
        return false
    end
    -- Inside overlapping circles a useful exit may initially approach one
    -- redundant point. Do not veto every improving escape per historical point.
    if rx*rx+ry*ry<.000001 then rx,ry=nx,ny end
    local best,dot
    for i=0,15 do
        local angle=i*.392699081698724
        local value=rx*math.cos(angle)+ry*math.sin(angle)
        if not dot or value>dot then best,dot=angle,value end
    end
    local bearing=best-(self.orientation or 0)
    while bearing>3.141592653589793 do bearing=bearing-6.283185307179586 end
    while bearing< -3.141592653589793 do bearing=bearing+6.283185307179586 end
    -- A passive prior is not a blanket veto, but its existing creature
    -- clearance remains a constraint on this one local input.
    if passivePrior then
        local vx,vy=math.cos(best),math.sin(best)
        local radius=passivePrior.minRangeYards+passivePrior.clearanceYards
        for _,n in pairs(obs.targets or {}) do
            if n.entry==passivePrior.creatureEntry and n.present==true and n.alive~=false then
                if n.positionKnown~=true or n.positionInferred==true or n.positionEstimated==true or n.mapKnown~=true or n.mapId~=obs.mapId or
                   not number(n.x) or not number(n.y) or not number(n.z) then return false end
                local dx,dy=self.x-n.x,self.y-n.y
                local q=math.max(0,math.min(length,-dx*vx-dy*vy))
                if (dx+q*vx)^2+(dy+q*vy)^2+(self.z-n.z)^2<radius*radius then
                    out.cloudAdjustment={phase="existing_prior_clearance",effectVerified=false};return false
                end
            end
        end
    end
    out.action={capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,sequenceId=sequence,bearingRadians=bearing,durationMs=200,jump=false,
        respectCreatureClearances=(obs.navigation or {}).creatureClearancesSupported==true or nil,requestId="cloud:"..sequence}
    proposed_cloud={action=out.action,record={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        mapId=obs.mapId or 0,requestId=out.action.requestId,sequence=sequence,from={x=self.x,y=self.y,z=self.z},point=contributor}}
    out.followFormation=nil;out.portalCatchup=nil
    out.cloudAdjustment={phase="local_point_repulsion",effectVerified=false,referencePoseEstimated=self.positionEstimated==true,
        point=contributor,distanceYards=math.sqrt(nearest),clearanceYards=math.sqrt(nearest)-5,existingRoleWriter=owns==true}
    return true
end

function M.commit_cloud(chosen)
    if proposed_cloud and proposed_cloud.action==chosen then
        cloud_step=proposed_cloud.record
        proposed_cloud=nil
        return cloud_step.requestId
    end
    proposed_cloud=nil
end

local rejected_route = {follow_navigation_unavailable=true,follow_navigation_timeout=true,follow_navigation_invalid_step=true,
    follow_navigation_invalid_target=true}
local function recovery_probe(obs,sequence,key,phase,goal,rear)
    local nav = obs.navigation or {}
    if nav.bodyMovementSupported ~= true or nav.motionUnconfirmed == true then return end
    local self = (obs.players or {})[obs.selfGuid]
    local from = pose(self)
    if not from or not number(goal.x) or not number(goal.y) or not number(goal.z) then return end
    local identity = obs.sessionId .. ":" .. obs.visitId .. ":" .. key
    if not recovery or recovery.identity ~= identity or recovery.serverRevision ~= self.positionRevision then
        recovery = {identity=identity,serverRevision=self.positionRevision,index=1,stalled=0}
    end
    if recovery.checkRoute then recovery.checkRoute=false; return end
    if not rejected_route[phase] and not rear then
        if phase == "within_follow_formation" or
           phase == "within_personal_follow_space" or phase == "in_position" then recovery=nil end
        return
    end
    if recovery.sequence ~= sequence then
        local before = recovery.last
        local threshold = M.recovery_tuning.progress_yards
        local progressed = before and ((before.x-from.x)^2+(before.y-from.y)^2+(before.z-from.z)^2) > threshold*threshold
        if progressed then recovery.stalled=0
        else recovery.stalled=recovery.stalled+1 end
        recovery.last,recovery.sequence = from,sequence
    end
    if recovery.stalled < M.recovery_tuning.stalled_observations or self.moving == true then return end
    -- Choose a bearing towards the current goal in Lua. Quantized headings
    -- avoid converting GUIDs or requiring new runtime math/target selectors.
    local dx,dy = goal.x-from.x,goal.y-from.y
    local toward,best = 0,nil
    for i=-4,3 do
        local offset = i*.7853981634
        local score = dx*math.cos(from.o+offset)+dy*math.sin(from.o+offset)
        if not best or score > best then toward,best=offset,score end
    end
    local probes = M.recovery_tuning.probes
    local probe = probes[(recovery.index-1)%#probes+1]
    recovery.rearProposal=nil
    if rear then
        -- A failed flank gives no side passage. Try just the forward hop and
        -- recheck the ground route; do not repeat an unchanged physical input.
        local last=recovery.rearAttempt
        if last and last.x==from.x and last.y==from.y and last.z==from.z and last.o==from.o and
           last.bearing==toward and last.speed==self.groundRunSpeed then return end
        recovery.rearProposal={x=from.x,y=from.y,z=from.z,o=from.o,bearing=toward,speed=self.groundRunSpeed}
        probe={0,true}
    end
    local bearing = toward+probe[1]
    while bearing > 3.1415926536 do bearing=bearing-6.2831853072 end
    while bearing < -3.1415926536 do bearing=bearing+6.2831853072 end
    recovery.index,recovery.probeSequence = recovery.index+1,sequence
    return {respectCreatureClearances=(obs.navigation or {}).creatureClearancesSupported==true or nil,capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=sequence,sequenceId=sequence,bearingRadians=bearing,
        durationMs=probe[2] and 0 or M.recovery_tuning.step_ms,jump=probe[2]}
end

function M.idle_recovery(obs,sequence)
    local nav = obs.navigation or {}
    local self = (obs.players or {})[obs.selfGuid]
    if not follow_requested(nav,obs) or not self or
       M.follow_owner_by_default==true and follow_goal.lastKnownOnline~=true then return {} end
    local epoch=obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..(nav.followRevision or "0")..":"..(self.positionRevision or "0")
    if water_probe and water_probe.epoch==epoch and water_probe.uncertain then return {} end
    if nav.goalKnown~=true then return {} end
    local action = recovery_probe(obs,sequence,"follow",nav.phase,{x=nav.goalX or 0,y=nav.goalY or 0,z=nav.goalZ or 0})
    return {action=action}
end
local function action(obs,sequence,target,options,stop)
    return {capability=stop and "stop_movement" or "approach_target",sessionId=obs.sessionId,
        selfGuid=obs.selfGuid,targetGuid=target,visitId=obs.visitId,observationSequence=sequence,
        rangeYards=options.rangeYards,minRangeYards=options.minRangeYards,clearanceTargetGuids=options.clearanceTargetGuids,clearanceYards=options.clearanceYards,requireLos=options.requireLos == true,behind=options.behind == true}
end
function M.matches_target_request(view,visit,target,options)
    local radius=options.rangeYards
    if not number(radius) or radius<=0 then return false end
    local validated = view.targetGuid == target and view.visitId == visit and
        math.abs((view.rangeYards or 0)-radius)<=.00001*math.max(1,radius) and math.abs((view.minRangeYards or 0)-(options.minRangeYards or 0))<=.00001*math.max(1,radius) and
        math.abs((view.clearanceYards or 0)-(options.clearanceYards or 0))<=.00001*math.max(1,radius) and (view.requireLos == true) == (options.requireLos == true) and
        (view.behind == true) == (options.behind == true)
    local expected,actual=options.clearanceTargetGuids or {},view.clearanceTargetGuids or {}
    if #expected~=#actual then validated=false else for i,id in ipairs(expected) do if actual[i]~=id then validated=false end end end
    return validated
end
function M.matches_target_position(view,visit,target,options)
    return view.ready == true and M.matches_target_request(view,visit,target,options)
end
local clearance_melee
function M.decide(obs,sequence,target,options)
    options = options or {}
    local radius = options.rangeYards
    if type(obs) ~= "table" or type(target) ~= "string" or not number(radius) or radius <= 0 then
        return {ready=false,phase="movement_intent_invalid"}
    end
    local self = (obs.players or {})[obs.selfGuid]
    if options.preferBehind then
        local view=obs.targetMovement or {}
        local here=obs.sessionId..":"..obs.visitId..":"..target
        if view.visitId==obs.visitId and view.targetGuid==target and view.behind==true and
           (view.phase=="rear_route_blocked_by_creature_clearance" or view.phase=="creature_clearance_route_unavailable") then
            clearance_melee=here
        elseif clearance_melee~=here or (((obs.navigation or {}).movementPoints or {}).creatureCount or 0)==0 then
            clearance_melee=nil
        end
        options.behind=clearance_melee~=here
    end
    local unit = options.target or (obs.targets or {})[target] or (obs.players or {})[target]
    local from,to = pose(self),pose(unit)
    local geometric = false
    if from and to and (unit.mapKnown ~= true or unit.mapId == obs.mapId) then
        local dx,dy,dz=from.x-to.x,from.y-to.y,from.z-to.z
        geometric = dx*dx+dy*dy+dz*dz <= radius*radius and dx*dx+dy*dy+dz*dz >= (options.minRangeYards or 0)^2
        if options.behind then geometric = geometric and dx*math.cos(to.o)+dy*math.sin(to.o) < 0 end
        if options.requireFacing then geometric = geometric and (-dx)*math.cos(from.o)+(-dy)*math.sin(from.o)>=0 end
    end
    local view = obs.targetMovement or {}
    local validated = (invalid_target ~= target or checked_target == target) and M.matches_target_position(view,obs.visitId,target,options)
    local expected=options.clearanceTargetGuids or {}
    -- A ready receipt binds the earlier geometry. A living carrier can move
    -- without changing its GUID or the friendly cast target's position.
    if validated and #expected>0 then
        for _,id in ipairs(expected) do
            local carrier=(obs.targets or {})[id] or (obs.players or {})[id]
            local at=pose(carrier)
            if not from or not at or carrier.mapKnown~=true or carrier.mapId~=obs.mapId or
               carrier.positionInferred==true or carrier.positionEstimated==true or
               (from.x-at.x)^2+(from.y-at.y)^2+(from.z-at.z)^2<(options.clearanceYards or 0)^2 then
                validated=false;break
            end
        end
    end
    if validated and (geometric or not unit) and (not self or self.moving ~= true) then
        recovery=nil
        if invalid_target == target then invalid_target, checked_target = nil, nil end
        if options.recheck then return {ready=false,phase="checking_target_position",action=action(obs,sequence,target,options,false)} end
        return {ready=true,phase="in_position"}
    end
    if not options.minRangeYards and not options.clearanceTargetGuids and to and view.targetGuid == target and view.visitId == obs.visitId then
        local rear=view.phase=="positioning_route_unavailable" and options.behind==true and view.behind==true and
            view.rangeYards==radius and (view.requireLos==true)==(options.requireLos==true) and
            (view.minRangeYards or 0)==0 and (view.clearanceYards or 0)==0 and #(view.clearanceTargetGuids or {})==0 and
            from and self.mapKnown==true and self.mapId==obs.mapId and self.positionInferred~=true and
            unit.mapKnown==true and unit.mapId==obs.mapId and unit.aliveKnown==true and unit.alive==true and
            unit.positionInferred~=true and number(self.groundRunSpeed) and self.groundRunSpeed>0
        if rear then
            local nav=obs.navigation or {}
            local points=nav.movementPoints or {}
            -- Even a full native 1.1s short hop must end outside the requested
            -- melee radius. The final flank still requires an ordinary route.
            local stride=1.1*self.groundRunSpeed
            -- An enemy on another floor still needs the connected ground route.
            rear=math.abs(from.z-to.z)<=radius and (from.x-to.x)^2+(from.y-to.y)^2>(radius+stride)^2 and
                (nav.movementOwner or {}).active~=true and
                points.active~=true and points.reason~="observed_effect_clearance_unknown" and
                obs.groundEffectsSupported==true and obs.groundEffectsOverflow~=true
            for _,effect in ipairs(obs.groundEffects or {}) do
                if not rear then break end
                local bodyReach=self.combatReach or 0
                rear=self.combatReachKnown==true and number(bodyReach) and bodyReach>=0 and
                    number(effect.x) and number(effect.y) and number(effect.radiusYards) and effect.radiusYards>0 and
                    (from.x-effect.x)^2+(from.y-effect.y)^2>(stride+bodyReach+effect.radiusYards)^2
            end
        end
        local probe = recovery_probe(obs,sequence,target,view.phase,to,rear)
        if probe then return {ready=false,phase="probing_route_recovery",action=probe} end
    end
    -- If already within range, request the same mechanic once to stop/face
    -- and check LoS. A failed cast is never repaired by merely complaining
    -- about distance; the next observation continues the approach.
    return {ready=false,phase="positioning",action=action(obs,sequence,target,options,false)}
end
function M.needs_position(target) return invalid_target == target end
function M.position_failure(target) return invalid_target==target and failed_action or nil end
function M.for_spell(obs,sequence,target,spell,options)
    options = options or {}
    local range = spell and spell.maxRange
    if not number(range) or range <= 0 then return {ready=false,phase="spell_range_unknown"} end
    local copied={}
    for key,value in pairs(options) do copied[key]=value end
    copied.rangeYards=math.min(options.rangeYards or range,range);copied.requireLos=true
    return M.decide(obs,sequence,target,copied)
end

-- Named Practice uses its verified native route rather than the ordinary
-- encounter actuator. This is the same spatial module's finite approach plan.
M.practice_tuning = {melee_yards=3.5, caster_yards=25}
function M.practice_approach(input)
    local wait={kind="wait",standYards=0}
    if type(input)~="table" or type(input.observation)~="table" or type(input.observation.players)~="table" then return wait end
    local obs,target,route=input.observation,input.target,input.route
    local self=(obs.players or {})[obs.selfGuid]
    local tuning=M.practice_tuning
    if type(self)~="table" or self.classKnown~=true or
       (not classes.for_player(self) or not classes.for_player(self).practice or ((type(input.acceptedScenario)=="string" and input.acceptedScenario~="" and input.acceptedScenario) or classes.for_player(self).practice.scenario)~="northshire") or
       type(tuning)~="table" or type(route)~="table" or type(route.known)~="boolean" then return wait end
    local radius=classes.for_player(self).practice.combat=="melee" and tuning.melee_yards or tuning.caster_yards
    if not number(radius) or radius<=0 or radius>240 then return wait end
    local from,to=pose(self),pose(target)
    if not from or not to or self.mapKnown~=true or target.mapKnown~=true or
       self.mapId~=obs.mapId or target.mapId~=obs.mapId then return wait end
    local dx,dy,dz=from.x-to.x,from.y-to.y,from.z-to.z
    local approach=dx*dx+dy*dy+dz*dz>radius*radius
    if route.known then
        if not number(route.remainingYards) or route.remainingYards<0 or type(route.direct)~="boolean" then return wait end
        approach=approach or route.remainingYards>radius or not route.direct
    end
    return {kind=approach and "approach" or "arrived",standYards=radius}
end
function M.stop(obs,sequence,target)
    return action(obs,sequence,target,{rangeYards=0},true)
end
return M
