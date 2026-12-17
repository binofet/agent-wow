-- Public party-mana policy. The existing worker supplies observations and
-- invokes the selected installed primitive; it does not choose water or peers.
local M={stock_minimum=5,peer_reorder_threshold=12,poll_ms=4000,trade_stuck_ms=60000,trade_yards=10,
    water_family=5504,conjure_stale_ms=30000,metadata_wait_ms=60000,recipient_priority={},loot_yards=12,cleanup_cooldown_ms=30000,cleanup_recheck_ms=5000}
local function n(v) return tonumber(v) or 0 end
local function id(v)
    if type(v)=='string' then return v end
    if type(v)=='number' and v>=0 and v<=9007199254740991 then return tostring(v) end
    return ''
end
local function counter(v)
    local s=id(v)
    if #s<1 or #s>20 or (#s>1 and byte_at(s,1)==48) then return nil end
    for i=1,#s do local b=byte_at(s,i);if b<48 or b>57 then return nil end end
    if #s==20 and s>'18446744073709551615' then return nil end
    return s
end
local function after(a,b)
    a,b=id(a),id(b)
    return #a>#b or (#a==#b and a>b)
end
local function body(p,guid)
    return type(p)=='table' and id(p.guid)==id(guid) and p.present==true
        and p.aliveKnown==true and p.alive==true and p.unitFlagsKnown==true
        and math.floor(n(p.unitFlags)/524288)%2==0
end
local function current(v,guid)
    local a=v and v.actions or {};local sid=a.sessionId
    return sid and id(a.selfGuid)==id(guid) and (v.trade or {}).sessionId==sid
        and (v.inventory or {}).sessionId==sid and (v.party or {}).sessionId==sid
end
-- The trade service is free for a gift or a junk cleanup.
local function trade_free(v)
    local t=v.trade
    local function unresolved(receipt)
        local phase=(receipt or {}).status
        return phase=='AWAITING_SERVER_SLOT_UPDATE' or phase=='TRANSPORT_UNCONFIRMED_NO_RETRY' or phase=='UNCONFIRMED_NO_RETRY'
    end
    if unresolved(t.lastJunkDisposal) then return false end
    for _,receipt in ipairs(t.junkOperations or {}) do if unresolved(receipt) then return false end end
    return (t.phase=='IDLE' or t.phase=='COMPLETE') and not t.waterGiftArmed
end
-- The body is free to act (conjure) apart from its trade service.
local function body_free(v,guid)
    if not current(v,guid) then return false end
    local a=v.actions
    return not v.mana_rest_active
        and not (v.inventory.active or v.inventory.closing) and n(((v.world or {}).self or {}).channelSpellId)==0
        and not(a.moving or a.motionUnconfirmed or a.traveling or a.castPending or (a.interactionOwner and a.interactionOwner~='')
            or a.autoAttacking or a.autoAttackRequested or a.autoAttackUnconfirmed)
end
local function free(v,guid)
    return body_free(v,guid) and trade_free(v)
end
local function group(v,guid,owner)
    if not current(v,guid) then return nil end
    local g=v.party.group or {};local own,leader=false,false
    if g.known~=true or g.inGroup~=true then return nil end
    for _,p in ipairs(g.members or {}) do
        if id(p.guid)==id(guid) and p.self==true and p.online==true then own=true end
        if id(p.guid)==id(owner) and p.online==true then leader=true end
    end
    if own and leader and n(g.groupGuid)>0 then return id(g.groupGuid) end
end
local function position(v)
    local p=(v.actions or {}).position
    if p then return {positionKnown=p.known,mapKnown=p.mapKnown,mapId=p.mapId,x=p.x,y=p.y,z=p.z} end
    return (v.world or {}).self or {}
end
local function nearby(v,guid)
    for _,p in ipairs((v.world or {}).nearbyPlayers or {}) do
        if id(p.guid)==id(guid) and p.present==true then return p end
    end
    return {}
end
local function near(a,b)
    if not(a.positionKnown and b.positionKnown and a.mapKnown and b.mapKnown)
        or n(a.mapId)~=n(b.mapId) then return false end
    local x,y,z=n(a.x)-n(b.x),n(a.y)-n(b.y),n(a.z)-n(b.z)
    return x*x+y*y+z*z<=M.trade_yards*M.trade_yards
end
local function count(v,guid)
    local inv=v.inventory or {}
    if current(v,guid) and id(inv.selfGuid)==id(guid) and inv.inventoryKnown==true
        and inv.manaDrinkCount~=nil then return n(inv.manaDrinkCount) end
end
local function slots(v)
    if (v.inventory or {}).inventoryKnown~=true or #(v.inventory.inventoryBags or {})~=5 then return nil end
    local out={};local bags={}
    for _,bag in ipairs((v.inventory or {}).inventoryBags or {}) do
        local key=id(n(bag.bag));local seen={}
        if bags[key] or n(bag.bag)>4 or bag.slotKnown~=true or bag.contentsKnown~=true
            or n(bag.slotCount)>36 or n(bag.slotCount)~=#(bag.slots or {}) then return nil end
        bags[key]=true
        for _,slot in ipairs(bag.slots or {}) do
            local index=id(n(slot.slot))
            if n(slot.bag)~=n(bag.bag) or n(slot.slot)>=n(bag.slotCount) or seen[index]
                or n(slot.itemGuid)~=0 and (slot.metadataKnown~=true or n(slot.entry)==0 or n(slot.stackCount)==0) then return nil end
            seen[index]=true;out[#out+1]=slot
        end
    end
    return out
end
local function quest_safe(v,entry)
    local w,j=v.world or {},v.journal or {}
    if w.selfQuestLogKnown~=true or not after(w.selfQuestLogRevision,'0')
        or j.sessionId~=v.actions.sessionId or id(j.questLogRevision)~=id(w.selfQuestLogRevision) then return false end
    if #(w.selfQuestLog or {})~=25 then return false end
    local active={};local covered={};local seen={}
    for _,row in ipairs(w.selfQuestLog) do
        local slot=n(row.slot);local key=id(slot)
        if slot<0 or slot>24 or slot%1~=0 or seen[key] then return false end
        seen[key]=true
        if n(row.questId)>0 then
            local quest=id(row.questId)
            if active[quest]~=nil then return false end
            active[quest]=slot
        end
    end
    for _,row in ipairs(j.entries or {}) do
        local key=id(row.questId)
        if active[key]==nil or covered[key] or active[key]~=n(row.slot) or row.logStateKnown~=true
            or row.templateKnown~=true or row.itemProtectionKnown~=true or row.failure and row.failure~='' then return false end
        covered[key]=true
        for _,target in ipairs(row.targets or {}) do
            if (target.kind=='ITEM' or target.kind=='SOURCE_ITEM') and n(target.targetId)==entry then return false end
        end
    end
    for key in pairs(active) do if not covered[key] then return false end end
    return true
end
local function max_stack(meta)
    local raw=(meta.rawTemplateFacts or {}).maxStackCount
    if raw==nil then return nil end -- Older eight-field metadata did not observe this value.
    raw=n(raw);if raw>=2147483648 then raw=raw-4294967296 end
    if raw<=0 or raw==2147483647 then return 2147483646 end
    return raw
end
local function capacity(rows,entry,meta,want)
    if not rows then return 0 end
    for _,slot in ipairs(rows) do if n(slot.itemGuid)==0 then return want end end
    local maximum=max_stack(meta);if not maximum then return 0 end
    local room=0
    for _,slot in ipairs(rows) do
        if n(slot.entry)==entry and slot.metadataKnown and n(slot.stackCount)>0 then
            room=room+math.max(0,maximum-n(slot.stackCount))
        end
    end
    return room
end
-- The second result is the highest learned rank whose created item's template
-- the host has not answered yet, with its spell and entry. The item lookup answers a few entries a
-- second, so a freshly started client knows its low ranks first; conjuring
-- then would make a lower water than the mage knows (DMW 15 Dec: rank 4 at
-- full mana right after a restart, and that water was then given and drunk).
local function ranks(v,metadata)
    local toolkit=v.spell_toolkit or {};local out={};local unresolved={rank=0}
    if toolkit.sessionId~=v.actions.sessionId or id(toolkit.selfGuid)~=id(v.actions.selfGuid)
        or toolkit.spellbookKnown~=true then return out,unresolved end
    for _,spell in ipairs(toolkit.spells or {}) do
        local entry=n(spell.createdItemEntry);local meta=metadata[id(entry)]
        if n(spell.familyId)==M.water_family and entry>0 and not (meta and (meta.available==true
            or meta.pending~=true and meta.reason=='server_item_unavailable')) then
            if n(spell.rank)>unresolved.rank then unresolved={rank=n(spell.rank),spellId=n(spell.spellId),entry=entry} end
        end
        if n(spell.familyId)==M.water_family and entry>0 and meta and meta.available==true then
            local candidate={rank=n(spell.rank),spellId=n(spell.spellId),requiredLevel=n(meta.requiredLevel),meta=meta,spell=spell}
            local old=out[entry]
            if not old or candidate.rank>old.rank or candidate.rank==old.rank and candidate.spellId>old.spellId then out[entry]=candidate end
        end
    end
    return out,unresolved
end
-- The best water a player can use: the highest compatible rank.
local function best_entry(usable)
    local entry,best
    for key,rank in pairs(usable) do
        if not best or rank.rank>best.rank or rank.rank==best.rank and rank.spellId>best.spellId then entry,best=key,rank end
    end
    return entry,best
end
-- Stock that counts toward supply is the player's best water. Lower conjured
-- ranks still in the bags are not subtracted from the host's drink count
-- unless every bag slot is observed; they are drunk after the best water, but
-- they never stop the mage from replacing them with it.
local function best_count(v,guid,all,entry)
    local total=count(v,guid);if total==nil or not entry then return total end
    local lower=0
    for _,slot in ipairs(slots(v) or {}) do
        local e=n(slot.entry)
        if e~=entry and all[e] and slot.metadataKnown==true then lower=lower+n(slot.stackCount) end
    end
    return math.max(0,total-lower)
end
local function affordable(rank,player)
    local spell=rank.spell;local base=n(player.maxPower)
    if player.baseManaKnown==true and n(player.baseMana)>0 then base=n(player.baseMana) end
    local cost=n(spell.flatCost)+n((spell.mechanics or {}).costPerLevel)*n(player.level)
        +math.ceil(base*n(spell.manaPercent)/100)
    return player.powerKnown==true and n(player.powerType)==n(spell.powerType) and n(player.power)>=cost
end
local function compatible(all,p)
    local out={};if p.levelKnown~=true then return out end
    for entry,rank in pairs(all) do if rank.requiredLevel<=n(p.level) then out[entry]=rank end end
    return out
end
local function gift_spare(stock,peer_count)
    return peer_count==0 and stock or stock-M.stock_minimum
end
local function select_stack(v,usable,spare,fits,excluded)
    local world=v.world or {};local choices={}
    local function add(item,source)
        local entry,amount=n(item.entry),n(item.stackCount);local rank=usable[entry]
        if rank and not (excluded or {})[id(item.itemGuid)] and item.metadataKnown==true and math.floor(n(item.itemGuid)/281474976710656)==16384
            and amount>0 and amount<=spare and fits(entry,rank.meta,amount) then
            choices[#choices+1]={item=item,source=source,rank=rank.rank,count=amount,entry=entry}
        end
    end
    if world.backpackKnown and n(world.backpackRevision)>0 then
        for _,item in ipairs(world.backpack or {}) do
            add(item,{backpackRevision=id(world.backpackRevision),backpackSlot=n(item.slot)})
        end
    end
    if world.inventoryKnown and n(world.inventoryRevision)>0 then
        for _,bag in ipairs(world.inventoryBags or {}) do
            if n(bag.bag)>0 and bag.contentsKnown then
                for _,item in ipairs(bag.slots or {}) do add(item,{inventoryRevision=id(world.inventoryRevision),sourceBag=n(bag.bag),sourceSlot=n(item.slot)}) end
            end
        end
    end
    local best
    for _,c in ipairs(choices) do
        if not best or c.rank>best.rank or c.rank==best.rank and c.count>best.count then best=c end
    end
    return best
end
local function carried(v,usable,spare,destination,excluded)
    return select_stack(v,usable,spare,function(entry,meta,amount)
        return capacity(destination,entry,meta,amount)>=amount
    end,excluded)
end
local function exact_gift_items(trade,p,donor)
    local rows,copper=trade.partnerItems,trade.partnerCopper
    if donor then rows,copper=trade.ownRequestedItems,trade.ownRequestedCopper end
    rows=rows or {}
    local item=rows[1] or {}
    return #rows==1 and item.metadataKnown==true and (not donor or id(item.itemGuid)==p.itemGuid)
        and n(item.entry)==p.entry and n(item.count)==p.count
        and n(copper)==0
end
local function waiting_arm(t)
    return (t.partnerGuid==nil or id(t.partnerGuid)=='0') and t.phase=='IDLE'
        and t.waterGiftArmed==true and t.reason=='waiting_for_water_gift_invitation'
end
local function pending_source_current(v,p)
    local w=v.world or {};local source=p.source or {};local rows
    if source.backpackRevision then
        if w.backpackKnown~=true or id(w.backpackRevision)~=source.backpackRevision then return false end
        rows=w.backpack or {}
    elseif source.inventoryRevision then
        if w.inventoryKnown~=true or id(w.inventoryRevision)~=source.inventoryRevision then return false end
        for _,bag in ipairs(w.inventoryBags or {}) do
            if n(bag.bag)==source.sourceBag and bag.contentsKnown==true then rows=bag.slots end
        end
    end
    for _,item in ipairs(rows or {}) do
        if n(item.slot)==(source.backpackSlot or source.sourceSlot) and id(item.itemGuid)==p.itemGuid
            and n(item.entry)==p.entry and n(item.stackCount)==p.count and item.metadataKnown==true then return true end
    end
    return false
end
local function result(memory,phase,action)
    memory.phase=phase;return {memory=memory,phase=phase,action=action}
end
local function advertised(frame,port,method)
    for _,row in ipairs((frame.catalogs or {})[id(port)] or {}) do
        if row.name==method and (row.effect=='mutation' or row.effect=='unspecified') then return true end
    end
    return false
end
local function request_field(frame,port,method,name)
    for _,row in ipairs((frame.catalogs or {})[id(port)] or {}) do
        if row.name==method then
            local schema=((frame.catalogMessages or {})[id(port)] or {})[row.inputType] or {}
            for _,field in ipairs(schema.fields or {}) do if field.name==name then return true end end
        end
    end
    return false
end
local function issue(m,port,method,params,phase)
    m.sequence=n(m.sequence)+1
    local action={id=tostring(m.sequence),port=id(port),method=method,params=params}
    m.pending.actionId=action.id
    return result(m,phase,action)
end

local function cleanup(frame,m,port,disposal,gear)
    local v=(frame.observations or {})[id(port)]
    local rows=v and slots(v)
    if not v or not rows or not free(v,v.actions.selfGuid) or not body(v.world.self,v.actions.selfGuid)
        or not disposal or type(disposal.classify)~='function' then return result(m,'cleanup_facts_unknown') end
    if v.world.inventoryKnown~=true or id(v.world.inventoryRevision)~=id(v.inventory.inventoryRevision) then return result(m,'cleanup_facts_unknown') end
    for _,row in ipairs(rows) do if n(row.itemGuid)==0 then return result(m,'awaiting_inventory_space_observation') end end
    local best
    for _,row in ipairs(rows) do
        local entry=n(row.entry);local meta=(frame.metadata or {})[id(entry)]
        if meta and row.metadataKnown==true and row.enhancementsKnown==true and row.hasEnhancements~=true
            and n(row.stackCount)>0 and n(meta.sellPrice)>0 and quest_safe(v,entry) then
            local source={bag=n(row.bag),slot=n(row.slot),entry=entry,stackCount=n(row.stackCount),itemGuid=id(row.itemGuid)}
            local context=(frame.disposalContexts or {})[source.itemGuid]
                or {source=source,carriedSource=row,world=v.world,inventory=v.inventory,journal=v.journal}
            local decision=disposal.classify('owned_destroy',meta,context,gear)
            if decision.status=='eligible' then
                local value=n(meta.sellPrice)*source.stackCount
                if not best or value<best.value or value==best.value and
                    (source.bag<best.source.bag or source.bag==best.source.bag and source.slot<best.source.slot) then
                    best={source=source,value=value}
                end
            end
        end
    end
    if not best then return result(m,'cleanup_facts_unknown_or_items_retained') end
    if not advertised(frame,port,'buddy-trade.destroy_junk') then return result(m,'cleanup_capability_unavailable') end
    local source=best.source;local params={sessionId=v.actions.sessionId,revision=id(v.trade.revision),expectedItemGuid=source.itemGuid}
    if source.bag==0 then
        if not v.trade.backpackKnown or not v.trade.backpackRevision then return result(m,'cleanup_facts_unknown') end
        params.backpackRevision=id(v.trade.backpackRevision);params.backpackSlot=source.slot
    else
        params.inventoryRevision=id(v.inventory.inventoryRevision);params.sourceBag=source.bag;params.sourceSlot=source.slot
    end
    if request_field(frame,port,'buddy-trade.destroy_junk','requestId') then
        if v.world.selfEquipmentKnown~=true or not after(v.world.selfEquipmentRevision,'0')
            or v.inventory.equipmentKnown~=true or id(v.inventory.equipmentRevision)~=id(v.world.selfEquipmentRevision) then
            return result(m,'cleanup_facts_unknown')
        end
        params.requestId='water-space-'..v.actions.sessionId..'-'..tostring(math.floor(n(frame.nowMs)))..'-'..tostring(n(m.sequence)+1)
        if request_field(frame,port,'buddy-trade.destroy_junk','expectedEquipmentRevision') then params.expectedEquipmentRevision=id(v.world.selfEquipmentRevision) end
        if request_field(frame,port,'buddy-trade.destroy_junk','expectedQuestLogRevision') then params.expectedQuestLogRevision=id(v.world.selfQuestLogRevision) end
    end
    m.pending={kind='cleanup',mageSession=(frame.observations or {})[id(frame.bindings.magePort)].actions.sessionId,
        actorPort=id(port),actorSession=v.actions.sessionId,source=source,inventoryRevision=id(v.inventory.inventoryRevision),
        sourceRevision=params.inventoryRevision or params.backpackRevision,tradeRevision=id(v.trade.revision),ports={id(port)},requestId=params.requestId}
    return issue(m,port,'buddy-trade.destroy_junk',params,'cleanup_requested')
end

local function cleanup_receipt(frame,m,now,retain_replaced)
    local p=m.pending;local views=frame.observations or {};local v=views[p.actorPort]
    if not v then return result(m,'awaiting_cleanup_observations') end
    if (v.actions or {}).sessionId~=p.actorSession then
        if not retain_replaced then m.pending=nil end
        return result(m,'previous_body_replaced')
    end
    local receipt=(v.trade or {}).lastJunkDisposal or {};local rows=slots(v);local gone=rows~=nil
    for _,row in ipairs(rows or {}) do if id(row.itemGuid)==p.source.itemGuid then gone=false end end
    if current(v,v.actions.selfGuid) and rows and id(receipt.itemGuid)==p.source.itemGuid
        and n(receipt.entry)==p.source.entry and n(receipt.count)==p.source.stackCount
        and id(p.source.bag==0 and receipt.backpackRevision or receipt.inventoryRevision)==p.sourceRevision
        and (not p.requestId or receipt.requestId==p.requestId)
        and receipt.status=='SERVER_SLOT_REMOVAL_CONFIRMED' and after(v.trade.revision,p.tradeRevision)
        and after(v.inventory.inventoryRevision,p.inventoryRevision) and gone then
        m.pending=nil;m.nextAtMs=now+(retain_replaced and M.cleanup_cooldown_ms or 0)
        return result(m,'server_confirmed_cleanup')
    end
    local last=frame.last or {}
    return result(m,last.id==p.actionId and last.outcome=='transport_unconfirmed' and 'cleanup_outcome_unconfirmed' or 'awaiting_cleanup_effect')
end

-- The standalone loot-pressure observer uses the SAME cleanup selector and
-- receipt checks as water-space cleanup. Only this Lua branch chooses whether
-- a nearby loot window justifies destroying an eligible owned stack.
local function loot_pressure(frame,disposal,gear)
    local m=frame.memory or {};local now=n(frame.nowMs);local b=frame.bindings or {}
    local port=id(b.magePort);local v=(frame.observations or {})[port];local guid=id(b.mageGuid)
    local function out(phase) local r=result(m,phase);r.consumer='loot_pressure';return r end
    if m.lastNowMs and now<n(m.lastNowMs) then m.nextAtMs=now end
    m.lastNowMs=now
    if not v or not current(v,guid) then return out('waiting_for_current_cleanup_body') end
    if m.pending then
        if m.pending.kind~='cleanup' then return out('other_pending_intent_retained') end
        local last=frame.last or {}
        if last.id==m.pending.actionId and last.outcome=='not_dispatched' then
            m.pending=nil;m.nextAtMs=now+M.cleanup_recheck_ms;return out('cleanup_not_dispatched')
        end
        local r=cleanup_receipt(frame,m,now,true);r.consumer='loot_pressure';return r
    end
    local rows=slots(v)
    if not rows then return out('waiting_for_complete_inventory') end
    for _,row in ipairs(rows) do if n(row.itemGuid)==0 then return out('room_available') end end
    local loot=v.loot or {};local p=position(v);local pressure=false
    if loot.sessionId==v.actions.sessionId and loot.enabled==true and loot.inventoryPaused==true
        and p.mapKnown==true and p.positionKnown==true then
        for _,corpse in ipairs((v.world or {}).lootableCorpses or {}) do
            if corpse.present==true and corpse.positionKnown==true and corpse.mapKnown==true and n(corpse.mapId)==n(p.mapId) then
                local x,y,z=n(corpse.x)-n(p.x),n(corpse.y)-n(p.y),n(corpse.z)-n(p.z)
                if x*x+y*y+z*z<=M.loot_yards*M.loot_yards then pressure=true end
            end
        end
    end
    if not pressure then return out('no_current_bag_pressure') end
    local owner=(v.world or {}).owner or {}
    if not body(v.world.self,guid) or not free(v,guid) or v.mana_supply_pending
        or v.actions.practicing or (v.actions.recovery or {}).active
        or owner.present==true and owner.unitFlagsKnown==true and math.floor(n(owner.unitFlags)/524288)%2~=0 then
        return out('waiting_for_safe_cleanup')
    end
    if m.nextAtMs and now<n(m.nextAtMs) then return out('cleanup_cooldown') end
    local r=cleanup(frame,m,port,disposal,gear);r.consumer='loot_pressure'
    if not r.action then m.nextAtMs=now+M.cleanup_recheck_ms end
    return r
end

local function space_pressure(frame,mage,b)
    local out={};local all=ranks(mage,frame.metadata or {})
    local clients={{port=b.magePort,guid=b.mageGuid}}
    for _,peer in ipairs(b.recipients or {}) do clients[#clients+1]=peer end
    for _,binding in ipairs(clients) do
        local view=(frame.observations or {})[id(binding.port)]
        if view then
            local stock=count(view,binding.guid)
            local minimum=id(binding.guid)==id(b.mageGuid) and M.stock_minimum or M.peer_reorder_threshold
            if stock and stock<minimum then
                local room=false;local known=false
                for entry,rank in pairs(compatible(all,(view.world or {}).self or {})) do
                    known=true
                    if capacity(slots(view),entry,rank.meta,1)>0 then room=true end
                end
                out[id(binding.port)]=stock==0 or known and not room
            end
        end
    end
    return out
end

function M.plan(frame,disposal,gear)
    if frame.query=='loot_pressure' then return loot_pressure(frame,disposal,gear) end
    local m=frame.memory or {};local now=n(frame.nowMs);local b=frame.bindings or {}
    -- Caller monotonic time can restart while a remote body stays online.
    -- Re-arm only scheduling; issued/uncertain custody below remains intact.
    if m.lastNowMs and now<n(m.lastNowMs) then m.nextAtMs=now end
    m.lastNowMs=now
    local views=frame.observations or {};local mage=views[id(b.magePort)];local guid=id(b.mageGuid)
    if not mage or not current(mage,guid) then return result(m,'waiting_for_current_mage') end
    if frame.query=='space_pressure' then return {bagPressure=space_pressure(frame,mage,b)} end
    local p=m.pending;local last=frame.last or {}
    local request=frame.request
    if p and type(request)=='table' and request.id~=m.completedRequestId and
        (not m.request or request.id~=m.request.id) and request.supersedesActionId~=nil then
        local peer=views[p.recipientPort]
        if type(request.id)~='string' or #request.id==0 or #request.id>128 or
            request.sessionId~=mage.actions.sessionId or id(request.groupGuid)~=group(mage,guid,b.ownerGuid) then
            return result(m,'requested_supply_body_or_party_changed')
        end
        if p.kind~='gift' or p.stage~='offered' or request.supersedesActionId~=p.actionId or
            last.id~=p.actionId or last.outcome~='transport_unconfirmed' then
            return result(m,'superseded_supply_attempt_does_not_match')
        end
        if not peer or not current(peer,p.recipientGuid) or mage.actions.sessionId~=p.mageSession or
            peer.actions.sessionId~=p.recipientSession or not free(mage,guid) or not free(peer,p.recipientGuid) or
            mage.trade.phase~='IDLE' or peer.trade.phase~='IDLE' or not body(mage.world.self,guid) or
            not body(peer.world.self,p.recipientGuid) or group(peer,p.recipientGuid,b.ownerGuid)~=group(mage,guid,b.ownerGuid) then
            return result(m,'awaiting_safe_distinct_supply_intent')
        end
        local wanted=false
        if type(request.recipientGuids)=='table' then
            for _,binding in ipairs(b.recipients or {}) do
                for _,recipient in ipairs(request.recipientGuids) do
                    if id(recipient)=='0' or id(recipient)==id(binding.guid) then wanted=true end
                end
            end
        end
        if not wanted then return result(m,'requested_supply_recipient_unbound') end
        m.unresolvedGifts=m.unresolvedGifts or {}
        if #m.unresolvedGifts>=16 then return result(m,'unresolved_supply_retention_full') end
        m.unresolvedGifts[#m.unresolvedGifts+1]={pending=p,last=last,
            reason='explicit_new_intent_original_unknown',supersededBy=request.id}
        m.pending=nil;p=nil
    end
    if p then
        if last.id==p.actionId and last.outcome=='not_dispatched' then
            if p.kind=='gift' and last.reason=='water_gift_admission_rejected' then
                m.lastGiftNoWrite={pending=p,last=last,reason='exact_native_admission_rejection'}
                m.nextAtMs=now+M.poll_ms
            end
            if p.kind=='conjure' and last.reason=='create_item_failed_precondition' then
                m.nextAtMs=now+M.poll_ms
            end
            m.pending=nil;return result(m,last.reason or 'supply_not_dispatched')
        end
        if p.kind=='cleanup' then
            if mage.actions.sessionId~=p.mageSession then m.pending=nil;return result(m,'previous_body_replaced') end
            return cleanup_receipt(frame,m,now,false)
        end
        local peer=p.recipientPort and views[p.recipientPort]
        if p.recipientSession and not peer then return result(m,'awaiting_recipient_observations') end
        if mage.actions.sessionId~=p.mageSession or p.recipientSession and (peer.actions or {}).sessionId~=p.recipientSession then
            if p.kind=='gift' and p.stage=='offered' and last.id==p.actionId
                and (last.outcome=='transport_unconfirmed' or last.outcome=='rpc_result') then
                m.unresolvedGifts=m.unresolvedGifts or {}
                if #m.unresolvedGifts>=16 then return result(m,'unresolved_supply_retention_full') end
                m.unresolvedGifts[#m.unresolvedGifts+1]={pending=p,last=last,reason='previous_body_replaced_original_unknown'}
                m.pending=nil
                return result(m,'previous_body_replaced_unknown_retained')
            end
            m.pending=nil;return result(m,'previous_body_replaced')
        end
        if peer and not current(peer,p.recipientGuid) then return result(m,'awaiting_current_recipient_body') end
        if p.kind=='conjure' then
            local receipt=(last.id==p.actionId and last.outcome=='rpc_result' and last.result or {}).lastSpellOperation or {}
            if last.id==p.actionId and last.outcome=='rpc_result' and receipt.capability=='create_item'
                and n(receipt.spellId)==p.spellId and receipt.phase=='not_dispatched' and receipt.transportWritten~=true then
                m.pending=nil;m.nextAtMs=now+M.poll_ms;return result(m,'creation_not_dispatched')
            end
            if receipt.capability=='create_item' and n(receipt.spellId)==p.spellId and receipt.transportWritten==true
                and n(receipt.createdItemEntry)==p.entry and receipt.baselineInventoryRevision
                and not after(p.inventoryRevision,receipt.baselineInventoryRevision) then
                p.operationBaseline=id(receipt.baselineInventoryRevision)
                if n(receipt.operationRevision)>0 then p.operationRevision=id(receipt.operationRevision) end
            end
            local op=mage.actions.lastSpellOperation or {}
            local same=p.operationBaseline and id(op.baselineInventoryRevision)==p.operationBaseline
                and (not p.operationRevision or id(op.operationRevision)==p.operationRevision)
                and n(op.spellId)==p.spellId and op.capability=='create_item' and n(op.createdItemEntry)==p.entry
            if same and op.phase=='server_rejected_no_replay' then
                m.pending=nil;m.nextAtMs=now+M.poll_ms;return result(m,'creation_server_rejected')
            end
            if n(op.spellId)==p.spellId and op.capability=='create_item' and op.phase=='confirmed_item'
                and p.operationBaseline and id(op.baselineInventoryRevision)==p.operationBaseline
                and (not p.operationRevision or id(op.operationRevision)==p.operationRevision)
                and n(op.createdItemEntry)==p.entry and after(op.observedInventoryRevision,p.operationBaseline)
                and op.serverCastGo==true and op.effectObserved==true and op.inventoryConfirmed==true and op.itemPushObserved==true then
                m.pending=nil;m.nextAtMs=now+M.poll_ms;return result(m,'observed_created_water')
            end
            local uncertain=last.id==p.actionId and last.outcome=='transport_unconfirmed'
                or op.phase=='transport_unconfirmed_no_retry' or op.phase=='outcome_unconfirmed_no_retry'
            -- A conjure takes seconds. One still unsettled long after is never
            -- going to settle: a teleport, a death or a later cast replaced the
            -- operation record it was waiting to read. The party must not run
            -- dry on that. Keep the original as an unresolved record, never
            -- replay it, and let the next turn decide from the water actually
            -- in the bags; any further conjure is a new press of its own.
            p.sinceMs=p.sinceMs or now
            if now-p.sinceMs>=M.conjure_stale_ms then
                m.unresolvedConjures=m.unresolvedConjures or {}
                if #m.unresolvedConjures>=16 then table.remove(m.unresolvedConjures,1) end
                m.unresolvedConjures[#m.unresolvedConjures+1]={pending=p,uncertain=uncertain or false,
                    reason='unsettled_past_conjure_stale_window'}
                m.pending=nil;m.nextAtMs=now+M.poll_ms
                return result(m,'conjure_unsettled_retained_deciding_again')
            end
            return result(m,uncertain and 'conjure_outcome_unconfirmed' or 'conjure_pending')
        end
        if p.stage=='receiver' then
            -- This stage has never proposed a donor write. A later explicit
            -- native expiry can retire only its effect-free receiver arm.
            local t=peer.trade
            if p.kind=='gift' and last.id==p.actionId and last.outcome=='transport_unconfirmed'
                and t.phase=='IDLE' and t.reason=='water_gift_reservation_expired'
                and t.waterGiftArmed~=true and (id(t.partnerGuid)=='' or id(t.partnerGuid)=='0')
                and after(t.revision,p.recipientRevision) and free(peer,p.recipientGuid)
                and body(peer.world.self,p.recipientGuid) then
                m.lastReceiverExpiry={actionId=p.actionId,outcome=last.outcome,recipientSession=p.recipientSession,
                    recipientGuid=p.recipientGuid,revision=id(t.revision),reason=t.reason}
                m.pending=nil;m.nextAtMs=now;return result(m,'recipient_reservation_ended_before_offer')
            end
            if last.id~=p.actionId then return result(m,'awaiting_recipient_reservation') end
            if last.outcome~='rpc_result' then return result(m,'recipient_reservation_unconfirmed') end
            local receipt=last.result or {}
            local anonymous_arm=waiting_arm(receipt)
            if receipt.sessionId~=p.recipientSession or receipt.waterGiftArmed~=true
                or not (id(receipt.partnerGuid)==guid or anonymous_arm)
                or not after(receipt.revision,p.recipientRevision) then return result(m,'recipient_reservation_unconfirmed') end
            local peer_partner=id(peer.trade.partnerGuid)
            if peer_partner~='' and peer_partner~='0' and peer_partner~=guid then return result(m,'awaiting_recipient_reservation_observation') end
            if peer.trade.waterGiftArmed~=true and peer.trade.phase=='IDLE' and after(peer.trade.revision,receipt.revision) then
                -- The recipient's finite metadata ended before this task ever
                -- proposed its donor write. An unknown arm reply stays above.
                m.pending=nil;m.nextAtMs=now;return result(m,'recipient_reservation_ended_before_offer')
            end
            if peer.trade.waterGiftArmed~=true or after(receipt.revision,peer.trade.revision)
                or anonymous_arm and (not waiting_arm(peer.trade) or id(peer.trade.revision)~=id(receipt.revision))
                or not anonymous_arm and peer_partner~=guid then
                return result(m,'awaiting_recipient_reservation_observation')
            end
            if not body(mage.world.self,guid) or not body(peer.world.self,p.recipientGuid)
                or not near(position(mage),nearby(mage,p.recipientGuid)) or not near(position(peer),nearby(peer,guid))
                or (mage.actions or {}).castPending or (mage.actions or {}).moving then
                return result(m,'awaiting_safe_trade_continuation')
            end
            if not pending_source_current(mage,p) then return result(m,'awaiting_current_water_source') end
            p.stage='offered';p.offerRevision=id(mage.trade.revision)
            p.offerTransportWrites=counter(mage.trade.transportWrites)
            if mage.trade.giftTransportWrites~=nil then
                p.offerGiftWrites=counter(mage.trade.giftTransportWrites) or false
            end
            p.offerCompleted=counter(mage.trade.completedTrades)
            local params={sessionId=p.mageSession,revision=id(mage.trade.revision),partnerGuid=p.recipientGuid,
                itemEntry=p.entry,itemCount=p.count,expectedItemGuid=p.itemGuid}
            for key,value in pairs(p.source) do params[key]=value end
            return issue(m,b.magePort,'buddy-trade.water_gift',params,'water_gift_offer_requested')
        end
        local a,c=mage.trade,peer.trade
        local returned=last.id==p.actionId and last.outcome=='rpc_result' and last.result or {}
        -- A pending native retry is not terminal. This reason is emitted
        -- only after the original reservation ends before any INITIATE wrote.
        local function same_writes(trade)
            if p.offerGiftWrites~=nil then
                return type(p.offerGiftWrites)=='string' and p.offerGiftWrites~='18446744073709551615' and
                    counter(trade.giftTransportWrites)==p.offerGiftWrites
            end
            return trade.giftTransportWrites==nil and p.offerTransportWrites and p.offerTransportWrites~='18446744073709551615' and
                counter(trade.transportWrites)==p.offerTransportWrites
        end
        local never_written=p.offerCompleted and
            returned.sessionId==p.mageSession and id(returned.partnerGuid)==p.recipientGuid and
            returned.phase=='REQUESTED' and returned.reason=='party_gift_not_dispatched' and
            after(returned.revision,p.offerRevision) and after(a.revision,returned.revision) and
            same_writes(returned) and
            counter(returned.completedTrades)==p.offerCompleted and
            a.phase=='IDLE' and a.reason=='party_gift_reservation_canceled' and
            id(a.partnerGuid or '0')=='0' and a.waterGiftArmed~=true and
            same_writes(a) and counter(a.completedTrades)==p.offerCompleted and
            #(a.ownRequestedItems or {})==0 and n(a.ownRequestedCopper)==0
        if never_written then
            m.lastGiftNoWrite={pending=p,last=last,terminal=a,reason='native_reservation_ended_without_gift_write'}
            m.pending=nil;m.nextAtMs=now+M.poll_ms
            return result(m,'water_gift_not_dispatched')
        end
        local matching=returned.sessionId==p.mageSession and id(returned.partnerGuid)==p.recipientGuid and
            p.offerRevision and after(returned.revision,p.offerRevision) and not after(returned.revision,a.revision) and
            id(returned.completedTrades or '0')==p.mageCompleted and
            exact_gift_items(a,p,true) and exact_gift_items(c,p,false)
        if matching and a.phase=='COMPLETE' and c.phase=='COMPLETE' and id(a.partnerGuid)==p.recipientGuid
            and id(c.partnerGuid)==guid and n(a.lastServerStatus)==8 and n(c.lastServerStatus)==8
            and after(a.completedTrades,p.mageCompleted) and after(c.completedTrades,p.recipientCompleted) then
            -- Completion belongs to the actual native transaction. Current stock
            -- is separate: drinking/loot/conjuring must not freeze this lifecycle.
            if m.request and m.request.id==p.requestId then
                m.request.remaining[p.recipientGuid]=nil
                if not next(m.request.remaining) then m.completedRequestId=m.request.id;m.request=nil end
            end
            m.pending=nil;m.nextAtMs=now+M.poll_ms;return result(m,'server_confirmed_peer_trade')
        end
        return result(m,last.id==p.actionId and last.outcome=='transport_unconfirmed' and 'water_gift_outcome_unconfirmed' or 'awaiting_peer_trade')
    end
    if type(request)=='table' and type(request.id)=='string' and #request.id>0 and #request.id<=128
        and request.id~=m.completedRequestId and (not m.request or request.id~=m.request.id) then
        if request.sessionId~=mage.actions.sessionId or id(request.groupGuid)~=group(mage,guid,b.ownerGuid) then
            return result(m,'requested_supply_body_or_party_changed')
        end
        local remaining={}
        for _,peer in ipairs(b.recipients or {}) do
            for _,wanted in ipairs(request.recipientGuids or {}) do
                if id(wanted)=='0' or id(wanted)==id(peer.guid) then remaining[id(peer.guid)]=true end
            end
        end
        if not next(remaining) then return result(m,'requested_supply_recipient_unbound') end
        m.request={id=request.id,sessionId=request.sessionId,groupGuid=id(request.groupGuid),remaining=remaining}
        m.nextAtMs=now
    end
    if m.request and (m.request.sessionId~=mage.actions.sessionId or m.request.groupGuid~=group(mage,guid,b.ownerGuid)) then
        m.request=nil;return result(m,'requested_supply_body_or_party_changed')
    end
    if now<n(m.nextAtMs) then return result(m,m.phase or 'waiting_for_supply_tick') end
    m.nextAtMs=now+M.poll_ms
    if not body_free(mage,guid) then return result(m,'mage_busy') end
    -- A trade normally settles in seconds. One that stays busy (DMW 15 Dec
    -- 23:47: CANCEL_SENT until a relog) must not stop the supply: past the
    -- wait the mage keeps conjuring, and only gifts and bag cleanup wait,
    -- under a phase that names the stuck trade.
    local trade_ok=trade_free(mage);local stuck
    if trade_ok then m.tradeBusySinceMs=nil else
        m.tradeBusySinceMs=m.tradeBusySinceMs or now
        if now-n(m.tradeBusySinceMs)<M.trade_stuck_ms then return result(m,'mage_busy') end
        stuck={phase=mage.trade.phase,reason=mage.trade.reason,sinceMs=m.tradeBusySinceMs}
    end
    local function trade_stuck()
        local out=result(m,'mage_trade_stuck');out.tradePhase=stuck.phase;out.tradeReason=stuck.reason;out.tradeBusySinceMs=stuck.sinceMs
        return out
    end
    local group_id=group(mage,guid,b.ownerGuid);local world=mage.world or {}
    if not group_id or not body(world.self,guid) then return result(m,'waiting_for_live_mage_and_party') end
    if (world.owner or {}).present and not body(world.owner,b.ownerGuid) then return result(m,'waiting_for_party_combat_to_end') end
    local stock=count(mage,guid);if stock==nil then return result(m,'waiting_for_mage_water_count') end
    local all,unresolved=ranks(mage,frame.metadata or {})
    local own_entry,own_best=best_entry(compatible(all,world.self or {}))
    local _,known_top=best_entry(all)
    if unresolved.rank>(known_top and known_top.rank or 0) then
        -- Never make or give a lower water while the top rank is unknown
        -- (Joel, 15 Dec). Casters keep drinking what they carry, best first.
        -- Past the wait the phase names the missing template: the host has
        -- not answered it, which is a host fault to report, not a reason to
        -- make worse water. Each poll checks again.
        m.metadataWaitSinceMs=m.metadataWaitSinceMs or now
        m.missingTemplate={rank=unresolved.rank,spellId=unresolved.spellId,entry=unresolved.entry}
        local out=result(m,now-n(m.metadataWaitSinceMs)<M.metadata_wait_ms and 'waiting_for_water_rank_metadata'
            or 'water_rank_metadata_unavailable')
        out.missingRank=unresolved.rank;out.missingSpellId=unresolved.spellId;out.missingEntry=unresolved.entry
        return out
    else
        m.metadataWaitSinceMs=nil;m.missingTemplate=nil
    end
    stock=best_count(mage,guid,all,own_entry)
    local peers={}
    for _,binding in ipairs(b.recipients or {}) do
        local v=views[id(binding.port)];local recipient=id(binding.guid)
        if v and free(v,recipient) and group(v,recipient,b.ownerGuid)==group_id and body(v.world.self,recipient)
            and near(position(mage),nearby(mage,recipient)) and near(position(v),nearby(v,guid)) then
            local player=v.world.self;local entry=best_entry(compatible(all,player))
            local amount=best_count(v,recipient,all,entry)
            local wanted=m.request and m.request.remaining[recipient]
            if amount~=nil and (wanted or not m.request and amount<M.peer_reorder_threshold) and player.levelKnown and player.powerKnown
                and n(player.powerType)==0 and n(player.maxPower)>0 then
                peers[#peers+1]={view=v,port=id(binding.port),guid=recipient,count=amount,entry=entry,
                    priority=n(M.recipient_priority[recipient])}
            end
        end
    end
    if #peers==0 and m.request then return result(m,'awaiting_requested_water_recipient') end
    if #peers==0 and stock>=M.stock_minimum then return result(m,'water_stock_sufficient') end
    local usable={};local needs_space=false
    local chosen={}
    for _=1,#peers do
        local peer,index
        for i,row in ipairs(peers) do
            if not chosen[i] and (not peer or row.priority>peer.priority or row.priority==peer.priority and
                (row.count<peer.count or row.count==peer.count and row.port<peer.port)) then peer,index=row,i end
        end
        chosen[index]=true
        -- Give and conjure only the peer's best water (Joel, 15 Dec: never
        -- hand over lower water). A lower stack the mage still carries stays
        -- with her; she drinks her best water first.
        local available={};if peer.entry then available[peer.entry]=all[peer.entry] end
        local receiving=slots(peer.view)
        local spare=gift_spare(stock,peer.count)
        local excluded={}
        for _,unresolved in ipairs(m.unresolvedGifts or {}) do
            local original=unresolved.pending or {};excluded[original.itemGuid or '']=true
        end
        local stack=carried(mage,available,spare,receiving,excluded)
        if stack and not trade_ok then
            -- The gift waits for the trade service; the conjure below still runs.
            stack=nil
        end
        if stack then
            if not advertised(frame,b.magePort,'buddy-trade.water_gift') or not advertised(frame,peer.port,'buddy-trade.water_gift') then
                return result(m,'water_gift_capability_unavailable')
            end
            m.pending={kind='gift',stage='receiver',mageSession=mage.actions.sessionId,recipientSession=peer.view.actions.sessionId,
                recipientPort=peer.port,recipientGuid=peer.guid,itemGuid=id(stack.item.itemGuid),entry=stack.entry,count=stack.count,
                source=stack.source,mageCompleted=id(mage.trade.completedTrades or '0'),recipientCompleted=id(peer.view.trade.completedTrades or '0'),
                recipientRevision=id(peer.view.trade.revision),requestId=m.request and m.request.id,ports={id(b.magePort),peer.port}}
            return issue(m,peer.port,'buddy-trade.water_gift',{sessionId=peer.view.trade.sessionId,
                revision=id(peer.view.trade.revision),partnerGuid=guid,itemEntry=stack.entry,itemCount=stack.count},'recipient_water_reservation_requested')
        end
        local empty=false
        for _,slot in ipairs(receiving or {}) do if n(slot.itemGuid)==0 then empty=true end end
        if empty and next(available) then usable=available;break end
        if next(available) and not needs_space then needs_space=peer.port end
    end
    if not next(usable) and stock<M.stock_minimum and own_entry then usable={[own_entry]=own_best} end
    if not next(usable) then
        if stuck then return trade_stuck() end
        if needs_space then return cleanup(frame,m,needs_space,disposal,gear) end
        local out=result(m,needs_space and 'recipient_needs_bag_space' or 'no_compatible_conjure_water_rank')
        out.spacePort=needs_space or nil;return out
    end
    local op=mage.actions.lastSpellOperation or {}
    if op.capability=='create_item' then
        if op.phase=='transport_unconfirmed_no_retry' or op.phase=='outcome_unconfirmed_no_retry' then return result(m,'conjure_outcome_unconfirmed') end
        if op.phase=='waiting_server' or op.phase=='waiting_created_item' then return result(m,'conjure_pending') end
    end
    -- Only the best rank: wait for its mana, and make room for it with the
    -- existing cleanup, rather than conjure a lower water.
    local best;local own_slots=slots(mage);local room=false
    for entry,rank in pairs(usable) do
        if capacity(own_slots,entry,rank.meta,1)>0 then
            room=true
            if affordable(rank,world.self) and (not best or rank.rank>best.rank or rank.rank==best.rank and rank.spellId>best.spellId) then best=rank end
        end
    end
    if not best then
        if not room and stuck then return trade_stuck() end
        if not room then return cleanup(frame,m,b.magePort,disposal,gear) end
        local out=result(m,room and 'waiting_for_mana_to_conjure' or 'mage_needs_bag_space')
        if not room then out.spacePort=id(b.magePort) end
        return out
    end
    if not advertised(frame,b.magePort,'buddy-actions.create_item') then return result(m,'create_item_capability_unavailable') end
    if world.inventoryKnown~=true or n(world.inventoryRevision)<=0 then return result(m,'waiting_for_complete_creation_inventory') end
    local entry
    for key,value in pairs(usable) do if value==best then entry=key end end
    m.pending={kind='conjure',mageSession=mage.actions.sessionId,spellId=best.spellId,entry=entry,inventoryRevision=id(world.inventoryRevision),ports={id(b.magePort)}}
    return issue(m,b.magePort,'buddy-actions.create_item',{sessionId=mage.actions.sessionId,selfGuid=guid,spellId=best.spellId},'conjure_requested')
end

-- A single opt-in pair in the encounter session. Both bodies independently
-- name a permitted peer, entry and maximum whole stack in intent.partyWater.
-- No peer command selects a spell, a bag slot, a session or a trade partner.
-- The mage additionally consumes toolkit=buddy-actions.spell_toolkit.
local function stopped_player(p,guid,map,own)
    return p and p.guid==guid and p.present and p.aliveKnown and p.alive and p.combatKnown and not p.inCombat
        and p.movementKnown and not p.moving and p.mapKnown and p.mapId==map and p.positionKnown
        and p.positionAgeKnown and not p.positionInferred and (own or not p.positionEstimated)
        and counter(p.positionRevision) and p.positionRevision~='0' and p.classKnown and p.levelKnown
        and type(p.x)=='number' and type(p.y)=='number' and type(p.z)=='number'
end
local function water_total(rows,entry)
    local amount=0
    for _,row in ipairs(rows) do if row.entry==entry and n(row.itemGuid)>0 then amount=amount+n(row.stackCount) end end
    return amount
end
local function paired_world(inv,trade)
    local w={inventoryKnown=true,inventoryRevision=inv.inventoryRevision,inventoryBags=inv.inventoryBags,
        backpackKnown=trade.backpackKnown,backpackRevision=trade.backpackRevision}
    for _,bag in ipairs(inv.inventoryBags) do if n(bag.bag)==0 then w.backpack=bag.slots end end
    return {world=w}
end
local function gift_armed(t,s)
    return t.waterGiftArmed==true and t.phase=='IDLE' and t.partnerGuid==s.peer
        and t.reason=='waiting_for_water_gift_invitation' and t.completedTrades==s.completed and t.giftTransportWrites==s.writes
end
local function finish(s,phase)
    s.phase=phase
    s.ended=true
end
local function trade_uncertain(t)
    return t.giftUnconfirmed==true or t.phase=='GIFT_UNCONFIRMED' or t.reason=='transport_unconfirmed_no_retry'
end
local function water_receipt(s,r)
    local q=s.pending
    local p=r.payload or {}
    if not q or q.capability~=p.capability or not counter(r.action_id) or r.action_id=='0' then return end
    -- The transport is tagged with the Lua request ID. A later spell effect
    -- carries only the original action ID, even after checkpoint restoration.
    if q.actionId then
        if q.actionId~=r.action_id or p.policy_request_id and p.policy_request_id~=q.id then return end
    elseif p.policy_request_id~=q.id then return end
    q.actionId=r.action_id
    q.outcome=r.outcome
    q.transportWritten,q.leaseOutcomeUnknown=p.transport_written,p.leaseOutcomeUnknown
    if r.outcome=='transport_accepted' then return end
    if r.outcome=='unknown' or p.reconciliationRequired then return finish(s,'unknown') end
    s.last=q
    s.pending=nil
    if s.ended then return end
    if r.outcome=='failed' or r.outcome=='not_dispatched' then return finish(s,r.outcome) end
    if q.capability=='create_item' then
        if r.outcome~='confirmed' or not p.server_cast_go or not p.effect_observed or p.spell_id~=s.spell
            or p.target_guid~=s.self or p.correlation_ambiguous then return finish(s,'creation_unverified') end
    elseif q.capability=='send_party_message' then
        if r.outcome~='settled_unverified' or p.transport_written~=true then return finish(s,'message_unverified') end
    else
        local t=p.trade or {}
        if t.sessionId~=s.sid or not counter(t.revision) or not counter(t.completedTrades)
            or not counter(t.giftTransportWrites) or trade_uncertain(t) then return finish(s,'unknown') end
        if q.capability=='water_gift_status' then
            if r.outcome~='confirmed' then return finish(s,'status_unavailable') end
        else
            if r.outcome~='settled_unverified' or t.partnerGuid~=s.peer or t.giftRequestRevision~=s.revision
                or not after(t.revision,s.revision) then
                return finish(s,'gift_unverified')
            end
            if not s.donor and (not gift_armed(t,s) or p.transport_written~=false) then return finish(s,'arm_unverified') end
            s.authorizedAt,s.giftActionId=t.revision,q.actionId
        end
        s.trade=t
    end
    s.phase=q.next
end

-- WBPARTY1 is added by the typed party action. Sender identity and sequence
-- come from the local addon observation, never from the printable body.
local function receive_water(s,o,now)
    for _,m in ipairs(o.party.messages or {}) do
        local f=m.fields or {}
        if counter(m.sequence) and after(m.sequence,s.cursor or '0') then
            s.cursor=m.sequence
            if m.senderGuid==s.peer and type(m.ageMs)=='number' and m.ageMs>=0 and m.ageMs<=M.poll_ms
                and #f==8 and f[1]=='water1' and f[3]==s.group and f[4]==s.self and f[5]==id(s.entry)
                and counter(f[6]) and f[6]~='0' and counter(f[7]) and counter(f[8]) then
                local quantity=n(f[8])
                if s.phase=='listen' and f[2]=='need' and f[7]=='0' and quantity<M.peer_reorder_threshold then
                    -- The request can precede our first quiet frame. Even a
                    -- recent request must answer this session's fresh nonce
                    -- before it can trigger a conjure or a trade.
                    s.need,s.peerCount,s.phase=f[6],quantity,'challenge'
                    s.deadline=now+M.trade_stuck_ms
                elseif s.phase=='await_challenge' and f[2]=='challenge' and f[6]==s.need and f[7]~='0'
                    and quantity==s.requested then
                    s.offer,s.phase=f[7],'confirm'
                elseif s.phase=='await_confirmation' and f[2]=='confirm' and f[6]==s.need and f[7]==s.offer
                    and quantity==s.peerCount then
                    s.phase='check_stock'
                elseif s.phase=='await_offer' and f[2]=='offer' and f[6]==s.need and f[7]==s.offer
                    and quantity>0 and quantity<=s.maximum then
                    s.offer,s.count,s.phase=f[7],quantity,'check_terms'
                elseif s.phase=='await_ready' and f[2]=='ready' and f[6]==s.need and f[7]==s.offer and quantity==s.count then
                    s.phase='check_source'
                    s.readyUntil=now+M.poll_ms-m.ageMs
                end
            end
        end
    end
    s.cursor=s.cursor or '0'
end

function M.party_water(config,consent)
    local inventory,toolkit,inventorySeq,toolkitSeq
    local function on_event(e,s)
        if e.kind=='inventory_observation' then inventory,inventorySeq=e.value,e.sequence end
        if e.kind=='toolkit_observation' then toolkit,toolkitSeq=e.value,e.sequence end
        if e.receipt and s then water_receipt(s,e.receipt) end
    end
    local function step(s,o,frame,free)
        local now=(frame.clock or {}).monotonicMs
        local stamp=counter((frame.clock or {}).unixMs)
        if s.ended or not now or not stamp or stamp=='0' then return end
        local party=o.party or {};local g=party.group or {}
        local me,peer=(o.players or {})[o.selfGuid],(o.players or {})[config.peerGuid]
        if s.sid and (o.sessionId~=s.sid or o.selfGuid~=s.self or o.visitId~=s.visit or o.mapId~=s.map or
            g.groupGuid~=s.group or config.peerGuid~=s.peer or config.itemEntry~=s.entry or config.maxCount~=s.maximum) then
            return finish(s,'binding_changed')
        end
        if s.deadline and now>=s.deadline then
            return finish(s,s.pending and 'receipt_unresolved' or s.authorizedAt and 'gift_unverified' or 'expired')
        end
        if s.readyUntil and now>=s.readyUntil and not s.authorizedAt then return finish(s,'ready_expired') end
        if not consent or not consent.party_gift or not consent.party_gift(o.selfGuid,config.peerGuid) then
            if s.sid then finish(s,'consent_withdrawn') end
            return
        end
        local own,other=false,false
        for _,p in ipairs(g.members or {}) do
            if p.online and p.guid==o.selfGuid and p.self then own=true end
            if p.online and p.guid==config.peerGuid and not p.self then other=true end
        end
        if not(g.known and g.inGroup and own and other and counter(g.groupGuid) and g.groupGuid~='0') then
            if s.sid then finish(s,'party_changed') end
            return
        end
        if s.sid and peer and (peer.guid~=s.peer or peer.classKnown and peer.classId~=s.peerClass) then
            return finish(s,'peer_changed')
        end
        if not stopped_player(me,o.selfGuid,o.mapId,true) or not stopped_player(peer,config.peerGuid,o.mapId,false)
            or not near(me,peer) then return end
        local donor=me.classId==8
        local recipient=donor and peer or me
        if (peer.classId==8)==donor or not recipient.powerKnown or n(recipient.powerType)~=0 or n(recipient.maxPower)<=0 then return end
        if not s.sid then
            if type(config.itemEntry)~='number' or not counter(config.itemEntry) or config.itemEntry<=0 or config.itemEntry>4294967295
                or type(config.maxCount)~='number' or not counter(config.maxCount) or config.maxCount<=0 or config.maxCount>4294967295 then return end
            s.sid,s.self,s.visit,s.map,s.group=o.sessionId,o.selfGuid,o.visitId,o.mapId,g.groupGuid
            s.peer,s.entry,s.maximum,s.donor=config.peerGuid,config.itemEntry,config.maxCount,donor
            s.peerClass=peer.classId
            s.phase=donor and 'listen' or 'stock'
        elseif donor~=s.donor then return finish(s,'role_changed') end
        if s.pending or not free then return end
        local seq=frame.input.observationSequences or {}
        local feeds=frame.input.observationFeeds or {}
        local inv=inventory or {}
        if not seq.inventory or seq.inventory~=inventorySeq or (feeds.inventory or {}).read==false or inv.sessionId~=s.sid
            or inv.selfGuid~=s.self or inv.worldVisitRevision~=s.visit or inv.active or inv.closing or not counter(inv.inventoryRevision)
            or inv.inventoryRevision=='0' then return end
        local rows=slots({inventory=inv})
        if not rows then return end
        local stock=water_total(rows,s.entry)
        local function issue(capability,nextPhase,a)
            s.serial=(s.serial or 0)+1
            a=a or {}
            a.capability,a.sessionId,a.selfGuid,a.visitId=capability,s.sid,s.self,s.visit
            a.observationSequence,a.expectedGroupGuid=frame.input.observationSequence,s.group
            local label='water/'..s.self..'/'..s.visit..'/'..stamp..'/'..s.serial
            s.pending={id=label,capability=capability,next=nextPhase}
            s.phase='pending'
            return a,label
        end
        local function status(thenPhase)
            return issue('water_gift_status',thenPhase)
        end
        local function message(kind,quantity,thenPhase)
            local body='water1|'..kind..'|'..s.group..'|'..s.peer..'|'..s.entry..'|'..s.need..'|'..(s.offer or '0')..'|'..quantity
            return issue('send_party_message',thenPhase,{body=body})
        end
        local function room(amount)
            local meta=((inv.gearContext or {}).templates or {})[id(s.entry)] or {}
            return capacity(rows,s.entry,meta,amount)>=amount
        end
        local function needs_water()
            return type(inv.manaDrinkCount)=='number' and inv.manaDrinkCount>=0 and inv.manaDrinkCount<M.peer_reorder_threshold
                and (not s.requested or s.requested==inv.manaDrinkCount) and room(s.count or 1)
        end
        receive_water(s,o,now)
        local t=s.trade or {}
        if s.phase=='stock' then
            if not needs_water() then return end
            s.deadline=now+M.trade_stuck_ms
            return status('ask')
        elseif s.phase=='ask' then
            if not needs_water() or not trade_free({trade=t}) then return finish(s,'recipient_unavailable') end
            s.need,s.requested=stamp,inv.manaDrinkCount
            return message('need',s.requested,'await_challenge')
        elseif s.phase=='challenge' then
            s.offer=stamp
            return message('challenge',s.peerCount,'await_confirmation')
        elseif s.phase=='confirm' then
            if not needs_water() then return finish(s,'recipient_unavailable') end
            return message('confirm',s.requested,'await_offer')
        elseif s.phase=='check_stock' then
            return status('prepare')
        elseif s.phase=='created' then
            if not after(inv.inventoryRevision,s.creationRevision) or stock<=s.beforeCreation then return end
            return status('prepare')
        elseif s.phase=='prepare' then
            local book=toolkit or {}
            if not seq.toolkit or seq.toolkit~=toolkitSeq or (feeds.toolkit or {}).read==false or not book.spellbookKnown
                or book.sessionId~=s.sid or book.selfGuid~=s.self or not o.spellbookKnown or not counter(book.spellbookRevision)
                or book.spellbookRevision=='0' or book.spellbookRevision~=o.spellbookRevision then return end
            if not trade_free({trade=t}) then return finish(s,'trade_busy') end
            local all,missing=ranks({actions=o,spell_toolkit=book},(inv.gearContext or {}).templates or {})
            local entry,rank=best_entry(compatible(all,peer))
            -- A previously empty mage has no owned template. Only the highest
            -- learned water may be made, and a known compatible template is
            -- still required before a stack is offered.
            if missing.rank>0 and (not rank or missing.rank>rank.rank) then
                if missing.entry~=s.entry or stock~=0 then return end
                for _,spell in ipairs(book.spells or {}) do
                    if spell.spellId==missing.spellId then entry,rank=missing.entry,{spell=spell,spellId=missing.spellId} end
                end
            end
            if entry~=s.entry or not rank or not rank.spell.metadataKnown then return end
            local stack=select_stack(paired_world(inv,t),{[entry]=rank},gift_spare(stock,s.peerCount),
                function(_,_,amount) return amount<=s.maximum end)
            if stack then
                s.source,s.itemGuid,s.count=stack.source,id(stack.item.itemGuid),stack.count
                s.offeredStock,s.requiredLevel=stock,rank.requiredLevel
                return message('offer',s.count,'await_ready')
            end
            if s.spell or not room(1) or not affordable(rank,me) then return end
            s.spell,s.creationRevision,s.beforeCreation=rank.spellId,inv.inventoryRevision,stock
            return issue('create_item','created',{spellId=s.spell,targetGuid=s.self})
        elseif s.phase=='check_terms' then
            if not needs_water() then return finish(s,'recipient_unavailable') end
            return status('arm')
        elseif s.phase=='check_source' then
            return status('send')
        elseif s.phase=='send' or s.phase=='arm' then
            if not trade_free({trade=t}) then return finish(s,'trade_busy') end
            local a={revision=t.revision,partnerGuid=s.peer,itemEntry=s.entry,itemCount=s.count}
            if donor then
                if stock~=s.offeredStock or n(peer.level)<s.requiredLevel or
                    not pending_source_current(paired_world(inv,t),s) or gift_spare(stock,s.peerCount)<s.count then
                    return finish(s,'source_changed')
                end
                a.expectedItemGuid=s.itemGuid
                for k,v in pairs(s.source) do a[k]=v end
            elseif not needs_water() then return finish(s,'recipient_unavailable') end
            s.stock,s.inventoryRevision=stock,inv.inventoryRevision
            s.revision,s.completed,s.writes=t.revision,t.completedTrades,t.giftTransportWrites
            return issue('water_gift',donor and 'settling' or 'verify_arm',a)
        elseif s.phase=='verify_arm' then
            return status('notify')
        elseif s.phase=='notify' then
            if t.giftRequestRevision~=s.revision or not gift_armed(t,s) or t.revision~=s.authorizedAt
                or stock~=s.stock or not needs_water() then return finish(s,'arm_changed') end
            return message('ready',s.count,'settling')
        elseif s.phase=='settling' then
            if not s.pollAt or now>=s.pollAt then
                s.pollAt=now+1000
                return status('reconcile')
            end
        elseif s.phase=='reconcile' then
            if t.giftRequestRevision~=s.revision or t.partnerGuid~=s.peer or after(s.authorizedAt,t.revision) then return finish(s,'gift_interrupted') end
            if t.phase=='COMPLETE' then
                if t.reason~='server_confirmed_trade_complete' or t.lastServerStatus~=8 or t.waterGiftArmed
                    or not after(t.completedTrades,s.completed) or not after(t.giftTransportWrites,s.writes)
                    or not exact_gift_items(t,s,donor) then return finish(s,'terms_unverified') end
                s.serverComplete=true
                if after(inv.inventoryRevision,s.inventoryRevision) and stock==s.stock+(donor and -s.count or s.count) then
                    return finish(s,'complete')
                end
            elseif t.phase=='IDLE' and not gift_armed(t,s) then return finish(s,'gift_interrupted') end
            s.phase='settling'
        end
    end
    return {on_event=on_event,step=step}
end

return M
