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

// Retain the actual ambiguous named-task receipt as a Lua observation. It is
// not an admission gate: distinct future presses still use the common writer.
func (s *Service) rememberStarterPressLocked(op *supportAttempt) {
	if op != nil && op.view.TransportOutcomeUnknown && s.starterSpells.uncertainStrike == nil {
		s.starterSpells.uncertainStrike = op
	}
}

// Check only whether the Lua command still belongs to its original live task.
// Gameplay observations never become another permission check after selection.
func (s *Service) starterTaskCommandCurrentLocked(ctx context.Context, b practiceLifecycleBinding) bool {
	return ctx.Err() == nil && !s.closed && s.sessionID == b.session && s.selfGUID == b.self &&
		s.state.Practicing == b.enabled && s.practiceTarget == b.target && s.practiceUntil == b.until &&
		(!b.enabled || s.now().Before(b.until))
}

func (s *Service) starterFargodeepCommandCurrentLocked(ctx context.Context) bool {
	if ctx.Err() != nil || s.closed {
		return false
	}
	scope, _ := ctx.Value(fargodeepReadinessKey{}).(*fargodeepReadinessScope)
	if scope == nil {
		return true
	}
	f := s.fargodeep
	return s.sessionID == scope.session && s.selfGUID == scope.self && f.active && f.session == scope.partySession &&
		f.target == scope.target && f.engager == scope.engager && f.until == scope.until && s.assistUntil == scope.assistUntil &&
		s.state.Assisting && s.now().Before(f.until) && s.now().Before(s.assistUntil) &&
		(scope.revision == "" || s.starterSpells.revision == scope.revision)
}
