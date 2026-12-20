-- Explicit, one-shot learned casts in the SAME encounter scheduler. The native
-- cast_spell contract validates knowledge, target layout and physical legality;
-- an automatic effect category is never required here.
-- Ground examples (substitute observed coordinates and actual learned ranks):
-- {task="cast_spell",id="flamestrike-1",spellId=2120,
--  targets={mask=64,destination={x=10,y=20,z=30}}}
-- {task="cast_spell",id="blizzard-1",spellId=10,
--  targets={mask=64,destination={x=10,y=20,z=30}}}
-- Implicit caster-centered example:
-- {task="cast_spell",id="arcane-explosion-1",spellId=1449}
-- Explicit cancellation forwards the CURRENT observed native revision:
-- {task="cancel_spell",id="cancel-blizzard-1",spellId=10,
--  expectedOperationRevision="<observed operationRevision>",channel=true}
-- Its transport receipt never settles the original channel/effect ledger.
-- The same shape accepts an unfamiliar learned uint32 ID without another Go
-- handler. Read its reflected mechanics and use its actual target contract.
-- Add requirements={stationary=true} for a ground/channel spell whose timing
-- is not in the encounter feed, or forward generic castTimeMs/channeled facts.
-- An explicit stationary=false preserves caller-selected moving casts.
-- Opt-in unit preparation: requirements={position={minRangeYards=15,maxRangeYards=25}}.
-- This requests current learned-range/LoS/facing preparation with a positive
-- minimum stand-off, not another cast attempt. Default requests still try now.
-- Preparation is finite and requires the attested range-band actuator; a
-- refusal/UNKNOWN never licenses a cast or walking closer without that floor.
local M={learning={quiet_ms=3000,stable_observations=2},preparation={lease_ms=3000,renew_below_ms=1500,position_ms=8000}}
local state={seen={}}
local proposed
local proposed_cancel
local proposed_preparation
local idleCastSequence
local encounterSequence
local function id(s) return type(s)=="string" and #s>0 and #s<=128 end
-- The host has nothing in flight only when its frame says so. pending_active
-- counts reserved and accepted actions; a retained UNKNOWN stays in
-- frame.pending and pending_total for good, and fitPendingFrame can trim the
-- rows to zero while actions are in flight. An older host without
-- pending_active is read conservatively: every row listed, nothing trimmed.
local function host_idle(frame)
    if type(frame)~="table" then return false end
    if frame.pending_active~=nil then return tostring(frame.pending_active)=="0" end
    return type(frame.pending)=="table" and next(frame.pending)==nil and frame.pending_truncated~=true and
        (frame.pending_total==nil or tostring(frame.pending_total)=="0")
end
local function uint32(n) return type(n)=="number" and n>0 and n<=4294967295 and n%1==0 end
local function copy(value)
    if type(value)~="table" then return value end
    local out={}
    for key,item in pairs(value) do out[key]=copy(item) end
    return out
end
local function number(n) return type(n)=="number" and n==n and n>-math.huge and n<math.huge end
local function positioning(value)
    if value==nil then return true end
    return type(value)=="table" and number(value.minRangeYards) and value.minRangeYards>0 and
        number(value.maxRangeYards) and value.maxRangeYards>value.minRangeYards
end
local function finish(reason,receipt)
    local task=state.current
    state.seen[task.id]=reason
    state.last={id=task.id,spellId=task.spellId,phase=reason,receipt=receipt}
    if receipt and receipt.admissionPhase then
        state.last.targets=task.targets;state.last.trajectory=task.trajectory
    end
    if task.preparation then state.releasing={id=task.id,binding=task.binding,preparation=task.preparation} end
    state.current=nil;state.error=nil
end

local function matches_spell_receipt(task,capability,r)
    local p=r.payload or {}
    if p.capability~=capability or not id(r.action_id) or task.actionId and task.actionId~=r.action_id then return false end
    if p.policy_request_id~=nil then
        if p.policy_request_id~=task.requestId then return false end
        -- Typed resolution may reject the whole request before it has a spell_id.
        if p.admissionRejected==true and p.transport_written==false and r.outcome=="not_dispatched" then return true end
    elseif not task.actionId and (task.requestId or task.cancelRequested) then
        return false
    end
    -- Subsequent native effect receipts carry the original action ID and spell.
    return p.spell_id==task.spellId
end

function M.on_event(event)
    if event.kind=="encounter_observation" and type(event.value)=="table" then
        local o=event.value
        state.observed={sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId}
        local self=(o.players or {})[o.selfGuid]
        encounterSequence=self and self.present==true and self.aliveKnown==true and self.alive==true and event.sequence or nil
    end
    local task=state.current
    local cancel=state.cancel
    if event.kind=="corpse_loot_observation" then
        -- This normal feed includes the same body's current Actions status and World channel fields.
        idleCastSequence=nil
        local o=event.value or {}
        local a,s=o.actions or {},o.self or {}
        local native=a.lastSpellOperation or {}
        if task and task.issued and o.sessionId==task.binding.sessionId and
           o.selfGuid==task.binding.selfGuid and o.visitId==task.binding.visitId and
           a.sessionId==o.sessionId and a.selfGuid==o.selfGuid and not a.castPending and
           not (native.channelStarted and not native.channelEnded) and
           (not task.preparation or not a.moving) and not a.motionUnconfirmed and s.guid==o.selfGuid and s.present==true and
           s.channelSpellKnown==true and (s.channelSpellId or 0)==0 and s.channelObjectKnown==true and
           (s.channelObjectGuid or "0")=="0" then idleCastSequence=event.sequence end
    end
    local holder=task and task.preparation and task or state.releasing
    local prep=holder and holder.preparation
    if prep and prep.operation and event.receipt then
        local r=event.receipt
        local p=r.payload or {}
        local op=prep.operation
        local matches=op.kind=="movement_owner" and p.capability==op.kind and p.owner==prep.owner and p.mode==op.mode or
            op.kind=="stop_movement" and p.capability==op.kind and p.target_guid==holder.binding.selfGuid and
            p.visit_id==holder.binding.visitId
        if matches and id(r.action_id) and (not op.actionId or op.actionId==r.action_id) then
            op.actionId=r.action_id
            if r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or
               r.outcome=="settled_unverified" or r.outcome=="unknown" then
                prep.operation=nil
                prep.receipt={actionId=r.action_id,outcome=r.outcome,phase=p.phase}
                if op.kind=="stop_movement" then
                    -- Written/unknown STOP is never replayed: a fresh actual
                    -- stationary sample must reconcile the physical result.
                    prep.stopWaiting=r.outcome~="failed" and r.outcome~="not_dispatched" or nil
                    prep.afterSequence=op.sequence
                elseif r.outcome=="confirmed" then
                    if op.mode=="release" then prep.released=true;prep.token=nil
                    elseif id((p.result or {}).token) then
                        prep.token=p.result.token;prep.afterSequence=op.sequence
                    else prep.uncertainUntil=op.untilMs end
                elseif r.outcome=="unknown" or r.outcome=="settled_unverified" then
                    prep.uncertainUntil=op.untilMs
                elseif op.mode~="acquire" then
                    -- A rejected token may have expired or been replaced.
                    -- Never use it to infer ownership from a matching label.
                    prep.token=nil;prep.refusal=p.error or r.outcome
                end
            end
        end
    end
    if cancel and cancel.issued and event.receipt then
        local r=event.receipt
        local p=r.payload or {}
        if matches_spell_receipt(cancel,"cancel_spell",r) then
            cancel.actionId=r.action_id
            cancel.receipt={actionId=r.action_id,outcome=r.outcome,phase=p.phase,admissionPhase=p.admissionPhase,error=p.error}
            if r.outcome=="confirmed" or r.outcome=="failed" or r.outcome=="not_dispatched" or r.outcome=="settled_unverified" then
                state.lastCancel={id=cancel.id,spellId=cancel.spellId,phase="cancel_transport_receipt",receipt=cancel.receipt}
                state.cancel=nil
            elseif r.outcome=="unknown" then cancel.phase="cancel_transport_unknown" end
        end
    end
    if event.receipt and (event.receipt.payload or {}).capability=="cast_spell" then
        local receipt=event.receipt
        local p=receipt.payload or {}
        -- A later manual press can be current when an earlier instant
        -- receives its result. Only its original request/action can match.
        local matched=task and task.issued and matches_spell_receipt(task,"cast_spell",receipt)
        if not matched then
            for _,old in pairs(state.archived or {}) do
                if old.awaitingResult and matches_spell_receipt(old,"cast_spell",receipt) then
                    task,matched=old,true
                    break
                end
            end
        end
        if matched then
            task.actionId=receipt.action_id
            local actual={actionId=receipt.action_id,outcome=receipt.outcome,phase=p.phase,grpcStatus=p.grpc_status,
                          grpcMessage=p.grpc_message,admissionPhase=p.admissionPhase,error=p.error,
                          prerequisiteOutcomeUnverified=p.prerequisiteOutcomeUnverified,
                          targetGuid=p.target_guid,transportWritten=p.transport_written,
                          correlationAmbiguous=p.correlation_ambiguous,transportOutcomeUnknown=p.transport_outcome_unknown,
                          serverCastGo=p.server_cast_go,effectObserved=p.effect_observed,
                          serverFailure=p.server_failure_known==true and p.server_failure or nil}
            if receipt.outcome=="confirmed" or receipt.outcome=="failed" or
               receipt.outcome=="not_dispatched" or receipt.outcome=="settled_unverified" then
                -- A receipt outcome is not an invented damage/aura/channel
                -- effect. Keep the exact observed outcome for inspection.
                if task==state.current then finish("cast_receipt",actual)
                else task.phase,task.receipt,task.awaitingResult="cast_receipt",actual,nil end
            elseif receipt.outcome=="unknown" then
                task.phase="outcome_unknown";task.receipt=actual
            end
        end
    end
    if event.kind~="command" or type(event.value)~="table" then return true end
    local value=event.value
    if value.task=="cancel_spell" then
        if not id(value.id) or not uint32(value.spellId) or not id(value.expectedOperationRevision) or
           value.channel~=nil and type(value.channel)~="boolean" then state.error="invalid_explicit_cancel_request"
        elseif state.seen[value.id] or state.cancel and state.cancel.id==value.id then
        elseif state.cancel and state.cancel.issued then state.error="existing_cancel_outcome_unsettled"
        elseif not state.observed then state.error="current_body_observation_required"
        else
            state.cancel={id=value.id,spellId=value.spellId,expectedOperationRevision=value.expectedOperationRevision,
                channel=value.channel==true,binding=copy(state.observed),phase="cancel_requested"}
            state.error=nil
        end
    elseif value.task=="cancel_spell_request" then
        if state.nextCast and value.id==state.nextCast.id then
            state.seen[value.id]="canceled_before_dispatch";state.nextCast=nil
        end
        if state.current and value.id==state.current.id then
            if not state.current.issued then finish("canceled_before_dispatch")
            else state.current.cancelRequested=true end
        end
    elseif value.task=="cast_spell" then
        if not id(value.id) or not uint32(value.spellId) or
           value.targets~=nil and type(value.targets)~="table" or
           value.trajectory~=nil and type(value.trajectory)~="table" or
           value.requirements~=nil and (type(value.requirements)~="table" or
               value.requirements.stationary~=nil and type(value.requirements.stationary)~="boolean" or
               value.requirements.channeled~=nil and type(value.requirements.channeled)~="boolean" or
               value.requirements.castTimeMs~=nil and (not number(value.requirements.castTimeMs) or value.requirements.castTimeMs<0) or
               not positioning(value.requirements.position)) then
            state.error="invalid_explicit_spell_request"
        elseif state.seen[value.id] or state.current and state.current.id==value.id or
               state.nextCast and state.nextCast.id==value.id then
            -- Delivery retries and reloads never replay an issued cast.
        elseif not state.observed or not state.observed.sessionId or not state.observed.visitId then
            state.error="current_body_observation_required"
        else
            local incoming={id=value.id,spellId=value.spellId,targets=copy(value.targets),
                trajectory=copy(value.trajectory),requirements=copy(value.requirements),binding=copy(state.observed),phase="requested"}
            if state.nextCast then
                state.seen[state.nextCast.id]="superseded_before_dispatch"
                incoming.after=state.nextCast.after
                state.nextCast=incoming;state.error=nil
            elseif state.current and state.current.issued then
                -- on_event has no authoritative pending ledger. Check this one input at the next encounter decision.
                incoming.after=state.current.id
                state.nextCast=incoming
            else
                if state.current then finish("superseded_before_dispatch") end
                state.current=incoming;state.error=nil
            end
        end
    end
    return true
end

local function bound(holder,obs)
    local b=holder.binding
    return obs.sessionId==b.sessionId and obs.selfGuid==b.selfGuid
end
local function stopped(obs)
    local self=(obs.players or {})[obs.selfGuid]
    return self and self.movementKnown==true and self.moving~=true and
        (obs.navigation or {}).motionUnconfirmed~=true
end
local function prepare_action(holder,obs,sequence,now,mode)
    local prep=holder.preparation
    local a={capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
        owner=prep.owner,mode=mode,token=mode~="acquire" and prep.token or nil,
        leaseMs=mode~="release" and M.preparation.lease_ms or nil}
    proposed_preparation={action=a,prep=prep,sequence=sequence,now=now}
    return a
end
local function lease_view(holder,obs,now)
    local prep=holder.preparation
    local owner=(obs.navigation or {}).movementOwner
    if not bound(holder,obs) then return nil,"body_changed" end
    if type(owner)~="table" then return nil,"movement_owner_unavailable" end
    if prep.released then return owner,"released" end
    if prep.operation then return owner,"waiting_for_preparation_receipt" end
    if prep.uncertainUntil then
        if owner.active==true and owner.owner==prep.owner or now<prep.uncertainUntil then
            return owner,"reconciling_finite_movement_grant"
        end
        prep.uncertainUntil=nil
    end
    if prep.token and (owner.active~=true or owner.owner~=prep.owner) then prep.token=nil end
    return owner
end
local function required(task,obs)
    local r=task.requirements or {}
    if r.position then return true end
    if r.stationary~=nil then return r.stationary end
    local spell=(obs.spells or {})[tostring(task.spellId)] or {}
    return r.channeled==true or (r.castTimeMs or spell.castTimeMs or 0)>0
end
-- A distinct Warsong instant needs no positioning, stationary grant or
-- channel cleanup. It never consumes the preceding press's reservation.
local function warsong_instant(task,obs)
    if not task or not obs or obs.mapId~=489 or task.preparation or state.cancel or state.releasing or
       not bound(task,obs) or task.binding.visitId~=obs.visitId or required(task,obs) then return false end
    local spell=(obs.spells or {})[tostring(task.spellId)]
    return spell and spell.known and spell.metadataKnown and (spell.castTimeMs or 0)==0 and
        not (task.requirements or {}).channeled
end
function M.instant_requested(obs)
    return state.current and not state.current.issued and warsong_instant(state.current,obs)
end
local function status(task)
    return {id=task.id,spellId=task.spellId,phase=task.phase,cancelRequested=task.cancelRequested,ownPoseEstimated=task.ownPoseEstimated,
        receipt=copy(task.receipt),issued=task.issued,actionId=task.actionId,preparation=task.preparation and {phase=task.preparation.phase,
        owner=task.preparation.owner,receipt=copy(task.preparation.receipt)}}
end

function M.propose(frame,obs,sequence,geometry)
    proposed=nil
    local task=state.current
    if not task then return nil,state.error and {phase=state.error} or copy(state.last) end
    local binding=task.binding
    if not bound(task,obs) or obs.visitId~=binding.visitId then
        finish("body_or_visit_changed");return nil,copy(state.last)
    end
    local self=(obs.players or {})[obs.selfGuid]
    if self and self.aliveKnown==true and self.alive==false then
        finish(task.issued and "body_died_after_dispatch" or "body_died_before_dispatch")
        return nil,copy(state.last)
    end
    if task.issued or not host_idle(frame) and not warsong_instant(task,obs) then return nil,status(task) end
    if state.releasing then task.phase="waiting_for_prior_movement_release";return nil,status(task) end
    local position=(task.requirements or {}).position
    local now=(frame.clock or {}).monotonicMs
    if position then
        if not number(now) then task.phase="positioning_clock_unavailable";return nil,status(task) end
        task.positionDeadline=task.positionDeadline or now+M.preparation.position_ms
        if (obs.navigation or {}).motionUnconfirmed==true then
            task.phase="positioning_motion_unconfirmed";return nil,status(task)
        end
    end
    -- The limit bounds getting into position. Position is evaluated first, so
    -- a body that is in range, in sight and facing goes on to the hold and the
    -- cast however long it took to get there (DMW 15 Dec 05:28: in_position,
    -- then positioning_timeout).
    local function position_ready()
        local target=task.targets and task.targets.objectGuid
        local spell=(obs.spells or {})[tostring(task.spellId)]
        local unit=target and ((obs.targets or {})[target] or (obs.players or {})[target])
        if not geometry or not geometry.movement or obs.hostTargetRangeBandSupported~=true then
            task.phase="positioning_unsupported";return nil,false
        end
        if not task.targets or task.targets.mask~=2 or not id(target) or target==obs.selfGuid or
           not unit or unit.guid~=target or unit.present~=true or unit.mapKnown~=true or unit.mapId~=obs.mapId or
           unit.positionKnown~=true or unit.positionInferred==true or unit.positionEstimated==true or
           not self or self.mapKnown~=true or self.mapId~=obs.mapId or self.positionKnown~=true or
           self.positionInferred==true or self.positionEstimated==true and not stopped(obs) or
           not number(self.orientation or 0) then
            task.phase="positioning_target_facts_unavailable";return nil,false
        end
        -- The server never echoes the body's own movement: after any walk its
        -- pose is the one this client wrote (positionEstimated). While the
        -- body is observed stopped, with no unconfirmed movement write and
        -- client control held (the host drops the estimate otherwise), that
        -- pose is the client's own authority. Report that it was used.
        task.ownPoseEstimated=self.positionEstimated==true or nil
        if not spell or spell.known~=true or spell.metadataKnown~=true or not number(spell.maxRange) or spell.maxRange<=0 then
            task.phase="positioning_spell_range_unavailable";return nil,false
        end
        local options={minRangeYards=math.max(position.minRangeYards,spell.minRange or 0),
            rangeYards=math.min(position.maxRangeYards,spell.maxRange),requireLos=true,requireFacing=true}
        if geometry.ranged then options=geometry.ranged(obs,target,options) end
        if not options or options.rangeYards<=options.minRangeYards then
            task.phase="positioning_safe_range_unavailable";return nil,false
        end
        local step=geometry.movement.decide(obs,sequence,target,options)
        task.phase=step.phase
        return step.action,step.ready==true
    end
    -- Evaluated at most once per decision, and only where needed: approach
    -- steps keep per-sequence stall state (encounter-movement recovery).
    local positioned
    local function in_position()
        if not positioned then positioned={position_ready()} end
        return positioned[2],positioned[1]
    end
    if position and now>=task.positionDeadline and not in_position() then
        if stopped(obs) then
            finish("positioning_timeout");return nil,copy(state.last)
        elseif not self or self.movementKnown~=true then
            task.phase="positioning_timeout_waiting_for_stationary_facts";return nil,status(task)
        end
    end
    local approaching=false
    if required(task,obs) then
        local prep=task.preparation
        if not prep then prep={owner="spell:"..task.id};task.preparation=prep end
        local now=(frame.clock or {}).monotonicMs
        if not number(now) then prep.phase="task_clock_unavailable";return nil,status(task) end
        local owner,reason=lease_view(task,obs,now)
        if reason then prep.phase=reason;return nil,status(task) end
        if owner.active==true and owner.owner~=prep.owner then
            prep.phase="movement_owned_elsewhere";return nil,status(task)
        end
        if prep.stopWaiting then
            if not stopped(obs) or sequence==prep.afterSequence then
                prep.phase="waiting_for_observed_stationary_body";return nil,status(task)
            end
            prep.stopWaiting=nil
        end
        if (obs.navigation or {}).motionUnconfirmed==true then
            prep.phase="movement_outcome_unconfirmed";return nil,status(task)
        end
        -- While this task holds its own lease and its positioning deadline has
        -- not passed, the body moving is the task's own approach: stopping it
        -- would undo each approach step (DMW 15 Dec 05:16). The stationary
        -- checks run as usual once the body is in position.
        approaching=position and prep.token and owner.active==true and owner.owner==prep.owner and
            number(task.positionDeadline) and now<task.positionDeadline and not in_position()
        -- STOP may be needed before acquisition because bounded body input can
        -- still own the writer. The exact self target needs no enemy/route.
        if not approaching and self and self.movementKnown==true and self.moving==true then
            local a={capability="stop_movement",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
                visitId=obs.visitId,observationSequence=sequence,targetGuid=obs.selfGuid,rangeYards=0}
            proposed_preparation={action=a,prep=prep,sequence=sequence,now=now}
            prep.phase="stopping_for_requested_spell";return a,status(task)
        end
        if not prep.token then
            if owner.active==true then prep.phase="waiting_for_owned_lease_expiry";return nil,status(task) end
            prep.phase="acquiring_stationary_cast_movement"
            return prepare_action(task,obs,sequence,now,"acquire"),status(task)
        end
        if not approaching and (not stopped(obs) or sequence==prep.afterSequence) then
            prep.phase="waiting_for_observed_stationary_body";return nil,status(task)
        end
        if (tonumber(owner.remainingMs) or 0)<=M.preparation.renew_below_ms then
            prep.phase="renewing_stationary_cast_movement"
            return prepare_action(task,obs,sequence,now,"renew"),status(task)
        end
        prep.phase="stationary_cast_ready"
    end
    if position then
        local ready,action=in_position()
        if not ready then return action,status(task) end
    end
    proposed={capability="cast_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
        visitId=obs.visitId,spellId=task.spellId,observationSequence=sequence,
        targets=copy(task.targets),trajectory=copy(task.trajectory)}
    return proposed,status(task)
end

-- Metadata maintenance deliberately runs outside the ordinary noPending cast
-- gate: an actual channel keeps its finite movement hold through reload. It
-- never cancels that cast, authors another spell, or changes standing follow.
function M.maintain(frame,obs,sequence)
    local task=state.current
    if task and (not bound(task,obs) or task.binding.visitId~=obs.visitId or
       ((obs.players or {})[obs.selfGuid] or {}).aliveKnown==true and
       ((obs.players or {})[obs.selfGuid] or {}).alive==false) then
        finish("body_or_visit_or_life_changed");task=nil
    end
    local holder=state.releasing or task
    if not holder or not holder.preparation then return nil,task and status(task) or copy(state.last) end
    local prep=holder.preparation
    local now=(frame.clock or {}).monotonicMs
    if not number(now) then prep.phase="task_clock_unavailable";return nil,task and status(task) or copy(state.last) end
    local owner,reason=lease_view(holder,obs,now)
    if state.releasing then
        if reason=="body_changed" or reason=="released" or owner and not reason and
           (owner.active~=true or owner.owner~=prep.owner) then
            state.releasing=nil;return nil,task and status(task) or copy(state.last)
        end
        if reason then prep.phase=reason;return nil,{phase=reason} end
        if prep.token then
            prep.phase="releasing_stationary_cast_movement"
            return prepare_action(holder,obs,sequence,now,"release"),{phase=prep.phase}
        end
        prep.phase="waiting_for_owned_lease_expiry";return nil,{phase=prep.phase}
    end
    if not task.issued or proposed or proposed_preparation then return nil,status(task) end
    if reason then prep.phase=reason;return nil,status(task) end
    -- An older issued request can lack a reservation and receipt. With no
    -- outstanding native action, its caller can withdraw only its movement grant.
    if task.cancelRequested and not task.actionId and not task.receipt and host_idle(frame) and
       idleCastSequence and idleCastSequence==((frame.input or {}).observationSequences or {}).corpse_loot and stopped(obs) then
        if prep.token and owner.active==true and owner.owner==prep.owner then
            prep.phase="releasing_unreceipted_cast_preparation"
            return prepare_action(task,obs,sequence,now,"release"),status(task)
        end
        return nil,status(task)
    end
    if prep.token and owner.active==true and owner.owner==prep.owner and
       (tonumber(owner.remainingMs) or 0)<=M.preparation.renew_below_ms then
        prep.phase="renewing_pending_cast_movement"
        return prepare_action(task,obs,sequence,now,"renew"),status(task)
    end
    return nil,status(task)
end

function M.capture(frame,current)
    proposed_preparation=nil
    local incoming=state.nextCast
    if not incoming or not frame or (frame.input or {}).kind~="encounter" then return end
    state.nextCast=nil
    local old,obs=state.current,state.observed
    local reads=frame.input.observationSequences or {}
    local sameBody=obs and obs.sessionId==frame.session_id and bound(incoming,obs) and incoming.binding.visitId==obs.visitId
    local idle=sameBody and encounterSequence and encounterSequence==frame.input.observationSequence and
        idleCastSequence and idleCastSequence==reads.corpse_loot and host_idle(frame) and not state.cancel
    local prep=old and old.preparation
    if old and old.id==incoming.after and old.issued and old.requestId and sameBody and
       encounterSequence and encounterSequence==frame.input.observationSequence and
       warsong_instant(incoming,current) and bound(old,current) and old.binding.visitId==current.visitId and
       not old.preparation and not old.cancelRequested and not (old.requirements or {}).channeled then
        state.archived=state.archived or {}
        old.awaitingResult=true
        state.archived[old.id]=old
    elseif old and old.id==incoming.after and id(old.actionId) and idle and bound(old,obs) and old.binding.visitId==obs.visitId and
       not state.releasing and not (prep and (prep.operation or prep.uncertainUntil or prep.stopWaiting)) then
        -- The current caster is available. No matching terminal result was delivered to this request.
        state.archived=state.archived or {}
        state.archived[old.id]=copy(old)
        state.seen[old.id]=state.seen[old.id] or "issued"
        if prep then state.releasing={id=old.id,binding=old.binding,preparation=prep} end
    elseif old or not sameBody or not state.last or state.last.id~=incoming.after or state.last.phase~="cast_receipt" then
        state.seen[incoming.id]="existing_cast_outcome_unsettled";state.error="existing_cast_outcome_unsettled";return
    end
    incoming.after=nil
    state.current=incoming;state.error=nil;idleCastSequence=nil
end

function M.cancel_action(frame,obs,sequence)
    proposed_cancel=nil
    local cancel=state.cancel
    if not cancel then return nil,copy(state.lastCancel) end
    local bound=cancel.binding
    if obs.sessionId~=bound.sessionId or obs.selfGuid~=bound.selfGuid or obs.visitId~=bound.visitId then
        state.seen[cancel.id]="cancel_body_or_visit_changed";state.cancel=nil
        return nil,{phase="cancel_body_or_visit_changed"}
    end
    if cancel.issued then return nil,{id=cancel.id,phase=cancel.phase,receipt=copy(cancel.receipt)} end
    proposed_cancel={capability="cancel_spell",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
        visitId=obs.visitId,observationSequence=sequence,spellId=cancel.spellId,
        expectedOperationRevision=cancel.expectedOperationRevision,channel=cancel.channel}
    return proposed_cancel,{id=cancel.id,phase="cancel_requested"}
end

-- Only the final scheduler winner reserves this script's request. A heal,
-- window-close or ownership release can preempt a proposal without losing it.
function M.commit(action)
    local request
    local selected=proposed_preparation
    if selected and action==selected.action then
        local a=selected.action
        selected.prep.operation={kind=a.capability,mode=a.mode,sequence=selected.sequence,
            untilMs=selected.now+M.preparation.lease_ms}
    end
    if proposed and action==proposed and state.current then
        idleCastSequence=nil
        state.current.issued=true;state.current.phase="awaiting_cast_receipt"
        state.seen[state.current.id]="issued"
        request="spell:cast:"..state.current.id
        state.current.requestId=request
    end
    if proposed_cancel and action==proposed_cancel and state.cancel then
        state.cancel.issued=true;state.cancel.phase="awaiting_cancel_transport"
        state.seen[state.cancel.id]="cancel_issued"
        request="spell:cancel:"..state.cancel.id
        state.cancel.requestId=request
    end
    proposed=nil
    proposed_cancel=nil
    proposed_preparation=nil
    return request
end

function M.export_state() return {version=1,data=copy(state)} end
function M.pending() return state.current~=nil or state.cancel~=nil or state.releasing~=nil or state.nextCast~=nil end
-- Read-only coordination for an exact caller-owned child request. This never
-- settles, cancels or retries native custody.
function M.request_status(request)
    if state.current and state.current.id==request then
        local out=status(state.current);out.current=true;out.targets=copy(state.current.targets);out.binding=copy(state.current.binding);return out
    end
    if state.last and state.last.id==request then
        local out=copy(state.last)
        out.pendingCleanup=state.releasing and state.releasing.id==request or false
        return out
    end
    if state.archived and state.archived[request] then
        local old=state.archived[request]
        local out=status(old);out.retired=not old.awaitingResult;out.current=old.awaitingResult
        out.targets=copy(old.targets);out.binding=copy(old.binding)
        out.pendingCleanup=state.releasing and state.releasing.id==request or false
        return out
    end
    if state.seen[request] then return {id=request,retired=true,phase=state.seen[request]} end
end
-- A coalesced spellbook change is an observation, not a failed cast. The host
-- only computes the actual ID delta; this accepted policy chooses when one
-- ordinary private review should inspect the new abilities.
function M.learning_review(input)
    local notice=input.notice
    if type(notice)~="table" or type(notice.spellIds)~="table" or #notice.spellIds==0 then
        return {phase="no_new_learned_spells"}
    end
    if input.nowMs-notice.changedAtMs<M.learning.quiet_ms or
       notice.stableObservations<M.learning.stable_observations then
        return {phase="coalescing_learned_spells"}
    end
    return {phase="review_new_learned_spells",ready=true}
end
local function valid_preparation(holder)
    if not holder or not holder.preparation then return true end
    local p,b=holder.preparation,holder.binding
    if type(p)~="table" or type(b)~="table" or not id(b.sessionId) or not id(b.selfGuid) or not id(b.visitId) or
       type(p.owner)~="string" or p.owner=="" or p.token~=nil and not id(p.token) or
       p.uncertainUntil~=nil and not number(p.uncertainUntil) then return false end
    local op=p.operation
    return op==nil or type(op)=="table" and
        (op.kind=="stop_movement" or op.kind=="movement_owner" and
         (op.mode=="acquire" or op.mode=="renew" or op.mode=="release")) and
        id(op.sequence) and number(op.untilMs) and (op.actionId==nil or id(op.actionId))
end
local function valid_task(task)
    return type(task)=="table" and id(task.id) and uint32(task.spellId) and type(task.binding)=="table" and
       id(task.binding.sessionId) and id(task.binding.selfGuid) and id(task.binding.visitId) and
       (task.requestId==nil or task.requestId=="spell:cast:"..task.id) and
       (task.issued==nil or type(task.issued)=="boolean") and
       (task.positionDeadline==nil or number(task.positionDeadline)) and
       (task.ownPoseEstimated==nil or task.ownPoseEstimated==true) and
       (task.requirements==nil or type(task.requirements)=="table" and positioning(task.requirements.position))
end
function M.import_state(checkpoint)
    if checkpoint.version~=1 or type(checkpoint.data)~="table" or type(checkpoint.data.seen)~="table" then return false end
    local task,incoming=checkpoint.data.current,checkpoint.data.nextCast
    if task and not valid_task(task) or incoming and (not valid_task(incoming) or incoming.issued or not id(incoming.after)) or
       checkpoint.data.archived~=nil and type(checkpoint.data.archived)~="table" then return false end
    if not valid_preparation(task) or not valid_preparation(checkpoint.data.releasing) then return false end
    local cancel=checkpoint.data.cancel
    if cancel and (not id(cancel.id) or not uint32(cancel.spellId) or type(cancel.binding)~="table" or
       not id(cancel.expectedOperationRevision) or cancel.requestId~=nil and cancel.requestId~="spell:cancel:"..cancel.id) then return false end
    state=copy(checkpoint.data);proposed=nil;proposed_preparation=nil;idleCastSequence=nil;encounterSequence=nil
    return true
end
return M
