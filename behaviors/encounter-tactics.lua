local classes=assert(encounter_classes,"class policy closure required")
-- Shared, transport-free encounter decisions. A chat or autonomous leader
-- supplies the same structured plan. The executor owns all game API writes.
local icon = {star=1,circle=2,diamond=3,triangle=4,moon=5,square=6,x=7,skull=8}
local function guid(v)
    -- Creature GUIDs can exceed Lua's signed integer range. Keep their exact
    -- decimal representation so adjacent GUIDs remain distinct table keys.
    if type(v) ~= "string" or #v == 0 or #v > 20 or byte_at(v, 1) == 48 then return end
    for i=1,#v do
        local digit = byte_at(v, i)
        if digit < 48 or digit > 57 then return end
    end
    if #v < 20 or v <= "18446744073709551615" then return v end
end
-- Keep only the current field's validated identifier strings. The same keys
-- are used for classification and queueing. Unit state always comes from
-- the supplied observation, including when an identifier reappears.
local previous_ids={}
local function target_ids(targets)
    local current={}
    for key in pairs(targets or {}) do
        current[key]=previous_ids[key] or guid(key)
    end
    previous_ids=current
    return current
end
local function wait(phase, bindings, defeated, protected)
    return {phase=phase, bindings=bindings or {}, defeated=defeated or {}, protected=protected or {}}
end
local function alive(npc)
    return npc and npc.present and npc.aliveKnown and npc.alive
end
local function dead(npc)
    return npc and npc.present and npc.aliveKnown and not npc.alive
end

local function finite_number(value)
    return type(value) == "number" and value - value == 0
end

local function positive_number(value)
    return finite_number(value) and value > 0
end

local function target_guid_before(a, b)
    return #a < #b or #a == #b and a < b
end

-- The policy sandbox has no table.sort. Keep tied rows in their original
-- order and avoid shifting the entire queue for each visible creature.
local function stable_sort(rows,before)
    local n,width=#rows,1
    if n<2 then return rows end
    local nextRows={}
    while width<n do
        for first=1,n,2*width do
            local split,limit=math.min(first+width,n+1),math.min(first+2*width,n+1)
            local left,right=first,split
            for out=first,limit-1 do
                if right<limit and (left==split or before(rows[right],rows[left])) then
                    nextRows[out]=rows[right];right=right+1
                else nextRows[out]=rows[left];left=left+1 end
            end
        end
        local previous=rows
        rows=nextRows
        nextRows=previous
        width=width*2
    end
    return rows
end

-- Emergency overrides use observed health/cast facts, never invented DPS or
-- kill time. These thresholds are Lua tuning and may be changed while live.
local queue_tuning = {finish_health_fraction=0.20, finish_seconds=2,
                      high_threat_ratio=1.5, healing_cast_window_ms=3000}

-- The queue covers potential pulls as well as current enemies. Focus is only
-- a recommendation for a target the harness already observed in the fight.
local function combat_queue(input)
    local rows, candidates = {}, {}
    local tuning = {}
    for key, value in pairs(queue_tuning) do tuning[key] = value end
    for key, value in pairs(input.tuning or {}) do
        if tuning[key] ~= nil and finite_number(value) and value >= 0 and
           (key ~= "finish_health_fraction" or value <= 1) then tuning[key] = value end
    end
    local measured_rate, measured_count = 0, 0
    local ids=target_ids(input.targets)
    for key, npc in pairs(input.targets or {}) do
        local target = ids[key]
        -- A creature whose observed faction is not hostile to us (e.g. the
        -- neutral Shen'dralar Wisps, faction 1354) is never chosen on its own:
        -- it enters the queue once it is fighting the party or an owner/leader
        -- explicitly asked for it, including a leader objective naming its
        -- entry. No level/entry/faction-number filtering.
        if target and type(npc) == "table" and alive(npc) and npc.attackable == true and
           (npc.engaged == true or npc.pullRequested == true or npc.objectiveAuthorized == true or
            npc.factionTemplateHostileToSelf ~= false) then
            local seconds = npc.killSeconds
            if not positive_number(seconds) and positive_number(npc.health) then
                -- With no party damage estimate, compare the remaining work in HP.
                seconds = positive_number(input.partyDPS) and npc.health / input.partyDPS or npc.health
            end
            if positive_number(seconds) then
                local rate = npc.incomingDPS
                if not finite_number(rate) or rate < 0 then
                    rate = nil
                elseif rate > 0 then
                    measured_rate, measured_count = measured_rate + rate, measured_count + 1
                end
                local row = {targetGuid=target, seconds=seconds, rate=rate, npc=npc,
                             engaged=npc.engaged == true, pullRequested=npc.pullRequested == true, protected=npc.protected == true}
                rows[#rows+1], candidates[target] = row, row
            end
        end
    end
    local typical = measured_count > 0 and measured_rate / measured_count or 1
    local aggregate = 0
    for _, row in ipairs(rows) do
        row.rate = row.rate or typical
        row.score = row.rate / row.seconds
        if row.engaged and not row.protected then aggregate = aggregate + row.rate end
        if row.engaged and not row.protected then
            local npc = row.npc
            local measured_time = positive_number(npc.killSeconds) or positive_number(input.partyDPS)
            local low = positive_number(npc.health) and positive_number(npc.maxHealth) and
                npc.health <= npc.maxHealth * tuning.finish_health_fraction
            local soon = measured_time and row.seconds <= tuning.finish_seconds
            local heal = npc.healingCastKnown == true and positive_number(npc.healingCastRemainingMs) and
                npc.healingCastRemainingMs <= tuning.healing_cast_window_ms
            if heal or low or soon then
                row.urgency = heal and 2 or 1
                row.reason = heal and "prevent_heal" or
                    positive_number(npc.incomingDPS) and npc.incomingDPS >= typical * tuning.high_threat_ratio and
                    "high_threat_finish" or "finish"
                row.burstIntent = {targetGuid=row.targetGuid, reason=row.reason,
                                   deadlineMs=heal and npc.healingCastRemainingMs or nil}
            end
        end
    end
    rows=stable_sort(rows,function(a,b)
        return a.score>b.score or a.score==b.score and target_guid_before(a.targetGuid,b.targetGuid)
    end)

    local result, added = {queue={}}, {}
    local function append(target)
        local row = candidates[target]
        if not row or added[target] then return end
        added[target] = true
        result.queue[#result.queue+1] = {targetGuid=target,
                                      level=row.npc.levelKnown == true and row.npc.level or nil,
                                      engaged=row.engaged, protected=row.protected,
                                      encounterScope=row.engaged and "active_encounter" or "future_pull", pullRequested=row.pullRequested,
                                      reason=row.reason, burstIntent=row.burstIntent}
        if not result.focusGuid and (row.engaged or row.pullRequested) and not row.protected then
            result.focusGuid, result.burstIntent = target, row.burstIntent
        end
    end

    -- Reorder urgent rows inside this same queue before ordinary guidance.
    -- Protected or unengaged targets never acquire emergency authority.
    for tier=2,1,-1 do
        local urgent = {}
        for _, row in ipairs(rows) do if row.urgency == tier then urgent[#urgent+1] = row end end
        if tier == 2 then
            urgent=stable_sort(urgent,function(a,b) return a.npc.healingCastRemainingMs<b.npc.healingCastRemainingMs end)
        end
        for _, row in ipairs(urgent) do append(row.targetGuid) end
    end
    -- Keep one always-present queue, but finish the witnessed encounter
    -- before planning the next pull. A nearby/marked candidate is not engaged.
    for _, active in ipairs({true,false}) do
        local explicit = false
        for _, target in ipairs(input.explicitOrder or {}) do
            local row = candidates[target]
            if row and row.engaged == active then
                if not row.protected then explicit = true end
                append(target)
            end
        end
        local owner = candidates[input.ownerFocus]
        if not explicit and owner and owner.engaged == active then append(input.ownerFocus) end
        local current = candidates[input.currentFocus]
        if active and not result.focusGuid and current and current.engaged and not current.protected then
            for _, next_target in ipairs(rows) do
                if next_target.engaged and not next_target.protected then
                    local saved = next_target.rate * current.seconds - current.rate * next_target.seconds
                    -- Only observed estimates justify a switching-time penalty.
                    local switch = input.switchSeconds
                    local estimated_time = positive_number(input.partyDPS) or
                        positive_number(input.targets[current.targetGuid].killSeconds) and
                        positive_number(input.targets[next_target.targetGuid].killSeconds)
                    if next_target ~= current and estimated_time and positive_number(switch)
                       and saved <= switch * aggregate then append(current.targetGuid) end
                    break
                end
            end
        end
        for _, row in ipairs(rows) do if row.engaged == active then append(row.targetGuid) end end
    end
    return result
end

local function pull_position(target)
    for _, coordinate in ipairs({"x", "y", "z"}) do
        local value = target[coordinate]
        if type(value) ~= "number" or not (math.abs(value) <= 40000) then return false end
    end
    return true
end

local function pull_distance_known(distance)
    return type(distance) == "number" and distance >= 0
end

local function assign_pull_marks(input)
    local targets, casters = input.targets or {}, input.casters or {}
    local occupied = input.occupiedMarks or {}
    local marked = {}
    for _, target in pairs(occupied) do marked[target] = true end
    if occupied.skull then return {assignments={}} end
    local pack_height = 4
    local focus, focus_distance, focus_priority
    for target, npc in pairs(targets) do
        local distance = type(npc) == "table" and npc.distance
        if guid(target) and not marked[target] and pull_distance_known(distance) then
            local same_level = type(input.ownerZ) == "number" and pull_position(npc)
                and math.abs(npc.z - input.ownerZ) <= pack_height
            local priority = npc.selected == true and 2 or same_level and 1 or 0
            if not focus or priority > focus_priority or priority == focus_priority and
               (distance < focus_distance or distance == focus_distance and target < focus) then
                focus, focus_distance, focus_priority = target, distance, priority
            end
        end
    end
    local assignments = {}
    if not focus then return {assignments=assignments} end
    assignments[1] = {mark="skull", targetGuid=focus}
    local primary = targets[focus]
    if not pull_position(primary) then return {assignments=assignments} end

    -- Choose a nearby pack first. Then share the same queue's order inside it.
    local pack = {}
    for target, npc in pairs(targets) do
        if guid(target) and not marked[target] and type(npc) == "table" and pull_distance_known(npc.distance) and pull_position(npc) then
            local dz = npc.z - primary.z
            local separation = (npc.x-primary.x)^2 + (npc.y-primary.y)^2 + dz^2
            if math.abs(dz) <= pack_height and separation <= 12^2 then pack[target] = npc end
        end
    end
    local ranked = combat_queue({targets=pack, ownerFocus=primary.selected and focus or nil})
    if ranked.queue[1] and not primary.selected then
        focus = ranked.queue[1].targetGuid
        assignments[1].targetGuid = focus
    end

    local candidates = {}
    for target, npc in pairs(targets) do
        local distance = type(npc) == "table" and npc.distance
        if target ~= focus and guid(target) and pull_distance_known(distance) and pull_position(npc) then
            if pack[target] then
                local chosen = targets[focus]
                local dz = npc.z-chosen.z
                local separation = (npc.x-chosen.x)^2 + (npc.y-chosen.y)^2 + dz^2
                if math.abs(dz) <= pack_height and separation <= 12^2 then candidates[target] = separation end
            end
        end
    end
    local function nearest(technique, exclude_sap)
        local best, best_distance
        for target, distance in pairs(candidates) do
            local npc = targets[target]
            if (not technique or npc[technique] == true) and (not exclude_sap or npc.sap ~= true) and
               (not best or distance < best_distance or distance == best_distance and target < best) then
                best, best_distance = target, distance
            end
        end
        return best
    end
    local sheep = not occupied.moon and casters.polymorph == true and (casters.sap == true and nearest("polymorph", true) or nearest("polymorph"))
    if sheep then candidates[sheep] = nil end
    local sap = not occupied.square and casters.sap == true and nearest("sap")
    if sap then candidates[sap] = nil end
    local next_target
    for _, row in ipairs(ranked.queue) do
        if candidates[row.targetGuid] then next_target = row.targetGuid; break end
    end
    next_target = next_target or nearest()
    if next_target and not occupied.x then assignments[#assignments+1] = {mark="x", targetGuid=next_target} end
    if sap then assignments[#assignments+1] = {mark="square", targetGuid=sap} end
    if sheep then assignments[#assignments+1] = {mark="moon", targetGuid=sheep} end
    return {assignments=assignments}
end

local peel_health_percent = 75
local function needs_peel(player, map, attackers)
    if not alive(player) or player.mapKnown~=true or player.mapId~=map or player.healthKnown~=true or
       type(player.health)~="number" or type(player.maxHealth)~="number" or player.maxHealth<=0 then return true end
    local cloth = classes.for_player(player) and classes.for_player(player).cloth_caster
    return player.health*100<=player.maxHealth*peel_health_percent or cloth and attackers>=2
end

local function automatic_control(input)
    local group = (input.party or {}).group or {}
    local caster, focus = guid(input.casterGuid), guid(input.focusGuid)
    local preferred = guid(input.preferredGuid)
    local members = {}
    for _, member in ipairs(group.members or {}) do
        if member.online and guid(member.guid) then members[member.guid] = true end
    end
    if not group.known or not group.inGroup or not caster or not members[caster] or not input.inCombat then
        return wait("automatic_control_waiting_for_party_combat")
    end
    local technique
    for _, capability in ipairs(input.capabilities or {}) do
        if capability.guid == caster and (capability.technique == "polymorph" or capability.technique == "banish") and capability.ready then
            technique = capability.technique
            break
        end
    end
    if not technique then return wait("automatic_control_waiting_for_caster") end

    local observed = input.controlObserved or {}
    for _, aura in pairs(observed) do
        if aura.active and aura.casterGuid == caster and aura.technique == technique then
            return wait("automatic_control_active")
        end
    end
    for _, pending in pairs(input.controlPending or {}) do
        if pending then return wait("automatic_control_pending") end
    end

    local focused, attempted = input.focusTargets or {}, input.attemptedTargets or {}
    local unavailable = {}
    for member in pairs(members) do
        local p=(input.players or {})[member]
        if p and (p.present~=true or p.aliveKnown and p.alive~=true or p.healthKnown and (p.health or 0)==0 or
            p.mapKnown and input.mapId~=nil and p.mapId~=input.mapId) then unavailable[member]=true end
    end
    local threats, attackers, currentVictim = 0, {}, {}
    for target,npc in pairs(input.targets or {}) do
        local age=tonumber(npc.attackAgeMs)
        if guid(target) and alive(npc) and npc.attackable and not (observed[target] or {}).active and
           npc.attackVictimKnown and members[npc.attackVictimGuid] and not unavailable[npc.attackVictimGuid] and age and age>=0 and age<=5000 then
            local victim=npc.attackVictimGuid
            currentVictim[target]=victim
            attackers[victim]=(attackers[victim] or 0)+1
            threats=threats+1
        end
    end
    local pressured, partyNeedsPeel = {}, false
    for victim,count in pairs(attackers) do
        if needs_peel((input.players or {})[victim],input.mapId,count) then
            pressured[victim],partyNeedsPeel=true,true
        end
    end
    if threats>0 and not partyNeedsPeel then return wait("automatic_control_party_healthy") end
    local choice, choiceHealth, choiceAge
    local renew, renewIsThreat = nil, false
    for target, npc in pairs(input.targets or {}) do
        local age = tonumber(npc.attackAgeMs)
        local aura = observed[target]
        if guid(target) and alive(npc) and npc.attackable and npc.controlEligible~=false and not (aura and aura.active) then
            local victim=currentVictim[target]
            local health = tonumber(npc.healthPercent)
            if target ~= focus and not focused[target] and not attempted[target] and npc.inRange and health and health > 25 then
                if target == preferred and not (npc.attackVictimKnown and unavailable[npc.attackVictimGuid]) and (not victim or pressured[victim]) then
                    renew, renewIsThreat = target, victim~=nil
                elseif victim and pressured[victim] and (not choice or health > choiceHealth or
                        health == choiceHealth and (age < choiceAge or age == choiceAge and target < choice)) then
                    choice, choiceHealth, choiceAge = target, health, age
                end
            end
        end
    end
    if renew and (renewIsThreat or not choice) and threats > (renewIsThreat and 1 or 0) then
        choice = renew
    elseif threats < 2 then
        return wait("automatic_control_waiting_for_add")
    end
    if not choice then return wait("automatic_control_no_eligible_add") end
    local out = wait("apply_control")
    out.control = {casterGuid=caster, targetGuid=choice, technique=technique}
    return out
end

local function decide(input)
    if input.kind == "combat_queue" then return combat_queue(input) end
    if input.kind == "automatic_control" then return automatic_control(input) end
    if input.kind == "assign_pull_marks" then return assign_pull_marks(input) end
    local plan, party = input.plan or {}, input.party or {}
    local group, feed = party.group or {}, party.raidTargets or {}
    local previous, defeated = input.bindings or {}, input.defeated or {}
    local function hold(phase) return wait(phase,previous,defeated) end
    if not group.known or not group.inGroup or not guid(group.groupGuid)
       or plan.groupGuid ~= group.groupGuid or not guid(plan.leaderGuid)
       or plan.leaderGuid ~= group.leaderGuid then return hold("waiting_for_actual_group_leader") end
    if not feed.complete or feed.groupGuid ~= group.groupGuid then return hold("waiting_for_full_raid_marks") end
    local marks, marked = {}, {}
    for _,row in ipairs(feed.marks or {}) do
        local n,g = row.icon, guid(row.targetGuid)
        if type(n) ~= "number" or n < 1 or n > 8 or n%1 ~= 0 or not g or marks[n] or marked[g] then
            return hold("ambiguous_raid_marks")
        end
        marks[n],marked[g]=g,true
    end

    local order, used, bindings = plan.killOrder or {}, {}, {}
    local targets = input.targets or {}
    if #order == 0 or #order > 8 then return hold("invalid_kill_order") end
    for _,name in ipairs(order) do
        local n = icon[name]
        if n == nil or used[name] then return hold("invalid_kill_order") end
        used[name]=true
        local before, current=previous[name], marks[n]
        if before and current and before ~= current then return hold("raid_mark_changed_replan") end
        local g = current or (before and (defeated[before] or dead(targets[before])) and before)
        if not g then return hold("waiting_for_mark_"..name) end
        bindings[name]=g
    end

    local focus = nil
    for _,name in ipairs(order) do
        local g=bindings[name]
        if not defeated[g] then
            if dead(targets[g]) then defeated[g]=true
            else focus=name; break end
        end
    end
    if not focus then return wait("encounter_complete",bindings,defeated) end

    local control, protected = {}, {}
    for _,row in ipairs(plan.controls or {}) do
        if not used[row.mark] or control[row.mark] or type(row.technique) ~= "string"
           or #row.technique == 0 then return wait("invalid_control_order",bindings,defeated) end
        control[row.mark]=row
        local g=bindings[row.mark]
        if row.mark ~= focus and not defeated[g] and not dead(targets[g]) then protected[#protected+1]=g end
    end
    local out=wait("waiting_for_focus_observation",bindings,defeated,protected)
    local members={}
    for _,m in ipairs(group.members or {}) do if m.online and guid(m.guid) then members[m.guid]=true end end
    if not members[plan.leaderGuid] then out.phase="waiting_for_actual_group_leader";return out end
    for _,name in ipairs(order) do
        local row,g = control[name], bindings[name]
        if row and name ~= focus and not defeated[g] and not dead(targets[g]) then
            if not alive(targets[g]) then out.phase="waiting_for_control_target_"..name;return out end
            local caster=nil
            for _,cap in ipairs(input.capabilities or {}) do
                if members[cap.guid] and cap.technique==row.technique and cap.ready and
                   (not row.casterGuid or cap.guid==row.casterGuid) and
                   (not caster or cap.guid<caster.guid) then caster=cap end
            end
            local aura=(input.controlObserved or {})[g] or {}
            if (input.controlPending or {})[g] then out.phase="waiting_for_control_observation_"..name;return out end
            if not aura.known or not aura.active or aura.technique~=row.technique or
               (row.refresh and type(aura.remainingMs)=="number" and aura.remainingMs<=row.refresh) then
                if not caster then out.phase="waiting_for_control_caster_"..name;return out end
                if caster.outOfCombatOnly and (input.inCombat or targets[g].inCombat) then
                    out.phase="control_broken_in_combat_"..name;return out
                end
                out.phase="apply_control"
                out.control={casterGuid=caster.guid, targetGuid=g, technique=row.technique, mark=name}
                return out
            end
        end
    end
    if alive(targets[bindings[focus]]) then out.phase="focus";out.focus={mark=focus,targetGuid=bindings[focus]} end
    return out
end

return {decide=decide,target_ids=target_ids}
