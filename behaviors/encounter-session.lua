-- Compose this file after the lexical encounter_tactics module, whose source
-- is encounter-tactics.lua wrapped in a function. Optional encounter_healing
-- and encounter_self_mana modules follow the same composition rule.
-- The host enqueues current observations and calls decide with their sequence.
-- Action proposals bind the exact observation, actor, target and learned spell.
-- encounter_intent may supply the authored plan and damage policy. The
-- reflected game feed supplies observations; it never authors a plan.
local tactics = assert(encounter_tactics)
local spells = assert(encounter_spells)
local classes=assert(encounter_classes,"class policy closure required")
local healing = encounter_healing
local starter_spells = encounter_starter_spells
local self_mana = encounter_self_mana
local support_policy = encounter_support
local loot_roll = encounter_loot_roll
local consumables = encounter_consumables
local auto_equipment = encounter_auto_equipment
local corpse_loot = encounter_corpse_loot
local buffs = encounter_buffs
local death_recovery = encounter_death_recovery
local movement = encounter_movement
local commands = encounter_commands
local spell_invocation = encounter_spell_invocation
local transient_tasks = encounter_tasks
local patrol_policy = encounter_patrol
local flightpoint = encounter_flightpoint
local goal_intent=encounter_goal_intent
local players_policy=encounter_players
local intent = encounter_intent or {}
local party_water = type(intent.partyWater)=="table" and encounter_mana_supply and
    encounter_mana_supply.party_water(intent.partyWater,encounter_trade_consent)
if encounter_priors and encounter_priors.set_role then encounter_priors.set_role(intent.role) end
local state = {bindings={}, defeated={}, controls={}, engaged={}}
-- A recovery channel requires a new sample after reload or action settlement.
local mana_observation, mana_sequence
local observation
local healing_input
local policy_observation
local task_view
local M_proximity_danger -- defined with the proximity guard below
local ranged_config,ranged_status
local prior_intent
local prior_requested_spell
local shot_proposal
local pack_proposal
local task_support_action
local optional_buff_action, idle_recovery_action
local patrol_clearances
local patrol_clearance_projection, patrol_monitor_projection
local unmounted_combat_actions={approach_target=true,melee_start=true,offense=true,cast_spell=true,
    heal=true,cleanse=true,interrupt=true,resurrect=true,sap=true,polymorph=true}
-- Existing interactions yield to observed needs chosen here, never a native
-- emergency controller. Loot closes its actual window through corpse-loot.
local interaction_tuning = {yield_for_healing=true, yield_for_engagement=true}
local terminal = {confirmed=true, failed=true, not_dispatched=true, settled_unverified=true}
local icons = {star=1, circle=2, diamond=3, triangle=4, moon=5, square=6, x=7, skull=8}

local function guid(value)
    if type(value) ~= "string" or #value == 0 or #value > 20 or byte_at(value, 1) == 48 then return end
    for i=1,#value do
        local digit = byte_at(value, i)
        if digit < 48 or digit > 57 then return end
    end
    if #value < 20 or value <= "18446744073709551615" then return value end
end

local function alive(unit)
    return unit and unit.present == true and unit.aliveKnown == true and unit.alive == true
end

local function host_can_decide(obs)
    return obs.hostOwned == true or obs.hostRequested == true or
        (obs.hostOwned == nil and not obs.worldObservationRevision)
end

local function goal_child_kind(command)
    if command.task=="engage" and commands then return "engage" end
    if command.task=="lead_objective" and commands then return "objective" end
    if command.task=="cast_spell" and spell_invocation then return "spell" end
    if transient_tasks and transient_tasks.supports and transient_tasks.supports(command.task) then return "task" end
end
-- Only automatic Warsong unit casts use these request IDs. The transport
-- supplies the action ID for later server results, which omit the request ID.
-- Do not infer a match from the spell or patient of a different press.
local function warsong_unit_event(event)
    local w=state.wsgUnits
    if not w then return end
    if event.kind=="encounter_observation" then
        local o=event.value
        if o.mapId~=489 or w.session~=o.sessionId or w.body~=o.selfGuid or w.visit~=o.visitId then
            state.wsgUnits=nil
        end
        return
    end
    local r=event.receipt
    if not r or not guid(r.action_id) then return end
    local p=r.payload or {}
    local target=p.target_guid
    if p.capability=="approach_target" and r.outcome=="settled_unverified" and
       p.self_guid==w.body and p.visit_id==w.visit and p.native_movement_phase=="in_position" and
       guid(target) and p.policy_request_id and w.recheck[target]==p.policy_request_id then
        w.recheck[target]=nil
    end
    local key=p.policy_request_id or r.action_id
    local press=w.pending[key]
    if not press then return end
    if p.capability~=press.capability or target~=press.target or p.spell_id~=press.spell then
        if r.outcome=="not_dispatched" then w.pending[key]=nil end
        return
    end
    w.pending[key]=nil
    if r.outcome=="transport_accepted" or r.outcome=="unknown" then
        w.pending[r.action_id]=press
    elseif r.outcome=="failed" and target~=w.body and p.server_failure_known and not p.correlation_ambiguous and
           not p.transport_outcome_unknown and (p.server_failure==47 or p.server_failure==97) then
        w.recheck[target]=true
    end
    -- These server replies have an exact request and a known failure code.
    -- The shared movement fallback treats every failed direct heal as spatial.
    return p.capability=="heal" and r.outcome=="failed" and p.server_failure_known
end

local function on_event(event)
    -- Enemy players join the targets before any module reads the observation,
    -- so every module sees one picture (Tyrande, 16 Dec).
    if players_policy and event.kind=="encounter_observation" then event.value=players_policy.admit(event.value) end
    local value=event.kind=="command" and event.value
    if type(value)=="table" and value.task=="engage" and value.expectedCommandSequence~=nil and
       (value.cancel==true or value.enabled==false) then
        -- This producer's scoped cleanup must not reach another task, spell
        -- or objective that happens to reuse the old engage ID.
        return not commands or commands.on_event(event,observation)
    end
    if goal_intent then
        local handled,child,prior=goal_intent.on_event(event,goal_child_kind,transient_tasks)
        if prior and not on_event(prior) then return false end
        if child and not on_event(child) then return false end
        if handled then return true end
    end
    if not classes.on_event(event) then return false end
    if spell_invocation and not spell_invocation.on_event(event) then return false end
    local handled_position=warsong_unit_event(event)
    if movement and not handled_position and not movement.on_event(event) then return false end
    if commands and not commands.on_event(event,observation) then return false end
    if transient_tasks and not transient_tasks.on_event(event) then return false end
    if party_water then party_water.on_event(event,state.partyWater) end
    if flightpoint then flightpoint.on_event(event) end
    if healing and not healing.on_event(event) then return false end
    if self_mana and not self_mana.on_event(event) then return false end
    if support_policy and support_policy.on_event and not support_policy.on_event(event) then return false end
    if auto_equipment and not auto_equipment.on_event(event) then return false end
    if loot_roll and not loot_roll.on_event(event) then return false end
    if consumables and not consumables.on_event(event) then return false end
    if corpse_loot and not corpse_loot.on_event(event) then return false end
    if buffs and not buffs.on_event(event) then return false end
    if death_recovery and not death_recovery.on_event(event) then return false end
    if event.kind == "encounter_observation" then
        local obs = event.value
        observation = obs
        state.sequence = event.sequence
        if patrol_policy and patrol_policy.observe then
            state.patrolMotion=patrol_policy.observe({observation=obs,specification=intent.patrol,
                nowMs=event.clock and event.clock.monotonicMs,sequence=event.sequence,memory=state.patrolMotion})
        end
        if obs.worldObservationRevision then
            state.observation = nil
            if healing and host_can_decide(obs) and obs.healing and
               obs.healing.sessionId == obs.sessionId then
                if not healing.on_event({kind="healing_observation", sequence=event.sequence, value=healing_input(obs)}) then
                    return false
                end
                state.healingSequence = event.sequence
            end
        else
            state.observation = obs
        end
    elseif event.kind == "healing_observation" then
        state.healingSequence = event.sequence
    elseif self_mana and event.kind == "self_mana_observation" then
        mana_observation, mana_sequence = event.value, event.sequence
    end
    if encounter_kite and state.kite and event.receipt then encounter_kite.receipt(state.kite,event.receipt) end
    if state.pulseShot and event.receipt then
        local receipt=event.receipt
        local p=receipt.payload or {}
        local shot=state.pulseShot
        if p.capability=="cast_spell" and p.spell_id==3018 and p.target_guid==shot.target and
           guid(receipt.action_id) and (not shot.actionId or shot.actionId==receipt.action_id) then
            shot.actionId=receipt.action_id
            if receipt.outcome=="confirmed" or receipt.outcome=="not_dispatched" then
                state.pulseShot=nil
            elseif receipt.outcome=="failed" then
                shot.refused=true
            elseif receipt.outcome=="settled_unverified" then
                shot.settled=true
            end
        end
    end
    if event.receipt and terminal[event.receipt.outcome] then
        -- Wait for an updated observation before proposing another action.
        state.settledAt = state.sequence
        mana_observation, mana_sequence = nil, nil
    end
    return true
end

local function export_state()
    local class_state=classes.export_state()
    return {version=1, data={goalIntent=goal_intent and goal_intent.export_state(),classPolicies=class_state,warrior=class_state.classes.warrior,encounter=state,deathRecovery=death_recovery and death_recovery.export_state(),buffs=buffs and buffs.export_state(), healing=healing and healing.export_state(),
                            selfMana=self_mana and self_mana.export_state(), commands=commands and commands.export_state(),
                            tasks=transient_tasks and transient_tasks.export_state(),
                            flightpoint=flightpoint and flightpoint.export_state(),
                            spellInvocation=spell_invocation and spell_invocation.export_state(),
                            support=support_policy and support_policy.export_state and support_policy.export_state(),
                            autoEquipment=auto_equipment and auto_equipment.export_state(),
                            lootRoll=loot_roll and loot_roll.export_state(),
                            consumables=consumables and consumables.export_state(),
                            corpseLoot=corpse_loot and corpse_loot.export_state(),
                            movement=movement and movement.export_state and movement.export_state()}}
end

local function import_state(checkpoint)
    if checkpoint.data and checkpoint.data.goalIntent then
        if goal_intent then
            if not goal_intent.import_state(checkpoint.data.goalIntent,checkpoint.session_id) then return false end
        elseif checkpoint.data.goalIntent.goal then return false end
    end
    if checkpoint.version ~= 1 or type(checkpoint.data) ~= "table" then return false end
    if checkpoint.data.deathRecovery and (not death_recovery or not death_recovery.import_state(checkpoint.data.deathRecovery)) then return false end
    if checkpoint.data.buffs and (not buffs or not buffs.import_state(checkpoint.data.buffs)) then return false end
    local class_state=checkpoint.data.classPolicies
    if not class_state and checkpoint.data.warrior then class_state={version=1,classes={warrior=checkpoint.data.warrior}} end
    if class_state and not classes.import_state(class_state) then return false end
    local saved = checkpoint.data.encounter
    if type(saved) ~= "table" or type(saved.bindings) ~= "table" or type(saved.defeated) ~= "table"
       or type(saved.controls) ~= "table" then return false end
    if saved.observation and (type(saved.observation) ~= "table" or
       saved.observation.sessionId ~= checkpoint.session_id or not guid(saved.sequence)) then return false end
    local heal = checkpoint.data.healing
    if healing and not heal then return false end
    if heal and (not healing or not healing.import_state({
        version=heal.version, data=heal.data, session_id=checkpoint.session_id,
        cursor=checkpoint.cursor, pending=checkpoint.pending
    })) then return false end
    local mana = checkpoint.data.selfMana
    if mana and (not self_mana or type(mana) ~= "table" or not self_mana.import_state({
        version=mana.version, data=mana.data, session_id=checkpoint.session_id,
        cursor=checkpoint.cursor, pending=checkpoint.pending
    })) then return false end
    if checkpoint.data.commands and (not commands or not commands.import_state(checkpoint.data.commands)) then return false end
    if checkpoint.data.tasks and (not transient_tasks or
       not transient_tasks.import_state(checkpoint.data.tasks,checkpoint.restored_from,checkpoint.session_id)) then return false end
    if checkpoint.data.flightpoint and (not flightpoint or not flightpoint.import_state(checkpoint.data.flightpoint)) then return false end
    if checkpoint.data.spellInvocation and (not spell_invocation or not spell_invocation.import_state(checkpoint.data.spellInvocation)) then return false end
    -- A retired control-recovery checkpoint (checkpoint.data.controlRecovery)
    -- held only that selector's blocked revisions; the class break needs none.
    if checkpoint.data.support and (not support_policy or not support_policy.import_state or not support_policy.import_state(checkpoint.data.support)) then return false end
    if checkpoint.data.autoEquipment and (not auto_equipment or not auto_equipment.import_state(checkpoint.data.autoEquipment)) then return false end
    if checkpoint.data.lootRoll and (not loot_roll or not loot_roll.import_state(checkpoint.data.lootRoll)) then return false end
    if checkpoint.data.consumables and (not consumables or not consumables.import_state(checkpoint.data.consumables)) then return false end
    if checkpoint.data.corpseLoot and (not corpse_loot or not corpse_loot.import_state(checkpoint.data.corpseLoot)) then return false end
    if checkpoint.data.movement and (not movement or not movement.import_state or
       not movement.import_state(checkpoint.data.movement)) then return false end
    state = saved
    if party_water then
        -- Keep the original reservation but reacquire actor-local feeds.
        party_water=encounter_mana_supply.party_water(intent.partyWater,encounter_trade_consent)
    elseif state.partyWater and not state.partyWater.ended then
        state.partyWater.ended,state.partyWater.phase=true,"policy_disabled"
    end
    state.engaged = state.engaged or {}
    observation = saved.observation
    mana_observation, mana_sequence = nil, nil
    return true
end

local function classify_target(target,engaged,protected,templates)
    -- Keep the independently editable planning row and raw observation
    -- projection, while traversing the creature's received fields once.
    local observed,planning={},{}
    for key,value in pairs(target) do observed[key]=value;planning[key]=value end
    observed.engaged,observed.protected=engaged,protected
    planning.inCombat,planning.engaged,planning.protected=engaged,engaged,protected
    local health,maxHealth
    if target.healthKnown==true then health,maxHealth=target.health or 0,target.maxHealth or 0 end
    observed.health,observed.maxHealth=health,maxHealth
    planning.health,planning.maxHealth=health,maxHealth
    if target.templateEntry and target.templateEntry==target.entry then
        local template=templates[tostring(target.templateEntry)]
        observed.template,planning.template=template,template
    end
    return observed,planning
end

local function same_map(unit, map)
    return unit and unit.mapKnown == true and unit.mapId == map
end

local function usable_spell(obs, spell, capability)
    local observed = type(spell) == "number" and spell > 0 and spell <= 4294967295 and spell % 1 == 0 and
        (obs.spells or {})[tostring(spell)]
    -- A heal's readiness flag folds in caster movement/cast bookkeeping; it is
    -- an observation, not permission. Known and available is enough to press.
    return observed and observed.known == true and
        (observed.ready == true or capability == "heal" and observed.available == true) and
        (not obs.worldObservationRevision or observed.capability == capability)
end

-- A clear spot at spell reach of a patient standing inside a creature
-- clearance. Candidates: a ring of reach-3 yd around the patient, outside
-- every clearance region (the same level-adjusted regions the routes use).
-- Grommash, review of 932: each is validated first (heal_reach: floor at
-- the patient's height, sight to him), then walked to one at a time; a walk
-- is re-sent only after the last one ended, and a point whose walk was
-- refused, ended short or still left him out of reach is excluded. With
-- every point excluded the healer holds and reports it. The set restarts
-- when the patient moves moved_yards.
local heal_fallback_tuning={margin_yards=3,directions=16,moved_yards=5,arrive_yards=3}
local function heal_point_key(q) return math.floor(q.x*2+.5)..":"..math.floor(q.y*2+.5) end
local function heal_clearance_fallback(obs, frame, support)
    local players=obs.players or {}
    local me,pat=players[obs.selfGuid],players[support.targetGuid]
    local function num(v) return type(v)=="number" and v==v and v>-math.huge and v<math.huge end
    if not (me and pat and num(me.x) and num(me.y) and num(me.z) and num(pat.x) and num(pat.y) and num(pat.z)) then
        return {reason="position_unknown"}
    end
    local tuning=heal_fallback_tuning
    local rank=(obs.spells or {})[tostring(support.spellId)]
    local reach=rank and num(rank.maxRange) and rank.maxRange or 40
    local d=math.sqrt((me.x-pat.x)^2+(me.y-pat.y)^2+(me.z-pat.z)^2)
    if d<=reach then return {reason="heal_from_here",yards=math.floor(d+.5)} end
    if not (transient_tasks and transient_tasks.outcome) then return {reason="heal_reach_unavailable"} end
    -- Grommash, review of 932: a command finishes the body's current task
    -- (and a go_to can end a plan the body owns). Under a hold (wait_for_pull,
    -- wait_here) the fallback sends nothing: heal from here or hold. Otherwise
    -- it acts only when no other task runs or waits; its own read or walk may.
    local A=transient_tasks.active and transient_tasks.active()
    if A then
        local h=type(state.healReach)=="table" and state.healReach or {}
        for _,t in ipairs({A.current or false,A.next or false}) do
            if t and (t.kind=="wait_for_pull" or t.kind=="wait_here") then
                return {reason="hold_out_of_reach",task=t.id,yards=math.floor(d+.5)}
            end
        end
        for _,t in ipairs({A.current or false,A.next or false}) do
            if t and t.id~=h.readId and t.id~=h.walkId then return {reason="task_busy",task=t.id} end
        end
        if A.plan then return {reason="task_busy",task=A.plan} end
    end
    local H=state.healReach
    if type(H)~="table" or H.patient~=support.targetGuid or H.visitId~=obs.visitId or
       (H.origin.x-pat.x)^2+(H.origin.y-pat.y)^2>tuning.moved_yards^2 then
        H={patient=support.targetGuid,visitId=obs.visitId,origin={x=pat.x,y=pat.y,z=pat.z},excluded={},serial=(type(H)=="table" and H.serial or 0)}
        state.healReach=H
    end
    if H.walkId then
        local o=transient_tasks.outcome(H.walkId)
        if o=="running" then return {reason="walk_to_clear_reach",to=H.walkTo,id=H.walkId} end
        -- Reached or not, this point is spent: we stand there now (still
        -- out of reach, or the next tick heals from here) or it failed.
        H.excluded[H.walkKey]=o or "walk_ended"
        H.walkId=nil
    end
    if H.readId then
        local o,last=transient_tasks.outcome(H.readId)
        if o=="running" then return {reason="validating_reach_points",id=H.readId} end
        H.readId=nil;H.readReason=o
        H.valid=type(last)=="table" and type(last.points)=="table" and last.points or {}
    end
    if not H.valid then
        local cl=encounter_movement_points and encounter_movement_points.creature_clearances and
            encounter_movement_points.creature_clearances(obs,{}) or {}
        local ring=reach-tuning.margin_yards
        local cands={}
        for i=0,tuning.directions-1 do
            local a=i*6.283185307179586/tuning.directions
            local c={x=pat.x+ring*math.cos(a),y=pat.y+ring*math.sin(a),z=pat.z}
            local clear=not H.excluded[heal_point_key(c)]
            for g,radius in pairs(cl) do
                local u=(obs.targets or {})[g]
                if not clear then break end
                if u and num(u.x) and num(u.y) and num(u.z) and num(radius) and math.abs(u.z-c.z)<=10 and
                   (u.x-c.x)^2+(u.y-c.y)^2<radius*radius then clear=false end
            end
            if clear then c.d=(c.x-me.x)^2+(c.y-me.y)^2;cands[#cands+1]=c end
        end
        -- Nearest first (insertion sort: no table library in the sandbox).
        for i=2,#cands do local v=cands[i];local j=i-1
            while j>=1 and cands[j].d>v.d do cands[j+1]=cands[j];j=j-1 end
            cands[j+1]=v end
        if #cands==0 then H.valid={};return {reason="no_clear_reach_hold",yards=math.floor(d+.5)} end
        local pts={}
        for _,c in ipairs(cands) do pts[#pts+1]={x=c.x,y=c.y,z=c.z} end
        H.serial=H.serial+1
        local rid="heal-read-"..tostring(obs.selfGuid).."-"..H.serial
        transient_tasks.on_event({kind="command",value={task="heal_reach",id=rid,patientGuid=support.targetGuid,
            patient={x=pat.x,y=pat.y,z=pat.z},points=pts}})
        if transient_tasks.outcome(rid)~="running" then return {reason="heal_reach_not_admitted"} end
        H.readId=rid
        return {reason="validating_reach_points",id=rid}
    end
    local best
    for _,q in ipairs(H.valid) do
        if not H.excluded[heal_point_key(q)] then best=q;break end
    end
    if not best then return {reason="no_clear_reach_hold",yards=math.floor(d+.5),excluded=H.excluded,read=H.readReason} end
    H.serial=H.serial+1
    local wid="heal-reach-"..tostring(obs.selfGuid).."-"..H.serial
    transient_tasks.on_event({kind="command",value={task="go_to",id=wid,mapId=obs.mapId,x=best.x,y=best.y,z=best.z,arrivalDistance=2}})
    if transient_tasks.outcome(wid)~="running" then H.excluded[heal_point_key(best)]="walk_not_admitted";return {reason="walk_not_admitted"} end
    H.walkId,H.walkTo,H.walkKey=wid,{x=best.x,y=best.y,z=best.z},heal_point_key(best)
    return {reason="walk_to_clear_reach",to=H.walkTo,id=wid}
end
local function proposal(obs, kind, target, spell)
    local action = {capability=kind, sessionId=obs.sessionId, selfGuid=obs.selfGuid,
            targetGuid=target, spellId=spell, visitId=obs.visitId, observationSequence=state.sequence}
    if kind=="offense" and obs.mapId==489 and (obs.hostilePlayers or {})[target] and
       ((obs.spells or {})[tostring(spell)] or {}).capability=="generic" then
        action.capability="cast_spell"
        action.targets={mask=2,objectGuid=target}
    end
    return action
end

-- An accepted heal still awaiting its result does not own movement. Keep
-- the observed range decision even when such a receipt is outstanding.
local function only_heal_receipts(obs,frame)
    if frame.pending_truncated then return false end
    for _,row in ipairs(frame.pending) do
        local a=row.action or {}
        local press=state.wsgUnits and state.wsgUnits.pending[row.action_id]
        local periodic=a.capability=="cast_spell" and press and press.periodic and
            press.spell==a.spellId and press.target==a.targetGuid
        if row.outcome~="transport_accepted" or not (a.capability=="heal" or periodic) or
           a.sessionId~=obs.sessionId or a.selfGuid~=obs.selfGuid or a.visitId~=obs.visitId then return false end
    end
    return true
end

local function known_runner(target)
    return target.unitFlagsKnown == true and type(target.unitFlags) == "number" and
           math.floor(target.unitFlags / 8388608) % 2 == 1 and target.healthKnown == true and
           type(target.health) == "number" and type(target.maxHealth) == "number" and
           target.health > 0 and target.health * 4 <= target.maxHealth
end

local function current_visit(obs)
    return type(obs.mapId) == "number" and type(obs.visitId) == "string" and #obs.visitId > 0 and
        #obs.visitId <= 80 and (not obs.worldObservationRevision or guid(obs.visitId))
end

local function bound_plan(obs)
    local plan, group = obs.plan or intent.plan or {}, (obs.party or {}).group or {}
    if type(plan.id) ~= "string" or #plan.id == 0 or #plan.id > 80 or not current_visit(obs) or
       not group.known or not group.inGroup or not guid(group.groupGuid) or not guid(group.leaderGuid) or
       plan.groupGuid ~= group.groupGuid or plan.leaderGuid ~= group.leaderGuid then return end
    return plan
end

local function active_aura(aura, row)
    return aura.casterGuid == row.casterGuid and aura.spellId == row.spellId and guid(aura.revision) and
        (not aura.durationKnown or type(aura.remainingMs) == "number" and aura.remainingMs > 0)
end

local function pulse_radius(obs,target)
    return not ranged_config and encounter_priors and encounter_priors.pulse_radius and
        encounter_priors.pulse_radius(obs,target)
end

-- Whether this body walks toward the shared focus to reach it for damage.
-- Authored intent may set offenseApproach; a healer holds by default.
local function offense_approach()
    if intent.offenseApproach~=nil then return intent.offenseApproach==true end
    return intent.role~="healer"
end

-- Set each encounter decision from the healing policy's own triage. While an
-- ally is below the standing threshold or losing health fast, a healer starts
-- no new damage press; explicit commands and requested spells are unaffected.
local healer_offense_hold

local function damage_spell(obs, target, options)
    if healer_offense_hold then return end
    if encounter_priors and target then
        local allowed=encounter_priors.admission(obs,tostring(target.guid),prior_intent and prior_intent.explicitPullGuid)
        if not allowed then return end
    end
    options = options or {}
    local burst = state.burstIntent
    if burst and target and tostring(target.guid) == burst.targetGuid then
        options.burst, options.burst_reason = true, burst.reason
    end
    local radius=target and pulse_radius(obs,tostring(target.guid))
    if radius then options.ranged_only=true;options.minimum_max_range=radius end
    if obs.mapId==489 and target and target.player and not options.genericDamageFamily then
        local class=classes.for_player((obs.players or {})[obs.selfGuid])
        if class then options.genericDamageFamily=class.wsg_damage_family end
    end
    if ranged_config and target and target.entry==ranged_config.creatureEntry then
        options.ranged_only=true;options.minimum_max_range=ranged_config.minRangeYards+2*ranged_config.clearanceYards
    end
    -- The positioning pass scores even out-of-reach attacks. Use a ready
    -- Hunter attack here first, before closing for a stronger melee rank.
    if obs.mapId==489 and target and target.player and options.genericDamageFamily and
       options.require_ready==false then
        options.require_ready=true
        local ready=spells.damage_spell(obs,target,obs.damage or intent.damage,options)
        options.require_ready=false
        if ready then return ready end
    end
    return spells.damage_spell(obs, target, obs.damage or intent.damage, options)
end

local function warsong_unit_spell(class,spell)
    return class and spell and spell.known and spell.metadataKnown and spell.capability=="generic" and
        spell.familyId and (spell.familyId==class.wsg_damage_family or
        healing and spell.familyId==class.wsg_periodic_heal)
end

local function owns_current_observation(obs, frame, self)
    if frame.input.kind ~= "encounter" or frame.input.observationSequence ~= state.sequence or
       not host_can_decide(obs) or obs.spellbookKnown ~= true or not alive(self) or
       not same_map(self, obs.mapId) then return false end
    if obs.meleeKnown == true then return true end
    local nav=obs.navigation or {}
    if (nav.groundMount or {}).ready == true then return true end
    if spell_invocation and spell_invocation.pending() then return true end
    if classes.control_kinds and classes.control_kinds(obs) then return true end
    local class=obs.mapId==489 and classes.for_player(self)
    for _, spell in pairs(obs.spells or {}) do
        if spell.known == true and (spell.capability == "offense" or healing and spell.capability == "heal" or
            warsong_unit_spell(class,spell) or
            (spell.groundMountSpeedPercent or 0)>0 and movement and (nav.following==true or
             movement.follow_owner_by_default==true and nav.followRevision=="0")) then return true end
    end
    return false
end

-- These are policy tuning, not transport admission rules. Attack observations
-- remain available even when their victim died or is not in this party.
local engagement_tuning = {recent_attack_ms=5000, sustained_attack_ms=30000}
local function witnessed_attack(obs, target, npc, members)
    if not alive(npc) then return false end
    local raw = npc.attackObservation
    if type(raw) ~= "table" then
        -- Compatibility for an explicitly older harness, never a second
        -- classifier running alongside raw observations from a current one.
        local old = (obs.engagement or {})[target]
        local victim = old and guid(old.victimGuid)
        return npc.engaged == true and victim and (victim == obs.selfGuid or members[victim]) and
               same_map((obs.players or {})[victim], obs.mapId)
    end
    local victim = raw.victimKnown == true and guid(raw.victimGuid)
    local player = victim and (obs.players or {})[victim]
    if not victim or not (victim == obs.selfGuid or members[victim]) or not player or
       player.present ~= true or not same_map(player, obs.mapId) then return false end
    if raw.targetKnown == true and raw.targetGuid ~= victim then return false end
    local age = tonumber(raw.ageMs or "0")
    if not age or age < 0 or age - age ~= 0 then return false end
    -- A witnessed attack remains relevant when its victim has just died; that
    -- is when living teammates most need to finish the same encounter.
    if age <= engagement_tuning.recent_attack_ms then return true end
    if player.combatKnown ~= true or player.inCombat ~= true then return false end
    if age <= engagement_tuning.sustained_attack_ms then return true end
    local flags = npc.unitFlags or 0
    return raw.targetKnown == true and raw.targetGuid == victim and npc.unitFlagsKnown == true and
           type(flags) == "number" and flags >= 0 and flags <= 4294967295 and math.floor(flags / 524288) % 2 == 1
end

-- Reuse the same Lua witness rules for healing urgency. The harness reports
-- raw attack relations and mechanics; it does not rank patients by freshness.
healing_input = function(obs)
    local view = {}
    for key,value in pairs(obs.healing or {}) do view[key]=value end
    view.visitId = obs.visitId
    local self = (obs.players or {})[obs.selfGuid]
    view.casterMotionUnknown = self and (self.positionKnown ~= true or self.movementKnown ~= true)
    view.patients = {}
    if #((obs.healing or {}).patients or {})==0 then return view end
    local eligible = {}
    for _,patient in ipairs((obs.healing or {}).patients or {}) do eligible[patient.guid]=true end
    local attacked={}
    for target,npc in pairs(obs.targets or {}) do
        if witnessed_attack(obs,target,npc,eligible) then
            local raw=npc.attackObservation
            local victim=type(raw)=="table" and raw.victimGuid or ((obs.engagement or {})[target] or {}).victimGuid
            if victim then attacked[victim]=true end
        end
    end
    for _,patient in ipairs((obs.healing or {}).patients or {}) do
        local copy = {}
        for key,value in pairs(patient) do copy[key]=value end
        copy.underAttack=attacked[patient.guid]==true
        view.patients[#view.patients+1]=copy
    end
    local class=obs.mapId==489 and classes.for_player(self)
    if class and class.wsg_periodic_heal and healing.warsong_input then
        healing.warsong_input(view,obs,self,class.wsg_periodic_heal,spells)
    end
    return view
end

local function current_attack_hint(npc, witnessed)
    if witnessed then return true end
    local raw = npc.attackObservation
    if type(raw) ~= "table" then return npc.engaged == true end
    local age = tonumber(raw.ageMs or "0")
    -- Changing to a new victim does not retire an existing encounter. This
    -- evidence preserves history; it cannot admit a new foreign-party pull.
    return raw.victimKnown == true and guid(raw.victimGuid) and age and age >= 0 and
           age - age == 0 and age <= engagement_tuning.recent_attack_ms
end

local function observe_targets(obs, members)
    local targets, auras, protected = {}, {}, {}
    local classified = {}
    for key, value in pairs(obs) do classified[key] = value end
    classified.targets, classified.engagement = {}, {}
    -- Read CC reservations before evaluating reset evidence. Full health is
    -- normal under Polymorph and must not erase an active encounter target.
    for _, aura in ipairs(obs.protectedAuras or {}) do protected[aura.targetGuid] = true end
    for target, aura in pairs(obs.controlObserved or {}) do
        if aura.active == true then protected[target] = true end
    end
    state.engaged = state.engaged or {}
    local in_combat = false
    local ids=tactics.target_ids and tactics.target_ids(obs.targets)
    local templates=obs.creatureTemplates or {}
    for target, npc in pairs(obs.targets or {}) do
        if (ids and ids[target] or not ids and guid(target)) and same_map(npc, obs.mapId) then
            local witnessed = witnessed_attack(obs, target, npc, members)
            if witnessed then state.engaged[target] = true end
            local reserved = npc.protected == true or state.controls[target] == true or protected[target] == true or
                (commands and commands.banish_aura and commands.banish_aura(npc)~=nil) or false
            local flags = npc.unitFlags or 0 -- Known protobuf flags omit an explicit zero.
            local reset = alive(npc) and npc.unitFlagsKnown == true and type(flags) == "number" and
                flags >= 0 and flags <= 4294967295 and math.floor(flags / 524288) % 2 == 0 and
                not current_attack_hint(npc, witnessed) and npc.healthKnown == true and type(npc.health) == "number" and
                npc.health > 0 and npc.health == npc.maxHealth and not reserved
            -- Death or a positively observed full evade reset ends historical
            -- engagement. Losing/changing the victim alone never ends it.
            if npc.aliveKnown == true and npc.alive == false or reset then state.engaged[target] = nil end
            local engaged = state.engaged[target] == true
            classified.targets[target],targets[target]=classify_target(npc,engaged,reserved,templates)
            if witnessed then
                local attack = type(npc.attackObservation) == "table" and npc.attackObservation or (obs.engagement or {})[target]
                classified.engagement[target] = {victimGuid=attack.victimGuid,ageMs=attack.ageMs or "0"}
            end
            if engaged and alive(npc) then in_combat = true end
        end
    end
    -- These are actual current cast observations exposed with learned
    -- interrupt options. Absence is unknown, not evidence of no enemy heal.
    for _, cast in ipairs((obs.support or {}).interrupts or {}) do
        local target = targets[cast.targetGuid]
        if target and cast.healing == true and guid(cast.castRevision) and
           type(cast.remainingMs) == "number" and cast.remainingMs > 0 then
            target.healingCastKnown = true
            target.healingCastRemainingMs = math.min(target.healingCastRemainingMs or cast.remainingMs, cast.remainingMs)
        end
    end
    for _, aura in ipairs(obs.protectedAuras or {}) do
        local target = targets[aura.targetGuid]
        if target then
            target.protected = true
            local rows = auras[aura.targetGuid] or {}
            rows[#rows+1] = aura
            auras[aura.targetGuid] = rows
        end
    end
    for guid, aura in pairs(obs.controlObserved or {}) do
        if targets[guid] and aura.active == true then
            targets[guid].protected = true
            local rows = auras[guid] or {}
            rows[#rows+1] = aura
            auras[guid] = rows
        end
    end
    return targets, auras, in_combat, classified
end

local function marked_plan(frame, obs, plan, targets, auras, in_combat)
    local party = obs.party
    local group, feed = party.group, party.raidTargets or {}
    local confirmed, pending = {}, {}
    for _, row in ipairs(plan.controls or {}) do
        local target = state.bindings[row.mark]
        if feed.groupGuid == group.groupGuid then
            for _, mark in ipairs(feed.marks or {}) do
                if mark.icon == icons[row.mark] then
                    -- Preserve observed reservations while a full current
                    -- list is unavailable, without rebinding the authored plan.
                    if targets[mark.targetGuid] then targets[mark.targetGuid].protected = true end
                    target = target or mark.targetGuid
                end
            end
        end
        if guid(target) then
            for _, aura in ipairs(auras[target] or {}) do
                if active_aura(aura, row) then
                    local remaining = aura.durationKnown and aura.remainingMs or nil
                    local earlier = confirmed[target]
                    if not earlier or remaining and (not earlier.remainingMs or remaining > earlier.remainingMs) then
                        confirmed[target] = {known=true, active=true, technique=row.technique, remainingMs=remaining}
                    end
                end
            end
            if row.casterGuid == obs.selfGuid and #frame.pending > 0 then pending[target] = true end
        end
    end
    local revision, prior = guid(feed.revision), state.markRevision
    local stale = feed.complete ~= true or feed.groupGuid ~= group.groupGuid or
        not revision or prior and (#revision < #prior or #revision == #prior and revision < prior)
    local marked = tactics.decide({
        plan=plan, party=stale and {group=group} or party, targets=targets,
        bindings=state.bindings, defeated=state.defeated,
        capabilities=obs.controlCapabilities, controlObserved=confirmed, controlPending=pending, inCombat=in_combat,
    })
    state.bindings, state.defeated = marked.bindings, marked.defeated
    if not stale then state.markRevision = revision end
    for _, row in ipairs(plan.controls or {}) do
        local target = state.bindings[row.mark]
        if target then state.controls[target] = true end
    end
    local all_control_observed = true
    for target in pairs(state.controls) do
        if targets[target] then targets[target].protected = true end
        if alive(targets[target]) and not confirmed[target] then all_control_observed = false end
    end
    return marked, stale, all_control_observed
end

local function decide_encounter(frame)
    policy_observation=nil
    task_view=nil
    task_support_action=nil
    optional_buff_action,idle_recovery_action=nil,nil
    local out = {queue={}, protected={}, phase="waiting_for_encounter_observation"}
    local obs = observation
    if not obs or obs.sessionId ~= frame.session_id or not guid(obs.selfGuid) or not current_visit(obs) then return out end
    local plan = bound_plan(obs)
    local group, players = (obs.party or {}).group or {}, obs.players or {}
    if state.visitId == obs.visitId and state.mapId ~= obs.mapId then
        out.phase = "encounter_identity_changed"; return out
    end
    if state.visitId ~= obs.visitId or plan and state.planId ~= plan.id then
        state.visitId, state.mapId = obs.visitId, obs.mapId
        state.planId, state.groupGuid, state.leaderGuid = plan and plan.id, group.groupGuid, group.leaderGuid
        state.bindings, state.defeated, state.controls, state.engaged = {}, {}, {}, {}
        state.started, state.focusGuid, state.markRevision = false, nil, nil
    end
    if plan and (state.groupGuid ~= group.groupGuid or state.leaderGuid ~= group.leaderGuid) then
        out.phase = "encounter_identity_changed"
        plan = nil
    elseif not plan then
        out.phase = "waiting_for_bound_group"
    end

    local members = {}
    if group.known == true and group.inGroup == true and guid(group.groupGuid) then
        for _, member in ipairs(group.members or {}) do
            if guid(member.guid) then members[member.guid] = member.online == true end
        end
    end
    local targets, auras, in_combat, classified = observe_targets(obs, members)
    -- All consumers use the same Lua engagement result: queue/execution,
    -- interrupts, automatic CC, temporary tasks and mana recovery. The raw
    -- ingress observation remains unchanged for checkpoint and inspection.
    obs, policy_observation = classified, classified
    local marked, stale, all_control_observed
    if plan then
        marked, stale, all_control_observed = marked_plan(frame, obs, plan, targets, auras, in_combat)
        out.phase = marked.phase
    end
    local has_binding = false
    for _ in pairs(state.bindings) do has_binding = true; break end
    local fallback = not plan or stale or not has_binding or marked.phase == "waiting_for_actual_group_leader"
    local order, queue_targets = {}, targets
    if fallback then
        -- Maintain the same full queue between pulls and during combat.
        -- Marks change priority; engagement determines which rows may fight.
        local marks = (obs.party or {}).raidTargets or {}
        if marks.complete == true and marks.groupGuid == group.groupGuid then
            for _, icon in ipairs({8, 7, 4, 1, 2, 3, 6, 5}) do
                for _, row in ipairs(marks.marks or {}) do
                    if row.icon == icon then order[#order+1] = row.targetGuid end
                end
            end
        end
    else
        for _, mark in ipairs(plan.killOrder or {}) do
            local target = state.bindings[mark]
            if target and (not targets[target] or not targets[target].protected) then order[#order+1] = target end
        end
    end
    local leader = players[group.leaderGuid]
    local leader_alive = alive(leader)
    if commands and commands.objective_authorized then
        for id, target in pairs(targets) do
            if commands.objective_authorized(id) then target.objectiveAuthorized = true end
        end
    end
    local directive = commands and commands.queue_intent(obs,frame,next(state.engaged)~=nil) or {}
    local push=commands and commands.lyceum_push and commands.lyceum_push(obs)
    if push then out.lyceumPush={phase="holding_party"} end
    if directive.killOrder and #directive.killOrder > 0 then order = directive.killOrder end
    prior_intent=directive
    if directive.pullGuid and targets[directive.pullGuid] then
        targets[directive.pullGuid].pullRequested=true
        if obs.targets[directive.pullGuid] then obs.targets[directive.pullGuid].pullRequested=true end
        local explicit={directive.pullGuid}
        for _,target in ipairs(order) do if target~=directive.pullGuid then explicit[#explicit+1]=target end end
        order=explicit
    end
    local queue = tactics.decide({
        kind="combat_queue", targets=queue_targets, explicitOrder=order,
        currentFocus=not fallback and state.focusGuid or nil,
        ownerFocus=directive.focusGuid or leader_alive and obs.observedOwnerFocus or nil,
        partyDPS=obs.partyDPS or intent.partyDPS, switchSeconds=obs.switchSeconds or intent.switchSeconds,
        tuning=intent.targetTuning,
    })
    local first_focus = queue.focusGuid
    local reserved = false
    for target in pairs(directive.controlTargets or {}) do
        if targets[target] and target ~= first_focus then
            targets[target].protected = true
            reserved = true
        end
    end
    if reserved then
        queue = tactics.decide({kind="combat_queue", targets=targets, explicitOrder=order,
            ownerFocus=directive.focusGuid or leader_alive and obs.observedOwnerFocus or nil,
            partyDPS=obs.partyDPS or intent.partyDPS, switchSeconds=obs.switchSeconds or intent.switchSeconds,
            tuning=intent.targetTuning})
    end
    -- The global queue still retains future candidates during a fight. They
    -- are not the next pull until the present encounter (including CC) ends.
    -- Qualify observed roaming threats through the existing patrol tracker.
    if patrol_policy and intent.patrol and frame.input.kind=="encounter" and
       frame.input.observationSequence==state.sequence and host_can_decide(obs) and type(frame.clock)=="table" then
        local clearances=patrol_clearances(obs)
        local patrol=patrol_policy.decide({observation=observation,specification=intent.patrol,
            nowMs=frame.clock.monotonicMs,sequence=state.sequence,memory=state.patrol,
            workingArea=commands and commands.patrol_area and commands.patrol_area(obs),motionMemory=state.patrolMotion,
            clearances=clearances,queue=queue.queue,engaged=state.engaged,inCombat=in_combat,pending=#frame.pending>0,requireOrdinaryOutOfCombatMotion=true})
        out.patrolPlan,state.patrol=patrol.plan,patrol.memory
    elseif patrol_policy and intent.patrol then
        out.patrolPlan={phase="hold",reason="current_encounter_sequence_required",gameEffectClaimed=false}
    end
    local patrol=out.patrolPlan
    local explicit=directive.explicitPullGuid or directive.focusGuid or #(directive.killOrder or {})>0 or
        directive.pullGuid and directive.pullGuid~=directive.objectivePull
    if patrol and patrol.phase=="isolate_patrol" and not explicit and not in_combat and #frame.pending==0 and
       commands and commands.patrol_first and commands.patrol_first(frame,obs,patrol.targetGuid) then
        local prior=directive.objectivePull
        if prior and prior~=patrol.targetGuid then
            targets[prior].pullRequested=nil
            if obs.targets[prior] then obs.targets[prior].pullRequested=nil end
            directive=commands.queue_intent(obs,frame,false);prior_intent=directive
        end
        local preferred={patrol.targetGuid}
        for _,id in ipairs(order) do if id~=patrol.targetGuid then preferred[#preferred+1]=id end end
        order=preferred
        queue=tactics.decide({kind="combat_queue",targets=queue_targets,explicitOrder=order,
            currentFocus=not fallback and state.focusGuid or nil,
            ownerFocus=directive.focusGuid or leader_alive and obs.observedOwnerFocus or nil,
            partyDPS=obs.partyDPS or intent.partyDPS,switchSeconds=obs.switchSeconds or intent.switchSeconds,tuning=intent.targetTuning})
        first_focus=queue.focusGuid
        patrol.priorityApplied=true
    end
    out.queue,out.burstIntent,state.burstIntent=queue.queue,queue.burstIntent,queue.burstIntent
    out.nextPullGuid=not in_combat and queue.queue[1] and queue.queue[1].targetGuid or nil
    for _, row in ipairs(queue.queue) do
        if row.protected then out.protected[#out.protected+1] = row.targetGuid end
    end
    -- The maintained queue is also the execution policy. Plans reserve CC
    -- and guide order; they cannot make an already-engaged enemy disappear
    -- because Skull, the leader, or another control is not currently ready.
    if queue.focusGuid then
        out.focusGuid, state.focusGuid = queue.focusGuid, queue.focusGuid
        out.phase = targets[queue.focusGuid] and targets[queue.focusGuid].engaged==true and
            (fallback and "engaged_defense" or "engaged_focus") or "future_pull_focus"
    end
    -- A tank may redirect only its own swing and approach to an engaged enemy
    -- that is attacking an ally. The shared queue and kill order are unchanged.
    if out.focusGuid and intent.role=="tank" and classes and classes.threat_focus then
        local loose=classes.threat_focus(frame,obs,out.focusGuid,queue.queue,movement and movement.current_pose)
        local row=loose and targets[loose]
        if loose~=out.focusGuid and row and row.engaged==true and not row.protected then
            out.tankThreatFocus={targetGuid=loose,killFocusGuid=out.focusGuid}
            out.focusGuid=loose
        end
    end
    local control = not fallback and leader_alive and marked.phase == "apply_control" and marked.control

    local self = players[obs.selfGuid]
    if owns_current_observation(obs, frame, self) then
        out.encounterOwnership = {visitId=obs.visitId, observationSequence=state.sequence,
            resurrection=support_policy ~= nil, interrupts=support_policy ~= nil}
    end
    if transient_tasks then
        local current=host_can_decide(obs) and obs.hostOwned==true and frame.input.observationSequence==state.sequence and
            state.settledAt~=state.sequence
        local available=current
        local travel_safe=commands.ranged_travel_safe(obs,ranged_config,in_combat)
        task_view=transient_tasks.step(obs,frame,state.sequence,targets,in_combat,available,
            ranged_config and ranged_config.origin=="learned_prior" and not travel_safe,goal_intent and goal_intent.instance and goal_intent.instance())
        task_view.rangedTravelSafe=travel_safe
        out.task=task_view.status
        if transient_tasks.withholds_assistance and transient_tasks.withholds_assistance() then
            local swinging=guid(obs.activeMeleeTargetGuid)
            if available and alive(self) and swinging then
                out.action=proposal(obs,"melee_stop",swinging)
            elseif available then
                out.action=task_view.action
            end
            return out
        end
        if current and obs.sessionId==frame.session_id and current_visit(obs) and task_view.castLeaseRenewal then
            task_view.action=task_view.castLeaseRenewal
            out.task.phase="renewing_pending_cast_movement"
            out.action=task_view.action;return out
        end
        if available and (task_view.stationary or not alive(self)) and task_view.action then
            out.action=task_view.action;return out
        end
    end
    if not host_can_decide(obs) or fallback and obs.hostOwned ~= true or
       frame.input.observationSequence ~= state.sequence or state.settledAt == state.sequence or
       not alive(self) or not same_map(self, obs.mapId) then
        return out
    end
    -- An earlier pending or UNKNOWN action (an unconfirmed approach, a buff)
    -- keeps every other new action fenced, but never stops a heal press.
    local pending_custody = #frame.pending ~= 0
    local function position_for(target, spell, options)
        if not movement or not obs.worldObservationRevision then return end
        local rank = spell and (obs.spells or {})[tostring(spell)]
        if not rank or rank.metadataKnown ~= true then return end
        if ranged_config and ranged_config.bodyStandoff and obs.hostTargetRangeBandSupported~=true then
            -- The outer filter validates finite body inputs against the boss.
            -- A max-range-only native route can run through the pulse on bad LOS.
            out.rangedSpellPosition={targetGuid=target,spellId=spell,rangeYards=rank.maxRange}
            return
        end
        options = options or {}
        if state.wsgUnits and state.wsgUnits.recheck[target] then options.recheck=true end
        if rank.requiresBehind == true then options.behind = true end
        if ranged_config and commands.ranged_options then
            if (obs.targets or {})[target] and obs.targets[target].entry==ranged_config.creatureEntry then options.rangeYards=rank.maxRange-ranged_config.clearanceYards end
            options=commands.ranged_options(obs,ranged_config,target,options)
            if not options then return end
            -- The old actuator cannot admit a band-constrained approach.
            -- Final stance arbitration uses bounded physics-checked ground
            -- inputs instead; never send a max-radius-only approach here.
            if obs.hostTargetRangeBandSupported~=true and (obs.targets or {})[target] and obs.targets[target].entry==ranged_config.creatureEntry then return end
        end
        local result = movement.for_spell(obs, state.sequence, target, rank, options)
        return result.action, result.ready
    end
    -- A queued owner request gets one available turn before automatic help.
    -- A Warsong instant needs no movement ownership. Only final arbitration
    -- commits the request, preserving earlier preparations and receipts.
    if spell_invocation and (not pending_custody or
       spell_invocation.instant_requested and spell_invocation.instant_requested(obs)) then
        local requested,status=spell_invocation.propose(frame,obs,state.sequence,{movement=movement,ranged=ranged_config and function(current,target,options)
            return commands and commands.ranged_options and commands.ranged_options(current,ranged_config,target,options)
        end})
        out.spellInvocation=status
        if transient_tasks and transient_tasks.pull_spell_proposal then
            requested=transient_tasks.pull_spell_proposal(task_view,requested,status) or requested
        end
        if requested then prior_requested_spell=requested;out.action=requested;return out end
    end
    -- The single loss-of-control break decision: a learned class or racial
    -- break, or an equipped item use, for any observed loss of control,
    -- including a server-held body with no reflected fear aura.
    local class_break = not pending_custody and classes.control_break and classes.control_break(frame,obs)
    if class_break then class_break.observationSequence=state.sequence;out.action=class_break;task_support_action=true;return out end
    local interrupt = not pending_custody and support_policy and support_policy.interrupt(obs)
    if interrupt then
        task_support_action=true
        interrupt.observationSequence = state.sequence
        out.action = interrupt
        return out
    end
    -- Self-defense can matter on flag duty even without a selected enemy.
    local class=obs.mapId==489 and classes.for_player(self)
    if class and class.wsg_defense and encounter_kite and encounter_kite.under_melee_pressure then
        local defense=class.wsg_defense(obs,self,state.sequence,encounter_kite.under_melee_pressure,classes.control_kinds,spells)
        if defense then out.action=defense;task_support_action=true;return out end
    end
    local support
    local heal_sequence = obs.healingSequence
    if obs.worldObservationRevision and obs.healing then heal_sequence = state.sequence end
    if healing and
       state.healingSequence and heal_sequence == state.healingSequence then
        local result = healing.decide({session_id=frame.session_id, cursor=frame.cursor, pending=frame.pending, clock=frame.clock,
            input={kind="healing", observationSequence=state.healingSequence,stationary=task_view and task_view.stationary}})
        support = result.action
        out.healingCast = result.healingCast
    end
    healer_offense_hold = intent.role=="healer" and healing and healing.offense_hold and
        healing.offense_hold(type(frame.clock)=="table" and frame.clock.monotonicMs or nil) or nil
    out.healerOffenseHold = healer_offense_hold
    local active_melee = guid(obs.activeMeleeTargetGuid)
    local patient = out.healingCast and out.healingCast.targetGuid or support and support.targetGuid
    local recheck = state.wsgUnits and state.wsgUnits.recheck[patient] and
        not (task_view and (task_view.stationary or task_view.hold))
    if guid(patient) and members[patient]~=false and alive(players[patient]) and same_map(players[patient],obs.mapId) then
        if out.healingCast then task_support_action=true;return out end
        if support.capability=="cast_spell" and support.sessionId==obs.sessionId and support.selfGuid==obs.selfGuid then
            if recheck and (not pending_custody or only_heal_receipts(obs,frame)) then
                out.action=position_for(patient,support.spellId)
                if out.action then task_support_action=true;return out end
            end
            support.visitId,support.observationSequence=obs.visitId,state.sequence
            out.action=support;task_support_action=true;return out
        end
    end
    out.healingCast=nil
    if support and support.capability == "heal" and support.sessionId == obs.sessionId and
       support.selfGuid == obs.selfGuid and guid(support.targetGuid) and members[support.targetGuid] ~= false and
       alive(players[support.targetGuid]) and same_map(players[support.targetGuid], obs.mapId) and
       usable_spell(obs, support.spellId, "heal") then
        task_support_action=true
        if pending_custody and not (obs.mapId==489 and (support.needsApproach or recheck) and
           not active_melee and only_heal_receipts(obs,frame)) then
            out.action = proposal(obs, "heal", support.targetGuid, support.spellId)
        elseif active_melee then
            out.action = proposal(obs, "melee_stop", active_melee)
        else
            local needs_position = support.targetGuid ~= obs.selfGuid and
                (support.needsApproach or recheck or not support.rangeUnknown and movement and movement.needs_position(support.targetGuid))
            local ready = true
            -- Khadgar, 16 Dec (pull-back rule): a body holding for the
            -- leader's pull steps toward an out-of-reach patient only inside
            -- the cleared area, at most hold_heal_step_yards from its hold
            -- anchor. Farther, it holds: the tank brings the pull back to it
            -- (DMW 16 Dec 11:33, the healer walked into the packs).
            -- The hold's anchor once captured; until then, where the body holds.
            local held = task_view and type(task_view.status)=="table" and task_view.status
            -- A popped task leaves its final status visible across decisions and reloads.
            local hold = held and held.kind=="wait_for_pull" and held.phase~="complete" and
                (type(held.anchor)=="table" and held.anchor or players[obs.selfGuid])
            local patient = hold and needs_position and players[support.targetGuid]
            local rank = patient and (obs.spells or {})[tostring(support.spellId)]
            local function num(v) return type(v)=="number" and v==v and v>-math.huge and v<math.huge end
            local reach = rank and num(rank.maxRange) and rank.maxRange or 40
            if patient and num(patient.x) and num(patient.y) and num(hold.x) and num(hold.y) and
               math.sqrt((patient.x-hold.x)^2+(patient.y-hold.y)^2)>reach+(intent.holdHealStepYards or 10) then
                out.healHold = {targetGuid=support.targetGuid, reason="patient_beyond_cleared_area"}
                needs_position, ready = false, false
            end
            -- Gazlowe, 931 follow-up: the approach routes around the creature
            -- clearances, so with the patient (a tank fighting at a pack)
            -- inside one it is refused. Never stand idle while he dies: heal
            -- from here if he is in reach, else walk to a clear spot at spell
            -- reach, else hold for him to come back (reported).
            local tm = obs.targetMovement
            if needs_position and type(tm)=="table" and tostring(tm.targetGuid)==tostring(support.targetGuid) and
               (tm.phase=="creature_clearance_route_unavailable" or tm.clearanceBlock=="goal_inside_clearance") then
                local fallback = heal_clearance_fallback(obs, frame, support)
                out.healFallback = fallback
                if fallback.reason=="heal_from_here" then
                    out.action = proposal(obs, "heal", support.targetGuid, support.spellId)
                elseif fallback.reason=="hold_out_of_reach" then
                    out.healHold = {targetGuid=support.targetGuid, reason="hold_out_of_reach", task=fallback.task}
                elseif task_view and task_view.action then
                    out.action = task_view.action -- the walk to the clear spot
                end
                return out
            end
            if needs_position then out.action, ready = position_for(support.targetGuid, support.spellId) end
            if (ready or out.rangedSpellPosition) and not support.needsApproach then out.action = proposal(obs, "heal", support.targetGuid, support.spellId) end
        end
        return out
    end
    if pending_custody then return out end
    -- Triage remains ahead of cleansing. Patient, harmful aura and learned
    -- dispel priority are all selected by the same editable Lua support policy.
    local cleanse = support_policy and support_policy.cleanse and support_policy.cleanse(obs)
    if cleanse and cleanse.capability=="cleanse" and cleanse.sessionId==obs.sessionId and cleanse.selfGuid==obs.selfGuid and
       guid(cleanse.targetGuid) and members[cleanse.targetGuid] and alive(players[cleanse.targetGuid]) and
       usable_spell(obs,cleanse.spellId,"cleanse") then
        task_support_action=true
        local needs=cleanse.targetGuid~=obs.selfGuid and
            (cleanse.needsApproach or movement and movement.needs_position(cleanse.targetGuid))
        if needs then out.action=position_for(cleanse.targetGuid,cleanse.spellId) end
        if not needs or out.rangedSpellPosition then
            cleanse.needsApproach=nil;cleanse.observationSequence=state.sequence;out.action=cleanse
        end
        return out
    end
    -- Explicit spells, control recovery and useful healing/cleansing above
    -- may interrupt rest. Routine resurrection, combat setup and buffs wait
    -- for this exact positively observed drink to finish.
    local drinking=consumables and consumables.active_drink and consumables.active_drink(frame,obs)
    local resurrection
    if support_policy and movement then
        resurrection,out.resurrectionPosition=support_policy.resurrect(obs,frame,drinking,movement,
            encounter_movement_points and encounter_movement_points.aggro_tuning)
    end
    -- A routine corpse approach cannot spend the turn on a move the task
    -- will discard, or displace the task's own selected action.
    if resurrection and (resurrection.capability~="approach_target" or not task_view or
       not task_view.action and transient_tasks.allow(task_view,obs,resurrection)) then
        resurrection.observationSequence = state.sequence
        out.action = resurrection
        return out
    end
    if drinking then return out end
    if task_view and task_view.action then
        out.action=task_view.action;return out
    end
    local command_action, command_status
    if commands then command_action, command_status = commands.control_action(obs, frame, first_focus or out.focusGuid, control ~= nil and control ~= false,
        function(proposed)return not transient_tasks or transient_tasks.allow(task_view,obs,proposed,commands.explicit_control and commands.explicit_control(proposed)) end) end
    out.controlStatus = command_status
    out.classStatus = classes.status and classes.status(obs) or nil
    if command_action then out.action,out.actionRequestId=command_action,command_action.requestId;return out end
    local function planned_control_action()
        if control and control.casterGuid == obs.selfGuid then
            for _, row in ipairs(plan.controls or {}) do
                local strategy=classes.control(row.technique)
                if control.mark == row.mark and strategy and strategy.planned==true and
                   row.casterGuid == obs.selfGuid and alive(targets[control.targetGuid]) and
                   (obs.targets[control.targetGuid] or {}).positionKnown == true and usable_spell(obs, row.spellId, row.technique) then
                    return position_for(control.targetGuid, row.spellId, {behind=strategy.behind==true}) or
                        proposal(obs, row.technique, control.targetGuid, row.spellId)
                end
            end
        end
    end
    if commands and commands.objective_opening then
        local opening=commands.objective_opening(frame,obs,directive,out)
        if opening then out.action=planned_control_action() or opening.action;return out end
    end
    if push and out.encounterOwnership and not control and not ranged_config and movement and
       not (task_view and (task_view.hold or task_view.task)) and not (spell_invocation and spell_invocation.pending()) then
        local nav=obs.navigation or {}
        local owner=nav.followOwner
        if not nav.motionUnconfirmed and not (nav.movementOwner or {}).active and owner and
           owner.guid==nav.ownerGuid and owner.present and owner.aliveKnown and owner.alive and
           owner.mapKnown and owner.mapId==obs.mapId and owner.positionKnown and not owner.positionInferred and
           not owner.positionEstimated and owner.movementKnown then
            local now=frame.clock.monotonicMs
            if out.focusGuid and commands.pack_cast_available(state.sequence,now) then
                local pack,hits=spells.pack_spell(obs,out.focusGuid,targets,directive.controlTargets or {},movement.current_pose)
                if pack then
                    out.lyceumPush.engagedHits=hits
                    if active_melee then
                        out.lyceumPush.phase="stopping_swing_for_pack"
                        out.action=proposal(obs,"melee_stop",active_melee)
                    elseif self.moving then
                        out.lyceumPush.phase="settling_before_pack_cast"
                        local chase=obs.targetMovement or {}
                        if chase.visitId~=obs.visitId or chase.phase~="stopped" then
                            out.action=movement.stop(obs,state.sequence,obs.selfGuid)
                        end
                    else
                        out.lyceumPush.phase="casting_on_pack"
                        out.action={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
                            observationSequence=state.sequence,spellId=pack.spellId,targets=pack.targets}
                        pack_proposal={action=out.action,gcd=pack.gcd}
                    end
                    return out
                end
            end
            if (owner.moving or push.catchingUp) and movement.follow_formation then
                local formation=movement.follow_formation(frame,obs,state.sequence)
                if formation then
                    push.catchingUp=formation.phase~="within_personal_follow_space" and formation.phase~="within_follow_distance"
                    if owner.moving or push.catchingUp then
                        out.lyceumPush.phase="following_party_advance"
                        local chase=obs.targetMovement or {}
                        if active_melee then out.action=proposal(obs,"melee_stop",active_melee)
                        elseif chase.visitId==obs.visitId and guid(chase.targetGuid) and chase.phase=="approaching" and self.moving then
                            out.action=movement.stop(obs,state.sequence,chase.targetGuid)
                        else out.followFormation=formation end
                        return out
                    end
                end
            end
        end
    end
    if out.focusGuid and not pulse_radius(obs,out.focusGuid) and (not active_melee or active_melee==out.focusGuid) then
        local class_action=classes.choose(frame,obs,obs.targets[out.focusGuid],state.sequence,intent,active_melee~=nil,
            targets,movement and movement.current_pose,out.queue,pulse_radius)
        if class_action then out.action=class_action;return out end
    end
    if active_melee then
        local held = targets[active_melee]
        -- A pending approach still owns the unengaged swing it was moving.
        local hold=directive.holdObjectiveSwing==active_melee and (not out.focusGuid or out.focusGuid==active_melee)
        if obs.targetProtectionOverflow == true or not alive(held) or held.protected or pulse_radius(obs,active_melee) or
           not hold and (not (held.engaged or held.pullRequested) or active_melee ~= out.focusGuid) then
            out.action = proposal(obs, "melee_stop", active_melee)
        elseif not hold then
            -- A mage can inherit a swing from a turn when no damage rank
            -- was available. Let the final spacing pass see this branch too.
            if encounter_kite and encounter_kite.mage(obs,intent,held) then
                out.rangedOffenseEligible=not (task_view and task_view.hold)
            end
            local strike = damage_spell(obs, obs.targets[active_melee], {instant_only=true})
            local rank = strike and (obs.spells or {})[tostring(strike)]
            if obs.mapId==489 and (obs.hostilePlayers or {})[active_melee] and
               warsong_unit_spell(classes.for_player(self),rank) then
                -- The current enemy can leave melee while our swing remains
                -- selected. Use the same rank and position check as at range.
                local approach=position_for(active_melee,strike)
                out.action=approach or proposal(obs,"offense",active_melee,strike)
            elseif rank and rank.weaponStrike == true then
                -- An eligible instant strike already passed current range,
                -- facing and behind facts. Keep running/swinging; only a
                -- rejected cast requires spatial revalidation.
                if movement and movement.needs_position(active_melee) then
                    out.action = position_for(active_melee, strike)
                else
                    out.action = proposal(obs, "offense", active_melee, strike)
                end
            elseif movement and obs.worldObservationRevision then
            local approach = movement.decide(obs, state.sequence, active_melee,
                {rangeYards=intent.meleeRange or 3.5, requireLos=true, requireFacing=true,
                 preferBehind=classes.for_player(self) and classes.for_player(self).prefer_behind==true})
            out.action = approach.action
            end
        end
        return out
    end
    if obs.targetProtectionOverflow == true then return out end
    local planned_control=planned_control_action()
    if planned_control then out.action=planned_control;return out end
    local focus = out.focusGuid and obs.targets[out.focusGuid]
    if focus and focus.positionKnown == true and not offense_approach() then
        -- A healer's damage is opportunistic. It presses a ready damage rank
        -- from where it already stands and never walks toward the enemy: a
        -- tank pulling back to an anchor must not drag its healer out to the
        -- pull point. Stop only this body's own approach to that enemy.
        out.rangedOffenseEligible=not (task_view and task_view.hold)
        out.offenseApproach="held_for_role"
        local chase=obs.targetMovement or {}
        if movement and chase.visitId==obs.visitId and chase.targetGuid==out.focusGuid and chase.phase=="approaching" then
            out.action=movement.stop(obs,state.sequence,out.focusGuid)
            return out
        end
        local spell=damage_spell(obs,focus)
        if spell then out.action=proposal(obs,"offense",out.focusGuid,spell) end
    elseif focus and focus.positionKnown == true then
        out.rangedOffenseEligible=not (task_view and task_view.hold)
        local available = damage_spell(obs, focus, {require_ready=false})
        local rank = available and (obs.spells or {})[tostring(available)]
        -- Keep normal ranged damage available against the pulsing carrier.
        -- Do not substitute a melee chase when its ranged rank is cooling.
        local pulse=pulse_radius(obs,out.focusGuid)
        if pulse then
            local shot=(obs.spells or {})["3018"]
            if not available and shot and shot.known==true and shot.capability=="generic" and
               shot.metadataKnown==true and shot.available==true and type(shot.maxRange)=="number" and shot.maxRange>pulse then
                available,rank=3018,shot
            end
            if not available then return out end
            local from,to=movement and movement.current_pose(self),movement and movement.current_pose(focus)
            if not from or not to or self.positionInferred==true or focus.positionInferred==true or focus.positionEstimated==true then return out end
            local d2=(from.x-to.x)^2+(from.y-to.y)^2+(from.z-to.z)^2
            local lower=math.max(pulse,rank.minRange or 0)
            if d2<=lower^2 or d2>rank.maxRange^2 then
                if d2>rank.maxRange^2 or obs.hostTargetRangeBandSupported==true then
                    out.action=position_for(out.focusGuid,available,obs.hostTargetRangeBandSupported==true and {minRangeYards=lower} or {})
                end
                return out
            end
            if rank.capability=="generic" then
                -- Shoot uses the reflected generic object-target contract.
                -- Preserve a refusal at the same pose and reserve only the
                -- action that survives task, release and hazard arbitration.
                local key=obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..out.focusGuid..":"..
                    tostring(self.positionRevision)..":"..tostring(focus.positionRevision)..":"..tostring(obs.spellbookRevision)
                local last=state.pulseShot
                local now=frame.clock.unixMs
                if last and last.settled and last.key~=key then state.pulseShot=nil end
                if last and last.refused and type(now)=="number" then
                    last.retryAt=last.retryAt or now+2000
                    if last.key~=key or now>=last.retryAt then state.pulseShot=nil end
                end
                if rank.ready==true and self.movementKnown==true and self.moving~=true and
                   (obs.navigation or {}).motionUnconfirmed~=true and not state.pulseShot then
                    out.action={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
                        observationSequence=state.sequence,spellId=available,targets={mask=2,objectGuid=out.focusGuid}}
                    shot_proposal={action=out.action,key=key,target=out.focusGuid}
                end
            else
                local ready=damage_spell(obs,focus)
                if ready then out.action=proposal(obs,"offense",out.focusGuid,ready) end
            end
            return out
        end
        -- Begin a legal swing before pursuing a positional weapon strike.
        -- Subsequent observations keep autoswing active while moving behind.
        local function begin_melee()
            -- START itself can succeed at any distance. Use the ordinary
            -- movement decision to check current range, facing and LOS first.
            if not movement or not obs.worldObservationRevision then return end
            local step=movement.decide(obs,state.sequence,out.focusGuid,
                {rangeYards=intent.meleeRange or 3.5,requireLos=true,requireFacing=true,recheck=directive.recheckMeleeStart})
            return step.action or (step.ready and proposal(obs,"melee_start",out.focusGuid) or nil)
        end
        -- A brief cooldown or an escape must not start another melee
        -- chase. The spacing pass can still choose a step on this turn.
        local stay_ranged=encounter_kite and encounter_kite.mage(obs,intent,focus) and
            (self.casting or (self.gcdRemainingMs or 0)>0 or
             state.kite and (state.kite.stop or state.kite.untilMs and frame.clock.monotonicMs<state.kite.untilMs))
        if not stay_ranged and obs.meleeKnown == true and (not available or rank and rank.weaponStrike == true) then
            if focus.meleeReady == true then
                out.action = begin_melee()
                return out
            end
            local strike = damage_spell(obs, focus, {instant_only=true})
            local instant = strike and (obs.spells or {})[tostring(strike)]
            if instant and instant.weaponStrike == true and
               (not movement or not movement.needs_position(out.focusGuid)) then
                out.action = proposal(obs, "offense", out.focusGuid, strike)
                return out
            elseif movement and obs.worldObservationRevision then
                local step = movement.decide(obs, state.sequence, out.focusGuid,
                    {rangeYards=intent.meleeRange or 3.5, requireLos=true, requireFacing=true})
                out.action = step.action
                return out
            end
        end
        local approach = available and position_for(out.focusGuid, available)
        if approach then out.action = approach
        else
            local spell = damage_spell(obs, focus)
            if spell then
                out.action = proposal(obs, "offense", out.focusGuid, spell)
            elseif not stay_ranged and obs.meleeKnown == true and movement and obs.worldObservationRevision then
                local step = movement.decide(obs, state.sequence, out.focusGuid,
                    {rangeYards=intent.meleeRange or 3.5, requireLos=true, requireFacing=true,
                     preferBehind=classes.for_player(self) and classes.for_player(self).prefer_behind==true})
                out.action = step.action or (step.ready and focus.meleeReady == true and proposal(obs, "melee_start", out.focusGuid) or nil)
            elseif not stay_ranged and focus.meleeReady == true then
                out.action = begin_melee()
            end
        end
    end
    local nav=obs.navigation or {}
    local following=nav.following==true and nav.independent~=true
    if movement and movement.follow_owner_by_default==true and movement.follow_goal then
        local goal=movement.follow_goal(obs)
        if goal then following=goal.active==true end
    end
    local buff = not out.action and not out.focusGuid and buffs and buffs.choose(obs,frame,following)
    if buff then
        local needs=buff.targetGuid~=obs.selfGuid and (buff.needsApproach or
            not following and movement and movement.needs_position(buff.targetGuid))
        if needs then out.action=position_for(buff.targetGuid,buff.spellId) end
        if not needs or out.rangedSpellPosition then
            buff.observationSequence=state.sequence
            out.action=buff
        end
        optional_buff_action=out.action
        return out
    end
    local class_idle = not out.action and not out.focusGuid and not (task_view and task_view.hold) and
        classes.idle and classes.idle(frame,obs,state.sequence,intent,following)
    if class_idle then out.action=class_idle;return out end
    if not out.action and not out.focusGuid and movement and movement.idle_recovery and not (task_view and task_view.hold) then
        out.action = movement.idle_recovery(obs, state.sequence).action
        idle_recovery_action=out.action
    end
    return out
end

local function quiet_for_mana(view, session_id, encounter)
    if type(view) ~= "table" or view.sessionId ~= session_id or view.hostOwned ~= true or
       not guid(view.selfGuid) then return false end
    if encounter then
        if encounter.sessionId ~= view.sessionId or encounter.selfGuid ~= view.selfGuid then return false end
        for _, target in pairs(encounter.targets or {}) do
            if target.engaged == true and alive(target) then return false end
        end
    end
    local caster, activity, threat = view.caster, view.activity, view.threat
    return type(caster) == "table" and caster.guid == view.selfGuid and alive(caster) and
        caster.mapKnown == true and caster.positionKnown == true and
        caster.movementKnown == true and caster.moving == false and
        caster.combatKnown == true and caster.inCombat == false and
        caster.channelKnown == true and caster.channelSpellId == 0 and
        type(activity) == "table" and activity.known == true and activity.idle == true and
        type(threat) == "table" and threat.known == true and
        threat.attackingSelf == false and threat.attackingParty == false
end

local function stationary_instant_buff(obs,action)
    if not action or action.capability~="buff" or action.needsApproach~=false then return false end
    local spell=(obs.spells or {})[tostring(action.spellId)]
    -- Known catalog mechanics use proto3 zero for an omitted instant cast time.
    if not spell or spell.metadataKnown~=true or (spell.castTimeMs or 0)~=0 then return false end
    local group=((obs.party or {}).group or {})
    if group.known~=true or group.inGroup~=true then return false end
    local function stationary(p)
        return alive(p) and same_map(p,obs.mapId) and p.positionKnown==true and p.positionInferred~=true and
            p.movementKnown==true and p.moving~=true
    end
    -- Formation may follow someone other than the actual group leader.
    -- Neither that owner nor the caster/leader may be moving or unknown.
    return stationary((obs.players or {})[obs.selfGuid]) and
        stationary((obs.players or {})[group.leaderGuid]) and stationary((obs.navigation or {}).followOwner)
end

local function decide_policy(frame,out)
    -- Preserve the in-flight heal through this observation. Reassess the
    -- patient and the remaining cast on every turn, including outside combat.
    if out.healingCast then return out end
    if out.encounterOwnership and movement and policy_observation and not out.followFormation and
       not out.focusGuid and not (task_view and task_view.hold) and #frame.pending == 0 and
       (not out.action or out.action==optional_buff_action) then
        if movement.portal_catchup then
            out.portalCatchup = movement.portal_catchup(frame, policy_observation, state.sequence)
        end
        if not out.portalCatchup and movement.follow_formation then
            out.followFormation = movement.follow_formation(frame, policy_observation, state.sequence)
        end
        -- Instant in-range buffs can share a stationary formation refresh.
        -- Portal catchup and actual/unknown movement retain travel priority.
        local formation=out.followFormation
        if optional_buff_action and (out.portalCatchup or formation and
           (not formation.hold or formation.phase=="formation_reaction_delay") and
           not stationary_instant_buff(policy_observation,optional_buff_action)) then out.action=nil end
    end
    if transient_tasks and (not task_support_action or task_view and task_view.stationary) and
       not transient_tasks.allow(task_view,policy_observation or observation or {},out.action,
           commands and commands.explicit_control and commands.explicit_control(out.action)) then out.action=nil end
    if loot_roll and not out.action and #frame.pending == 0 then
        local expected = frame.input.kind == "loot_roll" and frame.input.observationSequence or
            (frame.input.observationSequences or {}).loot_roll
        local roll = loot_roll.decide({session_id=frame.session_id, cursor=frame.cursor, pending=frame.pending,
            input={kind="loot_roll", observationSequence=expected}},encounter_gear)
        out.lootRollAssessment=roll.assessment
        if roll.action then out.action=roll.action end
    end
    if consumables and (policy_observation or observation) then
        local wait_owner=task_view and task_view.stationary and task_view.status.phase=="waiting_here" and
            task_view.task.observationSequence==frame.input.observationSequence and "task:"..task_view.task.id
        if consumables.set_unsafe then consumables.set_unsafe(M_proximity_danger(policy_observation or observation)~=nil) end
        local resting=consumables.decide(frame,policy_observation or observation,out.action==nil and #frame.pending==0,wait_owner)
        if consumables.set_unsafe then consumables.set_unsafe(false) end
        out.consumable=resting
        if resting.hold then out.followFormation=nil;out.portalCatchup=nil end
        if not out.action and #frame.pending==0 then out.action=resting.action end
        if resting.hold then return out end
    end
    if auto_equipment and encounter_gear and (policy_observation or observation) then
        local equipment=auto_equipment.decide(frame,policy_observation or observation,
            host_can_decide(policy_observation or observation) and out.action==nil and not out.focusGuid and #frame.pending==0 and not (task_view and task_view.hold),encounter_gear)
        out.equipment=equipment
        if not out.action and #frame.pending==0 and equipment.action then
            out.action=equipment.action
            -- Do not start a formation/portal move in the same dispatch that
            -- needs a stationary exact equipment swap. Intents stay enabled.
            out.followFormation=nil;out.portalCatchup=nil
        end
    end
    if not self_mana or out.action or #frame.pending ~= 0 then return out end
    local input, encounter = frame.input, policy_observation or observation
    local expected
    if input.kind == "self_mana" then
        -- A separate mana tick cannot supersede a bound encounter decision.
        if encounter and bound_plan(encounter) then return out end
        expected = input.observationSequence
    elseif encounter and host_can_decide(encounter) and input.observationSequence == state.sequence and
           state.settledAt ~= state.sequence then
        expected = (input.observationSequences or {}).self_mana
    end
    if not guid(expected) or expected ~= mana_sequence then return out end
    local view = mana_observation
    mana_observation, mana_sequence = nil, nil
    if not quiet_for_mana(view, frame.session_id, encounter) then return out end
    local result = self_mana.decide({session_id=frame.session_id, cursor=frame.cursor, pending=frame.pending,
        input={kind="self_mana", observationSequence=expected}})
    local action = result.action
    if action and action.capability == "cast_self" and action.sessionId == view.sessionId and
       action.selfGuid == view.selfGuid and action.targetGuid == view.selfGuid and
       action.observationSequence == expected and type(action.spellId) == "number" and
       action.spellId > 0 and action.spellId <= 4294967295 and action.spellId % 1 == 0 then
        out.action = action
    end
    return out
end


local function interaction_access(frame, obs, out)
    -- An admitted instant self control break needs no custody detour or STOP.
    -- Preserve its higher-priority proposal when that capability is composed.
    if out.action and (out.action.capability == "fear_break" or out.action.controlBreak == true) then return end
    local held = obs and obs.interaction
    local self = obs and (obs.players or {})[obs.selfGuid]
    if type(held) ~= "table" or type(held.owner) ~= "string" or held.owner == "" or
       held.owner == "loot" or held.owner == "recovery" or type(held.token) ~= "string" or held.token == "" or
       #frame.pending ~= 0 or not alive(self) or not current_visit(obs) or
       not host_can_decide(obs) or frame.input.observationSequence ~= state.sequence or
       state.settledAt == state.sequence or (obs.navigation or {}).motionUnconfirmed == true then return end
    local reason
    if interaction_tuning.yield_for_healing and healing and healing.needs_access and obs.healing and
       healing.needs_access(healing_input(obs), obs) then reason = "healing_access_needed" end
    if not reason and interaction_tuning.yield_for_engagement then
        for _, target in pairs(obs.targets or {}) do
            if alive(target) and target.engaged == true then reason = "current_encounter_needs_body"; break end
        end
    end
    if not reason then return end
    out.interaction = {phase="release_for_support_or_defense", reason=reason, owner=held.owner}
    out.action = {capability="release_interaction", sessionId=obs.sessionId, selfGuid=obs.selfGuid,
                  visitId=obs.visitId, observationSequence=state.sequence, owner=held.owner, token=held.token}
    out.followFormation, out.portalCatchup = nil, nil
end

-- The current observation replaces each moving Poison Shock center. Cloud
-- points are produced separately from actual World ground-effect objects.
local function pulse_points(frame,current)
    if not encounter_priors or not encounter_priors.pulse_points or current.mapId~=349 then return {} end
    local scope=current.sessionId..":"..current.selfGuid..":"..current.visitId..":"..tostring(current.mapId)
    local prior=state.pulseScope==scope and state.pulsePositions or {}
    local points,positions=encounter_priors.pulse_points(current,state.sequence,frame.clock.unixMs,prior)
    state.pulsePositions,state.pulseScope=positions,scope
    return points
end

local function authored_points(frame,current)
    if type(intent.movement_points)=="function" then return intent.movement_points(frame,current) end
    if type(intent.cloud_points)=="function" and encounter_movement_points then
        local sightings=encounter_movement_points.ground_sightings(current)
        if not sightings then return nil end
        local scope=current.sessionId..":"..current.selfGuid..":"..current.visitId..":"..tostring(current.mapId)
        return encounter_movement_points.bind_visible(intent.cloud_points(frame.clock.unixMs,scope,sightings),sightings)
    end
    return {}
end

local function movement_points(frame)
    local current=observation
    if not encounter_movement_points or not current or current.sessionId~=frame.session_id or
       frame.input.observationSequence~=state.sequence or not host_can_decide(current) or not current_visit(current) then return nil end
    local authored=type(intent.cloud_points)=="function" or type(intent.movement_points)=="function"
    local input=encounter_movement_points.project(frame,current,authored_points(frame,current),authored)
    if input then
        if (current.navigation or {}).creatureClearancesSupported==true then
            local engaged={}
            local members={}
            local group=(current.party or {}).group or {}
            if group.known and group.inGroup then
                for _,member in ipairs(group.members or {}) do members[member.guid]=member.online==true end
            end
            for id,npc in pairs(current.targets or {}) do
                engaged[id]=witnessed_attack(current,id,npc,members) or
                    state.visitId==current.visitId and state.mapId==current.mapId and (state.engaged or {})[id]==true
                if state.controls[id] or (current.controlObserved or {})[id] and current.controlObserved[id].active then engaged[id]=false end
            end
            for _,aura in ipairs(current.protectedAuras or {}) do engaged[aura.targetGuid]=false end
            input.creatureClearances=encounter_movement_points.creature_clearances(current,engaged)
            if prior_intent and prior_intent.explicitPullForced and guid(prior_intent.explicitPullGuid) then
                encounter_movement_points.release_pull_pack(input.creatureClearances,current,prior_intent.explicitPullGuid)
            end
            if transient_tasks and transient_tasks.ramp_points then transient_tasks.ramp_points(input.creatureClearances,current) end
        end
        for _,p in ipairs(authored and pulse_points(frame,current) or {}) do
            -- Native ordinary points are level disks. Project the pulse's
            -- sphere onto this body's current elevation; the source NPC is
            -- never labeled as a stationary World ground object.
            local self=(current.players or {})[current.selfGuid]
            local z=self and self.positionKnown==true and self.positionInferred~=true and (self.z or 0)
            if type(z)=="number" and math.abs(z-p.z)<p.radiusYards then
                input.points[#input.points+1]={x=p.x,y=p.y,z=z,
                    radiusYards=math.sqrt(p.radiusYards^2-(z-p.z)^2),expiresAtUnixMs=p.expiresAtUnixMs}
            end
        end
    end
    return input
end

patrol_clearances=function(obs)
    local known=patrol_clearance_projection[obs]
    if known then return known end
    local clearances={}
    if not encounter_movement_points then return clearances end
    for _,member in ipairs(((obs.party or {}).group or {}).members or {}) do
        local view={};for k,v in pairs(obs) do view[k]=v end
        view.selfGuid=member.guid
        for id,radius in pairs(encounter_movement_points.creature_clearances(view,{})) do
            clearances[id]=math.max(clearances[id] or 0,radius)
        end
    end
    patrol_clearance_projection[obs]=clearances
    return clearances
end
local function patrol_monitor(frame,current)
    if not patrol_policy or not patrol_policy.monitor or not current then return end
    local known=patrol_monitor_projection[current]
    if known then return known end
    local result=patrol_policy.monitor({observation=current,specification=intent.patrol,
        nowMs=(frame.clock or {}).monotonicMs,sequence=state.sequence,memory=state.patrolMotion,
        engaged=state.engaged,clearances=patrol_clearances(current)})
    patrol_monitor_projection[current]=result
    return result
end
-- A restored clear can be awaiting pose evidence after a plain body
-- input whose ledger row has already settled. Only the automatic step
-- yields. A selected combat action remains the session's decision.
local function waiting_for_pose(view)
    if task_view and task_view.uncertainPoseAction then
        view.phase,view.actionId="awaiting_pose_evidence",task_view.uncertainPoseAction
        return true
    end
end
local function patrol_response(frame,current,out)
    local monitor=patrol_monitor(frame,current)
    out.patrolMonitor=monitor
    if not monitor or not current or frame.input.kind~="encounter" or frame.input.observationSequence~=state.sequence or
       not host_can_decide(current) or not current_visit(current) then return end
    local action=out.action
    local target=action and (action.targetGuid or (action.targets or {}).objectGuid)
    local npc=target and (current.targets or {})[target]
    local attack=action and (action.capability=="approach_target" or action.capability=="offense" or
        action.capability=="melee_start" or action.capability=="cast_spell")
    local isolating=out.patrolPlan and out.patrolPlan.priorityApplied==true and out.patrolPlan.targetGuid==target and monitor.phase=="observing"
    if isolating then
        for id,e in pairs(monitor.entities or {}) do
            if id~=target and e.kind=="creature" and not e.engaged and
               (e.timeToDangerMs~=nil or e.projectedLaneConflict or e.predictionUnknown) then isolating=false;break end
        end
    end
    if monitor.holdNewPull and not isolating and attack and npc and npc.attackable==true and npc.factionTemplateHostileToSelf==true and
       not state.engaged[target] and npc.engaged~=true then
        out.newPullHeld={reason="projected_patrol_conflict",observationSequence=state.sequence,gameEffectClaimed=false}
        out.action,out.actionRequestId=nil,nil
        return
    end
    if intent.role~="tank" or not patrol_policy.spatial then return end
    local spatial=patrol_policy.spatial({observation=current,specification=intent.patrol,
        monitor=monitor,memory=state.patrolMotion,clearances=patrol_clearances(current)})
    out.patrolSpatial=spatial
    local claim=out.encounterOwnership
    local allowed=not action or npc and state.engaged[target] and
        (action.capability=="approach_target" or action.capability=="offense" or action.capability=="melee_start") or
        classes.yields_to_reposition and classes.yields_to_reposition(action,current)
    if spatial.phase~="reposition" or not allowed or #frame.pending~=0 or state.settledAt==state.sequence or
       not claim or claim.visitId~=current.visitId or claim.observationSequence~=state.sequence or
       task_support_action or task_view and (task_view.hold or task_view.action) or
       out.consumable and out.consumable.hold or spell_invocation and spell_invocation.pending() then return end
    -- This automatic reposition producer must not repeat its own uncertain
    -- finite step. It can keep observing while independent defense/tasks run.
    if waiting_for_pose(spatial) then return end
    for _,row in ipairs(frame.retainedUnknownActions or {}) do
        if (row.action or {}).capability=="move_body" and row.action.visitId==current.visitId and row.custody~="expired_unverified" then
            spatial.phase="waiting_for_owned_movement_receipt"
            spatial.actionId=row.action_id
            return
        end
    end
    local step=movement and movement.anchor_step and movement.anchor_step(current,state.sequence,spatial.anchor)
    if step then
        out.action,out.actionRequestId=step,nil
        out.followFormation,out.portalCatchup=nil,nil
        spatial.phase="bounded_anchor_step_proposed"
        spatial.turnsToTravelHeading=true;spatial.arrivalVerified=false
    end
end


-- Proximity (Joel 15 Dec: "proximity as a core function of their survival ...
-- drinking, fighting"). Every body without a task of its own asks each tick:
-- can an unengaged enemy, or a patrol's path, reach me here? It steps out
-- before it casts, drinks or fights there, never follows its owner into that
-- reach, keeps a melee attacker's knockback lane clear of other enemies,
-- converges on a rooted owner when an enemy is on someone else, and holds
-- its attack while the owner's pull is still on its way in.
local proximity={enabled=true,margin=4,retry_ms=1500,ring={4,7,10,14,18,24},directions=16,
    knockback_yards=28,melee_yards=6,converge_yards=5,settle_ms=2000,arrived_yards=8,rooted_aura_types={[26]=true}}
local function prox_finite(v) return type(v)=="number" and v==v and v>-math.huge and v<math.huge end
local function prox_pose(unit) return movement and movement.current_pose and movement.current_pose(unit) end
local function prox_alive(npc)
    return type(npc)=="table" and npc.present==true and npc.aliveKnown==true and npc.alive==true and npc.positionKnown==true
end
local function prox_unengaged(g,npc)
    return prox_alive(npc) and npc.factionTemplateHostileToSelf==true and npc.engaged~=true and not (state.engaged or {})[g]
end
local function prox_aggro(npc,level)
    local T=transient_tasks and transient_tasks.plan_tuning or {}
    local base=prox_finite(T.aggro_base) and T.aggro_base or 20
    local l=npc.levelKnown==true and prox_finite(npc.level) and npc.level or level
    return math.min(45,math.max(5,base+(l-level)))+proximity.margin
end
-- The unengaged enemy or patrol path whose reach covers q, and which kind.
local function prox_reach(obs,q,level)
    for g,npc in pairs(obs.targets or {}) do
        -- WSG opponents have no creature aggro radius. Even without a
        -- selected target, they must not force a retreat before melee.
        if prox_unengaged(g,npc) and not (obs.mapId==489 and npc.player==true) then
            local p=prox_pose(npc)
            if p then
                local r=prox_aggro(npc,level);local dz=math.abs(p.z-q.z)
                if dz<r and (p.x-q.x)^2+(p.y-q.y)^2<r*r-dz*dz then return g,"aggro" end
            end
        end
    end
    if transient_tasks and transient_tasks.patrol_path_at then
        local g=transient_tasks.patrol_path_at(obs,q,level)
        local npc=g and (obs.targets or {})[g]
        if g and not (state.engaged or {})[g] and not (type(npc)=="table" and npc.engaged==true) then return g,"patrol_path" end
    end
end
-- Whom an engaged enemy is attacking: its current target, else its last witnessed victim.
local function prox_victim(obs,g,npc)
    local a=type(npc)=="table" and npc.attackObservation
    if type(a)=="table" and a.targetKnown==true and a.targetGuid and a.targetGuid~="0" then return a.targetGuid end
    if type(a)=="table" and a.victimKnown==true and a.victimGuid and a.victimGuid~="0" then return a.victimGuid end
    local e=(obs.engagement or {})[g]
    return e and e.victimGuid
end
-- The engaged enemy in melee reach that is attacking this body, if any.
local function prox_melee_attacker(obs,me)
    for g,npc in pairs(obs.targets or {}) do
        if prox_alive(npc) and (npc.engaged==true or (state.engaged or {})[g]) and prox_victim(obs,g,npc)==obs.selfGuid then
            local p=prox_pose(npc)
            if p and (p.x-me.x)^2+(p.y-me.y)^2<=proximity.melee_yards^2 then return p end
        end
    end
end
local function prox_knockback_lane(me,attacker)
    local dx,dy=me.x-attacker.x,me.y-attacker.y;local d=math.sqrt(dx*dx+dy*dy)
    if d<.1 then return end
    return {x=me.x+dx/d*proximity.knockback_yards,y=me.y+dy/d*proximity.knockback_yards,z=me.z}
end
local function prox_safe(obs,q,level,attacker)
    if prox_reach(obs,q,level) then return false end
    local lane=attacker and prox_knockback_lane(q,attacker)
    return not (lane and prox_reach(obs,lane,level))
end
local function prox_owner_rooted(obs,owner)
    for _,set in ipairs((obs.support or {}).playerAuras or {}) do
        if set.targetGuid==owner then
            for _,aura in ipairs(set.auras or {}) do
                if aura.negative==true then
                    for _,kind in ipairs(aura.auraTypes or {}) do if proximity.rooted_aura_types[kind] then return true end end
                end
            end
        end
    end
end
-- An engaged enemy attacking a party member other than the owner.
local function prox_loose_enemy(obs,owner)
    for g,npc in pairs(obs.targets or {}) do
        if prox_alive(npc) and (npc.engaged==true or (state.engaged or {})[g]) then
            local v=prox_victim(obs,g,npc)
            if v and v~=owner and (obs.players or {})[v] then return g end
        end
    end
end
M_proximity_danger=function(obs)
    if not proximity.enabled or type(obs)~="table" then return end
    local me=(obs.players or {})[obs.selfGuid]
    local q=me and prox_pose(me)
    if not q then return end
    local level=prox_finite(me.level) and me.level or 60
    return prox_reach(obs,q,level)
end
-- A stationary owner's feet can be clear while the follower's offset is
-- inside a patrol lane. Replace the old finite goal with a near-owner hold
-- for this observation only. Keep the normal slot memory for the next one.
local function prox_idle_slot(frame,obs,view,f,me,q,owner,op,level)
    local nav=obs.navigation or {}
    if not encounter_formation or f.phase~="following_formation" or f.hold or f.surfaceMode or
       nav.groundNavigationConfigured~=true or nav.ownerArrival or nav.motionUnconfirmed or
       (nav.movementOwner or {}).active or frame.session_id~=obs.sessionId or f.sessionId~=obs.sessionId or
       f.selfGuid~=obs.selfGuid or f.visitId~=obs.visitId or f.observationSequence~=state.sequence or
       f.ownerGuid~=nav.ownerGuid or f.ownerGuid~=owner.guid or f.followRevision~=nav.followRevision or
       not guid(f.ownerPositionRevision) or f.ownerPositionRevision~=owner.positionRevision or
       me.mapKnown~=true or me.mapId~=obs.mapId or (me.positionEstimated and not guid(me.writtenPositionRevision)) or
       owner.mapKnown~=true or owner.positionInferred or (nav.followOwner or {}).moving or
       owner.positionEstimated or me.movementKnown~=true or owner.movementKnown~=true or owner.moving or
       me.combatKnown~=true or me.inCombat or owner.combatKnown~=true or owner.inCombat then return end
    -- A native formation start can cross the prior hold. Interrupt moving
    -- follow only if it still targets this exact slot (float32 round trip).
    if me.moving then
        if nav.phase~="following_formation" or nav.goalKnown~=true or f.ready~=true then return end
        local x,y,z=nav.goalX or 0,nav.goalY or 0,nav.goalZ or 0
        if not prox_finite(x) or not prox_finite(y) or not prox_finite(z) or
           not prox_finite(f.x) or not prox_finite(f.y) or not prox_finite(f.z) or
           (f.x-x)^2+(f.y-y)^2+(f.z-z)^2>.01^2 then return end
    end
    local near=encounter_formation.decide({mode="near_owner",nowMs=frame.clock.monotonicMs,
        selfGuid=obs.selfGuid,classId=me.classKnown and me.classId or 0,
        self={x=q.x,y=q.y,z=q.z,moving=me.moving==true},owner={x=op.x,y=op.y,z=op.z,o=op.o,moving=false}})
    if near.phase~="within_follow_distance" then return end
    local g,kind=prox_reach(obs,f,level)
    if not g then return end
    f.x,f.y,f.z,f.orientation=op.x,op.y,op.z,op.o
    f.startDistance,f.stopDistance=near.startDistance,near.stopDistance
    f.ready,f.hold,f.phase=near.ready,near.hold,near.phase
    view.phase,view.sourceGuid,view.kind="unsafe_follow_slot",g,kind
end
local function proximity_guard(frame,current,out)
    if not proximity.enabled or not movement or not movement.anchor_step or not current or frame.input.kind~="encounter" or
       frame.input.observationSequence~=state.sequence or not host_can_decide(current) or not current_visit(current) or
       #frame.pending~=0 or state.settledAt==state.sequence or spell_invocation and spell_invocation.pending() or
       task_view and (task_view.hold or task_view.action or task_view.task) then return end
    local me=(current.players or {})[current.selfGuid]
    local q=me and me.aliveKnown==true and me.alive==true and me.positionInferred~=true and prox_pose(me)
    if not q then return end
    local level=prox_finite(me.level) and me.level or 60
    local nav=current.navigation or {}
    local ownerGuid=nav.ownerGuid~=current.selfGuid and nav.ownerGuid or nil
    local owner=ownerGuid and (current.players or {})[ownerGuid]
    local op=owner and owner.present==true and owner.aliveKnown==true and owner.alive==true and owner.mapId==current.mapId and prox_pose(owner)
    local now=(frame.clock or {}).monotonicMs
    local view={phase="clear",observationSequence=state.sequence}
    out.proximity=view
    -- Hold the attack on an enemy this body saw running in at the owner until
    -- shortly after it arrives (review 853: not on owner movement in general,
    -- which would stall damage whenever the tank repositions mid-fight).
    if op and prox_finite(now) then
        local watch=state.pullWatch or {}
        state.pullWatch=watch
        for g in pairs(watch) do if not prox_alive((current.targets or {})[g]) then watch[g]=nil end end
        local a=out.action
        local target=a and (a.targetGuid or (a.targets or {}).objectGuid)
        local npc=target and (current.targets or {})[target]
        local attack=a and (a.capability=="approach_target" or a.capability=="offense" or a.capability=="melee_start" or a.capability=="cast_spell" or
            a.capability=="pet_action" and a.targetGuid and a.targetGuid~="0")
        if attack and prox_alive(npc) and prox_victim(current,target,npc)==ownerGuid and
           not prox_owner_rooted(current,ownerGuid) and not prox_loose_enemy(current,ownerGuid) then
            local np=prox_pose(npc) or prox_finite(npc.x) and prox_finite(npc.y) and {x=npc.x,y=npc.y,z=npc.z or 0}
            -- Still on its way in: an unfinished path that ends nearer the owner.
            local t=npc.trajectory
            local age=type(t)=="table" and tonumber(t.ageMs or "0")
            local running=type(t)=="table" and t.known==true and t.stopped~=true and t.destinationKnown==true and
                prox_finite(t.durationMs) and age and age<t.durationMs and np and prox_finite(t.destinationX) and prox_finite(t.destinationY) and
                (t.destinationX-op.x)^2+(t.destinationY-op.y)^2+4<(np.x-op.x)^2+(np.y-op.y)^2
            local away=np and (np.x-op.x)^2+(np.y-op.y)^2>proximity.arrived_yards^2
            local w=watch[target]
            if running and away then
                watch[target]={arrivedAt=nil}
                out.action,out.actionRequestId=nil,nil
                view.phase="holding_for_pull";view.targetGuid=target;view.reason="pull_not_arrived"
                return
            elseif w then
                if not w.arrivedAt then w.arrivedAt=now end
                if now-w.arrivedAt<proximity.settle_ms then
                    out.action,out.actionRequestId=nil,nil
                    view.phase="holding_for_pull";view.targetGuid=target;view.reason="pull_settling"
                    return
                end
            end
        end
    end
    if waiting_for_pose(view) then return end
    for _,row in ipairs(frame.retainedUnknownActions or {}) do
        if (row.action or {}).capability=="move_body" and row.action.visitId==current.visitId and row.custody~="expired_unverified" then view.phase="awaiting_move_receipt";return end
    end
    local goal
    -- Rooted owner and an enemy loose on the party: everyone to the owner.
    if op and prox_owner_rooted(current,ownerGuid) and prox_loose_enemy(current,ownerGuid) then
        local dx,dy=q.x-op.x,q.y-op.y;local d=math.sqrt(dx*dx+dy*dy)
        if d>proximity.converge_yards then
            goal={x=op.x+dx/d*2,y=op.y+dy/d*2,z=q.z};view.phase="converging_on_rooted_owner"
        else view.phase="with_rooted_owner";return end
    end
    if not goal then
        local attacker=prox_melee_attacker(current,q)
        local g,kind=prox_reach(current,q,level)
        local lane=not g and attacker and prox_knockback_lane(q,attacker)
        local lg=lane and prox_reach(current,lane,level)
        if not g and not lg then
            -- Safe here: never follow the owner into an unengaged enemy's reach.
            if out.followFormation and op and prox_reach(current,op,level) then
                out.followFormation,out.portalCatchup=nil,nil;view.phase="not_following_into_reach"
            elseif out.followFormation and op then
                prox_idle_slot(frame,current,view,out.followFormation,me,q,owner,op,level)
            end
            return
        end
        view.phase=g and "in_reach" or "knockback_lane_unsafe";view.sourceGuid=g or lg;view.kind=kind or "knockback"
        local home=op and prox_safe(current,op,level) and op or q
        local last=state.proximityLast
        local skip=0
        if last and (last.x-q.x)^2+(last.y-q.y)^2<1 then
            if prox_finite(now) and last.at and now-last.at<proximity.retry_ms then view.phase=view.phase.."_waiting";return end
            skip=(last.skip or 0)+1
        end
        local cands={}
        for _,r in ipairs(proximity.ring) do
            for i=0,proximity.directions-1 do
                local t=i*6.283185307179586/proximity.directions
                local c={x=q.x+r*math.cos(t),y=q.y+r*math.sin(t),z=q.z}
                if prox_safe(current,c,level,attacker) then
                    cands[#cands+1]={p=c,score=math.sqrt((c.x-home.x)^2+(c.y-home.y)^2)+.5*r}
                end
            end
        end
        if #cands==0 then view.phase="no_safe_point";return end
        -- No table library in the sandbox: pick the (skip+1)th best by selection.
        local used={}
        for _=0,math.min(skip,#cands-1) do
            local bi
            for i,c in ipairs(cands) do if not used[i] and (not bi or c.score<cands[bi].score) then bi=i end end
            used[bi]=true;goal=cands[bi].p
        end
        state.proximityLast={x=q.x,y=q.y,at=now,skip=skip}
    end
    local step=movement.anchor_step(current,state.sequence,goal,nil,{maxMs=2500})
    if step then
        out.action,out.actionRequestId=step,nil
        out.followFormation,out.portalCatchup=nil,nil
        view.goal=goal;view.moving=true
    else view.phase=view.phase.."_blocked" end
end
local spell_press_capabilities={heal=true,cast_self=true,cast_spell=true,cast_heal=true,offense=true,buff=true,dispel=true}
local stale_press_ms=5000
-- Khadgar, 16 Dec (943's stuck-heal lesson): no own transport_accepted row
-- may gate this body forever. Each capability's written press stops gating
-- after a bound and is retained as custody "expired_unverified": not
-- success, not failure, never replayed; Lua may decide a distinct new press.
-- The host ledger row itself is untouched, so a late result still settles it.
local accepted_ceiling_ms=20000
local short_control_capabilities={fear_break=true,control_break=true,cleanse=true,interrupt=true,
    sap=true,polymorph=true,banish=true,control=true,shackle=true,hibernate=true,fear=true,trap=true}
local function accepted_bound_ms(action,obs)
    local cap=action.capability
    local override=type(intent.acceptedExpiryMs)=="table" and tonumber(intent.acceptedExpiryMs[cap])
    if override and override>0 then return override end
    if spell_press_capabilities[cap] then return stale_press_ms end
    -- A cast never stops gating mid-cast: the observed cast time of the
    -- pressed spell plus slack, when the spell row reports one (Tyrande,
    -- review of 964: Resurrection, Redemption and Ancestral Spirit are 10 s).
    local row=action.spellId~=nil and (obs.spells or {})[tostring(action.spellId)]
    local cast=type(row)=="table" and tonumber(row.castTimeMs) or 0
    if cap=="resurrect" then return math.min(accepted_ceiling_ms,math.max(13000,cast+3000)) end
    if short_control_capabilities[cap] then return math.min(accepted_ceiling_ms,math.max(6000,cast+3000)) end
    if cap=="melee_start" then return 5000 end
    if cap=="move_body" then
        local planned=tonumber(action.maxMs)
        return math.min(accepted_ceiling_ms,(planned and planned>0 and planned or 2500)+2000)
    end
    if cap=="approach_target" then
        -- Its own route: the observed straight distance at run speed, plus
        -- slack for a routed path; never past the ceiling.
        local players,targets=obs.players or {},obs.targets or {}
        local me,to=players[obs.selfGuid],targets[action.targetGuid] or players[action.targetGuid]
        local d=me and to and tonumber(me.x) and tonumber(to.x) and tonumber(me.y) and tonumber(to.y) and
            math.sqrt((me.x-to.x)^2+(me.y-to.y)^2)
        return math.min(accepted_ceiling_ms,math.max(4000,(d or 60)/7*1000*1.5+3000))
    end
    return accepted_ceiling_ms
end
local function pending_for_current_goals(frame)
    local obs=observation
    if not obs or obs.sessionId~=frame.session_id or not current_visit(obs) or
       frame.input.observationSequence~=state.sequence then return frame end
    local pending,retained={},{}
    local now=frame.clock and frame.clock.monotonicMs
    local seen,kept=state.pendingSeenAt or {},{}
    for _,row in ipairs(frame.pending or {}) do
        local action=row.action or {}
        local id=row.action_id~=nil and tostring(row.action_id) or nil
        if id and type(now)=="number" then kept[id]=seen[id] or now end
        -- A historical UNKNOWN is custody, not a global admission lock. Each
        -- task's own operation/issued/preparation state still owns that exact
        -- command. New goals, defense and distinct presses use current facts;
        -- the original Go reservation is neither removed nor replayed here.
        local own=action.sessionId==obs.sessionId and action.selfGuid==obs.selfGuid
        -- A written spell press whose server result never arrived (repeated
        -- presses of one spell on one target cannot all be correlated) is
        -- the same: after any cast could have finished it stops locking
        -- following, healing and new presses, and stays retained.
        local age=row.outcome=="transport_accepted" and id and type(now)=="number" and now-kept[id]
        local expired=age and type(action.capability)=="string" and age>=accepted_bound_ms(action,obs)
        if own and (row.outcome=="unknown" or expired) and type(action.capability)=="string" and #action.capability>0 then
            if expired then
                local held={}
                for key,value in pairs(row) do held[key]=value end
                held.custody,held.acceptedAgeMs="expired_unverified",age
                retained[#retained+1]=held
            else retained[#retained+1]=row end
        else pending[#pending+1]=row end
    end
    state.pendingSeenAt=kept
    if #pending==#frame.pending then return frame end
    local current={}
    for key,value in pairs(frame) do current[key]=value end
    current.pending=pending
    current.retainedUnknownActions=retained
    -- A hidden, newer reservation still wins over motion cleanup.
    local expired,abilities=0,0
    for _,row in ipairs(retained) do
        if row.custody=="expired_unverified" and row.outcome=="transport_accepted" then
            expired=expired+1
            local a=row.action or {};local cap=a.capability
            if a.visitId==obs.visitId and (spell_press_capabilities[cap] or short_control_capabilities[cap] or cap=="resurrect") then
                abilities=abilities+1
            end
        end
    end
    current.motionLedgerIdle=expired>0 and #pending==0 and tostring(expired)==frame.pending_active
    -- A restored clear needs the stronger proof that every ledger row is
    -- a visible, expired ability of this body and visit. No movement,
    -- retained UNKNOWN or unentered reservation qualifies for this exception.
    current.onlyExpiredAbilities=current.motionLedgerIdle and frame.pending_truncated==false and tostring(abilities)==frame.pending_total
    return current
end

local function decide_core(frame)
    -- Planning, defense and spatial response consume the same immutable
    -- observation in this callback. Project every entity once for each view;
    -- the next callback always recomputes with its new clock and facts.
    patrol_clearance_projection,patrol_monitor_projection={},{}
    -- The host's advisory pass (a press is in flight) carries geometry only.
    -- Answer it before any branch that decides or commits gameplay, recovery
    -- custody included; the host refuses any other output field.
    if frame.input.kind=="movement_points" then
        local data=movement_points(frame)
        local phase=data and "observation_only" or observation and observation.groundEffectsSupported==true and "movement_point_input_unavailable" or "ground_effect_input_unavailable"
        local out={patrolMonitor=patrol_monitor(frame,observation),movementPoints=data,movementPointStatus={phase=phase,inputAvailable=data~=nil,gameEffectClaimed=false}}
        local current=observation
        if current and owns_current_observation(current,{input={kind="encounter",observationSequence=frame.input.observationSequence}},(current.players or {})[current.selfGuid]) then
            out.encounterOwnership={visitId=current.visitId,observationSequence=state.sequence,
                resurrection=support_policy~=nil,interrupts=support_policy~=nil}
        end
        return out
    end
    if observation and (observation.interaction or {}).owner=="recovery" then
        local out={phase="operator_recovery_hold",patrolMonitor=patrol_monitor(frame,observation)}
        -- Alive, standing, motion unconfirmed for seconds: the custody is only
        -- waiting for a stop. Press it; everything else stays yielded.
        local stop=transient_tasks and transient_tasks.stale_motion_stop and observation.sessionId==frame.session_id and
            frame.input.observationSequence==state.sequence and transient_tasks.stale_motion_stop(observation,frame,state.sequence)
        if stop then out.action=stop.action;out.task=stop.status;out.actionRequestId=transient_tasks.commit(stop,stop.action) end
        -- A ghost's corpse run holds this same custody for its own movement.
        -- Yielding here silenced the death policy until each movement lease
        -- ran out, so the ghost stopped every few seconds to be pressed on.
        -- The dead body's own recovery keeps deciding under its own custody.
        local self=(observation.players or {})[observation.selfGuid]
        if not out.action and death_recovery and self and self.aliveKnown==true and self.alive~=true and
           observation.sessionId==frame.session_id and frame.input.observationSequence==state.sequence then
            local recovery=death_recovery.decide(frame,observation,state.sequence)
            out.deathRecovery=recovery
            if recovery.action then out.action=recovery.action end
        end
        return out
    end
    -- An unconfirmed lead START keeps the client's encounter melee owning the
    -- body; every other body action is refused until it is withdrawn. Press
    -- the owed withdrawal STOP before choosing other work.
    if commands and commands.melee_withdrawal and observation then
        local stop,request=commands.melee_withdrawal(frame,observation)
        if stop then
            return {action=stop,actionRequestId=request,phase="withdrawing_unconfirmed_melee_start",
                patrolMonitor=patrol_monitor(frame,observation)}
        end
    end
    ranged_config,ranged_status=nil,nil
    shot_proposal=nil
    pack_proposal=nil
    prior_intent=nil
    prior_requested_spell=nil
    if commands and commands.ranged_stance and observation then ranged_config,ranged_status=commands.ranged_stance(observation,frame) end
    if spell_invocation then spell_invocation.capture(frame,observation) end
    local out=decide_encounter(frame)
    out.patrolMonitor=patrol_monitor(frame,policy_observation or observation)
    if transient_tasks and transient_tasks.withholds_assistance and transient_tasks.withholds_assistance() then
        if task_view and out.action and out.action==task_view.action then
            if transient_tasks.ramp_projection and not transient_tasks.ramp_projection(task_view,out.action,out.movementPoints) then
            out.action=nil;out.actionRequestId=nil
        else out.actionRequestId=transient_tasks.commit(task_view,out.action) end
        end
        return out
    end
    out=decide_policy(frame,out)
    local current=policy_observation or observation
    if spell_invocation and current and host_can_decide(current) and current.sessionId==frame.session_id and
       frame.input.observationSequence==state.sequence and state.settledAt~=state.sequence and current_visit(current) then
        local maintenance,status=spell_invocation.maintain(frame,current,state.sequence)
        out.spellInvocation=status or out.spellInvocation
        if maintenance then out.action=maintenance;out.followFormation=nil;out.portalCatchup=nil end
    end
    if corpse_loot and current then
        local action=out.action
        local self=(current.players or {})[current.selfGuid]
        local urgent=self and self.aliveKnown==true and self.alive==false or out.focusGuid~=nil or task_support_action or action and
            (action.capability=="cast_spell" or action.capability=="fear_break" or action.controlBreak==true or action.capability=="heal" or action.capability=="cleanse" or action.capability=="interrupt" or
             action.capability=="resurrect" or action.capability=="offense" or action.capability=="melee_start" or
             action.capability=="sap" or action.capability=="polymorph")
        if healing and healing.needs_access and current.healing then
            urgent=urgent or healing.needs_access(healing_input(current),current)
        end
        local quiet=out.action==nil and not out.focusGuid and #frame.pending==0 and
            not (task_view and task_view.hold) and not (out.consumable and out.consumable.hold)
        local push=commands and commands.lyceum_push and commands.lyceum_push(current)
        local loot=corpse_loot.decide(frame,current,quiet and not push,urgent or push~=nil)
        out.corpseLoot=loot
        if #frame.pending==0 and (not out.action or out.action.capability~="fear_break" and out.action.controlBreak~=true and loot.action and loot.action.capability=="loot_close") then
            out.action=loot.action
        end
        if loot.action or loot.corpseGuid then out.followFormation=nil;out.portalCatchup=nil end
    end
    -- Do not reserve a release proposal that a loot-window close will replace.
    -- Dead-body window cleanup retains its own exact receipt custody first.
    if not out.action and death_recovery then
        local recovery=death_recovery.decide(frame,current,state.sequence,goal_intent and goal_intent.instance and goal_intent.instance(),
            transient_tasks and transient_tasks.regroup_anchor)
        out.deathRecovery=recovery
        if recovery.action then
            out.action,out.actionRequestId=recovery.action,recovery.request
            -- The host validates a formation refresh before dispatching a
            -- report. Its last owner sighting may have expired independently.
            -- Leave follow memory intact for the next ordinary decision.
            if recovery.phase=="reporting_regroup_state" and
               (out.followFormation or {}).phase=="following_last_seen_position" then out.followFormation=nil end
        end
    end
    interaction_access(frame, current, out)
    -- A caller-selected cancellation must remain reachable while the original
    -- cast/channel action is pending. It never retires that original ledger.
    if spell_invocation and current and host_can_decide(current) and current.sessionId==frame.session_id and
       frame.input.observationSequence==state.sequence and current_visit(current) then
        local cancel,status=spell_invocation.cancel_action(frame,current,state.sequence)
        out.spellCancellation=status
        if cancel then out.action=cancel;out.followFormation=nil;out.portalCatchup=nil end
    end
    if commands and commands.ranged_filter and current and host_can_decide(current) and current.sessionId==frame.session_id and frame.input.observationSequence==state.sequence and state.settledAt~=state.sequence then
        commands.ranged_filter(current,frame,state.sequence,out,ranged_config,ranged_status,out.rangedOffenseEligible and damage_spell or nil,task_view,
            transient_tasks and transient_tasks.pull_context and transient_tasks.pull_context(current) or nil)
        if ranged_config and transient_tasks and not task_support_action and not transient_tasks.allow(task_view,current,out.action) then out.action=nil end
    end
    if encounter_priors and current and host_can_decide(current) and current.sessionId==frame.session_id and frame.input.observationSequence==state.sequence then
        local directed_pull=transient_tasks and transient_tasks.pull_context and transient_tasks.pull_context(current)
        encounter_priors.filter(current,out,ranged_status,prior_intent and prior_intent.explicitPullGuid or directed_pull and directed_pull.targetGuid,
            prior_requested_spell==out.action and prior_requested_spell or nil)
    end
    local pointProvider=type(intent.cloud_points)=="function" or type(intent.movement_points)=="function"
    if movement and movement.adjust_cloud_points and current and
       (not pointProvider or not encounter_movement_points or (current.navigation or {}).movementPointsSupported~=true) and
       host_can_decide(current) and current.sessionId==frame.session_id and current_visit(current) and
       frame.input.observationSequence==state.sequence and state.settledAt~=state.sequence and
       not task_support_action and not prior_requested_spell and not (task_view and (task_view.hold or task_view.action)) and
       not (out.consumable and out.consumable.hold) then
        local points=pulse_points(frame,current)
        if pointProvider then
            local authored=authored_points(frame,current)
            if type(authored)=="table" then
                if #points==0 then points=authored else for _,p in ipairs(authored) do points[#points+1]=p end end
            end
        end
        if #points>0 then
            local passive=ranged_config and ranged_config.origin=="learned_prior" and ranged_status and ranged_status.phase=="passive_distant_prior"
            if not ranged_config or passive then
                local owner,blocked
                if commands and commands.movement_point_owner then owner,blocked=commands.movement_point_owner(current,frame) end
                if not blocked then movement.adjust_cloud_points(frame,current,state.sequence,out,points,passive and ranged_config or nil) end
            elseif commands and commands.cloud_point_step then
                commands.cloud_point_step(current,frame,state.sequence,out,ranged_config,ranged_status,points)
            end
        end
    end
    if encounter_movement_points and current and (type(intent.cloud_points)=="function" or type(intent.movement_points)=="function") and current.groundEffectsSupported~=true then
        out.movementPointStatus={phase="ground_effect_input_unavailable",gameEffectClaimed=false}
    end
    if encounter_movement_points and current and (pointProvider or (current.navigation or {}).creatureClearancesSupported==true) and (current.navigation or {}).movementPointsSupported==true then
        out.movementPoints=movement_points(frame)
        if not out.movementPoints and current.groundEffectsSupported==true then
            out.movementPointStatus={phase="movement_point_input_unavailable",inputAvailable=false,gameEffectClaimed=false}
        end
        if pointProvider and state.settledAt~=state.sequence then
            local ownMovement,protectedMovement
            if commands and commands.movement_point_owner then ownMovement,protectedMovement=commands.movement_point_owner(current,frame) end
            encounter_movement_points.prioritize(frame,current,state.sequence,out,out.movementPoints,prior_requested_spell,
                ownMovement,task_support_action or protectedMovement or task_view and (task_view.hold or task_view.action) or out.consumable and out.consumable.hold)
        end
    end
    local mount=current and (current.navigation or {}).groundMount
    local waitingForMount=mount and (mount.lastPhase=="transport_unknown" or mount.lastPhase=="waiting_for_aura")
    if out.encounterOwnership and out.action and (out.focusGuid or task_support_action) and
       unmounted_combat_actions[out.action.capability] and mount and #frame.pending==0 and
       (mount.selfMounted==true and (mount.selfGroundSpell or 0)>0 or
        waitingForMount and (mount.selfMounted==true or (mount.selfGroundSpell or 0)>0)) then
        -- Keep the selected combat task. Its next turn uses the received dismount.
        out.action=nil;out.followFormation=nil;out.portalCatchup=nil
        if not waitingForMount then
            out.action={capability="dismount_ground",sessionId=current.sessionId,selfGuid=current.selfGuid,
                visitId=current.visitId,observationSequence=state.sequence,spellId=mount.selfGroundSpell}
        end
    elseif (not flightpoint or not flightpoint.active()) and out.encounterOwnership and movement and movement.follow_mount and current and current_visit(current) and
       current.sessionId==frame.session_id and frame.input.observationSequence==state.sequence and
       state.settledAt~=state.sequence and #frame.pending==0 and
       (not out.action or out.action==optional_buff_action or out.action==idle_recovery_action) and not out.focusGuid and
       not (task_view and task_view.hold) and not (out.consumable and out.consumable.hold) then
        local riding=movement.follow_mount(current,state.sequence)
        if riding then out.action=riding;out.followFormation=nil;out.portalCatchup=nil end
    end
    if movement and movement.commit_follow_mount then movement.commit_follow_mount(out.action) end
    if flightpoint and current and current.hostOwned==true and current.sessionId==frame.session_id and
       frame.input.kind=="encounter" and frame.input.observationSequence==state.sequence and state.settledAt~=state.sequence then
        local available=out.action==nil and #frame.pending==0
        local quiet=available and not out.focusGuid and not task_support_action and not out.portalCatchup and
            not (task_view and (task_view.task or task_view.hold)) and not (out.consumable and out.consumable.hold) and
            not (out.corpseLoot and out.corpseLoot.corpseGuid) and not (spell_invocation and spell_invocation.pending())
        local defaultFollow=movement and movement.follow_owner_by_default==true and (current.navigation or {}).followFormationSupported==true
        local proposal,request=flightpoint.decide(frame,current,quiet,available,defaultFollow)
        if proposal then out.action,out.actionRequestId=proposal,request end
        if quiet and flightpoint.active() then out.followFormation=nil end
    end
    if task_view and task_view.stationary then
        out.followFormation,out.portalCatchup=nil,nil
        if not transient_tasks.allow(task_view,current,out.action) then out.action=nil;out.actionRequestId=nil end
    end
    patrol_response(frame,current,out)
    proximity_guard(frame,current,out)
    if encounter_kite and movement and current and current.sessionId==frame.session_id and
       (state.kite or encounter_kite.enabled(current,intent)) and
       frame.input.kind=="encounter" and frame.input.observationSequence==state.sequence and current_visit(current) and
       state.settledAt~=state.sequence then
        local busy=not encounter_kite.clear(observation) or task_support_action or prior_requested_spell or out.actionRequestId or out.portalCatchup or out.followFormation or
            task_view and (task_view.active or task_view.hold or task_view.stationary) or
            prior_intent and prior_intent.objectivePull or (out.consumable or {}).hold or
            spell_invocation and spell_invocation.pending()
        encounter_kite.decide(frame,current,state,out,intent,busy,classes,movement,damage_spell,proposal)
    end
    -- Apply only to this tank's actual scripted approach step. Neither
    -- advisory updates nor other actions inherit an exception.
    local escort=prior_intent and prior_intent.scriptEscort
    if escort and out.action and out.action.capability=="approach_target" and
       out.action.targetGuid==prior_intent.explicitPullGuid and current and current.hostOwned and
       out.movementPoints and out.movementPoints.creatureClearances then
        local boss=out.action.targetGuid
        local function controlled(id)
            if state.controls[id] or (current.controlObserved or {})[id] and current.controlObserved[id].active then return true end
            for _,aura in ipairs(current.protectedAuras or {}) do if aura.targetGuid==id then return true end end
        end
        if not controlled(escort) and not controlled(boss) then out.movementPoints.creatureClearances[escort]=nil end
    end
    if shot_proposal and shot_proposal.action==out.action then state.pulseShot={key=shot_proposal.key,target=shot_proposal.target} end
    if commands and commands.ranged_finish then commands.ranged_finish(out.action) end
    if transient_tasks and task_view and task_view.action==out.action then
        if transient_tasks.ramp_projection and not transient_tasks.ramp_projection(task_view,out.action,out.movementPoints) then
            out.action=nil;out.actionRequestId=nil
        else out.actionRequestId=transient_tasks.commit(task_view,out.action) end
    end
    if spell_invocation then out.actionRequestId=spell_invocation.commit(out.action) or out.actionRequestId end
    out.actionRequestId=classes.commit(out.action) or out.actionRequestId
    if auto_equipment then auto_equipment.commit(out.action) end
    if commands and commands.body_input then
        commands.body_input(frame,current,out,task_view and (task_view.task or task_view.hold) or
            spell_invocation and spell_invocation.pending() or flightpoint and flightpoint.active() or out.corpseLoot and out.corpseLoot.corpseGuid,
            task_view and task_view.active)
    end
    if loot_roll then loot_roll.commit(out.action) end
    if consumables and consumables.commit_wait_use then consumables.commit_wait_use(out.action) end
    if commands and commands.commit_banish then out.actionRequestId=commands.commit_banish(out.action) or out.actionRequestId end
    if pack_proposal and out.action==pack_proposal.action then
        out.actionRequestId=commands.commit_pack_cast(out.action,state.sequence,frame.clock.monotonicMs,pack_proposal.gcd)
    end
    if commands and commands.objective_status then
        commands.objective_status(frame,current,out,task_view and (task_view.task or task_view.hold) or
            spell_invocation and spell_invocation.pending() or flightpoint and flightpoint.active(),prior_intent)
    end
    if movement and movement.commit_cloud then out.actionRequestId=movement.commit_cloud(out.action) or out.actionRequestId end
    local a=out.action
    if a and current and current.mapId==489 and a.targetGuid then
        local profile=classes.for_player((current.players or {})[current.selfGuid])
        local generic=a.capability=="cast_spell" and a.targets and a.targets.mask==2 and
            a.targets.objectGuid==a.targetGuid and warsong_unit_spell(profile,(current.spells or {})[tostring(a.spellId)])
        local direct=a.capability=="heal" and profile and profile.wsg_periodic_heal
        if not out.actionRequestId and (generic or direct) then
            state.wsgUnits=state.wsgUnits or {session=current.sessionId,body=current.selfGuid,
                visit=current.visitId,pending={},recheck={}}
            out.actionRequestId="wsg:unit:"..current.visitId..":"..state.sequence
            state.wsgUnits.pending[out.actionRequestId]={target=a.targetGuid,spell=a.spellId,
                capability=a.capability,periodic=generic and profile.wsg_periodic_heal~=nil}
        elseif a.capability=="approach_target" and a.requireLos and not out.actionRequestId and
               state.wsgUnits and state.wsgUnits.recheck[a.targetGuid] then
            out.actionRequestId="wsg:position:"..current.visitId..":"..a.observationSequence
            state.wsgUnits.recheck[a.targetGuid]=out.actionRequestId
        end
    end
    return out
end

-- Read existing lifecycle custody only; goal completion must not interpret a
-- missing output row as proof that a queued/uncertain child disappeared.
local function goal_child_retained(child)
    if child.kind=="spell" and spell_invocation then
        local data=spell_invocation.export_state().data
        for _,name in ipairs({"current","nextCast","releasing"}) do if data[name] and data[name].id==child.id then return true end end
        local row=spell_invocation.request_status(child.id)
        return row and (row.current==true or row.pendingCleanup==true or (row.receipt or {}).outcome=="unknown" or
            ((row.receipt or {}).payload or {}).reconciliationRequired==true) or false
    elseif child.kind=="task" and transient_tasks then
        local data=transient_tasks.export_state().data
        if child.dungeon then
            return data.plan and data.plan.runId==child.dungeon or data.clearResume and data.clearResume.runId==child.dungeon or false
        end
        return data.current and data.current.id==child.id or data.next and data.next.id==child.id or false
    elseif child.kind=="objective" and commands then
        local data=commands.export_state().data
        for _,name in ipairs({"leadObjective","priorLead"}) do
            local row=data[name]
            if row and row.id==child.id and (not row.ended or row.operation) then return true end
        end
        return false
    elseif child.kind=="engage" and commands then
        local pull=commands.export_state().data.pull
        return pull and pull.id==child.id and pull.commandSequence==child.commandSequence or false
    end
end
-- How often to decide. The host ticks every 250 ms; a policy may ask to
-- decide less often while nothing is going on, and the host still decides at
-- once on combat, cast, aura, chat, party, loot, death, transfer packets and
-- on any queued event or unsettled press (policy_wake.go). Movement and
-- object updates do not wake it, so a body that follows, or holds a goal,
-- decides every 500 ms: that also renews the 1 s encounter lease that
-- formation following needs. A body with nothing to follow decides once a
-- second. Anything active returns to every tick.
local idle_decide_ms={stationary=1000,following=500}
local function empty(t) return type(t)~="table" or next(t)==nil end
local function decide_interval(frame,o,out)
    if type(o)~="table" then return nil,"no_observation" end
    if out.healingCast then return nil,"finishing_heal" end
    if out.action then return nil,"action" end
    if not empty(frame.pending) then return nil,"pending_press" end
    -- An expired accepted row waits only for a late result; it does not keep
    -- the body deciding every tick (Tyrande, review of 964).
    for _,row in ipairs(frame.retainedUnknownActions or {}) do
        if row.custody~="expired_unverified" then return nil,"retained_unknown" end
    end
    if not host_can_decide(o) then return nil,"host_not_deciding" end
    if o.sessionId~=frame.session_id then return nil,"other_session" end
    local self=(o.players or {})[o.selfGuid]
    -- inCombat may be false or absent out of combat.
    if not (self and self.aliveKnown==true and self.alive==true) then return nil,"not_alive" end
    if not (self.combatKnown==true and self.inCombat~=true) then return nil,"combat" end
    if not empty(o.engagement) then return nil,"engagement" end
    -- A questing runner's exploration work holds the interaction slot and its
    -- own movement override; this policy is not steering the body then, and
    -- combat still wakes it at once. Any other owner keeps every tick.
    -- The host's observation carries unset fields as zero values: a free
    -- interaction slot reads owner="", which is truthy in Lua.
    local owner=(o.interaction or {}).owner
    if owner=="" then owner=nil end
    local exploring=owner=="exploration"
    if owner and not exploring then return nil,"interaction" end
    for _,t in pairs(o.targets or {}) do if t.engaged==true then return nil,"engaged_target" end end
    local nav=o.navigation or {}
    if (nav.movementOwner or {}).active==true and not exploring then return nil,"movement_owner" end
    if nav.motionUnconfirmed==true then return nil,"motion_unconfirmed" end
    if transient_tasks and transient_tasks.busy and transient_tasks.busy() then return nil,"task" end
    if transient_tasks and transient_tasks.withholds_assistance and transient_tasks.withholds_assistance() then return nil,"task" end
    if spell_invocation and spell_invocation.pending and spell_invocation.pending() then return nil,"spell_invocation" end
    if exploring then return idle_decide_ms.following,"exploration_work" end
    if nav.following==true or out.followFormation or out.goalIntent and out.goalIntent.phase and out.goalIntent.phase~="uncommissioned" then
        return idle_decide_ms.following,"following"
    end
    return idle_decide_ms.stationary,"stationary"
end

local function decide(frame)
    -- Ordinary decorations (engage, boss script, goal intent, retained
    -- unknowns) belong to gameplay decisions, not the advisory pass.
    if frame.input.kind=="movement_points" then return decide_core(frame) end
    frame=pending_for_current_goals(frame)
    local out=decide_core(frame)
    out.retainedUnknownActions=frame.retainedUnknownActions
    if commands and commands.engage_status then out.engageIntent=commands.engage_status(policy_observation or observation) end
    if commands and commands.boss_script_status then out.bossScript=commands.boss_script_status() end
    if goal_intent then goal_intent.decorate(frame,policy_observation or observation,out,goal_child_retained) end
    if frame.input.kind=="encounter" then
        local o=policy_observation or observation
        local every,reason=decide_interval(frame,o,out)
        if party_water and o and o.sessionId==frame.session_id and current_visit(o) and frame.input.observationSequence==state.sequence then
            state.partyWater=state.partyWater or {}
            local s=state.partyWater
            -- Only use an idle, owned frame. Never replace a class action,
            -- interrupt a task or borrow the operator's recovery lease.
            local settling=(s.phase=="settling" or s.phase=="reconcile") and (o.interaction or {}).owner=="trade"
            local quiet=(reason=="stationary" or reason=="following" or (reason=="interaction" and settling))
                and o.hostOwned==true and out.encounterOwnership
                and not out.action and not out.actionRequestId and not out.focusGuid and not out.portalCatchup
                and not (out.consumable or {}).hold and not (out.engageIntent or {}).active and not (out.attachedPolicy or {}).hold
                and (not out.goalIntent or out.goalIntent.phase=="uncommissioned")
                and not (task_view and (task_view.hold or task_view.task)) and not (flightpoint and flightpoint.active())
                and state.settledAt~=state.sequence and (not frame.pending_active or tostring(frame.pending_active)=="0")
                and not frame.pending_truncated and not M_proximity_danger(o)
            local action,label=party_water.step(s,o,frame,quiet)
            if action then
                out.action,out.actionRequestId=action,label
                every,reason=nil,"action"
            end
            out.partyWater={phase=s.phase,peerGuid=s.peer,entry=s.entry,count=s.count,
                giftActionId=s.giftActionId,pendingRequest=s.pending and s.pending.id,
                serverComplete=s.serverComplete,inventoryConfirmed=s.phase=="complete"}
        end
        out.observe=every and {encounter={everyMs=every}} or {}
        out.decideCadence={everyMs=every or 250,reason=reason}
    end
    return out
end
return {decide=decide, on_event=on_event, export_state=export_state, import_state=import_state,
        movement_points=(type(intent.movement_points)=="function" or type(intent.cloud_points)=="function") and movement_points or nil,
        creature_clearances=encounter_movement_points and encounter_movement_points.creature_clearances,
        conversation_admission=encounter_conversation_admission and encounter_conversation_admission.decide,
        mission_repair=encounter_mission_repair and encounter_mission_repair.decide,
        follow_formation=encounter_formation and encounter_formation.decide,
        service_destination=encounter_formation and encounter_formation.service_destination,
        spell_learning_review=spell_invocation and spell_invocation.learning_review,
        mana_supply_plan=encounter_mana_supply and function(input) return encounter_mana_supply.plan(input,encounter_disposal,encounter_gear) end,
        profession_practice_choice=encounter_gathering and encounter_gathering.practice_choice,
        profession_harvest_choice=encounter_gathering and encounter_gathering.harvest_choice,
        profession_lockpicking_choice=encounter_professions and encounter_professions.lockpicking
            and encounter_professions.lockpicking.choose,
        gear_evaluation=encounter_gear and encounter_gear.evaluate,
        trade_consent=encounter_trade_consent and encounter_trade_consent.decide,
        stipend_selection=encounter_stipend_selection and encounter_stipend_selection.decide,
        quest_reward_choice=encounter_quest_rewards and function(input)
            if type(input)~="table" then return encounter_quest_rewards.decide(input) end
            local preference={}
            for key,value in pairs(input) do preference[key]=value end
            preference.mode="offer_preference"
            local choice=encounter_quest_rewards.decide(preference)
            if choice.status=="selected" then return choice end
            if input.items==nil then return {status="pending",reason="reward_item_metadata_required"} end
            return encounter_quest_rewards.decide(input)
        end,
        mailbox_target=encounter_stipend_selection and encounter_stipend_selection.mailbox_target,
        disposal_evaluation=encounter_disposal and function(input)
            if type(input)~="table" then return encounter_disposal.decide(input) end
            return encounter_disposal.classify(input.mode,input.item,input.context,encounter_gear)
        end,
        starter_spell=starter_spells and function(input) return starter_spells.decide(input,intent.damage,encounter_movement,encounter_starter_objectives) end}
