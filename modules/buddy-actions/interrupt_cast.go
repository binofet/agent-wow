package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
)

// InterruptCast executes exactly the selected learned spell on exactly the
// selected active cast. Lua, rather than this harness, prioritizes enemy heals.
func (s *Service) InterruptCast(ctx context.Context, r *actionsv1.InterruptCastRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), r.GetSelfGuid(), r.GetSpellId(), r.GetTargetGuid(), "interrupt", nil)
}
