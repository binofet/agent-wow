package buddyworld

import (
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
)

const (
	mountFlagChange uint8 = 1 << iota
	mountDisplayChange
	mountMixedUpdate
)

// Classify a complete pair of existing self-field values. A new mounting state
// changes locomotion rules, but does not move the point echoed in a speed ACK.
func (s *observations) recordRateMountField(p *observed, field int, value uint32) {
	bit := uint8(mountMixedUpdate)
	if (field == unitFlags || field == unitMountDisplayID) && p.known[field] {
		old := p.fields[field]
		switch field {
		case unitFlags:
			if old^value == movementflags.Mounted {
				bit = mountFlagChange
			}
		case unitMountDisplayID:
			if (old == 0) != (value == 0) {
				bit = mountDisplayChange
			}
		}
	}
	if s.rateMountFields&bit != 0 {
		s.rateMountFields |= mountMixedUpdate
	}
	s.rateMountFields |= bit
}

func (s *observations) rateOnlyMountTransition() bool {
	p := &s.players[0]
	return s.bodyInputBarrier == modcb.BodyUpdateSelfField && s.rateMountFields == mountFlagChange|mountDisplayChange &&
		!p.receivedMovement && !p.receivedPosition && !p.receivedSpline && !p.receivedOwnCreate && !p.receivedMotionInvalid &&
		(p.fields[unitFlags]&movementflags.Mounted != 0) == (p.fields[unitMountDisplayID] != 0)
}
