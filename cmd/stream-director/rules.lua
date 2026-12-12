-- Scoring rules for the stream director. Edit and save: the running director
-- reloads this file on its next tick and reports a mistake in `status` while
-- the previous rules stay in force.
--
-- score(agent, fleet) returns a number and a short reason. The director keeps
-- `settings.baseline` streams recording at all times (the highest scores) and
-- lets up to `settings.extra` more start at `startScore` and end once they have
-- been below `stopScore` for `lingerSeconds`.
--
-- agent.status, agent.encounter and agent.battleground are the client's public
-- buddy-actions.status, buddy-actions.encounter_observation and
-- buddy-battleground.state results (nil when the client did not answer).
-- agent.memory is a table kept between ticks. fleet.agents is every agent by
-- name, fleet.byGuid by character GUID, fleet.now is seconds.

local settings = {
  baseline = 5,         -- recorded at all times
  extra = 5,            -- more that come and go
  startScore = 50,
  stopScore = 30,
  swapMargin = 15,      -- lead needed to take a recorded stream's place
  lingerSeconds = 20,
  minClipSeconds = 30,
  maxClipSeconds = 600, -- long recordings are cut into files of this length
  prerollSeconds = 12,  -- a clip starts this long before its trigger
  manualSeconds = 60,
  holdSeconds = 120,
  decayPerSecond = 2,
  pollSeconds = 2,
  liveGoneSeconds = 10, -- no clip starts on a stream silent this long
  lostSeconds = 60,     -- an open clip waits this long for a stalled stream
}

-- Characters that always score high, for example Joel's own.
local favourites = {
  -- ["Name"] = 60,
}

local WARSONG_GULCH = 489
local FLAG_AURAS = { [23333] = "Horde flag", [23335] = "Alliance flag" }
local FLAG_ROOMS = {
  { name = "Alliance flag room", x = 1540.4, y = 1481.3, z = 352.0 },
  { name = "Horde flag room", x = 916.0, y = 1434.4, z = 346.0 },
}
local ALLIANCE_RACES = { [1] = true, [3] = true, [4] = true, [7] = true, [11] = true }
local FIGHT_YARDS, FLAG_YARDS, CARRIER_YARDS = 40, 60, 50

local function distance(a, b)
  if not (a and b and a.x and b.x) then return math.huge end
  local dx, dy, dz = a.x - b.x, a.y - b.y, (a.z or 0) - (b.z or 0)
  return math.sqrt(dx * dx + dy * dy + dz * dz)
end

local function self_of(agent)
  local encounter = agent.encounter
  if not (encounter and encounter.players and encounter.selfGuid) then return nil end
  return encounter.players[encounter.selfGuid]
end

local function health_fraction(unit)
  if not (unit and unit.maxHealth and unit.maxHealth > 0) then return 1 end
  return (unit.health or 0) / unit.maxHealth
end

local function carries_flag(agent)
  local support = agent.encounter and agent.encounter.support
  for _, entry in ipairs(support and support.playerAuras or {}) do
    if entry.targetGuid == agent.encounter.selfGuid then
      for _, aura in ipairs(entry.auras or {}) do
        if FLAG_AURAS[aura.spellId] then return FLAG_AURAS[aura.spellId] end
      end
    end
  end
  return nil
end

-- Players of the other faction and of this faction near `me`, from what this
-- client observes. Enemy players can arrive either in `players` or, as
-- attackable units without a creature entry, in `targets`.
local function nearby_players(agent, me)
  local enemies, allies, weakest = 0, 1, 1
  local mine = ALLIANCE_RACES[me.raceId or 0] or false
  for guid, player in pairs(agent.encounter.players or {}) do
    if guid ~= agent.encounter.selfGuid and player.alive and player.mapId == me.mapId
        and distance(me, player) <= FIGHT_YARDS then
      if player.raceId and (ALLIANCE_RACES[player.raceId] or false) ~= mine then
        enemies = enemies + 1
        weakest = math.min(weakest, health_fraction(player))
      else
        allies = allies + 1
      end
    end
  end
  for _, unit in pairs(agent.encounter.targets or {}) do
    if not unit.entry and not unit.templateEntry and unit.attackable and unit.alive
        and distance(me, unit) <= FIGHT_YARDS then
      enemies = enemies + 1
      weakest = math.min(weakest, health_fraction(unit))
    end
  end
  return enemies, allies, weakest
end

local function own_score_row(agent)
  local board = agent.battleground and agent.battleground.scoreboard
  for _, row in ipairs(board and board.players or {}) do
    if row.guid == agent.guid then return row end
  end
  return nil
end

local function score(agent, fleet)
  local me = self_of(agent)
  if not me then return 0, "no observation" end

  local total, reasons = 0, {}
  local function add(points, reason)
    total = total + points
    reasons[#reasons + 1] = { points = points, reason = reason }
  end

  if favourites[agent.name] then add(favourites[agent.name], "favourite") end
  if me.mapId == WARSONG_GULCH then add(10, "in Warsong Gulch") end

  local flag = carries_flag(agent)
  if flag then add(100, "carrying the " .. flag) end
  agent.memory.carrier = flag ~= nil

  local enemies, allies, weakest = nearby_players(agent, me)
  if enemies > 0 then
    add(30, "fighting players")
    if enemies > allies then add(20, "outnumbered " .. allies .. "v" .. enemies) end
    if enemies == 1 and allies == 1 then add(15, "duel") end
    if health_fraction(me) < 0.35 then add(25, "low health in a fight") end
    if weakest < 0.35 then add(15, "enemy nearly dead") end
    for _, room in ipairs(FLAG_ROOMS) do
      if me.mapId == WARSONG_GULCH and distance(me, room) <= FLAG_YARDS then
        add(20, "fight in the " .. room.name)
        break
      end
    end
  elseif me.inCombat then
    add(8, "in combat")
  end

  -- Escorting or chasing: another agent on this map carries a flag nearby.
  if not flag then
    for name, other in pairs(fleet.agents) do
      local them = name ~= agent.name and other.memory.carrier and self_of(other)
      if them and them.mapId == me.mapId and distance(me, them) <= CARRIER_YARDS then
        add(35, "near flag carrier " .. name)
        break
      end
    end
  end

  -- A killing blow or a flag capture on the scoreboard counts for a while
  -- after it happened, so the clip covers the aftermath.
  local row = own_score_row(agent)
  if row then
    local memory = agent.memory
    local blows, captures = row.killingBlows or 0, (row.objectives and row.objectives[1]) or 0
    if memory.blows and blows > memory.blows then memory.blowAt = fleet.now end
    if memory.captures and captures > memory.captures then memory.captureAt = fleet.now end
    memory.blows, memory.captures = blows, captures
    if memory.blowAt and fleet.now - memory.blowAt < 20 then add(40, "killing blow") end
    if memory.captureAt and fleet.now - memory.captureAt < 30 then add(80, "flag capture") end
  end

  if not me.alive then
    total = total * 0.3
    reasons[#reasons + 1] = { points = 0, reason = "dead" }
  elseif me.moving then
    add(2, "moving")
  end

  table.sort(reasons, function(a, b) return a.points > b.points end)
  local text = {}
  for index = 1, math.min(#reasons, 3) do text[index] = reasons[index].reason end
  return total, #text > 0 and table.concat(text, ", ") or "idle"
end

return { settings = settings, score = score }
