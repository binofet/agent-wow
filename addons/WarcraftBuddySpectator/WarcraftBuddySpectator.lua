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
-- The 3.3.5 client's combat log can stall after the replayed login burst.
-- Damage keeps arriving and UNIT_COMBAT still fires, but
-- COMBAT_LOG_EVENT_UNFILTERED stops, so Recount records nothing. Clearing the
-- client's combat-log entries restarts it. Clear once the burst has passed,
-- then again whenever unit combat is not followed by a combat-log event.
local combatLogWatch
local function watchCombatLog()
    if combatLogWatch or type(CombatLogClearEntries) ~= "function" then
        if combatLogWatch then
            combatLogWatch.clearAt = GetTime() + 3
        end
        return
    end
    local watch = CreateFrame("Frame")
    combatLogWatch = watch
    watch.clearAt, watch.checkAt, watch.lastEvent = GetTime() + 3, nil, 0
    watch:RegisterEvent("COMBAT_LOG_EVENT_UNFILTERED")
    watch:RegisterEvent("UNIT_COMBAT")
    watch:SetScript("OnEvent", function(self, event)
        if event == "COMBAT_LOG_EVENT_UNFILTERED" then
            self.lastEvent = GetTime()
        elseif not self.checkAt then
            self.checkAt = GetTime() + 1
        end
    end)
    watch:SetScript("OnUpdate", function(self)
        local now = GetTime()
        local stalled = self.checkAt and now >= self.checkAt and self.lastEvent < self.checkAt - 1
        if self.checkAt and now >= self.checkAt then
            self.checkAt = nil
        end
        if stalled or self.clearAt and now >= self.clearAt then
            self.clearAt = nil
            CombatLogClearEntries()
        end
    end)
end
startup:RegisterEvent("PLAYER_LOGIN")
startup:RegisterEvent("PLAYER_ENTERING_WORLD")
-- The client mirrors the stored bar toggles after the first world entry.
startup:RegisterEvent("VARIABLES_LOADED")
startup:SetScript("OnEvent", function(_, event)
    local realm = GetRealmName()
    local partyChat = realm == "Buddy Live (Party Chat)"
    local live = realm == "Buddy Live" or partyChat
    if realm ~= "Buddy Playback" and not live then
        return
    end

    if event == "PLAYER_REGEN_ENABLED" or event == "VARIABLES_LOADED" then
        restoreCameraBindings()
        if live then
            showSpectatorActionBars()
        end
        return
    end
    if event == "PLAYER_ENTERING_WORLD" then
        restoreCameraBindings()
        watchCombatLog()
        if live then
            showSpectatorActionBars()
        end
        if ChatFrame1 then
            -- The playback realm stores no chat settings, so the frame can
            -- start without these groups. The live event feed is written as
            -- system lines.
            local groups = { SYSTEM = "CHAT_MSG_SYSTEM" }
            if partyChat then
                groups.PARTY = "CHAT_MSG_PARTY"
                groups.PARTY_LEADER = "CHAT_MSG_PARTY_LEADER"
            end
            for group, chatEvent in pairs(groups) do
                if not ChatFrame1:IsEventRegistered(chatEvent) then
                    ChatFrame_AddMessageGroup(ChatFrame1, group)
                end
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
                local settle = 4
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
                                window:SetPoint("BOTTOMRIGHT", UIParent, "BOTTOMRIGHT", -16, 150)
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
