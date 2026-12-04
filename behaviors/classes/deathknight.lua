-- Canonical deathknight gameplay choices. Shared algorithms consume this module.
local M={}
M.id=6; M.name="deathknight"
M.power_type=6; M.max_armor=4
M.can_resurrect=false
M.cloth_caster=false
M.prefer_behind=false
M.gear={}
M.spells={}
M.buffs={}
M.consumables={}
return M
