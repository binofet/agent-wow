-- Pure named-mission adapter. Shared spell and healing modules own every
-- rank, damage and resource comparison; native admission owns the exact cast.
local spells = assert(encounter_spells)
local healing = assert(encounter_healing)
local starter_movement = encounter_movement
local starter_objectives = encounter_starter_objectives
local encounter_button_policy = encounter_buttons
local M = {}
local classes=assert(encounter_classes,"class policy closure required")
M.starter_combat = {max_level_above_self=3}

local function decimal(value)
    if type(value) ~= "string" or #value == 0 or #value > 20 or #value>1 and byte_at(value, 1) == 48 or
       #value == 20 and value > "18446744073709551615" then return false end
    for i=1,#value do local digit=byte_at(value,i); if digit<48 or digit>57 then return false end end
    return true
end

local function guid(value) return decimal(value) and value~="0" end

local function uint(value)
    return type(value)=="number" and value>=0 and value<=4294967295 and value%1==0
end


local function scalar(value, integral)
    return value==nil or type(value)=="number" and value>=0 and value<=
        (integral and 4294967295 or 9007199254740991) and (not integral or value%1==0)
end

local function cost(value)
    return decimal(value) or type(value)=="number" and value>=0 and
        value<=9007199254740991 and value%1==0
end

local function offense_mechanics(obs, expected_power)
    expected_power=expected_power or 0
    for key,row in pairs(obs.spells) do
        if type(row)=="table" and row.known==true and row.capability=="offense" then
            local power=row.powerType
            if type(power)~="number" or power<-2147483648 or power>2147483647 or power%1~=0 then return false end
            if power==expected_power then
                if not guid(key) or #key>10 or tonumber(key)>4294967295 or row.metadataKnown~=true or
                   not cost(row.cost) or not scalar(row.minRange,false) or row.maxRange==nil or
                   not scalar(row.maxRange,false) or (row.minRange or 0)>row.maxRange or
                   not scalar(row.directDamage,false) then return false end
                for _,field in ipairs({"familyId","rank","level","castTimeMs","globalCooldownMs","cooldownMs","categoryCooldownMs"}) do
                    if not scalar(row[field],true) then return false end
                end
                local ticks=row.periodicDamage
                if ticks~=nil then
                    if type(ticks)~="table" or #ticks>32 then return false end
                    local count=0
                    for index in pairs(ticks) do
                        if not uint(index) or index<1 or index>32 then return false end
                        count=count+1
                    end
                    if count~=#ticks then return false end
                    for _,tick in ipairs(ticks) do
                        if type(tick)~="table" or not scalar(tick.damagePerTick,false) or
                           not scalar(tick.periodMs,true) then return false end
                    end
                end
            end
        end
    end
    return true
end

local function pose(unit)
    if type(unit)~="table" or unit.positionKnown~=true then return false end
    for _,key in ipairs({"x","y","z"}) do
        local value=unit[key]
        -- Known protobuf poses omit zero coordinates in ordinary JSON.
        if value~=nil and (type(value)~="number" or value-value~=0) then return false end
    end
    return true
end

local function boolean(value) return value==nil or type(value)=="boolean" end

local function orientation(unit)
    local value=unit.orientation
    return value==nil or type(value)=="number" and value-value==0
end


function M.decide(input, override, movement, objectives)
    if type(input)=="table" and input.selection=="practice_profile" then
        return encounter_class_host and encounter_class_host.decide(input) or {available=false}
    end
    if type(input)=="table" and input.selection=="cave_cohort" then
        objectives=objectives or starter_objectives
        return type(objectives)=="table" and type(objectives.cave_cohort)=="function" and objectives.cave_cohort(input) or {status="invalid"}
    end
    if type(input)=="table" and (input.selection=="practice_lifecycle" or input.selection=="coldridge_lifecycle") then
        objectives=objectives or starter_objectives
        if type(objectives)~="table" or type(objectives[input.selection])~="function" then return {kind="wait"} end
        return objectives[input.selection](input)
    end
    if type(input)=="table" and input.selection=="thermaplugg_buttons" then
        if type(encounter_button_policy)~="table" or type(encounter_button_policy.decide)~="function" then return {kind="wait"} end
        return encounter_button_policy.decide(input)
    end
    if type(input)=="table" and input.selection=="fargodeep_pull_readiness" then
        objectives=objectives or starter_objectives
        if type(objectives)~="table" or type(objectives.decide)~="function" then
            return {kind="wait",spellId=0,selection="fargodeep_pull_readiness",standYards=0}
        end
        return objectives.decide(input)
    end
    local wait=type(input)=="table" and input.selection=="practice_approach" and
        {kind="wait",standYards=0} or {kind="wait",spellId=0}
    if type(input)~="table" or type(input.sessionId)~="string" or #input.sessionId==0 or
       not guid(input.selfGuid) or type(input.autoAttackKnown)~="boolean" then return wait end
    local obs,target=input.observation,input.target
    if type(obs)~="table" or obs.sessionId~=input.sessionId or obs.selfGuid~=input.selfGuid or
       type(obs.players)~="table" then return wait end
    local self=obs.players[input.selfGuid]
    if input.selection=="practice_approach" then
        movement=movement or starter_movement
        if type(self)~="table" or self.guid~=input.selfGuid or type(target)~="table" or not guid(target.guid) or
           type(movement)~="table" or type(movement.practice_approach)~="function" then
            return {kind="wait",standYards=0}
        end
        return movement.practice_approach(input)
    end
    if type(self)~="table" or self.guid~=input.selfGuid or self.classKnown~=true or
       not uint(self.classId) or self.classId==0 or self.powerKnown~=true or
       not uint(self.power) or not uint(self.powerType) then return wait end
    local class=classes.for_player(self)
    local function pull_ready() return class and class.pull_ready and class.pull_ready(self,{uint=uint}) or wait end
    if input.selection=="coldridge_pull_readiness" then return pull_ready() end
    if type(obs.spells)~="table" or type(target)~="table" or not guid(target.guid) or
       not pose(self) or not pose(target) then return wait end
    if input.selection==nil then
        local tuning=M.starter_combat
        if type(tuning)~="table" or not uint(tuning.max_level_above_self) then return wait end
        if self.levelKnown==true and target.levelKnown==true and
           (not uint(self.level) or not uint(target.level) or target.level>self.level+tuning.max_level_above_self) then return wait end
    end
    if input.selection~=nil then
        if input.selection=="weapon_strike" then
            return class and class.weapon_choice and class.weapon_choice(obs,target,self,override,{spells=spells,offense_mechanics=offense_mechanics,orientation=orientation,boolean=boolean,uint=uint,decimal=decimal,guid=guid,scalar=scalar}) or wait
        end
        if input.selection~="coldridge_cast" or not (class and class.pull_ready) or type(input.pullRequired)~="boolean" then return wait end
        if input.pullRequired and pull_ready().kind~="ready" then return {kind="pull_wait",spellId=0} end
    end
    local reserve=healing.resource_reserve(obs)
    if reserve==nil or not offense_mechanics(obs) then return wait end
    if class and class.practice and class.practice.combat=="melee" then return {kind="melee",spellId=0} end
    local options={}
    for key,value in pairs(spells.starter_options) do options[key]=value end
    options.mana_reserve=reserve
    options.max_cost=math.max(0,self.power-reserve)
    local selected
    if self.powerType==0 and reserve<=self.power then selected=spells.damage_spell(obs,target,override,options) end
    if selected then return {kind="cast",spellId=selected} end
    if input.autoAttackKnown then return {kind="melee",spellId=0} end
    return wait
end

return M
