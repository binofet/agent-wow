-- Shared, editable gear comparisons for inventory maintenance and loot rolls.
-- The harness supplies owned items, templates and every legal destination.
local M = {}
M.tuning = {allow_enhanced_comparison=false, allow_unknown_enhancements=false,
            allow_special_templates=false, require_usable_durability=true, minimum_score_gain=0}
local classes=assert(encounter_classes,"class policy closure required")
local function number(v)
 local n=tonumber(v)
 return n and n==n and n-n==0 and n or nil
end
local function copy(t)
 local out={};for k,v in pairs(t or {}) do out[k]=v end;return out
end
local function options_for(context,options)
 local out=copy(M.tuning)
 local class=classes.get((context or {}).classId)
 for k,v in pairs(class and class.gear or {}) do out[k]=v end
 for k,v in pairs(options or {}) do out[k]=v end
 return out
end
local function stats(item)
 local out={}
 for _,stat in ipairs(item.stats or {}) do
  local kind,value=number(stat.type or 0),number(stat.value or 0)
  if not kind or kind%1~=0 or out[kind]~=nil or not value or
   not (kind<=1 or kind>=3 and kind<=7 or kind>=12 and kind<=39 or kind>=43 and kind<=48) then return end
  out[kind]=value
 end
 return out
end
local function resistances(item)
 if type(item.resistances)=="table" and #item.resistances==6 then return item.resistances end
 -- Trade's complete item-query coverage explicitly proves omitted armor
 -- properties zero. A missing coverage fact does not establish zero.
 if item.armorComparisonKnown==true then return {0,0,0,0,0,0} end
end
function M.is_wand(item)
 return type(item)=="table" and item.itemClass==2 and item.subclass==19 and item.inventoryType==26
end
local armor_slots={[1]=1,[3]=3,[5]=5,[20]=5,[6]=6,[7]=7,[8]=8,[9]=9,[10]=10,[16]=16}
local function role_slot(item)
 if type(item)~="table" then return end
 if item.itemClass==4 then return armor_slots[item.inventoryType] end
 if M.is_wand(item) then return "wand" end
 if item.itemClass==2 then
  if (item.inventoryType==13 or item.inventoryType==21) and (item.subclass==4 or item.subclass==15) then return "mainhand" end
  if item.inventoryType==17 and item.subclass==10 then return "staff" end
 end
end
function M.role_comparison(item)
 return M.is_wand(item) or role_slot(item)~=nil and item.hasSpell==true
end
local function dps(item)
 local delay=number(item.delayMs)
 if not delay or delay<=0 then return end
 local total=0
 for _,row in ipairs(item.damages or {}) do
  local low,high=number(row.minimum or 0),number(row.maximum or 0)
  local school=number(row.school or 0)
  if not low or not high or low<0 or high<low or not school or school%1~=0 or
     school<0 or school>6 or school~=0 and not M.is_wand(item) then return end
  total=total+(low+high)/2
 end
 return total>0 and total*1000/delay or nil
end

-- The query binds a real on-equip spell. Its build-12340 definition can
-- describe equal flat damage and healing as two effects of one spell.
local function flat_spell_power(spell)
 local attrs=spell.attributes
 if spell.trigger~=1 or (spell.charges or 0)~=0 or spell.clientDefinitionKnown~=true or
    spell.clientBuild~=12340 or spell.durationIndex~=21 or (spell.category or 0)~=0 or
    ((spell.cooldownMs or 0)~=0 and spell.cooldownMs~=-1) or
    ((spell.categoryCooldownMs or 0)~=0 and spell.categoryCooldownMs~=-1) or type(attrs)~="table" or #attrs~=8 or
    (attrs[1]~=64 and attrs[1]~=192) or type(spell.conditions)~="table" or #spell.conditions~=8 or
    (spell.stances or 0)~=0 or (spell.stancesNot or 0)~=0 or (spell.targetMask or 0)~=0 or
    (spell.focus or 0)~=0 or type(spell.effects)~="table" or #spell.effects~=2 then return end
 for i=1,8 do if spell.conditions[i]~=0 or i>1 and attrs[i]~=0 then return end end
 local values={}
 for _,e in ipairs(spell.effects) do
  if type(e)~="table" or e.kind~=6 or e.targetA~=1 or (e.targetB or 0)~=0 or
     (e.aura~=13 and e.aura~=135) or values[e.aura]~=nil or e.miscValue~=126 or
     e.dice~=1 or not number(e.points) or e.points<=0 or (e.perLevel or 0)~=0 or
     (e.triggerSpell or 0)~=0 or (e.periodMs or 0)~=0 or (e.chain or 0)~=0 or
     (e.radiusIndex or 0)~=0 or (e.itemType or 0)~=0 then return end
  values[e.aura]=e.points
 end
 -- The catalog stores base points + 1, exactly the fixed DieSides=1 roll.
 if values[13]==values[135] then return values[13] end
end

local function role_values(item,weights)
 if item.itemSpellsKnown~=true or type(item.itemSpells)~="table" or #item.itemSpells~=5 then
  return nil,"item_spell_slots_unknown"
 end
 local power,count=0,0
 for i,spell in ipairs(item.itemSpells) do
  if type(spell)~="table" or (spell.slot or 0)~=i-1 then return nil,"item_spell_slots_unknown" end
  local id=spell.spellId or 0
  if type(id)~="number" or id<0 or id>4294967295 or id%1~=0 then return nil,"item_spell_slots_unknown" end
  if id~=0 then
   if count>0 then return nil,"item_effect_stacking_unknown" end
   local bonus=flat_spell_power(spell)
   if not bonus then return nil,"item_effect_unvalued" end
   power,count=power+bonus,count+1
  end
 end
 if (count>0)~=(item.hasSpell==true) then return nil,"item_spell_slots_unknown" end
 local covered=item.comparisonPropertiesKnown==true or item.itemClass==2 and item.weaponComparisonKnown==true
 if not covered or (item.flags or 0)~=0 or (item.flags2 or 0)~=0 or (item.ammoType or 0)~=0 or not number(item.rangeModifier or 0) then
  return nil,"item_comparison_properties_unknown"
 end
 local damage=0
 if item.itemClass==2 then
  damage=dps(item)
  if not damage then return nil,"weapon_damage_unknown" end
 else
  if (item.delayMs or 0)~=0 or (item.rangeModifier or 0)~=0 then return nil,"armor_weapon_properties_unvalued" end
  for _,row in ipairs(item.damages or {}) do
   if (row.minimum or 0)~=0 or (row.maximum or 0)~=0 or (row.school or 0)~=0 then return nil,"armor_weapon_properties_unvalued" end
  end
 end
 local listed=stats(item)
 if not listed then return nil,"candidate_stats_unknown" end
 local score=0
 for kind,value in pairs(listed) do
  local weight=number(weights[kind] or weights[tostring(kind)] or 0)
  if not weight then return nil,"gear_role_weights_unknown" end
  score=score+value*weight
 end
 return {statScore=score,spellPower=power,dps=damage}
end

local function compare_role_gear(candidate,current,options)
 local class=classes.get(options.classId)
 local weights=options.statWeights or (class and class.cloth_caster and class.reward_stats)
 if type(weights)~="table" then return false,0,"gear_role_weights_unknown" end
 local next,why=role_values(candidate,weights)
 if not next then return false,0,why end
 local old={statScore=0,spellPower=0,dps=0}
 if current then
  if role_slot(current)~=role_slot(candidate) then return false,0,"incomparable_equipment_types" end
  old,why=role_values(current,weights)
  if not old then return false,0,why end
  if (candidate.rangeModifier or 0)~=(current.rangeModifier or 0) then return false,0,"range_tradeoff_unvalued" end
  local after,before=resistances(candidate),resistances(current)
  if not after or not before then return false,0,"comparison_facts_unknown" end
  for i=1,6 do if after[i]~=before[i] then return false,0,"resistance_tradeoff_unvalued" end end
 end
 local dpsWeight=M.is_wand(candidate) and options.rangedDpsWeight or nil
 if dpsWeight==nil then dpsWeight=options.weaponDpsWeight or 1 end
 local powerWeight=weights[45] or weights["45"] or 0
 if not number(dpsWeight) or not number(powerWeight) then return false,0,"gear_role_weights_unknown" end
 local armorGain=(candidate.armor or 0)-((current or {}).armor or 0)
 local armorWeight=options.armorWeight or (options.statWeights and 0 or 1)
 if not number(armorWeight) then return false,0,"gear_role_weights_unknown" end
 local statGain=next.statScore-old.statScore+armorGain*armorWeight
 local powerGain=next.spellPower-old.spellPower
 local dpsGain=next.dps-old.dps
 local gain=statGain+powerGain*powerWeight+dpsGain*dpsWeight
 local detail={scoreGain=gain,statScoreGain=statGain,spellPowerGain=powerGain,spellPowerWeight=powerWeight,
               weaponDpsGain=dpsGain,weaponDpsWeight=dpsWeight}
 if not current then return gain>=0,gain,gain>=0 and "empty_equipment_slot" or "comparison_not_an_upgrade",detail end
 local oldScore=old.statScore+old.spellPower*powerWeight+old.dps*dpsWeight+(current.armor or 0)*armorWeight
 local threshold=math.max(options.minimum_score_gain or 0,math.abs(oldScore)*(options.minimum_relative_gain or 0))
 local upgrade=gain>threshold
 return upgrade,gain,upgrade and "" or "comparison_not_an_upgrade",detail
end
local function item_known(item)
 return type(item)=="table" and item.available==true and number(item.itemId) and item.itemId>0
end
local function enhanced_block(owned,options)
 if not options.allow_unknown_enhancements and owned.enhancementsKnown~=true then return "enhancement_context_pending" end
 if not options.allow_enhanced_comparison and owned.hasEnhancements==true then return "enhanced_item_comparison_requires_policy_choice" end
end
local function same_slot(a,b)
 local function kind(row)
  local slot=row.inventoryType
  if slot==20 then slot=5 end
  if row.itemClass==2 then return "weapon" end
  return tostring(slot)
 end
 return kind(a)==kind(b)
end
-- Public addon slots have an observed entry but deliberately no private GUID.
-- A missing GUID is not an empty slot; only a known slot can prove emptiness.
function M.occupancy(equipped)
 if type(equipped)~="table" or equipped.slotKnown==false then return "unknown" end
 local guid=equipped.itemGuid
 if guid~=nil and tostring(guid)~="0" then return "occupied" end
 if equipped.slotKnown~=true then return "unknown" end
 local entry=number(equipped.entry or 0)
 if not entry or entry<0 or entry%1~=0 then return "unknown" end
 if entry>0 then return guid==nil and "occupied" or "unknown" end
 return "empty"
end
-- Returns upgrade, score gain, reason. No ownership or equip effect is implied.
function M.compare(candidate,carried,current,equipped,options)
 options=options or M.tuning;carried,equipped=carried or {},equipped or {}
 if not item_known(candidate) then return false,0,"candidate_template_pending" end
 if options.require_usable_durability~=false and (carried.maxDurability or 0)>0 and
   (carried.durabilityKnown~=true or (carried.durability or 0)==0) then return false,0,"repair_before_automatic_equip" end
 local reason=enhanced_block(carried,options)
 if reason then return false,0,reason end
 local role=M.role_comparison(candidate) or M.role_comparison(current)
 if not options.allow_special_templates and ((candidate.flags2 or 0)~=0 or candidate.hasSpell==true and not role or
    (candidate.scalingDistribution or 0)~=0 or (candidate.scalingValue or 0)~=0 or candidate.armorComparisonKnown~=true) then
  return false,0,"special_template_requires_policy_choice"
 end
 local next=stats(candidate)
 if not next then return false,0,"candidate_stats_unknown" end
 local occupancy=M.occupancy(equipped)
 if occupancy=="unknown" then return false,0,"equipment_slot_observation_pending" end
 if occupancy=="empty" then
  if role then return compare_role_gear(candidate,nil,options) end
  if candidate.itemClass==2 and not dps(candidate) then return false,0,"weapon_damage_unknown" end
  for _,value in pairs(next) do if value<0 and not options.statWeights then return false,0,"comparison_not_an_upgrade" end end
  return true,1,"empty_equipment_slot"
 end
 if not item_known(current) then return false,0,"displaced_item_template_pending" end
 if equipped.entry~=nil and equipped.entry~=current.itemId then return false,0,"displaced_item_template_mismatch" end
 reason=enhanced_block(equipped,options)
 if reason then return false,0,reason end
 if not options.allow_special_templates and (current.hasSpell==true and not role or current.armorComparisonKnown~=true or
    (current.flags2 or 0)~=0 or (current.scalingDistribution or 0)~=0 or (current.scalingValue or 0)~=0) then return false,0,"special_baseline_requires_policy_choice" end
 if not same_slot(candidate,current) then return false,0,"incomparable_equipment_types" end
 if role then return compare_role_gear(candidate,current,options) end
 local old=stats(current)
 local nr,pr=resistances(candidate),resistances(current)
 if not old or not nr or not pr then return false,0,"comparison_facts_unknown" end
 local gain=(candidate.armor or 0)-(current.armor or 0)
 local dominates=gain>=0
 for i=1,6 do
  local delta=(nr[i] or 0)-(pr[i] or 0);dominates=dominates and delta>=0;gain=gain+delta
 end
 local losses={}
 for kind,value in pairs(old) do
  local delta=(next[kind] or 0)-value
  if delta<0 then dominates=false;losses[kind]=-delta end
 end
 for kind,value in pairs(next) do
  gain=gain+value-(old[kind] or 0)
  if old[kind]==nil and value<0 then dominates=false;losses[kind]=-value end
 end
 for kind,value in pairs(old) do if next[kind]==nil then gain=gain-value end end
 if options.statWeights then
  gain=((candidate.armor or 0)-(current.armor or 0))*(options.armorWeight or 0)
  for kind,value in pairs(next) do gain=gain+(value-(old[kind] or 0))*(options.statWeights[kind] or options.statWeights[tostring(kind)] or 0) end
  for kind,value in pairs(old) do if next[kind]==nil then gain=gain-value*(options.statWeights[kind] or options.statWeights[tostring(kind)] or 0) end end
  dominates=true
 end
 if candidate.itemClass==2 then
  local nd,pd=dps(candidate),dps(current)
  if not nd or not pd then return false,0,"weapon_damage_unknown" end
  local cost=0
  local class=classes.get(options.classId)
  if not dominates and class and class.weapon_tradeoff then
   dominates,cost=class.weapon_tradeoff(candidate,current,losses,nr,pr)
  end
  gain=(nd-pd-cost)*(options.weaponDpsWeight or 1)
 end
 return dominates and gain>(options.minimum_score_gain or 0),gain,dominates and "" or "comparison_not_an_upgrade"
end

function M.preview(frame)
 local options=options_for(frame.context,frame.options)
 options.classId=(frame.context or {}).classId or options.classId
 local upgrade,gain,reason,comparison=M.compare(frame.candidate,frame.candidateFacts,frame.current,frame.currentFacts,options)
 return {upgrade=upgrade,scoreGain=gain,reason=reason,comparison=comparison}
end
function M.evaluate(frame)
 if frame.mode=="preview" then return M.preview(frame) end
 local inventory=frame.inventory or frame
 local context=inventory.gearContext or {}
 local options=options_for(context,frame.options)
 options.classId=context.classId
 local templates=context.templates or {}
 local equipment={}
 for _,row in ipairs(inventory.equipment or {}) do equipment[row.slot or 0]=row end
 local rows={}
 for _,source in ipairs(inventory.items or {}) do
  local row=copy(source)
  row.gearEquipEligible,row.conservativeUpgrade=false,false
  row.gearEquipmentSlot,row.expectedEquippedItemGuid=0,"0"
  row.gearBlockedReason="no_observed_legal_equipment_destination"
  local facts=source.gearFacts or {}
  local entry=source.item and source.item.entry
  local candidate=entry and templates[tostring(entry)]
  local best
  for _,dest in ipairs(facts.destinations or {}) do
   if dest.eligible==true then
    local slot=dest.equipmentSlot or 0
    local worn=equipment[slot]
    if worn and tostring(worn.itemGuid or "0")==tostring(dest.expectedEquippedItemGuid or "0") then
     local current=templates[tostring(worn.entry or 0)]
     local upgrade,gain,reason,comparison=M.compare(candidate,facts,current,worn,options)
     local empty=M.occupancy(worn)=="empty"
     if not best or upgrade and not best.upgrade or upgrade==best.upgrade and
       (empty and not best.empty or empty==best.empty and (gain>best.gain or gain==best.gain and slot<best.slot)) then
      best={slot=slot,old=dest.expectedEquippedItemGuid or "0",upgrade=upgrade,gain=gain,reason=reason,empty=empty,
            comparison=comparison,role=M.role_comparison(candidate) or M.role_comparison(current)}
     end
    end
   elseif row.gearBlockedReason=="no_observed_legal_equipment_destination" and dest.blockedReason then row.gearBlockedReason=dest.blockedReason end
  end
  if best then
   row.gearEquipEligible=(best.reason=="" or best.reason=="comparison_not_an_upgrade" or best.reason=="empty_equipment_slot")
   row.conservativeUpgrade=best.upgrade
   row.gearEquipmentSlot,row.expectedEquippedItemGuid=best.slot,best.old
   row.gearBlockedReason=best.reason or ""
   row.gearComparison=best.comparison
   row.roleComparison=best.role or nil
   -- Empty-slot infinity is only an internal ordering value, never JSON data.
   row.gearScoreGain=best.empty and 0 or best.gain
  end
  rows[#rows+1]=row
 end
 return {items=rows}
end
return M
