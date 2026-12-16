package modrt

import (
	"context"
	"errors"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// DMW tank, 15 Dec 21:56: 28 approach_target UNKNOWNs stayed outstanding
// forever against a dead target. An observation read that began after the
// UNKNOWN, and shows the body's motion settled (or its visit replaced),
// retires it as settled_unverified. Nothing is replayed.
func TestUnknownApproachSettlesFromLaterObservedMotion(t *testing.T) {
	for _, mode := range []string{"motion_settled", "visit_replaced", "still_moving", "read_before_unknown", "other_body", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			physical := 0
			x.m.session.SendPacket = func(context.Context, uint32, []byte) error {
				physical++
				return errors.New("entered movement transport has unknown outcome")
			}
			x.handle = func(ctx context.Context, _ string, request, result proto.Message) error {
				r := &actionsv1.ApproachTargetRequest{}
				wire, _ := proto.Marshal(request)
				if err := proto.Unmarshal(wire, r); err != nil {
					t.Fatal(err)
				}
				_, _ = x.callback.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: opcode.MSGMoveStartForward, Payload: policyMovementPacket(22)})
				proto.Merge(result, &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid, Moving: true,
					TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId, RangeYards: r.RangeYards, Phase: "approaching"}})
				return nil
			}
			early := x.m.unsettledMovementClock()
			a := instanceEntryAction("approach_target")
			a["targetGuid"], a["rangeYards"] = "123", float64(3.5)
			r := x.step(t, a)
			if err := x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			if r.Outcome != behavior.ActionUnknown || !holdsUnknown(x.p.vm, r.ActionID) {
				t.Fatal("fixture did not leave an UNKNOWN approach", r, x.p.vm.Outstanding())
			}
			sent := physical
			read := x.m.unsettledMovementClock()
			obs := &actionsv1.EncounterObservationResponse{SessionId: friendlyEncounterSession, SelfGuid: friendlyEncounterSelf, VisitId: 1,
				Recovery: &actionsv1.RecoveryState{MotionPending: false}}
			switch mode {
			case "visit_replaced":
				obs.VisitId, obs.Recovery.MotionPending = 2, true
			case "still_moving":
				obs.Recovery.MotionPending = true
			case "read_before_unknown":
				read = early
			case "other_body":
				obs.SelfGuid++
			case "unavailable":
				obs.Reason = "world_observation_unavailable"
			}
			var got *behavior.ActionReceipt
			x.p.vm.SetIngressObserver(func(_ string, _ uint64, _ []byte, rc *behavior.ActionReceipt) {
				if rc != nil && rc.ActionID == r.ActionID {
					got = rc
				}
			})
			x.m.settleUnknownMovement(friendlyEncounterSession, obs, read)
			if got != nil && (got.Outcome != behavior.ActionSettledUnverified || got.Payload["phase"] != "unknown_motion_settled_by_observation" ||
				got.Payload["transport_outcome_unknown"] != true || got.Payload["settledBy"] != mode || got.Payload["targetGuid"] != "123" || got.Payload["replayed"] != false) {
				t.Fatal("settled receipt payload", got)
			}
			if err := x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			settled := !holdsUnknown(x.p.vm, r.ActionID)
			if want := mode == "motion_settled" || mode == "visit_replaced"; settled != want {
				t.Fatalf("settled=%t want %t: %v", settled, want, x.p.vm.Outstanding())
			}
			if settled && got == nil {
				t.Fatal("settled without a receipt reaching Lua")
			}
			for _, row := range x.p.vm.Outstanding() {
				if row.ActionID == r.ActionID && settled {
					t.Fatal("settled approach still outstanding", row)
				}
			}
			if physical != sent {
				t.Fatal("settlement replayed a write")
			}
			if !settled {
				// A later qualifying read still settles it: custody is retained.
				later := x.m.unsettledMovementClock()
				obs.SelfGuid, obs.Reason, obs.VisitId, obs.Recovery.MotionPending = friendlyEncounterSelf, "", 1, false
				x.m.settleUnknownMovement(friendlyEncounterSession, obs, later)
				_ = x.p.vm.Drain(context.Background())
				if holdsUnknown(x.p.vm, r.ActionID) {
					t.Fatal("custody lost: a later settled read did not retire it")
				}
			}
		})
	}
}
