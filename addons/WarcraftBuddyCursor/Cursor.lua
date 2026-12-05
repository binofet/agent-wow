-- An unprotected visual overlay; the game's contextual pointer and clicks remain intact.
local pointer = CreateFrame("Frame", nil, UIParent)
pointer:SetFrameStrata("TOOLTIP")
pointer:EnableMouse(false)
local rows, previousSize, previousScale = {}, nil, nil
-- A black silhouette with a white inset, drawn using solid UI textures.
local shape = {{0,1},{0,2},{0,3},{0,4},{0,5},{0,6},{0,7},{0,8},
    {0,9},{0,10},{0,11},{0,7},{0,3},{3,6},{4,7},{5,8}}
for i, span in ipairs(shape) do
    local edge = pointer:CreateTexture(nil, "BACKGROUND")
    edge:SetTexture(0, 0, 0, 1)
    local fill = pointer:CreateTexture(nil, "ARTWORK")
    fill:SetTexture(1, 1, 1, 1)
    rows[i] = {edge=edge, fill=fill, left=span[1], right=span[2]}
end
local function settings()
    if type(WarcraftBuddyCursorDB) ~= "table" then WarcraftBuddyCursorDB = {} end
    local db = WarcraftBuddyCursorDB
    if type(db.size) ~= "number" or db.size ~= db.size then db.size = 96 end
    db.size = math.max(32, math.min(192, db.size))
    return db
end
pointer:SetScript("OnUpdate", function()
    local db = settings()
    if db.enabled == false or IsMouselooking() then pointer:SetAlpha(0) else pointer:SetAlpha(1) end
    local scale = UIParent:GetEffectiveScale()
    if not scale or scale <= 0 then return end
    local unit = db.size / (16 * scale)
    if previousSize ~= db.size or previousScale ~= scale then
        pointer:SetWidth(db.size / scale)
        pointer:SetHeight(db.size / scale)
        for i, row in ipairs(rows) do
            row.edge:ClearAllPoints()
            row.edge:SetPoint("TOPLEFT", pointer, "TOPLEFT", row.left * unit, -(i-1) * unit)
            row.edge:SetWidth((row.right-row.left) * unit)
            row.edge:SetHeight(unit)
            row.fill:ClearAllPoints()
            row.fill:SetPoint("TOPLEFT", row.edge, "TOPLEFT", unit, 0)
            row.fill:SetWidth(math.max(0.01, row.right-row.left-2) * unit)
            row.fill:SetHeight(unit)
            if i > 1 and i < 16 and row.right-row.left > 2 then row.fill:Show() else row.fill:Hide() end
        end
        previousSize, previousScale = db.size, scale
    end
    local x, y = GetCursorPosition()
    pointer:ClearAllPoints()
    pointer:SetPoint("TOPLEFT", UIParent, "BOTTOMLEFT", x/scale, y/scale)
end)
SLASH_WARCRAFTBUDDYCURSOR1 = "/wbcursor"
SlashCmdList.WARCRAFTBUDDYCURSOR = function(message)
    local db = settings()
    message = string.lower((message or ""):match("^%s*(.-)%s*$"))
    if message == "off" then db.enabled = false
    elseif message == "on" then db.enabled = true
    elseif tonumber(message) then db.size = tonumber(message); db.enabled = true end
    settings()
    DEFAULT_CHAT_FRAME:AddMessage("Large cursor: " .. (db.enabled == false and "off" or tostring(db.size) .. " pixels") .. ". /wbcursor 96 | on | off")
end
