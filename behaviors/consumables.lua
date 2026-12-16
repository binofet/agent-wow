-- Item choice, reserves, resting and retry timing belong to this editable policy.
-- Inventory supplies exact owned slots, catalog facts and observed use effects.
local M={}
local tuning={drink_below_percent=95,drink_until_percent=100,drink_reserve=0,
              food_reserve=0,automatic_buff_food=true,food_only_in_dungeons=true,
              lease_ms=2000,renew_below_ms=1000,retry_ms=5000,
              health_potion_below_percent=50,mana_potion_below_percent=50,flask_aura_grace_ms=15000,stat_weights={}}
local state={}
local inventory,inventory_sequence,encounter_sequence
-- Rogues prepare buff food outdoors too; absent class choices retain the default.
local classes=assert(encounter_classes,"class policy closure required")
local function number(v) return type(v)=="number" and v==v and v-v==0 end
local function value(v) return tonumber(v) or 0 end
local function guid(v) return type(v)=="string" and #v>0 and v~="0" end
local function newer(a,b) return type(a)=="string" and type(b)=="string" and (#a>#b or #a==#b and a>b) end
local function alive(p) return p and p.present==true and p.aliveKnown==true and p.alive==true end
local function aura(set,id,caster)
  for _,a in ipairs((set or {}).auras or {}) do
    if a.spellId==id and a.positive==true and (not caster or a.casterGuid==caster) and
       (a.durationKnown~=true or value(a.remainingMs)>0) then return a end
  end
end
local function class_consumables(self)
  local class=self and self.classKnown==true and classes.get(self.classId)
  return class and class.consumables or tuning
end

local function nearby_followed_owner(obs,self,owner,policy)
  local nav=obs.navigation
  if not number(policy.drink_follow_yards) or policy.drink_follow_yards<=0 or not number(policy.drink_follow_health_percent) or
     not nav or nav.following~=true or nav.motionUnconfirmed==true or not alive(owner) or
     nav.ownerGuid~=owner.guid or owner.guid==obs.selfGuid or owner.combatKnown~=true or owner.inCombat==true or
     self.combatKnown~=true or self.movementKnown~=true or owner.movementKnown~=true or
     owner.healthKnown~=true or value(owner.maxHealth)<=0 or
     value(owner.health)*100<owner.maxHealth*policy.drink_follow_health_percent then return false end
  if self.positionKnown~=true or self.positionInferred==true or self.mapKnown~=true or self.mapId~=obs.mapId or
     owner.positionKnown~=true or owner.positionInferred==true or owner.positionEstimated==true or
     owner.mapKnown~=true or owner.mapId~=obs.mapId or
     not (number(self.x) and number(self.y) and number(self.z) and number(owner.x) and number(owner.y) and number(owner.z)) then return false end
  local dx,dy,dz=owner.x-self.x,owner.y-self.y,owner.z-self.z
  return dx*dx+dy*dy+dz*dz<=policy.drink_follow_yards^2
end

-- Set each tick by the encounter session: an unengaged enemy or patrol path reaches this body.
local unsafe_here=false
function M.set_unsafe(v) unsafe_here=v==true end
local function quiet(obs,keep_drinking,drink,follow_owner)
  local self=(obs.players or {})[obs.selfGuid]
  if unsafe_here then return false end
  if not alive(self) or self.inCombat==true then return false end
  for _,npc in pairs(obs.targets or {}) do if alive(npc) and npc.engaged==true then return false end end
  local nav=obs.navigation or {}
  local owner=(obs.players or {})[nav.ownerGuid]
  local policy=class_consumables(self)
  if follow_owner or drink and policy.drink_follow_yards and (nav.following==true or owner and owner.moving==true) then
    return policy.drink_follow_yards~=nil and (not follow_owner or follow_owner==nav.ownerGuid) and
      nearby_followed_owner(obs,self,owner,policy)
  end
  if owner and owner.present==true and (owner.inCombat==true or not keep_drinking and (owner.movementKnown~=true or owner.moving==true)) then return false end
  return true
end
local function source_before(a,b)
  if value(a.bag)~=value(b.bag) then return value(a.bag)<value(b.bag) end
  if value(a.slot)~=value(b.slot) then return value(a.slot)<value(b.slot) end
  return (a.itemGuid or "")<(b.itemGuid or "")
end

local function needs_drink(self,requested)
  if self.powerKnown~=true or not number(self.powerType) or value(self.maxPower)<=0 then return nil end
  local threshold=requested=="drink" and 100 or class_consumables(self).drink_below_percent or tuning.drink_below_percent
  return self.powerType==0 and value(self.power)*100/value(self.maxPower)<threshold
end

local function drink_until(self,attempt)
  return attempt.requested=="drink" and 100 or class_consumables(self).drink_until_percent or tuning.drink_until_percent
end

-- The same selector is used by automatic resting and explicit legacy requests.
function M.choose(view,obs,requested,fallback_food)
  if not view or view.sessionId~=obs.sessionId or view.selfGuid~=obs.selfGuid or view.inventoryKnown~=true or
     type(view.consumableContext)~="table" then return end
  local self=(obs.players or {})[obs.selfGuid]
  if not alive(self) then return end
  local want_drink=needs_drink(self,requested)
  local kind=fallback_food and "eat_buff_food" or requested or (want_drink and "drink" or "eat_buff_food")
  if not quiet(obs,false,kind=="drink") then return end
  local set=(view.consumableContext or {}).selfAuras
  local food_count,food_known=0,true
  for _,item in ipairs(view.items or {}) do
    if item.metadataKnown~=true then food_known=false end
    for _,spell in ipairs((item.consumable or {}).spells or {}) do
      if item.metadataKnown==true and spell.foodSupported==true then food_count=food_count+value((item.item or {}).stackCount) end
    end
  end
  local food_only_in_dungeons=tuning.food_only_in_dungeons
  local class_policy=class_consumables(self)
  if class_policy.food_only_in_dungeons~=nil then
    food_only_in_dungeons=class_policy.food_only_in_dungeons
  end
  if kind=="drink" and not want_drink then return end
  if kind=="eat_buff_food" and (not requested and (tuning.automatic_buff_food~=true or
     food_only_in_dungeons and (view.consumableContext or {}).dungeon~=true) or not set or set.complete~=true or (view.consumableContext or {}).foodBuffKnown~=true or (view.consumableContext or {}).foodBuffPresent==true) then return end
  if kind=="drink" and tuning.drink_reserve>0 and
     (view.manaDrinkCount==nil or value(view.manaDrinkCount)<=tuning.drink_reserve) then return end
  if kind=="eat_buff_food" and tuning.food_reserve>0 and (not food_known or food_count<=tuning.food_reserve) then return end
  -- The last bottle can leave the bag while its drink aura is still active.
  local check_drink=kind=="drink" and set and set.targetGuid==obs.selfGuid
  local last=view.lastConsumableUse
  -- DMW 15 Dec: elixirs, flasks and potions share the drink item-use route,
  -- so their receipts also say kind "drink". A Greater Intellect elixir's
  -- hour-long aura read as an active drink and Arlen never drank (0 Drink
  -- casts 17:55-21:15; mana refilled at regen speed, ~3 min). A receipt is a
  -- drink only if its spell is one the item catalog marked drinkSupported
  -- (remembered in state.drinkSpellIds, so a last bottle that left the bag
  -- still counts) or it was this policy's own drink press.
  if check_drink then
    local ids=state.drinkSpellIds
    if type(ids)~="table" then ids={};state.drinkSpellIds=ids end
    for _,item in ipairs(view.items or {}) do
      if item.metadataKnown==true then
        for _,spell in ipairs((item.consumable or {}).spells or {}) do
          if spell.drinkSupported==true and tonumber(spell.spellId) then ids[tostring(tonumber(spell.spellId))]=true end
        end
      end
    end
  end
  local own=state.attempt and state.attempt.kind=="drink" and last and state.attempt.id==last.requestId
  local is_drink=last and last.kind=="drink" and (own or (state.drinkSpellIds or {})[tostring(tonumber(last.spellId))]==true)
  if check_drink and is_drink and aura(set,last.spellId,obs.selfGuid) then
    return nil,"drink_aura_active"
  end
  for _,item in ipairs(view.items or {}) do for _,spell in ipairs((item.consumable or {}).spells or {}) do
    if check_drink and item.metadataKnown==true and spell.drinkSupported==true and aura(set,spell.spellId,obs.selfGuid) then
      return nil,"drink_aura_active"
    end
    if kind=="eat_buff_food" and spell.foodSupported==true and aura(set,spell.foodAuraSpellId) then return end
  end end
  local best
  for _,item in ipairs(view.items or {}) do
    local source=item.item or {}
    if item.metadataKnown==true and (item.consumable or {}).usable==true and guid(source.itemGuid) and value(source.stackCount)>0 then
      for _,spell in ipairs(item.consumable.spells or {}) do
        local supported=kind=="drink" and spell.drinkSupported==true or kind=="eat_buff_food" and spell.foodSupported==true
        if supported then
          local score=value(spell.manaPerTick)
          if kind=="eat_buff_food" then
            score=0
            for _,effect in ipairs(spell.foodEffects or {}) do
              local weight=tuning.stat_weights[effect.miscValue] or 1
              score=score+math.max(0,value(effect.points))*weight
            end
          end
          if not best or score>best.score or score==best.score and source_before(source,best.source) then
            best={kind=kind,source=source,spellId=spell.spellId,auraId=kind=="drink" and spell.spellId or spell.foodAuraSpellId,
                  score=score,inventoryRevision=view.inventoryRevision}
          end
        end
      end
    end
  end
  if not best and kind=="drink" and not requested then return M.choose(view,obs,nil,true) end
  return best
end

-- Weapon enhancements: out of combat, keep a temporary weapon enchantment up.
-- The native module owns weapon compatibility, the finite interaction lease and
-- the observed enchantment-replacement proof. This selector only chooses one
-- exact carried source and one exact equipped target, then spaces retries; it
-- never presses twice for the same intent and does not loop on refusal.
-- Native sub-slot 1 is the temporary enchantment; sub-slot 0 is permanent.
local function temp_enchantment_missing(details)
  if type(details)~="table" or not number(details.idKnownMask) then return false end
  if math.floor(details.idKnownMask/2)%2~=1 then return false end
  for _,row in ipairs(details.enchantments or {}) do
    if value(row.slot)==1 and value(row.id)>0 then return false end
  end
  return true
end

function M.choose_enhancement(view,obs,now)
  if not view or view.sessionId~=obs.sessionId or view.selfGuid~=obs.selfGuid or view.inventoryKnown~=true then return end
  if view.active==true then return end
  if now and state.enhancementRetryAt and now<state.enhancementRetryAt then return end
  if not quiet(obs,false,false) then return end
  local source,spell
  for _,item in ipairs(view.items or {}) do
    local use=item.enhancementUse
    local src=item.item or {}
    if item.metadataKnown==true and type(use)=="table" and value(use.enchantmentSlot)==1 and value(use.spellId)>0 and
       guid(src.itemGuid) and value(src.stackCount)>0 then
      source={bag=value(src.bag),slot=value(src.slot),itemGuid=src.itemGuid,entry=value(src.entry),stackCount=value(src.stackCount)}
      spell=value(use.spellId)
      break
    end
  end
  if not source then return end
  for _,slot in ipairs({15,16}) do
    for _,eq in ipairs(view.equipment or {}) do
      if eq.slot==slot and type(eq.itemGuid)=="string" and eq.itemGuid~="0" and value(eq.entry)>0 and
         temp_enchantment_missing(eq.enhancementDetails) then
        return {capability="apply_item_enhancement",sessionId=obs.sessionId,selfGuid=obs.selfGuid,
          visitRevision=view.worldVisitRevision,requestId="enhance_"..tostring(obs.selfGuid).."_"..tostring(now),
          expectedRevision=view.revision,expectedInventoryRevision=view.inventoryRevision,
          source=source,spellId=spell,expectedEquipmentRevision=view.equipmentRevision,
          equipmentSlot=slot,equippedItemGuid=eq.itemGuid,equippedEntry=value(eq.entry),
          expectedEnchantmentId=0}
      end
    end
  end
  return end

-- PR 3: elixirs, flasks and combat potions. The Go item-use path accepts
-- subclass 1/2/3 consumables through the same exact-item-use route as drinks;
-- the PR 2 category observation (spell.category) tells this policy what each
-- carried item is. These selectors decide WHEN to press - at most one press per
-- decision, spaced, and never a flask stacked with elixirs. Whether a press
-- lands is the realm's to resolve, never a Go permission check.

-- One carried, usable item whose on-use spell carries the given observed category.
local function find_by_category(view,category)
  for _,item in ipairs(view.items or {}) do
    if item.metadataKnown==true then
      for _,spell in ipairs((item.consumable or {}).spells or {}) do
        if spell.category==category then
          local source=item.item or {}
          if guid(source.itemGuid) and value(source.stackCount)>0 then
            return {source={bag=value(source.bag),slot=value(source.slot),itemGuid=source.itemGuid,
                    entry=value(source.entry),stackCount=value(source.stackCount)},
                    spellId=spell.spellId,cooldownMs=value(spell.categoryCooldownMs)}
          end
        end
      end
    end
  end
end

local function consume_action(view,obs,now,found,tag)
  local id="consume_" .. tostring(obs.selfGuid) .. "_" .. tostring(tag) .. "_" .. tostring(now)
  return {capability="consume",sessionId=obs.sessionId,selfGuid=obs.selfGuid,kind="drink",
    requestId=id,
    source=found.source,spellId=found.spellId,expectedInventoryRevision=view.inventoryRevision}
end

-- Out of combat before pulls: one flask, or else one battle and one guardian
-- elixir; never a flask together with elixirs (a flask occupies both elixir
-- slots). A flask press holds elixirs off until its aura is observed or a grace
-- window expires, so a delayed flask aura can never be stacked with an elixir.
function M.choose_elixir_or_flask(view,obs,now)
  if not view or view.sessionId~=obs.sessionId or view.selfGuid~=obs.selfGuid or view.inventoryKnown~=true then return end
  if type(view.consumableContext)~="table" then return end
  if view.active==true then return end
  if now and state.elixirRetryAt and now<state.elixirRetryAt then return end
  if not quiet(obs,false,false) then return end
  local ctx=view.consumableContext
  if ctx.flaskAuraActive==true then state.flaskPendingUntil=nil; return end
  if state.flaskPendingUntil and now and now<state.flaskPendingUntil then return end
  local battle=ctx.battleElixirAuraActive==true
  local guardian=ctx.guardianElixirAuraActive==true
  if battle and guardian then return end
  if not battle and not guardian then
    local flask=find_by_category(view,"flask")
    if flask then
      state.flaskPendingUntil=now+(tuning.flask_aura_grace_ms or 15000)
      return consume_action(view,obs,now,flask,"flask")
    end
  end
  if not battle then
    local b=find_by_category(view,"battle_elixir")
    if b then return consume_action(view,obs,now,b,"battle") end
  end
  if not guardian then
    local g=find_by_category(view,"guardian_elixir")
    if g then return consume_action(view,obs,now,g,"guardian") end
  end
  return end

-- In combat: healing potion at low health (every class), mana potion at low mana
-- (mana users; class consumables tune the thresholds). Healing and mana potions
-- share the observed potion cooldown category, so one shared cooldown is tracked.
function M.choose_combat_potion(view,obs,now)
  if not view or view.sessionId~=obs.sessionId or view.selfGuid~=obs.selfGuid or view.inventoryKnown~=true then return end
  if view.active==true then return end
  local self=(obs.players or {})[obs.selfGuid]
  if not alive(self) or self.inCombat~=true then return end
  if now and state.potionCooldownUntil and now<state.potionCooldownUntil then return end
  local policy=class_consumables(self)
  if self.healthKnown==true and value(self.maxHealth)>0 then
    local below=policy.health_potion_below_percent
    if below==nil then below=tuning.health_potion_below_percent end
    if value(self.health)*100<value(self.maxHealth)*below then
      local p=find_by_category(view,"health_restore")
      if p then return {action=consume_action(view,obs,now,p,"heal"),cooldownMs=p.cooldownMs} end
    end
  end
  if self.powerKnown==true and number(self.powerType) and self.powerType==0 and value(self.maxPower)>0 then
    local below=policy.mana_potion_below_percent
    if below==nil then below=tuning.mana_potion_below_percent end
    if value(self.power)*100<value(self.maxPower)*below then
      local p=find_by_category(view,"mana_restore")
      if p then return {action=consume_action(view,obs,now,p,"mana"),cooldownMs=p.cooldownMs} end
    end
  end
  return end

local function custody(frame,obs,mode)
  return {capability="movement_owner",sessionId=frame.session_id,selfGuid=obs.selfGuid,
    owner=state.owner,mode=mode,leaseMs=tuning.lease_ms,token=state.token}
end
local function release(frame,obs,available,phase,retire)
  if retire~=nil then state.keepAttempt=not retire and state.attempt and state.attempt.sent end
  state.phase=phase
  state.finished=true
  if state.token and available then return {phase=phase,action=custody(frame,obs,"release")} end
  if not state.token and not state.leaseUnknown then
    if state.keepAttempt then state.restAbandoned=true else state.attempt=nil end
    state.owner=nil;state.finished=nil;state.keepAttempt=nil
  end
  return {phase=phase}
end

function M.on_event(event)
  if event.kind=="inventory_observation" then inventory,inventory_sequence=event.value,event.sequence end
  if event.kind=="encounter_observation" then encounter_sequence=event.sequence end
  if event.kind=="consumable_request" then
    local kind=(event.value or {}).kind
    if kind=="drink" or kind=="eat_buff_food" then state.requested=kind end
  end
  local r=event.receipt
  local p=r and r.payload or {}
  if state.owner and p.capability=="movement_owner" and p.owner==state.owner then
    if r.outcome=="confirmed" then
      if p.mode=="release" then
        state.token=nil;state.leaseUnknown=nil
        if state.keepAttempt then state.restAbandoned=true else state.attempt=nil end
        state.owner=nil;state.finished=nil;state.keepAttempt=nil
      elseif p.result and guid(p.result.token) then state.token=p.result.token;state.leaseUnknown=nil end
    elseif r.outcome=="settled_unverified" then state.token=nil;state.leaseUnknown=true;state.phase="movement_lease_unconfirmed"
    elseif r.outcome=="not_dispatched" or r.outcome=="failed" then state.phase="movement_lease_refused" end
  elseif p.capability=="consume" and state.attempt and p.requestId==state.attempt.id then
    if r.outcome=="not_dispatched" or r.outcome=="failed" then state.finished=true;state.keepAttempt=false;state.retryNeeded=true;state.phase="use_not_dispatched"
    else state.attempt.sent=true;state.phase="awaiting_consumption_and_aura" end
  end
  return true
end

-- Protect only this body's positively observed, ongoing drink. Unknown item
-- outcomes alone grant no extra priority and retain their original custody.
function M.active_drink(frame,obs)
  local attempt,view=state.attempt,inventory
  local owner=(obs.navigation or {}).movementOwner or {}
  if not attempt or attempt.kind~="drink" or not attempt.sent or state.finished or state.restAbandoned or
     state.session~=frame.session_id or state.self~=obs.selfGuid or attempt.visit~=obs.visitId or
     not view or view.sessionId~=frame.session_id or view.selfGuid~=obs.selfGuid or
     inventory_sequence~=(frame.input.observationSequences or {}).inventory or not quiet(obs,true,true,attempt.followOwner) or
     owner.active~=true or not (state.token and owner.owner==state.owner or attempt.waitOwner and owner.owner==attempt.waitOwner) then return false end
  local receipt,set=view.lastConsumableUse,(view.consumableContext or {}).selfAuras
  local self=(obs.players or {})[obs.selfGuid] or {}
  return receipt and receipt.requestId==attempt.id and receipt.serverRejected~=true and
    receipt.inventoryConfirmed==true and receipt.auraObserved==true and set and set.targetGuid==obs.selfGuid and
    aura(set,attempt.spellId,obs.selfGuid)~=nil and self.powerKnown==true and self.powerType==0 and
    value(self.maxPower)>0 and value(self.power)*100<value(self.maxPower)*drink_until(self,attempt) or false
end

function M.decide(frame,obs,available,wait_owner)
  local view=inventory
  if not view or view.sessionId~=frame.session_id or view.selfGuid~=obs.selfGuid then return {phase="inventory_context_unavailable"} end
  if not frame.clock or not number(frame.clock.monotonicMs) or type((obs.navigation or {}).movementOwner)~="table" then
    return {phase="clock_or_movement_lease_unavailable"}
  end
  local now=frame.clock.monotonicMs
  local owner=(obs.navigation or {}).movementOwner
  if state.session and (state.session~=frame.session_id or state.self~=obs.selfGuid) then state={};return {phase="body_changed"} end
  state.session,state.self=frame.session_id,obs.selfGuid
  if state.owner and owner.active==true and owner.owner~=state.owner then
    state.token=nil;state.leaseUnknown=nil;state.owner=nil
    if state.attempt and state.attempt.sent then state.restAbandoned=true else state.attempt=nil end
    return {phase="movement_owner_replaced"}
  end
  if state.owner and owner.active~=true then
    state.token=nil;state.leaseUnknown=nil
    if state.finished then
      if state.keepAttempt then state.restAbandoned=true else state.attempt=nil end
      state.owner=nil;state.finished=nil;state.keepAttempt=nil
    end
  end
  if state.finished then
    if state.retryNeeded then state.retryAt=now+tuning.retry_ms;state.retryNeeded=nil end
    return release(frame,obs,available,state.phase or "finished")
  end
  local attempt=state.attempt
  local held_wait=owner.active==true and wait_owner==owner.owner and wait_owner or nil
  if attempt and attempt.waitOwner and attempt.issued and not attempt.sent then
    return {phase="awaiting_item_receipt",hold=held_wait==attempt.waitOwner}
  end
  if attempt and attempt.waitOwner and attempt.waitOwner~=held_wait and not attempt.sent then
    return release(frame,obs,available,"wait_anchor_released",true)
  end
  local interrupted=attempt and (attempt.visit~=obs.visitId or not quiet(obs,M.active_drink(frame,obs),attempt.kind=="drink",attempt.followOwner))
  if attempt and attempt.sent then
    local receipt=view.lastConsumableUse
    local set=(view.consumableContext or {}).selfAuras
    local use_aura=aura(set,attempt.spellId)
    -- A terminal receipt for this item survives the original rest position.
    if receipt and receipt.requestId==attempt.id and inventory_sequence==(frame.input.observationSequences or {}).inventory then
      if receipt.serverRejected==true then state.retryAt=now+tuning.retry_ms;return release(frame,obs,available,"server_rejected",true) end
      attempt.sawUseAura=attempt.sawUseAura or use_aura~=nil
      if receipt.inventoryConfirmed==true and receipt.auraObserved==true then
        if attempt.kind=="eat_buff_food" then return release(frame,obs,available,"food_buff_observed",true) end
        local self=(obs.players or {})[obs.selfGuid] or {}
        if self.powerKnown==true and self.powerType==0 and value(self.maxPower)>0 and value(self.power)*100>=value(self.maxPower)*drink_until(self,attempt) then
          return release(frame,obs,available,"mana_restored",true)
        end
        if set and set.targetGuid==obs.selfGuid and set.complete==true and not use_aura then return release(frame,obs,available,"drink_aura_ended",true) end
      end
      if not interrupted and receipt.inventoryConfirmed==true and set and set.complete==true and
         newer(set.revision,receipt.baselineAuraRevision) and not use_aura and not aura(set,attempt.auraId) then
        state.retryAt=now+tuning.retry_ms
        return release(frame,obs,available,"consumed_rest_interrupted",true)
      end
    end
    if interrupted then return release(frame,obs,available,"rest_interrupted",false) end
    -- An ambiguous write remains this exact private intent across reload. It
    -- never monopolizes the global action ledger or repeats the item use.
    if state.token and available and value(owner.remainingMs)<=tuning.renew_below_ms then
      if use_aura then return {phase=state.phase,hold=true,action=custody(frame,obs,"renew")} end
      return release(frame,obs,available,"consumable_effect_unverified",false)
    end
    return {phase=state.phase,hold=state.token~=nil and not state.restAbandoned}
  end
  if interrupted then return release(frame,obs,available,"rest_interrupted",true) end
  -- Review 853: make a refused drink visible (a body holding a task is not moved by the proximity guard).
  if not attempt and unsafe_here then return {phase="unsafe_to_drink"} end
  if not available then return {phase=state.phase} end
  if not attempt then
    if owner.active==true and not held_wait then return {phase="other_movement_owner"} end
    if state.retryAt and now<state.retryAt then return {phase="retry_wait"} end
    local choice,reason=M.choose(view,obs,state.requested)
    if not choice then
      if view.inventoryKnown==true and (view.consumableContext or {}).bodyReady==true then state.requested=nil end
      local enh=M.choose_enhancement(view,obs,now)
      if enh then
        state.enhancementRetryAt=now+tuning.retry_ms
        return {phase="applying_item_enhancement",action=enh}
      end
      local elixir=M.choose_elixir_or_flask(view,obs,now)
      if elixir then
        state.elixirRetryAt=now+tuning.retry_ms
        return {phase="using_elixir_or_flask",action=elixir}
      end
      local potion=M.choose_combat_potion(view,obs,now)
      if potion then
        state.potionCooldownUntil=now+(value(potion.cooldownMs)>0 and potion.cooldownMs or tuning.retry_ms)
        return {phase="using_combat_potion",action=potion.action}
      end
      return {phase=reason or "no_consumable_needed_or_available"}
    end
    choice.id="consume_"..tostring(frame.cursor).."_"..tostring(now)
    choice.visit=obs.visitId
    choice.requested=state.requested
    choice.waitOwner=held_wait
    local followed=obs.players[(obs.navigation or {}).ownerGuid]
    if choice.kind=="drink" and class_consumables(obs.players[obs.selfGuid]).drink_follow_yards and obs.navigation.following==true and followed then
      choice.followOwner=followed.guid
    end
    state.restAbandoned=nil;state.attempt=choice;state.requested=nil;attempt=choice
    if not held_wait then state.owner="consumable:"..choice.id end
  end
  if state.leaseUnknown then return {phase="movement_lease_unconfirmed",hold=true} end
  if not state.token and not held_wait then
    if owner.active==true then return {phase="other_movement_owner"} end
    if state.phase=="movement_lease_refused" then
      local self=obs.players[obs.selfGuid]
      if frame.input.kind~="encounter" or not encounter_sequence or frame.input.observationSequence~=encounter_sequence or
         inventory_sequence~=(frame.input.observationSequences or {}).inventory then
        return {phase="awaiting_current_rest_facts"}
      end
      if attempt.kind=="drink" then
        local needed=needs_drink(self,attempt.requested)
        if needed==nil then return {phase="awaiting_current_rest_facts"} end
        if not needed then return release(frame,obs,available,"rest_no_longer_needed",true) end
      end
      -- A refused STOP cannot reserve another turn from an unlocated body.
      -- A positively observed moving body can still use the lease to stop.
      local located=self.positionKnown==true and self.positionInferred~=true and self.movementKnown==true
      if obs.navigation.motionUnconfirmed==true or not (located or (view.consumableContext or {}).bodyReady==true) then
        return {phase="awaiting_rest_position"}
      end
    end
    return {phase="acquiring_rest_position",hold=true,selectedKind=attempt.kind,requestId=attempt.id,action=custody(frame,obs,"acquire")}
  end
  if inventory_sequence~=(frame.input.observationSequences or {}).inventory then return {phase="awaiting_current_inventory",hold=true} end
  if not (view.consumableContext or {}).bodyReady then return {phase="awaiting_stationary_body",hold=true} end
  -- Custody may have required several observations. Re-run this same selector
  -- against the current facts/source before the first irreversible item use.
  local selected,reason=M.choose(view,obs,attempt.requested)
  if not selected then return release(frame,obs,available,reason or "rest_no_longer_needed",true) end
  selected.id,selected.visit,selected.requested=attempt.id,attempt.visit,attempt.requested
  selected.waitOwner,selected.followOwner=attempt.waitOwner,attempt.followOwner
  state.attempt=selected;attempt=selected
  return {phase="using_selected_item",hold=true,action={capability="consume",sessionId=frame.session_id,selfGuid=obs.selfGuid,
    kind=attempt.kind,requestId=attempt.id,source=attempt.source,spellId=attempt.spellId,expectedInventoryRevision=attempt.inventoryRevision}}
end

function M.commit_wait_use(action)
  local attempt=state.attempt
  if attempt and attempt.waitOwner and action and action.capability=="consume" and action.requestId==attempt.id then
    attempt.issued=true
  end
end

function M.export_state() return {version=1,data=state} end
function M.import_state(checkpoint)
  if checkpoint.version~=1 or type(checkpoint.data)~="table" then return false end
  state=checkpoint.data;inventory=nil;inventory_sequence=nil;encounter_sequence=nil;return true
end
return M
