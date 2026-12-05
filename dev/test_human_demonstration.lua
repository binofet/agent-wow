-- Run with stock Lua 5.1. Exercise only public event shapes from Wrath 12340.
local addon = "addons/WarcraftBuddyDemonstration/Demonstration.lua"
local player, target, friend = "0x0000000000000003", "0xF130000000000123", "0x0000000000000007"
local x = {now=100, player=player, target=target, build="12340", x=0, y=0, facing=1, events={}, scripts={}}
local env = setmetatable({}, {__index=_G})
env._G, env.SlashCmdList, env.BOOKTYPE_SPELL = env, {}, "spell"
env.UIParent = {}
local function noop() end
local frame = {SetAllPoints=noop, Show=function() x.shown=true end, Hide=function() x.shown=false end,
    SetScript=function(_, key, fn) x.scripts[key]=fn end, RegisterEvent=function(_, key) x.events[key]=true end,
    UnregisterAllEvents=function() x.events={} end, CreateFontString=function()
        return {SetPoint=noop, SetText=function(_, text) x.marker=text end} end}
env.CreateFrame = function() return frame end
env.DEFAULT_CHAT_FRAME = {AddMessage=function(_, message) x.message=message end}
env.GetTime = function() return x.now end
env.time = function() return 123456789 end
env.GetBuildInfo = function() return "3.3.5", x.build, "Jun", 30300 end
env.IsAddOnLoaded = function(key) assert(key=="WarcraftBuddySpectator"); return x.spectator end
env.UnitGUID = function(unit) return ({player=x.player,target=x.target,mouseover=friend,targettarget=friend})[unit] end
env.UnitClass = function() return "Warrior", "WARRIOR" end
env.UnitPowerType = function() return 1, "RAGE" end
env.UnitHealth, env.UnitHealthMax = function() return 85 end, function() return 100 end
env.UnitPower, env.UnitPowerMax = function() return 17 end, function() return 100 end
env.GetPlayerMapPosition = function(unit) assert(unit=="player"); return x.x,x.y end
env.GetCurrentMapAreaID, env.GetCurrentMapDungeonLevel = function() return 17 end, function() return 2 end
env.GetPlayerFacing, env.IsSwimming = function() return x.facing end, function() return x.swim end
env.GetNumSpellTabs = function() return 1 end
env.GetSpellTabInfo = function() return "General",nil,0,2 end
env.GetSpellName = function(i) return i==1 and "Shoot Bow" or "Banish", i==1 and "" or "Rank 2" end
env.GetSpellLink = function(i) return i==1 and "|Hspell:3018|h[Shoot Bow]|h" or "|Hspell:18647|h[Banish]|h" end
env.GetActionInfo = function(i) return i==72 and "spell" or "macro", i==72 and 3018 or 3 end
env.hooksecurefunc = function(name, callback) assert(name=="UseAction" and not x.use); x.use=callback end
env.bit = {band=function(flags, mask) assert(mask==7); return flags%8 end}
env.SPELL_FAILED_LINE_OF_SIGHT = "Target not in line of sight"
local function loadAddon()
    local code=assert(loadfile(addon)); setfenv(code,env); code()
end
local function input(s) env.SlashCmdList.WARCRAFTBUDDYDEMO(s) end
local function send(event,...)
    assert(x.events[event],event); x.scripts.OnEvent(frame,event,...)
end
local function log(kind,src,sf,dst,df,...)
    send("COMBAT_LOG_EVENT_UNFILTERED",101.25,kind,src,"PRIVATE NAME",sf,dst,"PRIVATE NAME",df,...)
end
local function last(r) return r.rows[#r.rows] end
loadAddon()
assert(not x.shown and not x.use and not next(x.events) and not env.WarcraftBuddyDemoDB)
input("start contains private text"); assert(not env.WarcraftBuddyDemoDB)
x.spectator=true; input("start tank-bow"); assert(not x.use and not env.WarcraftBuddyDemoDB)
x.spectator=nil; x.build="999"; input("start tank-bow"); assert(not env.WarcraftBuddyDemoDB)
x.build="12340"; input("start tank-bow")
local r=env.WarcraftBuddyDemoDB.runs[1]
assert(r.playerGuid==player and r.class=="WARRIOR" and r.startEpoch==123456789 and r.videoId=="tank-bow")
assert(x.shown and x.marker=="Demo tank-bow  #1" and r.rows[1].event=="video_mark" and r.rows[1].ms==0)
assert(last(r).mapX==nil and last(r).mapY==nil and last(r).facing==1)
for event in pairs(x.events) do assert(not event:match("CHAT") and not event:match("TRADE")) end
x.now=100.125; x.use(72,"mouseover","LeftButton")
local act=last(r)
assert(act.event=="UseAction" and act.slot==72 and act.spellId==3018 and act.ms==125)
assert(act.selectedTargetGuid==target and act.buttonUnitGuid==friend and act.selectedTargetsTargetGuid==friend)
assert(act.health==85 and act.power==17 and act.powerType==1)
send("UNIT_SPELLCAST_SENT","player","Shoot Bow","","PRIVATE NAME")
assert(last(r).spellId==3018 and last(r).castLine==nil and last(r).destGuid==nil)
send("UNIT_SPELLCAST_START","player","Banish","Rank 2",77)
assert(last(r).spellId==18647 and last(r).castLine==77)
send("UNIT_SPELLCAST_FAILED","player","Banish","Rank 1",78)
assert(last(r).spellId==nil and last(r).castLine==78)
send("START_AUTOREPEAT_SPELL"); assert(last(r).event=="START_AUTOREPEAT_SPELL")
log("SPELL_CAST_SUCCESS",player,1,target,64,3018,"Private text",1)
assert(last(r).event=="SPELL_CAST_SUCCESS" and last(r).spellId==3018 and last(r).destGuid==target)
log("RANGE_DAMAGE",player,1,target,64,3018,"Private text",1,121,-1)
assert(last(r).amount==121 and last(r).excess==-1 and last(r).logTime==101.25)
log("SWING_DAMAGE",target,64,friend,2,183,0,1)
assert(last(r).amount==183 and last(r).excess==0 and last(r).spellId==nil)
log("SPELL_CAST_START",target,64,nil,0,22908,"Private text",1)
assert(last(r).spellId==22908 and last(r).destGuid==nil)
log("RANGE_MISSED",player,1,target,64,3018,"Private text",1,"EVADE")
assert(last(r).miss=="EVADE")
log("SPELL_CAST_FAILED",player,1,target,64,3018,"Private text",1,env.SPELL_FAILED_LINE_OF_SIGHT)
assert(last(r).failure=="LINE_OF_SIGHT")
log("SPELL_CAST_FAILED",player,1,target,64,3018,"Private text",1,"PRIVATE TEXT")
assert(last(r).failure==nil)
log("SPELL_AURA_APPLIED",friend,2,target,64,18647,"Private text",32,"DEBUFF")
assert(last(r).spellId==18647 and last(r).auraType=="DEBUFF")
log("SPELL_AURA_BROKEN_SPELL",nil,0,target,64,18647,"Private text",32,3018,"Private text",1,"DEBUFF")
assert(last(r).extraSpellId==3018 and last(r).auraType=="DEBUFF")
log("UNIT_DIED",nil,0,target,64)
assert(last(r).event=="UNIT_DIED")
local count=#r.rows
send("UNIT_SPELLCAST_SENT","party1","Banish","Rank 2","PRIVATE NAME")
log("SPELL_DAMAGE",friend,64,"other",64,1,"PRIVATE TEXT",1,99)
log("ENCHANT_APPLIED",player,1,target,64,"PRIVATE TEXT")
assert(#r.rows==count)
x.use(12,nil); assert(last(r).actionType=="macro" and last(r).spellId==nil and last(r).itemId==nil)
x.x,x.y=.54,.61; x.scripts.OnUpdate(frame,.25)
assert(last(r).mapX==.54 and last(r).mapY==.61 and last(r).mapArea==17 and last(r).mapFloor==2)
count=#r.rows; x.scripts.OnUpdate(frame,.5); assert(#r.rows==count)
x.x,x.y=0,0; x.swim=true; x.scripts.OnUpdate(frame,.25); assert(last(r).mapX==nil and last(r).swimming)
input("mark"); assert(x.marker=="Demo tank-bow  #2" and last(r).mark==2)
input("stop"); assert(not x.shown and not next(x.events) and r.stopReason=="operator")
count=#r.rows; x.use(72,"target"); assert(#r.rows==count)
local function privacy(value)
    if type(value)=="table" then for k,v in pairs(value) do privacy(k); privacy(v) end
    elseif type(value)=="string" then assert(not value:lower():find("private",1,true),value) end
end
privacy(r)
input("start two"); local second=env.WarcraftBuddyDemoDB.runs[2]; send("PLAYER_LOGOUT")
assert(second.stopReason=="logout")
loadAddon(); assert(not x.shown and not next(x.events) and #env.WarcraftBuddyDemoDB.runs==2)
-- A UI reload creates a new Lua environment; retained saved variables alone never arm recording.
x.use=nil; input("start three"); local third=env.WarcraftBuddyDemoDB.runs[3]
x.player=friend; send("PLAYER_TARGET_CHANGED"); assert(third.stopReason=="player_changed")
x.player=player; input("start four"); assert(#env.WarcraftBuddyDemoDB.runs==3 and env.WarcraftBuddyDemoDB.runs[1]==second)
local capped=env.WarcraftBuddyDemoDB.runs[3]
while x.shown do x.use(72,"target") end
assert(#capped.rows==8192 and capped.stopReason=="row_limit" and not next(x.events))
print("Regular-client demonstration: resolved bow, casts/CC/impact, movement, video marks, privacy, stop/reload and caps passed")
