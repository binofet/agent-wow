local startup = CreateFrame("Frame")
startup:RegisterEvent("PLAYER_LOGIN")
startup:RegisterEvent("PLAYER_ENTERING_WORLD")
startup:SetScript("OnEvent", function(_, event)
    local realm = GetRealmName()
    local partyChat = realm == "Buddy Live (Party Chat)"
    local live = realm == "Buddy Live" or partyChat
    if realm ~= "Buddy Playback" and not live then
        return
    end

    if event == "PLAYER_ENTERING_WORLD" then
        if partyChat and ChatFrame1 then
            if not ChatFrame1:IsEventRegistered("CHAT_MSG_PARTY") then
                ChatFrame_AddMessageGroup(ChatFrame1, "PARTY")
            end
            if not ChatFrame1:IsEventRegistered("CHAT_MSG_PARTY_LEADER") then
                ChatFrame_AddMessageGroup(ChatFrame1, "PARTY_LEADER")
            end
        end
        return
    end

    local panel = CreateFrame("Frame", nil, UIParent)
    panel:SetSize(440, 56)
    panel:SetPoint("TOPLEFT", UIParent, "TOPLEFT", 28, -102)
    panel:SetFrameStrata("HIGH")

    local title = panel:CreateFontString(nil, "OVERLAY", "GameFontNormalLarge")
    title:SetPoint("TOPLEFT", panel, "TOPLEFT")
    title:SetText(live and ("Watching " .. UnitName("player") .. " live") or "Spectator camera")

    local stopOrbit
    local function stopCameraOrbit()
        panel:SetScript("OnUpdate", nil)
        if stopOrbit then
            stopOrbit()
            stopOrbit = nil
        end
    end

    local function orbit(start, stop)
        stopCameraOrbit()
        start(1)
        stopOrbit = stop
        local remaining = 0.55
        panel:SetScript("OnUpdate", function(_, elapsed)
            remaining = remaining - elapsed
            if remaining <= 0 then
                stopCameraOrbit()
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
    end

    button("Zoom in", 0, function() CameraZoomIn(5) end)
    button("Zoom out", 110, function() CameraZoomOut(5) end)
    button("Orbit left", 220, function() orbit(MoveViewLeftStart, MoveViewLeftStop) end)
    button("Orbit right", 330, function() orbit(MoveViewRightStart, MoveViewRightStop) end)
end)
