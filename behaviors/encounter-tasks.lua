-- Temporary script tasks. The host transports structured intent and finite
-- movement ownership; this module owns the task's conditions and lifecycle.
local M = {tuning={rooted_owner_aura_types={[26]=true},lease_ms=3000,renew_below_ms=1500,response_yards=10,anchor_yards=2,pull_regroup_yards=10,pull_min_range_yards=8,pull_range_padding=2,contact_age_ms=5000,ambush_ready_health=95,ambush_ready_mana=80}}
local state = {retired={}}
local instance_entry = encounter_instance_entry
local summoning = encounter_party_summon
local spell_request = encounter_spell_invocation
local function destination_task(kind) return kind=="enter_instance" or kind=="go_to" end
function M.supports(kind)
    return kind=="wait_here" or kind=="wait_for_pull" or destination_task(kind) or kind=="rally_to" or
        kind=="party_summon" or kind=="pull_back" or kind=="ranged_pull" or kind=="use_owned_key"
end
local function number(n) return type(n)=="number" and n==n and n>-math.huge and n<math.huge end
local function id(s) return type(s)=="string" and #s>0 and #s<=80 end
local function guid(s)
    if not id(s) or #s>20 or byte_at(s,1)==48 then return end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return end end
    if #s<20 or s<="18446744073709551615" then return s end
end
local function alive(p) return p and p.present==true and p.aliveKnown==true and p.alive==true end
local function revision(s) return s=="0" or guid(s) end
local function newer_revision(a,b)
    return revision(a) and revision(b) and (#a>#b or #a==#b and a>b)
end
local function key_task_id(s)
    if not id(s) or #s>48 then return false end
    for i=1,#s do local b=byte_at(s,i);if not (b>=48 and b<=57 or b>=65 and b<=90 or b>=97 and b<=122 or b==45 or b==95) then return false end end
    return true
end
local function position(p,map)
    if not p or p.present~=true or p.positionKnown~=true or p.mapKnown~=true or p.mapId~=map then return end
    local x,y,z=p.x or 0,p.y or 0,p.z or 0
    if number(x) and number(y) and number(z) then return {x=x,y=y,z=z} end
end
local function near(a,b,r)
    return a and b and (a.x-b.x)^2+(a.y-b.y)^2+(a.z-b.z)^2<=r*r
end
local function witnessed_position(player,map)
    if player and player.positionEstimated~=true and player.positionInferred~=true then return position(player,map) end
end
local function uint32(n) return number(n) and n>0 and n<=4294967295 and n%1==0 end
local function ranged_anchor(a)
    return type(a)=="table" and id(a.sessionId) and guid(a.selfGuid) and guid(a.visitId) and
        number(a.mapId) and a.mapId>=0 and a.mapId%1==0 and guid(a.positionRevision) and
        number(a.x) and number(a.y) and number(a.z)
end
local function same_anchor(a,b)
    return ranged_anchor(a) and ranged_anchor(b) and a.sessionId==b.sessionId and a.selfGuid==b.selfGuid and
        a.visitId==b.visitId and a.mapId==b.mapId and a.positionRevision==b.positionRevision and near(a,b,0)
end
-- Input must name the current stopped own pose, not arbitrary return XYZ.
-- Preserve received versus client-written provenance without inventing a route.
local function witness_anchor(o,sequence)
    local self=(o.players or {})[o.selfGuid];local nav=o.navigation or {}
    local p=position(self,o.mapId)
    if not alive(self) or not p or self.guid~=o.selfGuid or not guid(self.positionRevision) or
       self.positionInferred==true or self.movementKnown~=true or self.moving==true or self.swimming==true or
       nav.motionUnconfirmed==true or nav.bodyMovementSupported~=true then return end
    p.sessionId,p.selfGuid,p.visitId,p.mapId=o.sessionId,o.selfGuid,o.visitId,o.mapId
    p.positionRevision,p.sequence=self.positionRevision,sequence
    p.positionSource=self.positionEstimated==true and "client_written" or "received"
    if ranged_anchor(p) then return p end
end
local function finish(task,reason) task.finishing=task.finishing or reason end
-- The authored slot stays fixed across the exploration release and the fresh
-- movement lease. Accept a current own written pose and reject inferred splines.
local function arrival_slot_problem(task,obs)
    if obs.sessionId~=task.sessionId or obs.selfGuid~=task.selfGuid then return "body_changed" end
    if obs.visitId~=task.visitId or obs.mapId~=task.mapId then return "visit_changed" end
    local self=(obs.players or {})[obs.selfGuid]
    if self and self.aliveKnown==true and self.alive==false then return "dead" end
    local p=position(self,task.mapId)
    if not p or not alive(self) or self.guid~=task.selfGuid or self.movementKnown~=true or
       self.positionInferred==true or not guid(self.positionRevision) or type(obs.navigation)~="table" or
       obs.navigation.motionUnconfirmed==true then return "arrival_hold_position_unverified" end
    if self.moving==true or not near(p,task.routeGoal or task.anchor,task.arrivalDistance) then return "arrival_hold_position_changed" end
end
local function pop(task,status)
    state.last=status or {id=task.id,kind=task.kind,phase="complete",reason=task.finishing,
        targetGuid=task.targetGuid,tankGuid=task.tankGuid,spellId=task.spellId,contact=task.contact,cast=task.cast,
        anchor=task.returnAnchor or task.pullAnchor,maxOutwardYards=task.maxOutwardYards,parentId=task.parentId,arrival=task.arrival}
    if task.kind=="enter_instance" or task.kind=="go_to" and task.travelCleanup or task.kind=="party_summon" and task.pending then state.retired[task.id]={reason=task.finishing,task=task}
    else state.retired[task.id]=task.finishing end
    state.current=nil
end
-- Patrol ambush: the tank holds at its cubby anchor until the named patrol
-- member is observed within triggerYards of the firing point (or the anchor)
-- and every named companion patroller is at least avoidYards away from it.
-- Only then does the ordinary ranged pull walk out, cast and return.
local function ambush_valid(a,target)
    if type(a)~="table" or not number(a.triggerYards) or a.triggerYards<1 or a.triggerYards>45 or
       not number(a.maxPositionAgeMs) or a.maxPositionAgeMs<100 or a.maxPositionAgeMs>10000 or
       type(a.avoidGuids)~="table" or #a.avoidGuids>8 or
       #a.avoidGuids>0 and (not number(a.avoidYards) or a.avoidYards<=0 or a.avoidYards>80) or
       a.fired~=nil and type(a.fired)~="boolean" or a.closing~=nil and type(a.closing)~="boolean" or
       a.lastDistance~=nil and (not number(a.lastDistance) or a.lastDistance<0) or
       a.approaching~=nil and type(a.approaching)~="boolean" then return false end
    for i,g in ipairs(a.avoidGuids) do if not guid(g) or g==target then return false end end
    return true
end
local function ambush_request(v,target)
    if type(v)~="table" then return end
    local a={triggerYards=v.triggerYards,avoidYards=v.avoidYards,maxPositionAgeMs=v.maxPositionAgeMs or 2500,closing=v.closing,avoidGuids={}}
    if v.avoidGuids~=nil then
        if type(v.avoidGuids)~="table" then return end
        for i,g in ipairs(v.avoidGuids) do a.avoidGuids[i]=g end
    end
    if ambush_valid(a,target) then return a end
end
local function request(v)
    if not id(v.id) or v.ownerGuid~=nil and not guid(v.ownerGuid) or
       v.responseYards~=nil and (not number(v.responseYards) or v.responseYards<=0) or
       v.deadlineMonotonicMs~=nil and (not number(v.deadlineMonotonicMs) or v.deadlineMonotonicMs<0) then return end
    if v.task=="use_owned_key" then
        if not state.observed or not key_task_id(v.id) or not guid(v.keyGuid) or not guid(v.objectGuid) or
           not uint32(v.keyEntry) or not uint32(v.objectEntry) or not uint32(v.spellId) then return end
        return {id=v.id,kind=v.task,keyGuid=v.keyGuid,keyEntry=v.keyEntry,objectGuid=v.objectGuid,objectEntry=v.objectEntry,spellId=v.spellId}
    end
    if v.task=="pull_back" then
        if not guid(v.targetGuid) or not guid(v.tankGuid) or not uint32(v.spellId) or
           v.maxOutwardYards~=nil and (not number(v.maxOutwardYards) or v.maxOutwardYards<=0) or
           not v.deadlineMonotonicMs or v.targetGuid==v.tankGuid then return end
        return {id=v.id,kind=v.task,targetGuid=v.targetGuid,tankGuid=v.tankGuid,spellId=v.spellId,
            childId="pull:"..v.id,guideGuid=v.tankGuid,destinationGuid=v.tankGuid,maxOutwardYards=v.maxOutwardYards,
            responseYards=v.responseYards or M.tuning.pull_regroup_yards,deadline=v.deadlineMonotonicMs}
    end
    if v.task=="ranged_pull" then
        if not guid(v.targetGuid) or not uint32(v.spellId) or not ranged_anchor(v.anchor) or
           v.targetGuid==v.anchor.selfGuid or not state.observed or
           v.anchor.sessionId~=state.observed.sessionId or v.anchor.selfGuid~=state.observed.selfGuid or
           v.anchor.visitId~=state.observed.visitId or v.anchor.mapId~=state.observed.mapId or
           v.arrivalYards~=nil and (not number(v.arrivalYards) or v.arrivalYards<.5 or v.arrivalYards>3) then return end
        local a=state.observed.anchor
        if not same_anchor(a,v.anchor) then return end
        local ambush=v.ambush~=nil and ambush_request(v.ambush,v.targetGuid)
        if v.ambush~=nil and not ambush then return end
        local f=v.firingPoint
        if f~=nil and (type(f)~="table" or not number(f.x) or not number(f.y) or not number(f.z) or
           not near(a,f,30) or math.abs(a.z-f.z)>1) then return end
        return {id=v.id,kind=v.task,targetGuid=v.targetGuid,spellId=v.spellId,childId="ranged:"..v.id,
            sessionId=a.sessionId,selfGuid=a.selfGuid,visitId=a.visitId,mapId=a.mapId,returnAnchor=a,
            firingPoint=f and {x=f.x,y=f.y,z=f.z} or nil,outbound=f~=nil,ambush=ambush or nil,
            arrivalYards=v.arrivalYards or 1.5,deadline=v.deadlineMonotonicMs}
    end
    if v.task=="rally_to" then
        if not guid(v.guideGuid) or not v.deadlineMonotonicMs or
           v.destinationGuid~=nil and not guid(v.destinationGuid) then return end
        return {id=v.id,kind=v.task,guideGuid=v.guideGuid,destinationGuid=v.destinationGuid,
                responseYards=v.responseYards or 5,deadline=v.deadlineMonotonicMs}
    end
    if v.task=="wait_here" then
        if v.deadlineMonotonicMs~=nil or v.assist~=nil and type(v.assist)~="boolean" then return end
        return {id=v.id,kind=v.task,assist=v.assist}
    end
    return {id=v.id,kind="wait_for_pull",ownerGuid=v.ownerGuid,responseYards=v.responseYards,
            deadline=v.deadlineMonotonicMs,stage="requested"}
end

-- Explicit owned-key use shares the existing task slot and action ledger.
local function key_event(task,event)
    local op=task and task.keyPending;local r=event.receipt
    if not op or not r then return end
    local p=r.payload or {}
    if p.policy_request_id~=op.id or p.capability~=op.capability then return end
    task.keyReceipt=r
    if op.capability=="use_item_on_object" and type(p.result)=="table" then task.keyUse=p.result end
    if r.outcome=="unknown" or p.reconciliationRequired==true then task.keyUnknown=true;return end
    task.keyPending=nil
    if r.outcome=="not_dispatched" or r.outcome=="failed" then
        if op.capability=="release_interaction" then
            if r.outcome=="not_dispatched" then task.keyReleaseRefused=true;task.keyReleaseAfter=event.sequence or (state.observed or {}).sequence
            else task.keyUnknown=true end
        else finish(task,"key_operation_not_dispatched") end
        return
    end
    local result=p.result or {}
    if op.capability=="acquire_idle_interaction" then
        if r.outcome=="confirmed" and type(result.token)=="string" and result.token~="" and
           (result.state or {}).interactionOwner=="exploration" then task.token=result.token;task.keyStage="use"
        else task.keyUnknown=true end
    elseif op.capability=="release_interaction" then
        if p.phase=="interaction_released" and p.self_guid==task.selfGuid and p.visit_id==task.visitId then task.token=nil
        else task.keyUnknown=true end
    elseif op.capability=="use_item_on_object" then
        task.keyUse=result
        if result.transportWritten==true and result.writeUnconfirmed~=true then task.keyStage="receipt"
        else task.keyUnknown=true end
    elseif op.capability=="item_on_object_receipt" then
        task.keyUse=result
        if result.writeUnconfirmed==true then task.keyUnknown=true
        elseif result.serverFailureCode~=nil then finish(task,"key_realm_refused")
        else task.keyStage="observe_effect" end
    elseif op.capability=="owned_item_observation" then
        local w,k=result.world or {},result.keyring or {}
        if k.selfGuid~=task.selfGuid or k.visitRevision~=task.visitId or w.visitRevision~=task.visitId then finish(task,"key_observation_changed");return end
        local object
        for _,g in ipairs(w.requestedGameObjects or {}) do if g.guid==task.objectGuid then object=g end end
        if not object or object.entry~=task.objectEntry or object.present~=true or object.typeKnown~=true or object.gameObjectType~=0 or
           object.mapKnown~=true or object.mapId~=task.mapId or object.stateKnown~=true or object.flagsKnown~=true then finish(task,"key_door_unavailable");return end
        if task.keyStage=="observe_effect" then
            if object.state==0 and tonumber(k.worldPacketCount or "0")>tonumber(task.keyObservedPackets or "0") then
                task.keyEffect={kind="door_open_observed",objectGuid=object.guid,worldPacketCount=k.worldPacketCount}
                finish(task,"door_open_observed")
            else task.keyStage="receipt" end
            return
        end
        if object.state==0 then finish(task,"door_already_open");return end
        if object.state~=1 or k.known~=true or not guid(k.inventoryRevision) then finish(task,"key_inventory_unavailable");return end
        local source
        for _,i in ipairs(k.slots or {}) do
            if i.itemGuid==task.keyGuid and i.entry==task.keyEntry and i.metadataKnown==true and i.bag==255 and
               number(i.slot) and i.slot>=0 and i.slot<32 and number(i.stackCount) and i.stackCount>0 then source=i end
        end
        if not source or not guid(object.positionRevision) then finish(task,"selected_key_unavailable");return end
        task.keySource={bag=source.bag,slot=source.slot,itemGuid=source.itemGuid,entry=source.entry,count=source.stackCount}
        task.keyInventoryRevision=k.inventoryRevision;task.keyObjectRevision=object.positionRevision
        task.keyObservedPackets=k.worldPacketCount;task.keyStage="lease"
    end
end

local function clear_ranged_route(task)
    task.route,task.routeStatus,task.routeArrivalReady=nil,nil,nil
    if task.routeRead then task.routeRead.superseded=true end
end
local function ranged_read_event(task,event)
    if event.kind=="encounter_observation" and type(event.value)=="table" then
        local o=event.value;local p=(o.players or {})[o.selfGuid]
        -- The outer scheduler may suppress a replaced body's decide call.
        -- Latch a known replacement in event order before any unknown gap.
        if id(o.sessionId) and o.sessionId~=task.sessionId or guid(o.selfGuid) and o.selfGuid~=task.selfGuid then
            finish(task,"body_changed")
        elseif guid(o.visitId) and o.visitId~=task.visitId or number(o.mapId) and o.mapId~=task.mapId then
            finish(task,"visit_changed")
        end
        if o.sessionId~=task.sessionId or o.selfGuid~=task.selfGuid or o.visitId~=task.visitId or o.mapId~=task.mapId or
           not alive(p) or not position(p,o.mapId) or p.positionInferred==true or p.movementKnown~=true or
           (o.navigation or {}).motionUnconfirmed==true then clear_ranged_route(task) end
    end
    local op,r=task.routeRead,event.receipt
    if not op or not r or (r.payload or {}).policy_request_id~=op.id or (r.payload or {}).capability~=op.capability then return end
    op.receipt=r
    if r.outcome=="unknown" or r.outcome=="settled_unverified" or (r.payload or {}).reconciliationRequired then
        op.uncertain=true;task.route,task.routeStatus=nil,nil;return
    end
    if r.outcome~="confirmed" and r.outcome~="failed" and r.outcome~="not_dispatched" then return end
    task.lastRouteRead={operation=op,receipt=r};task.routeRead=nil
    if op.superseded or task.finishing then return end
    if r.outcome~="confirmed" then task.routeError=(r.payload or {}).error;finish(task,"route_read_refused");return end
    local result=(r.payload or {}).result
    if op.capability=="instance_entry_status" then
        local p=type(result)=="table" and result.position
        if type(result)~="table" or result.sessionId~=task.sessionId or result.selfGuid~=task.selfGuid or
           type(p)~="table" or p.known~=true or p.mapKnown~=true or p.mapId~=task.mapId or
           not guid(p.revision) or not number(p.x or 0) or not number(p.y or 0) or not number(p.z or 0) or
           result.motionUnconfirmed==true or result.moving==true or result.traveling==true then
            finish(task,"route_status_unavailable");return
        end
        task.routeStatus={position={x=p.x or 0,y=p.y or 0,z=p.z or 0,revision=p.revision},
            rawRevision=op.rawRevision,sequence=op.sequence}
    else
        local leg,reason
        if instance_entry and instance_entry.route_leg then leg,reason=instance_entry.route_leg(task,op,result,true) end
        if not leg or leg.serverPositionRevision~=op.rawRevision or not near(leg.start,op.from,.05) then
            task.routeError=reason;finish(task,reason or "route_reply_unbound");return
        end
        for _,point in ipairs(leg.plannedPoints) do
            if not near(point,task.returnAnchor,30) or math.abs(point.z-task.returnAnchor.z)>1 then
                finish(task,"route_leaves_local_pull_lane");return
            end
        end
        task.route={leg=leg,index=1,clientRevision=leg.start.revision,rawRevision=leg.serverPositionRevision,
            expected={x=leg.start.x,y=leg.start.y,z=leg.start.z},sequence=op.sequence,goal=op.goal}
    end
end

-- Party pull signals. The leader's Lua announces a pull with a WBPARTY1
-- addon message; each follower turns it into its own ordinary wait_for_pull
-- (or a cancel) through the same command path. A signal never replaces a task
-- the owner gave directly, and an old message is never acted on.
M.signal_tuning={max_age_ms=10000,response_yards=30}
local function signal_task(t)
    local i=t and t.id
    return type(i)=="string" and #i>4 and byte_at(i,1)==115 and byte_at(i,2)==105 and byte_at(i,3)==103 and byte_at(i,4)==58 -- "sig:"
end
local function party_signal(o)
    local party=o.party or {};local group=party.group or {};local leader=group.leaderGuid
    if not guid(leader) or leader==o.selfGuid or type(party.messages)~="table" then return end
    local seen=state.signals or {};state.signals=seen
    -- Sequences are local to the module epoch. If every received sequence is
    -- below the cursor, the module restarted: start counting again. The age
    -- limit still keeps an old message from being acted on.
    local newest=0
    for _,m in ipairs(party.messages) do newest=math.max(newest,tonumber(m.sequence) or 0) end
    if newest>0 and newest<(seen[leader] or 0) then seen[leader]=0 end
    local pick
    for _,m in ipairs(party.messages) do
        local sequence=tonumber(m.sequence)
        if m.senderGuid==leader and sequence and sequence>(seen[leader] or 0) then
            seen[leader]=sequence
            if (tonumber(m.ageMs) or 0)<=M.signal_tuning.max_age_ms then pick=m end
        end
    end
    if not pick or type(pick.fields)~="table" then return end
    local f=pick.fields
    if not key_task_id(f[2] or "") or #f[2]>40 then return end
    local sid="sig:"..f[2]
    local busy=state.current and not signal_task(state.current) or state.next and not signal_task(state.next)
    if f[1]=="pull" and #f>=3 and guid(f[3]) then
        if busy then state.signalIgnored={id=sid,reason="owner_task_active"};return end
        local yards=tonumber(f[4] or "") or M.signal_tuning.response_yards
        if yards<=0 or yards>40 then yards=M.signal_tuning.response_yards end
        return {task="wait_for_pull",id=sid,ownerGuid=leader,responseYards=yards}
    elseif f[1]=="done" or f[1]=="abort" then
        return {task="cancel_task",id=sid}
    end
end

function M.on_event(event)
    if event.kind=="encounter_observation" and type(event.value)=="table" then
        local o=event.value
        state.observed={sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,mapId=o.mapId,
                        followRevision=(o.navigation or {}).followRevision,sequence=event.sequence}
        state.observed.anchor=witness_anchor(o,event.sequence)
        local signal=party_signal(o)
        if signal then M.on_event({kind="command",value=signal}) end
    end
    local task=state.current
    if task and (task.parentId or task.holdId and task.arrivalPending) and event.kind=="encounter_observation" and
       type(event.value)=="table" then
        finish(task,arrival_slot_problem(task,event.value))
    end
    if task and task.kind=="use_owned_key" then key_event(task,event) end
    if summoning then summoning.on_event(task and task.kind=="party_summon" and task or nil,event) end
    if task and destination_task(task.kind) and instance_entry then instance_entry.on_event(task,event) end
    if task and task.kind=="ranged_pull" then ranged_read_event(task,event) end
    local receipt=event.receipt
    if task and task.kind=="ranged_pull" and task.returnPending and receipt then
        local p=receipt.payload or {};local op=task.returnPending
        if p.policy_request_id==op.id and p.capability=="move_body" and
           (p.self_guid==task.selfGuid and p.visit_id==task.visitId and p.sequence_id==op.sequence or
            receipt.outcome=="not_dispatched" and p.admissionRejected==true and p.transport_written==false) then
            op.receipt=receipt
            if not p.reconciliationRequired and (receipt.outcome=="failed" or receipt.outcome=="not_dispatched") then
                op.refused=true;finish(task,"return_step_refused")
            elseif (receipt.outcome=="confirmed" or receipt.outcome=="settled_unverified") and
                   p.transport_written==true and (p.phase=="body_input_written" or p.phase=="body_settled_written") and
                   not p.grpc_status and not p.reconciliationRequired then op.settled=true end
        end
    end
    if task and task.aimRequest and receipt then
        local p=receipt.payload or {}
        if p.policy_request_id==task.aimRequest and p.capability=="approach_target" and guid(receipt.action_id) and
           (not task.aimReceipt or task.aimReceipt.action_id==receipt.action_id) and
           (p.self_guid==task.selfGuid and p.target_guid==task.targetGuid and p.visit_id==task.visitId or
            receipt.outcome=="not_dispatched" and p.admissionRejected==true and p.transport_written==false) then
            task.aimReceipt=receipt
            if task.maxOutwardYards then
                task.aimReceiptSequence=event.sequence
                local raw=task.aimFrom and task.aimFrom.revision
                if p.transport_written==true and (not task.pullWrittenRevision or newer_revision(raw,task.pullWrittenRevision)) then
                    task.pullWrittenRevision=raw
                end
            end
            if receipt.outcome=="not_dispatched" and p.transport_written==false then finish(task,"pull_aim_not_dispatched") end
        end
    end
    if task and not destination_task(task.kind) and task.operation and receipt then
        local p=receipt.payload or {}
        local op=task.operation
        if p.capability=="movement_owner" and p.owner==op.owner and p.mode==op.mode and
           (not task.parentId or p.policy_request_id==op.requestId) then
            if receipt.outcome=="confirmed" then
                local result=p.result or {}
                if op.mode=="release" then
                    if task.parentId and (result.sessionId~=task.sessionId or result.selfGuid~=task.selfGuid or
                       not result.movementOwner or result.movementOwner.active==true or
                       not newer_revision(result.movementOwner.revision,task.holdRevision)) then
                        task.uncertain=true
                    else
                        task.token=nil
                        if op.handoff then task.aimReleased=true else task.released=true end
                    end
                elseif type(result.token)=="string" and #result.token>0 then
                    if task.parentId then
                        local body=result.state or {}
                        local lease=body.movementOwner or {}
                        if body.sessionId~=task.sessionId or body.selfGuid~=task.selfGuid or lease.active~=true or
                           lease.owner~=op.owner or not guid(lease.revision) or
                           op.mode=="renew" and (result.token~=task.token or lease.revision~=task.holdRevision) then
                            task.uncertain=true
                        else
                            task.holdRevision=lease.revision
                            if (body.interactionOwner or "")~="" then finish(task,"arrival_hold_interaction_occupied") end
                        end
                    end
                    if not task.uncertain then task.token=result.token;task.granted=true end
                else task.uncertain=true end
                task.operation=nil
            elseif receipt.outcome=="not_dispatched" or receipt.outcome=="failed" and not task.parentId then
                task.operation=nil;task.refusal=p.error or receipt.outcome
                if task.parentId then
                    if op.mode=="release" then task.holdReleaseRefused=true end
                    finish(task,"arrival_hold_"..op.mode.."_refused")
                end
                if op.mode=="renew" and not task.parentId then task.token=nil end
            elseif receipt.outcome=="settled_unverified" or receipt.outcome=="unknown" or task.parentId and receipt.outcome=="failed" then
                task.operation=nil;task.uncertain=true;task.uncertainUntil=nil
            end
            if task.parentId and task.uncertain then task.unconfirmedOwnership={operation=op,receipt=receipt} end
        end
    end
    if task and task.kind=="pull_back" and task.childQueued and spell_request and spell_request.request_status then
        task.cast=spell_request.request_status(task.childId) or task.cast
    end
    if event.kind~="command" or type(event.value)~="table" then return true end
    local v=event.value
    if v.task=="resume_follow" then
        if task and (task.kind=="wait_here" or task.kind=="wait_for_pull" or task.holdId) then finish(task,"follow_requested") end
        if state.next and (state.next.kind=="wait_here" or state.next.kind=="wait_for_pull" or state.next.holdId) then
            state.retired[state.next.id]="follow_requested";state.next=nil
        end
    elseif v.task=="cancel_task" or v.task=="wait_for_pull" and v.cancel==true then
        if task and (v.id==nil or v.id==task.id or v.id==task.parentId) then
            finish(task,"canceled")
            if not task.sessionId and not task.operation then pop(task) end
        end
        if state.next and (v.id==nil or v.id==state.next.id) then
            state.retired[state.next.id]="canceled";state.next=nil
        end
    elseif M.supports(v.task) then
        local next_task
        if v.task=="party_summon" then next_task=summoning and summoning.request(v)
        elseif destination_task(v.task) then
            next_task=instance_entry and instance_entry.request(v,state.observed)
            if next_task and v.task=="go_to" and v.onArrival~=nil then
                local h=v.onArrival
                if type(h)=="table" and h.task=="wait_here" and id(h.id) and h.id~=v.id and not state.retired[h.id] and
                   (not task or h.id~=task.id) and (not state.next or h.id~=state.next.id) and
                   (v.deadlineMonotonicMs==nil or number(v.deadlineMonotonicMs) and v.deadlineMonotonicMs>=0) then
                    next_task.holdId=h.id;next_task.deadline=v.deadlineMonotonicMs
                else next_task=nil end
            end
        else next_task=request(v) end
        if not next_task then state.inputError="invalid_"..v.task.."_intent"
        elseif not state.retired[next_task.id] and (not task or task.id~=next_task.id) then
            if task then finish(task,"superseded") end
            if state.next then state.retired[state.next.id]="superseded_before_start" end
            next_task.requested=state.observed
            state.next=next_task;state.inputError=nil
        end
    elseif task and (v.supersedes==task.id or task.parentId and v.supersedes==task.parentId) then finish(task,"superseded") end
    return true
end

local function action(obs,task,mode)
    return {capability="movement_owner",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
            owner="task:"..task.id,mode=mode,token=mode~="acquire" and task.token or nil,
            leaseMs=mode~="release" and M.tuning.lease_ms or nil}
end
local function status(task,phase)
    return {id=task.id,kind=task.kind,phase=phase,ownerGuid=task.ownerGuid,assist=task.assist,
            guideGuid=task.guideGuid,destinationGuid=task.destinationGuid,
            targetGuid=task.targetGuid,tankGuid=task.tankGuid,spellId=task.spellId,contact=task.contact,cast=task.cast,
            anchor=task.returnAnchor or task.anchor or task.pullAnchor,maxOutwardYards=task.maxOutwardYards,responseYards=task.responseYards,reason=task.finishing,
            firingPoint=task.firingPoint,ambush=task.ambush,deadlineMonotonicMs=task.deadline,error=task.refusal,parentId=task.parentId,arrival=task.arrival,
            routeError=task.routeError,route=task.route and {pointIndex=task.route.index,pointCount=task.route.leg.pointCount,
                plannedNextPoint=task.route.leg.plannedPoints[task.route.index],rawPositionRevision=task.route.rawRevision,
                clientPositionRevision=task.route.clientRevision,visitId=task.route.leg.visitId}}
end
local function fresh_position(npc,map,max_age)
    local age=npc and tonumber(npc.positionAgeMs)
    if not age or age>max_age then return end
    return position(npc,map)
end
-- The ambush fires only for a rested party: every observed, present member
-- alive, out of combat and topped up. Unobserved members stay unknown.
local function ambush_unready(obs)
    local group=(obs.party or {}).group or {}
    local members=group.known==true and group.inGroup==true and group.members or {{guid=obs.selfGuid}}
    for _,m in ipairs(members) do
        local p=m.online~=false and (obs.players or {})[m.guid]
        if p and p.present==true and (m.guid==obs.selfGuid or p.mapKnown~=true or p.mapId==obs.mapId) then
            if p.aliveKnown==true and p.alive~=true or p.combatKnown==true and p.inCombat==true or
               p.healthKnown==true and (p.maxHealth or 0)>0 and (p.health or 0)*100<p.maxHealth*M.tuning.ambush_ready_health or
               p.powerKnown==true and (p.powerType or 0)==0 and (p.maxPower or 0)>0 and (p.power or 0)*100<p.maxPower*M.tuning.ambush_ready_mana then
                return m.guid
            end
        end
    end
end
local function ambush_wait(task,obs,in_combat)
    local a=task.ambush
    if in_combat then finish(task,"combat_before_ambush");return end
    local npc=(obs.targets or {})[task.targetGuid]
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    -- A patroller walks out of view and back; only an observed death or an
    -- observed unattackable target ends the ambush.
    if npc and npc.present==true and npc.aliveKnown==true and npc.alive==false then finish(task,"pull_target_dead");return end
    if alive(npc) and (npc.attackable~=true or npc.protected==true) then finish(task,"pull_target_unavailable");return end
    if not alive(npc) then a.distance,a.lastDistance,a.approaching=nil,nil,nil;return waiting("waiting_for_patrol_position") end
    if npc.engaged==true then finish(task,"ambush_target_already_engaged");return end
    local from=task.firingPoint or task.returnAnchor
    local p=fresh_position(npc,obs.mapId,a.maxPositionAgeMs)
    if not p then a.distance=nil;return waiting("waiting_for_patrol_position") end
    local d=math.sqrt((p.x-from.x)^2+(p.y-from.y)^2+(p.z-from.z)^2)
    -- A patroller already walking away leaves range while the tank walks out:
    -- with closing=true only a patroller whose last changed reading was nearer
    -- fires. Repeated or briefly stale readings keep the observed direction;
    -- losing sight of it forgets the direction.
    local prev=a.lastDistance
    if prev==nil or math.abs(d-prev)>=.25 then
        a.approaching=prev~=nil and d<prev or nil
        a.lastDistance=d
    end
    a.distance=math.floor(d+.5)
    a.unready=ambush_unready(obs)
    if a.unready then return waiting("waiting_for_party_ready") end
    if d>a.triggerYards then return waiting("waiting_for_patrol_in_range") end
    if a.closing==true and a.approaching~=true then return waiting("waiting_for_patrol_closing") end
    for _,g in ipairs(a.avoidGuids) do
        local other=(obs.targets or {})[g]
        if alive(other) then
            local q=fresh_position(other,obs.mapId,a.maxPositionAgeMs)
            -- A visible companion with no fresh position is unknown, not clear.
            if not q or (q.x-from.x)^2+(q.y-from.y)^2+(q.z-from.z)^2<a.avoidYards^2 then
                a.blockedBy=g;return waiting("waiting_for_patrol_separation")
            end
        end
    end
    a.blockedBy=nil;a.fired=true
end

-- Generic learned shot, once. GO starts withdrawal; contact/effect are separate
-- evidence. No facing/range refusal, timeout or UNKNOWN authorizes another shot.
local function ranged_route_step(task,obs,sequence,destination,p,can_act)
    local self=(obs.players or {})[obs.selfGuid]
    local view={task=task,hold=true,status=status(task,task.outbound and "routing_to_authored_firing_point" or "routing_to_anchor")}
    local route=task.route
    if route and (route.rawRevision~=self.positionRevision or not near(route.expected,p,.05) or
       self.positionEstimated==true and self.writtenPositionRevision~=route.clientRevision or not near(route.goal,destination,0)) then
        clear_ranged_route(task);route=nil
    end
    if route then
        if sequence==route.sequence then view.status.phase="waiting_for_route_observation";return view end
        local points=route.leg.plannedPoints
        -- Consume only corners actually reached by this body. Dense/duplicate
        -- geometry may share a point; no endpoint lookahead cuts a corner.
        while route.index<=#points do
            local q=points[route.index]
            local dx,dy=p.x-q.x,p.y-q.y
            if dx*dx+dy*dy>.05*.05 or math.abs(p.z-q.z)>1 then break end
            route.index=route.index+1
        end
        if route.index>#points then
            clear_ranged_route(task)
            task.routeArrivalReady=near(p,destination,task.arrivalYards)==true or nil
            if near(route.leg.start,p,.05) and not task.routeArrivalReady then finish(task,"route_leg_no_progress") end
            view.status.phase="replanning_route_leg";return view
        end
        if can_act then
            view.action=encounter_movement.anchor_step(obs,sequence,points[route.index],
                {token=task.token,owner="task:"..task.id,sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId,mapId=task.mapId})
            view.from,view.positionRevision,view.clientRevision=p,self.positionRevision,route.clientRevision
            if not view.action then view.status.phase="route_corner_ground_step_unavailable" end
        end
        view.status=status(task,view.status.phase)
        return view
    end
    if not instance_entry or not instance_entry.route_leg then finish(task,"route_waypoint_mechanic_unavailable");return view end
    local known=task.routeStatus
    if known and (known.rawRevision~=self.positionRevision or not near(known.position,p,.05) or
       self.positionEstimated==true and self.writtenPositionRevision~=known.position.revision) then
        task.routeStatus=nil;known=nil
    end
    local a={capability=known and "plan_route_leg" or "instance_entry_status",sessionId=task.sessionId,selfGuid=task.selfGuid,visitId=task.visitId}
    if known then
        a.expectedPositionRevision=known.position.revision;a.mapId=task.mapId
        a.x,a.y,a.z=destination.x,destination.y,destination.z
    end
    view.status.phase=known and "planning_current_route_leg" or "reading_route_start"
    view.routeQuery={capability=a.capability,sequence=sequence,rawRevision=self.positionRevision,
        expectedPositionRevision=a.expectedPositionRevision,from=known and known.position or nil,
        goal={x=destination.x,y=destination.y,z=destination.z}}
    view.action=can_act and a or nil
    return view
end

local function ranged_pull_step(task,obs,frame,can_act)
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    if not spell_request then finish(task,"pull_spell_mechanic_unavailable");return end
    if task.outbound then return end
    if task.childQueued then
        task.cast=spell_request.request_status(task.childId) or task.cast
        local c=task.cast;local r=c and c.receipt
        local npc=(obs.targets or {})[task.targetGuid]
        if c and c.current and not c.issued and (not alive(npc) or npc.attackable~=true or npc.protected==true) then
            finish(task,"pull_target_unavailable");return
        end
        if r and r.effectObserved==true and r.targetGuid==task.targetGuid then
            task.contact={kind="observed_spell_effect",targetGuid=task.targetGuid,actionId=r.actionId}
        end
        if c and (c.current or c.pendingCleanup) or #frame.pending~=0 then
            return waiting(c and c.phase=="outcome_unknown" and "pull_cast_outcome_unknown" or "waiting_for_pull_cast_custody")
        end
        if not r or r.serverCastGo~=true then finish(task,"pull_cast_without_observed_go");return end
        if not task.returning then clear_ranged_route(task);task.routeRequired=nil;task.returning=true end
        return
    end
    local self=(obs.players or {})[obs.selfGuid];local npc=(obs.targets or {})[task.targetGuid]
    local rank=(obs.spells or {})[tostring(task.spellId)];local nav=obs.navigation or {}
    if not alive(npc) or npc.attackable~=true or npc.protected==true then finish(task,"pull_target_unavailable");return end
    if not alive(self) or not position(self,obs.mapId) or self.positionInferred==true or
       self.movementKnown~=true or nav.motionUnconfirmed==true then return waiting("waiting_for_pull_body_witness") end
    if not near(position(self,obs.mapId),task.returnAnchor,30) then finish(task,"return_anchor_outside_local_lane");return end
    if not rank or rank.known~=true or rank.metadataKnown~=true or rank.ready~=true or rank.available~=true then
        return waiting("waiting_for_learned_pull_spell")
    end
    if not can_act or spell_request.pending() then return waiting("waiting_for_spell_custody") end
    spell_request.on_event({kind="command",value={task="cast_spell",id=task.childId,spellId=task.spellId,
        targets={mask=2,objectGuid=task.targetGuid},requirements={stationary=true}}})
    local child=spell_request.request_status(task.childId)
    if not child or not child.current or child.spellId~=task.spellId or
       not child.targets or child.targets.objectGuid~=task.targetGuid then finish(task,"pull_child_not_admitted");return end
    task.childQueued=true;task.cast=child
    return waiting("waiting_for_pull_cast_custody")
end
-- An Ironbark-style root (Entangling Roots 28858: dispel type none) strands the
-- tank short of the anchor; nobody can remove it. When the owner carries a
-- harmful root aura while an engaged enemy is alive, the hold ends and the
-- party resumes ordinary following/combat at the rooted owner.
local function owner_rooted_in_combat(obs,task,targets)
    local owner=task.ownerGuid or (obs.navigation or {}).ownerGuid
    if not guid(owner) then return end
    local rooted
    for _,set in ipairs((obs.support or {}).playerAuras or {}) do
        if set.targetGuid==owner then
            for _,aura in ipairs(set.auras or {}) do
                if aura.negative==true then
                    for _,kind in ipairs(aura.auraTypes or {}) do
                        if M.tuning.rooted_owner_aura_types[kind] then rooted=true end
                    end
                end
            end
        end
    end
    if not rooted then return end
    for target,npc in pairs(targets or {}) do
        if npc.engaged==true and alive(npc) then return target end
    end
end
local function pulled_to_anchor(obs,task,targets)
    for target,npc in pairs(targets or {}) do
        local attack=(obs.engagement or {})[target]
        if npc.engaged==true and alive(npc) and attack and
           (attack.victimGuid==task.ownerGuid or target==obs.observedOwnerFocus) and
           near(task.anchor,position((obs.targets or {})[target],obs.mapId),task.responseYards) then return target end
    end
end

-- Directed one-shot pull: exact observed target/rank, then ordinary movement
-- back toward the witnessed tank. No retry is inferred from GO, ACK or a
-- timeout. Spacing and evidence horizons are editable policy, not host rules.
local function attack_victim(obs,target)
    local npc=(obs.targets or {})[target]
    local a=npc and npc.attackObservation
    local age=a and tonumber(a.ageMs or "0")
    if not alive(npc) or not a or a.victimKnown~=true or not guid(a.victimGuid) or
       not number(age) or age<0 or age>M.tuning.contact_age_ms or
       a.targetKnown==true and a.targetGuid~=a.victimGuid then return end
    return a.victimGuid
end
local function returned_pull_aim(task)
    local r=task.aimReceipt
    local p=type(r)=="table" and r.payload
    return type(p)=="table" and r.outcome=="settled_unverified" and not p.grpc_status and not p.reconciliationRequired and
        (p.phase=="transport_written" and p.transport_written==true or
         p.phase=="dispatch_unconfirmed_no_retry" and p.transport_written==false or
         p.phase=="movement_checkpoint_pending" and p.native_movement_phase=="approaching" and p.transport_written==false and
             not p.transport_outcome_unknown and not p.correlation_ambiguous)
end
local function pull_position_after_aim(task,self,sequence)
    if not task.maxOutwardYards or not task.aimRequest then return true end
    if not returned_pull_aim(task) or not newer_revision(sequence,task.aimReceiptSequence) then return false end
    -- A written stride has no coordinates in its receipt. A subsequent own
    -- written pose or a newer received World position supplies the endpoint.
    return self.positionEstimated==true or not task.pullWrittenRevision or
        newer_revision(self.positionRevision,task.pullWrittenRevision)
end
local function pull_aim(task,obs,sequence,self,rank,from,to)
    local range=math.max(M.tuning.pull_min_range_yards,rank.maxRange-M.tuning.pull_range_padding)
    -- The ready row names the target and range but has no endpoint revisions.
    -- SET_FACING preserves both LOS endpoints. A changed endpoint needs a new check.
    local moved=not near(task.aimFrom,from,0) or not near(task.aimTo,to,0)
    local check=(self.positionEstimated==true or task.aimReceipt~=nil) and (not returned_pull_aim(task) or
        (obs.targetMovement or {}).phase~="in_position" or moved) or task.maxOutwardYards and task.childQueued and moved
    return encounter_movement.for_spell(obs,sequence,task.targetGuid,rank,
        {rangeYards=range,requireFacing=true,recheck=check})
end
local function pull_lane_allows(task,tank,tankAt,from,to,rank,step)
    local limit=task.maxOutwardYards
    if not limit then return true end
    local anchor=task.pullAnchor
    if tank.guid~=task.tankGuid or tank.movementKnown~=true or tank.moving==true or not near(anchor,tankAt,0) or
       not rank or not number(rank.maxRange) or not near(anchor,to,limit+rank.maxRange) then return false end
    if step then
        -- A stopped finite-owner ground approach advances at most 0.2 s at
        -- 14 yd/s. Reserve three yards in every direction, including detours.
        -- Other recovery moves do not have that same bound.
        if step.capability~="approach_target" or step.targetGuid~=task.targetGuid then return false end
        limit=limit-3
    end
    return limit>=0 and near(anchor,from,limit)
end
local function pull_step(task,obs,frame,sequence,can_act)
    task.pullReady=nil
    local players=obs.players or {}
    local self,tank=players[obs.selfGuid],players[task.tankGuid]
    local npc=(obs.targets or {})[task.targetGuid]
    local function waiting(phase) return {task=task,hold=true,status=status(task,phase)} end
    if not spell_request or not spell_request.request_status then finish(task,"pull_spell_mechanic_unavailable");return end
    if task.tankGuid==obs.selfGuid or task.targetGuid==obs.selfGuid then finish(task,"self_target");return end
    local nav=obs.navigation or {}
    local from=position(self,obs.mapId)
    if not alive(self) or not from or self.positionInferred==true or
       task.maxOutwardYards and (self.guid~=obs.selfGuid or not guid(self.positionRevision)) or self.positionEstimated==true and
       (self.guid~=obs.selfGuid or not guid(self.positionRevision) or self.movementKnown~=true or nav.motionUnconfirmed==true) then
        return waiting("waiting_for_pull_body_witness")
    end
    if task.maxOutwardYards then from.revision=self.positionRevision end
    local tankAt=witnessed_position(tank,obs.mapId)
    if not alive(tank) or not tankAt then
        if task.sessionId then finish(task,"tank_witness_lost");return end
        return waiting("waiting_for_visible_tank")
    end
    local to=witnessed_position(npc,obs.mapId)
    if not alive(npc) or not to or npc.attackable~=true or task.maxOutwardYards and npc.guid~=task.targetGuid then
        finish(task,"pull_target_unavailable");return
    end
    if not task.sessionId then
        if task.maxOutwardYards then
            if tank.guid~=task.tankGuid or tank.movementKnown~=true or tank.moving==true then
                return waiting("waiting_for_stationary_pull_tank")
            end
            task.pullAnchor=tankAt
        end
        task.sessionId,task.selfGuid,task.visitId,task.mapId=obs.sessionId,obs.selfGuid,obs.visitId,obs.mapId
    end
    local victim=attack_victim(obs,task.targetGuid)
    local unengaged=npc.engaged~=true and type(npc.attackObservation)=="table" and npc.attackObservation.victimKnown~=true
    task.pullReady=true
    if task.childQueued then
        task.cast=spell_request.request_status(task.childId) or task.cast
        local receipt=task.cast and task.cast.receipt
        if not task.contact and task.cast and (task.cast.issued or receipt) and (victim==obs.selfGuid or victim==task.tankGuid) then
            task.contact={kind="observed_attack",targetGuid=task.targetGuid,victimGuid=victim}
        elseif not task.contact and receipt and receipt.effectObserved==true and receipt.targetGuid==task.targetGuid then
            task.contact={kind="observed_spell_effect",targetGuid=task.targetGuid,actionId=receipt.actionId}
        end
        if task.cast and task.cast.current or task.cast and task.cast.pendingCleanup or #frame.pending~=0 then
            local view=waiting(task.cast and task.cast.phase=="outcome_unknown" and "pull_cast_outcome_unknown" or "waiting_for_pull_cast_custody")
            if can_act and task.cast and task.cast.current and not task.cast.issued and self.movementKnown==true and
               self.moving~=true and nav.motionUnconfirmed~=true and unengaged and npc.protected~=true then
                local rank=(obs.spells or {})[tostring(task.spellId)]
                if not pull_position_after_aim(task,self,sequence) then return view end
                if not pull_lane_allows(task,tank,tankAt,from,to,rank) then finish(task,"pull_outward_lane_unavailable");return end
                if not task.maxOutwardYards and self.positionEstimated~=true and not task.aimReceipt and not task.childAim then
                    view.pullCastReady=true
                elseif (returned_pull_aim(task) or task.maxOutwardYards and not task.aimRequest) and rank and rank.ready==true and number(rank.maxRange) and
                       not near(from,to,math.max(rank.minRange or 0,M.tuning.pull_min_range_yards)) then
                    local result=pull_aim(task,obs,sequence,self,rank,from,to)
                    view.pullCastReady=result.ready
                    local prep=task.cast.preparation
                    -- The bounded recheck can only replace the child's actual
                    -- proposed cast in pull_spell_proposal, after its lease check.
                    if not result.ready and (task.maxOutwardYards or prep and prep.phase=="stationary_cast_ready") and
                       (not near(task.aimFrom,from,0) or not near(task.aimTo,to,0) or task.maxOutwardYards and not task.aimRequest) then
                        if not pull_lane_allows(task,tank,tankAt,from,to,rank,result.action) then finish(task,"pull_outward_lane_unavailable");return end
                        view.aimRecheck,view.aimFrom,view.aimTo=result.action,from,to
                    end
                end
            end
            return view
        end
        if not task.cast then finish(task,"pull_cast_state_unavailable");return end
        if not task.contact then
            if receipt and (receipt.outcome=="failed" or receipt.outcome=="not_dispatched") then finish(task,"pull_cast_refused");return end
            return waiting("waiting_for_real_pull_contact")
        end
        task.pullReady=true
        if victim==task.tankGuid then finish(task,"tank_handoff_observed") end
        return -- Return through the same ordinary rally/lease path below, even in combat.
    end
    if spell_request.request_status(task.childId) then finish(task,"pull_child_id_already_used");return end
    if npc.protected==true then finish(task,"pull_target_protected");return end
    if not unengaged then
        finish(task,"pull_requires_unengaged_target");return
    end
    local rank=(obs.spells or {})[tostring(task.spellId)]
    if not rank or rank.known~=true or rank.metadataKnown~=true or rank.capability~="offense" or
       rank.weaponStrike==true or not number(rank.directDamage) or rank.directDamage<=0 or
       not number(rank.maxRange) or rank.maxRange<=M.tuning.pull_min_range_yards then
        finish(task,"known_single_ranged_damage_spell_required");return
    end
    if rank.ready~=true then return waiting("waiting_for_exact_pull_spell") end
    if spell_request.pending() then return waiting("waiting_for_existing_spell_request") end
    task.pullReady=true
    local owner=nav.movementOwner or {}
    if nav.motionUnconfirmed==true then return waiting("waiting_for_pull_motion_confirmation") end
    if ((self.positionEstimated==true or task.maxOutwardYards) and task.aimRequest or task.aimReceipt) and not returned_pull_aim(task) then
        return waiting("waiting_for_pull_aim_receipt")
    end
    if not pull_position_after_aim(task,self,sequence) then return waiting("waiting_for_pull_position_after_aim") end
    if task.maxOutwardYards and (self.movementKnown~=true or self.moving==true) then return waiting("waiting_for_stationary_pull_position") end
    local result=pull_aim(task,obs,sequence,self,rank,from,to)
    if not pull_lane_allows(task,tank,tankAt,from,to,rank,result.action) then finish(task,"pull_outward_lane_unavailable");return end
    if not result.ready then
        if not task.token then
            if owner.active==true then return waiting("movement_owned_elsewhere") end
            local view=waiting("acquiring_pull_aim_ownership");view.action=can_act and action(obs,task,"acquire") or nil;return view
        end
        if (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            local view=waiting("renewing_pull_aim_ownership");view.action=can_act and action(obs,task,"renew") or nil;return view
        end
        local view=waiting("positioning_exact_pull_spell")
        view.action,view.aimFrom,view.aimTo=can_act and result.action or nil,from,to
        return view
    end
    if near(from,to,math.max(rank.minRange or 0,M.tuning.pull_min_range_yards)) then
        finish(task,"pull_target_too_close");return
    end
    if self.movementKnown~=true or self.moving==true then return waiting("waiting_for_stationary_pull_position") end
    if task.token then
        local view=waiting("releasing_pull_aim_for_spell");view.releaseForCast=true
        view.action=can_act and action(obs,task,"release") or nil;return view
    end
    if owner.active==true then return waiting("waiting_for_pull_aim_release") end
    if can_act then
        spell_request.on_event({kind="command",value={task="cast_spell",id=task.childId,spellId=task.spellId,
            targets={mask=2,objectGuid=task.targetGuid},requirements={stationary=true}}})
        local child=spell_request.request_status(task.childId)
        local b=child and child.binding
        if not child or child.current~=true or child.spellId~=task.spellId or
           not child.targets or child.targets.objectGuid~=task.targetGuid or child.targets.mask~=2 or
           not b or b.sessionId~=obs.sessionId or b.selfGuid~=obs.selfGuid or b.visitId~=obs.visitId then
            finish(task,"pull_child_request_not_accepted");return
        end
        task.childQueued=true;task.cast=child
        -- An already-ready raw lane can arm the child without a task-owned
        -- approach. Keep the endpoints so a moving patrol must recheck LOS.
        if task.maxOutwardYards and not task.aimRequest then task.aimFrom,task.aimTo=from,to end
    end
    return waiting("arming_one_pull_cast")
end

local function key_step(task,obs,frame,can_act)
    local bound=task.requested or obs
    task.sessionId,task.selfGuid,task.visitId,task.mapId=task.sessionId or bound.sessionId,task.selfGuid or bound.selfGuid,task.visitId or bound.visitId,task.mapId or bound.mapId
    local view={task=task,hold=true,stationary=true,status=status(task,task.keyUnknown and "key_outcome_unknown" or task.keyStage or "observing_owned_key")}
    if task.keyPending or task.keyUnknown then return view end
    local self=(obs.players or {})[obs.selfGuid]
    if task.sessionId~=obs.sessionId or task.selfGuid~=obs.selfGuid or task.visitId~=obs.visitId or task.mapId~=obs.mapId then
        finish(task,"key_body_or_visit_changed");task.token=nil
    elseif self and self.aliveKnown==true and self.alive==false then finish(task,"dead") end
    local a={sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId}
    if task.finishing and task.token and task.keyReleaseRefused then
        local current=state.observed or {};local after=task.keyReleaseAfter;local now=current.sequence
        local fresh=guid(after) and guid(now) and (#now>#after or #now==#after and now>after)
        local lease=obs.interaction
        if fresh and current.sessionId==task.sessionId and current.selfGuid==task.selfGuid and current.visitId==task.visitId and current.mapId==task.mapId and
           type(lease)=="table" and type(lease.owner)=="string" and type(lease.token)=="string" and
           (lease.owner~="exploration" or lease.token~=task.token) then task.token=nil
        else view.status=status(task,"waiting_for_key_lease_release");return view end
    end
    if task.finishing then
        if task.token then a.capability="release_interaction";a.owner="exploration";a.token=task.token
        else pop(task,{id=task.id,kind=task.kind,phase="complete",reason=task.finishing,use=task.keyUse,effect=task.keyEffect});return {status=state.last} end
    elseif task.keyStage=="lease" then
        a.capability="acquire_idle_interaction";a.owner="exploration";a.leaseMs=30000
    elseif task.keyStage=="receipt" then
        a.capability="item_on_object_receipt";a.requestId="key_"..task.id
    elseif task.keyStage=="use" then
        a.capability="use_item_on_object";a.requestId="key_"..task.id;a.source=task.keySource;a.spellId=task.spellId
        a.expectedInventoryRevision=task.keyInventoryRevision;a.objectGuid=task.objectGuid;a.objectEntry=task.objectEntry
        a.expectedObjectPositionRevision=task.keyObjectRevision;a.interactionToken=task.token
    else a.capability="owned_item_observation";a.objectEntry=task.objectEntry end
    if can_act and type(frame.pending)=="table" and #frame.pending==0 then view.action=a end
    return view
end

-- Called once per current observation. Proposals do not reserve an operation:
-- commit() is called only if the encounter scheduler actually selects it.
local function step(obs,frame,sequence,targets,in_combat,can_act,pause_rally)
    if not state.current and state.next then state.current,state.next=state.next,nil end
    local task=state.current
    if not task then return {status=state.inputError and {phase=state.inputError} or state.last} end
    if destination_task(task.kind) then
        if task.kind=="go_to" then task.pausedForEncounter=pause_rally==true or nil end
        if task.holdId and task.deadline then
            local now=frame.clock and frame.clock.monotonicMs
            if not number(now) then return {status=status(task,"task_clock_unavailable"),hold=true,task=task} end
            if now>=task.deadline then finish(task,"deadline") end
        end
        if task.holdId and task.arrivalPending and not task.token and not task.lastLease and
           ((task.actions or {}).interactionOwner or "")~="" then finish(task,"arrival_hold_interaction_occupied") end
        local view=instance_entry and instance_entry.step(task,obs,frame,sequence,in_combat,can_act)
        if not view then return {status={phase="instance_entry_handler_unavailable"},hold=true,task=task} end
        if view.done then
            pop(task,view.status)
            if task.holdId and view.status.phase=="complete" and view.status.position and not state.next and
               not state.retired[task.holdId] and not arrival_slot_problem(task,obs) then
                state.current={kind="wait_here",id=task.holdId,parentId=task.id,sessionId=task.sessionId,selfGuid=task.selfGuid,
                    visitId=task.visitId,mapId=task.mapId,requested=task.requested,deadline=task.deadline,
                    anchor=task.routeGoal,arrivalDistance=task.arrivalDistance,arrival=view.status}
                return step(obs,frame,sequence,targets,in_combat,can_act,pause_rally)
            end
        end
        return view
    end
    if task.kind=="use_owned_key" then return key_step(task,obs,frame,can_act) end
    local players=obs.players or {}
    local self=players[obs.selfGuid]
    local bound=task.sessionId and task or task.requested
    if task.kind=="ranged_pull" then
        -- Missing context cannot hide a positively observed replacement.
        if id(obs.sessionId) and obs.sessionId~=bound.sessionId or guid(obs.selfGuid) and obs.selfGuid~=bound.selfGuid then
            finish(task,"body_changed");pop(task)
            if state.next then state.retired[state.next.id]="body_changed";state.next=nil end
            return {status=state.last}
        end
        if guid(obs.visitId) and obs.visitId~=bound.visitId or number(obs.mapId) and obs.mapId~=bound.mapId then finish(task,"visit_changed") end
        if not id(obs.sessionId) or not guid(obs.selfGuid) or not guid(obs.visitId) or not number(obs.mapId) then
            clear_ranged_route(task)
            return {status=status(task,"waiting_for_ranged_pull_context"),task=task,hold=true}
        end
    end
    if task.parentId and (task.uncertain or task.operation) then
        local phase=task.uncertain and "reconciling_movement_ownership" or "waiting_for_movement_ownership"
        return {status=status(task,phase),hold=true,task=task}
    end
    if bound and (bound.sessionId~=obs.sessionId or bound.selfGuid~=obs.selfGuid) then
        finish(task,"body_changed");pop(task)
        if state.next then state.retired[state.next.id]="body_changed";state.next=nil end
        return {status=state.last}
    end
    -- The recipient can legitimately change visit after accepting its exact
    -- offer. The ritual checks that transition and observes arrival itself.
    local ritual=task.kind=="party_summon" and summoning and summoning.step(task,obs,frame,sequence,in_combat,can_act)
    local clock=frame.clock
    local nav=obs.navigation or {}
    if type(clock)~="table" or not number(clock.monotonicMs) then return {status=status(task,"task_clock_unavailable")} end
    local now=clock.monotonicMs
    local owner=nav.movementOwner
    if type(owner)~="table" then return {status=status(task,"movement_owner_unavailable")} end
    if bound and not ritual and (bound.visitId~=obs.visitId or bound.mapId~=obs.mapId) then finish(task,"visit_changed") end
    if self and self.aliveKnown==true and self.alive==false then finish(task,"dead") end
    local here=task.kind=="wait_here"
    if here and revision(nav.followRevision) then
        local previous=task.followRevision or (task.requested or {}).followRevision
        if not revision(previous) then task.followRevision=nav.followRevision
        elseif #nav.followRevision>#previous or #nav.followRevision==#previous and nav.followRevision>previous then
            if nav.following==true then finish(task,"follow_requested") end
            task.followRevision=nav.followRevision
        end
    end
    if task.deadline and now>=task.deadline then finish(task,"deadline") end
    if task.ownerGuid and players[task.ownerGuid] and players[task.ownerGuid].aliveKnown==true and
       players[task.ownerGuid].alive==false then finish(task,"owner_dead") end
    if task.uncertain then
        task.uncertainUntil=task.uncertainUntil or now+M.tuning.lease_ms
        if now<task.uncertainUntil or owner.active==true or (here or ritual) and
           (type(frame.pending)~="table" or #frame.pending~=0 or nav.motionUnconfirmed==true or
            not self or self.movementKnown~=true or self.moving==true) then
            return {status=status(task,"reconciling_movement_ownership"),hold=not ritual or ritual.hold,task=task}
        end
        task.uncertain,task.uncertainUntil,task.token,task.granted=nil,nil,nil,nil
    end
    if task.released and not ritual then
        if task.kind=="ranged_pull" and task.handoffToShot and not task.finishing then
            task.released,task.granted,task.outbound,task.handoffToShot=nil,nil,nil,nil
            clear_ranged_route(task);task.routeRequired=nil
        elseif task.pausedForEncounter and not task.finishing then
            task.released,task.granted,task.approached,task.stopIssued=nil,nil,nil,nil
        else pop(task);return {status=state.last} end
    end
    task.observationSequence=sequence
    if task.operation then
        local op=task.operation
        -- A lost/malformed custody receipt is not permission to replay it.
        -- Only fresh observations of an empty native ledger and absent lease,
        -- across the entire finite lease horizon, can retire this orphan.
        local pending=frame.pending
        local quiet=type(pending)=="table" and #pending==0 and owner.active~=true and
            nav.motionUnconfirmed~=true and self and self.movementKnown==true and self.moving~=true
        if not quiet or op.observationSequence==sequence or
           op.orphanedAt and (not number(op.orphanedAt) or now<op.orphanedAt) then
            op.orphanedAt,op.orphanedSequence=nil,nil
        elseif not op.orphanedAt then
            op.orphanedAt,op.orphanedSequence=now,sequence
        elseif sequence~=op.orphanedSequence and now-op.orphanedAt>=
               (number(op.leaseMs) and op.leaseMs>0 and op.leaseMs or M.tuning.lease_ms) then
            task.operation,task.token,task.granted=nil,nil,nil
            task.refusal="movement_lease_absence_observed_after_orphaned_receipt"
        end
        if task.operation then return {status=status(task,"waiting_for_movement_ownership"),hold=not ritual or ritual.hold,task=task} end
    end
    if task.parentId and task.token and (owner.active~=true or owner.owner~="task:"..task.id or owner.revision~=task.holdRevision) then
        finish(task,"arrival_hold_lease_changed");task.token,task.granted=nil,nil
    end
    if task.token and (owner.active~=true or owner.owner~="task:"..task.id) then
        task.token,task.granted=nil,nil
    end
    if task.parentId then finish(task,arrival_slot_problem(task,obs)) end
    if not here and task.anchor and not task.finishing then
        local current=position(self,obs.mapId)
        if current and not near(task.anchor,current,M.tuning.anchor_yards) then finish(task,"anchor_abandoned")
        elseif pulled_to_anchor(obs,task,targets) then finish(task,"pull_arrived")
        elseif task.kind=="wait_for_pull" and owner_rooted_in_combat(obs,task,targets) then finish(task,"owner_rooted_join") end
    end
    if task.kind=="pull_back" and not task.finishing then
        local view=pull_step(task,obs,frame,sequence,can_act)
        if view then return view end
    end
    if task.kind=="ranged_pull" and task.ambush and task.ambush.fired~=true and not task.finishing then
        local view=ambush_wait(task,obs,in_combat)
        if view then return view end
    end
    if task.kind=="ranged_pull" and not task.finishing then
        local view=ranged_pull_step(task,obs,frame,can_act)
        if view then return view end
    end
    local rally=task.kind=="rally_to" or task.kind=="pull_back"
    if rally and not task.finishing then
        local guide=players[task.guideGuid]
        local destination=players[task.destinationGuid or task.guideGuid]
        if in_combat and task.kind~="pull_back" then finish(task,"combat")
        elseif task.guideGuid==obs.selfGuid or task.destinationGuid==obs.selfGuid then finish(task,"self_target")
        elseif guide and guide.aliveKnown==true and guide.alive==false then finish(task,"guide_dead")
        elseif alive(self) and self.movementKnown==true and self.moving~=true and alive(destination) and
               near(witnessed_position(self,obs.mapId),witnessed_position(destination,obs.mapId),task.responseYards) then
            finish(task,"rendezvous_observed")
        end
    end
    if task.kind=="rally_to" and not task.finishing then task.pausedForEncounter=pause_rally==true or nil end
    if task.finishing or task.pausedForEncounter then
        if ritual and task.pending then
            -- The ritual's exact unsettled channel still owns its stationary
            -- token. Unrelated historical UNKNOWNs do not enter this guard.
            local view={status=status(task,task.token and "releasing_movement_ownership" or
                "finishing_with_unsettled_"..task.pending.stage),task=task,hold=true}
            view.status.unsettledActionId=task.pending.actionId
            view.status.unsettledStage=task.pending.stage
            return view
        end
        if (task.kind=="pull_back" or task.kind=="ranged_pull") and task.childQueued and spell_request then
            local child=spell_request.request_status(task.childId)
            if child and child.current and child.issued~=true and not task.cancelChild then
                spell_request.on_event({kind="command",value={task="cancel_spell_request",id=task.childId}});task.cancelChild=true
                child=spell_request.request_status(task.childId)
            end
            if #frame.pending~=0 or child and (child.current or child.pendingCleanup) then
                return {status=status(task,"finishing_with_pull_cast_unsettled"),task=task,hold=true}
            end
        end
        if task.kind=="ranged_pull" and task.routeRead then
            return {status=status(task,"finishing_with_route_read_unsettled"),task=task,hold=true}
        end
        if task.kind=="ranged_pull" and task.returnPending and not task.returnPending.settled and
           not task.returnPending.refused then
            return {status=status(task,"finishing_with_return_step_unsettled"),task=task,hold=true}
        end
        if task.token and owner.active==true and owner.owner=="task:"..task.id then
            if task.parentId and (bound.visitId~=obs.visitId or bound.mapId~=obs.mapId or task.holdReleaseRefused) then
                return {status=status(task,"waiting_for_owned_lease_expiry"),task=task}
            end
            local motion=obs.targetMovement or {}
            local staging=ritual and task.approached and motion.visitId==obs.visitId and
                motion.targetGuid==task.approachGuid and task.approachRange and math.abs((motion.rangeYards or 0)-task.approachRange)<=.00001
            if (rally or staging) and bound and bound.visitId==obs.visitId and
               (ritual or bound.mapId==obs.mapId) then
                if nav.motionUnconfirmed==true or not self or self.movementKnown~=true then
                    return {status=status(task,"waiting_for_motion_confirmation"),task=task}
                end
                if self.moving==true then
                    local own=task.approached and not task.stopIssued and motion.targetGuid==(task.approachGuid or task.guideGuid) and motion.visitId==obs.visitId
                    return {status=status(task,"waiting_for_stopped_rally"),task=task,
                            action=can_act and own and encounter_movement.stop(obs,sequence,task.approachGuid or task.guideGuid) or nil}
                end
            end
            return {status=status(task,"releasing_movement_ownership"),task=task,
                    action=can_act and action(obs,task,"release") or nil}
        end
        if owner.active==true and owner.owner=="task:"..task.id then
            return {status=status(task,"waiting_for_owned_lease_expiry"),task=task}
        end
        if task.pausedForEncounter and not task.finishing then
            return {status=status(task,"paused_for_nearby_hazard"),task=task,hold=true}
        end
        if ritual and task.pending then
            return {status=status(task,"finishing_with_unsettled_"..task.pending.stage),task=task}
        end
        pop(task,ritual and ritual.status);return {status=state.last}
    end
    if ritual and (not ritual.hold or nav.motionUnconfirmed==true) then return ritual end
    if not alive(self) or not position(self,obs.mapId) then
        return {status=status(task,"waiting_for_body_observation"),task=task,hold=true}
    end
    if not task.sessionId then
        if in_combat and not here then return {status=status(task,"waiting_for_current_encounter")} end
        if not rally and not here then
            task.ownerGuid=task.ownerGuid or guid(nav.ownerGuid)
            if not task.ownerGuid then return {status=status(task,"waiting_for_owner_observation")} end
        end
        if not alive(self) or not position(self,obs.mapId) then return {status=status(task,"waiting_for_body_observation")} end
        task.sessionId,task.selfGuid,task.visitId,task.mapId=obs.sessionId,obs.selfGuid,obs.visitId,obs.mapId
        task.responseYards=task.responseYards or M.tuning.response_yards
        if here and self.movementKnown==true and self.moving~=true and nav.motionUnconfirmed~=true then
            task.anchor=position(self,obs.mapId)
        end
    end
    if owner.active==true and owner.owner~="task:"..task.id then
        return {status=status(task,"movement_owned_elsewhere"),task=task}
    end
    if ritual and task.pending then
        -- Only renew the token that already holds this caster stationary.
        -- Acquiring an expired token could send a STOP during the channel.
        local cast=task.pending
        local row=#frame.pending==1 and frame.pending[1]
        if task.selfGuid==task.warlockGuid and cast.stage=="cast" and cast.actionId and
           row and row.action_id==cast.actionId and row.outcome=="transport_accepted" and
           self.movementKnown==true and self.moving==false and task.token and owner.active==true and
           (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            ritual.castLeaseRenewal=action(obs,task,"renew")
        end
        return ritual
    end
    if rally and (not alive(players[task.guideGuid]) or not witnessed_position(players[task.guideGuid],obs.mapId)) then
        if task.token then finish(task,"guide_lost") end
        return {status=status(task,"waiting_for_visible_guide"),task=task,hold=true}
    end
    if task.kind=="ranged_pull" and task.routeRead then
        return {status=status(task,task.routeRead.uncertain and "route_read_outcome_unknown" or "waiting_for_route_read"),task=task,hold=true}
    end
    if not task.token then
        if owner.active==true then return {status=status(task,"waiting_for_owned_lease_expiry"),task=task} end
        return {status=status(task,"acquiring_movement_ownership"),task=task,hold=true,
                action=can_act and action(obs,task,"acquire") or nil}
    end
    if task.kind=="ranged_pull" then
        local destination=task.outbound and task.firingPoint or task.returnAnchor
        local view={status=status(task,task.outbound and "walking_to_authored_firing_point" or "withdrawing_to_anchor"),task=task,hold=true}
        if nav.motionUnconfirmed==true or self.movementKnown~=true or self.moving==true then
            view.status.phase="waiting_for_return_motion_confirmation";return view
        end
        local p=position(self,obs.mapId)
        if not p or self.positionInferred==true or not guid(self.positionRevision) then
            view.status.phase="waiting_for_return_position";return view
        end
        local op=task.returnPending
        if op then
            local written=self.positionEstimated==true and guid(self.writtenPositionRevision) and
                guid(op.clientRevision) and newer_revision(self.writtenPositionRevision,op.clientRevision)
            local received=self.positionEstimated~=true and newer_revision(self.positionRevision,op.positionRevision)
            if not op.settled or sequence==op.sequence or not written and not received then
                view.status.phase="waiting_for_return_step_evidence";return view
            end
            task.lastReturnReceipt=op.receipt;task.returnPending=nil
            if near(p,op.from,.001) then clear_ranged_route(task);finish(task,"route_step_no_progress")
            elseif task.route and written and self.positionRevision==task.route.rawRevision then
                task.route.expected=p;task.route.clientRevision=self.writtenPositionRevision
            else clear_ranged_route(task) end
        end
        if task.finishing then
            view.status=status(task,"releasing_movement_ownership")
            view.action=can_act and action(obs,task,"release") or nil
        elseif task.handoffToShot then
            view.status.phase="releasing_for_single_shot"
            view.action=can_act and action(obs,task,"release") or nil
        elseif task.outbound and near(p,destination,task.arrivalYards) and (not task.routeRequired or task.routeArrivalReady) then
            task.handoffToShot=true
            view.status.phase="releasing_for_single_shot"
            view.action=can_act and action(obs,task,"release") or nil
        elseif not task.outbound and near(p,destination,task.arrivalYards) and (not task.routeRequired or task.routeArrivalReady) then
            task.arrival={position=p,positionRevision=self.positionRevision,observationSequence=sequence,
                positionSource=self.positionEstimated==true and "client_written" or "received",realmArrivalConfirmed=false}
            finish(task,"anchor_arrival_observed")
            view.status=status(task,"releasing_movement_ownership")
            view.action=can_act and action(obs,task,"release") or nil
        elseif (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            view.action=can_act and action(obs,task,"renew") or nil
        else
            return ranged_route_step(task,obs,sequence,destination,p,can_act)
        end
        return view
    end
    if ritual then
        if (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then
            return {status=status(task,"renewing_movement_ownership"),task=task,hold=true,
                    action=can_act and action(obs,task,"renew") or nil}
        end
        return ritual
    end
    if rally then
        local view={status=status(task,"walking_to_guide"),task=task,hold=true}
        if nav.motionUnconfirmed==true then view.status.phase="waiting_for_motion_confirmation";return view end
        local remaining=tonumber(owner.remainingMs)
        if not number(remaining) or remaining<=M.tuning.renew_below_ms then
            if can_act then view.action=action(obs,task,"renew") end
        elseif near(position(self,obs.mapId),position(players[task.guideGuid],obs.mapId),task.responseYards)
               and self.movementKnown==true and self.moving~=true then
            view.status.phase=witnessed_position(self,obs.mapId) and "waiting_with_guide" or "waiting_for_position_witness"
        elseif can_act then
            view.action=encounter_movement.decide(obs,sequence,task.guideGuid,
                {target=players[task.guideGuid],rangeYards=task.responseYards}).action
        end
        return view
    end
    if not task.anchor or here then
        if self.movementKnown~=true or self.moving==true or here and nav.motionUnconfirmed==true then
            local target=(obs.targetMovement or {}).targetGuid
            local stop=can_act and (not here or nav.motionUnconfirmed~=true and not task.stopIssued) and guid(target) and {capability="stop_movement",sessionId=obs.sessionId,
                selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence,targetGuid=target,rangeYards=0} or nil
            if here and not stop and can_act and nav.motionUnconfirmed~=true and
               (tonumber(owner.remainingMs) or 0)<=M.tuning.renew_below_ms then stop=action(obs,task,"renew") end
            return {status=status(task,"waiting_for_stopped_anchor"),task=task,hold=true,action=stop}
        end
        task.anchor=task.anchor or position(self,obs.mapId)
    end
    local remaining=tonumber(owner.remainingMs)
    local renew=not number(remaining) or remaining<=M.tuning.renew_below_ms
    local phase="waiting_for_owner_pull"
    if here then phase=near(task.anchor,position(self,obs.mapId),M.tuning.anchor_yards) and "waiting_here" or "displaced_from_anchor" end
    local reported=status(task,phase)
    if task.parentId then
        reported.phase="verifying_arrival_hold"
        if can_act and task.granted and not renew then
            reported.phase="waiting_here";reported.arrivalHoldReady=true
        end
    end
    return {status=reported,task=task,hold=true,action=can_act and renew and action(obs,task,"renew") or nil}
end

function M.withholds_assistance()
    local current,queued=state.current,state.next
    return current and current.kind=="wait_here" and current.assist==false or
           queued and queued.kind=="wait_here" and queued.assist==false or false
end

function M.step(...)
    local view=step(...)
    view.active=state.current~=nil or state.next~=nil
    if state.current and state.current.kind=="wait_here" then
        view.stationary,view.hold,view.task=true,true,state.current
    end
    if state.current and state.current.kind=="ranged_pull" then view.hold,view.task=true,state.current end
    return view
end

function M.commit(view,chosen)
    if view and view.task and view.task.kind=="ranged_pull" and view.routeQuery and chosen and chosen==view.action then
        local task=view.task;task.routeSerial=(task.routeSerial or 0)+1
        local op=view.routeQuery;op.id="route:"..task.id..":"..task.routeSerial
        clear_ranged_route(task);task.routeRequired=true;task.routeRead=op
        return op.id
    end
    if view and view.task and view.task.kind=="ranged_pull" and chosen and chosen==view.action and chosen.capability=="move_body" then
        local task=view.task;task.returnSerial=(task.returnSerial or 0)+1
        local request="return:"..task.id..":"..task.returnSerial
        task.returnPending={id=request,sequence=task.observationSequence,positionRevision=view.positionRevision,clientRevision=view.clientRevision,from=view.from}
        return request
    end
    if view and view.task and view.task.kind=="use_owned_key" and chosen and chosen==view.action then
        local task=view.task;task.keySerial=(task.keySerial or 0)+1
        local request="key_"..task.id.."_"..task.keySerial
        task.keyPending={id=request,capability=chosen.capability}
        return request
    end
    if view and view.stationary and chosen and chosen==view.action and chosen.capability=="stop_movement" then
        view.task.stopIssued=true
    end
    if view and view.stage and view.task and view.task.kind=="party_summon" and summoning then
        return summoning.commit(view,chosen)
    end
    if view and view.task and (view.task.kind=="rally_to" or view.task.kind=="pull_back" or view.task.kind=="party_summon") and chosen==view.action and chosen then
        if chosen.capability=="approach_target" then
            view.task.approached=true;view.task.approachGuid=chosen.targetGuid;view.task.stopIssued=nil
            if view.task.kind=="party_summon" then view.task.approachRange=chosen.rangeYards end
            if view.task.kind=="pull_back" and view.aimFrom and view.aimTo and chosen.targetGuid==view.task.targetGuid then
                view.task.aimRequest="pull-aim:"..view.task.id..":"..view.task.observationSequence
                view.task.aimReceipt,view.task.aimFrom,view.task.aimTo=nil,view.aimFrom,view.aimTo
                view.task.childAim=view.task.childQueued
                return view.task.aimRequest
            end
        elseif chosen.capability=="stop_movement" then view.task.stopIssued=true end
    end
    if view and view.task and destination_task(view.task.kind) and instance_entry then
        -- Defense may win the scheduler while this task retains travel
        -- uncertainty. Its separate press is not the destination's operation.
        if chosen==view.action then return instance_entry.commit(view.task,chosen) end
        return
    end
    if view and view.task and chosen and chosen.capability=="movement_owner" and chosen.owner=="task:"..view.task.id then
        view.task.operation={mode=chosen.mode,owner=chosen.owner,leaseMs=chosen.leaseMs,
            observationSequence=view.task.observationSequence,handoff=view.releaseForCast==true}
        if view.task.parentId then
            local requestId=view.task.id..":"..chosen.mode..":"..view.task.observationSequence
            view.task.operation.requestId=requestId
            return requestId
        end
    end
end

-- Healing and actual attacks on a player at the anchor remain ordinary
-- encounter decisions. A distant pull is allowed to come to the held area.
function M.allow(view,obs,proposed)
    if not proposed or not view or not view.hold then return true end
    local cap=proposed.capability
    if view.task and view.task.kind=="ranged_pull" then
        if proposed==view.action or proposed==view.pullSpellAction then return true end
        if cap=="movement_owner" then return proposed.mode=="release" end
        if cap=="approach_target" then
            local patient=(obs.players or {})[proposed.targetGuid]
            if patient and (patient.aliveKnown==true and patient.alive==false or
               patient.healthKnown==true and number(patient.health) and number(patient.maxHealth) and patient.health<patient.maxHealth) then return true end
            for _,row in ipairs((obs.healing or {}).patients or {}) do
                if row.guid==proposed.targetGuid and number(row.health) and number(row.maxHealth) and row.health<row.maxHealth then return true end
            end
        end
        if cap=="approach_target" or cap=="move_body" or cap=="movement_points_step" or cap=="travel_to" or cap=="cast_spell" then return false end
        if cap=="offense" or cap=="melee_start" then
            local npc=(obs.targets or {})[proposed.targetGuid]
            return npc and npc.engaged==true and npc.protected~=true and
                near(position(npc,obs.mapId),position((obs.players or {})[obs.selfGuid],obs.mapId),5) or false
        end
        return true
    end
    if view.stationary then
        if proposed==view.action then return true end
        if cap=="movement_owner" then return proposed.mode=="release" end
        return cap~="approach_target" and cap~="move_body" and cap~="movement_points_step" and cap~="travel_to"
    end
    if view.task and view.task.kind=="party_summon" then return view.action==proposed end
    if view.task and (view.task.kind=="rally_to" or view.task.kind=="pull_back") and
       (view.action==proposed or view.task.kind=="rally_to" and view.task.pausedForEncounter and view.rangedWithdrawal==proposed) then return true end
    if view.task and view.task.kind=="pull_back" and proposed==view.pullSpellAction then return true end
    if view.task and view.task.kind=="pull_back" and
       (cap=="offense" or cap=="melee_start" or cap=="cast_spell" or cap=="polymorph" or cap=="sap") then return false end
    if view.task and destination_task(view.task.kind) then
        if view.action==proposed then return true end
        -- Entry owns voluntary travel only; current defense and healing retain
        -- their ordinary scheduler and native custody checks.
        if view.task.kind=="go_to" and (cap=="travel_to" or cap=="movement_points_step" or cap=="movement_owner" and proposed.mode~="release") then return false end
        return cap~="approach_target" and cap~="move_body" or false
    end
    if cap=="movement_owner" or cap=="heal" or cap=="cleanse" or cap=="cast_self" or cap=="resurrect" or cap=="interrupt" or
       cap=="melee_stop" or cap=="stop_movement" then return true end
    local task=view.task
    local anchor=task and (task.anchor or position((obs.players or {})[obs.selfGuid],obs.mapId))
    local patient=(obs.players or {})[proposed.targetGuid]
    if cap=="approach_target" and patient and (patient.alive==false or
       patient.healthKnown==true and number(patient.health) and number(patient.maxHealth) and patient.health<patient.maxHealth) then return true end
    if cap=="approach_target" then
        for _,row in ipairs((obs.support or {}).resurrections or {}) do
            if proposed.targetGuid==row.patientGuid or proposed.targetGuid==row.castTargetGuid then return true end
        end
        for _,row in ipairs((obs.healing or {}).patients or {}) do
            if proposed.targetGuid==row.guid and number(row.health) and number(row.maxHealth) and row.health<row.maxHealth then return true end
        end
    end
    local npc=(obs.targets or {})[proposed.targetGuid]
    local range=task and (task.responseYards or M.tuning.response_yards)
    if anchor and near(anchor,position(npc,obs.mapId),range) then return true end
    local attack=(obs.engagement or {})[proposed.targetGuid]
    local victim=attack and (obs.players or {})[attack.victimGuid]
    if cap=="move_body" and anchor then
        for _,incoming in pairs(obs.engagement or {}) do
            local patient=(obs.players or {})[incoming.victimGuid]
            if alive(patient) and near(anchor,position(patient,obs.mapId),range) then return true end
        end
    end
    return anchor and alive(victim) and near(anchor,position(victim,obs.mapId),range) or false
end

-- Explicit same-Lua handoff: the ranged module releases only its OWN hold;
-- this task still obtains its own normal finite lease, never a foreign token.
function M.pull_context(obs)
    local task=state.current
    if task and (task.kind=="pull_back" and (task.pullReady or task.finishing) or task.kind=="ranged_pull") and
       task.sessionId==obs.sessionId and task.selfGuid==obs.selfGuid and task.visitId==obs.visitId and task.mapId==obs.mapId then
        return {id=task.id,targetGuid=task.targetGuid,tankGuid=task.tankGuid}
    end
end
function M.pull_spell_proposal(view,proposed,spell)
    if view and view.task and view.task.kind=="ranged_pull" and proposed and spell and spell.id==view.task.childId then
        view.pullSpellAction=proposed
    end
    if view and view.task and view.task.kind=="pull_back" and proposed and spell and spell.id==view.task.childId then
        if proposed.capability~="cast_spell" or view.pullCastReady then view.pullSpellAction=proposed
        elseif view.aimRecheck then
            -- The child has checked its own finite lease and is ready to cast.
            -- Keep that lease and child while the same native actuator rechecks LOS.
            view.action=view.aimRecheck
            return view.action
        end
    end
end
function M.export_state() return {version=1,data=state} end
local function valid_route_checkpoint(task)
    local function point(p) return type(p)=="table" and number(p.x) and number(p.y) and number(p.z) end
    local serial=task.routeSerial
    if serial~=nil and (not number(serial) or serial<0 or serial%1~=0 or serial>9007199254740991) or
       task.routeRequired~=nil and type(task.routeRequired)~="boolean" or
       task.routeArrivalReady~=nil and type(task.routeArrivalReady)~="boolean" then return false end
    local read=task.routeRead
    if read~=nil and (type(read)~="table" or read.id~="route:"..task.id..":"..tostring(serial) or
       (read.capability~="instance_entry_status" and read.capability~="plan_route_leg") or
       not guid(read.sequence) or not guid(read.rawRevision) or not point(read.goal) or
       read.capability=="plan_route_leg" and (not guid(read.expectedPositionRevision) or not point(read.from)) or
       read.uncertain~=nil and type(read.uncertain)~="boolean" or read.superseded~=nil and type(read.superseded)~="boolean") then return false end
    local current=task.routeStatus
    if current~=nil and (type(current)~="table" or not point(current.position) or not guid(current.position.revision) or
       not guid(current.rawRevision) or not guid(current.sequence)) then return false end
    local route=task.route
    if route~=nil then
        if type(route)~="table" or type(route.leg)~="table" or not instance_entry or not instance_entry.route_leg or
           not guid(route.clientRevision) or not guid(route.rawRevision) or not guid(route.sequence) or
           not point(route.expected) or not point(route.goal) or not number(route.index) or route.index%1~=0 then return false end
        local leg=instance_entry.route_leg(task,{expectedPositionRevision=(route.leg.start or {}).revision},route.leg,true)
        local goal=task.outbound and task.firingPoint or task.returnAnchor
        if not leg or route.rawRevision~=leg.serverPositionRevision or route.index<1 or route.index>#leg.plannedPoints+1 or
           not near(route.goal,goal,0) or not (route.clientRevision==leg.start.revision or newer_revision(route.clientRevision,leg.start.revision)) then return false end
    end
    return true
end

function M.import_state(checkpoint)
    if type(checkpoint)~="table" or checkpoint.version~=1 or type(checkpoint.data)~="table" or
       type(checkpoint.data.retired)~="table" then return false end
    for _,task in pairs({checkpoint.data.current,checkpoint.data.next}) do
        local pull=type(task)=="table" and task.kind=="pull_back" and id(task.id) and guid(task.targetGuid) and guid(task.tankGuid) and
            uint32(task.spellId) and task.childId=="pull:"..task.id and number(task.deadline) and
            task.guideGuid==task.tankGuid and task.destinationGuid==task.tankGuid and
            (task.childQueued==nil or type(task.childQueued)=="boolean") and
            (task.maxOutwardYards==nil and task.pullAnchor==nil or
             number(task.maxOutwardYards) and task.maxOutwardYards>0 and
             (task.sessionId==nil and task.pullAnchor==nil or task.sessionId and type(task.pullAnchor)=="table" and
              number(task.pullAnchor.x) and number(task.pullAnchor.y) and number(task.pullAnchor.z))) and
            number(task.responseYards) and task.responseYards>0
        local rally=type(task)=="table" and task.kind=="rally_to" and guid(task.guideGuid) and
            (task.destinationGuid==nil or guid(task.destinationGuid)) and number(task.responseYards) and
            task.responseYards>0 and number(task.deadline)
        local ranged=type(task)=="table" and task.kind=="ranged_pull" and guid(task.targetGuid) and uint32(task.spellId) and
            task.childId=="ranged:"..task.id and ranged_anchor(task.returnAnchor) and task.targetGuid~=task.selfGuid and
            task.sessionId==task.returnAnchor.sessionId and task.selfGuid==task.returnAnchor.selfGuid and
            task.visitId==task.returnAnchor.visitId and task.mapId==task.returnAnchor.mapId and
            number(task.arrivalYards) and task.arrivalYards>=.5 and task.arrivalYards<=3 and
            valid_route_checkpoint(task) and
            (task.childQueued==nil or type(task.childQueued)=="boolean") and
            (task.outbound==nil or type(task.outbound)=="boolean") and
            (task.ambush==nil or ambush_valid(task.ambush,task.targetGuid)) and
            (task.firingPoint==nil or type(task.firingPoint)=="table" and number(task.firingPoint.x) and number(task.firingPoint.y) and
                number(task.firingPoint.z) and near(task.returnAnchor,task.firingPoint,30) and math.abs(task.returnAnchor.z-task.firingPoint.z)<=1) and
            (task.returnPending==nil or type(task.returnPending)=="table" and id(task.returnPending.id) and
                guid(task.returnPending.sequence) and guid(task.returnPending.positionRevision) and
                (task.returnPending.clientRevision==nil or guid(task.returnPending.clientRevision)) and
                type(task.returnPending.from)=="table" and number(task.returnPending.from.x) and number(task.returnPending.from.y) and number(task.returnPending.from.z))
        local key=type(task)=="table" and task.kind=="use_owned_key" and key_task_id(task.id) and guid(task.keyGuid) and guid(task.objectGuid) and uint32(task.keyEntry) and uint32(task.objectEntry) and uint32(task.spellId)
        local summon=summoning and summoning.validate(task)
        if type(task)~="table" or not id(task.id) or (task.kind~="wait_here" and task.kind~="wait_for_pull" and not rally and not pull and not ranged and not summon and not key and (not instance_entry or not instance_entry.validate(task))) or
           task.pausedForEncounter~=nil and type(task.pausedForEncounter)~="boolean" or
           task.assist~=nil and (task.kind~="wait_here" or type(task.assist)~="boolean") or
           task.holdId~=nil and (task.kind~="go_to" or not id(task.holdId) or task.holdId==task.id) or
           task.parentId~=nil and (task.kind~="wait_here" or not id(task.parentId) or task.parentId==task.id or
               not guid(task.selfGuid) or not guid(task.visitId) or type(task.sessionId)~="string" or not number(task.mapId) or
               type(task.anchor)~="table" or not number(task.anchor.x) or not number(task.anchor.y) or not number(task.anchor.z) or
               not number(task.arrivalDistance) or task.arrivalDistance<.5 or task.arrivalDistance>3 or
               type(task.arrival)~="table" or task.arrival.id~=task.parentId or task.arrival.phase~="complete" or
               task.token~=nil and (task.granted~=true or not guid(task.holdRevision))) or
           task.kind=="wait_here" and (task.deadline~=nil and not task.parentId or task.followRevision~=nil and not revision(task.followRevision)) or
           task.token~=nil and (type(task.token)~="string" or #task.token==0) or
           task.deadline~=nil and (not number(task.deadline) or task.deadline<0) then return false end
    end
    state=checkpoint.data
    return true
end
return M
