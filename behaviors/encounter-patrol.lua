-- Patrol evidence and pull priority for an explicitly inspected working area. This does
-- not infer a spawn group, a repeating route, or an unseen future position.
-- Execution uses the existing queue, wait_for_pull and pull_back tasks.
local M={}
local received_path,same_path,track_scope
local function number(v) return type(v)=="number" and v==v and v>-math.huge and v<math.huge end
local function uint(v) return number(v) and v>=0 and v<=9007199254740991 and v%1==0 end
local function decimal(v)
    if type(v)~="string" or #v==0 or #v>20 or byte_at(v,1)==48 then return false end
    for i=1,#v do local b=byte_at(v,i);if b<48 or b>57 then return false end end
    return #v<20 or v<="18446744073709551615"
end
local function point(p)
    return type(p)=="table" and number(p.x) and number(p.y) and number(p.z)
end
local function axis(v) if v==nil then return 0 end return v end
local function copy(p) return {x=axis(p.x),y=axis(p.y),z=axis(p.z)} end
local function distance(a,b) return (a.x-b.x)^2+(a.y-b.y)^2+(a.z-b.z)^2 end
local function clamp(v) return math.max(0,math.min(1,v)) end
local function dot(a,b) return a.x*b.x+a.y*b.y+a.z*b.z end
local function subtract(a,b) return {x=a.x-b.x,y=a.y-b.y,z=a.z-b.z} end
-- Squared distance between finite 3D segments, including degenerate points.
local function separation(a,b,c,d)
    local u,v,w=subtract(b,a),subtract(d,c),subtract(a,c)
    local aa,bb,cc,dd,ee=dot(u,u),dot(u,v),dot(v,v),dot(u,w),dot(v,w)
    local s,t=0,0
    if aa==0 then t=cc>0 and clamp(ee/cc) or 0
    elseif cc==0 then s=clamp(-dd/aa)
    else
        local determinant=aa*cc-bb*bb
        if determinant>0 then s=clamp((bb*ee-cc*dd)/determinant) end
        t=(bb*s+ee)/cc
        if t<0 then t=0;s=clamp(-dd/aa)
        elseif t>1 then t=1;s=clamp((bb-dd)/aa) end
    end
    return (w.x+s*u.x-t*v.x)^2+(w.y+s*u.y-t*v.y)^2+(w.z+s*u.z-t*v.z)^2
end
local function scope(obs,spec)
    local group=type(obs.party)=="table" and obs.party.group
    if type(spec)~="table" or type(spec.id)~="string" or spec.id=="" or
       not point(spec.anchor) or not point(spec.laneStart) or not point(spec.laneEnd) or
       not number(spec.laneWidthYards) or spec.laneWidthYards<0 or
       not number(spec.freshnessMs) or spec.freshnessMs<=0 or
       not decimal(spec.groupGuid) or not decimal(spec.leaderGuid) or
       spec.mapId~=(obs.mapId or 0) or spec.visitId~=obs.visitId or
       type(group)~="table" or group.known~=true or group.inGroup~=true or
       group.groupGuid~=spec.groupGuid or group.leaderGuid~=spec.leaderGuid or
       type(obs.sessionId)~="string" or obs.sessionId=="" or not decimal(obs.selfGuid) or
       not decimal(obs.visitId) or type(group.members)~="table" or type(obs.players)~="table" then return end
    local key=obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..tostring(obs.mapId or 0)..":"..
        spec.id..":"..spec.groupGuid..":"..spec.leaderGuid..":"..tostring(spec.freshnessMs)..":"..tostring(spec.laneWidthYards)
    for _,p in ipairs({spec.anchor,spec.laneStart,spec.laneEnd}) do
        key=key..":"..tostring(p.x)..":"..tostring(p.y)..":"..tostring(p.z)
    end
    local members={}
    for _,member in ipairs(group.members or {}) do
        if type(member)~="table" or not decimal(member.guid) or members[member.guid] or member.online~=true then return end
        members[member.guid]=true;key=key..":"..member.guid
    end
    if not members[obs.selfGuid] or not members[spec.leaderGuid] then return end
    return key,members
end
local function record(v)
    return type(v)=="table" and point(v) and decimal(v.revision) and uint(v.atMs) and
        uint(v.entry) and type(v.moving)=="boolean" and type(v.exposed)=="boolean" and type(v.ambiguous)=="boolean" and
        type(v.observedMotion)=="boolean" and type(v.continuous)=="boolean" and (v.previousRevision==nil or decimal(v.previousRevision))
end
local function interrupted(row)
    local saved={}
    for k,v in pairs(row) do saved[k]=v end
    saved.continuous,saved.observedMotion=false,false
    return saved
end
local function newer(a,b) return #a>#b or #a==#b and a>b end
local function risk(v) return v.exposed or v.ambiguous end
local function motion_hint(unit)
    local t=unit.trajectory
    if type(t)=="table" and t.known==true then return t.stopped~=true end
    local flags=unit.movementFlags
    return uint(flags) and (flags%256~=0 or math.floor(flags/0x08000000)%2==1)
end
-- unseen_retention_ms bounds how long an entity absent from the observation is
-- carried as an entity_observation_gap row, measured from its last received
-- sample (atMs/referenceAtMs) or, without one, from when it first went unseen.
-- max_unseen_rows caps those gap rows, dropping the oldest first. A dropped
-- entity that returns is tracked again from a first pose, never continuity.
-- decide() applies the same two bounds to its tracks for GUIDs absent from the
-- current creature observation, measured from the track's last accepted
-- sample (atMs). A track past either bound is demoted to a revision floor:
-- entry, revision, sample time and pose only. The floor keeps a reappearing
-- old pose (same revision/point, a regressed revision, or a newer revision
-- sampled no later) from being accepted as a new fresh sample; risk, motion
-- and roamer evidence are not kept. max_revision_floors caps the floors,
-- dropping the oldest sample first.
M.motion_tuning={freshness_ms=2500,lookahead_ms=5000,max_sample_speed=30,step_ms=200,party_tether_yards=30,
    unseen_retention_ms=30000,max_unseen_rows=64,max_revision_floors=256}
local function setting(spec,key,fallback)
    local v=type(spec)=="table" and spec[key]
    return number(v) and v>0 and v or fallback
end
local function count_setting(spec,key,fallback)
    local v=type(spec)=="table" and spec[key]
    return uint(v) and v or fallback
end
local function floor_record(v)
    return type(v)=="table" and point(v) and decimal(v.revision) and uint(v.atMs) and uint(v.entry)
end
-- A floor re-enters decide() as an interrupted track with no risk or motion.
local function from_floor(v)
    return {x=v.x,y=v.y,z=v.z,revision=v.revision,entry=v.entry,atMs=v.atMs,
        moving=false,exposed=false,ambiguous=false,observedMotion=false,continuous=false}
end
local function bound_tracks(memory,targets,spec)
    local now,tracks,floors=memory.nowMs,memory.tracks,{}
    local retention=setting(spec,"unseenRetentionMs",M.motion_tuning.unseen_retention_ms)
    local cap=count_setting(spec,"maxUnseenRows",M.motion_tuning.max_unseen_rows)
    local floor_cap=count_setting(spec,"maxRevisionFloors",M.motion_tuning.max_revision_floors)
    local function oldest(rows)
        local id
        for guid,at in pairs(rows) do
            if not id or at<rows[id] or at==rows[id] and newer(id,guid) then id=guid end
        end
        return id
    end
    local function demote(guid)
        local row=tracks[guid]
        floors[guid]={x=row.x,y=row.y,z=row.z,revision=row.revision,entry=row.entry,atMs=row.atMs}
        tracks[guid]=nil
    end
    local unseen,count={},0
    -- Without a creature observation nothing is classified unseen; the
    -- existing tracks are carried and no new ones can be added.
    if type(targets)=="table" then
        for guid,row in pairs(tracks) do
            if targets[guid]==nil then
                if now-row.atMs<=retention then unseen[guid]=row.atMs;count=count+1 else demote(guid) end
            end
        end
    end
    while count>cap do
        local guid=oldest(unseen)
        unseen[guid]=nil;count=count-1
        demote(guid)
    end
    local times,n={},0
    for guid,row in pairs(floors) do times[guid]=row.atMs;n=n+1 end
    while n>floor_cap do
        local guid=oldest(times)
        times[guid],floors[guid]=nil,nil;n=n-1
    end
    if next(floors) then memory.floors=floors end
    return memory
end
local function out_of_combat(unit)
    local flags=unit.unitFlags or 0
    if unit.unitFlagsKnown~=true or not uint(flags) or flags>4294967295 or math.floor(flags/524288)%2~=0 then return false end
    local attack=unit.attackObservation
    if type(attack)=="table" and (attack.victimKnown==true and decimal(attack.victimGuid) or
        attack.targetKnown==true and decimal(attack.targetGuid)) then return false end
    return true
end
local function ordinary_out_of_combat(unit,input,id,old)
    if not out_of_combat(unit) then return end
    -- A flag or displacement alone can be combat chase/forced movement. The
    -- existing path decoder accepts only received ordinary ground geometry.
    local epoch,identity,observedAt=nil,nil,input.nowMs
    local motion=input.motionMemory
    if motion~=nil then
        local row=type(motion)=="table" and type(motion.entities)=="table" and motion.entities[id]
        if type(motion)~="table" or motion.scope~=track_scope(input.observation) or not uint(motion.nowMs) or motion.nowMs>input.nowMs or
           type(row)~="table" or row.kind~="creature" or row.entry~=unit.entry or row.revision~=unit.positionRevision or
           row.pathReference~=true or not point(row) or distance(row,copy(unit))~=0 or not uint(row.atMs) or type(row.pathIdentity)~="table" then return end
        epoch,identity,observedAt=row.atMs,row.pathIdentity,motion.nowMs
    elseif old and old.revision==unit.positionRevision then
        if type(old.pathIdentity)~="table" then return end
        epoch,identity=old.atMs,old.pathIdentity
    end
    local path=received_path(unit,input.nowMs,observedAt,
        setting(input.specification,"lookaheadMs",M.motion_tuning.lookahead_ms)/1000,input.specification,epoch,id)
    if path and (not identity or same_path(path.pathIdentity,identity)) then return path end

end
function M.decide(input)
    if type(input)~="table" then return {plan={phase="hold",reason="current_observation_required",gameEffectClaimed=false}} end
    local obs,spec=input.observation,input.specification
    local party_sources
    local function result(phase,reason,memory,target,evidence)
        if spec~=nil and input.inCombat==true then
            phase,reason,target,evidence="current_encounter","observed_fight_or_control_survivor",nil,nil
        end
        return {plan={phase=phase,reason=reason,targetGuid=target,evidence=evidence,
            observationSequence=input.sequence,partyPoseSources=party_sources,gameEffectClaimed=false},
            memory=memory and bound_tracks(memory,type(obs)=="table" and obs.targets,spec)}
    end
    if spec==nil then return result("disabled","working_area_not_authored") end
    if type(obs)~="table" or not uint(input.nowMs) then return result("hold","current_observation_required") end
    local key,members=scope(obs,spec)
    if not key then return result("hold","patrol_scope_changed_or_unknown") end
    if input.engaged~=nil and type(input.engaged)~="table" then return result("hold","engagement_observation_required") end
    local area=input.workingArea
    if type(area)=="table" and point(area.anchor) and number(area.radiusYards) and area.radiusYards>0 and area.radiusYards<=100 then
        key=key..":"..tostring(area.id)..":"..tostring(area.anchor.x)..":"..tostring(area.anchor.y)..":"..tostring(area.anchor.z)..":"..tostring(area.radiusYards)
    else area=nil end
    local prior=input.memory
    if type(prior)~="table" or prior.scope~=key or not uint(prior.nowMs) or prior.nowMs>input.nowMs or
       type(prior.tracks)~="table" then prior={tracks={}} end
    -- Retire owned-fight motion before any footprint/readiness early return.
    -- Otherwise an unverified moving teammate could retain a pre-fight sample
    -- that later turns an evade displacement into false patrol evidence.
    local retained={}
    for guid,row in pairs(prior.tracks) do
        if decimal(guid) and record(row) and not (input.engaged or {})[guid] then retained[guid]=row end
    end
    for guid,row in pairs(type(prior.floors)=="table" and prior.floors or {}) do
        if decimal(guid) and not retained[guid] and floor_record(row) and not (input.engaged or {})[guid] then
            retained[guid]=from_floor(row)
        end
    end
    prior={tracks=retained}
    local memory={scope=key,nowMs=input.nowMs,tracks={}}
    local function interrupted_memory()
        local tracks={}
        for guid,row in pairs(prior.tracks) do tracks[guid]=interrupted(row) end
        return {scope=key,nowMs=input.nowMs,tracks=tracks}
    end
    if type(input.clearances)~="table" or type(input.queue)~="table" then
        return result("hold","queue_and_clearances_required",interrupted_memory())
    end
    local paths={{a=spec.laneStart,b=spec.laneEnd},{a=spec.anchor,b=spec.anchor}}
    party_sources={}
    for guid in pairs(members) do
        local p=(obs.players or {})[guid]
        local age=type(p)=="table" and tonumber(p.positionAgeMs==nil and "0" or p.positionAgeMs)
        local nav=obs.navigation
        if type(p)~="table" or p.guid~=guid or p.present~=true or p.aliveKnown~=true or p.alive~=true or
           p.mapKnown~=true or (p.mapId or 0)~=(obs.mapId or 0) or p.positionKnown~=true or
           p.positionInferred==true or not point(copy(p)) or not decimal(p.positionRevision) or
           p.positionAgeKnown~=true or not uint(age) or p.movementKnown~=true or p.moving==true or
           p.levelKnown~=true or not uint(p.level) or p.level<=0 or
           p.positionEstimated==true and (guid~=obs.selfGuid or type(nav)~="table" or nav.motionUnconfirmed==true) then
            return result("hold","party_position_unknown",interrupted_memory())
        end
        -- Actions authenticates the current observer's written, stopped pose
        -- against this same visit/raw revision. Other bodies require received
        -- poses. Unchanged stationary positions do not expire by age alone.
        party_sources[guid]=p.positionEstimated==true and "client_written" or "received"
        local where=copy(p)
        paths[#paths+1]={a=where,b=where}
    end
    local function intersects(a,b,radius)
        if area and separation(a,b,area.anchor,area.anchor)<=(radius+area.radiusYards)^2 then return true end
        for _,path in ipairs(paths) do
            if separation(a,b,path.a,path.b)<=(radius+spec.laneWidthYards)^2 then return true end
        end
        return false
    end
    local function nearby_uncertainty(p,radius)
        local reach=(number(radius) and radius>0 and radius or 0)+
            setting(spec,"maxSampleSpeedYardsPerSecond",M.motion_tuning.max_sample_speed)*
            setting(spec,"lookaheadMs",M.motion_tuning.lookahead_ms)/1000
        return point(p) and intersects(p,p,reach)
    end
    local function recent_uncertainty(old,radius)
        return old and input.nowMs>=old.atMs and input.nowMs-old.atMs<=spec.freshnessMs and
            nearby_uncertainty(old,radius)
    end
    local risks,unknown={},false
    if type(obs.targets)~="table" then return result("hold","creature_observation_required",interrupted_memory()) end
    for guid,unit in pairs(obs.targets) do
        local old=prior.tracks[guid]
        local ordinary=input.requireOrdinaryOutOfCombatMotion==true and type(unit)=="table" and ordinary_out_of_combat(unit,input,guid,old) or nil
        if not record(old) then old=nil end
        if (input.engaged or {})[guid]==true then
            -- Combat chase and evade motion are not patrol observations.
        elseif input.requireOrdinaryOutOfCombatMotion==true and type(unit)=="table" and not ordinary then
            -- A leg's expiry removes its executable geometry, not the fact
            -- that this same local actor was observed roaming. Keep that
            -- identity ahead of stationary work while awaiting a new pose.
            local radius=(input.clearances or {})[guid]
            local sample=copy(unit)
            local retained=old and area and old.entry==unit.entry and old.exposed and
                (old.observedRoamer==true or type(old.pathIdentity)=="table") and
                unit.present==true and unit.mapKnown==true and (unit.mapId or 0)==(obs.mapId or 0) and
                unit.aliveKnown==true and unit.alive==true and unit.attackable==true and
                unit.factionTemplateHostileToSelf==true and out_of_combat(unit) and
                unit.positionKnown==true and unit.positionInferred~=true and unit.positionEstimated~=true and
                point(sample) and decimal(unit.positionRevision) and not newer(old.revision,unit.positionRevision) and
                (unit.positionRevision~=old.revision or distance(sample,old)==0) and
                number(radius) and radius>0 and distance(sample,area.anchor)<=(area.radiusYards+radius)^2
            if retained then
                local saved=interrupted(old)
                saved.observedRoamer=true
                memory.tracks[guid]=saved
                risks[guid]={positionRevision=unit.positionRevision,motionSource="previously_observed_ooc_roamer",
                    lastObservedRoamingAtMs=old.atMs,currentMotionKnown=false,requiresCurrentObservation=true}
            elseif old and not (unit.aliveKnown==true and unit.alive==false) then
                local saved=interrupted(old)
                saved.observedRoamer,saved.pathIdentity=nil,nil
                memory.tracks[guid]=saved
            end
        elseif decimal(guid) and type(unit)=="table" and unit.present==true and
           unit.mapKnown==true and (unit.mapId or 0)==(obs.mapId or 0) and
           unit.aliveKnown==true and unit.alive==true and unit.attackable==true and
           unit.factionTemplateHostileToSelf==true then
            local radius=(input.clearances or {})[guid]
            local age=tonumber(unit.positionAgeMs)
            local sample=copy(unit)
            local sameSample=old and old.entry==unit.entry and unit.positionRevision==old.revision and point(sample) and distance(sample,old)==0
            local fresh=unit.positionKnown==true and point(sample) and decimal(unit.positionRevision) and
                unit.positionInferred~=true and unit.positionEstimated~=true and
                uint(age) and (age<=spec.freshnessMs or ordinary~=nil) and age<=input.nowMs and uint(unit.entry) and unit.entry>0
            if sameSample and input.nowMs-old.atMs>spec.freshnessMs and not ordinary then fresh=false end
            local rejected=old and (old.entry~=unit.entry or
                decimal(unit.positionRevision) and (newer(old.revision,unit.positionRevision) or
                    old.revision==unit.positionRevision and point(sample) and distance(sample,old)~=0 or
                    newer(unit.positionRevision,old.revision) and uint(age) and input.nowMs-age<=old.atMs))
            if rejected then
                memory.tracks[guid]=interrupted(old)
                unknown=unknown or fresh and nearby_uncertainty(sample,radius) or recent_uncertainty(old,radius)
            elseif fresh then
                local current=sample
                current.revision,current.entry,current.atMs=unit.positionRevision,unit.entry,input.nowMs-age
                local same=old and old.entry==current.entry
                if sameSample then current.atMs=old.atMs end
                if ordinary then current.atMs=input.nowMs-ordinary.ageMs;current.pathIdentity=ordinary.pathIdentity end
                local newerSample=same and newer(current.revision,old.revision) and current.atMs>old.atMs
                local changed=newerSample and old.continuous and input.nowMs-old.atMs<=spec.freshnessMs
                local moved=changed and distance(current,old)>0
                local stop=changed and type(unit.trajectory)=="table" and unit.trajectory.known==true and unit.trajectory.stopped==true
                current.continuous=not old or newerSample or sameSample and old.continuous or false
                current.moving=motion_hint(unit) or same and old.moving or false
                current.exposed=old and old.exposed or false
                current.ambiguous=old and old.ambiguous or false
                if moved then current.moving=true end
                local knownRadius=number(radius) and radius>0
                if current.moving and not knownRadius and nearby_uncertainty(current,radius) then unknown=true end
                if current.moving and knownRadius then
                    if intersects(current,current,radius) then current.exposed=true
                    elseif moved and intersects(old,current,radius) then
                        -- The chord is a possible route, not an observed path.
                        current.ambiguous=true
                    end
                end
                if current.ambiguous and not current.exposed and nearby_uncertainty(current,radius) then unknown=true end
                if current.exposed then
                    if not knownRadius then unknown=unknown or nearby_uncertainty(current,radius)
                    elseif ordinary or moved or (sameSample or stop) and old.continuous and old.observedMotion==true then
                        risks[guid]={positionRevision=current.revision,previousPositionRevision=old and (moved and old.revision or old.previousRevision),motionSource=ordinary and "received_ordinary_path" or "distinct_received_poses"}
                    elseif nearby_uncertainty(current,radius) then unknown=true end
                end
                current.observedMotion=ordinary and true or moved or (sameSample or stop) and old.continuous and old.observedMotion==true or false
                current.observedRoamer=area and ordinary and current.exposed or same and old.observedRoamer or nil
                if current.moving and not current.observedMotion and nearby_uncertainty(current,radius) then unknown=true end
                current.previousRevision=moved and old.revision or same and old.previousRevision or nil
                memory.tracks[guid]=current
            elseif old then
                memory.tracks[guid]=interrupted(old)
                if (risk(old) or old.moving) and recent_uncertainty(old,radius) then unknown=true end
            end
        elseif type(unit)=="table" and unit.present==true and unit.mapKnown==true and
               (unit.mapId or 0)==(obs.mapId or 0) and motion_hint(unit) and
               (unit.factionTemplateHostileToSelf==nil or unit.factionTemplateHostileToSelf==true and unit.aliveKnown~=true) then
            if old then memory.tracks[guid]=interrupted(old) end
            local age=tonumber(unit.positionAgeMs)
            if unit.positionKnown==true and unit.positionInferred~=true and unit.positionEstimated~=true and
               decimal(unit.positionRevision) and uint(age) and age<=spec.freshnessMs and age<=input.nowMs and
               (not old or unit.positionRevision~=old.revision or input.nowMs-old.atMs<=spec.freshnessMs) and
               nearby_uncertainty(copy(unit),(input.clearances or {})[guid]) then unknown=true end
        elseif old and not (type(unit)=="table" and unit.present==true and unit.aliveKnown==true and unit.alive==false) then
            memory.tracks[guid]=interrupted(old)
            if (risk(old) or old.moving) and recent_uncertainty(old,(input.clearances or {})[guid]) then unknown=true end
        end
    end
    for guid,old in pairs(prior.tracks) do
        if record(old) and not (input.engaged or {})[guid] and not obs.targets[guid] then
            memory.tracks[guid]=interrupted(old)
            if (risk(old) or old.moving) and recent_uncertainty(old,(input.clearances or {})[guid]) then unknown=true end
        end
    end
    if input.inCombat==true then return result("current_encounter","observed_fight_or_control_survivor",memory) end
    if input.pending==true then return result("hold","existing_operation_pending",memory) end
    if obs.nearbyCreaturesComplete~=true or unknown then return result("hold","patrol_observation_incomplete",memory) end
    for _,row in ipairs(input.queue or {}) do
        if risks[row.targetGuid] and row.protected~=true and row.encounterScope=="future_pull" then
            return result("isolate_patrol","observed_roamer_visited_working_area",memory,row.targetGuid,risks[row.targetGuid])
        end
    end
    if next(risks) then return result("hold","patrol_has_no_unprotected_queue_candidate",memory) end
    return result("no_observed_patrol_conflict","current_working_area_observation",memory)
end
-- The same patrol module also keeps continuous received-pose evidence. This
-- runs at observation ingress, including while decisions are busy or fighting.
-- Linear projections below are predictions, never an observed route/pack.
track_scope=function(obs)
    if type(obs)~="table" or type(obs.sessionId)~="string" or obs.sessionId=="" or
       not decimal(obs.selfGuid) or not decimal(obs.visitId) or not uint(obs.mapId or 0) then return end
    local g=(obs.party or {}).group or {}
    return obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..tostring(obs.mapId or 0)..":"..
        (g.known==true and tostring(g.groupGuid) or "group_unknown")
end
local function stopped(unit)
    return unit.movementKnown==true and unit.moving~=true or
        type(unit.trajectory)=="table" and unit.trajectory.known==true and unit.trajectory.stopped==true
end
-- MONSTER_MOVE reports the whole finite linear path, with quarter-yard
-- compressed intermediate vertices. Advance along its received geometry by
-- length/duration. This is an estimate (including receipt-time and packing
-- uncertainty), never a refreshed position observation or an unseen next leg.
local path_cache_scope,path_cache=nil,{}
same_path=function(a,b)
    if type(a)~="table" or type(b)~="table" or a.duration~=b.duration or a.flags~=b.flags or a.nodes~=b.nodes or
       type(a.points)~="table" or type(b.points)~="table" or #a.points~=#b.points then return false end
    for i,p in ipairs(a.points) do
        local q=b.points[i]
        if type(p)~="table" or type(q)~="table" or axis(p.x)~=axis(q.x) or axis(p.y)~=axis(q.y) or axis(p.z)~=axis(q.z) then return false end
    end
    return true
end
received_path=function(unit,now,observed_at,horizon,spec,reference_epoch,guid)
    local t=unit and unit.trajectory
    if type(t)~="table" or t.known~=true or t.linearPathKnown~=true or t.stopped==true or
       t.cyclic==true or t.transportRelative==true or t.destinationKnown~=true or
       type(t.linearPath)~="table" or not uint(t.nodeCount) or t.nodeCount<1 or t.nodeCount>4096 or
       #t.linearPath~=t.nodeCount+1 or not uint(now) or not uint(observed_at) or now<observed_at or
       unit.present~=true or unit.aliveKnown~=true or unit.alive~=true or unit.positionKnown~=true or
       unit.positionInferred==true or unit.positionEstimated==true or not decimal(unit.positionRevision) then return end
    -- The producer qualifies only ordinary linear geometry. Do not accept a
    -- contradictory mode word merely because a caller copied its known bit.
    local flags=t.flags or 0
    if not uint(flags) then return end
    for _,bit in ipairs({0x1000,0x4000,0x08000000}) do
        if math.floor(flags/bit)%2==1 then flags=flags-bit end
    end
    if flags~=0 then return end
    local duration,age,pose_age=tonumber(t.durationMs),tonumber(t.ageMs or 0),tonumber(unit.positionAgeMs)
    if not uint(duration) or duration<1 or not uint(age) or not uint(pose_age) or
       math.abs(age-pose_age)>2 or age>observed_at then return end
    local epoch=observed_at-age
    if reference_epoch~=nil then
        if not uint(reference_epoch) or reference_epoch>now then return end
        epoch=reference_epoch
    end
    local elapsed=now-epoch
    if elapsed>=duration then return end
    local identity={duration=duration,flags=t.flags or 0,nodes=t.nodeCount,points=t.linearPath}
    local cached=guid and path_cache[guid]
    local points,lengths,total
    if cached and cached.revision==unit.positionRevision and same_path(cached.identity,identity) then
        points,lengths,total,identity=cached.points,cached.lengths,cached.total,cached.identity
    else
        local raw={}
        points={}
        for i,p in ipairs(t.linearPath) do
            local v=type(p)=="table" and copy(p) or nil
            if not point(v) then return end
            raw[i]=v
            local n=#points
            if n>0 and distance(points[n],v)==0 then
                -- Duplicate vertices have no length or turn.
            elseif n>1 then
                local a,b=subtract(points[n],points[n-1]),subtract(v,points[n])
                local cross=(a.y*b.z-a.z*b.y)^2+(a.z*b.x-a.x*b.z)^2+(a.x*b.y-a.y*b.x)^2
                if cross==0 and dot(a,b)>=0 then points[n]=v else points[n+1]=v end
            else points[n+1]=v end
        end
        lengths,total={},0
        for i=2,#points do lengths[i]=math.sqrt(distance(points[i-1],points[i]));total=total+lengths[i] end
        identity.points=raw
        if guid then path_cache[guid]={revision=unit.positionRevision,identity=identity,points=points,lengths=lengths,total=total} end
    end
    local dest={x=axis(t.destinationX),y=axis(t.destinationY),z=axis(t.destinationZ)}
    if not point(copy(unit)) or not point(dest) or distance(points[1],copy(unit))>.00000001 or
       distance(points[#points],dest)>.00000001 or total<=0 or
       total/(duration/1000)>setting(spec,"maxSampleSpeedYardsPerSecond",M.motion_tuning.max_sample_speed) then return end
    local limit=math.min(horizon,(duration-elapsed)/1000)
    local segments,current,velocity={},nil,nil
    local begin=0
    for i=2,#points do
        local finish=begin+lengths[i]/total*duration
        if lengths[i]>0 and finish>elapsed and begin<elapsed+limit*1000 then
            local a,b=math.max(begin,elapsed),math.min(finish,elapsed+limit*1000)
            local delta=subtract(points[i],points[i-1])
            local function at(ms)
                local u=(ms-begin)/(finish-begin)
                return {x=points[i-1].x+delta.x*u,y=points[i-1].y+delta.y*u,z=points[i-1].z+delta.z*u}
            end
            local speed=total*1000/duration
            local v={x=delta.x/lengths[i]*speed,y=delta.y/lengths[i]*speed,z=delta.z/lengths[i]*speed}
            local from,to=at(a),at(b)
            if not current then current,velocity=copy(from),v end
            local previous=segments[#segments]
            if previous and distance(previous.velocity,v)==0 and distance(previous.to,from)==0 then
                -- Redundant collinear vertices do not create extra forecast
                -- turns. Preserve every actual change of direction exactly.
                previous.to,previous.endSeconds=to,(b-elapsed)/1000
            else
                segments[#segments+1]={from=from,to=to,velocity=v,startSeconds=(a-elapsed)/1000,endSeconds=(b-elapsed)/1000}
            end
        end
        begin=finish
    end
    if not current then return end
    current.velocity,current.horizon,current.ageMs=velocity,limit,elapsed
    current.segments,current.basis=segments,"received_linear_path_estimate"
    current.pathIdentity=identity
    return current
end
function M.observe(input)
    local obs,now,spec=input.observation,input.nowMs,input.specification
    local key=track_scope(obs)
    if path_cache_scope~=key then path_cache_scope,path_cache=key,{} end
    local previous=input.memory
    if type(previous)=="table" and previous.scope==key and uint(previous.nowMs) and uint(now) and
       previous.nowMs>now and type(previous.entities)=="table" then
        local interrupted={scope=key,nowMs=previous.nowMs,sequence=input.sequence,entities={}}
        for id,old in pairs(previous.entities) do
            local row={};for k,v in pairs(old) do row[k]=v end
            row.fresh,row.continuous,row.velocity,row.reason=false,false,nil,"ingress_clock_regressed"
            interrupted.entities[id]=row
        end
        return interrupted
    end
    if type(previous)~="table" or previous.scope~=key or not uint(previous.nowMs) or
       not uint(now) or previous.nowMs>now or type(previous.entities)~="table" then previous={entities={}} end
    local memory={scope=key,nowMs=uint(now) and now or nil,sequence=input.sequence,entities={}}
    local fresh=setting(spec,"freshnessMs",M.motion_tuning.freshness_ms)
    local speed_limit=setting(spec,"maxSampleSpeedYardsPerSecond",M.motion_tuning.max_sample_speed)
    local seen={}
    local function observe(guid,unit,kind)
        if not decimal(guid) or type(unit)~="table" then return end
        seen[guid]=true
        local old=previous.entities[guid]
        local row={guid=guid,kind=kind,entry=unit.entry or 0,fresh=false,direction="unknown"}
        local function gap(reason)
            if type(old)=="table" then for k,v in pairs(old) do row[k]=v end end
            row.fresh,row.continuous,row.velocity,row.reason=false,false,nil,reason
            memory.entities[guid]=row
        end
        if not key or not uint(now) then gap("ingress_clock_or_scope_unknown");return end
        local age=tonumber(unit.positionAgeMs)
        local stationary=stopped(unit)
        local advertised=kind=="creature" and received_path(unit,now,now,
            setting(spec,"lookaheadMs",M.motion_tuning.lookahead_ms)/1000,spec,nil,guid)
        local own_written=kind=="player" and guid==obs.selfGuid and unit.positionEstimated==true and
            unit.movementKnown==true and (obs.navigation or {}).motionUnconfirmed~=true
        local write_revision=own_written and decimal(unit.writtenPositionRevision) and unit.writtenPositionRevision or nil
        if unit.present~=true or unit.aliveKnown~=true or unit.alive~=true or unit.mapKnown~=true or
           (unit.mapId or 0)~=(obs.mapId or 0) or unit.positionKnown~=true or unit.positionInferred==true or
           unit.positionEstimated==true and not own_written or not decimal(unit.positionRevision) or
           not uint(age) or (age>fresh or age>now) and not stationary and not advertised or kind=="player" and unit.positionAgeKnown~=true or
           not point(copy(unit)) then gap("pose_unavailable_or_stale");return end
        local p=copy(unit)
        local at=now-age
        if type(old)=="table" and old.kind==kind and old.entry==row.entry and decimal(old.revision) and number(old.atMs) then
            if newer(old.revision or "0",unit.positionRevision) then gap("pose_revision_reused_or_regressed");return end
            if old.provenance=="client_written" and not own_written and not newer(unit.positionRevision,old.revision) then
                -- Loss of Actions' written-pose enrichment exposes the old
                -- World baseline. It is not a new received location.
                gap("received_baseline_not_newer_than_written");return
            end
            local same_source=(old.provenance=="client_written")==own_written and
                not (own_written and write_revision and not decimal(old.writeRevision))
            local advanced_write=own_written and same_source and write_revision and decimal(old.writeRevision) and
                newer(write_revision,old.writeRevision) and old.revision==unit.positionRevision
            if own_written and same_source and decimal(old.writeRevision) and
               (not write_revision or newer(old.writeRevision,write_revision)) then gap("written_pose_revision_unknown_or_regressed");return end
            if same_source and old.revision==unit.positionRevision and not advanced_write and distance(p,old)~=0 then
                gap("pose_revision_reused_or_regressed");return
            end
            if not same_source or own_written and old.revision~=unit.positionRevision then
                -- A received baseline change is a new reference, not another
                -- point in the same sequence of locally written inputs.
                old=nil
            elseif old.revision==unit.positionRevision and not advanced_write then
                if advertised then
                    if old.pathReference and not same_path(old.pathIdentity,advertised.pathIdentity) or not received_path(unit,now,now,
                        setting(spec,"lookaheadMs",M.motion_tuning.lookahead_ms)/1000,spec,old.atMs,guid) then
                        gap("received_path_changed_or_expired");return
                    end
                    -- An active reported path is independent of finite-
                    -- difference continuity. Preserve the original raw epoch.
                    for k,v in pairs(old) do row[k]=v end
                    row.provenance,row.reportedPoseAgeMs="received",age
                    row.pathReference,row.pathIdentity=true,advertised.pathIdentity
                    row.fresh=age<=fresh and age<=now
                    if not row.fresh then row.continuous=false;row.velocity=nil end
                    memory.entities[guid]=row;return
                end
                if stationary then
                    for k,v in pairs(old) do row[k]=v end
                    -- A current stopped witness keeps the reference usable,
                    -- without changing the original received-pose timestamp.
                    row.velocity={x=0,y=0,z=0};row.velocitySource="observed_stopped"
                    row.stationaryReference,row.referenceAtMs,row.reportedPoseAgeMs=true,now,age
                    row.fresh,row.continuous,row.reason=true,true,nil
                    memory.entities[guid]=row;return
                end
                if now-(old.atMs or 0)>fresh or old.continuous~=true or old.stationaryReference then gap("reused_pose_cannot_restore_continuity");return end
                for k,v in pairs(old) do row[k]=v end
                row.fresh=true;row.reason=nil;memory.entities[guid]=row;return
            end
            if old and at<=(old.atMs or 0) then gap("pose_sample_time_not_newer");return end
        else old=nil end
        row.x,row.y,row.z=p.x,p.y,p.z
        row.revision,row.atMs,row.fresh=unit.positionRevision,at,age<=fresh or stationary
        row.continuous=row.fresh
        row.writeRevision=write_revision
        row.provenance=own_written and "client_written" or "received"
        row.reason=advertised and "received_path_reference" or "first_pose";row.reportedPoseAgeMs=age
        if advertised then row.pathReference,row.pathIdentity=true,advertised.pathIdentity end
        local oldAt=old and (old.stationaryReference and old.referenceAtMs or old.atMs)
        if row.fresh and old and old.continuous==true and number(oldAt) and at>oldAt and now-oldAt<=fresh then
            local dt=(at-oldAt)/1000
            local delta=subtract(p,old)
            local speed=math.sqrt(dot(delta,delta))/dt
            if speed<=speed_limit then
                row.velocity={x=delta.x/dt,y=delta.y/dt,z=delta.z/dt}
                row.previousRevision,row.deltaMs=old.revision,at-oldAt
                row.reason=nil;row.velocitySource="finite_difference"
            else row.reason="displacement_outside_sample_speed_bound" end
        elseif old then row.reason="observation_gap" end
        if advertised then row.measuredVelocity=row.velocity end
        if stationary then
            row.measuredVelocity=row.velocity
            row.velocity={x=0,y=0,z=0};row.velocitySource="observed_stopped"
            row.stationaryReference,row.referenceAtMs=true,now
        end
        memory.entities[guid]=row
    end
    for id,p in pairs(type(obs)=="table" and obs.players or {}) do observe(id,p,"player") end
    for id,p in pairs(type(obs)=="table" and obs.targets or {}) do observe(id,p,"creature") end
    for id in pairs(seen) do
        local row=memory.entities[id]
        if row then row.unseenSinceMs=nil end
    end
    local retention=setting(spec,"unseenRetentionMs",M.motion_tuning.unseen_retention_ms)
    local cap=type(spec)=="table" and uint(spec.maxUnseenRows) and spec.maxUnseenRows or M.motion_tuning.max_unseen_rows
    local unseen,count={},0
    for id,old in pairs(previous.entities) do
        if not seen[id] then
            path_cache[id]=nil
            local row={}
            for k,v in pairs(old) do row[k]=v end
            row.fresh,row.continuous,row.velocity,row.reason=false,false,nil,"entity_observation_gap"
            if not uint(row.unseenSinceMs) or row.unseenSinceMs>now then row.unseenSinceMs=now end
            local last=uint(row.atMs) and row.atMs<=now and row.atMs or nil
            if uint(row.referenceAtMs) and row.referenceAtMs<=now and (not last or row.referenceAtMs>last) then last=row.referenceAtMs end
            last=last or row.unseenSinceMs
            if now-last<=retention then
                memory.entities[id]=row
                unseen[id]=last;count=count+1
            end
        end
    end
    while count>cap do
        local oldest
        for id,last in pairs(unseen) do
            if not oldest or last<unseen[oldest] or last==unseen[oldest] and newer(oldest,id) then oldest=id end
        end
        unseen[oldest],memory.entities[oldest]=nil,nil;count=count-1
    end
    return memory
end
local function current_reference(row,now,fresh)
    local at=row and (row.stationaryReference and row.referenceAtMs or row.atMs)
    return row and row.fresh==true and uint(now) and number(at) and now>=at and now-at<=fresh
end
local function unknown_reach(row,now,radius,spec,horizon)
    if not number(radius) or not uint(now) or not number(row.atMs) or now<row.atMs then return end
    return radius+setting(spec,"maxSampleSpeedYardsPerSecond",M.motion_tuning.max_sample_speed)*
        ((now-row.atMs)/1000+horizon)
end
-- Geometry at decision time is a prediction, never a newer received pose.
-- Each actor advances from its own reference time; neither memory nor the
-- observation's XYZ, age or revision is changed. Freshness bounds the age
-- advance, while lookahead separately bounds the future comparison.
local function predicted_current(row,unit,now,observed_at,fresh,horizon,spec,map_id)
    if row.pathReference and row.kind=="creature" and unit and unit.mapKnown==true and
       (unit.mapId or 0)==map_id and
       row.revision==unit.positionRevision and point(row) and distance(row,copy(unit))==0 then
        local path=received_path(unit,now,observed_at,horizon,spec,row.atMs,row.guid)
        if path and same_path(path.pathIdentity,row.pathIdentity) then path.guid=row.guid;return path end
        return nil,"received_path_unavailable_or_expired"
    end
    if not current_reference(row,now,fresh) or not point(row.velocity) then return nil,"velocity_unavailable" end
    local at=row.stationaryReference and row.referenceAtMs or row.atMs
    local age=now-at
    local limit=horizon
    local trajectory=unit and unit.trajectory
    if not row.stationaryReference and type(trajectory)=="table" and trajectory.known==true then
        local duration=tonumber(trajectory.durationMs)
        local trajectory_age=tonumber(trajectory.ageMs or 0)
        if not uint(duration) or duration==0 or not uint(trajectory_age) or not uint(observed_at) or now<observed_at or
           trajectory.cyclic==true or trajectory.transportRelative==true then return nil,"trajectory_unavailable" end
        trajectory_age=trajectory_age+now-observed_at
        if trajectory_age>=duration then return nil,"trajectory_expired" end
        local destination={x=axis(trajectory.destinationX),y=axis(trajectory.destinationY),z=axis(trajectory.destinationZ)}
        if trajectory.destinationKnown~=true or not point(destination) or math.abs(trajectory_age-age)>2 then
            return nil,"trajectory_pose_epoch_unknown"
        end
        local delta=subtract(destination,row)
        local seconds=duration/1000
        local velocity={x=delta.x/seconds,y=delta.y/seconds,z=delta.z/seconds}
        -- A new leg can turn or change speed. Its chord does not prove a path,
        -- but a >10% vector disagreement cannot validate the previous trend.
        if dot(velocity,velocity)==0 or distance(velocity,row.velocity)>.01*dot(velocity,velocity) then
            return nil,"trajectory_disagrees_with_measured_velocity"
        end
        limit=math.min(limit,(duration-trajectory_age)/1000)
    end
    local seconds=age/1000
    return {guid=row.guid,x=row.x+row.velocity.x*seconds,y=row.y+row.velocity.y*seconds,z=row.z+row.velocity.z*seconds,
        velocity=row.velocity,ageMs=age,horizon=limit,
        basis=row.stationaryReference and "observed_stopped_reference" or "constant_measured_velocity"}
end
local function relative_linear_motion(entity,party,radius,horizon)
    if not entity.velocity or not party.velocity then return end
    local r,v=subtract(entity,party),subtract(entity.velocity,party.velocity)
    local d2,a,b=dot(r,r),dot(v,v),dot(r,v)
    local d=math.sqrt(d2)
    local t=a>0 and math.max(0,math.min(horizon,-b/a)) or 0
    local closest={x=r.x+v.x*t,y=r.y+v.y*t,z=r.z+v.z*t}
    local direction=a<.000001 and "stationary" or b<-.000001 and "approaching" or b>.000001 and "receding" or "crossing"
    local out={direction=direction,relativeVelocity=v,distanceYards=d,closingYardsPerSecond=d>0 and -b/d or 0,
        timeToClosestMs=t*1000,closestDistanceYards=math.sqrt(dot(closest,closest)),relativeToGuid=party.guid}
    if number(radius) and radius>0 then
        out.dangerRadiusYards=radius
        if d2<=radius*radius then out.timeToDangerMs=0
        elseif a>0 and b<0 then
            local disc=b*b-a*(d2-radius*radius)
            if disc>=0 then
                local entry=(-b-math.sqrt(disc))/a
                if entry>=0 and entry<=horizon then out.timeToDangerMs=entry*1000 end
            end
        end
    end
    return out
end
local function prediction_segments(p)
    return p.segments or {{from=copy(p),to={x=p.x+p.velocity.x*p.horizon,y=p.y+p.velocity.y*p.horizon,z=p.z+p.velocity.z*p.horizon},
        velocity=p.velocity,startSeconds=0,endSeconds=p.horizon}}
end
local function relative_motion(entity,party,radius,horizon)
    local best,initial,danger
    for _,a in ipairs(prediction_segments(entity)) do
        for _,b in ipairs(prediction_segments(party)) do
            local start,finish=math.max(a.startSeconds,b.startSeconds),math.min(a.endSeconds,b.endSeconds,horizon)
            if finish>start then
                local function advance(s)
                    local dt=start-s.startSeconds
                    return {guid=s.guid,x=s.from.x+s.velocity.x*dt,y=s.from.y+s.velocity.y*dt,z=s.from.z+s.velocity.z*dt,velocity=s.velocity}
                end
                local pa,pb=advance(a),advance(b);pb.guid=party.guid
                local relative=relative_linear_motion(pa,pb,radius,finish-start)
                if relative then
                    if not initial then initial=relative end
                    relative.timeToClosestMs=relative.timeToClosestMs+start*1000
                    if relative.timeToDangerMs~=nil then
                        local when=relative.timeToDangerMs+start*1000
                        if not danger or when<danger then danger=when end
                    end
                    if not best or relative.closestDistanceYards<best.closestDistanceYards then best=relative end
                end
            end
        end
    end
    if best then
        best.direction,best.distanceYards,best.closingYardsPerSecond=initial.direction,initial.distanceYards,initial.closingYardsPerSecond
        best.relativeVelocity=initial.relativeVelocity
        best.timeToDangerMs=danger
    end
    return best
end
function M.monitor(input)
    local obs,spec,memory=input.observation,input.specification,input.memory
    local out={phase="observing",entities={},threats={},holdNewPull=false,gameEffectClaimed=false,
        observationSequence=input.sequence,prediction="received finite linear path or measured velocity advanced to decision time; estimated motion, bounded horizon"}
    local key=track_scope(obs)
    if not key or type(memory)~="table" or memory.scope~=key or type(memory.entities)~="table" then
        out.phase="unknown";out.reason="motion_scope_unknown";return out
    end
    local now=input.nowMs
    local fresh=setting(spec,"freshnessMs",M.motion_tuning.freshness_ms)
    local horizon=setting(spec,"lookaheadMs",M.motion_tuning.lookahead_ms)/1000
    out.lookaheadMs=horizon*1000
    out.predictionAtMonotonicMs=now
    local group=(obs.party or {}).group or {}
    local members={}
    for _,m in ipairs(group.members or {}) do if m.online==true and decimal(m.guid) then members[m.guid]=true end end
    if group.known~=true or group.inGroup~=true or not members[obs.selfGuid] then out.phase="unknown";out.reason="party_context_unknown" end
    local function current(row) return current_reference(row,now,fresh) end
    local predictions,reasons={},{}
    for id,row in pairs(memory.entities) do
        local unit=(row.kind=="player" and obs.players or obs.targets or {})[id]
        predictions[id],reasons[id]=predicted_current(row,unit,now,memory.nowMs,fresh,horizon,spec,obs.mapId or 0)
    end
    for id,row in pairs(memory.entities) do
        local e={guid=id,kind=row.kind,entry=row.entry,positionRevision=row.revision,previousPositionRevision=row.previousRevision,
            writtenPositionRevision=row.writeRevision,
            sampleAtMonotonicMs=row.atMs,deltaMs=row.deltaMs,velocity=row.velocity,velocitySource=row.velocitySource,
            poseProvenance=row.provenance,direction="unknown",reason=row.reason,
            fresh=number(row.atMs) and uint(now) and now-row.atMs<=fresh or false,
            referenceUsable=current(row),stationaryReference=row.stationaryReference,
            poseAgeMs=number(row.atMs) and uint(now) and now-row.atMs or nil,
            reportedPoseAgeMs=row.reportedPoseAgeMs,referenceObservedAtMs=row.referenceAtMs,
            measuredVelocity=row.measuredVelocity,engaged=(input.engaged or {})[id]==true,
            observedPosition=point(row) and copy(row) or nil,gameEffectClaimed=false}
        local unit=(row.kind=="player" and obs.players or obs.targets or {})[id]
        local predicted=predictions[id]
        if current(row) and not predicted then e.reason=reasons[id] or e.reason end
        if predicted then
            e.referenceUsable=true
            e.velocity,e.velocitySource=predicted.velocity,predicted.basis=="received_linear_path_estimate" and "received_path_derivative" or row.velocitySource
            e.predictedSegments=prediction_segments(predicted)
            e.predictedCurrentPosition=copy(predicted)
            e.predictionAtMonotonicMs,e.predictionAgeMs=now,predicted.ageMs
            e.predictionBasis,e.predictionHorizonMs=predicted.basis,predicted.horizon*1000
            local best
            for member in pairs(members) do
                local p=predictions[member]
                if member~=id and p then
                    local relative=relative_motion(predicted,p,(input.clearances or {})[id],math.min(predicted.horizon,p.horizon))
                    if relative and (not best or relative.timeToDangerMs and not best.timeToDangerMs or
                       relative.timeToDangerMs and best.timeToDangerMs and relative.timeToDangerMs<best.timeToDangerMs or
                       relative.timeToDangerMs==best.timeToDangerMs and relative.closestDistanceYards<best.closestDistanceYards) then best=relative end
                end
            end
            if best then for k,v in pairs(best) do e[k]=v end;e.reason=nil end
            -- An enemy player (encounter-players admits it to targets with
            -- player=true) is fought, never a patrol that holds a new pull.
            if row.kind=="creature" and unit and unit.present==true and unit.alive==true and unit.attackable==true and
               unit.factionTemplateHostileToSelf==true and unit.player~=true and not e.engaged then
                if e.timeToDangerMs~=nil then out.holdNewPull=true;out.threats[#out.threats+1]=e end
                if spec and point(spec.laneStart) and point(spec.laneEnd) and predicted.velocity and number((input.clearances or {})[id]) then
                    local width=number(spec.laneWidthYards) and spec.laneWidthYards or 0
                    for _,segment in ipairs(e.predictedSegments) do
                        local d=math.sqrt(separation(segment.from,segment.to,spec.laneStart,spec.laneEnd))
                        e.projectedLaneDistanceYards=math.min(e.projectedLaneDistanceYards or math.huge,d)
                    end
                    if e.projectedLaneDistanceYards<=(input.clearances[id]+width) then
                        e.projectedLaneConflict=true;out.holdNewPull=true
                        if e.timeToDangerMs==nil then out.threats[#out.threats+1]=e end
                    end
                end
            end
        end
        -- A cached movement flag cannot make an expired pose spatially current.
        -- Keep its unknown evidence above, but require a usable source position.
        if row.kind=="creature" and unit and unit.present==true and unit.alive==true and unit.attackable==true and
           unit.factionTemplateHostileToSelf==true and unit.player~=true and not e.engaged and e.direction=="unknown" and current(row) and motion_hint(unit) and
           unit.positionKnown==true and unit.positionInferred~=true and unit.positionEstimated~=true and point(copy(unit)) then
            local radius=(input.clearances or {})[id]
            if number(radius) then
                local reach=unknown_reach(row,now,radius,spec,horizon)
                for member in pairs(members) do
                    local p=predictions[member]
                    if p and reach and distance(row,p)<=reach*reach then
                        e.predictionUnknown=true;out.holdNewPull=true
                    end
                end
            end
        end
        out.entities[id]=e
    end
    return out
end
-- Select only among explicitly authored cleared local tank anchors. A straight
-- short step must remain inside the same convex cleared circle; this is not a
-- discovered route, a safe-room inference, or a permission to attack a patrol.
function M.spatial(input)
    local obs,spec,monitor,memory=input.observation,input.specification,input.monitor,input.memory
    local out={phase="not_requested",gameEffectClaimed=false}
    if type(spec)~="table" or type(spec.tankAnchors)~="table" then return out end
    local key=scope(obs,spec)
    if not key or obs.selfGuid~=spec.leaderGuid then out.phase="hold";out.reason="authored_tank_scope_required";return out end
    if type(monitor)~="table" or #monitor.threats==0 then out.reason="no_projected_patrol_conflict";return out end
    if obs.nearbyCreaturesComplete~=true then out.phase="hold";out.reason="creature_coverage_unknown";return out end
    local self=monitor.entities[obs.selfGuid] and monitor.entities[obs.selfGuid].predictedCurrentPosition
    if not point(self) then out.phase="hold";out.reason="tank_pose_unknown";return out end
    local horizon=monitor.lookaheadMs/1000
    local function score(p,check_path)
        local least
        for id,e in pairs(monitor.entities) do
            local unit=(obs.targets or {})[id]
            -- Stale/invalid mover positions stay in telemetry, not geometry.
            if unit and unit.present==true and unit.alive==true and unit.attackable==true and
               unit.factionTemplateHostileToSelf==true and not e.engaged and e.referenceUsable then
                local tracked=memory.entities[id]
                local radius=(input.clearances or {})[id]
                if not number(radius) then return end
                local from,projected,sweeps
                if point(e.predictedCurrentPosition) and number(e.predictionHorizonMs) then
                    from=e.predictedCurrentPosition
                    sweeps=e.predictedSegments
                elseif tracked.velocity then
                    -- Current trajectory rejected the old trend. Do not turn
                    -- that failure into clearance from its old source point.
                    return
                elseif unit.positionKnown==true and unit.positionInferred~=true and unit.positionEstimated~=true and point(copy(unit)) then
                    from=tracked;projected=from
                    -- Cached stationary/CREATE geometry is not a measured
                    -- velocity. Only a locally relevant unknown mover vetoes
                    -- the anchor, rather than every distant visible creature.
                    local reach=unknown_reach(tracked,monitor.predictionAtMonotonicMs,radius,spec,horizon)
                    if motion_hint(unit) and (not reach or separation(self,p,from,from)<=reach*reach) then return end
                else return end
                sweeps=sweeps or {{from=from,to=projected}}
                for _,segment in ipairs(sweeps) do
                    if check_path then
                        -- Keep every reported turn, not its endpoint chord.
                        -- Do not enter danger or deepen existing exposure.
                        local minimum=math.min(separation(self,self,segment.from,segment.to),radius*radius)
                        if separation(self,p,segment.from,segment.to)+.000001<minimum then return end
                    end
                    local clearance=math.sqrt(separation(p,p,segment.from,segment.to))-radius
                    if not least or clearance<least then least=clearance end
                end
            end
        end
        return least
    end
    local baseline=score(self)
    if not baseline then out.phase="hold";out.reason="patrol_geometry_unknown";return out end
    local tether=setting(spec,"partyTetherYards",M.motion_tuning.party_tether_yards)
    local best,best_score
    for _,anchor in ipairs(spec.tankAnchors) do
        local cleared=false
        if point(anchor) and math.abs(anchor.z-self.z)<=1 then
            for _,area in ipairs(spec.clearedAreas or {}) do
                if point(area.center) and number(area.radiusYards) and area.radiusYards>0 and
                   distance(self,area.center)<=area.radiusYards^2 and distance(anchor,area.center)<=area.radiusYards^2 then cleared=true end
            end
        end
        if cleared then
            local together=true
            for _,member in ipairs(((obs.party or {}).group or {}).members or {}) do
                local p=monitor.entities[member.guid] and monitor.entities[member.guid].predictedCurrentPosition
                local evidence=monitor.entities[member.guid]
                if member.online~=true or not p or not evidence or not evidence.referenceUsable or distance(anchor,p)>tether*tether then together=false end
            end
            local value=together and score(anchor,true)
            if value and value>baseline and (not best_score or value>best_score) then best,best_score=anchor,value end
        end
    end
    if not best then out.phase="hold";out.reason="no_better_authored_cleared_anchor";return out end
    out.phase,out.reason,out.anchor="reposition","greater_projected_patrol_clearance",copy(best)
    out.currentClearanceYards,out.anchorClearanceYards=baseline,best_score
    out.partyTetherYards=tether
    out.clearanceIsPrediction=true;out.predictionAtMonotonicMs=monitor.predictionAtMonotonicMs
    return out
end
return M
