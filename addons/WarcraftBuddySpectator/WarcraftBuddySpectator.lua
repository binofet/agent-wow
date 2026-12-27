-- The stock colours, 0 to 255. A realm without saved chat settings never sends
-- them, and the client then writes every line in white.
local CHAT_COLOURS = {
    SYSTEM = { 255, 255, 0 }, SAY = { 255, 255, 255 }, YELL = { 255, 64, 64 },
    PARTY = { 170, 170, 255 }, PARTY_LEADER = { 118, 200, 255 },
    RAID = { 255, 127, 0 }, RAID_LEADER = { 255, 72, 9 }, RAID_WARNING = { 255, 72, 0 },
    BATTLEGROUND = { 255, 127, 0 }, BATTLEGROUND_LEADER = { 255, 219, 183 },
    GUILD = { 64, 255, 64 }, OFFICER = { 64, 192, 64 },
    WHISPER = { 255, 128, 255 }, WHISPER_INFORM = { 255, 128, 255 },
    EMOTE = { 255, 128, 64 }, TEXT_EMOTE = { 255, 128, 64 },
    MONSTER_SAY = { 255, 255, 159 }, MONSTER_PARTY = { 170, 170, 255 }, MONSTER_YELL = { 255, 64, 64 },
    MONSTER_WHISPER = { 255, 181, 235 }, MONSTER_EMOTE = { 255, 128, 64 },
    RAID_BOSS_EMOTE = { 255, 221, 0 }, RAID_BOSS_WHISPER = { 255, 221, 0 },
    BG_SYSTEM_NEUTRAL = { 255, 120, 10 }, BG_SYSTEM_ALLIANCE = { 0, 174, 239 }, BG_SYSTEM_HORDE = { 255, 0, 0 },
    SKILL = { 85, 85, 255 }, LOOT = { 0, 170, 0 }, MONEY = { 255, 255, 0 }, ACHIEVEMENT = { 255, 255, 0 },
    COMBAT_XP_GAIN = { 111, 111, 255 }, COMBAT_HONOR_GAIN = { 224, 202, 10 },
    COMBAT_FACTION_CHANGE = { 128, 128, 255 },
}

local function colourChat()
    for kind, colour in pairs(CHAT_COLOURS) do
        -- The table the chat window reads. Nothing is stored as a setting.
        local info = ChatTypeInfo and ChatTypeInfo[kind]
        if info then
            info.r, info.g, info.b = colour[1] / 255, colour[2] / 255, colour[3] / 255
        end
    end
end

-- Viewers watch on phones, where the stock chat is about a millimetre high and
-- vanishes over bright ground. This is the largest size of the client's own
-- chat menu, on a darker window. Only this viewer's window, never a setting.
local CHAT_FONT, CHAT_WIDTH, CHAT_HEIGHT, CHAT_SHADE = 18, 480, 138, 0.55
local function enlargeChat()
    if not ChatFrame1 then
        return
    end
    if type(ChatFrame1.GetFont) == "function" then
        local file, _, flags = ChatFrame1:GetFont()
        if file then
            ChatFrame1:SetFont(file, CHAT_FONT, flags)
            ChatFrame1:SetShadowOffset(1, -1)
            ChatFrame1:SetShadowColor(0, 0, 0, 1)
        end
    end
    ChatFrame1:SetSize(CHAT_WIDTH, CHAT_HEIGHT)
    if type(FCF_SetWindowColor) == "function" and type(FCF_SetWindowAlpha) == "function" then
        FCF_SetWindowColor(ChatFrame1, 0, 0, 0, 1)
        FCF_SetWindowAlpha(ChatFrame1, CHAT_SHADE, 1)
    end
    if type(SetCVar) == "function" then
        -- What is said, and what is said to the party, also stands over the head.
        SetCVar("chatBubbles", "1")
        SetCVar("chatBubblesParty", "1")
    end
end

local startup = CreateFrame("Frame")
local startRecorderCamera
local stockCameraBindings = {
    {"BUTTON1", "CAMERAORSELECTORMOVE"},
    {"BUTTON2", "TURNORACTION"},
    {"MOUSEWHEELUP", "CAMERAZOOMIN"},
    {"MOUSEWHEELDOWN", "CAMERAZOOMOUT"},
}
local function restoreCameraBindings()
    if InCombatLockdown() then
        startup:RegisterEvent("PLAYER_REGEN_ENABLED")
        return
    end
    startup:UnregisterEvent("PLAYER_REGEN_ENABLED")
    for _, binding in ipairs(stockCameraBindings) do
        local action = GetBindingAction(binding[1], true)
        if not action or action == "" then
            SetBinding(binding[1], binding[2])
        end
    end
end
-- A watched companion's whole action bar is in its realm table. Show the
-- bottom and right bars so every placed spell, cooldown and press is visible.
local function showSpectatorActionBars()
    if InCombatLockdown() then
        startup:RegisterEvent("PLAYER_REGEN_ENABLED")
        return
    end
    if type(SetActionBarToggles) ~= "function" then
        return
    end
    SHOW_MULTI_ACTIONBAR_1, SHOW_MULTI_ACTIONBAR_2, SHOW_MULTI_ACTIONBAR_3 = 1, 1, 1
    SetActionBarToggles(1, 1, 1, SHOW_MULTI_ACTIONBAR_4, ALWAYS_SHOW_MULTIBARS)
    if type(MultiActionBar_Update) == "function" then
        MultiActionBar_Update()
    end
    if type(UIParent_ManageFramePositions) == "function" then
        UIParent_ManageFramePositions()
    end
end
-- The 3.3.5 client's combat log stalls again and again: damage keeps arriving,
-- but COMBAT_LOG_EVENT_UNFILTERED stops until the log is cleared, and Recount
-- misses those seconds. Restarting it after a stall is too late. Clearing it
-- every frame loses nothing, checked against every raid member's own totals.
local combatLogClearer
local function keepCombatLogFlowing()
    if combatLogClearer or type(CombatLogClearEntries) ~= "function" then
        return
    end
    combatLogClearer = CreateFrame("Frame")
    combatLogClearer:SetScript("OnUpdate", function() CombatLogClearEntries() end)
end
-- A viewer gets no input, so its client soon calls the player away and says so
-- in chat. That is about the viewer, never about the character on screen.
local ownLines
-- The viewer learns the group it finds all at once, and its client tells that as
-- news: somebody joins, looting changes. None of it happens at that moment.
local GROUP_NEWS_SECONDS = 10
local groupLines, enteredAt = {}, nil
local function isOldGroupNews(text)
    if not enteredAt or type(text) ~= "string" or GetTime() - enteredAt > GROUP_NEWS_SECONDS then
        return false
    end
    for _, line in ipairs(groupLines) do
        if string.find(text, line) then
            return true
        end
    end
    return false
end
local function hideOwnLines()
    if ownLines or type(ChatFrame_AddMessageEventFilter) ~= "function" then
        return
    end
    ownLines = {}
    for _, name in ipairs({ "MARKED_AFK", "MARKED_AFK_MESSAGE", "CLEARED_AFK", "IDLE_MESSAGE" }) do
        local text = _G[name]
        if type(text) == "string" and text ~= "" then
            -- The text before the player's own words is enough to know the line.
            ownLines[#ownLines + 1] = string.match(text, "^(.-)%%s") or text
        end
    end
    for _, name in ipairs({ "ERR_JOINED_GROUP_S", "ERR_RAID_MEMBER_ADDED_S", "ERR_RAID_YOU_JOINED",
                            "ERR_NEW_LEADER_S", "ERR_NEW_LEADER_YOU", "ERR_NEW_LOOT_METHOD_S",
                            "ERR_SET_LOOT_THRESHOLD_S" }) do
        local text = _G[name]
        if type(text) == "string" and text ~= "" then
            local pattern = string.gsub(text, "([%^%$%(%)%.%[%]%*%+%-%?])", "%%%1")
            groupLines[#groupLines + 1] = "^" .. string.gsub(pattern, "%%s", ".+") .. "$"
        end
    end
    ChatFrame_AddMessageEventFilter("CHAT_MSG_SYSTEM", function(_, _, text)
        if isOldGroupNews(text) then
            return true
        end
        for _, start in ipairs(ownLines) do
            if start ~= "" and type(text) == "string" and string.sub(text, 1, #start) == start then
                return true
            end
        end
        return false
    end)
end
-- Keep every default that the given settings do not name.
local function mergeSettings(target, given)
    for key, value in pairs(given) do
        if type(value) == "table" and type(target[key]) == "table" then
            mergeSettings(target[key], value)
        else
            target[key] = value
        end
    end
end
startup:RegisterEvent("PLAYER_LOGIN")
startup:RegisterEvent("PLAYER_ENTERING_WORLD")
-- The client mirrors the stored bar toggles after the first world entry.
startup:RegisterEvent("VARIABLES_LOADED")
startup:RegisterEvent("ADDON_LOADED")
startup:SetScript("OnEvent", function(_, event, name)
    if event == "ADDON_LOADED" then
        -- The stock raid window loads with the first raid. A client that
        -- started before its character was known has no saved groups for it.
        local recorder = WarcraftBuddyRecorderCamera
        if name == "Blizzard_RaidUI" and recorder and recorder.raidGroups then
            RAID_PULLOUT_POSITIONS = recorder.raidGroups
        end
        return
    end
    local realm = GetRealmName()
    local live = realm == "Buddy Live" or realm == "Buddy Live (Party Chat)"
    if realm ~= "Buddy Playback" and not live then
        return
    end

    if event == "PLAYER_LOGIN" then
        hideOwnLines()
    end
    if event == "PLAYER_LOGIN" and Recount and Recount.db then
        -- Recount looks its settings up by character. This client started
        -- before its character was known, so take them over here.
        local recorder = WarcraftBuddyRecorderCamera
        local wanted = recorder and recorder.recountProfile and Recount.db.profiles[recorder.recountProfile]
        if wanted then
            -- Switching the profile would open Recount's options window.
            mergeSettings(Recount.db.profile, wanted)
            local place = wanted.MainWindow.Position
            Recount:RestoreMainWindowPosition(place.x, place.y, place.w, place.h)
        end
    end

    if event == "PLAYER_REGEN_ENABLED" or event == "VARIABLES_LOADED" then
        restoreCameraBindings()
        if event == "VARIABLES_LOADED" then
            colourChat()
        end
        if live then
            showSpectatorActionBars()
        end
        return
    end
    if event == "PLAYER_ENTERING_WORLD" then
        enteredAt = GetTime()
        restoreCameraBindings()
        keepCombatLogFlowing()
        if live then
            showSpectatorActionBars()
            -- In combat the stock raid window cannot lay itself out behind its
            -- closed panel. UIParent.lua says so once in chat. Nothing on
            -- screen is missing, so mark that line as already shown.
            INTERFACE_ACTION_BLOCKED_SHOWN = true
        end
        if ChatFrame1 then
            -- The playback realm stores no chat settings, so the frame can
            -- start without these groups. The live event feed is written as
            -- system lines.
            local groups = { SYSTEM = "CHAT_MSG_SYSTEM", PARTY = "CHAT_MSG_PARTY",
                PARTY_LEADER = "CHAT_MSG_PARTY_LEADER" }
            -- What anyone standing there hears, and what the character gains.
            for _, group in ipairs({ "SAY", "YELL", "EMOTE", "MONSTER_SAY", "MONSTER_YELL", "MONSTER_EMOTE",
                    "MONSTER_BOSS_EMOTE", "BG_HORDE", "BG_ALLIANCE", "BG_NEUTRAL", "SKILL", "LOOT", "MONEY",
                    "COMBAT_XP_GAIN", "COMBAT_HONOR_GAIN", "COMBAT_FACTION_CHANGE", "ACHIEVEMENT" }) do
                groups[group] = ChatTypeGroup and ChatTypeGroup[group] and ChatTypeGroup[group][1]
            end
            for group, chatEvent in pairs(groups) do
                if not ChatFrame1:IsEventRegistered(chatEvent) then
                    ChatFrame_AddMessageGroup(ChatFrame1, group)
                end
            end
            colourChat()
            if live then
                enlargeChat()
            end
        end
        if startRecorderCamera then
            startRecorderCamera()
            startRecorderCamera = nil
        end
        return
    end

    local settings = WarcraftBuddyRecorderCamera
    local hideControls = settings and settings.hideControls == true
    local panel = CreateFrame("Frame", nil, UIParent)
    panel:SetSize(440, 56)
    panel:SetPoint("TOPLEFT", UIParent, "TOPLEFT", 28, -102)
    panel:SetFrameStrata("HIGH")

    local title = panel:CreateFontString(nil, "OVERLAY", "GameFontNormalLarge")
    title:SetPoint("TOPLEFT", panel, "TOPLEFT")
    title:SetText(live and ("Watching " .. UnitName("player") .. " live") or "Spectator camera")
    if hideControls then
        title:Hide()
    end

    local stopOrbit
    local function stopCameraOrbit()
        panel:SetScript("OnUpdate", nil)
        if stopOrbit then
            stopOrbit()
            stopOrbit = nil
        end
    end

    local function orbit(start, stop, finished)
        stopCameraOrbit()
        start(1)
        stopOrbit = stop
        local remaining = 0.55
        panel:SetScript("OnUpdate", function(_, elapsed)
            remaining = remaining - elapsed
            if remaining <= 0 then
                stopCameraOrbit()
                if finished then
                    finished()
                end
            end
        end)
    end
    panel:SetScript("OnHide", stopCameraOrbit)

    local function button(label, offset, action)
        local control = CreateFrame("Button", nil, panel, "UIPanelButtonTemplate")
        control:SetSize(105, 26)
        control:SetPoint("TOPLEFT", panel, "TOPLEFT", offset, -28)
        control:SetText(label)
        control:SetScript("OnClick", action)
        if hideControls then
            -- The transparent panel still drives the startup orbit timer.
            control:Hide()
        end
    end

    local function zoomOut(amount)
        CameraZoomOut(amount)
    end
    local function orbitLeft(finished)
        orbit(MoveViewLeftStart, MoveViewLeftStop, finished)
    end
    local function orbitRight(finished)
        orbit(MoveViewRightStart, MoveViewRightStop, finished)
    end

    button("Zoom in", 0, function() CameraZoomIn(5) end)
    button("Zoom out", 110, function() zoomOut(5) end)
    button("Orbit left", 220, function() orbitLeft() end)
    button("Orbit right", 330, function() orbitRight() end)

    if settings then
        startRecorderCamera = function()
            local function checkpoint()
                -- Initial world entry can finish before nearby models appear.
                -- Give the renderer time to populate the framing preview.
                local settle = settings.settleSeconds or 4
                startup:SetScript("OnUpdate", function(_, elapsed)
                    settle = settle - elapsed
                    if settle <= 0 then
                        startup:SetScript("OnUpdate", nil)
                        if settings.openRecount and Recount and Recount.MainWindow then
                            local window = Recount.MainWindow
                            window:SetClampedToScreen(true)
                            window:Show()
                            if settings.recountPlacement == "bottom-right" then
                                window:ClearAllPoints()
                                window:SetPoint("BOTTOMRIGHT", UIParent, "BOTTOMRIGHT", -16, 200)
                                if type(window.SavePosition) == "function" then
                                    window:SavePosition()
                                end
                            end
                        end
                        if settings.captureScreenshot ~= false then
                            Screenshot()
                        end
                    end
                end)
            end

            -- Begin on the first frame after entering the world.
            startup:SetScript("OnUpdate", function()
                startup:SetScript("OnUpdate", nil)
                if settings.zoomOut > 0 then
                    zoomOut(settings.zoomOut)
                end
                if settings.orbit == "left" then
                    orbitLeft(checkpoint)
                elseif settings.orbit == "right" then
                    orbitRight(checkpoint)
                else
                    checkpoint()
                end
            end)
        end
    end
end)
