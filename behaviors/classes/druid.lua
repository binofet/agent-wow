-- Canonical druid gameplay choices. Shared algorithms consume this module.
local M={}
M.id=11; M.name="druid"
M.power_type=0; M.max_armor=2
M.can_resurrect=true
M.cloth_caster=false
M.prefer_behind=false
M.gear={}
M.spells={mana_reserve_fraction=.15}
M.wsg_periodic_heal=774 -- Rejuvenation
M.buffs={}
M.consumables={}
return M
