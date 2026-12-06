-- Gear decisions are shared by group rolls, carried equipment and retention.
-- Inventory supplies placements and the exact items that each one displaces.
local M = {}
M.tuning = {allow_enhanced_comparison=false, allow_unknown_enhancements=false,
            allow_special_templates=false, require_usable_durability=true, minimum_score_gain=0}
local classes=assert(encounter_classes,"class policy closure required")

local function number(value)
 local v=tonumber(value)
 return v and v==v and v-v==0 and v or nil
end
local function uint(value,max)
 return type(value)=="number" and value>=0 and value<=max and value%1==0
end
local function copy(t)
 local out={}
 for key,value in pairs(t or {}) do out[key]=value end
 return out
end
local function options_for(context,overrides)
 local options=copy(M.tuning)
 local class=classes.get((context or {}).classId)
 for key,value in pairs(class and class.gear or {}) do options[key]=value end
 for key,value in pairs(overrides or {}) do options[key]=value end
 options.classId=(context or {}).classId or options.classId
 options.context=context or {}
 return options
end
local function known(item)
 return type(item)=="table" and item.available==true and uint(item.itemId,4294967295) and item.itemId>0
end
function M.occupancy(row)
 if type(row)~="table" or row.slotKnown==false then return "unknown" end
 if row.itemGuid~=nil and tostring(row.itemGuid)~="0" then return "occupied" end
 if row.slotKnown~=true or not uint(row.entry or 0,4294967295) then return "unknown" end
 if (row.entry or 0)>0 then return row.itemGuid==nil and "occupied" or "unknown" end
 return "empty"
end

-- Read-only previews can have an inventory type without a native destination.
-- Live comparisons always carry Inventory's actual placement.
local function slot_kind(item)
 local t=item.inventoryType
 if t==5 or t==20 then return "chest" end
 if t==13 or t==17 or t==21 then return "hand" end
 if t==14 or t==22 or t==23 then return "offhand" end
 if t==15 or t==25 or t==26 or t==28 then return "ranged" end
 if t==18 or t==27 then return "bag" end
 return t
end

local function fixed_self_effects(spell)
 local attrs=spell.attributes
 if spell.clientDefinitionKnown~=true or spell.clientBuild~=12340 then return nil,"client_spell_definition_unavailable" end
 if (spell.trigger or 0)==0 then return nil,"on_use_effect_requires_usage_value" end
 if spell.trigger~=1 then return nil,"triggered_effect_value_unresolved" end
 if (spell.charges or 0)~=0 or spell.durationIndex~=21 or (spell.category or 0)~=0 or
    ((spell.cooldownMs or 0)~=0 and spell.cooldownMs~=-1) or ((spell.categoryCooldownMs or 0)~=0 and spell.categoryCooldownMs~=-1) or
    type(attrs)~="table" or #attrs~=8 or (attrs[1]~=64 and attrs[1]~=192) or
    type(spell.conditions)~="table" or #spell.conditions~=8 or (spell.stances or 0)~=0 or
    (spell.stancesNot or 0)~=0 or (spell.targetMask or 0)~=0 or (spell.focus or 0)~=0 then
  return nil,"conditional_equipment_effect_unresolved"
 end
 for i=1,8 do
  if spell.conditions[i]~=0 or i>1 and attrs[i]~=0 then return nil,"conditional_equipment_effect_unresolved" end
 end
 if type(spell.effects)~="table" or #spell.effects==0 or #spell.effects>3 then return nil,"equipment_effects_unresolved" end
 local stats,damage,healing={},nil,nil
 -- Wrath UNIT_MOD stat order is Strength, Agility, Stamina, Intellect, Spirit.
 local itemStat={4,3,7,5,6}
 for _,e in ipairs(spell.effects) do
  if type(e)~="table" or e.kind~=6 or e.targetA~=1 or (e.targetB or 0)~=0 or e.dice~=1 or
     not number(e.points) or (e.perLevel or 0)~=0 or (e.triggerSpell or 0)~=0 or
     (e.periodMs or 0)~=0 or (e.chain or 0)~=0 or (e.radiusIndex or 0)~=0 or (e.itemType or 0)~=0 then
   return nil,"equipment_effect_magnitude_unresolved"
  end
  -- The client catalog already stores base points + 1 (fixed DieSides=1).
  local misc=e.miscValue or 0
  if e.aura==29 and uint(misc,4) then
   local stat=itemStat[misc+1]
   stats[stat]=(stats[stat] or 0)+e.points
  elseif e.aura==13 and misc==126 and not damage then damage=e.points
  elseif e.aura==135 and misc==126 and not healing then healing=e.points
  elseif e.aura==99 and misc==0 then stats[38]=(stats[38] or 0)+e.points
  elseif e.aura==124 and misc==0 then stats[39]=(stats[39] or 0)+e.points
  else return nil,"equipment_effect_unvalued" end
 end
 -- Equal healing and all-magic damage are one spell-power bonus.
 if damage or healing then
  if damage~=healing then return nil,"school_or_healing_effect_requires_role_value" end
  stats[45]=damage
 end
 return stats
end

local function item_spells(item)
 if item.itemSpellsKnown~=true then
  if item.hasSpell==true or item.itemSpells~=nil then return nil,"item_spell_slots_unknown" end
  return {}
 end
 if type(item.itemSpells)~="table" or #item.itemSpells~=5 then return nil,"item_spell_slots_unknown" end
 local result,seen,found={},{},false
 for i,spell in ipairs(item.itemSpells) do
  if type(spell)~="table" or (spell.slot or 0)~=i-1 or not uint(spell.spellId or 0,4294967295) then
   return nil,"item_spell_slots_unknown"
  end
  if (spell.spellId or 0)~=0 then
   if seen[spell.spellId] then return nil,"item_effect_stacking_unknown",spell.spellId end
   seen[spell.spellId]=true
   found=true
   local values,reason=fixed_self_effects(spell)
   if not values then return nil,reason,spell.spellId end
   for stat,value in pairs(values) do
    if result[stat]~=nil then return nil,"item_effect_stacking_unknown",spell.spellId end
    result[stat]=value
   end
  end
 end
 if found~=(item.hasSpell==true) then return nil,"item_spell_slots_unknown" end
 return result
end

local enchant_index="f5dc103421bfc42c1f4f5d3263de02dcbfde7351ec8badfd3196825108fd388f"
local function valid_stat(kind)
 return uint(kind,48) and (kind<=1 or kind>=3 and kind<=7 or kind>=12 and kind<=39 or kind>=43)
end
local function referenced(table_,id)
 local row=type(table_)=="table" and table_[tostring(id)]
 if type(row)=="table" and row.id==id then return row end
end
local function skill_sufficient(context,skill,rank)
 if context.skillsKnown~=true or context.skillsComplete~=true or not tonumber(context.skillsRevision) or
    tonumber(context.skillsRevision)<=0 then return false end
 for _,s in ipairs(context.skills or {}) do
  if s.skillId==skill then return uint(s.value or 0,65535) and s.value>0 and s.value>=rank end
 end
 return false
end
local function realized_enhancements(item,instance,options)
 local details=instance.enhancementDetails
 local proposed=instance.offered==true
 local prop,seed,slots
 if proposed then
  prop,seed=instance.randomProperty or 0,instance.randomSuffix or 0
  if not uint(prop,4294967295) or not uint(seed,4294967295) then return nil,"invalid_roll_property" end
  if prop>=2147483648 then prop=prop-4294967296 end
  if prop==0 then
   if seed~=0 then return nil,"suffix_factor_without_selected_property" end
   return {}
  end
  slots={}
 else
  local prepared=instance.enhancementResolution
  if options.readOnlyPrepared and prepared then
   if options.allow_enhanced_comparison and prepared.complete==true and prepared.referenceOnly==true and
      prepared.indexSHA256==enchant_index and prepared.itemId==item.itemId and prepared.itemGuid==instance.itemGuid then
    return {prepared=true}
   end
   if instance.hasEnhancements==true then return nil,"enhanced_item_comparison_requires_policy_choice" end
  end
  if instance.hasEnhancements~=true and not details then return {} end
  if type(details)~="table" or details.idKnownMask~=4095 or details.durationKnownMask~=4095 or details.chargesKnownMask~=4095 or
     details.propertySeedKnown~=true or details.randomPropertyIdKnown~=true then return nil,"complete_native_enhancement_fields_required" end
  prop,seed=details.randomPropertyId or 0,details.propertySeed or 0
  if not number(prop) or prop%1~=0 or prop < -2147483648 or prop>=2147483648 or not uint(seed,4294967295) then
   return nil,"invalid_observed_random_property"
  end
  slots={}
  local any=prop~=0 or seed~=0
  for _,row in ipairs(details.enchantments or {}) do
   local slot,id=row.slot or 0,row.id or 0
   if not uint(slot,11) or slots[slot]~=nil or not uint(id,4294967295) then return nil,"invalid_observed_enchantment_slots" end
   if (row.durationRaw or 0)~=0 or (row.charges or 0)~=0 then return nil,"temporary_or_charged_enchantment_value_unresolved" end
   slots[slot]=id
   any=any or id~=0
  end
  if any~=(instance.hasEnhancements==true) then return nil,"observed_enhancement_presence_mismatch" end
  if not any then return {slotsKnown=true} end
 end
 local context=options.context or {}
 local refs=context.references
 if type(refs)~="table" or refs.available~=true or refs.build~=12340 or refs.indexSha256~=enchant_index or
    refs.scope~="PUBLIC_BASE_REFERENCE_NOT_CURRENT_REALM_OR_ACTIVE_EFFECT_PROOF" then return nil,"equipment_enchantment_reference_unavailable" end
 local random
 if prop~=0 then
  random=referenced(prop<0 and refs.randomSuffixes or refs.randomProperties,math.abs(prop))
  if not random or type(random.enchantmentIds)~="table" or #random.enchantmentIds~=5 then return nil,"random_property_reference_missing" end
  for i,id in ipairs(random.enchantmentIds) do
   if not uint(id,4294967295) then return nil,"random_property_reference_invalid" end
   if proposed then slots[6+i]=id
   elseif (slots[6+i] or 0)~=id then return nil,"observed_random_slot_does_not_match_reference" end
  end
 end
 local result={stats={},resistances={0,0,0,0,0,0},armor=0,damage=0,slotsKnown=not proposed,
               property=prop,seed=seed,reference=refs.indexSha256}
 for slot=0,11 do
  local id=slots[slot] or 0
  if id~=0 then
   local enchant=referenced(refs.enchantments,id)
   if not enchant or type(enchant.effects)~="table" or #enchant.effects~=3 then return nil,"enchantment_reference_missing",id end
   if slot==5 or slot==6 or enchant.conditionId~=0 then return nil,"conditional_enchantment_value_unresolved",id end
   if slot>=2 and slot<=4 then
    local color=((item.queryProperties or {}).socketColors or {})[slot-1]
    if not uint(color,4294967295) or color<=1 then return nil,"gem_socket_context_unresolved",id end
   end
   if not uint(enchant.requiredLevel,4294967295) or not uint(enchant.requiredSkill,4294967295) or
      not uint(enchant.requiredSkillRank,4294967295) then return nil,"enchantment_requirements_unknown",id end
   if enchant.requiredLevel>0 and (context.levelKnown~=true or (context.level or 0)<enchant.requiredLevel) or
      enchant.requiredSkill>0 and not skill_sufficient(context,enchant.requiredSkill,enchant.requiredSkillRank) then
    return nil,"enchantment_recipient_requirement_unverified",id
   end
   for _,effect in ipairs(enchant.effects) do
    local kind,amount,arg=effect.type,effect.amount,effect.argument
    if kind~=0 then
     if not uint(amount,2147483647) or effect.maximum~=0 and effect.maximum~=amount then return nil,"variable_enchantment_amount",id end
     if (kind==4 or kind==5) and amount==0 then
      if prop>=0 or not random or type(random.allocationPct)~="table" or #random.allocationPct~=5 then return nil,"random_suffix_allocation_unknown",id end
      local allocation
      for index,match in ipairs(random.enchantmentIds) do
       if match==id then
        if allocation~=nil then return nil,"ambiguous_suffix_allocation",id end
        allocation=random.allocationPct[index]
       end
      end
      if not uint(allocation,4294967295) or allocation*seed>=4294967296 then return nil,"suffix_allocation_out_of_range",id end
      amount=math.floor(allocation*seed/10000)
     end
     if kind==2 then result.damage=result.damage+amount
     elseif kind==4 and arg==0 then result.armor=result.armor+amount
     elseif kind==4 and uint(arg,6) and arg>0 then result.resistances[arg]=result.resistances[arg]+amount
     elseif kind==5 and valid_stat(arg) then result.stats[arg]=(result.stats[arg] or 0)+amount
     else return nil,"enchantment_effect_unvalued",id end
    end
   end
  end
 end
 return result
end
local function unresolved_property(item,props,mods,instance)
 if (item.scalingDistribution or 0)~=0 or (item.scalingValue or 0)~=0 then return "level_scaling_value_unresolved" end
 if not props then return end
 local tail=props.trailingWords or {}
 local randomPool=(tail[8] or 0)~=0 or (tail[9] or 0)~=0
 if randomPool and not (mods.slotsKnown or mods.prepared or instance.offered) then return "random_item_properties_unresolved" end
 if (props.itemSet or 0)~=0 then return "set_bonus_value_unresolved" end
 local sockets=(props.socketBonus or 0)~=0
 for _,color in ipairs(props.socketColors or {}) do sockets=sockets or color~=0 end
 if (props.gemProperties or 0)~=0 or sockets and not mods.slotsKnown then return "socket_value_unresolved" end
 if (props.itemLimitCategory or 0)~=0 then return "equipment_limit_category_unresolved" end
 if (props.area or 0)~=0 or (props.map or 0)~=0 then return "area_restricted_equipment" end
 if (props.duration or 0)~=0 then return "time_limited_equipment_value_unresolved" end
 if (props.startQuest or 0)~=0 or (props.lockId or 0)~=0 then return "quest_or_lock_properties_require_retention" end
 if (tail[16] or 0)~=0 or (tail[26] or 0)~=0 or (tail[29] or 0)~=0 then return "special_template_requires_policy_choice" end
 return nil,(randomPool or sockets) and #tail==29
end

local function values(item,instance,options)
 if not known(item) then return nil,"item_template_pending" end
 if not options.allow_unknown_enhancements and instance.enhancementsKnown~=true and instance.offered~=true and
    not (instance.bag and slot_kind(item)=="bag") then return nil,"enhancement_context_pending" end
 local mods,modReason,enchantID=realized_enhancements(item,instance,options)
 if not mods then return nil,modReason,enchantID end
 local props=item.queryProperties
 if props~=nil and (type(props)~="table" or props.known~=true) then return nil,"item_query_properties_unknown" end
 local reason,resolvedSpecial=unresolved_property(item,props,mods,instance)
 if reason then return nil,reason end
 local effects,why,id=item_spells(item)
 if not effects then return nil,why,id end
 if not options.allow_special_templates and (item.armorComparisonKnown~=true and not resolvedSpecial or (item.flags2 or 0)~=0) then
  return nil,"special_template_requires_policy_choice"
 end
 if not props and not options.allow_special_templates and (
    item.comparisonPropertiesKnown==false or item.weaponComparisonKnown==false and item.itemClass==2 or
    item.hasSpell==true and item.comparisonPropertiesKnown~=true and item.weaponComparisonKnown~=true) then
  return nil,"item_comparison_properties_unknown"
 end
 local v={stats={},effects=effects,armor=number(item.armor or 0),block=number(props and props.blockValue or 0),
          resistances=item.resistances,dps=0,enhancements=mods,range=number(item.rangeModifier or 0),ammo=item.ammoType or 0,
          capacity=0,family=0,bag=slot_kind(item)=="bag"}
 if not v.armor or not v.block or not v.range then return nil,"comparison_facts_unknown" end
 v.armor=v.armor+(mods.armor or 0)
 if type(v.resistances)~="table" then
  if item.armorComparisonKnown~=true then return nil,"resistances_unknown" end
  v.resistances={0,0,0,0,0,0}
 end
 if #v.resistances~=6 then return nil,"resistances_unknown" end
 local resistances={}
 for i=1,6 do
  if not uint(v.resistances[i],4294967295) then return nil,"resistances_unknown" end
  resistances[i]=v.resistances[i]+(mods.resistances and mods.resistances[i] or 0)
 end
 v.resistances=resistances
 for _,stat in ipairs(item.stats or {}) do
  local kind,val=stat.type or 0,number(stat.value or 0)
  if not valid_stat(kind) or not val or v.stats[kind]~=nil then return nil,"candidate_stats_unknown" end
  v.stats[kind]=val
 end
 for kind,val in pairs(effects) do v.stats[kind]=(v.stats[kind] or 0)+val end
 for kind,val in pairs(mods.stats or {}) do v.stats[kind]=(v.stats[kind] or 0)+val end
 local sum=0
 for _,row in ipairs(item.damages or {}) do
  local low,high,school=number(row.minimum or 0),number(row.maximum or 0),row.school or 0
  if not low or not high or low<0 or high<low or not uint(school,6) then return nil,"weapon_damage_unknown" end
  sum=sum+(low+high)/2
 end
 if item.itemClass==2 then
  local delay=number(item.delayMs)
  if not delay or delay<=0 or sum<=0 then return nil,"weapon_damage_unknown" end
  v.dps=(sum+(mods.damage or 0))*1000/delay
 elseif sum>0 or (mods.damage or 0)~=0 then return nil,"damage_application_unresolved" end
 if v.bag then
  v.capacity=props and props.containerSlots or item.containerSlots
  if not uint(item.subclass or 0,255) or not uint(v.capacity,36) or v.capacity==0 then return nil,"bag_capacity_or_family_unknown" end
  -- A container's class/subclass defines what it accepts. The template's
  -- bagFamily describes where the item itself can be stored.
  v.family=tostring(item.itemClass)..":"..tostring(item.subclass or 0)
  v.general=item.itemClass==1 and (item.subclass or 0)==0
 end
 return v
end

function M.uncertainty(item,instance,context)
 local result,reason,id=values(item,instance or {},options_for(context))
 if not result then return reason,id end
end
local function weight(weights,kind,default)
 if not weights then return default end
 return number(weights[kind] or weights[tostring(kind)] or 0)
end
local function add_stats(total,stats,sign)
 for k,v in pairs(stats) do total[k]=(total[k] or 0)+sign*v end
end
local function inventory_slot(item,slot)
 if slot~=nil then return slot end
 return slot_kind(item)=="ranged" and 17 or nil
end

-- One comparison for a placement: add the proposed item, subtract every
-- displaced item, then apply the actor's weights once to the complete delta.
function M.compare(candidate,carried,current,equipped,options,additional)
 options=options or M.tuning
 carried,equipped=carried or {},equipped or {}
 if not known(candidate) then return false,0,"candidate_template_pending" end
 if options.require_usable_durability~=false and (carried.maxDurability or 0)>0 and
    (carried.durabilityKnown~=true or (carried.durability or 0)==0) then return false,0,"repair_before_automatic_equip" end
 local occupancy=M.occupancy(equipped)
 if occupancy=="unknown" then return false,0,"equipment_slot_observation_pending" end
 local new,reason,id=values(candidate,carried,options)
 if not new then return false,0,reason,{known=false,itemEntry=candidate.itemId,spellId=id} end
 local removed={}
 if occupancy=="occupied" then
  if not known(current) then return false,0,"displaced_item_template_pending" end
  if equipped.entry~=nil and equipped.entry~=current.itemId then return false,0,"displaced_item_template_mismatch" end
  if slot_kind(candidate)~=slot_kind(current) then
   -- An offhand can alternate between a weapon, a shield and a held item.
   -- Every other replacement must agree on the observed equipment type.
   local a,b=slot_kind(candidate),slot_kind(current)
   if options.equipmentSlot~=16 or not (a=="hand" or a=="offhand") or not (b=="hand" or b=="offhand") then
    return false,0,"incomparable_equipment_types"
   end
  end
  removed[1]={item=current,instance=equipped}
 end
 for _,other in ipairs(additional or {}) do removed[#removed+1]=other end
 local class=classes.get(options.classId)
 local weights=options.statWeights or class and class.reward_stats
 local armorWeight=options.armorWeight
 if armorWeight==nil then armorWeight=options.statWeights and 0 or weights and .15 or 1 end
 local capacityWeight=options.bagSlotWeight or 1
 local blockWeight=options.blockWeight or armorWeight
 local weaponWeight=options.weaponDpsWeight or class and class.reward_weapon_dps_weight or 1
 local rangedWeight=options.rangedDpsWeight or weaponWeight
 if not number(capacityWeight) or not number(armorWeight) or not number(blockWeight) or not number(weaponWeight) or not number(rangedWeight) then return false,0,"gear_role_weights_unknown" end
 local delta,passives={},{}
 local armor,block,dpsScore,capacity,oldScore=new.armor,new.block,0,new.capacity,0
 local res={}
 for i=1,6 do res[i]=new.resistances[i] end
 add_stats(delta,new.stats,1)
 add_stats(passives,new.effects,1)
 local slot=inventory_slot(candidate,options.equipmentSlot)
 dpsScore=new.dps*(slot==17 and rangedWeight or weaponWeight)
 local dpsGain=new.dps
 for _,source in ipairs(removed) do
  local v,why,spellId=values(source.item,source.instance,options)
  if not v then return false,0,why,{known=false,itemEntry=source.item and source.item.itemId,effectId=spellId} end
  if new.bag~=v.bag then return false,0,"incomparable_equipment_types" end
  if new.bag and new.family~=v.family and not (new.general and new.capacity>=v.capacity) then
   return false,0,"bag_family_tradeoff_unvalued"
  end
  if new.dps>0 and v.dps>0 and (new.range~=v.range or new.ammo~=v.ammo) then return false,0,"weapon_range_or_ammo_tradeoff_unvalued" end
  armor,block,capacity=armor-v.armor,block-v.block,capacity-v.capacity
  local oldDpsWeight=inventory_slot(source.item,source.slot or slot)==17 and rangedWeight or weaponWeight
  dpsScore=dpsScore-v.dps*oldDpsWeight
  dpsGain=dpsGain-v.dps
  add_stats(delta,v.stats,-1)
  add_stats(passives,v.effects,-1)
  for i=1,6 do
   res[i]=res[i]-v.resistances[i]
   oldScore=oldScore+v.resistances[i]*(weight(options.resistanceWeights,i,1) or 0)
  end
  oldScore=oldScore+v.armor*armorWeight+v.block*blockWeight+v.dps*oldDpsWeight+v.capacity*capacityWeight
  for k,value in pairs(v.stats) do oldScore=oldScore+value*(weight(weights,k,1) or 0) end
 end
 local score=armor*armorWeight+block*blockWeight+dpsScore+capacity*capacityWeight
 local listed=0
 local dominates=armor>=0 and block>=0 and capacity>=0 and dpsGain>=0
 local dominated=armor<=0 and block<=0 and capacity<=0 and dpsGain<=0
 local losses={}
 for kind,amount in pairs(delta) do
  local w=weight(weights,kind,1)
  if not w then return false,0,"gear_role_weights_unknown" end
  local value=amount*w
  score=score+value
  listed=listed+(amount-(passives[kind] or 0))*w
  if amount<0 then losses[kind]=-amount;dominates=false end
  if amount>0 then dominated=false end
 end
 for i=1,6 do
  local w=weight(options.resistanceWeights,i,1)
  if not w then return false,0,"gear_role_weights_unknown" end
  score=score+res[i]*w
  if res[i]<0 then dominates=false end
  if res[i]>0 then dominated=false end
 end
 if not number(score) then return false,0,"gear_role_weights_unknown" end
 local detail={known=true,dominatedByWorn=#removed>0 and dominated,scoreGain=score,statScoreGain=listed,statChanges=delta,
               spellPowerGain=passives[45] or 0,spellPowerWeight=weight(weights,45,1),
               armorGain=armor,blockGain=block,weaponDpsGain=dpsGain,capacityGain=capacity,
               candidateProperty=new.enhancements.property,observedSuffixFactor=new.enhancements.seed,
               enhancementReference=new.enhancements.reference}
 -- Lua's JSON bridge requires object keys to be strings.
 local displayed={}
 for k,v in pairs(delta) do if v~=0 then displayed[tostring(k)]=v end end
 detail.statChanges=displayed
 local threshold=options.minimum_score_gain or 0
 if options.minimum_relative_gain~=nil then threshold=math.max(threshold,math.abs(oldScore)*options.minimum_relative_gain) end
 local admissible=dominates or weights~=nil and options.require_dominance~=true
 if options.require_dominance~=true and not weights and not dominates and class and class.weapon_tradeoff and #removed==1 and candidate.itemClass==2 then
  local ok,cost=class.weapon_tradeoff(candidate,current,losses,new.resistances,current.resistances or {0,0,0,0,0,0})
  admissible=ok and dpsGain>cost
 end
 local empty=#removed==0
 local better=admissible and (score>threshold or empty and score==0 and not new.bag)
 return better,score,better and (empty and "empty_equipment_slot" or "") or "comparison_not_an_upgrade",detail
end

function M.preview(frame)
 local options=options_for(frame.context,frame.options)
 options.readOnlyPrepared=true
 local upgrade,gain,reason,detail=M.compare(frame.candidate,frame.candidateFacts,frame.current,frame.currentFacts,options,frame.additional)
 return {upgrade=upgrade,scoreGain=gain,reason=reason,comparison=detail}
end
-- The ordinary State and RollState surfaces describe the same worn slots.
-- Containers occupy slots 19..22 and have their own native operation.
local function equipment_rows(view)
 local out={}
 for _,row in ipairs(view.equipment or {}) do out[row.slot or 0]=row end
 for _,bag in ipairs(view.inventoryBags or {}) do
  local index=bag.bag or 0
  if index>0 and index<=4 and bag.slotKnown==true and bag.contentsKnown==true then
   out[18+index]={slot=18+index,slotKnown=true,itemGuid=bag.containerGuid or "0",entry=bag.entry or 0,
                  metadataKnown=bag.metadataKnown,stackCount=bag.containerGuid and 1 or 0,bag=bag}
  end
 end
 return out
end

local function state_rank(row)
 if row.upgrade then return 3 end
 if row.unknown then return 2 end
 return 1
end
local function prefer(a,b)
 if not b then return true end
 local ar,br=state_rank(a),state_rank(b)
 if ar~=br then return ar>br end
 if a.gain~=b.gain then return a.gain>b.gain end
 return a.slot<b.slot
end
local function negative(slot,reason,certain)
 return {slot=slot,gain=0,upgrade=false,unknown=not certain,eligible=false,reason=reason}
end
local permanent={item_class_or_race_restricted=true}
local function assess_placement(candidate,instance,p,rows,templates,options,legacy)
 local slot=p.equipmentSlot or 0
 if not uint(slot,22) then return negative(0,"invalid_equipment_slot") end
 local blocked=p.blockedReason or ""
 local executable=p.mechanicalExecutable==true or legacy and p.eligible==true
 if not executable then
  local level=options.futureLevel
  local levelBlocked=blocked=="item_required_level_not_met" or blocked=="bag_required_level_not_met"
  if levelBlocked and p.levelOnlyBlocker==true and level and (candidate.requiredLevel or 0)<=level
     and p.proficiencyKnown==true and ((p.requiredProficiency or 0)==0 or (p.observedProficiency or 0)>0) then
   executable=true
  elseif levelBlocked and level and (candidate.requiredLevel or 0)<=level then
   return negative(slot,"other_placement_requirements_unverified")
  else
   return negative(slot,blocked~="" and blocked or "placement_unavailable",permanent[blocked] or
     level and levelBlocked and (candidate.requiredLevel or 0)>level)
  end
 end
 local worn=rows[slot]
 local occupancy=M.occupancy(worn)
 if occupancy=="unknown" then return negative(slot,"equipment_slot_observation_pending") end
 local original=tostring(p.incumbentItemGuid or p.expectedEquippedItemGuid or "0")
 if original~=tostring(worn.itemGuid or "0") or not legacy and (p.incumbentEntry or 0)~=(worn.entry or 0) then
  return negative(slot,"displaced_item_observation_changed")
 end
 local extra,seen={},{}
 if not legacy then
  for _,d in ipairs(p.displaced or {}) do
   local which=d.equipmentSlot or 0
   local row=rows[which]
   if not uint(which,22) or seen[which] or not row or M.occupancy(row)~="occupied" or
      not d.itemGuid or d.itemGuid=="0" or d.itemGuid~=row.itemGuid or d.entry~=row.entry then
    return negative(slot,"displaced_item_observation_changed")
   end
   seen[which]=true
   if which~=slot then extra[#extra+1]={item=templates[tostring(row.entry)],instance=row,slot=which} end
  end
  if occupancy=="occupied" and not seen[slot] then return negative(slot,"displaced_item_observation_changed") end
 end
 local old=templates[tostring(worn.entry or 0)]
 local opts=copy(options)
 opts.equipmentSlot=slot
 local better,gain,reason,detail=M.compare(candidate,instance,old,worn,opts,extra)
 local confirmed=reason=="" or reason=="empty_equipment_slot" or reason=="comparison_not_an_upgrade"
 return {slot=slot,old=original,upgrade=better,gain=gain,reason=reason,comparison=detail,unknown=not confirmed,eligible=true,
         expectedOffhandItemGuid=slot==15 and seen[16] and rows[16].itemGuid or nil}
end
function M.appraise(frame)
 local item=frame.candidate
 if not known(item) then return negative(0,"candidate_template_pending") end
 local rows=frame.rows or equipment_rows(frame.view or {})
 local options=options_for(frame.context,frame.options)
 local best
 local alternatives=frame.includeAlternatives and {} or nil
 for _,placement in ipairs(frame.placements or {}) do
  if type(placement)=="table" then
   local result=assess_placement(item,frame.candidateFacts or {},placement,rows,frame.templates or {},options,frame.legacy==true)
   if alternatives then alternatives[#alternatives+1]=copy(result) end
   if prefer(result,best) then best=result end
  end
 end
 best=best or negative(0,"no_observed_equipment_placement")
 best.alternatives=alternatives
 return best
end
function M.evaluate(frame)
 if frame.mode=="preview" then return M.preview(frame) end
 if frame.mode=="placement" then return M.appraise(frame) end
 local inventory=frame.inventory or frame
 local context=inventory.gearContext or {}
 local templates=context.templates or {}
 local rows,equipment={},equipment_rows(inventory)
 for _,source in ipairs(inventory.items or {}) do
  local row=copy(source)
  local facts=source.gearFacts or {}
  local placements=facts.placements or facts.destinations
  local reference=source.item or {}
  local item=templates[tostring(reference.entry)]
  if facts.placements and type(placements)=="table" then
   local exact={}
   for _,dest in ipairs(facts.destinations or {}) do exact[dest.equipmentSlot or 0]=dest end
   local owned={}
   for _,placement in ipairs(placements) do
    local slot=placement.equipmentSlot or 0
    local dest=exact[slot]
    local reason
    if source.metadataKnown~=true or not reference.itemGuid or reference.itemGuid=="0" or reference.stackCount~=1 then
     reason="exact_single_owned_item_in_supported_bag_required"
    elseif slot<19 then
     local boundOffhand=false
     if dest and dest.blockedReason=="two_hand_weapon_requires_exact_offhand_binding" and slot==15 then
      for _,removed in ipairs(placement.displaced or {}) do
       if removed.equipmentSlot==16 and removed.itemGuid and removed.itemGuid~="0" then boundOffhand=true end
      end
     end
     if not dest or (dest.expectedEquippedItemGuid or "0")~=(placement.incumbentItemGuid or "0") then
      reason="owned_destination_observation_required"
     elseif dest.eligible~=true and not boundOffhand then reason=dest.blockedReason or "owned_destination_unavailable" end
    elseif slot-18==(reference.bag or 0) then
     reason="container_cannot_replace_its_own_source"
    end
    if reason and placement.mechanicalExecutable==true then
     placement=copy(placement)
     placement.mechanicalExecutable,placement.blockedReason=false,reason
    end
    owned[#owned+1]=placement
   end
   placements=owned
  end
  local best=M.appraise({candidate=item,candidateFacts=facts,rows=equipment,templates=templates,context=context,
                         options=frame.options,placements=placements,legacy=facts.placements==nil,includeAlternatives=frame.includeAlternatives})
  row.gearEquipEligible=best.eligible==true and not best.unknown
  row.gearAssessmentKnown=not best.unknown
  row.conservativeUpgrade=best.upgrade
  row.gearEquipmentSlot=best.slot
  row.expectedEquippedItemGuid=best.old or "0"
  row.expectedOffhandItemGuid=best.expectedOffhandItemGuid
  row.gearBlockedReason=best.reason
  row.gearComparison=best.comparison
  row.gearAppraised=type(placements)=="table" and #placements>0
  row.gearScoreGain=best.gain
  row.gearAlternatives=best.alternatives
  rows[#rows+1]=row
 end
 return {items=rows}
end
return M
