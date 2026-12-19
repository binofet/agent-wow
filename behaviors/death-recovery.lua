-- One shared editable death lifecycle: release, own-corpse query, ghost route,
-- reclaim timing and continuation. Go supplies facts and exact physical inputs.
local M={tuning={release_delay_ms=0,resurrection_wait_ms=0,route_retry_ms=1000,reclaim_range=35,
    route_refusal_limit=3,route_unavailable_retry_ms=30000,
    unknown_reclaim_delay_ms=120000,deadline_ms=0,offer_max_age_ms=60000,offer_scope='party',trusted_offer_casters={},
    -- Joel's rule: a dead party healer (any class that can resurrect) is the
    -- party's way back. She waits for recovery (a GM or another rescuer)
    -- instead of running from the graveyard, unless the party leader or a
    -- living party healer instructs a release. false restores the old
    -- release-when-no-rescuer behaviour for this body.
    healer_waits_for_recovery=true,
    -- Battleground maps (Alterac Valley, Warsong Gulch, Arathi Basin, Eye of
    -- the Storm, Strand of the Ancients, Isle of Conquest). There a death is
    -- answered by the battleground's own graveyard and spirit guide, which the
    -- battleground policy presses; this lifecycle stands down rather than run a
    -- ghost back to its corpse.
    battleground_maps={[30]=true,[489]=true,[529]=true,[566]=true,[607]=true,[628]=true}}}
local state={}
local function valid_id(v)return type(v)=='string' and v~='' and v~='0' end
local function alive(p)return p and p.present==true and p.aliveKnown==true and p.alive==true end
-- These classes can learn a player resurrection in Wrath. An observed ally
-- earns a little time to finish combat or approach; only an offer permits acceptance.
local classes=assert(encounter_classes,"class policy closure required")
local function observed_rescuer(obs,self)
    local players=obs.players or {}
    local function eligible(guid)
        local ally=players[guid]
        return guid~=obs.selfGuid and alive(ally) and ally.guid==guid and
            self.mapKnown==true and type(self.mapId)=='number' and ally.mapKnown==true and ally.mapId==self.mapId and
            classes.for_player(ally) and classes.for_player(ally).can_resurrect==true
    end
    local group=(obs.party or {}).group or {}
    if group.known==true and group.inGroup==true then
        for _,member in ipairs(group.members or {}) do
            if member.online==true and eligible(member.guid) then return member.guid,true end
        end
    end
    if type(M.tuning.trusted_offer_casters)=='table' then
        for guid,trusted in pairs(M.tuning.trusted_offer_casters) do
            if trusted==true and eligible(guid) then return guid,false end
        end
    end
end
-- Joel's rule: a rescuer seen alive during this death stays the rescuer while
-- it is offline or unobserved (a client restart, a stale or missing record).
-- Only an observed fact ends it: the rescuer observed dead, observed on
-- another map, or observed to have left the party it was seen in. A missing
-- observation never releases.
local function remembered_rescuer_gone(obs,self,seen)
    local ally=(obs.players or {})[seen.guid]
    if ally and ally.guid==seen.guid and ally.present==true then
        if ally.aliveKnown==true and ally.alive~=true then return 'rescuer_observed_dead' end
        if ally.mapKnown==true and self.mapKnown==true and type(ally.mapId)=='number' and
           type(self.mapId)=='number' and ally.mapId~=self.mapId then return 'rescuer_observed_out_of_instance' end
    end
    if seen.party==true then
        local group=(obs.party or {}).group or {}
        if group.known==true then
            if group.inGroup~=true then return 'rescuer_observed_out_of_party' end
            for _,member in ipairs(group.members or {}) do
                if member.guid==seen.guid then return end
            end
            return 'rescuer_observed_out_of_party'
        end
    end
end
-- A release instruction counts only from the current party leader or a party
-- member whose class can resurrect (the healer), and only for this death.
local function release_instructed(obs)
    local by=state.releaseRequestedBy
    if not valid_id(by) then return false end
    local group=(obs.party or {}).group or {}
    if group.leaderGuid==by then return true end
    for _,member in ipairs(group.members or {}) do
        local ally=(obs.players or {})[by]
        if member.guid==by and ally and classes.for_player(ally) and classes.for_player(ally).can_resurrect==true then return true end
    end
    return false
end
-- A corpse return can leave the leader outside visual range of survivors.
-- Ask for current self observations. Silence never means dead or safe.
local exchange
local report_lifetime=10000
local function party_scope(o,original)
    local group=(o.party or {}).group or {}
    if not group.known or not group.inGroup or not valid_id(group.leaderGuid) or not valid_id(group.groupGuid) then return end
    local seen={}
    for _,m in ipairs(group.members or {}) do
        if not valid_id(m.guid) or seen[m.guid] or not m.online or original and not original[m.guid] then return end
        seen[m.guid]=true
    end
    for id in pairs(original or {}) do if not seen[id] then return end end
    if seen[o.selfGuid] and seen[group.leaderGuid] then return seen end
end
local function positive_id(s)
    if type(s)~="string" or #s<1 or #s>20 or byte_at(s,1)==48 then return end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return end end
    return #s<20 or s<="18446744073709551615"
end
local function consistent(p,id,map,dead)
    return p and p.present and p.guid==id and p.mapKnown and p.mapId==map and
        p.combatKnown and not p.inCombat and p.aliveKnown and p.alive==not dead and
        p.healthKnown and (dead and p.health==0 or not dead and p.health and p.health>0)
end
-- Keep positive contradictions even if a member walks out of sight
-- before an answer arrives. No report can override a different sighting.
local function witnessed(q,o)
    for id in pairs(q.members) do
        local p=(o.players or {})[id]
        if p and p.present then
            local class=classes.for_player(p)
            local dead=p.alive==false
            if not class or not consistent(p,id,q.map,dead) or
               dead and (not class.can_resurrect or q.dead and id~=q.self) then return end
            local sign=dead and -class.id or class.id
            if q.sight[id] and q.sight[id]~=sign then return end
            q.sight[id]=sign
        end
    end
    return true
end
local function attached(q,o)
    local nav,r=o.navigation or {},o.recovery or {}
    local me=(o.players or {})[q.self]
    if o.hostRequested~=true or not r.enabled or r.active or r.motionPending or
       r.resurrectionOffer or nav.motionUnconfirmed or (nav.movementOwner or {}).active or
       (o.interaction or {}).active or (o.interaction or {}).owner=="recovery" or
       not consistent(me,q.self,q.map,q.dead) or
       me.classId~=q.class or not classes.for_player(me) then return end
    if q.source and (nav.ownerGuid~=q.leader or nav.independent~=false) or not witnessed(q,o) then return end
    if q.dead then
        return o.hostOwned~=nil and positive_id(q.epoch) and not r.ghostObserved and
            not r.releaseAttempted and not r.releaseWritten and not r.aliveObserved and not observed_rescuer(o,me)
    end
    return o.hostOwned==true and (not r.ghostObserved or r.aliveObserved==true)
end
local function same_exchange(q,o,now)
    local g=(o.party or {}).group or {}
    return q and not q.invalid and now and now>=(q.reportAt or q.at) and now<=q.untilMs and
        o.sessionId==q.session and o.selfGuid==q.self and o.visitId==q.visit and o.mapId==q.map and
        (o.recovery or {}).deathEpoch==q.epoch and g.groupGuid==q.group and g.leaderGuid==q.leader and
        party_scope(o,q.members) and attached(q,o)
end
local function question(o,id,now,age,members)
    local g=o.party.group
    local me=(o.players or {})[o.selfGuid] or {}
    return {tag=id,at=now,untilMs=now+report_lifetime-age,session=o.sessionId,self=o.selfGuid,
        visit=o.visitId,map=o.mapId,group=g.groupGuid,leader=g.leaderGuid,members=members,sight={},
        dead=me.alive==false,class=me.classId,epoch=(o.recovery or {}).deathEpoch}
end
local function message(o,seq,id,phase,body)
    return {request=id,phase=phase,action={capability="send_party_message",sessionId=o.sessionId,
        selfGuid=o.selfGuid,visitId=o.visitId,expectedGroupGuid=o.party.group.groupGuid,
        observationSequence=seq,body=body}}
end
local function available(frame,o)
    return #frame.pending==0 and frame.pending_active=="0" and not frame.pending_truncated and
        frame.input.kind=="encounter" and o.hostRequested==true and valid_id(o.visitId) and
        not (o.navigation or {}).motionUnconfirmed and not (o.interaction or {}).active and
        not (M.tuning.battleground_maps or {})[o.mapId]
end
-- The ordinary signal cursor has already authenticated the current leader.
-- Only a member following that leader may answer, once for this question.
function M.regroup_question(o,m,now)
    local f=m.fields
    local age=tonumber(m.ageMs)
    local g=o.party.group
    local members=party_scope(o)
    local nav=o.navigation or {}
    if not members or not now or not age or age<0 or age>report_lifetime or
       not positive_id(m.sequence) or m.senderGuid~=g.leaderGuid or
       f[3]~=tostring(o.mapId) or f[4]~=g.groupGuid or
       nav.ownerGuid~=g.leaderGuid or nav.independent~=false then return end
    if exchange and exchange.session==o.sessionId and exchange.visit==o.visitId and
       (exchange.tag==f[2] or exchange.sent and not exchange.outcome or exchange.outcome=="unknown") then return end
    local q=question(o,f[2],now,age,members)
    q.source=m.sequence;q.followRevision=nav.followRevision
    if attached(q,o) then exchange=q end
end
local function report(frame,o,seq,dead)
    local q=exchange
    if not q or not q.source or q.sent or not same_exchange(q,o,frame.clock.monotonicMs) or not available(frame,o) then return end
    local class=classes.for_player(o.players[o.selfGuid])
    if q.dead~=dead or dead and not class.can_resurrect then return end
    for _,m in ipairs(o.party.messages or {}) do
        local f=m.fields or {}
        local age=tonumber(m.ageMs)
        if m.sequence==q.source and m.senderGuid==q.leader and age and age>=0 and age<=report_lifetime and
           #f==4 and f[1]=="regroup_check" and f[2]==q.tag and f[3]==tostring(q.map) and f[4]==q.group then
            q.sent="report-"..q.tag
            q.reportAt=frame.clock.monotonicMs
            return message(o,seq,q.sent,"reporting_regroup_state","regroup_state|"..q.tag.."|"..q.map.."|"..
                q.group.."|"..q.visit.."|"..class.id.."|"..(dead and q.epoch or "0"))
        end
    end
end
local function reports(q,o,now)
    local seen,patient,visit,epoch={},nil,nil,nil
    for _,m in ipairs(o.party.messages or {}) do
        local f=m.fields or {}
        if f[1]=="regroup_state" and f[2]==q.tag then
            local id=m.senderGuid
            local age=tonumber(m.ageMs)
            local class=classes.get(tonumber(f[6]))
            if not q.members[id] or id==o.selfGuid or seen[id] or not positive_id(m.sequence) or not age or
               age<0 or age>now-q.at or #f~=7 or f[3]~=tostring(q.map) or f[4]~=q.group or
               not positive_id(f[5]) or not class or tostring(class.id)~=f[6] then return false end
            seen[id]=f[5]
            if q.sight[id] and q.sight[id]~=(f[7]=="0" and class.id or -class.id) then return false end
            if q.home then
                if f[7]~="0" or id==q.home and not class.can_resurrect then return false end
            elseif class.can_resurrect then
                if patient or not positive_id(f[7]) then return false end
                patient,visit,epoch=id,f[5],f[7]
            elseif f[7]~="0" then return false end
        end
    end
    for id in pairs(q.members) do if id~=o.selfGuid and not seen[id] then return end end
    if q.home then return seen end
    return patient,visit,epoch
end
local function return_message(frame,o,seq,q,visits,anchor_of,gather)
    local anchor=gather or anchor_of and anchor_of(o,seq)
    if not anchor then return end
    local body=(q.gather and "regroup_healer|" or "regroup_home|")..q.tag.."|"..q.map.."|"..q.group.."|"..q.home.."|"..
        anchor.x.."|"..anchor.y.."|"..anchor.z
    local missing=false
    for _,member in ipairs(o.party.group.members) do
        local p=o.players[member.guid]
        if not p or not p.present then
            if not visits[member.guid] then return end
            body=body.."|"..member.guid.."|"..visits[member.guid]
            missing=true
        end
    end
    if not missing or #body>200 then return end
    q.ordered=true
    q.rally="home-"..q.tag
    return message(o,seq,q.rally,"inviting_separated_party",body)
end
-- This allows fresh terrain reads and at most one leg, never a position
-- observation. A question and this member's own written answer must coexist.
function M.home_invitation(o,m,now)
    local q=exchange
    local f=m.fields
    local age=tonumber(m.ageMs)
    local returning=f[1]=="regroup_healer"
    if not same_exchange(q,o,now) or not q.source or q.dead or q.used or q.outcome~="written" or
       not q.reportAt or not age or age<0 or age>now-q.reportAt or m.senderGuid~=q.leader or
       not positive_id(m.sequence) or f[2]~=q.tag or f[3]~=tostring(q.map) or f[4]~=q.group or
       not q.members[f[5]] or (f[5]==q.self)~=returning or f[5]==q.leader or #f<10 or #f%2~=0 then return end
    if returning and (#f~=10 or f[9]~=q.self or not (classes.get(q.class) or {}).can_resurrect) then return end
    local seen={}
    for i=9,#f,2 do
        local id=f[i]
        if not q.members[id] or seen[id] or id==q.leader or not returning and id==f[5] or not positive_id(f[i+1]) then return end
        seen[id]=f[i+1]
    end
    if seen[q.self]~=q.visit or (o.players[q.leader] or {}).present then return end
    for id,sign in pairs(q.sight) do
        if sign<0 or id==f[5] and not (classes.get(sign) or {}).can_resurrect then return end
    end
    local nav=o.navigation or {}
    if nav.followRevision~=q.followRevision then return end
    q.used=true
    return {leader=q.leader,group=q.group,members=q.members,epoch=q.epoch,followRevision=q.followRevision,
        observedAt=now,expires=q.untilMs,patient=f[5],classes=q.sight}
end
local function split_order(frame,goal,o,seq,anchor_of)
    local run=goal.instance
    local g=(o.party or {}).group or {}
    local r=o.recovery
    local me=o.players[o.selfGuid]
    if not run or goal.phase~="playing" or not run.scopeKnown or run.recovery or
       goal.selfGuid~=o.selfGuid or goal.sessionId~=o.sessionId or goal.visitId~=o.visitId or
       o.hostOwned~=true or o.mapId~=run.mapId or g.groupGuid~=run.groupGuid or g.leaderGuid~=o.selfGuid or
       not available(frame,o) or not me.mapKnown or me.mapId~=o.mapId or me.inCombat or not run.roster then return end
    local anchor,missing,child
    if run.phase=="clearing" and not run.regroup and anchor_of then
        anchor,missing,child=anchor_of(o,seq,goal)
        if not anchor or not missing or not child then return end
    elseif run.phase~="regroup_stalled" or not run.regroup or not run.returns or run.returns<1 or
           not r.aliveObserved or not valid_id(r.deathEpoch) then return end
    local last=run.order
    -- A past order is not a return. The original patient must actually be
    -- back in sight, alive on this map, before polling for a living regroup.
    local peer=last and o.players[last.patient]
    local home=missing or peer and consistent(peer,last.patient,o.mapId,false) and
        (classes.for_player(peer) or {}).can_resurrect and last.patient or nil
    if last and not home and (last.outcome~="unsent" or last.attempts>=2) then return end
    local members=party_scope(o,run.roster)
    local own=classes.for_player(me)
    local now=frame.clock.monotonicMs
    if not members or not own or own.can_resurrect or not now then return end
    local q=exchange
    if not q or q.goal~=goal.id or q.epoch~=r.deathEpoch or q.visit~=o.visitId or q.session~=o.sessionId then
        q=nil
    elseif not same_exchange(q,o,now) or q.home~=home or q.gather~=child then
        -- Never retry an uncertain send. A later check is a new question,
        -- with a new nonce and a new set of required observations.
        local interval=q.home and q.rallyOutcome=="written" and report_lifetime or 30000
        if not q.outcome or q.outcome=="unknown" or now<q.at+interval or
           q.rally and (not q.rallyOutcome or q.rallyOutcome=="unknown") then return end
        q=nil
    end
    if not q then
        local unseen=false
        for id in pairs(members) do
            local p=o.players[id]
            if not p or not p.present then unseen=true
            elseif p.mapKnown~=true or p.mapId~=o.mapId or p.inCombat then return end
        end
        if not unseen then return end
        -- A session restore can reuse both the event number and the clock.
        local serial=(exchange and exchange.serial or 0)+1
        q=question(o,"r"..seq.."-"..now.."-"..serial,now,0,members)
        if #q.tag>40 or not attached(q,o) then return end
        q.sent="check-"..q.tag;q.goal=goal.id;q.serial=serial;q.home=home;q.gather=child
        exchange=q
        return message(o,seq,q.sent,"checking_separated_party","regroup_check|"..q.tag.."|"..q.map.."|"..q.group)
    end
    if q.outcome~="written" or q.ordered then return end
    local patient,visit,epoch=reports(q,o,now)
    if not patient then return end
    if q.home then return return_message(frame,o,seq,q,patient,anchor_of,anchor) end
    q.ordered=true
    local id="release-"..q.tag
    run.order={patient=patient,id=id,attempts=last and last.attempts+1 or 1}
    return message(o,seq,id,"ordering_separated_healer_release","regroup_release|"..q.tag.."|"..patient.."|"..
        q.map.."|"..q.group.."|"..visit.."|"..epoch)
end

local function distance(a,b)
    if not a or not b then return end
    local dx,dy,dz=(a.x or 0)-(b.x or 0),(a.y or 0)-(b.y or 0),(a.z or 0)-(b.z or 0)
    return math.sqrt(dx*dx+dy*dy+dz*dz)
end
function M.on_event(event)
    if event.kind=='death_recovery_request' then state.ensureRequested=true end
    -- Joel's rule: while a living party resurrector can still help, release
    -- only when the healer or the party leader says so. Authority is checked
    -- against the current observation before the release is proposed.
    if event.kind=='release_spirit_request' and state.epoch and type(event.value)=='table' and valid_id(event.value.requestedBy) then
        state.releaseRequestedBy=event.value.requestedBy
    end
    local receipt=event.receipt
    local p=receipt and receipt.payload or {}
    if exchange then
        local q=exchange
        -- A newer contradictory observation retires the entire question,
        -- including when a pending operation prevented a decision on that frame.
        if event.kind=="encounter_observation" and not q.invalid then
            local o,now=event.value,(event.clock or {}).monotonicMs
            if not same_exchange(q,o,now) or q.goal and reports(q,o,now)==false then q.invalid=true end
        elseif event.kind=="command" and q.source then q.invalid=true end
        local key=q.rally and p.policy_request_id==q.rally and "rallyOutcome" or
            q.sent and p.policy_request_id==q.sent and "outcome"
        if key and not q[key] and p.capability=="send_party_message" then
            q[key]=receipt.outcome=="not_dispatched" and p.transport_written==false and "unsent" or
                receipt.outcome=="settled_unverified" and p.transport_written==true and not p.reconciliationRequired and "written" or "unknown"
        end
    end
    if state.session and p.self_guid==state.self and p.death_epoch==state.epoch and p.capability=='accept_resurrection' then
        if receipt.outcome=='not_dispatched' then
            if state.accept_resurrection==p.offer_revision then state.accept_resurrection=nil end
        else
            state.accept_resurrection=p.offer_revision
        end
    end
    local irreversible=p.capability=='release_spirit' or p.capability=='query_corpse' or p.capability=='reclaim_corpse' or p.capability=='enter_corpse_instance' and p.entry_trigger_not_dispatched~=true
    if state.session and p.self_guid==state.self and p.death_epoch==state.epoch and irreversible and receipt.outcome~='not_dispatched' then
        -- Only an actual reserved action receipt can create private custody.
        -- A wrapper/task may suppress a proposal before the host reserves it.
        state[p.capability]=true
    end
    if state.session and p.self_guid==state.self and p.death_epoch==state.epoch and p.capability=='enter_corpse_instance' and p.entry_trigger_not_dispatched==true then
        -- A known STOP result is separate from a positively unentered trigger.
        -- Fresh observed motion gates below still control any next proposal.
        state.enter_corpse_instance=nil
    end
    if state.session and p.self_guid==state.self and p.death_epoch==state.epoch and receipt.outcome=='not_dispatched' then
        -- A known no-write may be reconsidered. Uncertain release/query/reclaim
        -- reservations survive reload until actual observations settle them.
        if p.capability=='release_spirit' or p.capability=='query_corpse' or p.capability=='reclaim_corpse' or p.capability=='enter_corpse_instance' then state[p.capability]=nil end
        if p.capability=='approach_corpse' then
            -- A repeated identical refusal is a fact for the planner, not normal
            -- progress. Keep retrying (geometry or the pose may change) but
            -- slower, and report the blocked route with its native reason.
            state.routeRefusals=(tonumber(state.routeRefusals) or 0)+1
            local why=p.grpc_message or p.phase
            if type(why)=='string' and why~='' and #why<=240 then state.routeReason=why end
            local blocked=state.routeRefusals>=M.tuning.route_refusal_limit
            state.retryAt=(state.now or 0)+(blocked and M.tuning.route_unavailable_retry_ms or M.tuning.route_retry_ms)
        end
    end
    if state.session and p.self_guid==state.self and p.death_epoch==state.epoch and p.capability=='approach_corpse' and
       receipt.outcome~='not_dispatched' then
        state.routeRefusals=nil;state.routeReason=nil
    end
    return true
end
-- Sphere or oriented box, shrunk by a margin on every side.
local function inside_volume(p,v,margin)
    local dx,dy,dz=(p.x or 0)-(v.x or 0),(p.y or 0)-(v.y or 0),(p.z or 0)-(v.z or 0)
    local radius=tonumber(v.radius) or 0
    if radius>0 then local r=radius-margin;return r>0 and dx*dx+dy*dy+dz*dz<=r*r end
    local l,w,h=(tonumber(v.length) or 0)/2-margin,(tonumber(v.width) or 0)/2-margin,(tonumber(v.height) or 0)/2-margin
    if l<=0 or w<=0 or h<=0 then return false end
    local o=tonumber(v.orientation) or 0
    local c,s=math.cos(o),math.sin(o)
    return math.abs(dx*c+dy*s)<=l and math.abs(-dx*s+dy*c)<=w and math.abs(dz)<=h
end
local function route_wait(r,epoch)
    local refusals=tonumber(state.routeRefusals) or 0
    if refusals>=M.tuning.route_refusal_limit then
        local reason=type(r.reason)=='string' and r.phase=='route_unavailable' and r.reason or state.routeReason
        return {phase='corpse_route_unavailable',deathEpoch=epoch,refusals=refusals,
            reason=type(reason)=='string' and #reason<=240 and reason or 'corpse route refused',retryAt=state.retryAt}
    end
    return {phase='route_retry_delay'}
end
-- The leader is about to leave the only visit where the dead healer
-- is visible. Issue one named instruction before releasing the leader.
-- A living rescuer or an unaccounted member precludes this shortcut.
local function fallen_healer(goal,obs,sequence,regroup)
    local run=goal and goal.instance
    local trip=run and run.recovery
    local group=(obs.party or {}).group or {}
    local r=obs.recovery or {}
    if not run or not valid_id(r.deathEpoch) then return end
    if regroup then
        if trip or not run.regroup or not run.scopeKnown or (run.phase~="regrouping" and run.phase~="regroup_stalled") or
           r.aliveObserved~=true or r.active or (obs.navigation or {}).motionUnconfirmed then return end
    elseif not trip or trip.outside or trip.epoch~=state.epoch then return end
    -- The combat lease can expire before the death frame and a dead
    -- player cannot renew it. Only the attached leader's party message
    -- can use this pre-release window. Living regroup still needs ownership.
    if obs.hostOwned~=true then
        local me=(obs.players or {})[obs.selfGuid]
        if regroup or obs.hostOwned~=false or obs.hostRequested~=true or goal.phase~="playing" or
           run.phase~="recovering" or r.enabled~=true or r.aliveObserved or r.ghostObserved or
           r.releaseAttempted or r.releaseWritten or r.resurrectionOffer or not me or
           me.alive~=false or me.healthKnown~=true or me.health~=0 then return end
    end
    local last=run.order
    if last and (last.outcome~="unsent" or last.attempts>=2) then return end
    if
       goal.selfGuid~=obs.selfGuid or goal.sessionId~=obs.sessionId or goal.visitId~=obs.visitId or
       run.mapId~=obs.mapId or group.known~=true or group.inGroup~=true or
       group.groupGuid~=run.groupGuid or group.leaderGuid~=obs.selfGuid then return end
    local patient,seen=nil,{}
    for _,member in ipairs(group.members or {}) do
        if not valid_id(member.guid) or seen[member.guid] then return end
        seen[member.guid]=true
        local q=(obs.players or {})[member.guid]
        local class=classes.for_player(q)
        if member.online~=true or not run.roster[member.guid] or not class or q.guid~=member.guid or
           q.present~=true or q.mapKnown~=true or q.mapId~=obs.mapId or q.aliveKnown~=true then return end
        if class.can_resurrect==true then
            if patient or member.guid==obs.selfGuid or q.alive~=false or q.healthKnown~=true or (q.health or 0)~=0 then return end
            patient=member.guid
        end
    end
    if not patient then return end
    for guid in pairs(run.roster) do if not seen[guid] then return end end
    local id="order-"..goal.id.."-"..sequence
    run.order={patient=patient,id=id,attempts=last and last.attempts+1 or 1}
    return {request=id,phase='ordering_fallen_healer_release',action={capability='send_party_message',
        sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,expectedGroupGuid=group.groupGuid,
        observationSequence=sequence,body='release|'..goal.id..'-'..r.deathEpoch..'|'..patient..'|'..obs.mapId..'|'..group.groupGuid}}
end

-- Called by the existing current-leader, sequence and age checked signal
-- receiver. Bind to the patient's own observed death even on its first tick.
function M.fallen_order(obs,leader,message,now,limit)
    local fields=message.fields
    local age=tonumber(message.ageMs or 0)
    if not now or not age or age<0 or age>limit or not valid_id(message.sequence) then return end
    local group=(obs.party or {}).group or {}
    local r=obs.recovery or {}
    local me=(obs.players or {})[obs.selfGuid]
    local own=classes.for_player(me)
    if fields[4]~=tostring(obs.mapId) or fields[5]~=group.groupGuid or not valid_id(group.groupGuid) or
       not valid_id(obs.visitId) or not valid_id(r.deathEpoch) or r.ghostObserved or r.aliveObserved or
       not own or own.can_resurrect~=true or me.present~=true or me.aliveKnown~=true or me.alive~=false or
       me.mapKnown~=true or me.mapId~=obs.mapId or me.healthKnown~=true or (me.health or 0)~=0 then return end
    local remote=fields[1]=="regroup_release"
    if not remote and exchange and exchange.tag==fields[2] then return end
    if remote and (not same_exchange(exchange,obs,now) or not exchange.dead or exchange.outcome~="written" or
       not exchange.reportAt or age>now-exchange.reportAt or exchange.tag~=fields[2] or fields[6]~=obs.visitId or fields[7]~=r.deathEpoch) then return end
    state.fallen={remote=remote,session=obs.sessionId,self=obs.selfGuid,leader=leader,group=group.groupGuid,
        visit=obs.visitId,epoch=r.deathEpoch,seq=message.sequence,id=fields[2],map=fields[4],
        received=now,expires=now+limit-age,limit=limit}
end
local function current_order(frame,obs,r,now)
    local order=state.fallen
    if not order then return false end
    local group=(obs.party or {}).group or {}
    local online,fresh
    for _,member in ipairs(group.members or {}) do
        if member.guid==order.leader and member.online==true then online=true end
    end
    for _,m in ipairs((obs.party or {}).messages or {}) do
        -- A restarted message stream can reuse a sequence number.
        local f=m.fields or {}
        local age=tonumber(m.ageMs or 0)
        if m.sequence==order.seq and m.senderGuid==order.leader and age and age>=0 and age<=order.limit and
           ((not order.remote and #f==5 and f[1]=='release') or
            (order.remote and #f==7 and f[1]=='regroup_release' and f[6]==order.visit and f[7]==order.epoch and
             same_exchange(exchange,obs,now) and exchange.tag==order.id and exchange.dead and
             exchange.outcome=="written" and exchange.reportAt and age<=now-exchange.reportAt)) and
           f[2]==order.id and f[3]==order.self and f[4]==order.map and
           f[4]==tostring(obs.mapId) and f[5]==order.group then fresh=true end
    end
    if not online or not fresh or not now or now<order.received or now>order.expires or r.resurrectionOffer or
       observed_rescuer(obs,(obs.players or {})[obs.selfGuid]) or order.session~=obs.sessionId or order.self~=obs.selfGuid or order.visit~=obs.visitId or
       order.epoch~=r.deathEpoch or group.known~=true or group.inGroup~=true or
       order.group~=group.groupGuid or order.leader~=group.leaderGuid then
        state.fallen=nil
        return false
    end
    return not order.remote or available(frame,obs)
end

function M.decide(frame,obs,sequence,goal,anchor_of)
    if type(obs)~='table' or frame.input.observationSequence~=sequence or obs.sessionId~=frame.session_id then return {} end
    local self=(obs.players or {})[obs.selfGuid]
    local r=obs.recovery
    if not self or self.present~=true or self.aliveKnown~=true or type(r)~='table' then return {phase='waiting_for_actual_self'} end
    if alive(self) and r.active~=true then
        state={}
        if goal and #frame.pending==0 then
            local order=fallen_healer(goal,obs,sequence,true) or split_order(frame,goal,obs,sequence,anchor_of)
            if order then return order end
        elseif not goal then
            local answer=report(frame,obs,sequence,false)
            if answer then return answer end
        end
        return {phase='alive'}
    end
    if (M.tuning.battleground_maps or {})[obs.mapId] then return {phase='battleground_graveyard'} end
    if not valid_id(r.deathEpoch) then return {phase='waiting_for_observed_death_epoch'} end
    local now=frame.clock and frame.clock.monotonicMs
    if state.session~=obs.sessionId or state.self~=obs.selfGuid or state.epoch~=r.deathEpoch then
        state={session=obs.sessionId,self=obs.selfGuid,epoch=r.deathEpoch,observedAt=now,fallen=state.fallen}
    end
    local ordered=current_order(frame,obs,r,now)
    -- Keep time since this death across reloads and repeated recovery requests.
    state.deathAt=state.deathAt or state.observedAt or now
    if now and state.now and now<state.now then
        state.deathAt=now-math.max(0,state.now-state.deathAt)
        state.observedAt=now;state.ghostAt=now;state.retryAt=nil
    end
    state.now=now
    if state.ensureRequested then state.observedAt=now;state.retryAt=nil;state.ensureRequested=nil end
    if #frame.pending~=0 then return {phase='waiting_for_existing_action_custody'} end
    local function action(kind)
        return {capability=kind,sessionId=obs.sessionId,selfGuid=obs.selfGuid,deathEpoch=r.deathEpoch,
            expectedPositionRevision=self.positionRevision,observationSequence=sequence}
    end
    local function stop(phase)
        if valid_id(self.positionRevision) then return {phase=phase,action=action('stop_corpse')} end
        return {phase='waiting_for_stop_pose'}
    end
    if alive(self) then
        if r.active==true then return stop('alive_retiring_physical_motion') end
        state={};return {phase='alive'}
    end
    if self.healthKnown~=true then return {phase='waiting_for_actual_health'} end
    local offer=r.resurrectionOffer
    if offer and offer.deathEpoch==r.deathEpoch and valid_id(offer.revision) and valid_id(offer.casterGuid) then
        -- A later genuine server offer supersedes an earlier offer identity.
        -- Successful/uncertain response writes otherwise retain custody until
        -- actual life; an ACK or local age limit never proves resurrection.
        if state.accept_resurrection and state.accept_resurrection~=offer.revision then state.accept_resurrection=nil end
        if offer.responseAttempted==true or state.accept_resurrection==offer.revision then
            return {phase='waiting_for_actual_life_after_offer_acceptance'}
        end
        local member=false
        for _,p in ipairs((((obs.party or {}).group or {}).members or {})) do
            if p.guid==offer.casterGuid and p.online==true then member=true end
        end
        local within_age=M.tuning.offer_max_age_ms<=0 or tonumber(offer.ageMs or '0')<=M.tuning.offer_max_age_ms
        -- Per-actor editable exact GUID set. Empty by default; this extends
        -- party trust without accepting arbitrary outsiders or inventing offers.
        local trusted=type(M.tuning.trusted_offer_casters)=='table' and
            M.tuning.trusted_offer_casters[offer.casterGuid]==true
        if (member or trusted or M.tuning.offer_scope=='any_offer') and within_age then
            if (obs.navigation or {}).motionUnconfirmed==true then return {phase='waiting_for_actual_motion_before_offer'} end
            if r.active==true or r.motionPending==true then return stop('resurrection_offer_owned_stop') end
            local a=action('accept_resurrection');a.casterGuid=offer.casterGuid;a.expectedOfferRevision=offer.revision
            return {phase='accepting_observed_resurrection_offer',action=a}
        end
    elseif state.accept_resurrection then
        return {phase='waiting_for_actual_life_after_offer_acceptance'}
    end
    if M.tuning.deadline_ms>0 and now and state.observedAt and now-state.observedAt>=M.tuning.deadline_ms then
        if r.motionPending==true or r.active==true then return stop('configured_deadline_owned_stop') end
        return {phase='configured_deadline_reached'}
    end
    if r.ghostObserved~=true then
        if r.releaseAttempted==true or state.release_spirit then return {phase='waiting_for_actual_ghost'} end
        if self.health~=0 then return {phase='waiting_for_zero_health'} end
        if M.tuning.release_delay_ms>0 and (not now or not state.observedAt or now-state.observedAt<M.tuning.release_delay_ms) then return {phase='release_delay'} end
        local rescuer,party=observed_rescuer(obs,self)
        local unobserved,rescuerGone
        if rescuer then
            state.rescuer={guid=rescuer,party=party==true}
        elseif type(state.rescuer)=='table' and valid_id(state.rescuer.guid) then
            rescuerGone=remembered_rescuer_gone(obs,self,state.rescuer)
            if rescuerGone then state.rescuer=nil else rescuer=state.rescuer.guid;unobserved=true end
        end
        local instructed=release_instructed(obs) or ordered and not rescuer
        local group=(obs.party or {}).group or {}
        local own=classes.for_player(self)
        if not rescuer and not instructed and M.tuning.healer_waits_for_recovery~=false and
           group.known==true and group.inGroup==true and own and own.can_resurrect==true then
            local answer=report(frame,obs,sequence,true)
            if answer then return answer end
            -- No timer: the party has no other way back, so the body stays.
            return {phase='party_healer_waiting_for_recovery',releaseRequiresInstructionFrom='leader_or_healer'}
        end
        if rescuer and not instructed then
            -- resurrection_wait_ms<=0 (default): wait for the living healer for
            -- as long as one is present. A positive value is an opt-in limit.
            local limit=tonumber(M.tuning.resurrection_wait_ms) or 0
            local remaining=limit>0 and now and state.deathAt and limit-(now-state.deathAt) or nil
            if limit<=0 or not remaining or remaining>0 then
                return {phase='waiting_for_resurrection_offer',rescuerGuid=rescuer,remainingMs=remaining,
                    rescuerUnobserved=unobserved,releaseRequiresInstructionFrom='healer_or_leader'}
            end
        end
        local order=not rescuer and fallen_healer(goal,obs,sequence)
        if order then return order end
        return {phase='release_spirit',action=action('release_spirit'),rescuerGone=rescuerGone}
    end
    state.ghostAt=state.ghostAt or now
    if r.ghostMovementSupported==true and r.motionPending==true and r.active~=true and (obs.navigation or {}).motionUnconfirmed~=true then return stop('graveyard_stationary_baseline_stop') end
    if r.corpseEntryDestinationObserved==true and r.corpseMapId==self.mapId and not state.entryInterior then
        -- Only native scoped adjacent-entry evidence can release the exterior
        -- query reservation. Entry itself remains consumed for this death.
        state.entryInterior=true;state.query_corpse=nil
    end
    if r.corpseQueryKnown~=true then
        if r.corpseQueryPending==true or state.query_corpse then return {phase='waiting_for_actual_corpse_response'} end
        return {phase='query_corpse',action=action('query_corpse')}
    end
    if r.corpseFound~=true or not r.corpseLocation then return {phase='server_reports_no_reclaimable_corpse'} end
    if r.reclaimAttempted==true or state.reclaim_corpse then return {phase='waiting_for_actual_life_after_reclaim'} end
    if r.ghostMovementSupported~=true or self.positionKnown~=true or self.mapKnown~=true or not valid_id(self.positionRevision) then return {phase='waiting_for_supported_actual_ghost_pose'} end
    local nav=obs.navigation or {}
    if nav.motionUnconfirmed==true then return {phase='waiting_for_actual_motion_reconciliation'} end
    local location=r.corpseLocation
    if (r.corpseEntryAttempted==true or state.enter_corpse_instance) and not (r.corpseEntryDestinationObserved==true and r.corpseMapId==self.mapId) then
        return {phase='waiting_for_actual_life_or_dungeon_entry'}
    end
    if location.known~=true or location.mapKnown~=true or location.mapId~=self.mapId then return {phase='corpse_marker_not_on_current_map'} end
    if r.corpseMapId~=self.mapId then
        -- The server exterior marker is not the corpse. Select only a public
        -- entrance from this marker's map to the exact queried corpse map.
        local chosen,nearest
        for _,v in ipairs(r.corpseEntrances or {}) do
            if v.referenceOnly==true and (v.sourceMapId or 0)==self.mapId and (v.destinationMapId or 0)==r.corpseMapId and
               type(v.triggerId)=='number' and v.triggerId>0 then
                local d=distance(location,v)
                if not nearest or d<nearest then chosen,nearest=v,d end
            end
        end
        if not chosen then return {phase='corpse_dungeon_entrance_reference_unavailable'} end
        if not valid_id(r.corpseQueryRevision) then return {phase='waiting_for_query_revision'} end
        if state.retryAt and (not now or now<state.retryAt) then return route_wait(r,r.deathEpoch) end
        local a=action('approach_corpse');a.corpseQueryRevision=r.corpseQueryRevision;a.rangeYards=.25;a.triggerId=chosen.triggerId
        -- The server admits the entry anywhere inside the volume. Its centre
        -- usually lies past the walkable floor, so waiting to stand on it
        -- left the ghost wedged at the doorway.
        if distance(self,chosen)<=.25 or inside_volume(self,chosen,.3) then a.capability='enter_corpse_instance' end
        return {phase=a.capability=='enter_corpse_instance' and 'entering_queried_corpse_dungeon' or 'approaching_queried_dungeon_entrance',action=a}
    end
    local d=distance(self,location)
    if d>M.tuning.reclaim_range then
        if state.retryAt and (not now or now<state.retryAt) then return route_wait(r,r.deathEpoch) end
        if not valid_id(r.corpseQueryRevision) then return {phase='waiting_for_query_revision'} end
        local a=action('approach_corpse');a.corpseQueryRevision=r.corpseQueryRevision;a.rangeYards=M.tuning.reclaim_range
        return {phase='approaching_own_corpse',action=a}
    end
    if r.motionPending==true or r.active==true then return stop('corpse_arrival_stop') end
    if r.reclaimDelayKnown==true then
        if tonumber(r.reclaimDelayRemainingMs or '0')>0 then return {phase='waiting_for_observed_reclaim_delay'} end
    elseif not now or not state.ghostAt or now-state.ghostAt<M.tuning.unknown_reclaim_delay_ms then
        -- AzerothCore's source maximum is120s. This is editable conservative
        -- policy for a missing timer; the exact reclaim still faces the server.
        return {phase='waiting_for_unknown_reclaim_delay'}
    end
    local c=r.ownCorpse
    local cp=c and c.position
    if not c or not valid_id(c.guid) or c.ownerGuid~=obs.selfGuid or c.present~=true or c.flagsKnown~=true or
       (c.flags or 0)%2~=0 or not cp or cp.known~=true or cp.mapKnown~=true or cp.mapId~=self.mapId or
       not valid_id(cp.revision) or distance(cp,location)>2 or distance(self,cp)>M.tuning.reclaim_range then return {phase='waiting_for_actual_own_corpse'} end
    local a=action('reclaim_corpse');a.corpseGuid=c.guid;a.expectedCorpseRevision=cp.revision
    return {phase='reclaiming_own_corpse',action=a}
end
function M.export_state()return {version=1,data=state,exchange=exchange}end
function M.import_state(saved)
    if type(saved)~='table' or saved.version~=1 or type(saved.data)~='table' then return false end
    local q=saved.exchange
    if q~=nil and (type(q)~="table" or type(q.at)~="number" or type(q.untilMs)~="number" or
       q.untilMs<q.at or q.untilMs-q.at>report_lifetime or type(q.tag)~="string" or #q.tag>40 or
       type(q.members)~="table" or type(q.sight)~="table" or not q.members[q.self] or not q.members[q.leader] or
       type(q.dead)~="boolean" or not classes.get(q.class) or
       q.reportAt and (type(q.reportAt)~="number" or q.reportAt<q.at or q.reportAt>q.untilMs) or
       q.source and (q.goal or q.self==q.leader or not positive_id(q.source)) or
       not q.source and (not q.goal or q.self~=q.leader or type(q.serial)~="number" or q.serial<1)) then return false end
    state=saved.data;exchange=q
    return true
end
return M
