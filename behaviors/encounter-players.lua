-- Enemy players as encounter targets. The battleground (and any world PvP)
-- fights with the same encounter session, class modules and spell scorer as
-- a dungeon party; this module only makes the observed hostile players visible
-- to them as targets. Composed as encounter_players before encounter-session.lua,
-- which admits every encounter_observation through it before any module reads
-- it. Only on a battleground map: anywhere else (dungeons, questing, the open
-- world) the observation is returned unchanged -- the same table -- so no body
-- starts or answers a world PvP fight Joel never asked for (Khadgar, 947).
local M = {}
-- Alterac Valley, Warsong Gulch, Arathi Basin, Eye of the Storm, Strand of the
-- Ancients, Isle of Conquest: the set death-recovery.lua stands down on.
M.battleground_maps = {[30]=true,[489]=true,[529]=true,[566]=true,[607]=true,[628]=true}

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
-- but nothing in the encounter session reads that label, so on a battleground
-- map such a selection counts as an attack. It sets no damage or threat field.
local function row(key, player, side)
    local out = {}
    for k, v in pairs(player) do out[k] = v end
    out.guid = guid(out.guid) or key
    out.entry, out.templateEntry, out.protected = nil, nil, nil
    out.attackable = alive(player)
    out.factionTemplateHostileToSelf, out.factionTemplateFriendlyToSelf = true, false
    out.factionTemplateKnown = true
    out.player = true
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
    if type(obs) ~= "table" or not M.battleground_maps[obs.mapId] or type(obs.hostilePlayers) ~= "table" or
       next(obs.hostilePlayers) == nil then return obs end
    local out = {}
    for k, v in pairs(obs) do out[k] = v end
    out.targets = {}
    for k, v in pairs(obs.targets or {}) do out.targets[k] = v end
    local side = ours(obs)
    for key, player in pairs(obs.hostilePlayers) do
        local id = guid(key)
        if id and type(player) == "table" and not side[id] and out.targets[id] == nil then
            out.targets[id] = row(id, player, side)
        end
    end
    return out
end

return M
