-- Canonical mage gameplay choices. Shared algorithms consume this module.
local M={}
M.id=8; M.name="mage"
M.power_type=0; M.max_armor=1
M.can_resurrect=false
M.cloth_caster=true
M.prefer_behind=false
M.gear={}
M.spells={}
M.buffs={reserve_fraction=.30}
M.consumables={}
M.follow_offset={5.1,.2}
M.inn_trainer=328
M.practice={quest_required=false,mana_percent=40,fargodeep_stand_yards=33,fargodeep_requires_healing=false,fargodeep_approach_before_pull=false,required_families={133},scenario="northshire",combat="caster",power_type=0}
M.reward_stats={[0]=.02,[1]=.01,[5]=4,[6]=3,[7]=2,[18]=3,[21]=3,[30]=3,[31]=3,[32]=3,[36]=3,[41]=2,[42]=5,[43]=3,[45]=5,[46]=1,[47]=1}
M.caster_prior={capability="offense",anchor_healing=false}
M.quest_rewards={[18]=1159,[21]=11192,[33]=80}
M.mana_recovery={familyId=12051,atOrBelowPercent=35}
M.pack_spells={{family=1449,radius=10,selfOnly=true},{family=2120,radius=5},{family=10,radius=8}}
function M.buff_group(s,helpers)
 if s.familySet==3 and helpers.has((s.familyFlags or {})[1],302252032) then return 1 end
end
M.controls={polymorph={planned=true,automatic=true,behind=false}}
-- Loss-of-control breaks, in order (the shared class registry selects them).
-- Blink removes stuns and roots. Ice Block is the five-minute answer to a
-- long stun, fear or charm (major: see class-registry); set enabled=false
-- to keep it for other uses.
M.control_breaks={
 {family=1953,breaks={stun=true,root=true}},
 {family=45438,breaks={stun=true,fear=true,confuse=true,charm=true,control_lost=true},major=true,enabled=true},
}
return M
