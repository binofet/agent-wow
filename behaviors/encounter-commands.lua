local classes=assert(encounter_classes,"class policy closure required")
-- Identity-bound command events are queued by the host. Every gameplay choice
-- below stays in Lua, including binding marks, approaching and entering Stealth.
local state = {requests={}, controlRefused={}}
local ranged_options, ranged_control_proposal, ranged_hold_proposal, ranged_ground_proposal
local movement = encounter_movement
local tactics = encounter_tactics
local icons = {star=1,circle=2,diamond=3,triangle=4,moon=5,square=6,x=7,skull=8}
local terminal = {confirmed=true, failed=true, not_dispatched=true, settled_unverified=true}
local spell_presses={cast_spell=true,cancel_spell=true,heal=true,offense=true,buff=true,cleanse=true,
    interrupt=true,polymorph=true,sap=true,cast_self=true,fear_break=true,resurrect=true,create_item=true}
local banish_policy=classes.control("banish")
local banish_ranks=banish_policy and banish_policy.aura_ranks or {}
local proposed_objective
local proposed_banish
-- The approach or cast this decision proposes for an explicitly ordered
-- (not automatic) control: a party hold lets that one action leave its area.
local explicit_control_proposal

local function guid(value)
    if type(value) ~= "string" or #value == 0 or #value > 20 or byte_at(value,1) == 48 then return end
    for i=1,#value do
        local byte = byte_at(value,i)
        if byte < 48 or byte > 57 then return end
    end
    if #value < 20 or value <= "18446744073709551615" then return value end
end

local function spell_id(value)
    return type(value) == "number" and value > 0 and value <= 4294967295 and value % 1 == 0 and value or nil
end

local function observed_dead(target)
    return target and target.present==true and target.aliveKnown==true and target.alive==false
end

-- [FIX 1] True only when the caster is definitively out of combat. Automatic
-- crowd control is a transient combat artifact; callers still check approach and
-- effect custody before retiring a request on this signal alone.
local function self_out_of_combat(obs)
    local self=(obs.players or {})[obs.selfGuid]
    return self~=nil and self.combatKnown==true and self.inCombat==false
end


local boss_scripts={
    -- Dire Maul West: Illyanna Ravenoak (11488) and Ferra (14308) walk an
    -- east-west line along y~547 between x~-53 and x~86 (about 2.5 minutes a
    -- loop). Wait at the ramp and pull at the east apex nearest it, so the fight
    -- happens at the ramp instead of chasing her across the courtyard.
    -- Keep the wait point on the upper ramp between the southern pack
    -- and the near end of the patrol. The route still checks each creature.
    -- escortEntries: creatures that walk with the boss, so a leader plan that
    -- meets one of them hands off to this same script.
    dmw_illyanna={mapId=429,entry=11488,apex={x=80,y=546.5},triggerYards=10,maxPositionAgeMs=2500,
        waitAnchor={x=96,y=520,z=28.6},stageYards=3,anchorYards=12,escortEntries={14308}},
}
-- The registered script for a creature entry on a map, if any: the leader's
-- clear_area plan starts it as a child step when its next objective is one.
local function boss_script_for(entry,mapId)
    local found
    for name,def in pairs(boss_scripts) do
        local hit=def.mapId==mapId and def.entry==entry
        for _,e in ipairs(not hit and def.escortEntries or {}) do if e==entry then hit=true end end
        if hit and (not found or name<found) then found=name end
    end
    if found then
        local def=boss_scripts[found]
        return {name=found,mapId=def.mapId,entry=def.entry,waitAnchor=def.waitAnchor,anchorYards=def.anchorYards,
            anchorFloorYards=def.anchorFloorYards,stageYards=def.stageYards}
    end
end
local function retire_pull(phase)
    if state.pull then
        state.pull.phase=phase
        state.lastEngage=state.pull
        state.pull=nil
    end
end

-- This is the command producer's lifecycle, not an attack/effect receipt.
-- Older checkpoints have no ID/sequence provenance and remain explicitly
-- unowned; a goal must not guess that a matching target belongs to it.
local function engage_status(obs)
    local row=state.pull or state.lastEngage
    if not row then return end
    local target=obs and (obs.targets or {})[row.targetGuid]
    return {id=row.id,commandSequence=row.commandSequence,targetGuid=row.targetGuid,
        sessionId=row.sessionId,selfGuid=row.selfGuid,visitId=row.visitId,
        active=state.pull==row,ownershipKnown=row.id~=nil and guid(row.commandSequence)~=nil and
            type(row.sessionId)=="string" and #row.sessionId>0 and guid(row.selfGuid)~=nil and guid(row.visitId)~=nil,
        phase=state.pull==row and (target and target.engaged==true and "observed_engagement" or
            target and target.present==true and target.aliveKnown==true and target.alive==true and
            "engage_requested" or "waiting_for_target_observation") or row.phase,
        gameEffectClaimed=false}
end

-- Banish does not break on damage, so it is in the creature's received aura
-- slots, separate from the native break-on-damage protection list.
local function banish_aura(target)
    local auras=target and target.visibleAuras
    if auras and guid(auras.revision) then
        for _,slot in ipairs(auras.slots or {}) do
            if banish_ranks[slot.spellId] or state.banishCast and state.banishCast.spell==slot.spellId then return slot end
        end
    end
end

local function later_revision(new,old)
    return guid(new) and (not old or #new>#old or #new==#old and new>old)
end

local function banish_here(row,obs)
    return row and row.sessionId==obs.sessionId and row.selfGuid==obs.selfGuid and row.visitId==obs.visitId
end

local function banish_custody(obs,row)
    local cast=state.banishCast
    return banish_here(cast,obs) and (cast.slot~=nil or not cast.refused or cast.id==row.id)
end

local function banish_cleared(auras,slot,revision)
    if not auras or slot==nil or not later_revision(auras.revision,revision) then return false end
    if auras.complete then return true end
    for _,i in ipairs(auras.clearedSlots or {}) do if i==slot then return true end end
    for _,row in ipairs(auras.slots or {}) do if (row.slot or 0)==slot then return true end end
    return false
end

local function selector(value)
    if type(value) ~= "table" then return end
    local target, mark = guid(value.targetGuid), icons[value.mark] and value.mark
    if target and not mark then return {targetGuid=target} end
    if mark and not target then return {mark=mark} end
    if value.auto == true and not target and not mark then return {auto=true} end
end

local function request_id(value)
    if type(value.id) == "string" and #value.id > 0 and #value.id <= 80 then return value.id end
    return value.technique .. ":" .. (value.targetGuid or value.mark or "auto")
end

-- A push is an explicit order for this body and this visit. Losing the
-- order never settles a previously issued spell.
local function lyceum_push(obs)
    local push=state.lyceumPush
    if push and obs.sessionId==push.sessionId and obs.selfGuid==push.selfGuid and
       obs.visitId==push.visitId and obs.mapId==230 and not (obs.navigation or {}).independent then return push end
end

local function commit_pack_cast(action,sequence,now,gcd)
    local request="lyceum:"..state.visitId..":"..sequence
    state.pushCast={request=request,spell=action.spellId,sequence=sequence,at=now,gcd=gcd}
    return request
end

local function pack_cast_available(sequence,now)
    local cast=state.pushCast
    return not cast or cast.resolved==true and cast.sequence~=sequence and now>=cast.at+(cast.gcd or 0)
end

local function cancel(value, stop_movement)
    local requests = {}
    for _, row in ipairs(state.requests) do
        local matches = (not value.id or value.id == row.id) and
            (not value.technique or value.technique == row.technique) and
            (not value.mark or value.mark == row.mark) and
            (not value.targetGuid or value.targetGuid == row.targetGuid or value.targetGuid == row.boundGuid)
        if not matches then requests[#requests+1] = row
        elseif stop_movement and row.boundGuid and row.visitId then
            state.stopping={targetGuid=row.boundGuid,visitId=row.visitId,approachRequestId=row.approachRequestId,
                approachActionId=row.approachActionId,approachUnknown=row.approachUnknown,approachScope=row.approachScope}
        end
    end
    state.requests = requests
end

-- One explicit forward input. The host binds the session; the caller names its
-- observed body and visit. Bearing is relative to current facing, in radians.
local function valid_body_input(v)
    local pi=3.141592653589793
    return type(v)=="table" and type(v.id)=="string" and #v.id>0 and #v.id<=80 and
        guid(v.selfGuid) and guid(v.visitId) and type(v.bearingRadians)=="number" and
        v.bearingRadians>=-pi and v.bearingRadians<=pi and
        type(v.durationMs)=="number" and v.durationMs>=1 and v.durationMs<=500 and v.durationMs%1==0 and
        (v.jump==nil or type(v.jump)=="boolean") and
        (v.landing==nil or v.landing=="ground_or_water" or v.landing=="backpedal" and v.jump~=true)
end

-- A leader authorizes a bounded area and creature entries. The encounter queue
-- still ranks its GUIDs. Only a received death can retire a witnessed guardian.
local function finite(n) return type(n)=="number" and n==n and n-n==0 end
local function valid_objective(v)
    if type(v)~="table" or type(v.id)~="string" or #v.id==0 or #v.id>80 or
       type(v.sessionId)~="string" or #v.sessionId==0 or #v.sessionId>128 or not guid(v.selfGuid) or
       not guid(v.groupGuid) or not guid(v.visitId) or not finite(v.mapId) or v.mapId%1~=0 or v.mapId<0 or
       v.mapId>4294967295 or type(v.anchor)~="table" or not finite(v.anchor.x) or not finite(v.anchor.y) or
       not finite(v.anchor.z) or not finite(v.radiusYards) or v.radiusYards<=0 or v.radiusYards>100 or
       type(v.entries)~="table" or #v.entries<1 or #v.entries>8 then return false end
    if v.pullSpellId~=nil and (not spell_id(v.pullSpellId) or not finite(v.pullMinRangeYards) or
       v.pullMinRangeYards<=0 or v.pullMinRangeYards>100) or
       v.pullSpellId==nil and v.pullMinRangeYards~=nil then return false end
    for _,entry in ipairs(v.entries) do if not spell_id(entry) then return false end end
    for _,key in ipairs({"minHealthPercent","minManaPercent"}) do
        if not finite(v[key]) or v[key]<=0 or v[key]>100 then return false end
    end
    return true
end

local function inside_objective(o,p)
    if not p or p.positionKnown~=true or p.positionInferred==true or not p.mapKnown or p.mapId~=o.mapId then return false end
    local dx,dy,dz=(p.x or 0)-o.anchor.x,(p.y or 0)-o.anchor.y,(p.z or 0)-o.anchor.z
    return dx*dx+dy*dy+dz*dz<=o.radiusYards*o.radiusYards
end

local function objective_scope(o,obs)
    if obs.sessionId~=o.sessionId or obs.selfGuid~=o.selfGuid or obs.visitId~=o.visitId or obs.mapId~=o.mapId then return "scope_changed" end
    local group=(obs.party or {}).group
    if not group or group.known~=true then return end
    if group.inGroup~=true or group.groupGuid~=o.groupGuid or group.leaderGuid~=o.selfGuid then return "not_current_group_leader" end
    local self=(obs.players or {})[o.selfGuid]
    if self and self.present and self.aliveKnown and self.alive==false then return "leader_died" end
    local members={}
    for _,member in ipairs(group.members or {}) do members[member.guid]=true end
    if not members[o.selfGuid] or #(group.members or {})<2 then return "roster_changed" end
    if o.members then
        for id in pairs(members) do if not o.members[id] then return "roster_changed" end end
        for id in pairs(o.members) do if not members[id] then return "roster_changed" end end
    else o.members=members end
end

local function observe_objective(o,obs)
    o.ended=objective_scope(o,obs)
    if o.ended or not o.members or not (obs.party or {}).group or not obs.party.group.known then return end
    for id,npc in pairs(obs.targets or {}) do
        if npc.guid==id and npc.present and npc.mapKnown and npc.mapId==o.mapId and npc.aliveKnown then
            if o.observed[id] and o.observed[id]==npc.entry and npc.alive==false then
                o.defeated[id]=true
            elseif npc.alive and inside_objective(o,npc) then
                if o.defeated[id] then o.ended="guardian_respawned";return end
                for _,entry in ipairs(o.entries) do
                    if entry==npc.entry and guid(id) then o.observed[id]=entry;break end
                end
            end
        end
    end
end

-- An UNKNOWN approach stays in custody: its receipt is never erased, guessed
-- or replayed. It must not hold the objective forever, though. Once the body
-- is observed stopped with no approach in progress over several fresh
-- observations, the receipt moves to historical custody and the objective
-- chooses again; any later approach is a new press with a new request id.
local UNKNOWN_APPROACH_STOPPED_OBSERVATIONS=3
local function settle_unknown_approach(o,obs)
    local op=o and o.operation
    local last=o and o.lastReceipt
    -- State saved before op.unknown existed still holds the same UNKNOWN as lastReceipt.
    local unknown=op and (op.unknown or type(last)=="table" and last.outcome=="unknown" and
        guid(op.actionId) and last.action_id==op.actionId and last)
    if not op or op.kind~="approach_target" or not unknown then return end
    local self=(obs.players or {})[obs.selfGuid]
    local move=obs.targetMovement or {}
    -- Another session or visit cannot be running this press. In the same
    -- one, an approach that did run ends in position at its target.
    local scope=obs.sessionId==o.sessionId and obs.visitId==o.visitId
    local idle=self and self.movementKnown==true and self.moving~=true and
        (not scope or move.phase=="stopped" or move.phase=="awaiting_movement_decision" or
         guid(move.visitId) and move.visitId~=o.visitId or
         move.phase=="in_position" and move.targetGuid==o.selected and move.visitId==o.visitId)
    if not idle then op.stoppedSeen,op.stoppedAt=nil,nil;return end
    if op.stoppedAt==state.sequence then return end
    op.stoppedAt,op.stoppedSeen=state.sequence,(op.stoppedSeen or 0)+1
    if op.stoppedSeen<UNKNOWN_APPROACH_STOPPED_OBSERVATIONS then return end
    -- Keep the newest 8 (no table library in the policy sandbox).
    local rows={}
    for _,row in ipairs(o.unknownApproach or {}) do rows[#rows+1]=row end
    rows[#rows+1]={requestId=op.id,actionId=op.actionId,receipt=unknown}
    local kept={}
    for i=math.max(1,#rows-7),#rows do kept[#kept+1]=rows[i] end
    o.unknownApproach=kept
    o.operation=nil
end

-- State saved before approach_ready_no_write was handled keeps that settled
-- receipt only as lastReceipt for the open approach; finish it the same way.
local function settle_saved_ready_approach(o)
    local op,last=o and o.operation,o and o.lastReceipt
    local p=type(last)=="table" and last.payload
    if not op or op.kind~="approach_target" or not guid(op.actionId) or type(last)~="table" or last.action_id~=op.actionId or
       last.outcome~="settled_unverified" or type(p)~="table" or p.phase~="approach_ready_no_write" or
       p.transport_written~=false or p.grpc_status or p.transport_outcome_unknown or p.correlation_ambiguous then return end
    o.approach=o.selected
    if o.positionCheck then o.positionCheck.superseded=true end
    if o.meleeStart then o.positionedSwing=o.meleeStart.action_id end
    o.operation=nil
end

-- A lead's START that the realm never confirmed (Go settles it as
-- outcome_unconfirmed_no_retry), or whose own write was uncertain
-- (UNKNOWN, transport_unconfirmed_no_retry), leaves the client's encounter melee owning
-- the body until a realm STOP arrives. Keep that START's result in custody,
-- never replay it, and owe the documented withdrawal: one distinct STOP press
-- naming its revision (buddy-actions.melee {stop:true, expectedStartRevision}).
-- The STOP is owed whether or not the lead is still active.
local MELEE_WITHDRAWAL_PRESSES=3
local function unconfirmed_melee_start(receipt)
    local p=type(receipt)=="table" and receipt.payload
    if type(p)~="table" or p.capability~="melee_start" or p.enabled~=true or p.reconciliationRequired==true then return false end
    return receipt.outcome=="settled_unverified" and p.phase=="outcome_unconfirmed_no_retry" and p.transport_written==true or
        receipt.outcome=="unknown" and p.phase=="transport_unconfirmed_no_retry" and p.transport_written~=true
end
local function owe_melee_withdrawal(o,op,receipt)
    local p=receipt.payload
    local old=state.meleeWithdrawal
    if old then
        local rows={}
        for _,row in ipairs(state.meleeWithdrawalHistory or {}) do rows[#rows+1]=row end
        rows[#rows+1]=old
        local kept={}
        for i=math.max(1,#rows-3),#rows do kept[#kept+1]=rows[i] end
        state.meleeWithdrawalHistory=kept
    end
    local revision=guid(p.operation_revision) and p.operation_revision or nil
    state.meleeWithdrawal={start=receipt,startRequestId=op and op.id,leadId=o and o.id,sessionId=o and o.sessionId,
        selfGuid=p.self_guid,targetGuid=p.target_guid,visitId=p.visit_id,revision=revision,
        phase=revision and "due" or "start_revision_unavailable",presses=0}
    if o then
        o.operation,o.issued=nil,nil
        if o.positionCheck then o.positionCheck.superseded=true end
    end
end
-- State saved while the lead waited on such a START holds its receipt only
-- as lastReceipt for the open operation.
-- buddy-actions withdraws only the newest START. Another own START in the
-- same visit, seen after the owed STOP was recorded, supersedes it: a STOP
-- naming the older revision is definitely refused, and the newer press has
-- its own receipt and lifecycle. Revisions are compared for identity only:
-- a recreated module draws a new random epoch, so a newer revision can be
-- numerically lower, and the counter is shared with other presses.
local function observe_newer_melee_start(receipt)
    local w=state.meleeWithdrawal
    local p=type(receipt)=="table" and receipt.payload
    if not w or not w.revision or (w.phase~="due" and w.phase~="pressed") or type(p)~="table" or
       p.capability~="melee_start" or p.self_guid~=w.selfGuid or p.visit_id~=w.visitId or
       not guid(p.operation_revision) or p.operation_revision==w.revision then return end
    w.phase,w.newerStart="superseded_by_newer_start",receipt
end
local function settle_saved_unconfirmed_melee(o)
    local op,last=o and o.operation,o and o.lastReceipt
    if not op or op.kind~="melee_start" or not guid(op.actionId) or type(last)~="table" or
       last.action_id~=op.actionId or not unconfirmed_melee_start(last) then return end
    owe_melee_withdrawal(o,op,last)
end
local function melee_withdrawal_open()
    local w=state.meleeWithdrawal
    return w and (w.phase=="due" or w.phase=="pressed" or w.phase=="start_revision_unavailable") and w or nil
end
local function melee_withdrawal(frame,obs)
    local w=state.meleeWithdrawal
    if not w or w.phase~="due" or not obs or frame.input.kind~="encounter" or
       frame.input.observationSequence~=state.sequence or state.settledAt==state.sequence or #frame.pending>0 or
       obs.sessionId~=frame.session_id then return end
    if obs.sessionId~=w.sessionId or obs.selfGuid~=w.selfGuid or obs.visitId~=w.visitId then
        -- The client's START custody is scoped to its own session and visit.
        w.phase="scope_changed";return
    end
    if guid(obs.activeMeleeTargetGuid) and obs.activeMeleeTargetGuid==w.targetGuid then
        -- The realm acknowledged the swing after all; it is an ordinary swing now.
        w.phase="swing_observed";return
    end
    local self=(obs.players or {})[obs.selfGuid]
    local nav=obs.navigation or {}
    if not self or self.aliveKnown~=true or self.alive~=true or self.movementKnown~=true or self.moving==true or
       nav.motionUnconfirmed or (nav.movementOwner or {}).active or (obs.recovery or {}).active or
       (obs.interaction or {}).owner and obs.interaction.owner~="" then return end
    w.presses=(w.presses or 0)+1
    w.phase="pressed"
    w.requestId="melee-withdraw:"..w.revision..":"..w.presses
    return {capability="melee_stop",sessionId=obs.sessionId,selfGuid=obs.selfGuid,targetGuid=w.targetGuid,
        visitId=obs.visitId,observationSequence=frame.input.observationSequence,expectedStartRevision=w.revision},w.requestId
end

local function confirmed_swing(o)
    local receipt=o.meleeStart or o.lastReceipt
    if type(receipt)~="table" or type(receipt.payload)~="table" then return end
    local p=receipt.payload
    if receipt.outcome=="confirmed" and guid(receipt.action_id) and
       p.capability=="melee_start" and p.phase=="confirmed_attack_start" and p.enabled==true and
       p.transport_written==true and p.effect_observed==true and p.self_guid==o.selfGuid and
       p.target_guid==o.selected and p.visit_id==o.visitId then return receipt end
end

local function objective_pose(unit,map)
    if not unit or not unit.present or not unit.positionKnown or unit.positionInferred or unit.positionEstimated or
       not unit.mapKnown or unit.mapId~=map or not guid(unit.positionRevision) then return end
    return {revision=unit.positionRevision,x=unit.x or 0,y=unit.y or 0,z=unit.z or 0,o=unit.orientation or 0}
end

local function changed_pose(old,unit,map)
    if type(old)~="table" or not guid(old.revision) then return false end
    local p=objective_pose(unit,map)
    return p and (#p.revision>#old.revision or #p.revision==#old.revision and p.revision>old.revision) and
        (p.x~=old.x or p.y~=old.y or p.z~=old.z or p.o~=old.o)
end

local function definite_pull_refusal(receipt)
    local p=type(receipt)=="table" and receipt.payload
    if type(p)~="table" or (receipt.outcome~="failed" and receipt.outcome~="not_dispatched") or
       p.reconciliationRequired==true or p.correlation_ambiguous==true or p.server_cast_go==true then return false end
    return p.phase=="server_rejected_no_replay" and p.server_failure_known==true or
        p.transport_written==false and p.transport_outcome_unknown~=true and
        p.phase~="transport_unconfirmed_no_retry" and p.phase~="outcome_unconfirmed_no_retry"
end

local function known_unwritten_position_check(receipt)
    local p=type(receipt)=="table" and receipt.payload
    return type(p)=="table" and receipt.outcome=="settled_unverified" and
        p.phase=="dispatch_unconfirmed_no_retry" and p.transport_written==false and
        p.transport_outcome_unknown~=true and p.correlation_ambiguous~=true and
        p.reconciliationRequired~=true and not p.grpc_status
end

local function continue_refused_pull(o,op,receipt)
    if not definite_pull_refusal(receipt) then return false end
    local active=not o.ended or o.ended=="pull_refused"
    local p=receipt.payload
    local aim=o.rangedAim
    -- Keep the original result independently of subsequent movement/cast
    -- receipts. Reopening the goal creates new operations, never a replay.
    local refusal={receipt=receipt,request=op and op.id,kind=op and op.kind or p.capability,
        target=p.target_guid,spell=p.spell_id,from=op and op.from or aim and aim.from,to=op and op.to or aim and aim.to}
    if p.capability=="approach_target" then
        refusal.approach=op and op.approach
        refusal.bodyPose,refusal.targetPose=op and op.bodyPose,op and op.targetPose
        o.lastRejectedMovement=refusal
    else o.lastRejectedPull=refusal end
    o.operation=nil
    if not active then return true end -- cancellation/replaced scope remains authoritative
    if o.positionCheck then o.lastPositionCheck=o.positionCheck end
    o.operation,o.issued,o.openingStarted,o.rangedAim,o.approach,o.positionCheck=nil,nil,nil,nil,nil,nil
    o.ended=nil
    return true
end

local function current_position_check(o,obs)
    local check=o.positionCheck
    local swing=confirmed_swing(o)
    if check and not check.superseded and check.target==o.selected and check.swing==(swing and swing.action_id) then
        if changed_pose(check.bodyPose,(obs.players or {})[o.selfGuid],o.mapId) or
           changed_pose(check.targetPose,(obs.targets or {})[o.selected],o.mapId) then return nil,true end
        local view=obs.targetMovement or {}
        if known_unwritten_position_check(check.receipt) and check.rangeUnavailable~=true and
           view.phase=="awaiting_movement_decision" and movement and movement.matches_target_request and
           movement.matches_target_request(view,o.visitId,o.selected,check.request) and
           later_revision(state.sequence,check.request.observationSequence) then
            -- No packet was written, and native explicitly asks Lua for its
            -- next route step. There is no future arrival to wait for.
            check.superseded,check.supersededBy=true,"native_intent_expired_without_write"
            o.lastPositionCheck=check
            return nil,true
        end
        return check
    end
end

-- Native approach refusals measured before any packet. A navmesh refusal
-- (for example a creature hovering above the walkable floor) is as definite
-- as a clearance refusal: report it to the planner instead of re-selecting
-- the same unreachable target forever. A planner timeout
-- (follow_navigation_timeout) measured no geometry and is retried instead.
local objective_route_refusals={creature_clearance_route_unavailable=true,range_band_route_unavailable=true,
    positioning_route_unavailable=true,rear_route_blocked_by_creature_clearance=true,
    follow_navigation_unavailable=true,follow_navigation_invalid_target=true}

-- A lead whose selected target keeps answering a definite route refusal
-- must not wait for a route alternative forever (K24, 15 Dec: Hollin held
-- waiting_for_route_alternative for 15+ minutes). After this many current
-- decisions with the refusal standing, the lead sets that target aside for a
-- bounded number of observation sequences and selects another; when every
-- remaining observed survivor is set aside, the lead ends with that fact.
local ROUTE_GIVEUP_DECISIONS,ROUTE_EXCLUDE_SEQUENCES=40,1200
local function route_excluded(o,id)
    local until_seq=(o.unroutable or {})[id]
    local now=tonumber(state.sequence)
    return until_seq~=nil and now~=nil and now<until_seq
end
local function objective_route_refusal(o,obs)
    local view=obs.targetMovement or {}
    local phase=view.phase
    if view.ready==true or not objective_route_refusals[phase] or
       not movement or not movement.matches_target_request then return end
    local check=current_position_check(o,obs)
    if check and known_unwritten_position_check(check.receipt) and
       movement.matches_target_request(view,o.visitId,o.selected,check.request) then
        -- Installed older Core receipts omit the native result. This is a
        -- current context notice only: keep that exact receipt/check intact.
        return phase,check.receipt
    end
    local rejected=o.lastRejectedMovement
    local r=rejected and rejected.receipt
    local p=r and r.payload
    if rejected and type(rejected.approach)=="table" and r and o.lastReceipt and
       r.action_id==o.lastReceipt.action_id and guid(r.action_id) and definite_pull_refusal(r) and
       p.capability=="approach_target" and p.phase==phase and p.native_movement_phase==phase and
       p.self_guid==o.selfGuid and p.target_guid==o.selected and p.visit_id==o.visitId and
       not changed_pose(rejected.bodyPose,(obs.players or {})[o.selfGuid],o.mapId) and
       not changed_pose(rejected.targetPose,(obs.targets or {})[o.selected],o.mapId) and
       movement.matches_target_request(view,o.visitId,o.selected,rejected.approach) then return phase,r end
end

-- A future pull can wait for ordinary healing/drinking without needing a
-- new plan. Missing or separated required members need an observable context
-- notice instead; absence never supplies another actor's life or map facts.
local function objective_party_readiness(o,obs)
    local out={ready=true,members={},requiresPlanner=false,minHealthPercent=o.minHealthPercent,minManaPercent=o.minManaPercent}
    local group=(obs.party or {}).group or {}
    if obs.sessionId~=o.sessionId or obs.selfGuid~=o.selfGuid or obs.visitId~=o.visitId or obs.mapId~=o.mapId or
       group.known~=true or group.inGroup~=true or group.groupGuid~=o.groupGuid or group.leaderGuid~=o.selfGuid or not o.members then
        out.ready=false;out.scopeKnown=false;return out
    end
    out.scopeKnown=true
    local roster,context={},{}
    for _,m in ipairs(group.members or {}) do roster[m.guid]=m end
    for id in pairs(o.members) do
        local m,p=roster[id],(obs.players or {})[id]
        local row={guid=id,online=m and m.online==true or false,reasons={}}
        local needs
        local function add(reason,inspect)
            row.reasons[#row.reasons+1]=reason
            if inspect then needs=needs and needs..","..reason or reason end
        end
        if not m then add("member_not_in_roster",true)
        elseif m.online~=true then add("member_offline",true) end
        if not p or p.present~=true then add("member_observation_missing",true)
        else
            row.present=true
            row.mapKnown=p.mapKnown==true;if row.mapKnown then row.mapId=p.mapId end
            row.aliveKnown=p.aliveKnown==true;if row.aliveKnown then row.alive=p.alive==true end
            row.combatKnown=p.combatKnown==true;if row.combatKnown then row.inCombat=p.inCombat==true end
            row.healthKnown=p.healthKnown==true;if row.healthKnown then row.health,row.maxHealth=p.health or 0,p.maxHealth or 0 end
            row.powerKnown=p.powerKnown==true;if row.powerKnown then row.power,row.maxPower,row.powerType=p.power or 0,p.maxPower or 0,p.powerType or 0 end
            if not row.mapKnown then add("member_map_unknown",true)
            elseif p.mapId~=o.mapId then add("member_on_different_map",true) end
            if not row.aliveKnown then add("member_life_unknown",true)
            elseif not row.alive then add("member_dead",true) end
            if p.combatKnown~=true then add("member_combat_unknown",true)
            elseif p.inCombat==true then add("member_in_combat") end
            if p.healthKnown~=true or (p.maxHealth or 0)<=0 then add("member_health_unknown",true)
            elseif (p.health or 0)*100<p.maxHealth*o.minHealthPercent then add("member_low_health") end
            if p.powerKnown~=true or (p.powerType or 0)==0 and (p.maxPower or 0)<=0 then add("member_power_unknown",true)
            elseif (p.powerType or 0)==0 and (p.power or 0)*100<p.maxPower*o.minManaPercent then add("member_low_mana") end
        end
        row.ready=#row.reasons==0;row.reason=row.reasons[1]
        if not row.ready then out.ready=false end
        if needs then out.requiresPlanner=true;context[id]=needs end
        out.members[id]=row
    end
    if out.requiresPlanner then out.context=context end
    return out
end

local function objective_wait(o,frame,obs,in_combat,readiness)
    if o.ended then return o.ended end
    if frame.input.kind~="encounter" or frame.input.observationSequence~=state.sequence or state.sequence==o.requestedAt or state.sequence==state.settledAt or
       obs.sessionId~=frame.session_id or obs.hostOwned~=true or obs.nearbyCreaturesComplete~=true then return "waiting_for_current_encounter" end
    -- Exact owned operations retain their unresolved receipt across goals and
    -- reloads. The canonical frame separates historical UNKNOWN custody from
    -- still-entered actions; an unrelated old UNKNOWN is not this child's wait.
    if o.operation or state.priorLead and state.priorLead.operation then return "waiting_for_action_receipt" end
    if melee_withdrawal_open() then return "waiting_for_melee_withdrawal" end
    if #frame.pending>0 then return "waiting_for_action_receipt" end
    local group=(obs.party or {}).group or {}
    if not group.known or not o.members or group.groupGuid~=o.groupGuid or group.leaderGuid~=obs.selfGuid then return "waiting_for_group" end
    if in_combat then return "defending_current_encounter" end
    local self=(obs.players or {})[o.selfGuid]
    local move=obs.targetMovement or {}
    local check=not o.pullSpellId and current_position_check(o,obs)
    if check and not o.defeated[o.selected] and
       (not self or not self.movementKnown or self.moving or move.phase~="in_position" or not movement or
        not movement.matches_target_position or not movement.matches_target_position(move,o.visitId,o.selected,check.request)) then
        return "waiting_for_checked_target_position"
    end
    local sameApproach=o.approach and o.approach==o.selected and not o.defeated[o.approach] and
        move.targetGuid==o.approach and move.visitId==o.visitId
    local idleApproach=move.phase=="stopped" or move.phase=="awaiting_movement_decision" or
        guid(move.visitId) and move.visitId~=o.visitId and move.phase=="in_position" and move.ready==true or
        -- A refused route to a target this lead set aside wrote nothing and moves nothing.
        objective_route_refusals[move.phase] and move.ready~=true and route_excluded(o,move.targetGuid)
    if not sameApproach and (not self or not self.movementKnown or self.moving or guid(move.targetGuid) and
       not idleApproach and (move.visitId~=o.visitId or not move.ready)) then
        return "waiting_for_stopped_body"
    end
    local nav=obs.navigation or {}
    local active=guid(obs.activeMeleeTargetGuid)
    if nav.motionUnconfirmed or (nav.movementOwner or {}).active or (obs.recovery or {}).active or
       active and (active~=o.selected or not confirmed_swing(o)) or
       (obs.interaction or {}).owner and obs.interaction.owner~="" or obs.targetProtectionOverflow then return "waiting_for_body" end
    if not (readiness or objective_party_readiness(o,obs)).ready then return "waiting_for_party_readiness" end
    if not inside_objective(o,self) then return "waiting_for_objective_area" end
end

-- An opt-in opener uses the same queue and bounded spell-position actuator.
-- An authorized in-area target may start beyond bow range: the existing
-- range-band approach finds a firing position. Never repair the minimum range
-- by falling back to melee. A returned aim binds both LOS endpoints.
local function ranged_objective_pose(unit,obs,own)
    if not unit or not unit.present or unit.positionInferred or not unit.mapKnown or unit.mapId~=obs.mapId or
       not guid(unit.positionRevision) or unit.positionEstimated and not own or
       own and (unit.guid~=obs.selfGuid or unit.movementKnown~=true or (obs.navigation or {}).motionUnconfirmed) then return end
    return movement and movement.current_pose and movement.current_pose(unit)
end
local function ranged_objective_lane(o,obs,id)
    local npc=(obs.targets or {})[id]
    if not npc or o.observed[id]~=npc.entry or not inside_objective(o,npc) then return end
    local rank=(obs.spells or {})[tostring(o.pullSpellId)]
    local from=ranged_objective_pose((obs.players or {})[obs.selfGuid],obs,true)
    local to=ranged_objective_pose((obs.targets or {})[id],obs,false)
    if not rank or rank.known~=true or rank.metadataKnown~=true or rank.available~=true or
       not finite(rank.maxRange) or not finite(rank.minRange or 0) or obs.hostTargetRangeBandSupported~=true or
       not from or not to then return end
    local minimum=math.max(o.pullMinRangeYards,rank.minRange or 0)
    local d=(from.x-to.x)^2+(from.y-to.y)^2+(from.z-to.z)^2
    if minimum>=rank.maxRange or d<minimum*minimum then return end
    return rank,from,to,minimum
end
local function ranged_endpoint(p)
    return type(p)=="table" and finite(p.x) and finite(p.y) and finite(p.z)
end
local function same_endpoint(a,b)
    return ranged_endpoint(a) and ranged_endpoint(b) and a.x==b.x and a.y==b.y and a.z==b.z
end
local function observe_refused_ranged_lane(o,obs)
    local view=obs.targetMovement or {}
    if o.ended or not o.pullSpellId or not o.selected or obs.hostOwned~=true or
       view.phase~="range_band_route_unavailable" or view.ready==true or not (movement and movement.matches_target_request) then return end
    -- The native view can arrive on either side of the action receipt. Only the
    -- correlated no-write result retains this geometry after the operation ends.
    local check=o.operation or o.positionCheck
    local aim=o.operation or o.rangedAim
    local request=check and (check.approach or check.request)
    local self=(obs.players or {})[o.selfGuid]
    if not request or not aim or check.superseded or request.targetGuid~=o.selected or
       not self or self.moving or not movement.matches_target_request(view,o.visitId,o.selected,request) then return end
    if same_endpoint(aim.from,ranged_objective_pose(self,obs,true)) and
       same_endpoint(aim.to,ranged_objective_pose((obs.targets or {})[o.selected],obs,false)) then
        check.rangeUnavailable=true
    end
end
local function ranged_objective_action(o,obs)
    local rank,from,to,minimum=ranged_objective_lane(o,obs,o.selected)
    if not rank then return nil,"waiting_for_ranged_lane" end
    local aim=o.rangedAim
    local sameLane=aim and same_endpoint(aim.from,from) and same_endpoint(aim.to,to)
    local recheck=not sameLane or (obs.targetMovement or {}).phase~="in_position"
    local options={minRangeYards=minimum,requireFacing=true,recheck=recheck}
    local rejected=o.lastRejectedPull
    local sameRejectedPair=rejected and rejected.target==o.selected and rejected.spell==o.pullSpellId and
        (rejected.receipt.payload or {}).server_failure_known==true and rejected.receipt.payload.server_failure==47 and
        same_endpoint(rejected.from,from) and same_endpoint(rejected.to,to)
    if sameRejectedPair then
        -- A static LOS check can disagree with the realm. Do not cast again
        -- from that failed pair: ask the existing band mechanic to position
        -- strictly closer, halfway toward the legal minimum, within range.
        local d=math.sqrt((from.x-to.x)^2+(from.y-to.y)^2+(from.z-to.z)^2)
        options.rangeYards=(minimum+math.min(d,rank.maxRange))/2
        if options.rangeYards<=minimum or options.rangeYards>=d then return nil,"waiting_for_alternative_pull_geometry" end
    end
    local step=movement.for_spell(obs,state.sequence,o.selected,rank,
        options)
    if not step.ready then
        local check=o.positionCheck
        if sameLane and check and check.target==o.selected and check.rangeUnavailable and not check.superseded and step.action and
           movement.matches_target_request and movement.matches_target_request(step.action,o.visitId,o.selected,check.request) then
            return nil,"waiting_for_ranged_lane_change"
        end
        return step.action,"checking_ranged_pull_lane",from,to
    end
    if sameRejectedPair then return nil,"waiting_for_observed_pull_geometry" end
    if rank.ready~=true then return nil,"waiting_for_exact_pull_spell" end
    return {capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
        observationSequence=state.sequence,spellId=o.pullSpellId,targets={mask=2,objectGuid=o.selected}},nil,from,to
end

local function objective_queue_eligible(out,id)
    if (out.protected or {})[id] then return false end
    for _,row in ipairs(out.queue or {}) do
        if row.targetGuid==id then return not row.protected end
    end
    return false
end
local function objective_opening(frame,obs,directive,out)
    proposed_objective=nil
    local o=state.leadObjective
    if not o or not guid(o.selected) or o.issued or not directive or directive.objectivePull~=o.selected or
       objective_wait(o,frame,obs,directive.objectiveCombat) then return end
    local patrol=out.patrolPlan
    if patrol and patrol.priorityApplied and patrol.targetGuid==o.selected and
       (patrol.evidence or {}).requiresCurrentObservation==true then
        proposed_objective={objective=o,sequence=state.sequence,phase="waiting_for_patrol_observation"}
        return proposed_objective
    end
    if not o.pullSpellId then return end
    if not objective_queue_eligible(out,o.selected) then
        proposed_objective={objective=o,sequence=state.sequence,phase="waiting_for_unprotected_ranged_target"}
        return proposed_objective
    end
    local action,phase,from,to=ranged_objective_action(o,obs)
    proposed_objective={objective=o,sequence=state.sequence,action=action,phase=phase,from=from,to=to}
    return proposed_objective
end

local function unissued_ranged_pick_left_lane(o,obs)
    local id=o.selected
    local receipt=o.lastReceipt and o.lastReceipt.payload
    if not o.pullSpellId or not id or o.openingStarted or o.operation or o.issued or o.rangedAim or
       o.approach==id or o.positionCheck and o.positionCheck.target==id or receipt and receipt.target_guid==id then return false end
    local npc=(obs.targets or {})[id]
    local rank=(obs.spells or {})[tostring(o.pullSpellId)]
    local from=ranged_objective_pose((obs.players or {})[obs.selfGuid],obs,true)
    local to=ranged_objective_pose(npc,obs,false)
    if not npc or npc.aliveKnown~=true or npc.alive~=true or npc.engaged==true or
       type(npc.attackObservation)=="table" and npc.attackObservation.victimKnown==true or
       not rank or rank.known~=true or rank.metadataKnown~=true or not finite(rank.maxRange) or
       not finite(rank.minRange or 0) or not from or not to then return false end
    local minimum=math.max(o.pullMinRangeYards,rank.minRange or 0)
    local d=(from.x-to.x)^2+(from.y-to.y)^2+(from.z-to.z)^2
    -- A farther in-area target still owns its ordinary approach. Only an
    -- unentered choice leaving the area or entering the bow dead zone yields.
    return not inside_objective(o,npc) or minimum<rank.maxRange and d<minimum*minimum
end

-- Losing a future target is not a death. A stale selection can no longer
-- request a pull or accumulate route refusals. Require repeated complete
-- idle observations before another candidate may take its place.
local PICK_GRACE_MS,PICK_COOLDOWN_MS=3000,15000
local function pick_cooling(o,id,frame)
    local untilMs=(o.unavailableUntil or {})[id]
    return untilMs and frame.clock.monotonicMs<untilMs
end
local function available_guardian(o,id,npc)
    return o.observed[id] and not o.defeated[id] and npc and npc.guid==id and npc.present and
        npc.attackable and not npc.protected and npc.aliveKnown and npc.alive and
        npc.entry==o.observed[id] and inside_objective(o,npc)
end
local function reconsider_pick(o,frame,obs,out,busy,reason)
    if frame.input.kind~="encounter" or frame.input.observationSequence~=state.sequence then return end
    local id=o.selected
    local self=(obs.players or {})[o.selfGuid]
    if not id or reason or busy or o.pullSpellId or o.issued or confirmed_swing(o) or
       out.action or out.focusGuid or out.portalCatchup or (out.consumable or {}).hold or
       not self or self.movementKnown~=true or self.moving or (obs.targetMovement or {}).phase=="approaching" or
       available_guardian(o,id,(obs.targets or {})[id]) and objective_queue_eligible(out,id) then
        o.missingPick=nil;return
    end
    local now=frame.clock.monotonicMs
    local gap=o.missingPick
    if not gap or gap.target~=id or now<gap.since then
        gap={target=id,since=now,count=0};o.missingPick=gap
    end
    if not later_revision(state.sequence,gap.sequence) then return end
    gap.count,gap.sequence=gap.count+1,state.sequence
    if gap.count<3 or now-gap.since<PICK_GRACE_MS then return end
    o.unavailableUntil=o.unavailableUntil or {}
    o.unavailableUntil[id]=now+PICK_COOLDOWN_MS
    if o.positionCheck then o.lastPositionCheck=o.positionCheck end
    o.selected,o.selectedAt,o.missingPick,o.routeBlocked,o.approach,o.positionCheck=nil,nil,nil,nil,nil,nil
    proposed_objective=nil
end

-- Only an untouched automatic future choice may yield to the maintained
-- queue. Entered aim/approach/shot and its UNKNOWN receipt keep their owner.
-- The lead's authored entries are the leader's explicit request for those
-- creatures: an observed, undefeated one inside the area may enter the queue
-- even when its faction is not hostile to us (neutral quest wolves, kobolds).
local function objective_authorized(id)
    local o=state.leadObjective
    return o~=nil and not o.ended and o.observed[id]~=nil and not o.defeated[id]
end

local function patrol_area(obs)
    local o=state.leadObjective
    local group=(obs.party or {}).group
    if o and not o.ended and group and group.known==true and not objective_scope(o,obs) then
        return {id=o.id,anchor=o.anchor,radiusYards=o.radiusYards}
    end
end
local function patrol_first(frame,obs,id)
    local o=state.leadObjective
    if not o or o.ended then return true end
    local npc=(obs.targets or {})[id]
    if objective_scope(o,obs) or pick_cooling(o,id,frame) or not npc or o.observed[id]~=npc.entry or o.defeated[id] or
       not inside_objective(o,npc) then return false end
    if o.selected and o.selected~=id then
        local receipt=o.lastReceipt and o.lastReceipt.payload
        if #frame.pending>0 or o.operation or o.issued or o.openingStarted or o.rangedAim or o.approach or o.positionCheck or
           receipt and receipt.target_guid==o.selected then return false end
        o.selected,o.selectedAt=nil,nil
        proposed_objective=nil
    end
    return true
end
-- Empty means no observed living matching body in this authored area. A
-- protected/unattackable survivor is still a body, and missing geometry or
-- a disappeared witnessed survivor cannot establish an empty observation.
local function objective_observation_empty(o,obs)
    local unknown=false
    for id,entry in pairs(o.observed) do
        local npc=(obs.targets or {})[id]
        if not o.defeated[id] and (not npc or npc.guid~=id or npc.entry~=entry) then unknown=true end
    end
    for id,npc in pairs(obs.targets or {}) do
        local matching=false
        for _,entry in ipairs(o.entries) do if npc.entry==entry then matching=true;break end end
        if matching and not o.defeated[id] then
            if npc.guid~=id or npc.present~=true or npc.aliveKnown~=true then unknown=true
            elseif npc.alive then
                if npc.mapKnown~=true or npc.mapId==o.mapId and
                   (npc.positionKnown~=true or npc.positionInferred==true) then unknown=true
                elseif inside_objective(o,npc) then return false end
            end
        end
    end
    return not unknown
end

local function objective_status(frame,obs,out,busy,directive)
    local o=state.leadObjective
    if not o or not obs then return end
    local readiness=objective_party_readiness(o,obs)
    local reason=objective_wait(o,frame,obs,directive and directive.objectiveCombat,readiness)
    if o.selected and o.defeated[o.selected] and not o.operation then
        o.selected,o.issued,o.meleeStart,o.positionedSwing,o.rangedAim,o.openingStarted=nil,nil,nil,nil,nil,nil
    end
    if not reason and unissued_ranged_pick_left_lane(o,obs) then
        o.selected,o.selectedAt=nil,nil
        proposed_objective=nil
    end
    reconsider_pick(o,frame,obs,out,busy,reason)
    if not reason and not o.selected then
        if busy or out.focusGuid or out.action or (out.consumable or {}).hold or out.portalCatchup then reason="waiting_for_current_work"
        else
            local preferred=out.patrolPlan and out.patrolPlan.priorityApplied and out.patrolPlan.targetGuid
            local pick
            for _,row in ipairs(out.queue or {}) do
                local id=row.targetGuid
                local npc=(obs.targets or {})[id]
                if (not preferred or id==preferred) and not row.protected and not route_excluded(o,id) and
                   not pick_cooling(o,id,frame) and available_guardian(o,id,npc) and
                   (not o.pullSpellId or ranged_objective_lane(o,obs,id)) then
                    -- A refusal can expire before the queue gets a full
                    -- turn. Prefer untried melee candidates in queue order,
                    -- then the oldest expired refusal, keeping ties in order.
                    local expiry=o.unroutable and o.unroutable[id]
                    if preferred or o.pullSpellId or not expiry then pick=id;break end
                    if not pick or expiry<o.unroutable[pick] then pick=id end
                end
            end
            if pick then
                if o.unavailableUntil then o.unavailableUntil[pick]=nil end
                o.selected,o.selectedAt=pick,state.sequence
            else
                reason=preferred and "waiting_for_patrol_lane" or o.pullSpellId and "waiting_for_ranged_lane" or "waiting_for_authorized_guardians"
                local observed,remaining=0,0
                for id in pairs(o.observed) do
                    observed=observed+1
                    if not o.defeated[id] then remaining=remaining+1 end
                end
                local excluded,open,unavailable=0,0,false
                for id in pairs(o.observed) do
                    if not o.defeated[id] then
                        if route_excluded(o,id) then excluded=excluded+1 else open=open+1 end
                        if (o.unavailableUntil or {})[id] then unavailable=true end
                    end
                end
                if observed>0 and remaining==0 then o.ended="observed_guardians_defeated_pylon_unverified";reason=o.ended
                elseif excluded>0 and open==0 then o.ended="remaining_targets_route_unavailable";reason=o.ended
                elseif unavailable then reason="waiting_for_fresh_objective_target"
                elseif objective_observation_empty(o,obs) then reason="waiting_for_objective_candidates" end
            end
        end
    end
    local a=out.action
    local proposed=proposed_objective
    if proposed and proposed.objective==o and proposed.sequence==state.sequence and proposed.action==a then
        reason=proposed.phase or reason
    else proposed=nil end
    if not o.ended and not o.operation and directive and directive.objectivePull and a and not out.actionRequestId and
       (not o.pullSpellId or proposed and proposed.action==a and objective_queue_eligible(out,o.selected)) and
       (a.targetGuid or (a.targets or {}).objectGuid)==o.selected and
       (a.capability=="approach_target" or a.capability=="melee_start" or a.capability=="offense" or a.capability=="cast_spell") then
        local swing=confirmed_swing(o)
        if o.issued and (not swing or a.capability~="approach_target" and
            (a.capability~="melee_start" or o.positionedSwing~=swing.action_id)) then
            out.action=nil;reason="waiting_for_engagement"
        elseif not o.pullSpellId and a.capability=="approach_target" and current_position_check(o,obs) then
            out.action=nil;reason="waiting_for_checked_target_position"
        elseif busy or (out.consumable or {}).hold then out.action=nil;reason="waiting_for_current_work"
        else
            if swing then
                o.firstMeleeStart=o.firstMeleeStart or swing
                o.meleeStart=swing
            end
            if o.pullSpellId then o.openingStarted=true end
            out.actionRequestId="lead:"..o.id..":"..state.sequence
            o.operation={id=out.actionRequestId,kind=a.capability,approach=a.capability=="approach_target" and a or nil,
                from=proposed and proposed.from,to=proposed and proposed.to,spell=o.pullSpellId}
            if o.operation.approach then
                o.operation.bodyPose=objective_pose((obs.players or {})[o.selfGuid],o.mapId)
                o.operation.targetPose=objective_pose((obs.targets or {})[o.selected],o.mapId)
            end
            if a.capability~="approach_target" then o.issued=true end
        end
    end
    local self=(obs.players or {})[o.selfGuid]
    -- An idle child outside its authored area needs a new plan. Movement,
    -- current work and incomplete own pose are not an area-replanning notice.
    local area_blocked=reason=="waiting_for_objective_area" and not busy and not out.action and not out.focusGuid and
        not out.portalCatchup and not (out.consumable or {}).hold and self and
        self.movementKnown==true and self.moving~=true and (obs.targetMovement or {}).phase~="approaching" and
        ranged_objective_pose(self,obs,true)~=nil
    local route_phase,route_receipt
    local nav=obs.navigation or {}
    if (reason=="waiting_for_checked_target_position" or reason=="waiting_for_stopped_body") and
       not o.operation and #frame.pending==0 and readiness.ready and not busy and not out.action and not out.focusGuid and
       not out.portalCatchup and not (out.consumable or {}).hold and self and self.movementKnown==true and self.moving~=true and
       self.combatKnown==true and self.inCombat~=true and ranged_objective_pose(self,obs,true)~=nil and
       obs.sessionId==o.sessionId and obs.selfGuid==o.selfGuid and obs.visitId==o.visitId and obs.mapId==o.mapId and
       not nav.motionUnconfirmed and not (nav.movementOwner or {}).active and not (obs.recovery or {}).active and
       not ((obs.interaction or {}).owner and obs.interaction.owner~="") then
        route_phase,route_receipt=objective_route_refusal(o,obs)
        if route_phase then reason="waiting_for_route_alternative" end
    end
    if o.issued or confirmed_swing(o) then o.routeBlocked=nil end
    if route_phase and o.selected and not o.operation then
        local b=o.routeBlocked
        if not b or b.target~=o.selected then b={target=o.selected,decisions=0};o.routeBlocked=b end
        if b.sequence~=state.sequence then b.decisions,b.sequence=b.decisions+1,state.sequence end
        local now=tonumber(state.sequence)
        if b.decisions>=ROUTE_GIVEUP_DECISIONS and now then
            o.unroutable=o.unroutable or {}
            o.unroutable[o.selected]=now+ROUTE_EXCLUDE_SEQUENCES
            o.lastRouteGiveUp={target=o.selected,phase=route_phase,decisions=b.decisions,
                receipt=route_receipt and route_receipt.action_id,untilSequence=o.unroutable[o.selected]}
            o.selected,o.selectedAt,o.issued,o.meleeStart,o.positionedSwing,o.rangedAim,o.openingStarted=nil,nil,nil,nil,nil,nil,nil
            o.positionCheck,o.routeBlocked=nil,nil
            proposed_objective=nil
            route_phase,route_receipt,reason=nil,nil,"route_unavailable_target_set_aside"
        end
    end
    out.leadObjective={id=o.id,phase=o.ended or (o.operation and "waiting_for_action_receipt") or reason or
        (o.issued and "waiting_for_engagement" or "guardian_selected"),selectedGuid=o.selected,defeated=o.defeated,
        partyReadiness=readiness,
        goalStatus=(reason=="waiting_for_objective_candidates" or reason=="waiting_for_fresh_objective_target" or area_blocked or route_phase) and "blocked" or nil,
        movementReceipt=route_receipt,routeGiveUp=o.lastRouteGiveUp,
        reason=reason=="waiting_for_objective_candidates" and "no_observed_living_targets_in_objective_area" or
            reason=="waiting_for_fresh_objective_target" and "selected_target_unavailable" or
            area_blocked and "leader_outside_authorized_objective_area" or route_phase}
end

local function body_input(frame,obs,out,other_task,task_active)
    local r=state.bodyInput
    if not r or r.phase~="requested" or frame.input.kind~="encounter" or not obs or
       frame.input.observationSequence~=state.sequence then return end
    if r.sessionId~=frame.session_id or r.sessionId~=obs.sessionId or r.selfGuid~=obs.selfGuid or r.visitId~=obs.visitId then
        r.phase="scope_changed";return
    end
    local nav,own=obs.navigation or {},out.encounterOwnership
    local self=(obs.players or {})[r.selfGuid]
    local ground,hold=state.rangedGround,state.rangedHold
    -- Older task callers only supplied a display status.
    if task_active==nil then local ph=out.task and out.task.phase; task_active=out.task and out.task.id and ph~="complete" and ph~="blocked" and ph~="canceled" and ph~="superseded" and ph~="travel_refused" end
    if not own or own.visitId~=r.visitId or own.observationSequence~=state.sequence or obs.hostOwned~=true or
       nav.bodyMovementSupported~=true or nav.motionUnconfirmed or (nav.movementOwner or {}).active or
       not self or self.combatKnown~=true or self.inCombat or (obs.recovery or {}).active or
       (obs.interaction or {}).owner and obs.interaction.owner~="" or #frame.pending~=0 or state.settledAt==state.sequence or
       ground and (ground.operation or ground.uncertain or ground.awaiting) or hold and (hold.operation or hold.uncertain) or
       task_active or
       out.action or out.actionRequestId or out.focusGuid or out.portalCatchup or other_task or (out.consumable or {}).hold then
        r.phase="not_selected_busy";return
    end
    r.phase,r.sequence="selected",state.sequence
    out.followFormation=nil
    out.actionRequestId="move_body:"..r.id
    out.action={capability="move_body",sessionId=r.sessionId,selfGuid=r.selfGuid,visitId=r.visitId,
                observationSequence=r.sequence,sequenceId=r.sequence,bearingRadians=r.bearingRadians,durationMs=r.durationMs,
                jump=r.jump==true,landing=r.landing}
end

local function script_owns_pull(bs,p)
    return bs and p and bs.id==p.id and bs.visitId==p.visitId and bs.bossGuid==p.targetGuid and
        bs.commandSequence~=nil and bs.commandSequence==p.commandSequence
end
local check_patrol_window
local function on_event(event,current)
    if event.receipt and terminal[event.receipt.outcome] then state.settledAt = state.sequence end
    if event.receipt then
        local payload, outcome = event.receipt.payload or {}, event.receipt.outcome
        local function approach_receipt(row)
            if not row or not row.approachRequestId then return end
            local scope=row.approachScope
            if type(scope)=="table" and payload.capability=="approach_target" and payload.policy_request_id==row.approachRequestId and
               payload.target_guid==scope.targetGuid and payload.visit_id==scope.visitId and payload.self_guid==scope.selfGuid or
               row.approachActionId and row.approachActionId==event.receipt.action_id then
                row.approachActionId=event.receipt.action_id
                row.approachUnknown=outcome=="unknown" or payload.reconciliationRequired==true
                if terminal[outcome] and not row.approachUnknown then row.approachRequestId=nil end
            end
        end
        for _,row in ipairs(state.requests) do approach_receipt(row) end
        approach_receipt(state.stopping)
        if payload.capability=="query_creature_template" and outcome=="not_dispatched" and
           payload.transport_written==false and (payload.phase=="creature_not_observed" or payload.retryFreshObservation==true) then
            for _, row in ipairs(state.requests) do
                if row.templateRequest and row.templateRequest==payload.policy_request_id and row.boundGuid==payload.target_guid then
                    row.templateRetry=true
                    if later_revision(payload.worldObservationRevision,row.templateRevision) then row.templateRevision=payload.worldObservationRevision end
                end
            end
        end
        local banish=state.banishCast
        if banish and not banish.observedOnly and payload.capability=="cast_spell" and guid(event.receipt.action_id) and
           (not banish.actionId or banish.actionId==event.receipt.action_id) and
           (payload.policy_request_id==banish.request or not payload.policy_request_id and banish.actionId==event.receipt.action_id) and
           (payload.target_guid==banish.target and payload.spell_id==banish.spell or
            outcome=="not_dispatched" and payload.admissionRejected and payload.transport_written==false) then
            banish.actionId,banish.outcome=event.receipt.action_id,outcome
            banish.refused=(outcome=="failed" or outcome=="not_dispatched") and not payload.reconciliationRequired
        end
        observe_newer_melee_start(event.receipt)
        local w=state.meleeWithdrawal
        if w and payload.capability=="melee_stop" and w.requestId and guid(event.receipt.action_id) and
           (w.actionId==event.receipt.action_id or payload.policy_request_id==w.requestId or
            not w.actionId and payload.expected_start_revision==w.revision and payload.target_guid==w.targetGuid and
            payload.visit_id==w.visitId and payload.self_guid==w.selfGuid and payload.enabled==false) then
            w.actionId=event.receipt.action_id
            w.receipts=w.receipts or {}
            if #w.receipts<6 then w.receipts[#w.receipts+1]=event.receipt end
            if w.phase=="pressed" then
                if outcome=="unknown" or payload.reconciliationRequired==true then
                    w.phase="withdrawal_unknown"
                elseif (outcome=="not_dispatched" or outcome=="failed") and payload.transport_written~=true and
                       payload.transport_outcome_unknown~=true then
                    -- Nothing was written. A later press is a new operation.
                    w.actionId,w.requestId=nil,nil
                    w.phase=(w.presses or 0)<MELEE_WITHDRAWAL_PRESSES and "due" or "withdrawal_refused"
                elseif terminal[outcome] then
                    w.phase=type(payload.phase)=="string" and payload.phase or outcome
                end
            end
        end
        local o=state.priorLead and state.priorLead.operation and state.priorLead or state.leadObjective
        local op=o and o.operation
        if op and payload.capability==op.kind and guid(event.receipt.action_id) and
           (not op.actionId or op.actionId==event.receipt.action_id) and
           (payload.policy_request_id==op.id or not payload.policy_request_id and op.actionId==event.receipt.action_id) and
           (payload.target_guid==o.selected and (not op.spell or op.kind~="cast_spell" or payload.spell_id==op.spell) or
            outcome=="not_dispatched" and payload.admissionRejected and payload.transport_written==false) then
            op.actionId=event.receipt.action_id
            o.lastReceipt=event.receipt
            if outcome=="unknown" and op.kind=="approach_target" then op.unknown=event.receipt end
            if op.kind=="melee_start" and outcome=="unknown" and unconfirmed_melee_start(event.receipt) then
                -- The UNKNOWN START stays in the withdrawal's custody; never replayed.
                owe_melee_withdrawal(o,op,event.receipt)
            end
            if o.pullSpellId and op.kind=="approach_target" and not payload.grpc_status and not payload.reconciliationRequired and
               outcome=="settled_unverified" and
               (payload.phase=="transport_written" and payload.transport_written==true or
                known_unwritten_position_check(event.receipt)) then
                o.rangedAim={from=op.from,to=op.to}
            end
            if terminal[outcome] and not payload.reconciliationRequired and not
               (o.pullSpellId and op.kind=="approach_target" and outcome=="settled_unverified" and payload.grpc_status) then
                if outcome=="confirmed" or outcome=="settled_unverified" and payload.transport_written==true and
                   payload.phase~="outcome_unconfirmed_no_retry" and payload.phase~="transport_unconfirmed_no_retry" then
                    if op.kind=="approach_target" then
                        o.approach=o.selected
                        if o.positionCheck then o.positionCheck.superseded=true end
                        if o.meleeStart then o.positionedSwing=o.meleeStart.action_id end
                    elseif op.kind=="melee_start" and outcome=="confirmed" then
                        o.meleeStart=event.receipt
                        o.firstMeleeStart=o.firstMeleeStart or event.receipt
                        o.positionedSwing=nil
                    end
                    o.operation=nil
                elseif op.kind=="approach_target" and outcome=="settled_unverified" and
                       payload.phase=="movement_checkpoint_pending" and payload.native_movement_phase=="approaching" and
                       payload.transport_written==false and not payload.grpc_status and
                       not payload.transport_outcome_unknown and not payload.correlation_ambiguous then
                    -- This call observed an ongoing prior stride without a
                    -- new write. Continue on fresh observations; it proves no
                    -- arrival, aim endpoint, swing or physical effect.
                    o.approach=o.selected
                    o.operation=nil
                elseif op.kind=="approach_target" and outcome=="settled_unverified" and
                       payload.phase=="approach_ready_no_write" and payload.transport_written==false and
                       not payload.grpc_status and not payload.transport_outcome_unknown and not payload.correlation_ambiguous then
                    -- The actuator found the body stationary and already in
                    -- range, so it wrote nothing. Proceed to the swing.
                    o.approach=o.selected
                    if o.positionCheck then o.positionCheck.superseded=true end
                    if o.meleeStart then o.positionedSwing=o.meleeStart.action_id end
                    o.operation=nil
                elseif op.kind=="approach_target" and type(op.approach)=="table" and known_unwritten_position_check(event.receipt) then
                    -- A no-packet native range/LOS check has no later effect receipt.
                    -- Keep its outcome; only fresh exact readiness may authorize a different action.
                    o.positionCheck={target=o.selected,request=op.approach,receipt=event.receipt,swing=o.meleeStart and o.meleeStart.action_id,
                        bodyPose=op.bodyPose,targetPose=op.targetPose,rangeUnavailable=op.rangeUnavailable}
                    if o.meleeStart then o.positionedSwing=o.meleeStart.action_id end
                    o.operation=nil
                elseif op.kind=="melee_start" and unconfirmed_melee_start(event.receipt) then
                    owe_melee_withdrawal(o,op,event.receipt)
                elseif outcome=="not_dispatched" or outcome=="failed" then
                    continue_refused_pull(o,op,event.receipt)
                end
            end
        else
            -- A late result for an already settled UNKNOWN approach is kept
            -- with that historical record, never applied to a newer press.
            for _,lead in ipairs({state.leadObjective or false,state.priorLead or false}) do
                for _,row in ipairs(lead and lead.unknownApproach or {}) do
                    if row.actionId==event.receipt.action_id and #(row.late or {})<4 then
                        row.late=row.late or {};row.late[#row.late+1]=event.receipt
                    end
                end
            end
        end
        local cast=state.pushCast
        if cast and payload.capability=="cast_spell" and guid(event.receipt.action_id) and
           (not cast.actionId or cast.actionId==event.receipt.action_id) and
           (payload.policy_request_id==cast.request or not payload.policy_request_id and cast.actionId==event.receipt.action_id) and
           (payload.spell_id==cast.spell or outcome=="not_dispatched" and payload.admissionRejected and payload.transport_written==false) then
            cast.actionId=event.receipt.action_id
            cast.resolved=outcome=="confirmed" or outcome=="not_dispatched" and payload.transport_written==false or
                outcome=="failed" and payload.phase=="server_rejected_no_replay" or
                terminal[outcome] and (payload.server_cast_go==true or payload.phase=="channel_ended_effect_unverified")
        end
        local r=state.bodyInput
        if r and r.sequence and payload.capability=="move_body" and payload.policy_request_id=="move_body:"..r.id and
           guid(event.receipt.action_id) and (not r.receipt or r.receipt.action_id==event.receipt.action_id) and
           (payload.self_guid==r.selfGuid and payload.visit_id==r.visitId and payload.sequence_id==r.sequence or
            outcome=="not_dispatched" and payload.admissionRejected==true and payload.transport_written==false) then
            r.receipt,r.phase=event.receipt,outcome
            r.unresolved=not terminal[outcome] or payload.reconciliationRequired==true or
                outcome=="settled_unverified" and payload.transport_written~=true
        end
        if state.stopping and payload.capability=="stop_movement" and payload.target_guid==state.stopping.targetGuid and
           (outcome=="failed" or outcome=="not_dispatched") then state.stopping.sent=nil end
        if outcome == "failed" or outcome == "not_dispatched" then
            for _, row in ipairs(state.requests) do
                if payload.capability == "cast_self" and payload.spell_id == row.stealthPending then row.stealthPending = nil end
                if payload.capability == row.technique and payload.target_guid == row.boundGuid and
                   payload.spell_id == row.controlPending then row.controlPending = nil end
                -- [FIX 2] The server rejected control on this exact target (for
                -- example an immune boss). A rejection is an observed fact about the
                -- target, not a standing order to retry: remember it so automatic
                -- selection does not press the same spell at the same target again
                -- this visit.
                if outcome == "failed" and payload.capability == row.technique and
                   payload.target_guid == row.boundGuid then
                    state.controlRefused[payload.target_guid] = true
                end
            end
        end
    end
    local ground=state.rangedGround
    if ground and ground.operation and event.receipt then
        local receipt,p=event.receipt,event.receipt.payload or {}
        local op=ground.operation
        -- The Session harness validates receipt session/action reservation;
        -- generic spell payloads intentionally have no self/visit fields.
        if guid(receipt.action_id) and (not op.actionId or op.actionId==receipt.action_id) and
           (op.kind=="move_body" and p.capability=="move_body" and p.self_guid==ground.selfGuid and p.visit_id==ground.visitId and p.sequence_id==op.sequence or
            op.kind=="cast_spell" and p.capability=="cast_spell" and p.target_guid==op.target and p.spell_id==op.spell) then
            op.actionId=receipt.action_id
            if receipt.outcome=="unknown" then ground.uncertain=true
            elseif terminal[receipt.outcome] then
                ground.operation=nil
                ground.lastPhase,ground.lastDetail=p.phase,type(p.detail)=="string" and #p.detail>0 and p.detail or p.grpc_message or p.error
                if op.kind=="cast_spell" then
                    if receipt.outcome=="failed" or receipt.outcome=="not_dispatched" then ground.castRefused={key=ground.key,target=op.target,spell=op.spell} end
                elseif p.transport_written==true and p.phase=="body_input_written" then
                    ground.awaiting=op;ground.observedSequence=op.sequence
                else
                    -- A refused ray is not a reason to resend it every tick.
                    -- Falling/STOP-only outcomes are not horizontal progress.
                    ground.blocked[op.heading]=true
                    if p.phase=="body_settled_written" and p.transport_written==true then ground.observedSequence=op.sequence
                    elseif p.phase~="local_physics_refused" then ground.refused=ground.positionKey end
                end
            end
        end
    end
    local hold=state.rangedHold
    if hold and hold.operation and event.receipt then
        local receipt,p=event.receipt,event.receipt.payload or {}
        if p.capability=="movement_owner" and p.owner==hold.owner and p.mode==hold.operation.mode then
            if receipt.outcome=="confirmed" then
                local result=p.result or {}
                local body=hold.operation.mode=="release" and result or result.state
                if body and body.sessionId==hold.sessionId and body.selfGuid==hold.selfGuid then
                    if hold.operation.mode=="release" then hold.released=true;hold.token=nil
                    elseif type(result.token)=="string" and #result.token>0 and (body.movementOwner or {}).active==true and body.movementOwner.owner==hold.owner then hold.token=result.token
                    else hold.uncertain=true end
                else hold.uncertain=true end
                hold.operation=nil
            elseif receipt.outcome=="not_dispatched" or receipt.outcome=="failed" then
                hold.operation=nil;hold.refusal=p.error or receipt.outcome
            elseif receipt.outcome=="settled_unverified" or receipt.outcome=="unknown" then
                hold.operation=nil;hold.uncertain=true
            end
        end
    end
    if event.kind == "encounter_observation" then
        state.sequence=event.sequence
        local obs=event.value or {}
        check_patrol_window(obs)
        if state.leadObjective and state.leadObjective.ended=="pull_refused" and not state.leadObjective.operation then
            continue_refused_pull(state.leadObjective,nil,state.leadObjective.lastReceipt)
        end
        settle_unknown_approach(state.leadObjective,obs)
        settle_unknown_approach(state.priorLead,obs)
        settle_saved_ready_approach(state.leadObjective)
        settle_saved_unconfirmed_melee(state.leadObjective)
        settle_saved_unconfirmed_melee(state.priorLead)
        if state.leadObjective and not state.leadObjective.ended then
            observe_objective(state.leadObjective,obs)
            observe_refused_ranged_lane(state.leadObjective,obs)
        end
        if state.session and type(obs.sessionId)=="string" and #obs.sessionId>0 and state.session~=obs.sessionId or
           state.selfGuid and guid(obs.selfGuid) and state.selfGuid~=obs.selfGuid or
           state.pull and state.pull.visitId and guid(obs.visitId) and state.pull.visitId~=obs.visitId then
            retire_pull("body_or_visit_changed")
        end
        local self=(obs.players or {})[obs.selfGuid]
        state.canStartPush=obs.mapId==230 and self and self.present and self.aliveKnown and self.alive and
            not (obs.navigation or {}).independent or nil
        if not lyceum_push(obs) or self and self.aliveKnown and not self.alive then state.lyceumPush=nil end
        if self and self.aliveKnown==true and self.alive==false then retire_pull("body_dead") end
        -- Missing identity is unknown, not evidence that an owned producer
        -- moved to another body/visit. Keep its last positive scope.
        if type(obs.sessionId)=="string" and #obs.sessionId>0 then state.session=obs.sessionId end
        if guid(obs.visitId) then state.visitId=obs.visitId end
        if guid(obs.selfGuid) then state.selfGuid=obs.selfGuid end
        if type(obs.mapId)=="number" then state.mapId=obs.mapId end
    end
    if event.kind ~= "command" or type(event.value) ~= "table" then return true end
    local value = event.value
    if value.task=="engage" and value.expectedCommandSequence~=nil and (value.cancel==true or value.enabled==false) then
        if state.pull and value.id==state.pull.id and guid(value.expectedCommandSequence) and
           value.expectedCommandSequence==state.pull.commandSequence and value.sessionId==state.pull.sessionId and
           value.selfGuid==state.pull.selfGuid and value.visitId==state.pull.visitId then retire_pull("canceled") end
        return true
    end
    local objective=state.leadObjective
    if value.task=="lead_objective" then
        if not valid_objective(value) or not state.session or value.sessionId~=state.session or value.selfGuid~=state.selfGuid or
           value.visitId~=state.visitId or value.mapId~=state.mapId then return true end
        state.leadSeen=state.leadSeen or {}
        if state.leadSeen[value.id] then return true end
        state.leadSeen[value.id]=true
        if objective and objective.operation then
            objective.ended=objective.ended or "superseded"
            state.priorLead=objective
        end
        state.leadObjective={id=value.id,sessionId=value.sessionId,selfGuid=value.selfGuid,visitId=value.visitId,mapId=value.mapId,
            groupGuid=value.groupGuid,anchor=value.anchor,radiusYards=value.radiusYards,entries=value.entries,
            minHealthPercent=value.minHealthPercent,minManaPercent=value.minManaPercent,
            pullSpellId=value.pullSpellId,pullMinRangeYards=value.pullMinRangeYards,observed={},defeated={},requestedAt=state.sequence}
        local group=current and (current.party or {}).group
        if group and group.known then state.leadObjective.ended=objective_scope(state.leadObjective,current)
        else state.leadObjective.ended="leader_observation_unavailable" end
        return true
    end
    if objective and not objective.ended and type(value.task)=="string" and
       (value.task~="cancel_task" or value.id==objective.id) then
        objective.ended=value.task=="cancel_task" and "canceled" or "superseded"
    end
    if value.task=="lyceum_push" then
        if state.session and state.mapId==230 and guid(value.selfGuid) and value.selfGuid==state.selfGuid and
           guid(value.visitId) and value.visitId==state.visitId and type(value.enabled)=="boolean" then
            if value.enabled and state.canStartPush then
                state.lyceumPush=state.lyceumPush or {sessionId=state.session,selfGuid=value.selfGuid,visitId=value.visitId}
            elseif not value.enabled then state.lyceumPush=nil end
        end
        return true
    end
    if value.task=="move_body" then
        if not valid_body_input(value) or value.selfGuid~=state.selfGuid or value.visitId~=state.visitId or not state.session then return true end
        state.bodyInputSeen=state.bodyInputSeen or {}
        if state.bodyInputSeen[value.id] then return true end
        state.bodyInputSeen[value.id]=true
        local prev=state.bodyInput
        if prev and (prev.phase=="selected" or prev.unresolved) then return true end
        state.bodyInput={id=value.id,sessionId=state.session,selfGuid=value.selfGuid,visitId=value.visitId,
            bearingRadians=value.bearingRadians,durationMs=value.durationMs,jump=value.jump or nil,landing=value.landing,phase="requested"}
        return true
    end
    if state.bodyInput and state.bodyInput.phase=="requested" then state.bodyInput.phase="superseded" end
    if value.task == "ranged_only" then
        if type(value.id)~="string" or #value.id==0 or #value.id>80 then return true end
        if value.cancel==true or value.enabled==false then
            for _,prior in ipairs(encounter_priors and encounter_priors.rules or {}) do
                if value.id==prior.id and state.session and guid(state.selfGuid) and guid(state.visitId) and state.mapId==prior.mapId then
                    state.rangedPrior={id=value.id,sessionId=state.session,selfGuid=state.selfGuid,mapId=state.mapId,visitId=state.visitId,cancelled=true}
                end
            end
            if state.rangedOnly and state.rangedOnly.id==value.id then state.rangedOnly=nil end
            if state.rangedPending and state.rangedPending.id==value.id then state.rangedPending=nil end
            state.rangedStatus={id=value.id,applied=true,active=false,phase="cancelled"}
        else
            local fields={"creatureEntry","mapId","minRangeYards","maxRangeYards","clearanceYards","durationMs"}
            for _,key in ipairs(fields) do
                local n=value[key]
                if type(n)~="number" or n~=n or n<=-math.huge or n>=math.huge then
                    state.rangedStatus={id=value.id,applied=false,active=false,phase="invalid_directive"};return true
                end
            end
            if not guid(value.visitId) or value.creatureEntry<1 or value.creatureEntry>4294967295 or value.creatureEntry%1~=0 or
               value.mapId<0 or value.mapId>4294967295 or value.mapId%1~=0 or value.durationMs<=0 or
               value.minRangeYards<=0 or value.clearanceYards<0 or value.maxRangeYards-value.minRangeYards<=2*value.clearanceYards then
                state.rangedStatus={id=value.id,applied=false,active=false,phase="invalid_directive"};return true
            end
            local next={id=value.id,visitId=value.visitId,origin="explicit"}
            for _,key in ipairs(fields) do next[key]=value[key] end
            local same=state.rangedOnly and state.rangedOnly.id==next.id and state.rangedOnly.visitId==next.visitId
            if same then for _,key in ipairs(fields) do if state.rangedOnly[key]~=next[key] then same=false end end end
            if not same then state.rangedPending=next end
        end
    elseif value.task == "boss_script" then
        local id=type(value.id)=="string" and #value.id>0 and #value.id<=80 and value.id or nil
        if value.cancel==true or value.enabled==false then
            local bs=state.bossScript
            if bs and bs.id==id and bs.active then
                bs.active,bs.phase=false,"cancelled"
                if script_owns_pull(bs,state.pull) then retire_pull("canceled") end
            end
        elseif id and boss_scripts[value.script] and guid(state.visitId) then
            if script_owns_pull(state.bossScript,state.pull) then retire_pull("superseded") end
            state.bossScript={id=id,script=value.script,visitId=state.visitId,commandSequence=event.sequence,active=true,phase="waiting_for_boss_observation"}
        elseif not (state.bossScript and state.bossScript.active) then
            state.bossScript={id=id or "invalid",active=false,phase="invalid_boss_script"}
        end
    elseif value.task == "engage" then
        if value.enabled==false or value.cancel==true then retire_pull("canceled")
        elseif guid(value.targetGuid) then
            retire_pull("superseded")
            state.pull={targetGuid=value.targetGuid,visitId=state.visitId,pull=value.pull==true,force=value.force==true or nil,
                id=type(value.id)=="string" and #value.id>0 and #value.id<=80 and value.id or nil,
                commandSequence=event.sequence,sessionId=state.session,selfGuid=state.selfGuid}
        end
    elseif value.task == "control" then
        if value.cancel == true or value.enabled == false then
            if value.auto == true and value.technique~="banish" then state.autoPolymorph = false end
            cancel(value,true); return true
        end
        local banish=value.technique=="banish"
        local control_policy=classes.control(value.technique)
        if not control_policy then return true end
        local target = selector(value)
        if not target or value.spellId ~= nil and not spell_id(value.spellId) then return true end
        local group=current and (current.party or {}).group
        if banish and (not group or not group.known or not group.inGroup or
           not guid(group.groupGuid) or not guid(group.leaderGuid) or not guid(current.visitId) or
           not guid(current.selfGuid) or type(current.sessionId)~="string" or #current.sessionId==0 or
           value.spellId and not banish_ranks[value.spellId]) then return true end
        if value.auto == true and not banish then state.autoPolymorph = true end
        local row = {technique=value.technique, targetGuid=target.targetGuid, mark=target.mark, auto=target.auto, spellId=value.spellId,
                     behind=value.behind == nil and control_policy.behind==true or value.behind == true,
                     maintain=value.maintain ~= false}
        row.id = type(value.id) == "string" and #value.id > 0 and #value.id <= 80 and value.id or request_id(row)
        if banish then
            row.groupGuid,row.leaderGuid=group.groupGuid,group.leaderGuid
            row.sessionId,row.selfGuid,row.visitId=current.sessionId,current.selfGuid,current.visitId
        end
        -- Retried legacy prepare/commit calls are the same goal. Preserve
        -- pending Stealth/CC custody across duplicates and policy reload.
        for _,prior in ipairs(state.requests) do
            if prior.id==row.id and prior.technique==row.technique and prior.targetGuid==row.targetGuid and
               prior.mark==row.mark and prior.auto==row.auto and prior.spellId==row.spellId and prior.behind==row.behind then
                prior.maintain=row.maintain
                return true
            end
        end
        cancel({id="automatic:polymorph"})
        cancel({id=row.id})
        if #state.requests < 8 then state.requests[#state.requests+1] = row end
    elseif value.task == "cancel_control" then
        if not value.targetGuid and not value.mark then state.autoPolymorph = false end
        cancel(value,true)
    elseif value.task == "focus" then
        if value.cancel == true then state.focus = nil else state.focus = selector(value) or state.focus end
    elseif value.task == "kill_order" then
        local order = value.order or value.killOrder
        if value.cancel == true then state.killOrder = nil
        elseif type(order) == "table" and #order > 0 and #order <= 32 then
            local copied = {}
            for _, target in ipairs(order) do
                if not guid(target) and not icons[target] then return true end
                copied[#copied+1] = target
            end
            state.killOrder = copied
        end
    end
    return true
end

local function marked_target(obs, mark)
    local party = obs.party or {}
    local group, marks = party.group or {}, party.raidTargets or {}
    if group.known ~= true or group.inGroup ~= true or not guid(group.groupGuid) or
       marks.complete ~= true or marks.groupGuid ~= group.groupGuid then return end
    for _, row in ipairs(marks.marks or {}) do
        if row.icon == icons[mark] then return guid(row.targetGuid) end
    end
end

local function resolve(obs, selected)
    return selected and (selected.targetGuid or marked_target(obs, selected.mark))
end

local function alive(row)
    return row and row.present == true and row.aliveKnown == true and row.alive == true
end

local function observed_control(obs, request)
    for _, aura in ipairs(obs.protectedAuras or {}) do
        if aura.targetGuid == request.boundGuid and aura.capability == request.technique and
           (aura.durationKnown ~= true or type(aura.remainingMs) == "number" and aura.remainingMs > 0) then return true end
    end
    return false
end

local function banish_secondary(obs,row,selected)
    local group=(obs.party or {}).group or {}
    local id=selected or row.boundGuid
    local target=(obs.targets or {})[id]
    if not alive(target) or not target.engaged or
       id==obs.observedOwnerFocus or id==obs.activeMeleeTargetGuid or row.visitId~=obs.visitId or
       not group.known or not group.inGroup or group.groupGuid~=row.groupGuid or group.leaderGuid~=row.leaderGuid then return false end
    local players=obs.players or {}
    local member,leader
    for _,m in ipairs(group.members or {}) do
        local p=players[m.guid]
        if p and p.selectedTargetGuid==id and (m.guid==group.leaderGuid or m.guid==(obs.navigation or {}).ownerGuid or
           math.floor((m.roles or 0)/2)%2==1 or math.floor((m.flags or 0)/2)%2==1) then return false end
        if m.online then
            if m.guid==obs.selfGuid then member=true end
            if m.guid==group.leaderGuid then leader=alive(p) and p.mapKnown and p.mapId==obs.mapId end
        end
    end
    return member and leader
end

-- "Can this creature take this control at all?" from the generated creature
-- catalog (type and mechanic immunities for every stock creature) plus the
-- body's own observed template. Returns the refusal reason, or false. An
-- unknown creature, or a host composed without the catalog, refuses nothing.
local creature_control = encounter_creature_control
local function control_refused(technique,target)
    if not creature_control or type(target)~="table" then return false end
    local ok,reason=creature_control.can(technique,target.entry,target.template)
    return ok==false and (reason or "ineligible") or false
end

local function banishable(target)
    local kind=target and target.template and target.template.creatureType
    return kind==3 or kind==4
end

local function refresh(obs)
    -- [FIX 2] A rejected target is only "do not retry this visit". Scope the
    -- refusal memory to the current visit so it cannot leak into the next fight.
    if state.controlRefusedVisit ~= obs.visitId then state.controlRefused, state.controlRefusedVisit = {}, obs.visitId end
    local cast=state.banishCast
    if banish_here(cast,obs) then
        local target=(obs.targets or {})[cast.target]
        local aura=banish_aura(target)
        if observed_dead(target) then state.banishCast=nil
        elseif aura and aura.casterGuid==obs.selfGuid and aura.spellId==cast.spell and
           later_revision(target.visibleAuras.revision,cast.revision or cast.before) then
            cast.slot,cast.revision=aura.slot or 0,target.visibleAuras.revision
        elseif not aura and banish_cleared(target and target.visibleAuras,cast.slot,cast.revision) then
            state.banishCast=nil
        end
    end
    -- A received owned aura can predate this policy's cast record. Keep that
    -- observation in the same single-Banish custody until positive retirement;
    -- missing/stale snapshots cannot authorize a second cast.
    if (not banish_here(state.banishCast,obs) or state.banishCast.refused and state.banishCast.slot==nil) and
       type(obs.sessionId)=="string" and #obs.sessionId>0 and
       guid(obs.selfGuid) and guid(obs.visitId) then
        for target,npc in pairs(obs.targets or {}) do
            local aura=banish_aura(npc)
            if guid(target) and not observed_dead(npc) and aura and aura.casterGuid==obs.selfGuid then
                state.banishCast={observedOnly=true,sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
                    target=target,spell=aura.spellId,slot=aura.slot or 0,revision=npc.visibleAuras.revision}
                break
            end
        end
    end
    local requests = {}
    for _, row in ipairs(state.requests) do
        local retire = false
        if not row.boundGuid and guid(obs.visitId) and (row.technique~="banish" or banish_here(row,obs)) then
            row.boundGuid = resolve(obs, row)
            if row.boundGuid then row.visitId = obs.visitId end
        end
        local target = row.visitId == obs.visitId and (obs.targets or {})[row.boundGuid]
        local dead = observed_dead(target)
        if row.auto and (dead or row.visitId ~= obs.visitId) then
            -- Retire only a request genuinely bound to a dead target or a different
            -- visit. An unbound shell whose visit is not yet set is awaiting
            -- selection and must survive to propose its approach or cast.
            local stale = dead or (row.visitId ~= nil and row.visitId ~= obs.visitId)
            row.boundGuid,row.controlPending,row.stealthPending = nil,nil,nil
            row.auraSlot,row.auraRevision=nil,nil
            -- Banish's visit binds the opt-in even while no add is selected.
            if row.technique~="banish" then row.visitId=nil; if stale then retire=true end end
            target=nil
            dead = false
        end
        if row.technique=="banish" then
            local aura=banish_aura(target)
            if aura then row.auraSlot,row.auraRevision=aura.slot or 0,target.visibleAuras.revision
            elseif banish_cleared(target and target.visibleAuras,row.auraSlot,row.auraRevision) then row.auraSlot,row.auraRevision=nil,nil end
            row.controlActive=aura~=nil and (aura.remainingMs==nil or aura.remainingMs>0)
        else row.controlActive = row.visitId == obs.visitId and observed_control(obs, row) or false end
        if row.controlActive then row.controlPending = nil end
        -- [FIX 1] Automatic crowd control is a transient combat artifact. When the
        -- caster is definitively out of combat and the request holds no effect, cast
        -- or approach custody, retire it rather than carrying a stale request between
        -- encounters. An approach that still owes its STOP is never retired here.
        if row.auto and row.technique~="banish" and guid(row.boundGuid) and not row.controlActive and not row.controlPending and
           not row.stealthPending and self_out_of_combat(obs) and
           (not row.approachRequestId or row.approachScope and row.approachScope.visitId ~= obs.visitId) then
            retire = true
        end
        local unused_default=lyceum_push(obs) and row.id=="automatic:polymorph" and
            not row.controlActive and not row.controlPending and not row.stealthPending
        local group=(obs.party or {}).group
        local replaced=row.technique=="banish" and (not banish_here(row,obs) or group and group.known and
            (not group.inGroup or group.groupGuid~=row.groupGuid or group.leaderGuid~=row.leaderGuid))
        if not retire and not dead and not unused_default and not replaced and
           not (row.controlActive and row.maintain == false) then requests[#requests+1] = row end
    end
    state.requests = requests
end


-- Joel: never start a new pull while the party is hurt, drinking or dead.
-- A requested pull of a creature that has not engaged the party waits until
-- every group member is present, alive, out of combat and topped up.
local pull_ready_health,pull_ready_mana=90,90
local function pull_unready(obs)
    local group=(obs.party or {}).group or {}
    local members=group.known==true and group.inGroup==true and group.members or {{guid=obs.selfGuid}}
    local waiting={}
    for _,m in ipairs(members) do
        local p=(obs.players or {})[m.guid]
        local why
        if m.online==false then why=nil
        -- Unobserved members and members elsewhere are unknown, not unready.
        elseif not p or p.present~=true or m.guid~=obs.selfGuid and p.mapKnown==true and p.mapId~=obs.mapId then why=nil
        elseif p.aliveKnown==true and p.alive~=true then why="member_dead"
        elseif p.combatKnown==true and p.inCombat==true then why="member_in_combat"
        elseif p.healthKnown==true and (p.maxHealth or 0)>0 and (p.health or 0)*100<p.maxHealth*pull_ready_health then why="member_low_health"
        elseif p.powerKnown==true and (p.powerType or 0)==0 and (p.maxPower or 0)>0 and (p.power or 0)*100<p.maxPower*pull_ready_mana then why="member_low_mana" end
        if why then waiting[m.guid]=why end
    end
    if next(waiting) then return {reason="party_not_ready",members=waiting} end
end

-- Boss pull scripts: named, data-only encounter plans that a captain loads on
-- demand with {task="boss_script",id=...,script=...}. Lua watches the boss's
-- observed position and issues the ordinary engage only at the scripted moment
-- and only when the whole party is ready. Add further bosses as entries.
local function boss_script_status(bs)
    return bs and {id=bs.id,script=bs.script,phase=bs.phase,active=bs.active==true,bossGuid=bs.bossGuid,
        distanceToApex=bs.distanceToApex,waitAnchor=bs.script and boss_scripts[bs.script] and boss_scripts[bs.script].waitAnchor,
        unready=bs.unready}
end
local function anchor_absent(obs,def)
    local a=def.waitAnchor
    if not a then return end
    local r=def.anchorYards or 8
    local function away(p)
        return type(p.x)~="number" or type(p.y)~="number" or type(p.z)~="number" or
            (p.x-a.x)^2+(p.y-a.y)^2>r*r or math.abs(p.z-a.z)>(def.anchorFloorYards or 6)
    end
    local self=(obs.players or {})[obs.selfGuid]
    if not self or away(self) then return obs.selfGuid or "self" end
    local group=(obs.party or {}).group or {}
    for _,m in ipairs(group.inGroup==true and group.members or {}) do
        local p=m.online~=false and m.guid~=obs.selfGuid and (obs.players or {})[m.guid]
        -- Unobserved members are unknown; an observed member elsewhere is away.
        if p and p.present==true and (p.mapKnown~=true or p.mapId==obs.mapId) and away(p) then return m.guid end
    end
end
-- A patrol can leave the apex before the next approach step. The script
-- owns only its exact command, and stops steering once combat takes over.
local function at_apex(n,def)
    return n and n.positionKnown and not n.positionInferred and n.mapKnown and n.mapId==def.mapId and
        type(n.x)=="number" and type(n.y)=="number" and type(n.z)=="number" and
        math.abs(n.z-def.waitAnchor.z)<= (def.anchorFloorYards or 6) and
        (n.x-def.apex.x)^2+(n.y-def.apex.y)^2<=def.triggerYards^2
end
local function fresh_patrol(n,def)
    local age=n and tonumber(n.positionAgeMs)
    return alive(n) and n.positionKnown and not n.positionInferred and n.mapKnown and n.mapId==def.mapId and
        age and age>=0 and age<=def.maxPositionAgeMs and type(n.x)=="number" and
        type(n.y)=="number" and type(n.z)=="number"
end
-- Keep identity separate from permission to approach. A delayed first
-- sighting can identify the escort, but cannot replace a previous one.
local function remember_escort(obs,bs,def)
    if not bs.team or bs.escort then return end
    for id,n in pairs(obs.targets or {}) do
        for _,entry in ipairs(def.escortEntries or {}) do
            if n.entry==entry and alive(n) then
                if bs.escort or not guid(id) or n.guid~=id then bs.escort="ambiguous";return end
                bs.escort=id
            end
        end
    end
end
local function script_escort(obs,bs,def)
    -- Only the named companion of this scripted pull. Proximity alone
    -- never releases another creature, even inside the melee ring.
    local boss=obs.targets[bs.bossGuid]
    if not fresh_patrol(boss,def) or not at_apex(boss,def) or boss.protected or not boss.attackable or
       boss.guid~=bs.bossGuid or not boss.factionTemplateHostileToSelf then return end
    local match
    for id,n in pairs(obs.targets) do
        for _,entry in ipairs(def.escortEntries or {}) do
            if n.entry==entry and alive(n) then
                if match or not guid(id) or n.guid~=id or not fresh_patrol(n,def) or n.player or
                   n.protected or n.engaged or not n.attackable or not n.factionTemplateHostileToSelf or
                   math.abs(n.z-boss.z)>5 or (n.x-boss.x)^2+(n.y-boss.y)^2>12^2 then return end
                match=id
            end
        end
    end
    return match
end
local function script_team(obs)
    local group=(obs.party or {}).group or {}
    if not obs.hostOwned or not group.known or not group.inGroup or group.leaderGuid~=obs.selfGuid or
       not guid(group.groupGuid) then return end
    local ids,seen={},{}
    for _,m in ipairs(group.members or {}) do
        local u=(obs.players or {})[m.guid]
        if not m.online or not guid(m.guid) or seen[m.guid] or not alive(u) or not u.mapKnown or
           u.mapId~=obs.mapId or not u.positionKnown or u.positionInferred then return end
        seen[m.guid]=true
        local i=#ids+1
        while i>1 and ids[i-1]>m.guid do ids[i]=ids[i-1];i=i-1 end
        ids[i]=m.guid
    end
    if not seen[obs.selfGuid] then return end
    local key=group.groupGuid
    for _,id in ipairs(ids) do key=key..":"..id end
    return key
end
check_patrol_window=function(obs)
    local bs,p=state.bossScript,state.pull
    if not bs or not bs.active or bs.phase~="pulled" or not script_owns_pull(bs,p) then return end
    local def=boss_scripts[bs.script]
    local boss=(obs.targets or {})[bs.bossGuid]
    if not def then return end
    local duplicate=false
    for id,n in pairs(obs.targets or {}) do
        if id~=bs.bossGuid and n.entry==def.entry and alive(n) then duplicate=true;break end
    end
    if duplicate then
        retire_pull("ambiguous_boss")
        bs.active,bs.phase=false,"ambiguous_boss"
        return
    end
    if boss and boss.engaged and boss.entry==def.entry then return end
    if p.sessionId~=obs.sessionId or p.selfGuid~=obs.selfGuid or p.visitId~=obs.visitId or obs.mapId~=def.mapId or
       not alive(boss) or boss.entry~=def.entry or not at_apex(boss,def) or boss.protected or not boss.attackable or
       bs.team and script_team(obs)~=bs.team then
        retire_pull("patrol_left_window")
        bs.active,bs.phase=false,"patrol_left_window"
    else
        remember_escort(obs,bs,def)
    end
end
local function boss_script_step(obs,in_combat)
    local bs=state.bossScript
    if not bs or bs.active~=true then return end
    local def=boss_scripts[bs.script]
    if not def or bs.visitId~=obs.visitId or obs.mapId~=def.mapId then
        bs.active,bs.phase=false,"body_or_visit_changed";return
    end
    if bs.phase=="pulled" then
        local pull=state.pull
        if not script_owns_pull(bs,pull) then
            bs.active=false
            bs.phase=state.lastEngage and state.lastEngage.id==bs.id and state.lastEngage.phase or "pull_ended"
        else
            check_patrol_window(obs)
        end
        return
    end
    local found
    for id,npc in pairs(obs.targets or {}) do
        if npc.entry==def.entry and alive(npc) then
            if found then bs.phase="ambiguous_boss";return end
            found=id
        end
    end
    local npc=found and obs.targets[found]
    bs.unready=nil
    if not npc then bs.phase="waiting_for_boss_observation";return end
    bs.bossGuid=found
    if npc.engaged==true then bs.active,bs.phase=false,"boss_engaged_outside_script";return end
    local age=tonumber(npc.positionAgeMs)
    if npc.positionKnown==false or type(npc.x)~="number" or type(npc.y)~="number" or not age or age>def.maxPositionAgeMs then
        bs.phase="waiting_for_fresh_position";return
    end
    -- The pull is only safe from the wait anchor: the tank and every observed
    -- member must be standing there, or the party chases the boss into packs.
    local away=anchor_absent(obs,def)
    if away then bs.phase,bs.awayGuid=("waiting_at_anchor"),away;return end
    bs.awayGuid=nil
    local dx,dy=npc.x-def.apex.x,npc.y-def.apex.y
    bs.distanceToApex=math.floor(math.sqrt(dx*dx+dy*dy)+.5)
    if not at_apex(npc,def) then bs.phase="waiting_for_patrol_apex";return end
    local unready=in_combat and {reason="party_in_combat"} or pull_unready(obs)
    if unready then bs.phase,bs.unready="party_not_ready",unready;return end
    retire_pull("superseded")
    state.pull={targetGuid=found,visitId=obs.visitId,pull=true,id=bs.id,commandSequence=bs.commandSequence,
        sessionId=state.session,selfGuid=state.selfGuid}
    bs.phase="pulled"
    bs.team=script_team(obs)
    remember_escort(obs,bs,def)
end
local function queue_intent(obs,frame,in_combat)
    refresh(obs)
    local out = {killOrder={}, controlTargets={}}
    for _, target in ipairs(state.killOrder or {}) do
        local resolved = guid(target) or marked_target(obs, target)
        if resolved then out.killOrder[#out.killOrder+1] = resolved end
    end
    boss_script_step(obs,in_combat)
    out.bossScript=boss_script_status(state.bossScript)
    if state.pull then
        local pull=state.pull
        pull.visitId=pull.visitId or obs.visitId
        local npc=(obs.targets or {})[pull.targetGuid]
        if pull.visitId~=obs.visitId or npc and npc.present==true and npc.aliveKnown==true and npc.alive==false then
            retire_pull(pull.visitId~=obs.visitId and "body_or_visit_changed" or "complete")
        elseif alive(npc) and npc.mapKnown==true and npc.mapId==obs.mapId then
            local unready=not in_combat and npc.engaged~=true and pull.force~=true and pull_unready(obs)
            local bs=state.bossScript
            if bs and bs.active and bs.phase=="pulled" and script_owns_pull(bs,pull) and not npc.engaged and not unready then
                local def=boss_scripts[bs.script]
                if in_combat or not fresh_patrol(npc,def) then unready={reason="stale_patrol"}
                elseif bs.escort then
                    if bs.escort==script_escort(obs,bs,def) then out.scriptEscort=bs.escort
                    else unready={reason="escort_changed"} end
                end
            end
            if unready then out.pullHeldForReadiness=unready
            else
                out.pullGuid=pull.targetGuid
                if pull.pull==true then out.explicitPullGuid=pull.targetGuid;out.explicitPullForced=pull.force==true or nil end
            end
        end
    end
    out.focusGuid = out.pullGuid or resolve(obs, state.focus)
    for _, row in ipairs(state.requests) do
        if guid(row.boundGuid) and row.visitId == obs.visitId and
           (row.technique~="banish" or banish_secondary(obs,row) and banishable((obs.targets or {})[row.boundGuid])) then
            -- [FIX 2] A bound but idle control request must not reserve its target
            -- out of the damage queue. Only an observed effect, a cast in flight, or
            -- an approach that still owes custody protects the target; a rejected or
            -- abandoned request must never stop the mage attacking.
            if row.technique=="banish" or row.controlActive or row.controlPending or
               (row.approachRequestId and row.approachScope and row.approachScope.visitId==obs.visitId and
                row.approachScope.targetGuid==row.boundGuid) then
                out.controlTargets[row.boundGuid] = true
            end
        end
    end
    local o=state.leadObjective
    if o and frame then
        out.objectiveCombat=in_combat
        local id=o.selected
        local npc=id and (obs.targets or {})[id]
        -- The realm can confirm START before the first swing. Maintain this
        -- target while its attack is active or the actuator is positively idle.
        local swing=o.issued and confirmed_swing(o)
        local pursuing=swing and obs.meleeKnown==true and (obs.activeMeleeTargetGuid==id or npc and npc.meleeReady==true)
        if id and state.sequence~=o.selectedAt and not o.defeated[id] and (not o.issued or pursuing) and not out.pullGuid and
           alive(npc) and npc.entry==o.observed[id] and
           npc.attackable and not npc.protected and not out.controlTargets[id] and inside_objective(o,npc) and
           (not encounter_priors or encounter_priors.admission(obs,id)) then
            local waiting=objective_wait(o,frame,obs,in_combat)
            if not waiting then
                out.pullGuid,out.objectivePull=id,id
                local _,moved=current_position_check(o,obs)
                out.recheckMeleeStart=moved or swing and obs.activeMeleeTargetGuid~=id and o.positionedSwing~=swing.action_id
            elseif waiting=="waiting_for_action_receipt" and o.operation and swing and not in_combat and
                   obs.activeMeleeTargetGuid==id then
                out.holdObjectiveSwing=id
            end
        end
    end
    return out
end

local function highest_spell(obs, capability, exact)
    local best
    for key, row in pairs(obs.spells or {}) do
        local id = spell_id(tonumber(key))
        local ready = row.ready == true and 2 or row.available == true and 1 or 0
        local matches=row.capability==capability or capability=="banish" and banish_ranks[id] and
            row.capability=="generic" and row.metadataKnown and row.familyId==710 and row.available
        if id and (not exact or id == exact) and row.known == true and matches and
           (not best or ready > best.ready or ready == best.ready and
            ((row.rank or 0) > (best.row.rank or 0) or row.rank == best.row.rank and id < best.id)) then
            best = {id=id,row=row,ready=ready}
        end
    end
    return best
end

local function action(obs, frame, capability, target, spell)
    return {capability=capability, sessionId=obs.sessionId, selfGuid=obs.selfGuid,
        targetGuid=target, spellId=spell, visitId=obs.visitId, observationSequence=frame.input.observationSequence}
end

local function movement_ready(obs, target, range, behind)
    local moved = obs.targetMovement or {}
    return moved.targetGuid == target and moved.visitId == obs.visitId and moved.rangeYards == range and
           moved.requireLos == true and (moved.behind == true) == behind and moved.ready == true
end

local function distance(self, target)
    if self.positionKnown ~= true or target.positionKnown ~= true then return end
    local x, y, z = (self.x or 0)-(target.x or 0), (self.y or 0)-(target.y or 0), (self.z or 0)-(target.z or 0)
    return math.sqrt(x*x+y*y+z*z)
end

local function automatic_target(obs, request, focusGuid)
    if not tactics then return end
    local self = (obs.players or {})[obs.selfGuid]
    if not alive(self) then return end
    if request.technique=="banish" and not (classes.for_player(self) and (classes.for_player(self).controls or {}).banish) then return end
    local spell = highest_spell(obs, request.technique, request.spellId)
    if not spell or spell.ready == 0 then return end
    local focused,observed,targets = {},{},{}
    for _, target in ipairs({focusGuid or "",obs.observedOwnerFocus or "",obs.activeMeleeTargetGuid or ""}) do
        if guid(target) then focused[target] = true end
    end
    for _, aura in ipairs(obs.protectedAuras or {}) do
        if aura.durationKnown ~= true or (tonumber(aura.remainingMs) or 0) > 0 then
            observed[aura.targetGuid] = {active=true,casterGuid=aura.casterGuid,technique=aura.capability}
        end
    end
    for key, target in pairs(obs.targets or {}) do
        local attack = (obs.engagement or {})[key] or {}
        local separation = distance(self,target)
        -- A protected focus still counts as a threat, not a CC candidate.
        local eligible=(request.technique~="banish" or banish_secondary(obs,request,key)==true and banishable(target)) and
            not control_refused(request.technique,target)
        targets[key] = {present=target.present,aliveKnown=target.aliveKnown,alive=target.alive,
            attackable=target.attackable and (not target.healthKnown or (tonumber(target.health) or 0) > 0),controlEligible=eligible,
            attackVictimKnown=target.engaged == true and guid(attack.victimGuid) ~= nil,
            attackVictimGuid=attack.victimGuid,attackAgeMs=tonumber(attack.ageMs) or 0,
            healthPercent=target.healthKnown == true and (target.maxHealth or 0) > 0 and (tonumber(target.health) or 0)*100/target.maxHealth or nil,
            inRange=target.mapKnown == true and target.mapId == obs.mapId and separation ~= nil and
                    separation >= (spell.row.minRange or 0) and separation <= (spell.row.maxRange or 0)}
        if target.protected == true then observed[key] = observed[key] or {active=true} end
        local aura=request.technique=="banish" and banish_aura(target)
        if aura and not observed_dead(target) then observed[key]={active=true,casterGuid=aura.casterGuid,technique="banish"} end
    end
    local control_policy=classes.control(request.technique)
    if control_policy and control_policy.choose_target then
        return control_policy.choose_target(self,targets,focused,observed,obs.targets,{guid=guid,alive=alive})
    end
    local result = tactics.decide({kind="automatic_control",casterGuid=obs.selfGuid,inCombat=true,
        party=obs.party,players=obs.players,mapId=obs.mapId,focusGuid=focusGuid,focusTargets=focused,controlObserved=observed,targets=targets,
        attemptedTargets=state.controlRefused,
        preferredGuid=request.boundGuid,capabilities={{guid=obs.selfGuid,technique=request.technique,ready=true}}})
    return result.control and result.control.targetGuid
end

local function control_action(obs, frame, focusGuid, planned_control, allow_action)
    ranged_control_proposal=nil
    proposed_banish=nil
    explicit_control_proposal=nil
    refresh(obs)
    local function owned_approach(request)
        local target,visit,requestId=request.boundGuid or request.targetGuid,request.visitId,request.approachRequestId
        local scope=request.approachScope
        if type(requestId)~="string" or type(scope)~="table" or scope.sessionId~=obs.sessionId or scope.selfGuid~=obs.selfGuid or
           scope.visitId~=obs.visitId or visit~=scope.visitId or target~=scope.targetGuid then return false end
        if request.approachUnknown then return true end
        for _,row in ipairs(frame.retainedUnknownActions or {}) do
            local a=row.action or {}
            if a.capability=="approach_target" and a.targetGuid==target and a.visitId==visit and a.requestId==requestId and
               row.custody~="expired_unverified" then
                request.approachUnknown,request.approachActionId=true,row.action_id
                return true
            end
        end
        return false
    end
    local function control_move(request,proposal)
        if proposal and proposal.capability=="approach_target" then
            proposal.requestId="control:"..request.id..":"..frame.input.observationSequence
            request.approachRequestId=proposal.requestId
            request.approachScope={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,targetGuid=request.boundGuid}
            request.approachUnknown,request.approachActionId=nil,nil
        end
        if proposal and not request.auto then explicit_control_proposal=proposal end
        return proposal
    end
    local stop=state.stopping
    if stop then
        if owned_approach(stop) then
            return nil,{pending=true,phase="waiting_for_control_stop",targetGuid=stop.targetGuid}
        end
        local self=(obs.players or {})[obs.selfGuid]
        local moved=obs.targetMovement or {}
        if obs.visitId~=stop.visitId or (obs.navigation or {}).motionUnconfirmed~=true and
           (self and self.movementKnown==true and self.moving~=true or
            moved.targetGuid==stop.targetGuid and moved.visitId==stop.visitId and moved.phase=="stopped" and moved.ready==true) then state.stopping=nil
        elseif obs.sessionId==frame.session_id and #frame.pending==0 and
               state.settledAt~=frame.input.observationSequence and not stop.sent then
            stop.sent=true
            local request=action(obs,frame,"stop_movement",stop.targetGuid)
            request.rangeYards=0
            return request,{pending=true,phase="stopping_cancelled_control",targetGuid=stop.targetGuid}
        else return nil,{pending=true,phase="waiting_for_control_stop",targetGuid=stop.targetGuid} end
    end
    if planned_control then cancel({id="automatic:polymorph"}) end
    if not planned_control and not lyceum_push(obs) and #state.requests == 0 and state.autoPolymorph ~= false and classes.control("polymorph") and classes.control("polymorph").automatic==true and highest_spell(obs,"polymorph") then
        local automatic = {id="automatic:polymorph",technique="polymorph",auto=true,maintain=true,behind=false}
        local target = automatic_target(obs,automatic,focusGuid)
        if target then
            automatic.boundGuid,automatic.visitId = target,obs.visitId
            state.requests[1] = automatic
        end
    end
    for _, request in ipairs(state.requests) do
        if request.auto and #frame.pending == 0 and not owned_approach(request) and
           not request.controlActive and not request.controlPending and not request.stealthPending and
           not (request.technique=="banish" and banish_custody(obs,request)) then
            local target = automatic_target(obs,request,focusGuid)
            if target then request.boundGuid,request.visitId = target,obs.visitId
            else
                -- A prior automatic choice is not a standing explicit order.
                -- Keep actual effect/cast/reservation custody above, but do not
                -- approach or cast at an add that is no longer eligible.
                request.boundGuid=nil
                if request.technique~="banish" then request.visitId=nil end
            end
        end
    end
    local first = state.requests[1]
    if not first then return end
    local status = {pending=true, requestId=first.id, technique=first.technique,
                    targetGuid=first.boundGuid, phase="waiting_for_target"}
    if owned_approach(first) then
        status.phase="waiting_for_control_action_receipt"
        return nil,status
    end
    if #frame.pending ~= 0 or state.settledAt == frame.input.observationSequence then return nil,status end
    local self = (obs.players or {})[obs.selfGuid]
    if obs.sessionId ~= frame.session_id or not guid(obs.visitId) or not alive(self) or
       frame.input.observationSequence ~= state.sequence or
       self.mapKnown ~= true or self.mapId ~= obs.mapId or
       obs.hostOwned ~= true and obs.hostRequested ~= true then return nil,status end
    if obs.targetProtectionOverflow == true then status.phase = "waiting_for_protection_observations"; return nil,status end
    for _, request in ipairs(state.requests) do
        local target = (obs.targets or {})[request.boundGuid]
        local spell = highest_spell(obs, request.technique, request.spellId)
        if request.controlActive then
            status = {pending=true,requestId=request.id,technique=request.technique,
                      targetGuid=request.boundGuid,phase="control_observed"}
        elseif request.boundGuid and request.boundGuid == focusGuid then status.phase = "waiting_for_focus_change"
        elseif request.visitId ~= obs.visitId then status.phase = "waiting_for_visit"
        elseif request.technique=="banish" and (not banish_secondary(obs,request) or not alive((obs.targets or {})[focusGuid]) or
               not obs.targets[focusGuid].engaged or target.protected or not classes.for_player(self) or not (classes.for_player(self).controls or {}).banish) then
            status.phase="waiting_for_secondary"
        elseif request.technique=="banish" and (request.auraSlot~=nil or banish_custody(obs,request)) then
            status.phase=state.banishCast and state.banishCast.refused and "control_cast_refused" or "waiting_for_control_aura"
        elseif request.technique=="banish" and not banishable(target) then
            status.phase = target.template and "ineligible_creature_type" or "waiting_for_creature_template"
            if not request.auto and not target.template and obs.hostCreatureTemplateQuerySupported==true and guid(obs.worldObservationRevision) and spell and target.attackable and
               target.mapKnown and target.mapId==obs.mapId and spell_id(target.entry) and
               (not request.templateRequest or request.templateRetry and later_revision(obs.worldObservationRevision,request.templateRevision)) then
                local query=action(obs,frame,"query_creature_template",request.boundGuid)
                query.entry=target.entry
                if not allow_action or allow_action(query) then
                    proposed_banish={action=query,query=request,revision=obs.worldObservationRevision}
                    return query,status
                end
            end
        elseif request.auto and control_refused(request.technique,target) then
            -- The automatic default never casts a control at a creature that
            -- cannot take it: a boss, the wrong creature type, or one immune
            -- to that mechanic. An explicit order is cast as asked below; only
            -- the game server refuses a player's direct request.
            status.phase="target_cannot_be_controlled"
            status.reason=control_refused(request.technique,target)
        elseif state.rangedOnly and target and target.entry==state.rangedOnly.creatureEntry and
            (request.technique=="sap" or obs.hostTargetRangeBandSupported~=true) then status.phase="waiting_for_ranged_scope"
        elseif alive(target) and target.mapKnown == true and target.mapId == obs.mapId and target.attackable == true and spell then
            status = {pending=true, requestId=request.id, technique=request.technique,
                      targetGuid=request.boundGuid, phase="waiting_for_spell"}
            -- The catalog's opinion rides along so the reply can say the
            -- ordered cast is expected to fail.
            status.expectedRefusal=control_refused(request.technique,target) or nil
            if request.technique == "sap" then
                if self.combatKnown ~= true or self.inCombat == true or target.unitFlagsKnown ~= true or
                   math.floor((target.unitFlags or 0)/524288)%2 == 1 then return nil,status end
                local stealth = highest_spell(obs, "stealth")
                if not stealth then return nil,status end
                if stealth.row.selfAuraActive ~= true then
                    status.phase = "preparing_stealth"
                    if request.stealthPending then status.phase = "waiting_for_stealth_aura"; return nil,status end
                    if stealth.row.available == true and stealth.row.ready ~= true then
                        status.phase = "stopping_for_stealth"
                        local stop = action(obs,frame,"stop_movement",request.boundGuid)
                        stop.rangeYards = 0
                        return stop,status
                    end
                    if stealth.row.ready == true and stealth.row.selfCastSupported == true then
                        local active = guid(obs.activeMeleeTargetGuid)
                        if active then return action(obs,frame,"melee_stop",active),status end
                        local cast=action(obs,frame,"cast_self",obs.selfGuid,stealth.id)
                        if state.rangedOnly then ranged_control_proposal={request=request,key="stealthPending",prior=request.stealthPending,action=cast} end
                        request.stealthPending = stealth.id
                        return cast,status
                    end
                    return nil,status
                end
                local completed_stealth = request.stealthPending
                request.stealthPending = nil
                if request.auto and completed_stealth then
                    -- The observed aura resolves preparation, not the old
                    -- target's current eligibility. Recheck before moving.
                    status.phase = "rechecking_automatic_target"
                    return nil,status
                end
            end
            if request.controlPending then status.phase = "waiting_for_control_aura"; return nil,status end
            local range = spell.row.maxRange
            if type(range) ~= "number" or range <= 0 then return nil,status end
            -- Verify an approach even inside range: the movement capability
            -- observes current line of sight and stops/faces this exact target.
            local separation = distance(self,target)
            if movement then
                local options={rangeYards=range,requireLos=true,behind=request.behind == true}
                if state.rangedOnly and ranged_options then
                    if target.entry==state.rangedOnly.creatureEntry then options.rangeYards=range-state.rangedOnly.clearanceYards end
                    options=ranged_options(obs,state.rangedOnly,request.boundGuid,options)
                    if not options then status.phase="range_band_unavailable";return nil,status end
                end
                local moved = movement.decide(obs,frame.input.observationSequence,request.boundGuid,options)
                if moved.action or moved.ready ~= true then
                    status.phase = "approaching_control"
                    return control_move(request,moved.action),status
                end
            elseif self.moving == true or not separation or separation > range or
               not movement_ready(obs,request.boundGuid,range,request.behind == true) then
                status.phase = "approaching_control"
                local move = action(obs,frame,"approach_target",request.boundGuid)
                move.rangeYards,move.requireLos,move.behind = range,true,request.behind == true
                return control_move(request,move),status
            end
            if spell.row.ready == true then
                status.phase = "casting_control"
                local active = guid(obs.activeMeleeTargetGuid)
                if active then return action(obs,frame,"melee_stop",active),status end
                local cast=action(obs,frame,request.technique,request.boundGuid,spell.id)
                if request.technique=="banish" then
                    if self.movementKnown~=true or self.moving or (obs.navigation or {}).motionUnconfirmed then return nil,status end
                    cast.capability,cast.targets="cast_spell",{mask=2,objectGuid=request.boundGuid}
                    if allow_action and not allow_action(cast) then status.phase="waiting_for_task_area";return nil,status end
                    proposed_banish={action=cast,id=request.id,target=request.boundGuid,spell=spell.id,
                        sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,before=target.visibleAuras and guid(target.visibleAuras.revision)}
                    return cast,status
                end
                if not request.auto then explicit_control_proposal=cast end
                if allow_action and not allow_action(cast) then status.phase="waiting_for_task_area";return nil,status end
                if state.rangedOnly then ranged_control_proposal={request=request,key="controlPending",prior=request.controlPending,action=cast} end
                request.controlPending = spell.id
                return cast,status
            end
            return nil,status
        end
    end
    return nil,status
end

local function export_state()
    return {version=1,data=state}
end

local function valid_saved_objective(o,seen)
    return valid_objective(o) and type(seen)=="table" and seen[o.id]==true and
        type(o.observed)=="table" and type(o.defeated)=="table" and
        (o.members==nil or type(o.members)=="table") and
        (o.selected==nil or guid(o.selected) and o.observed[o.selected]) and
        (o.meleeStart==nil or type(o.meleeStart)=="table" and guid(o.meleeStart.action_id)) and
        (o.firstMeleeStart==nil or type(o.firstMeleeStart)=="table" and guid(o.firstMeleeStart.action_id)) and
        (o.positionedSwing==nil or o.meleeStart and o.positionedSwing==o.meleeStart.action_id) and
        (o.lastRejectedPull==nil or type(o.lastRejectedPull)=="table" and definite_pull_refusal(o.lastRejectedPull.receipt)) and
        (o.lastRejectedMovement==nil or type(o.lastRejectedMovement)=="table" and definite_pull_refusal(o.lastRejectedMovement.receipt)) and
        (o.lastPositionCheck==nil or type(o.lastPositionCheck)=="table" and type(o.lastPositionCheck.receipt)=="table") and
        (o.openingStarted==nil or type(o.openingStarted)=="boolean") and
        (o.unroutable==nil or type(o.unroutable)=="table" and (function()
            for id,until_seq in pairs(o.unroutable) do if not guid(id) or type(until_seq)~="number" then return false end end
            return true end)()) and
        (o.missingPick==nil or type(o.missingPick)=="table" and guid(o.missingPick.target) and
            guid(o.missingPick.sequence) and finite(o.missingPick.since) and finite(o.missingPick.count)) and
        (o.unavailableUntil==nil or type(o.unavailableUntil)=="table" and (function()
            for id,ms in pairs(o.unavailableUntil) do if not guid(id) or not finite(ms) then return false end end
            return true end)()) and
        (o.routeBlocked==nil or type(o.routeBlocked)=="table" and guid(o.routeBlocked.target) and
            type(o.routeBlocked.decisions)=="number") and
        (o.lastRouteGiveUp==nil or type(o.lastRouteGiveUp)=="table" and guid(o.lastRouteGiveUp.target)) and
        (o.rangedAim==nil or type(o.rangedAim)=="table" and ranged_endpoint(o.rangedAim.from) and ranged_endpoint(o.rangedAim.to)) and
        (o.approach==nil or guid(o.approach)) and (o.positionCheck==nil or type(o.positionCheck)=="table" and
            guid(o.positionCheck.target) and type(o.positionCheck.receipt)=="table" and type(o.positionCheck.request)=="table") and
        (o.unknownApproach==nil or type(o.unknownApproach)=="table" and #o.unknownApproach<=8 and
            (function() for _,row in ipairs(o.unknownApproach) do
                if type(row)~="table" or type(row.requestId)~="string" then return false end end return true end)()) and
        (o.operation==nil or o.selected and type(o.operation)=="table" and
            type(o.operation.id)=="string" and type(o.operation.kind)=="string")
end

local function import_state(saved)
    if saved.version ~= 1 or type(saved.data) ~= "table" or type(saved.data.requests) ~= "table" or
       #saved.data.requests > 8 then return false end
    local o,prior,seen=saved.data.leadObjective,saved.data.priorLead,saved.data.leadSeen
    if seen~=nil and type(seen)~="table" or o and not valid_saved_objective(o,seen) or
       prior and (not valid_saved_objective(prior,seen) or not prior.ended) then return false end
    local push,cast=saved.data.lyceumPush,saved.data.pushCast
    if push and (type(push)~="table" or type(push.sessionId)~="string" or
        not guid(push.selfGuid) or not guid(push.visitId)) then return false end
    if cast and (type(cast)~="table" or type(cast.request)~="string" or not spell_id(cast.spell) or
        not guid(cast.sequence) or type(cast.at)~="number" or type(cast.gcd)~="number" or
        cast.actionId and not guid(cast.actionId)) then return false end
    local body=saved.data.bodyInput
    if saved.data.bodyInputSeen~=nil and type(saved.data.bodyInputSeen)~="table" or body and
       (not valid_body_input(body) or type(body.sessionId)~="string" or type(body.phase)~="string" or
        not (saved.data.bodyInputSeen or {})[body.id] or body.sequence~=nil and not guid(body.sequence) or
        body.receipt~=nil and type(body.receipt)~="table") then return false end
    for _, row in ipairs(saved.data.requests) do
        if type(row) ~= "table" or type(row.id) ~= "string" or #row.id == 0 or #row.id > 80 or
           (row.technique ~= "polymorph" and row.technique ~= "sap" and row.technique ~= "banish") or not selector(row) or
           row.technique=="banish" and (row.auto~=nil and type(row.auto)~="boolean" or row.auto and (row.targetGuid~=nil or row.mark~=nil) or
               type(row.sessionId)~="string" or not guid(row.selfGuid) or
               not guid(row.groupGuid) or not guid(row.leaderGuid) or not guid(row.visitId) or
               row.templateRequest~=nil and (type(row.templateRequest)~="string" or #row.templateRequest>80 or
               row.templateRevision~=nil and not guid(row.templateRevision) or
               row.templateRetry~=nil and type(row.templateRetry)~="boolean")) or
           row.spellId ~= nil and not spell_id(row.spellId) or
           row.boundGuid ~= nil and (not guid(row.boundGuid) or not guid(row.visitId)) or
           row.stealthPending ~= nil and not spell_id(row.stealthPending) or
           row.controlPending ~= nil and not spell_id(row.controlPending) then return false end
    end
    local banish=saved.data.banishCast
    if banish and (type(banish)~="table" or
       banish.observedOnly~=nil and type(banish.observedOnly)~="boolean" or
       banish.observedOnly and (banish.id~=nil or banish.request~=nil or banish.actionId~=nil or
           banish.outcome~=nil or banish.refused~=nil or banish.before~=nil or banish.slot==nil) or
       not banish.observedOnly and (type(banish.id)~="string" or type(banish.request)~="string") or
       type(banish.sessionId)~="string" or not guid(banish.selfGuid) or not guid(banish.visitId) or
       not guid(banish.target) or not spell_id(banish.spell) or banish.actionId and not guid(banish.actionId) or
       banish.slot~=nil and (type(banish.slot)~="number" or banish.slot<0 or banish.slot>255 or banish.slot%1~=0 or
           not guid(banish.revision))) then return false end
    local bs=saved.data.bossScript
    if bs~=nil and (type(bs)~="table" or type(bs.id)~="string" or type(bs.phase)~="string" or type(bs.active)~="boolean" or
       bs.active and (not boss_scripts[bs.script] or not guid(bs.visitId) or not guid(bs.commandSequence))) then return false end
    if saved.data.focus ~= nil and not selector(saved.data.focus) then return false end
    for _,row in pairs({pull=saved.data.pull,lastEngage=saved.data.lastEngage}) do
        if type(row)~="table" or not guid(row.targetGuid) or row.visitId~=nil and not guid(row.visitId) or
           row.id~=nil and (type(row.id)~="string" or #row.id==0 or #row.id>80) or
           row.commandSequence~=nil and not guid(row.commandSequence) or
           row.sessionId~=nil and type(row.sessionId)~="string" or row.selfGuid~=nil and not guid(row.selfGuid) then return false end
    end
    if saved.data.killOrder ~= nil then
        if type(saved.data.killOrder) ~= "table" or #saved.data.killOrder > 32 then return false end
        for _, target in ipairs(saved.data.killOrder) do if not guid(target) and not icons[target] then return false end end
    end
    if saved.data.stopping~=nil and (type(saved.data.stopping)~="table" or
       not guid(saved.data.stopping.targetGuid) or not guid(saved.data.stopping.visitId)) then return false end
    for _,key in ipairs({"rangedOnly","rangedPending"}) do
        local row=saved.data[key]
        if row~=nil then
            if type(row)~="table" or type(row.id)~="string" or #row.id==0 or not guid(row.visitId) then return false end
            for _,field in ipairs({"creatureEntry","mapId","minRangeYards","maxRangeYards","clearanceYards","durationMs"}) do
                local n=row[field];if type(n)~="number" or n~=n or n<=-math.huge or n>=math.huge then return false end
            end
            if row.creatureEntry<1 or row.creatureEntry>4294967295 or row.creatureEntry%1~=0 or row.mapId<0 or row.mapId>4294967295 or row.mapId%1~=0 or row.minRangeYards<=0 or row.clearanceYards<0 or row.maxRangeYards-row.minRangeYards<=2*row.clearanceYards or row.durationMs<=0 then return false end
            if key=="rangedOnly" and (type(row.sessionId)~="string" or not guid(row.selfGuid) or type(row.expiresAt)~="number" or type(row.expiresUnixMs)~="number") then return false end
        end
    end
    local prior=saved.data.rangedPrior
    if prior~=nil and (type(prior)~="table" or type(prior.id)~="string" or type(prior.sessionId)~="string" or
       not guid(prior.selfGuid) or not guid(prior.visitId) or type(prior.mapId)~="number" or prior.mapId<0 or prior.mapId%1~=0 or
       prior.cancelled~=nil and type(prior.cancelled)~="boolean") then return false end
    local automatic=saved.data.rangedAutomatic
    if automatic~=nil and (type(automatic)~="table" or type(automatic.id)~="string" or type(automatic.sessionId)~="string" or
       not guid(automatic.selfGuid) or not guid(automatic.visitId) or type(automatic.sequence)~="string" or
       type(automatic.mapId)~="number" or automatic.mapId<0 or automatic.mapId>4294967295 or automatic.mapId%1~=0 or
       type(automatic.observedAt)~="number" or automatic.observedAt~=automatic.observedAt or math.abs(automatic.observedAt)==math.huge or
       type(automatic.observedUnixMs)~="number" or automatic.observedUnixMs~=automatic.observedUnixMs or math.abs(automatic.observedUnixMs)==math.huge) then return false end
    local ground=saved.data.rangedGround
    if ground~=nil and (type(ground)~="table" or type(ground.sessionId)~="string" or not guid(ground.selfGuid) or not guid(ground.visitId) or type(ground.key)~="string" or type(ground.blocked)~="table" or ground.operation~=nil and type(ground.operation)~="table" or ground.awaiting~=nil and type(ground.awaiting)~="table") then return false end
    if ground then
        local failed=ground.failedCastPose
        if failed~=nil then
            if type(failed)~="table" or not guid(failed.target) or not guid(failed.action) then return false end
            for _,k in ipairs({"x","y","z"}) do local n=failed[k];if type(n)~="number" or n~=n or math.abs(n)==math.huge then return false end end
        end
        if type(ground.id)~="string" or ground.uncertain~=nil and type(ground.uncertain)~="boolean" or ground.observedSequence~=nil and not guid(ground.observedSequence) then return false end
        local refused=ground.castRefused
        if refused~=nil and type(refused)~="string" and (type(refused)~="table" or type(refused.key)~="string" or not guid(refused.target) or not spell_id(refused.spell)) then return false end
        for k,v in pairs(ground.blocked) do if type(k)~="string" or type(v)~="boolean" then return false end end
        for _,op in pairs({operation=ground.operation,awaiting=ground.awaiting}) do
            if type(op)~="table" or not guid(op.sequence) or op.actionId~=nil and not guid(op.actionId) or (op.kind~="move_body" and op.kind~="cast_spell") then return false end
            if op.kind=="move_body" then
                if type(op.heading)~="string" then return false end
                for _,k in ipairs({"x","y","z"}) do local n=op[k];if type(n)~="number" or n~=n or n<=-math.huge or n>=math.huge then return false end end
            elseif not guid(op.target) or not spell_id(op.spell) then return false end
        end
    end
    local hold=saved.data.rangedHold
    if hold~=nil and (type(hold)~="table" or type(hold.owner)~="string" or type(hold.sessionId)~="string" or not guid(hold.selfGuid) or type(hold.untilUnixMs)~="number" or hold.token~=nil and type(hold.token)~="string" or hold.visitId~=nil and not guid(hold.visitId) or hold.mapId~=nil and (type(hold.mapId)~="number" or hold.mapId<0 or hold.mapId>4294967295 or hold.mapId%1~=0) or hold.followScope~=nil and (type(hold.followScope)~="string" or #hold.followScope==0 or #hold.followScope>512)) then return false end
    local mw=saved.data.meleeWithdrawal
    if mw~=nil and (type(mw)~="table" or type(mw.phase)~="string" or type(mw.start)~="table" or
       mw.revision~=nil and not guid(mw.revision) or mw.requestId~=nil and type(mw.requestId)~="string" or
       mw.presses~=nil and type(mw.presses)~="number") then return false end
    if saved.data.meleeWithdrawalHistory~=nil and (type(saved.data.meleeWithdrawalHistory)~="table" or
       #saved.data.meleeWithdrawalHistory>4) then return false end
    state = saved.data
    return true
end

local function ranged_stance(obs,frame)
    local now=frame.clock and frame.clock.monotonicMs
    local unix=frame.clock and frame.clock.unixMs
    if obs.sessionId~=frame.session_id or frame.input.observationSequence~=state.sequence then
        return nil,{applied=false,active=false,phase="current_scope_unavailable"}
    end
    if type(now)~="number" or type(unix)~="number" then
        local held=state.rangedOnly
        if held and (held.sessionId~=obs.sessionId or held.selfGuid~=obs.selfGuid or held.mapId~=obs.mapId or held.visitId~=obs.visitId) then held=nil end
        return held,{id=held and held.id,applied=held~=nil,active=held~=nil,phase="expiry_clock_unavailable"}
    end
    local pending=state.rangedPending
    if pending then
        state.rangedPending=nil
        if pending.mapId~=obs.mapId or pending.visitId~=obs.visitId then
            state.rangedStatus={id=pending.id,applied=false,active=false,phase="scope_mismatch",retainedActiveId=state.rangedOnly and state.rangedOnly.id}
        else
            pending.sessionId,pending.selfGuid,pending.expiresAt,pending.expiresUnixMs=obs.sessionId,obs.selfGuid,now+pending.durationMs,unix+pending.durationMs
            state.rangedOnly=pending;state.rangedStatus=nil
        end
    end
    -- Explicit orders (including legacy rows whose origin is ambiguous) remain
    -- finite overlays. Never rewrite their tuning or extend their deadline.
    local row=state.rangedOnly
    if row and (row.sessionId~=obs.sessionId or row.selfGuid~=obs.selfGuid or row.mapId~=obs.mapId or row.visitId~=obs.visitId or now>=row.expiresAt or unix>=row.expiresUnixMs) then
        state.rangedStatus={id=row.id,applied=true,active=false,phase=(now>=row.expiresAt or unix>=row.expiresUnixMs) and "expired" or "scope_ended"}
        state.rangedOnly=nil;row=nil
    end
    if row then
        return row,{id=row.id,origin=row.origin or "legacy_finite_overlay",applied=true,active=true,phase="applied",creatureEntry=row.creatureEntry,mapId=row.mapId,visitId=row.visitId,
            minRangeYards=row.minRangeYards,maxRangeYards=row.maxRangeYards,clearanceYards=row.clearanceYards,remainingMs=math.max(0,row.expiresUnixMs-unix),rejected=state.rangedStatus}
    end
    local prior,anchor,reach
    if encounter_priors and encounter_priors.caster_standoff then prior,anchor,reach=encounter_priors.caster_standoff(obs) end
    prior=prior or encounter_priors and encounter_priors.rule(obs)
    if not prior or not prior.combatStandoff and prior.automaticRange~=true then return nil,state.rangedStatus or {applied=false,active=false,phase="not_requested"} end
    local seen=state.rangedPrior
    local same=seen and seen.id==prior.id and seen.sessionId==obs.sessionId and seen.selfGuid==obs.selfGuid and seen.mapId==obs.mapId and seen.visitId==obs.visitId
    -- Retain a visible legacy cancellation as well as the new explicit marker.
    local cancelled=same and (seen.cancelled==true or seen.cancelled==nil and state.rangedStatus and state.rangedStatus.id==prior.id and state.rangedStatus.phase=="cancelled")
    if cancelled then return nil,{id=prior.id,origin="learned_prior",applied=true,active=false,phase="cancelled"} end
    local capture=state.rangedAutomatic
    if not capture or capture.id~=prior.id or capture.sessionId~=obs.sessionId or capture.selfGuid~=obs.selfGuid or capture.mapId~=obs.mapId or capture.visitId~=obs.visitId or capture.sequence~=tostring(state.sequence) then
        capture={id=prior.id,sessionId=obs.sessionId,selfGuid=obs.selfGuid,mapId=obs.mapId,visitId=obs.visitId,
            sequence=tostring(state.sequence),observedAt=now,observedUnixMs=unix}
        state.rangedAutomatic=capture
    end
    -- The learned default stands on matching observation ingress. Its duration
    -- bounds each proposed native lease, not the lifetime of learned knowledge.
    -- Committed/UNKNOWN ownership keeps its own horizon in rangedHold.
    local maximum=prior.maxRangeYards
    if prior.combatStandoff and not anchor and reach and reach>prior.minRangeYards+2*prior.clearanceYards then
        maximum=math.min(maximum,reach)
    end
    row={id=prior.id,origin="learned_prior",sessionId=obs.sessionId,selfGuid=obs.selfGuid,mapId=obs.mapId,visitId=obs.visitId,
        creatureEntry=prior.creatureEntry,combatStandoff=prior.combatStandoff,bodyStandoff=prior.bodyStandoff,anchorGuid=anchor,anchorRange=reach,
        minRangeYards=prior.minRangeYards,maxRangeYards=maximum,
        clearanceYards=prior.clearanceYards,durationMs=prior.durationMs,attackWitnessMaxAgeMs=prior.attackWitnessMaxAgeMs,
        expiresAt=capture.observedAt+prior.durationMs,expiresUnixMs=capture.observedUnixMs+prior.durationMs}
    if now>=row.expiresAt or unix>=row.expiresUnixMs then
        return nil,{id=row.id,origin="learned_prior",applied=true,active=false,phase="awaiting_fresh_prior_observation"}
    end
    return row,{id=row.id,origin="learned_prior",standing=true,applied=true,active=true,phase="applied",creatureEntry=row.creatureEntry,mapId=row.mapId,visitId=row.visitId,
        minRangeYards=row.minRangeYards,maxRangeYards=row.maxRangeYards,clearanceYards=row.clearanceYards,
        leaseBudgetMs=prior.durationMs,leaseProposalUntilUnixMs=row.expiresUnixMs}
end
local function ranged_targets(obs,row)
    local ids,nearest,nearest_distance={},nil,nil
    local self=(obs.players or {})[obs.selfGuid]
    local from=movement and movement.current_pose and movement.current_pose(self)
    local complete=true
    for id,target in pairs(obs.targets or {}) do
        if target.entry==row.creatureEntry and target.present==true and target.alive~=false and
           (not row.combatStandoff or encounter_priors.fighting_carrier(obs,id,target,row)) then
            local point=movement and movement.current_pose and movement.current_pose(target)
            if target.aliveKnown~=true or target.mapKnown~=true or target.mapId~=obs.mapId or not from or not point or
               row.combatStandoff and (target.positionInferred==true or target.positionEstimated==true) then complete=false
            else
                ids[#ids+1]=id
                local dx,dy,dz=from.x-point.x,from.y-point.y,from.z-point.z
                local d=math.sqrt(dx*dx+dy*dy+dz*dz)
                if not nearest_distance or d<nearest_distance then nearest,nearest_distance=id,d end
            end
        end
    end
    for i=2,#ids do
        local value,j=ids[i],i-1
        while j>0 and ids[j]>value do ids[j+1]=ids[j];j=j-1 end
        ids[j+1]=value
    end
    return ids,nearest,nearest_distance,complete
end
ranged_options=function(obs,row,target,options)
    if row.bodyStandoff and obs.hostTargetRangeBandSupported~=true then return options or {} end
    local ids,_,_,complete=ranged_targets(obs,row)
    if not complete then return end
    local copy={}
    for key,value in pairs(options or {}) do copy[key]=value end
    if #ids>0 then copy.clearanceTargetGuids=ids;copy.clearanceYards=row.minRangeYards+row.clearanceYards end
    if (obs.targets or {})[target] and obs.targets[target].entry==row.creatureEntry then
        copy.minRangeYards=row.minRangeYards+row.clearanceYards
        copy.rangeYards=math.min(copy.rangeYards or row.maxRangeYards,row.maxRangeYards-row.clearanceYards)
        copy.behind=false
        if copy.rangeYards<=copy.minRangeYards then return end
    end
    return copy
end
local function ranged_friendly_support(obs,action)
    if not action or (action.capability~="heal" and action.capability~="cleanse" and action.capability~="buff") then return false end
    local target=guid(action.targetGuid)
    local self=(obs.players or {})[obs.selfGuid]
    local patient=target and (obs.players or {})[target]
    local spell=(obs.spells or {})[tostring(action.spellId)]
    if not self or not patient or not spell or spell.metadataKnown~=true or spell.known~=true or
       type(spell.maxRange)~="number" or spell.maxRange<=0 then return false end
    local member=false
    for _,row in ipairs(((obs.party or {}).group or {}).members or {}) do
        if row.guid==target and row.online==true then member=true end
    end
    if not member then return false end
    for _,unit in ipairs({self,patient}) do
        if unit.present~=true or unit.aliveKnown~=true or unit.alive~=true or unit.mapKnown~=true or unit.mapId~=obs.mapId or
           unit.positionKnown~=true or unit.positionInferred==true or unit.positionEstimated==true then return false end
    end
    local dx,dy,dz=(self.x or 0)-(patient.x or 0),(self.y or 0)-(patient.y or 0),(self.z or 0)-(patient.z or 0)
    local d2=dx*dx+dy*dy+dz*dz
    return d2>=(spell.minRange or 0)^2 and d2<=spell.maxRange^2
end
-- Goal identity only, never a position witness or a movement receipt.
local function native_follow_scope(obs)
    local nav=obs.navigation or {}
    if nav.following~=true or type(obs.sessionId)~="string" or not guid(obs.selfGuid) or not guid(obs.visitId) or
       type(obs.mapId)~="number" or obs.mapId<0 or obs.mapId>4294967295 or obs.mapId%1~=0 or
       not guid(nav.ownerGuid) or not guid(nav.followRevision) then return end
    return tostring(#obs.sessionId)..":"..obs.sessionId..":"..obs.selfGuid..":"..obs.visitId..":"..
        tostring(obs.mapId)..":"..nav.ownerGuid..":"..nav.followRevision
end
local function ranged_hold(obs,frame,out,row,status,wanted,stopTarget)
    local hold=state.rangedHold
    local owner=(obs.navigation or {}).movementOwner
    local now=frame.clock and frame.clock.unixMs
    if not hold and not wanted then return false end
    if #frame.pending~=0 then status.phase="waiting_for_native_custody";out.action=nil;return true end
    if not hold then
        hold={owner="ranged:"..row.id,sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,mapId=obs.mapId,untilUnixMs=row.expiresUnixMs}
        -- Record only a new protective lease that interrupted an unowned
        -- native follow goal; never infer this from an existing owner label.
        if row.origin=="learned_prior" and type(owner)=="table" and owner.active~=true then
            hold.followScope=native_follow_scope(obs)
        end
        state.rangedHold=hold
    end
    if hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid then status.phase="movement_hold_other_body";out.action=nil;return true end
    if type(owner)~="table" or type(now)~="number" then status.phase="movement_owner_unavailable";out.action=nil;return true end
    if hold.released then state.rangedHold=nil;return false end
    if hold.uncertain then
        -- Unknown ownership is not cleared by an early inactive sample. The
        -- entire caller-selected finite lease horizon must also have ended.
        if owner.active==true or now<hold.untilUnixMs then status.phase="movement_hold_unknown";out.action=nil;return true end
        hold.uncertain=nil;hold.token=nil
    end
    if hold.operation then status.phase="waiting_for_movement_hold_receipt";out.action=nil;return true end
    if hold.token and (owner.active~=true or owner.owner~=hold.owner) then hold.token=nil end
    if wanted and hold.owner~="ranged:"..row.id then wanted=false end
    if not wanted then
        if hold.token and owner.active==true and owner.owner==hold.owner then
            local a={capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,owner=hold.owner,token=hold.token,mode="release"}
            out.action=a;ranged_hold_proposal={action=a,hold=hold};status.phase="releasing_movement_hold";return true
        end
        if owner.active==true and owner.owner==hold.owner then status.phase="waiting_for_movement_hold_expiry";out.action=nil;return true end
        state.rangedHold=nil;return false
    end
    if owner.active==true and owner.owner~=hold.owner then status.phase="movement_owned_elsewhere";out.action=nil;return true end
    if not hold.token then
        local self=(obs.players or {})[obs.selfGuid]
        if not self or self.aliveKnown~=true or self.alive~=true then
            status.phase="movement_body_unavailable";out.action=nil;return true
        end
        if self.movementKnown~=true or self.moving==true then
            local target=guid((obs.targetMovement or {}).targetGuid) or stopTarget
            out.action=target and movement and movement.stop(obs,frame.input.observationSequence,target) or nil
            status.phase="stopping_prior_movement";return true
        end
        if owner.active==true then status.phase="waiting_for_movement_hold_expiry";out.action=nil;return true end
        local remaining=math.floor(math.min(4294967295,row.expiresUnixMs-now))
        if remaining<1 then status.phase="movement_hold_deadline";out.action=nil;return true end
        local a={capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,owner=hold.owner,mode="acquire",leaseMs=remaining}
        out.action=a;ranged_hold_proposal={action=a,hold=hold,untilUnixMs=row.expiresUnixMs};status.phase="acquiring_movement_hold";return true
    end
    local self=(obs.players or {})[obs.selfGuid]
    local stopped=self and self.movementKnown==true and self.moving~=true and (obs.navigation or {}).motionUnconfirmed~=true
    if not stopped and obs.hostTargetRangeBandSupported~=true then
        local target=guid((obs.targetMovement or {}).targetGuid) or stopTarget
        out.action=target and movement and movement.stop(obs,frame.input.observationSequence,target) or nil
        status.phase="stopping_prior_movement";return true
    end
    status.movementHoldKnown=owner.active==true and owner.owner==hold.owner
    status.stationaryObserved=stopped==true
    return false
end
local function matching_body_pose(obs,self,from,body,expected)
    if not body or body.sequenceId~=expected or body.visitId~=obs.visitId or body.transportWritten~=true or
       (body.phase~="body_input_written" and body.phase~="body_settled_written") then return false end
    if self.positionEstimated~=true then return true end
    return body.positionEstimated==true and
        math.abs(from.x-(body.x or 0))<=0.0001 and math.abs(from.y-(body.y or 0))<=0.0001 and math.abs(from.z-(body.z or 0))<=0.0001
end
local function observe_ground_input(ground,obs,self,from)
    local op=ground.awaiting
    if not from or not matching_body_pose(obs,self,from,(obs.navigation or {}).bodyMovement,op.sequence) then return false end
    ground.awaiting=nil
    if (from.x-op.x)^2+(from.y-op.y)^2+(from.z-op.z)^2<0.00000001 then ground.blocked[op.heading]=true end
    return true
end
-- Preserve the role's selected rank and recipient. The body-only client can
-- measure their range here. Its ordinary native spell/LOS checks still apply.
local function body_role_target(obs,row,action)
    if not action then return end
    local cap=action.capability
    local id=guid(action.targetGuid or (action.targets or {}).objectGuid)
    local unit=id and ((obs.players or {})[id] or (obs.targets or {})[id])
    if not unit or unit.mapKnown~=true or unit.mapId~=obs.mapId or unit.aliveKnown~=true or unit.alive~=true or
       unit.positionInferred==true or unit.positionEstimated==true and id~=obs.selfGuid then return end
    local point=movement.current_pose(unit)
    if not point then return end
    local minimum,maximum=0,nil
    if cap=="approach_target" then maximum=action.rangeYards
    elseif cap=="heal" or cap=="cleanse" or cap=="buff" or cap=="offense" or cap=="polymorph" or cap=="cast_spell" then
        local rank=(obs.spells or {})[tostring(action.spellId)]
        if not rank or rank.known~=true or rank.metadataKnown~=true or rank.weaponStrike==true then return end
        minimum,maximum=rank.minRange or 0,rank.maxRange
    else return end
    if id==obs.selfGuid and cap~="approach_target" then return id,point,0,0 end
    if type(maximum)~="number" or maximum<=0 then return end
    if unit.entry==row.creatureEntry then maximum=math.min(maximum,row.maxRangeYards-row.clearanceYards) end
    return id,point,minimum,maximum
end
local function in_role_range(from,point,minimum,maximum)
    local d=(from.x-point.x)^2+(from.y-point.y)^2+(from.z-point.z)^2
    return d>=minimum^2 and d<=maximum^2
end
local function facing_away(obs,from,id,point)
    return (obs.targets or {})[id] and (point.x-from.x)*math.cos(from.o)+(point.y-from.y)*math.sin(from.o)<0
end
local function unknown_range_heal(obs,action)
    if not action or action.capability~="heal" then return false end
    local patient=(obs.players or {})[action.targetGuid]
    return patient and patient.present==true and patient.aliveKnown==true and patient.alive==true and
        patient.mapKnown==true and patient.mapId==obs.mapId and
        (patient.positionInferred==true or patient.positionEstimated==true or not movement.current_pose(patient))
end
local function unchanged_failed_pose(ground,target,from)
    local failure=movement.position_failure(target)
    if not failure then return false end
    local rejected=ground.failedCastPose
    if not rejected or rejected.target~=target or rejected.action~=failure then
        rejected={action=failure,target=target,x=from.x,y=from.y,z=from.z}
        ground.failedCastPose=rejected
    end
    return (from.x-rejected.x)^2+(from.y-rejected.y)^2+(from.z-rejected.z)^2<0.1^2
end
-- Older native clients already provide physics-checked straight body inputs.
-- Their observed speed is validated natively in [0.1,14] yards/s. Check the
-- ENTIRE worst-case ray here; the native floor/collision check may refuse it.
-- This is observed geometry, not a claim about future hazards or server arrival.
local function ranged_ground(obs,frame,sequence,out,row,status,ids,nearest,choose_spell)
    local roleAction=out.action
    out.action=nil
    status.positionReady=false
    status.positioningMode="legacy_ground_input"
    local nav=obs.navigation or {}
    local self=(obs.players or {})[obs.selfGuid]
    local from=movement and movement.current_pose and movement.current_pose(self)
    if nav.bodyMovementSupported~=true then status.phase="body_movement_unsupported";return end
    if not from or self.positionInferred==true or self.mapKnown~=true or self.mapId~=obs.mapId or nav.motionUnconfirmed==true or status.stationaryObserved~=true then
        status.phase="ground_pose_unavailable";return
    end
    local hazards,key={},row.id..":"..tostring(row.minRangeYards)..":"..tostring(row.maxRangeYards)..":"..tostring(row.clearanceYards)..":"..tostring(from.x)..":"..tostring(from.y)..":"..tostring(from.z)
    local positionKey=key
    for _,id in ipairs(ids) do
        local target=obs.targets[id]
        local point=movement.current_pose(target)
        if not point or target.positionInferred==true or target.positionEstimated==true then
            status.phase="hazard_pose_unavailable";return
        end
        hazards[#hazards+1]=point
        key=key..":"..id..":"..tostring(point.x)..":"..tostring(point.y)..":"..tostring(point.z)
    end
    local ground=state.rangedGround
    if ground and (ground.sessionId~=obs.sessionId or ground.selfGuid~=obs.selfGuid or ground.visitId~=obs.visitId or ground.id~=row.id) and (ground.operation or ground.uncertain or ground.awaiting) then
        status.phase="ground_input_prior_scope_unsettled";return
    end
    if not ground or ground.sessionId~=obs.sessionId or ground.selfGuid~=obs.selfGuid or ground.visitId~=obs.visitId or ground.id~=row.id then
        ground={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,id=row.id,key=key,positionKey=positionKey,blocked={}}
        state.rangedGround=ground
    end
    status.lastInputPhase,status.lastInputDetail=ground.lastPhase,ground.lastDetail
    if ground.uncertain then status.phase="ground_input_unknown";return end
    if ground.operation then status.phase="waiting_for_ground_input_receipt";return end
    if ground.awaiting then
        if not observe_ground_input(ground,obs,self,from) then
            status.phase="waiting_for_ground_input_observation";return
        end
        status.poseSource=self.positionEstimated==true and "client_written_pose" or "observed_pose"
    elseif self.positionEstimated==true then
        -- A first input may hand off the current stationary native self pose
        -- after our exact lease is acknowledged. This is not external inference
        -- or proof of arrival. Once any ground input exists, retain its exact
        -- sequence/visit/pose correlation instead of borrowing a new estimate.
        local hold=state.rangedHold
        local first=not ground.observedSequence and not ground.lastPhase and not ground.refused and
            not ground.castRefused and next(ground.blocked)==nil and self.guid==obs.selfGuid and
            self.movementKnown==true and self.moving==false and status.movementHoldKnown==true and
            hold and hold.sessionId==obs.sessionId and hold.selfGuid==obs.selfGuid and
            hold.mapId==obs.mapId and hold.visitId==obs.visitId and not hold.operation and not hold.uncertain and
            not hold.released and type(hold.token)=="string" and #hold.token>0
        if not first and (not ground.observedSequence or not matching_body_pose(obs,self,from,nav.bodyMovement,ground.observedSequence)) then
            status.phase="uncorrelated_estimated_pose";return
        end
        if first then status.poseSource="native_self_estimate" end
    end
    -- Collision/floor refusal is tied to OWN origin and direction. A moving
    -- enemy does not make an unchanged refused physical ray worth retrying.
    if not ground.positionKey then ground.positionKey=positionKey end
    if ground.positionKey~=positionKey then ground.positionKey,ground.blocked=positionKey,{} end
    ground.key=key
    local focus=out.focusGuid and obs.targets[out.focusGuid]
    local target=focus and focus.entry==row.creatureEntry and focus.present==true and focus.protected~=true and obs.targetProtectionOverflow~=true and focus.aliveKnown==true and focus.alive==true and focus or nil
    local targetId=target and out.focusGuid
    local point=target and movement.current_pose(target)
    local spellId=point and choose_spell and choose_spell(obs,target,{require_ready=false,require_metadata=true})
    local spell=spellId and (obs.spells or {})[tostring(spellId)]
    if spell and (spell.metadataKnown~=true or spell.weaponStrike==true or spell.capability~="offense" or type(spell.maxRange)~="number" or spell.maxRange<=row.minRangeYards+2*row.clearanceYards) then spell=nil end
    local lower=row.minRangeYards+row.clearanceYards
    local upper=spell and math.min(row.maxRangeYards-row.clearanceYards,spell.maxRange-row.clearanceYards)
    local unsafe=false
    for _,p in ipairs(hazards) do
        if (p.x-from.x)^2+(p.y-from.y)^2+(row.bodyStandoff and (p.z-from.z)^2 or 0)<lower*lower then unsafe=true end
    end
    local goalLow=lower
    local refacing,sideStep,turnRoom=false,false,false
    local anchor=row.bodyStandoff and row.anchorGuid and movement.current_pose((obs.players or {})[row.anchorGuid])
    if row.bodyStandoff and not unsafe then
        if unknown_range_heal(obs,roleAction) then
            -- Triage already selected this ally and rank. No route or patient
            -- pose is required to submit the existing stationary native heal.
            if unchanged_failed_pose(ground,roleAction.targetGuid,from) then status.phase="waiting_for_patient_position";return end
            out.action=roleAction;status.phase="stationary_role_action";return
        end
        local id,goal,minimum,maximum=body_role_target(obs,row,roleAction)
        if not goal and out.rangedSpellPosition then
            local selected=out.rangedSpellPosition
            id,goal,minimum,maximum=body_role_target(obs,row,{capability="approach_target",
                targetGuid=selected.targetGuid,rangeYards=selected.rangeYards})
            roleAction=nil
        end
        if not goal and anchor then id,goal,minimum,maximum,roleAction=row.anchorGuid,anchor,0,row.anchorRange,nil end
        if not goal then status.phase="waiting_for_role_action";return end
        if in_role_range(from,goal,minimum,maximum) then
            refacing=facing_away(obs,from,id,goal)==true
            -- The native spell owns LOS. After a definite rejection, retry
            -- from a changed settled pose after a bounded lateral step.
            sideStep=unchanged_failed_pose(ground,id,from)
            if not refacing and not sideStep then
                if roleAction and (roleAction.capability=="approach_target" or roleAction.capability=="move_body") then roleAction=nil end
                out.action=roleAction;status.phase="stationary_role_action"
                return
            end
            if refacing then
                for _,p in ipairs(hazards) do
                    if (p.x-from.x)^2+(p.y-from.y)^2+(p.z-from.z)^2<(lower+0.04)^2 then turnRoom=true end
                end
            end
        end
        -- Approach the selected patient or damage target by finite checked
        -- steps. Each candidate ray must also preserve every carrier's margin.
        point,upper,goalLow=goal,maximum,math.max(minimum,maximum-2)
    end
    local dx,dy,distance
    if ground.refused==positionKey then status.phase="ground_input_refused_at_observed_pose";return end
    if point then dx,dy=point.x-from.x,point.y-from.y;distance=math.sqrt(dx*dx+dy*dy+(point.z-from.z)^2) end
    if not row.bodyStandoff and not unsafe and not spell then status.phase="supported_ranged_option_unavailable";return end
    local facing=point and dx*math.cos(from.o)+dy*math.sin(from.o)
    if not row.bodyStandoff and not unsafe and distance and distance>=lower and distance<=upper and facing and facing>=math.sqrt(dx*dx+dy*dy)*0.98 then
        local ready=choose_spell(obs,target,{require_metadata=true})
        if ready then
            out.action={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
                spellId=ready,targets={mask=2,objectGuid=targetId}}
            status.phase="stationary_targeted_ranged_cast"
            local refused=ground.castRefused
            if refused==key or type(refused)=="table" and refused.key==key and refused.target==targetId and refused.spell==ready then out.action=nil;status.phase="ranged_cast_refused_at_observed_pose"
            else ranged_ground_proposal={action=out.action,ground=ground,operation={kind="cast_spell",sequence=sequence,target=targetId,spell=ready}} end
        else status.phase="waiting_for_ranged_spell" end
        return
    end
    -- A non-fighting stance can withdraw, but cannot choose a new pull target.
    if not unsafe and not point then status.phase="holding_ranged_only";return end
    local length=(unsafe or turnRoom or sideStep) and 3 or math.min(3,math.abs(distance-(goalLow+upper)*0.5))
    local facingOnly=refacing and not turnRoom and not sideStep or not row.bodyStandoff and not unsafe and distance>=lower and distance<=upper
    if facingOnly then length=0.014 end
    local duration=math.max(1,math.min(500,math.floor(length/14*1000)))
    local hold=state.rangedHold
    local now=frame.clock and frame.clock.unixMs
    local remaining=hold and type(hold.untilUnixMs)=="number" and type(now)=="number" and
        math.min(hold.untilUnixMs,row.expiresUnixMs)-now
    if type(remaining)~="number" or duration>=remaining then status.phase="ground_input_deadline";return end
    length=14*duration/1000
    local best,bestScore,bestExcess
    for i=0,31 do
        local angle=i*0.196349540849362
        local vx,vy=math.cos(angle),math.sin(angle)
        local ex,ey=from.x+vx*length,from.y+vy*length
        local allowed=ground.blocked[tostring(i)]~=true
        local score=0
        for _,p in ipairs(hazards) do
            local hx,hy=p.x-from.x,p.y-from.y
            local vertical=row.bodyStandoff and (p.z-from.z)^2 or 0
            local horizontal=hx*hx+hy*hy
            local initial=horizontal+vertical
            local projection=math.max(0,math.min(length,hx*vx+hy*vy))
            local closest=(hx-vx*projection)^2+(hy-vy*projection)^2+vertical
            if initial<lower*lower or turnRoom and initial<(lower+0.04)^2 then
                -- Inside: never take a first step towards ANY hazard.
                if horizontal>0 and hx*vx+hy*vy>=-math.min(0.001,math.sqrt(horizontal)*0.01) then allowed=false end
                score=score+((ex-p.x)^2+(ey-p.y)^2+vertical-initial)
            elseif initial<(lower+0.01)^2 then
                -- Relative bearings are encoded as float32 by native. Keep a
                -- strict outward component at the boundary, and a small
                -- numeric margin for rays passing a different hazard.
                if hx*vx+hy*vy>=-0.001 then allowed=false end
            elseif closest<(lower+0.01)^2 then allowed=false end
        end
        if not unsafe and not turnRoom then
            if facingOnly then score=dx*vx+dy*vy
            elseif sideStep then score=dx==0 and dy==0 and 1 or math.abs(dx*vy-dy*vx)
            else
                local after=math.sqrt((ex-point.x)^2+(ey-point.y)^2+(from.z-point.z)^2)
                score=math.abs(distance-(goalLow+upper)*0.5)-math.abs(after-(goalLow+upper)*0.5)
            end
        end
        if allowed and score>0 then
            local excess=0
            if unsafe and anchor then
                excess=math.max(0,math.sqrt((ex-anchor.x)^2+(ey-anchor.y)^2+(from.z-anchor.z)^2)-row.anchorRange)
            end
            if not best or excess<bestExcess or excess==bestExcess and score>bestScore then
                best,bestScore,bestExcess=i,score,excess
            end
        end
    end
    if not best then status.phase="no_clear_ground_input";return end
    local bearing=best*0.196349540849362-from.o
    while bearing>3.141592653589793 do bearing=bearing-6.283185307179586 end
    while bearing< -3.141592653589793 do bearing=bearing+6.283185307179586 end
    local a={capability="move_body",sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,
        sequenceId=sequence,bearingRadians=bearing,durationMs=duration,jump=false}
    out.action=a
    ranged_ground_proposal={action=a,ground=ground,operation={kind="move_body",sequence=sequence,heading=tostring(best),x=from.x,y=from.y,z=from.z}}
    status.phase=(unsafe or turnRoom) and "withdrawing_ground_input" or facingOnly and "facing_ground_input" or sideStep and "seeking_spell_los" or "approaching_ground_input"
end

-- Only the automatic default yields to explicit travel. Unknown geometry or an
-- engaged matching hazard cannot establish the harmless, distant exception.
local function ranged_travel_safe(obs,row,in_combat,attack_age_limit)
    if not row or row.origin~="learned_prior" or row.combatStandoff or in_combat then return false end
    local self=(obs.players or {})[obs.selfGuid]
    if not self or self.combatKnown~=true or self.inCombat==true or self.mapKnown~=true or
       self.mapId~=obs.mapId or self.positionKnown~=true or self.positionInferred==true then return false end
    for _,key in ipairs({"x","y","z"}) do
        local value=self[key] or 0
        if type(value)~="number" or value~=value or value==math.huge or value==-math.huge then return false end
    end
    if self.positionEstimated~=true and self.positionAgeKnown==true and type(attack_age_limit)=="number" then
        local age=tonumber(self.positionAgeMs or "0")
        if not age or age<0 or age>attack_age_limit then return false end
    end
    local ids,nearest,distance,complete=ranged_targets(obs,row)
    if not complete then return false end
    if #ids>0 and (not distance or distance<=row.minRangeYards+row.clearanceYards) then return false end
    for _,id in ipairs(ids) do
        local npc=(obs.targets or {})[id]
        if npc.positionInferred==true or npc.positionEstimated==true or npc.engaged==true or
           (obs.engagement or {})[id] then return false end
        for _,key in ipairs({"x","y","z"}) do
            local value=npc[key] or 0
            if type(value)~="number" or value~=value or value==math.huge or value==-math.huge then return false end
        end
        local attack=npc.attackObservation
        if attack and attack.victimKnown==true and guid(attack.victimGuid) then
            local age=tonumber(attack.ageMs or "0")
            local victim=(obs.players or {})[attack.victimGuid]
            local fighting=victim and victim.present==true and victim.mapKnown==true and victim.mapId==obs.mapId and
                victim.combatKnown==true and victim.inCombat==true
            -- Only native-follow handoff supplies an age limit. Rally keeps
            -- its existing conservative witness behavior.
            if fighting or type(attack_age_limit)~="number" or attack_age_limit<0 or
               not age or age-age~=0 or not (age>attack_age_limit) then return false end
        end
    end
    return true
end

local function ranged_positioning(obs,frame,sequence,out,row,status,choose_spell,task_view,directed_pull)
    out.rangedStance=status
    if not row then
        local hold,ground=state.rangedHold,state.rangedGround
        if not hold and not (ground and (ground.operation or ground.uncertain or ground.awaiting)) then return end
        -- Retire an ended stance through its own acknowledged token. The
        -- position of the body or its former target is irrelevant to release.
        local nav=obs.navigation or {}
        local self=(obs.players or {})[obs.selfGuid]
        local protected=#frame.pending~=0 or nav.motionUnconfirmed==true or
            hold and (hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid or
                hold.visitId and hold.visitId~=obs.visitId or hold.mapId and hold.mapId~=obs.mapId) or
            ground and (ground.uncertain or ground.operation or ground.awaiting and
                (ground.sessionId~=obs.sessionId or ground.selfGuid~=obs.selfGuid or ground.visitId~=obs.visitId or
                 not observe_ground_input(ground,obs,self,movement and movement.current_pose(self))))
        if protected then
            local cap=out.action and out.action.capability
            if cap~="cancel_spell" and cap~="stop_movement" and cap~="melee_stop" then out.action=nil end
            out.followFormation,out.portalCatchup=nil,nil
            status.phase="waiting_for_native_custody"
        elseif ranged_hold(obs,frame,out,nil,status,false) then
            out.followFormation,out.portalCatchup=nil,nil
        end
        return
    end
    local task=task_view and task_view.task
    if row.origin=="learned_prior" and task and task.kind=="rally_to" then
        if task_view.rangedTravelSafe then
            status.phase="yielding_to_explicit_rally"
            if #frame.pending==0 then ranged_hold(obs,frame,out,row,status,false) end
            return
        end
        -- Let the rally settle its own movement/token before the default tries
        -- to acquire. These exact proposals still commit through task custody.
        if task.pausedForEncounter and task_view.action==out.action and out.action and
           (out.action.capability=="stop_movement" or out.action.capability=="movement_owner") then return end
    end
    local ids,nearest,distance,complete=ranged_targets(obs,row)
    status.matchedTargets=#ids
    if #ids==0 and complete then if #frame.pending==0 then ranged_hold(obs,frame,out,row,status,false) end;return end
    local self=(obs.players or {})[obs.selfGuid]
    local prior=row.origin=="learned_prior" and (obs.navigation or {}).following==true and
        encounter_priors and encounter_priors.rule(obs)
    local nav,hold,ground=obs.navigation or {},state.rangedHold,state.rangedGround
    local resumed_follow=hold and hold.followScope~=nil and hold.followScope==native_follow_scope(obs)
    local follow_safe=prior and self and (self.positionEstimated~=true or resumed_follow and self.movementKnown==true) and nav.motionUnconfirmed~=true and
        ranged_travel_safe(obs,row,false,prior.attackWitnessMaxAgeMs)
    -- Native walking publishes its actually written own pose as estimated.
    -- Continuing that already active controller is not a new handoff: never
    -- release an active lease, borrow a token, or settle uncertain work here.
    local follow_continuing=prior and self and self.positionEstimated==true and self.movementKnown==true and
        type(nav.movementOwner)=="table" and nav.movementOwner.active~=true and nav.motionUnconfirmed~=true and
        #frame.pending==0 and not (hold and (hold.operation or hold.uncertain or
            hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid)) and
        not (ground and (ground.operation or ground.uncertain)) and
        ranged_travel_safe(obs,row,false,prior.attackWitnessMaxAgeMs)
    if not follow_safe and not follow_continuing then out.followFormation,out.portalCatchup=nil,nil end
    if not self or self.aliveKnown~=true or self.alive~=true then return end
    local action=out.action
    local positionFailed=row.bodyStandoff and obs.hostTargetRangeBandSupported~=true and action and movement.position_failure(action.targetGuid)
    local cleanup=action and (action.capability=="fear_break" or action.controlBreak==true or action.capability=="cancel_spell" or action.capability=="loot_close" or action.capability=="release_interaction" or action.capability=="melee_stop")
    if cleanup then return end
    if #frame.pending~=0 then status.phase="waiting_for_native_custody";return end
    local swinging=guid(obs.activeMeleeTargetGuid)
    local active=swinging and (obs.targets or {})[swinging]
    if swinging and (active and active.entry==row.creatureEntry or distance and distance<row.minRangeYards+row.clearanceYards) then
        out.action={capability="melee_stop",sessionId=obs.sessionId,selfGuid=obs.selfGuid,targetGuid=swinging,visitId=obs.visitId,observationSequence=sequence}
        status.phase="stopping_melee";return
    end
    -- Reconcile only the existing finite ownership uncertainty, not an input
    -- or ground UNKNOWN. This step performs cleanup only, never a replacement.
    if prior and #frame.pending==0 and hold and hold.uncertain and not hold.operation and
       hold.sessionId==obs.sessionId and hold.selfGuid==obs.selfGuid and
       hold.visitId==obs.visitId and hold.mapId==obs.mapId and
       type(nav.movementOwner)=="table" and nav.movementOwner.active~=true and
       nav.motionUnconfirmed~=true and type(frame.clock.unixMs)=="number" and
       frame.clock.unixMs>=hold.untilUnixMs and
       not (ground and (ground.operation or ground.uncertain)) then
        ranged_hold(obs,frame,out,row,status,false)
        out.action=nil;status.phase="finite_movement_hold_reconciled"
        return
    end
    -- A known stationary, owned lease can still permit the existing direct
    -- friendly support while unrelated ground custody remains unresolved.
    if row.origin=="learned_prior" and ground and (ground.operation or ground.uncertain) and
       hold and not hold.operation and not hold.uncertain and hold.token and
       hold.sessionId==obs.sessionId and hold.selfGuid==obs.selfGuid and
       type(nav.movementOwner)=="table" and nav.movementOwner.active==true and
       nav.movementOwner.owner==hold.owner and nav.motionUnconfirmed~=true and
       self.movementKnown==true and self.moving~=true and not positionFailed and ranged_friendly_support(obs,action) then
        out.followFormation,out.portalCatchup=nil,nil
        status.phase="stationary_friendly_support";status.positionReady=false
        return
    end
    if prior and (nav.motionUnconfirmed==true or hold and (hold.operation or hold.uncertain) or
       ground and (ground.operation or ground.uncertain)) then
        out.action,out.followFormation,out.portalCatchup=nil,nil,nil
        status.phase="waiting_for_native_follow_custody"
        return
    end
    if row.origin=="learned_prior" and not row.combatStandoff and encounter_priors and encounter_priors.positioning and
       complete and (not distance or distance>=row.minRangeYards+row.clearanceYards) and
       not encounter_priors.positioning(obs,row) then
        status.phase="passive_distant_prior";status.active=false;status.positionReady=false
        if nav.motionUnconfirmed==true or hold and (hold.operation or hold.uncertain or
           hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid or
           hold.visitId~=nil and hold.visitId~=obs.visitId or hold.mapId~=nil and hold.mapId~=obs.mapId) or
           ground and (ground.operation or ground.uncertain) then
            out.action,out.followFormation,out.portalCatchup=nil,nil,nil
            status.phase="waiting_for_passive_prior_custody";return
        end
        -- A tokenless rejected prior proposal owns no native movement. Do
        -- not let that bookkeeping starve the consumables policy's exact own
        -- lease or safe reacquisition after expiry. This retires no acquired,
        -- entered or unknown custody and performs no release; only the admitted stationary drink
        -- can pass. Near hazards/fresh attacks never enter this passive branch.
        local resting=out.consumable
        local owner=nav.movementOwner
        local drink=type(resting)=="table" and resting.hold==true and resting.action==action and action and
           action.sessionId==obs.sessionId and action.selfGuid==obs.selfGuid and type(owner)=="table" and
           (resting.phase=="using_selected_item" and action.capability=="consume" and action.kind=="drink" and
            type(action.requestId)=="string" and owner.active==true and (not hold or owner.owner~=hold.owner) and
            owner.owner=="consumable:"..action.requestId or
            resting.phase=="acquiring_rest_position" and resting.selectedKind=="drink" and
            type(resting.requestId)=="string" and action.capability=="movement_owner" and action.mode=="acquire" and
            owner.active~=true and action.owner=="consumable:"..resting.requestId)
        if hold and not hold.token and not hold.operation and not hold.uncertain and
           self.combatKnown==true and self.inCombat~=true and
           self.movementKnown==true and self.moving~=true and nav.motionUnconfirmed~=true and drink then
            state.rangedHold=nil;hold=nil
        end
        -- An expired acknowledged learned lease with a current inactive owner
        -- needs no release packet or position witness. Retire only local
        -- bookkeeping; never reconcile entered/unknown ground or ownership.
        local now=frame.clock and frame.clock.unixMs
        if hold and hold.owner=="ranged:"..row.id and
           hold.sessionId==obs.sessionId and hold.selfGuid==obs.selfGuid and
           hold.visitId==obs.visitId and hold.mapId==obs.mapId and
           not hold.operation and not hold.uncertain and
           not (ground and (ground.operation or ground.uncertain or ground.awaiting)) and
           type(owner)=="table" and owner.active==false and nav.motionUnconfirmed~=true and
           type(now)=="number" and type(hold.untilUnixMs)=="number" and now>=hold.untilUnixMs and
           self.aliveKnown==true and self.alive==true and self.movementKnown==true and self.moving==false then
            state.rangedHold=nil;hold=nil
        end
        -- Never turn an initial estimated pose into proof for releasing a
        -- previously held lease. A recorded interrupted native goal is distinct.
        if hold and not hold.released and self.positionEstimated==true and not resumed_follow then
            out.action=nil;status.phase="waiting_for_observed_prior_cleanup";return
        end
        if hold and type(nav.movementOwner)=="table" and nav.movementOwner.active==true and nav.movementOwner.owner~=hold.owner then
            out.action=nil;status.phase="movement_owned_elsewhere";return
        end
        ranged_hold(obs,frame,out,row,status,false)
        return
    end
    if follow_safe or follow_continuing then
        status.phase=follow_continuing and "continuing_native_follow_estimate" or
            self.positionEstimated==true and "resuming_native_follow_estimate" or "yielding_to_native_follow"
        if self.positionEstimated==true then status.poseSource="native_written_estimate";status.positionReady=false end
        ranged_hold(obs,frame,out,row,status,false)
        return
    end
    -- A stationary, already range-checked friendly spell needs no new movement
    -- lease merely because a matching creature is fighting elsewhere. Keep all
    -- existing custody and near-hazard withdrawal ahead of this exception.
    if row.origin=="learned_prior" and complete and distance and
       distance>=row.minRangeYards+row.clearanceYards and
       self.movementKnown==true and self.moving==false and
       nav.motionUnconfirmed~=true and type(nav.movementOwner)=="table" and
       nav.movementOwner.active~=true and not hold and
       not (ground and (ground.operation or ground.uncertain or ground.awaiting)) and
       not positionFailed and ranged_friendly_support(obs,action) then
        status.phase="stationary_friendly_support";status.positionReady=false
        return
    end
    if row.bodyStandoff and obs.hostTargetRangeBandSupported~=true and complete and distance and
       distance>=row.minRangeYards+row.clearanceYards and action and action.capability~="approach_target" and
       not hold and not (ground and (ground.operation or ground.uncertain or ground.awaiting)) and
       type(nav.movementOwner)=="table" and nav.movementOwner.active~=true and
       self.movementKnown==true and self.moving==false and self.positionEstimated~=true then
        local id,point,minimum,maximum=body_role_target(obs,row,action)
        local from=movement.current_pose(self)
        if not positionFailed and (unknown_range_heal(obs,action) or point and not facing_away(obs,from,id,point) and
           not movement.position_failure(id) and in_role_range(from,point,minimum,maximum)) then
            status.phase="stationary_role_action";status.positionReady=false;return
        end
    end
    if directed_pull then
        status.yieldingToTask=directed_pull.id
        if ranged_hold(obs,frame,out,row,status,false,nearest) then return end
        status.phase="yielded_to_directed_pull_task"
        return -- Existing exact own hold only; no token borrowing or native override.
    end
    if ranged_hold(obs,frame,out,row,status,true,nearest) then return end
    if row.combatStandoff and obs.hostTargetRangeBandSupported==true and complete and row.anchorGuid then
        local anchor=movement.current_pose((obs.players or {})[row.anchorGuid])
        local own=movement.current_pose(self)
        local range=row.anchorRange
        -- The current selected friendly rank can have a shorter reach than
        -- another learned heal. Keep the actual recipient and rank together.
        if action and action.targetGuid==row.anchorGuid and action.capability=="heal" then
            local spell=(obs.spells or {})[tostring(action.spellId)]
            if spell and type(spell.maxRange)=="number" then range=math.min(range,spell.maxRange) end
        end
        if anchor and own and (distance<row.minRangeYards+row.clearanceYards or
           (own.x-anchor.x)^2+(own.y-anchor.y)^2+(own.z-anchor.z)^2>range^2) then
            local options=ranged_options(obs,row,row.anchorGuid,{rangeYards=range,requireLos=true})
            local step=options and movement.decide(obs,sequence,row.anchorGuid,options)
            out.action=step and step.action;status.phase="positioning_for_tank";status.positionReady=false
            return
        end
    end
    if not complete then out.action=nil;status.phase="clearance_facts_unavailable";return end
    -- An acknowledged lease is not permission to keep casting inside a
    -- current moving hazard. Plan the existing outward input before the
    -- stationary-support exceptions; no cast/UNKNOWN is interrupted here.
    if complete and distance and distance<row.minRangeYards+row.clearanceYards and
       (obs.hostTargetRangeBandSupported==true or nav.bodyMovementSupported==true) then
        if obs.hostTargetRangeBandSupported~=true then
            ranged_ground(obs,frame,sequence,out,row,status,ids,nearest,choose_spell)
        else
            local options=ranged_options(obs,row,nearest,{rangeYards=row.maxRangeYards,requireLos=row.combatStandoff==true})
            local result=options and movement and movement.decide(obs,sequence,nearest,options)
            out.action=result and result.action;status.phase=result and result.phase or "withdrawal_unavailable";status.positionReady=false
        end
        if task and task.pausedForEncounter then task_view.rangedWithdrawal=out.action end
        return
    end
    if obs.hostTargetRangeBandSupported~=true then
        if row.bodyStandoff and complete then
            ranged_ground(obs,frame,sequence,out,row,status,ids,nearest,choose_spell)
            return
        end
        if action and (action.capability=="heal" or action.capability=="buff") and action.targetGuid==obs.selfGuid then return end
        if status.stationaryObserved==true and ranged_friendly_support(obs,action) then
            status.phase="stationary_friendly_support";status.positionReady=false;return
        end
        if not complete then out.action=nil;status.phase="clearance_facts_unavailable";return end
        ranged_ground(obs,frame,sequence,out,row,status,ids,nearest,choose_spell)
        if task and task.pausedForEncounter and status.phase=="withdrawing_ground_input" then
            task_view.rangedWithdrawal=out.action
        end
        return
    end
    if (obs.navigation or {}).motionUnconfirmed==true then out.action=nil;status.phase="waiting_for_native_custody";status.positionReady=false;return end
    if action and (action.capability=="heal" or action.capability=="buff") and action.targetGuid==obs.selfGuid then return end
    if not complete then out.action=nil;status.phase="clearance_facts_unavailable";return end
    if distance and distance<row.minRangeYards+row.clearanceYards then
        local options=ranged_options(obs,row,nearest,{rangeYards=row.maxRangeYards,requireLos=row.combatStandoff==true})
        local result=options and movement and movement.decide(obs,sequence,nearest,options)
        out.action=result and result.action;status.phase=result and result.phase or "withdrawal_unavailable";status.positionReady=false
        if task and task.pausedForEncounter then task_view.rangedWithdrawal=out.action end
        return
    end
    if action and action.capability=="approach_target" then
        local options=ranged_options(obs,row,action.targetGuid,action)
        if not options then out.action=nil;status.phase="range_band_unavailable";return end
        local result=movement and movement.decide(obs,sequence,action.targetGuid,options)
        out.action=result and result.action;status.positionReady=result and result.ready==true;return
    end
    local target=action and (obs.targets or {})[action.targetGuid]
    if target and target.entry==row.creatureEntry then
        if action.capability=="melee_start" or action.capability=="sap" then out.action=nil;status.phase="holding_ranged_only";return end
        if action.capability=="offense" or action.capability=="cast_spell" or action.capability=="polymorph" then
            local spell=(obs.spells or {})[tostring(action.spellId)]
            if not spell or spell.metadataKnown~=true or spell.weaponStrike==true or type(spell.maxRange)~="number" or spell.maxRange<=row.minRangeYards+2*row.clearanceYards then
                out.action=nil;status.phase="supported_ranged_option_unavailable";return
            end
            local options=ranged_options(obs,row,action.targetGuid,{rangeYards=spell.maxRange-row.clearanceYards,requireLos=true})
            local result=options and movement and movement.decide(obs,sequence,action.targetGuid,options)
            status.positionReady=result and result.ready==true
            if not status.positionReady then out.action=result and result.action;status.phase=result and result.phase or "range_band_unavailable" end
        end
    end
end

local function ranged_filter(obs,frame,sequence,out,row,status,choose_spell,task_view,directed_pull)
    local selected=out.action
    -- First reconcile the actual pose and allow a useful movement/cleanup
    -- proposal to win. A remaining movement wait cannot discard a press.
    ranged_positioning(obs,frame,sequence,out,row,status,choose_spell,task_view,directed_pull)
    local nav,hold,ground=obs.navigation or {},state.rangedHold,state.rangedGround
    local waiting=nav.motionUnconfirmed==true or hold and (hold.operation or hold.uncertain or
        hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid or hold.visitId and hold.visitId~=obs.visitId) or
        ground and (ground.operation or ground.uncertain or ground.awaiting)
    if out.action==nil and waiting and selected and spell_presses[selected.capability] and
       selected.sessionId==obs.sessionId and selected.selfGuid==obs.selfGuid then
        out.action=selected
        out.followFormation,out.portalCatchup=nil,nil
        status.selectedPressContinues=true
    end
end

-- Reuse this role's acknowledged writer and existing ground receipt ledger.
-- No lease is created/cleared/borrowed; only an otherwise idle admitted role
-- may request a small cloud offset through its same winner-only ground path.
local function cloud_point_step(obs,frame,sequence,out,row,status,points)
    local hold,ground=state.rangedHold,state.rangedGround
    local self=(obs.players or {})[obs.selfGuid]
    if not row or row.origin~="learned_prior" or not status or status.phase~="supported_ranged_option_unavailable" or
       out.action or #frame.pending~=0 or not self or
       not hold or hold.owner~="ranged:"..row.id or hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid or
       hold.visitId~=obs.visitId or hold.mapId~=obs.mapId or hold.operation or hold.uncertain or hold.released or
       type(hold.token)~="string" or #hold.token==0 or
       ground and (ground.operation or ground.uncertain or ground.awaiting or ground.sessionId~=obs.sessionId or ground.selfGuid~=obs.selfGuid or ground.visitId~=obs.visitId or ground.id~=row.id) then return false end
    local from=movement and movement.current_pose(self)
    if not from then return false end
    if self.positionEstimated==true then
        local body=(obs.navigation or {}).bodyMovement
        if not ground or not ground.observedSequence or not body or body.sequenceId~=ground.observedSequence or
           body.visitId~=obs.visitId or body.transportWritten~=true or body.positionEstimated~=true or
           (body.phase~="body_input_written" and body.phase~="body_settled_written") or
           math.abs(from.x-(body.x or 0))>.0001 or math.abs(from.y-(body.y or 0))>.0001 or math.abs(from.z-(body.z or 0))>.0001 then return false end
    end
    if not ground then
        local key=row.id..":"..tostring(from.x)..":"..tostring(from.y)..":"..tostring(from.z)
        ground={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,id=row.id,key=key,positionKey=key,blocked={}}
        state.rangedGround=ground
    end
    if ground.refused==ground.positionKey then return false end
    if not movement.adjust_cloud_points(frame,obs,sequence,out,points,row,hold) then return false end
    local a=out.action
    local heading="cloud:"..tostring(a.bearingRadians)
    if ground.blocked[heading] then out.action=nil;out.cloudAdjustment=nil;return false end
    ranged_ground_proposal={action=a,ground=ground,operation={kind="move_body",sequence=sequence,heading=heading,x=from.x,y=from.y,z=from.z}}
    status.phase="owned_cloud_point_reposition"
    return true
end

-- Read only the exact existing protective ownership; this does not acquire,
-- renew, release or settle anything. Foreign/uncertain custody is never lent.
local function movement_point_owner(obs,frame)
    local hold,ground=state.rangedHold,state.rangedGround
    local owner=(obs.navigation or {}).movementOwner
    local now=frame.clock and frame.clock.unixMs
    if ground and (ground.operation or ground.uncertain or ground.awaiting or ground.sessionId~=obs.sessionId or
       ground.selfGuid~=obs.selfGuid or ground.visitId~=obs.visitId or hold and hold.owner~="ranged:"..tostring(ground.id)) then return nil,true end
    if hold and (hold.operation or hold.uncertain) then return nil,true end
    if not hold or type(owner)~="table" or owner.active~=true or owner.owner~=hold.owner or
       hold.sessionId~=obs.sessionId or hold.selfGuid~=obs.selfGuid or hold.visitId~=obs.visitId or hold.mapId~=obs.mapId or
       hold.released or type(hold.token)~="string" or #hold.token==0 or
       type(now)~="number" or type(hold.untilUnixMs)~="number" or now>=hold.untilUnixMs then return nil end
    return {owner=hold.owner,token=hold.token}
end

local function ranged_finish(selected)
    if ranged_ground_proposal and ranged_ground_proposal.action==selected then
        ranged_ground_proposal.ground.operation=ranged_ground_proposal.operation
    end
    ranged_ground_proposal=nil
    if ranged_hold_proposal and ranged_hold_proposal.action==selected then
        if selected.mode=="acquire" then ranged_hold_proposal.hold.untilUnixMs=ranged_hold_proposal.untilUnixMs end
        ranged_hold_proposal.hold.operation={mode=selected.mode,owner=selected.owner}
    end
    ranged_hold_proposal=nil
    local proposal=ranged_control_proposal
    if proposal and proposal.action~=selected then proposal.request[proposal.key]=proposal.prior end
    ranged_control_proposal=nil
end

local function commit_banish(selected)
    local banish=proposed_banish
    proposed_banish=nil
    if banish and banish.action==selected then
        if banish.query then
            local row=banish.query
            row.templateRequest="creature-template:"..row.visitId..":"..selected.observationSequence
            row.templateRevision,row.templateRetry=banish.revision,nil
            return row.templateRequest
        end
        banish.action=nil
        banish.request="banish:"..banish.visitId..":"..selected.observationSequence
        state.banishCast=banish
        return banish.request
    end
end

return {on_event=on_event, melee_withdrawal=melee_withdrawal, export_state=export_state, import_state=import_state, banish_aura=banish_aura, commit_banish=commit_banish, body_input=body_input, objective_status=objective_status, objective_opening=objective_opening,objective_authorized=objective_authorized,patrol_first=patrol_first,patrol_area=patrol_area,
        engage_status=engage_status,
        boss_script_status=function() return boss_script_status(state.bossScript) end,
        boss_script_for=boss_script_for,
        explicit_control=function(proposed) return proposed~=nil and proposed==explicit_control_proposal end,
        lyceum_push=lyceum_push, pack_cast_available=pack_cast_available, commit_pack_cast=commit_pack_cast,
        queue_intent=queue_intent, control_action=control_action, ranged_stance=ranged_stance, ranged_options=ranged_options, ranged_travel_safe=ranged_travel_safe,ranged_filter=ranged_filter, ranged_finish=ranged_finish, cloud_point_step=cloud_point_step, movement_point_owner=movement_point_owner}
