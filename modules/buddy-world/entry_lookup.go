package buddyworld

import (
	"slices"
	"sort"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
)

func (s *observations) gameObjectSnapshot(p *observed, now time.Time) *worldv1.GameObjectState {
	v := &worldv1.GameObjectState{Guid: p.guid, Entry: p.fields[objectEntry], Present: p.present, MapKnown: p.mapKnown, MapId: p.mapID, PositionKnown: p.positionKnown, X: p.x, Y: p.y, Z: p.z, Orientation: p.orientation, PositionRevision: p.positionRevision, PositionAgeMs: age(now, p.positionAt), ObservationAgeMs: age(now, p.observedAt), TypeKnown: p.known[gameObjectBytes], GameObjectType: (p.fields[gameObjectBytes] >> 8) & 0xff, FlagsKnown: p.known[gameObjectFlags], Flags: p.fields[gameObjectFlags], DynamicFlagsKnown: p.known[gameObjectDynamic], DynamicFlags: p.fields[gameObjectDynamic], CreatedByKnown: p.known[gameObjectCreatedBy] && p.known[gameObjectCreatedBy+1], CreatedByGuid: uint64(p.fields[gameObjectCreatedBy]) | uint64(p.fields[gameObjectCreatedBy+1])<<32, StateKnown: p.known[gameObjectBytes], State: p.fields[gameObjectBytes] & 0xff}
	if summoningObject(p) {
		creator := player(&s.players, v.CreatedByGuid)
		if creator == nil {
			creator = s.nearbyPlayers[v.CreatedByGuid]
		}
		if v.CreatedByKnown && v.CreatedByGuid != 0 && creator != nil && creator.present && creator.mapKnown &&
			p.mapKnown && creator.mapID == p.mapID && creator.known[0x12] && creator.known[0x13] {
			selected := uint64(creator.fields[0x12]) | uint64(creator.fields[0x13])<<32
			v.CreatorSelectedTargetGuid = &selected
		}
	}
	v.MovingTransport = p.transportSnapshot(now)
	return v
}

// appendRequested adds the present creatures and game objects whose entry is
// in the requested sets, nearest first, at most 32 for each entry. An empty
// creature set with a faction filter asks for the nearest 32 creatures of that
// faction in all.
func (s *observations) appendRequested(r *worldv1.SnapshotResponse, now time.Time, creatureEntries, objectEntries []uint32, faction uint32) {
	if len(creatureEntries) != 0 || faction != 0 {
		for _, p := range s.creatures {
			if !p.present || len(creatureEntries) != 0 && (!p.known[objectEntry] || !slices.Contains(creatureEntries, p.fields[objectEntry])) {
				continue
			}
			self := s.players[0]
			if faction != 0 && (!self.present || !self.mapKnown || p.mapKnown && p.mapID != self.mapID || !p.known[0x37] || p.fields[0x37] != faction) {
				continue
			}
			r.RequestedCreatures = append(r.RequestedCreatures, creatureSnapshot(p, s, now))
		}
		s.sortDiscoveryCreatures(r.RequestedCreatures, false, true)
		if len(creatureEntries) == 0 {
			// Faction only: any number of entries can match, so keep the
			// nearest 32 in all, as before.
			r.RequestedCreatures = r.RequestedCreatures[:min(len(r.RequestedCreatures), 32)]
		} else {
			r.RequestedCreatures = nearestPerEntry(r.RequestedCreatures, func(c *worldv1.CreatureState) uint32 { return c.Entry })
		}
	}
	if len(objectEntries) != 0 {
		for _, p := range s.gameObjects {
			if p.present && p.known[objectEntry] && slices.Contains(objectEntries, p.fields[objectEntry]) {
				r.RequestedGameObjects = append(r.RequestedGameObjects, s.gameObjectSnapshot(p, now))
			}
		}
		sort.Slice(r.RequestedGameObjects, func(i, j int) bool {
			a, b := s.gameObjects[r.RequestedGameObjects[i].Guid], s.gameObjects[r.RequestedGameObjects[j].Guid]
			da, ka := s.selfDiscoveryDistance(*a)
			db, kb := s.selfDiscoveryDistance(*b)
			if ka != kb {
				return ka
			}
			if ka && da != db {
				return da < db
			}
			return a.guid < b.guid
		})
		r.RequestedGameObjects = nearestPerEntry(r.RequestedGameObjects, func(o *worldv1.GameObjectState) uint32 { return o.Entry })
	}
}

// nearestPerEntry keeps the sorted order and drops matches past the 32nd of
// their entry, so one common entry cannot hide another.
func nearestPerEntry[T any](items []T, entry func(T) uint32) []T {
	counts := map[uint32]int{}
	kept := items[:0]
	for _, item := range items {
		if counts[entry(item)]++; counts[entry(item)] <= 32 {
			kept = append(kept, item)
		}
	}
	return kept
}
