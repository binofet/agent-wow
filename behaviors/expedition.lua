-- All mission identities and candidate references come from the goal, while
-- actual giver identity, availability and completion come from current APIs.
local function number(v) return tonumber(v) or 0 end
local function equal(a,b) return tostring(a or "") == tostring(b or "") end
local function contains(values, wanted)
    for _,value in ipairs(values or {}) do if equal(value,wanted) then return true end end
    return false
end
local function flag(value, bit) return math.floor(number(value)/bit)%2 == 1 end
local function position(context)
    local p = (context.observations.actions or {}).position or {}
    if p.known and p.mapKnown then return p end
end
local function distance(a,b)
    return math.sqrt((number(a.x)-number(b.x))^2+(number(a.y)-number(b.y))^2+(number(a.z)-number(b.z))^2)
end
local function quiet(context, allowLease)
    local a, w = context.observations.actions or {}, (context.observations.world or {}).self or {}
    if not equal(a.sessionId,context.state.body.sessionId) or not equal(a.selfGuid,context.state.body.selfGuid)
       or not equal(w.guid,context.state.body.selfGuid) or not w.present or not w.aliveKnown or not w.alive
       or not w.mapKnown or not w.unitFlagsKnown or flag(w.unitFlags,0x80000)
       or not w.healthKnown or number(w.maxHealth)<=0 or number(w.health)/number(w.maxHealth)<0.85 then return false end
    for _,bit in ipairs({1,4,0x40000,0x100000,0x400000,0x800000,0x1000000,0x2000000,0x8000000}) do
        if flag(w.unitFlags,bit) then return false end
    end
    local movement=number(w.movementFlags)
    if not w.movementFlagsKnown or movement<0 or movement>=0x80000000
       or movement%0x10000000>0x1ff or number(w.extraMovementFlags)~=0 then return false end
    if a.castPending or a.autoAttacking or a.autoAttackRequested or a.autoAttackUnconfirmed
       or a.motionUnconfirmed or a.moving or a.traveling or (a.recovery or {}).active then return false end
    return position(context) ~= nil and (allowLease or (a.interactionOwner or "") == "")
end
local function journal(context)
    local q = context.observations.quests or {}
    if not equal(q.sessionId,context.state.body.sessionId) or not q.questLogKnown
       or number(q.questLogRevision)<=0 or #(q.questLog or {})~=25 then return nil end
    local seen = {}
    for _,row in ipairs(q.questLog) do
        local id = number(row.questId)
        if id>0 then if seen[tostring(id)] then return nil end; seen[tostring(id)]=row end
    end
    return q,seen
end
-- Server-reported rewarded quests (AzerothCore m_RewardedQuests), read through
-- an optional goal observation `completed` = buddy-quests.completed_quests
-- filtered to the goal's quest ids. A rewarded quest is done: never a missing
-- pickup, objective or hand-in. Without the observation nothing here changes.
local function rewarded_in(observations, sessionId, id)
    local c = (observations or {}).completed
    if type(c)~="table" or not equal(c.sessionId,sessionId) then return false end
    for _,value in ipairs(c.questIds or {}) do if equal(value,id) then return true end end
    return false
end
local function rewarded(context, id)
    return rewarded_in(context.observations,context.state.body.sessionId,id)
end
local function giver(context, entry)
    local w = (context.observations.world or {}).self or {}
    local found
    for _,near in ipairs((context.observations.quests or {}).nearby or {}) do
        local npc=near.creature or {}
        if equal(npc.entry,entry) and npc.present and npc.aliveKnown and npc.alive and npc.mapKnown
           and equal(npc.mapId or 0,w.mapId or 0) and npc.positionKnown and number(npc.positionRevision)>0
           and npc.unitFlagsKnown and not flag(npc.unitFlags,0x80000) and flag(npc.npcFlags,2)
           and type(npc.guid)=="string" and npc.guid~="0" then
            if found then return nil end -- Ambiguous observed entry is not an interaction binding.
            found=near
        end
    end
    return found
end
local function reward_proof(context, frame)
    local q,log=journal(context)
    local receipt=(q or {}).lastReward or {}
    return q and frame.binding and equal(receipt.questId,frame.data.questId)
       and equal(receipt.npcGuid,frame.guid) and equal(receipt.offerRevision,frame.binding.offerRevision)
       and (receipt.status=="REWARD_CONFIRMED" or receipt.status==2)
       and receipt.serverRewardObserved and receipt.logRemovalConfirmed
       and equal(receipt.baselineLogRevision,frame.binding.baselineLogRevision)
       and number(receipt.confirmedLogRevision)>number(receipt.baselineLogRevision)
       and number(q.questLogRevision)>=number(receipt.confirmedLogRevision)
       and not log[tostring(frame.data.questId)] and receipt
end
-- The server answered this claim by offering the reward again (a full
-- backpack, for one): a definite refusal of this press, not an UNKNOWN.
local function reward_refusal(context, frame)
    local q=journal(context)
    local receipt=(q or {}).lastReward or {}
    if not (q and frame.binding and equal(receipt.questId,frame.data.questId) and equal(receipt.npcGuid,frame.guid)
       and equal(receipt.offerRevision,frame.binding.offerRevision)
       and equal(receipt.baselineLogRevision,frame.binding.baselineLogRevision)
       and (receipt.status=="REWARD_REJECTED" or receipt.status==4)) then return nil end
    return "reward_rejected:"..tostring(receipt.failure or "unknown")
end
local function acceptance_proof(context, frame)
    local q,log=journal(context)
    local receipt=(q or {}).lastAcceptance or {}
    return q and frame.binding and log[tostring(frame.data.questId)]
       and equal(receipt.questId,frame.data.questId) and equal(receipt.npcGuid,frame.guid)
       and equal(receipt.offerRevision,frame.binding.offerRevision)
       and (receipt.status=="CONFIRMED_IN_LOG" or receipt.status==2)
       and equal(receipt.baselineLogRevision,frame.binding.baselineLogRevision)
       and number(receipt.confirmedLogRevision)>number(receipt.baselineLogRevision)
       and number(q.questLogRevision)>=number(receipt.confirmedLogRevision) and receipt
end
-- Selection is a preference over the current offer, never an equip/upgrade proof.
-- A composition may supply read-only normal-query or public-template metadata.
local rewardConfig
local function reward_choice(context,choices,override)
    if #choices==0 then return nil end
    if #choices==1 then
        if number(choices[1].itemId)<=0 then return nil,"reward_item_unknown" end
        return choices[1],"only_offered_choice"
    end
    local config=override or context.state.goal.params.rewardSelection or rewardConfig
    if type(config)~="table" or type(config.items)~="table" then
        return nil,"reward_choice_requires_selection"
    end
    local self=(context.observations.world or {}).self or {}
    local selected=quest_rewards.decide({
        mode=config.mode,choices=choices,items=config.items,
        classId=self.classKnown==true and self.classId or nil,
        level=self.levelKnown==true and self.level or nil,
        raceId=self.raceKnown==true and self.raceId or nil,
        weaponSubclasses=config.weaponSubclasses or {},
    })
    if selected.status~="selected" then return nil,selected.reason end
    return choices[selected.position],selected.reason,selected.vendorValueCopper
end

local handlers,extensions={},{}
local waiting_for_member_turnin, optional_return, enter_hunt
local function defer_child(context,frame,reason)
    -- Only a definite, fully idle child can yield to another quest. Pending
    -- calls, an owned/replacement lease and uncertain cleanup stay on stack.
    if frame.waiting or not quiet(context,false) or (context.observations.quests or {}).actionInFlight then
        return tasks.await(context,reason)
    end
    tasks.pop(context,{status="blocked",reason=reason,taskKind=frame.kind,data=frame.data})
    return tasks.await(context,"quest_child_deferred")
end
local function deferred(context,kind,id)
    local row=(context.memory.deferredQuests or {})[kind..":"..tostring(id)]
    return row and number(context.state.now)<number(row.retryAfter)
end

local function opportunity(context,frame)
    local entries=context.state.goal.params.opportunities or {}
    assert(type(entries)=="table" and #entries<=4,"bounded optional children required")
    context.memory.opportunityTasks=context.memory.opportunityTasks or {}
    if frame.opportunity and frame.child then
        local row=context.memory.opportunityTasks[frame.opportunity]
        row.status=frame.child.status;row.reason=frame.child.reason;row.confirmed=frame.child.confirmed
        frame.opportunity=nil;frame.child=nil
    end
    if frame.waiting or frame.token or frame.child or not quiet(context,false) then return false end
    local seen={}
    for _,entry in ipairs(entries) do
        local kind=entry.kind;local cooldown=entry.cooldownSeconds or 60;local limit=entry.maxRuns or 1
        assert(type(kind)=="string" and #kind<=48 and extensions[kind] and not seen[kind]
            and type(entry.params)=="table" and type(cooldown)=="number" and cooldown>=5 and cooldown<=300
            and type(limit)=="number" and limit%1==0 and limit>=1 and limit<=8,"registered bounded child required")
        seen[kind]=true
        local row=context.memory.opportunityTasks[kind] or {runs=0,nextAt=0}
        context.memory.opportunityTasks[kind]=row
        if number(row.runs)<limit and number(context.state.now)>=number(row.nextAt) then
            row.runs=number(row.runs)+1;row.nextAt=number(context.state.now)+cooldown
            frame.opportunity=kind;tasks.push(context,kind,entry.params);return true
        end
    end
    return false
end

-- Geometry is obtained before custody; it is never an observed pose or
-- permission to move. TravelTo independently plans the returned endpoint.
local function same_point(a,b)
    return type(a)=="table" and type(b)=="table" and a.known and a.mapKnown and b.known and b.mapKnown
        and equal(a.mapId or 0,b.mapId or 0) and number(a.x)==number(b.x)
        and number(a.y)==number(b.y) and number(a.z)==number(b.z)
end
local function geometry(p,map)
    if type(p)~="table" or not p.known or not p.mapKnown or not equal(p.mapId or 0,map or 0) then return false end
    for _,key in ipairs({"x","y","z"}) do
        if p[key]~=nil and (type(p[key])~="number" or p[key]~=p[key] or math.abs(p[key])>40000) then return false end
    end
    return true
end
-- Static anchors are candidate query destinations, never observed presence
-- or permission to move without the native planner's verified endpoint.
local function travel_anchor(context,frame,p)
    local anchors=context.state.goal.params.travelAnchors or {}
    if type(anchors)~="table" or #anchors>16 then return nil end
    local best,index,remaining=nil,nil,distance(p,frame.data)
    for i,anchor in ipairs(anchors) do
        local valid=type(anchor)=="table" and type(anchor.mapId)=="number"
            and anchor.mapId>=0 and anchor.mapId%1==0 and equal(anchor.mapId,p.mapId or 0)
        for _,axis in ipairs({"x","y","z"}) do
            local v=type(anchor)=="table" and anchor[axis] or nil
            if type(v)~="number" or v~=v or math.abs(v)>40000 then valid=false end
        end
        if valid and not (frame.anchorTried or {})[tostring(i)] then
            local left=distance(anchor,frame.data)
            if distance(p,anchor)<=1000 and remaining-left>=100 and (not best or left<distance(best,frame.data)) then
                best,index=anchor,i
            end
        end
    end
    return best,index
end
-- The native planner refuses a destination sample that lies just off the
-- walkable ground polygon (an NPC standing on a step or rug). Arrival already
-- accepts 3 yards, so a refused point may be approached by ground samples on a
-- 2-yard ring, nearest the current pose first. Only this exact refusal: any
-- other route failure keeps its normal blocked outcome.
local OFF_GROUND_DESTINATION="rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = complete recovery corridor: destination: sample is outside ground polygon"
local NEAR_RING_YARDS=2
local NEAR_RING={{1,0},{0.7071,0.7071},{0.7071,-0.7071},{0,1},{0,-1},{-0.7071,0.7071},{-0.7071,-0.7071},{-1,0}}
local function near_destination(frame,p,index)
    local d=frame.data;local dx,dy=number(p.x)-number(d.x),number(p.y)-number(d.y)
    local length=math.sqrt(dx*dx+dy*dy)
    if length<0.01 then dx,dy,length=1,0,1 end
    dx,dy=dx/length,dy/length
    local r=NEAR_RING[index]
    return {mapId=d.mapId or 0,x=number(d.x)+(dx*r[1]-dy*r[2])*NEAR_RING_YARDS,
            y=number(d.y)+(dx*r[2]+dy*r[1])*NEAR_RING_YARDS,z=number(d.z)}
end
local function travel_blocked(context,reason)
    tasks.pop(context,{status="blocked",reason=reason})
end
-- The party service starts with an empty Group until its first roster
-- update. Permit that solo case, never a partial roster or a missing read.
local function turnin_binding(state,member)
    local obs=state.observations or {}
    local party=obs.party or {}
    local group,visit=party.group,(obs.encounter or {}).visitId
    if not group or not equal(party.sessionId,state.body.sessionId) or number(visit)<=0 then return end
    if group.inGroup then
        if not group.known or number(group.groupGuid)<=0 or not equal(group.leaderGuid,state.body.selfGuid) then return end
    elseif member or number(group.groupGuid)~=0 or number(group.leaderGuid)~=0 or #(group.members or {})>0 then
        return
    end
    if member then
        local found=false
        for _,m in ipairs(group.members or {}) do
            if equal(m.guid,member) and m.online then found=true;break end
        end
        if not found then return end
    end
    return {visitId=visit,grouped=group.inGroup==true,groupGuid=group.groupGuid,member=member}
end
-- Quests.state retains Nearby until a Discover replaces it. A visit
-- change invalidates this evidence even if the map and NPC still match.
local function discovery_scope(state)
    local enc=(state.observations or {}).encounter or {}
    if equal(enc.sessionId,state.body.sessionId) and equal(enc.selfGuid,state.body.selfGuid)
       and number(enc.visitId)>0 and type(enc.mapId)=="number" then
        return tostring(enc.sessionId).."|"..tostring(enc.selfGuid).."|"..tostring(enc.visitId).."|"..tostring(enc.mapId)
    end
end
local function current_discovery(state)
    return state.memory.giverScope and state.memory.giverScope==discovery_scope(state)
end
-- An out-of-reach floor inside the local map radius needs a witnessed
-- giver. The map pin alone does not identify the NPC or its floor.
local function giver_at(state,key,point)
    local obs=state.observations or {}
    local near=giver(state,point.entry)
    return current_discovery(state) and near and near.distanceKnown and equal(near.creature.guid,key)
       and equal((obs.quests or {}).sessionId,state.body.sessionId)
       and equal((obs.encounter or {}).mapId,point.mapId or 0)
       and equal(near.creature.mapId or 0,point.mapId or 0) and distance(near.creature,point)==0
end
local leader_near, inquiry_scope
-- A member in formation can be just outside interaction range while the
-- leader is standing at the giver. Only the member's own interrupted list
-- permits this one short approach. Pin both roster reads and the leader.
local HOLD_OWNER="expedition_member_work"
local function formation_roster(group,self,visit)
    local seen,keys={},"|"..tostring(visit)
    if not group or not group.known or not group.inGroup or equal(group.leaderGuid,self) then return end
    for _,row in ipairs(group.members or {}) do
        if not row.online or number(row.guid)<=0 or seen[row.guid] then return end
        seen[row.guid]=true;keys=keys.."|"..tostring(row.guid)
    end
    if seen[self] and seen[group.leaderGuid] then
        return tostring(group.groupGuid).."|"..tostring(group.leaderGuid)..keys
    end
end
-- A turn-in marker can be offset from the actual giver. Count it only
-- as evidence that we and the leader met at our own reported stop.
local function reported_stop(context,proof)
    local memory=context.memory
    local key=tostring(proof.questId)
    local pin=(memory.poi or {})[key] or {}
    local stop=pin.turnin
    local told=(memory.toldParty or {})[key] or {}
    local age=number(context.state.now)-number(told.at)
    local sent=told.writtenStop
    local elapsed=sent and number(context.state.now)-number(sent.at)
    if sent and sent.point and elapsed>=0 and elapsed<300 and sent.roster==proof.roster
       and equal(sent.sessionId,context.state.body.sessionId) and equal(sent.selfGuid,context.state.body.selfGuid)
       and equal(sent.visitId,proof.visitId) and equal(sent.logRevision,proof.logRevision)
       and memory.toldKey==proof.roster and told.kind=="TURNIN" and age>=0 and age<300
       and equal(pin.sessionId,context.state.body.sessionId) and pin.state=="located"
       and stop and stop.objectiveIndex==-1 and equal(stop.mapId or 0,proof.npc.mapId)
       and equal(sent.point.mapId or 0,stop.mapId or 0) and distance(stop,sent.point)==0
       and distance(stop,proof.leader)<=3 and distance(stop,proof.origin)<=6 and distance(stop,proof.npc)<=16 then
        return stop
    end
end
local function current_giver_body(world,npc,key)
    for _,row in ipairs(world.nearbyCreatures or {}) do
        if equal(row.guid,key) and equal(row.entry,npc.entry) and row.present and row.aliveKnown and row.alive
           and row.positionKnown and row.mapKnown and equal(row.mapId or 0,npc.mapId) and distance(row,npc)==0
           and row.unitFlagsKnown and not flag(row.unitFlags,0x80000) and flag(row.npcFlags,2)
           and not flag(row.movementFlags,0x08000000)
           and (number(row.movementFlags)%256==0 or number(row.positionAgeMs)<=1500) then return true end
    end
    return false
end
local function formation_at(context,proof)
    local state,obs=context.state,context.observations
    local group=(obs.party or {}).group or {}
    local current=formation_roster(group,state.body.selfGuid,proof.visitId)
    local world=obs.world or {}
    local leader=world.owner or {}
    local q,log=journal(context)
    local own=log and log[tostring(proof.questId)]
    local npc=proof.npc
    local age=number(state.now)-proof.at
    local owner=(obs.actions or {}).movementOwner or {}
    local hold=context.memory.movementHold or {}
    local reported=proof.stop and reported_stop(context,proof)
    if proof.stop and (not reported or distance(reported,proof.stop)>0) then return false end
    if not current or current~=proof.roster
       or current~=formation_roster(((obs.encounter or {}).party or {}).group,state.body.selfGuid,proof.visitId)
       or proof.scope~=inquiry_scope(state) or age<0 or age>=60
       or not own or not own.complete or own.failed or not equal(q.questLogRevision,proof.logRevision)
       or not equal(group.leaderGuid,leader.guid) or not leader.present or not leader.aliveKnown or not leader.alive
       or not leader.mapKnown or not equal(leader.mapId or 0,npc.mapId) or not leader.positionKnown or leader.positionInferred
       or distance(leader,proof.leader)>0 or number(leader.positionRevision)<number(proof.leader.revision)
       or not leader.movementFlagsKnown or number(leader.movementFlags)~=0 or number(leader.extraMovementFlags)~=0
       or (leader.unitFlagsKnown and flag(leader.unitFlags,0x80000)) or (leader.healthKnown and number(leader.health)<=0)
       or not (world.self or {}).positionKnown or not equal(world.self.mapId or 0,npc.mapId) or world.self.positionInferred
       or (owner.active and (owner.owner~=HOLD_OWNER or not hold.token or number(hold.revision)<=0
           or not equal(owner.revision,hold.revision) or number(owner.remainingMs)<=0)) then return false end
    return current_giver_body(world,npc,proof.key)
end
-- The leader has already earned this exact reward. A member's marker
-- may miss that giver even when everyone meets at the marker. During
-- the existing wait, approach that same live body once. No member's
-- offer or ability to interact follows from our own receipt.
local function member_giver(context,leased)
    local state,obs=context.state,context.observations
    local visit=context.memory.turninVisit
    if not visit or not waiting_for_member_turnin or not state.goal.params.autoQuests or not current_discovery(state) then return end
    local waiting,peer=waiting_for_member_turnin(state)
    if not waiting or not peer or not peer.mapKnown or peer.positionInferred or not peer.aliveKnown
       or not peer.alive or number(peer.positionRevision)<=0 or number(peer.positionAgeMs)>15000 then return end
    local trip=visit.point
    local binding,enc=trip.turnin,obs.encounter
    local p=position(context)
    local q,log=journal(context)
    local id=tostring(trip.questId)
    local receipt=(context.memory.completed or {})[id]
    local age=number(state.now)-number(context.memory.discoveredAt)
    local roster=formation_roster(obs.party.group,binding.member,binding.visitId)
    if not receipt or receipt.status~="REWARD_CONFIRMED" or not receipt.serverRewardObserved
       or not receipt.logRemovalConfirmed or not equal(receipt.questId,id) or not q or log[id] or q.actionInFlight
       or not roster or roster~=formation_roster((enc.party or {}).group,binding.member,binding.visitId)
       or not equal(enc.mapId,trip.mapId or 0)
       or not equal(peer.mapId or 0,trip.mapId or 0) or not p or distance(p,peer)>8
       or not same_point(p,visit.pose) or number(p.revision)<number(visit.pose.revision)
       or (obs.actions.movementOwner or {}).active or not quiet(context,leased)
       or number(context.memory.discoveredAt)<visit.at or age<0 or age>=20 then return end
    for _,near in ipairs(q.nearby or {}) do
        local npc=near.creature or {}
        if equal(npc.guid,receipt.npcGuid) and near.blockedReason=="questgiver_outside_conservative_range"
           and not near.canInteract and near.distanceKnown and giver_at(state,npc.guid,npc)
           and current_giver_body(obs.world,npc,npc.guid) and distance(peer,npc)>4
           and distance(p,npc)>4 and distance(p,npc)<=16 and math.abs(number(p.z)-number(npc.z))<=2
           and math.abs(number(near.distance)-distance(p,npc))<=0.1 then
            return {mapId=npc.mapId or 0,x=npc.x,y=npc.y,z=npc.z,
                memberGiver={key=npc.guid,entry=npc.entry,at=visit.at,visitId=binding.visitId,member=binding.member,
                    roster=roster,sessionId=state.body.sessionId,questId=trip.questId}}
        end
    end
end
-- A scoped inquiry still belongs to the original arrival while its own
-- completed quest, marker and party are unchanged.
local function marker_current(context,proof)
    local visit=context.memory.turninVisit
    local age=number(context.state.now)-number(proof.arrived)
    local _,log=journal(context)
    local key=tostring(proof.questId)
    local own=log and log[key]
    local marker=((context.memory.poi or {})[key] or {}).turnin
    return visit and visit.inquiry and visit.at==proof.arrived and age>=0 and age<75
       and proof.scope==inquiry_scope(context.state) and own and own.complete and not own.failed
       and marker and equal(marker.mapId or 0,proof.marker.mapId or 0) and distance(marker,proof.marker)==0
end
-- Recheck trip ownership before planning, on the plan response and
-- after acquisition. Never interrupt settlement of an already-sent call.
local function turnin_current(context,frame,plan,beforePlan)
    local goal=frame.data.memberGiver
    if goal then
        local trip=member_giver(context,frame.token~=nil)
        local current=trip and trip.memberGiver
        return current and current.at==goal.at and current.key==goal.key and current.entry==goal.entry
           and equal(current.member,goal.member) and equal(current.questId,goal.questId)
           and goal.sessionId==current.sessionId and current.roster==goal.roster
           and equal(trip.mapId,frame.data.mapId) and distance(trip,frame.data)==0
    end
    local step=frame.data.memberStep
    if step then
        local p=position(context)
        if not formation_at(context,step) or not p or distance(step.npc,frame.data)>0 then return false end
        if number(frame.legs)>0 then return distance(p,step.npc)<=3 end
        local read=(context.memory.browsed or {})[step.key] or {}
        local missed=read.missed
        local near=giver(context,step.npc.entry)
        local hold=(context.observations.actions or {}).movementOwner or {}
        local elapsed=number(context.state.now)-step.at
        if not missed or not missed.walkTried or not equal(read.offerRevision,step.revision)
           or not equal(missed.revision,step.revision) or not equal(missed.questId,step.questId) or missed.scope~=step.scope
           or elapsed>=20 or not same_point(p,step.origin) or not equal(p.revision,step.origin.revision)
           or ((plan or frame.token) and not hold.active)
           or not giver_at(context.state,step.key,step.npc) or context.observations.quests.actionInFlight
           or not near or near.blockedReason~="questgiver_outside_conservative_range" or near.canInteract then return false end
        -- A hold can use up the last fresh tick. Wait only before the
        -- first plan and only for a genuinely newer stationary reading.
        local leader=context.observations.world.owner
        if beforePlan and frame.staleLeader and elapsed>=14 then return false end
        if number(leader.positionAgeMs)>15000 or number(leader.positionRevision)<=number(frame.staleLeader) then
            if beforePlan and hold.active and number(hold.remainingMs)>=15000
               and elapsed<14 and quiet(context,false) then
                frame.staleLeader=leader.positionRevision
                return false,true
            end
            return false
        end
        return true
    end
    local binding=frame.data.turnin or frame.data.giverTrip
    if not binding then return not frame.data.toward end
    local current=turnin_binding(context.state,binding.member)
    if not current or current.grouped~=binding.grouped or not equal(current.visitId,binding.visitId)
       or (binding.grouped and not equal(current.groupGuid,binding.groupGuid))
       or (plan and not equal(plan.visitId,binding.visitId))
       or (frame.token and not same_point(position(context),frame.planStart)) then return false end
    if frame.data.giverTrip then
        if frame.data.arrival and not marker_current(context,frame.data.arrival) then return false end
        -- The final confirmed step may outlive the old Nearby list. Reaching
        -- the requested floor permits a fresh discovery, never another step.
        local p=position(context)
        if not plan and not frame.token and number(frame.legs)>0 and p and distance(p,frame.data)<=3 then return true end
        return giver_at(context.state,frame.data.giverGuid,frame.data)
    end
    -- A member reports a place to visit. Only our own trip requires our quest.
    if frame.turninWithdrawn then return false end
    if binding.member then return true end
    local _,log=journal(context)
    local own=log and log[tostring(frame.data.questId)]
    return own and own.complete and not own.failed
end
local function travel_arrived(context,frame)
    if frame.data.giverTrip then context.memory.discoveredAt=nil;context.memory.giverScope=nil end
    -- A visit can cover several members' requests for the same place.
    -- An intermediate approach point says nothing about the final giver.
    if frame.data.turnin and frame.data.turnin.grouped and not frame.data.toward then
        local p=position(context)
        local visit={at=context.state.now,point=frame.data,afterTravel=number(frame.legs)>0}
        if geometry(p,frame.data.mapId) and number(p.revision)>0 then visit.pose=p end
        context.memory.turninVisit=visit
        if visit.afterTravel and frame.data.turnin.member and (context.memory.completed or {})[tostring(frame.data.questId)] then
            context.memory.discoveredAt=nil
            context.memory.giverScope=nil
        end
    end
    tasks.pop(context,{status="arrived"})
end
-- Only an optional giver browse yields its trip when the leader moves on.
-- A hand-in or pickup that was already started still owns its own outcome.
local function browse_leader_left(context)
    local stack=context.memory.stack
    local parent=stack[#stack-1]
    return parent and parent.kind=="browse" and not leader_near(context)
end
-- A displaced endpoint must be newer than the planned start. A later
-- observation may correct that endpoint, but only at a newer revision.
local function same_or_newer(p,prior)
    return number(p.revision)>number(prior.revision)
        or (equal(p.revision,prior.revision) and same_point(p,prior))
end
local function mission_settled(frame,p)
    local stop=frame.missionStop
    local release=frame.releasePose or stop
    return stop and number(stop.revision)>number(frame.planStart.revision)
        and geometry(release,frame.destination.mapId)
        and same_or_newer(release,stop) and same_or_newer(p,release)
end
-- The operation and its later settled pose must each show real progress.
-- Movement by a new owner after release cannot rescue a stationary attempt.
local function mission_progress(frame,p)
    local start=frame.planStart
    return distance(start,frame.destination)-distance(p,frame.destination)>=3
        and distance(start,frame.data)-distance(p,frame.data)>=3
end
-- An observed member beside a giver may still be browsing. Other bodies'
-- interactions are private: allow one short departure window on a long
-- grouped hunt. Never infer quest state or delay an already issued walk.
local function member_at_giver(context,frame)
    local now,p=context.state.now,position(context)
    local mission=frame.data.mission
    if not mission or not p or distance(p,mission.huntStep or frame.data)<=45
       or (frame.departBy and now>=frame.departBy) then return false end
    local world=context.observations.world or {}
    local group=(context.observations.party or {}).group or {}
    local online={}
    for _,m in ipairs(group.members or {}) do
        if m.online and not equal(m.guid,context.state.body.selfGuid) then online[tostring(m.guid)]=true end
    end
    local function nearby(row)
        return row.present and row.aliveKnown and row.alive and row.positionKnown and row.mapKnown
            and equal(row.mapId or 0,p.mapId or 0)
    end
    for _,m in ipairs(world.nearbyPlayers or {}) do
        if online[tostring(m.guid)] and nearby(m) and number(m.positionRevision)>0 and number(m.positionAgeMs)<=15000
           and m.movementFlagsKnown and number(m.movementFlags)==0 and number(m.extraMovementFlags)==0
           and distance(p,m)>10 and distance(p,m)<=45 then
            for _,npc in ipairs(world.nearbyCreatures or {}) do
                if nearby(npc) and npc.npcFlagsKnown and flag(npc.npcFlags,2) and distance(m,npc)<=4 then
                    frame.departBy=frame.departBy or now+15
                    return true
                end
            end
        end
    end
    return false
end
local function clear_plan(frame)
    frame.planStart=nil;frame.destination=nil;frame.planGoal=nil;frame.planAnchor=nil
    frame.stage="start"
end
local function wait_for_member(context,frame)
    clear_plan(frame)
    if frame.waitDeparture then
        -- The release consumed a tick. Recheck the peer and deadline from
        -- start, with no token, old route, or remaining call to settle.
        frame.waitDeparture=nil
        return handlers.travel(context,frame)
    end
    return tasks.await(context,"waiting_for_member_at_giver")
end
-- Retire only the travel child, never a call already issued.
local function finish_interrupted_trip(context,reason)
    tasks.pop(context,{status=reason})
    return tasks.await(context,reason)
end
-- A one-point partial corridor can describe a skipped vertical step at
-- the body's feet. It supplies evidence for looking around, never a walk.
local function blocked_rise(reply,start)
    local e=reply.unwalkedEdge
    local points=reply.plannedPoints or {}
    if not e or not e.from or not e.to or reply.guidanceStatus~="partial_corridor"
       or reply.goalReached or number(reply.pointCount)~=1 or number(reply.pathLength)~=0
       or #points~=1 or distance(points[1],start)~=0 or not same_point(reply.endpoint,start)
       or distance(e.from,start)>1 then return false end
    local rise=number(e.to.z)-number(e.from.z)
    local run=math.sqrt((number(e.to.x)-number(e.from.x))^2+(number(e.to.y)-number(e.from.y))^2)
    return rise>1.2 and rise>1.19*run and math.abs(rise-number(e.rise))<0.005
        and math.abs(run-number(e.run))<0.005
end
-- Only current party hand-ins or a witnessed giver justify the detour.
-- Nearby in quests.state is cached. Check that exact body in World too.
local CLIMB_RANGE = 32
local function climb_scope(context,frame)
    local d,obs=frame.data,context.observations
    local scope=inquiry_scope(context.state)
    local p=position(context)
    if not scope or not context.state.goal.params.autoQuests or not optional_return
       or d.toward or frame.planAnchor or frame.nearPoint or frame.turninWithdrawn
       or not p or not equal(p.mapId or 0,d.mapId or 0) or distance(p,d)>CLIMB_RANGE
       or not equal(obs.encounter.mapId,d.mapId or 0) or not equal(((obs.world or {}).self or {}).mapId or 0,d.mapId or 0)
       or not turnin_current(context,frame) then return end
    if d.turnin then
        return scope.."|turnin|"..tostring(d.turnin.member).."|"..tostring(d.questId)
    end
    local parent=context.memory.stack[#context.memory.stack-1]
    local row=parent and parent.kind=="browse" and parent.data
    local guid,entry=d.giverGuid or (row and row.guid),d.entry or (row and row.npcEntry)
    if not (row or d.giverTrip) or not guid or not entry or browse_leader_left(context) then return end
    local key=scope.."|giver|"..tostring(guid)
    -- After a confirmed landing, allow arrival to invalidate Nearby and
    -- request a fresh discovery. This exception cannot start another leg.
    if d.giverTrip and frame.climb and frame.climb.direct and not frame.token
       and frame.stage=="start" and distance(p,d)<=3 then return key end
    local near=giver(context,entry)
    if not near or not near.distanceKnown or not equal(near.creature.guid,guid)
       or not equal(obs.quests.sessionId,context.state.body.sessionId) or distance(near.creature,d)>0 then return end
    for _,npc in ipairs((obs.world or {}).nearbyCreatures or {}) do
        if equal(npc.guid,guid) and equal(npc.entry,entry) and npc.present and npc.aliveKnown and npc.alive
           and npc.mapKnown and equal(npc.mapId or 0,d.mapId or 0) and npc.positionKnown
           and distance(npc,d)==0 then return key end
    end
end
local function climb_current(context,frame)
    local climb=frame.climb
    return not climb or (climb.scope==climb_scope(context,frame) and distance(climb.goal,frame.data)==0)
end
-- Survey once, with the native limit of 32 columns. Heights are candidates
-- only. Every leg still starts at the observed pose and must independently
-- reach its requested landing with no unwalked edge.
local function survey_floors(context,frame,ended)
    local start=frame.planStart
    local points={}
    for _,radius in ipairs({12,16}) do
        for i=0,15 do
            local angle=i*3.141592653589793/8
            points[#points+1]={x=start.x+radius*math.cos(angle),y=start.y+radius*math.sin(angle),z=start.z}
        end
    end
    local body=context.state.body
    local reply,out=tasks.call(context,frame,"buddy-actions.ground_layers",
        {sessionId=body.sessionId,selfGuid=body.selfGuid,mapId=start.mapId or 0,points=points},"surveying_alternate_floors")
    if out then return out end
    if ended then return finish_interrupted_trip(context,ended) end
    local p=position(context)
    if not equal(reply.sessionId,body.sessionId) or not equal(reply.selfGuid,body.selfGuid)
       or not equal(reply.visitId,(context.observations.encounter or {}).visitId) or not equal(reply.mapId or 0,start.mapId)
       or not same_point(p,start) or not equal(p.revision,start.revision) or not climb_current(context,frame)
       or #(reply.columns or {})~=#points then travel_blocked(context,"floor_survey_changed");return end
    local candidates=frame.climb.candidates
    for i,col in ipairs(reply.columns) do
        if not col.point or distance(col.point,points[i])>0.01 then travel_blocked(context,"floor_survey_changed");return end
        if (col.error or "")=="" then
            for _,h in ipairs(col.heights or {}) do
                if type(h)=="number" and h>start.z+1.2 and h<frame.data.z-1.2 and #candidates<32 then
                    candidates[#candidates+1]={x=number(col.point.x),y=number(col.point.y),z=h}
                end
            end
        end
    end
    clear_plan(frame)
    return tasks.await(context,"checking_alternate_floor")
end
local function next_landing(frame,p)
    local c=frame.climb
    if c.direct then return frame.data,0 end
    local best,index
    for i,point in ipairs(c.candidates) do
        if not point.tried and point.z>number(p.z)+1.2
           and (not best or distance(p,point)<distance(p,best)) then best,index=point,i end
    end
    return best,index
end
-- A rejected origin cannot be repaired by choosing another destination.
-- Confirm it independently on the same unissued departure before asking
-- the encounter policy for its single guarded floor step.
local OFF_GROUND_START="rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = complete recovery corridor: start: sample is outside ground polygon"
local function floor_policy(context)
    local policy=context.observations.policy or {}
    local d=policy.latestDecision or {}
    if (policy.fault or "")=="" and number(policy.generation)>0 and equal(d.generation,policy.generation) then
        return d.output
    end
end
local function floor_peer(context,p)
    local obs=context.observations
    local group=obs.party.group
    local seen,peer,distanceTo={},nil,nil
    for _,m in ipairs(group.members or {}) do
        if not m.online or seen[m.guid] then return end
        seen[m.guid]=true
    end
    if not seen[context.state.body.selfGuid] then return end
    for _,u in ipairs(obs.world.nearbyPlayers or {}) do
        if seen[u.guid] and not equal(u.guid,context.state.body.selfGuid) and u.present
           and u.aliveKnown and u.alive and u.positionKnown and not u.positionInferred and u.mapKnown
           and equal(u.mapId or 0,p.mapId or 0) and number(u.positionRevision)>0 and number(u.positionAgeMs)<=15000
           and u.movementFlagsKnown and number(u.movementFlags)==0 and number(u.extraMovementFlags)==0 then
            local d=distance(p,u)
            if d>=5 and d<=20 and math.abs(number(u.z)-number(p.z))<=d*.5 and (not peer or d<distanceTo) then
                peer,distanceTo=u,d
            end
        end
    end
    if peer then return {x=number(peer.x),y=number(peer.y),z=number(peer.z)} end
end
-- The start can be on a ledge where the native hop hits a ceiling.
-- Sample a single short stride around the *observed* body. A floor column
-- only ranks bearings. The existing grounded press still has to establish
-- physical support at every sample and keep creature clearances.
local function edge_columns(p)
    local points={}
    for i=0,31 do
        local angle=i*3.141592653589793/16
        points[#points+1]={x=number(p.x)+1.4*math.cos(angle),y=number(p.y)+1.4*math.sin(angle),z=number(p.z)}
    end
    return points
end
local function edge_choice(context,p,reply)
    local body=context.state.body
    if not equal(reply.sessionId,body.sessionId) or not equal(reply.selfGuid,body.selfGuid)
       or not equal(reply.visitId,(context.observations.encounter or {}).visitId)
       or not equal(reply.mapId or 0,p.mapId or 0) or #(reply.columns or {})~=32 then return end
    local best,offset
    for i,q in ipairs(edge_columns(p)) do
        local col=reply.columns[i]
        if not col or not col.point or distance(q,col.point)>.01 or (col.error or "")~="" then return end
        for _,h in ipairs(col.heights or {}) do
            if type(h)~="number" or not (math.abs(h)<100000) then return end
            local delta=math.abs(h-q.z)
            if h>=q.z-3 and h<=q.z+1 and (not best or delta<offset) then
                best,offset={x=q.x,y=q.y,z=h},delta
            end
        end
    end
    return true,best
end
local function recover_start(context,frame)
    local survey
    if frame.stage=="edge" then
        local reply,out=tasks.call(context,frame,"buddy-actions.ground_layers")
        if out then return out end
        survey=reply
    end
    local p=position(context)
    local output=floor_policy(context)
    local a=context.observations.actions or {}
    if not frame.data.supplyScope or frame.floorCommand or frame.token or frame.planAnchor or frame.nearPoint
       or number(frame.legs)>0 or not quiet(context,false) or (a.movementOwner or {}).active
       or not turnin_current(context,frame) or not same_point(p,frame.planStart)
       or not equal(p.revision,frame.planStart.revision) or #(context.state.pending or {})>0
       or not output or output.action or (output.task and output.task.phase~="complete")
       or (output.leadObjective and not output.leadObjective.ended and output.leadObjective.phase~="canceled") then return end
    local now=context.state.now
    if not frame.originMiss then
        frame.originMiss={at=now,pose=p,generation=context.observations.policy.generation}
        clear_plan(frame)
        return tasks.await(context,"confirming_refused_start")
    end
    local miss=frame.originMiss
    if now<miss.at or now-miss.at>15 or not same_point(miss.pose,p) or not equal(miss.pose.revision,p.revision)
       or not equal(miss.generation,context.observations.policy.generation) then return end
    local toward=floor_peer(context,p)
    if not toward then return end
    if not survey then
        if frame.stage=="edge" then return end
        local body=context.state.body
        frame.stage="edge"
        local _,wait=tasks.call(context,frame,"buddy-actions.ground_layers",
            {sessionId=body.sessionId,selfGuid=body.selfGuid,mapId=p.mapId or 0,points=edge_columns(p)},"measuring_return_footing")
        return wait
    end
    local verified,edge=edge_choice(context,p,survey)
    if not verified or frame.data.ownSupply and not edge then return end
    local single
    if edge then
        local w=(context.observations.world or {}).self or {}
        local group=context.observations.party.group
        local body=context.state.body
        if not equal(w.guid,body.selfGuid) or not equal(group.leaderGuid,body.selfGuid)
           or not w.positionKnown or w.positionInferred or number(w.positionRevision)<=0
           or not w.mapKnown or not equal(w.mapId or 0,p.mapId or 0) or distance(w,p)>.01 then return end
        single={sessionId=body.sessionId,selfGuid=body.selfGuid,visitId=context.observations.encounter.visitId,
                mapId=p.mapId or 0,groupGuid=group.groupGuid,leaderGuid=group.leaderGuid,
                x=p.x,y=p.y,z=p.z,positionRevision=w.positionRevision}
    end
    local id="return-floor-"..tostring(context.memory.serial+1)
    frame.floorCommand={id=id,at=now,edge=edge}
    frame.stage="regain"
    local _,wait=tasks.call(context,frame,"session.send_event",
        {kind="command",value={id=id,task="regain_floor",offmesh=not edge or nil,toward=edge or toward,singleStep=single}},"requesting_ground_recovery")
    return wait
end
local function settle_floor(context,frame)
    local cmd=frame.floorCommand
    if frame.waiting then
        local reply,out=tasks.call(context,frame,"session.send_event")
        if out then return out end
        if not equal(reply.sessionId,context.state.body.sessionId) or not equal(reply.characterGuid,context.state.body.selfGuid)
           or reply.status~="queued" or number(reply.sequence)<=0 then travel_blocked(context,"floor_request_unconfirmed");return end
    end
    local age=context.state.now-cmd.at
    local output=floor_policy(context)
    local result=output and output.task
    if age<0 or age>=25 or not turnin_current(context,frame) or not output
       or not equal(frame.originMiss.generation,context.observations.policy.generation) then
        travel_blocked(context,"floor_return_expired");return
    end
    if not result or result.kind~="regain_floor" or result.id~=cmd.id or result.phase~="complete" then
        return tasks.await(context,"waiting_for_ground_recovery")
    end
    local p,prior=position(context),frame.originMiss.pose
    if result.reason~=(cmd.edge and "arrived" or "offmesh_step_observed") or number(result.steps)~=1 or not quiet(context,false)
       or not geometry(p,frame.data.mapId) or number(p.revision)<=number(prior.revision)
       or distance(p,prior)<.5 or distance(p,prior)>9 or cmd.edge and
       (number(p.z)<number(prior.z)-3 or number(p.z)>number(prior.z)+1
        or math.abs(number(p.z)-cmd.edge.z)>.5 or (number(p.x)-cmd.edge.x)^2+(number(p.y)-cmd.edge.y)^2>.25) then
        travel_blocked(context,"floor_step_unconfirmed");return
    end
    clear_plan(frame)
    return tasks.await(context,"replanning_from_observed_ground_step")
end
-- The direct corridor crossed deep water. Probe ground on either side
-- of the bearing, then use the ordinary physical planner for each try.
local DEEP_WATER="rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = no verified recovery leg: navigation water depth exceeds shallow wading limit"
local function focused_return(context,frame)
    local focus=context.state.priorityQuestId
    return focus and equal(frame.data.questId,focus) and frame.data.turnin
        and not frame.data.toward and not frame.climb and not frame.nearPoint and not frame.planAnchor
end
-- The leader may already have handed in the quest. The parent keeps
-- checking the outstanding member report through planning and dispatch.
local function focused_hunt(context,frame)
    local stack=context.memory.stack
    local parent=stack[#stack-1]
    local m=frame.data.mission
    return m and not m.bearing and not m.huntStep and not m.reentry and not frame.planAnchor
        and not frame.nearPoint and not frame.climb and not frame.data.toward
        and context.state.priorityQuestId and equal(frame.data.questId,context.state.priorityQuestId)
        and parent and parent.kind=="quest_objective" and parent.data.source=="party_need"
end
local function shore_survey(context,frame,ended)
    local p,goal=frame.planStart,frame.data
    local dx,dy=goal.x-number(p.x),goal.y-number(p.y)
    local d=math.sqrt(dx*dx+dy*dy)
    if d<4 then travel_blocked(context,"shore_too_close");return end
    local points={}
    -- Try both sides of a blocked step, then a shorter pair. The same
    -- progress filter and four-plan limit apply even on a nearby return.
    local radii=frame.riseProbe and {25,12,9,6} or {50,25,12}
    local angles={45,45,40,20}
    if frame.riseProbe and focused_hunt(context,frame) then
        radii,angles={6,9},{-20,-40}
    end
    for i,radius in ipairs(radii) do
        local pair=frame.riseProbe and {angles[i],-angles[i]} or {45,-45,65,-65,25,-25,0}
        for _,deg in ipairs(pair) do
            local angle=deg*3.141592653589793/180
            local u,v=math.cos(angle),math.sin(angle)
            points[#points+1]={x=number(p.x)+radius*(dx*u-dy*v)/d,
                y=number(p.y)+radius*(dy*u+dx*v)/d,z=number(p.z)}
        end
    end
    local body=context.state.body
    local reply,out=tasks.call(context,frame,"buddy-actions.ground_layers",
        {sessionId=body.sessionId,selfGuid=body.selfGuid,mapId=goal.mapId,points=points},"surveying_reunion_ground")
    if out then return out end
    if ended then return finish_interrupted_trip(context,ended) end
    local here=position(context)
    if not equal(reply.sessionId,body.sessionId) or not equal(reply.selfGuid,body.selfGuid)
       or not equal(reply.visitId,(goal.beacon or goal.turnin or goal.mission).visitId) or not equal(reply.mapId or 0,goal.mapId)
       or not same_point(here,p) or not equal(here.revision,p.revision)
       or #(reply.columns or {})~=#points then travel_blocked(context,"reunion_survey_changed");return end
    local choices={}
    for i,col in ipairs(reply.columns) do
        local q=points[i]
        if not col.point or distance(col.point,q)>.01 then travel_blocked(context,"reunion_survey_changed");return end
        local best
        if (col.error or "")=="" then
            for _,h in ipairs(col.heights or {}) do
                if type(h)=="number" and math.abs(h-q.z)<=12 and (not best or math.abs(h-q.z)<math.abs(best-q.z)) then best=h end
            end
        end
        if best then
            q.mapId,q.z=goal.mapId,best
            if distance(p,goal)-distance(q,goal)>=4 and #choices<4 then choices[#choices+1]=q end
        end
    end
    if not choices[1] then travel_blocked(context,"no_reunion_ground");return end
    frame.shore={origin=p,choices=choices,index=1}
    frame.riseProbe=nil
    clear_plan(frame)
    return tasks.await(context,"checking_reunion_ground")
end

handlers.travel=function(context,frame)
    if frame.stage=="edge" then
        local out=recover_start(context,frame)
        if out then return out end
        travel_blocked(context,"return_footing_changed");return
    end
    if frame.stage=="regain" then return settle_floor(context,frame) end
    local a=context.observations.actions or {}
    local meeting=optional_return and optional_return(context,frame,quiet(context,false))
    if meeting=="return" then
        return tasks.await(context,"returning_for_missing_member")
    end
    local ended=frame.regroupEnd or frame.objectiveEnd
    local step=frame.data.memberStep
    local escort=frame.data.memberGiver
    local beacon=frame.data.beacon
    local bound=frame.data.mission or frame.data.partyReturn or step or escort or beacon
    local mission=frame.data.mission or frame.climb or step or escort
    if frame.stage=="start" then frame.shoreSettlement=nil end
    if not beacon and (frame.shore or frame.shoreSettlement) then mission=mission or {} end
    if ended and not frame.waiting and not frame.token then return finish_interrupted_trip(context,ended) end
    if frame.stage=="shore" then return shore_survey(context,frame,ended) end
    if frame.stage=="survey" then return survey_floors(context,frame,ended) end
    -- A descriptor-proven failed read cannot have issued gameplay. Legacy
    -- policies sometimes quarantined this pre-custody frame like a write.
    if frame.stage=="route_query_unconfirmed" then
        local last=context.state.last or {};local p=position(context)
        if #(context.state.pending or {})>0 or frame.token or frame.destination
           or not quiet(context,false) or number(a.interactionLeaseRemainingMs)~=0
           or not geometry(p,frame.data.mapId) or number(p.revision)<=0
           or last.effect~="read" or last.method~="buddy-actions.plan_route_leg"
           or type(last.id)~="string" or type(last.error)~="string" or last.error==""
           or (frame.routeQueryId and frame.routeQueryId~=last.id)
           or (frame.waiting and (frame.waiting.id~=last.id or frame.waiting.method~=last.method)) then
            return tasks.await(context,"route_read_recovery_waiting_for_safe_idle")
        end
        if number(frame.readRecoveries)>=3 then travel_blocked(context,"route_read_retry_budget");return end
        context.memory.routeReadRecoveries=context.memory.routeReadRecoveries or {}
        if #context.memory.routeReadRecoveries>=16 then travel_blocked(context,"route_read_recovery_history_bound");return end
        context.memory.routeReadRecoveries[#context.memory.routeReadRecoveries+1]={
            last=last,planStart=frame.planStart,planGoal=frame.planGoal,
            priorStage=frame.stage,sessionId=context.state.body.sessionId,
            freshPositionRevision=p.revision,at=context.state.now,outcome="read_retired_no_arrival"}
        frame.readRecoveries=number(frame.readRecoveries)+1
        frame.waiting=nil;frame.planStart=nil;frame.planGoal=nil;frame.planAnchor=nil;frame.anchorTried=nil
        frame.routeQueryId=nil;frame.routeQueryError=nil;frame.stage="start"
        return tasks.await(context,"route_read_replanning_from_fresh_pose")
    end
    if frame.stage=="start" then
        if not frame.waiting and browse_leader_left(context) then travel_blocked(context,"leader_moved_on");return end
        if opportunity(context,frame) then return end
        if not frame.waiting then
            local current,waiting=turnin_current(context,frame,nil,true)
            if waiting then return tasks.await(context,"waiting_for_current_formation") end
            if not current or not climb_current(context,frame) then travel_blocked(context,"turnin_changed");return end
            if not quiet(context,false) then return tasks.await(context,"travel_waiting_for_safe_idle") end
            local p=position(context)
            if not equal(p.mapId or 0,frame.data.mapId or 0) then travel_blocked(context,"travel_map_change_required");return end
            if distance(p,frame.data)<=3 then travel_arrived(context,frame);return end
            -- Ground beside an off-ground destination can sit a yard above
            -- its sample; standing on the verified ring point is arrival.
            local n=frame.nearPoint
            if n and math.sqrt((number(p.x)-n.x)^2+(number(p.y)-n.y)^2)<=1.5 and math.abs(number(p.z)-n.z)<=4 then
                travel_arrived(context,frame);return
            end
            if number(frame.legs)>=32 then travel_blocked(context,"travel_leg_budget");return end
            if member_at_giver(context,frame) then return wait_for_member(context,frame) end
            frame.planGoal=(mission and mission.huntStep) or frame.nearPoint or frame.data;frame.planAnchor=nil
            if frame.shore then
                local origin=frame.shore.origin
                if not same_point(p,origin) or not equal(p.revision,origin.revision) then
                    travel_blocked(context,"reunion_origin_changed");return
                end
                frame.planGoal=frame.shore.choices[frame.shore.index]
            elseif frame.climb then
                -- The allowance comes from the original remaining budget.
                -- Probing a refused route is not proof that we walked.
                if frame.climb.remaining<=0 then travel_blocked(context,"floor_search_exhausted");return end
                frame.planGoal,frame.landing=next_landing(frame,p)
                if not frame.planGoal then travel_blocked(context,"floor_search_exhausted");return end
            elseif not frame.nearPoint and distance(p,frame.data)>=1200 then
                frame.planGoal,frame.planAnchor=travel_anchor(context,frame,p)
                if not frame.planGoal then travel_blocked(context,"travel_goal_outside_native_plan_bound");return end
            end
            frame.planStart={known=true,mapKnown=true,mapId=p.mapId or 0,x=number(p.x),y=number(p.y),z=number(p.z),revision=p.revision}
            frame.floorScope=not frame.climb and number(frame.data.z)>number(p.z)+2.4
                and climb_scope(context,frame) or nil
            -- A member may have followed the leader upstairs already.
            -- Bind the last short walk separately from a floor survey.
            local stack=context.memory.stack
            if #stack==3 and stack[2].kind=="browse" and number(frame.legs)==0 and frame.localScope==nil
               and math.abs(number(frame.data.z)-number(p.z))<=2.4 then
                frame.localScope=climb_scope(context,frame) or false
            end
        end
        local start=frame.planStart;local goal=frame.planGoal or frame.data
        local reply,out=tasks.call(context,frame,"buddy-actions.plan_route_leg",{sessionId=context.state.body.sessionId,
            selfGuid=context.state.body.selfGuid,expectedPositionRevision=start.revision,mapId=frame.data.mapId or 0,
            x=goal.x,y=goal.y,z=goal.z},"planning_verified_native_route_leg")
        if out then return out end
        -- A movement-hold renewal can replace a plan before dispatch. Only
        -- a consumed read spends a choice, including an actual refusal.
        if frame.landing then
            local c=frame.climb
            if frame.landing==0 then c.direct=nil else c.candidates[frame.landing].tried=true end
            c.remaining=c.remaining-1
            frame.landing=nil;frame.floorHoldRequested=nil
        end
        if ended then return finish_interrupted_trip(context,ended) end
        if meeting=="recheck" then
            clear_plan(frame)
            return tasks.await(context,"rechecking_missing_member")
        end
        if reply.readError then
            context.memory.lastRoutePlanError={error=reply.readError,goal=goal,at=context.state.now}
            local returning=focused_return(context,frame) and turnin_current(context,frame)
            if (beacon or returning) and reply.readError==DEEP_WATER then
                if not frame.shore then
                    frame.stage="shore"
                    return shore_survey(context,frame,ended)
                elseif frame.shore.choices[frame.shore.index+1] then
                    frame.shore.index=frame.shore.index+1
                    clear_plan(frame)
                    return tasks.await(context,"checking_reunion_ground")
                end
            end
            if frame.shore then travel_blocked(context,"shore_plan_refused");return end
            if reply.readError==OFF_GROUND_START and frame.data.supplyScope then
                local result=recover_start(context,frame)
                if result then return result end
            end
            if frame.climb then
                if reply.readError==OFF_GROUND_DESTINATION and climb_current(context,frame) then
                    clear_plan(frame)
                    return tasks.await(context,"checking_alternate_floor")
                end
                travel_blocked(context,"travel_route_plan_unavailable");return
            end
            if step or escort or beacon then travel_blocked(context,"member_step_no_route");return end
            if mission and mission.huntStep then travel_blocked(context,"hunt_return_no_route");return end
            if not frame.planAnchor and reply.readError==OFF_GROUND_DESTINATION and number(frame.nearTried)<#NEAR_RING then
                frame.nearTried=number(frame.nearTried)+1
                frame.nearPoint=near_destination(frame,position(context),frame.nearTried)
                frame.planGoal=nil
                return tasks.await(context,"travel_trying_ground_near_destination")
            end
            if frame.planAnchor then
                frame.anchorTried=frame.anchorTried or {};frame.anchorTried[tostring(frame.planAnchor)]=true
                frame.planGoal=nil;frame.planAnchor=nil
                return tasks.await(context,"travel_anchor_candidate_unavailable")
            end
            travel_blocked(context,"travel_route_plan_unavailable");return
        end
        local p=position(context);local endpoint=reply.endpoint
        if not equal(reply.sessionId,context.state.body.sessionId) or not equal(reply.selfGuid,context.state.body.selfGuid)
           or (bound and not equal(reply.visitId,bound.visitId))
           or not equal(reply.mapId or 0,frame.data.mapId or 0) or not same_point(reply.start,start)
           or not equal((reply.start or {}).revision,start.revision) or not same_point(p,start)
           or not equal(p.revision,start.revision) or number(reply.serverPositionRevision)<=0
           or not geometry(endpoint,frame.data.mapId) or number(endpoint.revision)~=0 then
            travel_blocked(context,"travel_route_plan_binding_invalid");return
        end
        if not turnin_current(context,frame,reply) or not climb_current(context,frame) then
            travel_blocked(context,"turnin_changed");return
        end
        -- A verified zero-length rise is a failed plan, never a walk.
        -- Keep the local stair handler for a witnessed higher floor.
        if (focused_return(context,frame) or focused_hunt(context,frame)) and reply.unwalkedEdge
           and (frame.shore or not frame.floorScope or not blocked_rise(reply,start)) then
            if blocked_rise(reply,start) and quiet(context,false) and number(start.revision)>0 then
                if not frame.shore then
                    frame.stage,frame.riseProbe="shore",true
                    return shore_survey(context,frame,ended)
                elseif frame.shore.choices[frame.shore.index+1] then
                    frame.shore.index=frame.shore.index+1
                    clear_plan(frame)
                    return tasks.await(context,"checking_reunion_ground")
                end
            end
            travel_blocked(context,"turnin_step_refused");return
        end
        if (beacon or frame.shore) and (reply.unwalkedEdge or reply.guidanceStatus~="complete_corridor"
           or distance(start,frame.data)-distance(endpoint,frame.data)<3
           or frame.shore and (not reply.goalReached or distance(endpoint,goal)>.75 or number(reply.pathLength)>80)) then
            travel_blocked(context,"leader_report_no_route");return
        end
        if mission and mission.huntStep and (reply.unwalkedEdge or not reply.goalReached
           or reply.guidanceStatus~="complete_corridor" or number(reply.pathLength)>32
           or distance(endpoint,mission.huntStep)>0.75) then
            travel_blocked(context,"hunt_return_no_route");return
        end
        if (step or escort) and (reply.unwalkedEdge or not reply.goalReached
           or reply.guidanceStatus~="complete_corridor" or number(reply.pathLength)>((escort or step.stop) and 24 or 12)
           or distance(endpoint,frame.data)>0.75) then
            travel_blocked(context,"member_step_no_route");return
        end
        if frame.localScope and (frame.localScope~=climb_scope(context,frame)
           or not equal(reply.visitId,context.observations.encounter.visitId) or reply.unwalkedEdge
           or not reply.goalReached or reply.guidanceStatus~="complete_corridor" or distance(endpoint,frame.data)>0.75) then
            frame.localScope=false
        end
        if step and not frame.localScope then travel_blocked(context,"member_step_changed");return end
        if frame.floorScope and not frame.climb and blocked_rise(reply,start)
           and number(frame.legs)<31 and number(start.revision)>0 and quiet(context,false)
           and frame.floorScope==climb_scope(context,frame) and equal(reply.visitId,context.observations.encounter.visitId) then
            -- Reserve one attempt for this zero-length refusal too.
            frame.climb={scope=frame.floorScope,goal={x=goal.x,y=goal.y,z=goal.z},
                remaining=math.min(6,31-number(frame.legs)),candidates={}}
            frame.stage="survey"
            return survey_floors(context,frame)
        end
        if frame.climb then
            if not equal(reply.visitId,(context.observations.encounter or {}).visitId) then
                travel_blocked(context,"travel_route_plan_binding_invalid");return
            end
            -- A projection can snap to a different floor. The whole arrival
            -- tolerance must also remain in range for the next observation.
            if reply.unwalkedEdge or not reply.goalReached or reply.guidanceStatus~="complete_corridor"
               or distance(endpoint,goal)>0.75 or number(endpoint.z)<=number(start.z)
               or distance(endpoint,frame.data)+0.75>CLIMB_RANGE then
                clear_plan(frame)
                return tasks.await(context,"checking_alternate_floor")
            end
        end
        if number(reply.pointCount)<2 or number(reply.pointCount)>256
           or number(reply.pathLength)<=0 or number(reply.pathLength)>180
           or distance(start,endpoint)>180 or distance(start,endpoint)<=1 then
            travel_blocked(context,"travel_route_plan_binding_invalid");return
        end
        local goal=frame.data.toward or (mission and mission.bearing)
        if goal then
            local function remaining(point)
                return math.sqrt((number(point.x)-goal.x)^2+(number(point.y)-goal.y)^2)
            end
            if remaining(start)-remaining(endpoint)<3 then
                travel_blocked(context,"travel_leg_not_closer");return
            end
        end
        frame.destination={mapId=endpoint.mapId or 0,x=number(endpoint.x),y=number(endpoint.y),z=number(endpoint.z)}
        frame.stage="acquire"
    end
    if frame.stage=="acquire" then
        if not frame.waiting and browse_leader_left(context) then travel_blocked(context,"leader_moved_on");return end
        if not frame.waiting and not climb_current(context,frame) then travel_blocked(context,"turnin_changed");return end
        if not frame.waiting and (not quiet(context,false) or not same_point(position(context),frame.planStart)) then
            travel_blocked(context,"travel_pose_changed_before_custody");return
        end
        if not frame.waiting and member_at_giver(context,frame) then return wait_for_member(context,frame) end
        local reply,out=tasks.call(context,frame,"buddy-actions.acquire_interaction",
            {owner="exploration",leaseMs=30000},"acquiring_travel_custody")
        if out then return out end
        if (step or escort or beacon) and (type(reply.token)~="string" or reply.token=="") then
            travel_blocked(context,"member_step_no_custody");return
        end
        if mission and mission.reentry and reply.callRejected then
            if ended then return finish_interrupted_trip(context,ended) end
            travel_blocked(context,"hunt_reentry_refused");return
        end
        if type(reply.token)~="string" or reply.token=="" then return tasks.await(context,"travel_token_unavailable") end
        frame.token=reply.token;frame.stage="move"
    end
    if frame.stage=="move" then
        if not frame.waiting and ended then
            frame.stage="release"
        elseif not frame.waiting and browse_leader_left(context) then
            frame.blocked="leader_moved_on";frame.stage="release"
        elseif not frame.waiting and (not quiet(context,true) or a.interactionOwner~="exploration"
           or ((bound or frame.climb or frame.shore) and (not same_point(position(context),frame.planStart)
               or not equal(position(context).revision,frame.planStart.revision)))
           or not turnin_current(context,frame) or not climb_current(context,frame)
           or (step and (not frame.localScope or frame.localScope~=climb_scope(context,frame)))) then
            frame.blocked="travel_guard_changed";frame.stage="release"
        elseif not frame.waiting and meeting=="recheck" then
            frame.recheckMeeting=true;frame.stage="release"
        elseif not frame.waiting and member_at_giver(context,frame) then
            frame.waitDeparture=true;frame.stage="release"
        else
            if step and not frame.waiting then
                -- Spend the inquiry before sending movement, even if the
                -- reply is lost. A refused plan only spends the walk.
                local read=context.memory.browsed[step.key]
                read.missed=nil;read.rechecked=true
            end
            local to=frame.destination
            local reply,out=tasks.call(context,frame,"buddy-actions.travel_to",
                {token=frame.token,mapId=to.mapId,x=to.x,y=to.y,z=to.z,arrivalDistance=0.75},"traveling_verified_native_route")
            if out then return out end
            local p=reply.position or {}
            frame.partialReplyKnown=equal(reply.sessionId,context.state.body.sessionId)
                and equal(reply.selfGuid,context.state.body.selfGuid) and not reply.motionUnconfirmed
                and not (mission and (reply.moving or reply.traveling))
                and geometry(p,to.mapId) and number(p.revision)>0
            if mission then
                frame.missionStop=frame.partialReplyKnown and p or nil
                frame.releasePose=nil
            end
            -- A definite native safety stop is not a failed destination. Keep
            -- its correlated reason, release custody, then await the ordinary
            -- safety gate before planning a fresh leg. This proves no arrival.
            frame.safetyInterrupted=frame.partialReplyKnown and not reply.moving and not reply.traveling
                and reply.reason=="exploration_character_unsafe_or_in_combat"
            if not equal(reply.sessionId,context.state.body.sessionId) or not equal(reply.selfGuid,context.state.body.selfGuid)
               or reply.reason~="exploration_within_distance" or reply.motionUnconfirmed or reply.moving or reply.traveling
               or (mission and not frame.partialReplyKnown) or not geometry(p,to.mapId) or distance(p,to)>0.75 then
                frame.blocked="travel_arrival_not_confirmed"
                if frame.partialReplyKnown then
                    context.memory.lastTravelStop={requestId=context.state.last.id,reason=reply.reason,
                        navReason=reply.navReason,position=p,destination=to,at=context.state.now}
                end
            end
            frame.stage="release"
        end
    end
    if frame.stage=="release" then
        if frame.waiting or (a.interactionOwner or "")~="" then
            if (a.interactionOwner or "")~="exploration" and not frame.waiting then
                return tasks.await(context,"travel_lease_replaced")
            end
            local reply,out=tasks.call(context,frame,"buddy-actions.release_interaction",
                {owner="exploration",token=frame.token},"releasing_travel_custody")
            if out then return out end
            if not equal(reply.sessionId,context.state.body.sessionId) or not equal(reply.selfGuid,context.state.body.selfGuid)
               or (reply.interactionOwner or "")~="" or reply.motionUnconfirmed or reply.moving or reply.traveling then
                return tasks.await(context,"travel_cleanup_unconfirmed")
            end
            if mission and (reply.position or {}).known then frame.releasePose=reply.position end
        elseif a.motionUnconfirmed or a.moving or a.traveling then return tasks.await(context,"travel_cleanup_unconfirmed") end
        frame.token=nil
        -- Keep the observed stop through settlement, never reuse shore choices.
        if beacon then return finish_interrupted_trip(context,ended or "leader_report_leg_finished") end
        if ended then return finish_interrupted_trip(context,ended) end
        if frame.recheckMeeting then
            frame.recheckMeeting=nil
            clear_plan(frame)
            return tasks.await(context,"rechecking_missing_member")
        end
        if frame.waitDeparture then return wait_for_member(context,frame) end
        frame.legs=number(frame.legs)+1
        frame.stage="settled"
        frame.shoreSettlement=frame.shore~=nil or nil;frame.shore=nil
    end
    if frame.stage=="settled" then
        local p=position(context)
        if escort then
            local visit=context.memory.turninVisit
            if not visit or visit.at~=escort.at or frame.blocked or not quiet(context,false)
               or not geometry(p,frame.destination.mapId) or distance(p,frame.destination)>0.75
               or not mission_settled(frame,p) then
                travel_blocked(context,frame.blocked or "member_stop_unconfirmed");return
            end
            -- Preserve the original arrival clock and request. The wait
            -- still rechecks the report and the visible peer each tick.
            visit.giverPose=p
            tasks.pop(context,{status="arrived"})
            return tasks.await(context,"travel_leg_arrived")
        end
        -- A detour or a partial stop cannot start another formation walk.
        if step and (frame.blocked or not p or distance(p,frame.destination)>0.75) then
            travel_blocked(context,frame.blocked or "member_step_not_observed");return
        end
        if frame.blocked=="travel_arrival_not_confirmed" and frame.safetyInterrupted and frame.legs<32
           and equal(a.sessionId,context.state.body.sessionId) and equal(a.selfGuid,context.state.body.selfGuid)
           and number(a.interactionLeaseRemainingMs)==0 and geometry(p,frame.destination.mapId)
           and number(p.revision)>0 then
            if mission and mission.huntStep then travel_blocked(context,"hunt_return_interrupted");return end
            if mission and mission.bearing then travel_blocked(context,"survey_interrupted");return end
            frame.blocked=nil;frame.partialReplyKnown=nil;frame.safetyInterrupted=nil
            frame.destination=nil;frame.planStart=nil;frame.planGoal=nil;frame.planAnchor=nil;frame.anchorTried=nil
            frame.stage="start"
            return tasks.await(context,"travel_waiting_for_safe_idle")
        end
        -- Other movement can start as soon as the lease is released. Keep
        -- the selected trip through that movement, never the old lease.
        -- A previously reached leg may now be only partial progress.
        if (mission or (frame.data.turnin and not frame.data.toward)) and frame.partialReplyKnown
           and (not frame.blocked or frame.blocked=="travel_arrival_not_confirmed") then
            if not turnin_current(context,frame) then travel_blocked(context,"turnin_changed");return end
            if mission and frame.idleSince and context.state.now-frame.idleSince>=15 then
                travel_blocked(context,"travel_settle_timeout");return
            end
            if not quiet(context,false) or number(a.interactionLeaseRemainingMs)~=0 then
                if mission then frame.idleSince=frame.idleSince or context.state.now end
                return tasks.await(context,"travel_waiting_for_safe_idle")
            end
            frame.idleSince=nil
            if not geometry(p,frame.destination.mapId) or number(p.revision)<=0
               or (mission and not mission_settled(frame,p)) then
                travel_blocked(context,"travel_arrival_not_observed");return
            end
            if not frame.blocked and distance(p,frame.destination)>0.75 then
                if not geometry(frame.planStart,frame.destination.mapId)
                   or distance(frame.planStart,frame.data)-distance(p,frame.data)<3 then
                    travel_blocked(context,"travel_arrival_not_observed");return
                end
                frame.blocked="travel_arrival_not_confirmed"
            end
        end
        if frame.blocked=="travel_arrival_not_confirmed" and frame.partialReplyKnown
           and frame.legs<32 and quiet(context,false) and number(a.interactionLeaseRemainingMs)==0
           and geometry(p,frame.destination.mapId) and number(p.revision)>0
           and geometry(frame.planStart,frame.destination.mapId)
           and distance(p,frame.planStart)>=3
           and distance(frame.planStart,frame.destination)-distance(p,frame.destination)>=3
           and (not mission or (mission_progress(frame,frame.missionStop) and mission_progress(frame,p))) then
            context.memory.verifiedPartialLegs=number(context.memory.verifiedPartialLegs)+1
            if mission and mission.huntStep then return finish_interrupted_trip(context,"returning_to_lead") end
            if mission and mission.bearing then
                tasks.pop(context,{status="survey_step",pose=p})
                return tasks.await(context,"partial_progress_replan")
            end
            if enter_hunt and enter_hunt(context,frame,p) then return end
            frame.blocked=nil;frame.partialReplyKnown=nil;frame.destination=nil;frame.planStart=nil
            frame.planGoal=nil;frame.planAnchor=nil;frame.anchorTried=nil;frame.stage="start"
            return tasks.await(context,"partial_progress_replan")
        end
        if frame.blocked then travel_blocked(context,frame.blocked);return end
        if not p then return tasks.await(context,"travel_position_unknown") end
        if not geometry(p,frame.destination.mapId) or distance(p,frame.destination)>0.75 then
            travel_blocked(context,"travel_arrival_not_observed");return
        end
        if mission and mission.huntStep then return finish_interrupted_trip(context,"returning_to_lead") end
        if mission and mission.bearing then
            -- This is a verified leg, never proof of reaching the item area.
            -- Let the survey refresh the bearing before a second plan.
            tasks.pop(context,{status="survey_step",pose=p})
            return tasks.await(context,"travel_leg_arrived")
        end
        if enter_hunt and enter_hunt(context,frame,p) then return end
        if frame.climb then frame.climb.direct=true end
        frame.partialReplyKnown=nil;frame.destination=nil;frame.planStart=nil
        frame.planGoal=nil;frame.planAnchor=nil;frame.anchorTried=nil;frame.stage="start"
        return tasks.await(context,"travel_leg_arrived")
    end
end

-- Optional member mode: act only on an observed giver within this many yards,
-- so a party member hands in and picks up beside whoever leads (AI or human)
-- and never walks off alone to a distant giver.
local function near_limit(context)
    local yards=context.state.goal.params.nearbyGiverYards
    if yards==nil then return nil end
    assert(type(yards)=="number" and yards>=5 and yards<=60,"bounded nearbyGiverYards required")
    return yards
end
-- Vendor trips (K25, 15 Dec: full backpacks refused quest rewards). The
-- sale candidates are buddy-inventory's safe-junk facts; which vendor and
-- which item come from the body's accepted service export
-- (session.policy_service), the decision the town hosts already consult.
-- A goal opts in with params.vendorTrips=true.
local VENDOR_SCAN_SECONDS, VENDOR_NEAR_YARDS, VENDOR_SALES_PER_VISIT, VENDOR_REVISIT_SECONDS = 60, 35, 24, 600
local function vendor_cooling(visit,now)
    return visit and number(now)-number(visit.at)<VENDOR_REVISIT_SECONDS
end
-- Creature GUIDs can exceed the bridge's signed numeric range. Keep
-- inventory and party references as exact decimal strings.
local function inventory_guid(id)
    if type(id)~="string" or #id<1 or #id>20 or byte_at(id,1)==48 or #id==20 and id>"18446744073709551615" then return false end
    for i=1,#id do local b=byte_at(id,i);if b<48 or b>57 then return false end end
    return true
end
-- Sell may return a reservation before any packet or server outcome.
-- Keep its identity across scans and reloads until the same operation
-- finishes and its native lease is released. Never reissue it to find out.
local function observe_sale(context,inv)
    local sale=context.memory.vendorSale
    local op=inv.operation or {}
    if not equal(inv.sessionId,context.state.body.sessionId) or not equal(inv.selfGuid,context.state.body.selfGuid)
       or op.kind~="sell" then return end
    -- A saved frame from the previous bundle can outlive the RPC that
    -- reserved this operation. Acknowledge only the native identity here.
    if not sale and type(op.requestId)=="string" and op.requestId~="" and inventory_guid(op.vendorGuid)
       and inventory_guid((op.source or {}).itemGuid) and (inv.active or not op.leaseReleased
            or op.status=="REQUESTED" or op.status=="OUTCOME_UNCONFIRMED") then
        context.memory.vendorSale={requestId=op.requestId,vendor=op.vendorGuid,item=op.source.itemGuid}
    end
    if sale and not inv.active and op.leaseReleased and op.requestId==sale.requestId
       and equal(op.vendorGuid,sale.vendor) and equal((op.source or {}).itemGuid,sale.item)
       and (op.status=="BLOCKED" or op.status=="SERVER_REJECTED"
            or op.status=="CONFIRMED" and op.inventoryConfirmed and op.copperConfirmed) then
        -- A late rejection may arrive on the next ordinary scan after
        -- the sell child has yielded. Cool this vendor before ranking.
        if op.status~="CONFIRMED" then
            context.memory.vendorVisits=context.memory.vendorVisits or {}
            context.memory.vendorVisits[sale.vendor]={at=context.state.now,status="blocked",reason=op.status}
        end
        context.memory.vendorSale=nil
    end
end
-- buddy-inventory.discover answers the current inventory with the vendors
-- around; keep only what the decision needs: free slots, sale candidates and
-- the revisions a sale must name.
local function remember_inventory(context,discovery)
    local inv=(discovery or {}).state
    if type(inv)~="table" or not equal(inv.sessionId,context.state.body.sessionId) or inv.inventoryKnown~=true then return nil end
    observe_sale(context,inv)
    local free=0
    for _,bag in ipairs(inv.inventoryBags or {}) do
        if bag.contentsKnown==true then
            for _,slot in ipairs(bag.slots or {}) do
                if tostring(slot.itemGuid or "0")=="0" then free=free+1 end
            end
        end
    end
    local sales={}
    for _,row in ipairs(inv.items or {}) do
        local it=row.item or {}
        if row.metadataKnown==true and row.safeJunkSaleEligible==true and number(row.unitSellPriceCopper)>0
           and number(it.entry)>0 and tostring(it.itemGuid or "0")~="0" and #sales<VENDOR_SALES_PER_VISIT then
            sales[#sales+1]={bag=number(it.bag),slot=number(it.slot),itemGuid=tostring(it.itemGuid),entry=number(it.entry),
                stackCount=number(it.stackCount)>0 and number(it.stackCount) or 1,unit=number(row.unitSellPriceCopper)}
        end
    end
    local facts={free=free,sales=sales,revision=inv.revision,inventoryRevision=inv.inventoryRevision,
        copperKnown=inv.copperKnown==true,copperRevision=inv.copperRevision,at=context.state.now}
    context.memory.bagFacts=facts
    return facts
end
-- Room is short when a reward was refused for it, or when at most
-- bagFreeSlotsLow slots are free; it matters only with junk to sell.
local function bag_pressure(context)
    local params=context.state.goal.params or {}
    local facts=context.memory.bagFacts
    if params.vendorTrips~=true or type(facts)~="table" then return nil end
    local low=number(params.bagFreeSlotsLow)>0 and number(params.bagFreeSlotsLow) or 2
    local refused=false
    for _,row in pairs(context.memory.deferredQuests or {}) do
        if row.taskKind=="hand_in" and row.reason=="reward_rejected:server_offered_reward_again" then refused=true end
    end
    local pressure=#(facts.sales or {})>0 and (number(facts.free)<=low or refused)
    context.memory.bagState={free=number(facts.free),sales=#(facts.sales or {}),pressure=pressure,at=facts.at}
    return pressure
end
local function remember_vendors(context,rows)
    local seen=context.memory.vendors or {}
    context.memory.vendors=seen
    for _,row in ipairs(rows or {}) do
        local c=row.creature or {}
        if c.present==true and c.positionKnown==true and c.alive==true and number(c.npcFlags)%256>=128
           and tostring(c.guid or "0")~="0" then
            seen[tostring(c.guid)]={guid=tostring(c.guid),entry=number(c.entry),mapId=number(c.mapId),x=number(c.x),y=number(c.y),
                z=number(c.z),at=context.state.now}
        end
    end
    local count=0
    for guid,row in pairs(seen) do
        count=count+1
        if count>32 or number(context.state.now)-number(row.at)>3600 then seen[guid]=nil end
    end
end
local function service_choice(reply,field)
    if type(reply)=="table" and reply.available==true and type(reply.decision)=="table" then return reply.decision[field] end
end

-- One vendor visit: walk up, then sell one item at a time, each the item the
-- body's accepted policy chooses, with the revisions just observed.
handlers.sell=function(context,frame)
    local vendor=frame.data
    local function finish(status,reason)
        if context.memory.vendorSale then return defer_child(context,frame,"vendor_sale_unsettled") end
        context.memory.vendorVisits=context.memory.vendorVisits or {}
        context.memory.vendorVisits[tostring(vendor.guid)]={at=context.state.now,status=status,reason=reason,sold=number(frame.sold)}
        if status=="blocked" then return defer_child(context,frame,reason) end
        tasks.pop(context,{status=status,taskKind="sell",data=vendor})
        return tasks.await(context,"vendor_sales_"..status)
    end
    if frame.waiting and frame.stage=="look" then
        local reply,out=tasks.call(context,frame,"buddy-inventory.discover",{},"looking_at_vendor")
        if out then return out end
        if reply.readError then return finish("blocked","vendor_discovery_failed") end
        remember_vendors(context,reply.nearby)
        frame.facts=remember_inventory(context,reply)
        bag_pressure(context)
        frame.interactable=false
        for _,row in ipairs(reply.nearby or {}) do
            if equal((row.creature or {}).guid,vendor.guid) and row.interactable==true then frame.interactable=true end
        end
        frame.stage="looked"
    elseif frame.waiting and frame.stage=="choose" then
        local reply,out=tasks.call(context,frame,"session.policy_service",{},"asking_policy_which_item_to_sell")
        if out then return out end
        frame.choice=service_choice(reply,"choice") or false
        frame.stage="chosen"
    elseif frame.waiting and frame.stage=="sell" then
        local reply,out=tasks.call(context,frame,"buddy-inventory.sell",{},"selling_to_vendor")
        if out then return out end
        if reply.callRejected then context.memory.vendorSale=nil else observe_sale(context,reply) end
        frame.sold=number(frame.sold)+1;frame.stage="start"
        return tasks.await(context,"vendor_sale_answered")
    end
    if not quiet(context,false) then return tasks.await(context,"vendor_waiting_for_safe_idle") end
    frame.stage=frame.stage or "start"
    if frame.stage=="start" then
        local p=position(context)
        if not p or not equal(p.mapId or 0,vendor.mapId) then return finish("blocked","vendor_map_or_position_unknown") end
        if not context.memory.vendorSale and distance(p,vendor)>4 and not frame.walked then
            frame.walked=true
            tasks.push(context,"travel",{mapId=vendor.mapId,x=vendor.x,y=vendor.y,z=vendor.z});return
        end
        frame.stage="look"
        local _,out=tasks.call(context,frame,"buddy-inventory.discover",{},"looking_at_vendor")
        return out
    end
    local facts=frame.facts
    if frame.stage=="looked" then
        if context.memory.vendorSale then return defer_child(context,frame,"vendor_sale_unsettled") end
        if not facts then return finish("blocked","own_inventory_unknown") end
        if not frame.interactable then return finish("blocked","vendor_not_interactable") end
        if number(frame.sold)>=VENDOR_SALES_PER_VISIT then return finish("sold","visit_sale_bound") end
        if frame.lastGuid then
            for _,row in ipairs(facts.sales) do
                if row.itemGuid==frame.lastGuid then return finish("blocked","vendor_sale_not_observed") end
            end
        end
        local candidates={}
        for _,row in ipairs(facts.sales) do
            candidates[#candidates+1]={bag=row.bag,slot=row.slot,itemGuid=row.itemGuid,entry=row.entry,stackCount=row.stackCount}
        end
        frame.stage="choose"
        local _,out=tasks.call(context,frame,"session.policy_service",{input={kind="inventory_maintenance",
            counts={equip=0,claim=0,sell=number(frame.sold)},emptyEquipmentSlots={},bagCandidates={},saleCandidates=candidates,
            vendors={{guid=vendor.guid,distance=0}},vendorsKnown=true,mailAvailable=false,freeGeneralSlot=number(facts.free)>0,
            claimsOnly=false,vendorExplicit=true}},"asking_policy_which_item_to_sell")
        return out
    end
    if frame.stage=="chosen" then
        local choice=frame.choice
        frame.choice=nil
        if type(choice)~="table" then return finish("blocked","service_policy_unavailable") end
        if choice.kind=="finish" then return finish("sold",tostring(choice.reason or choice.phase or "finished")) end
        if choice.kind~="sell" or not equal(choice.vendorGuid,vendor.guid) or type(choice.source)~="table" then
            return finish("blocked","service_policy_choice_not_a_sale_here")
        end
        local pick
        for _,row in ipairs(facts.sales) do
            if row.itemGuid==tostring(choice.source.itemGuid) and row.bag==number(choice.source.bag)
               and row.slot==number(choice.source.slot) then pick=row end
        end
        if not pick then return finish("blocked","chosen_sale_item_not_observed") end
        if not facts.copperKnown then return finish("blocked","wallet_unknown") end
        frame.lastGuid=pick.itemGuid
        context.memory.saleSerial=number(context.memory.saleSerial)+1
        -- buddy-inventory takes [A-Za-z0-9_-]{1,64}; the clock keeps it unique across runners.
        local id="sale-"..tostring(math.floor(number(context.state.now)*1000)).."-"..tostring(context.memory.saleSerial)
        context.memory.vendorSale={requestId=id,vendor=vendor.guid,item=pick.itemGuid}
        frame.stage="sell"
        local _,out=tasks.call(context,frame,"buddy-inventory.sell",{sessionId=context.state.body.sessionId,requestId=id,
            expectedRevision=facts.revision,expectedInventoryRevision=facts.inventoryRevision,
            source={bag=pick.bag,slot=pick.slot,itemGuid=pick.itemGuid,entry=pick.entry,stackCount=pick.stackCount},
            vendorGuid=vendor.guid,expectedUnitSellPriceCopper=pick.unit,expectedCopperRevision=facts.copperRevision},
            "selling_to_vendor")
        return out
    end
    return tasks.await(context,"vendor_stage_unknown")
end

-- Once a minute: read bags and vendors around. With room short, go to the
-- vendor the body's policy ranks first; a vendor just visited waits.
handlers.vendor_scan=function(context,frame)
    if frame.waiting and frame.stage=="scan" then
        local reply,out=tasks.call(context,frame,"buddy-inventory.discover",{},"looking_at_bags_and_vendors")
        if out then return out end
        if not reply.readError then remember_vendors(context,reply.nearby);remember_inventory(context,reply) end
        frame.stage="scanned"
    elseif frame.waiting and frame.stage=="rank" then
        local reply,out=tasks.call(context,frame,"session.policy_service",{},"asking_policy_which_vendor")
        if out then return out end
        local ranked=service_choice(reply,"vendors")
        local vendor=type(ranked)=="table" and ranked[1] and (context.memory.vendors or {})[tostring(ranked[1])]
        tasks.pop(context,{status="vendor_ranked",taskKind="vendor_scan"})
        if vendor then tasks.push(context,"sell",vendor) end
        return tasks.await(context,vendor and "vendor_chosen" or "no_vendor_ranked")
    end
    if (frame.stage or "start")=="start" then
        frame.stage="scan"
        local _,out=tasks.call(context,frame,"buddy-inventory.discover",{},"looking_at_bags_and_vendors")
        return out
    end
    local p=position(context)
    local candidates={}
    local facts=context.memory.bagFacts or {}
    local wanted=bag_pressure(context) or frame.data.any==true and #(facts.sales or {})>0
    if wanted and p and frame.data.sell and not context.memory.vendorSale then
        for guid,row in pairs(context.memory.vendors or {}) do
            local visit=(context.memory.vendorVisits or {})[guid]
            if equal(row.mapId,p.mapId or 0) and distance(p,row)<=VENDOR_NEAR_YARDS
               and not vendor_cooling(visit,context.state.now) and #candidates<96 then
                candidates[#candidates+1]={guid=guid,distance=distance(p,row)}
            end
        end
    end
    if #candidates==0 then
        tasks.pop(context,{status="no_vendor_needed_or_near",taskKind="vendor_scan"})
        return tasks.await(context,"no_vendor_needed_or_near")
    end
    frame.stage="rank"
    local _,out=tasks.call(context,frame,"session.policy_service",{input={kind="vendor",scope="nearby",candidates=candidates}},
        "asking_policy_which_vendor")
    return out
end
-- A vendor scan is due once a minute.
-- may_sell false still reads bags (so a member can tell the party), but
-- leaves the junk until the body may go to a vendor.
local function vendor_step(context,may_sell)
    if (context.state.goal.params or {}).vendorTrips~=true then return false end
    -- A body that told its party it is short (or a leader on a trip) sells
    -- all its junk and looks more often until it is gone.
    local any=(context.memory.bagsTold or {}).pressure==true or context.memory.vendorTrip~=nil
    local every=any and 15 or VENDOR_SCAN_SECONDS
    if number(context.state.now)-number(context.memory.vendorsScannedAt)<every then return false end
    context.memory.vendorsScannedAt=context.state.now
    tasks.push(context,"vendor_scan",{sell=may_sell==true,any=any})
    return true
end

local function auto_mode(context)
    return context.state.goal.params.autoQuests==true and near_limit(context)~=nil
end
local function giver_near(context,entry,expectedGuid)
    local yards=near_limit(context)
    if not yards then return true end
    local near,p=giver(context,entry),position(context)
    return near~=nil and p~=nil and near.distanceKnown==true and distance(p,near.creature)<=yards
       and (not expectedGuid or equal(near.creature.guid,expectedGuid))
end
inquiry_scope=function(state)
    local visit=discovery_scope(state)
    local party=(state.observations or {}).party or {}
    local group=party.group or {}
    if visit and equal(party.sessionId,state.body.sessionId) and group.known and group.inGroup
       and number(group.groupGuid)>0 and number(group.leaderGuid)>0 then
        return visit.."|"..tostring(group.groupGuid).."|"..tostring(group.leaderGuid)
    end
end
local function inquiry_current(context,proof,near)
    local p=position(context)
    return proof.scope==inquiry_scope(context.state) and leader_near(context)
       and near and near.canInteract and near.distanceKnown and equal(near.creature.guid,proof.key)
       and (not proof.roster or formation_at(context,proof) and distance(near.creature,proof.npc)==0)
       and (not proof.marker or marker_current(context,proof) and distance(near.creature,proof.npc)==0)
       and p and equal(p.mapId or 0,near.creature.mapId or 0) and distance(p,near.creature)<=4
end
local function locate(context,frame)
    if frame.waiting and frame.waiting.method=="buddy-quests.discover" then
        local reply,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_actual_giver")
        if out then return nil,out end
        if (frame.kind=="browse" or frame.data.localOffer) and not equal(reply.sessionId,context.state.body.sessionId) then
            return nil,defer_child(context,frame,"giver_discovery_unconfirmed")
        end
        if frame.data.localOffer then
            local snapshot={observations={world=context.observations.world,quests=reply}}
            if not inquiry_current(context,frame.data.localOffer,giver(snapshot,frame.data.npcEntry)) then
                return nil,defer_child(context,frame,"local_offer_changed")
            end
        end
        frame.discoveryAt=context.state.now
    end
    if frame.child then
        if frame.child.status=="blocked" then return nil,defer_child(context,frame,frame.child.reason) end
        frame.child=nil
    end
    local near=giver(context,frame.data.npcEntry)
    local p=position(context)
    local proof=frame.data.localOffer
    if proof and proof.roster and frame.kind=="browse" and not frame.discoveryAt then
        if not formation_at(context,proof) then return nil,defer_child(context,frame,"formation_changed") end
        if not frame.approached then
            frame.approached=true
            local to=proof.npc
            tasks.push(context,"travel",{mapId=to.mapId,x=to.x,y=to.y,z=to.z,memberStep=proof})
            return nil,nil
        end
        local _,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_actual_giver")
        if out then return nil,out end
    end
    if proof and proof.marker and frame.kind=="browse" and not frame.discoveryAt then
        local to=proof.npc
        if not marker_current(context,proof) or not p or not equal(p.mapId or 0,to.mapId) then
            return nil,defer_child(context,frame,"marker_changed")
        end
        if distance(p,to)>4 then
            if frame.approached or not giver_at(context.state,proof.key,to) then
                return nil,defer_child(context,frame,"marker_giver_changed")
            end
            frame.approached=true
            tasks.push(context,"travel",{mapId=to.mapId,x=to.x,y=to.y,z=to.z,entry=to.entry,giverGuid=proof.key,
                giverTrip=proof.marker.turnin,arrival=proof})
            return nil,nil
        end
        -- The previous discovery may predate the walk. Require a new
        -- reply for this exact NPC, even when it was already in reach.
        local _,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_actual_giver")
        if out then return nil,out end
    end
    if frame.data.localOffer and not inquiry_current(context,frame.data.localOffer,near) then
        return nil,defer_child(context,frame,"local_offer_changed")
    end
    if near and p and near.canInteract and near.distanceKnown and distance(p,near.creature)<=4
       and frame.discoveryAt and context.state.now-frame.discoveryAt<=10 then
        frame.guid=near.creature.guid;return near,nil
    end
    if near_limit(context) and not giver_near(context,frame.data.npcEntry) then
        return nil,defer_child(context,frame,"giver_not_near")
    end
    local to=near and near.creature or frame.data
    if near then to={mapId=to.mapId or 0,x=number(to.x),y=number(to.y),z=number(to.z)} end
    if type(to.x)~="number" or type(to.y)~="number" or type(to.z)~="number" then
        return nil,defer_child(context,frame,"giver_reference_unknown")
    end
    if not p or not equal(p.mapId or 0,to.mapId or 0) then return nil,defer_child(context,frame,"giver_map_or_position_unknown") end
    -- Within the interaction bound of an observed giver (ground beside an
    -- off-ground spot), refresh discovery instead of travelling; travel on
    -- only if a fresh observation says it cannot be reached from here.
    local fresh=frame.discoveryAt and context.state.now-frame.discoveryAt<=10
    local reachable=near and distance(p,to)<=4 and (near.canInteract or not fresh)
    if distance(p,to)>3 and not reachable then
        tasks.push(context,"travel",{mapId=to.mapId or 0,x=to.x,y=to.y,z=to.z});return nil,nil
    end
    if not frame.discoveryAt or context.state.now-frame.discoveryAt>=30 or frame.waiting
       or (reachable and not fresh) then
        local _,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_actual_giver")
        if out then return nil,out end
        frame.discoveryAt=context.state.now
    end
    return nil,defer_child(context,frame,"waiting_for_observed_actionable_giver")
end

handlers.hand_in=function(context,frame)
    local q,log=journal(context)
    if not q then return tasks.await(context,"own_quest_log_unknown") end
    local receipt=reward_proof(context,frame)
    if receipt then
        context.memory.completed=context.memory.completed or {}
        context.memory.completed[tostring(frame.data.questId)]=receipt
        tasks.pop(context,{status="reward_confirmed",taskKind=frame.kind,data=frame.data});return
    end
    if frame.stage=="receipt" then
        -- Live 15 Dec: Maribel and Corwick waited 20 min on quest 18 after the
        -- server re-offered the reward to a full backpack. Defer, and a later
        -- hand-in is a new press once the body has room.
        local refused=reward_refusal(context,frame)
        if refused then return defer_child(context,frame,refused) end
        return tasks.await(context,"waiting_for_reward_and_own_log_removal")
    end
    if frame.stage=="claim" and frame.waiting then
        local _,out=tasks.call(context,frame,"buddy-quests.claim_reward",{},"claiming_exact_offered_reward")
        if out then return out end
        frame.stage="receipt";return tasks.await(context,"waiting_for_reward_and_own_log_removal")
    end
    if frame.stage=="templates" and frame.waiting then
        local reply,out=tasks.call(context,frame,"buddy-trade.lookup_items",{},"reading_offered_reward_items")
        if out then return out end
        context.memory.itemTemplates=context.memory.itemTemplates or {}
        for _,item in ipairs((reply or {}).items or {}) do
            if item.available==true and number(item.itemId)>0 then
                local row={}
                for key,value in pairs(item) do
                    if key~="name" and key~="reason" and key~="rawTemplateFacts" and key~="armorComparisonKnown" and key~="damages" then
                        row[key]=value
                    end
                end
                local damages={}
                for _,damage in ipairs(item.damages or {}) do
                    local any=false
                    for _ in pairs(damage) do any=true end
                    if any then damages[#damages+1]=damage end
                end
                if #damages>0 then row.damages=damages end
                context.memory.itemTemplates[tostring(item.itemId)]=row
            end
        end
        frame.stage="claim"
    end
    if frame.stage=="query" and frame.waiting then
        local reply,out=tasks.call(context,frame,"buddy-quests.turn_in",{},"requesting_actual_reward_offer")
        if out then return out end
        if frame.data.localOffer then
            local snapshot=reply.state or {}
            local panel=snapshot.turnInOffer or {}
            if reply.transportWritten and reply.serverResponseReceived and equal(snapshot.sessionId,context.state.body.sessionId)
               and equal(panel.npcGuid,frame.guid) and equal(panel.questId,frame.data.questId) then
                frame.panelRevision=panel.revision
            end
        end
        frame.stage="claim"
    end
    local own=log[tostring(frame.data.questId)]
    if not own and frame.stage=="start" and not frame.waiting and not frame.binding and rewarded(context,frame.data.questId) then
        tasks.pop(context,{status="server_reports_rewarded",taskKind=frame.kind,data=frame.data});return
    end
    if not own or not own.complete or own.failed then return defer_child(context,frame,"complete_own_quest_required") end
    if not quiet(context,false) or q.actionInFlight then return tasks.await(context,"hand_in_waiting_for_safe_idle") end
    if frame.stage=="start" then
        local near,out=locate(context,frame)
        if out or not near then return out end
        frame.stage="query"
    end
    if frame.stage=="query" then
        local near=giver(context,frame.data.npcEntry)
        if not near or not near.canInteract or not equal(near.creature.guid,frame.guid) then
            return defer_child(context,frame,"hand_in_giver_binding_changed")
        end
        local _,out=tasks.call(context,frame,"buddy-quests.turn_in",{sessionId=context.state.body.sessionId,
            npcGuid=frame.guid,questId=frame.data.questId,questLogRevision=q.questLogRevision},"requesting_actual_reward_offer")
        if out then return out end
        frame.stage="claim"
    end
    if frame.stage=="claim" then
        local near=giver(context,frame.data.npcEntry)
        local offer=q.turnInOffer or {}
        if frame.data.localOffer and (not inquiry_current(context,frame.data.localOffer,near)
           or not equal(frame.panelRevision,offer.revision)) then
            return defer_child(context,frame,"local_offer_changed")
        end
        if not near or not near.canInteract or not equal(near.creature.guid,frame.guid)
           or not equal(offer.npcGuid,frame.guid) or not equal(offer.questId,frame.data.questId)
           or offer.source~="reward_offer" or not offer.canComplete or offer.rewardRequested
           or number(offer.expiresInMs)<=0 or number(offer.revision)<=0 then
            if offer.rewardRequested or frame.binding then return tasks.await(context,"fresh_bound_reward_offer_required") end
            return defer_child(context,frame,"fresh_bound_reward_offer_required")
        end
        local choices=offer.choices or {}
        local override
        -- Auto mode, or a configured goal that admits buddy-trade.lookup_items
        -- (params.lookupRewardItems), reads the offered items' templates when no
        -- selection data was supplied; otherwise a multi-choice reward is
        -- deferred forever with reward_choice_requires_selection.
        local supplied=context.state.goal.params.rewardSelection
            or type(rewardConfig)=="table" and type(rewardConfig.items)=="table"
        local lookup=auto_mode(context) or context.state.goal.params.lookupRewardItems==true
        if lookup and #choices>1 and not supplied then
            local known,missing=context.memory.itemTemplates or {},{}
            for _,choice in ipairs(choices) do
                if not known[tostring(choice.itemId)] then missing[#missing+1]=number(choice.itemId) end
            end
            if #missing>0 and number(frame.templateReads)<3 then
                frame.templateReads=number(frame.templateReads)+1
                frame.stage="templates"
                local _,out=tasks.call(context,frame,"buddy-trade.lookup_items",{itemIds=missing},"reading_offered_reward_items")
                return out
            end
            override={mode="useful",items=known}
        end
        local selected,selectionReason,selectionValue=reward_choice(context,choices,override)
        if #choices>0 and not selected then return defer_child(context,frame,selectionReason) end
        local request={sessionId=context.state.body.sessionId,npcGuid=frame.guid,questId=frame.data.questId,
            offerRevision=offer.revision,noChoice=#choices==0,choiceIndex=0,expectedItemId=0}
        if selected then
            request.choiceIndex=selected.index or 0;request.expectedItemId=selected.itemId
            frame.rewardSelection={itemId=selected.itemId,choiceIndex=request.choiceIndex,reason=selectionReason,
                vendorValueCopper=selectionValue,offerRevision=offer.revision}
            context.memory.rewardSelections=context.memory.rewardSelections or {}
            context.memory.rewardSelections[tostring(frame.data.questId)]=frame.rewardSelection
        end
        frame.binding=frame.binding or {offerRevision=offer.revision,baselineLogRevision=q.questLogRevision}
        local _,out=tasks.call(context,frame,"buddy-quests.claim_reward",request,"claiming_exact_offered_reward")
        if out then return out end
        frame.stage="receipt"
        return tasks.await(context,"waiting_for_reward_and_own_log_removal")
    end
end

handlers.followup=function(context,frame)
    local q,log=journal(context)
    if not q then return tasks.await(context,"own_quest_log_unknown") end
    local receipt=acceptance_proof(context,frame)
    if receipt then
        context.memory.accepted=context.memory.accepted or {};context.memory.accepted[tostring(frame.data.questId)]=receipt
        tasks.pop(context,{status="acceptance_confirmed",taskKind=frame.kind,data=frame.data});return
    end
    if log[tostring(frame.data.questId)] and frame.stage=="start" then
        tasks.pop(context,{status="already_in_own_log",taskKind=frame.kind,data=frame.data});return
    end
    if frame.stage=="start" and not frame.waiting and not frame.binding and rewarded(context,frame.data.questId) then
        tasks.pop(context,{status="server_reports_rewarded",taskKind=frame.kind,data=frame.data});return
    end
    if frame.stage=="receipt" then return tasks.await(context,"waiting_for_acceptance_in_own_log") end
    if frame.stage=="accept" and frame.waiting then
        local _,out=tasks.call(context,frame,"buddy-quests.accept",{},"accepting_actual_followup_offer")
        if out then return out end
        frame.stage="receipt";return tasks.await(context,"waiting_for_acceptance_in_own_log")
    end
    if not quiet(context,false) or q.actionInFlight then return tasks.await(context,"followup_waiting_for_safe_idle") end
    if frame.stage=="start" then
        local near,out=locate(context,frame)
        if out or not near then return out end
        frame.stage="offer"
    end
    if frame.stage=="offer" and not frame.waiting and number(frame.expiredOffers)>3 then
        return defer_child(context,frame,"quest_offer_expired_before_accept")
    end
    if frame.stage=="offer" then
        local _,query=tasks.call(context,frame,"buddy-quests.offer",{sessionId=context.state.body.sessionId,npcGuid=frame.guid},
                                "querying_observed_followup_giver")
        if query then return query end
        frame.stage="accept"
    end
    if log[tostring(frame.data.questId)] and not frame.binding then
        tasks.pop(context,{status="already_in_own_log",taskKind=frame.kind,data=frame.data});return
    end
    local near=giver(context,frame.data.npcEntry)
    if not near or not near.canInteract or not near.distanceKnown or not equal(near.creature.guid,frame.guid)
       or not position(context) or distance(position(context),near.creature)>4 then
        return defer_child(context,frame,"acceptance_giver_binding_changed")
    end
    local offer=q.offer or {}
    if not equal(offer.npcGuid,frame.guid) or number(offer.expiresInMs)<=0 or number(offer.revision)<=0 then
        return defer_child(context,frame,"fresh_followup_offer_required")
    end
    local available=false
    for _,row in ipairs(offer.quests or {}) do
        if equal(row.questId,frame.data.questId) and row.available and not row.acceptRequested then available=true end
    end
    if not available then
        if frame.kind=="pickup" then return defer_child(context,frame,"pickup_not_offered") end
        tasks.pop(context,{status="followup_not_offered",taskKind=frame.kind,data=frame.data});return
    end
    frame.binding=frame.binding or {offerRevision=offer.revision,baselineLogRevision=q.questLogRevision}
    local _,out=tasks.call(context,frame,"buddy-quests.accept",{sessionId=context.state.body.sessionId,npcGuid=frame.guid,
        questId=frame.data.questId,offerRevision=offer.revision},"accepting_actual_followup_offer")
    if out then return out end
    frame.stage="receipt";return tasks.await(context,"waiting_for_acceptance_in_own_log")
end

handlers.pickup=handlers.followup

-- Automatic member progression (goal.params.autoQuests=true, with
-- nearbyGiverYards): like a player, read each quest giver the body passes,
-- accept what it offers and hand in own complete quests it takes back. One
-- quest-list read shows both: icon 2 offered, icon 4 an in-log quest this
-- NPC ends. Chains follow by reading the giver again after the log changes.
local function log_count(log)
    local n=0
    for _ in pairs(log) do n=n+1 end
    return n
end
local function self_level(context)
    local w=(context.observations.world or {}).self or {}
    return w.levelKnown==true and number(w.level) or 0
end
-- Which of this body's quests are complete. Collecting the last quest item
-- completes a quest without changing the log revision, and a giver read
-- before that offered no hand-in: the read is stale once this key changes.
local function complete_key(log)
    local n,sum,squares=0,0,0
    for _,row in pairs(log or {}) do
        local id=number(row.questId)
        if id>0 and row.complete==true and not row.failed then n=n+1;sum=sum+id;squares=squares+id*id end
    end
    return tostring(n)..":"..tostring(sum)..":"..tostring(squares)
end
-- A party member reads givers only while its leader is in sight nearby, as a
-- person does on the way past; when the leader moves on, it follows instead
-- of staying behind to re-read givers. Solo bodies and the leader are free.
-- params.leaderNearYards tunes the distance (default 45, bounded 10..200).
-- Quest-giver marks (buddy-quests.query_giver_statuses): like a player
-- looking for a "!" or "?", read only givers whose latest mark offers a quest
-- or a reward. A goal opts in with params.giverMarks=true (and must then allow
-- the method); without it, or before any full list, every giver whose offers
-- may have changed is read as before.
local GIVER_MARKS_METHOD="buddy-quests.query_giver_statuses"
local GIVER_WANTED={available=true,available_rep=true,reward=true,reward2=true,reward_rep=true}
local GIVER_MARKS_REQUERY_SECONDS=30
local function giver_marks_allowed(context)
    return (context.state.goal.params or {}).giverMarks==true
end
local function giver_marks(q)
    local summary=q.giverStatusesSummary
    if type(summary)~="table" or number(summary.multipleResponses)<=0 then return nil end
    return type(q.giverStatuses)=="table" and q.giverStatuses or {}
end

leader_near=function(context)
    local yards=number(context.state.goal.params.leaderNearYards)
    if yards<=0 then yards=45 end
    yards=math.max(10,math.min(200,yards))
    local group=((context.observations.party or {}).group) or {}
    if group.inGroup~=true or equal(group.leaderGuid,context.state.body.selfGuid) then return true end
    local p=position(context)
    local world=context.observations.world or {}
    -- A follower's follow owner is world.owner, not one of world.nearbyPlayers.
    local rows={world.owner}
    for _,player in ipairs(world.nearbyPlayers or {}) do rows[#rows+1]=player end
    for _,player in ipairs(rows) do
        if equal(player.guid,group.leaderGuid) and player.present==true and player.positionKnown==true and p then
            return distance(p,player)<=yards
        end
    end
    return false
end
-- Peek at the same work journal_sync will consume. A remote giver or a
-- change in our own log must not keep the party from its next trip.
local function next_auto_task(context,log)
    for i,entry in ipairs(context.memory.autoTodo or {}) do
        local data=entry.data
        local own=log[tostring(data.questId)]
        local wanted=entry.kind=="hand_in" and own and own.complete and not own.failed
            or entry.kind=="followup" and not own and not rewarded(context,data.questId) and log_count(log)<25
        if wanted and (not context.state.priorityQuestId or entry.kind=="hand_in" and equal(data.questId,context.state.priorityQuestId))
           and not deferred(context,entry.kind,data.questId)
           and (not entry.list or entry.list.scope==inquiry_scope(context.state))
           and giver_near(context,data.npcEntry,(entry.list or {}).key) then return i end
    end
end
local function has_auto_work(state,log)
    if not state.memory.autoTodo or #state.memory.autoTodo==0 then return false end
    local context={state=state,memory=state.memory,observations=state.observations or {}}
    return auto_mode(context) and leader_near(context) and next_auto_task(context,log)~=nil
end

-- Old runners also stamped failed approaches as browsed. Only a matching
-- offer revision proves a list was read, both nearby and when planning a trip.
local function browse_status(state,key)
    local read=(state.memory.browsed or {})[key]
    local retry=(state.memory.browseRetryAfter or {})[key]
    if read and number(read.offerRevision)<=0 then read=nil end
    return read, number(state.now)<number(retry)
end
-- Offers can change when a quest completes without a log revision
-- change. In reach and across floors use the same reason to read again.
local function browse_due(state,key,log,usable)
    local seen,cooling=browse_status(state,key)
    if cooling then return false end
    local q=(state.observations or {}).quests or {}
    local marks=state.goal.params.giverMarks==true and giver_marks(q)
    local mark=marks and marks[key]
    if marks and not (mark and GIVER_WANTED[mark.statusName]) then return false end
    if not seen or not equal(seen.revision,q.questLogRevision) or number(seen.level)~=self_level(state)
       or seen.complete~=complete_key(log) then return true end
    local missed=seen.missed
    if usable and missed and number(state.now)>=missed.after and current_discovery(state)
       and missed.scope==inquiry_scope(state) then
        local own=log[tostring(missed.questId)]
        if own and own.complete and not own.failed then return true,missed end
    end
    return false
end
-- This is a movement proposal, never permission to use an out-of-range
-- offer. Match the exact range-only rejection to a current local reading.
local function formation_step(context,q,near,missed,p,d)
    local state=context.state
    local age=number(state.now)-number(context.memory.discoveredAt)
    local npc=near.creature
    local leader=(context.observations.world or {}).owner or {}
    if missed.walkTried or not state.goal.params.holdMovementWhileBusy or number(leader.positionRevision)<=0
       or number(leader.positionAgeMs)>15000
       or d<=4 or d>20 or math.abs(number(npc.z)-number(p.z))>2 or near.canInteract
       or near.blockedReason~="questgiver_outside_conservative_range" or math.abs(number(near.distance)-d)>0.1
       or age<0 or age>=10 or not quiet(context,false) or number(p.revision)<=0 or q.actionInFlight
       or not equal(missed.key,npc.guid) or not equal(context.memory.browsed[missed.key].offerRevision,missed.revision)
       or deferred(context,"hand_in",missed.questId) or not giver_at(state,missed.key,npc) then return end
    local proof={scope=missed.scope,key=missed.key,revision=missed.revision,questId=missed.questId,
        leader={x=leader.x,y=leader.y,z=leader.z,revision=leader.positionRevision},
        at=state.now,origin=p,visitId=context.observations.encounter.visitId,logRevision=q.questLogRevision,
        roster=formation_roster(context.observations.party.group,state.body.selfGuid,context.observations.encounter.visitId),
        npc={entry=npc.entry,mapId=npc.mapId or 0,x=npc.x,y=npc.y,z=npc.z}}
    if d>6 or distance(leader,npc)>3 then
        proof.stop=reported_stop(context,proof)
        if not proof.stop then return end
    end
    if formation_at(context,proof) then return proof end
end
local function next_browse(context,q,log)
    local p,yards=position(context),near_limit(context)
    -- A turn-in POI only ranks nearby candidates. The normal discovery,
    -- offer and own-log checks still identify the actual giver and reward.
    local priority=context.state.priorityQuestId
    local marker
    if priority then
        local key=tostring(priority)
        local own=log[key]
        local pin=(context.memory.poi or {})[key] or {}
        marker=pin.turnin
        local age=number(context.state.now)-number(context.memory.discoveredAt)
        if not own or not own.complete or own.failed or deferred(context,"hand_in",priority)
           or not p or not current_discovery(context.state) or age<0 or age>=10
           or pin.state~="located" or not equal(pin.sessionId,context.state.body.sessionId)
           or not marker or marker.objectiveIndex~=-1 or not equal(marker.mapId,p.mapId or 0)
           or type(marker.x)~="number" or type(marker.y)~="number" or type(marker.z)~="number" then return end
    end
    local best,bestDistance,ready,proof
    for _,near in ipairs(q.nearby or {}) do
        local npc=near.creature or {}
        if p and near.distanceKnown then
            local d=distance(p,npc)
            local usable=near.canInteract==true and d<=4
            -- A map marker gives X/Y. Its projected Z can be the ceiling
            -- above a closer giver. Keep the full local distance checks.
            local rank=marker and ((number(npc.x)-marker.x)^2+(number(npc.y)-marker.y)^2) or d
            if d<=yards and (not marker or distance(marker,npc)<=16 and equal(npc.mapId or 0,marker.mapId))
               and (not best or rank<bestDistance and (marker or usable==ready)
                    or usable and not ready and (not marker or rank==bestDistance)) then
                local due,missed=browse_due(context.state,tostring(npc.guid),log,usable or (d>4 and d<=20))
                if priority and not due and not missed then
                    -- A prior list is still marked read when a later walk
                    -- fails. Allow one fresh inquiry after that cooldown,
                    -- never a replay of a turn-in or claim.
                    local failed=(context.memory.deferredQuests or {})["hand_in:"..tostring(priority)]
                    local seen,cooling=browse_status(context.state,tostring(npc.guid))
                    local data=failed and failed.data
                    if seen and not cooling and not seen.missed and data and failed.taskKind=="hand_in"
                       and failed.reason=="travel_route_plan_binding_invalid"
                       and equal(data.questId,priority) and equal(data.npcEntry,npc.entry)
                       and distance(data,npc)<=0.5 and equal(data.mapId or 0,npc.mapId or 0)
                       and number(seen.at)<number(failed.retryAfter) and number(context.state.now)>=number(failed.retryAfter)
                       and not giver_marks_allowed(context) then due=true end
                end
                if missed and priority and not equal(missed.questId,priority) then due=false end
                if due and missed and not usable then
                    missed=formation_step(context,q,near,missed,p,d)
                    due=missed~=nil
                end
                if due and giver(context,npc.entry)==near then
                    best,bestDistance,ready,proof=npc,rank,usable,missed
                end
            end
        end
    end
    return best,ready,proof
end
-- A fresh, usable giver takes precedence over another marker trip.
-- Browse still discovers the exact body again and reads its actual offer.
local function local_inquiry(state,log,visit)
    local age=number(state.now)-number(state.memory.discoveredAt)
    if age<0 or age>=10 or not current_discovery(state) or not turnin_binding(state) then return false end
    local context={state=state,memory=state.memory,observations=state.observations or {}}
    local q=journal(context)
    if not q or q.actionInFlight or not auto_mode(context) or not quiet(context,false) then return false end
    local best,ready,missed=next_browse(context,q,log)
    if not visit or not best or missed then return ready end
    local scope=inquiry_scope(state)
    if not scope or not giver_at(state,best.guid,best) then return ready end
    local npc={entry=best.entry,mapId=best.mapId or 0,x=best.x,y=best.y,z=best.z}
    local proof={key=tostring(best.guid),scope=scope,questId=visit.point.questId,
        npc=npc,marker=visit.point,arrived=visit.at}
    return ready,{kind="browse",stage="start",data={guid=best.guid,npcEntry=best.entry,
        mapId=npc.mapId,x=best.x,y=best.y,z=best.z,localOffer=proof}}
end
-- Leave other givers eligible while this one cools. Drop expired failures
-- even if the party never returns to that giver.
local BROWSE_RETRY_SECONDS=30
local function schedule_browse_retry(context,frame)
    local memory,now=context.memory,context.state.now
    local key=tostring(frame.guid or frame.data.guid)
    if memory.browsed and not frame.data.localOffer then memory.browsed[key]=nil end
    local retries=memory.browseRetryAfter or {}
    for guid,untilAt in pairs(retries) do if now>=untilAt then retries[guid]=nil end end
    retries[key]=now+BROWSE_RETRY_SECONDS
    memory.browseRetryAfter=retries
end
handlers.browse=function(context,frame)
    if frame.stage=="start" and ((frame.child or {}).reason=="leader_moved_on" or not leader_near(context)) then
        -- Consume an outstanding discovery. An already issued offer goes
        -- through the ordinary read path below. Never mark a skipped read.
        if frame.waiting then
            local _,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_actual_giver")
            if out then return out end
        end
        tasks.pop(context,{status="leader_moved_on"})
        return tasks.await(context,"following_leader")
    end
    local q,log=journal(context)
    if not q then return tasks.await(context,"own_quest_log_unknown") end
    if frame.stage=="offer" and frame.waiting then
        local reply,out=tasks.call(context,frame,"buddy-quests.offer",{},"reading_giver_quest_list")
        if out then return out end
        -- A refused query can leave an earlier offer visible in quests.state.
        local snapshot=reply.state or {}
        if reply.transportWritten and reply.serverResponseReceived and equal(snapshot.sessionId,context.state.body.sessionId) then
            local list,panel=snapshot.offer or {},snapshot.turnInOffer or {}
            if equal(list.npcGuid,frame.guid) then frame.offerRevision=list.revision end
            if equal(panel.npcGuid,frame.guid) then
                frame.panelRevision,frame.panelQuest=panel.revision,panel.questId
            end
        end
        frame.stage="read"
    end
    if not quiet(context,false) or q.actionInFlight then return tasks.await(context,"browse_waiting_for_safe_idle") end
    if frame.stage=="start" then
        local near,out=locate(context,frame)
        if out or not near then
            if not out then return end
            if (not frame.data.localOffer or frame.data.localOffer.marker)
               and context.memory.stack[#context.memory.stack]~=frame then schedule_browse_retry(context,frame) end
            return out
        end
        frame.stage="offer"
        frame.offerScope=inquiry_scope(context.state)
        local _,out2=tasks.call(context,frame,"buddy-quests.offer",{sessionId=context.state.body.sessionId,npcGuid=frame.guid},
                                "reading_giver_quest_list")
        if out2 then return out2 end
        frame.stage="read"
    end
    if frame.stage~="read" then return tasks.await(context,"browse_stage_unknown") end
    local key=tostring(frame.guid)
    local priority=context.state.priorityQuestId
    local recheck=frame.data.localOffer
    if recheck then
        -- The old UI may still be visible. Only a newer answer can count.
        if number(frame.offerRevision)<=number(recheck.revision) then frame.offerRevision=nil end
        if number(frame.panelRevision)<=number(recheck.revision) then frame.panelRevision=nil end
    end
    if frame.offerScope and frame.offerScope~=inquiry_scope(context.state) then
        frame.offerRevision=nil;frame.panelRevision=nil
    end
    local offer=q.offer or {}
    if not equal(offer.npcGuid,frame.guid) or number(offer.revision)<=0 or number(offer.expiresInMs)<=0
       or not equal(offer.revision,frame.offerRevision) then
        if not recheck or recheck.marker then schedule_browse_retry(context,frame) end
        -- Hello can open a single turn-in panel directly. Only the own log
        -- proves completion. Hand_in still obtains its normal bound receipt.
        local panel=q.turnInOffer or {}
        local own=log[tostring(frame.panelQuest)]
        if (not priority or equal(priority,panel.questId)) and own and own.complete and not own.failed and equal(panel.npcGuid,frame.guid)
           and (not recheck or equal(panel.questId,recheck.questId))
           and equal(panel.questId,frame.panelQuest) and equal(panel.revision,frame.panelRevision)
           and number(panel.revision)>0 and number(panel.expiresInMs)>0 and panel.canComplete and not panel.rewardRequested
           and (panel.source=="reward_offer" or panel.source=="requirements") then
            local row=frame.data
            local queue=context.memory.autoTodo or {}
            queue[#queue+1]={kind="hand_in",data={questId=panel.questId,npcEntry=row.npcEntry,localOffer=recheck,
                mapId=row.mapId,x=row.x,y=row.y,z=row.z}}
            context.memory.autoTodo=queue
            tasks.pop(context,{status="giver_turn_in_observed"})
            return tasks.await(context,"giver_turn_in_observed")
        end
        tasks.pop(context,{status="giver_quest_list_not_observed"})
        return tasks.await(context,"giver_quest_list_not_observed")
    end
    local todo,party,other={},{},{}
    local preferred=context.state.goal.params.partyQuestIds or {}
    local room=25-log_count(log)
    local row={npcEntry=frame.data.npcEntry,mapId=frame.data.mapId,x=frame.data.x,y=frame.data.y,z=frame.data.z}
    for _,quest in ipairs(offer.quests or {}) do
        local id=number(quest.questId)
        local own=log[tostring(id)]
        -- This one local inquiry can only recover the missing hand-in.
        if id>0 and (not priority or equal(priority,id)) and own and own.complete and not own.failed and not quest.available
           and (not recheck or equal(id,recheck.questId) and number(quest.icon)==4) then
            local proof
            if number(quest.icon)==4 and frame.offerScope then
                proof={key=tostring(frame.guid),revision=offer.revision,scope=frame.offerScope}
            end
            todo[#todo+1]={kind="hand_in",list=proof,data={questId=id,npcEntry=row.npcEntry,
                localOffer=recheck,mapId=row.mapId,x=row.x,y=row.y,z=row.z}}
        elseif not priority and not recheck and id>0 and quest.available and not own and not quest.acceptRequested then
            local list=contains(preferred,id) and party or other
            list[#list+1]={kind="followup",data={questId=id,npcEntry=row.npcEntry,mapId=row.mapId,x=row.x,y=row.y,z=row.z}}
        end
    end
    for _,list in ipairs({party,other}) do
        for _,entry in ipairs(list) do
            if room>0 then todo[#todo+1]=entry;room=room-1 end
        end
    end
    context.memory.autoTodo=context.memory.autoTodo or {}
    for _,entry in ipairs(todo) do context.memory.autoTodo[#context.memory.autoTodo+1]=entry end
    if recheck and recheck.marker then
        -- This inquiry only considered the completed quest. Leave unrelated
        -- offers eligible for a later normal browse after the cooldown.
        schedule_browse_retry(context,frame)
    else
        if context.memory.browseRetryAfter then context.memory.browseRetryAfter[key]=nil end
        context.memory.browsed=context.memory.browsed or {}
        context.memory.browsed[key]={revision=q.questLogRevision,offerRevision=offer.revision,rechecked=recheck and true or nil,
            level=self_level(context),complete=complete_key(log),at=context.state.now}
    end
    tasks.pop(context,{status="browsed",taskKind="browse",data=frame.data})
    return tasks.await(context,"giver_quest_list_read")
end

local function rendezvous(context,frame,target,cooling)
    local memory=context.memory
    if not target or not target.known then
        return tasks.await(context,cooling and "waiting_for_deferred_quests" or "remaining_objectives_rendezvous_unknown")
    end
    local valid=type(target.mapId or 0)=="number" and number(target.mapId)>=0 and number(target.mapId)%1==0
    for _,axis in ipairs({"x","y","z"}) do
        if type(target[axis])~="number" or target[axis]~=target[axis] or math.abs(target[axis])>40000 then valid=false end
    end
    if not valid then return tasks.await(context,"rendezvous_reference_invalid") end
    local p=position(context)
    if not quiet(context,false) then return tasks.await(context,"rendezvous_waiting_for_safe_idle") end
    if not equal(p.mapId or 0,target.mapId or 0) then return tasks.await(context,"rendezvous_map_change_required") end
    if distance(p,target)<=3 then
        memory.rendezvous={status="arrived",sessionId=context.state.body.sessionId,selfGuid=context.state.body.selfGuid,
            mapId=p.mapId or 0,x=number(p.x),y=number(p.y),z=number(p.z),positionRevision=p.revision,
            estimated=p.estimated or false,observedAt=context.state.now}
        if cooling then return tasks.await(context,"waiting_for_deferred_quests") end
        return tasks.await(context,memory.journalSync.targetIdsPresent and "journal_ids_present_rendezvous_arrived"
            or "rendezvous_arrived_missing_target_ids")
    end
    -- A former auto-quest leader retains the fixed destination in its
    -- goal. It must now follow the new leader like any other member.
    local group=(context.observations.party or {}).group or {}
    if optional_return and auto_mode(context) and group.inGroup and not equal(group.leaderGuid,context.state.body.selfGuid) then
        return tasks.await(context,"following_leader")
    end
    local previous=memory.rendezvous or {}
    if previous.status=="blocked" and number(context.state.now)<number(previous.retryAfter) then
        return tasks.await(context,"rendezvous_blocked")
    end
    frame.rendezvousPending=true
    memory.rendezvous={status="traveling",target={mapId=target.mapId or 0,x=target.x,y=target.y,z=target.z}}
    tasks.push(context,"travel",{mapId=target.mapId or 0,x=target.x,y=target.y,z=target.z})
end

-- A goal opts in with params.queryCompletedQuests=true (and must then allow
-- buddy-quests.query_completed_quests). While the observed set is not yet a
-- full server list and a target is missing from the own log, press the query
-- once per session and wait for it a bounded 10 s; afterwards continue as
-- before whatever the outcome.
local COMPLETED_QUERY="buddy-quests.query_completed_quests"
local function completed_query(context,frame,log)
    local params,memory,sid=context.state.goal.params,context.memory,context.state.body.sessionId
    if frame.waiting and frame.waiting.method==COMPLETED_QUERY then
        local _,out=tasks.call(context,frame,COMPLETED_QUERY,{},"querying_server_completed_quests")
        if out then return out end
    end
    local c=context.observations.completed
    if params.queryCompletedQuests~=true or frame.waiting or type(c)~="table" or not equal(c.sessionId,sid)
       or (c.summary or {}).known then return nil end
    local row=memory.completedQuery
    if type(row)=="table" and equal(row.sessionId,sid) then
        if number(context.state.now)-number(row.at)<10 then return tasks.await(context,"waiting_for_server_completed_quests") end
        return nil
    end
    local needed=false
    for _,id in ipairs(params.targetQuestIds or {}) do
        if not log[tostring(id)] and not rewarded(context,id) then needed=true end
    end
    if not needed then return nil end
    memory.completedQuery={sessionId=sid,at=context.state.now}
    local _,out=tasks.call(context,frame,COMPLETED_QUERY,{sessionId=sid,
        requestId="completed-"..tostring(math.floor(number(context.state.now)*1000))},"querying_server_completed_quests")
    return out
end

-- A positive quest list was read, but its giver disappeared before
-- the hand-in was even started. Permit one fresh local list read on a
-- later meeting. Never retain an old offer as authority for a hand-in.
local function missed_handin(context,entry,log)
    local proof,data=entry.list,entry.data
    if entry.kind~="hand_in" or not proof or proof.scope~=inquiry_scope(context.state) then return end
    local read=(context.memory.browsed or {})[proof.key]
    local own=log[tostring(data.questId)]
    if read and not read.rechecked and equal(read.offerRevision,proof.revision)
       and own and own.complete and not own.failed and not deferred(context,entry.kind,data.questId)
       and not giver_near(context,data.npcEntry,proof.key) then
        read.missed={questId=data.questId,scope=proof.scope,key=proof.key,revision=proof.revision,
            after=context.state.now+BROWSE_RETRY_SECONDS}
    end
end

local DISCOVERY_INTERVAL=10
handlers.journal_sync=function(context,frame)
    local q,log=journal(context)
    if not q then return tasks.await(context,"own_quest_log_unknown") end
    if opportunity(context,frame) then return end
    local params=context.state.goal.params
    local cooldown=params.blockedChildCooldownSeconds or 60
    assert(type(cooldown)=="number" and cooldown>=5 and cooldown<=300,"bounded blocked-child cooldown required")
    local focus=context.state.priorityQuestId
    local finishedChild=frame.child~=nil
    local offered=frame.child and (frame.child.status=="browsed" or frame.child.status=="giver_turn_in_observed")
    if frame.child then
        local child=frame.child;frame.child=nil
        if frame.coolRendezvous then
            frame.coolRendezvous=nil;frame.rendezvousPending=nil
            if (params.rendezvous or {}).known then
                context.memory.rendezvous={status="blocked",reason="party_separated",
                    retryAfter=number(context.state.now)+math.min(15,cooldown)}
            end
        elseif frame.rendezvousPending then
            frame.rendezvousPending=nil
            context.memory.rendezvous={status=child.status=="blocked" and "blocked" or "arrival_unconfirmed",
                reason=child.reason,retryAfter=number(context.state.now)+cooldown}
        end
        if child.status=="blocked" and child.data and number(child.data.questId)>0 then
            context.memory.deferredQuests=context.memory.deferredQuests or {}
            local key=child.taskKind..":"..tostring(child.data.questId)
            local prior=context.memory.deferredQuests[key] or {}
            context.memory.deferredQuests[key]={taskKind=child.taskKind,data=child.data,reason=child.reason,
                retryAfter=number(context.state.now)+cooldown,attempts=number(prior.attempts)+1}
        elseif child.taskKind and child.data and context.memory.deferredQuests then
            context.memory.deferredQuests[child.taskKind..":"..tostring(child.data.questId)]=nil
        end
        local pause=params.partyPauseSeconds
        if pause~=nil and (child.status=="reward_confirmed" or child.status=="acceptance_confirmed") then
            assert(type(pause)=="number" and pause>=0 and pause<=120,"bounded partyPauseSeconds required")
            -- A short bounded pause at the giver lets party members passing it
            -- do their own pickups and hand-ins before the leader moves on.
            context.memory.partyPauseUntil=number(context.state.now)+pause
        end
        if not focus and child.status=="reward_confirmed" and number(child.data.followupQuestId)>0
           and contains(params.targetQuestIds,child.data.followupQuestId)
           and not rewarded(context,child.data.followupQuestId) then
            local row=child.data
            tasks.push(context,"followup",{questId=row.followupQuestId,npcEntry=row.npcEntry,mapId=row.mapId,
                x=row.x,y=row.y,z=row.z});return
        end
    end
    if number(context.state.now)<number(context.memory.partyPauseUntil) then
        return tasks.await(context,"waiting_for_party_at_giver")
    end
    local querying=completed_query(context,frame,log)
    if querying then return querying end
    -- A scoped hand-in performs its own fresh discovery. Keep that next
    -- action ahead of a periodic scan while still beside the same giver.
    local hold=context.memory.movementHold
    local handoff=false
    if offered and hold and hold.travelGiver and hold.keptOffer and not frame.waiting and auto_mode(context) then
        local index=next_auto_task(context,log)
        local entry=index and context.memory.autoTodo[index]
        local proof=entry and entry.kind=="hand_in" and entry.data.localOffer
        handoff=proof and equal(proof.key,hold.travelGiver) and proof.scope==hold.travelScope
            and inquiry_current(context,proof,giver(context,entry.data.npcEntry))
    end
    -- Member mode sees givers only through a fresh read-only discovery.
    if not handoff and near_limit(context) then
        local wanted=frame.waiting and frame.waiting.method=="buddy-quests.discover"
        if not wanted and auto_mode(context) and number(context.state.now)-number(context.memory.discoveredAt)>=DISCOVERY_INTERVAL then
            wanted=true
        end
        if not wanted and number(context.state.now)-number(context.memory.discoveredAt)>=DISCOVERY_INTERVAL then
            for _,row in ipairs(params.handIns or {}) do
                local own=log[tostring(row.questId)]
                if own and own.complete and not own.failed and not deferred(context,"hand_in",row.questId) then wanted=true end
            end
            for _,row in ipairs(params.pickups or {}) do
                if contains(params.targetQuestIds,row.questId) and not log[tostring(row.questId)]
                   and not rewarded(context,row.questId) and not deferred(context,"pickup",row.questId) then wanted=true end
            end
        end
        if wanted then
            if number(context.state.now)<number(frame.discoverAfter) then
                return tasks.await(context,"waiting_for_next_discovery")
            end
            frame.discoverAfter=nil
            local scope=discovery_scope(context.state)
            if not frame.waiting then frame.giverScope=scope end
            local reply,out=tasks.call(context,frame,"buddy-quests.discover",{},"discovering_nearby_givers")
            if out then return out end
            context.memory.giverScope=scope==frame.giverScope and equal(reply.sessionId,context.state.body.sessionId)
                and scope or nil
            frame.giverScope=nil
            context.memory.discoveredAt=context.state.now
            return tasks.await(context,"nearby_givers_discovered")
        end
    end
    if not handoff and vendor_step(context,leader_near(context)) then return end
    if auto_mode(context) and leader_near(context) then
        local queue=context.memory.autoTodo or {}
        if #queue>0 then
            local index=next_auto_task(context,log)
            for i=1,(index or #queue+1)-1 do missed_handin(context,queue[i],log) end
            local rest={}
            for i=(index or #queue)+1,#queue do rest[#rest+1]=queue[i] end
            context.memory.autoTodo=rest
            if index then tasks.push(context,queue[index].kind,queue[index].data);return end
        end
        if giver_marks_allowed(context) then
            local p,yards=position(context),near_limit(context)
            -- Ask again when the log or level changed, or when a giver in reach
            -- is missing from the last list (it may have come into view since).
            local asked=context.memory.giverMarks
            local marks=giver_marks(q)
            local unseen=false
            for _,near in ipairs(q.nearby or {}) do
                local npc=near.creature or {}
                if marks and p and near.distanceKnown and giver(context,npc.entry) and distance(p,npc)<=yards
                   and not marks[tostring(npc.guid)] then unseen=true end
            end
            local due=not asked or asked.pending or not equal(asked.revision,q.questLogRevision)
                or number(asked.level)~=self_level(context)
                or ((unseen or not marks) and number(context.state.now)-number(asked.at)>=GIVER_MARKS_REQUERY_SECONDS)
            if due then
                local requestId=asked and asked.pending or ("giver-marks-"..tostring(math.floor(number(context.state.now)*1000)))
                context.memory.giverMarks={revision=(asked or {}).revision,level=(asked or {}).level,at=(asked or {}).at,pending=requestId}
                local reply,out=tasks.call(context,frame,GIVER_MARKS_METHOD,
                    {sessionId=context.state.body.sessionId,requestId=requestId},"querying_giver_marks")
                if out then return out end
                context.memory.giverMarks={revision=q.questLogRevision,level=self_level(context),at=context.state.now,
                    failure=type(reply)=="table" and type(reply.receipt)=="table" and reply.receipt.failure or nil}
                return tasks.await(context,"giver_marks_read")
            end
        end
        local best,_,proof=next_browse(context,q,log)
        if best then
            if proof then
                -- A refused walk still allows the original in-range inquiry
                -- on a later meeting, but never another walk for this list.
                local read=context.memory.browsed[proof.key]
                if proof.roster then read.missed.walkTried=true
                else read.missed=nil;read.rechecked=true end
            end
            tasks.push(context,"browse",{guid=best.guid,npcEntry=best.entry,mapId=best.mapId or 0,localOffer=proof,
                x=number(best.x),y=number(best.y),z=number(best.z)});return
        end
    end
    local cooling=false
    for _,priority in ipairs({true,false}) do
        for _,row in ipairs(params.handIns or {}) do
            local own=log[tostring(row.questId)]
            if (not focus or equal(focus,row.questId)) and own and own.complete and not own.failed then
                if deferred(context,"hand_in",row.questId) then cooling=true
                elseif contains(params.initialHandInQuestIds,row.questId)==priority and giver_near(context,row.npcEntry) then
                    tasks.push(context,"hand_in",row);return
                end
            end
        end
    end
    -- A blocked pre-accept followup stays eligible after its cooldown. An
    -- acceptance already dispatched never reaches this queue without proof.
    for _,row in pairs(context.memory.deferredQuests or {}) do
        if not focus and row.taskKind=="followup" and contains(params.targetQuestIds,row.data.questId) and not log[tostring(row.data.questId)]
           and not rewarded(context,row.data.questId) then
            if deferred(context,"followup",row.data.questId) then cooling=true
            else tasks.push(context,"followup",row.data);return end
        end
    end
    local pickups=not focus and params.pickups or {}
    assert(type(pickups)=="table" and #pickups<=64,"bounded configured pickups required")
    for _,row in ipairs(pickups) do
        assert(type(row)=="table" and type(row.questId)=="number" and row.questId>0 and row.questId%1==0
            and type(row.npcEntry)=="number" and row.npcEntry>0 and row.npcEntry%1==0,"configured quest/giver required")
        if contains(params.targetQuestIds,row.questId) and not log[tostring(row.questId)]
           and not rewarded(context,row.questId) then
            if deferred(context,"pickup",row.questId) or deferred(context,"followup",row.questId) then cooling=true
            elseif giver_near(context,row.npcEntry) then tasks.push(context,"pickup",row);return end
        end
    end
    context.memory.remaining={}
    local sync={targetIdsPresent=true,missingQuestIds={},unfinishedQuestIds={},completeQuestIds={},
        rewardedQuestIds={},questLogRevision=q.questLogRevision}
    for _,id in ipairs(params.targetQuestIds or {}) do
        local own=log[tostring(id)]
        local done=not own and rewarded(context,id)
        context.memory.remaining[#context.memory.remaining+1]={questId=id,inLog=own~=nil,
            complete=own and own.complete==true or false,rewarded=done or nil}
        if done then sync.rewardedQuestIds[#sync.rewardedQuestIds+1]=id
        elseif not own then sync.targetIdsPresent=false;sync.missingQuestIds[#sync.missingQuestIds+1]=id
        elseif own.complete and not own.failed then sync.completeQuestIds[#sync.completeQuestIds+1]=id
        else sync.unfinishedQuestIds[#sync.unfinishedQuestIds+1]=id end
    end
    context.memory.journalSync=sync
    -- A travel arrival can reach this handler in the same decision. Check
    -- before leaving for the rendezvous, after all local work and receipts.
    if waiting_for_member_turnin and waiting_for_member_turnin(context.state) then
        local visit=context.memory.turninVisit
        if not visit.giverTried then
            local trip=member_giver(context,false)
            if trip then
                visit.giverTried=true
                tasks.push(context,"travel",trip)
                return
            end
        end
        return tasks.await(context,"waiting_for_member_turnin")
    end
    -- The composed scheduler runs only on a bare root. Give it the next
    -- tick after a child result before leaving an earned return for camp.
    if finishedChild and optional_return and auto_mode(context) and (params.rendezvous or {}).known
       and turnin_binding(context.state) then
        for id,own in pairs(log) do
            local pin=(context.memory.poi or {})[tostring(id)]
            if own.complete and not own.failed and pin and equal(pin.sessionId,context.state.body.sessionId)
               and (pin.turninHint or pin.turnin) then
                return tasks.await(context,"rechecking_completed_turnin")
            end
        end
    end
    if focus then return tasks.await(context,"waiting_for_priority_quest") end
    return rendezvous(context,frame,params.rendezvous,cooling)
end

local policy={handlers=handlers,rewarded=rewarded_in,turnin_binding=turnin_binding,has_auto_work=has_auto_work,
    vendor_cooling=vendor_cooling,inventory_guid=inventory_guid,
    browse_status=browse_status,browse_due=browse_due,distance=distance,giver_at=giver_at,local_inquiry=local_inquiry}
function policy.idle_for_route(context,map)
    local a=context.observations.actions or {}
    return quiet(context,false) and number(a.interactionLeaseRemainingMs)==0
        and geometry(a.position,map) and number(a.position.revision)>0
        and equal(context.observations.world.self.mapId or 0,map or 0)
end
function policy.configureRewards(config) rewardConfig=config;return policy end
function policy.attach(child)
    assert(type(child)=="table" and type(child.handlers)=="table","child module handlers required")
    enter_hunt=child.enterHunt or enter_hunt
    optional_return=child.optionalReturn or optional_return
    waiting_for_member_turnin=child.waitingForMemberTurnin or waiting_for_member_turnin
    for kind,handler in pairs(child.handlers) do
        assert(type(kind)=="string" and type(handler)=="function" and not handlers[kind],"distinct child handler required")
        handlers[kind]=handler;extensions[kind]=true
    end
    return policy
end
-- An absent current lease can retire an uncertain release reservation, but
-- cannot establish a transport ACK, arrival, or any item/quest mutation.
local function released_custody_revision(context,frame,row)
    if #(context.state.pending or {})~=1 or frame.kind~="travel" or frame.stage~="release"
       or frame.waiting.method~="buddy-actions.release_interaction" or row.effect~="mutation"
       or row.outcome~="pending" or type(row.error)~="string" or row.error==""
       or type(frame.token)~="string" or frame.token=="" then return nil end
    local params=row.params or {}
    if params.owner~="exploration" or params.token~=frame.token then return nil end
    local a=context.observations.actions or {};local p=a.position or {}
    if not quiet(context,false) or (a.interactionOwner or "")~=""
       or number(a.interactionLeaseRemainingMs)~=0 or a.moving or a.traveling or a.motionUnconfirmed
       or not geometry(p,(frame.destination or frame.data or {}).mapId)
       or number(p.revision)<=0 then return nil end
    return p.revision
end

-- Losing the old token prevents a delayed native TravelTo from writing.
-- This abandons only the obsolete reservation, without accepting its route.
local function abandoned_navigation_revision(context,frame,row)
    if #(context.state.pending or {})~=1 or frame.kind~="travel" or frame.stage~="move"
       or frame.waiting.method~="buddy-actions.travel_to" or row.effect~="mutation"
       or row.outcome~="pending" or type(row.error)~="string" or row.error==""
       or type(frame.token)~="string" or frame.token=="" or type(frame.destination)~="table" then return nil end
    local params=row.params or {};local to=frame.destination
    if params.token~=frame.token or not equal(params.mapId or 0,to.mapId or 0) then return nil end
    for _,axis in ipairs({"x","y","z"}) do
        if params[axis]~=nil and type(params[axis])~="number" then return nil end
        if number(params[axis])~=number(to[axis]) then return nil end
    end
    local a=context.observations.actions or {};local p=a.position or {}
    if type(a.reason)~="string" or a.reason=="" or #a.reason>128
       or not quiet(context,false) or (a.interactionOwner or "")~=""
       or number(a.interactionLeaseRemainingMs)~=0 or a.moving or a.traveling or a.motionUnconfirmed
       or not geometry(p,to.mapId) or number(p.revision)<=0 then return nil end
    return p.revision
end

-- The quest module checks an offer before it writes anything, so this exact
-- refusal is a definite no-op. With the own log unchanged since the accept and
-- no acceptance for that offer, settle it and query the giver again.
local STALE_OFFER="rpc_rejected(-32000): rpc error: code = FailedPrecondition desc = quest offer no longer matches this session, revision, NPC and quest"
local function stale_offer_refusal(context,frame,row)
    if row.effect~="mutation" or row.error~=STALE_OFFER then return nil end
    local q,log=journal(context)
    local binding=frame.binding or {}
    if not q or log[tostring(frame.data.questId)] or not binding.baselineLogRevision
       or not equal(q.questLogRevision,binding.baselineLogRevision) then return nil end
    local a=q.lastAcceptance or {}
    if equal(a.questId,frame.data.questId) and equal(a.offerRevision,binding.offerRevision) then return nil end
    return q.questLogRevision
end

-- Journal discovery only refreshes a local Nearby cache. The host can
-- stop after saving the waiting frame but before reserving its query.
-- A matching ordinary result always belongs to tasks.call.
local function discovery_readback(state)
    local memory=state.memory or {}
    local stack,pending=memory.stack or {},state.pending or {}
    local frame=stack[1]
    local waiting=frame and frame.waiting
    if #stack~=1 or frame.kind~="journal_sync" or not waiting or waiting.method~="buddy-quests.discover"
       or waiting.id~=state.goal.id..":"..tostring(memory.serial) then return end
    local row=pending[1]
    local context={state=state,memory=memory,observations=state.observations or {}}
    if row then
        if #pending~=1 or row.id~=waiting.id or row.method~=waiting.method
           or row.effect~="query" or row.error~="rpc_result_unconfirmed" then return end
    elseif waiting.retiringScope then
        -- The reservation is now absent from a subsequent host checkpoint.
        frame.waiting=nil
        return tasks.await(context,"waiting_for_next_discovery")
    elseif (state.last or {}).id==waiting.id then
        -- A deadline during the post-reservation bind leaves a matching
        -- terminal record. Only the host can prove the query never left.
        local last=state.last
        if last.method~=waiting.method or last.effect~="query" or last.response~=nil
           or last.outcome~="not_dispatched" or last.error~="task_stopped_or_deadline" then return end
    end
    local scope=frame.giverScope or waiting.retiringScope
    local q=journal(context)
    if not scope or scope~=discovery_scope(state) or not q then return end
    memory.giverScope=nil;memory.discoveredAt=nil;frame.giverScope=nil
    frame.discoverAfter=state.now+DISCOVERY_INTERVAL
    if row then
        -- The host persists memory before it removes the pending row.
        -- Keep the real waiter through that gap so an interrupted save
        -- can repeat only the readback, never the query.
        waiting.retiringScope=scope
        return tasks.resolve(context,{waiting=waiting},"quests","sessionId",q.sessionId,"giver_discovery_query_read_only_outcome_unknown")
    end
    frame.waiting=nil
    return tasks.await(context,"waiting_for_next_discovery")
end

local function decide(state)
    local readback=discovery_readback(state)
    if readback then return readback end
    if #(state.pending or {})>0 then
        local memory=state.memory or {}
        local frame=(memory.stack or {})[#(memory.stack or {})]
        local context={state=state,memory=memory,observations=state.observations or {}}
        local reserved,row=false,nil
        for _,candidate in ipairs(state.pending or {}) do
            if frame and frame.waiting and candidate.id==frame.waiting.id and candidate.method==frame.waiting.method then reserved=true;row=candidate end
        end
        if reserved then
            local abandoned=abandoned_navigation_revision(context,frame,row)
            if abandoned then
                frame.stage="release";frame.blocked="unknown_travel_abandoned";frame.partialReplyKnown=nil
                return tasks.resolve(context,frame,"actions","position.revision",abandoned,"navigation_abandoned_custody_absent_no_arrival")
            end
            local revision=released_custody_revision(context,frame,row)
            if revision then
                return tasks.resolve(context,frame,"actions","position.revision",revision,"custody_absent_observed_no_transport_ack")
            end
            local receipt=frame.kind=="hand_in" and frame.waiting.method=="buddy-quests.claim_reward" and reward_proof(context,frame)
            if receipt then
                frame.stage="receipt"
                return tasks.resolve(context,frame,"quests","lastReward.confirmedLogRevision",receipt.confirmedLogRevision,"reward_and_log_removal_observed")
            end
            receipt=(frame.kind=="followup" or frame.kind=="pickup") and frame.waiting.method=="buddy-quests.accept" and acceptance_proof(context,frame)
            if receipt then
                frame.stage="receipt"
                return tasks.resolve(context,frame,"quests","lastAcceptance.confirmedLogRevision",receipt.confirmedLogRevision,"acceptance_in_own_log_observed")
            end
            -- The completed-quest query is a pure server read; an uncertain
            -- outcome cannot have changed gameplay, so retire it and continue.
            -- The quest-map query is likewise a pure server read.
            local acts=context.observations.actions or {}
            if frame.waiting.method=="buddy-quests.query_quest_poi" and equal(acts.sessionId,state.body.sessionId) then
                return tasks.resolve(context,frame,"actions","sessionId",acts.sessionId,"quest_map_query_read_only_outcome_unknown")
            end
            local c=context.observations.completed
            if frame.waiting.method==COMPLETED_QUERY and type(c)=="table" and equal(c.sessionId,state.body.sessionId) then
                return tasks.resolve(context,frame,"completed","sessionId",c.sessionId,"completed_quest_query_read_only_outcome_unknown")
            end
            local unchanged=(frame.kind=="followup" or frame.kind=="pickup") and frame.waiting.method=="buddy-quests.accept"
                and stale_offer_refusal(context,frame,row)
            if unchanged then
                frame.stage="offer";frame.binding=nil;frame.expiredOffers=number(frame.expiredOffers)+1
                return tasks.resolve(context,frame,"quests","questLogRevision",unchanged,"accept_refused_offer_expired_log_unchanged")
            end
        end
        return {memory=memory,phase="blocked_on_ambiguous_call",done=false}
    end
    return tasks.run(state,handlers,state.goal.kind)
end

-- A child can stay busy without advancing the mission. Keep a second clock
-- across child changes. Only diagnose churn in blocked phases or on a settled
-- leg. A fight, a sale or a follower waiting for its leader is not a failed trip.
local check_parent={
    quest_child_deferred=true,waiting_for_deferred_quests=true,
    remaining_objectives_rendezvous_unknown=true,rendezvous_blocked=true,
    rendezvous_arrived_missing_target_ids=true,travel_leg_arrived=true,
    ["leading_objective:waiting_for_objective_candidates"]=true,
}

-- A necessary detour can point away from the giver. The travel handler checks
-- the endpoint after cleanup. Credit a new leg, not every RPC ID or a return
-- to the same stop. Bound the remembered stops to one route's leg budget.
local function new_stop(w,pose)
    for _,point in ipairs(w.legs) do
        if distance(point,pose)<1 then return false end
    end
    w.nextLeg=number(w.nextLeg)%32+1
    w.legs[w.nextLeg]={x=number(pose.x),y=number(pose.y),z=number(pose.z)}
    return true
end

local function parent_progress(context,out,log,activity,partial)
    local state,memory,obs=context.state,context.memory,context.observations
    local goal,body,now=state.goal,state.body,number(state.now)
    if not goal or not goal.id or out.done then memory.parentProgress=nil;return end
    local a,enc,me=obs.actions or {},obs.encounter,(obs.world or {}).self or {}
    local pose=position(context)
    local bound=equal(a.sessionId,body.sessionId) and equal(a.selfGuid,body.selfGuid)
        and pose and geometry(pose,pose.mapId) and number(pose.revision)>0
        and (not enc or equal(enc.sessionId,body.sessionId) and equal(enc.selfGuid,body.selfGuid)
            and equal(enc.mapId or 0,pose.mapId or 0))
    local visit=bound and enc and enc.visitId
    local w=memory.parentProgress
    if not w or w.goal~=goal.id or w.session~=body.sessionId or w.guid~=body.selfGuid or now<w.since
       or bound and (w.map~=(pose.mapId or 0) or visit and w.visit~=visit) then
        -- The liveness clock can remember a pose or receipt from the prior
        -- visit. Start measuring changes after this scope's first sample.
        activity=false
        w={goal=goal.id,session=body.sessionId,guid=body.selfGuid,since=now,count=0,legs={}}
        memory.parentProgress=w
    end
    if bound then w.map,w.visit=pose.mapId or 0,visit or w.visit end

    -- Collecting the final quest item can change completion in the same log
    -- revision. Neither a new stack stage nor an offered quest proves work.
    local work=false
    if log then
        local revision=number(obs.quests.questLogRevision)
        local complete=complete_key(log)
        work=w.revision and (revision>w.revision or revision==w.revision and complete~=w.complete)
        if revision>=number(w.revision) then w.revision,w.complete=revision,complete end
    end
    local level=self_level(context)
    if level>number(w.level) and equal(me.guid,body.selfGuid) then
        work=work or w.level~=nil;w.level=level
    end
    if work then w.since,w.count,w.legs,w.nextLeg=now,0,{},nil end
    local errors=state.observationErrors or {}
    if out.resolve or #(state.pending or {})>0 or (obs.quests or {}).actionInFlight or a.motionUnconfirmed
       or not bound or errors.encounter or errors.party or errors.quests or errors.world
       or obs.party and obs.party.sessionId and not equal(obs.party.sessionId,body.sessionId) then
        w.status="unverified";return
    end
    -- The rendezvous is fixed in the goal. Only a new best from an observed
    -- pose counts, so oscillating toward and away from it cannot buy time.
    local target=(goal.params or {}).rendezvous
    if out.phase=="rendezvous_blocked" and not pose.estimated and target and target.known
       and equal(target.mapId or 0,pose.mapId or 0) then
        local remaining=distance(pose,target)
        if not w.bestRemaining then w.bestRemaining=remaining
        elseif w.bestRemaining-remaining>=1 then
            w.bestRemaining,w.since,w.count,w.status=remaining,now,0,"routing";return
        end
    end
    if partial or out.phase=="travel_leg_arrived" then
        if new_stop(w,pose) then w.since,w.count,w.status=now,0,"routing";return end
        activity=true
    end
    if work then w.status="working";return end
    if out.action then w.status="dispatch";return end
    local group=(obs.party or {}).group or {}
    if not check_parent[out.phase] or not quiet(context,false)
       or group.inGroup and not equal(group.leaderGuid,body.selfGuid) then
        w.status="waiting";return
    end
    if activity then w.count=math.min(2,w.count+1) end
    w.status=w.count>=2 and now-w.since>=30 and "stalled" or "checking"
end

-- Metadata only: reservations, retries and cooldown clocks are not progress.
-- A persistent fault keeps one phase/key while its freshness is renewed, so
-- the existing brain's durable dedup governs repair rather than every tick.
local function progress(state,out)
    local memory,now=out.memory,number(state.now)
    local p=memory.progress or {since=now,seen={},count=0}
    memory.progress=p
    local advanced,activity,partial=false,false,false
    -- Count only forward movement verified by the travel handler after cleanup.
    -- Replanning and dispatch alone never renew the watchdog.
    if number(memory.verifiedPartialLegs)>number(p.verifiedPartialLegs) then
        p.verifiedPartialLegs=memory.verifiedPartialLegs;advanced=true;partial=true
    end
    for _,frame in ipairs(memory.stack or {}) do
        local key=tostring(frame.kind)..":"..tostring((frame.data or {}).questId or "")..":"..tostring(frame.stage)
        if not p.seen[key] and number(p.count)<64 then
            p.seen[key]=true;p.count=number(p.count)+1;advanced=true
        end
    end
    local context={state=state,memory=memory,observations=state.observations or {}}
    local q,log=journal(context)
    if q and number(q.questLogRevision)>number(p.questRevision) then
        p.questRevision=q.questLogRevision;advanced=true
    end
    local pose=position(context)
    if pose and not pose.estimated then
        local sameMap=p.pose and equal(p.pose.mapId or 0,pose.mapId or 0)
        if not sameMap or distance(p.pose,pose)>=1 then
            -- The first pose establishes the baseline for a displacement.
            activity=sameMap
            p.pose={mapId=pose.mapId or 0,x=number(pose.x),y=number(pose.y),z=number(pose.z)}
            advanced=true
        end
    end
    local last=state.last or {};local reply=last.response or {}
    if last.id~=p.arrival and last.method=="buddy-actions.travel_to" and not last.error
       and equal(reply.sessionId,state.body.sessionId) and equal(reply.selfGuid,state.body.selfGuid)
       and reply.reason=="exploration_within_distance" and not reply.motionUnconfirmed and not reply.moving
       and not reply.traveling and geometry(reply.position,(reply.position or {}).mapId) then
        p.arrival=last.id;advanced=true;activity=true
    end
    if advanced or now<number(p.since) then p.since=now end
    local reason,key=out.phase,nil
    if out.phase=="quest_child_deferred" then
        -- The just-popped child is still on its parent for one tick.
        -- Report its actual blocker, never an older sibling's cooldown.
        local parent=(memory.stack or {})[#(memory.stack or {})]
        local child=(parent or {}).child or {}
        if child.status=="blocked" then reason=child.reason end
    end
    if out.phase=="waiting_for_deferred_quests" then
        for id,row in pairs(memory.deferredQuests or {}) do
            if type(row.reason)=="string" and (not key or id<key) then key=id;reason=row.reason end
        end
    end
    p.blockedReason=type(reason)=="string" and #reason>0 and #reason<=128 and reason or "mission_waiting"
    -- A newly dispatched native travel RPC has its own bounded wait. Do not
    -- count its reservation as progress or inherit a sibling's expired clock.
    -- Planning and custody dispatches are fresh host operations, not stalled waits.
    -- Suppress only this dispatch tick; retain the original progress clock.
    local freshDispatch=out.action and (out.action.method=="buddy-actions.plan_route_leg"
        or out.action.method=="buddy-actions.acquire_interaction"
        or out.action.method=="buddy-actions.release_interaction")
    local travelWaiting=out.action and out.action.method=="buddy-actions.travel_to"
    for _,pending in ipairs(state.pending or {}) do
        if pending.method=="buddy-actions.travel_to" and pending.outcome=="pending"
           and number(pending.reservedAt)>0 and now>=number(pending.reservedAt)
           and now-number(pending.reservedAt)<40 then travelWaiting=true end
    end
    -- A host-validated resolution is a local transition, not a stalled wait.
    -- It does not renew the progress clock or establish a gameplay outcome.
    parent_progress(context,out,log,activity,partial)
    local parent=memory.parentProgress or {}
    if parent.status=="working" or parent.status=="routing" then p.since=now end
    -- Local discovery interrupts a member wait every ten seconds. Keep the
    -- real read status and check the same arrival again on its reply.
    local memberRead=(parent.status=="dispatch" and out.phase=="discovering_nearby_givers"
        or parent.status=="waiting" and out.phase=="nearby_givers_discovered")
        and waiting_for_member_turnin and waiting_for_member_turnin(state)
    -- A bounded party pause or a confirmed ongoing fight can outlast the
    -- watchdog. Do not report either as a fault or advance either clock.
    local me=(context.observations.world or {}).self or {}
    local top=(memory.stack or {})[#(memory.stack or {})] or {}
    local grace=number(top.departBy)-now
    local paused=out.phase=="waiting_for_member_at_giver" and top.kind=="travel"
           and (top.data or {}).mission and grace>0 and grace<=15
        or out.phase=="waiting_for_party_at_giver" and now<number(memory.partyPauseUntil)
           and number(memory.partyPauseUntil)-now<=120
        or out.phase=="waiting_for_member_turnin"
        or out.phase=="travel_waiting_for_safe_idle" and equal(me.guid,state.body.selfGuid)
           and me.present and me.aliveKnown and me.alive and me.unitFlagsKnown and flag(me.unitFlags,0x80000)
    memory.health=nil
    if paused and parent.status=="waiting" then
        parent.status="paused"
    elseif not memberRead and not out.done and not out.resolve and not freshDispatch and not travelWaiting and now-number(p.since)>=30 then
        memory.health={code="stalled",phase=p.blockedReason,since=now,noProgressSince=p.since}
    elseif parent.status=="stalled" then
        memory.health={code="stalled",scope="parent",phase=p.blockedReason,since=now,noProgressSince=parent.since}
    end
    return out
end
-- Optional params.holdMovementWhileBusy: while this body's runner has a task
-- on its stack (travel, objective, giver, hand-in) it holds a finite movement
-- owner, so native follow formation does not drag it away mid-route. Healing,
-- defense and explicit travel are unaffected (buddy-actions acquire_movement).
-- The hold is acquired and renewed only on a tick with no other call in
-- flight, released when the runner is idle, and expires natively if the
-- runner stops. A refused or unknown hold call is retired by observation.
local HOLD_LEASE_MS,HOLD_RENEW_MS=30000,15000
local HOLD_KINDS={travel=true,pickup=true,browse=true,hand_in=true,followup=true}
-- A completed travel child can leave the member at an interactable giver.
-- On the root tick between discovery, browse and hand-in, keep an existing
-- hold for the next decision only. Never acquire or renew one to bridge a gap.
local function local_handoff(context,hold,phase)
    local group=(context.observations.party or {}).group or {}
    if not hold.travelScope or hold.travelScope~=inquiry_scope(context.state)
       or equal(group.leaderGuid,context.state.body.selfGuid)
       or not auto_mode(context) or not leader_near(context) or not quiet(context,false) then return end
    local q,log=journal(context)
    if not q or q.actionInFlight then return end
    if phase=="nearby_givers_discovered" and current_discovery(context.state) and not hold.keptDiscovery then
        local _,ready=next_browse(context,q,log)
        if ready then hold.keptDiscovery=true;return true end
    elseif (phase=="giver_quest_list_read" or phase=="giver_turn_in_observed") and not hold.keptOffer then
        local index=next_auto_task(context,log)
        local entry=index and context.memory.autoTodo[index]
        if not entry or entry.kind~="hand_in" then return end
        local panel,offer=q.turnInOffer or {},q.offer or {}
        local proof=entry.list
        if phase=="giver_turn_in_observed" then
            if not equal(entry.data.questId,panel.questId) then return end
            proof={key=panel.npcGuid,scope=hold.travelScope}
        elseif not proof or not equal(proof.key,offer.npcGuid) or not equal(proof.revision,offer.revision) then return end
        if hold.travelGiver and not equal(hold.travelGiver,proof.key) then return end
        if inquiry_current(context,proof,giver(context,entry.data.npcEntry)) then
            -- Keep this evidence on the selected hand-in after the queue
            -- entry is popped. The ordinary scoped discovery, panel and
            -- claim checks still own every subsequent press.
            entry.data.localOffer=entry.data.localOffer or {scope=proof.scope,key=proof.key}
            hold.keptOffer=true;return true
        end
    end
end
local function hold_movement(state,out)
    local params=(state.goal or {}).params or {}
    if params.holdMovementWhileBusy~=true then return out end
    local memory=out.memory or state.memory or {}
    out.memory=memory
    local hold=memory.movementHold or {frame={}}
    memory.movementHold=hold
    if out.resolve or #(state.pending or {})>0 then return out end
    local a=(state.observations or {}).actions or {}
    if not equal(a.sessionId,state.body.sessionId) or not equal(a.selfGuid,state.body.selfGuid) then return out end
    local owner=a.movementOwner or {}
    local ours=owner.active==true and owner.owner==HOLD_OWNER and hold.token~=nil
        and (not hold.revision or equal(owner.revision,hold.revision))
    -- Busy means one of this runner's own giver or travel tasks is on top. A
    -- composed task that only waits (a member's objective in not_party_leader)
    -- is not, so the member keeps following.
    local stack=memory.stack or {}
    local top=stack[#stack]
    -- A leader returning to its active hunt has no follower drift to hold.
    -- Taking a hold would mask its own idle report as waiting_for_body.
    -- An out-of-sight member yields to normal following on reacquisition.
    -- A hold would invalidate the next idle check before its first leg.
    local reentry=top and top.kind=="travel" and (top.data.beacon or (top.data.mission or {}).reentry)
    local busy=#stack>1 and HOLD_KINDS[top.kind]==true and not reentry and not out.done
    local context={state=state,memory=memory,observations=state.observations or {}}
    local renew=not ours or number(owner.remainingMs)<HOLD_RENEW_MS
    if out.action then
        -- A route plan is a pure read planned from the current pose. Without a
        -- hold, drop this undispatched read and hold first; travel plans again.
        if not busy or out.action.method~="buddy-actions.plan_route_leg" then return out end
        -- Leave room for the four decisions through settlement on slower
        -- climbs. One refresh per proposal, even across a journal reload.
        local floor=top.kind=="travel" and top.climb and top.landing
        if floor and number(owner.remainingMs)<22000 then renew=true end
        if not renew then return out end
        for _,frame in ipairs(memory.stack or {}) do
            if frame.waiting and frame.waiting.id==out.action.id then frame.waiting=nil end
        end
        if floor or top.data.memberStep then
            if top.floorHoldRequested then
                local reason=floor and "floor_movement_hold_unavailable" or "member_step_hold_unavailable"
                travel_blocked(context,reason)
                return tasks.await(context,reason)
            end
            top.floorHoldRequested=true
        end
    end
    for _,frame in ipairs(memory.stack or {}) do if frame.waiting then return out end end
    -- The verified final landing, still in the member's travel child, is
    -- the last idle tick before discovery, offer and hand-in calls. Renew
    -- our token or acquire a fresh one if it expired at this landing.
    local trip=stack[3]
    local landing=(ours or not owner.active) and #stack==3 and stack[2].kind=="browse" and trip.kind=="travel"
        and out.phase=="travel_leg_arrived"
        and not equal(((context.observations.party or {}).group or {}).leaderGuid,state.body.selfGuid)
        and quiet(context,false) and distance(position(context),trip.data)<=3
        and ((trip.climb and trip.climb.direct and climb_current(context,trip))
          or (not trip.climb and trip.legs==1 and trip.localScope and trip.localScope==climb_scope(context,trip)))
    if busy and (renew or landing) then
        if not ours then
            hold.travelScope=#stack==2 and stack[2].kind=="travel" and inquiry_scope(state) or nil
            hold.travelGiver=nil
            hold.keptDiscovery=nil;hold.keptOffer=nil
        end
        if landing then
            hold.travelScope=inquiry_scope(state)
            hold.travelGiver=stack[2].data.guid
        end
        hold.call="acquire"
        local _,wait=tasks.call(context,hold.frame,"buddy-actions.acquire_movement",{sessionId=state.body.sessionId,
            selfGuid=state.body.selfGuid,owner=HOLD_OWNER,token=ours and hold.token or nil,leaseMs=HOLD_LEASE_MS},"holding_movement_for_own_task")
        return wait
    end
    if not busy and ours then
        if #stack==1 and not out.done and local_handoff(context,hold,out.phase) then return out end
        hold.call="release"
        local _,wait=tasks.call(context,hold.frame,"buddy-actions.release_movement",{sessionId=state.body.sessionId,
            selfGuid=state.body.selfGuid,owner=HOLD_OWNER,token=hold.token},"releasing_movement_hold")
        return wait
    end
    return out
end
-- Consume our own hold call's reply or retire its refusal before anything else.
local function hold_reply(state)
    local memory=state.memory or {}
    local hold=memory.movementHold
    if not hold or not hold.frame or not hold.frame.waiting then return nil end
    local f=hold.frame
    local context={state=state,memory=memory,observations=state.observations or {}}
    for _,row in ipairs(state.pending or {}) do
        if row.id==f.waiting.id then
            local a=context.observations.actions or {}
            local owner=a.movementOwner or {}
            if not equal(a.sessionId,state.body.sessionId) then return {memory=memory,phase="movement_hold_waiting_for_body",done=false} end
            -- Whatever happened, the observed owner decides: ours only with a token we hold.
            if not (owner.active==true and owner.owner==HOLD_OWNER) then hold.token=nil;hold.revision=nil end
            hold.call=nil
            return tasks.resolve(context,f,"actions","sessionId",a.sessionId,"movement_hold_outcome_observed")
        end
    end
    local last=state.last
    if not last or last.id~=f.waiting.id then return nil end
    local reply,wait=tasks.call(context,f,f.waiting.method,{})
    if wait then return nil end
    if hold.call=="acquire" and type(reply.token)=="string" and reply.token~="" then
        local grant=(reply.state or {}).movementOwner or {}
        hold.token=reply.token
        hold.revision=grant.active and grant.owner==HOLD_OWNER and grant.revision or nil
    elseif hold.call=="release" then hold.token=nil;hold.revision=nil end
    hold.call=nil
    return nil
end
policy.decide=function(state) return progress(state,decide(state)) end
local undecorated=policy.decide
policy.decide=function(state)
    local resolved=hold_reply(state)
    if resolved then return resolved end
    return hold_movement(state,undecorated(state))
end
return policy
