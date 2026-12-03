local addon = CreateFrame("Frame")
addon:RegisterEvent("PLAYER_ENTERING_WORLD")

local colors = {
    background = {0.035, 0.065, 0.08, 0.98},
    plan = {0.04, 0.09, 0.105, 1},
    panel = {0.075, 0.12, 0.14, 1},
    edge = {0.21, 0.37, 0.39, 0.85},
    pale = {0.82, 0.91, 0.89, 1},
    muted = {0.62, 0.76, 0.75, 1},
    mesh = {0.27, 0.56, 0.53, 0.64},
    filtered = {0.38, 0.80, 0.72, 0.85},
    masked = {0.86, 0.37, 0.35, 0.95},
    edit = {0.76, 0.57, 0.94, 1},
    applied = {0.42, 0.78, 0.89, 1},
    appliedMask = {0.69, 0.39, 0.34, 0.95},
    selection = {1, 0.87, 0.49, 1},
    routes = {{0.27, 0.87, 1, 1}, {1, 0.62, 0.31, 1}, {0.85, 0.68, 1, 1}},
}
local stroke = "Interface\\AddOns\\WarcraftBuddyNavDebug\\Stroke"
local maxMeshLines = 3000
local inputSerial = 0

local function setSize(region, width, height)
    region:SetWidth(width)
    region:SetHeight(height)
end

local function tint(region, color)
    region:SetVertexColor(unpack(color))
end

local function background(frame, color)
    local texture = frame:CreateTexture(nil, "BACKGROUND")
    texture:SetAllPoints(frame)
    texture:SetTexture(1, 1, 1, 1)
    tint(texture, color)
    return texture
end

local function label(frame, text, x, y, width, color, font)
    local value = frame:CreateFontString(nil, "OVERLAY", font or "GameFontNormal")
    value:SetPoint("TOPLEFT", frame, "TOPLEFT", x, -y)
    if width then value:SetWidth(width) end
    value:SetJustifyH("LEFT")
    value:SetTextColor(unpack(color or colors.pale))
    value:SetText(text or "")
    return value
end

local function scrollingLabel(frame, name, x, y, width, height)
    local scroll = CreateFrame("ScrollFrame", name, frame, "UIPanelScrollFrameTemplate")
    scroll:SetPoint("TOPLEFT", frame, "TOPLEFT", x, -y)
    setSize(scroll, width, height)
    scroll:EnableMouseWheel(true)
    local contents = CreateFrame("Frame", nil, scroll)
    setSize(contents, width, height)
    scroll:SetScrollChild(contents)
    local text = label(contents, "", 0, 0, width, colors.pale, "GameFontHighlightSmall")
    return function(value)
        text:SetText(value)
        contents:SetHeight(math.max(height, text:GetStringHeight() + 4))
    end
end

local function button(frame, text, x, y, width, fn)
    local b = CreateFrame("Button", nil, frame, "UIPanelButtonTemplate")
    setSize(b, width, 23)
    b:SetPoint("TOPLEFT", frame, "TOPLEFT", x, -y)
    b:SetText(text)
    b:SetScript("OnClick", fn)
    return b
end

local function setEnabled(control, enabled)
    if enabled then control:Enable() else control:Disable() end
end

local function input(frame, x, y, width, value)
    inputSerial = inputSerial + 1
    local edit = CreateFrame("EditBox", "WarcraftBuddyNavDebugInput" .. inputSerial, frame, "InputBoxTemplate")
    setSize(edit, width, 22)
    edit:SetPoint("TOPLEFT", frame, "TOPLEFT", x, -y)
    edit:SetAutoFocus(false)
    edit:SetText(value or "")
    edit:SetScript("OnEscapePressed", edit.ClearFocus)
    return edit
end

local function closed(frame)
    frame:Hide()
end

local function clone(t)
    if type(t) ~= "table" then return t end
    local out = {}
    for key, value in pairs(t) do out[key] = clone(value) end
    return out
end

local function emptyDraft()
    return {polygons = {}, costs = {}, volumes = {}, links = {}}
end

local function samePolygonEdit(a, b)
    if a == nil or b == nil then return a == b end
    return a.flags == b.flags and a.area == b.area
end

local function validNumber(n)
    return type(n) == "number" and n == n and n ~= math.huge and n ~= -math.huge
end

local function areaNumber(text)
    local area = tonumber(text)
    if validNumber(area) and area >= 0 and area <= 63 and area == math.floor(area) then return area end
end

local function formatPoint(point)
    if not point or not validNumber(point[1]) or not validNumber(point[2]) or not validNumber(point[3]) then return "unavailable" end
    return ("%.2f, %.2f, %.2f"):format(point[1], point[2], point[3])
end

local function pointFromText(text)
    local point = {}
    for token in text:gmatch("[^,%s]+") do
        local value = tonumber(token)
        if not validNumber(value) or math.abs(value) > 40000 then return end
        point[#point + 1] = value
    end
    if #point == 3 then return point end
end

local function polygonCenter(vertices)
    local x, y, z = 0, 0, 0
    for _, v in ipairs(vertices) do
        x, y, z = x + v[1], y + v[2], z + v[3]
    end
    local count = #vertices
    return {x / count, y / count, z / count}
end

local function contains(vertices, x, y)
    local inside = false
    local a = vertices[#vertices]
    for _, b in ipairs(vertices) do
        if (a[2] > y) ~= (b[2] > y) and x < (b[1] - a[1]) * (y - a[2]) / (b[2] - a[2]) + a[1] then
            inside = not inside
        end
        a = b
    end
    return inside
end

local function grow(box, p)
    box.minX, box.maxX = math.min(box.minX, p[1]), math.max(box.maxX, p[1])
    box.minY, box.maxY = math.min(box.minY, p[2]), math.max(box.maxY, p[2])
end

local function emptyBox()
    return {minX = math.huge, maxX = -math.huge, minY = math.huge, maxY = -math.huge}
end

local function overlap(a, b)
    return a.minX <= b.maxX and a.maxX >= b.minX and a.minY <= b.maxY and a.maxY >= b.minY
end

local function jsonString(value)
    return '"' .. tostring(value):gsub('[%c\\"]', function(c)
        if c == '"' or c == '\\' then return '\\' .. c end
        return ("\\u%04x"):format(c:byte())
    end) .. '"'
end

local function jsonPoint(point)
    return ("[%.9g,%.9g,%.9g]"):format(unpack(point))
end

local function exportDraft(id, name, draft)
    local polys, costs, volumes, links = {}, {}, {}, {}
    local keys = {}
    for key in pairs(draft.polygons) do keys[#keys + 1] = key end
    table.sort(keys)
    for _, key in ipairs(keys) do
        local p = draft.polygons[key]
        local fields = {
            '"tile":' .. jsonString(p.tile), '"file":' .. jsonString(p.file),
            '"hash":' .. jsonString(p.hash), '"index":' .. p.index,
        }
        if p.flags ~= nil then fields[#fields + 1] = '"flags":' .. p.flags end
        if p.area ~= nil then fields[#fields + 1] = '"area":' .. p.area end
        polys[#polys + 1] = '{' .. table.concat(fields, ',') .. '}'
    end
    for area = 0, 63 do
        if draft.costs[area] ~= nil then
            costs[#costs + 1] = ('{"area":%d,"cost":%.9g}'):format(area, draft.costs[area])
        end
    end
    for _, volume in ipairs(draft.volumes) do
        local bindings = {}
        for _, tile in ipairs(volume.tiles or {}) do
            bindings[#bindings + 1] = ('{"tile":%s,"file":%s,"hash":%s}'):format(
                jsonString(tile.tile), jsonString(tile.file), jsonString(tile.hash))
        end
        volumes[#volumes + 1] = ('{"min":%s,"max":%s,"area":%d,"tiles":[%s]}'):format(
            jsonPoint(volume.min), jsonPoint(volume.max), volume.area, table.concat(bindings, ","))
    end
    for _, link in ipairs(draft.links) do
        links[#links + 1] = ('{"from":%s,"to":%s,"radius":%.9g,"bidirectional":%s}'):format(
            jsonPoint(link.from), jsonPoint(link.to), link.radius, tostring(link.bidirectional))
    end
    return ('{"assetId":%s,"label":%s,"polygons":[%s],"costs":[%s],"volumes":[%s],"links":[%s]}'):format(
        jsonString(id), jsonString(name), table.concat(polys, ","), table.concat(costs, ","),
        table.concat(volumes, ","), table.concat(links, ","))
end

-- Clip each texture to the plan rectangle before calculating its affine UVs.
local function clipLine(x1, y1, x2, y2, width, height)
    local dx, dy = x2 - x1, y2 - y1
    local low, high = 0, 1
    local function clip(p, q)
        if p == 0 then return q >= 0 end
        local t = q / p
        if p < 0 then low = math.max(low, t) else high = math.min(high, t) end
        return low <= high
    end
    if clip(-dx, x1) and clip(dx, width - x1) and clip(-dy, y1) and clip(dy, height - y1) then
        return x1 + dx * low, y1 + dy * low, x1 + dx * high, y1 + dy * high
    end
end

local function createNavDebug(data)
    local width, height = 1120, 651
    local planWidth, planHeight = 754, 485
    local frame = CreateFrame("Frame", "WarcraftBuddyNavDebugFrame", UIParent)
    setSize(frame, width, height)
    frame:SetFrameStrata("DIALOG")
    frame:SetScale(math.min(1, (UIParent:GetWidth() - 24) / width, (UIParent:GetHeight() - 28) / height))
    frame:SetPoint("CENTER")
    frame:EnableMouse(true)
    frame:SetMovable(true)
    frame:SetClampedToScreen(true)
    background(frame, colors.background)
    if UISpecialFrames then table.insert(UISpecialFrames, frame:GetName()) end

    local head = CreateFrame("Frame", nil, frame)
    setSize(head, width - 16, 60)
    head:SetPoint("TOPLEFT", frame, "TOPLEFT", 8, -8)
    head:EnableMouse(true)
    head:RegisterForDrag("LeftButton")
    head:SetScript("OnDragStart", function() frame:StartMoving() end)
    head:SetScript("OnDragStop", function() frame:StopMovingOrSizing() end)
    background(head, colors.panel)
    local title = data.variant and ("Navigation debug · Local trial " .. data.variant) or "Navigation debug"
    label(head, title, 12, 7, width - 150, colors.pale, "GameFontNormalLarge")
    label(head, ("Map %s    Asset %s"):format(tostring(data.mapId), tostring(data.assetId)), 12, 29, 1010, colors.muted, "GameFontHighlightSmall")
    if type(data.baseline) == "table" then
        local baseline = data.baseline
        local provenance = ("Recorded baseline · %s · Main %s · Probe artifact %s"):format(
            tostring(baseline.source), tostring(baseline.main):sub(1, 12), tostring(baseline.probeTime))
        label(head, provenance, 12, 44, width - 26, colors.selection, "GameFontHighlightSmall")
    end
    local openExpert
    button(head, "Expert tools", width - 209, 13, 101, function() openExpert() end)
    button(head, "Close", width - 102, 13, 68, function() frame:Hide() end)

    local sidebar = CreateFrame("Frame", nil, frame)
    setSize(sidebar, 324, 528)
    sidebar:SetPoint("TOPLEFT", frame, "TOPLEFT", 780, -70)
    background(sidebar, colors.panel)

    local plan = CreateFrame("Frame", nil, frame)
    setSize(plan, planWidth, planHeight)
    plan:SetPoint("TOPLEFT", frame, "TOPLEFT", 16, -106)
    plan:EnableMouse(true)
    plan:EnableMouseWheel(true)
    background(plan, colors.plan)

    local tiles, tileIndex, polygons, polygonsByRef = data.tiles or {}, {}, {}, {}
    local tileBounds, actorColors, routeRefs = {}, {}, {}
    local viewBox = emptyBox()
    for index, tile in ipairs(tiles) do
        tileIndex[tile.id], tileBounds[tile.id] = index, emptyBox()
    end
    for _, p in ipairs(data.polygons or {}) do
        if #p.vertices >= 3 then
            local bounds = emptyBox()
            for _, vertex in ipairs(p.vertices) do
                grow(bounds, vertex)
                grow(viewBox, vertex)
                if tileBounds[p.tile] then grow(tileBounds[p.tile], vertex) end
            end
            polygons[#polygons + 1] = {value = p, bounds = bounds, center = polygonCenter(p.vertices)}
            polygonsByRef[tostring(p.ref)] = p
        end
    end
    for index, actor in ipairs(data.actors or {}) do
        actorColors[actor.name] = colors.routes[(index - 1) % #colors.routes + 1]
    end
    local baselineRoutes = data.routes or {}
    local visibleRoutes = baselineRoutes
    local function showRoutes(routes)
        visibleRoutes, routeRefs = routes, {}
        for index, route in ipairs(routes) do
            local color = actorColors[route.name] or colors.routes[(index - 1) % #colors.routes + 1]
            for _, ref in ipairs(route.corridor or {}) do routeRefs[tostring(ref)] = color end
        end
    end
    showRoutes(visibleRoutes)
    local defaultBox = data.bounds or viewBox
    if not validNumber(defaultBox.minX) or not validNumber(defaultBox.maxX) or not validNumber(defaultBox.minY) or not validNumber(defaultBox.maxY) then
        defaultBox = {minX = -1, minY = -1, maxX = 1, maxY = 1}
    end

    if type(WarcraftBuddyNavProjects) ~= "table" then WarcraftBuddyNavProjects = {} end
    local project = WarcraftBuddyNavProjects[data.assetId]
    if type(project) ~= "table" then
        local draft = emptyDraft()
        for _, setting in ipairs(data.costs or {}) do
            draft.costs[setting.area] = setting.cost
        end
        project = {draft = draft, undo = {}, versions = {}, serial = 0}
        WarcraftBuddyNavProjects[data.assetId] = project
    end
    local applied = {draft = clone(project.localApplied or emptyDraft()), routes = baselineRoutes, name = data.variant or "Baseline"}
    project.polygonUndo = project.polygonUndo or {}
    local preview, pending, remotePreview, connected, routeSummary
    local function pendingPolygons()
        local result = {}
        for ref, edit in pairs(project.draft.polygons) do
            if not samePolygonEdit(edit, applied.draft.polygons[ref]) then result[#result + 1] = ref end
        end
        for ref in pairs(applied.draft.polygons) do
            if not project.draft.polygons[ref] then result[#result + 1] = ref end
        end
        return result
    end
    local view = {x = 0, y = 0, scale = 1}
    local selected, chosenTile, tileFilter
    local drag
    local layers = {{}, {}, {}}
    local markerTexts = {}
    local redraw, refreshInspection, selectPolygon

    local function worldToPlan(x, y)
        return planWidth / 2 + (x - view.x) * view.scale, planHeight / 2 + (y - view.y) * view.scale
    end

    local function planToWorld(x, y)
        return (x - planWidth / 2) / view.scale + view.x, (y - planHeight / 2) / view.scale + view.y
    end

    local function cursor()
        local x, y = GetCursorPosition()
        local scale = plan:GetEffectiveScale()
        return x / scale - plan:GetLeft(), y / scale - plan:GetBottom()
    end

    local function fit(box)
        if not box or box.minX == math.huge then box = defaultBox end
        view.x, view.y = (box.minX + box.maxX) / 2, (box.minY + box.maxY) / 2
        view.scale = math.max(0.05, math.min(40, (planWidth - 46) / math.max(1, box.maxX - box.minX), (planHeight - 46) / math.max(1, box.maxY - box.minY)))
    end

    local lineCount = {0, 0, 0}
    local function line(layer, x1, y1, x2, y2, color, thickness)
        if layer == 1 and lineCount[1] >= maxMeshLines then return end
        x1, y1, x2, y2 = clipLine(x1, y1, x2, y2, planWidth, planHeight)
        if not x1 then return end
        local dx, dy = x2 - x1, y2 - y1
        local length = math.sqrt(dx * dx + dy * dy)
        if length < 0.10 then return end
        local left, right = math.max(0, math.min(x1, x2) - thickness), math.min(planWidth, math.max(x1, x2) + thickness)
        local bottom, top = math.max(0, math.min(y1, y2) - thickness), math.min(planHeight, math.max(y1, y2) + thickness)
        local function uv(x, y)
            local cross = ((x - x1) * -dy + (y - y1) * dx) / length
            return 0.5, 0.5 + cross * 4 / (128 * thickness)
        end
        local ulU, ulV = uv(left, top)
        local llU, llV = uv(left, bottom)
        local urU, urV = uv(right, top)
        local lrU, lrV = uv(right, bottom)
        lineCount[layer] = lineCount[layer] + 1
        local index = lineCount[layer]
        local texture = layers[layer][index]
        if not texture then
            texture = plan:CreateTexture(nil, ({"BORDER", "ARTWORK", "OVERLAY"})[layer])
            texture:SetTexture(stroke)
            layers[layer][index] = texture
        end
        texture:ClearAllPoints()
        texture:SetPoint("BOTTOMLEFT", plan, "BOTTOMLEFT", left, bottom)
        setSize(texture, right - left, top - bottom)
        texture:SetTexCoord(ulU, ulV, llU, llV, urU, urV, lrU, lrV)
        tint(texture, color)
        texture:Show()
    end

    local function worldLine(layer, a, b, color, thickness)
        if a and b and validNumber(a[1]) and validNumber(a[2]) and validNumber(b[1]) and validNumber(b[2]) then
            local x1, y1 = worldToPlan(a[1], a[2])
            local x2, y2 = worldToPlan(b[1], b[2])
            line(layer, x1, y1, x2, y2, color, thickness)
        end
    end

    local function polygonLines(p, color, thickness, layer)
        local a = p.vertices[#p.vertices]
        for _, b in ipairs(p.vertices) do
            worldLine(layer, a, b, color, thickness)
            a = b
        end
    end

    local function cross(point, color, projected)
        if not point or not validNumber(point[1]) or not validNumber(point[2]) then return end
        local x, y = worldToPlan(point[1], point[2])
        if projected then
            line(3, x - 5, y, x, y + 5, color, 2)
            line(3, x, y + 5, x + 5, y, color, 2)
            line(3, x + 5, y, x, y - 5, color, 2)
            line(3, x, y - 5, x - 5, y, color, 2)
        else
            line(3, x - 5, y, x + 5, y, color, 2)
            line(3, x, y - 5, x, y + 5, color, 2)
        end
        return x, y
    end

    local summary = label(frame, "", 18, 605, 1084, colors.muted, "GameFontHighlightSmall")
    local message = label(frame, "", 18, 624, 1084, colors.selection, "GameFontHighlightSmall")

    redraw = function()
        for i = 1, 3 do lineCount[i] = 0 end
        local lowX, lowY = planToWorld(0, 0)
        local highX, highY = planToWorld(planWidth, planHeight)
        local visible = {minX = lowX, minY = lowY, maxX = highX, maxY = highY}
        local count = 0
        for _, item in ipairs(polygons) do
            local p = item.value
            if (not tileFilter or p.tile == tileFilter) and overlap(item.bounds, visible) then
                local ref = tostring(p.ref)
                local draft = project.draft.polygons[ref]
                local publishedEdit = applied.draft.polygons[ref]
                local route = routeRefs[ref]
                local color = route or (chosenTile == p.tile and colors.filtered or colors.mesh)
                if not samePolygonEdit(draft, publishedEdit) then
                    color = draft and draft.flags == 0 and colors.masked or colors.edit
                elseif publishedEdit then
                    color = publishedEdit.flags == 0 and colors.appliedMask or colors.applied
                end
                polygonLines(p, color, route and 2 or 1, (route or draft or publishedEdit) and 2 or 1)
                count = count + 1
            end
        end
        if selected then polygonLines(selected.value, colors.selection, 3, 3) end
        for index, route in ipairs(visibleRoutes) do
            local color = actorColors[route.name] or colors.routes[(index - 1) % #colors.routes + 1]
            local chain = route.funnel or {}
            for i = 2, #chain do worldLine(3, chain[i - 1], chain[i], color, 3) end
        end
        for _, volume in ipairs(project.draft.volumes) do
            local first, last = volume.min, volume.max
            local p1, p2 = {first[1], last[2]}, {last[1], first[2]}
            worldLine(2, first, p1, colors.edit, 2)
            worldLine(2, p1, last, colors.edit, 2)
            worldLine(2, last, p2, colors.edit, 2)
            worldLine(2, p2, first, colors.edit, 2)
        end
        for _, link in ipairs(project.draft.links) do
            worldLine(2, link.from, link.to, colors.edit, 2)
            cross(link.from, colors.edit, true)
            cross(link.to, colors.edit, true)
        end
        for index, actor in ipairs(data.actors or {}) do
            local color = actorColors[actor.name] or colors.selection
            worldLine(3, actor.feet, actor.projected, color, 2)
            cross(actor.projected, color, true)
            local x, y = cross(actor.feet, color, false)
            local text = markerTexts[index]
            if not text then
                text = plan:CreateFontString(nil, "OVERLAY", "GameFontNormalSmall")
                text:SetText(actor.name or "")
                text:SetTextColor(unpack(color))
                markerTexts[index] = text
            end
            if x and x >= 0 and x < planWidth - 46 and y >= 0 and y < planHeight - 12 then
                text:ClearAllPoints()
                text:SetPoint("BOTTOMLEFT", plan, "BOTTOMLEFT", x + 7, y + 4)
                text:Show()
            else
                text:Hide()
            end
        end
        for layer, textures in ipairs(layers) do
            for index = lineCount[layer] + 1, #textures do textures[index]:Hide() end
        end
        local yardSize = view.scale > 15 and 5 or view.scale > 4 and 20 or 100
        local pixels = yardSize * view.scale
        line(3, 14, 16, 14 + pixels, 16, colors.pale, 2)
        for index = lineCount[3] + 1, #layers[3] do layers[3][index]:Hide() end
        summary:SetText(("%d of %d polygons in view    %d tiles    Scale bar %d yd    + feet    Diamond projection    Routes in buddy colors%s"):format(
            count, #polygons, #tiles, yardSize, lineCount[1] >= maxMeshLines and "    Zoom for complete edge detail" or ""))
    end

    local tileReadout = label(frame, "", 402, 78, 363, colors.muted, "GameFontHighlightSmall")
    local inspected = label(sidebar, "", 11, 35, 302, colors.pale, "GameFontHighlightSmall")
    local actions = label(sidebar, "", 11, 176, 302, colors.muted, "GameFontHighlightSmall")
    local setActorsText = scrollingLabel(sidebar, "WarcraftBuddyNavDebugActorsScroll", 11, 227, 282, 173)
    local setRoutesText = scrollingLabel(sidebar, "WarcraftBuddyNavDebugRoutesScroll", 11, 431, 282, 88)
    label(sidebar, "Polygon and tile", 11, 12, 302)
    label(sidebar, "Buddy positions", 11, 204, 302)
    local routeTitle = label(sidebar, "Route observations", 11, 408, 302)
    label(sidebar, "Area", 12, 121, 27, colors.muted, "GameFontHighlightSmall")
    local editArea = input(sidebar, 43, 113, 37, "0")
    local editCost
    local previewButton, applyButton, undoButton
    local openedEditor, openedReview

    local function refreshAreaCost()
        local area = areaNumber(editArea:GetText())
        if editCost then editCost:SetText(tostring(area and project.draft.costs[area] or 1)) end
    end

    refreshInspection = function()
        local tile = chosenTile and tiles[tileIndex[chosenTile]]
        tileReadout:SetText(tile and ("%s %s    %s"):format(tileFilter and "Viewing tile" or "Selected tile", tile.id, tile.file or "") or "Showing all tiles")
        local fields = {}
        if selected then
            local p = selected.value
            local change = project.draft.polygons[tostring(p.ref)]
            local activeEdit = applied.draft.polygons[tostring(p.ref)]
            local flags, area = change and change.flags or p.flags, change and change.area or p.area
            local tag = not samePolygonEdit(change, activeEdit) and "    Draft" or (activeEdit and "    Applied" or "")
            fields[#fields + 1] = ("Ref %s    Polygon %s"):format(tostring(p.ref), tostring(p.index))
            fields[#fields + 1] = ("Flags %d    Area %d%s"):format(flags, area, tag)
        else
            fields[#fields + 1] = "Click a polygon to inspect or edit it."
        end
        if tile then
            fields[#fields + 1] = ("Tile %s    Layer %s"):format(tile.id, tostring(tile.layer))
            local clearance = {tile.radius, tile.height, tile.climb}
            for i = 1, 3 do clearance[i] = validNumber(clearance[i]) and ("%.2f"):format(clearance[i]) or "?" end
            fields[#fields + 1] = ("Baked radius %s    height %s    climb %s yd"):format(unpack(clearance))
        end
        inspected:SetText(table.concat(fields, "\n"))
        local changes = #pendingPolygons()
        local state = pending and "Waiting for local realm" or (preview and "Draft preview ready"
            or (changes > 0 and ("Draft: %d polygon edit(s)"):format(changes) or "Polygon draft matches applied") )
        actions:SetText(("Applied: %s\n%s"):format(connected and applied.name or "Waiting to sync", state))
        if preview then
            routeTitle:SetText("Draft preview routes")
        else
            routeTitle:SetText(applied.id and "Applied local routes" or "Baseline routes")
        end
        if previewButton then
            setEnabled(previewButton, not pending and (not connected or changes > 0))
            setEnabled(applyButton, not pending and connected and changes == 1 and preview ~= nil)
            setEnabled(undoButton, not pending and (changes > 0 or remotePreview or applied.id ~= nil))
        end
        local actors = {}
        for _, actor in ipairs(data.actors or {}) do
            local color = actorColors[actor.name] or colors.selection
            local tag = ("|cff%02x%02x%02x"):format(color[1] * 255, color[2] * 255, color[3] * 255)
            local horizontal = actor.projected and validNumber(actor.horizontal) and ("%.2f yd"):format(actor.horizontal) or "unavailable"
            local vertical = actor.projected and validNumber(actor.vertical) and ("%+.2f yd"):format(actor.vertical) or "unavailable"
            local nearest = actor.projected and actor.ref or "unavailable"
            local attachment = actor.attachedRef == nearest and "Nearest and attached" or "Nearest"
            local detail = ("%s%s|r  %s\nFeet %s\nProjection %s\n%s %s    Offset %s / %s"):format(
                tag, actor.name or "Buddy", actor.refusal or "", formatPoint(actor.feet),
                formatPoint(actor.projected), attachment, tostring(nearest), horizontal, vertical)
            if actor.attachedRef and actor.attachedRef ~= nearest then
                detail = detail .. "\nAttached " .. tostring(actor.attachedRef)
            end
            actors[#actors + 1] = detail
        end
        setActorsText(#actors > 0 and table.concat(actors, "\n\n") or "No buddy positions in this capture.")
        local routes = {}
        for _, route in ipairs(routeSummary or visibleRoutes) do
            local shape = route.count and ("%d corridor refs"):format(route.count)
                or ("%d refs / %d points"):format(#(route.corridor or {}), #(route.funnel or {}))
            routes[#routes + 1] = ("%s  %s    %s"):format(route.name or "Buddy", route.status or "", shape)
            if route.plannerRefusal and route.plannerRefusal ~= "" then routes[#routes + 1] = tostring(route.plannerRefusal) end
            if route.windowNote and route.windowNote ~= "" then routes[#routes + 1] = tostring(route.windowNote) end
        end
        setRoutesText(#routes > 0 and table.concat(routes, "\n") or "No routes in this capture.")
    end

    local function report(text)
        message:SetText(text)
    end

    local function rememberDraft()
        project.undo[#project.undo + 1] = clone(project.draft)
        if #project.undo > 20 then table.remove(project.undo, 1) end
    end

    local function change(description, apply, polygonOnly)
        if polygonOnly then
            local history = project.polygonUndo
            history[#history + 1] = clone(project.draft.polygons)
            if #history > 20 then table.remove(history, 1) end
        else
            rememberDraft()
        end
        apply(project.draft)
        preview = nil
        routeSummary = applied.summary
        showRoutes(applied.routes)
        report(description)
        refreshInspection()
        redraw()
    end

    selectPolygon = function(item)
        selected = item
        if item then
            local p = item.value
            local edit = project.draft.polygons[tostring(p.ref)]
            chosenTile = p.tile
            editArea:SetText(tostring(edit and edit.area or p.area))
            refreshAreaCost()
        end
        refreshInspection()
        redraw()
    end

    local function selectAt(x, y)
        local wx, wy = planToWorld(x, y)
        local altitude = 0
        for _, actor in ipairs(data.actors or {}) do
            local point = actor.projected or actor.feet
            if point and validNumber(point[3]) then altitude = point[3] break end
        end
        local match, distance
        for _, item in ipairs(polygons) do
            local p, bounds = item.value, item.bounds
            if (not tileFilter or p.tile == tileFilter) and wx >= bounds.minX and wx <= bounds.maxX and wy >= bounds.minY and wy <= bounds.maxY and contains(p.vertices, wx, wy) then
                local delta = math.abs(altitude - item.center[3])
                if not match or delta < distance then match, distance = item, delta end
            end
        end
        if match and IsShiftKeyDown() then
            tileFilter = match.value.tile
            fit(tileBounds[tileFilter])
        end
        selectPolygon(match)
    end

    local function showAll()
        tileFilter = nil
        fit(defaultBox)
        refreshInspection()
        redraw()
    end

    local function stepTile(delta)
        if #tiles == 0 then return end
        local index = tileIndex[chosenTile] or (delta > 0 and 0 or 1)
        chosenTile = tiles[(index + delta - 1) % #tiles + 1].id
        tileFilter = chosenTile
        fit(tileBounds[chosenTile])
        selectPolygon(nil)
    end

    button(frame, "Fit all", 16, 71, 66, showAll)
    button(frame, "Prev tile", 90, 71, 80, function() stepTile(-1) end)
    button(frame, "Next tile", 177, 71, 80, function() stepTile(1) end)
    label(frame, "Wheel zoom   Drag pan   Shift+click tile", 267, 74, 130, colors.muted, "GameFontHighlightSmall")
    label(frame, "3D triangles show the baseline mesh.", 18, 635, 729, colors.muted, "GameFontHighlightSmall")

    plan:SetScript("OnMouseDown", function(_, mouseButton)
        if mouseButton ~= "LeftButton" and mouseButton ~= "RightButton" then return end
        local x, y = cursor()
        drag = {x = x, y = y, viewX = view.x, viewY = view.y, button = mouseButton}
    end)
    plan:SetScript("OnUpdate", function(_, elapsed)
        if not drag then return end
        drag.elapsed = (drag.elapsed or 0) + elapsed
        if drag.elapsed < 0.045 then return end
        drag.elapsed = 0
        local x, y = cursor()
        local dx, dy = x - drag.x, y - drag.y
        if not drag.moved and math.abs(dx) + math.abs(dy) < 4 then return end
        local wx, wy = drag.viewX - dx / view.scale, drag.viewY - dy / view.scale
        if wx == view.x and wy == view.y then return end
        drag.moved, view.x, view.y = true, wx, wy
        redraw()
    end)
    plan:SetScript("OnMouseUp", function(_, mouseButton)
        if not drag or drag.button ~= mouseButton then return end
        local x, y = cursor()
        local dx, dy = x - drag.x, y - drag.y
        if drag.moved or math.abs(dx) + math.abs(dy) >= 4 then
            view.x, view.y = drag.viewX - dx / view.scale, drag.viewY - dy / view.scale
            redraw()
        elseif mouseButton == "LeftButton" then
            selectAt(x, y)
        end
        drag = nil
    end)
    plan:SetScript("OnMouseWheel", function(_, delta)
        if drag then return end
        local px, py = cursor()
        local x, y = planToWorld(px, py)
        view.scale = math.max(0.05, math.min(40, view.scale * 1.25 ^ delta))
        local zoomedX, zoomedY = planToWorld(px, py)
        view.x, view.y = view.x + x - zoomedX, view.y + y - zoomedY
        redraw()
    end)
    plan:SetScript("OnHide", function() drag = nil end)

    local function editPolygon(field, value, description)
        if not selected then report("Select a polygon first.") return end
        if pending then report("Wait for the local realm to respond.") return end
        local p = selected.value
        local tile = tiles[tileIndex[p.tile]]
        if not tile or type(tile.hash) ~= "string" or type(tile.file) ~= "string" then
            report("This polygon has no source tile identity.")
            return
        end
        local ref = tostring(p.ref)
        for _, other in ipairs(pendingPolygons()) do
            if ref ~= other then report("Preview and apply or undo the pending polygon before editing another.") return end
        end
        local current = project.draft.polygons[ref]
        if value == p[field] then value = nil end
        if (current and current[field] or nil) == value then report("Polygon already has that value.") return end
        change(description, function(draft)
            local edit = draft.polygons[ref] or {tile = p.tile, file = tile.file, hash = tile.hash, index = p.index}
            edit[field] = value
            draft.polygons[ref] = (edit.flags ~= nil or edit.area ~= nil) and edit or nil
        end, true)
    end

    button(sidebar, "Set area", 86, 112, 64, function()
        local area = areaNumber(editArea:GetText())
        if not area then report("Area must be an integer from 0 through 63.") return end
        editPolygon("area", area, "Polygon area changed in the draft.")
        refreshAreaCost()
    end)
    button(sidebar, "Mask", 155, 112, 63, function() editPolygon("flags", 0, "Polygon masked in the draft.") end)
    button(sidebar, "Restore", 222, 112, 92, function() editPolygon("flags", nil, "Source flags restored in the draft.") end)
    editArea:SetScript("OnEnterPressed", function(self) self:ClearFocus() refreshAreaCost() end)

    local transport = CreateFrame("Frame")
    local response
    local function finishRequest()
        pending, response = nil, nil
        transport:SetScript("OnUpdate", nil)
    end

    local function request(operation, payload)
        if pending then return end
        local target = UnitName("player")
        if type(target) ~= "string" or target == "" then
            report("The local viewer character name is unavailable.")
            return
        end
        pending = operation
        report(({F = "Syncing local versions...", P = "Checking the draft...", A = "Applying a local version...", U = "Undoing the local change..."})[operation])
        refreshInspection()
        local ok = pcall(SendAddonMessage, "WBNAV", payload or operation, "WHISPER", target)
        if not ok then
            finishRequest()
            report("The local navigation message could not be sent.")
            refreshInspection()
            return
        end
        local time = 0
        transport:SetScript("OnUpdate", function(_, elapsed)
            time = time + elapsed
            if time < 20 then return end
            finishRequest()
            connected, preview = nil, nil
            routeSummary = applied.summary
            showRoutes(applied.routes)
            report("The local realm did not confirm the request. Click Preview to sync.")
            refreshInspection()
            redraw()
        end)
    end

    local function receiveFrame(result)
        local operation = pending
        finishRequest()
        connected = true
        remotePreview = result.phase == "preview"
        local routes = result.routes
        if result.phase == "baseline" then routes = baselineRoutes end
        routeSummary = #result.routes > 0 and result.routes or nil
        if remotePreview then
            preview = true
            project.draft.polygons = result.edits
        else
            local unsent, locals = {}, project.draft.polygons
            if operation == "F" then
                for _, ref in ipairs(pendingPolygons()) do unsent[#unsent + 1] = ref end
            end
            preview = nil
            local active = emptyDraft()
            active.polygons = result.edits
            local id = result.phase == "applied" and result.version or nil
            applied = {draft = active, routes = routes, summary = routeSummary, name = id or "Baseline", id = id}
            project.localApplied = clone(active)
            project.draft.polygons = clone(active.polygons)
            for _, ref in ipairs(unsent) do project.draft.polygons[ref] = locals[ref] end
            if operation ~= "F" then project.polygonUndo = {} end
        end
        showRoutes(routes)
        report(result.notice ~= "" and result.notice or (remotePreview and "Draft preview ready." or "Local navigation state updated."))
        selectPolygon(selected)
    end

    transport:RegisterEvent("CHAT_MSG_ADDON")
    transport:SetScript("OnEvent", function(_, _, prefix, text, channel, sender)
        if not pending or prefix ~= "WBNAV" or channel ~= "WHISPER" or type(text) ~= "string" then return end
        if sender and sender ~= "" and sender:match("^[^-]+") ~= UnitName("player") then return end
        local code, payload = text:match("^([^|]+)|?(.*)$")
        if code == "X" then
            finishRequest()
            report(payload)
            refreshInspection()
        elseif code == "B" then
            local phase, version, notice = payload:match("^([^|]+)|([^|]*)|(.*)$")
            local allowed = (phase == "preview" and (pending == "P" or pending == "F"))
                or ((phase == "baseline" or phase == "applied") and pending ~= "P")
            if allowed then
                response = {phase = phase, version = version, notice = notice, edits = {}, routes = {}, byName = {}}
            end
        elseif response then
            if code == "G" then
                local ref, flags, area = payload:match("^(%d+)|(%d+)|(%d+)$")
                local p = polygonsByRef[ref]
                local tile = p and tiles[tileIndex[p.tile]]
                flags, area = tonumber(flags), areaNumber(area)
                if tile and flags and flags <= 65535 and area then
                    local edit = {tile = p.tile, file = tile.file, hash = tile.hash, index = p.index}
                    if flags ~= p.flags then edit.flags = flags end
                    if area ~= p.area then edit.area = area end
                    if edit.flags ~= nil or edit.area ~= nil then response.edits[ref] = edit end
                end
            elseif code == "Q" then
                local actor, count, status = payload:match("^([^|]+)|(%d+)|(.*)$")
                if actor then
                    local route = {name = actor, count = tonumber(count), status = status, corridor = {}, funnel = {}}
                    response.routes[#response.routes + 1] = route
                    response.byName[actor] = route
                end
            elseif code == "C" or code == "T" or code == "R" then
                local actor, detail = payload:match("^([^|]+)|(.*)$")
                local route = response.byName[actor]
                if route and code == "C" and detail:match("^%d+$") then
                    route.corridor[#route.corridor + 1] = detail
                elseif route and code == "T" then
                    local point = pointFromText(detail:gsub("|", ","))
                    if point then route.funnel[#route.funnel + 1] = point end
                elseif route and code == "R" then
                    route.plannerRefusal = detail
                end
            elseif code == "E" then
                receiveFrame(response)
            end
        end
    end)

    previewButton = button(sidebar, "Preview", 11, 143, 81, function()
        if not connected then request("F") return end
        local refs = pendingPolygons()
        if #refs ~= 1 then report("Preview accepts one draft polygon. Use Undo or Expert tools for older multi-polygon drafts.") return end
        local ref = refs[1]
        local p = polygonsByRef[ref]
        if not p then report("This draft polygon is outside the current capture.") return end
        local draft, published = project.draft.polygons[ref] or {}, applied.draft.polygons[ref] or {}
        local flags = draft.flags ~= published.flags and (draft.flags or p.flags) or ""
        local area = draft.area ~= published.area and (draft.area or p.area) or ""
        request("P", ("P|%s|%s|%s"):format(ref, flags, area))
    end)
    applyButton = button(sidebar, "Apply local version", 98, 143, 137, function()
        if preview then request("A") end
    end)
    undoButton = button(sidebar, "Undo", 241, 143, 73, function()
        if remotePreview then request("U") return end
        if #pendingPolygons() > 0 then
            project.draft.polygons = table.remove(project.polygonUndo) or clone(applied.draft.polygons)
            preview, routeSummary = nil, applied.summary
            showRoutes(applied.routes)
            report("Last draft polygon edit undone.")
            selectPolygon(selected)
        elseif applied.id then
            request("U")
        end
    end)

    local function modal(title, w, h)
        local dialog = CreateFrame("Frame", nil, frame)
        setSize(dialog, w, h)
        dialog:SetPoint("CENTER", 0, 12)
        dialog:SetFrameStrata("FULLSCREEN_DIALOG")
        dialog:EnableMouse(true)
        background(dialog, colors.panel)
        label(dialog, title, 14, 12, w - 94, colors.pale, "GameFontNormalLarge")
        button(dialog, "Close", w - 78, 9, 64, function() closed(dialog) end)
        dialog:Hide()
        return dialog
    end

    do
        local dialog = modal("Expert tools", 470, 207)
        label(dialog, "Edit route query costs by Detour area", 15, 48, 434)
        label(dialog, "Area", 15, 79, 39, colors.muted, "GameFontHighlightSmall")
        label(dialog, "Cost", 114, 79, 39, colors.muted, "GameFontHighlightSmall")
        local expertArea = input(dialog, 57, 71, 44, "0")
        editCost = input(dialog, 156, 71, 58, "1")
        local costMessage = label(dialog, "", 15, 103, 433, colors.muted, "GameFontHighlightSmall")
        local function loadCost()
            local area = areaNumber(expertArea:GetText())
            editCost:SetText(tostring(area and project.draft.costs[area] or 1))
        end
        expertArea:SetScript("OnEnterPressed", function(self) self:ClearFocus() loadCost() end)
        button(dialog, "Read cost", 222, 70, 85, loadCost)
        button(dialog, "Set cost", 313, 70, 74, function()
            local area, cost = areaNumber(expertArea:GetText()), tonumber(editCost:GetText())
            if not area or not validNumber(cost) or cost < 1 or cost > 1000 then
                costMessage:SetText("Use an area from 0 through 63 and a cost from 1 through 1000.")
                return
            end
            local value = cost ~= 1 and cost or nil
            if project.draft.costs[area] == value then return end
            change("Area cost added to the draft.", function(draft) draft.costs[area] = value end)
            costMessage:SetText("Cost updated. Use Preview to recalculate routes.")
        end)
        button(dialog, "Draft snapshots and JSON", 15, 135, 198, function() dialog:Hide() openedReview() end)
        button(dialog, "Volume and link drafts", 223, 135, 196, function() dialog:Hide() openedEditor() end)
        button(dialog, "Undo expert edit", 15, 166, 124, function()
            local previous = table.remove(project.undo)
            if not previous then costMessage:SetText("There are no expert draft changes to undo.") return end
            project.draft.costs, project.draft.volumes, project.draft.links = previous.costs, previous.volumes, previous.links
            loadCost()
            costMessage:SetText("Last expert draft change undone.")
            redraw()
        end)
        openExpert = function()
            expertArea:SetText(editArea:GetText())
            loadCost()
            costMessage:SetText("")
            dialog:Show()
        end
    end

    do
        local dialog = modal("Revisions and JSON export", 603, 426)
        local revisionName = input(dialog, 105, 50, 475, "")
        revisionName:SetMaxLetters(85)
        label(dialog, "Draft label", 14, 54, 78)
        local revisionText = label(dialog, "", 15, 126, 569, colors.muted, "GameFontHighlightSmall")
        label(dialog, "JSON for host materialization or preview    Ctrl+C to copy", 15, 155, 564, colors.pale, "GameFontHighlightSmall")
        label(dialog, "Volumes paint existing polygons. Link annotations and collision changes require a host rebake.", 15, 398, 566, colors.muted, "GameFontHighlightSmall")
        local scroll = CreateFrame("ScrollFrame", "WarcraftBuddyNavDebugExportScroll", dialog, "UIPanelScrollFrameTemplate")
        scroll:SetPoint("TOPLEFT", dialog, "TOPLEFT", 15, -173)
        setSize(scroll, 546, 209)
        scroll:EnableMouseWheel(true)
        local export = CreateFrame("EditBox", nil, scroll)
        setSize(export, 540, 209)
        export:SetMultiLine(true)
        export:SetAutoFocus(false)
        export:SetFontObject(GameFontHighlightSmall)
        export:SetTextInsets(5, 5, 5, 5)
        export:SetScript("OnEscapePressed", export.ClearFocus)
        scroll:SetScrollChild(export)
        background(scroll, colors.plan)
        local viewing

        local function review()
            local revision = viewing and project.versions[viewing]
            revisionText:SetText(revision and ("Saved revision %d of %d    %s"):format(viewing, #project.versions, revision.label)
                or ("Current draft    %d saved revision(s)"):format(#project.versions))
            export:SetText(exportDraft(data.assetId, revision and revision.label or revisionName:GetText(), revision and revision.draft or project.draft))
            export:ClearFocus()
            export:SetCursorPosition(0)
            scroll:SetVerticalScroll(0)
        end

        local function browse(delta)
            if #project.versions == 0 then return end
            local index = viewing or (delta > 0 and 0 or #project.versions + 1)
            viewing = math.max(1, math.min(#project.versions, index + delta))
            review()
        end

        button(dialog, "Save revision", 14, 83, 102, function()
            project.serial = project.serial + 1
            local name = revisionName:GetText():match("^%s*(.-)%s*$")
            if name == "" then name = ("Revision %d"):format(project.serial) end
            project.versions[#project.versions + 1] = {label = name, draft = clone(project.draft)}
            if #project.versions > 12 then table.remove(project.versions, 1) end
            viewing = #project.versions
            review()
            refreshInspection()
        end)
        button(dialog, "Previous", 120, 83, 76, function() browse(-1) end)
        button(dialog, "Next", 200, 83, 56, function() browse(1) end)
        button(dialog, "Use revision", 260, 83, 102, function()
            local revision = viewing and project.versions[viewing]
            if not revision then return end
            change("Saved revision copied to the draft.", function() project.draft = clone(revision.draft) end)
            viewing = nil
            revisionName:SetText(revision.label)
            selectPolygon(selected)
            review()
        end)
        button(dialog, "Draft", 366, 83, 57, function() viewing = nil review() end)
        button(dialog, "Select JSON", 481, 83, 99, function()
            review()
            export:SetFocus()
            export:HighlightText()
        end)
        revisionName:SetScript("OnEnterPressed", function(self) self:ClearFocus() review() end)
        openedReview = function()
            viewing = nil
            if revisionName:GetText() == "" then revisionName:SetText(("Revision %d"):format(project.serial + 1)) end
            review()
            dialog:Show()
        end
    end

    do
        local dialog = modal("Volume and link drafts", 562, 285)
        label(dialog, "Enter world x, y, z. Volumes paint existing polygons by centroid. Links are annotations.", 15, 43, 530, colors.muted, "GameFontHighlightSmall")
        label(dialog, "Point A", 15, 79, 64)
        label(dialog, "Point B", 15, 108, 64)
        local first = input(dialog, 90, 73, 304)
        local last = input(dialog, 90, 102, 304)
        label(dialog, "Volume area", 15, 144, 100)
        local area = input(dialog, 119, 138, 38, "0")
        label(dialog, "Link radius", 185, 144, 94)
        local radius = input(dialog, 276, 138, 49, "0.5")
        local info = label(dialog, "", 15, 244, 527, colors.selection, "GameFontHighlightSmall")
        local linkIndex, twoWay = nil, true
        local direction = button(dialog, "Two-way link", 412, 137, 130, function(self)
            twoWay = not twoWay
            self:SetText(twoWay and "Two-way link" or "A to B only")
        end)

        local function picked(edit)
            if not selected then info:SetText("Select a polygon in the plan first.") return end
            local center = selected.center
            edit:SetText(("%.6f, %.6f, %.6f"):format(unpack(center)))
        end
        button(dialog, "Selected center", 410, 72, 132, function() picked(first) end)
        button(dialog, "Selected center", 410, 101, 132, function() picked(last) end)

        local function updateInfo(text)
            info:SetText(("%d volume(s)    %d link(s)%s\n%s"):format(#project.draft.volumes, #project.draft.links,
                linkIndex and ("    Editing link %d"):format(linkIndex) or "", text or ""))
        end
        local function points()
            local a, b = pointFromText(first:GetText()), pointFromText(last:GetText())
            if not a or not b then updateInfo("Both points need three finite world coordinates.") return end
            return a, b
        end
        local function browse(delta)
            local count = #project.draft.links
            if count == 0 then updateInfo("There are no link drafts.") return end
            local index = linkIndex or (delta > 0 and 0 or count + 1)
            linkIndex = math.max(1, math.min(count, index + delta))
            local link = project.draft.links[linkIndex]
            first:SetText(table.concat(link.from, ", "))
            last:SetText(table.concat(link.to, ", "))
            radius:SetText(tostring(link.radius))
            twoWay = link.bidirectional
            direction:SetText(twoWay and "Two-way link" or "A to B only")
            updateInfo()
        end
        local function tilesForVolume(low, high)
            local affected, bindings = {}, {}
            for _, item in ipairs(polygons) do
                local x, y, z = unpack(item.center)
                if x >= low[1] and x <= high[1] and y >= low[2] and y <= high[2] and z >= low[3] and z <= high[3] then
                    affected[item.value.tile] = true
                end
            end
            for _, tile in ipairs(tiles) do
                if affected[tile.id] and type(tile.file) == "string" and type(tile.hash) == "string" then
                    bindings[#bindings + 1] = {tile = tile.id, file = tile.file, hash = tile.hash}
                end
            end
            return bindings
        end
        button(dialog, "Add volume", 14, 172, 115, function()
            local a, b = points()
            if not a then return end
            local value = areaNumber(area:GetText())
            if not value then updateInfo("Volume area must be an integer from 0 through 63.") return end
            local low, high = {}, {}
            for i = 1, 3 do
                low[i], high[i] = math.min(a[i], b[i]), math.max(a[i], b[i])
            end
            if low[1] == high[1] or low[2] == high[2] then updateInfo("The rectangle needs a positive width and length.") return end
            local bindings = tilesForVolume(low, high)
            if #bindings == 0 then updateInfo("The volume contains no captured polygon centroid.") return end
            change("Rectangle volume added to the draft.", function(draft)
                draft.volumes[#draft.volumes + 1] = {min = low, max = high, area = value, tiles = bindings}
            end)
            updateInfo(("Volume draft bound to %d source tile(s)."):format(#bindings))
        end)
        button(dialog, "Save link", 134, 172, 115, function()
            local a, b = points()
            if not a then return end
            local size = tonumber(radius:GetText())
            if not validNumber(size) or size <= 0 or size > 50 then updateInfo("Link radius must be greater than 0 and at most 50 yards.") return end
            if a[1] == b[1] and a[2] == b[2] and a[3] == b[3] then updateInfo("The link needs distinct endpoints.") return end
            change("Link annotation saved to the draft.", function(draft)
                linkIndex = linkIndex or #draft.links + 1
                draft.links[linkIndex] = {from = a, to = b, radius = size, bidirectional = twoWay}
            end)
            updateInfo("Link draft saved.")
        end)
        button(dialog, "Remove link", 254, 172, 115, function()
            if not linkIndex then updateInfo("Choose a saved link first.") return end
            change("Link annotation removed from the draft.", function(draft) table.remove(draft.links, linkIndex) end)
            linkIndex = nil
            updateInfo("Link draft removed.")
        end)
        button(dialog, "New link", 14, 202, 115, function()
            linkIndex = nil
            updateInfo("Edit the points to create a new link.")
        end)
        button(dialog, "Previous link", 134, 202, 115, function() browse(-1) end)
        button(dialog, "Next link", 254, 202, 115, function() browse(1) end)
        openedEditor = function()
            linkIndex = nil
            updateInfo()
            dialog:Show()
        end
    end

    fit(defaultBox)
    refreshInspection()
    redraw()
    request("F")
    return frame
end

local function attachNavigationPanel(self)
    local realm = GetRealmName()
    if not realm or realm == "" then return end
    self:UnregisterEvent("PLAYER_ENTERING_WORLD")
    self:SetScript("OnUpdate", nil)
    if realm ~= "Buddy Navigation" then return end
    -- Some clean local profiles arrive without a binding cache. Keep any
    -- existing bindings and use the stock defaults for an empty movement set.
    if LoadBindings and GetBindingKey and not GetBindingKey("MOVEFORWARD") and
        not GetBindingKey("MOVEBACKWARD") and not GetBindingKey("TURNLEFT") and
        not GetBindingKey("TURNRIGHT") and not GetBindingKey("STRAFELEFT") and
        not GetBindingKey("STRAFERIGHT") then
        LoadBindings(DEFAULT_BINDINGS or 0)
    end
    local data = WarcraftBuddyNavData
    if type(data) ~= "table" or type(data.assetId) ~= "string" or data.assetId == "" then
        if DEFAULT_CHAT_FRAME then DEFAULT_CHAT_FRAME:AddMessage("Navigation debug data is unavailable.") end
        return
    end
    local panel = createNavDebug(data)
    panel:Hide()
    local function togglePanel()
        if panel:IsShown() then panel:Hide() else panel:Show() end
    end
    local toggle = button(UIParent, "Nav mesh", 26, 108, 104, togglePanel)
    toggle:SetFrameStrata("HIGH")
    SLASH_WARCRAFTBUDDYNAVDEBUG1 = "/navdebug"
    SlashCmdList.WARCRAFTBUDDYNAVDEBUG = togglePanel
end

addon:SetScript("OnEvent", function(self)
    -- Let the stock client finish populating realm and UI state in-world.
    local ready = 0
    self:SetScript("OnUpdate", function(frame, elapsed)
        ready = ready + elapsed
        if ready < 1 then return end
        if ready >= 5 then frame:SetScript("OnUpdate", nil) end
        attachNavigationPanel(frame)
    end)
end)
