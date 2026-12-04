local PICK_LOCK = 1804
local TRY_AGAIN = 132
local MAX_ATTEMPTS = 3

local function finite(value)
    return type(value) == "number" and value == value and math.abs(value) < math.huge
end

local function default_zero(value)
    if value == nil then return 0 end
    return value
end

local function position(entity, map, known)
    if type(entity) ~= "table" or known ~= true or entity.mapKnown ~= true or default_zero(entity.mapId) ~= map then
        return nil
    end
    -- Protobuf JSON omits the zero components of a known position.
    local x, y, z = default_zero(entity.x), default_zero(entity.y), default_zero(entity.z)
    if finite(x) and finite(y) and finite(z) then return {x, y, z} end
end

local function observed_position(entity, map)
    if type(entity) == "table" and entity.present == true then
        return position(entity, map, entity.positionKnown)
    end
end

local function distance_squared(a, b)
    local x, y, z = a[1] - b[1], a[2] - b[2], a[3] - b[3]
    return x*x + y*y + z*z
end

local function nearest_chest(objects, map, reference, origin)
    local best
    for _, object in ipairs(objects) do
        local point = observed_position(object, map)
        if point and object.exactGameObject == true and object.catalogType == 3
            and finite(object.lockpickingRequired) and object.lockpickingRequired >= 0
            and object.typeKnown == true and object.gameObjectType == 3
            and object.flagsKnown == true and object.flags == 2
            and object.stateKnown == true and object.state == 1 then
            local target, owner_distance, self_distance = object.guid,
                distance_squared(reference, point), distance_squared(origin, point)
            -- Decimal GUID strings retain exact precision in Lua.
            if not best or owner_distance < best.ownerDistance
                or owner_distance == best.ownerDistance and (self_distance < best.selfDistance
                    or self_distance == best.selfDistance and (#target < #best.guid
                        or #target == #best.guid and target < best.guid)) then
                best = {guid = target, ownerDistance = owner_distance, selfDistance = self_distance}
            end
        end
    end
    return best
end

local function select_chest(input)
    local range
    for _, spell in ipairs(input.spells) do
        if spell.spellId == PICK_LOCK and finite(spell.rangeYards) and spell.rangeYards > 0 then
            range = spell.rangeYards
            break
        end
    end
    if not range then return {status = "spell_unknown"} end

    local own, pose = input.self, input.pose
    if own.mapKnown ~= true then return {status = "position_unknown"} end
    local map = default_zero(own.mapId)
    if not finite(map) or map < 0 or map % 1 ~= 0 then return {status = "position_unknown"} end
    -- The action projection can be newer than the world snapshot's own pose.
    local origin = position(pose, map, pose.known) or observed_position(own, map)
    if not origin then return {status = "position_unknown"} end
    local reference = input.owner.guid == input.ownerGuid and observed_position(input.owner, map) or origin
    local chest = nearest_chest(input.objects, map, reference, origin)
    if not chest then return {status = "chest_unknown"} end
    -- Choose by owner distance first. Never substitute another chest for a
    -- selected chest that is beyond our actual learned spell range.
    if chest.selfDistance > range * range then return {status = "out_of_range", rangeYards = range} end
    return {status = "selected", targetGuid = chest.guid}
end

local function choose(input)
    if input.phase == "select" then return select_chest(input) end
    if input.phase == "retry" and input.failureCode == TRY_AGAIN then
        return {status = input.attempts < MAX_ATTEMPTS and "retry" or "exhausted"}
    end
    return {status = "rejected"}
end

return {choose = choose}
