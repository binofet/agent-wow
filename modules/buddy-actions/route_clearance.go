package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

// The accepted approach's exact unit is allowed in its own route. Every other
// observed unit retains its independently authored clearance.
type routeTargetKey struct{}
type bodyRouteClearanceKey struct{}

func (s *Service) routeClearances(ctx context.Context, w *worldv1.SnapshotResponse) []buddynav.GroundClearance {
	regions, _ := s.routeClearanceSet(ctx, w)
	return regions
}

// routeClearanceSet also returns each region's creature GUID, in order.
func (s *Service) routeClearanceSet(ctx context.Context, w *worldv1.SnapshotResponse) ([]buddynav.GroundClearance, []uint64) {
	input := &s.movementPoints
	if len(input.creatures) == 0 || input.session != s.sessionID || input.self != s.selfGUID || input.visit != s.encounterVisit.revision ||
		input.mapID != s.encounterVisit.mapID || !s.matchesCurrentEncounterVisitLocked(w) {
		return nil, nil
	}
	request, _ := ctx.Value(routeTargetKey{}).(*actionsv1.ApproachTargetRequest)
	target := request.GetTargetGuid()
	regions := make([]buddynav.GroundClearance, 0, len(input.creatures))
	guids := make([]uint64, 0, len(input.creatures))
	rows := append([]*worldv1.CreatureState{w.OwnerTarget, w.SelectedCreatureOutsideNearby, w.RequestedCreature}, w.NearbyCreatures...)
	seen := make(map[uint64]bool)
	for _, c := range rows {
		radius, selected := input.creatures[c.GetGuid()]
		if !selected || seen[c.Guid] || c.Guid == target || !c.Present || !c.MapKnown || c.MapId != input.mapID ||
			!c.AliveKnown || !c.Alive || !c.PositionKnown || !c.FactionTemplateKnown {
			continue
		}
		// A changed faction can retire the original selection before Lua's
		// next observation. Never issue an attack or infer a new enemy here.
		self, npc, known := s.observedFactionTemplates(w.Self.FactionTemplate, c.FactionTemplate)
		_, hostile := templateRelation(npc, self)
		if !known || !hostile || self[0] == npc[0] {
			continue
		}
		pos, located, _ := creaturePosition(c)
		// A cyclic or incompletely described trajectory still leaves its last
		// received world position available as an estimate. A deck-local
		// offset does not identify any world-space region.
		if !located && !c.GetTrajectory().GetTransportRelative() {
			pos = position{c.X, c.Y, c.Z, c.Orientation}
			located = finite(pos)
		}
		if located {
			seen[c.Guid] = true
			regions = append(regions, buddynav.GroundClearance{Center: surfacePoint(pos), Radius: radius})
			guids = append(guids, c.Guid)
		}
	}
	return regions, guids
}

func routeAroundCreatures(ctx context.Context, dir string, mapID uint32, path []position, regions []buddynav.GroundClearance, replan bool) ([]position, error) {
	if len(regions) == 0 {
		return path, nil
	}
	points := make([]buddynav.Point, len(path))
	for i, p := range path {
		points[i] = surfacePoint(p)
	}
	result, err := buddynav.RouteWithClearances(ctx, dir, mapID, points, regions, replan)
	if err != nil {
		return nil, err
	}
	if &result[0] == &points[0] {
		return path, nil
	}
	route := make([]position, len(result))
	for i, point := range result {
		route[i] = surfacePosition(point, 0)
	}
	return route, nil
}

// World aura updates identify the spell and active effects, but omit the
// effective server amount. Expose only a fixed, single-effect catalog base.
func detectionBase(spell, aura uint32) int32 {
	rank, known := spellcatalog.Default().Lookup(spell)
	if known && len(rank.Effects) == 1 {
		e := rank.Effects[0]
		if e.Kind == 6 && e.Aura == aura && e.Dice == 1 && e.PerLevel == 0 {
			return e.Points
		}
	}
	return 0
}
func visibleDetectRangeBase(auras *worldv1.VisibleCreatureAuras) int32 {
	var base int32
	for _, slot := range auras.GetSlots() {
		if slot.GetFlags()&1 != 0 && (slot.RemainingMs == nil || slot.GetRemainingMs() > 0) {
			base += detectionBase(slot.SpellId, 91) // SPELL_AURA_MOD_DETECT_RANGE
		}
	}
	return base
}
func (s *Service) ownDetectedRangeBase() int32 {
	var base int32
	if set := s.buffAuras[s.selfGUID]; set != nil {
		now := s.now()
		for _, slot := range set.slots {
			if slot.spell != 0 && (slot.positive || slot.negative) && (!slot.durationKnown || slot.remaining(now) > 0) {
				base += detectionBase(slot.spell, 152) // SPELL_AURA_MOD_DETECTED_RANGE
			}
		}
	}
	return base
}
