package modrt

import (
	"context"
	"errors"
	"reflect"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Native's normal two-call ordering is separately exercised by
// TestTargetMovementBetweenCheckpointsReturnsKnownOngoingWithoutWrite. This
// typed RPC/callback boundary must not turn its second, unwritten RPC into a
// permanent UNKNOWN action that stops subsequent Lua decisions.
func TestPolicyApproachBetweenCheckpointsDoesNotInventUnknown(t *testing.T) {
	x := newInstanceEntryFixture(t)
	calls := 0
	x.handle = func(ctx context.Context, _ string, request, result proto.Message) error {
		r := &actionsv1.ApproachTargetRequest{}
		wire, _ := proto.Marshal(request)
		if err := proto.Unmarshal(wire, r); err != nil {
			t.Fatal(err)
		}
		calls++
		if calls != 2 {
			code := uint32(opcode.MSGMoveStartForward)
			if calls == 3 {
				code = opcode.MSGMoveHeartbeat
			}
			if _, err := x.callback.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: code, Payload: policyMovementPacket(22)}); err != nil {
				t.Fatal(err)
			}
		}
		proto.Merge(result, &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid, Moving: true,
			TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId,
				RangeYards: r.RangeYards, RequireLos: r.RequireLos, Phase: "approaching"}})
		return nil
	}
	a := instanceEntryAction("approach_target")
	a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
	first := x.step(t, a)
	if first.Outcome != behavior.ActionSettledUnverified || first.Payload["transport_written"] != true || len(x.callback.writes) != 1 {
		t.Fatal("first physical stride missing", first, x.callback.writes)
	}
	wait := x.step(t, a)
	if wait.Outcome != behavior.ActionSettledUnverified || wait.Payload["phase"] != "movement_checkpoint_pending" ||
		wait.Payload["native_movement_phase"] != "approaching" || wait.Payload["transport_written"] != false ||
		wait.Payload["effect_observed"] != false || wait.Payload["reconciliationRequired"] != nil || len(x.callback.writes) != 1 {
		t.Fatal("normal no-new-write checkpoint became UNKNOWN", wait, x.callback.writes)
	}
	if err := x.p.vm.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(x.p.vm.Outstanding()) != 0 {
		t.Fatal("known unwritten RPC retained a phantom UNKNOWN", x.p.vm.Outstanding())
	}
	next := x.step(t, a)
	if next.ActionID == wait.ActionID || next.Outcome != behavior.ActionSettledUnverified || next.Payload["transport_written"] != true || len(x.callback.writes) != 2 {
		t.Fatal("next distinct movement decision could not progress", next, x.callback.writes)
	}
}

func TestPolicyApproachCheckpointPreservesPriorUnknownAndRequiresExactProof(t *testing.T) {
	for _, mode := range []string{"ongoing", "not_moving", "motion_unknown", "wrong_session", "wrong_body", "wrong_target", "wrong_visit", "wrong_range", "ready", "ready_stationary", "ready_stationary_motion_unknown", "rpc_error", "entered_unknown", "entered_motion_unknown"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			d, err := x.p.vm.Decide(context.Background(), map[string]any{"request": map[string]any{"capability": "travel_to", "requestId": "retained-trip"}})
			if err != nil {
				t.Fatal(err)
			}
			old, err := x.p.vm.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: friendlyEncounterSession,
				ActionID: old, Outcome: behavior.ActionUnknown, Payload: map[string]any{"phase": "original_unknown_not_replayed"}}}); err != nil {
				t.Fatal(err)
			}
			if err = x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			before := x.p.vm.Outstanding()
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
				state := &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid, Moving: true,
					TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId,
						RangeYards: r.RangeYards, RequireLos: r.RequireLos, Phase: "approaching"}}
				switch mode {
				case "not_moving":
					state.Moving = false
				case "motion_unknown":
					state.MotionUnconfirmed = true
				case "wrong_session":
					state.SessionId = "replacement"
				case "wrong_body":
					state.SelfGuid++
				case "wrong_target":
					state.TargetMovement.TargetGuid++
				case "wrong_visit":
					state.TargetMovement.VisitId++
				case "wrong_range":
					state.TargetMovement.RangeYards++
				case "ready":
					state.TargetMovement.Ready = true
				case "ready_stationary":
					state.TargetMovement.Ready, state.Moving, state.TargetMovement.Phase = true, false, "in_position"
				case "ready_stationary_motion_unknown":
					state.TargetMovement.Ready, state.Moving, state.TargetMovement.Phase, state.MotionUnconfirmed = true, false, "in_position", true
				case "entered_unknown":
					_, _ = x.callback.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: opcode.MSGMoveStartForward, Payload: policyMovementPacket(22)})
				case "entered_motion_unknown":
					// This press entered a packet itself: its own outcome stays UNKNOWN.
					state.MotionUnconfirmed = true
					_, _ = x.callback.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: opcode.MSGMoveStartForward, Payload: policyMovementPacket(22)})
				}
				proto.Merge(result, state)
				if mode == "rpc_error" {
					return errors.New("native RPC result is uncertain")
				}
				return nil
			}
			a := instanceEntryAction("approach_target")
			a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
			r := x.step(t, a)
			if err := x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			// A repeat press during a running approach (K12, live 14 Dec) often
			// sees the body's sticky motion_unconfirmed from an earlier stride.
			// This dispatch wrote nothing: a factual no-write receipt that carries
			// the flag, never a second UNKNOWN and never a refusal.
			unconfirmed := mode == "motion_unknown" || mode == "ready_stationary_motion_unknown" || mode == "entered_motion_unknown"
			if r.Payload["motion_unconfirmed"] != nil && (!unconfirmed || r.Payload["motion_unconfirmed"] != true) {
				t.Fatal("motion_unconfirmed reported without the body flag", r)
			}
			if mode == "ongoing" || mode == "motion_unknown" {
				if r.Outcome != behavior.ActionSettledUnverified || r.Payload["phase"] != "movement_checkpoint_pending" || r.Payload["transport_written"] != false ||
					r.Payload["reconciliationRequired"] != nil || physical != 0 || !reflect.DeepEqual(before, x.p.vm.Outstanding()) ||
					unconfirmed && r.Payload["motion_unconfirmed"] != true {
					t.Fatal("known checkpoint changed prior UNKNOWN custody", r, physical, before, x.p.vm.Outstanding())
				}
			} else if mode == "ready_stationary" || mode == "ready_stationary_motion_unknown" {
				// Healers press approach on targets already in range every tick.
				// That known no-write must not grow the UNKNOWN ledger.
				if r.Outcome != behavior.ActionSettledUnverified || r.Payload["phase"] != "approach_ready_no_write" || r.Payload["transport_written"] != false ||
					r.Payload["reconciliationRequired"] != nil || physical != 0 || !reflect.DeepEqual(before, x.p.vm.Outstanding()) ||
					unconfirmed && r.Payload["motion_unconfirmed"] != true {
					t.Fatal("stationary ready approach not settled as a known no-write", r, physical)
				}
			} else if r.Outcome != behavior.ActionUnknown || r.Payload["phase"] == "movement_checkpoint_pending" {
				t.Fatal("uncertain/unbound reply was presented as known checkpoint", r)
			}
			for _, op := range x.p.vm.Outstanding() {
				if op.ActionID == old && reflect.DeepEqual(op, before[0]) {
					return
				}
			}
			t.Fatal("original UNKNOWN was changed or lost", before, x.p.vm.Outstanding())
		})
	}
}
