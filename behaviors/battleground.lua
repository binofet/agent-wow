-- Battleground lifecycle for one body: queue, accept the invitation, notice
-- the end of the match, leave, and queue again. With an `enc` observation in
-- the goal it also plays the match: flags, the graveyard, where to walk and
-- which enemy to fight. All combat -- every heal, damage press, swing, control
-- break, buff and the approach to an enemy -- belongs to the body's attached
-- encounter session with the shared class library (the dungeon and questing
-- combat): this policy hands it the chosen enemy with an `engage` command. Every press here is this policy's own decision: the
-- harness transmits it and the realm answers through buddy-battleground.state.
-- A written packet is never treated as a queue slot or an entered match.
local M = {tuning = {
    bgTypeId = 2,               -- Warsong Gulch
    requeue = true,
    pressAgainSeconds = 8,      -- no observed effect yet: press again as a new operation
    refusalBackoffSeconds = 20, -- the realm refused the queue (for example Deserter)
    directYards = 25,           -- walk straight to a target this near; farther ones go along goal.route
    onRouteYards = 8,           -- this near a route point counts as standing on it
    walkAgainSeconds = 4,       -- pause before asking the planner again for a destination it just refused
    supportSeconds = 12,        -- give a moving healer time to reach a patient, then replan the current leg
    defenderQuietSeconds = 60,  -- a defender with no threat to its flag room this long goes out to intercept
    sortieSeconds = 90,         -- how long that sortie lasts before it walks back to guard
    useYards = 4,               -- close enough to press a flag
    guideAgainSeconds = 10,     -- existing fallback when no wave time has been witnessed
    aggressionYards = 40,       -- in combat, close on a visible enemy this near instead of waiting
    engageYards = 30,           -- an enemy this near is handed to the encounter session to fight
    leashYards = 45,            -- once handed over, it is fought until it dies or is this far (or unseen)
    leashSeconds = 15,          -- ...but beyond engageYards for this long, it is let go (unreachable or kiting)
    meleeYards = 4,             -- while pursuing a carrier, answer an attacker this close
    carrierFightYards = 8,      -- a carrier fights an enemy attacking it this near (it cannot outrun it)
    hateEnabled = true,         -- one local grudge opportunity per streak of three personal deaths
    hatePercent = 70,
    hateUrgentPercent = 15,     -- flags, guard duty and immediate defense usually win
    hateYards = 12,
    hateSeconds = 4,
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
    unlease = "buddy-actions.release_interaction", position = "buddy-actions.status", event = "session.send_event",
}
local FLAG_AURAS = {[23333] = true, [23335] = true}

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

-- Which enemy to fight: the battleground's own choice. Tier 0 an enemy on our
-- carrier near it (peel), 1 the enemy carrier, 2 an enemy healer, 3 the rest;
-- within a tier the weakest. `best` is the choice within engageYards, handed to
-- the encounter session; `nearest` (lowest tier, then nearest) is where to walk.
local function choose_enemy(enc, me, p, carriers, t)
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
            if distance <= num(p.engageYards, t.engageYards) then
                local score = tier * 10 + (fraction(enemy) or 1)
                if not best or score < best.score then
                    best = {guid = guid, unit = enemy, score = score, carrier = carrier, distance = distance, tier = tier}
                end
            end
        end
    end
    return best, nearest
end

-- Both a carrier and a pursuer can be pinned by a nearby attacker. Use
-- observed selection and distance, independent of the ordinary target ranking.
local function nearest_attacker(enc, me, yards)
    local onMe
    for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
        local enemy = enc.hostilePlayers[guid]
        local distance = living(enemy) and range(me, enemy)
        if distance and distance <= yards and
           enemy.selectedTargetGuid ~= nil and tostring(enemy.selectedTargetGuid) == tostring(enc.selfGuid) and
           (not onMe or distance < onMe.distance) then
            onMe = {guid = guid, unit = enemy, distance = distance}
        end
    end
    return onMe
end

-- Only the body's own death epoch and personal kill receipts count. Snapshot
-- repeats, assists, damage totals and another player's kill cannot add a death.
local function observe_hate(d, enc, me, bg, r, p, t)
    local visit, self = num(enc.visitId, 0), tostring(enc.selfGuid)
    if not t.hateEnabled or p.hateEnabled == false or enc.mapId ~= 489 or bg.sessionId ~= enc.sessionId or
       visit <= 0 or num(r.combatVisitId) ~= visit then
        d.hate = nil
        return
    end
    local epoch, kills = num(r.deathEpoch, 0), num(r.personalKillRevision, 0)
    local h = d.hate
    if not h or h.session ~= enc.sessionId or h.self ~= self or h.visit ~= visit then
        -- Establish a baseline. A retained receipt on entry is not a new death.
        d.hate = {session = enc.sessionId, self = self, visit = visit, epoch = epoch, kills = kills, streak = 0}
        return
    end
    if epoch < h.epoch or kills < h.kills then
        h.streak, h.killer, h.state = 0, nil, "stale"
        return
    end
    local source = tostring(r.deathOverkillSourceGuid)
    if kills > h.kills then
        local target = tostring(r.personalKillTargetGuid)
        local gap = kills > h.kills + 1 or num(target, 0) <= 0
        h.kills = kills
        -- The latest receipts cannot order a trade between polls. Consume
        -- both, including a gap that could hide a credit for this opponent.
        if gap or (epoch > h.epoch and target == source) then
            h.epoch, h.streak, h.killer, h.state = epoch, 0, nil, gap and "kill_gap" or "trade"
            return
        end
        if target == h.killer then
            h.streak, h.killer, h.state = 0, nil, "avenged"
        end
    end
    if epoch == h.epoch then return end
    local guid = num(source, 0)
    local consecutive = epoch == h.epoch + 1 and source == h.killer
    h.epoch = epoch
    if me.alive ~= false or me.aliveKnown ~= true or guid <= 0 or guid >= 2^48 or source == self then
        h.streak, h.killer, h.state = 0, nil, "unattributed"
    elseif consecutive and h.streak >= 3 then
        h.state = "spent" -- no endless fresh grudges on a fourth or fifth death
    else
        h.killer, h.streak = source, consecutive and h.streak + 1 or 1
        h.state, h.draw = h.streak == 3 and "armed" or "counting", nil
    end
end

local function local_nemesis(h, enc, me, p, t, now, urgent, carriers)
    if not h or (h.state ~= "armed" and h.state ~= "playing") then return end
    local u = type(enc.hostilePlayers) == "table" and enc.hostilePlayers[h.killer]
    local distance = living(me) and living(u) and range(me, u)
    if not distance or me.positionInferred or tostring(u.guid) ~= h.killer or not u.aliveKnown or not u.healthKnown or
       not u.mapKnown or u.mapId ~= enc.mapId or u.positionInferred or not u.positionAgeKnown or
       num(u.positionAgeMs, 0) > 3000 or distance > math.min(num(p.hateYards, t.hateYards), num(p.engageYards, t.engageYards)) then
        if h.draw then h.state = "lost_sight" end
        return
    end
    if not h.draw then
        for _ in pairs(carriers) do urgent = true break end
        urgent = urgent or nearest_attacker(enc, me, num(p.meleeYards, t.meleeYards)) ~= nil
        local chance = urgent and num(p.hateUrgentPercent, t.hateUrgentPercent) or num(p.hatePercent, t.hatePercent)
        -- One deterministic sample at first contact. Store the result before
        -- releasing movement, so a lease handoff or reload cannot reroll it.
        local seed = (math.floor(now) + num(h.self, 0) % 65521 * 317 +
                      num(h.killer) % 65521 * 997 + h.visit + h.epoch) % 2147483647
        local roll = seed * 48271 % 2147483647 % 100
        h.draw = {at = now, roll = roll, percent = chance, urgent = urgent}
        h.state = roll < chance and "playing" or "declined"
    end
    if h.state == "playing" then
        if now >= h.draw.at and now - h.draw.at < math.min(6, num(p.hateSeconds, t.hateSeconds)) then
            return u
        end
        h.state = "handback"
    end
end

-- task-stack supplies callRejected only for a confirmed pre-write refusal.
local precondition = "rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = "
local tooFar = "rpc_rejected(-32000): rpc error: code = InvalidArgument desc = exploration destination must be within200yards"

local function same_point(a, b)
    return math.abs(a.x - num(b.x, 0)) < 1 and math.abs(a.y - num(b.y, 0)) < 1 and math.abs(a.z - num(b.z, 0)) < 1
end

-- The existing match projection includes healing but not the interaction
-- token. Actions cannot report a ready caster while ANY interaction owns
-- this body. Busy is ambiguous (including our own perfectly valid lease).
local function shared_healing(body, enc)
    local h = enc.healing
    if enc.mapId == 489 and num(enc.visitId, 0) > 0 and body and body.sessionId == enc.sessionId
        and tostring(body.selfGuid) == tostring(enc.selfGuid) and type(h) == "table" and h.hostOwned == true
        and h.sessionId == enc.sessionId and type(h.caster) == "table" and tostring(h.caster.guid) == tostring(enc.selfGuid) then
        return h
    end
end

-- Revisions and identities are decimal uint64 strings. Do not round adjacent
-- revisions through a Lua number when excluding a previous death's sample.
local function positive_id(v)
    if type(v) ~= "string" or #v == 0 or #v > 20 or byte_at(v, 1) == 48 or
        (#v == 20 and v > "18446744073709551615") then return false end
    for i = 1, #v do
        local b = byte_at(v, i)
        if b < 48 or b > 57 then return false end
    end
    return true
end

local function newer(a, b)
    return #a > #b or (#a == #b and a > b)
end

-- A guide time describes the next resurrection wave, never queue acceptance.
-- Only use a sample newer than our first request in this exact ghost context.
local function awaiting_wave(request, bg, now)
    local timer = bg.spiritHealer
    if type(timer) ~= "table" or timer.known ~= true or timer.guideGuid ~= request.guide or
        not positive_id(request.guide) or not positive_id(request.baseline) or
        not positive_id(bg.revision) or not positive_id(timer.observedRevision) or
        not newer(timer.observedRevision, request.baseline) or newer(timer.observedRevision, bg.revision) then
        return false
    end
    local duration, age = timer.nextResurrectMs, num(timer.ageMs)
    if not number(duration) or duration % 1 ~= 0 or duration <= 0 or duration > 4294967295 or
        not age or age % 1 ~= 0 or age < 0 or age >= duration or age > (now - request.at) * 1000 then
        return false
    end
    local wave = request.wave
    if not wave then
        request.wave = {revision = timer.observedRevision, duration = duration, age = age,
                        observedAt = now, remaining = duration - age}
        return true
    end
    -- A frozen sample cannot keep a ghost waiting beyond the observed wave.
    local elapsed = (now - wave.observedAt) * 1000
    if wave.revision ~= timer.observedRevision or wave.duration ~= duration or age < wave.age or
        elapsed < 0 or elapsed >= wave.remaining then return false end
    wave.remaining = math.min(duration - age, wave.remaining - elapsed)
    wave.age, wave.observedAt = age, now
    return true
end

-- The actuator takes its session from bg. Neither wait can borrow a request
-- across a disagreement with the encounter or the runner's bound body.
local function guide_context(body, enc, bg)
    return type(body) == "table" and type(enc) == "table" and type(enc.recovery) == "table" and
        body.sessionId == enc.sessionId and enc.sessionId == bg.sessionId and bg.sessionId ~= "" and
        body.selfGuid == enc.selfGuid and positive_id(enc.selfGuid) and enc.mapId == 489 and
        positive_id(enc.visitId) and positive_id(enc.recovery.deathEpoch) and
        (enc.recovery.combatVisitId == nil or enc.recovery.combatVisitId == enc.visitId)
end

local function match(context, frame, d, enc, bg, now, p, t)
    local route = type(p.route) == "table" and p.route or {}
    local reply, kind = d.reply, d.matchPress
    d.reply, d.matchPress = nil, nil
    local rejection = type(reply) == "table" and reply.callRejected or nil
    local healing = shared_healing(context.state.body, enc)
    local lost, freshLease = false, false
    if kind == "lease" then
        if type(reply) == "table" and type(reply.token) == "string" and reply.token ~= "" then
            freshLease = not d.lease
            d.lease = {token = reply.token, at = now}
            d.leaseRefusedAt = nil
        elseif d.lease and rejection == precondition .. "interaction lease expired; acquire a new lease" then
            lost = true
        else
            if rejection == precondition .. "another interaction is active"
                or rejection == precondition .. "expired interaction awaits movement stop" then d.lease = nil end
            if d.lease and rejection then d.lease.check = "needed" end
            d.leaseRefusedAt = now
        end
    elseif kind == "travel" then
        d.travel = {reason = rejection or type(reply) == "table" and reply.reason or "no_reply", at = now, to = d.travelTo}
        local navigationUnavailable = d.travel.reason == "exploration_navigation_unavailable"
        -- TravelTo can also refuse while a previous approach is finishing.
        -- Check ownership by renewing only if this tick still chooses to walk.
        if d.lease and rejection == precondition .. "exclusive owned exploration lease is required" then
            d.lease.check = healing and "inspect" or "needed"
        elseif d.travelTo and d.travelFrom and (rejection == tooFar or d.detour and navigationUnavailable) then
            -- TravelTo checks its own position before planning. Ask for that
            -- position on the held lease if we still want to walk this tick.
            -- Bound the history to route points and the last off-route goal,
            -- even when a moving carrier gives us a new aim every tick.
            d.detour = d.detour or {origin = d.travelFrom, refused = {}}
            local key = "target"
            for i, r in ipairs(route) do
                if same_point(d.travelTo, r) then key = tostring(i) break end
            end
            local r = d.travelTo
            d.detour.refused[key] = {x = r.x, y = r.y, z = r.z, transient = navigationUnavailable}
            if d.lease and rejection == tooFar then d.lease.check = "needed" end
        end
    elseif kind == "position" and d.lease and d.lease.check == "inspect" then
        -- An exploration owner alone cannot authenticate our token. Renew
        -- it in that case. A missing or foreign read proves nothing.
        d.lease.check = "needed"
        if reply and reply.sessionId == enc.sessionId and tostring(reply.selfGuid) == tostring(enc.selfGuid) then
            if (reply.interactionOwner or "") == "" then lost = true
            elseif reply.interactionOwner ~= "exploration" then d.lease, d.leaseRefusedAt = nil, now end
        end
    elseif kind == "unlease" and reply then
        d.lease, d.walk = nil, nil
    end
    if d.lease and now - d.lease.at > 30 then d.lease = nil end -- the native lease has expired by itself
    local selfGuid = tostring(enc.selfGuid)
    if d.walk and type(enc.sessionId) == "string" and enc.selfGuid and num(enc.visitId, 0) > 0
        and (d.walk.session ~= enc.sessionId or d.walk.self ~= selfGuid or d.walk.visit ~= enc.visitId) then
        -- A visit change ends a support handoff, but doesn't by itself prove
        -- that the ordinary (non-idle) exploration lease was released.
        d.walk = nil
    end
    if lost or d.lease and healing and healing.caster.ready == true then
        -- Never travel, renew or release with an observed lost token.
        d.lease, d.leaseRefusedAt = nil, nil
        if d.walk and healing then
            d.walk.lostAt, d.walk.progressAt = now, now
        end
    end
    local me = type(enc.players) == "table" and enc.players[selfGuid]
    if type(me) ~= "table" or type(enc.sessionId) ~= "string" then
        d.guideRequest = nil
        return tasks.await(context, "match_self_unobserved")
    end
    local supporting = healing and (me.casting or #(healing.patients or {}) > 0 and #(healing.spells or {}) > 0)
    if me.alive == false and d.walk then d.walk.lostAt = nil end
    -- Refusals belong to this position and visit. Handing back a lease or
    -- receiving a planner refusal does not mean the body has moved.
    local origin = d.detour and d.detour.origin
    if origin and (origin.visit ~= enc.visitId or origin.session ~= enc.sessionId or me.alive == false or
        origin.combat ~= (me.inCombat == true) or me.positionKnown and not same_point(origin, me)) then
        d.detour = nil
    end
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
    local function walk(point, phase, moveInCombat)
        local here = {positionKnown = me.positionKnown, x = me.x, y = me.y, z = me.z}
        local distance = range(here, point)
        if not distance then
            -- Feared: the server holds the body, so there is no own position to
            -- walk from. The encounter session presses the shared control break;
            -- this policy waits under an honest phase.
            if is_feared(me) then return tasks.await(context, "feared") end
            return tasks.await(context, "own_position_unobserved")
        end
        if d.leaseRefusedAt and now - d.leaseRefusedAt < 2 then return tasks.await(context, "movement_lease_refused") end
        -- A fresh acquisition stopped the body. Motion or casting already
        -- resumed under support? Inspect once, including on a busy caster.
        if d.lease and freshLease and supporting and (me.casting or me.movementKnown and me.moving) then
            d.lease.check = "inspect"
        end
        if d.lease and d.lease.check == "inspect" then
            return press("position", {}, "checking_movement_owner")
        end
        -- An uncertain check cannot justify reusing the token or replaying the
        -- renewal. The lease expires above; combat can still take over now.
        if d.lease and d.lease.check == "pending" or d.uncertainLeaseAt and now - d.uncertainLeaseAt <= 30 then
            return tasks.await(context, "movement_lease_unconfirmed")
        end
        d.uncertainLeaseAt = nil
        if d.lease and (d.lease.check == "needed" or now - d.lease.at > 20) then
            -- Renew the held lease in place (same owner and token) instead of
            -- releasing it: a release stops the body, and on a loaded machine
            -- each stop cost 10+ s (Grommash 14 Dec: flag runners averaged
            -- 0.8 yd/s against a run speed of 7).
            d.lease.check = "pending"
            return press("lease", {owner = "exploration", token = d.lease.token, leaseMs = 30000}, "renewing_movement")
        end
        -- Keep the last matching Actions position for this detour only.
        -- Flag use, capture and combat still require encounter observations.
        local detour, last = d.detour, d.travel
        local walkAgain = num(p.walkAgainSeconds, t.walkAgainSeconds)
        if detour then
            local state = kind == "lease" and reply and reply.state or
                (kind == "position" or kind == "travel" or kind == "unlease") and reply
            local pos = state and state.position
            if pos and pos.known and pos.mapKnown and pos.mapId == enc.mapId and not state.motionUnconfirmed
                and state.sessionId == enc.sessionId and tostring(state.selfGuid) == selfGuid then
                local previous = detour.position or kind == "position" and detour.origin
                if previous and not same_point(previous, pos) then detour.refused = {} end
                detour.position = {positionKnown = true, x = num(pos.x, 0), y = num(pos.y, 0), z = num(pos.z, 0)}
            end
            -- Try distinct legs while holding the lease. Once released, the
            -- planner can recover without a position change. Only a new
            -- position or context can invalidate the hard range refusal.
            if not d.lease and last and now - last.at >= walkAgain then
                for key, old in pairs(detour.refused) do
                    if old.transient then detour.refused[key] = nil end
                end
            end
            here = detour.position or here
            distance = range(here, point)
        end
        -- Never invent a point: the planner needs real ground. Far targets are
        -- reached along goal.route, whose neighbours are known to be walkable
        -- in both directions; near ones and routeless goals are walked to directly.
        local to = point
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
        if detour then
            -- Two runners pressed the same out-of-range waypoint 63 times.
            -- If the refreshed route still picks it, take the nearest other
            -- recorded step that closes on the current objective.
            local function leg_distances(r)
                local spot = {positionKnown = true, x = r.x, y = r.y, z = r.z}
                for _, old in pairs(detour.refused) do
                    if same_point(old, spot) then return nil end
                end
                local yards = range(here, spot)
                if yards <= 200 then return yards, range(spot, point) end
            end
            if not leg_distances(to) then
                local step, best
                for _, r in ipairs(route) do
                    local yards, remaining = leg_distances(r)
                    if yards and yards > num(p.onRouteYards, t.onRouteYards) and remaining < distance
                        and (not best or yards < best) then step, best = r, yards end
                end
                if step then
                    to = step
                elseif leg_distances(point) then
                    to = point
                elseif d.lease then
                    return press("unlease", {owner = "exploration", token = d.lease.token}, "replanning_out_of_range_walk")
                else
                    -- No known leg. Keep the body free for combat and check
                    -- Actions for a corrected position without reserving it.
                    return press("position", {}, "checking_route_position")
                end
            end
        end
        -- The planner refused this very destination a moment ago, in so many
        -- words. Asking again every tick changes nothing: ask again after a
        -- pause, or at once for any other destination. Any other answer, or
        -- none, is no refusal and the next press goes out as usual.
        if last and last.to and last.reason == "exploration_navigation_unavailable"
            and now - last.at < walkAgain
            and same_point(last.to, to) then
            return tasks.await(context, "walk_refused_waiting")
        end
        if not d.lease then
            local leg = d.walk
            -- A fresh AcquireInteraction writes STOP. Don't repeatedly stop
            -- the encounter session's approach or cast to seize the same leg.
            -- Flag use, defense and combat are chosen outside walk. A changed
            -- objective, no patient, or stalled support returns the leg sooner.
            if leg and leg.lostAt and leg.phase == phase and supporting and now >= leg.lostAt
                and now - leg.lostAt < t.supportSeconds then
                if me.movementKnown and me.moving and not me.positionInferred then
                    -- Small steps accumulate from the last credited pose.
                    if not leg.pos or (range(leg.pos, me) or 0) >= 1 then
                        if leg.pos then leg.progressAt = now end
                        leg.pos = {positionKnown = true, x = me.x, y = me.y, z = me.z}
                    end
                end
                if me.casting or now - leg.progressAt < walkAgain then
                    return tasks.await(context, "supporting_party")
                end
            end
            d.walk = {session = enc.sessionId, self = selfGuid, visit = enc.visitId, phase = phase}
            return press("lease", {owner = "exploration", leaseMs = 30000}, phase)
        end
        if d.walk then d.walk.phase = phase end
        d.travelFrom = {session = enc.sessionId, visit = enc.visitId, combat = me.inCombat == true,
            x = num(me.x, 0), y = num(me.y, 0), z = num(me.z, 0)}
        d.travelTo = {x = num(to.x, 0), y = num(to.y, 0), z = num(to.z, 0)}
        return press("travel", {token = d.lease.token, mapId = num(enc.mapId, 0), moveInCombat = moveInCombat,
            x = d.travelTo.x, y = d.travelTo.y, z = d.travelTo.z}, phase)
    end

    -- Dead: release once per death, then ask the graveyard spirit guide.
    local recovery = type(enc.recovery) == "table" and enc.recovery or {}
    observe_hate(d, enc, me, bg, recovery, p, t)
    -- The session already retires a pull on a visit change. An unscoped
    -- cancel for the previous opponent could cancel the new visit's pull.
    if d.engaged and d.engaged.selfish and
       (d.engaged.session ~= enc.sessionId or d.engaged.visit ~= tostring(enc.visitId)) then
        d.engaged = nil
    end
    if me.alive == false then
        d.gatherSince, d.raidCommitted = nil, nil -- a respawned raider gathers again
        d.sortieUntil, d.quietSince = nil, nil
        d.engaged = nil -- the session retires its engage at death; a revived body engages anew
        local ghost = math.floor(num(me.playerFlags, 0) / 16) % 2 == 1 or recovery.ghostObserved == true
        if not ghost then
            d.guideRequest = nil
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
        if not guide then
            d.guideRequest = nil
            return tasks.await(context, "ghost_no_spirit_guide_observed")
        end
        local aligned = guide_context(context.state.body, enc, bg)
        local request = aligned and d.guideRequest
        if request and request.session == enc.sessionId and request.self == enc.selfGuid and
            request.visit == enc.visitId and request.death == recovery.deathEpoch and request.guide == guide.guid then
            if recovery.combatVisitId == enc.visitId and awaiting_wave(request, bg, now) then
                return tasks.await(context, "observing_spirit_guide_countdown")
            end
            if not request.wave and now >= request.at and now - request.at < num(p.guideAgainSeconds, t.guideAgainSeconds) then
                return tasks.await(context, "waiting_for_spirit_guide_resurrection")
            end
        end
        -- Releasing a movement lease does not send a guide request.
        d.guideRequest = nil
        if aligned and not d.lease then
            -- An absent combat visit permits the original fallback only.
            d.guideRequest = {session = bg.sessionId, self = enc.selfGuid, visit = enc.visitId,
                              death = recovery.deathEpoch, guide = guide.guid, at = now,
                              baseline = recovery.combatVisitId == enc.visitId and bg.revision or nil}
        end
        return hands_free("guide", {sessionId = bg.sessionId, guideGuid = guide.guid,
            operationId = context.state.goal.id .. ":guide:" .. tostring(d.matchPresses + 1)}, "asking_spirit_guide")
    end
    d.guideRequest = nil

    -- Combat is the encounter session's: this policy only tells it which enemy
    -- to fight, with the encounter `engage` command (forced: a battleground
    -- does not wait for the party's readiness). The movement lease blocks the
    -- session's casts and approach, so it is handed back first. One engage per
    -- enemy: the session keeps it until the enemy dies, the body dies, or its
    -- session or visit changes, and each new engage supersedes (restarts) the
    -- session's pull. So it is sent again only for a new session or visit.
    -- (Live 16 Dec 20:23-20:50: an engage every 10 s and a drop at 30 yd gave
    -- 563-853 damage per player in 27 min and no deaths.)
    local function engage(target, phase)
        d.detour = nil
        if d.lease then
            return press("unlease", {owner = "exploration", token = d.lease.token}, "releasing_movement_for_combat")
        end
        local key = tostring(target.guid)
        local held, selfish = d.engaged, phase == "fighting_nemesis" or nil
        if held and held.guid == key and held.session == enc.sessionId and held.visit == tostring(enc.visitId) then
            held.selfish = selfish
            return tasks.await(context, phase)
        end
        d.engageSerial = (d.engageSerial or 0) + 1
        d.engaged = {guid = key, at = now, session = enc.sessionId, visit = tostring(enc.visitId), selfish = selfish,
                     id = "bg:" .. key .. ":" .. tostring(d.engageSerial) .. ":" .. tostring(math.floor(now))}
        return press("event", {kind = "command", value = {task = "engage", id = d.engaged.id, targetGuid = key,
                                                          force = true}}, phase)
    end
    -- Ending the hand-off: the session's engage is retired, not left to chase.
    local function disengage()
        if not d.engaged then return nil end
        d.engaged = nil
        return press("event", {kind = "command", value = {task = "engage", enabled = false}}, "ending_engagement")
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

    -- Decide whether we are guarding before choosing *or keeping* a fight.
    -- A sortie opens the whole field, but a threat or expiry must end that
    -- exception even while the encounter session is fighting a distant enemy.
    local role = p.role
    local guard = type(p.guardPoint) == "table" and {positionKnown = true, x = p.guardPoint.x, y = p.guardPoint.y, z = p.guardPoint.z} or nil
    local guardYards = num(p.guardYards, 40)
    local ownDropped = first_object(context.observations.ownFlagDropped)
    local states = type(bg.worldStates) == "table" and type(bg.worldStates.values) == "table" and bg.worldStates.values or {}
    local flagState = p.ownFlagState and num(states[tostring(p.ownFlagState)])
    local enemyFlagState = p.enemyFlagState and num(states[tostring(p.enemyFlagState)])
    local ourFlagCarried = flagState == 2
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
    -- A friendly carrier can be outside the local aura view.
    local inStandoff = ourFlagCarried and (allyCarrying or enemyFlagState == 2)

    -- Keep a defender with our carrier in a standoff. When only our flag
    -- is out, the defender can join the hunt. Do not abandon a dropped flag.
    local defenderHunt = role == "defender" and ourFlagCarried and not inStandoff and not ownDropped
    local raider = p.raider == true and role ~= "defender" and role ~= "escort"
    local hunter = not carrying and (role == "hunter" or defenderHunt or (ourFlagCarried and raider))

    local defending = role == "defender" and guard ~= nil and not carrying
    local wasOnSortie = d.sortieUntil ~= nil
    if defending then
        local duration = num(p.sortieSeconds, t.sortieSeconds)
        local threat = ourFlagCarried or flagState == 3 or ownDropped ~= nil
        for _, guid in ipairs(sorted_keys(enc.hostilePlayers)) do
            local u = enc.hostilePlayers[guid]
            if living(u) and (range(guard, u) or math.huge) <= guardYards then
                threat = true
                break
            end
        end
        if threat then
            d.sortieUntil, d.quietSince = nil, nil
        elseif wasOnSortie then
            -- A restored clock must not extend a sortie beyond its duration.
            if now < d.sortieUntil and d.sortieUntil - now <= duration then
                defending = false
            else
                d.sortieUntil, d.quietSince = nil, nil
            end
        elseif (range(me, guard) or math.huge) <= guardYards and me.inCombat ~= true then
            d.quietSince = math.min(d.quietSince or now, now)
            if now - d.quietSince >= num(p.defenderQuietSeconds, t.defenderQuietSeconds) then
                d.sortieUntil, d.quietSince = now + duration, nil
                defending = false
            end
        else
            d.quietSince = nil
        end
    else
        d.sortieUntil, d.quietSince = nil, nil
    end

    -- A carrier or dropped flag can be outside local aura and object range.
    local flagOut = ourFlagCarried or flagState == 3 or enemyFlagState == 2 or enemyFlagState == 3
    local nemesis = local_nemesis(d.hate, enc, me, p, t, now,
        flagNear or flagOut or ownDropped ~= nil or defending or allyCarrying, carriers)
    if nemesis then return engage(nemesis, "fighting_nemesis") end

    -- A flag carrier fights or runs, whatever wins (Joel, 16 Dec: "Fight to
    -- the death. Or run."). It leans home: it runs from anything it can
    -- outrun, and fights an enemy attacking it within carrierFightYards, which
    -- it cannot (live 13 Dec: carriers that stood in every brawl lost the flag).
    -- Holding still -- in a standoff or at home waiting for our flag -- it
    -- holds no movement lease, so the session answers its attackers there.
    -- Everyone else hands the chosen enemy within engageYards to the encounter
    -- session -- unless the enemy flag is near (the flag comes first), or this
    -- is a defender and the enemy is outside its guard area.
    local nearest, heldFar
    if carrying then
        local onMe = nearest_attacker(enc, me, num(p.carrierFightYards, t.carrierFightYards))
        if onMe then return engage(onMe, "carrier_fighting") end
    else
        local enemy
        enemy, nearest = choose_enemy(enc, me, p, carriers, t)
        if defenderHunt and nearest and nearest.carrier then defending = false end
        -- The enemy already handed over is fought to the end. Within
        -- engageYards it is kept here: only a peel or the enemy carrier in
        -- reach takes over (a healer in reach does not: heldTier 2 is any
        -- non-carrier). Beyond engageYards, up to leashYards and for at most
        -- leashSeconds, it is kept only where the objective rules allow (see
        -- heldFar below), so a decoy cannot pin a body while our carrier or
        -- our dropped flag needs it (Gazlowe, review of 960).
        -- The short selfish choice gets no sticky target or extra chase leash.
        local engagedGuid = d.engaged and not d.engaged.selfish and d.engaged.guid
        local held = engagedGuid and type(enc.hostilePlayers) == "table" and enc.hostilePlayers[engagedGuid]
        local heldDistance = living(held) and range(me, held)
        local leash, reach = num(p.leashYards, t.leashYards), num(p.engageYards, t.engageYards)
        -- The normal extra chase leash applies to fights started on guard.
        -- Do not let it keep a sortie target outside the room on recall.
        local guardLeash = guardYards + ((wasOnSortie or inStandoff) and 0 or leash - reach)
        if heldDistance and heldDistance <= leash and
           not (defending and (range(guard, held) or math.huge) > guardLeash) then
            local heldTier = carriers[engagedGuid] == true and 1 or 2
            if heldDistance <= reach then
                d.engaged.farSince = nil
                if not enemy or enemy.guid == engagedGuid or enemy.tier >= heldTier then
                    enemy = {guid = engagedGuid, unit = held, carrier = carriers[engagedGuid] == true, tier = heldTier, held = true}
                end
            elseif not enemy then
                d.engaged.farSince = d.engaged.farSince or now
                if now - d.engaged.farSince <= num(p.leashSeconds, t.leashSeconds) then
                    heldFar = {guid = engagedGuid, unit = held, carrier = carriers[engagedGuid] == true, tier = heldTier}
                end
            end
        end
        -- Apply focus after the sticky engagement choice, so an old decoy
        -- cannot pin a hunter either. A local peel outranks the carrier in
        -- choose_enemy. A real melee threat still belongs to the session.
        local pursuing = hunter and nearest and nearest.carrier
        if pursuing and enemy and not enemy.carrier then
            enemy = nearest_attacker(enc, me, math.min(reach, num(p.meleeYards, t.meleeYards)))
        end
        local outsideGuard = enemy and not enemy.held and defending and (range(guard, enemy.unit) or math.huge) > guardYards
        if enemy and (not flagNear or pursuing) and not outsideGuard then
            return engage(enemy, enemy.carrier and "fighting_flag_carrier" or "fighting_enemy")
        end
    end
    if d.engaged and not heldFar then return disengage() end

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
    local hunting = hunter and nearest ~= nil and nearest.carrier == true
    local raiding = hunter and not hunting and ourFlagCarried and type(p.enemyBase) == "table"

    if defenderHunt and raiding then defending = false end

    -- A held fight beyond engageYards continues only where the in-combat
    -- aggression close would: not for a returner near our dropped flag, the
    -- enemy flag in sight, an escort, a defender, a hunter or raider, or a
    -- standoff; and not when a peel or the enemy carrier outranks it.
    if heldFar then
        local standoff = inStandoff and role ~= "defender"
        if not grab and not flagNear and not escortee and not defending and not hunting and not raiding and not standoff
           and not (nearest and nearest.guid ~= heldFar.guid and nearest.tier < heldFar.tier) then
            return engage(heldFar, heldFar.carrier and "fighting_flag_carrier" or "fighting_enemy")
        end
        return disengage()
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
        -- The close attacker check above has first choice. A carrier still
        -- running under pressure chooses combat movement one leg at a time.
        local run = me.combatKnown == true and me.inCombat == true or nil
        if inStandoff then
            -- Standoff: our flag is out, so a capture cannot count. Hold near home
            -- (or the goal's standoffHoldPoint) and stop there -- no travel once
            -- arrived. The emergency and chase presses above still answer attackers.
            -- When our flag is back, inStandoff clears and the capture path resumes.
            local hold = type(p.standoffHoldPoint) == "table"
                and {positionKnown = true, x = p.standoffHoldPoint.x, y = p.standoffHoldPoint.y, z = p.standoffHoldPoint.z}
                or {positionKnown = true, x = p.capturePoint.x, y = p.capturePoint.y, z = p.capturePoint.z}
            if (range(me, hold) or 0) > num(p.standoffHoldYards, t.standoffHoldYards) then
                return walk(hold, "holding_in_standoff", run)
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
            if (range(me, spot) or 0) > num(p.useYards, t.useYards) then return walk(spot, "holding_flag_waiting_for_ours", run) end
        end
        if not atPoint then return walk(point, "carrying_flag_home", run) end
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
        -- Search between the capture point and the approach toward midfield.
        if not nearest then return walk(patrol_point(base), "searching_enemy_base") end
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

-- A controller can exit after saving the Lua decision but before reserving
-- the event. No receipt can then arrive. Retire only an engagement from a
-- finished visit, without manufacturing a reply or sending the event again.
local function engagement_ended(context, frame, bg)
    local state, d = context.state, frame.data
    local waiting, held = frame.waiting, d.engaged
    if not d.inMatch or d.pressKind or d.matchPress ~= "event" or type(held) ~= "table" or
       waiting.method ~= "session.send_event" or waiting.id ~= state.goal.id .. ":" .. tostring(context.memory.serial) or
       #(state.pending or {}) > 0 or (state.last and state.last.id == waiting.id) then return false end

    local board, enc, body = bg.scoreboard, context.observations.enc, state.body
    return type(board) == "table" and board.known == true and board.ended == true and
        positive_id(board.observedRevision) and positive_id(bg.revision) and not newer(board.observedRevision, bg.revision) and
        (d.leftBoard == nil or positive_id(d.leftBoard) and newer(board.observedRevision, d.leftBoard)) and
        type(enc) == "table" and body and positive_id(body.selfGuid) and enc.selfGuid == body.selfGuid and
        bg.sessionId ~= "" and body.sessionId == bg.sessionId and held.session == bg.sessionId and enc.sessionId == bg.sessionId and
        positive_id(held.visit) and positive_id(enc.visitId) and newer(enc.visitId, held.visit) and
        number(enc.mapId) and enc.mapId ~= 489
end

local function handler(context, frame)
    local p, t = context.state.goal.params or {}, M.tuning
    local bg, now = context.observations.bg, context.state.now
    if type(bg) ~= "table" or type(bg.sessionId) ~= "string" or not number(now) then
        frame.data.guideRequest = nil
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
    if d.guideRequest and (status ~= "IN_PROGRESS" or
        not guide_context(context.state.body, context.observations.enc, bg)) then d.guideRequest = nil end

    if frame.waiting and not status and engagement_ended(context, frame, bg) then
        d.retiredEngagement = {id = frame.waiting.id, visit = d.engaged.visit,
                               board = bg.scoreboard.observedRevision, outcome = "match_ended_without_receipt"}
        -- As on a normal exit, this scoreboard may still be visible at the
        -- start of the next match. It must never trigger a second leave.
        d.endedBoard = bg.scoreboard.observedRevision
        frame.waiting, d.engaged, d.matchPress = nil, nil, nil
    end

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
                if d.matchPress == "lease" then
                    -- An unanswered renewal may have extended the lease
                    -- for 30s from THIS reservation, even if the old token
                    -- expires or is handed back while we await the result.
                    d.uncertainLeaseAt = now
                    for _, row in ipairs(context.state.pending) do
                        if row.id == frame.waiting.id then d.uncertainLeaseAt = num(row.reservedAt, now) break end
                    end
                end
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
            d.hate = nil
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
            d.sortieUntil, d.quietSince = nil, nil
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
