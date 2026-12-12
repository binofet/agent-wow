-- Mechanical composition only. Every class owns its policy in classes/<name>.lua.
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
function M.commit(action)
 local request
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
