package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRecoveryInteractionHoldsPolicyMovementWithoutBlockingExplicitCast(t *testing.T) {
	x := newCombatExecutionFixture(t, combatReplayCatalog, 585)
	if _, err := x.s.AcquireIdleInteraction(x.ctx, &actionsv1.IdleInteractionRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Owner: "recovery", LeaseMs: 30000}); status.Code(err) != codes.InvalidArgument {
		t.Fatal("idle path acquired operator hold", err)
	}
	if _, err := x.s.AcquireInteraction(x.ctx, &actionsv1.InteractionRequest{Owner: "recovery", LeaseMs: 30000}); status.Code(err) != codes.PermissionDenied {
		t.Fatal("policy acquired operator hold", err)
	}
	lease, err := x.s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "recovery", LeaseMs: 30000})
	if err != nil {
		t.Fatal(err)
	}
	before := len(x.f.packets)
	x.f.world.Owner.Health = 20 // useful healing must not delay operator recovery casts
	d := x.decide()
	action, _ := d.Output["action"].(map[string]any)
	if action != nil || d.Output["followFormation"] != nil || d.Output["portalCatchup"] != nil || d.Output["phase"] != "operator_recovery_hold" {
		t.Fatal("policy surrendered operator origin", d.Output)
	}
	if _, err = x.s.ReleaseInteraction(x.ctx, &actionsv1.InteractionRelease{Owner: "recovery", Token: lease.Token}); status.Code(err) != codes.PermissionDenied {
		t.Fatal("policy released observed token", err)
	}
	target := x.f.world.RequestedCreature.Guid
	moved, err := x.s.ApproachTarget(x.ctx, &actionsv1.ApproachTargetRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, TargetGuid: target, RangeYards: 5})
	if err != nil || moved.GetTargetMovement().GetPhase() != "movement_occupied" || len(x.f.packets) != before {
		t.Fatal("approach escaped hold", moved, err, x.f.packets)
	}
	if _, err = x.s.ReleaseInteraction(context.Background(), &actionsv1.InteractionRelease{Owner: "recovery", Token: lease.Token}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryInteractionKeepsGenericCastAndFiniteExpiry(t *testing.T) {
	s, f, advance := genericCastRig(t)
	lease, err := s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "recovery", LeaseMs: 1000})
	if err != nil {
		t.Fatal(err)
	}
	before := countPackets(f, opcode.CMSGCastSpell)
	if _, err = s.CastSpell(context.Background(), genericRequest(s, 133)); err != nil || countPackets(f, opcode.CMSGCastSpell) != before+1 || s.interactionToken != lease.Token {
		t.Fatal("hold blocked explicit learned cast", err, s.stateLocked())
	}
	advance(2 * time.Second)
	s.mu.Lock()
	s.expireInteractionLocked()
	s.mu.Unlock()
	if s.state.InteractionOwner != "" {
		t.Fatal("finite hold failed to expire", s.stateLocked())
	}
}
