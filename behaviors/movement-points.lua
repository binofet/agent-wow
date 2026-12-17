-- Data adapter and ordinary safe-yield priority. Actors own the provider's
-- effect rules/history; native code owns collision/ground and actual packets.
local M={}
local function number(v) return type(v)=="number" and v==v and v~=math.huge and v~=-math.huge end
local function unix_ms(v)
    if type(v)=="string" then
        if #v==0 or #v>16 or #v>1 and byte_at(v,1)==48 then return nil end
        for i=1,#v do local c=byte_at(v,i);if c<48 or c>57 then return nil end end
        v=tonumber(v)
    end
    if number(v) and v>=0 and v<=9007199254740991 and v==math.floor(v) then return v end
end
-- Reference rule is actor-owned Lua. These are visible ground objects, not
-- inferred slime centers or a claim that an unseen area is globally absent.
-- Decimal string keys avoid a dense VM array through the spell ID. Numeric
-- overrides remain supported, including an explicit false override.
M.reference_spells={["21070"]=true}
M.reference_duration_ms=20000
-- AzerothCore Creature::CanStartAttack uses GetAggroRange (Creature.cpp at
-- b8c2e189). Per-creature AI detection/combat distance, the realm rate and
-- effective aura amounts are not sent as a proximity radius by the client.
M.aggro_tuning={detection_yards=20,realm_rate=1}
function M.creature_clearances(obs,engaged)
    local result={}
    local own=(obs.players or {})[obs.selfGuid]
    if not own or own.present~=true or own.alive~=true or own.aliveKnown~=true or own.mapKnown~=true or
       own.mapId~=obs.mapId or own.levelKnown~=true or (not number(own.level) or own.level<=0) then return result end
    for id,unit in pairs(obs.targets or {}) do
        local template=(obs.creatureTemplates or {})[tostring(unit.templateEntry or "")]
        local playerControlled=unit.unitFlagsKnown and math.floor((unit.unitFlags or 0)/8)%2==1
        if unit.factionTemplateHostileToSelf==true and unit.present==true and unit.aliveKnown==true and unit.alive==true and
           unit.attackable==true and unit.positionKnown==true and unit.mapKnown==true and unit.mapId==obs.mapId and
           unit.levelKnown==true and number(unit.level) and unit.level>0 and not playerControlled and unit.player~=true and
           (not template or template.creatureType~=11 and template.creatureType~=12) and
           (unit.protected==true or not engaged[id]) then
            local tuning=M.aggro_tuning
            if tuning.detection_yards>=1 and tuning.realm_rate>0 then
                local delta=math.max(-25,own.level-unit.level)
                -- A route can outlive a beneficial Soothe. Only widen its
                -- clearance for a currently witnessed catalog modifier.
                local adjustment=math.max(0,own.detectedRangeAuraBaseYards or 0)+math.max(0,unit.detectRangeAuraBaseYards or 0)
                result[id]=math.max(5,math.min(45,tuning.detection_yards-delta+adjustment))*tuning.realm_rate
            end
        end
    end
    return result
end
-- A deliberate (forced) body pull walks the tank to its target. The target's
-- own pack comes with it whatever the route does, so their clearance regions
-- would only make the approach impossible; every other pack keeps its region.
-- DMW 16 Dec 00:38: Go's navmesh replay showed the target's packmates 12-20
-- yd from it, each with a 21-22 yd clearance, so every melee point lay inside
-- one and the forced approach was refused. The pack is measured on the
-- target's own floor (pull_pack_floor_yards of height), so creatures above or
-- below keep their regions.
-- Grommash, 896: proximity alone does not prove a pack (AGENTS.md). A
-- creature is released only when its own clearance region covers the
-- target's melee ring (flat distance < its radius + pull_melee_yards), i.e.
-- it actually blocks the approach, and it stands on the target's floor; any
-- other creature keeps its region, so the route still goes around it.
M.pull_melee_yards=5
M.pull_pack_yards=22 -- upper bound on the flat distance, whatever the radius
M.pull_pack_floor_yards=5
function M.release_pull_pack(clearances,obs,target)
    local boss=(obs.targets or {})[target]
    if type(clearances)~="table" or not boss or not number(boss.x) or not number(boss.y) or not number(boss.z) then return clearances end
    for id,radius in pairs(clearances) do
        local unit=(obs.targets or {})[id]
        local d2=unit and number(unit.x) and number(unit.y) and (unit.x-boss.x)^2+(unit.y-boss.y)^2
        if id==target or d2 and number(unit.z) and number(radius) and
           math.abs(unit.z-boss.z)<=M.pull_pack_floor_yards and d2<=M.pull_pack_yards^2 and
           d2<(radius+M.pull_melee_yards)^2 then clearances[id]=nil end
    end
    return clearances
end
function M.ground_sightings(obs)
    if obs.groundEffectsSupported~=true or obs.groundEffectsOverflow==true then return nil end
    local rows={}
    for _,effect in ipairs(obs.groundEffects or {}) do
        if type(effect)~="table" then return nil end
        local enabled
        if type(effect.spellId)=="number" then
            enabled=M.reference_spells[effect.spellId]
            if enabled==nil then enabled=M.reference_spells[tostring(effect.spellId)] end
        end
        if enabled then
            if type(effect.guid)~="string" or #effect.guid==0 or not number(effect.x) or not number(effect.y) or not number(effect.z) or
               not number(effect.radiusYards) or effect.radiusYards<=0 or not unix_ms(effect.firstObservedAtUnixMs) then return nil end
            rows[#rows+1]={id=effect.guid..":"..obs.visitId,sourceGuid=effect.casterGuid,casterGuid=effect.casterGuid,groundEffectGuid=effect.guid,spellId=effect.spellId,
                x=effect.x,y=effect.y,z=effect.z,radiusYards=effect.radiusYards,observedAtMs=unix_ms(effect.firstObservedAtUnixMs),
                positionRevision=effect.positionRevision,serverCastTimeMs=effect.serverCastTimeMs,
                estimated=false,kind="observed_ground_effect",castObserved=false}
        end
    end
    return rows
end
function M.bind_visible(points,sightings)
    if type(points)~="table" then return nil end
    local bound={}
    -- An older provider may return only coordinates. Bind each current object
    -- once at that location, keeping its own GUID, radius and first-seen time.
    for _,witness in ipairs(sightings) do
        local latest
        for _,p in ipairs(points) do
            if type(p)~="table" then return nil end
            if (not p.groundEffectGuid or p.groundEffectGuid==witness.groundEffectGuid) and
               p.x==witness.x and p.y==witness.y and p.z==witness.z and number(p.radiusYards) and p.radiusYards>0 then
                local expires=p.expiresAtUnixMs or p.expiresAtMs
                if number(expires) and (not latest or expires>latest) then latest=expires end
            end
        end
        if latest then bound[#bound+1]={x=witness.x,y=witness.y,z=witness.z,radiusYards=witness.radiusYards,
            groundEffectGuid=witness.groundEffectGuid,expiresAtUnixMs=math.min(latest,witness.observedAtMs+M.reference_duration_ms)} end
    end
    return bound
end
function M.project(frame,obs,points,authored)
    if type(points)~="table" or not number(frame.clock.unixMs) then return nil end
    local now,active,visible=frame.clock.unixMs,{},authored and {} or nil
    if visible and obs.groundEffectsSupported==true and obs.groundEffectsOverflow~=true then
        -- Volley lasts six seconds. Its current area object supplies the center
        -- and radius; a cast observation alone does not locate the effect.
        for _,effect in ipairs(obs.groundEffects or {}) do
            if type(effect)=="table" and type(effect.guid)=="string" and effect.guid~="" and effect.guid~="0" then
                visible[effect.guid]=effect.spellId
                if effect.spellId==22908 then
                    local caster=(obs.targets or {})[effect.casterGuid]
                    local first=unix_ms(effect.firstObservedAtUnixMs)
                    if caster and caster.guid==effect.casterGuid and caster.present==true and caster.mapKnown==true and
                       caster.mapId==obs.mapId and caster.factionTemplateHostileToSelf==true and first and first<=now and now<first+6000 and
                       number(effect.x) and number(effect.y) and number(effect.z) and number(effect.radiusYards) and effect.radiusYards>0 then
                        active[#active+1]={x=effect.x,y=effect.y,z=effect.z,radiusYards=effect.radiusYards,
                            expiresAtUnixMs=first+6000,groundEffectGuid=effect.guid}
                    end
                end
            end
        end
    end
    for _,p in ipairs(points) do
        if type(p)~="table" then return nil end
        local expires=p.expiresAtUnixMs or p.expiresAtMs
        if not (number(p.x) and number(p.y) and number(p.z) and number(p.radiusYards) and p.radiusYards>0 and number(expires)) then
            return nil
        end
        local id=p.groundEffectGuid
        local spell=visible and visible[tostring(id)]
        -- Keep ordinary authored points. Object-bound points follow current
        -- visibility; the Volley rule above already projected that exact GUID.
        if expires>now and (not visible or not id or id=="0" or id==0 or spell and spell~=22908) then
            active[#active+1]={x=p.x,y=p.y,z=p.z,radiusYards=p.radiusYards,expiresAtUnixMs=expires,groundEffectGuid=id}
        end
    end
    return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,mapId=obs.mapId,visitId=obs.visitId,points=active}
end
local function reference_pose(obs,own,nav)
    if own.positionEstimated~=true then return "observed_self" end
    -- Actions publishes this flag only for its own current-visit native pose,
    -- distinct from inferred external coordinates. Step rechecks ground/body.
    if own.guid~=obs.selfGuid or own.movementKnown~=true or own.moving~=false or nav.motionUnconfirmed==true then return nil end
    local body=nav.bodyMovement
    if type(body)=="table" and body.visitId==obs.visitId and type(body.sequenceId)=="string" and #body.sequenceId>0 and body.sequenceId~="0" and
       body.transportWritten==true and body.positionEstimated==true and (body.phase=="body_input_written" or body.phase=="body_settled_written") and
       number(body.x) and number(body.y) and number(body.z) and body.x==own.x and body.y==own.y and body.z==own.z then return "correlated_native_estimate" end
    return "native_self_estimate"
end
function M.prioritize(frame,obs,sequence,out,input,explicitSpell,ownMovement,taskHeld)
    if type(input)~="table" or type(out.encounterOwnership)~="table" then return end
    local nav=obs.navigation or {}
    local own=(obs.players or {})[obs.selfGuid]
    local pose=own and reference_pose(obs,own,nav)
    if nav.movementPointsSupported~=true or not own or own.present~=true or own.aliveKnown~=true or own.alive~=true or
       own.positionKnown~=true or own.positionInferred==true or not pose or own.mapKnown~=true or own.mapId~=obs.mapId or
       not number(own.x) or not number(own.y) or not number(own.z) then return end
    local inside=false
    for _,p in ipairs(input.points) do
        if p.groundEffectGuid~=nil and p.groundEffectGuid~=0 and p.groundEffectGuid~="0" then
            local reach=own.combatReach
            if reach==nil and own.combatReachKnown==true then reach=0 end -- proto3 known zero
            if own.combatReachKnown~=true or not number(reach) or reach<0 then
                out.movementPointStatus={phase="observed_effect_clearance_unknown",insideKnown=false};return
            end
            local radius=p.radiusYards+reach
            if (own.x-p.x)^2+(own.y-p.y)^2+(own.z-p.z)^2<radius*radius then inside=true end
        elseif math.abs(own.z-p.z)<=2 and (own.x-p.x)^2+(own.y-p.y)^2<p.radiusYards*p.radiusYards then inside=true end
    end
    if not inside then out.movementPointStatus={phase="outside_authored_points",inside=false};return end
    local owner=nav.movementOwner
    local owns=type(ownMovement)=="table" and type(ownMovement.token)=="string" and #ownMovement.token>0 and
        type(owner)=="table" and owner.active==true and ownMovement.owner==owner.owner
    if taskHeld or #frame.pending~=0 or nav.motionUnconfirmed==true or (nav.movementPoints or {}).reason=="protected_cast_pending" or
       type(owner)~="table" or owner.active==true and not owns then
        out.movementPointStatus={phase="waiting_for_existing_operation",inside=true};return
    end
    local action=out.action
    local cap=action and action.capability
    -- Keep deliberate owner spells and friendly survival choices intact. This
    -- is editable Lua priority, not an engine rule or cancellation permission.
    if action and (action==explicitSpell or cap=="heal" or cap=="cleanse" or cap=="resurrect" or cap=="fear_break" or action.controlBreak==true or cap=="consume" or cap=="cancel_spell") then
        out.movementPointStatus={phase="explicit_or_survival_action_priority",inside=true};return
    end
    if cap and cap~="offense" and cap~="cast_spell" and cap~="buff" and cap~="approach_target" and cap~="melee_start" then
        out.movementPointStatus={phase="existing_task_action_priority",inside=true};return
    end
    out.action={capability="movement_points_step",sessionId=obs.sessionId,selfGuid=obs.selfGuid,mapId=obs.mapId,
        visitId=obs.visitId,sequenceId=sequence,movementOwner=owns and ownMovement.owner or nil,movementToken=owns and ownMovement.token or nil}
    out.followFormation,out.portalCatchup=nil,nil
    out.movementPointStatus={phase="outward_step_requested",inside=true,poseEvidence=pose,gameEffectClaimed=false}
end
return M
