package buddyworld

// A removed unit can return under the same GUID in this visit. A scalar
// high-water mark keeps its next received pose newer without retaining an
// unbounded tombstone map, restoring visibility, or manufacturing a position.
func (s *observations) retireUnitPosition(p *observed) {
	if p != nil {
		s.retiredUnitRevision = max(s.retiredUnitRevision, p.positionRevision)
	}
}

func (s *observations) unitPositionRevisionForCreate(previous *observed) uint64 {
	if previous != nil {
		return previous.positionRevision
	}
	return s.retiredUnitRevision
}

func (s *observations) retireUnitScene() {
	for _, p := range s.nearbyPlayers {
		s.retireUnitPosition(p)
	}
	for _, p := range s.creatures {
		s.retireUnitPosition(p)
	}
}
