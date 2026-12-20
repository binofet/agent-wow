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
-- CREATURE targets from the journal observation are used. For an item-only
-- need, a member can also name sources it witnessed in a corpse window.
--
-- With params.autoQuests=true the leader also plays like a person reading the
-- quest map: for its own log quests it queries the server's quest points of
-- interest (buddy-quests.query_quest_poi / quest_poi), takes an objective
-- area (a block with objectiveIndex >= 0 on its map) and a turn-in area
-- (objectiveIndex -1), and resolves a walkable floor height there with
-- buddy-actions.ground_layers. An unfinished quest then becomes an objective
-- like a configured one (entries from the journal); a complete quest gets one
-- trip to its turn-in area, where expedition's nearby-giver reading hands it
-- in. An empty answer means "no map hint", never "done", and is retried later.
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

-- The journal knows this quest's template (its objectives), whether or not
-- they name creatures: an item objective names only the item.
local function journal_known(observations, questId)
    for _,entry in ipairs((observations.journal or {}).entries or {}) do
        if number(entry.questId) == questId and entry.templateKnown == true then return true end
    end
    return false
end

-- The quest's collection item (kind == "ITEM"); the journal names the item, not its source.
local function journal_item(observations, questId)
    for _,entry in ipairs((observations.journal or {}).entries or {}) do
        if number(entry.questId) == questId and entry.templateKnown == true then
            for _,t in ipairs(entry.targets or {}) do
                if t.kind == "ITEM" and number(t.targetId) > 0 then return number(t.targetId) end
            end
        end
    end
    return 0
end

-- Remember which creature entry each observed guid belongs to (a live creature or
-- a lootable corpse), so a loot receipt can be traced back to what dropped it.
-- Accumulated across ticks because a corpse is looted after it was last seen; the
-- count guard is a safety valve, not normal behaviour.
local function note_corpse_entries(state)
    local memory = state.memory or {}
    local world = (state.observations or {}).world or {}
    local seen = memory.corpseEntries or {}
    local count = 0
    for _ in pairs(seen) do count = count + 1 end
    if count > 4096 then seen = {} end
    memory.corpseEntries = seen
    for _,c in ipairs(world.lootableCorpses or {}) do
        if number(c.entry) > 0 then seen[tostring(c.guid)] = number(c.entry) end
    end
    for _,c in ipairs(world.nearbyCreatures or {}) do
        if number(c.entry) > 0 then seen[tostring(c.guid)] = number(c.entry) end
    end
end

local function drop_scope(state)
    local body, obs = state.body or {}, state.observations or {}
    local enc, me = obs.encounter or {}, (obs.world or {}).self or {}
    if body.sessionId and equal(body.sessionId, (obs.loot or {}).sessionId) and equal(body.sessionId, enc.sessionId)
       and number(body.selfGuid) > 0 and equal(body.selfGuid, enc.selfGuid) and number(enc.visitId) > 0
       and me.present == true and equal(me.guid, body.selfGuid) and me.mapKnown == true
       and equal(me.mapId or 0, enc.mapId) then return enc end
end

local function same_drop_scope(sample, enc)
    return sample and enc and equal(sample.sessionId, enc.sessionId) and equal(sample.selfGuid, enc.selfGuid)
        and equal(sample.visitId, enc.visitId) and equal(sample.mapId, enc.mapId)
end

-- recentItems is a rolling tail (including gathers). A new lastCorpseGuid
-- alone cannot tell which of those receipts came from that corpse. A push
-- belongs to one observed open window if no other window could have paid it.
local function witnessed_drops(state, loot, enc)
    local memory, prior = state.memory, state.memory.lootSample
    local phase = loot.phase
    local sample = {sessionId=enc.sessionId, selfGuid=enc.selfGuid, visitId=enc.visitId, mapId=enc.mapId,
        windows=number(loot.lootWindowsObserved), stored=number(loot.itemsStoredConfirmed)}
    if prior and (sample.windows < prior.windows or sample.stored < prior.stored) then
        prior.corpse, prior.beforeOpen = nil, nil
        return
    end
    memory.lootSample = sample
    if number(loot.pendingGameObjectGuid) > 0 then return end
    sample.beforeOpen = phase == "idle" or phase == "disabled" or phase == "waiting_open"
    if (phase == "window_ready" or phase == "waiting_item" or phase == "waiting_money")
       and sample.windows > 0 and number(loot.pendingCorpseGuid) > 0 then
        sample.corpse = tostring(loot.pendingCorpseGuid)
    end
    if not prior then return end
    local guid
    if sample.windows == prior.windows then
        if sample.corpse and sample.corpse ~= prior.corpse then return end
        guid = prior.corpse
    elseif prior.beforeOpen and sample.windows == prior.windows + 1 then
        guid = sample.corpse
    end
    if not guid or sample.stored <= prior.stored then return end
    -- ItemsStoredConfirmed counts units, not slots. Require the whole
    -- increment to fit in the retained receipt tail, without splitting one.
    local delta, items, fresh = sample.stored - prior.stored, loot.recentItems or {}, {}
    for i = #items, math.max(1, #items - 15), -1 do
        local count = number(items[i].count)
        if count <= 0 or count > delta or count % 1 ~= 0 then return end
        fresh[#fresh+1] = items[i]
        delta = delta - count
        if delta == 0 then return guid, fresh end
    end
end

-- Trace each new loot receipt to the creature that dropped it and record the
-- item -> entry drop sources. Bounded to 8 entries per item; items whose quest
-- left the log are pruned in policy.decide. A GameObject gather is noted so the
-- objective can report objective_gather_unsupported instead of hunting creatures.
local function learn_drop_sources(state)
    local memory = state.memory or {}
    local loot = (state.observations or {}).loot or {}
    local enc = drop_scope(state)
    if loot.sessionId or memory.lootSample then
        if not enc then
            -- A gap cannot join the ends of a loot window.
            if memory.lootSample then memory.lootSample.corpse, memory.lootSample.beforeOpen = nil, nil end
            return
        end
        if not same_drop_scope(memory.lootSample, enc) then
            -- Discard unbound legacy hints and GUIDs from a previous visit.
            memory.lootSample, memory.dropSources, memory.corpseEntries = nil, {}, {}
        end
    end
    note_corpse_entries(state)
    local gather = loot.lastGather or {}
    if number(gather.questId) > 0 then
        memory.gatheredQuests = memory.gatheredQuests or {}
        memory.gatheredQuests[tostring(number(gather.questId))] = number(state.now)
    end
    local lastKey, items
    if enc then
        lastKey, items = witnessed_drops(state, loot, enc)
        if not lastKey then return end
    else
        -- Older goals still use their local hints. Never advertise them.
        lastKey = tostring(loot.lastCorpseGuid or "")
        if lastKey == "" or lastKey == "0" or lastKey == memory.lastLootCorpse then return end
        memory.lastLootCorpse, items = lastKey, loot.recentItems or {}
    end
    local entry = (memory.corpseEntries or {})[lastKey]
    if not entry or entry <= 0 then return end
    local sources = memory.dropSources or {}
    memory.dropSources = sources
    for _,item in ipairs(items) do
        local itemId = number(item.itemId)
        if itemId > 0 then
            local byEntry = sources[tostring(itemId)] or {}
            local n = 0
            for _ in pairs(byEntry) do n = n + 1 end
            if byEntry[tostring(entry)] or n < 8 then
                byEntry[tostring(entry)] = number(byEntry[tostring(entry)]) + number(item.count)
                sources[tostring(itemId)] = byEntry
            end
        end
    end
end

local function within_radius(p, area, r)
    local dx, dy, dz = number(p.x) - number(area.x), number(p.y) - number(area.y), number(p.z) - number(area.z)
    return dx*dx + dy*dy + dz*dz <= r*r
end

-- Candidate creature entries for an objective whose journal row names only an
-- item. Learns from observed drops first; otherwise takes attackable creatures
-- inside the objective area whose faction template is not friendly to us, most
-- numerous first, at most 8. Hostiles and neutrals both qualify; an absent
-- factionTemplateFriendlyToSelf is unknown and is not counted. The test is the
-- encounter policy's own (targets[g].attackable and .factionTemplateFriendlyToSelf);
-- nearbyCreatures carries no such field.
local function objective_entries_from_world(state, data, visibleOnly)
    local obs = state.observations or {}
    local memory = state.memory or {}
    local out = {}
    local itemId = journal_item(obs, number(data.questId))
    local learned = itemId > 0 and (memory.dropSources or {})[tostring(itemId)]
    if learned and not visibleOnly then
        for entry in pairs(learned) do
            if #out < 8 then out[#out+1] = number(entry) end
        end
        if #out > 0 then return out end
    end
    local targets = (obs.encounter or {}).targets or {}
    local counts, order = {}, {}
    local r = number(data.radiusYards)
    for _,c in ipairs((obs.world or {}).nearbyCreatures or {}) do
        if c.present == true and c.aliveKnown == true and c.alive == true
           and c.mapKnown == true and equal(c.mapId or 0, data.mapId)
           and c.positionKnown == true and (c.npcFlags or 0) == 0 and number(c.entry) > 0 then
            if within_radius(c,data,r) then
                local t = targets[tostring(c.guid)]
                if t and t.attackable == true and t.factionTemplateFriendlyToSelf == false then
                    local entry, key = number(c.entry), tostring(number(c.entry))
                    if visibleOnly then
                        -- The world and encounter observations are separate reads.
                        if (not learned or learned[key]) and equal(t.guid,c.guid) and t.entry==entry
                           and t.present and t.aliveKnown and t.alive and not t.protected
                           and t.mapKnown and t.mapId==data.mapId
                           and t.positionKnown and not t.positionInferred and within_radius(t,data,r) then
                            return {entry}
                        end
                    else
                        if not counts[key] then counts[key] = 0; order[#order+1] = entry end
                        counts[key] = counts[key] + 1
                    end
                end
            end
        end
    end
    local remaining = {}
    for _,e in ipairs(order) do remaining[#remaining+1] = e end
    while #remaining > 0 and #out < 8 do  -- most numerous first; no table library.
        local best = 1
        for i = 2, #remaining do
            if counts[tostring(remaining[i])] > counts[tostring(remaining[best])] then best = i end
        end
        out[#out+1] = remaining[best]
        local rest = {}
        for i, e in ipairs(remaining) do if i ~= best then rest[#rest+1] = e end end
        remaining = rest
    end
    return out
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
-- A trip that found nothing there to fight waits ten minutes from its
-- deferral (live 15 Dec: quest 6's named target was absent trip after trip);
-- other deferrals keep the goal's blocked-child cooldown.
local UNSEEN = {objective_sources_unobserved=true, objective_entries_unknown=true}
local UNSEEN_BACKOFF_SECONDS = 600
local function objective_cooling(state, row)
    if not row then return false end
    local now = number(state.now)
    if now < number(row.retryAfter) then return true end
    local cooldown = number((state.goal.params or {}).blockedChildCooldownSeconds)
    if cooldown <= 0 then cooldown = 60 end
    return UNSEEN[row.reason] == true and now < number(row.retryAfter) - cooldown + UNSEEN_BACKOFF_SECONDS
end

-- Restrict choices, never the observed log or receipts. The same source
-- can keep serving members after the leader has collected its reward.
local function selected(state,id)
    return not state.priorityQuestId or equal(state.priorityQuestId,id)
end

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
        if selected(state,row.questId) and own and not own.complete and not own.failed and not objective_cooling(state, cooling) then return row end
    end
    if (state.goal.params or {}).autoQuests ~= true then return nil end
    local configured = {}
    for _,row in ipairs(rows) do configured[tostring(row.questId)] = true end
    for _,id in ipairs(M.log_ids(state.observations or {})) do
        local own, key = log[tostring(id)], tostring(id)
        local area = (((state.memory or {}).poi or {})[key] or {}).objective
        local cooling = deferred["quest_objective:" .. key]
        if selected(state,id) and not configured[key] and own and not own.complete and not own.failed and area
           and not objective_cooling(state, cooling) then
            return {questId=id, mapId=area.mapId, x=area.x, y=area.y, z=area.z, radiusYards=area.radiusYards, source="quest_map",
                    objectiveIndex=area.objectiveIndex}
        end
    end
end

-- Expedition works first while it has a hand-in or pick-up it can start now.
local function expedition_has_work(state, log)
    local params, memory = state.goal.params or {}, state.memory or {}
    if expedition.has_auto_work(state, log) then return true end
    local function cooling(kind, id)
        local row = (memory.deferredQuests or {})[kind .. ":" .. tostring(id)]
        return row and number(state.now) < number(row.retryAfter)
    end
    for _,row in ipairs(params.handIns or {}) do
        local own = log[tostring(row.questId)]
        if selected(state,row.questId) and own and own.complete and not own.failed and not cooling("hand_in", row.questId) then return true end
    end
    for _,row in ipairs(params.pickups or {}) do
        if not state.priorityQuestId and not log[tostring(row.questId)] and not cooling("pickup", row.questId) and not cooling("followup", row.questId)
           and not (expedition.rewarded and expedition.rewarded(state.observations, (state.body or {}).sessionId, row.questId)) then
            for _,id in ipairs(params.targetQuestIds or {}) do if id == row.questId then return true end end
        end
    end
    return false
end

local function inside(p, row, margin)
    if type(p) ~= "table" or not p.known or not p.mapKnown or not equal(p.mapId or 0, row.mapId) then return false end
    return within_radius(p, row, row.radiusYards - margin)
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
    state.memory.memberSeen = state.memory.memberSeen or {}
    for _, row in ipairs((obs.world or {}).nearbyPlayers or {}) do
        if row.present then
            seen[tostring(row.guid)] = true
            -- Each member's own last sighting, for walking back to one who fell out of sight.
            if row.positionKnown == true then
                state.memory.memberSeen[tostring(row.guid)] = {mapId=p.mapId or 0, x=number(row.x), y=number(row.y),
                    z=number(row.z), at=number(state.now)}
            end
        end
    end
    local together = true
    for _, m in ipairs(group.members) do
        if not m.self and m.online and not seen[tostring(m.guid)] then return end
        if not m.self and not m.online then together = false end
    end
    state.memory.regroup = {mapId=p.mapId or 0, x=number(p.x), y=number(p.y), z=number(p.z), at=number(state.now)}
    return together
end

local function missing_members(lead)
    for _, reason in pairs(((lead or {}).partyReadiness or {}).context or {}) do
        if reason == "member_observation_missing" then return true end
    end
    return false
end

M.ENDED = {canceled=true, superseded=true, scope_changed=true, not_current_group_leader=true, leader_died=true,
           roster_changed=true, leader_observation_unavailable=true, observed_guardians_defeated_pylon_unverified=true}

-- Own log quest ids in log order.
function M.log_ids(observations)
    local q, out = observations.quests or {}, {}
    if q.questLogKnown ~= true or type(q.questLog) ~= "table" then return out end
    for _,row in ipairs(q.questLog) do
        if number(row.questId) > 0 and #out < 25 then out[#out+1] = number(row.questId) end
    end
    return out
end

local POI_QUERY, POI_READ, GROUND = "buddy-quests.query_quest_poi", "buddy-quests.quest_poi", "buddy-actions.ground_layers"
local POI_RETRY_SECONDS, POI_WAIT_SECONDS = 600, 10

local function self_position(observations)
    local p = (observations.actions or {}).position or {}
    if p.known and p.mapKnown then return p end
end

-- GroundLayers loads a local map window. A remote map pin is a bearing,
-- never an observed floor, giver, or destination to tell another member.
-- Re-read the full area inside one 180-yard leg, leaving room for
-- the actual corridor to bend or change elevation.
local GROUND_RANGE, TURNIN_DIRECT = 240, 160
local function yards_xy(a, b)
    return math.sqrt((number(a.x) - number(b.x))^2 + (number(a.y) - number(b.y))^2)
end

-- Objective indices the journal observes finished (current >= required).
function M.finished_objectives(observations, questId)
    local finished = {}
    for _,entry in ipairs((observations.journal or {}).entries or {}) do
        if number(entry.questId) == questId then
            for _,t in ipairs(entry.targets or {}) do
                if t.currentKnown and number(t.requiredCount) > 0 and number(t.currentCount) >= number(t.requiredCount) then
                    finished[tostring(number(t.index))] = true
                end
            end
        end
    end
    return finished
end

-- Quests whose map area is not yet known for this session, at most five. A
-- located objective area goes stale once the journal shows that objective
-- finished, so a quest with several areas moves on to the next one.
function M.unlocated(state)
    local memory, out = state.memory or {}, {}
    local sid = (state.body or {}).sessionId
    for _,id in ipairs(M.log_ids(state.observations or {})) do
        local row = (memory.poi or {})[tostring(id)]
        local fresh = type(row) == "table" and equal(row.sessionId, sid)
            and (row.state == "located" or number(state.now) - number(row.at) < POI_RETRY_SECONDS)
        if fresh and row.turninHint then
            local p = self_position(state.observations)
            local hint = row.turninHint
            if p and (not equal(p.mapId or 0, hint.mapId) or yards_xy(p, hint) <= TURNIN_DIRECT) then
                fresh = false  -- Resolve the real turn-in from its full POI once in range.
            end
        end
        local area = fresh and row.objective
        if area and M.finished_objectives(state.observations or {}, id)[tostring(number(area.objectiveIndex))] then
            fresh = false
        end
        if selected(state,id) and not fresh and #out < 5 then out[#out+1] = id end
    end
    return out
end

-- The objective block to hunt: the lowest objective index on this map whose
-- journal objective is not yet observed finished; the turn-in block is -1.
local function choose_blocks(observations, questId, blocks, mapId)
    local finished = M.finished_objectives(observations, questId)
    local objective, turnin
    for _,block in ipairs(blocks or {}) do
        local index = number(block.objectiveIndex)
        if equal(block.mapId, mapId) and #(block.points or {}) > 0 then
            if index == -1 then turnin = turnin or block
            elseif index >= 0 and not finished[tostring(index)]
                   and (not objective or index < number(objective.objectiveIndex)) then objective = block end
        end
    end
    return objective, turnin
end

-- Other blocks of the selected objective's unfinished index on this map, in
-- server order. The server may split one objective into several polygons;
-- the ground stage probes these after the selected block yields no floor,
-- so a distant first polygon cannot hide a walkable sibling.
local function same_index_siblings(blocks, selected, mapId)
    local out, index = {}, number(selected.objectiveIndex)
    for _,block in ipairs(blocks or {}) do
        if block ~= selected and equal(block.mapId, mapId) and #(block.points or {}) > 0
            and number(block.objectiveIndex) == index then out[#out+1] = block end
    end
    return out
end

-- Candidate points: the polygon's centroid, then up to seven of its vertices.
local function candidates(block, z)
    local pts, sx, sy = block.points, 0, 0
    for _,p in ipairs(pts) do sx = sx + number(p.x); sy = sy + number(p.y) end
    local cx, cy, radius = sx / #pts, sy / #pts, 0
    for _,p in ipairs(pts) do
        local d = math.sqrt((number(p.x) - cx)^2 + (number(p.y) - cy)^2)
        if d > radius then radius = d end
    end
    local out = {{x=cx, y=cy, z=z}}
    for i,p in ipairs(pts) do if i <= 7 then out[#out+1] = {x=number(p.x), y=number(p.y), z=z} end end
    return out, math.max(20, math.min(100, radius))
end

function M.locate_quests(context, frame)
    local state, memory = context.state, context.memory
    local sid = state.body.sessionId
    memory.poi = memory.poi or {}
    local function record(id, row)
        row.sessionId, row.at = sid, state.now
        memory.poi[tostring(id)] = row
    end
    local p = self_position(context.observations)
    if not p then return tasks.await(context, "quest_map_waiting_for_position") end
    if frame.stage == "start" then
        frame.pressAt = state.now
        frame.stage = "query"
        local _, wait = tasks.call(context, frame, POI_QUERY, {sessionId=sid,
            requestId="poi-" .. tostring(math.floor(number(state.now) * 1000)), questIds=frame.data.questIds}, "querying_quest_map")
        return wait
    end
    if frame.stage == "query" then
        local _, wait = tasks.call(context, frame, POI_QUERY, {}, "querying_quest_map")
        if wait then return wait end
        frame.stage = "read"
    end
    if frame.stage == "read" then
        local reply, wait = tasks.call(context, frame, POI_READ, {questIds=frame.data.questIds}, "reading_quest_map")
        if wait then return wait end
        if reply.readError then
            for _,id in ipairs(frame.data.questIds) do record(id, {state="read_error", reason=reply.readError}) end
            tasks.pop(context, {status="quest_map_read_error"})
            return tasks.await(context, "quest_map_read_error")
        end
        local unknown = false
        for _,q in ipairs(reply.quests or {}) do if q.known ~= true then unknown = true end end
        if unknown and number(state.now) - number(frame.pressAt) < POI_WAIT_SECONDS then
            return tasks.await(context, "waiting_for_quest_map")  -- read again next tick
        end
        frame.areas = {}
        for _,q in ipairs(reply.quests or {}) do
            local id = number(q.questId)
            if q.known ~= true then record(id, {state="no_reply"})
            else
                local objective, turnin = choose_blocks(context.observations, id, q.blocks, p.mapId)
                if not objective and not turnin then record(id, {state="no_map_hint"})
                else
                    record(id, {state="locating"})
                    if objective then
                        frame.areas[#frame.areas+1] = {questId=id, kind="objective", block=objective,
                            siblings=same_index_siblings(q.blocks, objective, p.mapId)}
                    end
                    if turnin then
                        local points = candidates(turnin, number(p.z))
                        local distant = true
                        for _,point in ipairs(points) do
                            if yards_xy(p, point) <= GROUND_RANGE then distant = false end
                        end
                        if distant then
                            record(id, {state="distant", turninHint={mapId=number(p.mapId), x=points[1].x, y=points[1].y}})
                        else
                            frame.areas[#frame.areas+1] = {questId=id, kind="turnin", block=turnin}
                        end
                    end
                end
            end
        end
        frame.stage = "ground"
    end
    if frame.stage == "ground" then
        local area = frame.areas[1]
        if not area then
            tasks.pop(context, {status="quest_map_read"})
            return tasks.await(context, "quest_map_read")
        end
        -- Probe the selected block first, then same-index siblings on this
        -- map: one ground_layers call per block, first resolvable floor wins.
        if not area.queue then
            area.queue = {area.block}
            for _, sibling in ipairs(area.siblings or {}) do area.queue[#area.queue+1] = sibling end
            area.at = 1
        end
        local spot, radius
        while area.at <= #area.queue do
            local points, blockRadius = candidates(area.queue[area.at], number(p.z))
            local reply, wait = tasks.call(context, frame, GROUND, {sessionId=sid, selfGuid=state.body.selfGuid,
                mapId=number(p.mapId), points=points}, "resolving_quest_area_floor")
            if wait then return wait end
            area.at = area.at + 1
            for _,column in ipairs(reply.columns or {}) do
                if not spot and (column.error or "") == "" and #(column.heights or {}) > 0 then
                    local best
                    for _,h in ipairs(column.heights) do
                        if not best or math.abs(h - number(p.z)) < math.abs(best - number(p.z)) then best = h end
                    end
                    spot = {x=number((column.point or {}).x), y=number((column.point or {}).y), z=best}
                end
            end
            if spot then radius = blockRadius break end
        end
        local row = memory.poi[tostring(area.questId)] or {}
        -- Resolving the turn-in later must not erase an unresolved hunt.
        if area.kind == "objective" and not spot then row.objectiveUnresolved = true end
        if spot then
            row[area.kind] = {mapId=number(p.mapId), x=spot.x, y=spot.y, z=spot.z, radiusYards=radius,
                objectiveIndex=number(area.block.objectiveIndex)}
            row.state = "located"
        elseif row.state ~= "located" then row.state = "no_floor" end
        -- Shift without the table library.
        local rest = {}
        for i = 2, #frame.areas do rest[#rest+1] = frame.areas[i] end
        frame.areas = rest
        return tasks.await(context, "quest_area_resolved")
    end
    return tasks.await(context, "quest_map_stage_unknown")
end

-- Resolve a nearby floor only when this turn-in actually wins scheduling.
-- Shorter probes are alternatives to a missing floor or a refused route.
local PROBE_YARDS = {140, 90, 45}
function M.approach_turnin(context, frame)
    local state, obs = context.state, context.observations
    local row = (context.memory.poi or {})[tostring(frame.data.questId)]
    local function finish(reason)
        tasks.pop(context, {status=reason})
        return tasks.await(context, reason)
    end
    if not row or not row.turninHint or not equal(row.sessionId, state.body.sessionId) then
        return finish("turnin_reassess")
    end
    local hint, p = row.turninHint, self_position(obs)
    if frame.child then
        local child = frame.child
        frame.child = nil
        if child.status == "arrived" then return finish("turnin_approached") end
        if child.reason ~= "travel_route_plan_unavailable" and child.reason ~= "travel_leg_not_closer" then
            row.retryAfter = number(state.now) + 15
            return finish(child.reason or "turnin_leg_unconfirmed")
        end
    end
    if not frame.waiting then
        if not p or not equal(p.mapId or 0, hint.mapId) or M.role(state) == "member"
           or yards_xy(p, hint) <= TURNIN_DIRECT then return finish("turnin_reassess") end
        frame.probe = number(frame.probe) + 1
        local yards = PROBE_YARDS[frame.probe]
        if not yards then
            row.retryAfter = number(state.now) + 15
            return finish("turnin_ground_unavailable")
        end
        local scale = yards / yards_xy(p, hint)
        frame.point = {x=number(p.x)+(hint.x-number(p.x))*scale,
                       y=number(p.y)+(hint.y-number(p.y))*scale, z=number(p.z)}
    end
    local reply, wait = tasks.call(context, frame, GROUND, {sessionId=state.body.sessionId,
        selfGuid=state.body.selfGuid, mapId=hint.mapId, points={frame.point}}, "probing_turnin_approach")
    if wait then return wait end
    local c = (reply.columns or {})[1] or {}
    local visit = (obs.encounter or {}).visitId
    if not p or not equal(p.mapId or 0, hint.mapId) or not equal(reply.sessionId, state.body.sessionId)
       or not equal(reply.selfGuid, state.body.selfGuid) or not equal(reply.mapId or 0, hint.mapId)
       or number(visit) <= 0 or not equal(reply.visitId, visit)
       or not c.point or yards_xy(c.point, frame.point) > 0.05 or (c.error or "") ~= "" or #(c.heights or {}) == 0 then
        return tasks.await(context, "turnin_probe_unavailable")
    end
    local z = c.heights[1]
    for _,h in ipairs(c.heights) do if math.abs(h-number(p.z)) < math.abs(z-number(p.z)) then z = h end end
    tasks.push(context, "travel", {mapId=hint.mapId, x=number(c.point.x), y=number(c.point.y), z=z,
        questId=frame.data.questId, toward=hint, turnin=frame.data.turnin, supplyScope=frame.data.supplyScope, ownSupply=frame.data.ownSupply})
end

-- Party needs (known problem K17). Objectives are led by the party leader,
-- so a member that falls behind tells the party what it still needs, the way
-- a person says "I still need wolf meat": a WBPARTY1 PARTY addon message
--   NEED|quest|objectiveIndex|map|x|y|z|radius|entry1..entry8
--   SEEK|quest|objectiveIndex|item|map|roster|leader  (no known floor)
--   DONE|quest|objectiveIndex          TURNIN|quest|map|x|y|z
-- The area comes from the member's own quest map (the server answers POI only
-- for the asker's log). The leader reads current members' newest message per
-- quest, at most NEED_TTL_MS old, and leads those needs after its own log. A
-- human leader simply ignores the messages; nothing assumes an AI leader.
-- A member busy at givers resends only when idle again, so a need stays
-- fresh for five minutes (five resend periods).
local NEED_TTL_MS, NEED_RESEND_SECONDS = 300000, 60
local function party_group(observations) return ((observations.party or {}).group) or {} end
function M.role(state)
    local g = party_group(state.observations or {})
    if g.inGroup ~= true then return "solo" end
    return equal(g.leaderGuid, (state.body or {}).selfGuid) and "leader" or "member"
end

-- Newest message per (sender, quest) from current members, fresh only.
function M.party_needs(state)
    local obs = state.observations or {}
    local members = {}
    for _,m in ipairs(party_group(obs).members or {}) do members[tostring(m.guid)] = true end
    -- The client keeps a received message for a minute only, and a member busy
    -- at givers resends later than that: remember each member's latest word
    -- per quest here, for NEED_TTL_MS from when it was received.
    local memory = state.memory or {}
    state.memory = memory
    local heard = memory.partyHeard or {}
    memory.partyHeard = heard
    local now = number(state.now)
    for _,m in ipairs((((obs.encounter or {}).party or {}).messages) or {}) do
        local f = m.fields or {}
        local sender = tostring(m.senderGuid or "")
        local seek = f[1]=="SEEK" and equal(f[2],state.priorityQuestId) and number(f[2])>0
        if seek or ((f[1] == "NEED" or f[1] == "DONE" or f[1] == "TURNIN") and number(f[2]) > 0)
           or (f[1] == "BAGS" and #f >= 3) then
            local key = sender .. ":" .. (f[1] == "BAGS" and "bags" or tostring(number(f[2])))
            local at = now - number(m.ageMs) / 1000
            local old = heard[key]
            -- A withdrawal can arrive in the same millisecond as a search.
            -- Observe local receive order even when sampled age is rounded.
            local ordered = old and (seek or (old.fields or {})[1]=="SEEK")
            if not old or (ordered and number(m.sequence)>number(old.sequence))
               or (not ordered and old.sequence ~= tostring(m.sequence) and at > number(old.at)) then
                local scoped = seek and type(m.ageMs)=="number" and m.ageMs>=0 and m.ageMs<60000
                    and number(m.sequence)>0 and (obs.encounter or {}).visitId or nil
                heard[key] = {sender=sender, at=at, sequence=tostring(m.sequence), fields=f, seekVisit=scoped}
            end
        end
    end
    -- Newest first (ties between needs keep this order); no table library.
    local rows = {}
    for key,row in pairs(heard) do
        if not members[row.sender] or (now - number(row.at)) * 1000 >= NEED_TTL_MS then
            heard[key] = nil
        elseif not equal(row.sender, (state.body or {}).selfGuid) then
            local i = #rows + 1
            while i > 1 and (number(rows[i-1].at) < number(row.at)
                or (number(rows[i-1].at) == number(row.at) and tostring(rows[i-1].sender) > tostring(row.sender))) do
                rows[i] = rows[i-1]; i = i - 1
            end
            rows[i] = row
        end
    end
    local needs, turnins, searches = {}, {}, {}
    for _,row in ipairs(rows) do
        local f, sender = row.fields or {}, row.sender
        if selected(state,f[2]) then
            do
                if f[1] == "NEED" and #f >= 8 then
                    -- Area only until the member has witnessed a source.
                    local entries = {}
                    for j = 9, math.min(#f, 16) do if number(f[j]) > 0 then entries[#entries+1] = number(f[j]) end end
                    local r = number(f[8])
                    if r >= 10 and r <= 100 then
                        needs[#needs+1] = {questId=number(f[2]), objectiveIndex=number(f[3]), mapId=number(f[4]),
                            x=number(f[5]), y=number(f[6]), z=number(f[7]), radiusYards=r,
                            entries=#entries > 0 and entries or nil, member=sender}
                    end
                elseif f[1]=="SEEK" and #f==7 and equal(f[2],state.priorityQuestId)
                   and row.seekVisit and equal(row.seekVisit,(obs.encounter or {}).visitId)
                   and f[6]==M.roster(party_group(obs)) and equal(f[7],state.body.selfGuid)
                   and equal(f[5],(obs.encounter or {}).mapId) and now>=number(row.at)
                   and number(f[3])>=4 and number(f[3])<=9 and number(f[3])%1==0
                   and number(f[4])>0 and number(f[4])<=4294967295 and number(f[4])%1==0 then
                    searches[#searches+1]={member=sender,objectiveIndex=number(f[3]),item=number(f[4])}
                elseif f[1] == "TURNIN" and #f >= 6 then
                    turnins[#turnins+1] = {questId=number(f[2]), mapId=number(f[3]), x=number(f[4]), y=number(f[5]), z=number(f[6]), member=sender}
                end
            end
        end
    end
    return needs, turnins, searches
end

-- BAGS|freeSlots|junkToSell, newest per member. A blocked seller can
-- withdraw (DEFER) or still need room at a different vendor (OTHER).
-- Keep the real count so older readers retain their bounded wait.
local function unavailable_here(f, vendor)
    if f[4] == "DEFER" then return #f == 5 and expedition.inventory_guid(f[5]) end
    if f[4] == "OTHER" and #f <= 12 then
        for i = 5, #f do if equal(f[i], vendor) then return true end end
    end
end
local function bag_requests(state)
    M.party_needs(state)
    local requests = {}
    for _,row in pairs((state.memory or {}).partyHeard or {}) do
        local f = row.fields or {}
        if f[1] == "BAGS" and number(f[3]) > 0 then requests[#requests+1] = row end
    end
    return requests
end
function M.party_bag_pressure(state, vendor, requests)
    local rows, deferred = {}, false
    for _,row in ipairs(requests or bag_requests(state)) do
        local f = row.fields
        if unavailable_here(f, vendor) then
            deferred = true
        else
            rows[#rows+1] = {member=row.sender, free=number(f[2]), sales=number(f[3])}
        end
    end
    return rows, deferred
end

-- Keep waiting for active sellers, including legacy reports, up to the
-- arrival bound. Give a definite deferral one final scan interval.
local VENDOR_TRAVEL_SECONDS, VENDOR_WAIT_BOUND_SECONDS, VENDOR_TRIP_RETRY_SECONDS, VENDOR_AT_YARDS = 300, 240, 600, 12
local VENDOR_WAIT_SCAN_SECONDS = 15
function M.party_vendor_trip(state)
    local memory = state.memory or {}
    local bags = memory.bagState or {}
    local trip = memory.vendorTrip
    local now = number(state.now)
    local p = ((state.observations or {}).actions or {}).position or {}
    if not (p.known and p.mapKnown) then return nil end
    local requests = bag_requests(state)
    -- Two fruitless scans used to clear the trip and immediately start
    -- it again. Back off each missed vendor until the bags change.
    local revision = (memory.bagFacts or {}).inventoryRevision
    local misses = memory.vendorMisses or {}
    for guid, miss in pairs(misses) do
        if not equal(revision, miss.revision) or not expedition.vendor_cooling(miss, now) then misses[guid] = nil end
    end
    -- Short of room starts a trip; once there, junk left keeps it going until
    -- the leader's own visit ended (sold or blocked) or two looks found none.
    local ownDone = false
    if trip then
        for _,visit in pairs(memory.vendorVisits or {}) do
            if number(visit.at) >= number(trip.started) then ownDone = true end
        end
        if not ownDone and not memory.vendorSale and number(trip.ownScans) >= 2 then
            if trip.vendor and not trip.ownMissed then
                misses[trip.vendor] = {revision=revision, at=now}
                memory.vendorMisses = misses
                trip.ownMissed = true
            end
            ownDone = true
        end
    end
    -- Choose among vendors with actual work before leaving. Once there,
    -- keep the arrival clock and grace for this stop while sellers finish.
    local need = not ownDone and not memory.vendorSale and (bags.pressure == true or trip ~= nil and number(bags.sales) > 0)
    local best, bestDistance, members, deferred, own
    for guid,v in pairs(memory.vendors or {}) do
        if equal(v.mapId, p.mapId or 0) then
            local d = expedition.distance(v,p)
            local arrived = trip and trip.arrived and guid == trip.vendor and d <= VENDOR_AT_YARDS
            if arrived or not best or d < bestDistance then
                local here, blocked = M.party_bag_pressure(state, guid, requests)
                local mine = need and not misses[guid] and not expedition.vendor_cooling((memory.vendorVisits or {})[guid], now)
                if mine or #here > 0 or trip and (trip.arrived or trip.ended) then
                    best, bestDistance, members, deferred, own = v, d, here, blocked, mine
                    if arrived then break end
                end
            end
        end
    end
    memory.partyBagPressure = members and #members > 0 or nil
    if not best then
        if trip and not trip.arrived and not trip.ended then memory.vendorTrip = nil end
        return nil
    end
    if memory.vendorSale then own = trip and trip.arrived and not trip.ended and bestDistance <= VENDOR_AT_YARDS end
    if trip and not trip.ended and (trip.arrived and now - number(trip.arrived) >= VENDOR_WAIT_BOUND_SECONDS
       or not trip.arrived and now - number(trip.started) >= VENDOR_TRAVEL_SECONDS) then
        trip.ended = now
    end
    if trip and trip.ended then
        if now - number(trip.ended) < VENDOR_TRIP_RETRY_SECONDS then
            if not own and #members == 0 then memory.vendorTrip = nil end
            return nil
        end
        memory.vendorTrip = nil; trip = nil
    end
    if not own and #members == 0 then
        if deferred and trip and trip.arrived and bestDistance <= VENDOR_AT_YARDS then
            trip.deferredAt = trip.deferredAt or now
            if now - number(trip.deferredAt) < VENDOR_WAIT_SCAN_SECONDS then return {wait=true, sellOwn=false} end
        end
        memory.vendorTrip = nil
        return nil, deferred and "party_vendor_deferred" or nil
    end
    if not trip then trip = {started=now}; memory.vendorTrip = trip end
    if not trip.arrived then trip.vendor = best.guid end
    if bestDistance > VENDOR_AT_YARDS then return {travel={mapId=best.mapId, x=best.x, y=best.y, z=best.z}} end
    trip.arrived = trip.arrived or now
    -- At the vendor: wait here while members sell; sell the leader's own too.
    return {wait=true, sellOwn=own}
end

-- One short wait at the vendor; the trip decides again after it. The
-- leader's own junk is sold through expedition's vendor_scan meanwhile.
function M.vendor_wait(context, frame)
    local memory = context.memory
    frame.startedAt = frame.startedAt or context.state.now
    local trip, reason = M.party_vendor_trip(context.state)
    if not (trip and trip.wait) then  -- Everyone is done (or the bound passed).
        local status = reason or "party_vendor_wait_ended"
        tasks.pop(context, {status=status})
        return tasks.await(context, status)
    end
    if trip.sellOwn and not frame.scanned
       and number(context.state.now) - number(memory.vendorsScannedAt) >= VENDOR_WAIT_SCAN_SECONDS then
        frame.scanned = true
        memory.vendorsScannedAt = context.state.now
        if memory.vendorTrip then memory.vendorTrip.ownScans = number(memory.vendorTrip.ownScans) + 1 end
        tasks.push(context, "vendor_scan", {sell=true, any=true})
        return
    end
    if number(context.state.now) - number(frame.startedAt) >= 10 then
        tasks.pop(context, {status="waited_at_vendor"})
        return tasks.await(context, "waited_at_vendor")
    end
    return tasks.await(context, "waiting_for_party_vendor_sales")
end

-- The party need most members share; ties keep message order.
function M.next_party_need(state)
    local needs = M.party_needs(state)
    local deferred = (state.memory or {}).deferredQuests or {}
    local best, bestCount, counts = nil, 0, {}
    for _,n in ipairs(needs) do
        local key = tostring(n.questId) .. ":" .. tostring(n.objectiveIndex)
        counts[key] = (counts[key] or 0) + 1
    end
    for _,n in ipairs(needs) do
        local key = tostring(n.questId) .. ":" .. tostring(n.objectiveIndex)
        local cooling = deferred["quest_objective:" .. tostring(n.questId)]
        if counts[key] > bestCount and not objective_cooling(state, cooling) then
            best, bestCount = n, counts[key]
        end
    end
    if best then
        return {questId=best.questId, objectiveIndex=best.objectiveIndex, mapId=best.mapId, x=best.x, y=best.y, z=best.z,
                radiusYards=best.radiusYards, entries=best.entries, source="party_need"}, bestCount
    end
end

-- A leader's own objective yields to a need two or more members share,
-- unless a member needs the leader's quest too: the party works on what
-- most of it holds, like people.
local function party_first(state, own, need, count)
    if not need then return own end
    if not own then return need end
    if count < 2 then return own end
    for _,n in ipairs((M.party_needs(state))) do
        if n.questId == number(own.questId) then return own end
    end
    return need
end

local function same_destination(a, b)
    return equal(a.mapId or 0, b.mapId or 0) and a.x == b.x and a.y == b.y and a.z == b.z
end

-- A reported need belongs to the party even when the leader is done.
-- While traveling, require a current report at the actual selected area.
local function objective_open(state, data, own, trip)
    if data.source == "party_need" then
        for _,n in ipairs((M.party_needs(state))) do
            if n.questId == number(data.questId) and n.objectiveIndex == number(data.objectiveIndex)
               and (not trip or same_destination(n, trip)) then return true end
        end
        return false
    end
    return own and not own.complete and not own.failed
        and not (data.source == "quest_map" and data.objectiveIndex ~= nil and
            M.finished_objectives(state.observations, number(data.questId))[tostring(number(data.objectiveIndex))])
end

local function fmt(v) return tostring(math.floor(number(v) * 10 + 0.5) / 10) end

-- A configured area or learned drop needs one current objective from
-- this body's journal. Multiple rows or targets have no unique binding.
local function member_target(state, id)
    local obs, sid = state.observations, state.body.sessionId
    local q, journal = obs.quests or {}, obs.journal or {}
    if not equal(journal.sessionId, sid) or not equal(q.sessionId, sid)
       or number(q.questLogRevision) <= 0 or not equal(journal.questLogRevision, q.questLogRevision) then return end
    local target
    for _,row in ipairs(journal.entries or {}) do
        if number(row.questId) == id then
            if target or not row.templateKnown or row.failed or row.complete or #(row.targets or {}) ~= 1 then return end
            target = row.targets[1]
        end
    end
    if target and number(target.targetId) > 0 and number(target.requiredCount) > 0 then return target end
end

-- A location for one item slot cannot authorize a different item or slot.
local function area_item(state,area)
    if area.source~="quest_map" then return end
    local item=member_target(state,area.questId)
    if item and item.kind=="ITEM" and type(item.index or 0)=="number" and (item.index or 0)+4==area.objectiveIndex
       and not (item.currentKnown and number(item.currentCount)>=number(item.requiredCount)) then
        return item.targetId
    end
end

-- The second result means there is insufficient evidence to announce OR
-- retract an unfinished need. A real map area wins over a configured one.
local function member_area(state, id)
    local body, obs = state.body, state.observations
    local located = (state.memory.poi or {})[tostring(id)] or {}
    if not equal(located.sessionId, body.sessionId) then return nil, true end
    if located.objective then return located.objective end
    if located.objectiveUnresolved or not (located.state == "no_map_hint"
       or (located.state == "located" and located.turnin) or (located.state == "distant" and located.turninHint)) then
        return nil, true
    end
    local rows = (((state.goal or {}).params or {}).objectives or {})
    if type(rows) ~= "table" or #rows > 32 then return nil, true end
    local area
    for _,row in ipairs(rows) do
        if type(row) == "table" and number(row.questId) == id then
            if area or not valid_objective(row) then return nil, true end
            area = row
        end
    end
    if not area then return end
    local group, enc = party_group(obs), obs.encounter or {}
    local me = (obs.world or {}).self or {}
    if M.role(state) ~= "member" or not group.known or number(group.groupGuid) <= 0 or number(group.leaderGuid) <= 0
       or not equal(obs.party.sessionId, body.sessionId) or not equal(enc.sessionId, body.sessionId)
       or not me.present or not equal(me.guid, body.selfGuid) or not me.mapKnown or not equal(me.mapId or 0, area.mapId)
       or not equal(enc.selfGuid, body.selfGuid) or number(enc.visitId) <= 0 or not equal(enc.mapId, area.mapId) then
        return nil, true
    end
    local member, leader = false, false
    for _,m in ipairs(group.members or {}) do
        if m.online and equal(m.guid, body.selfGuid) then member = true end
        if m.online and equal(m.guid, group.leaderGuid) then leader = true end
    end
    if not member or not leader then return nil, true end
    local target = member_target(state, id)
    if not target or (target.kind ~= "ITEM" and target.kind ~= "CREATURE") then return nil, true end
    local slot, item = target.index or 0, target.kind == "ITEM"
    if type(slot) ~= "number" or slot < 0 or slot % 1 ~= 0 or slot > (item and 5 or 3) then return nil, true end
    local index = area.objectiveIndex
    if index == nil then index = item and slot + 4 or slot end
    if index ~= slot and not (item and index == slot + 4) then return nil, true end
    if target.currentKnown and number(target.currentCount) >= number(target.requiredCount) then return end
    return {mapId=area.mapId, x=area.x, y=area.y, z=area.z, radiusYards=area.radiusYards, objectiveIndex=index}
end

-- Do not substitute a configured creature, another quest's item or a gather.
local function member_drop_entries(state, id, area)
    local memory = state.memory
    if not same_drop_scope(memory.lootSample, drop_scope(state))
       or (memory.gatheredQuests or {})[tostring(id)] then return {} end
    local item = member_target(state, id)
    if not item or item.kind ~= "ITEM"
       or (item.currentKnown and number(item.currentCount) >= number(item.requiredCount)) then return {} end
    -- Quest templates number item slots from zero. POIs can use the slot
    -- directly or put it after the four creature/object slots.
    local slot, index = number(item.index), number(area.objectiveIndex)
    if slot < 0 or slot > 5 or slot % 1 ~= 0 or (index ~= slot and index ~= slot + 4) then return {} end
    local out = {}
    for key,count in pairs((memory.dropSources or {})[tostring(item.targetId)] or {}) do
        local e = number(key)
        if e > 0 and e <= 4294967295 and e % 1 == 0 and tostring(e) == key
           and number(count) > 0 and number(count) % 1 == 0 then
            local i = #out + 1
            while i > 1 and out[i-1] > e do out[i] = out[i-1]; i = i - 1 end
            out[i] = e
            if #out > 8 then out[9] = nil end
        end
    end
    return out
end

local function report_key(state)
    local group = party_group(state.observations or {})
    local key = tostring(group.groupGuid) .. "|" .. tostring(group.leaderGuid) .. "|" .. tostring((state.observations.encounter or {}).visitId)
    for _,m in ipairs(group.members or {}) do key = key .. "|" .. tostring(m.guid) end
    return key
end
local function turnin_message(key, t)
    return "TURNIN|" .. key .. "|" .. tostring(number(t.mapId)) .. "|" .. fmt(t.x) .. "|" .. fmt(t.y) .. "|" .. fmt(t.z)
end

-- An unresolved item has no location to advertise. Request a lookup only
-- for the focused quest, bound to the current leader and journal slot.
local function seek_item(state,id)
    local obs,sid=state.observations,state.body.sessionId
    local p,g,e=self_position(obs),party_group(obs),obs.encounter or {}
    local row=(state.memory.poi or {})[tostring(id)]
    local own=(quest_log(obs) or {})[tostring(id)]
    if not id or id~=state.priorityQuestId or M.role(state)~="member" or not own or own.complete or own.failed
       or not row or row.state~="located" or not row.objectiveUnresolved or not row.turnin or row.objective
       or not equal(row.sessionId,sid) or not p or not equal(p.mapId or 0,row.turnin.mapId)
       or not g.known or number(g.groupGuid)<=0 or number(g.leaderGuid)<=0 or not equal(obs.party.sessionId,sid)
       or not equal(e.sessionId,sid) or not equal(e.selfGuid,state.body.selfGuid)
       or not equal(e.mapId,p.mapId or 0) or number(e.visitId)<=0 then return end
    local key,seen=M.roster(g)
    if not key or not seen[tostring(state.body.selfGuid)] or not seen[tostring(g.leaderGuid)] then return end
    local target=member_target(state,id)
    if not target or target.kind~="ITEM" or
       (target.currentKnown and number(target.currentCount)>=number(target.requiredCount)) then return end
    local slot=target.index or 0
    if type(slot)~="number" or slot<0 or slot>5 or slot%1~=0 then return end
    local body="SEEK|"..id.."|"..(slot+4).."|"..target.targetId.."|"..e.mapId.."|"..key.."|"..g.leaderGuid
    return {key=tostring(id),questId=id,kind="SEEK",body=body,objectiveIndex=slot+4,item=target.targetId,
        source="member_cache",scope=report_key(state),sessionId=sid,visitId=e.visitId,mapId=e.mapId},row,p
end

-- What this member should tell the party now, if anything: one message.
function M.member_message(state)
    local memory = state.memory or {}
    local log = quest_log(state.observations or {})
    local q, journal = state.observations.quests or {}, state.observations.journal or {}
    if not log or not equal(q.sessionId, state.body.sessionId) or #q.questLog ~= 25 or number(q.questLogRevision) <= 0 then return nil end
    -- These are separate reads. A newer journal invalidates both positive
    -- and negative statements from this log until the next observation.
    if equal(journal.sessionId, q.sessionId) and number(journal.questLogRevision) > number(q.questLogRevision) then return nil end
    -- A new leader, roster or visit has not heard earlier announcements:
    -- say everything again. (A restarted leader runner still hears the
    -- periodic resend within NEED_TTL_MS.)
    local key = report_key(state)
    if memory.toldKey ~= key then memory.toldParty, memory.toldKey = {}, key end
    local told = memory.toldParty or {}
    -- First retract announcements that no longer hold.
    for key,row in pairs(told) do
        local own = log[key]
        local area, unresolved = member_area(state, number(key))
        local still = own and not own.complete and not own.failed and row.kind == "NEED"
            and (unresolved or (area and number(area.objectiveIndex) == number(row.objectiveIndex)))
        local turnin = own and own.complete and row.kind == "TURNIN"
        local seeking = row.kind=="SEEK" and own and not own.complete and not own.failed and (unresolved or area)
        if not still and not turnin and not seeking and row.kind ~= "DONE" then
            return {key=key, kind="DONE", objectiveIndex=row.objectiveIndex,
                    body="DONE|" .. key .. "|" .. tostring(number(row.objectiveIndex))}
        end
    end
    for _,id in ipairs(M.log_ids(state.observations or {})) do
        local key, own = tostring(id), log[tostring(id)]
        local row = told[key]
        local due = selected(state,id) and (not row or row.kind == "DONE" or number(state.now) - number(row.at) >= NEED_RESEND_SECONDS)
        local located = (memory.poi or {})[key] or {}
        if (due or (row and row.kind=="SEEK" and located.objective and selected(state,id))) and own and not own.failed then
            if own.complete and located.turnin then
                return {key=key, kind="TURNIN", body=turnin_message(key,located.turnin)}
            elseif not own.complete then
                local o = member_area(state, id)
                if o and journal_known(state.observations or {}, id) then
                    local entries = journal_entries(state.observations or {}, id)
                    local body = "NEED|" .. key .. "|" .. tostring(number(o.objectiveIndex)) .. "|" .. tostring(number(o.mapId)) .. "|" ..
                        fmt(o.x) .. "|" .. fmt(o.y) .. "|" .. fmt(o.z) .. "|" .. tostring(math.floor(number(o.radiusYards)))
                    if #entries == 0 then entries = member_drop_entries(state, id, o) end
                    for _,e in ipairs(entries) do
                        local nextBody = body .. "|" .. tostring(e)
                        if #nextBody > 200 then break end
                        body = nextBody
                    end
                    return {key=key, kind="NEED", objectiveIndex=o.objectiveIndex, body=body}
                end
                local seek=seek_item(state,id)
                if seek then return seek end
            end
        end
    end
end

-- Only a finished visit can report a deferral. A sale reply by itself
-- proves neither that the bag changed nor that the seller is finished.
local function blocked_vendor(memory, now, urgent)
    local guid, latest, blocked = nil, nil, {}
    for key, visit in pairs(memory.vendorVisits or {}) do
        if number(visit.at) <= now and (not latest or number(visit.at) > number(latest.at)
           or number(visit.at) == number(latest.at) and key < guid) then
            guid, latest = key, visit
        end
        -- Retain each still-unavailable seller, in stable order. Eight
        -- decimal GUIDs fit in 200 bytes. Defer rather than truncate.
        if urgent and visit.status == "blocked" and number(visit.at) <= now
           and expedition.vendor_cooling(visit, now) and #blocked <= 8 then
            local i = #blocked + 1
            while i > 1 and key < blocked[i-1] do blocked[i] = blocked[i-1]; i = i - 1 end
            blocked[i] = key
        end
    end
    if urgent then
        if #blocked == 0 then return end
        if #blocked > 8 then return "|DEFER|" .. guid end
        local suffix = "|OTHER"
        for _,id in ipairs(blocked) do suffix = suffix .. "|" .. id end
        return suffix
    end
    if not latest or latest.status ~= "blocked" then return end
    -- A cooldown can expire while a resumed member still reports junk but
    -- has room again. Retire only that cycle, never a later shortage.
    if expedition.vendor_cooling(latest, now) or number(latest.at) >= number((memory.bagsTold or {}).started)
       and number(memory.bagState.at) >= number(latest.at) then return "|DEFER|" .. guid end
end

function M.bags_message(state)
    local memory = state.memory or {}
    local bags = memory.bagState
    if type(bags) ~= "table" or memory.vendorSale then return nil end
    local told = memory.bagsTold
    local now = number(state.now)
    -- Once short, keep saying how much junk is left until it is all sold:
    -- the leader waits at the vendor for that, not for room alone.
    local reported = told and told.pressure == true
    local selling = bags.pressure == true or (reported and number(bags.sales) > 0)
    local urgent = bags.pressure == true
    local deferred = selling and blocked_vendor(memory, now, urgent) or nil
    if selling and (not reported or now - number(told.at) >= NEED_RESEND_SECONDS or told.sales ~= number(bags.sales)
        or told.deferred ~= deferred or deferred and not urgent) then
        return {kind="BAGS", pressure=not deferred or urgent, sales=number(bags.sales), deferred=deferred,
                started=reported and told.started or now,
                body="BAGS|" .. tostring(number(bags.free)) .. "|" .. tostring(number(bags.sales)) .. (deferred or "")}
    end
    if not selling and reported then
        return {kind="BAGS", pressure=false, body="BAGS|" .. tostring(number(bags.free)) .. "|0"}
    end
end

function M.tell_party(context, frame)
    local state = context.state
    local enc = context.observations.encounter or {}
    local group = party_group(context.observations)
    if not frame.waiting then
        if not equal(enc.sessionId, state.body.sessionId) or type(enc.visitId) ~= "string" or group.inGroup ~= true then
            tasks.pop(context, {status="party_message_not_possible"})
            return tasks.await(context, "party_message_not_possible")
        end
        if frame.data.kind=="SEEK" then
            local current=seek_item(state,frame.data.questId)
            if not current or current.scope~=frame.data.scope or current.body~=frame.data.body then
                tasks.pop(context,{status="request_changed"})
                return tasks.await(context,"request_changed")
            end
        end
        if frame.data.kind=="MEET" then
            local fresh=M.meeting(state)
            if not fresh or fresh.kind~="MEET" or fresh.body~=frame.data.body or fresh.binding~=frame.data.binding then
                tasks.pop(context,{status="leader_report_changed"})
                return tasks.await(context,"leader_report_changed")
            end
            context.memory.meetingSent=state.now
        end
        if frame.data.kind=="TURNIN" then
            local pin=(context.memory.poi or {})[frame.data.key] or {}
            if pin.state=="located" and pin.turnin and pin.turnin.objectiveIndex==-1
               and equal(pin.sessionId,state.body.sessionId) and frame.data.body==turnin_message(frame.data.key,pin.turnin) then
                frame.report={sessionId=state.body.sessionId,selfGuid=state.body.selfGuid,visitId=enc.visitId,
                    roster=report_key(state),point=pin.turnin,at=state.now,
                    logRevision=(context.observations.quests or {}).questLogRevision}
            end
        end
    end
    local reply, wait = tasks.call(context, frame, "buddy-actions.send_party_message", {sessionId=state.body.sessionId,
        selfGuid=state.body.selfGuid, visitId=enc.visitId, expectedGroupGuid=group.groupGuid, body=frame.data.body},
        "telling_party_quest_need")
    if wait then return wait end
    if frame.data.kind=="MEET" then
        tasks.pop(context,{status="meeting_report_finished"})
        return tasks.await(context,"meeting_report_finished")
    end
    if frame.data.kind == "BAGS" then
        context.memory.bagsTold = {pressure=frame.data.pressure, sales=frame.data.sales, deferred=frame.data.deferred,
                                   started=frame.data.started, at=state.now}
        tasks.pop(context, {status="party_told"})
        return tasks.await(context, "party_told")
    end
    if frame.data.kind == "HAVE" then
        context.memory.haveSent = {body=frame.data.body, key=frame.data.haveKey, at=state.now}
        tasks.pop(context, {status="party_told"})
        return tasks.await(context, "party_told")
    end
    context.memory.toldParty = context.memory.toldParty or {}
    -- Throttle even a refusal. Only a matching transport write can bind a
    -- later local approach. This says nothing about delivery to the leader.
    local row = {kind=frame.data.kind, objectiveIndex=frame.data.objectiveIndex, at=state.now}
    local report = frame.report
    local pin=(context.memory.poi or {})[frame.data.key] or {}
    if report and reply.transportWritten==true and reply.phase=="transport_written"
       and equal(report.sessionId,reply.sessionId) and equal(report.selfGuid,reply.selfGuid) and equal(report.visitId,reply.visitId)
       and equal(report.sessionId,state.body.sessionId) and equal(report.selfGuid,state.body.selfGuid)
       and equal(report.visitId,enc.visitId) and report.roster==report_key(state)
       and pin.turnin and same_destination(report.point,pin.turnin) then
        row.writtenStop=report
    end
    context.memory.toldParty[frame.data.key] = row
    tasks.pop(context, {status="party_told"})
    return tasks.await(context, "party_told")
end

-- Sharing quests, as people in a party do. Every party body says which
-- quests it holds (HAVE|id|id...), again when its log or the roster changes
-- and once a minute. A body holding a quest shares it when a current member's
-- fresh list lacks it; of several holders only the lowest guid shares, once per
-- quest per five minutes. Every body accepts a pending share from a current
-- party member for a quest not in its own log. A member that never says HAVE
-- (a human) is never assumed to lack anything.
local HAVE_RESEND_SECONDS, SHARE_RETRY_SECONDS = 60, 300
local function roster_key(state, group)
    group = group or party_group(state.observations or {})
    local key = tostring(group.leaderGuid) .. "|" .. tostring((((state.observations or {}).encounter) or {}).visitId)
    for _,m in ipairs(group.members or {}) do key = key .. "|" .. tostring(m.guid) end
    return key
end

function M.have_message(state)
    local body = "HAVE"
    for _,id in ipairs(M.log_ids(state.observations or {})) do body = body .. "|" .. tostring(id) end
    local sent, key = (state.memory or {}).haveSent, roster_key(state)
    if sent and sent.body == body and sent.key == key and number(state.now) - number(sent.at) < HAVE_RESEND_SECONDS then return nil end
    return {kind="HAVE", body=body, haveKey=key}
end

-- Newest fresh HAVE per current member: guid -> {[questId]=true}.
function M.party_holdings(state)
    local obs = state.observations or {}
    local members = {}
    for _,m in ipairs(party_group(obs).members or {}) do members[tostring(m.guid)] = true end
    local msgs = (((obs.encounter or {}).party or {}).messages) or {}
    local lists = {}
    for i = #msgs, 1, -1 do
        local m = msgs[i]
        local f, sender = m.fields or {}, tostring(m.senderGuid or "")
        if members[sender] and not equal(sender, (state.body or {}).selfGuid) and not lists[sender]
           and number(m.ageMs) < NEED_TTL_MS and f[1] == "HAVE" then
            local held = {}
            for j = 2, #f do if number(f[j]) > 0 then held[number(f[j])] = true end end
            lists[sender] = held
        end
    end
    return lists
end

-- The quest this body should share now, if any.
function M.next_share(state)
    local log = quest_log(state.observations or {})
    if not log then return nil end
    local lists, self = M.party_holdings(state), tostring((state.body or {}).selfGuid)
    local shared = (state.memory or {}).sharedQuests or {}
    for _,id in ipairs(M.log_ids(state.observations or {})) do
        local own = log[tostring(id)]
        if own and not own.failed and not own.complete
           and number(state.now) - number(shared[tostring(id)]) >= SHARE_RETRY_SECONDS then
            local lacking, lowest = false, true
            for guid, held in pairs(lists) do
                if not held[id] then lacking = true
                elseif number(guid) < number(self) then lowest = false end
            end
            if lacking and lowest then return id end
        end
    end
end

-- A pending share this body should accept, if any.
function M.share_to_accept(state)
    local obs = state.observations or {}
    local q, log = obs.quests or {}, quest_log(obs)
    local p = q.pendingShare
    if not log or q.sharedQuestsEnabled ~= true or type(p) ~= "table" or p.acceptRequested == true then return nil end
    local id = number((p.quest or {}).questId)
    if id <= 0 or log[tostring(id)] or ((state.memory or {}).acceptedShares or {})[tostring(p.sequence)] then return nil end
    if #M.log_ids(obs) >= 25 then return nil end  -- No room: the share lapses rather than failing at the server.
    for _,m in ipairs(party_group(obs).members or {}) do
        if not m.self and equal(m.guid, p.sharerGuid) then
            return {questId=id, shareSequence=p.sequence, sharerGuid=p.sharerGuid}
        end
    end
end

function M.share_quest(context, frame)
    local state = context.state
    local q = context.observations.quests or {}
    local id = frame.data.questId
    local _, wait = tasks.call(context, frame, "buddy-quests.share_quest", {sessionId=state.body.sessionId,
        requestId="share-" .. tostring(id) .. "-" .. tostring(math.floor(number(state.now))), questId=id,  -- [A-Za-z0-9_-]{1,64}
        questLogRevision=q.questLogRevision}, "sharing_quest")
    if wait then return wait end
    tasks.pop(context, {status="quest_shared"})
    return tasks.await(context, "quest_shared")
end

function M.accept_share(context, frame)
    local state = context.state
    context.memory.acceptedShares = context.memory.acceptedShares or {}
    context.memory.acceptedShares[tostring(frame.data.shareSequence)] = true
    local _, wait = tasks.call(context, frame, "buddy-quests.accept_shared", {sessionId=state.body.sessionId,
        shareSequence=frame.data.shareSequence, sharerGuid=frame.data.sharerGuid, questId=frame.data.questId},
        "accepting_shared_quest")
    if wait then return wait end
    tasks.pop(context, {status="shared_quest_accepted"})
    return tasks.await(context, "shared_quest_accepted")
end

-- Finding new givers (a person walks over to the "!" they saw earlier, then
-- on to the next town). Every quest giver this body observes is remembered
-- with its position. Gate rules follow party-quests.lua's area sweep: a
-- present, alive quest giver (npcFlags bit 2) that is not in combat or
-- unattackable, and at most three trips to one giver. A remembered giver is
-- worth a trip if this body never read its quest list, or read it at a lower
-- level (levels unlock quests). Expedition's auto mode reads it on arrival.
-- With no such giver and nothing left in the log, the next town is the
-- nearest flight-node town on this map not yet visited, from the client's
-- static flight-node reference (read once, node IDs 1..townScanMax).
local function bit(v, p) return math.floor(number(v) / p) % 2 == 1 end
local function own_pose(state)
    local p = (((state.observations or {}).actions or {}).position) or {}
    if p.known == true and p.mapKnown == true then return p end
end
local function yards(a, b) return math.sqrt((number(a.x) - number(b.x))^2 + (number(a.y) - number(b.y))^2) end
local function own_level(state)
    local w = (((state.observations or {}).world or {}).self) or {}
    return w.levelKnown == true and number(w.level) or 0
end

function M.remember_givers(state)
    local memory = state.memory
    memory.givers = memory.givers or {}
    local count = 0
    for _ in pairs(memory.givers) do count = count + 1 end
    for _,near in ipairs((((state.observations or {}).quests or {}).nearby) or {}) do
        local c = near.creature
        if type(c) == "table" and c.present == true and c.positionKnown == true and c.mapKnown == true
           and bit(c.npcFlags, 2) and not bit(c.unitFlags, 2) and not bit(c.unitFlags, 524288) then
            local key = tostring(c.guid)
            if not memory.givers[key] then
                if count >= 96 then return end
                count = count + 1
                memory.givers[key] = {trips=0}
            end
            local g = memory.givers[key]
            g.entry, g.mapId, g.x, g.y, g.z, g.seen = number(c.entry), number(c.mapId), number(c.x), number(c.y), number(c.z), state.now
        end
    end
end

function M.next_giver(state, binding, log)
    local memory, p = state.memory, own_pose(state)
    if not p then return nil end
    local near = number((state.goal.params or {}).nearbyGiverYards)
    local level, best, bestYards, scope = own_level(state)
    for key,g in pairs(memory.givers or {}) do
        local d = expedition.distance(p, g)
        if g.mapId == number(p.mapId) and number(g.trips) < 3 and d > near
           and number(state.now) - number(g.tripAt) >= 900 and (not best or d < bestYards) then
            -- Local browsing measures 3D range. A giver inside the map
            -- radius but on another floor needs its own verified route.
            local vertical = yards(p, g) <= near
            local read, cooling = expedition.browse_status(state, key)
            local worth = not cooling and (not read or (level > 0 and number(read.level) < level))
            if vertical then
                worth = binding and expedition.giver_at(state, key, g) and expedition.browse_due(state, key, log)
            end
            if worth then best, bestYards, scope = key, d, vertical and binding or nil end
        end
    end
    if best then
        local g = memory.givers[best]
        g.trips, g.tripAt = number(g.trips) + 1, state.now
        return {mapId=g.mapId, x=g.x, y=g.y, z=g.z, giverGuid=best,
            giverTrip=scope, entry=scope and g.entry}
    end
end

-- A town's level, as a person judges it: the median level of the attackable
-- creatures seen within 150 yards of it (at least three).
function M.rate_towns(state)
    local towns = (state.memory or {}).towns
    local targets = ((((state.observations or {}).encounter) or {}).targets) or {}
    if not towns or not towns.nodes then return end
    towns.ratings = towns.ratings or {}
    for id,n in pairs(towns.nodes) do
        local levels = {}
        for _,t in pairs(targets) do
            if type(t) == "table" and t.attackable == true and t.levelKnown == true and t.positionKnown == true
               and number(t.npcFlags) == 0 and number(t.mapId) == n.mapId and yards(t, n) <= 150 then
                -- Insertion keeps the list sorted (no table library in the sandbox).
                local v, i = number(t.level), #levels + 1
                while i > 1 and levels[i-1] > v do levels[i] = levels[i-1]; i = i - 1 end
                levels[i] = v
            end
        end
        if #levels >= 3 then towns.ratings[id] = {level=levels[math.floor((#levels + 1) / 2)], at=state.now} end
    end
end

function M.next_town(state)
    local memory, p = state.memory, own_pose(state)
    local towns = memory.towns
    if not p or not towns or not towns.scanned then return nil end
    towns.visited = towns.visited or {}
    for id,n in pairs(towns.nodes or {}) do
        if n.mapId == number(p.mapId) and yards(p, n) <= 80 then towns.visited[id] = true end
    end
    -- Rated within reach first (at most three levels above), then unrated,
    -- nearest first; a town rated too high waits until this body levels up.
    local level = own_level(state)
    local best, bestYards, bestRank
    for id,n in pairs(towns.nodes or {}) do
        local d = yards(p, n)
        local rating = (towns.ratings or {})[id]
        local rank = rating and 0 or 1
        if rating and level > 0 and rating.level > level + 3 then rank = nil end
        if rank and n.mapId == number(p.mapId) and not towns.visited[id] and number(state.now) - number(n.tripAt) >= 1800
           and (not best or rank < bestRank or rank == bestRank and d < bestYards) then
            best, bestYards, bestRank = id, d, rank
        end
    end
    if not best then return nil end
    local n = towns.nodes[best]
    -- An unrated town is approached in shorter hops, so it can be seen and
    -- turned away from before the party walks in.
    local step = bestRank == 0 and 1000 or 400
    if bestYards < step then
        n.tripAt, n.hops = state.now, 0
        return {mapId=n.mapId, x=n.x, y=n.y, z=n.z, townNode=number(best)}
    end
    -- Beyond one native plan bound: hop, as a person goes town to town. A
    -- known town or giver that is reachable and brings it closer, else a
    -- straight-line waypoint; a town that keeps failing cools for 30 minutes.
    n.hops = number(n.hops) + 1
    if n.hops > 12 then n.tripAt, n.hops = state.now, 0; return nil end
    local hop, hopLeft
    local function consider(q)
        if number(q.mapId) == number(p.mapId) and yards(p, q) <= step and yards(p, q) >= 80 then
            local left = yards(q, n)
            if bestYards - left >= 100 and (not hop or left < hopLeft) then hop, hopLeft = q, left end
        end
    end
    for _,q in pairs(towns.nodes or {}) do consider(q) end
    for _,q in pairs(memory.givers or {}) do consider(q) end
    if hop then return {mapId=hop.mapId, x=hop.x, y=hop.y, z=hop.z, townNode=number(best), hop=true} end
    local f = (step - 100) / bestYards
    return {mapId=n.mapId, x=number(p.x) + (n.x - number(p.x)) * f, y=number(p.y) + (n.y - number(p.y)) * f,
            z=number(p.z) + (n.z - number(p.z)) * f, townNode=number(best), hop=true}
end

-- Reads the static flight-node reference one node per tick (pure reads).
function M.scan_towns(context, frame)
    local memory = context.memory
    memory.towns = memory.towns or {nodes={}, next=1}
    local towns = memory.towns
    local limit = number((context.state.goal.params or {}).townScanMax)
    if limit <= 0 then limit = 160 end
    if frame.waiting then
        local reply, wait = tasks.call(context, frame, frame.waiting.method)
        if wait then return wait end
        local n = type(reply) == "table" and reply.nodeFound == true and reply.node or nil
        if type(n) == "table" and n.mapReferenceKnown == true and type(n.name) == "string" and n.name ~= "" then
            towns.nodes[tostring(number(n.nodeId))] = {mapId=number(n.mapId), x=number(n.x), y=number(n.y), z=number(n.z), name=n.name}
        end
        towns.next = number(towns.next) + 1
    end
    if number(towns.next) > limit then
        towns.scanned = true
        tasks.pop(context, {status="towns_known"})
        return tasks.await(context, "towns_known")
    end
    local _, wait = tasks.call(context, frame, "buddy-actions.flightpath_reference", {nodeId=number(towns.next)},
        "reading_town_reference")
    return wait
end

local function defer_objective(context, frame, reason)
    local result = {status="blocked", reason=reason, taskKind="quest_objective", data=frame.data}
    if frame.leadId and not frame.canceled then
        frame.canceled, frame.deferWith = true, result
        local _, wait = tasks.call(context, frame, "session.send_event",
            {kind="command", value={task="cancel_task", id=frame.leadId}}, "ending_lead_before_deferral")
        return wait
    end
    tasks.pop(context, result)
    return tasks.await(context, "quest_child_deferred")
end

-- Only a walk back for a missing member ends on sight. Bind it before
-- canceling the old lead, including the roster that must meet again.
local function regroup_scope(state)
    local obs = state.observations or {}
    local enc, group = obs.encounter or {}, party_group(obs)
    local binding = expedition.turnin_binding(state)
    if not binding or not binding.grouped or #(group.members or {}) < 2
       or not equal(enc.sessionId, state.body.sessionId) or not equal(enc.selfGuid, state.body.selfGuid)
       or type(enc.mapId) ~= "number" then return end
    return tostring(binding.groupGuid) .. "|" .. tostring(enc.mapId) .. "|" .. roster_key(state)
end

-- A lead has its own missing-member recovery. Optional trips and a
-- reported hand-in bind an all-party sighting to this trip instead.
local function road_party(state, p, scope)
    local obs, errors = state.observations, state.observationErrors or {}
    local world, a = obs.world or {}, obs.actions or {}
    local me = world.self or {}
    if not scope or errors.world or errors.party or errors.actions or errors.encounter
       or not p or number(p.revision) <= 0 or not equal(p.mapId or 0, obs.encounter.mapId)
       or not equal(a.sessionId, state.body.sessionId) or not equal(a.selfGuid, state.body.selfGuid)
       or not equal(me.guid, state.body.selfGuid) or not me.present or not me.mapKnown
       or not equal(me.mapId or 0, p.mapId or 0) then return end

    local players, members, self, missing = {}, {}, false, nil
    for _,row in ipairs(world.nearbyPlayers or {}) do
        if row.present then players[tostring(row.guid)] = row end
    end
    for _,m in ipairs(party_group(obs).members) do
        local id = tostring(m.guid)
        if not m.online or number(id) <= 0 or members[id] then return end
        members[id] = true
        if m.self then
            if not equal(id, state.body.selfGuid) then return end
            self = true
        else
            local row = players[id]
            if not row then missing = missing or id
            elseif not row.mapKnown or not row.positionKnown or (row.aliveKnown and not row.alive)
               or not equal(row.mapId or 0, p.mapId or 0) then return end
        end
    end
    if self then return scope, missing, players end
end

local function optional_return(context, frame, stopped)
    local state, memory, data = context.state, context.memory, frame.data
    local stack, now = memory.stack, number(state.now)
    if #stack ~= 2 or stack[1].kind ~= "journal_sync" or #(state.pending or {}) > 0 then return end
    local root, back = stack[1], data.partyReturn
    local memberTrip = data.turnin and data.turnin.member and data.questId and not data.toward
    local optional = not data.questId and (data.giverGuid or root.rendezvousPending)
    if not back and (not state.goal.params.autoQuests or data.giverTrip or frame.turninWithdrawn
       or not (memberTrip or optional)) then return end
    local p = own_pose(state)
    -- A leader can depart before every member is visible. Losing that
    -- role still retires the unissued steps, even without a meeting.
    local leader = regroup_scope(state)
    local owner = leader and tostring(state.body.sessionId) .. "|" .. leader
    frame.roadLeader = frame.roadLeader or owner
    local scope, missing, players = road_party(state, p, leader)
    local anchor = frame.meeting or back
    if M.role(state) == "member" or frame.roadLeader ~= owner
       or (anchor and (anchor.scope ~= scope or not equal(anchor.sessionId, state.body.sessionId)
           or not state.goal.params.autoQuests)) then
        frame.regroupEnd = "regroup_changed"
        root.coolRendezvous = true
        return
    end
    if back then
        if players[back.member] then frame.regroupEnd = frame.regroupEnd or "missing_member_found" end
        -- Never retire a submitted step or lease here. The travel handler
        -- consumes its own reply and releases before returning this result.
        if now < back.started or now - back.started >= 45 or now - back.at > 120 or number(frame.legs) >= 3 then
            frame.regroupEnd = frame.regroupEnd or "regroup_expired"
        end
        return
    end
    if not scope then return end
    local free = stopped and not frame.waiting and not frame.child and not frame.token and frame.stage == "start"
        and number(context.observations.actions.interactionLeaseRemainingMs) == 0
    if not missing then
        frame.lost = nil
        if free and state.partyTogether and expedition.distance(p, data) > 45 then
            frame.meeting = {scope=scope, sessionId=state.body.sessionId, visitId=state.observations.encounter.visitId,
                mapId=p.mapId or 0, x=number(p.x), y=number(p.y), z=number(p.z), at=now}
        end
        return
    end
    if not anchor or now < anchor.at or now - anchor.at > 120 then return end
    if not frame.lost or missing ~= frame.lost.guid then frame.lost = {guid=missing, at=now} end
    if number(frame.legs) < 1 or now - frame.lost.at < 8 or expedition.distance(p, data) <= 45
       or expedition.distance(p, anchor) <= 15 or expedition.distance(p, anchor) > 540 then return end
    local last = memory.roadReturn
    if last and last.scope == scope and equal(last.sessionId, anchor.sessionId) and now >= last.at and now - last.at < 300 then return end

    -- A threshold crossed during a read or acquisition retires that
    -- proposal first. Recheck the loss from a fresh, unreserved start.
    if not free then return "recheck" end
    -- Keep the giver's ordinary booking. The root cools its fallback
    -- once the return settles, even on a longer walk or a handoff.
    memory.roadReturn = {scope=scope, sessionId=anchor.sessionId, at=now}
    root.coolRendezvous = true
    anchor.started, anchor.member = now, missing
    -- Keep the original request for cancellation only. This return cannot
    -- establish a giver visit or consume another member's hand-in.
    if memberTrip then anchor.request = data end
    stack[2] = {kind="travel", stage="start", data={mapId=anchor.mapId, x=anchor.x, y=anchor.y, z=anchor.z,
        regroupScope=scope, partyReturn=anchor}}
    return "return"
end

-- Even an approach in progress can report waiting_for_objective_area.
-- Only the encounter's stationary notice requests a return to the area.
local function idle_outside(lead)
    return lead and lead.phase == "waiting_for_objective_area" and lead.goalStatus == "blocked"
       and lead.reason == "leader_outside_authorized_objective_area"
end

local function reentry_free(state)
    local obs = state.observations
    local policy = obs.policy or {}
    -- During policy replacement the last decision can still belong to
    -- the previous generation, including after a rollback.
    local decision = policy.latestDecision or {}
    return (policy.fault or "") == "" and not ((obs.actions or {}).movementOwner or {}).active
       and (not decision.output or (number(policy.generation)>0 and equal(decision.generation, policy.generation)))
end

-- A map objective may be on another floor. A recent pose is only a
-- candidate for a new, short native route into the same hunt.
local function hunt_party_here(state, frame, p)
    local data, obs = frame.data, state.observations
    local pin = (state.memory.poi or {})[tostring(data.questId)] or {}
    if not frame.leadItem or frame.leadItem ~= area_item(state, data)
       or not equal(pin.sessionId, state.body.sessionId) or not pin.objective
       or pin.objective.objectiveIndex ~= data.objectiveIndex or pin.objective.radiusYards ~= data.radiusYards
       or not same_destination(pin.objective, data) or not reentry_free(state)
       or not p or not p.known or not p.mapKnown or (obs.actions or {}).motionUnconfirmed then return end
    local scope, missing = road_party(state, p, regroup_scope(state))
    local group = party_group(obs.encounter or {})
    return scope and not missing and scope == frame.leadScope and group.known and group.inGroup
        and equal(group.groupGuid, party_group(obs).groupGuid) and roster_key(state, group) == roster_key(state)
end

local function recent_hunt_step(state, frame, p, step)
    local age = step and number(state.now) - step.at
    return step and step.lead == frame.leadId and age >= 0 and age <= 20
        and hunt_party_here(state, frame, p) and number(p.revision) > step.revision
        and inside(step, frame.data, 5) and within_radius(p, step, 24)
end

-- When a seller is full and the
-- short-lived vendor list has expired, prefer a real, ready hand-in
-- near a giver where we attempted sales. Only travel to the
-- journal marker. The ordinary inventory discovery must find a shop.
local function supply_turnin(state, log, booked, hunt, cooling)
    local memory, now, p = state.memory, number(state.now), own_pose(state)
    if not log or state.goal.params.vendorTrips ~= true or memory.vendorSale or memory.vendorTrip or not p
       or (not booked and now - number(memory.supplyTurninAt) < VENDOR_TRIP_RETRY_SECONDS) then return end
    local scope = regroup_scope(state)
    if not scope or not equal(state.observations.encounter.mapId, p.mapId or 0) then return end
    for _,v in pairs(memory.vendors or {}) do
        if equal(v.mapId, p.mapId or 0) then return end
    end
    local requests = bag_requests(state)
    local bags = memory.bagState or {}
    local own = bags.pressure and bags.free == 0 and number(bags.sales) > 0
        and now >= number(bags.at) and now-number(bags.at) <= 60
    for _,id in ipairs(M.log_ids(state.observations)) do
        local key = tostring(id)
        local quest, pin = log[key], (memory.poi or {})[key] or {}
        local goal = pin.turnin
        local ready = selected(state,id) and quest and quest.complete and not quest.failed and equal(pin.sessionId, state.body.sessionId)
            and ((booked and equal(booked.questId, id))
                 or (not booked and now - number((memory.turninTrips or {})[key]) >= 300))
        local known = ready and goal and pin.state == "located" and goal.objectiveIndex == -1
            and equal(goal.mapId, p.mapId or 0) and expedition.distance(p, goal) > 3
        -- A full leader can finish the quest still being hunted for peers
        -- without knowing a shop. A distant hint is only a bearing for
        -- approach_turnin, never a floor, a vendor, or a final destination.
        if ready and own and ((not booked and hunt and hunt.source == "party_need" and equal(hunt.questId, id))
                               or (booked and booked.ownSupply)) then
            local hint = pin.turninHint
            local t = {questId=id, turnin=expedition.turnin_binding(state), supplyScope=scope, ownSupply=true}
            if known then
                t.mapId,t.x,t.y,t.z = goal.mapId,goal.x,goal.y,goal.z
                return t
            elseif not goal and hint and (pin.state == "located" or pin.state == "distant")
               and type(hint.x) == "number" and type(hint.y) == "number"
               and (number(pin.retryAfter) <= now or cooling and number(pin.retryAfter)-now <= 15) and equal(hint.mapId,p.mapId or 0)
               and yards_xy(p,hint) > TURNIN_DIRECT then
                t.bearing = {mapId=hint.mapId,x=hint.x,y=hint.y}
                return t
            end
        end
        if known then
            for guid,visit in pairs(memory.vendorVisits or {}) do
                local giver = (memory.givers or {})[guid]
                if giver and (not booked or booked.supplyVendor == guid) and expedition.inventory_guid(guid)
                   and visit.status == "sold" and number(visit.sold) > 0
                   and not expedition.vendor_cooling(visit, now) and equal(giver.mapId, goal.mapId)
                   and expedition.distance(giver, goal) <= 35 then
                    local urgent = own
                    for _,r in ipairs(requests) do
                        if r.fields[2] == "0" and not unavailable_here(r.fields,guid)
                           and expedition.turnin_binding(state, r.sender) then urgent = true end
                    end
                    if urgent then
                        return {questId=id, turnin=expedition.turnin_binding(state), supplyScope=scope, supplyVendor=guid,
                            mapId=goal.mapId,x=goal.x,y=goal.y,z=goal.z}
                    end
                end
            end
        end
    end
end

local function returning(state,log)
    local id = state.priorityQuestId
    if not id or not log then return false end
    local own = log[tostring(id)]
    if own and own.complete and not own.failed then return true end
    if M.role(state) == "leader" then
        local _, reports = M.party_needs(state)
        for _,report in ipairs(reports) do
            if expedition.turnin_binding(state,report.member) then return true end
        end
    end
    return false
end

function M.quest_objective(context, frame)
    local state, data = context.state, frame.data
    local log = quest_log(context.observations)
    if not log then return tasks.await(context, "own_quest_log_unknown") end
    local own = log[tostring(data.questId)]
    if not selected(state,data.questId) or returning(state,log) then
        frame.yieldTrip, frame.priorityReturn = true,true
    end
    local done = not objective_open(state, data, own)
    -- A party that must sell first (full bags cannot loot the objective's
    -- items) ends the lead without cooling the quest; the trip comes next.
    if not done and not frame.canceled and M.role(state) == "leader" and (state.goal.params or {}).autoQuests == true then
        local trip = M.party_vendor_trip(state)
        if trip or supply_turnin(state, log, nil, data) then
            frame.yieldTrip = true
        elseif data.source == "party_need" and own and own.complete and not own.failed
           and not frame.waiting and not frame.child and not frame.deferWith and not frame.regroupTo
           and state.goal.params.vendorTrips == true and not state.memory.vendorSale and not state.memory.vendorTrip then
            -- A long lead can outlive the last scan. Old pressure only
            -- authorizes another read, never cancellation or a sale.
            local bags = state.memory.bagState or {}
            local now = number(state.now)
            if bags.pressure and bags.free == 0 and number(bags.sales) > 0
               and now - number(bags.at) > 60 and now - number(state.memory.vendorsScannedAt) >= 60 then
                state.memory.vendorsScannedAt = now
                tasks.push(context, "vendor_scan", {sell=false})
                return
            end
        end
    end
    if frame.yieldTrip then done = true end
    local child = frame.child; frame.child = nil
    if frame.waiting then
        local reply, wait = tasks.call(context, frame, frame.waiting.method)
        if wait then return wait end
        if reply.readError then frame.leadId = nil end
    end
    if frame.regroupScope then
        if frame.regroupScope ~= regroup_scope(state) or (child and child.status == "regroup_changed") then
            tasks.pop(context, {status="yielded"})
            return tasks.await(context, "regroup_changed")
        end
        if not frame.regroupTo then frame.regroupScope = nil end
    end
    -- A deferral ends this runner's lead first, so neither the lead nor its
    -- reservations outlive the objective (live 15 Dec: lead 618 lingered).
    if frame.deferWith and not frame.waiting then
        tasks.pop(context, frame.deferWith)
        return tasks.await(context, "quest_child_deferred")
    end
    if child and child.status == "objective_changed" and not done then
        return defer_objective(context, frame, "objective_changed")
    end
    if child and child.status == "blocked" then
        return defer_objective(context, frame, child.reason)
    end
    if done then
        if frame.leadId and not frame.canceled then
            frame.canceled = true
            local _, wait = tasks.call(context, frame, "session.send_event",
                {kind="command", value={task="cancel_task", id=frame.leadId}}, "ending_lead_objective")
            return wait
        end
        if frame.priorityReturn then
            tasks.pop(context,{status="yielded",reason="priority_quest",data=data})
            return tasks.await(context,"returning_for_priority_quest")
        end
        if frame.yieldTrip then
            tasks.pop(context, {status="yielded", reason="party_vendor_trip", data=data})
            return tasks.await(context, "objective_yielded_for_vendor_trip")
        end
        tasks.pop(context, {status="complete", data=data})
        return tasks.await(context, (own or data.source == "party_need") and "objective_complete" or "objective_quest_left_log")
    end
    -- A lead this runner canceled because the work looked done (a party need
    -- that lapsed) is over; if the work is back, start a new lead rather than
    -- wait for a report on the canceled one.
    if frame.leadId and frame.canceled and not frame.regroupTo then frame.leadId, frame.canceled = nil, nil end
    local p = ((context.observations.actions or {}).position) or {}
    if frame.regroupTo then  -- Its lead is already canceled: walk back to where everyone was seen.
        local back = frame.regroupTo
        frame.regroupTo, frame.leadId, frame.canceled = nil, nil, nil
        frame.regroupedFrom = back.at or "rendezvous"
        if frame.regroupScope and state.partyTogether then return tasks.await(context, "party_reunited") end
        tasks.push(context, "travel", {mapId=back.mapId, x=back.x, y=back.y, z=back.z, questId=data.questId,
            regroupScope=frame.regroupScope})
        return
    end
    local phase, lead = nil, nil
    if frame.leadId and not frame.canceled then phase, lead = lead_phase(context.observations, frame.leadId) end
    -- A completed route survey has already retired this exact lead. Do not
    -- walk back into the same area or send a cancellation to a finished task.
    if phase == "remaining_targets_route_unavailable" then
        frame.leadId = nil
        return defer_objective(context, frame, phase)
    end
    -- Give the encounter policy time to find a replacement from new sightings.
    -- These phases describe the same lack of candidates. A fight, approach,
    -- receipt wait or different lead must never inherit an old target timer.
    if phase == "waiting_for_fresh_objective_target" or phase == "waiting_for_objective_candidates"
       or phase == "waiting_for_authorized_guardians" then
        local gap = frame.targetGap
        if not gap or gap.lead ~= frame.leadId or number(state.now) < gap.since then
            frame.targetGap = {lead=frame.leadId, since=number(state.now)}
        elseif number(state.now) - gap.since >= 20 then
            return defer_objective(context, frame, "objective_targets_unavailable")
        end
    else
        frame.targetGap = nil
    end
    -- Pursuit can cross the edge. Keep it with the lead until that lead
    -- explicitly reports that it has stopped outside its area.
    local live = frame.leadId and not frame.canceled and not (phase and M.ENDED[phase])
    local idleOutside = live and idle_outside(lead) and reentry_free(state) and not inside(p, data, 0)
    if live and lead and frame.leadItem and not frame.steppedBack and inside(p, data, 5)
       and number(p.ageMs) <= 5000 and hunt_party_here(state, frame, p) then
        frame.huntStep = {lead=frame.leadId, at=number(state.now), revision=number(p.revision),
            known=true, mapKnown=true, mapId=data.mapId, x=number(p.x), y=number(p.y), z=number(p.z)}
    end
    if (not live or idleOutside) and not inside(p, data, 5) then
        if not live then frame.leadId, frame.canceled = nil, nil end
        local binding = expedition.turnin_binding(state)
        local scope = regroup_scope(state)
        if not binding or (binding.grouped and not scope)
           or (idleOutside and (not scope or frame.leadScope ~= scope)) then
            return defer_objective(context, frame, "objective_changed")
        end
        -- The last idle report may predate a new chase or fight. Let the
        -- lead settle before spending its one return or judging it lost.
        if idleOutside and not expedition.idle_for_route(context, data.mapId) then
            return tasks.await(context, "leading_objective:" .. phase)
        end
        local step
        if idleOutside and frame.leadItem then
            if frame.steppedBack or not recent_hunt_step(state, frame, p, frame.huntStep) then
                return defer_objective(context, frame, "hunt_return_unavailable")
            end
            frame.steppedBack, step = true, frame.huntStep
        end
        tasks.push(context, "travel", {mapId=data.mapId, x=data.x, y=data.y, z=data.z, questId=data.questId,
            mission=scope and {scope=scope, visitId=binding.visitId, sessionId=state.body.sessionId,
                item=area_item(state,data), reentry=idleOutside and frame.leadId or nil, huntStep=step} or nil})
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
    local reissue = number(data.reissueSeconds) > 0 and data.reissueSeconds or 20
    local due = frame.missingSince and frame.missingSince + number(data.regroupSeconds or 45)
    if due and back and number(state.now) >= due
       and inside(p, {mapId=back.mapId, x=back.x, y=back.y, z=back.z, radiusYards=1000}, 0) then
        local scope = regroup_scope(state)
        if not scope then
            -- Give the roster one lead reissue interval to recover. Never
            -- start a trip unbound or abandon the lead on deferral.
            if number(state.now) < due + reissue then return tasks.await(context, "regroup_scope_unknown") end
            return defer_objective(context, frame, "regroup_scope_unknown")
        end
        -- One trip per sighting: a dead, released or stuck member is not
        -- found by walking back again to the same place.
        if (back.at or "rendezvous") == frame.regroupedFrom
           or inside(p, {mapId=back.mapId, x=back.x, y=back.y, z=back.z, radiusYards=15}, 0) then
            -- Nobody here: walk to where a missing member was last seen,
            -- the most recent sighting first, once per sighting.
            local present, best = {}, nil
            for _, row in ipairs((context.observations.world or {}).nearbyPlayers or {}) do
                if row.present then present[tostring(row.guid)] = true end
            end
            frame.sightingsTried = frame.sightingsTried or {}
            for _, m in ipairs(group.members or {}) do
                local key = tostring(m.guid)
                local last = (context.memory.memberSeen or {})[key]
                if not m.self and m.online and not present[key] and last and number(last.mapId) == number(p.mapId)
                   and not frame.sightingsTried[key .. ":" .. tostring(last.at)] and (not best or last.at > best.at) then
                    best = {key=key, mapId=last.mapId, x=last.x, y=last.y, z=last.z, at=last.at}
                end
            end
            if not best then return tasks.await(context, "regroup_point_reached_members_missing") end
            frame.sightingsTried[best.key .. ":" .. tostring(best.at)] = true
            frame.canceled, frame.missingSince = true, nil
            frame.regroupScope = scope
            frame.regroupTo = {mapId=best.mapId, x=best.x, y=best.y, z=best.z, at="member:" .. best.key .. ":" .. tostring(best.at)}
            local _, wait = tasks.call(context, frame, "session.send_event",
                {kind="command", value={task="cancel_task", id=frame.leadId}}, "walking_to_missing_member")
            return wait
        end
        frame.canceled, frame.missingSince = true, nil
        frame.regroupScope, frame.regroupTo = scope, back
        local _, wait = tasks.call(context, frame, "session.send_event",
            {kind="command", value={task="cancel_task", id=frame.leadId}}, "regrouping_unseen_members")
        return wait
    end
    if frame.leadId and not (phase and M.ENDED[phase] and number(state.now) - number(frame.sentAt) >= reissue) then
        return tasks.await(context, "leading_objective:" .. tostring(phase or "awaiting_policy_report"))
    end
    local entries = data.entries or journal_entries(context.observations, data.questId)
    if #entries == 0 then
        -- An ITEM objective (or any row without CREATURE targets) learns the
        -- creature entries from observed drops, or from the area's hostiles.
        entries = objective_entries_from_world(context, data)
    end
    if #entries == 0 then
        local reason = "objective_sources_unobserved"
        if ((context.memory or {}).gatheredQuests or {})[tostring(data.questId)] then
            reason = "objective_gather_unsupported"
        end
        return defer_objective(context, frame, reason)
    end
    context.memory.serial = context.memory.serial + 1
    -- The serial restarts with a fresh runner, and the attached policy keeps
    -- retired lead ids: the wall-clock second keeps a new lead's id new.
    frame.leadId = "quest:" .. tostring(data.questId) .. ":" .. tostring(context.memory.serial) .. ":"
        .. tostring(math.floor(number(state.now)))
    frame.sentAt, frame.canceled, frame.leadScope = number(state.now), nil, regroup_scope(state)
    frame.leadItem, frame.huntStep, frame.steppedBack = area_item(state,data), nil, nil
    local _, wait = tasks.call(context, frame, "session.send_event", {kind="command", value={
        task="lead_objective", id=frame.leadId, sessionId=state.body.sessionId, selfGuid=state.body.selfGuid,
        visitId=enc.visitId, mapId=enc.mapId, groupGuid=group.groupGuid,
        anchor={x=data.x, y=data.y, z=data.z}, radiusYards=data.radiusYards, entries=entries,
        minHealthPercent=data.minHealthPercent or 60, minManaPercent=data.minManaPercent or 40}}, "starting_lead_objective")
    return wait
end

-- The exact request can be served from a walkable ring point. For any
-- other request measure from the observed stop, never the requested point.
local function visited_stop(visit, report)
    if same_destination(visit.point, report) then return true end
    local p = visit.pose
    return p and p.known and p.mapKnown and number(p.revision) > 0 and equal(p.mapId or 0, report.mapId)
        and (number(p.x)-report.x)^2 + (number(p.y)-report.y)^2 + (number(p.z)-report.z)^2 <= 9
end

local function same_party_visit(binding, earlier)
    return binding and binding.grouped and equal(binding.groupGuid, earlier.groupGuid) and equal(binding.visitId, earlier.visitId)
end

-- The member still has to walk from the marker to the giver, read the
-- offer and collect the reward. Only delay a new departure while we see
-- that member here, with the same outstanding request. Measure once from
-- our arrival, never from the latest resend or a child's completion.
local function waiting_for_member_turnin(state)
    local visit = (state.memory or {}).turninVisit
    local trip = visit and visit.point
    local binding = trip and trip.turnin
    -- Starting a new trip at an unchanged position (e.g. after a party
    -- change) must not restart a wait based on a cached report.
    if not binding or not binding.member or not visit.afterTravel or not visit.pose
       or number(visit.pose.revision) <= 0 then return false end
    local age = number(state.now) - number(visit.at)
    if age < 0 or age >= 75 or not same_party_visit(expedition.turnin_binding(state, binding.member), binding) then return false end
    local p = own_pose(state)
    if not p or number(p.revision) <= 0 or not equal(p.mapId or 0, trip.mapId or 0) then return false end
    local function nearby(row, limit)
        return (number(row.x)-number(p.x))^2 + (number(row.y)-number(p.y))^2
            + (number(row.z)-number(p.z))^2 <= limit*limit
    end
    if not nearby(visit.giverPose or visit.pose, 3) then return false end
    local world = (state.observations or {}).world or {}
    for _,player in ipairs(world.nearbyPlayers or {}) do
        if equal(player.guid, binding.member) and player.present and player.positionKnown
           and (not player.mapKnown or equal(player.mapId or 0, trip.mapId or 0)) and nearby(player, 45) then
            local _, reports = M.party_needs(state)
            for _,report in ipairs(reports) do
                if equal(report.member, binding.member) and equal(report.questId, trip.questId)
                   and same_destination(trip, report) then return true, player end
            end
            break
        end
    end
    return false
end

-- One post-arrival inquiry can precede another distant hunt. A marker
-- alone never proves that the nearby giver actually has the hand-in.
local function own_arrival_inquiry(state, log, row)
    local visit = state.memory.turninVisit
    local trip = visit and visit.point
    local binding = trip and trip.turnin
    local own = binding and log[tostring(trip.questId)]
    if not own or not own.complete or own.failed or binding.member or visit.inquiry
       or not visit.afterTravel or not visit.pose or not visit.pose.known or not visit.pose.mapKnown
       or not equal(visit.pose.mapId or 0, trip.mapId or 0) or number(visit.pose.revision) <= 0 then return end
    local age = number(state.now) - number(visit.at)
    local p = own_pose(state)
    if age < 0 or age >= 75 or number(state.memory.discoveredAt) < number(visit.at)
       or not same_party_visit(expedition.turnin_binding(state), binding)
       or not p or number(p.revision) < number(visit.pose.revision) or not equal(p.mapId or 0, trip.mapId or 0)
       or not within_radius(p, visit.pose, equal(p.revision, visit.pose.revision) and 0 or 3)
       or inside(p, row, 0) then return end
    local _, browse = expedition.local_inquiry(state, log, visit)
    if browse then visit.inquiry = true end
    return browse
end

local function remember_party_trip(memory, report, binding, at)
    local key = tostring(report.member) .. ":" .. tostring(report.questId)
    memory.partyTurninTrips = memory.partyTurninTrips or {}
    memory.partyTurninTrips[key] = {at=at, point=report, visitId=binding.visitId, groupGuid=binding.groupGuid}
end

-- A distant hunt can leave only the giver in a located map record.
-- When ordinary work runs out, read the client's cache for one open item.
local function survey_target(state, id)
    local key = tostring(id)
    local row = (state.memory.poi or {})[key]
    if not row or row.state~="located" or not row.turnin or row.objective
       or not equal(row.sessionId,state.body.sessionId) or (state.memory.gatheredQuests or {})[key] then return end
    for _,configured in ipairs(state.goal.params.objectives or {}) do
        if equal(configured.questId,id) then return end
    end
    local pose = self_position(state.observations)
    local scope, missing = road_party(state, pose, regroup_scope(state))
    local binding = expedition.turnin_binding(state)
    local log = quest_log(state.observations)
    local target = member_target(state, id)
    if not scope or missing or not binding or state.goal.params.autoQuests~=true
       or not equal(row.turnin.mapId, pose.mapId or 0)
       or not target or target.kind ~= "ITEM" or not log or not log[key] or log[key].complete or log[key].failed
       or (target.currentKnown and number(target.currentCount)>=number(target.requiredCount))
       or objective_cooling(state,(state.memory.deferredQuests or {})["quest_objective:" .. key]) then return end
    local index = target.index or 0
    if type(index)~="number" or index<0 or index>5 or index%1~=0 then return end
    return {questId=id, item=target.targetId, objectiveIndex=index+4, source="quest_map",
        sessionId=state.body.sessionId, scope=scope, visitId=binding.visitId, mapId=pose.mapId or 0}, row, pose
end

-- A paid leader no longer has the quest in its log. Only the client's
-- retained quest_poi answer can supply a bearing. A sender supplies no
-- geometry or target entries. A real NEED or TURNIN preempts the survey.
local function party_survey(state,id,member)
    local key=tostring(id)
    local receipt=(state.memory.completed or {})[key]
    local log=quest_log(state.observations)
    if not id or id~=state.priorityQuestId or not log or log[key] or not receipt or not equal(receipt.questId,id)
       or receipt.status~="REWARD_CONFIRMED" or not receipt.logRemovalConfirmed or not receipt.serverRewardObserved
       or not equal(state.observations.quests.sessionId,state.body.sessionId) then return end
    local p=self_position(state.observations)
    local scope,missing=road_party(state,p,regroup_scope(state))
    if not scope or missing then return end
    local live=(state.observations.encounter.party or {}).group
    if live and (not equal(live.leaderGuid,state.body.selfGuid) or M.roster(live)~=M.roster(party_group(state.observations))) then return end
    local needs,turnins,searches=M.party_needs(state)
    if #needs>0 or #turnins>0 then return end
    for _,search in ipairs(searches) do
        local binding=expedition.turnin_binding(state,search.member)
        if binding and (not member or member==search.member) then
            state.memory.partySurvey=state.memory.partySurvey or {}
            return {questId=id,member=search.member,source="party_cache",scope=scope,item=search.item,
                objectiveIndex=search.objectiveIndex,sessionId=state.body.sessionId,visitId=binding.visitId,
                mapId=p.mapId or 0},state.memory.partySurvey,p
        end
    end
end

local function survey_current(state, data)
    local now,row,pose
    if data.source=="party_cache" then now,row,pose=party_survey(state,data.questId,data.member)
    elseif data.source=="member_cache" then now,row,pose=seek_item(state,data.questId)
    else now,row,pose=survey_target(state,data.questId) end
    if now and row.surveyAt==data.started and state.now>=data.started and state.now-data.started<300
       and now.scope == data.scope and equal(now.sessionId,data.sessionId)
       and equal(now.visitId,data.visitId) and equal(now.mapId,data.mapId)
       and now.objectiveIndex == data.objectiveIndex and now.item == data.item then return row, pose end
end

-- Bearings are useful before a walkable floor is within the local mesh.
-- A bearing is never offered to a member or used as a combat objective.
function M.survey(context, frame)
    local state, data = context.state, frame.data
    local row, p = survey_current(state, data)
    local function finish(reason)
        tasks.pop(context,{status="survey",reason=reason})
        return tasks.await(context,reason)
    end
    if frame.child then
        local child=frame.child
        if not row then return finish("survey_changed") end
        if child.status=="survey_step" and child.pose and number(child.pose.revision)>number(frame.revision)
           and number(p.revision)>=number(child.pose.revision)
           and yards_xy(child.pose,frame.goal)<=frame.distance-3 and yards_xy(p,frame.goal)<=frame.distance-3 then
            frame.probe=nil
        -- A verified read-only refusal permits a shorter projection from the same pose.
        elseif child.status~="blocked" or not equal(p.revision,frame.revision) or frame.probe>=#PROBE_YARDS
           or (child.reason~="travel_leg_not_closer" and child.reason~="travel_route_plan_unavailable") then
            return finish("survey_stopped")
        end
        frame.child,frame.stage=nil,"start"
    end
    if not frame.waiting and not row then return finish("survey_changed") end
    if frame.stage=="start" then
        local res, out = tasks.call(context,frame,POI_READ,{questIds={data.questId}},"checking_cached_objective")
        if out then return out end
        local q = (res.quests or {})[1]
        if not row or not equal(res.sessionId,data.sessionId) or not q or #res.quests~=1 or q.blocksTruncated
           or #(q.blocks or {})>32 or (q.blockCount and q.blockCount~=#(q.blocks or {}))
           or not q.known or not equal(q.questId,data.questId) then return finish("survey_no_area") end
        local points, distance, radius
        for _,b in ipairs(q.blocks or {}) do
            if not b.pointsTruncated and #(b.points or {})>0 and #b.points<=64
               and (not b.pointCount or b.pointCount==#b.points) and equal(b.mapId or 0,data.mapId)
               and equal(b.objectiveIndex,data.objectiveIndex) then
                local options,r = candidates(b,number(p.z))
                local d = yards_xy(p,options[1])
                if not distance or d < distance then points,distance,radius=options,d,r end
            end
        end
        if not points then return finish("survey_no_area") end
        if frame.goal and yards_xy(frame.goal,points[1])>0.05 then return finish("survey_changed") end
        frame.goal,frame.radius,frame.distance=points[1],radius,distance
        frame.localArea=distance<=GROUND_RANGE
        frame.points={}
        if frame.localArea then
            for _,point in ipairs(points) do
                if yards_xy(p,point)<=GROUND_RANGE then frame.points[#frame.points+1]=point end
            end
        else
            if data.source=="member_cache" then return finish("survey_distant") end
            if number(frame.legs)>=6 then return finish("survey_leg_limit") end
            local x,y=number(p.x),number(p.y)
            for i=number(frame.probe)+1,#PROBE_YARDS do
                local scale=PROBE_YARDS[i]/distance
                frame.points[#frame.points+1]={x=x+(frame.goal.x-x)*scale,y=y+(frame.goal.y-y)*scale,z=number(p.z)}
            end
        end
        frame.revision,frame.from,frame.stage=p.revision,p,"ground"
    end
    local res,out=tasks.call(context,frame,GROUND,{sessionId=data.sessionId,selfGuid=state.body.selfGuid,
        mapId=data.mapId,points=frame.points},"checking_objective_ground")
    if out then return out end
    if not row or not equal(p.revision,frame.revision) or yards_xy(p,frame.from)>0
       or number(p.z)~=number(frame.from.z) or not equal(res.sessionId,data.sessionId)
       or not equal(res.selfGuid,state.body.selfGuid) or not equal(res.visitId,data.visitId)
       or not equal(res.mapId or 0,data.mapId) or #(res.columns or {})~=#frame.points then return finish("survey_changed") end
    for i,c in ipairs(res.columns or {}) do
        local point = frame.points[i]
        if point and c.point and yards_xy(c.point,point)<=0.05 and math.abs(number(c.point.z)-point.z)<=0.05
           and (c.error or "")=="" and #(c.heights or {})>0 then
            local z=c.heights[1]
            for _,h in ipairs(c.heights) do
                if type(h)~="number" or h~=h or math.abs(h)>40000 then return finish("survey_no_floor") end
                if math.abs(h-number(p.z))<math.abs(z-number(p.z)) then z=h end
            end
            if frame.localArea then
                if data.source=="party_cache" then return finish("awaiting_member_area") end
                row.objective={mapId=data.mapId,x=point.x,y=point.y,z=z,radiusYards=frame.radius,objectiveIndex=data.objectiveIndex}
                row.objectiveUnresolved=nil
                return finish("survey_resolved")
            end
            data.x,data.y,data.z=point.x,point.y,z
            frame.probe=number(frame.probe)+i
            frame.legs=number(frame.legs)+1
            tasks.push(context,"travel",{questId=data.questId,mapId=data.mapId,x=data.x,y=data.y,z=z,
                mission={scope=data.scope,sessionId=data.sessionId,visitId=data.visitId,bearing=frame.goal}})
            return
        end
    end
    return finish("survey_no_floor")
end

-- A grouped hunt travels for its original objective only.
local function mission_current(state, parent, trip)
    local survey = parent and parent.kind=="survey_objective"
    local data = parent and (parent.kind == "quest_objective" or survey) and parent.data
    local obs, mission = state.observations, trip.mission
    if survey and (not survey_current(state,data) or not mission.bearing
       or yards_xy(mission.bearing,parent.goal)>0 or not equal(mission.visitId,data.visitId)) then return false end
    local w = (obs.world or {}).self or {}
    if not data or not equal(data.questId, trip.questId) or not same_destination(data, trip)
       or mission.scope ~= regroup_scope(state) or not equal(mission.sessionId, state.body.sessionId)
       or not equal((obs.encounter or {}).mapId, trip.mapId or 0)
       or (w.mapKnown and not equal(w.mapId or 0, trip.mapId or 0)) then return false end
    local log = quest_log(obs)
    return selected(state,data.questId) and not returning(state,log)
        and equal((obs.quests or {}).sessionId, state.body.sessionId) and log
        and ((survey and data.source=="party_cache") or objective_open(state, data, log[tostring(data.questId)], trip))
end

-- The center can be underground. After a settled walk into the hunt area,
-- return to normal target selection if a candidate is already in sight.
local function enter_hunt(context, frame, p)
    local stack = context.memory.stack
    local parent = stack[#stack-1]
    local area = parent and parent.kind=="quest_objective" and parent.data
    if not area or not frame.data.mission or not frame.data.mission.item or parent.leadId
       or #(context.state.pending or {})>0
       or not inside(frame.missionStop,area,5) or not inside(p,area,5)
       or (frame.releasePose and not inside(frame.releasePose,area,5))
       or not mission_current(context.state,parent,frame.data) then return end
    local group = party_group(context.observations.encounter)
    if not group.known or not group.inGroup or not equal(group.groupGuid,party_group(context.observations).groupGuid)
       or roster_key(context.state,group)~=roster_key(context.state) then return end
    if area_item(context.state,area)~=frame.data.mission.item
       or #objective_entries_from_world(context.state,area,true)==0 then return end
    tasks.pop(context,{status="in_area"})
    return true
end

local function update_turnin_trip(state)
    local memory = state.memory
    local stack = memory.stack or {}
    local frame = #stack == 2 and stack[2]
    local approach = stack[2]
    if #stack == 3 and approach.kind == "approach_turnin" and approach.data.ownSupply and stack[3].kind == "travel" then
        local data = approach.data
        local fresh = supply_turnin(state,quest_log(state.observations),data)
        if not fresh or fresh.supplyScope ~= data.supplyScope or not fresh.bearing
           or fresh.bearing.mapId ~= data.bearing.mapId or yards_xy(fresh.bearing,data.bearing) > 0 then
            stack[3].turninWithdrawn = true
        end
    end
    local trip = frame and frame.kind == "travel" and frame.data
    local request = trip and (trip.partyReturn or {}).request
    trip = request or trip
    local binding = trip and not trip.toward and trip.turnin
    local visit = memory.turninVisit
    if not binding and not visit then return end
    if binding and trip.supplyScope then
        -- Recheck the reason for interrupting a hunt through acquisition.
        -- Once underway this is an ordinary owned hand-in, even if a
        -- seller subsequently clears space or a bag report ages out.
        local departing = number(frame.legs) == 0 and (frame.stage == "start" or frame.stage == "acquire" or frame.stage == "edge")
        local pin = (memory.poi or {})[tostring(trip.questId)] or {}
        if trip.supplyScope ~= regroup_scope(state) or not equal(pin.sessionId,state.body.sessionId)
           or pin.state ~= "located" or not pin.turnin or pin.turnin.objectiveIndex ~= -1
           or not same_destination(pin.turnin, trip)
           or (departing and not supply_turnin(state,quest_log(state.observations),trip)) then
            frame.turninWithdrawn = true
        end
    end
    if visit then
        local previous = visit.point.turnin
        local current = expedition.turnin_binding(state)
        if not same_party_visit(current, previous) or number(state.now)-visit.at >= 300 then
            memory.turninVisit, visit = nil, nil
        end
    end
    if visit or (binding and binding.member) then
        local _, reports = M.party_needs(state)
        local wanted = false
        for _,report in ipairs(reports) do
            if visit and visited_stop(visit, report) and expedition.turnin_binding(state, report.member) then
                remember_party_trip(memory, report, visit.point.turnin, visit.at)
            end
            if binding and equal(binding.member, report.member) and equal(trip.questId, report.questId)
               and same_destination(trip, report) then wanted = true end
        end
        -- DONE or a replacement report cancels only the unissued steps.
        -- The travel handler still settles any reserved call and its lease.
        if binding and binding.member and not wanted then
            if request then frame.regroupEnd = frame.regroupEnd or "turnin_changed"
            else frame.turninWithdrawn = true end
        end
    end
    if not binding or frame.stage ~= "start" or frame.waiting or frame.child or frame.token then return end
    local log = quest_log(state.observations)
    if not log then return end
    local row = M.next_objective(state)
    if M.role(state) == "leader" then row = party_first(state, row, M.next_party_need(state)) end
    if expedition.has_auto_work(state, log) or (row and not returning(state,log) and not trip.supplyScope and inside(own_pose(state), row, 0)) then
        -- Between legs there is no movement reservation to abandon.
        stack[2] = nil
    end
end

-- A member who has never seen its leader has no last-seen follow target.
-- Use one recent party observation for one planned leg, never as arrival.
function M.roster(group)
    if not group.known or not group.inGroup or number(group.groupGuid)<=0
       or #(group.members or {})<2 or #group.members>5 then return end
    local ids,seen={},{}
    for _,m in ipairs(group.members) do
        local id=tostring(m.guid)
        if not m.online or number(id)<=0 or seen[id] then return end
        seen[id]=true
        local i=#ids+1
        while i>1 and ids[i-1]>id do ids[i]=ids[i-1];i=i-1 end
        ids[i]=id
    end
    local key=tostring(group.groupGuid)
    for _,id in ipairs(ids) do key=key..","..id end
    return key,seen
end

function M.meeting(state,active)
    local obs,body,now=state.observations,state.body,number(state.now)
    local a,e,w=obs.actions or {},obs.encounter or {},obs.world or {}
    local p,me,group=own_pose(state),w.self or {},party_group(obs)
    local party=e.party or {}
    local live=party.group or {}
    local key,seen=M.roster(group)
    local leader=tostring(group.leaderGuid)
    local errors=state.observationErrors or {}
    if not key or not seen[tostring(body.selfGuid)] or not seen[leader] or M.roster(live)~=key
       or not equal(live.leaderGuid,leader) or errors.actions or errors.party or errors.encounter or errors.world
       or not equal(obs.party.sessionId,body.sessionId) or not equal(e.sessionId,body.sessionId)
       or not equal(e.selfGuid,body.selfGuid) or number(e.visitId)<=0 or type(e.mapId)~="number"
       or not equal(a.sessionId,body.sessionId) or not equal(a.selfGuid,body.selfGuid)
       or not equal(me.guid,body.selfGuid) or not me.present or not me.aliveKnown or not me.alive
       or not me.mapKnown or not equal(me.mapId or 0,e.mapId) or not p or number(p.revision)<=0
       or not equal(p.mapId or 0,e.mapId) or a.motionUnconfirmed or a.moving or a.traveling
       or (a.movementOwner or {}).active or (a.recovery or {}).active or a.castPending
       or (not active and (a.interactionOwner or "")~="") then return end
    for _,player in ipairs(w.nearbyPlayers or {}) do
        if player.present then seen[tostring(player.guid)]=nil end
    end
    -- Older quest goals project only world.owner and nearbyPlayers.
    -- Respect additional encounter evidence whenever supplied.
    for id,player in pairs(e.players or {}) do
        if player.present then seen[tostring(id)]=nil end
        if equal(id,body.selfGuid) and player.inCombat then return end
    end
    if equal(body.selfGuid,leader) then
        if active or now-number(state.memory.meetingSent)<20 then return end
        seen[leader]=nil
        for _ in pairs(seen) do
            local text="MEET|"..key.."|"..tostring(e.mapId).."|"..fmt(p.x).."|"..fmt(p.y).."|"..fmt(p.z)
            if #text<=200 then return {kind="MEET",body=text,binding=report_key(state)} end
        end
        return
    end
    local owner=w.owner or {}
    if not seen[leader] or not equal(owner.guid,leader) or owner.present or owner.positionKnown then return end
    local scope=report_key(state).."|"..tostring(body.sessionId).."|"..tostring(body.selfGuid)
    local msgs=party.messages or {}
    for i=#msgs,1,-1 do
        local m=msgs[i]
        local f=m.fields or {}
        if equal(m.senderGuid,leader) and f[1]=="MEET" then
            local age=m.ageMs
            if type(age)~="number" or age%1~=0 then return end
            if #f~=6 or f[2]~=key or not equal(f[3],e.mapId) or number(m.sequence)<=0
               or age<0 or age>=20000 then return end
            local point={mapId=e.mapId,x=tonumber(f[4]),y=tonumber(f[5]),z=tonumber(f[6])}
            for _,axis in ipairs({"x","y","z"}) do
                local v=point[axis]
                if not v or v~=v or math.abs(v)>40000 then return end
            end
            local distance=yards(p,point)
            if distance<15 or distance>800 or math.abs(point.z-number(p.z))>150 then return end
            local last=state.memory.lastMeeting or {}
            if not active and last.scope==scope and (number(last.sequence)>=number(m.sequence)
               or now-number(last.at)<15) then return end
            point.beacon={scope=scope,visitId=e.visitId,sequence=m.sequence,at=now,expires=now+20-age/1000}
            return point
        end
    end
end

expedition.attach({enterHunt=enter_hunt, optionalReturn=optional_return, waitingForMemberTurnin=waiting_for_member_turnin, handlers={survey_objective=M.survey, quest_objective=M.quest_objective, locate_quests=M.locate_quests, tell_party=M.tell_party, vendor_wait=M.vendor_wait,
    approach_turnin=M.approach_turnin, scan_towns=M.scan_towns, share_quest=M.share_quest, accept_share=M.accept_share}})

local policy = {questing=M}
function policy.decide(state)
    state.priorityQuestId = policy.priorityQuestId
    local memory = state.memory or {}
    state.memory = memory
    state.partyTogether = note_regroup(state)
    local current = memory.stack and memory.stack[#memory.stack]
    -- Keep the terminal reason through release, even if walking or following
    -- resumes before the next sighting. A pending call retains its own frame.
    if current and current.kind == "travel" and current.data.mission and #(state.pending or {}) == 0 then
        local parent, id = memory.stack[#memory.stack-1], current.data.mission.reentry
        if not mission_current(state, parent, current.data) then
            current.objectiveEnd = "objective_changed"
        elseif id and (current.stage == "start" or current.stage == "acquire") then
            local phase, lead = lead_phase(state.observations, id)
            local actions = state.observations.actions or {}
            -- Receiving our own lease can mask the idle notice. Even then the
            -- same lead, original pose and all travel guards must still hold.
            local acquiring = current.stage == "acquire" and current.waiting and
                current.waiting.method == "buddy-actions.acquire_interaction" and
                actions.interactionOwner == "exploration" and phase == "waiting_for_body"
            local step = current.data.mission.huntStep
            if id ~= parent.leadId or parent.canceled or not reentry_free(state)
               or (step and not recent_hunt_step(state, parent, actions.position, step))
               or inside(actions.position, parent.data, 0)
               or not (idle_outside(lead) or acquiring) then
                current.objectiveEnd = "returning_to_lead"
            end
        end
    end
    if current and current.kind == "travel" and current.data.regroupScope and #(state.pending or {}) == 0 then
        if current.data.regroupScope ~= regroup_scope(state) then current.regroupEnd = "regroup_changed"
        elseif state.partyTogether and not current.regroupEnd then current.regroupEnd = "party_reunited" end
    end
    if current and current.kind=="travel" and current.data.beacon and #(state.pending or {})==0 then
        local b=current.data.beacon
        local fresh=M.meeting(state,true)
        if not fresh or fresh.beacon.scope~=b.scope or not equal(fresh.beacon.sequence,b.sequence)
           or number(state.now)>=b.expires or not same_destination(fresh,current.data) then
            current.regroupEnd="leader_report_changed"
        end
    end
    learn_drop_sources(state)
    if (state.goal.params or {}).autoQuests == true then  -- Also while travelling.
        M.remember_givers(state); M.rate_towns(state)
        if #(state.pending or {}) == 0 then update_turnin_trip(state) end
    end
    local stack = memory.stack
    local root = stack and #stack == 1 and stack[1]
    if root and root.kind == state.goal.kind and not root.waiting and not root.child and not root.token
       and #(state.pending or {}) == 0 and not waiting_for_member_turnin(state) then
        local log = quest_log(state.observations or {})
        local auto = (state.goal.params or {}).autoQuests == true
        local idle = log and not expedition_has_work(state, log)
        local unlocated = idle and auto and M.unlocated(state) or {}
        local role = M.role(state)
        local row = idle and #unlocated == 0 and role ~= "member" and M.next_objective(state)
        if idle and auto and #unlocated == 0 and role == "leader" then row = party_first(state, row, M.next_party_need(state)) end
        local handin = idle and auto and returning(state,log)
        if handin then row = nil end
        local message = idle and auto and #unlocated == 0 and role == "member" and M.member_message(state)
        if not message and idle and auto and role == "member" then message = M.bags_message(state) end
        local refresh,pin
        if idle and auto and role=="member" and state.priorityQuestId and not message then
            refresh,pin=seek_item(state,state.priorityQuestId)
        end
        local trip = idle and auto and role == "leader" and M.party_vendor_trip(state)
        if trip then row = nil end
        local grouped = auto and role ~= "solo" and not state.priorityQuestId
        local accept = grouped and M.share_to_accept(state)
        if grouped and not message then message = M.have_message(state) end
        local sighting=auto and role~="solo" and not message and idle and #unlocated==0 and M.meeting(state)
        local share = grouped and not message and M.next_share(state)
        if accept then stack[2] = {kind="accept_share", data=accept, stage="start"}
        elseif share then
            memory.sharedQuests = memory.sharedQuests or {}
            memory.sharedQuests[tostring(share)] = state.now
            stack[2] = {kind="share_quest", data={questId=share}, stage="start"}
        elseif #unlocated > 0 then
            stack[2] = {kind="locate_quests", data={questIds=unlocated}, stage="start"}
        elseif message then stack[2] = {kind="tell_party", data=message, stage="start"}
        elseif refresh and number(state.now)-number(pin.surveyAt)>=30 then
            pin.surveyAt,refresh.started=state.now,state.now
            stack[2]={kind="survey_objective",stage="start",data=refresh}
        elseif sighting and sighting.kind=="MEET" then
            stack[2]={kind="tell_party",data=sighting,stage="start"}
        elseif sighting and not expedition.local_inquiry(state,log) then
            memory.lastMeeting=sighting.beacon
            stack[2]={kind="travel",data=sighting,stage="start"}
        elseif trip and trip.travel then stack[2] = {kind="travel", data=trip.travel, stage="start"}
        elseif trip and trip.wait then stack[2] = {kind="vendor_wait", data={sellOwn=trip.sellOwn == true}, stage="start"}
        elseif row and auto and role == "leader" and memory.turninVisit and memory.turninVisit.point.supplyScope
           and not memory.turninVisit.scan and memory.turninVisit.point.supplyScope == regroup_scope(state) then
            memory.turninVisit.scan = true
            memory.vendorsScannedAt = state.now
            stack[2] = {kind="vendor_scan", data={sell=false}, stage="start"}
        elseif row then
            local supply = auto and role == "leader" and supply_turnin(state, log, nil, row, true)
            if supply and expedition.local_inquiry(state,log) then supply = nil end
            if supply and supply.bearing then
                -- Do not reopen the opposite hunt while an earned return
                -- for the same objective is waiting on its short retry.
                if number(memory.poi[tostring(supply.questId)].retryAfter) <= number(state.now) then
                    stack[2] = {kind="approach_turnin", data=supply, stage="start"}
                end
            elseif supply then
                memory.supplyTurninAt = state.now
                memory.turninTrips = memory.turninTrips or {}
                memory.turninTrips[tostring(supply.questId)] = state.now
                stack[2] = {kind="travel", data=supply, stage="start"}
            else
                stack[2] = (auto and role == "leader" and own_arrival_inquiry(state, log, row))
                    or {kind="quest_objective", data=row, stage="start"}
            end
        elseif idle and auto and role ~= "member" and not trip and not expedition.local_inquiry(state, log) then
            -- Only the final trip starts the five-minute turn-in cooldown.
            -- Expedition reads the actual giver and hands the quest in.
            local binding = expedition.turnin_binding(state)
            memory.turninTrips = memory.turninTrips or {}
            for _,id in ipairs(M.log_ids(state.observations)) do
                local own, key = log[tostring(id)], tostring(id)
                local location = (memory.poi or {})[key] or {}
                local area = location.turnin
                if selected(state,id) and binding and own.complete and not own.failed and area and not stack[2]
                   and number(state.now) - number(memory.turninTrips[key]) >= (state.priorityQuestId and 30 or 300) then
                    memory.turninTrips[key] = state.now
                    stack[2] = {kind="travel", stage="start", data={questId=id, turnin=binding,
                        mapId=area.mapId, x=area.x, y=area.y, z=area.z}}
                elseif selected(state,id) and binding and own.complete and not own.failed and location.turninHint and not stack[2]
                   and number(state.now) >= number(location.retryAfter) then
                    stack[2] = {kind="approach_turnin", stage="start",
                        data={questId=id, turnin=binding}}
                end
            end
            -- Then a member's complete quest: take the party to its turn-in area.
            local _, turnins = M.party_needs(state)
            for _,t in ipairs(turnins) do
                local key = tostring(t.member) .. ":" .. tostring(t.questId)
                local reported = expedition.turnin_binding(state, t.member)
                local prior = (memory.partyTurninTrips or {})[key]
                local recent = type(prior) == "table" and same_party_visit(reported, prior)
                    and same_destination(prior.point, t) and number(state.now) - number(prior.at) < (state.priorityQuestId and 75 or 300)
                if reported and not stack[2] and not recent then
                    remember_party_trip(memory, t, reported, state.now)
                    stack[2] = {kind="travel", stage="start", data={questId=t.questId, turnin=reported,
                        mapId=t.mapId, x=t.x, y=t.y, z=t.z}}
                end
            end
            if not stack[2] and not handin and role=="leader" then
                for _,id in ipairs(M.log_ids(state.observations)) do
                    local data,pin=survey_target(state,id)
                    if selected(state,id) and data and number(state.now)-number(pin.surveyAt or pin.at)>=POI_RETRY_SECONDS then
                        pin.surveyAt,data.started=state.now,state.now
                        stack[2]={kind="survey_objective",stage="start",data=data}
                        break
                    end
                end
            end
            if not stack[2] and not handin and role=="leader" and state.priorityQuestId then
                local data,pin=party_survey(state,state.priorityQuestId)
                if data and number(state.now)-number(pin.surveyAt)>=POI_RETRY_SECONDS then
                    pin.surveyAt,data.started=state.now,state.now
                    stack[2]={kind="survey_objective",stage="start",data=data}
                end
            end
            -- Then a giver seen earlier that may have something new.
            if not stack[2] then
                local g = not state.priorityQuestId and M.next_giver(state, binding, log)
                if g then stack[2] = {kind="travel", data=g, stage="start"} end
            end
            -- Nothing left to do here: on to the next town.
            if not state.priorityQuestId and not stack[2] and #M.log_ids(state.observations or {}) == 0 then
                if not (memory.towns or {}).scanned then stack[2] = {kind="scan_towns", data={}, stage="start"}
                else
                    local town = M.next_town(state)
                    if town then stack[2] = {kind="travel", data=town, stage="start"} end
                end
            end
        end
        -- Forget map areas for quests that left the log.
        local present = {}
        for _,id in ipairs(M.log_ids(state.observations or {})) do present[tostring(id)] = true end
        for key in pairs(memory.poi or {}) do if not present[key] then memory.poi[key] = nil end end
        for key in pairs(memory.turninTrips or {}) do if not present[key] then memory.turninTrips[key] = nil end end
        for key in pairs(memory.sharedQuests or {}) do if not present[key] then memory.sharedQuests[key] = nil end end
        for key,prior in pairs(memory.partyTurninTrips or {}) do
            if type(prior) ~= "table" or number(state.now) - number(prior.at) >= 600 then memory.partyTurninTrips[key] = nil end
        end
        for key in pairs(memory.toldParty or {}) do
            if not present[key] and memory.toldParty[key].kind == "DONE" then memory.toldParty[key] = nil end
        end
        for key in pairs(memory.gatheredQuests or {}) do if not present[key] then memory.gatheredQuests[key] = nil end end
        -- Forget learned drop sources for items no quest in the log still wants.
        -- Only prune once the journal is readable, so a transient journal gap
        -- cannot wipe what the leader already learned.
        local wanted, journalKnown = {}, false
        for _,id in ipairs(M.log_ids(state.observations or {})) do
            for _,entry in ipairs(((state.observations or {}).journal or {}).entries or {}) do
                if number(entry.questId) == id and entry.templateKnown == true then
                    journalKnown = true
                    for _,t in ipairs(entry.targets or {}) do
                        if t.kind == "ITEM" and number(t.targetId) > 0 then wanted[tostring(number(t.targetId))] = true end
                    end
                end
            end
        end
        if journalKnown then
            for key in pairs(memory.dropSources or {}) do if not wanted[key] then memory.dropSources[key] = nil end end
        end
    end
    return expedition.decide(state)
end
return policy
