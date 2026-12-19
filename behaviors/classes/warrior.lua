-- Warrior choices belong to this reloadable class/spec script. Rage is the
-- observed native power unit (tenths), compared directly with catalog cost.
-- Generic casts retain the same native learned-spell and operation journal.
local M={}
M.id=1; M.name="warrior"
M.power_type=1; M.max_armor=4
M.can_resurrect=false
M.cloth_caster=false
M.prefer_behind=false
-- Quest reward preferences. Warriors wear leather from level 1, so leather
-- body pieces are useful; stat weights favour a tank (strength, stamina,
-- defense and avoidance), then hit, expertise and attack power.
M.reward_leather=true
M.reward_stats={[1]=.01,[3]=2,[4]=4,[7]=4,[12]=3,[13]=2,[14]=2,[15]=2,[31]=3,[32]=2,[37]=3,[38]=1,[44]=1,[48]=1}
M.quest_rewards={[33]=6070}
M.gear={}
M.spells={}
M.buffs={}
M.consumables={}
M.profiles={
 protection={23922,6572,20243,7386,78},
 arms={12294,7384,5308,772,78},
 fury={23881,5308,78},
 leveling={6572,5308,772,78},
}
M.tuning={shield_wall_health_fraction=0.45,last_stand_health_fraction=0.30,stance_retry_ms=3000,survival_retry_ms=3000,shield_block_health_fraction=0.60,heroic_strike_reserve=300,bloodrage_below_rage=200,bloodrage_min_health_fraction=0.5}
-- Stances and the survival cooldowns are off the global cooldown and are never
-- replaced by a spatial adjustment.
M.off_gcd={[71]=true,[2457]=true,[871]=true,[12975]=true}
-- Loss-of-control breaks (the shared class registry selects them). Berserker
-- Rage gives immunity to fear, sap and incapacitate; sap and incapacitate are
-- stun auras, so a real stun press is the realm's to refuse. The pinned 3.3.5
-- catalog row for 18499 has no stance requirement (usable in every stance
-- since 3.0.2), so a tank keeps Defensive Stance while pressing it.
M.control_breaks={{family=18499,breaks={fear=true,stun=true,control_lost=true}}}
local state={cooldowns={}}
local proposed
local inventory
local loose={}
local function number(v) local n=tonumber(v);return n and n==n and n-n==0 and n or nil end
local function observed_shout(obs)
 if obs.sessionId~=state.session or obs.selfGuid~=state.self then return false end
 for _,row in pairs(obs.spells or {}) do
  if row.known==true and row.metadataKnown==true and row.familyId==6673 and
     row.selfAuraKnown==true and row.selfAuraActive==true then
   state.shoutAttempt=nil
   return true
  end
 end
 return false
end
local function shield(obs)
 local v=inventory
 if not v or v.sessionId~=obs.sessionId or v.selfGuid~=obs.selfGuid or v.equipmentKnown~=true then return false end
 for _,r in ipairs(v.equipment or {}) do if (r.slot or 0)==16 and r.slotKnown==true and r.metadataKnown==true then
  local t=((v.gearContext or {}).templates or {})[tostring(r.entry or 0)]
  return t and t.available==true and t.itemClass==4 and t.subclass==6
 end end
 return false
end
local function rank(obs,family,now)
 local best
 for key,r in pairs(obs.spells or {}) do
  local id=number(key)
  if id and id>0 and id<=4294967295 and id%1==0 and r.known==true and r.metadataKnown==true and r.familyId==family and
    (family==2687 or r.ready==true and r.available==true) and r.castTimeMs==0 and (family==2687 or family==12975 or r.powerType==1) and
    now>=(state.cooldowns[tostring(family)] or 0) then
   if not best or (r.rank or 0)>(best.row.rank or 0) or r.rank==best.row.rank and id<best.id then best={id=id,row=r} end
  end
 end
 return best
end
local function range(self,target,row,point,margin)
 if self.positionKnown~=true or target.positionKnown~=true or self.mapKnown~=true or target.mapKnown~=true or self.mapId~=target.mapId then return false end
 local total=0
 for _,axis in ipairs({'x','y','z'}) do local a,b=number(self[axis] or 0),number(point[axis] or 0);if not a or not b then return false end;total=total+(a-b)^2 end
 local d=math.sqrt(total)
 return d>=(number(row.minRange) or 0) and d+margin<=(number(row.maxRange) or 0)
end
-- An engaged enemy is loose when its observed target (or, without a target
-- observation, its witnessed victim) is a living, online party member other
-- than this tank. The list is ranked for the peel: an ally at or below
-- challenging_shout_ally_health_fraction first, then the party's healer, then
-- the lowest observed health fraction on the ally, then the squishiest ally
-- (lowest maximum health), then the shared kill order. Only existing
-- observations are used. Party rows carry no role, so a healer is an ally of
-- a healing class (M.healer_classes) observed on mana: a feral druid on rage
-- or energy is not one. DMW 16 Dec 20:24: two of five went to Arlen on
-- healing threat while Taunt went to others, and she died.
M.healer_classes={[2]=true,[5]=true,[7]=true,[11]=true}
local function healer(ally)
 return ally.classKnown==true and M.healer_classes[ally.classId]==true and ally.powerKnown==true and ally.powerType==0
end
local function loose_enemies(obs,focus,queue)
 local group=(obs.party or {}).group or {}
 if group.known~=true or group.inGroup~=true then return {} end
 local online={}
 for _,m in ipairs(group.members or {}) do if m.online==true then online[tostring(m.guid)]=true end end
 local out,seen={},{}
 local function consider(guid,engaged,protected,order)
  if seen[guid] then return end
  seen[guid]=true
  local npc=(obs.targets or {})[guid]
  if not engaged or protected or not npc or npc.guid~=guid or npc.present~=true or npc.aliveKnown~=true or npc.alive~=true or
     npc.attackable==false or npc.protected==true then return end
  local attack=npc.attackObservation
  local victim
  if type(attack)=='table' and attack.targetKnown==true then victim=attack.targetGuid
  else victim=((obs.engagement or {})[guid] or {}).victimGuid end
  local ally=victim and (obs.players or {})[victim]
  if not ally or victim==obs.selfGuid or not online[victim] or ally.guid~=victim or ally.present~=true or
     ally.aliveKnown~=true or ally.alive~=true or ally.mapKnown~=true or ally.mapId~=obs.mapId then return end
  local fraction,maxHealth=1,math.huge
  if ally.healthKnown==true and (number(ally.maxHealth) or 0)>0 then
   fraction,maxHealth=(number(ally.health) or 0)/ally.maxHealth,ally.maxHealth
  end
  local tier=fraction<=M.tuning.challenging_shout_ally_health_fraction and 0 or healer(ally) and 1 or 2
  local row={npc=npc,ally=ally,fraction=fraction,maxHealth=maxHealth,order=order,tier=tier}
  -- Insertion order: no table library in the policy sandbox.
  local i=#out+1
  while i>1 do
   local o=out[i-1]
   if o.tier<tier or o.tier==tier and (o.fraction<fraction or o.fraction==fraction and (o.maxHealth<maxHealth or o.maxHealth==maxHealth and o.order<=order)) then break end
   out[i]=o;i=i-1
  end
  out[i]=row
 end
 for i,row in ipairs(queue or {}) do consider(row.targetGuid,row.engaged,row.protected,i) end
 if focus then consider(focus.guid,focus.engaged==true,focus.protected==true,0) end
 return out
end
M.loose_enemies=loose_enemies
-- Taunt and Mocking Blow have their own explicit spell target. The shared
-- kill order and the tank's current swing stay on their original enemy.
local function peel_target(obs,self,loose,spell,pulse_radius)
 for _,row in ipairs(loose) do
  local npc=row.npc
  if range(self,npc,spell,npc,0) and not (pulse_radius and pulse_radius(obs,npc.guid)) then return npc end
 end
end
local function settled_pose(npc,current_pose)
 local path=npc.trajectory
 if path and path.known and not path.stopped then
  local age,duration=number(path.ageMs),number(path.durationMs)
  -- The path between spline endpoints is unavailable to this observation.
  if not age or not duration or age<duration then return end
 end
 return current_pose(npc)
end
-- Thunder Clap is centered on the caster (8 yards). Its glyph adds 2 yards
-- and movement leeway can add 2.66 more. Cleave's primary uses melee range.
-- its secondary searches the caster's front within 10 yards. Count only base
-- range hits, but clear the full possible footprint, including creature reach.
local function pack_choices(obs, self, focus, targets, current_pose)
 if obs.nearbyCreaturesComplete~=true or obs.spellbookKnown~=true or obs.meleeKnown~=true or not targets or not current_pose or
    self.guid~=obs.selfGuid or self.positionInferred==true or self.movementKnown~=true or type(self.moving)~='boolean' or
    (obs.navigation or {}).motionUnconfirmed==true then return end
 local origin=current_pose(self)
 if not origin then return end
 local travel=0
 if self.moving==true then
  local age,speed=number(self.positionAgeMs),number(self.groundRunSpeed)
  if self.positionAgeKnown~=true or not age or age<0 or not speed or speed<=0 then return end
  -- The native host polls every 250 ms. Allow ground travel in any direction
  -- since this pose plus one poll while an instant cast reaches the writer.
  travel=speed*(age+250)/1000
 end
 local clap_radius,cleave_radius=8,10
 local aoe_ignore_yards=30
 local clap_count,cleave_secondary=0,false
 local clap_safe,cleave_safe,focus_in_clap,loose_in_clap=true,true,false,false
 local facing_x,facing_y=math.cos(origin.o),math.sin(origin.o)
 for guid,npc in pairs(obs.targets) do
  local row=targets[guid]
  local admitted=npc.present==true and row and row.engaged==true and not row.protected and npc.attackable==true and npc.aliveKnown==true and npc.alive==true
  -- A non-admitted creature whose last observed position is far from the
  -- tank cannot be reached by a clap or cleave, whether or not it is moving.
  local fx,fy,fz=number(npc.x),number(npc.y),number(npc.z)
  local far=not admitted and guid~=focus.guid and fx and fy and fz and
   (fx-origin.x)^2+(fy-origin.y)^2+(fz-origin.z)^2>(aoe_ignore_yards+travel)^2
  if npc.present==true and not far and not (npc.aliveKnown==true and npc.alive==false) then
   -- An engaged attacker still charging (e.g. at the healer) counts at its
   -- current estimate instead of cancelling every AoE choice.
   local pose=settled_pose(npc,current_pose) or admitted and current_pose(npc)
   local hostile=npc.factionTemplateHostileToSelf~=false
   local victim=admitted and ((obs.engagement or {})[guid] or {}).victimGuid
   if pose then
    local dx,dy,dz=pose.x-origin.x,pose.y-origin.y,pose.z-origin.z
    local d=math.sqrt(dx*dx+dy*dy+dz*dz)
    if admitted then
     if d+travel<=clap_radius then
      clap_count=clap_count+1
      focus_in_clap=focus_in_clap or guid==focus.guid
      loose_in_clap=loose_in_clap or (victim~=nil and victim~=obs.selfGuid)
     end
     if guid~=focus.guid and d+travel<=cleave_radius and dx*facing_x+dy*facing_y>=travel then cleave_secondary=true end
    elseif hostile then -- observed non-hostile critters/NPCs cannot be pulled by the clap
     local reach=number(npc.combatReach)
     if not reach or reach<0 then return end
     if d<=clap_radius+2+2.66+reach+travel then clap_safe=false end
     -- A queued swing can turn or land later. Its future center while moving
     -- is unbounded by the instant-cast window. Use it only in an all-engaged
     -- field while moving. A stationary swing still needs both sides clear.
     if self.moving==true or d<=cleave_radius+reach then cleave_safe=false end
    end
   elseif not admitted and hostile or guid==focus.guid then return end
  end
 end
 -- Clap a pack, or any engaged attacker that is loose on an ally.
 -- Any two engaged enemies inside the clap are worth it, whether or not the
 -- kill-order target is one of them: that is how a tank holds a second add.
 return clap_safe and (clap_count>=2 or loose_in_clap),cleave_safe and cleave_secondary,travel,clap_safe
end
-- Loose enemies within the shouts' 10 yards, and the lowest ally health
-- fraction among them.
local function loose_near(self,current_pose,loose)
 local origin=current_pose and current_pose(self) or self
 local ox,oy,oz=number(origin and origin.x),number(origin and origin.y),number(origin and origin.z)
 if not ox or not oy or not oz then return 0,1 end
 local n,lowest=0,1
 for _,row in ipairs(loose) do
  local p=current_pose and current_pose(row.npc) or row.npc
  local x,y,z=number(p and p.x),number(p and p.y),number(p and p.z)
  if x and y and z and (x-ox)^2+(y-oy)^2+(z-oz)^2<=100 then
   n=n+1
   if row.fraction<lowest then lowest=row.fraction end
  end
 end
 return n,lowest
end
local function cast_slot(family)
 if family==845 or family==78 then return 'swing' end
 if family==6343 then return 'clap' end
end
function M.on_event(e)
 if e.kind=='inventory_observation' then inventory=e.value end
 if e.kind=='encounter_observation' and type(e.value)=='table' then observed_shout(e.value) end
 local shout,receipt=state.shoutAttempt,e.receipt
 if shout and receipt then
  local p=receipt.payload or {}
  local matches=p.policy_request_id==shout.requestId or shout.actionId and shout.actionId==receipt.action_id
  if matches and p.capability=='cast_spell' and
     (p.spell_id==shout.spell or p.admissionRejected==true and p.transport_written==false) then
   shout.actionId=receipt.action_id
   -- GO is launch evidence only. Keep one attempt until an observed aura,
   -- definite nonwrite or native rejection reconciles this absence episode.
   if receipt.outcome=='not_dispatched' or receipt.outcome=='failed' and
      (p.transport_written==false or p.phase=='server_rejected_no_replay') then state.shoutAttempt=nil end
  end
 end
 local cast,receipt=state.lastPackCast,e.receipt
 if cast and receipt then
  local p=receipt.payload or {}
  if p.capability=='cast_spell' and p.spell_id==cast.id and p.target_guid==cast.target and
     (not cast.actionId or cast.actionId==receipt.action_id) then
   cast.actionId=receipt.action_id
   if receipt.outcome=='settled_unverified' then
    -- A retired timeout can still have a queued swing. A cast GO or an
    -- explicit rejection resolves the write. Elapsed time alone cannot.
    if p.server_cast_go~=true then
     state.uncertainCasts=state.uncertainCasts or {}
     state.uncertainCasts[cast.slot]=cast.visit
    end
    state.lastPackCast=nil
   elseif receipt.outcome=='failed' or receipt.outcome=='not_dispatched' or receipt.outcome=='confirmed' then
    state.lastPackCast=nil
   end
  end
 end
 return true
end
M.tuning.threat_walk_yards=10
M.tuning.threat_floor_yards=8
M.tuning.taunt_settle_ms=4000
M.tuning.challenging_shout_loose=2
-- One loose enemy on an ally at or below this health fraction is reason
-- enough for Challenging Shout when Taunt and Mocking Blow cannot answer.
M.tuning.challenging_shout_ally_health_fraction=0.5
M.tuning.demoralizing_refresh_ms=25000
M.tuning.interrupt_min_remaining_ms=300
-- Round up adds: when an engaged enemy is attacking an ally beyond Cleave's
-- reach and Taunt cannot peel it now, the tank's own focus goes to the one on the most
-- endangered ally (see loose_enemies) so it walks over,
-- swings and taunts. Once the add is within clap range the shared focus returns
-- and Thunder Clap (any two engaged enemies, or one loose on an ally) and
-- Taunt hold it from where the tank stands. Returns nil to keep the focus.
function M.threat_focus(frame,obs,focus_guid,queue,current_pose)
 local self=(obs.players or {})[obs.selfGuid]
 if not self or not current_pose then return end
 local origin=current_pose(self)
 if not origin then return end
 -- The most endangered ally's attacker first (lowest health, squishiest).
 local best,best_d
 for _,row in ipairs(loose_enemies(obs,(obs.targets or {})[focus_guid],queue)) do
  local pose=current_pose(row.npc)
  -- Another floor is not a walk; leave it to the healer's own escape.
  if pose and math.abs(pose.z-origin.z)<=M.tuning.threat_floor_yards then
   best,best_d=row.npc.guid,(pose.x-origin.x)^2+(pose.y-origin.y)^2+(pose.z-origin.z)^2
   break
  end
 end
 if not best or best_d<=M.tuning.threat_walk_yards^2 then return end
 -- A ready Taunt peels it from here without breaking the current swing.
 local now=frame and frame.clock and number(frame.clock.monotonicMs)
 -- A Taunt just sent is already bringing it over.
 if now and state.lastTauntAt and now-state.lastTauntAt<M.tuning.taunt_settle_ms then return end
 local taunt=now and rank(obs,355,now)
 local npc=obs.targets[best]
 if taunt and range(self,npc,taunt.row,npc,0) then return end
 return best
end
function M.export_state() return {version=1,data=state} end
function M.import_state(c)
 if c.version~=1 or type(c.data)~='table' or type(c.data.cooldowns)~='table' then return false end
 local h=c.data.hamstrings
 if h then
  if type(h)~='table' or type(h.visit)~='string' or type(h.at)~='table' then return false end
  for guid,at in pairs(h.at) do if type(guid)~='string' or type(at)~='number' or not number(at) or at<0 then return false end end
 end
 if c.data.uncertainCasts and type(c.data.uncertainCasts)~='table' then return false end
 local cast=c.data.lastPackCast
 if cast and (type(cast)~='table' or cast.slot~='swing' and cast.slot~='clap' or not number(cast.id) or
    type(cast.target)~='string' or type(cast.visit)~='string') then return false end
 local shout=c.data.shoutAttempt
 if shout and (type(shout)~='table' or not number(shout.spell) or shout.spell<=0 or shout.spell%1~=0 or shout.spell>4294967295 or
    type(shout.visit)~='string' or type(shout.requestId)~='string' or #shout.requestId==0 or #shout.requestId>256 or
    shout.actionId~=nil and type(shout.actionId)~='string') then return false end
 for _,v in pairs(c.data.cooldowns) do if not number(v) or v<0 then return false end end
 state=c.data;inventory=nil;return true
end
-- In Warsong the opponent need not have selected us. A swing on the
-- current hostile focus is sufficient for Hamstring only, never for
-- manufacturing a witnessed attack or changing the encounter queue.
local function hamstring_due(obs,self,focus,now)
 if obs.mapId~=489 or self.mapId~=489 or focus.player~=true or
    obs.meleeKnown~=true or obs.activeMeleeTargetGuid~=focus.guid or
    self.combatKnown~=true or self.inCombat~=true or obs.spellbookKnown~=true or
    focus.positionInferred==true or focus.positionAgeKnown~=true or
    (number(focus.positionAgeMs) or math.huge)>2000 then return false end
 local complete=false
 for _,set in ipairs((obs.support or {}).playerAuras or {}) do
  if set.targetGuid==focus.guid then
   complete=set.complete==true
   for _,a in ipairs(set.auras or {}) do
    if a.spellId==1715 and (a.durationKnown~=true or (number(a.remainingMs) or math.huge)>1000) then return false end
   end
  end
 end
 -- Missing coverage is not dispel evidence. Wait a full duration then.
 -- A complete absence permits an earlier fresh decision after a miss.
 local h=state.hamstrings
 local last=h and h.visit==obs.visitId and h.at[focus.guid]
 return not last or now-last>=(complete and 3000 or 10000)
end

function M.choose(frame,obs,focus,sequence,intent,active_melee,targets,current_pose,queue,pulse_radius)
 proposed=nil;loose={}
 local self=(obs.players or {})[obs.selfGuid]
 if not self or self.classKnown~=true or self.classId~=1 or self.powerKnown~=true or self.powerType~=1 or
   self.aliveKnown~=true or self.alive~=true or not focus or focus.present~=true or focus.aliveKnown~=true or focus.alive~=true or
   obs.targetProtectionOverflow==true or focus.protected==true or focus.attackable~=true or #(frame.pending or {})~=0 then return end
 local now=frame.clock and number(frame.clock.monotonicMs)
 if not now then return end
 if state.session~=obs.sessionId or state.self~=obs.selfGuid then state={session=obs.sessionId,self=obs.selfGuid,cooldowns={}} end
 local slow=active_melee and hamstring_due(obs,self,focus,now)
 if not slow and focus.engaged~=true then return end
 local shout_active=observed_shout(obs)
 intent=intent or {}
 local function action(family,self_only,margin)
  -- Cleave queues the next weapon swing and has no global cooldown.
  if now<(state.gcdUntil or 0) and family~=845 and family~=2687 and not M.off_gcd[family] then return end
  local slot=cast_slot(family)
  if slot and state.uncertainCasts and state.uncertainCasts[slot]==obs.visitId then return end
  local selected=rank(obs,family,now)
  if not selected then return end
  local row=selected.row
  if family==6673 and (obs.spellbookKnown~=true or row.selfAuraKnown~=true or
     row.selfAuraActive==true or shout_active or state.shoutAttempt) then return end
  local target=focus
  if family==355 or family==694 then
   target=peel_target(obs,self,loose,row,pulse_radius)
   if not target then return end
  end
  local point=target
  if family==845 then
   if obs.meleeKnown~=true or row.globalCooldownMs~=0 then return end
   point=settled_pose(target,current_pose)
  end
  margin=margin or 0
  if family==2687 and not (self.healthKnown==true and (self.maxHealth or 0)>0 and
     self.health/self.maxHealth>=M.tuning.bloodrage_min_health_fraction) then return end
  if family~=2687 and (number(self.power) or 0)<(number(row.cost) or math.huge) or not self_only and (not point or not range(self,target,row,point,margin)) then return end
  if not self_only and family~=355 then
   local orientation=number(self.orientation or 0)
   if not orientation or ((point.x or 0)-(self.x or 0))*math.cos(orientation)+((point.y or 0)-(self.y or 0))*math.sin(orientation)<margin then return end
   -- Yield to the existing approach/face actuator instead of repeatedly
   -- sending an in-range weapon ability while turned away.
  end
  if (family==23922 or family==20243 or family==2565 or family==72 or family==871) and not shield(obs) then return end
  if family==5308 and (target.healthKnown~=true or (target.maxHealth or 0)<=0 or target.health>(target.maxHealth*0.20)) then return end
  -- The rage reserve protects Shield Slam/Revenge from Heroic Strike. Cleave is
  -- only chosen for a pack, where its threat on the second target matters.
  if (family==78 or family==845) and (obs.meleeKnown~=true or family==78 and
     (number(self.power) or 0)-(number(row.cost) or 0)<M.tuning.heroic_strike_reserve) then return end
  if family==772 then for _,f in ipairs(target.ownDamageFamilies or {}) do if f==772 then return end end end
  local result={capability='cast_spell',sessionId=obs.sessionId,selfGuid=obs.selfGuid,visitId=obs.visitId,
    observationSequence=sequence,spellId=selected.id,targetGuid=self_only and obs.selfGuid or target.guid,
    targets=self_only and {} or {mask=2,objectGuid=target.guid}}
  proposed={action=result,family=family,now=now,row=row}
  return result
 end
 if focus.engaged~=true then return action(1715,false) end
 local tank=intent.role=='tank'
 loose=tank and loose_enemies(obs,focus,queue) or {}
 local victim=(obs.engagement or {})[focus.guid]
 victim=victim and victim.victimGuid
 -- A warrior with no stance (the server drops it across some deaths and
 -- revives) is refused Taunt, Revenge, Shield Block and Shield Wall. The
 -- observed stance aura decides; an unknown aura state presses nothing.
 local function stance_active(family)
  for _,r in pairs(obs.spells or {}) do
   if r.known==true and r.metadataKnown==true and r.familyId==family and r.selfAuraKnown==true and r.selfAuraActive==true then return true end
  end
  return false
 end
 local function stance_known(family)
  for _,r in pairs(obs.spells or {}) do
   if r.known==true and r.metadataKnown==true and r.familyId==family and r.selfAuraKnown==true then return true end
  end
  return false
 end
 if obs.spellbookKnown==true then
  if tank and stance_known(71) and not stance_active(71) then
   local a=action(71,true);if a then return a end
  elseif not tank and stance_known(2457) and not stance_active(2457) and not stance_active(71) and not stance_active(2458) then
   local a=action(2457,true);if a then return a end
  end
 end
 if tank then
  -- Survival cooldowns answer observed health, before anything else: Shield
  -- Wall first while there is health left to protect, Last Stand as the floor.
  if self.healthKnown==true and (self.maxHealth or 0)>0 then
   local fraction=self.health/self.maxHealth
   if fraction<=M.tuning.shield_wall_health_fraction then
    local a=action(871,true);if a then return a end
   end
   if fraction<=M.tuning.last_stand_health_fraction then
    local a=action(12975,true);if a then return a end
   end
  end
  -- Peel an engaged enemy that is on another party member: Taunt the one on
  -- the most endangered ally; while Taunt cannot answer (cooldown, range),
  -- Challenging Shout several (or one on a badly hurt ally), else Mocking
  -- Blow it, else Thunder Clap it from here before the ordinary swing.
  local a=action(355);if a then return a end
  if #loose>0 then
   local n,lowest=loose_near(self,current_pose,loose)
   if n>=M.tuning.challenging_shout_loose or n>0 and lowest<=M.tuning.challenging_shout_ally_health_fraction then
    local _,_,_,aoe_safe=pack_choices(obs,self,focus,targets,current_pose)
    -- Like Thunder Clap, the shout must not reach an unengaged pack.
    if aoe_safe then a=action(1161,true);if a then return a end end
   end
  end
  if #loose>0 then
   a=action(694);if a then return a end
   if not active_melee and pack_choices(obs,self,focus,targets,current_pose) then
    a=action(6343,true);if a then return a end
   end
  end
  -- Bloodrage: instant rage (no GCD) so the tank can open with Thunder Clap,
  -- Cleave and Revenge instead of waiting for swings to build rage.
  if (number(self.power) or 0)<M.tuning.bloodrage_below_rage then
   local b=action(2687,true);if b then return b end
  end
 else
  -- A warrior that is not the tank (a damage warrior in a party, a solo
  -- quester, a flag carrier) answers observed health while enemies are on it
  -- with learned spells: Victory Rush while it is usable, and with two or more
  -- on it Intimidating Shout when badly hurt (not against creatures while the
  -- group has a living tank) and Demoralizing Shout, both only where the pack
  -- guard allows an area effect. Shield Wall and Last Stand stay
  -- the tank's. Grukmar (Warsong Gulch 17 Dec) pressed none of these.
  local a=M.non_tank_survival(obs,self,focus,targets,current_pose,action,intent)
  if a then return a end
 end
 if not active_melee then return end -- begin ordinary autoswing first
 if tank and victim==obs.selfGuid and self.healthKnown==true and (self.maxHealth or 0)>0 and self.health/self.maxHealth<=M.tuning.shield_block_health_fraction then
  local a=action(2565,true);if a then return a end
 end
 if slow then
  local press=action(1715,false)
  if press then return press end
 end
 -- The human run demonstrates Battle Shout, not a fixed refresh timer.
 -- Its area effect uses the existing implicit-self learned cast contract.
 local shout=action(6673,true);if shout then return shout end
 local spec=intent.spec
 local function learned(family)
  for _,r in pairs(obs.spells or {}) do if r.known==true and r.metadataKnown==true and r.familyId==family then return true end end
 end
 if not M.profiles[spec] then
  if learned(23922) or learned(20243) then spec='protection'
  elseif learned(23881) then spec='fury'
  elseif learned(12294) then spec='arms'
  else spec='leveling' end
 end
 local clap,cleave,travel
 if tank then
  clap,cleave,travel=pack_choices(obs,self,focus,targets,current_pose)
  -- Shield Bash the focus's observed cast while it still has time to run.
  local cast=focus.activeCast
  if type(cast)=='table' and (number(cast.remainingMs) or 0)>=M.tuning.interrupt_min_remaining_ms then
   local a=action(72);if a then return a end
  end
  if clap then
   local a=action(6343,true);if a then return a end
   -- Demoralizing Shout puts threat on every enemy around the tank.
   a=action(1160,true);if a then return a end
  end
 end
 for _,family in ipairs(M.profiles[spec]) do
  if family==78 and cleave then local a=action(845,false,travel);if a then return a end end
  local a=action(family);if a then return a end
 end
end
M.tuning.victory_rush_health_fraction=0.90
M.tuning.intimidating_shout_health_fraction=0.35
-- Enemies observed attacking this body: the creature engagement victim, or an
-- attack observation (an enemy player's selection while in combat).
-- Also whether any of them is a creature (players carry no threat table).
local function attackers_on(obs)
 local n,creature=0,false
 for g,t in pairs(obs.targets or {}) do
  local e=(obs.engagement or {})[g]
  local a=type(t)=='table' and t.attackObservation
  if type(t)=='table' and t.alive~=false and (type(e)=='table' and e.victimGuid==obs.selfGuid or
     type(a)=='table' and a.victimKnown==true and a.victimGuid==obs.selfGuid) then
   n=n+1
   if t.player~=true then creature=true end
  end
 end
 return n,creature
end
-- A living tank in this body's group: the intent's explicit tankGuid, else a
-- living online member of a tanking class (warrior, paladin, death knight,
-- druid), as warlock.lua reads the party. Party rows carry no role.
local tank_classes={[1]=true,[2]=true,[6]=true,[11]=true}
local function group_has_tank(obs,intent)
 local group=(obs.party or {}).group or {}
 if group.known~=true or group.inGroup~=true then return false end
 local want=intent and intent.tankGuid and tostring(intent.tankGuid)
 for _,m in ipairs(group.members or {}) do
  local id=tostring(m.guid)
  local row=(obs.players or {})[id]
  if m.online==true and id~=tostring(obs.selfGuid) and row and row.alive~=false and
     (want and id==want or not want and row.classKnown==true and tank_classes[row.classId]) then return true end
 end
 return false
end
-- Fear scatters creatures off a tank's threat and can run them into unpulled
-- packs (Tyrande, review of 982): not while a living tank is in the group,
-- unless everyone on this body is an enemy player (no threat table).
function M.fear_allowed(obs,intent)
 local _,creature=attackers_on(obs)
 return not (creature and group_has_tank(obs,intent))
end
function M.non_tank_survival(obs,self,focus,targets,current_pose,action,intent)
 if self.healthKnown~=true or (self.maxHealth or 0)<=0 then return end
 local on_me=attackers_on(obs)
 if on_me==0 then return end
 local fraction=self.health/self.maxHealth
 local a
 if fraction<=M.tuning.victory_rush_health_fraction then a=action(34428);if a then return a end end
 if on_me>=2 then
  local _,_,_,aoe_safe=pack_choices(obs,self,focus,targets,current_pose)
  if aoe_safe then
   if fraction<=M.tuning.intimidating_shout_health_fraction and M.fear_allowed(obs,intent) then
    a=action(5246,true);if a then return a end
   end
   a=action(1160,true);if a then return a end
  end
 end
end
-- Yield ordinary attacks to a safer tank anchor; keep reactive Taunt, Shield
-- Block and Battle Shout ahead of spatial adjustment. Nothing is committed
-- for an attack replaced by movement.
function M.yields_to_reposition(action)
 return proposed and proposed.action==action and proposed.family~=355 and proposed.family~=2687 and proposed.family~=2565 and proposed.family~=6673 and not M.off_gcd[proposed.family]
end
function M.commit(action)
 local request
 if proposed and proposed.action==action then
  local p=proposed
  if p.family==6673 then
   request='warrior-shout:'..action.visitId..':'..action.observationSequence
   state.shoutAttempt={spell=action.spellId,visit=action.visitId,requestId=request}
  end
  local slot=cast_slot(p.family)
  if slot then
   state.lastPackCast={id=action.spellId,slot=slot,visit=action.visitId,target=action.targets.objectGuid or '0'}
  end
  local delay=math.max(number(p.row.cooldownMs) or 0,number(p.row.categoryCooldownMs) or 0,number(p.row.globalCooldownMs) or 0)
  -- Do not overwrite an existing Rend on every global cooldown when its
  -- observation arrives late; this is policy refresh timing, not effect proof.
  if p.family==1715 then
   if not state.hamstrings or state.hamstrings.visit~=action.visitId then
    state.hamstrings={visit=action.visitId,at={}}
   end
   state.hamstrings.at[action.targetGuid]=p.now
  end
  if p.family==772 then delay=math.max(delay,15000) end
  if p.family==1160 then delay=math.max(delay,M.tuning.demoralizing_refresh_ms) end
  if p.family==355 then state.lastTauntAt=p.now end
  -- A stance press is not repeated every decision while its aura observation arrives.
  if p.family==71 or p.family==2457 then delay=math.max(delay,M.tuning.stance_retry_ms) end
  -- A refused Shield Wall or Last Stand (stunned, lost packet) must be pressed
  -- again in seconds, not after its full cooldown: the observed row's own
  -- ready state carries the real cooldown once the server has accepted it.
  if p.family==871 or p.family==12975 then delay=M.tuning.survival_retry_ms end
  state.cooldowns[tostring(p.family)]=p.now+delay
  state.gcdUntil=math.max(state.gcdUntil or 0,p.now+(number(p.row.globalCooldownMs) or 0))
 end
 proposed=nil
 return request
end
return M
