-- A visual overlay only: native contextual cursors and clicks stay intact.
local pointer = CreateFrame("Frame", nil, UIParent)
pointer:SetFrameStrata("TOOLTIP")
pointer:EnableMouse(false)
local previousSize, previousScale
-- Fine vector scanlines avoid the client's cache of newly installed textures.
local polygon = {{14,10},{14,96},{37,77},{55,115},{73,106},{55,68},{88,68}}
local rows = {}
local function solid(r,g,b,a,layer)
    local t=pointer:CreateTexture(nil,layer)
    t:SetTexture(r,g,b,a)
    return t
end
for i=0,63 do
    local y=(i+.5)*2
    local intersections={}
    for j,a in ipairs(polygon) do
        local b=polygon[j % #polygon + 1]
        if (a[2]<=y and b[2]>y) or (b[2]<=y and a[2]>y) then
            intersections[#intersections+1]=a[1]+(y-a[2])*(b[1]-a[1])/(b[2]-a[2])
        end
    end
    if #intersections>0 and #intersections % 2==0 then
        table.sort(intersections)
        local shade=math.max(0,math.min(1,(y-10)/105))
        for j=1,#intersections,2 do
        rows[#rows+1]={y=i*2,left=intersections[j],right=intersections[j+1],
            edge=solid(.025,.04,.05,1,"BACKGROUND"),
            gold=solid(.80,.67,.39,1,"BORDER"),
            fill=solid(1-.23*shade,1-.15*shade,.98-.10*shade,1,"ARTWORK")}
        end
    end
end
local function clamp(size)
    if type(size)~="number" or size~=size or size==math.huge or size==-math.huge then return 48 end
    return math.max(16,math.min(192,size))
end
local function settings()
    if type(WarcraftBuddyCursorDB)~="table" then WarcraftBuddyCursorDB={} end
    local db=WarcraftBuddyCursorDB
    if db.styleVersion~=2 then
        db.size=clamp((type(db.size)=="number" and db.size or 96)/2)
        db.styleVersion=2
    end
    db.size=clamp(db.size)
    return db
end
local function span(t,left,right,y,unit)
    t:ClearAllPoints()
    t:SetPoint("TOPLEFT",pointer,"TOPLEFT",left*unit,-y*unit)
    t:SetWidth(math.max(.01,(right-left)*unit))
    t:SetHeight(2.02*unit)
end
pointer:SetScript("OnUpdate",function(self)
    local db=settings()
    if db.enabled==false or IsMouselooking() then self:SetAlpha(0) else self:SetAlpha(1) end
    local scale=UIParent:GetEffectiveScale()
    if not scale or scale<=0 then return end
    local size=db.size
    if previousSize~=size or previousScale~=scale then
        local unit=size/(128*scale)
        self:SetWidth(size/scale);self:SetHeight(size/scale)
        for _,row in ipairs(rows) do
            span(row.edge,row.left-2.6,row.right+2.6,row.y,unit)
            span(row.gold,row.left-1.2,row.right+1.2,row.y,unit)
            span(row.fill,row.left,row.right,row.y,unit)
        end
        previousSize,previousScale=size,scale
    end
    local x,y=GetCursorPosition()
    self:ClearAllPoints()
    self:SetPoint("TOPLEFT",UIParent,"BOTTOMLEFT",(x-size*14/128)/scale,(y+size*10/128)/scale)
end)
SLASH_WARCRAFTBUDDYCURSOR1="/wbcursor"
SlashCmdList.WARCRAFTBUDDYCURSOR=function(message)
    local db=settings()
    message=string.lower((message or ""):match("^%s*(.-)%s*$"))
    if message=="off" then db.enabled=false
    elseif message=="on" then db.enabled=true
    elseif tonumber(message) then db.size=clamp(tonumber(message));db.enabled=true end
    DEFAULT_CHAT_FRAME:AddMessage("Cursor: "..(db.enabled==false and "off" or tostring(db.size).." pixels")..". /wbcursor 48 | on | off")
end
