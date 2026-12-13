-- Encounter session for a body whose presses and combat movement come from an
-- attached policy (char play --policy-act-mode control).
--
-- This session proposes no spell, attack or combat movement of its own, so
-- the attached policy never replaces one of its proposals and no wait in
-- this file depends on an action that was not sent. What stays here is what
-- the attached policy has no way to express:
--   following the owner (formation and portal catch-up) out of combat,
--   loot rolls and corpse looting,
--   death and corpse recovery,
--   yielding to an operator recovery hold,
--   the owner's run / hold / stop.
-- It also says, each tick, whether the attached policy may act at all:
-- output.attachedPolicy = {hold=true, reason=...} keeps the body with Lua for
-- that tick. The harness still asks the attached policy and records its
-- answer, but sends nothing from it.
--
-- Owner input, through the ordinary command event:
--   {task="attached_policy", mode="run"}   the attached policy acts (default)
--   {task="attached_policy", mode="hold"}  it does not; this session carries on
--   {task="attached_policy", mode="stop"}  it does not, and this session
--                                          proposes nothing either
-- The mode is kept across reloads. It is not a timeout: it stays until the
-- owner changes it.
local movement = encounter_movement
local loot_roll = encounter_loot_roll
local corpse_loot = encounter_corpse_loot
local death_recovery = encounter_death_recovery
local stock = encounter_stock_session or {}

-- Tuning, not transport rules.
local tuning = {
    follow_in_combat = false,   -- in combat the attached policy steers
    loot_in_combat = false,
    claim_support = true,       -- the attached policy owns interrupts and resurrection presses
}
local modes = {run=true, hold=true, stop=true}
local state = {mode="run"}
local observation, sequence

local function alive(unit)
    return unit and unit.present == true and unit.aliveKnown == true and unit.alive == true
end
local function dead(unit)
    return unit and unit.present == true and unit.aliveKnown == true and unit.alive ~= true
end
local function host_can_decide(obs)
    return obs.hostOwned == true or obs.hostRequested == true or
        (obs.hostOwned == nil and not obs.worldObservationRevision)
end
local function current_visit(obs)
    return type(obs.mapId) == "number" and type(obs.visitId) == "string" and #obs.visitId > 0 and #obs.visitId <= 80
end
local function engaged(obs)
    for _, target in pairs(obs.targets or {}) do
        if alive(target) and target.engaged == true then return true end
    end
    local self = (obs.players or {})[obs.selfGuid]
    return self and self.inCombat == true
end

local function on_event(event)
    local value = event.kind == "command" and event.value
    if type(value) == "table" and value.task == "attached_policy" then
        -- An unknown mode changes nothing and is reported, never guessed.
        if modes[value.mode] then
            state.mode, state.rejected = value.mode, nil
        else
            state.rejected = tostring(value.mode)
        end
        return true
    end
    if movement and not movement.on_event(event) then return false end
    if loot_roll and not loot_roll.on_event(event) then return false end
    if corpse_loot and not corpse_loot.on_event(event) then return false end
    if death_recovery and not death_recovery.on_event(event) then return false end
    if event.kind == "encounter_observation" then observation, sequence = event.value, event.sequence end
    return true
end

local function decide(frame)
    local out = {controlSession={mode=state.mode, rejectedMode=state.rejected}}
    local function hold(reason)
        -- The first reason stands: it is the one that decided the tick.
        if not out.attachedPolicy then out.attachedPolicy = {hold=true, reason=reason} end
    end
    if state.mode ~= "run" then hold("owner_" .. state.mode) end
    local obs = observation
    local input = frame.input or {}
    if type(obs) ~= "table" or obs.sessionId ~= frame.session_id then return out end

    -- A loot roll arrives on its own tick kind. It is this session's action.
    if input.kind == "loot_roll" then
        if loot_roll and state.mode ~= "stop" and #frame.pending == 0 then
            local roll = loot_roll.decide(frame, encounter_gear)
            out.lootRollAssessment = roll.assessment
            if roll.action then
                out.action = roll.action
                loot_roll.commit(out.action)
                hold("loot_roll")
            end
        end
        return out
    end
    if input.kind ~= "encounter" or input.observationSequence ~= sequence then return out end

    local self = (obs.players or {})[obs.selfGuid]
    if (obs.interaction or {}).owner == "recovery" then
        -- An operator is recovering this body. Nothing acts except the dead
        -- body's own recovery, which holds that same custody.
        hold("operator_recovery")
        out.phase = "operator_recovery_hold"
        if state.mode ~= "stop" and death_recovery and dead(self) then
            local recovery = death_recovery.decide(frame, obs, sequence)
            out.deathRecovery = recovery
            out.action = recovery.action
        end
        return out
    end
    if not alive(self) then
        -- Dead, a ghost, or not yet observed: no presses from anyone.
        hold(dead(self) and "dead" or "self_not_observed_alive")
        if state.mode ~= "stop" and death_recovery then
            local recovery = death_recovery.decide(frame, obs, sequence)
            out.deathRecovery = recovery
            out.action = recovery.action
        end
        return out
    end
    if death_recovery then out.deathRecovery = death_recovery.decide(frame, obs, sequence) end
    if state.mode == "stop" then return out end

    if host_can_decide(obs) and current_visit(obs) then
        -- The claim a hostile press must match. It is made for this
        -- observation only; the harness checks the action against it.
        out.encounterOwnership = {visitId=obs.visitId, observationSequence=sequence,
            resurrection=tuning.claim_support, interrupts=tuning.claim_support}
    end
    local fighting = engaged(obs)
    local quiet = #frame.pending == 0

    if corpse_loot and (tuning.loot_in_combat or not fighting) then
        local loot = corpse_loot.decide(frame, obs, quiet, fighting)
        out.corpseLoot = loot
        if quiet and loot.action then
            out.action = loot.action
            hold("corpse_loot")
        end
        -- While a corpse is being worked, the body stays with this session.
        if loot.corpseGuid then hold("corpse_loot") end
    end

    if movement and out.encounterOwnership and not out.action and quiet and
       not (out.corpseLoot and out.corpseLoot.corpseGuid) and (tuning.follow_in_combat or not fighting) then
        if movement.portal_catchup then out.portalCatchup = movement.portal_catchup(frame, obs, sequence) end
        if not out.portalCatchup and movement.follow_formation then
            out.followFormation = movement.follow_formation(frame, obs, sequence)
        end
    end
    return out
end

local function export_state()
    return {version=1, data={control=state,
        movement=movement and movement.export_state and movement.export_state(),
        lootRoll=loot_roll and loot_roll.export_state(),
        corpseLoot=corpse_loot and corpse_loot.export_state(),
        deathRecovery=death_recovery and death_recovery.export_state()}}
end

local function import_state(checkpoint)
    if type(checkpoint) ~= "table" or checkpoint.version ~= 1 or type(checkpoint.data) ~= "table" then return false end
    local data = checkpoint.data
    -- A checkpoint from the stock session has no control block. Its waits
    -- belong to behaviours this session does not run, so nothing is carried.
    if data.control ~= nil and (type(data.control) ~= "table" or not modes[data.control.mode]) then return false end
    if data.control then
        if data.movement and (not movement or not movement.import_state or not movement.import_state(data.movement)) then return false end
        if data.lootRoll and (not loot_roll or not loot_roll.import_state(data.lootRoll)) then return false end
        if data.corpseLoot and (not corpse_loot or not corpse_loot.import_state(data.corpseLoot)) then return false end
        if data.deathRecovery and (not death_recovery or not death_recovery.import_state(data.deathRecovery)) then return false end
        state = {mode=data.control.mode}
    end
    return true
end

-- The host calls other functions of the policy by name (formation planning,
-- gear evaluation, trade consent and so on). Those are the stock ones.
local policy = {}
for name, value in pairs(stock) do policy[name] = value end
policy.decide, policy.on_event, policy.export_state, policy.import_state = decide, on_event, export_state, import_state
return policy
