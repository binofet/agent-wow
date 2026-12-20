-- Canonical hunter gameplay choices. Shared algorithms consume this module.
local M={}
M.id=3; M.name="hunter"
M.power_type=0; M.max_armor=3
M.can_resurrect=false
M.cloth_caster=false
M.prefer_behind=false
M.gear={}
M.spells={}
-- Arcane Shot is reflected as generic because it requires a ranged weapon.
M.wsg_damage_family=3044
M.buffs={}
M.consumables={}
return M
