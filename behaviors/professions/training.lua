-- First-rank trainer choices shared by all profession modules. Offers and
-- purchases still go through the existing native trainer capability.
local profession_trainers={search_yards=120,anchor_yards=160,max_candidates=32,prefer_nearest=true}
local profession_training={purchase_cap_copper=10000,reserve_copper=0,prefer_cheapest=true,primary_first=true}

local function number(value)
    return type(value)=="number" and value==value and value-value==0
end

local function uint(value)
    return number(value) and value>=0 and value<=4294967295 and value%1==0
end

local function guid(value)
    if type(value)~="string" or #value<1 or #value>20 or byte_at(value,1)==48
        or (#value==20 and value>"18446744073709551615") then return false end
    for i=1,#value do
        local digit=byte_at(value,i)
        if digit<48 or digit>57 then return false end
    end
    return true
end

local function zeros(rows,max)
    if type(rows)~="table" or #rows>max then return false end
    for _,value in ipairs(rows) do if value~=0 then return false end end
    return true
end

local function trainers(input)
    local tuning=profession_trainers
    if input.scope~="nearby" or type(input.candidates)~="table" or #input.candidates>97
        or not number(tuning.search_yards) or tuning.search_yards<=0
        or not number(tuning.anchor_yards) or tuning.anchor_yards<0
        or not uint(tuning.max_candidates) or tuning.max_candidates<1 or tuning.max_candidates>97
        or type(tuning.prefer_nearest)~="boolean" then return {} end
    local ranked,seen={},{}
    for _,candidate in ipairs(input.candidates) do
        if type(candidate)~="table" or not guid(candidate.guid) or seen[candidate.guid]
            or not number(candidate.distance) or candidate.distance<0
            or not number(candidate.anchorDistance) or candidate.anchorDistance<0
            or type(candidate.interactable)~="boolean" or type(candidate.blockedReason)~="string" then return {} end
        seen[candidate.guid]=true
        -- List acquires its own stop lease and revalidates interactability.
        if candidate.distance<=tuning.search_yards and candidate.anchorDistance<=tuning.anchor_yards then
            local index=#ranked+1
            for i,other in ipairs(ranked) do
                local before
                if candidate.distance==other.distance then
                    before=#candidate.guid<#other.guid or (#candidate.guid==#other.guid and candidate.guid<other.guid)
                else
                    before=tuning.prefer_nearest and candidate.distance<other.distance
                        or not tuning.prefer_nearest and candidate.distance>other.distance
                end
                if before then index=i;break end
            end
            for i=#ranked,index,-1 do ranked[i+1]=ranked[i] end
            ranked[index]=candidate
        end
    end
    local selected={}
    for i=1,math.min(#ranked,tuning.max_candidates) do selected[i]=ranked[i].guid end
    return {trainers=selected,purpose="profession"}
end

return function(registry)
    local function purchase(input)
        local tuning=profession_training
        local state=input.professions
        if input.copperKnown~=true or not uint(input.copper) or not uint(input.nativePurchaseCap)
            or not uint(tuning.purchase_cap_copper) or not uint(tuning.reserve_copper)
            or type(tuning.prefer_cheapest)~="boolean" or type(tuning.primary_first)~="boolean"
            or type(input.spells)~="table" or #input.spells>256 or type(input.attempted)~="table"
            or type(state)~="table" or state.known~=true or input.levelKnown~=true or not uint(input.level)
            or not uint(input.goalBudgetCopper) or not uint(input.reservedCopper) or input.reservedCopper>input.goalBudgetCopper
            or type(input.primaryGoals)~="table" or #input.primaryGoals>2
            or type(input.secondaryGoals)~="table" or #input.secondaryGoals>3
            or type(state.primary)~="table" or #state.primary>11
            or type(state.secondary)~="table" or #state.secondary>3 then return {} end
        local reserve=input.reserveCopper
        if reserve==nil then reserve=tuning.reserve_copper end
        if not uint(reserve) then return {} end
        local cap=math.min(tuning.purchase_cap_copper,input.nativePurchaseCap,input.goalBudgetCopper-input.reservedCopper)
        local budget=math.min(cap,math.max(0,input.copper-reserve))
        local goals,observed={},{}
        for _,group in ipairs({{ids=input.primaryGoals,tier="primary"},{ids=input.secondaryGoals,tier="secondary"}}) do
            for _,skill in ipairs(group.ids) do
                local definition=uint(skill) and registry.bySkill[skill]
                if not definition or definition.tier~=group.tier or goals[skill] then return {} end
                goals[skill]=definition
            end
        end
        local primary_conflict=false
        for _,rows in ipairs({state.primary,state.secondary}) do
            for _,row in ipairs(rows) do
                if type(row)~="table" or not uint(row.skillId) or row.skillId==0 or observed[row.skillId] then return {} end
                observed[row.skillId]=true
                if rows==state.primary and (not goals[row.skillId] or goals[row.skillId].tier~="primary") then
                    primary_conflict=true
                end
            end
        end
        local can_add_primary=not primary_conflict and #state.primary<2 and state.freePrimarySlotsKnown==true
            and uint(state.freePrimarySlots) and state.freePrimarySlots>=1 and state.freePrimarySlots<=2 and input.level>=5
        local out={consumer="profession_training",budgetCopper=budget,reserveCopper=reserve,purchaseCapCopper=cap}
        local best,seen=nil,{}
        for _,spell in ipairs(input.spells) do
            if type(spell)~="table" then return {} end
            local id,cost,level=spell.spellId,spell.costCopper or 0,spell.requiredLevel or 0
            local usable,points=spell.usable or 0,spell.pointCost or {}
            if not uint(id) or id==0 or seen[id] or not uint(cost) or not uint(level)
                or not uint(usable) or usable>2 or type(points)~="table" or #points>2 then return {} end
            for _,value in ipairs(points) do if not uint(value) then return {} end end
            seen[id]=true
            local skill,learned=spell.professionSkillId,spell.learnedSpellId
            local goal=uint(skill) and goals[skill]
            local primary=goal and goal.tier=="primary"
            local eligible=goal and not observed[skill] and input.attempted[tostring(skill)]~=true
                and uint(learned) and learned>0 and id<2147483648 and learned<2147483648
                and usable==0 and (spell.primaryProfession==true)==primary and (not primary or can_add_primary)
                and #points==2 and points[1]==0 and points[2]==(primary and 1 or 0) and level<=input.level
                and (spell.requiredSkill or 0)==0 and (spell.requiredSkillRank or 0)==0
                and zeros(spell.requiredAbilities or {},3)
            if eligible then
                if cost>budget and cost<=cap and (not out.nextCost or cost<out.nextCost) then out.nextCost=cost end
                local priority=tuning.primary_first and not primary and 1 or 0
                if cost<=budget and (not best or priority<best.priority or (priority==best.priority
                    and (cost==best.costCopper and skill<best.skillId
                    or cost~=best.costCopper and (tuning.prefer_cheapest and cost<best.costCopper
                    or not tuning.prefer_cheapest and cost>best.costCopper)))) then
                    best={spellId=id,costCopper=cost,priority=priority,skillId=skill,learnedSpellId=learned}
                end
            end
        end
        if best then
            out.spellId=best.spellId
            out.costCopper=best.costCopper
            out.skillId=best.skillId
            out.learnedSpellId=best.learnedSpellId
        end
        return out
    end
    return {purchase=purchase,trainers=trainers}
end
