-- Canonical shaman gameplay choices. Shared algorithms consume this module.
local M={}
M.id=7; M.name="shaman"
M.power_type=0; M.max_armor=3
M.can_resurrect=true
M.cloth_caster=false
M.prefer_behind=false
M.gear={}
M.spells={mana_reserve_fraction=.15}
M.buffs={}
M.consumables={}
return M
