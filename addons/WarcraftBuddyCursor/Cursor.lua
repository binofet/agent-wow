-- A visual overlay only: contextual cursors, mouse input and clicks stay native.
local pointer = CreateFrame("Frame", nil, UIParent)
pointer:SetFrameStrata("TOOLTIP")
pointer:EnableMouse(false)
pointer:Hide()
local texture = pointer:CreateTexture(nil, "OVERLAY")
texture:SetTexture([[Interface\AddOns\WarcraftBuddyCursor\Pointer]])
texture:SetAllPoints(pointer)
texture:SetBlendMode("BLEND")
local previousSize, previousScale

local function clamp(size)
    if type(size) ~= "number" or size ~= size or size == math.huge or size == -math.huge then return 48 end
    return math.max(16, math.min(192, size))
end

pointer:RegisterEvent("ADDON_LOADED")
pointer:SetScript("OnEvent", function(self, event, name)
    if name ~= "WarcraftBuddyCursor" then return end
    if type(WarcraftBuddyCursorDB) ~= "table" then WarcraftBuddyCursorDB = {} end
    local db = WarcraftBuddyCursorDB
    if db.styleVersion ~= 2 then
        -- Migrate the earlier block cursor once, preserving a chosen on/off state.
        db.size = clamp((type(db.size) == "number" and db.size or 96) / 2)
        db.styleVersion = 2
    end
    db.size = clamp(db.size)
    self:UnregisterEvent("ADDON_LOADED")
    self:Show()
end)

pointer:SetScript("OnUpdate", function(self)
    local db = WarcraftBuddyCursorDB
    if type(db) ~= "table" then return end
    if db.enabled == false or IsMouselooking() then self:SetAlpha(0) else self:SetAlpha(1) end
    local scale = UIParent:GetEffectiveScale()
    if not scale or scale <= 0 then return end
    local size = clamp(db.size)
    if previousSize ~= size or previousScale ~= scale then
        self:SetWidth(size / scale)
        self:SetHeight(size / scale)
        previousSize, previousScale = size, scale
    end
    local x, y = GetCursorPosition()
    self:ClearAllPoints()
    -- The SVG's arrow tip is (14,10) in a 128-square canvas.
    self:SetPoint("TOPLEFT", UIParent, "BOTTOMLEFT", (x - size * 14 / 128) / scale, (y + size * 10 / 128) / scale)
end)

SLASH_WARCRAFTBUDDYCURSOR1 = "/wbcursor"
SlashCmdList.WARCRAFTBUDDYCURSOR = function(message)
    local db = WarcraftBuddyCursorDB
    if type(db) ~= "table" then return end
    message = string.lower((message or ""):match("^%s*(.-)%s*$"))
    if message == "off" then db.enabled = false
    elseif message == "on" then db.enabled = true
    elseif tonumber(message) then db.size = clamp(tonumber(message)); db.enabled = true end
    DEFAULT_CHAT_FRAME:AddMessage("Cursor: " .. (db.enabled == false and "off" or tostring(db.size) .. " pixels") .. ". /wbcursor 48 | on | off")
end
