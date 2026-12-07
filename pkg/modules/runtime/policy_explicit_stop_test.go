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
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestPolicyExplicitStopUsesScopedCallbackWithoutReplayingOldUnknown(t *testing.T) {
	for _, mode := range []string{"written", "physical_refusal", "transport_unknown", "unscoped"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			// Retain an independently owned old action. The new STOP must not
			// settle, replace or dispatch that action again.
			d, err := x.p.vm.Decide(context.Background(), map[string]any{"request": map[string]any{"capability": "travel_to", "requestId": "old-trip"}})
			if err != nil {
				t.Fatal(err)
			}
			oldID, err := x.p.vm.ReserveAction(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: friendlyEncounterSession, ActionID: oldID, Outcome: behavior.ActionUnknown, Payload: map[string]any{"phase": "old_trip_unknown"}}}); err != nil {
				t.Fatal(err)
			}
			if err = x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			before := x.p.vm.Outstanding()
			attempt := strings.Repeat("b", 64)
			// Core's physical visit counter is independent of the World/Lua
			// visit (1) already checked by the native request below.
			scope := instanceEntryScope()
			physical, fallback := 0, 0
			var token string
			x.m.session.SendPacket = func(context.Context, uint32, []byte) error { fallback++; return nil }
			x.m.session.SendScopedPacket = func(ctx context.Context, code uint32, body []byte, got *modv1.TransportScope) error {
				origin := modsession.WriteOriginFromContext(ctx)
				if code != opcode.MSGMoveStop || !reflect.DeepEqual(body, policyMovementPacket(22)) || !proto.Equal(scope, got) ||
					origin.SessionID != friendlyEncounterSession || origin.Module != actionsModule || origin.Writer != "lua" || origin.ActionID == "" || origin.MovementAttempt != attempt {
					t.Fatal("new scoped STOP lost exact physical/caller identity", code, got, origin)
				}
				physical++
				switch mode {
				case "physical_refusal":
					return modcb.PacketNotDispatchedError("current physical scope refused")
				case "transport_unknown":
					return errors.New("physical STOP write outcome unknown")
				}
				return nil
			}
			x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
				r := &actionsv1.ApproachTargetRequest{}
				raw, err := proto.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				if err = proto.Unmarshal(raw, r); err != nil {
					t.Fatal(err)
				}
				if method != actionsv1.BuddyActions_ApproachTarget_FullMethodName || !r.Stop || r.SelfGuid != 22 || r.TargetGuid != 22 || r.VisitId != 1 {
					t.Fatal("distinct STOP did not use its exact installed RPC", method, request)
				}
				token, _ = modcb.IncomingPolicySpell(instanceEntryIncoming(ctx))
				packet := &modv1.SendPacketRequest{Opcode: opcode.MSGMoveStop, Payload: policyMovementPacket(22), TransportScope: scope}
				if mode == "unscoped" {
					packet.TransportScope = nil
				}
				// The maintained callback routes scoped native requests through
				// Manager.moduleScopedPacketWriter, never the unscoped fallback.
				_, writeErr := x.callback.SendPacket(modcb.WithMovementAttempt(ctx, attempt), packet)
				if mode == "transport_unknown" {
					if _, err := x.callback.SendPacket(modcb.WithMovementAttempt(ctx, attempt), packet); !modcb.PacketWasNotDispatched(err) || physical != 1 {
						t.Fatal("ambiguous STOP callback was replayed", physical, err)
					}
				}
				proto.Merge(result, &actionsv1.State{SessionId: friendlyEncounterSession, SelfGuid: 22, MotionUnconfirmed: writeErr != nil})
				return writeErr
			}
			action := instanceEntryAction("stop_movement")
			action["targetGuid"], action["rangeYards"] = "22", float64(0)
			receipt := x.step(t, action)
			if err = x.p.vm.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			if receipt.ActionID == oldID || receipt.Payload["effect_observed"] != false || !reflect.DeepEqual(before, x.p.vm.Outstanding()) {
				t.Fatal("new STOP changed original custody or asserted a game effect", before, x.p.vm.Outstanding(), receipt)
			}
			if mode == "unscoped" {
				if physical != 0 || fallback != 1 || receipt.Payload["transport_written"] != true {
					t.Fatal("legacy unscoped STOP changed", physical, fallback, receipt)
				}
			} else if physical != 1 || fallback != 0 || receipt.Payload["transport_written"] != (mode == "written") {
				t.Fatal("scoped STOP never reached its physical writer or fell back", physical, fallback, receipt)
			}
			if mode == "written" && (receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["phase"] != "transport_written") {
				t.Fatal("written STOP was not reported factually", receipt)
			}
			if mode == "transport_unknown" && receipt.Payload["phase"] != "transport_unconfirmed_no_retry" {
				t.Fatal("ambiguous STOP became success", receipt)
			}
			// Returning the RPC retires only this dispatch token. Neither
			// a second callback nor a status read can replay the STOP.
			ctx := instanceEntryIncoming(modcb.WithMovementAttempt(modcb.WithPolicySpell(context.Background(), token), attempt))
			if err := x.m.moduleScopedPacketWriter(friendlyEncounterSession, actionsModule)(ctx, opcode.MSGMoveStop, policyMovementPacket(22), scope); !modcb.PacketWasNotDispatched(err) {
				t.Fatal("returned STOP token remained writable", err)
			}
		})
	}
}

func TestPolicyExplicitScopedStopDoesNotAdmitOtherMotionOrStaleSources(t *testing.T) {
	for _, mode := range []string{"start", "heartbeat", "foreign_body", "foreign_visit", "foreign_motion", "foreign_session", "approach", "old_unknown", "retired"} {
		t.Run(mode, func(t *testing.T) {
			m := New(nil, nil, nil)
			t.Cleanup(m.cancel)
			op := &policySpell{capability: "stop_movement", encounterVisit: 1, admitted: true, movement: &policyMovement{self: 22, stop: true},
				origin: modsession.WriteOrigin{SessionID: "cleanup", Module: actionsModule, Writer: "lua", ActionID: "2"}}
			token := strings.Repeat("c", 64)
			m.policySpells.active = map[string]*policySpell{token: op}
			writes := 0
			m.session.SendScopedPacket = func(_ context.Context, _ uint32, _ []byte, scope *modv1.TransportScope) error {
				// The physical writer validates its current Core source. It
				// must never compare that revision to World's separate counter.
				if !proto.Equal(scope, instanceEntryScope()) {
					return modcb.PacketNotDispatchedError("physical source no longer current")
				}
				writes++
				return nil
			}
			m.session.SendPacket = func(context.Context, uint32, []byte) error { t.Fatal("scoped STOP fell back"); return nil }
			code, body, scope, sid := uint32(opcode.MSGMoveStop), policyMovementPacket(22), instanceEntryScope(), "cleanup"
			switch mode {
			case "start":
				code = opcode.MSGMoveStartForward
			case "heartbeat":
				code = opcode.MSGMoveHeartbeat
			case "foreign_body":
				body, scope.SelfGuid = policyMovementPacket(23), 23
			case "foreign_visit":
				scope.VisitRevision++
			case "foreign_motion":
				scope.MotionRevision++
			case "foreign_session":
				sid = "replaced"
			case "approach":
				op.capability, op.movement.stop = "approach", false
			case "old_unknown":
				op.movement.unknown = true
			case "retired":
				delete(m.policySpells.active, token)
			}
			ctx := instanceEntryIncoming(modcb.WithPolicySpell(context.Background(), token))
			if err := m.moduleScopedPacketWriter(sid, actionsModule)(ctx, code, body, scope); !modcb.PacketWasNotDispatched(err) || writes != 0 {
				t.Fatal("cleanup STOP expanded movement or source authority", mode, writes, err)
			}
		})
	}
}
