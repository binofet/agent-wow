-- Canonical priest gameplay choices. Shared algorithms consume this module.
local M={}
M.id=5; M.name="priest"
M.power_type=0; M.max_armor=1
M.can_resurrect=true
M.cloth_caster=true
M.prefer_behind=false
M.gear={}
M.spells={mana_reserve_fraction=.15}
M.wsg_periodic_heal=139 -- Renew
M.buffs={reserve_fraction=.30}
-- Prayer and single-target Fortitude have separate rank chains. Their
-- corresponding levels grant the same base Stamina, regardless of caster.
function M.buffs.covered_by(spell,aura)
 local paired=spell.familyId==1243 and aura.familyId==21562 or spell.familyId==21562 and aura.familyId==1243
 return paired and type(spell.level)=="number" and spell.level>0 and type(aura.level)=="number" and aura.level>=spell.level
end
M.consumables={drink_below_percent=80,drink_until_percent=90,drink_follow_yards=20,drink_follow_health_percent=80}
M.follow_offset={3.8,-3.1}
M.inn_trainer=377
M.practice={quest_required=true,mana_percent=45,fargodeep_stand_yards=28,fargodeep_requires_healing=true,fargodeep_approach_before_pull=false,required_families={585},scenario="northshire",combat="caster",power_type=0}
M.reward_stats={[0]=.02,[1]=.01,[5]=4,[6]=3,[7]=2,[18]=3,[21]=3,[30]=3,[31]=3,[32]=3,[36]=3,[41]=2,[42]=5,[43]=3,[45]=5,[46]=1,[47]=1}
M.caster_prior={capability="heal",anchor_healing=true}
M.quest_rewards={[18]=5580,[21]=11192,[33]=80}
return M
