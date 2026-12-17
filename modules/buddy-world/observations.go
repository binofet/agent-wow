package buddyworld

import (
	"maps"
	"math"
	"sort"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

const (
	maxItems           = 256
	maxCreatureResults = 64
	objectEntry        = 3
	unitNPCFlags       = 0x52 // OBJECT_END6 + UNIT_NPC_FLAGS0x4c
	questLogFirst      = 0x9e
	backpackFirst      = 0x172
	itemOwner          = 6
	itemStack          = 0xe
	playerAmmo         = 0x4ae // UNIT_END0x94 + PLAYER_AMMO_ID0x41a, PRIVATE own-only.
	// AzerothCore49bdb66ce2fe00771c9e27a9859afd344b7b1344 UpdateFields.h:339-340.
	playerXP          = 0x27a // UNIT_END0x94 + PLAYER_XP0x1e6, PRIVATE own-only.
	playerNextLevelXP = 0x27b // UNIT_END0x94 + PLAYER_NEXT_LEVEL_XP0x1e7, PRIVATE own-only.
	playerCoinage     = 0x492 // UNIT_END0x94 + PLAYER_FIELD_COINAGE0x3fe, PRIVATE own-only.
	playerSkillsFirst = 0x27c // UNIT_END0x94 + PLAYER_SKILL_INFO_1_1 0x1e8, 384 private words.
	playerFreePrimary = 0x3fd // UNIT_END0x94 + PLAYER_CHARACTER_POINTS2 0x369.
	playerOffhand     = 0x164 // PLAYER_FIELD_INV_SLOT_HEAD0x144 + equipment slot16 *2.
)

// Maps are shallow-cloned per packet. target copies each touched object once,
// so malformed packet rollback never mutates previously committed observations.
type observations struct {
	partyLocation         ownerPartyLocation
	bodyInputBarrier      string
	bodyInputFields       []string
	livingPosition        livingPositionUpdate
	rateMountFields       uint8
	bodyOwnerPositions    []movementinfo.FollowPosition
	players               [2]observed
	visitRevision         uint64
	transportRevision     uint64
	transportWorldPending bool
	retiredUnitRevision   uint64
	nearbyPlayers         map[uint64]*observed
	creatures             map[uint64]*observed
	creatureCoverageLost  bool
	unreflectedUnits      map[uint64]bool
	// Pets whose full CREATE named a player owner, by that owner. A pet of
	// the self, the follow owner or an observed player of our team is not a
	// pullable NPC and does not deny creature coverage; any other owner's pet
	// (an enemy's, or one whose owner is not yet observed) still does.
	petOwners   map[uint64]uint64
	items       map[uint64]*observed
	gameObjects map[uint64]*observed
	// During a passenger worldport the old map is no longer visible. Keep
	// its candidate vessels private to the transfer decoder until NEW_WORLD.
	departingHulls        map[uint64]*observed
	groundEffects         map[uint64]*observed
	groundEffectsOverflow bool
	corpses               map[uint64]*observed
	edited                map[uint64]bool
	itemRevision          uint64
	copperRevision        uint64
	xpRevision            uint64
	ammoRevision          uint64
	skillsRevision        uint64
	freePrimaryRevision   uint64
	offhandRevision       uint64
	inventoryRevision     uint64
	equipmentRevision     uint64
	discovery             clientDiscoveryAnchor
	discoverySequence     uint64
	castRevision          uint64
	auraRevision          uint64
	ownMovement           ownMovementObservation
	ownSpline             ownSplineObservation
}

func (s observations) clone() observations {
	s.ownMovement.wire = append([]byte(nil), s.ownMovement.wire...)
	for i := range s.players {
		s.players[i].trajectory = s.players[i].trajectory.clone()
		s.players[i].receivedSplineHeader = s.players[i].receivedSplineHeader.clone()
		s.players[i].receivedMovement = false
		clear(s.players[i].receivedMovementWire[:])
		s.players[i].receivedMovementWireLen = 0
		s.players[i].receivedSpline = false
		s.players[i].receivedUnitFlags = false
		s.players[i].receivedTaxiBarrier = false
		s.players[i].receivedOwnCreate = false
		s.players[i].receivedMotionInvalid = false
		s.players[i].receivedPosition = false
	}
	s.creatures = maps.Clone(s.creatures)
	s.unreflectedUnits = maps.Clone(s.unreflectedUnits)
	s.petOwners = maps.Clone(s.petOwners)
	s.nearbyPlayers = maps.Clone(s.nearbyPlayers)
	s.items = maps.Clone(s.items)
	s.gameObjects = maps.Clone(s.gameObjects)
	s.departingHulls = maps.Clone(s.departingHulls)
	s.groundEffects = maps.Clone(s.groundEffects)
	s.corpses = maps.Clone(s.corpses)
	s.edited = make(map[uint64]bool)
	return s
}
func (s *observations) target(guid uint64) *observed {
	if p := player(&s.players, guid); p != nil {
		return p
	}
	objects := s.nearbyPlayers
	if objects[guid] == nil {
		objects = s.creatures
	}
	if objects[guid] == nil {
		objects = s.items
	}
	if objects[guid] == nil {
		objects = s.gameObjects
	}
	if objects[guid] == nil {
		objects = s.corpses
	}
	if objects[guid] == nil {
		objects = s.groundEffects
	}
	p := objects[guid]
	if p == nil {
		return nil
	}
	if !s.edited[guid] {
		copy := *p
		copy.trajectory = copy.trajectory.clone()
		copy.receivedSplineHeader = copy.receivedSplineHeader.clone()
		p = &copy
		objects[guid] = p
		s.edited[guid] = true
	}
	return p
}
func (s *observations) remove(guid uint64, now time.Time) {
	s.retireUnitPosition(s.nearbyPlayers[guid])
	s.retireUnitPosition(s.creatures[guid])
	if movingTransportGUID(guid) {
		delete(s.departingHulls, guid)
		s.clearPassengersOf(guid)
	}
	if p := player(&s.players, guid); p != nil {
		markAbsent(p, now)
	}
	delete(s.nearbyPlayers, guid)
	delete(s.creatures, guid)
	delete(s.unreflectedUnits, guid)
	delete(s.petOwners, guid)
	delete(s.gameObjects, guid)
	delete(s.groundEffects, guid)
	delete(s.corpses, guid)
	if guid == s.players[0].guid {
		s.forgetTransportScene()
		s.corpses = make(map[uint64]*observed)
		s.groundEffects = nil
		s.groundEffectsOverflow = false
		// Reacquiring the observing body cannot refresh the old aura lists.
		for id, p := range s.creatures {
			if p.auras != nil {
				s.target(id).auras = nil
			}
		}
	}
	if s.items[guid] != nil {
		delete(s.items, guid)
		s.itemRevision++
	}
}
func creatureGUID(guid uint64) bool { return guid>>48 == 0xf130 && guid&0xffffff != 0 }
func itemGUID(guid uint64) bool     { return guid>>48 == 0x4000 && uint32(guid) != 0 }

const maxUnreflectedUnits = 128

// A public UNIT can also be a pet or vehicle. Missing rows deny a complete
// creature enumeration until a full CREATE, removal, or the next visit.
func (s *observations) noteUnreflectedUnit(guid uint64) {
	if s.unreflectedUnits[guid] || s.creatureCoverageLost {
		return
	}
	if guid == 0 || len(s.unreflectedUnits) >= maxUnreflectedUnits {
		s.creatureCoverageLost = true
		return
	}
	if s.unreflectedUnits == nil {
		s.unreflectedUnits = make(map[uint64]bool)
	}
	s.unreflectedUnits[guid] = true
}

// A pet CREATE that names a player as its summoner or creator is that
// player's pet (a warlock's imp, a hunter's beast), not an NPC creature. It
// is kept by owner; whether it denies coverage is decided at each snapshot,
// so a pet whose CREATE arrived before its owner's is admitted once the owner
// is observed on our team. A pet without a player owner, a vehicle or an
// unknown unit still denies coverage.
func (s *observations) notePetCreate(guid uint64, owner uint64) {
	if publicPlayerGUID(owner) {
		delete(s.unreflectedUnits, guid)
		if s.petOwners == nil {
			s.petOwners = make(map[uint64]uint64)
		}
		s.petOwners[guid] = owner
		return
	}
	delete(s.petOwners, guid)
	s.noteUnreflectedUnit(guid)
}

func raceTeam(race uint32) uint8 {
	switch race {
	case 1, 3, 4, 7, 11: // Human, dwarf, night elf, gnome, draenei.
		return 1
	case 2, 5, 6, 8, 10: // Orc, undead, tauren, troll, blood elf.
		return 2
	}
	return 0
}

// The self, the follow owner, or a present nearby player whose observed race
// is on the self's team. World has no party list; this is its nearest fact.
func (s *observations) friendlyPetOwner(owner uint64) bool {
	self := &s.players[0]
	if owner == self.guid || owner != 0 && owner == s.players[1].guid {
		return true
	}
	p := s.nearbyPlayers[owner]
	if p == nil || !p.present || !p.known[unitBytes0] || !self.known[unitBytes0] {
		return false
	}
	team := raceTeam(self.fields[unitBytes0] & 0xff)
	return team != 0 && raceTeam(p.fields[unitBytes0]&0xff) == team
}

func (s *observations) noteUnitWithoutCreate(guid uint64) {
	switch guid >> 48 {
	case 0xf130, 0xf140, 0xf150:
		if _, pet := s.petOwners[guid]; s.creatures[guid] == nil && !pet {
			s.noteUnreflectedUnit(guid)
		}
	}
}

func observedDistance(a, b observed) (float64, bool) {
	if !a.present || !b.present || !a.mapKnown || !b.mapKnown || a.mapID != b.mapID || !a.positionKnown || !b.positionKnown {
		return 0, false
	}
	dx, dy, dz := float64(a.x-b.x), float64(a.y-b.y), float64(a.z-b.z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz), true
}
func (s *observations) putCreature(p *observed) {
	// The realm can send health, target and combat updates without another
	// CREATE until this creature leaves visibility. Rank the bounded query
	// results in appendSnapshot, while retaining each actual visible object.
	delete(s.unreflectedUnits, p.guid)
	s.creatures[p.guid] = p
	s.edited[p.guid] = true
}
func (s *observations) putItem(p *observed) {
	if p.fields[itemOwner]|p.fields[itemOwner+1] == 0 {
		return
	}
	owner := uint64(p.fields[itemOwner]) | uint64(p.fields[itemOwner+1])<<32
	if owner != s.players[0].guid {
		return
	}
	if s.items[p.guid] == nil && len(s.items) >= maxItems {
		// Keep actual carried bag references, contents and equipment.
		var oldest *observed
		for _, candidate := range s.items {
			if s.protectedItem(candidate.guid) {
				continue
			}
			if oldest == nil || candidate.observedAt.Before(oldest.observedAt) || candidate.observedAt.Equal(oldest.observedAt) && candidate.guid < oldest.guid {
				oldest = candidate
			}
		}
		if oldest == nil {
			return
		}
		delete(s.items, oldest.guid)
	}
	s.items[p.guid] = p
	s.edited[p.guid] = true
	s.itemRevision++
}

func creatureSnapshot(p *observed, s *observations, now time.Time) *worldv1.CreatureState {
	healthKnown := p.known[unitHealth] && p.known[unitMaxHealth] && p.fields[unitMaxHealth] > 0 && p.fields[unitHealth] <= p.fields[unitMaxHealth]
	r := &worldv1.CreatureState{Guid: p.guid, Entry: p.fields[objectEntry], NpcFlags: p.fields[unitNPCFlags], Present: p.present, MapKnown: p.mapKnown, MapId: p.mapID, PositionKnown: p.positionKnown, X: p.x, Y: p.y, Z: p.z, Orientation: p.orientation, PositionAgeMs: age(now, p.positionAt), PositionRevision: p.positionRevision, ObservationAgeMs: age(now, p.observedAt), HealthKnown: healthKnown, Health: p.fields[unitHealth], MaxHealth: p.fields[unitMaxHealth], AliveKnown: healthKnown, Alive: healthKnown && p.fields[unitHealth] > 0 && p.fields[unitDynamicFlags]&0x20 == 0, UnitFlags: p.fields[unitFlags], DynamicFlags: p.fields[unitDynamicFlags], MovementFlags: p.movementFlags}
	if p.known[unitDisplayID] {
		v := p.fields[unitDisplayID]
		r.DisplayId = &v
	}
	if p.known[unitNativeDisplayID] {
		v := p.fields[unitNativeDisplayID]
		r.NativeDisplayId = &v
	}
	if p.known[unitMountDisplayID] {
		v := p.fields[unitMountDisplayID]
		r.MountDisplayId = &v
	}
	if p.known[4] {
		v := math.Float32frombits(p.fields[4])
		if v > 0 && !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) {
			r.Scale = &v
		}
	}
	if p.known[unitBytes1] {
		v := p.fields[unitBytes1]
		r.UnitBytes_1 = &v
	}
	r.FactionTemplate = p.fields[0x37]
	r.NpcFlagsKnown, r.FactionTemplateKnown = p.known[unitNPCFlags], p.known[0x37]
	r.UnitFlags_2Known, r.MovementFlagsKnown = p.known[0x3c], p.movementKnown
	r.StationaryPositionKnown = r.NpcFlags&0x2000 != 0 && p.positionKnown && !p.positionInferred && p.stationaryPosition
	r.UnitFlagsKnown = p.known[unitFlags]
	r.DynamicFlagsKnown = p.known[unitDynamicFlags]
	r.UnitFlags_2 = p.fields[0x3c]
	r.TargetKnown = p.known[0x12] && p.known[0x13]
	r.TargetGuid = uint64(p.fields[0x12]) | uint64(p.fields[0x13])<<32
	r.AttackVictimKnown = p.attackVictimKnown
	r.AttackVictimGuid = p.attackVictim
	r.AttackAgeMs = age(now, p.attackAt)
	r.CombatReach = math.Float32frombits(p.fields[0x42])
	r.CombatReachKnown = p.known[0x42] && validFloat(r.CombatReach) && r.CombatReach >= 0 && r.CombatReach <= 50
	r.Level = p.fields[0x36]
	// UNIT_FIELD_LEVEL is set from a uint8 for creatures, including levels above the player cap.
	r.LevelKnown = p.known[0x36] && r.Level > 0 && r.Level <= math.MaxUint8
	if r.Alive && sameCreatureCastMap(p, &s.players[0]) {
		r.ActiveCast = p.cast.snapshot(now)
	}
	if p.auras != nil && sameCreatureCastMap(p, &s.players[0]) {
		r.VisibleAuras = p.auras.snapshot(now)
	}
	if t := p.trajectory; t.known {
		r.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: t.duration, AgeMs: uint64(t.elapsed) + age(now, t.at), DestinationKnown: t.destinationKnown, DestinationX: t.destination[0], DestinationY: t.destination[1], DestinationZ: t.destination[2], Cyclic: t.cyclic, TransportRelative: t.relative, TransportGuid: t.transport, TransportSeat: int32(t.seat), Stopped: t.stopped, Flags: t.flags, LinearPathKnown: t.linearPathKnown, NodeCount: t.nodeCount}
		if t.linearPath != nil {
			for _, node := range t.linearPath.points {
				r.Trajectory.LinearPath = append(r.Trajectory.LinearPath, &worldv1.CreatureTrajectoryPoint{X: node[0], Y: node[1], Z: node[2]})
			}
		}
	}
	d, k := observedDistance(*p, s.players[0])
	r.DistanceToSelfObservedKnown = k
	r.DistanceToSelfObserved = float32(d)
	d, k = observedDistance(*p, s.players[1])
	r.DistanceToOwnerObservedKnown = k
	r.DistanceToOwnerObserved = float32(d)
	return r
}
func sortCreatures(items []*worldv1.CreatureState) {
	rank := func(p *worldv1.CreatureState) int {
		if p.DistanceToOwnerObservedKnown {
			return 0
		}
		if p.DistanceToSelfObservedKnown {
			return 1
		}
		return 2
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		ra, rb := rank(a), rank(b)
		if ra != rb {
			return ra < rb
		}
		if ra == 0 && a.DistanceToOwnerObserved != b.DistanceToOwnerObserved {
			return a.DistanceToOwnerObserved < b.DistanceToOwnerObserved
		}
		if ra == 1 && a.DistanceToSelfObserved != b.DistanceToSelfObserved {
			return a.DistanceToSelfObserved < b.DistanceToSelfObserved
		}
		return a.Guid < b.Guid
	})
}
func (s *observations) appendSnapshot(r *worldv1.SnapshotResponse, now time.Time) {
	s.appendGameObjects(r, now)
	s.appendGroundEffects(r)
	s.appendNearbyPlayers(r, now)
	r.OwnCorpse = s.ownCorpseSnapshot(now)
	owner := s.players[1]
	target := uint64(owner.fields[0x12]) | uint64(owner.fields[0x13])<<32
	if owner.present && owner.known[0x12] && owner.known[0x13] {
		if p := s.creatures[target]; p != nil && p.present {
			r.OwnerTarget = creatureSnapshot(p, s, now)
		}
	}
	r.NearbyCreaturesComplete = r.VisitRevision != 0 && !s.creatureCoverageLost && len(s.unreflectedUnits) == 0
	for _, owner := range s.petOwners {
		if !s.friendlyPetOwner(owner) {
			r.NearbyCreaturesComplete = false
			break
		}
	}
	for _, p := range s.creatures {
		if !p.present {
			continue
		}
		if !p.known[objectEntry] || p.fields[objectEntry] == 0 {
			r.NearbyCreaturesComplete = false
			continue
		}
		r.NearbyCreatures = append(r.NearbyCreatures, creatureSnapshot(p, s, now))
		if p.known[unitNPCFlags] && p.fields[unitNPCFlags]&0x10 != 0 {
			r.TrainerCreatures = append(r.TrainerCreatures, creatureSnapshot(p, s, now))
		}
		if p.known[unitNPCFlags] && p.fields[unitNPCFlags]&2 != 0 {
			r.QuestGivers = append(r.QuestGivers, creatureSnapshot(p, s, now))
		}
		if p.known[unitDynamicFlags] && p.fields[unitDynamicFlags]&1 != 0 && p.known[unitHealth] && p.fields[unitHealth] == 0 && p.known[unitMaxHealth] && p.fields[unitMaxHealth] > 0 {
			r.LootableCorpses = append(r.LootableCorpses, creatureSnapshot(p, s, now))
		}
		if p.known[unitFlags] && p.fields[unitFlags]&0x04000000 != 0 && p.known[unitDynamicFlags] && p.fields[unitDynamicFlags]&1 == 0 && p.known[unitHealth] && p.fields[unitHealth] == 0 && p.known[unitMaxHealth] && p.fields[unitMaxHealth] > 0 {
			r.SkinnableCorpses = append(r.SkinnableCorpses, creatureSnapshot(p, s, now))
		}
	}
	s.sortDiscoveryCreatures(r.QuestGivers, true, false)
	s.sortDiscoveryCreatures(r.LootableCorpses, true, false)
	s.sortDiscoveryCreatures(r.SkinnableCorpses, true, false)
	s.sortDiscoveryCreatures(r.NearbyCreatures, false, true)
	s.sortDiscoveryCreatures(r.TrainerCreatures, false, false)
	if len(r.TrainerCreatures) > maxCreatureResults {
		r.TrainerCreatures = r.TrainerCreatures[:maxCreatureResults]
	}
	// Encounter consumers need every currently received creature, not a ranked prefix.
	if len(r.QuestGivers) > maxCreatureResults {
		r.QuestGivers = r.QuestGivers[:maxCreatureResults]
	}
	if len(r.LootableCorpses) > maxCreatureResults {
		r.LootableCorpses = r.LootableCorpses[:maxCreatureResults]
	}
	if len(r.SkinnableCorpses) > 32 {
		r.SkinnableCorpses = r.SkinnableCorpses[:32]
	}
	s.appendInventory(r)
	s.appendEquipment(r)
	p := s.players[0]
	r.SelfCopperKnown, r.SelfCopper, r.SelfCopperRevision = p.copperKnown, p.copper, s.copperRevision
	r.SelfXpKnown, r.SelfXp = p.xpKnown, p.xp
	r.SelfNextLevelXpKnown, r.SelfNextLevelXp = p.nextLevelXPKnown, p.nextLevelXP
	r.SelfXpRevision = s.xpRevision
	r.SelfSkillsKnown, r.SelfSkillsRevision = p.skillsKnown, s.skillsRevision
	r.SelfFreePrimarySlotsKnown, r.SelfFreePrimarySlots, r.SelfFreePrimarySlotsRevision = p.freePrimaryKnown, p.freePrimary, s.freePrimaryRevision
	if p.skillsKnown {
		for slot, fields := range p.skills {
			r.SelfSkills = append(r.SelfSkills, &worldv1.SkillState{Slot: uint32(slot), SkillId: fields[0] & 0xffff, Step: fields[0] >> 16, Value: fields[1] & 0xffff, MaxValue: fields[1] >> 16, TemporaryBonus: int32(int16(fields[2] & 0xffff)), PermanentBonus: int32(int16(fields[2] >> 16))})
		}
	}
	r.SelfQuestLogKnown = p.questLogKnown
	r.SelfQuestLogRevision = p.questRevision
	if p.questLogKnown {
		for slot, fields := range p.questLog {
			r.SelfQuestLog = append(r.SelfQuestLog, &worldv1.QuestLogEntry{Slot: uint32(slot), QuestId: fields[0], State: fields[1], Complete: fields[1]&1 != 0, Failed: fields[1]&2 != 0, ObjectiveCounts: []uint32{fields[2] & 0xffff, fields[2] >> 16, fields[3] & 0xffff, fields[3] >> 16}, ExpireTime: fields[4]})
		}
	}
	r.Self.Mainhand = &worldv1.EquippedWeapon{SlotKnown: p.mainhandKnown, ItemGuid: p.mainhand}
	if item := s.items[p.mainhand]; item != nil {
		owner := uint64(item.fields[itemOwner]) | uint64(item.fields[itemOwner+1])<<32
		weapon := r.Self.Mainhand
		weapon.Entry = item.fields[objectEntry]
		weapon.MetadataKnown = item.known[objectEntry] && item.known[itemOwner] && item.known[itemOwner+1] && owner == p.guid && weapon.Entry > 0
		weapon.Durability = item.fields[0x3c]
		weapon.MaxDurability = item.fields[0x3d]
		weapon.DurabilityKnown = item.known[0x3c] && item.known[0x3d] && weapon.Durability <= weapon.MaxDurability
	}
	r.Self.Offhand, r.Self.OffhandRevision = s.offhandSnapshot(), s.offhandRevision
	r.BackpackKnown = p.backpackKnown
	r.BackpackRevision = p.backpackRevision + s.itemRevision
	if p.backpackKnown {
		for slot, guid := range p.backpack {
			item := &worldv1.BackpackSlot{Bag: 0, Slot: uint32(slot), ItemGuid: guid}
			current := s.carriedItem(guid)
			item.DurabilityKnown, item.Durability, item.MaxDurability = current.durabilityKnown, current.durability, current.maximum
			item.EnhancementsKnown, item.HasEnhancements = current.enhancementsKnown, current.enhancements
			item.EnhancementDetails = current.enhancementDetails.message()
			if obj := s.items[guid]; obj != nil {
				owner := uint64(obj.fields[itemOwner]) | uint64(obj.fields[itemOwner+1])<<32
				item.Entry, item.StackCount = obj.fields[objectEntry], obj.fields[itemStack]
				item.MetadataKnown = obj.known[objectEntry] && obj.known[itemStack] && obj.known[itemOwner] && obj.known[itemOwner+1] && owner == p.guid && item.Entry > 0 && item.StackCount > 0
			}
			r.Backpack = append(r.Backpack, item)
		}
	}
}
