-- Wrath 3.3.5a regular-client demonstrations. The video ID and numbered
-- on-screen marks align an independently recorded video with the event rows.
local frame = CreateFrame("Frame", nil, UIParent)
local marker = frame:CreateFontString(nil, "OVERLAY", "GameFontNormalLarge")
frame:SetAllPoints(UIParent)
marker:SetPoint("TOP", UIParent, "TOP", 0, -60)
frame:Hide()
local run, spellbook, seen, lastMotion
local elapsed, hooked = 0, false
local maxRows, maxRuns = 8192, 3

local function say(message)
    DEFAULT_CHAT_FRAME:AddMessage("Demonstration: " .. message)
end

local function stop(reason)
    if not run then return end
    run.stopMs = math.floor((GetTime() - run.startTime) * 1000 + 0.5)
    run.stopReason = reason
    say(run.videoId .. " stopped (" .. reason .. ", " .. #run.rows .. " rows).")
    run, spellbook, seen, lastMotion = nil, nil, nil, nil
    frame:UnregisterAllEvents()
    frame:Hide()
end

local function append(row)
    if not run then return end
    if UnitGUID("player") ~= run.playerGuid then stop("player_changed"); return end
    row.ms = math.floor((GetTime() - run.startTime) * 1000 + 0.5)
    run.rows[#run.rows + 1] = row
    if #run.rows == maxRows then stop("row_limit") end
end

local function decision(row)
    row.selectedTargetGuid = UnitGUID("target")
    if row.selectedTargetGuid then
        row.selectedTargetsTargetGuid = UnitGUID("targettarget")
        row.targetHealth, row.targetMaxHealth = UnitHealth("target"), UnitHealthMax("target")
    end
    row.health, row.maxHealth = UnitHealth("player"), UnitHealthMax("player")
    row.powerType, row.power, row.maxPower = UnitPowerType("player"), UnitPower("player"), UnitPowerMax("player")
    append(row)
end

local function mark()
    if not run then return end
    run.marks = run.marks + 1
    marker:SetText("Demo " .. run.videoId .. "  #" .. run.marks)
    append({event="video_mark", mark=run.marks})
end

-- Same rank-exact spellbook read used by the regular-client action bar addon.
local function readSpellbook()
    spellbook = {}
    for tab = 1, GetNumSpellTabs() do
        local _, _, offset, count = GetSpellTabInfo(tab)
        for index = offset + 1, offset + count do
            local name, rank = GetSpellName(index, BOOKTYPE_SPELL)
            local link = GetSpellLink(index, BOOKTYPE_SPELL)
            local id = link and tonumber(link:match("spell:(%d+)"))
            if name and id then
                local key = name .. "\031" .. (rank or "")
                if spellbook[key] == nil then spellbook[key] = id
                elseif spellbook[key] ~= id then spellbook[key] = false end
            end
        end
    end
end

local unitEvents = {
    UNIT_SPELLCAST_SENT=true, UNIT_SPELLCAST_START=true, UNIT_SPELLCAST_SUCCEEDED=true,
    UNIT_SPELLCAST_FAILED=true, UNIT_SPELLCAST_INTERRUPTED=true, UNIT_SPELLCAST_STOP=true,
    UNIT_SPELLCAST_CHANNEL_START=true, UNIT_SPELLCAST_CHANNEL_STOP=true,
}
local categories = {
    SWING_DAMAGE="damage", SWING_MISSED="miss", RANGE_DAMAGE="damage", RANGE_MISSED="miss",
    SPELL_CAST_START="cast", SPELL_CAST_SUCCESS="cast", SPELL_CAST_FAILED="failure",
    SPELL_DAMAGE="damage", SPELL_PERIODIC_DAMAGE="damage", SPELL_MISSED="miss", SPELL_PERIODIC_MISSED="miss",
    SPELL_HEAL="heal", SPELL_PERIODIC_HEAL="heal", SPELL_INTERRUPT="interrupt",
    SPELL_AURA_APPLIED="aura", SPELL_AURA_REFRESH="aura", SPELL_AURA_REMOVED="aura",
    SPELL_AURA_BROKEN="aura", SPELL_AURA_BROKEN_SPELL="breakSpell", SPELL_DISPEL="dispel",
    PARTY_KILL="death", UNIT_DIED="death",
}
local misses = {ABSORB=true, BLOCK=true, DEFLECT=true, DODGE=true, EVADE=true, IMMUNE=true,
    MISS=true, PARRY=true, REFLECT=true, RESIST=true, TEMPIMMUNE=true}
local failures = {"OUT_OF_RANGE","LINE_OF_SIGHT","MOVING","NOT_READY","NO_POWER","UNIT_NOT_INFRONT",
    "BAD_TARGETS","TOO_CLOSE","STUNNED","SILENCED","SPELL_IN_PROGRESS"}
local function groupUnit(guid, flags)
    return guid and (guid == run.playerGuid or type(flags) == "number" and bit.band(flags, 7) ~= 0)
end
local function logCombat(timestamp, event, src, _, srcFlags, dst, _, dstFlags, a,b,c,d,e,f,g)
    local category = categories[event]
    if not category then return end
    local fromGroup, toGroup = groupUnit(src, srcFlags), groupUnit(dst, dstFlags)
    local relatedCast = category == "cast" and src and seen[src]
    local relatedOutcome = (category == "death" or category == "aura" or category == "breakSpell" or
        category == "dispel") and dst and seen[dst]
    if not fromGroup and not toGroup and not relatedCast and not relatedOutcome then return end
    if fromGroup and dst then seen[dst] = true end
    if toGroup and src then seen[src] = true end
    local row = {event=event, logTime=timestamp, sourceGuid=src, destGuid=dst}
    local swing = event == "SWING_DAMAGE" or event == "SWING_MISSED"
    if not swing and category ~= "death" and type(a) == "number" then row.spellId = a end
    if category == "damage" or category == "heal" then
        local amount, excess = a, b
        if not swing then amount, excess = d, e end
        if type(amount) == "number" then row.amount = amount end
        if type(excess) == "number" then row.excess = excess end
    elseif category == "miss" then
        local miss = swing and a or d
        if misses[miss] then row.miss = miss end
    elseif category == "failure" then
        for _, key in ipairs(failures) do
            if type(d) == "string" and d == _G["SPELL_FAILED_" .. key] then row.failure = key; break end
        end
    elseif category == "interrupt" or category == "dispel" or category == "breakSpell" then
        if type(d) == "number" then row.extraSpellId = d end
    end
    if category == "aura" or category == "dispel" or category == "breakSpell" then
        local aura = category == "aura" and d or g
        if aura == "BUFF" or aura == "DEBUFF" then row.auraType = aura end
    end
    append(row)
end

-- These are coordinates on the currently displayed map and floor. Some
-- instances return 0,0. Sampling never changes the user's selected map.
local function sample()
    local x, y = GetPlayerMapPosition("player")
    local area, floor = GetCurrentMapAreaID(), GetCurrentMapDungeonLevel()
    if not (area and area > 0 and x and y and x >= 0 and x <= 1 and y >= 0 and y <= 1 and (x ~= 0 or y ~= 0)) then
        x, y = nil, nil
    else
        x, y = math.floor(x * 10000 + 0.5) / 10000, math.floor(y * 10000 + 0.5) / 10000
    end
    local swimming = IsSwimming() and true or false
    local facing = GetPlayerFacing()
    if facing then facing = math.floor(facing * 100 + 0.5) / 100 end
    if lastMotion and lastMotion.mapX == x and lastMotion.mapY == y and lastMotion.facing == facing and
       lastMotion.mapArea == area and lastMotion.mapFloor == floor and lastMotion.swimming == swimming then return end
    lastMotion = {event="movement_sample", mapX=x, mapY=y, mapArea=area, mapFloor=floor, facing=facing, swimming=swimming}
    append(lastMotion)
end

local function usedAction(slot, unit)
    if not run then return end
    local kind, id = GetActionInfo(slot)
    if kind ~= "spell" and kind ~= "macro" and kind ~= "item" then return end
    local row = {event="UseAction", slot=slot, actionType=kind}
    if kind == "spell" and type(id) == "number" then row.spellId = id end
    if kind == "item" and type(id) == "number" then row.itemId = id end
    if unit and unit ~= "" then row.buttonUnitGuid = UnitGUID(unit) end
    decision(row)
end

frame:SetScript("OnEvent", function(_, event, ...)
    if not run then return end
    if event == "PLAYER_LOGOUT" then stop("logout")
    elseif event == "SPELLS_CHANGED" then readSpellbook()
    elseif event == "COMBAT_LOG_EVENT_UNFILTERED" then logCombat(...)
    elseif unitEvents[event] then
        local unit, name, rank, line = ...
        if unit ~= "player" or type(name) ~= "string" then return end
        local id = spellbook[name .. "\031" .. (rank or "")]
        -- The fourth SENT argument is a target name. A selected unit need not
        -- be the spell recipient; actual combat-log destinations are separate.
        local row = {event=event, spellId=id or nil}
        if event ~= "UNIT_SPELLCAST_SENT" and type(line) == "number" then row.castLine = line end
        decision(row)
    else
        decision({event=event})
    end
end)
frame:SetScript("OnUpdate", function(_, dt)
    if not run then return end
    elapsed = elapsed + dt
    if elapsed >= 0.25 then elapsed = 0; sample() end
end)

local function start(videoId)
    if run then say("already recording " .. run.videoId); return end
    local _, build = GetBuildInfo()
    local player = UnitGUID("player")
    if tonumber(build) ~= 12340 or not player or IsAddOnLoaded("WarcraftBuddySpectator") then
        say("start requires a regular 3.3.5a (12340) player client."); return
    end
    if not hooked then hooksecurefunc("UseAction", usedAction); hooked = true end
    local _, class = UnitClass("player")
    local db = WarcraftBuddyDemoDB
    if db and (type(db) ~= "table" or db.version ~= 1 or type(db.runs) ~= "table") then say("unrecognized saved recordings."); return end
    if not db then db = {version=1, runs={}}; WarcraftBuddyDemoDB = db end
    if #db.runs >= maxRuns then table.remove(db.runs, 1) end
    run = {videoId=videoId, provenance="operator_started_regular_client", build=12340, playerGuid=player,
        class=class, startEpoch=time(), startTime=GetTime(), marks=0, rows={}}
    db.runs[#db.runs + 1] = run
    seen, lastMotion, elapsed = {}, nil, 0
    readSpellbook()
    for event in pairs(unitEvents) do frame:RegisterEvent(event) end
    for _, event in ipairs({"SPELLS_CHANGED","PLAYER_TARGET_CHANGED","PLAYER_REGEN_DISABLED","PLAYER_REGEN_ENABLED",
        "START_AUTOREPEAT_SPELL","STOP_AUTOREPEAT_SPELL","PLAYER_DEAD","PLAYER_ALIVE","PLAYER_UNGHOST","PLAYER_ENTERING_WORLD","PLAYER_LOGOUT","COMBAT_LOG_EVENT_UNFILTERED"}) do
        frame:RegisterEvent(event)
    end
    frame:Show()
    mark()
    decision({event="start"})
    sample()
end

SLASH_WARCRAFTBUDDYDEMO1 = "/wbdemo"
SlashCmdList.WARCRAFTBUDDYDEMO = function(input)
    local id = input:match("^start%s+([%w_%-]+)%s*$")
    if id and #id <= 48 then start(id)
    elseif input == "mark" and run then mark()
    elseif input == "stop" and run then stop("operator")
    elseif input == "status" then say(run and ("recording " .. run.videoId .. ", " .. #run.rows .. " rows") or "off")
    else say("/wbdemo start VIDEO-ID | mark | stop | status. Last three sessions stay local; log out or reload to save.") end
end
