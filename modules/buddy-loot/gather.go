package buddyloot

import (
	"context"
	"encoding/binary"
	"math"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
)

// OPEN_KNEELING is a shared lock mechanic, not a quest-specific command.
const harvestOpenSpell uint32 = 6478

type harvestRecipe struct{ questID, objectEntry, itemID, openSpell uint32 }

func (s *Service) harvestRecipes(entry uint32) []harvestRecipe {
	record, ok := s.catalog.Container(entry)
	if !ok || record.Type != 3 || record.Action != "open_and_loot" || !ordinaryOpeningSpell(record.OpenSpell) {
		return nil
	}
	var recipes []harvestRecipe
	for _, q := range record.QuestItems {
		if q.QuestID != 0 && q.ItemID != 0 && q.Count != 0 {
			recipes = append(recipes, harvestRecipe{q.QuestID, entry, q.ItemID, record.OpenSpell})
		}
	}
	return recipes
}
func (r harvestRecipe) valid() bool {
	return r.questID != 0 && r.objectEntry != 0 && r.itemID != 0 && ordinaryOpeningSpell(r.openSpell)
}

// The existing receipt is the immutable recipe/source binding for this operation.
// Observing another eligible quest or chest cannot replace it mid-window.
func (s *Service) boundHarvestRecipe() harvestRecipe {
	r := s.state.LastGather
	if !s.questGather || r == nil || r.ObjectGuid == 0 || r.ObjectGuid != s.state.PendingGameObjectGuid {
		return harvestRecipe{}
	}
	record, _ := s.catalog.Container(r.ObjectEntry)
	recipe := harvestRecipe{r.QuestId, r.ObjectEntry, r.ItemId, record.OpenSpell}
	if !recipe.valid() || r.ObjectGuid>>48 != 0xf110 || uint32(r.ObjectGuid>>24&0xffffff) != recipe.objectEntry {
		return harvestRecipe{}
	}
	for _, allowed := range s.harvestRecipes(r.ObjectEntry) {
		if allowed == recipe {
			return recipe
		}
	}
	return harvestRecipe{}
}

func (s *Service) gatherItemStillNeeded(w *worldv1.SnapshotResponse, recipe harvestRecipe) bool {
	container, ok := s.catalog.Container(recipe.objectEntry)
	if !ok {
		return false
	}
	var required uint32
	for _, objective := range container.QuestItems {
		if objective.QuestID != recipe.questID || objective.ItemID != recipe.itemID {
			continue
		}
		if objective.Count == 0 || required != 0 && required != objective.Count {
			return false
		}
		required = objective.Count
	}
	counts, known := completeOwnItemCounts(w, s.selfGUID)
	return known && required > 0 && counts[recipe.itemID] < uint64(required)
}

// A catalog relationship is actionable only when this character's complete
// live quest log still contains the matching incomplete quest.
func (r harvestRecipe) quest(world *worldv1.SnapshotResponse, self uint64, incomplete bool) bool {
	if !r.valid() || world == nil || world.Self == nil || world.Self.Guid != self || !world.SelfQuestLogKnown || len(world.SelfQuestLog) != 25 {
		return false
	}
	var seen [25]bool
	found := false
	for _, q := range world.SelfQuestLog {
		if q == nil || q.Slot >= 25 || seen[q.Slot] {
			return false
		}
		seen[q.Slot] = true
		if q.QuestId == r.questID && !q.Failed && q.State&2 == 0 && (!incomplete || !q.Complete && q.State&1 == 0) {
			found = true
		}
	}
	return found
}
func (r harvestRecipe) context(w *worldv1.SnapshotResponse, a *actionsv1.State, self uint64, incomplete bool) bool {
	if !r.quest(w, self, incomplete) || a == nil || a.Position == nil || a.MotionUnconfirmed || a.AutoAttackUnconfirmed || a.AutoAttacking || a.CastPending {
		return false
	}
	p, pos := w.Self, a.Position
	if !p.Present || !p.AliveKnown || !p.Alive || !p.HealthKnown || p.Health == 0 || !p.MapKnown || !p.UnitFlagsKnown || p.UnitFlags&(0x1|0x4|0x2000|0x40000|0x80000|0x100000|0x400000|0x800000|0x1000000|0x2000000|0x8000000) != 0 || !p.MovementFlagsKnown || !movementflags.GroundCompatible(p.MovementFlags, p.ExtraMovementFlags) {
		return false
	}
	if !pos.Known || !pos.MapKnown || pos.MapId != p.MapId {
		return false
	}
	for _, n := range []float32{pos.X, pos.Y, pos.Z} {
		if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) || math.Abs(float64(n)) > 40000 {
			return false
		}
	}
	return true
}
func (r harvestRecipe) object(p *actionsv1.ClientPosition, g *worldv1.GameObjectState) bool {
	return r.objectWithin(p, g, 4.5)
}
func (r harvestRecipe) objectWithin(p *actionsv1.ClientPosition, g *worldv1.GameObjectState, maxDistance float64) bool {
	if !r.valid() || p == nil || g == nil || g.Guid>>48 != 0xf110 || g.Guid&0xffffff == 0 || uint32(g.Guid>>24&0xffffff) != r.objectEntry || g.Entry != r.objectEntry || !g.Present || !g.TypeKnown || g.GameObjectType != 3 || !g.MapKnown || g.MapId != p.MapId || !g.PositionKnown || !g.FlagsKnown || g.Flags&(1|8|16) != 0 {
		return false
	}
	for _, n := range []float32{g.X, g.Y, g.Z} {
		if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) || math.Abs(float64(n)) > 40000 {
			return false
		}
	}
	dx, dy, dz := float64(g.X-p.X), float64(g.Y-p.Y), float64(g.Z-p.Z)
	return dx*dx+dy*dy+dz*dz <= maxDistance*maxDistance && math.Abs(dz) <= 1.5
}
func ordinaryOpeningSpell(id uint32) bool { return id == 3365 || id == 6477 || id == 6478 }

func gatherOpenPacket(count byte, guid uint64, opening ...uint32) []byte {
	spell := harvestOpenSpell
	if len(opening) > 0 {
		spell = opening[0]
	}
	p := make([]byte, 10)
	p[0] = count
	binary.LittleEndian.PutUint32(p[1:], spell)
	binary.LittleEndian.PutUint32(p[6:], 0x800) // TARGET_FLAG_GAMEOBJECT +packedGUID.
	mask := byte(0)
	var packed []byte
	for i := uint(0); i < 8; i++ {
		if b := byte(guid >> (i * 8)); b != 0 {
			mask |= 1 << i
			packed = append(packed, b)
		}
	}
	return append(append(p, mask), packed...)
}
func (s *Service) pendingGUID() uint64 {
	if s.questGather {
		return s.state.PendingGameObjectGuid
	}
	return s.state.PendingCorpseGuid
}

func (s *Service) observeGatherQuest(w *worldv1.SnapshotResponse) {
	r := s.state.LastGather
	recipe := s.boundHarvestRecipe()
	if !recipe.quest(w, s.selfGUID, false) {
		return
	}
	if w.SelfQuestLogRevision >= r.ObservedQuestLogRevision {
		r.ObservedQuestLogRevision = w.SelfQuestLogRevision
		for _, q := range w.SelfQuestLog {
			if q.QuestId == recipe.questID {
				r.OwnQuestCompleteObserved = q.Complete || q.State&1 != 0
			}
		}
	}
}
func (s *Service) gatherApproachLocked(ctx context.Context, w *worldv1.SnapshotResponse, a *actionsv1.State) {
	recipe := s.boundHarvestRecipe()
	valid := func(world *worldv1.SnapshotResponse, actions *actionsv1.State, maxDistance float64) bool {
		if !s.gatherVisitCurrent(world) || !recipe.context(world, actions, s.selfGUID, true) || len(world.QuestObjects) > 32 {
			return false
		}
		matches := 0
		for _, g := range world.QuestObjects {
			if g != nil && g.Guid == s.state.PendingGameObjectGuid {
				if g.PositionRevision != s.gatherObjectRevision || !recipe.objectWithin(actions.Position, g, maxDistance) {
					return false
				}
				matches++
			}
		}
		return matches == 1
	}
	if !valid(w, a, 12) {
		s.state.Reason = "harvest_approach_observation_or_quest_changed"
		s.finish(ctx)
		return
	}
	approach := &actionsv1.State{}
	if s.invoke(ctx, "buddy-actions", "approach_loot", &actionsv1.ApproachLootRequest{Token: s.token, GameObjectGuid: s.state.PendingGameObjectGuid}, approach) != nil {
		s.state.Reason = "harvest_approach_unavailable_no_retry"
		s.finish(ctx)
		return
	}
	// Movement may have taken time and received a correction. The opening cast
	// always uses a fresh own quest/object observation after the final STOP.
	fresh := &worldv1.SnapshotResponse{}
	if s.invoke(ctx, "buddy-world", "snapshot", &worldv1.SnapshotRequest{}, fresh) != nil || approach.InteractionOwner != "loot" || approach.InteractionLeaseRemainingMs < 1000 || !valid(fresh, approach, 12) {
		s.state.Reason = "harvest_approach_post_step_state_changed"
		s.finish(ctx)
		return
	}
	if approach.Moving {
		s.state.Reason = "approaching_nearby_harvest_crate"
		return
	}
	if approach.Reason != "loot_approach_within_distance" || !valid(fresh, approach, 4.5) {
		s.state.Reason = "harvest_approach_stopped_unsafe_or_out_of_range"
		s.finish(ctx)
		return
	}
	s.openLocked(ctx)
}

func (r harvestRecipe) objectCurrent(w *worldv1.SnapshotResponse, a *actionsv1.State, guid uint64) bool {
	if w == nil || a == nil || len(w.QuestObjects) > 32 {
		return false
	}
	var object *worldv1.GameObjectState
	for _, g := range w.QuestObjects {
		if g != nil && g.Guid == guid {
			if object != nil {
				return false
			}
			object = g
		}
	}
	return r.object(a.Position, object)
}
