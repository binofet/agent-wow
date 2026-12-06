package buddyactions

import (
	"context"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Typed spell RPCs preserve their public DTOs, but share one actuator and one
// per-press receipt ledger. Target choice and gameplay permission remain Lua's.
// No observation read or movement preparation is needed to encode a press.
func (s *Service) typedSpellPressLocked(ctx context.Context, session string, self uint64, spell uint32, target uint64, capability string, decorate func(*supportAttempt)) (*actionsv1.State, error) {
	if session == "" || self == 0 || spell == 0 {
		return nil, status.Error(codes.InvalidArgument, "session, caster and spell ID required")
	}
	r := &actionsv1.CastSpellRequest{SessionId: session, SelfGuid: self, SpellId: spell}
	if target != 0 {
		mask := uint32(2)
		switch target >> 48 {
		case 0xf101:
			mask = 0x8000 // exact caller-selected corpse, not a native substitute
		case 0xf110:
			mask = 0x800
		}
		r.Targets = &actionsv1.SpellCastTargets{Mask: mask, ObjectGuid: target}
	}
	return s.castPressLocked(ctx, r, capability, decorate)
}
