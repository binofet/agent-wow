-- Enemy players as encounter targets. The battleground (and any world PvP)
-- fights with the same encounter session, class modules and spell scorer as
-- a dungeon party; this module only makes the observed hostile players visible
-- to them as targets. Composed as encounter_players before encounter-session.lua,
-- which admits every encounter_observation through it before any module reads
-- it. On every map: this is a PvP server and enemy players are the enemy, in
-- a battleground or the open world (Joel, 16 Dec: "It is ok we end up having
-- world PvP"). An observation with no hostile players is returned unchanged
-- (the same table), so dungeons see exactly what the harness sent.
local M = {}

local function guid(v)
    return type(v) == "string" and v ~= "" and v ~= "0" and v or nil
end
local function alive(p)
    return type(p) == "table" and p.present == true and p.aliveKnown == true and p.alive == true
end

-- Our side: this body and every observed party or raid member.
local function ours(obs)
    local out = {}
    if guid(obs.selfGuid) then out[obs.selfGuid] = true end
    local group = ((obs.party or {}).group or {})
    if group.known == true and group.inGroup == true then
        for _, member in ipairs(group.members or {}) do
            if guid(member.guid) then out[member.guid] = true end
        end
    end
    return out
end

-- One target row from an observed enemy player. Creature-only fields stay
-- absent: no entry (no boss script or template matches a player), no
-- protection (the queue would never attack it). The attack observation is the
-- enemy's own observed selection of one of us while it is in combat: what the
-- client sees of a player's attack. It is labelled source="player_selection",
-- but nothing in the encounter session reads that label, so such a selection
-- counts as an attack. It sets no damage or threat field.
-- Go reports meleeReady (admission to start an autoattack) on enemy player
-- rows too, with the same rule as creature rows; the row copy below keeps it.
-- Before that, a player row never got a swing: a warrior at 0 rage, with no
-- instant strike to open with, pressed only approach_target for a whole
-- Warsong Gulch match (17 Dec 01:24-01:51, Grukmar and Tinkwyn 0 damage).
-- An older client without the field falls back to this body's own facts:
-- melee known, no swing already active, and a living enemy. Movement is not a
-- condition (AGENTS.md, 6 Dec): the realm admits a swing regardless of motion
-- and decides whether it is legal.
local function melee_ready(obs, player)
    return obs.meleeKnown == true and guid(obs.activeMeleeTargetGuid) == nil and alive(player) and
        player.healthKnown == true and type(player.health) == "number" and player.health > 0
end

local function row(key, player, side, obs)
    local out = {}
    for k, v in pairs(player) do out[k] = v end
    out.guid = guid(out.guid) or key
    out.entry, out.templateEntry, out.protected = nil, nil, nil
    out.attackable = alive(player)
    out.factionTemplateHostileToSelf, out.factionTemplateFriendlyToSelf = true, false
    out.factionTemplateKnown = true
    out.player = true
    -- Unlike creature rows, enemy player rows omit our periodic families.
    -- Use only this warlock's exact debuffs on this observed opponent.
    local me=(obs.players or {})[obs.selfGuid]
    if obs.mapId==489 and me and me.classKnown and me.classId==9 and obs.spellbookKnown and
       out.guid==key and out.mapKnown and out.mapId==489 and out.ownDamageFamilies==nil then
        local families={}
        for _,set in ipairs((obs.support or {}).playerAuras or {}) do
            if set.targetGuid==key and set.complete==true then
                for _,a in ipairs(set.auras or {}) do
                    local spell=(obs.spells or {})[tostring(a.spellId)]
                    if a.casterGuid==obs.selfGuid and a.negative==true and
                       (not a.durationKnown or (a.remainingMs or 0)>0) and
                       spell and spell.known and spell.metadataKnown and (spell.familyId or 0)>0 and
                       #(spell.periodicDamage or {})>0 then
                        families[#families+1]=spell.familyId
                    end
                end
            end
        end
        if #families>0 then out.ownDamageFamilies=families end
    end
    -- Go's own fact wins once it reports one for a player row.
    if type(player.meleeReady) ~= "boolean" then out.meleeReady = melee_ready(obs, player) end
    local victim = guid(player.selectedTargetGuid)
    if victim and side[victim] and player.combatKnown == true and player.inCombat == true then
        out.attackObservation = {victimKnown = true, victimGuid = victim, ageMs = "0",
                                 targetKnown = true, targetGuid = victim, source = "player_selection"}
    else
        out.attackObservation = {victimKnown = false, ageMs = "0", targetKnown = victim ~= nil,
                                 targetGuid = victim, source = "player_selection"}
    end
    return out
end

function M.admit(obs)
    if type(obs) ~= "table" or type(obs.hostilePlayers) ~= "table" or next(obs.hostilePlayers) == nil then return obs end
    local out = {}
    for k, v in pairs(obs) do out[k] = v end
    out.targets = {}
    for k, v in pairs(obs.targets or {}) do out.targets[k] = v end
    local side = ours(obs)
    for key, player in pairs(obs.hostilePlayers) do
        local id = guid(key)
        if id and type(player) == "table" and not side[id] and out.targets[id] == nil then
            out.targets[id] = row(id, player, side, obs)
        end
    end
    return out
end

return M
