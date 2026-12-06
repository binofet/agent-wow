local classes=assert(encounter_classes,"class policy closure required")
-- This policy compares observed gear. The native roll capability owns the
-- immutable offer, current body/visit, deadline, one vote and server receipt.
-- Joel's assigned disenchanter is the verified Mira body GUID4. This role is
-- authored Lua intent; the observed self GUID still binds every offer/vote.
-- Keep the legacy deadline knob name for authored policies. It controls when
-- incomplete facts fall back to Pass. Confirmed non-upgrades can be disenchanted.
-- Never propose Greed; legacy Greed reservations remain importable below.
local M = {tuning = {future_levels = 3, pass_below_ms = 1500, disenchanter_guid = "4"}}
local observation, sequence, proposed
local state = {reservations = {}}
local UINT32 = 4294967295
-- Earlier RollState versions only expose native ItemDetails and wearer skills.
-- These Wrath inventory-type slots serve those observations; new views provide
-- the actual mechanical placement array, including compound displacement.
local legacy_slots={[1]={0},[2]={1},[3]={2},[4]={3},[5]={4},[6]={5},[7]={6},[8]={7},
    [9]={8},[10]={9},[11]={10,11},[12]={12,13},[13]={15},[14]={16},[15]={17},[16]={14},
    [17]={15},[19]={18},[20]={4},[21]={15},[22]={16},[23]={16},[25]={17},[26]={17},[28]={17}}
local weapon_skills={[0]=44,172,45,46,54,160,229,43,55,[10]=136,[13]=473,[15]=173,
    [16]=176,[17]=253,[18]=226,[19]=228,[20]=356}
local armor_skills = {[1]=415,[2]=414,[3]=413,[4]=293}

local function uint(n, limit)
    return type(n)=="number" and n>=0 and n<=limit and n==math.floor(n)
end
local function decimal(s, zero)
    if type(s)~="string" or #s<1 or #s>20 then return false end
    if s=="0" then return zero==true end
    if byte_at(s,1)==48 then return false end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return false end end
    return #s<20 or s<="18446744073709551615"
end
local function revision(n) return decimal(n) or uint(n,9007199254740991) and n>0 end
local function list(t, limit)
    if type(t)~="table" or #t>limit then return false end
    local count=0
    for k in pairs(t) do if not uint(k,#t) or k==0 then return false end;count=count+1 end
    return count==#t
end
local function absent_false(v) return v==nil or v==false end
local function bit(mask, n) return uint(mask,UINT32) and math.floor(mask/2^n)%2==1 end
local function millis(v)
    if type(v)=="string" then
        if not decimal(v,true) or #v>6 then return nil end
        v=tonumber(v)
    end
    if uint(v,600000) then return v end
end
-- The roll metadata carries requirements. The same solicited query in
-- gearTemplates also exposes the five spell slots, resistances and range.
local function joined_gear_template(view,item)
    local facts=type(view.gearTemplates)=="table" and view.gearTemplates[tostring(item.itemId)]
    if type(facts)~="table" or facts.available~=true or facts.itemId~=item.itemId or
       facts.itemClass~=item.itemClass or facts.subclass~=item.subclass or facts.inventoryType~=item.inventoryType or
       facts.quality~=item.quality or (facts.requiredLevel or 0)~=(item.requiredLevel or 0) or
       (facts.flags or 0)~=(item.flags or 0) or (facts.flags2 or 0)~=(item.flags2 or 0) or
       (facts.armor or 0)~=(item.armor or 0) or (facts.hasSpell==true)~=(item.hasSpell==true) or (facts.delayMs or 0)~=(item.delayMs or 0) then return end
    local props=facts.queryProperties
    if props then
        if props.known~=true then return end
        for _,field in ipairs({"allowableClass","allowableRace","requiredSkill","requiredSkillRank","requiredSpell","requiredHonorRank","requiredCityRank","requiredReputationFaction","requiredReputationRank","itemLevel"}) do
            if (props[field] or 0)~=(item[field] or 0) then return end
        end
    end
    for _,fields in ipairs({{"stats","type","value"},{"damages","minimum","maximum","school"}}) do
        local a,b=facts[fields[1]] or {},item[fields[1]] or {}
        if type(a)~="table" or type(b)~="table" or #a~=#b then return end
        for index,row in ipairs(a) do
            if type(row)~="table" or type(b[index])~="table" then return end
            for j=2,#fields do
                local field=fields[j]
                if (row[field] or 0)~=(b[index][field] or 0) then return end
            end
        end
    end
    return facts
end
local function equipment(view)
    if view.equipmentKnown~=true or not revision(view.equipmentRevision) or not list(view.equipment,19) or
        #view.equipment~=19 then return nil end
    local slots,guids={},{}
    for _,row in ipairs(view.equipment) do
        if type(row)~="table" or not uint(row.slot or 0,18) or row.slotKnown~=true or slots[row.slot or 0] then return nil end
        local guid=row.itemGuid or "0"
        if not decimal(guid,true) then return nil end
        if guid=="0" then
            if (row.entry or 0)~=0 or (row.stackCount or 0)~=0 or row.metadataKnown==true then return nil end
        elseif guids[guid] or row.metadataKnown~=true or not uint(row.entry,UINT32) or row.entry==0 or
            (row.stackCount or 1)~=1 then return nil end
        guids[guid]=true;slots[row.slot or 0]=row
    end
    return slots
end
local function skills(view)
    if view.skillsKnown~=true or view.skillsComplete~=true or not revision(view.skillsRevision) or not list(view.skills or {},128) then return nil end
    local out={}
    for _,s in ipairs(view.skills or {}) do
        if type(s)~="table" or not uint(s.skillId,65535) or s.skillId==0 or out[s.skillId]~=nil or
            not uint(s.value or 0,65535) or not uint(s.maxValue or 0,65535) or (s.value or 0)>(s.maxValue or 0) then return nil end
        out[s.skillId]=s.value or 0
    end
    return out
end
local function legacy_placements(item,player,ranks,slots)
    local inv=item.inventoryType or 0
    local possible=legacy_slots[inv]
    if not possible then return nil,"gear_placement_facts_required" end
    local proficiency=0
    if item.itemClass==2 then
        proficiency=weapon_skills[item.subclass or 0]
        if not proficiency then return nil,"weapon_proficiency_unknown" end
    elseif item.itemClass==4 then
        proficiency=item.subclass==6 and 433 or armor_skills[item.subclass] or 0
    end
    if proficiency>0 and not ranks[proficiency] then return nil,"observed_proficiency_required" end
    if inv==28 or inv==22 then return nil,"current_relic_or_offhand_placement_required" end
    if inv==17 and (slots[16].itemGuid or "0")~="0" then return nil,"compound_placement_observation_required" end
    if (inv==14 or inv==23) and (slots[15].itemGuid or "0")~="0" then return nil,"current_offhand_placement_required" end
    if inv==13 and (ranks[118] or 0)>0 then return nil,"current_dual_wield_placements_required" end
    if item.itemClass==4 and armor_skills[item.subclass] and item.subclass>(classes.get(player.classId).max_armor or 0) then
        return false,"item_class_or_race_restricted"
    end
    local out={}
    for _,slot in ipairs(possible) do
        out[#out+1]={equipmentSlot=slot,expectedEquippedItemGuid=slots[slot].itemGuid or "0",eligible=true}
    end
    return out
end
local function classification(view,offer,templates,hydrated,gear,context)
    local key=tostring(offer.itemEntry)
    local item=templates[key]
    if type(item)~="table" or item.available~=true or item.pending==true or item.itemId~=offer.itemEntry then
        return "unknown","offered_item_template_pending"
    end
    if not uint(item.quality or 0,7) or offer.itemCount~=1 then
        return "unknown","offered_item_instance_properties_unresolved"
    end
    local player=view.player
    if type(player)~="table" or player.guid~=view.selfGuid or player.present~=true or player.mapKnown~=true or
        (player.mapId or 0)~=(offer.mapId or 0) or player.classKnown~=true or player.raceKnown~=true or player.levelKnown~=true or
        not uint(player.classId,11) or not classes.get(player.classId) or not uint(player.raceId,11) or player.raceId==0 or
        not uint(player.level,UINT32) or player.level==0 then return "unknown","current_wearer_facts_required" end
    local instance={offered=true,randomProperty=offer.randomProperty or 0,randomSuffix=offer.randomSuffix or 0}
    if not hydrated[key] then return "unknown","item_query_join_unavailable" end
    if not gear or type(gear.uncertainty)~="function" then return "unknown","shared_equipment_appraisal_required" end
    local unvalued,detail=gear.uncertainty(hydrated[key],instance,context)
    if unvalued then return "unknown",unvalued,{known=false,itemEntry=offer.itemEntry,effectId=detail} end
    if not uint(item.allowableClass,UINT32) or not uint(item.allowableRace,UINT32) then return "unknown","item_requirements_unknown" end
    if not bit(item.allowableClass,player.classId-1) or not bit(item.allowableRace,player.raceId-1) then return "not_useful","item_class_or_race_restricted" end
    for _,field in ipairs({"requiredSpell","requiredHonorRank","requiredCityRank","requiredReputationFaction","requiredReputationRank"}) do
        if (item[field] or 0)~=0 then return "unknown","special_equip_requirement_unobserved" end
    end
    if not uint(item.requiredLevel or 0,UINT32) then return "unknown","item_level_unknown" end
    local future=player.level+M.tuning.future_levels
    if (item.requiredLevel or 0)>future then return "not_useful","outside_future_level_preference" end
    local ranks,slots=skills(view),equipment(view)
    if not ranks or not slots then return "unknown","current_skill_and_equipment_facts_required" end
    if not uint(item.requiredSkill or 0,65535) or not uint(item.requiredSkillRank or 0,65535) then return "unknown","item_skill_requirement_unknown" end
    if (item.requiredSkill or 0)~=0 and ((ranks[item.requiredSkill] or 0)==0 or ranks[item.requiredSkill]<(item.requiredSkillRank or 0)) then
        return "unknown","observed_proficiency_required"
    end
    if not gear or type(gear.appraise)~="function" then return "unknown","shared_equipment_appraisal_required" end
    local placements,reason
    local legacy=view.gearPlacements==nil
    if legacy then
        if view.gearTemplates==nil and (item.hasSpell==true or item.armorComparisonKnown~=true or
            item.itemClass==2 and item.weaponComparisonKnown~=true or (item.flags or 0)~=0 or (item.flags2 or 0)~=0) then
            return "unknown","complete_item_query_required"
        end
        placements,reason=legacy_placements(item,player,ranks,slots)
        if not placements then return placements==false and "not_useful" or "unknown",reason end
    else
        local group=type(view.gearPlacements)=="table" and view.gearPlacements[key]
        if type(group)~="table" then return "unknown","current_gear_placements_required" end
        placements=group.placements or {}
        if not list(placements,23) then return "unknown","invalid_gear_placements" end
    end
    for _,p in ipairs(placements) do
        if type(p)~="table" or not uint(p.equipmentSlot or 0,22) then return "unknown","invalid_gear_placements" end
        if (p.equipmentSlot or 0)>=19 and (view.inventoryKnown~=true or not revision(view.inventoryRevision)) then
            return "unknown","current_inventory_baseline_required"
        end
        local worn=slots[p.equipmentSlot or 0]
        if worn and (worn.itemGuid or "0")~="0" and
            (worn.durabilityKnown~=true or not uint(worn.durability or 0,UINT32) or not uint(worn.maxDurability or 0,UINT32) or
             (worn.maxDurability or 0)>0 and ((worn.durability or 0)==0 or worn.durability>worn.maxDurability)) then
            return "unknown","displaced_item_durability_unknown"
        end
    end
    local result=gear.appraise({candidate=hydrated[key],candidateFacts=instance,placements=placements,
        templates=hydrated,view=view,context=context,options={futureLevel=future},legacy=legacy})
    local classification=result.upgrade and "useful" or result.unknown and "unknown" or "not_useful"
    return classification,result.reason,result.comparison,result.slot
end
local function offer_valid(o,visit)
    return type(o)=="table" and decimal(o.rollGuid) and decimal(o.revision) and o.visitId==visit and
        uint(o.mapId or 0,UINT32) and uint(o.lootSlot or 0,UINT32) and uint(o.itemEntry,UINT32) and o.itemEntry>0 and
        uint(o.randomSuffix or 0,UINT32) and uint(o.randomProperty or 0,UINT32) and uint(o.itemCount,UINT32) and o.itemCount>0 and
        uint(o.offeredMask,15) and millis(o.remainingMs)~=nil
end
local function key(o) return o.visitId..":"..o.rollGuid..":"..o.revision end
local function earlier(a,b)
    local am,bm=millis(a.remainingMs),millis(b.remainingMs)
    if am~=bm then return am<bm end
    if #a.rollGuid~=#b.rollGuid then return #a.rollGuid<#b.rollGuid end
    return a.rollGuid<b.rollGuid
end
function M.on_event(event)
    if event.kind=="loot_roll_observation" then
        observation,sequence=nil,nil
        if decimal(event.sequence) then observation,sequence=event.value,event.sequence end
    end
    return true
end
function M.decide(frame,gear)
    proposed=nil
    local input=frame.input or {}
    if input.kind~="loot_roll" or observation==nil or input.observationSequence~=sequence then return {} end
    local view=observation
    observation,sequence=nil,nil
    if type(view)~="table" or type(view.sessionId)~="string" or #view.sessionId<1 or #view.sessionId>128 or
        frame.session_id~=view.sessionId or not decimal(view.selfGuid) or not decimal(view.visitId) or
        not list(view.offers,16) or not list(view.metadata or {},199) then return {} end
    if state.sessionId and (state.sessionId~=view.sessionId or state.selfGuid~=view.selfGuid) then return {} end
    if view.reason=="gear_placement_observation_changed" then return {assessment={classification="unknown",reason=view.reason}} end
    local templates,seen={},{}
    for _,item in ipairs(view.metadata or {}) do
        if type(item)~="table" or not uint(item.itemId,UINT32) or item.itemId==0 or templates[tostring(item.itemId)] then return {} end
        templates[tostring(item.itemId)]=item
    end
    local hydrated=templates
    if view.gearTemplates~=nil then
        if type(view.gearTemplates)~="table" then return {} end
        hydrated={}
        local required={}
        for _,row in ipairs(view.offers) do if type(row)=="table" then required[tostring(row.itemEntry)]=true end end
        for _,row in ipairs(view.equipment or {}) do if type(row)=="table" then required[tostring(row.entry)]=true end end
        for _,bag in ipairs(view.inventoryBags or {}) do if type(bag)=="table" then required[tostring(bag.entry)]=true end end
        for entry in pairs(required) do
            if templates[entry] then hydrated[entry]=joined_gear_template(view,templates[entry]) end
        end
    end
    local wearer=view.player or {}
    local context={classId=wearer.classId,levelKnown=wearer.levelKnown,level=wearer.level,
        skillsKnown=view.skillsKnown,skillsComplete=view.skillsComplete,skillsRevision=view.skillsRevision,
        skills=view.skills,references=view.references}
    local ordered={}
    for _,o in ipairs(view.offers) do
        if not offer_valid(o,view.visitId) or seen[o.rollGuid] then return {} end
        seen[o.rollGuid]=true
        if o.available==true and o.phase=="pending" then
            local at=#ordered+1
            while at>1 and earlier(o,ordered[at-1]) do ordered[at]=ordered[at-1];at=at-1 end
            ordered[at]=o
        end
    end
    local count=0
    for _ in pairs(state.reservations) do count=count+1 end
    if count>=256 then return {} end
    local firstAssessment
    for _,o in ipairs(ordered) do
        if millis(o.remainingMs)>0 and not state.reservations[key(o)] then
            local result,reason,comparison,slot=classification(view,o,templates,hydrated,gear,context)
            local assessment={itemEntry=o.itemEntry,classification=result,reason=reason,comparison=comparison,equipmentSlot=slot}
            firstAssessment=firstAssessment or assessment
            local choice
            if result=="useful" and bit(o.offeredMask,1) then choice="need"
            elseif result~="unknown" or millis(o.remainingMs)<=M.tuning.pass_below_ms then
                if view.selfGuid==M.tuning.disenchanter_guid and bit(o.offeredMask,3) and result=="not_useful" then choice="disenchant"
                elseif bit(o.offeredMask,0) then choice="pass" end
            end
            if choice then
                local action={capability="loot_roll",sessionId=view.sessionId,selfGuid=view.selfGuid,visitId=view.visitId,
                    rollGuid=o.rollGuid,offerRevision=o.revision,choice=choice,lootSlot=o.lootSlot or 0,
                    mapId=o.mapId or 0,itemEntry=o.itemEntry,randomSuffix=o.randomSuffix or 0,
                    randomProperty=o.randomProperty or 0,count=o.itemCount,offeredMask=o.offeredMask}
                proposed={action=action,key=key(o),choice=choice,sessionId=view.sessionId,selfGuid=view.selfGuid}
                return {action=action,assessment=assessment}
            end
        end
    end
    return {assessment=firstAssessment}
end
-- Only the final scheduler winner reserves a vote. A cancellation, loot
-- close or interaction release can replace this proposal before transport.
function M.commit(action)
    if proposed and action==proposed.action then
        state.sessionId,state.selfGuid=proposed.sessionId,proposed.selfGuid
        state.reservations[proposed.key]=proposed.choice
    end
    proposed=nil
end
function M.export_state() return {version=1,data=state} end
function M.import_state(checkpoint)
    proposed=nil
    if type(checkpoint)~="table" or checkpoint.version~=1 or type(checkpoint.data)~="table" or
        type(checkpoint.data.reservations)~="table" then return false end
    local saved=checkpoint.data
    if saved.sessionId~=nil and (type(saved.sessionId)~="string" or #saved.sessionId<1 or #saved.sessionId>128 or not decimal(saved.selfGuid)) then return false end
    local count=0
    for k,v in pairs(saved.reservations) do
        if type(k)~="string" or #k<5 or #k>62 or (v~="need" and v~="greed" and v~="pass" and v~="disenchant") then return false end
        count=count+1
    end
    if count>256 or count>0 and not saved.sessionId then return false end
    state=saved;observation,sequence=nil,nil
    return true
end
return M
