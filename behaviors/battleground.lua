-- Battleground lifecycle for one body: queue, accept the invitation, notice
-- the end of the match, leave, and queue again. With an `enc` observation in
-- the goal it also plays the match: healing, attacking, flags and the
-- graveyard. Every press here is this policy's own decision: the
-- harness transmits it and the realm answers through buddy-battleground.state.
-- A written packet is never treated as a queue slot or an entered match.
local M = {tuning = {
    bgTypeId = 2,               -- Warsong Gulch
    requeue = true,
    pressAgainSeconds = 8,      -- no observed effect yet: press again as a new operation
    meleeAgainSeconds = 2,      -- a melee start the realm has not confirmed is pressed again this soon
    refusalBackoffSeconds = 20, -- the realm refused the queue (for example Deserter)
    -- Healing thresholds (Grommash review 800-B): per-patient healBelow values in
    -- healing_view -- carrier, enemy-focused ally, ordinary ally -- exactly as
    -- before the shared chooser; offense_hold_percent is tuned in healing_choose.
    directYards = 25,           -- walk straight to a target this near; farther ones go along goal.route
    onRouteYards = 8,           -- this near a route point counts as standing on it
    walkAgainSeconds = 4,       -- pause before asking the planner again for a destination it just refused
    useYards = 4,               -- close enough to press a flag
    guideAgainSeconds = 10,     -- ask the spirit guide again while still a ghost
    emergencyBelow = 0.35,      -- self-only defense below this health fraction
    closeYards = 8,             -- an enemy this near triggers the close-range list
    controlAgainSeconds = 8,    -- do not re-press a control spell on the same target
    shieldBelow = 0.8,          -- shield a focused ally under this health fraction
    chaseYards = 15,            -- close on an enemy this far when nothing can reach it
    chaseAgainSeconds = 10,     -- do not re-press a chase spell on the same target
    buffAgainSeconds = 30,      -- do not re-press a buff on the same target and spell
    healBelow = 0.6,            -- heal an ally under this health fraction
    healFocusedBelow = 0.85,    -- ... or under this one while enemies have selected that ally
    healCarrierBelow = 0.9,     -- keep our flag carrier healed under this health fraction
    aggressionYards = 40,       -- in combat, close on a visible enemy this near instead of waiting
    flagFirstYards = 40,        -- ...unless the enemy flag is seen this near: then the flag comes first
    peelYards = 40,             -- an enemy focused on our flag carrier this near the carrier is the peel target
    leadMaxSeconds = 3,         -- a chase aims this far ahead of a moving enemy at most
    runYardsPerSecond = 7,      -- our run speed, for how far ahead to aim
    healerClasses = {5, 7, 11}, -- enemy classIds ranked above other enemies at equal reach (priest, shaman, druid)
    standoffHoldYards = 15,     -- in a standoff (both flags out) our carrier holds this close to its hold point
    -- standoffHoldPoint and standoffChaseYards are goal params: standoffHoldPoint
    -- overrides the capture point as the carrier's hold spot; standoffChaseYards
    -- limits the chase on the enemy carrier (unset = any distance, 0 = off).
}}
local methods = {queue = "buddy-battleground.queue_join", port = "buddy-battleground.port",
                 leave = "buddy-battleground.leave"}

local function number(v) return type(v) == "number" and v == v and v - v == 0 end

local function slot_for(bg, bgTypeId)
    for index, slot in ipairs(bg.slots or {}) do
        if type(slot) == "table" and slot.bgTypeId == bgTypeId and slot.status ~= nil and slot.status ~= "NONE" then
            return slot, index - 1
        end
    end
end

-- Match play. Everything below is this policy's choice of which button to
-- press; nothing is admitted or refused on its behalf. Spell lists, points and
-- thresholds come from the goal, so tuning needs no harness change.
local match_methods = {
    cast = "buddy-actions.cast_spell", use = "buddy-actions.use_game_object",
    capture = "buddy-actions.press_area_trigger", release_spirit = "buddy-actions.release_spirit", guide = "buddy-battleground.spirit_healer_queue",
    lease = "buddy-actions.acquire_interaction", travel = "buddy-actions.travel_to",
    unlease = "buddy-actions.release_interaction", melee = "buddy-actions.melee",
}
local FLAG_AURAS = {[23333] = true, [23335] = true}
-- The shared healing chooser, composed by the host (task-runtime) exactly as
-- the encounter session composes it. Nil when a host does not provide it; the
-- battleground then keeps no shared-healing path rather than guessing.
local healing = encounter_healing
-- Shared class combat (Joel, 14 Dec): the same libraries the dungeon encounter
-- session composes choose every damage press (encounter-spells.lua and the
-- class modules), every loss-of-control break (class-registry.lua) and every
-- buff (buffs.lua). This policy keeps only the battleground's own choices:
-- which enemy to focus, flags, the graveyard, and where to walk.
local classes = encounter_classes
local class_spells = encounter_spells
local class_buffs = encounter_buffs

local function num(v, fallback)
    local n = tonumber(v)
    if n and n == n and n - n == 0 then return n end
    return fallback
end
local function fraction(u)
    local health, max = num(u.health), num(u.maxHealth)
    if not health or not max or max <= 0 then return nil end
    return health / max
end
local function range(a, b)
    if a.positionKnown ~= true or b.positionKnown ~= true then return nil end
    local dx, dy, dz = num(a.x, 0) - num(b.x, 0), num(a.y, 0) - num(b.y, 0), num(a.z, 0) - num(b.z, 0)
    return math.sqrt(dx * dx + dy * dy + dz * dz)
end
local function living(u)
    return type(u) == "table" and u.present == true and u.alive == true and (num(u.health, 0) > 0)
end
-- The server holds a feared body and moves it along a spline (unit flag 0x800000,
-- fleeing), so World and Actions report no own position until the fear ends. The
-- encounter policy's known_runner reads this same bit.
local function is_feared(u)
    return type(u) == "table" and u.unitFlagsKnown == true and number(u.unitFlags) and
        math.floor(u.unitFlags / 0x800000) % 2 == 1
end
local function sorted_keys(map)
    local keys = {}
    for key in pairs(type(map) == "table" and map or {}) do
        -- The policy sandbox has no table library: insert in order by hand.
        local at = #keys + 1
        while at > 1 and keys[at - 1] > key do keys[at] = keys[at - 1]; at = at - 1 end
        keys[at] = key
    end
    return keys
end
-- True when v is one of the ids in a list; a nil or non-number v matches nothing.
local function in_ids(ids, v)
    local n = num(v)
    if not n then return false end
    for _, id in ipairs(type(ids) == "table" and ids or {}) do
        if num(id) == n then return true end
    end
    return false
end
-- The first listed spell that is observed ready and reaches this distance.
local function pick_spell(enc, ids, distance)
    for _, id in ipairs(type(ids) == "table" and ids or {}) do
        local row = type(enc.spells) == "table" and enc.spells[tostring(id)]
        if type(row) == "table" and row.known == true and row.ready == true and
           distance <= math.max(num(row.maxRange, 0), 5) and distance >= num(row.minRange, 0) then
            return id
        end
    end
end
local function flag_carriers(enc)
    local out = {}
    for _, row in ipairs(type(enc.support) == "table" and type(enc.support.playerAuras) == "table" and enc.support.playerAuras or {}) do
        for _, aura in ipairs(type(row.auras) == "table" and row.auras or {}) do
            if FLAG_AURAS[num(aura.spellId, 0)] then out[tostring(row.targetGuid)] = true end
        end
    end
    return out
end
local function first_object(observation)
    for _, o in ipairs(type(observation) == "table" and type(observation.requestedGameObjects) == "table" and observation.requestedGameObjects or {}) do
        if type(o) == "table" and o.present == true and o.positionKnown == true and o.guid ~= nil then return o end
    end
end

local function aura_rows(enc)
    return type(enc.support) == "table" and type(enc.support.playerAuras) == "table" and enc.support.playerAuras or {}
end
local function aura_row_for(enc, guid)
    for _, row in ipairs(aura_rows(enc)) do
        if tostring(row.targetGuid) == tostring(guid) then return row end
    end
end
-- True only when the target's observed auras positively carry one of the ids.
-- A missing row is no evidence either way; callers decide what absence means.
local function has_spell_aura(enc, guid, ids)
    local row = aura_row_for(enc, guid)
    if type(row) ~= "table" then return false end
    for _, aura in ipairs(type(row.auras) == "table" and row.auras or {}) do
        for _, id in ipairs(type(ids) == "table" and ids or {}) do
            if num(aura.spellId, -1) == num(id, -2) then return true end
        end
    end
    return false
end
local function complete_aura_row(enc, guid)
    for _, row in ipairs(aura_rows(enc)) do
        if tostring(row.targetGuid) == tostring(guid) and row.complete == true then return true end
    end
    return false
end
-- Offense rotation: a dot first when the target's observed auras are complete
-- and lack one of ours. The encounter observation carries no per-hostile aura
-- field; without a complete row there is no evidence, so the flat offense list
-- is used rather than a guess.
-- The shared encounter view of this fight. Enemy players become the targets
-- the class libraries choose from, exactly as creatures do in a dungeon:
-- copied observed rows, marked attackable and engaged because this policy
-- fights every living enemy player it sees. Our own damage-over-time families
-- on each enemy come from its observed aura row (auras we cast whose spell is
-- one of our learned ranks); with no row there is no such evidence.
local function own_families(enc, guid)
    local row = aura_row_for(enc, guid)
    local out, seen = {}, {}
    for _, aura in ipairs(type(row) == "table" and type(row.auras) == "table" and row.auras or {}) do
        local spell = type(enc.spells) == "table" and enc.spells[tostring(aura.spellId)]
        if aura.casterGuid ~= nil and tostring(aura.casterGuid) == tostring(enc.selfGuid) and type(spell) == "table"
                and number(spell.familyId) and not seen[spell.familyId] then
            seen[spell.familyId] = true
            out[#out + 1] = spell.familyId
        end
    end
    return out
end
local function combat_view(enc)
    local view = {}
    for key, value in pairs(enc) do view[key] = value end
    view.targets = {}
    for guid, enemy in pairs(type(enc.hostilePlayers) == "table" and enc.hostilePlayers or {}) do
        if living(enemy) then
            local row = {}
            for key, value in pairs(enemy) do row[key] = value end
            row.guid = tostring(row.guid or guid)
            row.attackable, row.engaged = true, true
            row.ownDamageFamilies = own_families(enc, guid)
            view.targets[tostring(guid)] = row
        end
    end
    -- This runner is the host that asked for these presses.
    view.hostRequested = true
    -- A fleeing body (unit flag 0x800000) is the server holding it in a fear:
    -- the same observation the shared loss-of-control break reads.
    local me = type(enc.players) == "table" and enc.players[tostring(enc.selfGuid)]
    if is_feared(me) then
        local support = {}
        for key, value in pairs(type(enc.support) == "table" and enc.support or {}) do support[key] = value end
        local recovery = {}
        for key, value in pairs(type(support.controlRecovery) == "table" and support.controlRecovery or {}) do recovery[key] = value end
        recovery.fleeingKnown, recovery.fleeing = true, true
        support.controlRecovery = recovery
        view.support = support
    end
    return view
end
local function combat_frame(now)
    return {clock = {monotonicMs = num(now, 0) * 1000}, pending = {}}
end
-- The shared damage press for this enemy: the class's own choice first
-- (warlock and warrior keep their rotations in their class modules), then the
-- shared scorer over every learned offense rank. Nil when nothing reaches.
local function offense_press(view, guid, now, swinging)
    local target = view.targets[tostring(guid)]
    if not target then return nil end
    local action = classes.choose(combat_frame(now), view, target, "0", {}, swinging == true, view.targets, nil, {},
        function() return false end)
    if type(action) == "table" and action.capability == "cast_spell" and number(action.spellId) then
        return {spell = action.spellId, targets = action.targets, class = true}
    end
    local spell = class_spells.damage_spell(view, target)
    if spell then return {spell = spell} end
end

local function choose_enemy(enc, me, p, carriers, t, view, now)
    local ourCarrierGuid, ourCarrier
    for _, guid in ipairs(sorted_keys(type(enc.players) == "table" and enc.players or {})) do
        if living(enc.players[guid]) and carriers[guid] == true then
            ourCarrierGuid, ourCarrier = guid, enc.players[guid]
            break
        end
    end
    local peelYards = num(p.peelYards, t.peelYards)
    local mayPeel = ourCarrier ~= nil and p.role ~= "hunter" and (range(me, ourCarrier) or math.huge) <= peelYards
    local healerClasses = type(p.healerClasses) == "table" and p.healerClasses or t.healerClasses
    local best, nearest
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        local enemy = enc.hostilePlayers[guid]
        local distance = living(enemy) and range(me, enemy)
        if distance then
            local carrier = carriers[guid] == true
            -- Peel: this enemy is focused on our carrier and stands near it.
            local peel = false
            if mayPeel and enemy.selectedTargetGuid ~= nil
                    and tostring(enemy.selectedTargetGuid) == tostring(ourCarrierGuid) then
                local toCarrier = range(enemy, ourCarrier)
                if toCarrier and toCarrier <= peelYards then peel = true end
            end
            -- Tier: 0 peel, 1 enemy carrier, 2 healer, 3 the rest.
            local tier = peel and 0 or carrier and 1 or in_ids(healerClasses, enemy.classId) and 2 or 3
            if not nearest or tier < nearest.tier or (tier == nearest.tier and distance < nearest.distance) then
                nearest = {guid = guid, unit = enemy, distance = distance, carrier = carrier, tier = tier}
            end
            local spell = offense_press(view, guid, now)
            if spell then
                local score = tier * 10 + (fraction(enemy) or 1)
                if not best or score < best.score then
                    best = {guid = guid, spell = spell, score = score, carrier = carrier, distance = distance}
                end
            end
        end
    end
    return best, nearest
end

-- Rule 1's spell: a self-only emergency while this body is nearly dead.
local function emergency_spell(enc, me, p, t)
    local myHealth = living(me) and fraction(me)
    if myHealth and myHealth < num(p.emergencyBelow, t.emergencyBelow) then
        return pick_spell(enc, p.emergencySpells, 0)
    end
end

-- Rule 5's spell: mobility for an enemy beyond every offense spell's reach but
-- within chaseYards, so melee can stick. The per-target window is spent only
-- when the press goes out, so a lease-deferred press re-fires on the release.
local function chase_spell(enc, me, p, t, d, now)
    if type(p.chaseSpells) ~= "table" or #p.chaseSpells == 0 then return end
    d.classChaseAt = d.classChaseAt or {}
    local reach = 0
    for _, row in pairs(type(enc.spells) == "table" and enc.spells or {}) do
        if type(row) == "table" and row.known == true and row.capability == "offense" then
            reach = math.max(reach, num(row.maxRange, 0))
        end
    end
    local chaseAgain = num(p.chaseAgainSeconds, t.chaseAgainSeconds)
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        local enemy = enc.hostilePlayers[guid]
        local distance = living(enemy) and range(me, enemy)
        local last = d.classChaseAt[guid]
        if distance and distance > math.max(reach, 5) and distance <= num(p.chaseYards, t.chaseYards)
            and (not last or now - last >= chaseAgain) then
            local spell = pick_spell(enc, p.chaseSpells, 0)
            if spell then
                if not d.lease then d.classChaseAt[guid] = now end
                return spell
            end
        end
    end
end

-- Shared healing (Grommash's brief, 15 Dec): battleground healing routes through
-- the same healing.lua chooser the encounter session uses, composed by the host.
-- The host publishes a coherent healing view (caster mana/ready, injured allies,
-- learned heal ranks); these helpers decorate it with the battleground's own
-- facts -- which allies enemies have selected, and our flag carrier's patient
-- weight and heal threshold -- feed healing.lua, and press what it chooses. No
-- patient ranking and no game name lives inside healing.lua.
local function focused_by_enemies(enc, guid)
    for _, eguid in ipairs(sorted_keys(type(enc.hostilePlayers) == "table" and enc.hostilePlayers or {})) do
        local enemy = enc.hostilePlayers[eguid]
        if type(enemy) == "table" and enemy.selectedTargetGuid ~= nil
                and tostring(enemy.selectedTargetGuid) == tostring(guid) then
            return true
        end
    end
    return false
end

local function healing_view(enc, p, t, carriers)
    local src = type(enc.healing) == "table" and enc.healing or nil
    if not src then return nil end
    local view = {}
    for key, value in pairs(src) do view[key] = value end
    view.visitId = enc.visitId
    -- Per-patient heal thresholds, exactly as before the shared chooser (Grommash
    -- review 800-B): our flag carrier under healCarrierBelow, an ally enemies have
    -- selected under healFocusedBelow, everyone else under healBelow.
    local carrierBelow = (num(p.healCarrierBelow, t.healCarrierBelow) or 0.9) * 100
    local focusedBelow = (num(p.healFocusedBelow, t.healFocusedBelow) or 0.85) * 100
    local ordinaryBelow = (num(p.healBelow, t.healBelow) or 0.6) * 100
    -- The body's heal reach: the widest rank it can cast now. A patient farther
    -- than this cannot be healed from here, so they are not a hold patient
    -- (Grommash review 800-A) -- holding damage for an unreachable ally buys
    -- nothing, and a battleground healing view spans the whole team.
    local maxRange = 0
    for _, spell in ipairs(type(src.spells) == "table" and src.spells or {}) do
        if type(spell) == "table" and type(spell.maxRange) == "number" and spell.maxRange > maxRange then
            maxRange = spell.maxRange
        end
    end
    local selfGuid = enc.selfGuid ~= nil and tostring(enc.selfGuid) or nil
    local patients = {}
    for _, patient in ipairs(type(src.patients) == "table" and src.patients or {}) do
        if type(patient) == "table" and patient.guid ~= nil then
            -- Only patients this body can heal now: itself, or an observed
            -- distance within its heal reach. An unobserved distance is not a
            -- reach; the patient stays out of the view (and out of the hold).
            local inRange = selfGuid ~= nil and tostring(patient.guid) == selfGuid or
                (type(patient.distance) == "number" and patient.distance <= maxRange)
            if inRange then
                local copy = {}
                for key, value in pairs(patient) do copy[key] = value end
                -- Under attack: a witnessed enemy selection here or the host's own
                -- observation. Either is evidence for triage, never a cast veto.
                copy.underAttack = patient.underAttack == true or focused_by_enemies(enc, copy.guid)
                -- Our flag carrier outranks other patients at equal need (weight)
                -- and heals under the highest threshold; an enemy-focused ally
                -- under a higher one; everyone else under the ordinary one.
                if carriers[tostring(copy.guid)] == true then
                    copy.weight = 1
                    copy.healBelow = carrierBelow
                elseif copy.underAttack then
                    copy.healBelow = focusedBelow
                else
                    copy.healBelow = ordinaryBelow
                end
                patients[#patients + 1] = copy
            end
        end
    end
    view.patients = patients
    return view
end

local function healing_choose(enc, p, t, carriers, d, now)
    if not healing or type(enc.healing) ~= "table" or type(enc.healing.spells) ~= "table" or #enc.healing.spells == 0 then return nil end
    -- PvP tuning as goal params with defaults: this match's offense-hold
    -- threshold decides when a healer holds new damage presses; dungeons keep
    -- the module default by never tuning it.
    healing.tune({offense_hold_percent = num(p.healingOffenseHold, 60)})
    local view = healing_view(enc, p, t, carriers)
    if not view then return nil end
    -- The bridge is a fresh Lua state every tick, so the chooser's incoming-
    -- damage history rides in frame data like the other per-target windows.
    if d.healingState and healing.import_state(d.healingState) == false then d.healingState = nil end
    d.healingSeq = (d.healingSeq or 0) + 1
    local seq = tostring(d.healingSeq)
    healing.on_event({kind = "healing_observation", sequence = seq, value = view})
    local result = healing.decide({session_id = enc.sessionId,
        clock = {monotonicMs = num(now, 0) * 1000},
        input = {kind = "healing", observationSequence = seq, stationary = true}})
    d.healingState = healing.export_state()
    local action = type(result) == "table" and result.action or nil
    if type(action) ~= "table" or action.capability ~= "heal" then return nil end
    local phase = "healing_ally"
    if carriers[tostring(action.targetGuid)] == true then
        phase = "healing_flag_carrier"
    elseif focused_by_enemies(enc, action.targetGuid) then
        phase = "healing_focused_ally"
    end
    return {spell = action.spellId, guid = action.targetGuid, phase = phase}
end

-- Class combat priorities from the goal parameters alone, in Grommash's order:
-- emergency self-defense, shared healing (our flag carrier first at equal
-- need), close-range panic, flag-carrier control, carrier and focused-ally
-- shields, mobility chase, then out-of-combat buffs. A carrier presses only its
-- own non-stopping instants -- emergency and chase -- and keeps walking home.
-- Returns {spell, guid, phase} or nil, so the ordinary attack flow continues
-- when nothing applies.
-- `d` and `now` carry the frame's own bookkeeping: the bridge is a fresh Lua
-- state every tick, so the per-target control memory has to live in frame data
-- like d.used and d.captureAt.
local function choose_class_action(enc, me, p, t, carriers, d, now, carrying, view)
    local selfGuid = tostring(enc.selfGuid)

    -- A carrier presses only its own non-stopping instants -- emergency
    -- self-defense and mobility -- and keeps walking home; close, control,
    -- shield, carrier heal and buff rules stay off while the flag is in hand
    -- (PR 719's carrier rule, plus Joel's aggressive lean of 14 Dec).
    if carrying then
        local spell = emergency_spell(enc, me, p, t)
        if spell then return {spell = spell, guid = enc.selfGuid, phase = "emergency_defense"} end
        spell = chase_spell(enc, me, p, t, d, now)
        if spell then return {spell = spell, guid = enc.selfGuid, phase = "chasing_enemy"} end
        return nil
    end

    -- 1. Emergency: a self-only spell while this body is nearly dead.
    local spell = emergency_spell(enc, me, p, t)
    if spell then return {spell = spell, guid = enc.selfGuid, phase = "emergency_defense"} end

    -- Shared healing (Grommash's brief, 15 Dec): the heal decision -- our flag
    -- carrier and every other patient -- comes from healing.lua's chooser, which
    -- ranks patients by need, projected health and the carrier's patient weight.
    -- This sits where the old carrier-heal rule sat: right after emergency
    -- self-defense, ahead of the close/control/shield/chase/buff rules. A flag
    -- carrier body never reaches here (the carrying path above returns first),
    -- so carriers keep walking home without stopping to heal.
    local heal = healing_choose(enc, p, t, carriers, d, now)
    if heal then return heal end

    -- 2. Close: the nearest enemy inside close range. A spell marked "self" in
    -- closeSpellTarget goes on this body; every other listed spell goes on that
    -- enemy, subject to the same known/ready/range checks pick_spell uses.
    local close, closeD
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        local enemy = enc.hostilePlayers[guid]
        local distance = living(enemy) and range(me, enemy)
        if distance and distance <= num(p.closeYards, t.closeYards) and (not closeD or distance < closeD) then
            close, closeD = guid, distance
        end
    end
    if close then
        local targets = type(p.closeSpellTarget) == "table" and p.closeSpellTarget or {}
        for _, id in ipairs(type(p.closeSpells) == "table" and p.closeSpells or {}) do
            if targets[tostring(id)] == "self" then
                if pick_spell(enc, {id}, 0) then return {spell = id, guid = enc.selfGuid, phase = "close_defense"} end
            elseif pick_spell(enc, {id}, closeD) then
                return {spell = id, guid = close, phase = "close_defense"}
            end
        end
    end

    -- 3. Control: the enemy flag carrier only, never again within
    -- controlAgainSeconds of this body's own last press on that target.
    d.classControlAt = d.classControlAt or {}
    local controlAgain = num(p.controlAgainSeconds, t.controlAgainSeconds)
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        if carriers[guid] == true then
            local enemy = enc.hostilePlayers[guid]
            local distance = living(enemy) and range(me, enemy)
            local last = d.classControlAt[guid]
            if distance and (not last or now - last >= controlAgain) then
                local spell = pick_spell(enc, p.controlSpells, distance)
                if spell then
                    -- A press under an exploration lease is deferred to the
                    -- release tick, so the window is only spent when the press
                    -- actually goes out; otherwise it would re-fire next tick.
                    if not d.lease then d.classControlAt[guid] = now end
                    return {spell = spell, guid = guid, phase = "controlling_flag_carrier"}
                end
            end
        end
    end

    -- 4. Shields: an ally carrying the flag first, then an ally the enemies have
    -- focused under shieldBelow. A carrier's own press is left to rule 1.
    local shieldBelow = num(p.shieldBelow, t.shieldBelow)
    for _, guid in ipairs(sorted_keys(enc.players)) do
        local ally = enc.players[guid]
        if living(ally) and guid ~= selfGuid and carriers[guid] == true then
            local distance = range(me, ally)
            local spell = distance and pick_spell(enc, p.shieldSpells, distance)
            if spell then return {spell = spell, guid = guid, phase = "shielding_flag_carrier"} end
        end
    end
    local focus = {}
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        local target = enc.hostilePlayers[guid].selectedTargetGuid
        if target ~= nil then focus[tostring(target)] = true end
    end
    for _, guid in ipairs(sorted_keys(enc.players)) do
        local ally = enc.players[guid]
        local health = living(ally) and fraction(ally)
        if health and health < shieldBelow and focus[guid] == true then
            local distance = range(me, ally)
            local spell = distance and pick_spell(enc, p.shieldSpells, distance)
            if spell then return {spell = spell, guid = guid, phase = "shielding_focused_ally"} end
        end
    end

    -- 5. Chase: an enemy beyond every offense spell's reach but still within
    -- chaseYards gets closed on with a mobility spell (the rogue's Sprint), so
    -- melee can stick. Self-cast, with a per-target re-press window like rule 3.
    local chase = chase_spell(enc, me, p, t, d, now)
    if chase then return {spell = chase, guid = enc.selfGuid, phase = "chasing_enemy"} end

    -- 6. Buffs: the shared buff chooser (buffs.lua) the dungeon party uses,
    -- out of combat only. It buffs a party member only on an observed aura row
    -- that lacks the buff. Each press -- self included, whose own row may be
    -- unobserved -- is still bounded by a per-target, per-spell window so one
    -- unobserved aura cannot cause a loop.
    if me.inCombat ~= true and view then
        local buff = class_buffs.choose(view, combat_frame(now), false)
        if type(buff) == "table" and number(buff.spellId) and buff.needsApproach ~= true then
            d.classBuffAt = d.classBuffAt or {}
            local key = tostring(buff.targetGuid) .. ":" .. tostring(buff.spellId)
            local last = d.classBuffAt[key]
            if not last or now - last >= num(p.buffAgainSeconds, t.buffAgainSeconds) then
                -- A press under an exploration lease is deferred, so the
                -- window is only spent when the press actually goes out.
                if not d.lease then d.classBuffAt[key] = now end
                local own = tostring(buff.targetGuid) == selfGuid
                return {spell = buff.spellId, guid = own and enc.selfGuid or buff.targetGuid,
                        phase = own and "buffing_self" or "buffing_ally"}
            end
        end
    end
    return nil
end

local function melee_state(context, d, now, p)
    -- The realm's confirmed attack start on our last press counts as swinging
    -- for meleeRepressSeconds (10); status autoAttacking alone reads false while
    -- hits land (live 14 Dec: Bramhoof 676 melee hits, autoAttacking never true).
    local act = type(context.observations.act) == "table" and context.observations.act or {}
    local op = type(act.lastMeleeOperation) == "table" and act.lastMeleeOperation or {}
    local confirmed = op.phase == "confirmed_attack_start" and op.enabled == true and d.meleeAt ~= nil and
        now - d.meleeAt < num(p.meleeRepressSeconds, 10)
    local swinging = act.autoAttacking == true or act.autoAttackRequested == true or confirmed
    local victim = act.autoAttackTargetGuid ~= nil and tostring(act.autoAttackTargetGuid) or
        (confirmed and op.targetGuid ~= nil and tostring(op.targetGuid)) or nil
    return swinging, victim
end

local function match(context, frame, d, enc, bg, now, p, t)
    local reply, kind = d.reply, d.matchPress
    d.reply, d.matchPress = nil, nil
    local selfGuid = tostring(enc.selfGuid)
    local me = type(enc.players) == "table" and enc.players[selfGuid]
    if type(me) ~= "table" or type(enc.sessionId) ~= "string" then return tasks.await(context, "match_self_unobserved") end
    if kind == "lease" then
        if type(reply) == "table" and type(reply.token) == "string" and reply.token ~= "" then
            d.lease = {token = reply.token, at = now}
        else
            d.leaseRefusedAt = now
        end
    elseif kind == "travel" then
        d.travel = {reason = type(reply) == "table" and reply.reason or "no_reply", at = now, to = d.travelTo}
    elseif kind == "unlease" and reply then
        d.lease = nil
    end
    if d.lease and now - d.lease.at > 30 then d.lease = nil end -- the native lease has expired by itself
    d.matchPresses = d.matchPresses or 0
    local again = num(p.pressAgainSeconds, t.pressAgainSeconds)

    local function press(what, params, phase)
        d.matchPress, d.matchPresses = what, d.matchPresses + 1
        local _, out = tasks.call(context, frame, match_methods[what], params, phase)
        return out
    end
    -- An exploration lease stops casts, so it is handed back before any other press.
    local function hands_free(what, params, phase)
        if d.lease then
            return press("unlease", {owner = "exploration", token = d.lease.token}, "releasing_movement_for_" .. what)
        end
        return press(what, params, phase)
    end
    -- Alternate every patrolSeconds (10) between `home` and a point
    -- patrolYards (20) from it toward the rally point, so a body that holds
    -- an area keeps moving inside it instead of standing on one spot.
    local function patrol_point(home)
        local rally = type(p.rallyPoint) == "table" and p.rallyPoint
        if not rally then return home end
        local dx, dy = rally.x - home.x, rally.y - home.y
        local length = math.sqrt(dx * dx + dy * dy)
        if length < 1 or math.floor(now / num(p.patrolSeconds, 10)) % 2 == 0 then return home end
        local f = math.min(1, num(p.patrolYards, 20) / length)
        return {positionKnown = true, x = home.x + dx * f, y = home.y + dy * f, z = home.z + (rally.z - home.z) * f}
    end
    local function walk(point, phase)
        local here = {positionKnown = me.positionKnown, x = me.x, y = me.y, z = me.z}
        local distance = range(here, point)
        if not distance then
            -- Feared: the server holds the body, so there is no own position to walk
            -- from. Press a learned, ready fear-break if the observation has one;
            -- otherwise wait the fear out under an honest phase. Never fabricate a cast.
            if is_feared(me) then
                return tasks.await(context, "feared")
            end
            return tasks.await(context, "own_position_unobserved")
        end
        if not d.lease then
            if d.leaseRefusedAt and now - d.leaseRefusedAt < 2 then return tasks.await(context, "movement_lease_refused") end
            return press("lease", {owner = "exploration", leaseMs = 30000}, phase)
        end
        if now - d.lease.at > 20 then
            -- Renew the held lease in place (same owner and token) instead of
            -- releasing it: a release stops the body, and on a loaded machine
            -- each stop cost 10+ s (Grommash 14 Dec: flag runners averaged
            -- 0.8 yd/s against a run speed of 7).
            return press("lease", {owner = "exploration", token = d.lease.token, leaseMs = 30000}, "renewing_movement")
        end
        -- Never invent a point: the planner needs real ground. Far targets are
        -- reached along goal.route, whose neighbours are known to be walkable
        -- in both directions; near ones and routeless goals are walked to directly.
        local to = point
        local route = type(p.route) == "table" and p.route or {}
        if #route > 1 and distance > num(p.directYards, t.directYards) then
            local near, far, nearD, farD
            for i, r in ipairs(route) do
                local spot = {positionKnown = true, x = r.x, y = r.y, z = r.z}
                local dm, dt = range(here, spot), range(point, spot)
                if dm and (not nearD or dm < nearD) then near, nearD = i, dm end
                if dt and (not farD or dt < farD) then far, farD = i, dt end
            end
            if near and far then
                local on = nearD <= num(p.onRouteYards, t.onRouteYards)
                if not on then
                    to = route[near]                          -- join the route first
                elseif near ~= far then
                    -- One verified step along it, skipping points this body already
                    -- stands on: a step that close counts as arrived and never moves it.
                    local dir, onYards = far > near and 1 or -1, num(p.onRouteYards, t.onRouteYards)
                    local i = near + dir
                    while i ~= far do
                        local r = route[i]
                        local d = range(here, {positionKnown = true, x = r.x, y = r.y, z = r.z})
                        if not d or d > onYards then break end
                        i = i + dir
                    end
                    to = route[i]
                end                                           -- at the last point: straight to the target
            end
        end
        -- The planner refused this very destination a moment ago, in so many
        -- words. Asking again every tick changes nothing: ask again after a
        -- pause, or at once for any other destination. Any other answer, or
        -- none, is no refusal and the next press goes out as usual.
        local last = d.travel
        if last and last.to and last.reason == "exploration_navigation_unavailable"
            and now - last.at < num(p.walkAgainSeconds, t.walkAgainSeconds)
            and math.abs(last.to.x - num(to.x, 0)) < 1 and math.abs(last.to.y - num(to.y, 0)) < 1
            and math.abs(last.to.z - num(to.z, 0)) < 1 then
            return tasks.await(context, "walk_refused_waiting")
        end
        d.travelTo = {x = num(to.x, 0), y = num(to.y, 0), z = num(to.z, 0)}
        return press("travel", {token = d.lease.token, mapId = num(enc.mapId, 0),
            x = d.travelTo.x, y = d.travelTo.y, z = d.travelTo.z}, phase)
    end

    -- Dead: release once per death, then ask the graveyard spirit guide.
    local recovery = type(enc.recovery) == "table" and enc.recovery or {}
    if me.alive == false then
        d.gatherSince, d.raidCommitted = nil, nil -- a respawned raider gathers again
        local ghost = math.floor(num(me.playerFlags, 0) / 16) % 2 == 1 or recovery.ghostObserved == true
        if not ghost then
            if recovery.deathEpoch == nil then return tasks.await(context, "dead_waiting_for_death_epoch") end
            if d.releasedEpoch == recovery.deathEpoch and now - d.releaseAt < again then
                return tasks.await(context, "releasing_spirit")
            end
            if not d.lease then d.releasedEpoch, d.releaseAt = recovery.deathEpoch, now end
            return hands_free("release_spirit", {sessionId = enc.sessionId, selfGuid = enc.selfGuid,
                deathEpoch = recovery.deathEpoch}, "releasing_spirit")
        end
        local guide
        local seen = context.observations.spiritGuide
        for _, c in ipairs(type(seen) == "table" and type(seen.requestedCreatures) == "table" and seen.requestedCreatures or {}) do
            if type(c) == "table" and c.present == true and c.guid ~= nil then guide = c break end
        end
        if not guide then return tasks.await(context, "ghost_no_spirit_guide_observed") end
        if d.guideAt and now - d.guideAt < num(p.guideAgainSeconds, t.guideAgainSeconds) then
            return tasks.await(context, "waiting_for_spirit_guide_resurrection")
        end
        if not d.lease then d.guideAt = now end
        return hands_free("guide", {sessionId = bg.sessionId, guideGuid = guide.guid,
            operationId = context.state.goal.id .. ":guide:" .. tostring(d.matchPresses + 1)}, "asking_spirit_guide")
    end
    d.guideAt = nil

    local function cast(spell, guid, phase, targets)
        return hands_free("cast", {sessionId = enc.sessionId, selfGuid = enc.selfGuid, visitId = enc.visitId,
            spellId = spell, targets = targets or {mask = 2, objectGuid = guid}}, phase)
    end
    local view = combat_view(enc)
    -- Loss of control first, as in the dungeon session: the shared break
    -- (class, racial, then an equipped PvP trinket) for a fear, stun, charm,
    -- confuse or root observed on this body.
    local breaking = classes.control_break(combat_frame(now), view)
    if type(breaking) == "table" and breaking.capability == "cast_spell" and number(breaking.spellId) then
        return cast(breaking.spellId, enc.selfGuid, is_feared(me) and "feared" or "breaking_control")
    end
    local carriers = flag_carriers(enc)
    local carrying = carriers[selfGuid] == true

    -- Chase lead (Grommash 14 Dec: a third of body time went on the enemy
    -- carrier for one kill a match; chasers walked to where it had been).
    -- Every tick each visible enemy's observed position and time are kept in
    -- frame data, giving a velocity from two observations 0.5-6 s apart. A chase
    -- aims at position + velocity * lead, lead = distance / run speed capped at
    -- leadMaxSeconds. Positions jumping faster than 12 yd/s (a teleport or a
    -- resurrection) give no velocity. When the planner refused a lead point a
    -- moment ago, the chase falls back to the enemy's observed position.
    d.track = type(d.track) == "table" and d.track or {}
    local tracked = {}
    for _, guid in ipairs(sorted_keys(type(enc.hostilePlayers) == "table" and enc.hostilePlayers or {})) do
        local u = enc.hostilePlayers[guid]
        if living(u) and u.positionKnown == true and type(u.x) == "number" and type(u.y) == "number" then
            local old = d.track[guid]
            local row = {x = u.x, y = u.y, at = now}
            if type(old) == "table" and now - old.at >= 0.5 and now - old.at <= 6 then
                local dt = now - old.at
                local vx, vy = (u.x - old.x) / dt, (u.y - old.y) / dt
                if math.sqrt(vx * vx + vy * vy) <= 12 then row.vx, row.vy = vx, vy end
            elseif type(old) == "table" and now - old.at < 0.5 then
                row = old   -- too soon to measure: keep the older sample
            end
            tracked[guid] = row
        end
    end
    d.track = tracked
    local function lead(guid, unit)
        local row = d.track[tostring(guid)]
        local distance = range(me, unit)
        if type(row) ~= "table" or type(row.vx) ~= "number" or not distance then return unit end
        local last = d.travel
        if d.leadAt and last and last.reason == "exploration_navigation_unavailable"
            and now - d.leadAt < num(p.walkAgainSeconds, t.walkAgainSeconds) then return unit end
        local ahead = math.min(num(p.leadMaxSeconds, t.leadMaxSeconds), distance / num(p.runYardsPerSecond, t.runYardsPerSecond))
        if ahead <= 0 or row.vx * row.vx + row.vy * row.vy < 1 then return unit end
        d.leadAt = now
        return {positionKnown = true, x = unit.x + row.vx * ahead, y = unit.y + row.vy * ahead, z = unit.z}
    end
    -- An attacker that sees the enemy flag within flagFirstYards goes for it
    -- before fighting: casting at, or closing on, the defender that patrols
    -- the flag room left attackers brawling beside the flag (Grommash, 14 Dec:
    -- 37 flag presses 06:16-07:18, 4 in 07:41-08:32). Heals and class
    -- actions still come first; other roles keep their own priorities.
    local flagNear = false
    if not carrying and (p.role == nil or p.role == "attacker") then
        for _, key in ipairs({"enemyFlagDropped", "enemyFlagStand"}) do
            local object = first_object(context.observations[key])
            local distance = object and range(me, object)
            if distance and distance <= num(p.flagFirstYards, t.flagFirstYards) then flagNear = true end
        end
    end
    -- A flag carrier does not stop to fight or heal: it keeps walking home, in
    -- combat or not (live 13 Dec: carriers stood still in every brawl).
    local nearest
    if not carrying then
        local heal = choose_class_action(enc, me, p, t, carriers, d, now, false, view)
        if heal then return cast(heal.spell, heal.guid, heal.phase) end
        local enemy
        enemy, nearest = choose_enemy(enc, me, p, carriers, t, view, now)
        -- A melee body starts its auto-attack before spending abilities.
        local swinging = melee_state(context, d, now, p)
        -- A healer holds new damage presses while a patient is under this
        -- match's offense-hold threshold or losing health fast -- healing.lua's
        -- triage over the observation healing_choose just consumed.
        local hold = healing and type(enc.healing) == "table" and type(enc.healing.spells) == "table"
            and #enc.healing.spells > 0 and healing.offense_hold(num(now, 0) * 1000) or nil
        -- A melee body starts its swing first. Once it has pressed the start
        -- and the realm has not confirmed it, it uses its abilities on an enemy
        -- in melee reach anyway: the ability itself starts the swing, and waiting
        -- for the confirmation left it idle beside the enemy (live 14 Dec).
        local pressedStart = d.meleeAt ~= nil and enemy ~= nil and enemy.distance <= num(p.meleeYards, 4)
        if enemy and not flagNear and not hold and (p.melee ~= true or swinging or pressedStart) then
            return cast(enemy.spell.spell, enemy.guid, enemy.carrier and "attacking_flag_carrier" or "attacking_enemy",
                enemy.spell.targets)
        end
    end
    -- A carrier keeps walking home, but presses its own non-stopping instants
    -- on the way -- emergency self-defense and mobility (Joel's aggressive
    -- lean, 14 Dec). In combat or not; the walk resumes on the next tick.
    if carrying then
        local act = choose_class_action(enc, me, p, t, carriers, d, now, true, view)
        if act then return cast(act.spell, act.guid, act.phase) end
    end

    -- Objectives. Walking is this policy's own choice to make only out of combat, except for a carrier.
    -- Roles (goal param role): "defender" holds near guardPoint, "escort" stays with our carrier,
    -- anything else attacks. Returning our own dropped flag nearby beats waiting out a fight.
    local role = p.role
    local guard = type(p.guardPoint) == "table" and {positionKnown = true, x = p.guardPoint.x, y = p.guardPoint.y, z = p.guardPoint.z} or nil
    local guardYards = num(p.guardYards, 40)
    local ownDropped = first_object(context.observations.ownFlagDropped)
    -- Only the `returners` (2) living allies nearest our dropped flag go back
    -- for it; the rest keep fighting. Live 14 Dec: three or four left one fight.
    local returner = false
    if ownDropped then
        local mine, nearer = range(me, ownDropped) or math.huge, 0
        for _, guid in ipairs(sorted_keys(type(enc.players) == "table" and enc.players or {})) do
            local ally = enc.players[guid]
            if guid ~= selfGuid and living(ally) and not carriers[guid] then
                local theirs = range(ally, ownDropped)
                if theirs and (theirs < mine or theirs == mine and guid < selfGuid) then nearer = nearer + 1 end
            end
        end
        returner = nearer < num(p.returners, 2)
    end
    local grab = returner and (range(me, ownDropped) or math.huge) <= num(p.grabYards, 30)
    local escortee
    if role == "escort" and not carrying then
        for _, guid in ipairs(sorted_keys(carriers)) do
            local ally = type(enc.players) == "table" and enc.players[guid]
            if guid ~= selfGuid and living(ally) then escortee = ally break end
        end
    end
    local defending = role == "defender" and guard ~= nil and not carrying
    -- A hunter goes after the enemy carrier of our flag wherever it is seen,
    -- in combat too, and leaves the enemy flag alone while ours is out.
    -- Our flag is carried (realm world state ownFlagState == 2): raiders and
    -- hunters go for its carrier together, to the enemy base when it is not
    -- seen. Live 14 Dec match 7: lone hunters died, the rest never went.
    local states = type(bg.worldStates) == "table" and type(bg.worldStates.values) == "table" and bg.worldStates.values or {}
    local ourFlagCarried = p.ownFlagState ~= nil and num(states[tostring(p.ownFlagState)], 0) == 2
    -- Standoff (Grommash brief, 14 Dec): both flags are out -- an ally carries the
    -- enemy flag while the realm reports our flag carried (ownFlagState == 2). Our
    -- carrier holds near home instead of pressing a capture that cannot count;
    -- everyone else but the defender goes for the enemy carrier.
    local allyCarrying = carrying
    if not allyCarrying then
        for _, guid in ipairs(sorted_keys(type(enc.players) == "table" and enc.players or {})) do
            if living(enc.players[guid]) and carriers[guid] == true then allyCarrying = true break end
        end
    end
    local inStandoff = allyCarrying and ourFlagCarried
    -- Only hunters and attackers marked `raider` join; the other attackers keep
    -- going for the enemy flag. Live 14 Dec match 10: every Horde attacker
    -- hunted into the Alliance base (69 deaths), nobody took their flag, 0-3.
    local hunter = (role == "hunter" or (ourFlagCarried and p.raider == true and role ~= "defender" and role ~= "escort")) and not carrying
    local hunting = hunter and nearest ~= nil and nearest.carrier == true
    local raiding = hunter and not hunting and ourFlagCarried and type(p.enemyBase) == "table"

    -- Melee (goal param melee): auto-attack is the realm's swing; Lua picks the
    -- victim (our flag's carrier first, else the nearest), closes in and presses.
    if p.melee == true and not carrying and nearest and nearest.distance <= num(p.meleeChaseYards, 40) and
        not (defending and (range(guard, nearest.unit) or math.huge) > guardYards) then
        local swinging, victim = melee_state(context, d, now, p)
        local meleeYards = num(p.meleeYards, 4)
        -- An unconfirmed start is pressed again after meleeAgainSeconds (2), not
        -- pressAgainSeconds (8): live 14 Dec 18:51-00:12 the four melee bodies
        -- spent 34-52 min each standing in starting_melee, p90 episode 8-18 s.
        local meleeAgain = num(p.meleeAgainSeconds, t.meleeAgainSeconds)
        if swinging and victim ~= nearest.guid then
            local old = type(enc.hostilePlayers) == "table" and enc.hostilePlayers[victim]
            local oldRange = living(old) and range(me, old)
            if not oldRange or oldRange > meleeYards * 2 then
                if d.meleeStopAt and now - d.meleeStopAt < meleeAgain then return tasks.await(context, "switching_melee_target") end
                if not d.lease then d.meleeStopAt = now end
                return hands_free("melee", {sessionId = enc.sessionId, selfGuid = enc.selfGuid, targetGuid = victim,
                    visitId = enc.visitId, stop = true}, "switching_melee_target")
            end
        elseif nearest.distance > meleeYards then
            return walk(lead(nearest.guid, nearest.unit), swinging and "chasing_melee_target" or "closing_for_melee")
        elseif not swinging then
            if d.meleeAt and now - d.meleeAt < meleeAgain then return tasks.await(context, "starting_melee") end
            if not d.lease then d.meleeAt = now end
            return hands_free("melee", {sessionId = enc.sessionId, selfGuid = enc.selfGuid, targetGuid = nearest.guid,
                visitId = enc.visitId}, "starting_melee")
        else
            if d.lease then return press("unlease", {owner = "exploration", token = d.lease.token}, "meleeing") end
            return tasks.await(context, "meleeing")
        end
    end
    -- Standoff convergence (Grommash brief, 14 Dec): with both flags out, every body
    -- that is not carrying and not defending goes for the enemy carrier -- the one
    -- holding our flag -- ahead of other enemies. Peel (749) still comes first: a body
    -- that already ranks a peel enemy over the carrier keeps peeling. With the enemy
    -- carrier unobserved, push to the enemy base where carriers hold. standoffChaseYards
    -- 0 turns this off; unset chases from any distance.
    local standoffChaseYards = num(p.standoffChaseYards, t.standoffChaseYards)
    if inStandoff and not carrying and role ~= "defender" and standoffChaseYards ~= 0
        and not (nearest ~= nil and nearest.tier == 0) then
        local enemyCarrier
        for _, guid in ipairs(sorted_keys(type(enc.hostilePlayers) == "table" and enc.hostilePlayers or {})) do
            local enemy = enc.hostilePlayers[guid]
            if living(enemy) and carriers[guid] == true then
                local dist = range(me, enemy)
                if dist and (not standoffChaseYards or dist <= standoffChaseYards) then
                    enemyCarrier = enemy break
                end
            end
        end
        if enemyCarrier then return walk(enemyCarrier, "converging_on_enemy_carrier") end
        if type(p.enemyBase) == "table" then
            local base = {positionKnown = true, x = p.enemyBase.x, y = p.enemyBase.y, z = p.enemyBase.z}
            if (range(me, base) or 0) > num(p.useYards, t.useYards) * 3 then return walk(base, "converging_enemy_base") end
        end
    end
    if me.inCombat == true and not carrying and not grab and not flagNear and not escortee and not defending and not hunting and not raiding then
        -- Aggression (Joel's lean, 14 Dec): an attacker in combat with a
        -- visible enemy within aggressionYards closes on it instead of waiting
        -- out the fight. Grommash match 17: 28% of living time was this wait,
        -- and out of combat the same close already happens above.
        local closeGuid, closeEnemy, closeD
        for _, guid in ipairs(sorted_keys(type(enc.hostilePlayers) == "table" and enc.hostilePlayers or {})) do
            local enemy = enc.hostilePlayers[guid]
            local distance = living(enemy) and range(me, enemy)
            if distance and distance <= num(p.aggressionYards, t.aggressionYards) and (not closeD or distance < closeD) then
                closeGuid, closeEnemy, closeD = guid, enemy, distance
            end
        end
        if closeEnemy then
            return walk(lead(closeGuid, closeEnemy), carriers[closeGuid] and "chasing_flag_carrier" or "closing_on_enemy")
        end
        -- Nothing that near: keep going (objective, then the nearest enemy)
        -- rather than standing (Grommash PR 732).
    end
    local goals = {}
    if returner then goals[1] = {"ownFlagDropped", "returning_own_flag"} end
    if not carrying and not defending and not escortee and not hunting and not raiding then
        goals[#goals + 1] = {"enemyFlagDropped", "taking_dropped_enemy_flag"}
        goals[#goals + 1] = {"enemyFlagStand", "taking_enemy_flag"}
    end
    for _, goal in ipairs(goals) do
        local object = first_object(context.observations[goal[1]])
        if object then
            local distance = range(me, object)
            if distance and distance <= num(p.useYards, t.useYards) then
                d.used = d.used or {}
                local key = tostring(object.guid)
                if d.used.guid == key and now - d.used.at < again then return tasks.await(context, goal[2]) end
                if not d.lease then d.used = {guid = key, at = now} end -- only the press itself counts
                return hands_free("use", {sessionId = enc.sessionId, selfGuid = enc.selfGuid, objectGuid = object.guid,
                    requestId = context.state.goal.id .. ":use:" .. tostring(d.matchPresses + 1)}, goal[2])
            end
            return walk(object, goal[2])
        end
    end
    if carrying and type(p.capturePoint) == "table" then
        if inStandoff then
            -- Standoff: our flag is out, so a capture cannot count. Hold near home
            -- (or the goal's standoffHoldPoint) and stop there -- no travel once
            -- arrived. The emergency and chase presses above still answer attackers.
            -- When our flag is back, inStandoff clears and the capture path resumes.
            local hold = type(p.standoffHoldPoint) == "table"
                and {positionKnown = true, x = p.standoffHoldPoint.x, y = p.standoffHoldPoint.y, z = p.standoffHoldPoint.z}
                or {positionKnown = true, x = p.capturePoint.x, y = p.capturePoint.y, z = p.capturePoint.z}
            if (range(me, hold) or 0) > num(p.standoffHoldYards, t.standoffHoldYards) then
                return walk(hold, "holding_in_standoff")
            end
            if d.lease then return press("unlease", {owner = "exploration", token = d.lease.token}, "holding_in_standoff") end
            return tasks.await(context, "holding_in_standoff")
        end
        local point = {positionKnown = true, x = p.capturePoint.x, y = p.capturePoint.y, z = p.capturePoint.z}
        local atPoint = (range(me, point) or 0) <= num(p.useYards, t.useYards)
        -- Our flag away from home: the capture cannot count, so keep moving
        -- around the base (the cast block above still answers attackers).
        local ownAway = p.ownFlagState ~= nil and num(states[tostring(p.ownFlagState)], 1) ~= 1
        if ownAway and atPoint and d.captureAt and now - d.captureAt < again then
            local spot = patrol_point(point)
            if (range(me, spot) or 0) > num(p.useYards, t.useYards) then return walk(spot, "holding_flag_waiting_for_ours") end
        end
        if not atPoint then return walk(point, "carrying_flag_home") end
        -- The capture is the realm's answer to an area-trigger notice. Whether
        -- our own flag is home, and so whether it counts, is the realm's call.
        if num(p.captureTrigger) == nil then return tasks.await(context, "at_capture_point_no_trigger_in_goal") end
        if d.captureAt and now - d.captureAt < again then return tasks.await(context, "capturing_flag") end
        if not d.lease then d.captureAt = now end
        return hands_free("capture", {sessionId = enc.sessionId, selfGuid = enc.selfGuid, triggerId = p.captureTrigger,
            requestId = context.state.goal.id .. ":capture:" .. tostring(d.matchPresses + 1)}, "capturing_flag")
    end
    -- A far carrier sits in its guarded base: go in together. Gather at the
    -- rally point until `raidGroup` (3) of us stand within 30 yards, or for at
    -- most `gatherSeconds` (20) from this body's first gathering tick; then go
    -- with whoever is there. Once gone, stay committed while our flag is
    -- carried and this body lives (no walking back out after a loss).
    if not (raiding or hunting) or not living(me) then d.gatherSince, d.raidCommitted = nil, nil end
    if (raiding or hunting and nearest.distance > num(p.raidFarYards, 60)) and type(p.rallyPoint) == "table" and not d.raidCommitted then
        local group = 1
        for _, guid in ipairs(sorted_keys(type(enc.players) == "table" and enc.players or {})) do
            local ally = enc.players[guid]
            if guid ~= selfGuid and living(ally) and (range(me, ally) or math.huge) <= 30 then group = group + 1 end
        end
        d.gatherSince = d.gatherSince or now
        if group < num(p.raidGroup, 3) and now - d.gatherSince < num(p.gatherSeconds, 20) then
            local rally = {positionKnown = true, x = p.rallyPoint.x, y = p.rallyPoint.y, z = p.rallyPoint.z}
            if (range(me, rally) or 0) > num(p.useYards, t.useYards) * 3 then return walk(rally, "gathering_raid") end
            return tasks.await(context, "gathering_raid")
        end
        d.raidCommitted = true
    end
    if hunting then return walk(lead(nearest.guid, nearest.unit), "hunting_flag_carrier") end
    if raiding then
        local base = {positionKnown = true, x = p.enemyBase.x, y = p.enemyBase.y, z = p.enemyBase.z}
        if (range(me, base) or 0) > num(p.useYards, t.useYards) * 3 then return walk(base, "raiding_enemy_base") end
    end
    if escortee then
        if (range(me, escortee) or 0) > num(p.escortYards, 12) then return walk(escortee, "escorting_carrier") end
        if nearest and (range(escortee, nearest.unit) or math.huge) <= num(p.escortEngageYards, 30) then
            return walk(lead(nearest.guid, nearest.unit), "defending_carrier")
        end
        return tasks.await(context, "escorting_carrier")
    end
    if defending then
        if nearest and (range(guard, nearest.unit) or math.huge) <= guardYards then
            return walk(lead(nearest.guid, nearest.unit), nearest.carrier and "chasing_flag_carrier" or "defending_flag_room")
        end
        local spot = patrol_point(guard)
        if (range(me, spot) or 0) > num(p.useYards, t.useYards) * 3 then
            return walk(spot, spot == guard and "returning_to_guard" or "patrolling_flag_room")
        end
        if d.lease then return press("unlease", {owner = "exploration", token = d.lease.token}, "guarding_flag_room") end
        return tasks.await(context, "guarding_flag_room")
    end
    if nearest then return walk(lead(nearest.guid, nearest.unit), nearest.carrier and "chasing_flag_carrier" or "closing_on_enemy") end
    -- Nothing in sight and no objective of our own: join our living carrier,
    -- else push into the enemy half. The rally point is the last fallback.
    for _, guid in ipairs(sorted_keys(carriers)) do
        local ally = type(enc.players) == "table" and enc.players[guid]
        if guid ~= selfGuid and living(ally) and (range(me, ally) or 0) > num(p.escortYards, 12) then
            return walk(ally, "joining_carrier")
        end
    end
    if type(p.enemyBase) == "table" then
        local base = {positionKnown = true, x = p.enemyBase.x, y = p.enemyBase.y, z = p.enemyBase.z}
        if (range(me, base) or 0) > num(p.useYards, t.useYards) * 3 then return walk(base, "pushing_enemy_half") end
    end
    if type(p.rallyPoint) == "table" then
        local point = {positionKnown = true, x = p.rallyPoint.x, y = p.rallyPoint.y, z = p.rallyPoint.z}
        if (range(me, point) or 0) > num(p.useYards, t.useYards) then return walk(point, "moving_to_rally_point") end
    end
    if d.lease then return press("unlease", {owner = "exploration", token = d.lease.token}, "in_match") end
    return tasks.await(context, "in_match")
end

local function handler(context, frame)
    local p, t = context.state.goal.params or {}, M.tuning
    local bg, now = context.observations.bg, context.state.now
    if type(bg) ~= "table" or type(bg.sessionId) ~= "string" or not number(now) then
        return tasks.await(context, "battleground_observation_missing")
    end
    local bgTypeId = number(p.bgTypeId) and p.bgTypeId or t.bgTypeId
    local again = number(p.pressAgainSeconds) and p.pressAgainSeconds or t.pressAgainSeconds
    local backoff = number(p.refusalBackoffSeconds) and p.refusalBackoffSeconds or t.refusalBackoffSeconds
    local requeue = t.requeue
    if p.requeue ~= nil then requeue = p.requeue == true end
    local d = frame.data
    d.matches, d.presses = d.matches or 0, d.presses or 0
    local slot, index = slot_for(bg, bgTypeId)
    local status = slot and slot.status

    if frame.waiting then
        -- An unconfirmed write is never replayed. It is retired only by the
        -- realm state it was meant to cause; otherwise the task stays blocked.
        if #(context.state.pending or {}) > 0 then
            if d.pressKind == "queue" and status then
                return tasks.resolve(context, frame, "bg", "slots." .. tostring(index) .. ".status", status, "queue_slot_observed")
            elseif d.pressKind == "port" and status == "IN_PROGRESS" then
                return tasks.resolve(context, frame, "bg", "slots." .. tostring(index) .. ".status", status, "match_entry_observed")
            end
            local enc = context.observations.enc
            if d.matchPress and type(enc) == "table" and type(enc.sessionId) == "string" then
                -- A match press whose reply was an error or never came is not
                -- replayed. Its record keeps that outcome; the fight goes on
                -- with new presses of their own identity.
                d.matchPress = nil
                return tasks.resolve(context, frame, "enc", "sessionId", enc.sessionId, "outcome_unknown_not_replayed")
            end
            return tasks.await(context, "blocked_on_ambiguous_call")
        end
        local reply, out = tasks.call(context, frame, frame.waiting.method)
        if out then return out end
        d.lastWritten = reply.transportWritten == true
        d.reply = reply
    end

    local function press(kind, params, phase)
        d.pressKind, d.pressAt, d.presses = kind, now, d.presses + 1
        params.sessionId = bg.sessionId
        params.operationId = context.state.goal.id .. ":" .. kind .. ":" .. tostring(d.presses)
        local _, out = tasks.call(context, frame, methods[kind], params, phase)
        return out
    end
    local waited = d.pressAt and now - d.pressAt or again

    if not status then
        if d.inMatch then
            d.inMatch, d.pressKind, d.matches = nil, nil, d.matches + 1
        end
        if d.matches > 0 and (not requeue or number(p.maxMatches) and d.matches >= p.maxMatches) then
            tasks.pop(context, {status = "battleground_cycle_complete", matches = d.matches})
            return {memory = context.memory, phase = "battleground_cycle_complete", done = true}
        end
        local joined = bg.lastJoinResult
        if d.pressKind == "queue" and type(joined) == "table" and joined.known == true and
           joined.observedRevision ~= d.joinBaseline and (joined.result or 0) <= 0 then
            d.joinBaseline, d.refusal, d.backoffUntil = joined.observedRevision, joined.result or 0, now + backoff
        end
        if d.backoffUntil and now < d.backoffUntil then return tasks.await(context, "queue_refused_backing_off") end
        if d.pressKind == "queue" and waited < again then return tasks.await(context, "waiting_for_queue_slot") end
        d.joinBaseline = type(bg.lastJoinResult) == "table" and bg.lastJoinResult.observedRevision or nil
        return press("queue", {bgTypeId = bgTypeId}, "queueing")
    end
    d.refusal, d.backoffUntil = nil, nil
    if status == "WAIT_QUEUE" then
        d.pressKind = nil
        return tasks.await(context, "in_queue")
    elseif status == "WAIT_JOIN" then
        if d.pressKind == "port" and waited < again then return tasks.await(context, "entering_match") end
        return press("port", {bgTypeId = bgTypeId, arenaType = slot.arenaType or 0, enter = true}, "accepting_invitation")
    elseif status == "IN_PROGRESS" then
        local board = bg.scoreboard
        if not d.inMatch then
            d.inMatch, d.pressKind = true, nil
            -- A runner that arrives in a match already running (a restart) can
            -- still see the previous match's ended board; it ends nothing here.
            -- Live 13 Dec 23:26: 30 fresh runners left match 5 and got Deserter.
            if type(board) == "table" and board.ended == true and d.leftBoard == nil then d.leftBoard = board.observedRevision end
        end
        -- A scoreboard kept from the previous match must not end this one.
        if type(board) == "table" and board.known == true and board.ended == true and
           board.observedRevision ~= d.leftBoard then
            if d.pressKind == "leave" and waited < again then return tasks.await(context, "leaving_finished_match") end
            d.endedBoard = board.observedRevision
            return press("leave", {bgTypeId = bgTypeId}, "leaving_finished_match")
        end
        if type(context.observations.enc) == "table" then
            return match(context, frame, d, context.observations.enc, bg, now, p, t)
        end
        return tasks.await(context, "in_match")
    end
    return tasks.await(context, "leaving_match")
end

M.handler = handler
function M.decide(state)
    local stack = (state.memory or {}).stack
    local frame = stack and stack[#stack]
    -- Remember which finished scoreboard was already acted on once its slot is gone.
    if frame and frame.data and frame.data.endedBoard and not frame.data.inMatch then
        frame.data.leftBoard, frame.data.endedBoard = frame.data.endedBoard, nil
    end
    return tasks.run(state, {battleground_cycle = handler}, "battleground_cycle")
end
return M
