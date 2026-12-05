return function(definitions)
    local bySkill, byKey, bySpell = {}, {}, {}
    for _, definition in ipairs(definitions) do
        local id, key = definition.skillId, definition.key
        assert(type(id) == "number" and id > 0 and id <= 65535 and id % 1 == 0 and not bySkill[id],
            "unique positive profession skill required")
        assert(type(key) == "string" and key ~= "" and not byKey[key] and type(definition.name) == "string",
            "unique named profession required")
        assert(definition.tier == "primary" or definition.tier == "secondary", "known profession tier required")
        bySkill[id], byKey[key] = definition, definition
        for spell, recipe in pairs(definition.recipes or {}) do
            local number = tonumber(spell)
            assert(type(spell) == "string" and number and number > 0 and number <= 2147483647 and
                number % 1 == 0 and tostring(number) == spell and not bySpell[spell], "unique profession spell required")
            assert(type(recipe.mode) == "string" and type(recipe.practice) == "boolean", "typed profession recipe required")
            bySpell[spell] = {skillId = id, recipe = recipe}
        end
    end

    local function recipe(skillId, spellId)
        local row = bySpell[tostring(spellId)]
        if row and row.skillId == skillId then return row.recipe end
    end

    return {bySkill = bySkill, byKey = byKey, recipe = recipe}
end
