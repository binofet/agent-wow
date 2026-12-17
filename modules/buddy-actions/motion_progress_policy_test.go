package buddyactions

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The route works. Only its last input is refused, and no server echo of the
// body's own stop is coming. Keep the refusal in place through every packet
// of the original call so native retry changes cannot hide a Lua regression.
type refusedRouteStop struct {
	sessionAPI
	f         *fakeSession
	refused   int
	interrupt bool
	first     bool
}

func (r *refusedRouteStop) SendPacket(ctx context.Context, p *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if r.interrupt && p.Opcode == opcode.MSGMoveHeartbeat && (r.first || countPackets(r.f, opcode.MSGMoveHeartbeat) > 0) {
		return nil, modcb.PacketNotDispatchedError("test interrupted heartbeat")
	}
	if p.Opcode == opcode.MSGMoveStop && countPackets(r.f, opcode.MSGMoveStartForward) > 0 {
		r.refused++
		return nil, modcb.PacketNotDispatchedError("ground STOP transport scope is absent or no longer current")
	}
	return r.sessionAPI.SendPacket(ctx, p, opts...)
}

// Feed deterministic elapsed time to the full policy, replacing its VM each
// time. A reload must neither erase the deadline nor mint another press.
func walkClock(t *testing.T, p *instanceEntryPolicyFixture, ms int) {
	t.Helper()
	const key = "local function decide(frame)\n"
	src := strings.Replace(p.source, key, key+fmt.Sprintf("    frame.clock.monotonicMs=%d\n", ms), 1)
	if src == p.source {
		t.Fatal("decide hook missing")
	}
	if _, err := p.vm.Reload(t.Context(), withClassModules(src), p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
}

func TestMovementRecoveredWithoutStationaryProof(t *testing.T) {
	for _, distance := range []float32{8, 16, 7, 5, 6} {
		t.Run(fmt.Sprint(distance), func(t *testing.T) {
			deadline := distance == 6
			p := prepareGoToWith(t, distance, func(cmd map[string]any) {
				if deadline {
					cmd["onArrival"] = map[string]any{"task": "wait_here", "id": "no-late-hold"}
					cmd["deadlineMonotonicMs"] = 9000
				}
			})
			goalX := p.s.pos.x + distance
			p.dispatch("plan_route_leg")
			gate := &refusedRouteStop{sessionAPI: p.s.session, f: p.f, interrupt: distance <= 7, first: distance == 5}
			p.s.session = gate
			state := p.dispatch("travel_to").(*actionsv1.State)
			p.s.session = gate.sessionAPI
			if gate.refused == 0 || !state.MotionUnconfirmed || countPackets(p.f, opcode.MSGMoveStop) != 0 {
				t.Fatalf("lost STOP fixture: refusals=%d reason=%q motionUnconfirmed=%v stops=%d", gate.refused, state.Reason, state.MotionUnconfirmed, countPackets(p.f, opcode.MSGMoveStop))
			}
			obs, err := p.s.EncounterObservation(t.Context(), &emptypb.Empty{})
			if err != nil {
				t.Fatal(err)
			}
			me := obs.Players[fmt.Sprint(p.s.selfGUID)]
			if me == nil || !me.PositionEstimated || me.MovementKnown || !obs.Navigation.MotionUnconfirmed {
				t.Fatal("fixture did not reproduce the missing movement evidence", me)
			}
			walkClock(t, p, 10000)
			if out := p.step(); out["action"] != nil || p.currentTask()["uncertain"] == nil {
				t.Fatal("did not retain the unresolved trip", out["task"])
			}
			walkClock(t, p, 14999)
			if out := p.step(); out["action"] != nil {
				t.Fatal("premature press", out["action"])
			}
			walkClock(t, p, 15000)
			stop, _ := p.step()["action"].(map[string]any)
			if stop["capability"] != "stop_movement" || stop["targetGuid"] != stop["selfGuid"] {
				t.Fatalf("no fresh self STOP at the progress deadline: action=%v", stop)
			}
			request := p.decision.Output["actionRequestId"]
			id := p.reserve()
			if a := p.step()["action"]; a != nil {
				t.Fatal("a stop already in flight was repeated", a)
			}
			ctx := encounterHostContext(testEncounterKey, p.f.world.VisitRevision)
			md, _ := metadata.FromIncomingContext(ctx)
			md = md.Copy()
			md.Set("agentwow-policy-spell", strings.Repeat("c", 64))
			req := &actionsv1.ApproachTargetRequest{}
			instanceEntryPolicyDecode(t, stop, req, "sessionId", "selfGuid", "targetGuid", "visitId", "rangeYards")
			req.Stop = true
			stopped, err := p.s.ApproachTarget(metadata.NewIncomingContext(ctx, md), req)
			if err != nil || stopped.MotionUnconfirmed || stopped.Moving || countPackets(p.f, opcode.MSGMoveStop) != 1 {
				t.Fatalf("failed physical STOP: %v %v", err, stopped.GetReason())
			}
			payload := map[string]any{"capability": "stop_movement", "policy_request_id": request, "self_guid": stop["selfGuid"], "target_guid": stop["targetGuid"], "visit_id": stop["visitId"], "phase": "transport_written", "transport_written": true, "effect_observed": false, "sequence_id": "0"}
			if _, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: p.s.sessionID, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			stopX := p.s.pos.x
			legs := 1
			for i := 0; i < 18 && p.currentTask() != nil; i++ {
				a, _ := p.step()["action"].(map[string]any)
				if a == nil {
					continue
				}
				switch a["capability"] {
				case "travel_to":
					if deadline || legs == 1 && distance == 5 && a["x"].(float64) >= float64(goalX) || distance == 8 || a["x"].(float64) <= float64(stopX) {

						t.Fatal("replayed or did not advance past the stalled leg", a)
					}
					legs++
					stopX = float32(a["x"].(float64))
					key := p.reserve()
					p.receipt(key, a, p.native(a), false)
				case "instance_entry_status", "release_interaction", "plan_route_leg":
					key := p.reserve()
					p.receipt(key, a, p.native(a), false)
				default:
					t.Fatal("unexpected movement after STOP", a)
				}
			}
			want := 1
			if distance == 5 {
				want = 3
			} else if distance != 8 && !deadline {
				want = 2
			}
			last, _ := p.taskState()["last"].(map[string]any)
			rec, _ := p.taskState()["lastMotionRecovery"].(map[string]any)
			wantReason := map[float32]string{7: "fresh_stop_observed", 8: "settled_at_goal_after_uncertain_travel", 16: "settled_at_leg_after_uncertain_travel", 5: "fresh_stop_observed", 6: "fresh_stop_observed"}[distance]
			if rec["reason"] != wantReason || rec["stopAction"] == nil || rec["travelAction"] == nil || last["id"] != "trip-1" || deadline && last["reason"] != "deadline" || !deadline && (last["phase"] != "complete" || p.s.pos.x < goalX-1.5 || p.s.pos.x > goalX+1.5) {
				t.Fatalf("arrival, termination or recovery evidence missing, goalX=%f actual=%f legs=%d last=%v recovery=%v", goalX, p.s.pos.x, legs, last, rec)
			}
			if legs != want || p.currentTask() != nil || p.s.interactionToken != "" || countPackets(p.f, opcode.MSGMoveStartForward) != want || countPackets(p.f, opcode.MSGMoveStop) != want {
				t.Fatal("goal never closed or motion was replayed", p.methods)
			}
		})
	}
}
