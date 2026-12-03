package buddyworld

import (
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"strings"
)

// A channel-only value update contains no new geometry. Retain its input
// barrier, but distinguish positively observed idle for a new stationary trip.
func (s *observations) channelPositionClass() string {
	p := &s.players[0]
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField || len(s.bodyInputFields) == 0 || p.receivedMovement || p.receivedPosition || p.receivedSpline || p.receivedOwnCreate || p.receivedMotionInvalid {
		return ""
	}
	for _, row := range s.bodyInputFields {
		field, _, _ := strings.Cut(row, "=")
		if field != "0x0014" && field != "0x0015" && field != "0x0016" {
			return ""
		}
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
