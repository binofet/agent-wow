-- Which consumables a GM hands a player with `gm-task add_consumables`.
-- Editable policy: tiers are {requiredLevel, itemId, name}; the best tier the
-- player's level allows is chosen for each line of the class's kit. The host
-- only reads the target's class and level and sends one .additem per row.
local M = {}

M.counts = {healing_potion=10, mana_potion=10, flask=2, battle_elixir=5, guardian_elixir=5,
            food=10, weapon=5, poison=10, protection=5}

M.tiers = {
  healing_potion = {{1,118,"Minor Healing Potion"},{3,858,"Lesser Healing Potion"},{12,929,"Healing Potion"},
                    {21,1710,"Greater Healing Potion"},{35,3928,"Superior Healing Potion"},{45,13446,"Major Healing Potion"}},
  mana_potion    = {{5,2455,"Minor Mana Potion"},{14,3385,"Lesser Mana Potion"},{22,3827,"Mana Potion"},
                    {31,6149,"Greater Mana Potion"},{41,13443,"Superior Mana Potion"},{49,13444,"Major Mana Potion"}},
  flask_tank     = {{50,13510,"Flask of the Titans"}},
  flask_caster   = {{50,13512,"Flask of Supreme Power"}},
  flask_healer   = {{50,13511,"Flask of Distilled Wisdom"}},
  -- Battle elixirs.
  strength       = {{1,2454,"Elixir of Lion's Strength"},{20,3391,"Elixir of Ogre's Strength"},{38,9206,"Elixir of Giants"}},
  agility        = {{27,8949,"Elixir of Agility"},{38,9187,"Elixir of Greater Agility"},{46,13452,"Elixir of the Mongoose"}},
  spell_power    = {{37,9155,"Arcane Elixir"},{47,13454,"Greater Arcane Elixir"}},
  shadow_power   = {{40,9264,"Elixir of Shadow Power"}},
  fire_power     = {{18,6373,"Elixir of Firepower"},{40,21546,"Elixir of Greater Firepower"}},
  -- Guardian elixirs.
  defense        = {{16,3389,"Elixir of Defense"},{29,8951,"Elixir of Greater Defense"},{43,13445,"Elixir of Superior Defense"}},
  fortitude      = {{25,3825,"Elixir of Fortitude"}},
  intellect      = {{20,3383,"Elixir of Wisdom"},{37,9179,"Elixir of Greater Intellect"},{44,13447,"Elixir of the Sages"}},
  mana_regen     = {{40,20007,"Mageblood Potion"}},
  -- Well Fed food.
  food_stamina   = {{5,2680,"Spiced Wolf Meat"},{15,3663,"Murloc Fin Soup"},{25,3728,"Tasty Lion Steak"},
                    {35,12216,"Spiced Chili Crab"},{45,13934,"Mightfish Steak"}},
  food_strength  = {{45,20452,"Smoked Desert Dumplings"}},
  food_agility   = {{35,13928,"Grilled Squid"}},
  food_intellect = {{45,18254,"Runn Tum Tuber Surprise"}},
  food_mana      = {{35,13931,"Nightfin Soup"}},
  -- Temporary weapon enhancements.
  sharpening     = {{1,2862,"Rough Sharpening Stone"},{5,2863,"Coarse Sharpening Stone"},{15,2871,"Heavy Sharpening Stone"},
                    {25,7964,"Solid Sharpening Stone"},{35,12404,"Dense Sharpening Stone"},{50,18262,"Elemental Sharpening Stone"}},
  wizard_oil     = {{5,20744,"Minor Wizard Oil"},{30,20746,"Lesser Wizard Oil"},{40,20750,"Wizard Oil"},{45,20749,"Brilliant Wizard Oil"}},
  mana_oil       = {{20,20745,"Minor Mana Oil"},{40,20747,"Lesser Mana Oil"},{45,20748,"Brilliant Mana Oil"}},
  instant_poison = {{20,6947,"Instant Poison"},{28,6949,"Instant Poison II"},{36,6950,"Instant Poison III"},
                    {44,8926,"Instant Poison IV"},{52,8927,"Instant Poison V"},{60,8928,"Instant Poison VI"}},
  deadly_poison  = {{30,2892,"Deadly Poison"},{38,2893,"Deadly Poison II"},{46,8984,"Deadly Poison III"},
                    {54,8985,"Deadly Poison IV"},{60,20844,"Deadly Poison V"}},
  stoneshield    = {{33,4623,"Lesser Stoneshield Potion"},{46,13455,"Greater Stoneshield Potion"}},
}

-- One row per line of the kit: {tier list, count key}. A flask and the two
-- elixirs are both handed out; the player's own policy chooses which to drink.
local melee_tank = {{"healing_potion","healing_potion"},{"flask_tank","flask"},{"strength","battle_elixir"},
  {"defense","guardian_elixir"},{"fortitude","guardian_elixir"},{"food_stamina","food"},{"food_strength","food"},
  {"sharpening","weapon"},{"stoneshield","protection"}}
local melee_agile = {{"healing_potion","healing_potion"},{"flask_tank","flask"},{"agility","battle_elixir"},
  {"fortitude","guardian_elixir"},{"defense","guardian_elixir"},{"food_agility","food"},{"food_stamina","food"}}
local caster = {{"healing_potion","healing_potion"},{"mana_potion","mana_potion"},{"flask_caster","flask"},
  {"spell_power","battle_elixir"},{"intellect","guardian_elixir"},{"food_intellect","food"},{"food_stamina","food"},
  {"wizard_oil","weapon"}}
local healer = {{"healing_potion","healing_potion"},{"mana_potion","mana_potion"},{"flask_healer","flask"},
  {"spell_power","battle_elixir"},{"mana_regen","guardian_elixir"},{"intellect","guardian_elixir"},
  {"food_mana","food"},{"food_intellect","food"},{"mana_oil","weapon"}}
local function with(base, extra)
  local out = {}
  for _, row in ipairs(base) do out[#out+1] = row end
  for _, row in ipairs(extra) do out[#out+1] = row end
  return out
end

-- Native class ids. A class that can fill two roles gets the union once.
M.kits = {
  [1]  = melee_tank,                                                             -- warrior
  [2]  = with(melee_tank, {{"mana_potion","mana_potion"},{"intellect","guardian_elixir"}}), -- paladin
  [3]  = with(melee_agile, {{"mana_potion","mana_potion"}}),                     -- hunter
  [4]  = with(melee_agile, {{"instant_poison","poison"},{"deadly_poison","poison"}}), -- rogue
  [5]  = healer,                                                                 -- priest
  [6]  = melee_tank,                                                             -- death knight
  [7]  = with(healer, {{"wizard_oil","weapon"}}),                                -- shaman
  [8]  = with(caster, {{"fire_power","battle_elixir"}}),                         -- mage
  [9]  = with(caster, {{"shadow_power","battle_elixir"}}),                       -- warlock
  [11] = with(healer, {{"agility","battle_elixir"},{"food_stamina","food"}}),    -- druid
}

local function best(tiers, level)
  local chosen
  for _, tier in ipairs(tiers) do
    if tier[1] <= level and (not chosen or tier[1] > chosen[1]) then chosen = tier end
  end
  return chosen
end

-- input: {classId, level}. Returns {available, items={{itemId,count,kind,line,name,requiredLevel}}, reason}.
function M.select(input)
  local class, level = tonumber(input and input.classId), tonumber(input and input.level)
  if not class or not level or level < 1 or level > 80 or level % 1 ~= 0 then
    return {available=false, reason="class_and_level_required"}
  end
  local kit = M.kits[class]
  if not kit then return {available=false, reason="no_consumable_kit_for_class"} end
  local items, seen = {}, {}
  for _, row in ipairs(kit) do
    local tier = best(M.tiers[row[1]], level)
    if tier and not seen[tier[2]] then
      seen[tier[2]] = true
      items[#items+1] = {itemId=tier[2], count=M.counts[row[2]], kind=row[2], line=row[1],
                         name=tier[3], requiredLevel=tier[1]}
    end
  end
  if #items == 0 then return {available=false, reason="no_consumable_for_level"} end
  return {available=true, items=items}
end

return M
