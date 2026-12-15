-- Canonical paladin gameplay choices. Shared algorithms consume this module.
local M={}
M.id=2; M.name="paladin"
M.power_type=0; M.max_armor=4
M.can_resurrect=true
M.cloth_caster=false
M.prefer_behind=false
M.gear={}
M.spells={mana_reserve_fraction=.15}
M.buffs={self_reserve_fraction=.05}
M.consumables={}
-- Loss-of-control break (the shared class registry selects it). Divine
-- Shield removes stun, fear and polymorph; set enabled=false to keep it.
M.control_breaks={{family=642,breaks={stun=true,fear=true,confuse=true,control_lost=true},enabled=true}}
return M
