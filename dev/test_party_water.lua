-- Run from the repository root with Lua 5.1, passing the stock output of
-- dev/encounter-bundle. Two unrelated Lua environments exchange only the
-- party message observed on their own side. No client or external driver.
local load_bundle=assert(loadfile(assert(arg[1],"stock encounter bundle required")))
local entry,item=2136,"4611686018427387905"
local function copy(t)
    if type(t)~="table" then return t end
    local out={}
    for key,v in pairs(t) do out[key]=copy(v) end
    return out
end
local function load_session(b)
    local env=setmetatable({byte_at=string.byte,encounter_intent={partyWater=b.config}},{__index=_G})
    if b.decline then
        local file=assert(io.open(arg[1],"r"))
        local text=file:read("*a")
        file:close()
        local edited,count=text:gsub("local accept_trades = true","local accept_trades = false",1)
        assert(count==1)
        return setfenv(assert(loadstring(edited)),env)()
    end
    return setfenv(load_bundle,env)()
end
local function player(id)
    return {guid=id,present=true,aliveKnown=true,alive=true,classKnown=true,classId=id=="6" and 8 or 5,
        mapKnown=true,mapId=429,positionKnown=true,positionAgeKnown=true,positionRevision="19",x=id=="6" and 0 or 2,y=1,z=1,
        movementKnown=true,moving=false,combatKnown=true,inCombat=false,healthKnown=true,health=100,maxHealth=100,
        levelKnown=true,level=30,powerKnown=true,powerType=0,power=1500,maxPower=1500}
end
local function body(id,other)
    local sid,visit="local-"..id,id=="6" and "7" or "81"
    local b={id=id,sid=sid,visit=visit,other=other,serial=0,actions=0,now=1000,config={peerGuid=other,itemEntry=entry,maxCount=20}}
    b.o={sessionId=sid,selfGuid=id,visitId=visit,worldObservationRevision="13",mapId=429,meleeKnown=true,
        hostRequested=true,hostOwned=true,spellbookKnown=true,spellbookRevision="3",navigation={},interaction={},engagement={},
        players={["6"]=player("6"),["42"]=player("42")},targets={},spells={},party={messages={},
        group={known=true,inGroup=true,leaderGuid="6",groupGuid="900",members={{guid=id,self=true,online=true},{guid=other,online=true}}}}}
    b.inv={sessionId=sid,selfGuid=id,worldVisitRevision=visit,inventoryKnown=true,inventoryRevision="10",inventoryBags={},
        manaDrinkCount=0,gearContext={templates={}}}
    for k=0,4 do
        local slots={}
        if k==0 then for j=0,15 do slots[j+1]={bag=0,slot=j,itemGuid="0",entry=0,stackCount=0} end end
        b.inv.inventoryBags[k+1]={bag=k,slotKnown=true,contentsKnown=true,slotCount=#slots,slots=slots}
    end
    b.book={sessionId=sid,selfGuid=id,spellbookKnown=true,spellbookRevision="3",spells={}}
    if id=="6" then
        b.book.spells={{spellId=5504,metadataKnown=true,rank=1,familyId=5504,createdItemEntry=5350},
            {spellId=5506,metadataKnown=true,rank=3,familyId=5504,createdItemEntry=entry,flatCost=150}}
    end
    b.trade={sessionId=sid,phase="IDLE",revision="0",partnerGuid="0",waterGiftArmed=false,completedTrades="0",giftTransportWrites="0",
        backpackKnown=true,backpackRevision="12",ownRequestedItems={},partnerItems={},ownRequestedCopper=0,partnerCopper=0}
    b.policy=load_session(b)
    return b
end
local function reload(b)
    local state=copy(b.policy.export_state())
    state.session_id=b.sid
    b.policy=load_session(b)
    assert(b.policy.import_state(state))
end
local function event(b,kind,value,receipt)
    b.serial=b.serial+1
    local e={kind=kind,value=copy(value),receipt=copy(receipt),sequence=tostring(b.serial),session_id=b.sid,clock=b.clock}
    assert(b.policy.on_event(e),kind)
    return e.sequence
end
local function tick(b,want)
    b.now=b.now+300
    b.clock={monotonicMs=b.now,unixMs=1797520000000+b.now}
    local seq={inventory=event(b,"inventory_observation",b.inv)}
    if b.id=="6" and b.book then seq.toolkit=event(b,"toolkit_observation",b.book) end
    seq.encounter=event(b,"encounter_observation",b.o)
    local d=b.policy.decide({clock=b.clock,session_id=b.sid,pending={},pending_active=0,cursor=seq.encounter,
        input={kind="encounter",observationSequence=seq.encounter,observationSequences=seq}})
    local a=d.action
    b.view=d.partyWater or {}
    assert((a and a.capability or nil)==want,("body %s at %s expected %s, got %s [%s %s %s]"):format(b.id,b.now,tostring(want),
        tostring(a and a.capability),tostring(b.view.phase),tostring(d.phase),tostring(d.decideCadence.reason)))
    if a then
        b.actions=b.actions+1
        assert(a.sessionId==b.sid and a.selfGuid==b.id and a.visitId==b.visit and a.expectedGroupGuid=="900")
        assert(a.observationSequence==seq.encounter and d.actionRequestId)
        b.last={capability=want,id=tostring(b.actions),label=d.actionRequestId}
    end
    return a
end
local function receipt(b,outcome,p,effect)
    local q=b.last
    p=p or {}
    p.capability=q.capability
    if not effect then p.policy_request_id=q.label end
    event(b,"action_result",{}, {session_id=b.sid,action_id=q.id,outcome=outcome,payload=p})
end
local function status(b)
    tick(b,"water_gift_status")
    receipt(b,"confirmed",{trade=b.trade,transport_written=false})
end
local function message(b,to,kind)
    local a=tick(b,"send_party_message")
    local fields={}
    for word in a.body:gmatch("[^|]+") do fields[#fields+1]=word end
    assert(#a.body<=200 and #fields==8 and fields[1]=="water1" and fields[2]==kind and fields[4]==to.id)
    receipt(b,"settled_unverified",{transport_written=true})
    local list=to.o.party.messages
    list[#list+1]={senderGuid=b.id,body=a.body,fields=fields,sequence=tostring(#list+1),ageMs=10}
    return list[#list]
end
local function bags(b,count,revision)
    b.inv.manaDrinkCount=count
    b.inv.inventoryRevision=revision
    b.inv.inventoryBags[1].slots[1]={bag=0,slot=0,itemGuid=count>0 and item or "0",entry=count>0 and entry or 0,
        stackCount=count,metadataKnown=count>0}
    if count>0 then b.inv.gearContext.templates[tostring(entry)]={available=true,itemId=entry,requiredLevel=15} end
end
local function need(late)
    local m,r=body("6","42"),body("42","6")
    if not late then tick(m) end
    status(r)
    return m,r,message(r,m,"need")
end
local function begin(late)
    local m,r=need(late)
    message(m,r,"challenge")
    message(r,m,"confirm")
    return m,r
end
local function create(m)
    status(m)
    local a=tick(m,"create_item")
    assert(a.targetGuid=="6" and a.spellId==5506)
    receipt(m,"transport_accepted",{transport_written=true,spell_id=5506,target_guid="6"})
end
local function offer()
    local m,r=begin(true)
    create(m)
    reload(m)
    tick(m)
    receipt(m,"confirmed",{spell_id=5506,target_guid="6",server_cast_go=true,effect_observed=true},true)
    tick(m) -- still no new inventory
    bags(m,8,"11")
    m.trade.backpackRevision="13"
    status(m)
    local msg=message(m,r,"offer")
    assert(msg.fields[8]=="8")
    return m,r,msg
end
local function arm(r)
    status(r)
    local a=tick(r,"water_gift")
    assert(not a.expectedItemGuid and a.partnerGuid=="6" and a.itemEntry==entry and a.itemCount==8 and a.revision=="0")
    r.trade.giftRequestRevision="0"
    r.trade.revision,r.trade.partnerGuid,r.trade.waterGiftArmed,r.trade.reason="1","6",true,"waiting_for_water_gift_invitation"
    receipt(r,"settled_unverified",{transport_written=false,trade=r.trade})
    assert(not r.view.serverComplete and not r.view.inventoryConfirmed)
    status(r)
end
local function ready()
    local m,r=offer()
    arm(r)
    return m,r,message(r,m,"ready")
end
local function initiate()
    local m,r=ready()
    status(m)
    local a=tick(m,"water_gift")
    assert(a.partnerGuid=="42" and a.itemEntry==entry and a.itemCount==8 and a.expectedItemGuid==item)
    assert(a.backpackRevision=="13" and a.backpackSlot==0 and not a.sourceBag)
    m.trade.giftRequestRevision="0"
    m.trade.revision,m.trade.phase,m.trade.giftTransportWrites,m.trade.partnerGuid="1","REQUESTED","1","42"
    receipt(m,"settled_unverified",{transport_written=true,trade=m.trade})
    return m,r
end
local function server(b)
    local t=b.trade
    t.revision,t.phase,t.waterGiftArmed,t.reason="7","COMPLETE",false,"server_confirmed_trade_complete"
    t.completedTrades,t.giftTransportWrites,t.lastServerStatus="1",b.id=="6" and "3" or "2",8
    local terms=b.id=="6" and t.ownRequestedItems or t.partnerItems
    terms[1]={slot=0,itemGuid=item,entry=entry,count=8,metadataKnown=true}
end
local function success()
    local m,r=initiate()
    for _,b in ipairs({m,r}) do
        b.o.interaction.owner="trade"
        status(b)
        tick(b)
        assert(not b.view.serverComplete)
        server(b)
        b.o.interaction.owner=""
        b.now=b.now+1000
        status(b)
        tick(b)
        assert(b.view.serverComplete and not b.view.inventoryConfirmed)
        bags(b,b==m and 0 or 8,"12")
        b.now=b.now+1000
        status(b)
        tick(b)
        assert(b.view.inventoryConfirmed and b.view.phase=="complete")
        reload(b)
        tick(b)
        assert(b.view.phase=="complete")
    end
end
success()
print("PASS two separate Lua sessions, one conjure and exact handoff through realm status and both bag deltas")

-- An old or forged message, including a body that names the approved sender,
-- cannot spend the mage's cast or authorize a local reservation.
for _,mode in ipairs({"sender","age","group","entry","address","replay","offline","moving","distance","combat","owner","inventory"}) do
    local m,_,msg=need()
    if mode=="sender" then msg.senderGuid="99"
    elseif mode=="age" then msg.ageMs=5000
    elseif mode=="group" then msg.fields[3]="901"
    elseif mode=="entry" then msg.fields[5]="1"
    elseif mode=="address" then msg.fields[4]="42"
    elseif mode=="replay" then msg.sequence="0"
    elseif mode=="offline" then m.o.party.group.members[2].online=false
    elseif mode=="moving" then m.o.players["42"].moving=true
    elseif mode=="distance" then m.o.players["42"].x=11
    elseif mode=="combat" then m.o.players["42"].inCombat=true
    elseif mode=="owner" then m.o.interaction.owner="recovery"
    elseif mode=="inventory" then m.inv.worldVisitRevision="8" end
    tick(m)
    assert(m.actions==0,mode)
end
do
    local m=begin()
    status(m)
    m.book=nil
    tick(m)
    m.now=m.now+61000
    tick(m)
    assert(m.view.phase=="expired")
end
do
    local m=begin()
    status(m)
    m.book.spellbookRevision="4"
    tick(m)
    m.book.spellbookRevision="3"
    m.o.players["6"].power=1
    tick(m)
end
do
    local m=begin()
    create(m)
    receipt(m,"unknown",{spell_id=5506,target_guid="6"},true)
    bags(m,8,"11")
    reload(m)
    tick(m)
    assert(m.view.phase=="unknown" and m.view.pendingRequest)
end
do
    local m=begin()
    create(m)
    event(m,"action_result",{}, {action_id="999",outcome="confirmed",payload={capability="create_item",spell_id=5506,
        target_guid="6",server_cast_go=true,effect_observed=true}})
    bags(m,8,"11")
    tick(m)
    assert(m.view.phase=="pending" and m.view.pendingRequest)
    m.now=m.now+61000
    tick(m)
    assert(m.view.phase=="receipt_unresolved" and m.view.pendingRequest)
end
do
    local m,r=offer()
    status(r)
    tick(r,"water_gift")
    receipt(r,"unknown",{reconciliationRequired=true})
    reload(r)
    tick(r)
    tick(m)
    assert(r.view.phase=="unknown" and m.view.phase=="await_ready")
end
do
    local m,r=offer()
    status(r)
    tick(r,"water_gift")
    r.trade.giftRequestRevision="0"
    r.trade.revision,r.trade.partnerGuid,r.trade.waterGiftArmed,r.trade.reason="1","6",true,"waiting_for_water_gift_invitation"
    receipt(r,"settled_unverified",{transport_written=false,trade=r.trade})
    r.trade.revision,r.trade.waterGiftArmed="2",false
    status(r)
    tick(r)
    tick(m)
    assert(r.view.phase=="arm_changed" and m.view.phase=="await_ready")
end
for _,mode in ipairs({"quantity","nonce","stale","source","visit","party","expired"}) do
    local m,r,msg=ready()
    if mode=="quantity" then msg.fields[8]="7"
    elseif mode=="nonce" then msg.fields[7]="999"
    elseif mode=="stale" then msg.ageMs=5000
    elseif mode=="visit" then m.o.visitId="8"
    elseif mode=="party" then m.o.party.group.groupGuid="901"
    elseif mode=="source" then
        status(m)
        m.inv.inventoryBags[1].slots[1].itemGuid="4611686018427387906"
    elseif mode=="expired" then status(m);m.now=m.now+5000 end
    tick(m)
    tick(m)
    assert(not m.view.inventoryConfirmed and (m.view.phase=="binding_changed" or m.view.phase=="await_ready" or
        m.view.phase=="source_changed" or m.view.phase=="ready_expired"),mode)
end
for _,mode in ipairs({"terms","writes","status","completion","uncertain","copper"}) do
    local m,r=initiate()
    server(m)
    bags(m,0,"12")
    if mode=="terms" then m.trade.ownRequestedItems[1].count=7
    elseif mode=="writes" then m.trade.giftTransportWrites="0"
    elseif mode=="status" then m.trade.lastServerStatus=2
    elseif mode=="completion" then m.trade.completedTrades="0"
    elseif mode=="uncertain" then m.trade.phase="GIFT_UNCONFIRMED"
    elseif mode=="copper" then m.trade.ownRequestedCopper=1 end
    status(m)
    reload(m)
    tick(m)
    assert(not m.view.inventoryConfirmed and (m.view.phase=="terms_unverified" or m.view.phase=="unknown"),mode)
end
do
    local m,r=ready()
    status(m)
    tick(m,"water_gift")
    receipt(m,"unknown",{reconciliationRequired=true})
    reload(m)
    tick(m)
    m.now=m.now+61000
    tick(m)
    assert(m.view.phase=="unknown" and m.view.pendingRequest)
end
print("PASS identity, stale signals, missing toolkit, lease, pending, UNKNOWN, changed terms, source and completion failures")
do
    local mage,receiver=need(true)
    local challenge=message(mage,receiver,"challenge")
    challenge.fields[6]="1"
    tick(receiver)
    tick(mage)
    assert(mage.view.phase=="await_confirmation" and receiver.view.phase=="await_challenge")
end
do
    local mage,_,old=need(true)
    old.ageMs=60000
    tick(mage)
    assert(mage.view.phase=="listen" and mage.actions==0)
end
for _,mode in ipairs({"stock","identity","consent","optional count","out of space","stale offer"}) do
    local m,r,msg=offer()
    if mode=="stock" then bags(r,1,"11")
    elseif mode=="identity" then r.o.players["6"].guid="99"
    elseif mode=="consent" then r.decline=true;reload(r)
    elseif mode=="optional count" then r.inv.manaDrinkCount=nil
    elseif mode=="out of space" then
        for i,row in ipairs(r.inv.inventoryBags[1].slots) do
            row.itemGuid,row.entry,row.stackCount,row.metadataKnown=tostring(i),99,1,true
        end
    elseif mode=="stale offer" then msg.ageMs=4100 end
    tick(r)
    assert(not r.view.inventoryConfirmed and not r.view.pendingRequest,mode)
    if mode=="consent" then assert(r.view.phase=="consent_withdrawn") end
    tick(m)
    assert(m.view.phase=="await_ready")
end
do
    local m=ready()
    status(m)
    m.inv.inventoryBags[1].slots[2]={bag=0,slot=1,itemGuid="4611686018427387907",entry=entry,stackCount=3,metadataKnown=true}
    tick(m)
    assert(m.view.phase=="source_changed")
end
do
    local m,r=initiate()
    for _,b in ipairs({m,r}) do
        server(b)
        -- All terms, counters and inventory could fit a second trade with
        -- the same person. Its originating request revision does not.
        b.trade.giftRequestRevision="4"
        bags(b,b==m and 0 or 8,"12")
        status(b)
        tick(b)
        assert(b.view.phase=="gift_interrupted" and not b.view.serverComplete)
    end
end
print("PASS reversed startup, fresh challenge, declined consent, changed stocks and later same-peer trade")
do
    local m,r=begin()
    bags(m,8,"20")
    local pack=m.inv.inventoryBags[1]
    local bag=m.inv.inventoryBags[2]
    bag.slotCount,bag.slots[1]=1,pack.slots[1]
    bag.slots[1].bag=1
    pack.slots[1]={itemGuid="0",entry=0,stackCount=0} -- default bag and slot zero
    status(m)
    message(m,r,"offer")
    arm(r)
    message(r,m,"ready")
    status(m)
    local a=tick(m,"water_gift")
    assert(a.expectedItemGuid==item and a.inventoryRevision=="20" and a.sourceBag==1 and a.sourceSlot==0)
    assert(not a.backpackRevision and not a.backpackSlot)
end
do
    local m,r=need(true)
    tick(m,"send_party_message")
    receipt(m,"settled_unverified",{reconciliationRequired=true})
    reload(m)
    tick(m)
    assert(m.view.phase=="unknown" and m.actions==1)
    tick(r)
end
print("PASS existing water in a carried bag, no extra cast, no replay of uncertain signal")
do
    local m=ready()
    status(m)
    tick(m,"water_gift")
    receipt(m,"not_dispatched",{transport_written=false,leaseOutcomeUnknown=true})
    reload(m)
    tick(m)
    local last=m.policy.export_state().data.encounter.partyWater.last
    assert(m.view.phase=="not_dispatched" and last.leaseOutcomeUnknown and last.transportWritten==false)
end
do
    local m=ready()
    status(m)
    tick(m,"water_gift")
    receipt(m,"unknown",{reconciliationRequired=true,transport_written=true})
    reload(m)
    tick(m)
    assert(m.view.phase=="unknown" and m.policy.export_state().data.encounter.partyWater.pending.transportWritten==true)
end
do
    local m=initiate()
    m.trade.reason,m.trade.giftUnconfirmed="server_closed_or_rejected_trade",true
    status(m)
    tick(m)
    assert(m.view.phase=="unknown" and not m.view.inventoryConfirmed)
end
print("PASS late close, confirmed initiation with uncertain window and separate lease uncertainty after reload")
