-- Composition of the class modules. Every class owns its policy in
-- classes/<name>.lua. The loss-of-control break below is the one selection
-- every class shares; it reads each class's own M.control_breaks list.
local M={byId={}}
local names={}
for name,policy in pairs(assert(class_modules,"class module closure required")) do
 assert(type(policy)=="table" and policy.name==name and type(policy.id)=="number" and policy.id>0 and policy.id%1==0,"invalid class module")
 assert(not M.byId[policy.id],"duplicate class module")
 M.byId[policy.id]=policy;names[#names+1]=name
 local i=#names
 while i>1 and names[i-1]>name do names[i]=names[i-1];i=i-1 end
 names[i]=name
end
function M.get(id) return M.byId[id] end
function M.for_player(player) return type(player)=="table" and player.classKnown==true and M.get(player.classId) or nil end
function M.buff_group(spell,helpers)
 for _,name in ipairs(names) do
  local module=class_modules[name]
  if module.buff_group then local group=module.buff_group(spell,helpers);if group then return group end end
 end
end
function M.control(technique)
 for _,name in ipairs(names) do
  local controls=class_modules[name].controls
  if controls and controls[technique] then return controls[technique] end
 end
end
function M.on_event(event)
 for _,name in ipairs(names) do local p=class_modules[name];if p.on_event and p.on_event(event)==false then return false end end
 return true
end
function M.choose(frame,obs,...)
 local p=M.for_player((obs.players or {})[obs.selfGuid])
 if p and p.choose then return p.choose(frame,obs,...) end
end
function M.threat_focus(frame,obs,...)
 local p=M.for_player((obs.players or {})[obs.selfGuid])
 if p and p.threat_focus then return p.threat_focus(frame,obs,...) end
end
-- Class upkeep with no kill target (for example a warlock's demon).
function M.idle(frame,obs,...)
 local p=M.for_player((obs.players or {})[obs.selfGuid])
 if p and p.idle then return p.idle(frame,obs,...) end
end
function M.status(obs)
 local p=M.for_player((obs.players or {})[obs.selfGuid])
 if p and p.status then return p.status() end
end
function M.yields_to_reposition(action,obs)
 local p=M.for_player((obs.players or {})[obs.selfGuid])
 return p and p.yields_to_reposition and p.yields_to_reposition(action) or false
end
-- Loss-of-control breaks. A class lists its own learned breaks in
-- M.control_breaks; racial breaks are listed here because every class shares
-- them. Each entry names a spell family and the observed control kinds it
-- answers. "control_lost" is the server holding this body's movement with no
-- reflected kind (fear, confuse and charm all do that). The realm resolves
-- whether a press works; a refused press is pressed again after retry_ms.
M.racial_control_breaks={
 [1]={{family=59752,breaks={fear=true,stun=true,confuse=true,root=true,charm=true,control_lost=true}}}, -- Every Man for Himself
 [5]={{family=7744,breaks={fear=true,charm=true,stun=true,control_lost=true}}}, -- Will of the Forsaken (sleep is a stun aura)
 [7]={{family=20589,breaks={root=true}}}, -- Escape Artist
}
-- Equipped item uses, matched by the item's observed use spell. They come
-- after the class and racial lists.
M.item_control_breaks={
 {spell=42292,breaks={fear=true,stun=true,confuse=true,root=true,charm=true,control_lost=true}}, -- PvP trinket
}
-- An entry marked major (Ice Block, Divine Shield) is a big defensive
-- cooldown: it answers only a fear or charm (or a server-held body with no
-- reflected confuse), a stun with at least major_min_stun_ms observed
-- remaining, or any listed control when health is at or below
-- major_low_health_fraction. Never a root or a short or unmeasured stun.
M.control_break_tuning={retry_ms=1000,racial_first=false,major_min_stun_ms=4000,major_low_health_fraction=0.35}
-- Observed negative self aura types: 5 confuse, 6 charm, 7 fear, 12 stun
-- (sap, gouge and sleep are stun auras too), 26 root.
local control_aura_kinds={[5]="confuse",[6]="charm",[7]="fear",[12]="stun",[26]="root"}
local break_state={}
local break_proposed
local function control_kinds(obs)
 local kinds,any={},false
 local stun_ms
 local support=obs.support or {}
 local recovery=support.controlRecovery or {}
 if recovery.fleeingKnown==true and recovery.fleeing==true or #(recovery.fearAuras or {})>0 then kinds.fear=true;any=true end
 for _,set in ipairs(support.playerAuras or {}) do
  if tostring(set.targetGuid)==tostring(obs.selfGuid) then
   for _,aura in ipairs(set.auras or {}) do
    if aura.negative==true and (aura.durationKnown~=true or (aura.remainingMs or 0)>0) then
     for _,t in ipairs(aura.auraTypes or {}) do
      local kind=control_aura_kinds[t]
      if kind then kinds[kind]=true;any=true end
      if kind=="stun" and aura.durationKnown==true then stun_ms=math.max(stun_ms or 0,aura.remainingMs or 0) end
     end
    end
   end
  end
 end
 if (obs.navigation or {}).phase=="movement_control_with_server" then kinds.control_lost=true;any=true end
 if any then kinds.stun_ms=stun_ms end
 return any and kinds or nil
end
M.control_kinds=control_kinds
local function major_allowed(kinds,self)
 local tuning=M.control_break_tuning
 if kinds.fear or kinds.charm or kinds.control_lost and not kinds.confuse then return true end
 if kinds.stun and kinds.stun_ms and kinds.stun_ms>=(tuning.major_min_stun_ms or 0) then return true end
 return self.healthKnown==true and (self.maxHealth or 0)>0 and (self.health or 0)<=(self.maxHealth or 0)*(tuning.major_low_health_fraction or 0)
end
local function equipped_break(obs,spell)
 for _,item in ipairs((obs.support or {}).equippedUseItems or {}) do
  if item.spellId==spell and item.available==true and type(item.itemGuid)=="string" and item.itemGuid~="0" and type(item.slot)=="number" then return item end
 end
end
local function learned_break(obs,family)
 local best
 for key,r in pairs(obs.spells or {}) do
  local id=tonumber(key)
  if id and id>0 and id%1==0 and type(r)=="table" and r.known==true and r.metadataKnown==true and r.familyId==family and r.available==true and
     (not best or (r.rank or 0)>(best.row.rank or 0) or r.rank==best.row.rank and id<best.id) then best={id=id,row=r} end
 end
 return best
end
function M.control_break(frame,obs)
 break_proposed=nil
 if type(obs)~="table" or #(frame.pending or {})~=0 then return end
 local self=(obs.players or {})[obs.selfGuid]
 if type(self)~="table" or self.present~=true or self.aliveKnown~=true or self.alive~=true then return end
 local kinds=control_kinds(obs)
 local now=frame.clock and tonumber(frame.clock.monotonicMs)
 if not kinds or not now then return end
 if break_state.session~=obs.sessionId or break_state.self~=obs.selfGuid then break_state={session=obs.sessionId,self=obs.selfGuid} end
 -- One press at a time: give the realm retry_ms to answer before the next,
 -- so a big cooldown later in the list is not spent behind an accepted one.
 if now<(break_state.waitUntil or 0) then return end
 local class=M.for_player(self)
 local lists={class and class.control_breaks or {},self.raceKnown==true and M.racial_control_breaks[self.raceId] or {}}
 if M.control_break_tuning.racial_first then lists={lists[2],lists[1]} end
 for _,list in ipairs(lists) do
  for _,entry in ipairs(list) do
   local answers=false
   for kind in pairs(kinds) do if entry.breaks[kind] then answers=true end end
   local pick=answers and entry.enabled~=false and (entry.major~=true or major_allowed(kinds,self)) and learned_break(obs,entry.family)
   if pick then
    local action={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
     spellId=pick.id,targetGuid=obs.selfGuid,targets={},controlBreak=true}
    break_proposed={action=action,now=now}
    return action
   end
  end
 end
 for _,entry in ipairs(M.item_control_breaks) do
  local answers=false
  for kind in pairs(kinds) do if entry.breaks[kind] then answers=true end end
  local item=answers and entry.enabled~=false and (entry.major~=true or major_allowed(kinds,self)) and equipped_break(obs,entry.spell)
  if item then
   -- The mechanical self press of an equipped item use (break_control RPC).
   local action={capability="fear_break",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
    spellId=item.spellId,targetGuid=obs.selfGuid,itemGuid=item.itemGuid,itemSlot=item.slot,controlBreak=true}
   break_proposed={action=action,now=now}
   return action
  end
 end
end
function M.commit(action)
 local request
 if break_proposed and break_proposed.action==action then
  break_state.waitUntil=break_proposed.now+M.control_break_tuning.retry_ms
 end
 break_proposed=nil
 for _,name in ipairs(names) do local p=class_modules[name];if p.commit then request=p.commit(action) or request end end
 return request
end
function M.export_state()
 local states={}
 for _,name in ipairs(names) do local p=class_modules[name];if p.export_state then states[name]=p.export_state() end end
 return {version=1,classes=states}
end
function M.import_state(checkpoint)
 if type(checkpoint)~="table" or checkpoint.version~=1 or type(checkpoint.classes)~="table" then return false end
 for name,value in pairs(checkpoint.classes) do
  local p=class_modules[name]
  if not p or not p.import_state or not p.import_state(value) then return false end
 end
 return true
end
return M
