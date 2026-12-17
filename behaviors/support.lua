-- Shared support decisions. Go supplies observed bodies, active casts and
-- mechanical spell eligibility; all ordering and movement choices live here.
local state={blocked={},resurrections={},rezRoutes={}}
-- A resurrection approach the host refuses for want of a route climbs a
-- ladder instead of repeating the identical press: the standard outer band,
-- then any standing spot inside spell range, then a published block that
-- names the hazards and holds (healing and defense keep running) until the
-- hazards change or blocked_retry_ms passes. Live DMW 2026-12-16 04:22-04:30:
-- 1,841 identical refused approaches in 8 minutes.
local resurrection_tuning={enabled=true,retry_ms=500,offer_wait_ms=30000,route_refusals_per_rung=3,blocked_retry_ms=15000,blocked_retry_steps=60}
-- Every route refusal the host reports before writing an approach
-- (policy_movement.go approachRefusedBeforeWrite). Each rung changes the band
-- or clearance, so its refusal can carry any of these phases.
local route_refusal={range_band_route_unavailable=true,creature_clearance_route_unavailable=true,
  positioning_route_unavailable=true,rear_route_blocked_by_creature_clearance=true,
  follow_navigation_unavailable=true,follow_navigation_timeout=true,transit_route_changed=true,
  follow_navigation_invalid_target=true,follow_navigation_invalid_step=true,follow_speed_unknown=true}
local landing_check
local cleanse_tuning={aura_weights={[3]=2,[5]=5,[6]=5,[7]=5,[12]=4,[26]=3,[27]=4},spell_weights={}}
local function guid(value)
  if type(value) ~= "string" or #value == 0 or #value > 20 or byte_at(value, 1) == 48 then return false end
  for i=1,#value do
    local digit = byte_at(value, i)
    if digit < 48 or digit > 57 then return false end
  end
  return #value < 20 or value <= "18446744073709551615"
end

local function current(obs)
  local self = (obs.players or {})[obs.selfGuid]
  return (obs.hostOwned == true or obs.hostRequested == true) and guid(obs.selfGuid) and
    type(obs.sessionId) == "string" and type(obs.support) == "table" and
    self and self.present == true and self.aliveKnown == true and self.alive == true
end

local function action(obs, capability, target, spell)
  return {capability=capability, sessionId=obs.sessionId, selfGuid=obs.selfGuid,
          targetGuid=target, spellId=spell, visitId=obs.visitId}
end

local function approach(obs, target, range)
  local request = action(obs, "approach_target", target)
  request.rangeYards, request.requireLos = range, true
  return request
end

local function spell_number(obs, id, field)
  local spell = (obs.spells or {})[tostring(id)] or {}
  return type(spell[field]) == "number" and spell[field] or 0
end

local function party_online(obs, patient)
  for _, member in ipairs((((obs.party or {}).group or {}).members or {})) do
    if member.guid == patient then return member.online == true end
  end
  -- A visible same-faction nonparty player may also receive a resurrection.
  -- The harness's option is the faction/body evidence for such a player.
  return true
end

local function number_or_nil(v) return type(v)=="number" and v or nil end
local function resurrection_ready(option,frame)
  local prior=state.resurrections[option.patientGuid]
  if not prior then return true end
  local now=frame and frame.clock and frame.clock.monotonicMs
  if prior.blocked then
    -- DMW 16 Dec 16:20: a resurrect the transport accepted never reached the
    -- tank as an offer (it waited at waiting_for_resurrection_offer), and the
    -- healer held "blocked" for good. A patient still dead offer_wait_ms after
    -- the press gets one new, distinct press (its own action and receipt; the
    -- old press is never replayed), with a reposition first. Gazlowe's #950
    -- keeps the harness publishing the option meanwhile. AzerothCore repops an
    -- unreleased corpse after 6 min, so the new press must come well inside
    -- that. The client's own re-offer of a declined rez comes after about 31 s;
    -- the 30 s wait is about the same. A late receipt of the old press can
    -- re-arm the hold: a delay only.
    if type(now)~="number" then return false end
    -- Grommash, review of 949: the behavior clock restarts at 0 after a
    -- watchdog restore, but this state survives it (it resets only on a new
    -- game session). A stamp ahead of now restarts the wait from now.
    if not number_or_nil(prior.blockedAt) or prior.blockedAt>now then prior.blockedAt=now end
    if now-prior.blockedAt<resurrection_tuning.offer_wait_ms then return false end
    prior.blocked=nil;prior.blockedAt=nil;prior.retry=true;prior.at=nil;prior.reposition=true;prior.checked=nil
  end
  if prior.retry then
    if type(now)~="number" then return false end
    if type(prior.at)~="number" or prior.at>now+resurrection_tuning.retry_ms then prior.at=now+resurrection_tuning.retry_ms end
    if now<prior.at then return false end
  end
  return true
end

local function occupied_friendly_spot(obs,here,patient,movement)
  local function at_spot(id)
    local p=id and obs.players[id]
    if not p or id==obs.selfGuid or not patient or patient.levelKnown~=true or p.levelKnown~=true or
       (p.level or 0)<=0 or p.level>(patient.level or 0) or (p.factionTemplate or 0)==0 or p.factionTemplate~=patient.factionTemplate or
       p.aliveKnown~=true or p.alive~=true or p.combatKnown~=true or p.inCombat==true or
       p.movementKnown~=true or p.moving==true or p.mapKnown~=true or p.mapId~=obs.mapId or
       p.positionInferred==true or p.positionEstimated==true or not p.positionAgeKnown then return false end
    local age=tonumber(p.positionAgeMs or "0")
    local point=movement.current_pose(p)
    return point and age and age>=0 and age<=5000 and
      (here.x-point.x)^2+(here.y-point.y)^2+(here.z-point.z)^2<=25
  end
  if at_spot((obs.navigation or {}).ownerGuid) then return true end
  local group=(obs.party or {}).group or {}
  if group.known and group.inGroup then
    for _,member in ipairs(group.members or {}) do if member.online and at_spot(member.guid) then return true end end
  end
  return false
end

-- A released ghost leaves the caster's player view, but its level does not
-- change on death. Remember each party member's last observed level so a
-- missing row does not turn every hostile into a 45-yard worst-case hazard.
local remembered_levels={}
local function remember_levels(obs)
  for id,p in pairs(obs.players or {}) do
    if guid(id) and id~=obs.selfGuid and p.levelKnown==true and type(p.level)=="number" and p.level>0 then
      remembered_levels[tostring(obs.sessionId)..":"..id]=p.level
    end
  end
end

local now_ms
local function frame_clock() return now_ms end
local function table_key(list)
  local key=""
  for i,id in ipairs(list) do key=key..(i>1 and "," or "")..id end
  return key
end
local function patient_point(obs,option,movement)
  local body=(obs.players or {})[option.patientGuid] or (obs.targets or {})[option.castTargetGuid]
  return body and movement.current_pose(body)
end
-- Hazards whose clearance reaches into the corpse's spell-range disc: the
-- units the tank would have to clear or pull. Ones the party can attack come
-- first (the tank can pull those), then nearest to the corpse.
local function band_blockers(obs,hazards,corpse,range,clearance,movement)
  local rows={}
  for _,id in ipairs(hazards) do
    local p=movement.current_pose((obs.targets or {})[id])
    if p and corpse then
      local d=math.sqrt((p.x-corpse.x)^2+(p.y-corpse.y)^2+(p.z-corpse.z)^2)
      if d<range+clearance then rows[#rows+1]={id=id,d=d,a=obs.targets[id].attackable==true and 0 or 1} end
    end
  end
  for i=2,#rows do
    local v,j=rows[i],i-1
    while j>0 and (rows[j].a>v.a or rows[j].a==v.a and (rows[j].d>v.d or rows[j].d==v.d and rows[j].id>v.id)) do rows[j+1]=rows[j];j=j-1 end
    rows[j+1]=v
  end
  local out={}
  for i,row in ipairs(rows) do out[i]=row.id end
  return out
end

-- The realm offers the caster's position to the patient. A caster can be
-- immune to aggro even while a normal player would be attacked at that spot.
local function resurrection_position(obs,option,movement,aggro)
  local own=obs.players[obs.selfGuid]
  local here=movement.current_pose(own)
  local range=option.rangeYards
  local nav=obs.navigation or {}
  local floor=(nav.movementPoints or {}).reason
  if not here or own.guid~=obs.selfGuid or own.mapKnown~=true or own.mapId~=obs.mapId or own.positionInferred==true or
     own.movementKnown~=true or not guid(own.positionRevision) or obs.hostTargetRangeBandSupported==false or
     nav.motionUnconfirmed==true or floor=="inside" or floor=="observed_effect_clearance_unknown" or type(range)~="number" or range<=0 then
    landing_check=nil
    return nil,false,"caster_position_unavailable"
  end
  local patient=obs.players[option.patientGuid]
  local faction=patient and patient.factionTemplate or 0
  local hazards,clearance={},0
  -- Rung 3 may pass idle NON_ATTACKABLE units; their clearance is kept apart.
  local relaxed,relaxedClearance={},0
  for id,npc in pairs(obs.targets or {}) do
    -- A negative reaction against the caster says nothing about a patient
    -- whose faction is unknown or different. The older adapter exposes no
    -- directional reaction at all. Keep those potential attackers clear.
    local friendly=faction>0 and (npc.factionTemplate==faction or
      own.factionTemplate==faction and npc.factionTemplateHostileToSelf==false)
    local attack=npc.attackObservation or {}
    local age=tonumber(attack.ageMs or "0")
    local attacking_patient=attack.victimKnown==true and attack.victimGuid==option.patientGuid and
      age and age>=0 and age<=5000 and (attack.targetKnown~=true or attack.targetGuid==option.patientGuid)
    -- Observed realm flags, never an entry ID. AzerothCore
    -- Creature::CanStartAttack refuses a player only for a civilian or an
    -- IMMUNE_TO_PC (0x100) creature: such a unit, idle, is no landing hazard.
    -- NON_ATTACKABLE (0x2, e.g. the DMW Highborne Summoners) only stops the
    -- party targeting it; the server can still let it aggro, so it stays a
    -- hazard until the stricter rungs have failed. Engagement or an observed
    -- attack always admits a unit again.
    local attacking_any=attack.victimKnown==true and attack.victimGuid~=nil and attack.victimGuid~="0" and
      age and age>=0 and age<=5000
    local flags=npc.unitFlagsKnown==true and type(npc.unitFlags)=="number" and npc.unitFlags or nil
    local idle=npc.engaged~=true and not attacking_any and not attacking_patient
    local immune=idle and flags and math.floor(flags/256)%2==1
    local passable=idle and flags and math.floor(flags/2)%2==1
    if npc.present==true and not (npc.aliveKnown==true and npc.alive~=true) and not immune and
       (npc.engaged==true or attacking_patient or not friendly) then
      if not guid(id) or npc.mapKnown~=true or npc.mapId~=obs.mapId or not movement.current_pose(npc) then
        landing_check=nil
        return nil,false,"threat_position_unavailable"
      end
      local radius=45
      -- Prefer the patient's observed level, then its last observed level,
      -- then the caster's own level (same party, same landing spot).
      local level=patient and patient.levelKnown==true and (patient.level or 0)>0 and patient.level or
        remembered_levels[tostring(obs.sessionId)..":"..option.patientGuid] or
        own.levelKnown==true and (own.level or 0)>0 and own.level or nil
      if level and npc.levelKnown==true and (npc.level or 0)>0 then
        local modifier=math.max(0,patient and patient.detectedRangeAuraBaseYards or 0)+math.max(0,npc.detectRangeAuraBaseYards or 0)
        radius=math.max(5,math.min(45,(aggro and aggro.detection_yards or 20)-math.max(-25,level-npc.level)+modifier))
      end
      clearance=math.max(clearance,radius*(aggro and aggro.realm_rate or 1))
      local i=#hazards+1
      while i>1 and hazards[i-1]>id do hazards[i]=hazards[i-1];i=i-1 end
      hazards[i]=id
      if not passable then
        relaxedClearance=math.max(relaxedClearance,radius*(aggro and aggro.realm_rate or 1))
        i=#relaxed+1
        while i>1 and relaxed[i-1]>id do relaxed[i]=relaxed[i-1];i=i-1 end
        relaxed[i]=id
      end
    end
  end
  -- Some clients omit completeness. An empty partial list alone cannot
  -- authorize a landing. A nearby living, comparable friendly is evidence
  -- for this particular standing spot, not a claim about the whole area.
  if #hazards==0 and obs.nearbyCreaturesComplete~=true and not occupied_friendly_spot(obs,here,patient,movement) then
    landing_check=nil
    return nil,false,"partial_nearby_view_without_standing_witness"
  end
  local target=option.castTargetGuid
  local route=state.rezRoutes[option.patientGuid]
  -- The ladder is keyed on the hazards that reach the corpse's range disc:
  -- one dying, leaving or being pulled away restarts it.
  local blockers=band_blockers(obs,hazards,patient_point(obs,option,movement),range,clearance,movement)
  local reach={}
  for _,id in ipairs(hazards) do
    for _,b in ipairs(blockers) do if b==id then reach[#reach+1]=id end end
  end
  local key=target..":"..table_key(reach)
  if not route or route.target~=target then
    route={target=target,refused=0,hazards=key};state.rezRoutes[option.patientGuid]=route
  elseif route.hazards~=key then
    -- The hazards changed (a blocker died, moved or was pulled): start again.
    route.refused,route.hazards,route.blockedAt,route.blockedSteps=0,key,nil,nil
  end
  local per=resurrection_tuning.route_refusals_per_rung
  -- Rung 3 exists only when some hazard is an idle NON_ATTACKABLE unit.
  local rungs=#relaxed<#hazards and 3 or 2
  if route.refused>=rungs*per then
    -- Hold for blocked_retry_ms, or blocked_retry_steps decisions where the
    -- frame has no clock, then try the ladder again from rung 1.
    local now=frame_clock()
    if not route.blockedAt then route.blockedAt=now end
    route.blockedSteps=(route.blockedSteps or 0)+1
    local expired=now and route.blockedAt and now-route.blockedAt>=resurrection_tuning.blocked_retry_ms or
      not (now and route.blockedAt) and route.blockedSteps>resurrection_tuning.blocked_retry_steps
    if expired then
      route.refused,route.blockedAt,route.blockedSteps=0,nil,nil
    else
      landing_check=nil
      route.blockedBy=blockers
      -- Name a blocker once; publish again only when the named one changes.
      local named=blockers[1] or "route"
      if route.published~=named then
        route.published=named
        local group=(obs.party or {}).group or {}
        local message={capability="send_party_message",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
          expectedGroupGuid=group.groupGuid,body="rezblock|"..option.patientGuid.."|"..named}
        return message,false,"resurrection_blocked_by_hazard"
      end
      return nil,false,"resurrection_blocked_by_hazard"
    end
  end
  -- Rung 1 keeps the outer band; rung 2 accepts any standing spot in range;
  -- rung 3 also passes idle NON_ATTACKABLE units.
  route.rung=math.min(rungs,math.floor(route.refused/per)+1)
  local options={rangeYards=range,minRangeYards=route.rung==1 and range*.75 or nil,requireLos=true}
  local avoid,yards=hazards,clearance
  if route.rung==3 then avoid,yards=relaxed,relaxedClearance end
  if #avoid>0 then options.clearanceTargetGuids=avoid;options.clearanceYards=yards end
  local result=movement.decide(obs,nil,target,options)
  local view=obs.targetMovement or {}
  local existing=view.targetGuid==target and view.visitId==obs.visitId and view.ready==true and view.phase=="in_position"
  if result.ready and existing then
    local check=landing_check
    if check and check.session==obs.sessionId and check.self==obs.selfGuid and check.visit==obs.visitId and
       check.patient==option.patientGuid and check.target==target and check.range==range and check.revision==own.positionRevision and
       check.x==here.x and check.y==here.y and check.z==here.z then return nil,true,"observed_origin_checked" end
    -- A cached ready view has no origin coordinates. Invalidate it through
    -- ordinary STOP before requesting the band at this new standing point.
    landing_check=nil
    return movement.stop(obs,nil,target),false,"rechecking_cached_origin"
  end
  landing_check=not existing and {session=obs.sessionId,self=obs.selfGuid,visit=obs.visitId,patient=option.patientGuid,
    target=target,range=range,revision=own.positionRevision,x=here.x,y=here.y,z=here.z} or nil
  return result.action,false,route.rung==1 and "positioning_in_outer_band" or
    route.rung==2 and "positioning_anywhere_in_range" or "positioning_past_idle_non_attackable"
end

local function resurrect(obs,frame,requested_only,movement,aggro)
  if type(obs)=="table" then remember_levels(obs) end
  now_ms=type(frame)=="table" and type(frame.clock)=="table" and tonumber(frame.clock.monotonicMs) or nil
  if resurrection_tuning.enabled==false then landing_check=nil;return nil,{phase="policy_paused"} end
  if not current(obs) or obs.support.casterInCombat == true then
    landing_check=nil
    return
  end
  local best, leader = nil, (((obs.party or {}).group or {}).leaderGuid)
  for _, option in ipairs(obs.support.resurrections or {}) do
    if (not requested_only or option.patientGuid==state.requestedPatient) and
       guid(option.patientGuid) and guid(option.castTargetGuid) and option.patientGuid ~= obs.selfGuid and
       party_online(obs, option.patientGuid) and type(option.spellId) == "number" and option.spellId > 0 and
       (option.ready == true or option.canApproach == true) and resurrection_ready(option,frame) then
      local patient = (obs.players or {})[option.patientGuid]
      if not patient or patient.aliveKnown ~= true or patient.alive ~= true then
        local rank, best_rank = spell_number(obs, option.spellId, "rank"), best and spell_number(obs, best.spellId, "rank") or 0
        local requested=state.requestedPatient
        if not best or (option.patientGuid==requested and best.patientGuid~=requested) or
          (option.patientGuid==requested)==(best.patientGuid==requested) and
          ((option.ready == true and best.ready ~= true) or option.ready == best.ready and
          ((option.patientGuid == leader and best.patientGuid ~= leader) or
           (option.patientGuid == leader) == (best.patientGuid == leader) and
           (option.patientGuid < best.patientGuid or option.patientGuid == best.patientGuid and
            (rank > best_rank or rank == best_rank and option.spellId < best.spellId)))) then
          best = option
        end
      end
    end
  end
  if not best then landing_check=nil;return end
  if obs.activeMeleeTargetGuid and obs.activeMeleeTargetGuid ~= "0" then
    return action(obs, "melee_stop", obs.activeMeleeTargetGuid)
  end
  local prior=state.resurrections[best.patientGuid]
  local landing
  if best.ready==true and not (prior and prior.reposition) then
    -- The observed corpse is already in spell range. Press the resurrection
    -- here; an unrelated navigation/landing check is not a cast prerequisite.
    -- A definite cast refusal can still ask for the existing reposition path.
    landing={phase="in_range_no_movement_needed",patientGuid=best.patientGuid,castTargetGuid=best.castTargetGuid}
  elseif movement then
    local move,ready,phase=resurrection_position(obs,best,movement,aggro)
    local route=state.rezRoutes[best.patientGuid]
    landing={phase=phase,patientGuid=best.patientGuid,castTargetGuid=best.castTargetGuid,
      nearbyCreaturesComplete=obs.nearbyCreaturesComplete==true,
      routeRefusals=route and route.refused or nil,rung=route and route.rung or nil,
      blockedBy=phase=="resurrection_blocked_by_hazard" and route and route.blockedBy or nil}
    if not ready then return move,landing end
  elseif prior and prior.reposition then
    local position=obs.targetMovement or {}
    if prior.castTarget~=best.castTargetGuid then prior.checked=nil;prior.castTarget=best.castTargetGuid end
    if not prior.checked or position.targetGuid~=best.castTargetGuid or position.visitId~=obs.visitId or
       position.ready~=true or position.rangeYards~=best.rangeYards or position.requireLos~=true then
      return approach(obs,best.castTargetGuid,best.rangeYards)
    end
  end
  if best.ready ~= true then
    if not movement then return approach(obs, best.castTargetGuid, best.rangeYards) end
    return nil,landing
  end
  -- Merely proposing a cast is not dispatch evidence. The receipt below owns
  -- the no-replay binding; definite rejection permits a fresh Lua decision.
  landing_check=nil
  state.resurrections[best.patientGuid]={spell=best.spellId,castTarget=best.castTargetGuid}
  local request = action(obs, "resurrect", best.patientGuid, best.spellId)
  request.castTargetGuid = best.castTargetGuid
  return request,landing
end

local function interrupt(obs)
  if not current(obs) then return end
  local best
  for _, option in ipairs(obs.support.interrupts or {}) do
    local target = (obs.targets or {})[option.targetGuid]
    local fighting = target and (target.engaged == true or (obs.engagement or {})[option.targetGuid] or
      target.unitFlagsKnown == true and type(target.unitFlags) == "number" and math.floor(target.unitFlags / 524288) % 2 == 1)
    if guid(option.targetGuid) and guid(option.castRevision) and type(option.spellId) == "number" and option.spellId > 0 and
       type(option.remainingMs) == "number" and option.remainingMs > 0 and
       (option.ready == true or option.canApproach == true) and fighting and target.present == true and
       target.aliveKnown == true and target.alive == true and target.attackable == true and target.protected ~= true then
      if not best or option.ready == true and best.ready ~= true or option.ready == best.ready and
        (option.healing == true and best.healing ~= true or option.healing == best.healing and
         (option.remainingMs < best.remainingMs or option.remainingMs == best.remainingMs and
          (option.targetGuid < best.targetGuid or option.targetGuid == best.targetGuid and option.spellId < best.spellId))) then
        best = option
      end
    end
  end
  if not best then return end
  if best.ready ~= true then return approach(obs, best.targetGuid, best.rangeYards) end
  local request = action(obs, "interrupt", best.targetGuid, best.spellId)
  request.castRevision = best.castRevision
  return request
end

local function number(n) return type(n)=="number" and n==n and n-n==0 end
local function target_before(a,b) return #a<#b or #a==#b and a<b end
local function blocked(target,slot,revision)
  local old=(state.blocked[target] or {})[tostring(slot)]
  return old and old.revision==revision
end
local function on_event(event)
  if event.kind=="resurrection_request" and type(event.value)=="table" and guid(event.value.targetGuid) then
    state.requestedPatient=event.value.targetGuid
  end
  if event.kind=="encounter_observation" and type(event.value)=="table" then
    local obs=event.value
    if state.sessionId and state.sessionId~=obs.sessionId then state.blocked={};state.resurrections={};state.rezRoutes={};state.requestedPatient=nil end
    state.rezRoutes=state.rezRoutes or {}
    state.sessionId=obs.sessionId
    local requested=(obs.players or {})[state.requestedPatient]
    if requested and requested.present==true and requested.aliveKnown==true and requested.alive==true then state.requestedPatient=nil end
    for patient in pairs(state.resurrections) do
      local body=(obs.players or {})[patient]
      if body and body.present==true and body.aliveKnown==true and body.alive==true then
        state.resurrections[patient]=nil
      end
    end
    for patient in pairs(state.rezRoutes) do
      local body=(obs.players or {})[patient]
      if body and body.present==true and body.aliveKnown==true and body.alive==true then state.rezRoutes[patient]=nil end
    end
    for _,set in ipairs((obs.support or {}).playerAuras or {}) do
      local prior=state.blocked[set.targetGuid]
      if prior then
        local seen={}
        for _,aura in ipairs(set.auras or {}) do seen[tostring(aura.slot or 0)]=aura end
        for slot,attempt in pairs(prior) do
          local aura=seen[slot]
          if aura and aura.revision~=attempt.revision or not aura and set.complete==true then prior[slot]=nil end
        end
      end
    end
  end
  local r=event.receipt
  local p=r and r.payload or {}
  if p.capability=="resurrect" and guid(p.target_guid) then
    local prior=state.resurrections[p.target_guid]
    if prior and prior.spell==p.spell_id then
      if r.outcome=="failed" or r.outcome=="not_dispatched" then
        prior.blocked=nil;prior.retry=true;prior.at=nil;prior.reposition=true;prior.checked=nil
      elseif r.outcome=="transport_accepted" or r.outcome=="unknown" or
             r.outcome=="settled_unverified" or r.outcome=="confirmed" then
        prior.blocked=true;prior.blockedAt=nil
      end
    end
  elseif p.capability=="approach_target" and guid(p.target_guid) then
    -- A refused route climbs that corpse's ladder; any written approach
    -- resets it.
    for _,route in pairs(state.rezRoutes) do
      if route.target==p.target_guid then
        if r.outcome=="not_dispatched" and route_refusal[p.phase] and p.transport_written~=true then route.refused=route.refused+1
        elseif p.transport_written==true then route.refused,route.blockedAt,route.blockedSteps,route.published=0,nil,nil,nil end
      end
    end
    for _,prior in pairs(state.resurrections) do
      if prior.reposition and prior.castTarget==p.target_guid and r.outcome=="settled_unverified" then
        prior.checked=true
      end
    end
  end
  if p.capability=="cleanse" and guid(p.target_guid) and guid(p.aura_revision) and
     number(p.aura_slot) and p.aura_slot>=0 and p.aura_slot<255 then
    local target,slot=p.target_guid,tostring(p.aura_slot)
    state.blocked[target]=state.blocked[target] or {}
    local prior=state.blocked[target][slot]
    if r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" then
      if prior and prior.revision==p.aura_revision then state.blocked[target][slot]=nil end
    elseif r.outcome=="transport_accepted" or r.outcome=="unknown" or r.outcome=="settled_unverified" then
      state.blocked[target][slot]={revision=p.aura_revision}
    end
  end
  return true
end

local function cleanse(obs)
  if not current(obs) then return end
  local members={[obs.selfGuid]=true}
  local group=(obs.party or {}).group or {}
  if group.known==true and group.inGroup==true then
    for _,member in ipairs(group.members or {}) do if member.online==true then members[member.guid]=true end end
  end
  local owner=(obs.navigation or {}).ownerGuid
  local best
  local function better(a,b)
    if not b then return true end
    if a.weight~=b.weight then return a.weight>b.weight end
    if a.health~=b.health then return a.health<b.health end
    if a.owner~=b.owner then return a.owner end
    if a.target~=b.target then return target_before(a.target,b.target) end
    if a.slot~=b.slot then return a.slot<b.slot end
    if a.cost~=b.cost then return a.cost<b.cost end
    if a.rank~=b.rank then return a.rank>b.rank end
    return a.spell<b.spell
  end
  for _,set in ipairs(obs.support.playerAuras or {}) do
    local patient=(obs.players or {})[set.targetGuid]
    if members[set.targetGuid] and patient and patient.present==true and patient.aliveKnown==true and patient.alive==true and
       patient.mapKnown==true and patient.mapId==obs.mapId and patient.positionKnown==true then
      local fraction=1
      if patient.healthKnown==true and number(patient.health) and number(patient.maxHealth) and patient.maxHealth>0 then
        fraction=patient.health/patient.maxHealth
      end
      for _,aura in ipairs(set.auras or {}) do
        local slot=aura.slot or 0
        local dtype=aura.dispelType
        if (aura.negative==true or aura.positive==false) and aura.metadataKnown==true and guid(aura.revision) and
           number(aura.spellId) and number(slot) and slot>=0 and slot<255 and
           number(dtype) and dtype>=1 and dtype<=4 and
           (aura.durationKnown~=true or number(aura.remainingMs) and aura.remainingMs>0) and
           not blocked(set.targetGuid,slot,aura.revision) then
          local weight=cleanse_tuning.spell_weights[aura.spellId] or 1
          for _,kind in ipairs(aura.auraTypes or {}) do weight=math.max(weight,cleanse_tuning.aura_weights[kind] or 1) end
          for key,rank in pairs(obs.spells or {}) do
            local spell=tonumber(key)
            local mask=rank.friendlyDispelMask
            if spell and rank.known==true and rank.ready==true and rank.metadataKnown==true and rank.capability=="cleanse" and
               number(mask) and math.floor(mask/2^dtype)%2==1 then
              local choice={target=set.targetGuid,slot=slot,revision=aura.revision,aura=aura.spellId,spell=spell,
                rank=rank.rank or 0,cost=tonumber(rank.cost) or 0,weight=weight,health=fraction,owner=set.targetGuid==owner,row=rank}
              if better(choice,best) then best=choice end
            end
          end
        end
      end
    end
  end
  if not best then return end
  local patient=(obs.players or {})[best.target]
  local self=(obs.players or {})[obs.selfGuid]
  local needs=best.target~=obs.selfGuid
  if needs and self and self.positionKnown==true then
    local dx,dy,dz=(self.x or 0)-(patient.x or 0),(self.y or 0)-(patient.y or 0),(self.z or 0)-(patient.z or 0)
    local distance=math.sqrt(dx*dx+dy*dy+dz*dz)
    needs=distance<(best.row.minRange or 0) or distance>(best.row.maxRange or 0)
  end
  local cast=action(obs,"cleanse",best.target,best.spell)
  cast.auraSlot,cast.auraRevision,cast.auraSpellId=best.slot,best.revision,best.aura
  cast.needsApproach=needs
  return cast
end

local function import_state(saved)
  if type(saved)~="table" or saved.version~=1 or type(saved.data)~="table" or type(saved.data.blocked)~="table" then return false end
  state=saved.data
  state.resurrections=state.resurrections or {}
  state.rezRoutes=state.rezRoutes or {}
  return true
end
return {resurrect=resurrect,interrupt=interrupt,cleanse=cleanse,on_event=on_event,
        cleanse_tuning=cleanse_tuning,resurrection_tuning=resurrection_tuning,export_state=function()return {version=1,data=state} end,import_state=import_state}
