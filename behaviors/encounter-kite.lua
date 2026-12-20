-- WSG spacing in the shared encounter, never a pursuit or a new
-- objective. Only witnessed melee pressure triggers Nova or movement.
-- The player_selection annotation on an engaged adversary has no hit time.
local M = {}
local step_ms, window_ms, cooldown_ms = 600, 1500, 4500

function M.enabled(obs,intent)
    if obs.mapId~=489 or not (obs.navigation or {}).independent then return false end
    local me=(obs.players or {})[obs.selfGuid]
    if not me or not me.classKnown then return false end
    -- The ordinary damage profile supplies only a role. Priests still opt in.
    if intent.role=="healer" then return me.classId==5 and intent.wsgKite==true end
    return me.classId==8 and (not intent.role or intent.role=="damage") and
        (intent.wsgKite==true or intent.wsgKite==nil)
end

function M.mage(obs,intent,focus)
    return focus and focus.player and intent.role~="healer" and M.enabled(obs,intent)
end

local function living(p)
    return p and p.present==true and p.mapKnown==true and p.mapId==489 and
        p.aliveKnown==true and p.alive==true and p.healthKnown==true and (p.health or 0)>0
end

local function fresh(p,own)
    local age=tonumber(p.positionAgeMs or 0)
    if not p.positionKnown or p.positionInferred or not p.positionAgeKnown or not age or age<0 then return false end
    -- The realm does not echo our own writes. Actions only supplies this
    -- overlay on the same visit and revision while motion is confirmed.
    if own and p.positionEstimated then
        return p.movementKnown and (tonumber(p.writtenPositionRevision) or 0)>0 and
            (age<=window_ms or not p.moving and age<=15000)
    end
    return not p.positionEstimated and age<=window_ms
end

local function distance2(a,b)
    return ((a.x or 0)-(b.x or 0))^2+((a.y or 0)-(b.y or 0))^2+((a.z or 0)-(b.z or 0))^2
end

function M.clear(obs)
    local motion=obs.selfMovementHealth or {}
    -- A root may arrive as movement flags (0x800), before an aura row.
    if motion.ownFalling or motion.knockbackUnlanded or
       motion.ownFlagsKnown and math.floor((motion.ownFlags or 0)/2048)%2==1 or
       motion.serverFlagsKnown and math.floor((motion.serverFlags or 0)/2048)%2==1 then return false end
    local complete=false
    for _,set in ipairs((obs.support or {}).playerAuras or {}) do
        if set.targetGuid==obs.selfGuid then complete=set.complete==true end
        for _,aura in ipairs(set.auras or {}) do
            if aura.spellId==23333 or aura.spellId==23335 or
                set.targetGuid==obs.selfGuid and aura.negative and not aura.metadataKnown then return false end
        end
    end
    -- WSG's creature list can be partial even with zero creature rows.
    -- Do not claim the area is empty. Give any observed creature hazard
    -- priority and require the native route check on every step.
    for _,npc in pairs(obs.targets or {}) do
        if not npc.player and npc.present and npc.alive~=false and not npc.factionTemplateFriendlyToSelf then return false end
    end
    return complete and obs.groundEffectsSupported==true and not obs.groundEffectsOverflow and
        #(obs.groundEffects or {})==0
end

-- Share the same witnessed hit and reach with class defenses. A defense
-- doesn't need a clear escape lane or a pose for every other opponent.
local function hit_in_reach(me,p)
    local age=tonumber(p.meleeHitSelfAgeMs)
    if living(p) and p.positionKnown and fresh(p) and p.combatKnown and p.inCombat and
       age and age>=0 and age<=window_ms then
        local d=distance2(me,p)
        if d<=4^2 then return d end
    end
end

function M.under_melee_pressure(obs,me)
    if not living(me) or not fresh(me,true) or not me.combatKnown or not me.inCombat then return false end
    for _,p in pairs(obs.hostilePlayers or {}) do
        if hit_in_reach(me,p) then return true end
    end
    return false
end

-- The closest pressing melee player sets the direction. No movement through
-- a second nearby enemy, or into a lane we cannot assess.
local function pressure(obs,me)
    local id,dist
    for g,p in pairs(obs.hostilePlayers or {}) do
        if p.present and p.alive~=false then
            if not living(p) or not p.positionKnown then return end
            local d=hit_in_reach(me,p)
            if d and (not dist or d<dist or d==dist and g<id) then
                id,dist=g,d
            end
        end
    end
    return id,dist
end

local function coverage(obs,me,to)
    local h=obs.healing or {}
    if h.sessionId~=obs.sessionId or (h.caster or {}).guid~=obs.selfGuid then return false end
    local reach=0
    for _,spell in ipairs(h.spells or {}) do
        if not spell.selfOnly then reach=math.max(reach,spell.maxRange or 0) end
    end
    -- HealingOptions omits all unaffordable ranks. Even an out-of-mana
    -- priest should remain in reach of a patient when mana returns.
    if reach<=0 then
        for _,spell in pairs(obs.spells or {}) do
            if spell.known and spell.metadataKnown and spell.capability=="heal" and spell.targetRule=="ally" then
                reach=math.max(reach,spell.maxRange or 0)
            end
        end
    end
    if reach<=1 then return false end
    for _,patient in ipairs(h.patients or {}) do
        if patient.guid~=obs.selfGuid then
            local p=obs.players[patient.guid]
            if not living(p) or not fresh(p) or distance2(p,to)>math.max(distance2(p,me),(reach-1)^2) then return false end
        end
    end
    return true
end

local headings={{1,0},{.70710678,.70710678},{.70710678,-.70710678},{.5,.8660254},{.5,-.8660254}}
local function lane(obs,me,id,healer,skip)
    local p=obs.hostilePlayers[id]
    local dx,dy=(me.x or 0)-(p.x or 0),(me.y or 0)-(p.y or 0)
    local d=math.sqrt(dx*dx+dy*dy)
    local length=(me.groundRunSpeed or 0)*step_ms/1000
    if d<.25 or length<1 or length>5 then return end
    local best,choice,score
    for i,r in ipairs(headings) do
        local x,y=(dx*r[1]-dy*r[2])/d,(dx*r[2]+dy*r[1])/d
        local to={x=(me.x or 0)+x*(length+.01),y=(me.y or 0)+y*(length+.01),z=me.z or 0}
        local safe=i~=skip and (not healer or coverage(obs,me,to))
        for g,q in pairs(obs.hostilePlayers) do
            if g~=id and living(q) then
                -- A stale secondary pose may exclude a lane but cannot trigger
                -- a step. Never close on a contact or cross another 5 yd disk.
                local u,v=(q.x or 0)-(me.x or 0),(q.y or 0)-(me.y or 0)
                local along=math.min(length,u*x+v*y)
                if along>0 and (u-along*x)^2+(v-along*y)^2<25 then safe=false end
            end
        end
        if safe then
            -- Prefer an open angle towards nearby help when one is visible.
            local gain=0
            for g,q in pairs(obs.players) do
                if g~=obs.selfGuid and living(q) and fresh(q) and distance2(q,me)<=20^2 then
                    gain=math.max(gain,math.sqrt(distance2(q,me))-math.sqrt(distance2(q,to)))
                end
            end
            local value=math.sqrt(distance2(p,to))+gain
            if not score or value>score then best,choice,score=to,i,value end
        end
    end
    return best,choice
end

function M.receipt(k,r)
    local a=k and k.step
    local p=r.payload or {}
    if p.self_guid~=k.self or p.visit_id~=k.visit then return end
    local stop=k.stop
    if stop and p.capability=="melee_stop" and p.target_guid==stop.target and
       (p.policy_request_id==stop.request or stop.action and r.action_id==stop.action) then
        stop.action=r.action_id
        if not p.reconciliationRequired and r.outcome=="not_dispatched" and p.transport_written==false then
            k.stop=nil
        elseif not p.reconciliationRequired and r.outcome=="confirmed" and p.effect_observed==true and
               p.phase=="confirmed_attack_stop" then stop.confirmed=true end
        return
    end
    local turn=k.turn
    if turn and p.capability=="approach_target" and p.target_guid==turn.target and p.policy_request_id==turn.request then
        if r.outcome=="unknown" or p.reconciliationRequired or p.motion_unconfirmed then
            turn.result="uncertain"
        elseif not turn.result and r.outcome=="settled_unverified" then
            turn.result=p.native_movement_phase
        end
        return
    end
    if not a or p.capability~="move_body" or p.sequence_id~=a.seq then return end
    if r.outcome=="unknown" or p.reconciliationRequired or p.motion_unconfirmed then
        a.result="uncertain"
    elseif not a.result and r.outcome=="not_dispatched" and p.phase=="local_physics_refused" and p.transport_written==false then
        a.result="refused"
    elseif not a.result and r.outcome=="settled_unverified" and p.phase=="body_input_written" and p.transport_written==true then
        a.result="written"
    end
end

-- Prefer the fastest learned slow over damage per second during a kite.
-- Family 122 is a caster-centered instant. It needs no object target.
local function frost(obs,me,family,d2)
    if not obs.spellbookKnown or not me.powerKnown or (me.powerType or 0)~=0 or
       (me.gcdRemainingMs or 0)>0 or me.moving then return end
    local best,cast,rank
    for key,r in pairs(obs.spells or {}) do
        local id,ms,tier=tonumber(key),r.castTimeMs or 0,r.rank or 0
        if id and id>0 and id%1==0 and id<=4294967295 and tostring(id)==key and
           r.familyId==family and r.known and r.metadataKnown and r.ready and r.available and
           (r.powerType or 0)==0 and (tonumber(r.cost) or math.huge)<=(me.power or 0) and
           (r.cooldownRemainingMs or 0)==0 and
           (family==122 and ms==0 and r.capability=="generic" or
            family==116 and (r.capability=="generic" or r.capability=="offense") and
            d2>=(r.minRange or 0)^2 and d2<(r.maxRange or 0)^2) and
           (not best or ms<cast or ms==cast and (tier>rank or tier==rank and id<best)) then
            best,cast,rank=id,ms,tier
        end
    end
    return best
end

local function ranged_press(obs,proposal,target,id)
    if obs.spells[tostring(id)].capability=="offense" then return proposal(obs,"offense",target,id) end
    local action=proposal(obs,"cast_spell",nil,id)
    action.targets={mask=2,objectGuid=target}
    return action
end

function M.decide(frame,obs,state,out,intent,busy,classes,movement,damage_spell,proposal)
    local me=(obs.players or {})[obs.selfGuid]
    local nav=obs.navigation or {}
    local now=frame.clock and frame.clock.monotonicMs
    local healer=intent.role=="healer"
    if not M.enabled(obs,intent) or not living(me) or not now or not obs.worldObservationRevision then
        state.kite=nil
        return
    end
    local k=state.kite
    if not k or k.session~=obs.sessionId or k.self~=obs.selfGuid or k.visit~=obs.visitId then
        k={session=obs.sessionId,self=obs.selfGuid,visit=obs.visitId}
        state.kite=k
    end
    if state.sequence==k.sequence then return end
    k.sequence=state.sequence
    local a=k.step
    if a and now-a.at>window_ms then k.step=nil;a=nil end
    local turn=k.turn
    if turn and now-turn.at>window_ms then k.turn=nil;turn=nil end
    if not fresh(me,true) or not me.combatKnown or not me.inCombat or not me.movementKnown or
       nav.motionUnconfirmed or me.casting or me.swimming or nav.following or
       (nav.movementOwner or {}).active or (obs.recovery or {}).active or
       (obs.interaction or {}).owner and obs.interaction.owner~="" then return end
    local focus=(obs.targets or {})[out.focusGuid]
    if busy or #frame.pending>0 or not out.encounterOwnership or not out.rangedOffenseEligible or
       not focus or not focus.player or focus.protected or obs.targetProtectionOverflow or
       classes.control_kinds(obs) then return end
    local action=out.action
    if action and (action.targetGuid~=out.focusGuid or
       action.capability~="offense" and action.capability~="approach_target" and action.capability~="melee_start") then return end
    local view=obs.targetMovement or {}
    -- The ordinary approach actuator can enter a route if LOS changes
    -- between observation and dispatch. End only our own matching route.
    if turn and turn.result=="approaching" and view.phase=="approaching" and
       movement.matches_target_request(view,obs.visitId,turn.target,turn) then
        k.turn=nil
        out.action=movement.stop(obs,state.sequence,turn.target)
        out.kite={phase="end_turn_approach",sourceGuid=turn.target}
        return
    end
    local id,dist=pressure(obs,me)
    if not healer then
        local active=obs.activeMeleeTargetGuid
        local enemy=(obs.hostilePlayers or {})[out.focusGuid]
        if k.stop and k.stop.target~=out.focusGuid then k.stop=nil end
        if k.stop or active==out.focusGuid then
            for _,r in ipairs(frame.retainedUnknownActions or {}) do
                local held=r.action or {}
                if held.visitId==obs.visitId and held.targetGuid==out.focusGuid and
                   (held.capability=="melee_start" or held.capability=="melee_stop") then return end
            end
        end
        if k.stop then
            -- Absence of activeMeleeTargetGuid can also mean an uncertain
            -- STOP. Require the receipt or the raw no-swing readiness fact.
            if active==out.focusGuid or not (k.stop.confirmed or enemy and enemy.meleeReady==true) then return end
            k.stop=nil
        end
        if active==out.focusGuid then
            if living(enemy) and fresh(enemy) and
               (id or damage_spell(obs,focus,{require_ready=false,ranged_only=true})) then
                out.action=proposal(obs,"melee_stop",active)
                out.actionRequestId="kite-stop:"..state.sequence
                k.stop={target=active,request=out.actionRequestId}
                out.kite={phase="leave_melee",sourceGuid=active}
            end
            return
        end
    end
    local spaced=false
    if a and a.result=="written" and not me.moving then
        local p=(obs.hostilePlayers or {})[a.id]
        if living(p) and fresh(p) then
            spaced=distance2(me,a)>=1 and distance2(me,p)>math.max(a.dist,4^2) and not id and
                (me.positionRevision~=a.pose or me.writtenPositionRevision~=a.written)
            out.kite={phase=spaced and "gap_increased" or "no_progress",sourceGuid=a.id}
            -- Nova's global cooldown can outlast the step. Recheck the
            -- measured gap on the next frame within the original window.
            if spaced and a.focus==out.focusGuid and k.novaUntil and now<k.novaUntil and
               (me.gcdRemainingMs or 0)>0 then
                out.action=nil
                return
            end
            k.step=nil
        end
    end
    local d2=distance2(me,focus)
    local threatened=not a and not turn and not (k.untilMs and now<k.untilMs) and d2<=15^2 and
        focus.combatKnown and focus.inCombat and focus.selectedTargetGuid==obs.selfGuid
    local slow=not healer and not intent.damage and not obs.damage and not id and
        (spaced or turn or threatened) and living(focus) and fresh(focus) and d2>4^2 and frost(obs,me,116,d2)
    -- A fresh, close opponent targeting us in combat can be slowed before
    -- the first hit. Never move or turn on selection alone.
    if slow and threatened and
       view.phase=="in_position" and movement.matches_target_position(view,obs.visitId,out.focusGuid,
           {rangeYards=obs.spells[tostring(slow)].maxRange,requireLos=true}) then
        local dx,dy=(focus.x or 0)-(me.x or 0),(focus.y or 0)-(me.y or 0)
        if dx*math.cos(me.orientation or 0)+dy*math.sin(me.orientation or 0)>0 then
            out.action=ranged_press(obs,proposal,out.focusGuid,slow)
            out.kite={phase="frostbolt",sourceGuid=out.focusGuid}
            return
        end
    end
    -- A timed movement owns the dispatch through STOP. A free moving
    -- frame can spend an instant. After gaining space, use a separate
    -- bounded stop/face/LOS request even when pre-step ready is still set.
    if not healer and me.powerKnown and (me.gcdRemainingMs or 0)==0 and fresh(focus) and
       (me.moving and id or not me.moving and not id and (spaced or turn)) then
        local opts=me.moving and {instant_only=true,mobile=true,ranged_only=true} or
            {ranged_only=true,genericDamageFamily=116,family_weights={[116]=2}}
        local spell=slow or damage_spell(obs,focus,opts)
        local rank=spell and obs.spells[tostring(spell)]
        if me.moving and spell then
            out.action=proposal(obs,"offense",out.focusGuid,spell)
            out.kite={phase="moving_instant",sourceGuid=id}
        elseif rank and obs.hostTargetRangeBandSupported==true and distance2(me,focus)>4^2 and
               distance2(me,focus)<(rank.maxRange or 0)^2 then
            if spaced and out.focusGuid==a.focus and not turn then
                local minimum=math.max(4,math.sqrt(distance2(me,focus))-.35)
                local check=movement.for_spell(obs,state.sequence,out.focusGuid,rank,
                    {requireFacing=true,recheck=true,minRangeYards=minimum})
                if check.action and check.action.capability=="approach_target" then
                    out.action,out.actionRequestId=check.action,"kite-face:"..state.sequence
                    k.turn={at=now,target=out.focusGuid,request=out.actionRequestId,
                        rangeYards=rank.maxRange,minRangeYards=minimum,requireLos=true}
                    out.kite.phase="turn_after_gap"
                end
            elseif turn and turn.target==out.focusGuid and turn.result=="in_position" and
                   view.phase=="in_position" and movement.matches_target_position(view,obs.visitId,out.focusGuid,turn) then
                k.turn=nil
                local dx,dy=(focus.x or 0)-(me.x or 0),(focus.y or 0)-(me.y or 0)
                if dx*math.cos(me.orientation or 0)+dy*math.sin(me.orientation or 0)>0 and
                   distance2(me,focus)>=turn.minRangeYards^2 then
                    out.action=ranged_press(obs,proposal,out.focusGuid,spell)
                    out.kite={phase="cast_after_turn",sourceGuid=turn.target}
                end
            end
        end
    end
    if not id or me.moving or not nav.groundNavigationConfigured or (obs.targetMovement or {}).phase=="approaching" then return end
    local retry=a and a.result=="refused" and not a.alternate and distance2(a,me)<.01
    if retry and id~=a.id or not retry and k.untilMs and now<k.untilMs then return end
    for _,r in ipairs(frame.retainedUnknownActions or {}) do
        local held=r.action or {}
        if held.visitId==obs.visitId and held.capability=="move_body" and r.custody~="expired_unverified" then return end
    end
    local to,angle=lane(obs,me,id,healer,retry and a.angle)
    if not to then return end
    -- Horizontal hint only. The ordinary body planner checks the actual
    -- floor, obstacles and creature clearances before any transport write.
    local step=movement.anchor_step(obs,state.sequence,to,nil,{maxMs=step_ms})
    if not step then return end
    if not healer and not retry and id==out.focusGuid and not intent.damage and not obs.damage and
       not (k.novaUntil and now<k.novaUntil) and not next(obs.protectedAuras or {}) and
       not next(state.controls or {}) and not next(obs.controlObserved or {}) then
        local nova=frost(obs,me,122)
        if nova then
            -- One attempt before a fresh escape decision, independent of
            -- whether the server roots, resists or never acknowledges it.
            k.novaUntil=now+cooldown_ms
            out.action=proposal(obs,"cast_spell",nil,nova)
            out.kite={phase="frost_nova",sourceGuid=id}
            return
        end
    end
    k.step={seq=state.sequence,id=id,focus=out.focusGuid,x=me.x,y=me.y,z=me.z,dist=dist,angle=angle,at=now,
        pose=me.positionRevision,written=me.writtenPositionRevision,alternate=retry or false}
    k.untilMs=now+cooldown_ms
    out.kite={phase=retry and "alternate" or "escape",sourceGuid=id}
    out.action=step
end

return M
