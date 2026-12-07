package buddyactions

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func idleAfterRefusedTarget(t *testing.T) (*Service, *fakeSession, context.Context, *actionsv1.IdleInteractionRequest) {
	t.Helper()
	s, f, approach, ctx, _ := targetMovementFixture(t)
	s.planMapPath = func(context.Context, string, uint32, position, position) ([]position, error) {
		return nil, errors.New("fixture complete route unavailable")
	}
	out, err := s.ApproachTarget(ctx, approach)
	if err != nil || out.GetTargetMovement().GetTargetGuid() != approach.TargetGuid || !s.now().Before(s.targetMovement.until) {
		t.Fatal("fixture did not retain its actual refused approach", out, err)
	}
	if s.targetMovementExecuting || s.bodyMoving || out.Moving || out.MotionUnconfirmed || len(f.packets) != 0 || s.transportSequence != 0 {
		t.Fatal("fixture must prove a completed no-write approach, not unknown or active motion", out, len(f.packets))
	}
	return s, f, ctx, &actionsv1.IdleInteractionRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
		VisitId: s.encounterVisit.revision, Owner: "exploration", LeaseMs: 6000}
}

func TestIdleInteractionSameLuaWriterMayFollowCompletedNoWriteApproach(t *testing.T) {
	s, f, ctx, r := idleAfterRefusedTarget(t)
	before, until := idleRawSnapshot(t, s), s.targetMovement.until
	lease, err := s.AcquireIdleInteraction(ctx, r)
	if err != nil || lease.GetToken() == "" {
		t.Fatal("same Lua writer's cached no-write intent blocked its new chosen task", err, s.stateLocked())
	}
	// Acquiring metadata must neither erase the failed approach nor issue its
	// replay/STOP. The old route and every transport result remain factual.
	after := idleRawSnapshot(t, s)
	for _, key := range []string{"state", "token", "until", "binding", "lastStep"} {
		delete(before, key)
		delete(after, key)
	}
	if !reflect.DeepEqual(before, after) || s.targetMovement.until != until || len(f.packets) != 0 || s.transportSequence != 0 {
		t.Fatal("handoff mutated unrelated cached/physical custody", before, after, len(f.packets))
	}
}

func TestIdleInteractionTargetIntentHandoffKeepsForeignAndUnknownCustody(t *testing.T) {
	for _, mode := range []string{"foreign_writer", "revoked_writer", "non_exploration", "foreign_movement", "active_move", "unknown_move", "executing_target", "unknown_cast", "body", "visit", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			s, f, ctx, r := idleAfterRefusedTarget(t)
			switch mode {
			case "foreign_writer":
				ctx = encounterHostContext("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", r.VisitId)
			case "revoked_writer":
				s.hostEncounterEpoch++
			case "non_exploration":
				r.Owner = "trade"
			case "foreign_movement":
				s.movementOwner = movementOwner{owner: "task:other", token: "original", until: s.now().Add(time.Second)}
			case "active_move":
				s.state.Moving = true
			case "unknown_move":
				s.state.MotionUnconfirmed = true
			case "executing_target":
				s.targetMovementExecuting = true
			case "unknown_cast":
				s.supportOp = &supportAttempt{view: actionsv1.SpellOperation{Phase: "outcome_unconfirmed_no_retry", SpellId: 118}}
			case "body":
				r.SelfGuid++
			case "visit":
				r.VisitId++
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			before := idleRawSnapshot(t, s)
			_, err := s.AcquireIdleInteraction(ctx, r)
			if err == nil || mode != "cancelled" && status.Code(err) != codes.FailedPrecondition {
				t.Fatal("foreign/unresolved/replaced operation lost its barrier", err)
			}
			idleNoEffects(t, s, f, before)
		})
	}
}
