-- Canonical rogue gameplay choices. Shared algorithms consume this module.
local M={}
M.id=4; M.name="rogue"
M.power_type=3; M.max_armor=2
M.can_resurrect=false
M.cloth_caster=false
M.prefer_behind=true
M.gear={}
M.spells={}
M.buffs={}
M.consumables={food_only_in_dungeons=false}
M.follow_offset={2.4,3.5}
M.inn_trainer=917
M.practice={quest_required=false,minimum_energy=90,fargodeep_stand_yards=3.5,fargodeep_requires_healing=false,fargodeep_approach_before_pull=true,required_families={6603,1752},scenario="northshire",combat="melee",power_type=3}
M.stealth_approach={enabled=true,rank_order="level_rank"}
M.button_role=true
M.reward_leather=true
M.reward_weapon_dps_weight=4
M.reward_stats={[1]=.01,[3]=4,[4]=2,[7]=2,[13]=1,[16]=3,[19]=3,[28]=3,[31]=3,[32]=3,[36]=3,[37]=3,[38]=2,[44]=2,[46]=1}
M.quest_rewards={[18]=2224,[21]=2186,[33]=6070}

-- Answer a burst of witnessed melee once, even if the server result remains
-- unknown. Leave the swing, enemy focus and flag task intact on later turns.
local evasion, proposed
function M.wsg_defense(obs,me,sequence,pressure,control,spells)
    proposed=nil
    if not pressure(obs,me) then evasion=nil;return end
    if evasion and evasion.sessionId==obs.sessionId and evasion.selfGuid==obs.selfGuid and
       evasion.visitId==obs.visitId then return end
    if control(obs) or not obs.spellbookKnown then return end
    local id=spells.highest_rank(obs,"generic",5277,{instant_only=true,require_metadata=true})
    local s=id and obs.spells[tostring(id)]
    if s and s.available==true and s.selfCastSupported==true and s.selfAuraKnown==true and not s.selfAuraActive then
        proposed={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
            visitId=obs.visitId,observationSequence=sequence,spellId=id,targetGuid=obs.selfGuid,targets={}}
        return proposed
    end
end

function M.commit(action)
    if proposed and action==proposed then
        evasion={sessionId=action.sessionId,selfGuid=action.selfGuid,visitId=action.visitId}
    end
    proposed=nil
end
function M.export_state() return {version=1,evasion=evasion} end
function M.import_state(saved)
    if type(saved)~="table" or saved.version~=1 then return false end
    local e=saved.evasion
    if e and (type(e)~="table" or type(e.sessionId)~="string" or
              type(e.selfGuid)~="string" or type(e.visitId)~="string") then return false end
    evasion,proposed=saved.evasion,nil
    return true
end

function M.weapon_choice(obs,target,self,override,tools)
    local spells=tools.spells
    local offense_mechanics,orientation,boolean,uint,decimal,guid,scalar=tools.offense_mechanics,tools.orientation,tools.boolean,tools.uint,tools.decimal,tools.guid,tools.scalar
    local wait={kind="wait",spellId=0}
    if obs.meleeInRange==false then
        local tuning=M.stealth_approach
        if self.inCombat==false and obs.activeMeleeTargetGuid=="0" and
           obs.castPending==false and obs.autoAttackUnconfirmed==false and obs.stealthed==false and
           type(tuning)=="table" and tuning.enabled==true then
            local id=spells.highest_rank(obs,"stealth",nil,
                {rank_order=tuning.rank_order,require_metadata=true})
            if id then return {kind="cast_self",spellId=id} end
        end
        return {kind="melee",spellId=0}
    end
    if self.powerType~=3 or not offense_mechanics(obs,3) or
       not orientation(self) or not orientation(target) or not boolean(self.comboKnown) then return wait end
    if self.comboKnown==true then
        local points,combo_target=self.comboPoints or 0,self.comboTargetGuid or "0"
        if not uint(points) or points>5 or not decimal(combo_target) or points>0 and not guid(combo_target) then return wait end
    end
    local projected,eligible={},{}
    for key,value in pairs(obs) do projected[key]=value end
    for key,row in pairs(obs.spells) do
        if type(row)=="table" and row.known==true and row.capability=="offense" and row.powerType==3 then
            for _,field in ipairs({"weaponStrike","damageModelKnown","requiresComboPoints","requiresBehind","requiresFacing","requiresStealth","ready","available"}) do
                if not boolean(row[field]) then return wait end
            end
            if not scalar(row.weaponDamageMultiplier,false) or not scalar(row.comboPointsGenerated,true) or
               row.weaponBonusDamage~=nil and (type(row.weaponBonusDamage)~="number" or row.weaponBonusDamage-row.weaponBonusDamage~=0) then return wait end
            -- A combo finisher's unknown scaling is handled by the existing
            -- exact-target/five-point guard. Unknown base weapon damage has
            -- no invented score and cannot compete with an observed model.
            if row.weaponStrike==true and (row.damageModelKnown==true or row.requiresComboPoints==true) then eligible[key]=row end
        end
    end
    projected.spells=eligible
    local selected=spells.damage_spell(projected,target,override,
        {instant_only=true,require_metadata=true,power_type=3,max_cost=self.power})
    if selected then return {kind="cast",spellId=selected} end
    return {kind="melee",spellId=0}
end

function M.weapon_tradeoff(candidate,current,losses,next_res,current_res)
 if candidate.subclass~=15 or current.subclass~=15 or candidate.delayMs~=current.delayMs then return false,0 end
 local dominates=(candidate.armor or 0)>=(current.armor or 0)
 local cost=0
 for kind,value in pairs(losses) do
  if kind==4 or kind==38 then cost=cost+value/14
  elseif kind==19 or kind==32 then cost=cost+value/4
  else dominates=false end
 end
 for i=1,6 do dominates=dominates and (next_res[i] or 0)>=(current_res[i] or 0) end
 return dominates,cost
end
M.trade_lockpicking=true
M.controls={sap={planned=true,behind=true,automatic=false}}
function M.controls.sap.choose_target(self,targets,focused,observed,raw_targets,helpers)
 if self.combatKnown~=true or self.inCombat==true then return end
 local best,health
 for key,target in pairs(targets) do
  local raw=raw_targets[key]
  if helpers.guid(key) and helpers.alive(target) and target.attackable and target.inRange and not focused[key] and not observed[key] and
     raw.unitFlagsKnown==true and math.floor((raw.unitFlags or 0)/524288)%2==0 and target.healthPercent and
     (not best or target.healthPercent>health or target.healthPercent==health and key<best) then
   best,health=key,target.healthPercent
  end
 end
 return best
end
return M
