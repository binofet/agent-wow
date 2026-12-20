-- The session host publishes a coherent healing_observation containing caster
-- readiness and mana, current healable players, and learned ready heal ranks.
-- Distances and spell ranges are in yards. Amount and cost are computed from
-- the observed caster and spell data. The harness transmits the selected press.
local observation, sequence
local request_pending = false
local visit, proposed = nil, nil
local tuning = {heal_below_percent=85, self_urgent_percent=50, critical_percent=40,
                rank_mode="effective_per_resource",
                -- Incoming damage is the health lost since the highest sample
                -- in the recent window. A projection subtracts that rate over
                -- roughly one cast plus latency, so an ally dropping fast
                -- outranks a steadier, more injured one.
                damage_window_ms=3000, damage_min_span_ms=1000, projection_ms=2500,
                dropping_percent_per_second=5, offense_hold_percent=85}
-- Per-patient health samples taken from consumed healing observations, in this
-- policy's own state. They are evidence for ranking, never a cast veto.
local history, rates = {}, {}
local last_cast
local offense_hold, offense_hold_at = nil, nil

local function incoming_rate(patient)
  local rate = rates[patient.guid]
  if rate and rate.maxHealth == patient.maxHealth then return rate.perSecond end
  return 0
end

-- Projected health after projection_ms of the current incoming damage.
local function projected_health(patient)
  return patient.health - incoming_rate(patient) * tuning.projection_ms / 1000
end

local function dropping(patient)
  return incoming_rate(patient) * 100 >= patient.maxHealth * tuning.dropping_percent_per_second
end

local function below(patient, percent)
  return patient.health * 100 < patient.maxHealth * percent or
    projected_health(patient) * 100 < patient.maxHealth * percent
end

local function record_samples(view, now)
  if type(now) ~= "number" or now ~= now or type(view.patients) ~= "table" then return end
  local seen = {}
  for _, patient in ipairs(view.patients) do
    if type(patient) == "table" and type(patient.guid) == "string" and not seen[patient.guid] and
        type(patient.health) == "number" and type(patient.maxHealth) == "number" and patient.maxHealth > 0 then
      seen[patient.guid] = true
      local entry = history[patient.guid]
      if not entry or entry.maxHealth ~= patient.maxHealth or patient.health <= 0 then
        entry = {maxHealth=patient.maxHealth, samples={}}
      end
      local kept, old = {}, entry.samples
      for i = math.max(1, #old - 62), #old do
        local sample = old[i]
        if sample.t <= now and now - sample.t <= tuning.damage_window_ms then kept[#kept + 1] = sample end
      end
      kept[#kept + 1] = {t=now, h=patient.health}
      entry.samples = kept
      history[patient.guid] = entry
      local peak = kept[1]
      for _, sample in ipairs(kept) do
        if sample.h >= peak.h then peak = sample end
      end
      local loss = peak.h - patient.health
      local perSecond = 0
      if loss > 0 then perSecond = loss * 1000 / math.max(tuning.damage_min_span_ms, now - peak.t) end
      rates[patient.guid] = {maxHealth=patient.maxHealth, perSecond=perSecond}
    end
  end
  -- A player absent from the healing observation is no longer an injured,
  -- eligible patient; a later injury starts fresh evidence.
  for guid in pairs(history) do
    if not seen[guid] then history[guid], rates[guid] = nil, nil end
  end
end

local function patient_priority(patient, selfGuid)
  -- Self-preservation is for a healer actually in danger, not merely hurt.
  if patient.guid == selfGuid and patient.health * 100 < patient.maxHealth * tuning.self_urgent_percent then
    return 1
  end
  if below(patient, tuning.critical_percent) then return 2 end
  if patient.underAttack or dropping(patient) then return 3 end
  return 4
end

local function tie_priority(patient, selfGuid)
  if patient.isOwner then return 1 end
  if patient.guid == selfGuid then return 2 end
  return 3
end

local function prefer_patient(patient, best, selfGuid)
  if best == nil then return true end
  local a, b = patient_priority(patient, selfGuid), patient_priority(best, selfGuid)
  if a ~= b then return a < b end
  -- Generic patient weight: a caller-declared rank that breaks ties between
  -- patients of equal need (for example a flag carrier). Higher wins; patients
  -- without a weight compare as zero. This is policy input, never a game name.
  local wa, wb = patient.weight or 0, best.weight or 0
  if wa ~= wb then return wa > wb end
  local left = projected_health(patient) * best.maxHealth
  local right = projected_health(best) * patient.maxHealth
  if left ~= right then return left < right end
  if patient.carrier ~= best.carrier then return patient.carrier == true end
  a, b = tie_priority(patient, selfGuid), tie_priority(best, selfGuid)
  if a ~= b then return a < b end
  -- Compare canonical decimal GUIDs without rounding them through Lua numbers.
  if #patient.guid ~= #best.guid then return #patient.guid < #best.guid end
  return patient.guid < best.guid
end

local function prefer_rank(spell, best)
  if spell.level ~= best.level then return spell.level > best.level end
  if spell.rank ~= best.rank then return spell.rank > best.rank end
  return spell.spellId < best.spellId
end

local function affordable_ranks(spells, mana)
  local eligible = {}
  for _, spell in ipairs(spells) do
    if type(spell) == "table" and type(spell.spellId) == "number" and spell.spellId > 0 and
        type(spell.cost) == "number" and spell.cost >= 0 and spell.cost <= mana and
        type(spell.amount) == "number" and spell.amount > 0 and
        type(spell.castMs) == "number" and spell.castMs >= 0 and
        type(spell.level) == "number" and type(spell.rank) == "number" and
        type(spell.minRange) == "number" and type(spell.maxRange) == "number" and
        spell.minRange >= 0 and spell.maxRange >= spell.minRange then
      eligible[#eligible + 1] = spell
    end
  end
  return eligible
end

local function range_allows_cast(spell, distance)
  return not spell.selfOnly and spell.maxRange > 0 and
    (distance == nil or distance >= spell.minRange and distance <= spell.maxRange)
end

local function can_heal(patient, selfGuid, spells, stationary)
  if patient.guid == selfGuid then return true end
  for _, spell in ipairs(spells) do
    if stationary then
      if patient.distance~=nil and range_allows_cast(spell,patient.distance) then return true end
    elseif not spell.selfOnly and spell.maxRange > 0 and
        (patient.distance == nil or patient.distance >= spell.minRange) then return true end
  end
  return false
end

local function choose_rank(patient, selfGuid, spells)
  local best, bestScore = nil, -1
  local missing = patient.maxHealth - patient.health
  local self = patient.guid == selfGuid
  local urgent = patient.underAttack or patient.health * 100 < patient.maxHealth * tuning.critical_percent
  local current_range
  for _, spell in ipairs(spells) do
    if not self and range_allows_cast(spell, patient.distance) then current_range = true end
  end
  for _, spell in ipairs(spells) do
    if self or range_allows_cast(spell, patient.distance) or not current_range and
        not spell.selfOnly and spell.maxRange > 0 and patient.distance >= spell.minRange then
      local effective = math.min(spell.amount, missing)
      local denominator = math.max(1, spell.cost)
      if urgent then denominator = math.max(1500, spell.castMs) end
      local score = tuning.rank_mode == "largest" and effective or effective / denominator
      -- If no rank reaches yet, choose the longest available friendly reach
      -- before comparing efficiency. That is the range the movement policy
      -- should achieve; it must not silently substitute a different rank.
      local longer = not self and not current_range and best and spell.maxRange ~= best.maxRange
      if not best or longer and spell.maxRange > best.maxRange or not longer and
        (score > bestScore or score == bestScore and prefer_rank(spell, best)) then
        best, bestScore = spell, score
      end
    end
  end
  return best
end

local function needs_heal(patient, explicit)
  return type(patient)=="table" and type(patient.guid)=="string" and
    type(patient.health)=="number" and patient.health>0 and type(patient.maxHealth)=="number" and
    (explicit and patient.health<patient.maxHealth or not explicit and below(patient, patient.healBelow or tuning.heal_below_percent))
end

-- A healer's damage is opportunistic. Any living patient below the standing
-- threshold, projected below it, or losing health fast holds new damage
-- presses for this observation. Lua decides; the harness only transmits.
local function offense_hold_reason(view)
  for _, patient in ipairs(type(view.patients) == "table" and view.patients or {}) do
    if type(patient) == "table" and type(patient.guid) == "string" and
        type(patient.health) == "number" and patient.health > 0 and
        type(patient.maxHealth) == "number" and patient.maxHealth > 0 then
      if dropping(patient) then return "patient_dropping" end
      if below(patient, tuning.offense_hold_percent) then return "patient_below_threshold" end
    end
  end
end

-- The level 19 Renew and Rejuvenation ranks are generic friendly unit
-- spells. Verify the learned periodic heal effect rather than assigning an
-- invented direct amount to a heal over time.
local function warsong_input(view, obs, me, family, spells)
  local caster = view.caster
  if not caster or caster.guid ~= obs.selfGuid or not obs.spellbookKnown or
     type(caster.mana) ~= "number" or not obs.spells then return end
  -- A movement observation may leave the direct-rank list empty.
  view.spells = view.spells or {}
  local w = {moving=me.movementKnown and me.moving, casting=me.casting}
  view.warsong = w
  if w.casting then w.castRank = obs.spells[tostring(w.casting.spellId)] end
  local id = spells.highest_rank(obs, "generic", family, {
    instant_only=true, require_metadata=true, require_ready=false, max_cost=caster.mana})
  local rank = id and obs.spells[tostring(id)]
  if rank and rank.available and (rank.powerType or 0)==0 and (rank.maxRange or 0)>0 then
    for _, effect in ipairs(rank.auraEffects or {}) do
      if effect.kind==6 and effect.aura==8 and effect.a==21 and (effect.b or 0)==0 then
        w.periodic = {spellId=id, minRange=rank.minRange or 0, maxRange=rank.maxRange,
                      selfCastSupported=rank.selfCastSupported, periodic=true}
      end
    end
  end
  local support, by_guid = obs.support or {}, {}
  for _, set in ipairs(support.playerAuras or {}) do
    if set.targetGuid then by_guid[set.targetGuid]=set end
  end
  for _, patient in ipairs(view.patients) do
    local set = by_guid[patient.guid]
    if set then
      local covered = patient.guid==caster.guid and rank and rank.selfAuraActive
      for _, aura in ipairs(set.auras or {}) do
        if not aura.durationKnown or (aura.remainingMs or 0)>0 then
          if aura.spellId==23333 or aura.spellId==23335 then patient.carrier=true end
          local key = tostring(aura.spellId)
          local active = (support.auraSpells or {})[key] or obs.spells[key]
          if aura.spellId==family or aura.spellId==id or active and active.familyId==family then covered=true end
        end
      end
      patient.periodicOpen = set.complete==true and not covered
    end
  end
end

local function instant_for(w, patient, selfGuid)
  local rank = w and w.periodic
  if not rank or not patient.periodicOpen then return end
  if patient.guid==selfGuid then
    if rank.selfCastSupported then return rank end
  elseif type(patient.distance)=="number" and range_allows_cast(rank, patient.distance) then
    return rank
  end
end

-- Only finish a witnessed direct heal still useful for this exact patient.
-- An urgent change, a channel without an end, or another spell is a fresh
-- decision. No action receipt or busy bit is evidence of a cast.
local function progressing_cast(view)
  local previous = last_cast
  last_cast = nil
  local w = view.warsong
  local cast = w and w.casting
  local rank = w and w.castRank
  if not cast or not rank or not rank.known or not rank.metadataKnown or rank.capability~="heal" or
     type(cast.remainingMs)~="number" or cast.remainingMs<=0 or cast.remainingMs>(rank.castTimeMs or 0) or
     not cast.targetGuid then return end
  last_cast = {session=view.sessionId, caster=view.caster.guid, target=cast.targetGuid,
               spell=cast.spellId, remaining=cast.remainingMs}
  -- A frozen or increasing countdown does not establish progress. Preserve
  -- this observation across reloads, without inventing a timer or a receipt.
  if previous and previous.session==view.sessionId and previous.caster==view.caster.guid and
     previous.target==cast.targetGuid and previous.spell==cast.spellId and
     cast.remainingMs>=previous.remaining then return end
  if not w.moving then return cast end
end

local function useful_cast(view, target, cast)
  if not cast or cast.targetGuid~=target.guid or patient_priority(target,view.caster.guid)<=2 or
     dropping(target) then return false end
  local rank = view.warsong.castRank
  return target.guid==view.caster.guid or target.distance and target.distance>=(rank.minRange or 0) and
         target.distance<=(rank.maxRange or 0)
end

local function choose_cast(view, explicit, allow_busy, stationary, cast)
  local caster = view.caster
  if type(caster) ~= "table" or not allow_busy and caster.ready ~= true or
      type(caster.guid) ~= "string" or type(caster.mana) ~= "number" or caster.mana < 0 or
      type(view.patients) ~= "table" or type(view.spells) ~= "table" then
    return nil, nil
  end
  local spells = affordable_ranks(view.spells, caster.mana)
  local w = view.warsong
  if #spells == 0 and not (w and w.periodic) and not cast then return nil, nil end
  local target
  for _, patient in ipairs(view.patients) do
    if needs_heal(patient,explicit) and
        (patient.guid == caster.guid or patient.distance == nil or
          type(patient.distance) == "number" and patient.distance >= 0 and patient.distance < math.huge) and
        prefer_patient(patient, target, caster.guid) and
        (#spells>0 and can_heal(patient, caster.guid, spells, stationary) or
         instant_for(w,patient,caster.guid) or useful_cast(view,patient,cast)) then
      target = patient
    end
  end
  if not target then return nil, nil end
  local direct = choose_rank(target, caster.guid, spells)
  -- While moving toward a distant routine injury, help an injured ally
  -- already in reach. Reassess the original patient on the next observation.
  -- Keep emergencies, falling health, escorts and directed heals first.
  if w and w.moving and w.periodic and direct and not explicit and not target.carrier and
     target.guid~=caster.guid and target.distance and target.distance>direct.maxRange and
     patient_priority(target,caster.guid)==4 then
    local nearby
    for _, patient in ipairs(view.patients) do
      if needs_heal(patient,false) and (patient.weight or 0)>=(target.weight or 0) and
         instant_for(w,patient,caster.guid) and prefer_patient(patient,nearby,caster.guid) then
        nearby = patient
      end
    end
    if nearby then return nearby, w.periodic end
  end
  if w and (not direct or w.moving and direct.castMs>0) then
    return target, instant_for(w,target,caster.guid) or direct
  end
  return target, direct
end

-- A future heal reserve is a resource policy, independent of today's patient,
-- cooldown, range or affordability. Keep uint64 costs exact until clamping
-- above every possible uint32 caster mana value.
local function decimal_cost(value)
  if #value == 0 or #value > 20 or #value > 1 and byte_at(value, 1) == 48 or
      #value == 20 and value > "18446744073709551615" then return false end
  for i = 1, #value do
    local digit = byte_at(value, i)
    if digit < 48 or digit > 57 then return false end
  end
  return true
end

local function reserve_cost(value)
  local ceiling = 4294967296
  if type(value) == "string" then
    if not decimal_cost(value) then return end
    if #value > 10 or #value == 10 and value >= "4294967296" then return ceiling end
    return tonumber(value)
  end
  if type(value) == "number" and value == value and value >= 0 and
      value <= 9007199254740991 and value % 1 == 0 then return math.min(value, ceiling) end
end

local function resource_reserve(obs)
  if type(obs) ~= "table" or type(obs.spells) ~= "table" then return end
  local reserve = 0
  for _, spell in pairs(obs.spells) do
    if type(spell) == "table" and spell.known == true and spell.capability == "heal" then
      if type(spell.powerType) ~= "number" or spell.powerType-spell.powerType ~= 0 or spell.powerType % 1 ~= 0 then return end
      if spell.powerType == 0 then
        if spell.metadataKnown ~= true then return end
        local cost = reserve_cost(spell.cost)
        if cost == nil then return end
        reserve = math.max(reserve, cost)
      end
    end
  end
  return reserve
end

return {
  warsong_input = warsong_input,
  resource_reserve = resource_reserve,
  -- Caller-supplied tuning overrides (for example a PvP offense-hold
  -- threshold). Known keys only; anything a caller does not set keeps the
  -- module default, so dungeons are untouched by a caller that tunes nothing.
  tune = function(params)
    if type(params) ~= "table" then return false end
    for key, value in pairs(params) do
      if tuning[key] ~= nil and (type(value) == "number" or type(value) == "boolean" or type(value) == "string") then
        tuning[key] = value
      end
    end
    return true
  end,
  -- The reason the last consumed observation holds healer damage presses, or
  -- nil. Evidence older than the damage window no longer holds damage.
  offense_hold = function(now)
    if not offense_hold then return nil end
    if type(now) == "number" and type(offense_hold_at) == "number" and
        now - offense_hold_at > tuning.damage_window_ms then return nil end
    return offense_hold
  end,
  -- Planning a custody handoff is not a claim that a cast is currently ready.
  -- Reuse triage rather than duplicating its thresholds in maintenance policy.
  needs_access = function(view, obs)
    local target,rank=choose_cast(view,request_pending,true)
    if target and rank then return true end
    if type(view.patients) == "table" and #view.patients > 0 and
        type(view.spells) == "table" and #view.spells > 0 then return false end
    -- Older Actions builds hide patient/rank rows while another interaction
    -- owns the body. Their raw player vitals and available spell metadata can
    -- still prove that this healer needs access for self/party triage.
    if not obs or not obs.selfGuid then return false end
    local self_heal,ally_heal=false,false
    for _,spell in pairs(obs.spells or {}) do
      if spell.known==true and spell.available==true and spell.metadataKnown==true and spell.capability=="heal" then
        self_heal=true
        if spell.targetRule=="ally" or (spell.maxRange or 0)>0 then ally_heal=true end
      end
    end
    local allies={[obs.selfGuid]=true}
    for _,member in ipairs(((obs.party or {}).group or {}).members or {}) do
      if member.online==true then allies[member.guid]=true end
    end
    for key,patient in pairs(obs.players or {}) do
      if allies[key] and
        (key==obs.selfGuid and self_heal or key~=obs.selfGuid and ally_heal) and
        patient.present==true and patient.aliveKnown==true and patient.alive==true and patient.healthKnown==true and
        patient.mapKnown==true and (patient.mapId or 0)==(obs.mapId or 0) and needs_heal(patient,request_pending) then return true end
    end
    return false
  end,
  on_event = function(event)
    if event.kind == "healing_observation" then
      observation, sequence = event.value, event.sequence
      if observation.visitId ~= visit then
        visit, proposed, last_cast = observation.visitId, nil, nil
        history, rates, offense_hold, offense_hold_at = {}, {}, nil, nil
      end
    elseif event.kind == "healing_request" then
      request_pending = true
    end
    return true
  end,
  decide = function(frame)
    local input = frame.input
    if input.kind ~= "healing" or observation == nil or input.observationSequence ~= sequence then return {} end

    -- A transport or effect receipt cannot make a consumed snapshot fresh.
    local view = observation
    observation, sequence = nil, nil
    local now = type(frame.clock) == "table" and frame.clock.monotonicMs or nil
    record_samples(view, now)
    offense_hold, offense_hold_at = offense_hold_reason(view), now
    -- No earlier pending or UNKNOWN action may block a new heal press.
    -- Caster readiness (movement, a pending cast) is an observation, never
    -- permission to let a teammate die.
    local explicit = request_pending
    local cast = progressing_cast(view)
    if explicit then cast = nil end
    local target, rank = choose_cast(view, explicit, true, input.stationary, cast)
    if view.caster and view.caster.ready == true then request_pending = false end
    if target and useful_cast(view,target,cast) then return {healingCast=cast} end
    if not target or not rank then return {} end
    -- Proposal metadata is not an outcome ledger. The session retains every
    -- reservation and UNKNOWN; a late receipt cannot bind a newer proposal.
    proposed = {target=target.guid, spell=rank.spellId}
    local action = {
      capability = "heal", sessionId = frame.session_id, selfGuid = view.caster.guid,
      targetGuid = target.guid, spellId = rank.spellId,
    }
    if rank.periodic then
      action.capability = "cast_spell"
      action.targets = {mask=2, objectGuid=target.guid}
      return {action=action}
    end
    if target.guid ~= view.caster.guid and target.distance == nil then
      action.rangeUnknown = true
    elseif target.guid ~= view.caster.guid and not range_allows_cast(rank, target.distance) then
      action.needsApproach = true
      action.rangeYards, action.minRangeYards, action.requireLos = rank.maxRange, rank.minRange, true
    end
    return {action = action}
  end,
  export_state = function()
    return {version = 1, data = {requestPending=request_pending, visit=visit, proposed=proposed,
      history=history, rates=rates, lastCast=last_cast}}
  end,
  import_state = function(checkpoint)
    if checkpoint.version ~= 1 or type(checkpoint.data) ~= "table" then return false end
    request_pending = checkpoint.data.requestPending == true
    visit, proposed = checkpoint.data.visit, checkpoint.data.proposed
    if proposed ~= nil and type(proposed) ~= "table" then return false end
    last_cast = checkpoint.data.lastCast
    if last_cast and (type(last_cast) ~= "table" or type(last_cast.remaining) ~= "number") then return false end
    -- Incoming-damage evidence (768) is this policy's own state. A host that
    -- re-evaluates the source fresh each tick carries it through the checkpoint;
    -- only well-formed rows are restored, and a checkpoint without them simply
    -- starts history empty.
    history, rates = {}, {}
    local saved_history, saved_rates = checkpoint.data.history, checkpoint.data.rates
    if type(saved_history) == "table" then
      for guid, entry in pairs(saved_history) do
        if type(guid) == "string" and type(entry) == "table" and type(entry.maxHealth) == "number" and
            entry.maxHealth > 0 and type(entry.samples) == "table" then
          local samples = {}
          for _, sample in ipairs(entry.samples) do
            if type(sample) == "table" and type(sample.t) == "number" and type(sample.h) == "number" then
              samples[#samples + 1] = {t = sample.t, h = sample.h}
            end
          end
          history[guid] = {maxHealth = entry.maxHealth, samples = samples}
        end
      end
    end
    if type(saved_rates) == "table" then
      for guid, rate in pairs(saved_rates) do
        if type(guid) == "string" and type(rate) == "table" and type(rate.maxHealth) == "number" and
            type(rate.perSecond) == "number" then
          rates[guid] = {maxHealth = rate.maxHealth, perSecond = rate.perSecond}
        end
      end
    end
    -- Legacy refused/refusalOverflow fields are discarded. They describe
    -- previous failures, never permission to abandon a still-injured patient.
    return true
  end,
}
