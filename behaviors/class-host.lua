-- Host adapter only. Class identities and default policies live in the registry.
local M={}
function M.decide(input)
    local self=type(input)=="table" and input.self
    local class=self and encounter_classes.for_player(self)
    if not class or input.selection~="practice_profile" then return {available=false} end
    local profile=class.practice
    if type(profile)~="table" then return {available=false} end
    if type(profile.required_families)~="table" or type(input.knownFamilies)~="table" then return {available=false} end
    for _,family in ipairs(profile.required_families) do
        local known=false
        for _,observed in ipairs(input.knownFamilies) do if observed==family then known=true;break end end
        if not known then return {available=false} end
    end
    local scenario=input.acceptedScenario or profile.scenario
    if (scenario~="northshire" and scenario~="coldridge") or
       (profile.combat~="melee" and profile.combat~="caster") or type(profile.power_type)~="number" or
       profile.power_type<0 or profile.power_type>6 or profile.power_type%1~=0 then return {available=false} end
    return {available=true,scenario=scenario,combat=profile.combat,powerType=profile.power_type}
end
return M
