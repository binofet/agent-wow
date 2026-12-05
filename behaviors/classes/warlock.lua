-- Canonical warlock gameplay choices. Shared algorithms consume this module.
local M={}
M.id=9; M.name="warlock"
M.power_type=0; M.max_armor=1
M.can_resurrect=false
M.cloth_caster=true
M.prefer_behind=false
M.gear={}
M.spells={}
M.buffs={reserve_fraction=.30}
M.consumables={}
M.follow_offset={1,-5.2}
M.practice={required_families={686},scenario="coldridge",combat="caster",power_type=0}
M.reward_stats={[0]=.02,[1]=.01,[5]=4,[6]=3,[7]=2,[18]=3,[21]=3,[30]=3,[31]=3,[32]=3,[36]=3,[41]=2,[42]=5,[43]=3,[45]=5,[46]=1,[47]=1}
M.caster_prior={capability="offense",anchor_healing=false}
M.pull_tuning={health_percent=95,base_mana_percent=60}
M.pack_spells={{family=5740,radius=8}}
function M.buff_group(s,helpers)
 local f=s.familyFlags or {}
 if s.familySet==5 and (helpers.has(f[2],536870944) or helpers.has(f[3],16)) then return 2 end
end
function M.pull_ready(self,tools)
    local uint=tools.uint
    local wait={kind="wait",spellId=0}
    local tuning=M.pull_tuning
    if type(tuning)~="table" or not uint(tuning.health_percent) or tuning.health_percent>100 or
       not uint(tuning.base_mana_percent) or tuning.base_mana_percent>100 or
       self.healthKnown~=true or not uint(self.health) or
       not uint(self.maxHealth) or self.maxHealth==0 or self.health>self.maxHealth or
       self.powerKnown~=true or self.powerType~=0 or not uint(self.power) or
       self.baseManaKnown~=true or not uint(self.baseMana) or self.baseMana==0 then return wait end
    -- uint32 observations multiplied by a percentage remain exact Lua numbers.
    local mana=math.floor((self.baseMana*tuning.base_mana_percent+99)/100)
    if self.health*100<self.maxHealth*tuning.health_percent or self.power<mana then return wait end
    return {kind="ready",spellId=0}
end

M.controls={banish={automatic=false,secondary_only=true,aura_ranks={[710]=true,[18647]=true}}}
return M
