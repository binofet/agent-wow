-- Canonical warlock gameplay choices. Shared algorithms consume this module.
-- Lua owns every decision here: which demon to keep out, every pet-bar press
-- (attack, Seduction, Spell Lock, Torment, Sacrifice, react state, autocast)
-- and the warlock's own rotation. Go only transmits the chosen press
-- (cast_spell / pet_action) and reports what the realm did.
local M={}
M.id=9; M.name="warlock"
M.power_type=0; M.max_armor=1
M.can_resurrect=false
M.cloth_caster=true
M.prefer_behind=false
M.gear={}
M.spells={}
M.buffs={reserve_fraction=.30}
M.consumables={}
M.follow_offset={1,-5.2}
M.practice={required_families={686},scenario="coldridge",combat="caster",power_type=0}
M.reward_stats={[0]=.02,[1]=.01,[5]=4,[6]=3,[7]=2,[18]=3,[21]=3,[30]=3,[31]=3,[32]=3,[36]=3,[41]=2,[42]=5,[43]=3,[45]=5,[46]=1,[47]=1}
M.caster_prior={capability="offense",anchor_healing=false}
M.pull_tuning={health_percent=95,base_mana_percent=60}
M.pack_spells={{family=5740,radius=8}}
function M.buff_group(s,helpers)
 local f=s.familyFlags or {}
 if s.familySet==5 and (helpers.has(f[2],536870944) or helpers.has(f[3],16)) then return 2 end
end
function M.pull_ready(self,tools)
    local uint=tools.uint
    local wait={kind="wait",spellId=0}
    local tuning=M.pull_tuning
    if type(tuning)~="table" or not uint(tuning.health_percent) or tuning.health_percent>100 or
       not uint(tuning.base_mana_percent) or tuning.base_mana_percent>100 or
       self.healthKnown~=true or not uint(self.health) or
       not uint(self.maxHealth) or self.maxHealth==0 or self.health>self.maxHealth or
       self.powerKnown~=true or self.powerType~=0 or not uint(self.power) or
       self.baseManaKnown~=true or not uint(self.baseMana) or self.baseMana==0 then return wait end
    -- uint32 observations multiplied by a percentage remain exact Lua numbers.
    local mana=math.floor((self.baseMana*tuning.base_mana_percent+99)/100)
    if self.health*100<self.maxHealth*tuning.health_percent or self.power<mana then return wait end
    return {kind="ready",spellId=0}
end

M.controls={banish={automatic=false,secondary_only=true,aura_ranks={[710]=true,[18647]=true}}}

---------------------------------------------------------------------------
-- Demons. Summon spell family (first rank) and CreatureFamily.dbc id.
---------------------------------------------------------------------------
M.demons={
 imp={summon=688,family=23,shard=false},
 voidwalker={summon=697,family=16,shard=true},
 succubus={summon=712,family=17,shard=true},
 felhunter={summon=691,family=15,shard=true},
 felguard={summon=30146,family=29,shard=true},
}
local demon_by_family={}
for name,d in pairs(M.demons) do demon_by_family[d.family]=name end
-- Default pet for a 5-man party by spec (first learned wins). Destruction
-- keeps the Imp (Blood Pact for the party, Firebolt, Empowered Imp);
-- Affliction the Felhunter (Fel Intelligence, Spell Lock); Demonology the
-- Felguard. The Imp is free and always the last resort.
M.pet_preference={
 destruction={"imp","felhunter","succubus","voidwalker"},
 affliction={"felhunter","imp","succubus","voidwalker"},
 demonology={"felguard","felhunter","imp","succubus","voidwalker"},
 leveling={"imp","voidwalker","felhunter","succubus"},
}
-- Pet-bar spell IDs (every 3.3.5 rank the pet bar can report).
local pet_ability={}
local function abilities(name,ids) for _,id in ipairs(ids) do pet_ability[id]=name end end
abilities("firebolt",{3110,7799,7800,7801,7802,11762,11763,27267,47964})
abilities("blood_pact",{6307,7804,7805,11766,11767,27268,47982})
abilities("fire_shield",{2947,8316,8317,11770,11771,27269,47983})
abilities("phase_shift",{4511})
abilities("torment",{3716,7809,7810,7811,11774,11775,27270,47984})
abilities("suffering",{17735,17750,17751,17752,27271,33701,47989,47990})
abilities("sacrifice",{7812,19438,19440,19441,19442,19443,27273,47985,47986})
abilities("consume_shadows",{17767,17850,17851,17852,17853,17854,27272,47987,47988})
abilities("lash_of_pain",{7814,7815,7816,11778,11779,11780,27274,47991,47992})
abilities("seduction",{6358})
abilities("soothing_kiss",{6360,7813,11784,11785,27275})
abilities("lesser_invisibility",{7870})
abilities("spell_lock",{19244,19647})
abilities("devour_magic",{19505,19731,19734,19736,27276,27277,48011})
abilities("shadow_bite",{54049,54050,54051,54052,54053})
abilities("fel_intelligence",{54424,57564,57565,57566,57567})
abilities("cleave",{30213,30219,30223,47994})
abilities("intercept",{30151,30194,30198,47996})
abilities("anguish",{33698,33699,33700,47993})
M.pet_ability=pet_ability
-- Own cooldown memory for pet presses (the bar's cooldown is only a snapshot).
M.pet_cooldown_ms={seduction=1500,spell_lock=24000,torment=5000,sacrifice=60000,suffering=120000,intercept=30000,anguish=5000}
-- Autocast the warlock manages. With a tank in the party, taunts and
-- Seduction stay manual so the pet never steals threat or CCs a kill target;
-- Phase Shift and Lesser Invisibility would take the pet out of the fight.
-- A demon's party aura and its ordinary attack are always on: a taught or
-- freshly summoned demon can arrive with every autocast off, which leaves the
-- Imp without Blood Pact and Firebolt.
-- Anything not listed keeps the realm's/player's own setting.
M.autocast={
 grouped={seduction=false,torment=false,suffering=false,anguish=false,phase_shift=false,lesser_invisibility=false,
  blood_pact=true,firebolt=true,fel_intelligence=true,shadow_bite=true,lash_of_pain=true,cleave=true},
 solo={seduction=false,torment=true,suffering=false,anguish=true,phase_shift=false,lesser_invisibility=false,
  blood_pact=true,firebolt=true,fel_intelligence=true,shadow_bite=true,lash_of_pain=true,cleave=true},
}
M.autocast_order={"blood_pact","firebolt","fel_intelligence","shadow_bite","lash_of_pain","cleave",
 "seduction","torment","suffering","anguish","phase_shift","lesser_invisibility"}

M.tuning={
 life_tap_mana_fraction=0.30, life_tap_min_health_fraction=0.65,
 death_coil_health_fraction=0.35, sacrifice_health_fraction=0.30,
 shadowburn_target_fraction=0.20, drain_soul_target_fraction=0.15, shard_reserve=3,
 dot_min_target_fraction=0.30, immolate_min_target_fraction=0.25,
 curse_min_target_fraction=0.40, curse_min_target_health_ratio=1.0,
 seduce_min_target_fraction=0.50, seduce_duration_ms=15000, seduce_grace_ms=2000,
 spell_lock_min_remaining_ms=300, pet_attack_refresh_ms=10000, pet_press_settle_ms=1200,
 summon_settle_ms=15000, summon_failures_per_visit=2,
 dot_settle_ms=3000, curse_coe_ms=300000, curse_agony_ms=24000,
}
M.profiles={
 destruction={"curse","immolate","conflagrate","chaos_bolt","corruption","incinerate","shadow_bolt"},
 affliction={"curse","haunt","unstable_affliction","corruption","immolate","shadow_bolt"},
 demonology={"curse","corruption","immolate","shadow_bolt"},
 leveling={"curse","immolate","corruption","shadow_bolt"},
}
local family_of={immolate=348,conflagrate=17962,chaos_bolt=50796,corruption=172,incinerate=29722,shadow_bolt=686,
 haunt=48181,unstable_affliction=30108,agony=980,elements=1490,shadowburn=17877,drain_soul=1120,life_tap=1454,
 death_coil=6789,soul_fire=6353}
M.family_of=family_of

local state={}
local inventory
local proposed
local function number(v) local n=tonumber(v);return n and n==n and n-n==0 and n or nil end
local function fraction(u) local h,m=number(u and u.health),number(u and u.maxHealth)
 if u and u.healthKnown==true and h and m and m>0 then return h/m end end
local function alive(u) return type(u)=="table" and u.present~=false and u.aliveKnown==true and u.alive==true end
local function fresh(obs)
 if state.session~=obs.sessionId or state.self~=obs.selfGuid then
  state={session=obs.sessionId,self=obs.selfGuid,cooldowns={},petPress={},applied={},summonFailures={}}
 end
 if state.visit~=obs.visitId then state.visit=obs.visitId;state.summonFailures={};state.seduce=nil;state.petAttack=nil end
end

-- Highest ready learned rank of a spell family.
local function rank(obs,family,now,opts)
 opts=opts or {}
 if now<(state.cooldowns[tostring(family)] or 0) then return end
 local best
 for key,r in pairs(obs.spells or {}) do
  local id=number(key)
  if id and id>0 and id<=4294967295 and id%1==0 and r.known==true and r.metadataKnown==true and r.familyId==family and
     r.ready==true and r.available==true and (opts.instant~=true or (number(r.castTimeMs) or 0)==0) then
   if not best or (r.rank or 0)>(best.row.rank or 0) or r.rank==best.row.rank and id<best.id then best={id=id,row=r} end
  end
 end
 return best
end
local function learned(obs,family)
 for _,r in pairs(obs.spells or {}) do if r.known==true and r.familyId==family then return true end end
 return false
end
function M.spec(obs,intent)
 if intent and M.profiles[intent.spec] then return intent.spec end
 if learned(obs,17962) or learned(obs,17877) or learned(obs,50796) then return "destruction" end
 if learned(obs,48181) or learned(obs,30108) then return "affliction" end
 if learned(obs,30146) then return "demonology" end
 return "leveling"
end
local function in_range(self,target,row)
 if self.positionKnown~=true or target.positionKnown~=true or self.mapKnown==false or target.mapKnown==false or
    self.mapId~=target.mapId then return false end
 local dx,dy,dz=(number(target.x) or 0)-(number(self.x) or 0),(number(target.y) or 0)-(number(self.y) or 0),(number(target.z) or 0)-(number(self.z) or 0)
 local d=math.sqrt(dx*dx+dy*dy+dz*dz)
 return d>=(number(row.minRange) or 0) and d<=(number(row.maxRange) or 0)
end
local function facing(self,target)
 local o=number(self.orientation)
 if not o then return false end
 return ((number(target.x) or 0)-(number(self.x) or 0))*math.cos(o)+((number(target.y) or 0)-(number(self.y) or 0))*math.sin(o)>=0
end
local function distance(a,b)
 if a.positionKnown~=true or b.positionKnown~=true then return end
 return math.sqrt(((number(a.x) or 0)-(number(b.x) or 0))^2+((number(a.y) or 0)-(number(b.y) or 0))^2+((number(a.z) or 0)-(number(b.z) or 0))^2)
end
local function has_family(target,family)
 for _,f in ipairs(target.ownDamageFamilies or {}) do if f==family then return true end end
 return false
end
local function shards()
 local v=inventory
 if not v or v.sessionId~=state.session or v.selfGuid~=state.self or v.inventoryKnown~=true then return nil end
 local n=0
 for _,bag in ipairs(v.inventoryBags or {}) do for _,slot in ipairs(bag.slots or {}) do
  if slot.metadataKnown==true and slot.entry==6265 then n=n+(number(slot.stackCount) or 0) end
 end end
 return n
end
M.shards=shards

-- The observed pet: nil when this client does not reflect pets.
function M.pet_view(obs)
 local p=obs.pet
 if type(p)~="table" or p.supported~=true then return nil end
 local view={guid=nil,family=number(p.family) or 0,react=number(p.reactState),command=number(p.commandState),spells={},autocast={},revision=tostring(p.revision or "0")}
 if p.known==true and p.petGuid and p.petGuid~="0" then view.guid=tostring(p.petGuid) end
 view.name=view.guid and demon_by_family[view.family] or nil
 for _,s in ipairs(p.spells or {}) do
  local id=number(s.spellId)
  local name=id and pet_ability[id]
  if name and (not view.spells[name] or id>view.spells[name]) then view.spells[name]=id;view.autocast[name]=s.autocast==true end
 end
 return view
end

-- Party facts for pet planning. A tank is Lua's own reading of the group:
-- an explicit intent.tankGuid, else the leader or first online member of a
-- tanking class (warrior, paladin, death knight, druid).
local tank_classes={[1]=true,[2]=true,[6]=true,[11]=true}
function M.party(obs,intent)
 local group=(obs.party or {}).group or {}
 local out={grouped=false,tank=nil,members={}}
 if group.known==true and group.inGroup==true then
  for _,m in ipairs(group.members or {}) do
   local g=tostring(m.guid)
   if g~=obs.selfGuid and m.online==true then out.grouped=true;out.members[g]=true end
  end
 end
 if intent and intent.tankGuid then out.tank=tostring(intent.tankGuid)
 elseif out.grouped then
  local leader=tostring(group.leaderGuid or "0")
  local lp=(obs.players or {})[leader]
  if out.members[leader] and lp and lp.classKnown==true and tank_classes[lp.classId] then out.tank=leader
  else
   for g in pairs(out.members) do
    local p=(obs.players or {})[g]
    if p and p.classKnown==true and tank_classes[p.classId] and (not out.tank or g<out.tank) then out.tank=g end
   end
  end
 end
 return out
end

-- Which demon should be out. Order of authority: a live owner command
-- (state.petOverride), intent.pet, then the situation: no tank in the party
-- means the Voidwalker off-tanks; an intent asking for crowd control brings
-- the Succubus; otherwise the spec's damage/utility default.
function M.choose_pet(obs,intent,party)
 intent=intent or {}
 local function known(name) local d=M.demons[name];return d and learned(obs,d.summon) end
 local function failed(name) return (state.summonFailures or {})[name] and state.summonFailures[name]>=M.tuning.summon_failures_per_visit end
 local function ok(name) return name and known(name) and not failed(name) end
 if ok(state.petOverride) then return state.petOverride,"owner_command" end
 if ok(intent.pet) then return intent.pet,"intent" end
 if not party.tank and ok("voidwalker") then return "voidwalker",party.grouped and "no_tank_in_party" or "solo_off_tank" end
 if (intent.petCrowdControl==true or intent.pet_cc==true) and ok("succubus") then return "succubus","crowd_control_requested" end
 for _,name in ipairs(M.pet_preference[M.spec(obs,intent)] or M.pet_preference.leveling) do
  if ok(name) then return name,"spec_default" end
 end
end

local function base(obs,sequence)
 return {sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,observationSequence=sequence}
end
local function cast(obs,sequence,spell,target)
 local a=base(obs,sequence)
 a.capability="cast_spell";a.spellId=spell
 if target then a.targetGuid=target;a.targets={mask=2,objectGuid=target}
 else a.targetGuid=obs.selfGuid;a.targets={} end
 return a
end
local function pet_press(obs,sequence,pet,kind,value,target,enabled)
 local a=base(obs,sequence)
 a.capability="pet_action";a.petGuid=pet.guid;a.kind=kind;a.value=value;a.targetGuid=target or "0"
 if kind=="autocast" then a.enabled=enabled==true end
 return a
end
local function press_key(pet,kind,value,target) return pet.guid..":"..kind..":"..tostring(value)..":"..tostring(target or "0") end
local function recently(key,now,ms) local at=state.petPress[key];return at and now-at<ms end

-- The Warsong Imp may seek enemies even before a victim is observed.
-- A packet write is not a new pet bar. Commit one reaction per observed
-- Imp per visit and do not repeat Attack while the same focus remains selected.
local function warsong_imp(obs,pet)
 return obs.mapId==489 and pet and pet.name=="imp" and pet.revision~="0"
end
local function imp_order(frame,obs,sequence,pet,now,focus)
 if #(frame.pending or {})>0 or obs.targetProtectionOverflow or focus and focus.protected then return end
 for _,r in ipairs(frame.retainedUnknownActions or {}) do
  local a=r.action or {}
  if a.capability=="pet_action" and a.visitId==obs.visitId and a.petGuid==pet.guid then return end
 end
 local key=press_key(pet,"reaction",2)
 if (pet.react==0 or pet.react==1) and state.petPress[key]~=obs.visitId then
  local a=pet_press(obs,sequence,pet,"reaction",2)
  proposed={action=a,kind="reaction",key=key,revision=obs.visitId}
  return a
 end
 local last=state.petAttack
 if focus and focus.player and focus.present and focus.mapKnown and focus.mapId==489 and
    (not last or last.pet~=pet.guid or last.target~=focus.guid) then
  local attack=press_key(pet,"command",2,focus.guid)
  if recently(attack,now,M.tuning.pet_press_settle_ms) then return end
  local a=pet_press(obs,sequence,pet,"command",2,focus.guid)
  proposed={action=a,kind="pet",key=attack,now=now,attack=focus.guid}
  return a
 end
end

-- Out-of-combat upkeep: keep the right demon out, keep it from pulling,
-- and set autocast for the party situation. Returns one press or nil.
function M.idle(frame,obs,sequence,intent,following)
 proposed=nil
 local self=(obs.players or {})[obs.selfGuid]
 local now=frame and frame.clock and number(frame.clock.monotonicMs)
 if not now or not alive(self) or self.classKnown~=true or self.classId~=M.id then return end
 fresh(obs)
 local pet=M.pet_view(obs)
 if not pet then return end -- An older client cannot show the pet; never summon blindly.
 intent=intent or {}
 local party=M.party(obs,intent)
 if warsong_imp(obs,pet) then
  local order=imp_order(frame,obs,sequence,pet,now)
  if order then return order end
 end
 local want,reason=M.choose_pet(obs,intent,party)
 state.petPlan={want=want,reason=reason,have=pet.name,tank=party.tank}
 local summoning=state.summon and state.summon.visit==obs.visitId and now-state.summon.at<M.tuning.summon_settle_ms
 if summoning and pet.name==state.summon.name then state.summon=nil;summoning=false end
 if not warsong_imp(obs,pet) and want and pet.name~=want and not summoning and self.combatKnown==true and self.inCombat~=true and
    self.movementKnown==true and self.moving~=true and #(frame.pending or {})==0 then
  local d=M.demons[want]
  -- A shard demon replacing a working pet needs an observed shard; with no pet
  -- out, the press is tried and the realm decides (one failure per visit).
  local count=shards()
  if not d.shard or not pet.name or count==nil or count>0 then
   local r=rank(obs,d.summon,now)
   if r and (number(self.power) or 0)>=(number(r.row.cost) or 0) then
    local a=cast(obs,sequence,r.id,nil)
    proposed={action=a,kind="summon",name=want,now=now,row=r.row}
    return a
   end
  end
 end
 if not pet.guid then return end
 -- Aggressive pets pull packs on their own; defensive still defends the party.
 if not warsong_imp(obs,pet) and pet.react==2 and not recently(press_key(pet,"reaction",1),now,M.tuning.pet_press_settle_ms*3) then
  local a=pet_press(obs,sequence,pet,"reaction",1)
  proposed={action=a,kind="pet",key=press_key(pet,"reaction",1),now=now}
  return a
 end
 if pet.command==0 and not recently(press_key(pet,"command",1),now,M.tuning.pet_press_settle_ms*3) then
  local a=pet_press(obs,sequence,pet,"command",1)
  proposed={action=a,kind="pet",key=press_key(pet,"command",1),now=now}
  return a
 end
 local desired=party.tank and M.autocast.grouped or M.autocast.solo
 for _,name in ipairs(M.autocast_order) do
  local id=pet.spells[name]
  if id and desired[name]~=nil and pet.autocast[name]~=desired[name] then
   local key=press_key(pet,"autocast",id)..":"..tostring(desired[name])
   -- One toggle per pet-bar revision: the next bar shows whether it took.
   if state.petPress[key]~=pet.revision then
    local a=pet_press(obs,sequence,pet,"autocast",id,nil,desired[name])
    proposed={action=a,kind="autocast",key=key,revision=pet.revision,now=now}
    return a
   end
  end
 end
end

-- Seduction candidate: an engaged humanoid that is not the kill target, not
-- already controlled, healthy enough to be worth holding, preferring one that
-- is hitting someone other than the tank.
local function seduce_target(obs,self,focus,queue,party)
 local engaged,best,best_score=0,nil,nil
 for _,row in ipairs(queue or {}) do
  local npc=row.engaged and (obs.targets or {})[row.targetGuid]
  if npc and alive(npc) then
   engaged=engaged+1
   local template=(obs.creatureTemplates or {})[tostring(npc.entry)]
   local f=fraction(npc)
   local d=distance(self,npc)
   if row.targetGuid~=focus.guid and not row.protected and npc.protected~=true and npc.attackable==true and
      template and number(template.creatureType)==7 and f and f>=M.tuning.seduce_min_target_fraction and d and d<=30 then
    local victim=((obs.engagement or {})[row.targetGuid] or {}).victimGuid
    local score=(victim and victim~=party.tank and 2 or 0)+f
    if not best or score>best_score or score==best_score and row.targetGuid<best then best,best_score=row.targetGuid,score end
   end
  end
 end
 if engaged>=2 then return best end
end
-- An engaged enemy attacking a party member who is not the tank.
local function loose_add(obs,self,party,queue)
 local best,bd
 for _,row in ipairs(queue or {}) do
  local npc=row.engaged and not row.protected and (obs.targets or {})[row.targetGuid]
  local victim=npc and alive(npc) and ((obs.engagement or {})[row.targetGuid] or {}).victimGuid
  if victim and victim~=party.tank and (party.members[victim] or victim==obs.selfGuid) then
   local d=distance(self,npc)
   if d and d<=30 and (not bd or d<bd) then best,bd=row.targetGuid,d end
  end
 end
 return best
end

-- In-combat pet presses. They do not use the warlock's GCD.
local function pet_combat(frame,obs,self,focus,sequence,queue,party,now)
 local pet=M.pet_view(obs)
 if not pet or not pet.guid then return end
 local function press(kind,value,target,cooldown_name)
  local key=press_key(pet,kind,value,target)
  local settle=cooldown_name and M.pet_cooldown_ms[cooldown_name] or M.tuning.pet_press_settle_ms
  if recently(key,now,settle) or cooldown_name and recently(pet.guid..":cd:"..cooldown_name,now,settle) then return end
  local a=pet_press(obs,sequence,pet,kind,value,target)
  proposed={action=a,kind="pet",key=key,cooldown=cooldown_name and pet.guid..":cd:"..cooldown_name,now=now,
            target=target,ability=cooldown_name}
  return a
 end
 local hp=fraction(self)
 -- Voidwalker Sacrifice shields the warlock when it is in real danger.
 if pet.spells.sacrifice and hp and hp<=M.tuning.sacrifice_health_fraction then
  local a=press("spell",pet.spells.sacrifice,nil,"sacrifice");if a then return a end
 end
 -- Felhunter Spell Lock: interrupt an engaged enemy's observed cast.
 if pet.spells.spell_lock then
  for _,row in ipairs(queue or {}) do
   local npc=row.engaged and (obs.targets or {})[row.targetGuid]
   local c=npc and alive(npc) and npc.activeCast
   local d=npc and distance(self,npc)
   if type(c)=="table" and (number(c.remainingMs) or 0)>=M.tuning.spell_lock_min_remaining_ms and d and d<=30 and not row.protected then
    local a=press("spell",pet.spells.spell_lock,row.targetGuid,"spell_lock");if a then return a end
   end
  end
 end
 -- Succubus Seduction: hold one extra humanoid out of the fight.
 if pet.spells.seduction then
  local s=state.seduce
  if s then
   local npc=(obs.targets or {})[s.target]
   local held=npc and alive(npc) and (npc.protected==true or now-s.at<M.tuning.seduce_grace_ms)
   if not npc or not alive(npc) or s.target==focus.guid or now-s.at>M.tuning.seduce_duration_ms+M.tuning.seduce_grace_ms or not held then
    state.seduce=nil;s=nil
   end
  end
  if not s then
   local target=seduce_target(obs,self,focus,queue,party)
   if target then
    local a=press("spell",pet.spells.seduction,target,"seduction")
    if a then proposed.seduce=target;return a end
   end
  end
 end
 -- Voidwalker off-tank: peel an add off the healer or a caster.
 local offtank=pet.name=="voidwalker" and loose_add(obs,self,party,queue)
 if offtank then
  if not (state.petAttack and state.petAttack.target==offtank and state.petAttack.pet==pet.guid) then
   local a=press("command",2,offtank);if a then proposed.attack=offtank;return a end
  end
  if pet.spells.torment then local a=press("spell",pet.spells.torment,offtank,"torment");if a then return a end end
  return
 end
 -- Every other pet joins the party's kill target once it is engaged.
 if state.seduce and state.seduce.target==focus.guid then return end
 local p=state.petAttack
 if focus.engaged==true and not focus.protected and
    (not p or p.pet~=pet.guid or p.target~=focus.guid or pet.command~=2 and now-p.at>M.tuning.pet_attack_refresh_ms) then
  local a=press("command",2,focus.guid);if a then proposed.attack=focus.guid;return a end
 end
 -- Without a tank the Voidwalker taunts the kill target itself.
 if not party.tank and pet.spells.torment and pet.name=="voidwalker" then
  local a=press("spell",pet.spells.torment,focus.guid,"torment");if a then return a end
 end
end

function M.choose(frame,obs,focus,sequence,intent,active_melee,targets,current_pose,queue,pulse_radius)
 proposed=nil
 local self=(obs.players or {})[obs.selfGuid]
 if not self or self.classKnown~=true or self.classId~=M.id or self.powerKnown~=true or self.powerType~=0 or
    not alive(self) or not focus or not alive(focus) or obs.targetProtectionOverflow==true or
    focus.attackable~=true then return end
 local now=frame.clock and number(frame.clock.monotonicMs)
 if not now then return end
 fresh(obs)
 intent=intent or {}
 local party=M.party(obs,intent)
 local pet=M.pet_view(obs)
 local imp=warsong_imp(obs,pet)
 if imp then
  local order=imp_order(frame,obs,sequence,pet,now,focus)
  if order then return order end
 end
 if focus.engaged~=true then return end
 local petAction=not imp and pet_combat(frame,obs,self,focus,sequence,queue,party,now)
 if petAction then return petAction end
 if focus.protected==true then return end
 if now<(state.castUntil or 0) then return end
 local moving=self.movementKnown~=true or self.moving==true
 local mana,hp=number(self.power) or 0,fraction(self) or 0
 local maxMana=number(self.maxPower) or 0
 local tf=fraction(focus) or 1
 local function try(family,target,opts)
  opts=opts or {}
  local r=rank(obs,family,now,{instant=moving})
  if not r then return end
  if (number(r.row.cost) or 0)>mana then return end
  if target then
   if not in_range(self,target,r.row) or not facing(self,target) then return end
  end
  local a=cast(obs,sequence,r.id,target and target.guid or nil)
  proposed={action=a,kind="cast",family=family,row=r.row,now=now,target=target and target.guid,yield=opts.yield~=false}
  return a
 end
 -- Emergency and resource upkeep first.
 local victim=((obs.engagement or {})[focus.guid] or {}).victimGuid
 if hp<=M.tuning.death_coil_health_fraction then
  for _,row in ipairs(queue or {}) do
   local npc=row.engaged and not row.protected and (obs.targets or {})[row.targetGuid]
   if npc and alive(npc) and ((obs.engagement or {})[row.targetGuid] or {}).victimGuid==obs.selfGuid then
    local a=try(family_of.death_coil,npc,{yield=false});if a then return a end
   end
  end
 end
 if maxMana>0 and mana/maxMana<M.tuning.life_tap_mana_fraction and hp>=M.tuning.life_tap_min_health_fraction then
  local a=try(family_of.life_tap,nil,{yield=false});if a then return a end
 end
 local count=shards()
 if tf<=M.tuning.shadowburn_target_fraction and (count==nil or count>1) then
  local a=try(family_of.shadowburn,focus);if a then return a end
 end
 if count and count<M.tuning.shard_reserve and tf<=M.tuning.drain_soul_target_fraction and not moving then
  local a=try(family_of.drain_soul,focus);if a then return a end
 end
 local spec=M.spec(obs,intent)
 local function settled(target,family) local at=state.applied[target..":"..family];return at and now-at<M.tuning.dot_settle_ms end
 for _,step in ipairs(M.profiles[spec] or M.profiles.leveling) do
  local a
  if step=="curse" then
   -- One curse per target from this warlock. Elements helps the whole caster
   -- party and the warlock's own shadow/fire; Agony is the fallback.
   local fm,sm=number(focus.maxHealth),number(self.maxHealth)
   local lasting=fm and sm and sm>0 and fm>=sm*M.tuning.curse_min_target_health_ratio
   local c=state.applied[focus.guid..":curse"]
   if lasting and tf>=M.tuning.curse_min_target_fraction and not (c and now-c.at<c.ms) then
    a=try(family_of.elements,focus)
    if a then proposed.curse=M.tuning.curse_coe_ms
    elseif not has_family(focus,family_of.agony) then
     a=try(family_of.agony,focus);if a then proposed.curse=M.tuning.curse_agony_ms end
    end
   end
  elseif step=="immolate" then
   if tf>=M.tuning.immolate_min_target_fraction and not has_family(focus,family_of.immolate) and not settled(focus.guid,family_of.immolate) then
    a=try(family_of.immolate,focus)
   end
  elseif step=="conflagrate" then
   if has_family(focus,family_of.immolate) then a=try(family_of.conflagrate,focus) end
  elseif step=="corruption" or step=="unstable_affliction" or step=="haunt" then
   local f=family_of[step]
   if tf>=M.tuning.dot_min_target_fraction and not has_family(focus,f) and not settled(focus.guid,f) then a=try(f,focus) end
  elseif step=="incinerate" then
   if has_family(focus,family_of.immolate) then a=try(family_of.incinerate,focus) end
  else
   a=try(family_of[step],focus)
  end
  if a then return a end
 end
end

function M.yields_to_reposition(action)
 return proposed and proposed.action==action and proposed.kind=="cast" and proposed.yield==true or false
end

function M.commit(action)
 local p=proposed
 proposed=nil
 if not p or p.action~=action then return end
 if p.kind=="summon" then
  state.summon={name=p.name,at=p.now,visit=action.visitId}
 elseif p.kind=="pet" then
  state.petPress[p.key]=p.now
  if p.cooldown then state.petPress[p.cooldown]=p.now end
  if p.attack then state.petAttack={pet=action.petGuid,target=p.attack,at=p.now} end
  if p.seduce then state.seduce={target=p.seduce,at=p.now} end
 elseif p.kind=="autocast" or p.kind=="reaction" then
  state.petPress[p.key]=p.revision
 elseif p.kind=="cast" then
  local row=p.row
  local gcd=number(row.globalCooldownMs) or 1500
  state.castUntil=p.now+math.max(gcd,number(row.castTimeMs) or 0)
  local delay=math.max(number(row.cooldownMs) or 0,number(row.categoryCooldownMs) or 0)
  if delay>0 then state.cooldowns[tostring(p.family)]=p.now+delay end
  if p.target then
   state.applied[p.target..":"..p.family]=p.now
   if p.curse then state.applied[p.target..":curse"]={at=p.now,ms=p.curse} end
  end
 end
end

function M.on_event(e)
 if e.kind=="inventory_observation" then inventory=e.value end
 -- A live owner choice: {warlockPet="succubus"} or {warlockPet="auto"}.
 if e.kind=="command" and type(e.value)=="table" and type(e.value.warlockPet)=="string" then
  local name=e.value.warlockPet
  -- An explicit choice is a fresh start for that demon: earlier refusals in
  -- this visit no longer block it.
  if name=="auto" then state.petOverride=nil
  elseif M.demons[name] then state.petOverride=name;if state.summonFailures then state.summonFailures[name]=nil end end
 end
 local s,receipt=state.summon,e.receipt
 if s and receipt then
  local pay=receipt.payload or {}
  local d=M.demons[s.name]
  if d and pay.capability=="cast_spell" and receipt.outcome and (receipt.outcome=="failed" or receipt.outcome=="not_dispatched") then
   local id=number(pay.spell_id)
   -- Only this summon's own failure counts toward giving up on that demon,
   -- and only a failure that says something about the demon. The realm's
   -- refusal for the caster's passing state (moving, interrupted, busy,
   -- stunned) is retried: DMW 15 Dec 07:09, two MOVING refusals while
   -- following wrote the Imp off and the party lost Blood Pact.
   local code=pay.server_failure_known==true and number(pay.server_failure)
   if id and (id==d.summon or pay.familyId==d.summon) and code and M.transient_summon_failures[code] then
    state.summon=nil
   elseif id and (id==d.summon or pay.familyId==d.summon) then
    state.summonFailures=state.summonFailures or {}
    state.summonFailures[s.name]=(state.summonFailures[s.name] or 0)+1
    state.summon=nil
   end
  end
 end
 return true
end

function M.status() return {petPlan=state.petPlan,seduce=state.seduce,petAttack=state.petAttack,override=state.petOverride} end

-- SpellCastResult codes (AzerothCore SharedDefines.h) that describe the
-- caster's moment, not the demon: affecting combat 1, confused 26, fleeing 34,
-- interrupted 40/41, moving 51, not ready 67, not standing 69, no power 85,
-- pacified 98, silenced 104, spell in progress 105, stunned 108.
M.transient_summon_failures={[1]=true,[26]=true,[34]=true,[40]=true,[41]=true,[51]=true,[67]=true,[69]=true,
 [85]=true,[98]=true,[104]=true,[105]=true,[108]=true}

local function valid_state(d)
 if type(d)~="table" then return false end
 for _,name in ipairs({"cooldowns","petPress","applied","summonFailures"}) do
  if d[name]~=nil and type(d[name])~="table" then return false end
 end
 return d.petOverride==nil or M.demons[d.petOverride]~=nil
end
function M.export_state() return {version=1,data=state} end
function M.import_state(c)
 if type(c)~="table" or c.version~=1 or not valid_state(c.data) then return false end
 -- Restore exactly what was exported; fresh() rebuilds the tables on first use.
 state=c.data
 if state.session~=nil and not (type(state.cooldowns)=="table" and type(state.petPress)=="table" and type(state.applied)=="table") then state={} end
 inventory=nil
 return true
end
return M
