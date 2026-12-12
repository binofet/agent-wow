package buddyworld

import (
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
)

// NewReplayService decodes a recorded server packet stream offline. now
// supplies the recording's own clock, so ages and countdowns in snapshots are
// relative to capture time. subjectGUID fills the Owner slot of each snapshot
// with any one observed player; zero observes only selfGUID. The service has
// no session client and never writes.
func NewReplayService(selfGUID, subjectGUID uint64, now func() time.Time) *Service {
	s := newService(selfGUID, subjectGUID)
	s.now = now
	return s
}

// DecodeCombatEvent decodes one server combat packet (cast start, launch and
// failure, damage, heal, death) exactly as the live combat journal does. It
// returns nil for an opcode the journal does not admit.
func DecodeCombatEvent(op uint32, payload []byte, self uint64) *worldv1.CombatEvent {
	return decodeCombatEvent(op, payload, self)
}
