package buddyworld

import (
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"strconv"
	"strings"
)

// A channel-only value update contains no new geometry. Retain its input
// barrier, but distinguish positively observed idle for a new stationary trip.
func (s *observations) stationaryStateClass() string {
	p := &s.players[0]
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField || len(s.bodyInputFields) == 0 || p.receivedMovement || p.receivedPosition || p.receivedSpline || p.receivedOwnCreate || p.receivedMotionInvalid {
		return ""
	}
	stun := false
	for _, row := range s.bodyInputFields {
		field, _, _ := strings.Cut(row, "=")
		if field == "0x003b" {
			_, values, ok := strings.Cut(row, "=")
			a, b, split := strings.Cut(values, ">")
			before, e1 := strconv.ParseUint(a, 0, 32)
			after, e2 := strconv.ParseUint(b, 0, 32)
			if !ok || !split || e1 != nil || e2 != nil || (before^after)&uint64(movementflags.UnsafeUnitFlags|movementflags.CannotSwim) != 0x40000 {
				return ""
			}
			stun = true
		} else if field != "0x0014" && field != "0x0015" && field != "0x0016" {
			return ""
		}
	}
	if stun {
		return modcb.BodyUpdateStunState
	}
	if !p.known[unitChannelObject] || !p.known[unitChannelObject+1] || !p.known[unitChannelSpell] {
		return ""
	}
	if p.fields[unitChannelObject] == 0 && p.fields[unitChannelObject+1] == 0 && p.fields[unitChannelSpell] == 0 {
		return modcb.BodyUpdateChannelIdle
	}
	return modcb.BodyUpdateChannelActive
}

// Current channel knowledge is independent of whether this batch also
// revoked physical continuity. Mixed updates cannot leave a stale idle fact.
func (s *observations) channelState() string {
	p := &s.players[0]
	if !p.known[unitChannelObject] || !p.known[unitChannelObject+1] || !p.known[unitChannelSpell] {
		return "unknown"
	}
	if p.fields[unitChannelObject] == 0 && p.fields[unitChannelObject+1] == 0 && p.fields[unitChannelSpell] == 0 {
		return "idle"
	}
	return "active"
}

func (s *observations) stunState() string {
	p := &s.players[0]
	if !p.known[unitFlags] {
		return "unknown"
	}
	if p.fields[unitFlags]&0x40000 != 0 {
		return "active"
	}
	return "idle"
}
