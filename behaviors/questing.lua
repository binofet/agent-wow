-- Questing: hunt quest objectives between expedition's pick-ups and hand-ins.
--
-- Composition (dev/questing-bundle): `expedition` is behaviors/expedition.lua,
-- loaded before this file; `tasks` is behaviors/task-stack.lua. Expedition
-- keeps quest givers, offers, acceptance, rewards and travel. This file adds
-- one child task, quest_objective: move the leader into an objective area and
-- ask its attached encounter policy (the same Lua the dungeon party uses) to
-- lead the party against the objective's creatures with `lead_objective`.
-- Combat, pulls, readiness and looting stay in that encounter policy.
--
-- Goal params (in addition to expedition's): objectives = list of
--   {questId, mapId, x, y, z, radiusYards, entries?, minHealthPercent?,
--    minManaPercent?, reissueSeconds?, regroupSeconds?}; a known `rendezvous`
-- is the regroup point until the leader has seen every member together.
-- `entries` names the creatures to fight. When absent, the quest's own
-- CREATURE targets from the journal observation are used. Item drops need
-- explicit entries because the journal names the item, not its source.
local M = {}
local function number(v) return tonumber(v) or 0 end
local function equal(a,b) return tostring(a or "") == tostring(b or "") end

local function quest_log(observations)
    local q = observations.quests or {}
    if q.questLogKnown ~= true or type(q.questLog) ~= "table" then return nil end
    local log = {}
    for _,row in ipairs(q.questLog) do
        if number(row.questId) > 0 then log[tostring(row.questId)] = row end
    end
    return log
end

-- Kill targets from the actual journal template; never invented.
local function journal_entries(observations, questId)
    for _,entry in ipairs((observations.journal or {}).entries or {}) do
        if number(entry.questId) == questId and entry.templateKnown == true then
            local out = {}
            for _,t in ipairs(entry.targets or {}) do
                if t.kind == "CREATURE" and number(t.targetId) > 0 and #out < 8 then out[#out+1] = number(t.targetId) end
            end
            return out
        end
    end
    return {}
end

local function valid_objective(row)
    if type(row) ~= "table" or number(row.questId) <= 0 or row.questId % 1 ~= 0 then return false end
    for _,axis in ipairs({"x","y","z"}) do
        if type(row[axis]) ~= "number" or row[axis] ~= row[axis] or math.abs(row[axis]) > 40000 then return false end
    end
    local r = row.radiusYards
    if type(row.mapId) ~= "number" or row.mapId < 0 or row.mapId % 1 ~= 0
       or type(r) ~= "number" or r < 10 or r > 100 then return false end
    if row.entries ~= nil and (type(row.entries) ~= "table" or #row.entries < 1 or #row.entries > 8) then return false end
    return true
end

-- The first configured objective whose quest is in the own log and unfinished.
function M.next_objective(state)
    local log = quest_log(state.observations or {})
    if not log then return nil end
    local deferred = (state.memory or {}).deferredQuests or {}
    local rows = (state.goal.params or {}).objectives or {}
    assert(type(rows) == "table" and #rows <= 32, "bounded objectives required")
    for _,row in ipairs(rows) do
        assert(valid_objective(row), "objective needs questId, mapId, x/y/z, radiusYards 10..100, at most 8 entries")
        local own = log[tostring(row.questId)]
        local cooling = deferred["quest_objective:" .. tostring(row.questId)]
        if own and not own.complete and not own.failed
           and not (cooling and number(state.now) < number(cooling.retryAfter)) then return row end
    end
end

-- Expedition works first while it has a hand-in or pick-up it can start now.
local function expedition_has_work(state, log)
    local params, memory = state.goal.params or {}, state.memory or {}
    local function cooling(kind, id)
        local row = (memory.deferredQuests or {})[kind .. ":" .. tostring(id)]
        return row and number(state.now) < number(row.retryAfter)
    end
    for _,row in ipairs(params.handIns or {}) do
        local own = log[tostring(row.questId)]
        if own and own.complete and not own.failed and not cooling("hand_in", row.questId) then return true end
    end
    for _,row in ipairs(params.pickups or {}) do
        if not log[tostring(row.questId)] and not cooling("pickup", row.questId) and not cooling("followup", row.questId)
           and not (expedition.rewarded and expedition.rewarded(state.observations, (state.body or {}).sessionId, row.questId)) then
            for _,id in ipairs(params.targetQuestIds or {}) do if id == row.questId then return true end end
        end
    end
    return false
end

local function inside(p, row, margin)
    if type(p) ~= "table" or not p.known or not p.mapKnown or not equal(p.mapId or 0, row.mapId) then return false end
    local dx, dy, dz = number(p.x) - row.x, number(p.y) - row.y, number(p.z) - row.z
    local r = row.radiusYards - margin
    return dx*dx + dy*dy + dz*dz <= r*r
end

-- The leader's own encounter decision, as its attached policy last reported it.
local function lead_phase(observations, id)
    local decision = (observations.policy or {}).latestDecision or {}
    local lead = decision.leadObjective or (decision.output or {}).leadObjective
    if type(lead) == "table" and lead.id == id then return lead.phase or "", lead end
end

-- Followers stop at their last sighting of the leader. Remember where the
-- leader last saw every other online member, so a lead blocked on members it
-- cannot observe can walk back there instead of waiting forever.
local function note_regroup(state)
    local obs = state.observations or {}
    local group = (obs.party or {}).group or {}
    local p = (obs.actions or {}).position or {}
    if group.inGroup ~= true or type(group.members) ~= "table" or not p.known or not p.mapKnown then return end
    local seen = {}
    for _, row in ipairs((obs.world or {}).nearbyPlayers or {}) do
        if row.present then seen[tostring(row.guid)] = true end
    end
    for _, m in ipairs(group.members) do
        if not m.self and m.online and not seen[tostring(m.guid)] then return end
    end
    state.memory.regroup = {mapId=p.mapId or 0, x=number(p.x), y=number(p.y), z=number(p.z), at=number(state.now)}
end

local function missing_members(lead)
    for _, reason in pairs(((lead or {}).partyReadiness or {}).context or {}) do
        if reason == "member_observation_missing" then return true end
    end
    return false
end

M.ENDED = {canceled=true, superseded=true, scope_changed=true, not_current_group_leader=true, leader_died=true,
           roster_changed=true, leader_observation_unavailable=true, observed_guardians_defeated_pylon_unverified=true}

function M.quest_objective(context, frame)
    local state, data = context.state, frame.data
    local log = quest_log(context.observations)
    if not log then return tasks.await(context, "own_quest_log_unknown") end
    local own = log[tostring(data.questId)]
    local done = not own or own.complete or own.failed
    local child = frame.child; frame.child = nil
    if frame.waiting then
        local reply, wait = tasks.call(context, frame, frame.waiting.method)
        if wait then return wait end
        if reply.readError then frame.leadId = nil end
    end
    if child and child.status == "blocked" then
        tasks.pop(context, {status="blocked", reason=child.reason, taskKind="quest_objective", data=data})
        return tasks.await(context, "quest_child_deferred")
    end
    if done then
        if frame.leadId and not frame.canceled then
            frame.canceled = true
            local _, wait = tasks.call(context, frame, "session.send_event",
                {kind="command", value={task="cancel_task", id=frame.leadId}}, "ending_lead_objective")
            return wait
        end
        tasks.pop(context, {status="complete", data=data})
        return tasks.await(context, own and "objective_complete" or "objective_quest_left_log")
    end
    local p = ((context.observations.actions or {}).position) or {}
    if frame.regroupTo then  -- Its lead is already canceled: walk back to where everyone was seen.
        local back = frame.regroupTo
        frame.regroupTo, frame.leadId, frame.canceled = nil, nil, nil
        frame.regroupedFrom = back.at or "rendezvous"
        tasks.push(context, "travel", {mapId=back.mapId, x=back.x, y=back.y, z=back.z, questId=data.questId})
        return
    end
    local phase, lead = nil, nil
    if frame.leadId and not frame.canceled then phase, lead = lead_phase(context.observations, frame.leadId) end
    -- A live lead owns its area and fights; chasing a creature past the edge
    -- is part of that fight. Walk back in only when no lead is running.
    local live = frame.leadId and not frame.canceled and not (phase and M.ENDED[phase])
    -- A live lead that reports the leader outside its area is not fighting:
    -- walk in and keep the same lead.
    local idleOutside = live and phase == "waiting_for_objective_area"
    if (not live or idleOutside) and not inside(p, data, 5) then
        if not live then frame.leadId, frame.canceled = nil, nil end
        tasks.push(context, "travel", {mapId=data.mapId, x=data.x, y=data.y, z=data.z, questId=data.questId})
        return
    end
    local enc = context.observations.encounter or {}
    local group = ((context.observations.party or {}).group) or {}
    if not equal(enc.sessionId, state.body.sessionId) or not equal(enc.selfGuid, state.body.selfGuid)
       or type(enc.visitId) ~= "string" or type(enc.mapId) ~= "number" then
        return tasks.await(context, "encounter_identity_unknown")
    end
    if group.inGroup ~= true or not equal(group.leaderGuid, state.body.selfGuid) then
        return tasks.await(context, "not_party_leader")
    end
    if not (phase == "waiting_for_party_readiness" and missing_members(lead)) then frame.missingSince = nil
    elseif not frame.missingSince then frame.missingSince = number(state.now) end
    local back, meet = context.memory.regroup, state.goal.params.rendezvous
    if not back and type(meet) == "table" and meet.known and type(meet.x) == "number" and type(meet.y) == "number"
       and type(meet.z) == "number" then
        back = {mapId=meet.mapId or 0, x=meet.x, y=meet.y, z=meet.z}  -- Nobody seen together yet: the party's meeting point.
    end
    if frame.missingSince and back and number(state.now) - frame.missingSince >= number(data.regroupSeconds or 45)
       and inside(p, {mapId=back.mapId, x=back.x, y=back.y, z=back.z, radiusYards=1000}, 0) then
        -- One trip per sighting: a dead, released or stuck member is not
        -- found by walking back again to the same place.
        if (back.at or "rendezvous") == frame.regroupedFrom
           or inside(p, {mapId=back.mapId, x=back.x, y=back.y, z=back.z, radiusYards=15}, 0) then
            return tasks.await(context, "regroup_point_reached_members_missing")
        end
        frame.canceled, frame.missingSince = true, nil
        frame.regroupTo = back
        local _, wait = tasks.call(context, frame, "session.send_event",
            {kind="command", value={task="cancel_task", id=frame.leadId}}, "regrouping_unseen_members")
        return wait
    end
    local reissue = number(data.reissueSeconds) > 0 and data.reissueSeconds or 20
    if frame.leadId and not (phase and M.ENDED[phase] and number(state.now) - number(frame.sentAt) >= reissue) then
        return tasks.await(context, "leading_objective:" .. tostring(phase or "awaiting_policy_report"))
    end
    local entries = data.entries or journal_entries(context.observations, data.questId)
    if #entries == 0 then
        tasks.pop(context, {status="blocked", reason="objective_entries_unknown", taskKind="quest_objective", data=data})
        return tasks.await(context, "quest_child_deferred")
    end
    context.memory.serial = context.memory.serial + 1
    frame.leadId = "quest:" .. tostring(data.questId) .. ":" .. tostring(context.memory.serial)
    frame.sentAt, frame.canceled = number(state.now), nil
    local _, wait = tasks.call(context, frame, "session.send_event", {kind="command", value={
        task="lead_objective", id=frame.leadId, sessionId=state.body.sessionId, selfGuid=state.body.selfGuid,
        visitId=enc.visitId, mapId=enc.mapId, groupGuid=group.groupGuid,
        anchor={x=data.x, y=data.y, z=data.z}, radiusYards=data.radiusYards, entries=entries,
        minHealthPercent=data.minHealthPercent or 60, minManaPercent=data.minManaPercent or 40}}, "starting_lead_objective")
    return wait
end

expedition.attach({handlers={quest_objective=M.quest_objective}})

local policy = {questing=M}
function policy.decide(state)
    local memory = state.memory or {}
    state.memory = memory
    note_regroup(state)
    local stack = memory.stack
    local root = stack and #stack == 1 and stack[1]
    if root and root.kind == state.goal.kind and not root.waiting and not root.child and not root.token
       and #(state.pending or {}) == 0 then
        local log = quest_log(state.observations or {})
        local row = log and not expedition_has_work(state, log) and M.next_objective(state)
        if row then stack[2] = {kind="quest_objective", data=row, stage="start"} end
    end
    return expedition.decide(state)
end
return policy
