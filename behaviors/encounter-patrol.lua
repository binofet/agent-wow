-- Patrol-first guidance for an explicitly inspected working area. This does
-- not infer a spawn group, a repeating route, or an unseen future position.
-- Execution uses the existing queue, wait_for_pull and pull_back tasks.
local M={}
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
function M.decide(input)
    if type(input)~="table" then return {plan={phase="hold",reason="current_observation_required",gameEffectClaimed=false}} end
    local obs,spec=input.observation,input.specification
    local party_sources
    local function result(phase,reason,memory,target,evidence)
        if spec~=nil and input.inCombat==true then
            phase,reason,target,evidence="current_encounter","observed_fight_or_control_survivor",nil,nil
        end
        return {plan={phase=phase,reason=reason,targetGuid=target,evidence=evidence,
            observationSequence=input.sequence,partyPoseSources=party_sources,gameEffectClaimed=false},memory=memory}
    end
    if spec==nil then return result("disabled","working_area_not_authored") end
    if type(obs)~="table" or not uint(input.nowMs) then return result("hold","current_observation_required") end
    local key,members=scope(obs,spec)
    if not key then return result("hold","patrol_scope_changed_or_unknown") end
    if input.engaged~=nil and type(input.engaged)~="table" then return result("hold","engagement_observation_required") end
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
        for _,path in ipairs(paths) do
            if separation(a,b,path.a,path.b)<=(radius+spec.laneWidthYards)^2 then return true end
        end
        return false
    end
    local risks,unknown={},false
    if type(obs.targets)~="table" then return result("hold","creature_observation_required",interrupted_memory()) end
    for guid,unit in pairs(obs.targets) do
        local old=prior.tracks[guid]
        if not record(old) then old=nil end
        if (input.engaged or {})[guid]==true then
            -- Combat chase and evade motion are not patrol observations.
        elseif decimal(guid) and type(unit)=="table" and unit.present==true and
           unit.mapKnown==true and (unit.mapId or 0)==(obs.mapId or 0) and
           unit.aliveKnown==true and unit.alive==true and unit.attackable==true and
           unit.factionTemplateHostileToSelf==true then
            local radius=(input.clearances or {})[guid]
            local age=tonumber(unit.positionAgeMs)
            local sample=copy(unit)
            local sameSample=old and old.entry==unit.entry and unit.positionRevision==old.revision and point(sample) and distance(sample,old)==0
            local fresh=unit.positionKnown==true and point(sample) and decimal(unit.positionRevision) and
                uint(age) and age<=spec.freshnessMs and age<=input.nowMs and uint(unit.entry) and unit.entry>0
            if sameSample and input.nowMs-old.atMs>spec.freshnessMs then fresh=false end
            local rejected=old and (old.entry~=unit.entry or
                decimal(unit.positionRevision) and (newer(old.revision,unit.positionRevision) or
                    old.revision==unit.positionRevision and point(sample) and distance(sample,old)~=0 or
                    newer(unit.positionRevision,old.revision) and uint(age) and input.nowMs-age<=old.atMs))
            if rejected then
                memory.tracks[guid]=interrupted(old);unknown=true
            elseif fresh then
                local current=sample
                current.revision,current.entry,current.atMs=unit.positionRevision,unit.entry,input.nowMs-age
                local same=old and old.entry==current.entry
                if sameSample then current.atMs=old.atMs end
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
                if current.moving and not knownRadius then unknown=true end
                if current.moving and knownRadius then
                    if intersects(current,current,radius) then current.exposed=true
                    elseif moved and intersects(old,current,radius) then
                        -- The chord is a possible route, not an observed path.
                        current.ambiguous=true
                    end
                end
                if current.ambiguous and not current.exposed then unknown=true end
                if current.exposed then
                    if not knownRadius then unknown=true
                    elseif moved or (sameSample or stop) and old.continuous and old.observedMotion==true then
                        risks[guid]={positionRevision=current.revision,previousPositionRevision=moved and old.revision or old.previousRevision}
                    else unknown=true end
                end
                current.observedMotion=moved or (sameSample or stop) and old.continuous and old.observedMotion==true or false
                if current.moving and not current.observedMotion then unknown=true end
                current.previousRevision=moved and old.revision or same and old.previousRevision or nil
                memory.tracks[guid]=current
            elseif old then
                memory.tracks[guid]=interrupted(old)
                if risk(old) or old.moving then unknown=true end
            elseif motion_hint(unit) then unknown=true end
        elseif type(unit)=="table" and unit.present==true and unit.mapKnown==true and
               (unit.mapId or 0)==(obs.mapId or 0) and motion_hint(unit) and
               (unit.factionTemplateHostileToSelf==nil or unit.factionTemplateHostileToSelf==true and unit.aliveKnown~=true) then
            if old then memory.tracks[guid]=interrupted(old) end
            unknown=true
        elseif old and not (type(unit)=="table" and unit.present==true and unit.aliveKnown==true and unit.alive==false) then
            memory.tracks[guid]=interrupted(old)
            if risk(old) or old.moving then unknown=true end
        end
    end
    for guid,old in pairs(prior.tracks) do
        if record(old) and not (input.engaged or {})[guid] and not obs.targets[guid] then
            memory.tracks[guid]=interrupted(old)
            if risk(old) or old.moving then unknown=true end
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
return M
