-- Run the installed Wrath Recount collector for one observer. The host sends
-- factual Unit* samples and combat-log arguments as data, never Lua source.
local root, selfGuid = assert(arg[1]), assert(arg[2])
local units, byGuid, partySize = {}, {}, 0
local now, combatSampleKnown = 0, false
local function noop() end
local function unit(id) return units[id] end
function GetLocale() return "enUS" end
function GetTime() return now end
function time() return math.floor(now) end
function date(fmt) return os.date("!" .. fmt, time()) end
function GetNumPartyMembers() return partySize end
function GetNumRaidMembers() return 0 end
function UnitExists(id) return unit(id) ~= nil end
function UnitName(id) local u=unit(id); return u and u.name end
function UnitGUID(id) local u=unit(id); return u and u.guid end
function UnitClass(id) local u=unit(id); if u then return u.class,u.class end end
function UnitLevel(id) local u=unit(id); return u and u.level end
function UnitIsPlayer(id) local u=unit(id); return u and u.player end
function UnitIsFriend(_,id) local u=unit(id); return u and u.friendly end
function UnitAffectingCombat(id) local u=unit(id); return u and u.combat end
function UnitIsTrivial() return nil end
function IsLoggedIn() return false end
function CreateFrame() return {RegisterEvent=noop, SetScript=noop} end
function geterrorhandler() return error end
strmatch,tinsert,tremove,abs=string.match,table.insert,table.remove,math.abs
function wipe(t) for k in pairs(t) do t[k]=nil end return t end

-- Lua 5.1 in WoW supplies bit.bor/band and the PET constant used by LazySync.
local function bits(x,y,either)
    local n,place=0,1
    while x>0 or y>0 do
        local a,b=x%2==1,y%2==1
        if (a and b) or (either and (a or b)) then n=n+place end
        x,y,place=math.floor(x/2),math.floor(y/2),place*2
    end
    return n
end
bit={band=function(a,b) return b and bits(a,b,false) or a end,
     bor=function(a,...) for i=1,select('#',...) do a=bits(a,select(i,...),true) end return a end}
COMBATLOG_OBJECT_TYPE_PET=4096

local function addon(file)
    local body
    if arg[3]=="--source-stdin" then
        local name,size=assert(io.read("*l")):match("^(.-)\t(%d+)$")
        assert(name==file and size,"Recount source member mismatch")
        body=assert(io.read(tonumber(size)))
        assert(#body==tonumber(size),"incomplete Recount source member")
    else
        local handle=assert(io.open(root.."/"..file,"rb"))
        body=handle:read("*a");handle:close()
    end
    if body:sub(1,3)==string.char(239,187,191) then body=body:sub(4) end
    assert(loadstring(body,"@"..file))()
end
addon("Libs/LibStub/LibStub.lua")
addon("Libs/AceAddon-3.0/AceAddon-3.0.lua")
addon("Libs/AceLocale-3.0/AceLocale-3.0.lua")
addon("Libs/LibBossIDs-1.0/LibBossIDs-1.0.lua")
-- UI and outgoing comm services are outside the data collector.
for _,name in ipairs({"AceConsole-3.0","AceEvent-3.0","AceTimer-3.0","AceComm-3.0",
                      "AceSerializer-3.0","AceConfigDialog-3.0","LibSharedMedia-3.0"}) do
    local lib=LibStub:NewLibrary(name,1);lib.Embed=noop;lib.Register=noop
end
addon("locales/Recount-enUS.lua")
for _,file in ipairs({"Recount.lua","Fights.lua","Recount_Modes.lua","Tracker.lua","roster.lua","LazySync.lua"}) do
    addon(file)
end
local reportSource = arg[4]
if reportSource then addon("GUI_Main.lua") end
-- Read the very default profile Recount:OnInitialize passes to AceDB. Leave
-- GUI option panels, real-time graphs and outbound synchronization unloaded.
for i=1,100 do
    local k,v=debug.getupvalue(Recount.OnInitialize,i)
    if k=="Default_Profile" then Recount.db={profile=v.profile};break end
    if not k then break end
end
assert(Recount.db and Recount.db.profile,"installed Recount defaults unavailable")
local profile=Recount.db.profile
profile.EnableSync=false
profile.CurDataSet="OverallData"
for kind in pairs(profile.Filters.TrackDeaths) do profile.Filters.TrackDeaths[kind]=false end
Recount.db2={FightNum=0}
Recount:InitCombatData()
Recount.LocalizeCombatants()
Recount.TimeStep,Recount.CurTime,Recount.CurrentDataCollect=1,0,true
Recount.MainWindow={Hide=noop,Show=noop}
Recount.FullRefreshMainWindow,Recount.DPrint=noop,noop
Recount.PlayerGUID=selfGuid
local damageMode, party, fightParty, report, reportError, retired
if reportSource then
    -- Register the installed mode table without constructing display widgets.
    Recount.SetMainWindowMode=noop
    Recount:SetupMainWindow()
    damageMode=assert(Recount:GetModeIndex("Damage Done"))
end

local function retireReport(reason)
    if report then retired={fight=report.fight,reason=reason} end
    report,reportError=nil,nil
end

local function lastFightReport(language)
    local lines={}
    local function capture(text,channel)
        assert(channel=="PARTY")
        lines[#lines+1]=text
    end
    local dataset,mode,hideTotal,send=profile.CurDataSet,profile.MainWindowMode,profile.MainWindow.HideTotalBar,SendChatMessage
    profile.CurDataSet,profile.MainWindowMode,profile.MainWindow.HideTotalBar="LastFightData",damageMode,false
    Recount.MainWindow.DispTableSorted,Recount.MainWindow.DispTableLookup={},{}
    SendChatMessage=capture
    local ok,err=pcall(Recount.ReportData,Recount,partySize+1,"PARTY")
    profile.CurDataSet,profile.MainWindowMode,profile.MainWindow.HideTotalBar,SendChatMessage=dataset,mode,hideTotal,send
    if not ok then return nil,tostring(err):sub(1,200) end
    -- ReportData populated the stock sorted table only with positive values.
    if #Recount.MainWindow.DispTableSorted>0 then
        return {fight=Recount.db2.FightNum,party=party,language=language,lines=lines}
    end
end

local function unescape(s) return (s:gsub("%%(%x%x)",function(hex) return string.char(tonumber(hex,16)) end)) end
local function word(s)
    if s=="-" then return nil end
    if s=="t" then return true end
    if s=="f" then return false end
    if s:sub(1,1)=="s" then return unescape(s:sub(2)) end
    assert(s:sub(1,1)=="n"); return assert(tonumber(s:sub(2)))
end
local function field(s) return (tostring(s):gsub("([^%w%-_%.])",function(c) return string.format("%%%02X",c:byte()) end)) end
local function clock(ms)
    now=ms/1000
    Recount.CurTime,Recount.UnitLockout=time(),time()-5
end
io.stdout:setvbuf("line")
print("READY\t"..Recount.Version)
for line in io.lines() do
    local args, n={},0
    for s in (line.."\t"):gmatch("(.-)\t") do
        n=n+1
        if n==1 then args[1]=s else args[n]=word(s) end
    end
    local op=args[1]
    if op=="ROSTER" then
        units,byGuid,partySize={},{},args[2]
        if party~=args[3] then
            fightParty=nil
            retireReport(args[3] and "party_changed" or "party_observation_lost")
        end
        party=args[3]
    elseif op=="LOST_PARTY" then
        party,fightParty=nil,nil
        retireReport("party_observation_lost")
    elseif op=="UNIT" then
        local token,guid,name,class,level,player,friendly,combat=unpack(args,2,n)
        local u={guid=guid,name=name,class=class,level=level,player=player,friendly=friendly,combat=combat}
        units[token],units[name],byGuid[guid]=u,u,u
        if guid==selfGuid then Recount.PlayerName=name end
    elseif op=="EVENT" then
        clock(args[2])
        local active=Recount.InCombat
        Recount:CombatLogEvent("COMBAT_LOG_EVENT_UNFILTERED",now,unpack(args,3,n))
        if not active and Recount.InCombat then fightParty=party end
    elseif op=="TICK" then
        clock(args[2])
        combatSampleKnown=args[3]
        if combatSampleKnown and Recount.InCombat then
            local previous=Recount.db2.FightNum
            Recount:CheckCombat(time())
            if not Recount.InCombat then
                if Recount.db2.FightNum>previous then
                    retireReport("last_fight_replaced")
                    if party and party==fightParty and reportSource and args[4]==reportSource and
                       (args[5]=="COMMON" or args[5]=="ORCISH") then
                        report,reportError=lastFightReport(args[5])
                    end
                end
                fightParty=nil
            end
        end
    elseif op=="ACTIVE" then
        print(Recount.InCombat and "1" or "0")
    elseif op=="READ" then
        print("VIEW\t"..Recount.Version.."\t"..Recount.db2.FightNum.."\t"..(Recount.InCombat and "1" or "0")
            .."\t"..(profile.MergePets and "1" or "0"))
        if report then
            local values={"PARTY",tostring(report.fight),field(report.party),report.language}
            for _,text in ipairs(report.lines) do values[#values+1]=field(text) end
            print(table.concat(values,"\t"))
        elseif reportError then
            print("REPORT_ERROR\t"..field(reportError))
        end
        if retired then print("REPORT_RETIRED\t"..retired.fight.."\t"..retired.reason) end
        for _,set in ipairs({"CurrentFightData","LastFightData","OverallData"}) do
            for _,row in pairs(Recount.db2.combatants) do
                if row.Fights and row.Fights[set] and profile.Filters.Show[row.type] and (row.type~="Pet" or not profile.MergePets) then
                    local amount,dps=Recount:MergedPetDamageDPS(row,set)
                    print(table.concat({"ROW",set,field(row.GUID),field(row.Name),string.format("%.0f",amount),
                        string.format("%.17g",dps)}, "\t"))
                end
            end
        end
        print("END")
    else error("unknown Recount adapter input") end
end
