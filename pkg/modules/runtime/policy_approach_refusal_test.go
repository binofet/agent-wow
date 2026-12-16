package modrt

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// This is the native response from a route refused before any movement packet.
// Returning an RPC successfully is not an unknown transport attempt.
func TestPolicyApproachKnownRouteRefusalIsNotUnknown(t *testing.T) {
	// follow_navigation_unavailable piled 830 UNKNOWN presses into Eviljoel's
	// ledger in Dire Maul when an unreachable target was pressed repeatedly.
	for _, phase := range []string{"creature_clearance_route_unavailable", "follow_navigation_unavailable", "follow_navigation_timeout", "follow_navigation_invalid_target", "follow_navigation_invalid_step", "follow_speed_unknown"} {
		t.Run(phase, func(t *testing.T) { approachKnownRouteRefusal(t, phase) })
	}
}

func approachKnownRouteRefusal(t *testing.T, phase string) {
	x := newInstanceEntryFixture(t)
	x.handle = func(_ context.Context, method string, request, result proto.Message) error {
		r := &actionsv1.ApproachTargetRequest{}
		wire, err := proto.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if err = proto.Unmarshal(wire, r); err != nil {
			t.Fatal(err)
		}
		if method != actionsv1.BuddyActions_ApproachTarget_FullMethodName || r.TargetGuid != 123 {
			t.Fatal("wrong installed route or target", method, r)
		}
		proto.Merge(result, &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid, NavReason: approachRefusalNavReason,
			TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId,
				RangeYards: r.RangeYards, RequireLos: r.RequireLos, Phase: phase}})
		return nil
	}
	a := instanceEntryAction("approach_target")
	a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
	r := x.step(t, a)
	if r.Outcome != behavior.ActionNotDispatched || r.Payload["phase"] != phase ||
		r.Payload["transport_written"] != false || r.Payload["effect_observed"] != false ||
		r.Payload["self_guid"] != "22" || r.Payload["target_guid"] != "123" || r.Payload["visit_id"] != "1" || len(x.callback.writes) != 0 {
		t.Fatal("known native route refusal became ambiguous or lost its identity", r, x.callback.writes)
	}
	// Lua needs the same reply's navmesh reason to tell a floor-less
	// destination from a clearance or distance refusal. Other phases keep
	// their own (empty) detail rather than a stale navigation string.
	want := ""
	if strings.HasPrefix(phase, "follow_navigation_") {
		want = approachRefusalNavReason
	}
	if r.Payload["detail"] != want {
		t.Fatalf("approach refusal detail = %q, want %q", r.Payload["detail"], want)
	}
}

const approachRefusalNavReason = "client navmesh planner: find navigation path: destination: no nearby ground polygon"

func TestPolicyApproachRefusalKeepsCleanupAndOriginalUnknownSeparate(t *testing.T) {
	for _, mode := range []string{"known_cleanup_refusal", "unknown_cleanup", "written_prefix_unknown_cleanup"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			d, err := x.p.vm.Decide(context.Background(), map[string]any{"request": map[string]any{"capability": "travel_to", "requestId": "old-trip"}})
			if err != nil {
				t.Fatal(err)
			}
			old, err := x.p.vm.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			_, err = x.p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: friendlyEncounterSession,
				ActionID: old, Outcome: behavior.ActionUnknown, Payload: map[string]any{"phase": "old_trip_unknown"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			before := x.p.vm.Outstanding()
			physical := 0
			x.m.session.SendPacket = func(context.Context, uint32, []byte) error {
				physical++
				if mode == "known_cleanup_refusal" {
					return modcb.PacketNotDispatchedError("current body rate acknowledgement required")
				}
				if mode == "written_prefix_unknown_cleanup" && physical == 1 {
					return nil
				}
				return errors.New("cleanup STOP transport outcome unknown")
			}
			x.handle = func(ctx context.Context, _ string, request, result proto.Message) error {
				r := &actionsv1.ApproachTargetRequest{}
				wire, _ := proto.Marshal(request)
				if err := proto.Unmarshal(wire, r); err != nil {
					t.Fatal(err)
				}
				packet := &modv1.SendPacketRequest{Opcode: opcode.MSGMoveStop, Payload: policyMovementPacket(22)}
				if mode == "written_prefix_unknown_cleanup" {
					if _, err := x.callback.SendPacket(ctx, packet); err != nil {
						t.Fatal(err)
					}
				}
				_, writeErr := x.callback.SendPacket(ctx, packet)
				if mode != "known_cleanup_refusal" {
					if _, err := x.callback.SendPacket(ctx, packet); !modcb.PacketWasNotDispatched(err) {
						t.Fatal("same unknown cleanup was replayed", err)
					}
				}
				proto.Merge(result, &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid,
					MotionUnconfirmed: mode != "known_cleanup_refusal" && writeErr != nil,
					TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId,
						RangeYards: r.RangeYards, RequireLos: r.RequireLos, Phase: "creature_clearance_route_unavailable"}})
				// Native route refusal returns State,nil even when its cleanup STOP failed.
				return nil
			}
			a := instanceEntryAction("approach_target")
			a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
			r := x.step(t, a)
			if err := x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			if r.ActionID == old || r.Payload["native_movement_phase"] != "creature_clearance_route_unavailable" || r.Payload["effect_observed"] != false {
				t.Fatal("lost route/operation identity or invented an effect", r)
			}
			if mode == "known_cleanup_refusal" {
				detail, _ := r.Payload["detail"].(string)
				if r.Outcome != behavior.ActionNotDispatched || physical != 1 || !reflect.DeepEqual(before, x.p.vm.Outstanding()) || !strings.Contains(detail, "current body rate acknowledgement required") {
					t.Fatal("known prewrite refusal became UNKNOWN or changed original custody", r, physical, x.p.vm.Outstanding())
				}
			} else {
				want := 1
				if mode == "written_prefix_unknown_cleanup" {
					want = 2
				}
				if r.Outcome != behavior.ActionUnknown || r.Payload["reconciliationRequired"] != true || r.Payload["transport_outcome_unknown"] != true || physical != want ||
					r.Payload["transport_written"] != (mode == "written_prefix_unknown_cleanup") || len(x.p.vm.Outstanding()) != len(before)+1 {
					t.Fatal("cleanup uncertainty/prefix was retired or replayed", r, physical, x.p.vm.Outstanding())
				}
				found := false
				for _, prior := range x.p.vm.Outstanding() {
					if prior.ActionID == old {
						found = reflect.DeepEqual(before[0], prior)
					}
				}
				if !found {
					t.Fatal("rewrote original unknown", before, x.p.vm.Outstanding())
				}
			}
		})
	}
}

func TestPolicyApproachRefusalRequiresExactTypedCurrentEcho(t *testing.T) {
	for _, mode := range []string{"session", "self", "target", "visit", "range", "minimum", "clearance", "los", "behind", "ready", "missing", "active_phase", "old_motion_unknown"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			x.handle = func(_ context.Context, _ string, request, result proto.Message) error {
				r := &actionsv1.ApproachTargetRequest{}
				wire, _ := proto.Marshal(request)
				if err := proto.Unmarshal(wire, r); err != nil {
					t.Fatal(err)
				}
				v := &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId, RangeYards: r.RangeYards, RequireLos: true, Phase: "creature_clearance_route_unavailable"}
				s := &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid, TargetMovement: v}
				switch mode {
				case "session":
					s.SessionId = "replaced"
				case "self":
					s.SelfGuid++
				case "target":
					v.TargetGuid++
				case "visit":
					v.VisitId++
				case "range":
					v.RangeYards++
				case "minimum":
					v.MinRangeYards++
				case "clearance":
					v.ClearanceTargetGuids = []uint64{44}
				case "los":
					v.RequireLos = false
				case "behind":
					v.Behind = true
				case "ready":
					v.Ready = true
				case "missing":
					s.TargetMovement = nil
				case "active_phase":
					v.Phase = "approaching"
				case "old_motion_unknown":
					s.MotionUnconfirmed = true
				}
				proto.Merge(result, s)
				return nil
			}
			a := instanceEntryAction("approach_target")
			a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
			r := x.step(t, a)
			if r.Outcome == behavior.ActionNotDispatched || r.Payload["transport_written"] != false || len(x.callback.writes) != 0 {
				t.Fatal("uncorrelated/uncertain response became a known refusal", mode, r)
			}
		})
	}
}

// Lua reads which creature clearances refused the route from the outcome,
// not from text: DMW West, 16 Dec, the target's own pack blocked melee.
func TestPolicyApproachClearanceRefusalNamesItsBlockers(t *testing.T) {
	for _, c := range []struct {
		block  string
		guids  []uint64
		phase  string
		expect []any
	}{
		{"goal_inside_clearance", []uint64{17379391154440634570, 17379391154457411791}, "creature_clearance_route_unavailable", []any{"17379391154440634570", "17379391154457411791"}},
		{"route_through_clearance", []uint64{17379391154474189078}, "creature_clearance_route_unavailable", []any{"17379391154474189078"}},
		{"", nil, "follow_navigation_unavailable", nil},
	} {
		t.Run(c.phase+"/"+c.block, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			x.handle = func(_ context.Context, _ string, request, result proto.Message) error {
				r := &actionsv1.ApproachTargetRequest{}
				wire, _ := proto.Marshal(request)
				if err := proto.Unmarshal(wire, r); err != nil {
					t.Fatal(err)
				}
				proto.Merge(result, &actionsv1.State{SessionId: r.SessionId, SelfGuid: r.SelfGuid,
					TargetMovement: &actionsv1.TargetMovementState{TargetGuid: r.TargetGuid, VisitId: r.VisitId,
						RangeYards: r.RangeYards, RequireLos: r.RequireLos, Phase: c.phase, ClearanceBlock: c.block, ClearanceBlockingGuids: c.guids}})
				return nil
			}
			a := instanceEntryAction("approach_target")
			a["targetGuid"], a["rangeYards"], a["requireLos"] = "123", float64(3.5), true
			r := x.step(t, a)
			if r.Outcome != behavior.ActionNotDispatched || r.Payload["phase"] != c.phase {
				t.Fatal("refusal not reported", r)
			}
			if c.block == "" {
				if _, ok := r.Payload["clearance_block"]; ok {
					t.Fatal("clearance facts on a non-clearance refusal", r.Payload)
				}
				return
			}
			if r.Payload["clearance_block"] != c.block || !reflect.DeepEqual(r.Payload["clearance_blocking_guids"], c.expect) {
				t.Fatalf("blockers not reported: %v %v", r.Payload["clearance_block"], r.Payload["clearance_blocking_guids"])
			}
		})
	}
}
