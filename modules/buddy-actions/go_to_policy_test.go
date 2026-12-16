package buddyactions

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func goToCommand(p *instanceEntryPolicyFixture, dx float32) map[string]any {
	w := p.f.world.Self
	return map[string]any{"task": "go_to", "id": "trip-1", "mapId": w.MapId, "x": w.X + dx, "y": w.Y, "z": w.Z, "arrivalDistance": 1.5}
}

func prepareGoTo(t *testing.T, offset float32) *instanceEntryPolicyFixture {
	t.Helper()
	return prepareGoToWith(t, offset, nil)
}

func prepareGoToWith(t *testing.T, offset float32, configure func(map[string]any)) *instanceEntryPolicyFixture {
	t.Helper()
	p := newInstanceEntryPolicyFixture(t)
	p.s.planLegPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
		end := goal
		if end.x-from.x > 9 {
			end.x = from.x + 9
		}
		return denseRouteLeg(from, end), nil
	}
	p.s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
		return denseRouteLeg(from, goal), nil
	}
	p.s.approachDelay = func(ctx context.Context, d time.Duration) error {
		p.advance(d)
		return ctx.Err()
	}
	cmd := goToCommand(p, offset)
	if configure != nil {
		configure(cmd)
	}
	p.command(cmd)
	p.dispatch("instance_entry_status")
	p.dispatch("acquire_idle_interaction")
	return p
}

func TestGoToUsesFreshBoundRouteLegsAndReleases(t *testing.T) {
	p := prepareGoTo(t, 16)
	first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	if first.GoalReached || len(p.f.packets) != 0 {
		t.Fatal("an intermediate geometry leg claimed arrival or wrote movement", first)
	}
	stop := p.dispatch("travel_to").(*actionsv1.State)
	if stop.Reason != "exploration_within_distance" || stop.MotionUnconfirmed || stop.Moving || !stop.GetPosition().GetEstimated() {
		t.Fatalf("expected a settled physical intermediate leg, got %s at %v", stop.Reason, stop.Position)
	}
	p.dispatch("instance_entry_status")
	second := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	if !second.GoalReached || second.Start.Revision == first.Start.Revision || second.Start.X <= first.Start.X {
		t.Fatal("the next leg did not use the intervening settled position", first, second)
	}
	p.dispatch("travel_to")
	p.dispatch("instance_entry_status")
	if phase := p.step()["task"].(map[string]any)["phase"]; phase != "settled_at_destination" {
		t.Fatal(phase)
	}
	p.dispatch("release_interaction")
	task := p.step()["task"].(map[string]any)
	if task["phase"] != "complete" || task["reason"] != "destination_at_client_estimate" || task["position"].(map[string]any)["estimated"] != true ||
		p.currentTask() != nil || p.s.interactionToken != "" ||
		countPackets(p.f, opcode.MSGMoveStartForward) != 2 || countPackets(p.f, opcode.MSGMoveStop) != 2 || countPackets(p.f, opcode.CMSGAreatrigger) != 0 {
		t.Fatal("completion lost its physical evidence or custody", task, p.methods)
	}
	p.command(goToCommand(p, 20))
	if out := p.step(); out["action"] != nil || p.currentTask() != nil {
		t.Fatal("replayed completed task ID", out)
	}
}

func TestGoToArrivalHold(t *testing.T) {
	for _, mode := range []string{"hold", "drift during release", "drift after acquire", "unknown travel", "unknown acquire", "cancel during acquire", "replaced lease", "foreign receipt", "visit"} {
		t.Run(mode, func(t *testing.T) {
			p := prepareGoToWith(t, 5, func(cmd map[string]any) {
				cmd["onArrival"] = map[string]any{"task": "wait_here", "id": "corner-hold"}
				cmd["deadlineMonotonicMs"] = 1e9
			})
			reload := func() {
				t.Helper()
				if _, err := p.vm.Reload(t.Context(), p.source, p.vm.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			drift := func() { p.f.world.Self.X -= 10; p.f.world.Self.PositionRevision++ }
			p.dispatch("plan_route_leg")
			if mode == "unknown travel" {
				a := p.action("travel_to")
				p.receipt(p.reserve(), a, nil, true)
				reload()
				for range 2 {
					out := p.step()
					if out["action"] != nil || out["task"].(map[string]any)["phase"] != "reconcile_travel_to" || p.s.interactionToken == "" {
						t.Fatal("unknown travel or its exploration token was replaced", out)
					}
				}
				return
			}
			p.dispatch("travel_to")
			p.dispatch("instance_entry_status")
			if phase := p.step()["task"].(map[string]any)["phase"]; phase != "settled_at_destination" {
				t.Fatal(phase)
			}
			a := p.action("release_interaction")
			lease := p.s.interactionToken
			if lease == "" || a["token"] != lease {
				t.Fatal("wrong exploration release", a)
			}
			p.receipt(p.reserve(), a, p.native(a), false)
			reload()
			if mode == "drift during release" {
				drift()
				out := p.step()
				if p.currentTask() != nil || out["action"] != nil || out["task"].(map[string]any)["reason"] != "arrival_hold_position_changed" {
					t.Fatal("drift during exploration cleanup rearmed the trip or the hold", out, p.currentTask())
				}
				return
			}
			a = p.action("movement_owner")
			if a["owner"] != "task:corner-hold" || a["mode"] != "acquire" || a["token"] != nil || p.s.interactionToken != "" ||
				p.decision.Output["task"].(map[string]any)["arrivalHoldReady"] == true {
				t.Fatal("fresh hold improperly inherited travel custody or claimed readiness", a, p.decision.Output["task"])
			}
			reservation := p.reserve()
			if mode == "unknown acquire" {
				p.receipt(reservation, a, nil, true)
				reload()
				for range 2 {
					out := p.step()
					if out["action"] != nil || out["task"].(map[string]any)["phase"] != "reconciling_movement_ownership" || p.currentTask()["id"] != "corner-hold" {
						t.Fatal("unknown hold was replaced or reported ready", out)
					}
				}
				return
			}
			if mode == "cancel during acquire" {
				p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
			}
			grant := p.native(a)
			if mode == "foreign receipt" {
				_, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
					SessionID: p.s.sessionID, ActionID: reservation, Outcome: behavior.ActionConfirmed,
					Payload: map[string]any{"capability": "movement_owner", "owner": a["owner"], "mode": "acquire",
						"policy_request_id": "another-stage", "result": instanceEntryPolicyJSON(t, grant)},
				}})
				if err != nil {
					t.Fatal(err)
				}
				reload()
				out := p.step()
				if out["action"] != nil || out["task"].(map[string]any)["phase"] != "waiting_for_movement_ownership" ||
					p.currentTask()["token"] != nil {
					t.Fatal("unrelated receipt proved the stage's custody", out)
				}
				return
			}
			p.receipt(reservation, a, grant, false)
			reload()
			if mode == "drift after acquire" {
				drift()
			}
			if mode == "replaced lease" {
				p.advance(4 * time.Second)
				replacement, err := p.s.AcquireMovement(t.Context(), &actionsv1.MovementOwnerRequest{
					SessionId: p.s.sessionID, SelfGuid: p.s.selfGUID, Owner: "task:corner-hold", LeaseMs: 3000})
				if err != nil || replacement.Token == grant.(*actionsv1.MovementOwnerLease).Token {
					t.Fatal("fixture did not replace the lease", err)
				}
				out := p.step()
				if out["action"] != nil || out["task"].(map[string]any)["arrivalHoldReady"] == true || p.currentTask()["token"] != nil {
					t.Fatal("adopted or released the same-label replacement", out, p.currentTask())
				}
				return
			}
			if mode == "visit" {
				p.f.world.VisitRevision++
				p.s.encounterVisit.revision = p.f.world.VisitRevision
			}
			if mode != "hold" {
				out := p.step()
				task := out["task"].(map[string]any)
				if task["arrivalHoldReady"] == true || task["phase"] == "waiting_here" {
					t.Fatal("unverified anchor was reported ready", out)
				}
				if mode != "visit" {
					r, _ := out["action"].(map[string]any)
					if r["mode"] != "release" || r["token"] != grant.(*actionsv1.MovementOwnerLease).Token {
						t.Fatal("original hold token not cleaned up", out)
					}
					p.receipt(p.reserve(), r, p.native(r), false)
					if next := p.step(); p.currentTask() != nil || next["task"].(map[string]any)["arrivalHoldReady"] == true || p.s.movementOwner.token != "" {
						t.Fatal("settled release kept the stage active", next, p.currentTask())
					}
				}
				return
			}
			out := p.step()
			task := out["task"].(map[string]any)
			if task["arrivalHoldReady"] != true || task["id"] != "corner-hold" || task["parentId"] != "trip-1" || task["deadlineMonotonicMs"] != float64(1e9) ||
				task["phase"] != "waiting_here" || task["arrival"].(map[string]any)["position"].(map[string]any)["estimated"] != true ||
				p.s.interactionToken != "" || p.currentTask()["token"] != grant.(*actionsv1.MovementOwnerLease).Token || out["action"] != nil {
				t.Fatal("standing at fresh task-owned goal not reported", out, p.currentTask())
			}
		})
	}
}

func TestGoToArrivalHoldDeadlineAndInput(t *testing.T) {
	p := newInstanceEntryPolicyFixture(t)
	cmd := goToCommand(p, 0)
	cmd["onArrival"] = map[string]any{"task": "wait_here", "id": "trip-1"}
	p.command(cmd)
	if out := p.step(); out["action"] != nil || out["task"].(map[string]any)["phase"] != "invalid_go_to_intent" || p.currentTask() != nil {
		t.Fatal("reused stage admitted", out)
	}
	cmd["onArrival"] = map[string]any{"task": "wait_here", "id": "rear"}
	cmd["deadlineMonotonicMs"] = 0
	p.command(cmd)
	if out := p.step(); out["action"] != nil || out["task"].(map[string]any)["reason"] != "deadline" || p.currentTask() != nil {
		t.Fatal("expired trip authorized a hold", out)
	}
	p.command(map[string]any{"task": "wait_here", "id": "plain-wait", "deadlineMonotonicMs": 1000})
	if out := p.step(); out["action"] != nil || out["task"].(map[string]any)["phase"] != "invalid_wait_here_intent" {
		t.Fatal("ordinary wait changed its contract", out)
	}
}

func TestGoToArrivalHoldExpiresAtOriginalDeadline(t *testing.T) {
	p := newInstanceEntryPolicyFixture(t)
	synctest.Test(t, func(t *testing.T) {
		// The clock belongs to this persistent Lua session and advances independently
		// of the native fixture's lease clock, including across source reload.
		vm, err := behavior.NewSession(t.Context(), p.s.sessionID, p.source)
		if err != nil {
			t.Fatal(err)
		}
		defer vm.Close()
		p.vm, p.t = vm, t
		cmd := goToCommand(p, 0)
		cmd["onArrival"] = map[string]any{"task": "wait_here", "id": "clock-hold"}
		cmd["deadlineMonotonicMs"] = 1000
		p.command(cmd)
		p.dispatch("instance_entry_status")
		if phase := p.step()["task"].(map[string]any)["phase"]; phase != "settled_at_destination" {
			t.Fatal(phase)
		}
		grant := p.dispatch("movement_owner").(*actionsv1.MovementOwnerLease)
		if out := p.step(); out["task"].(map[string]any)["arrivalHoldReady"] != true {
			t.Fatal("missing verified hold before deadline", out)
		}
		if _, err := vm.Reload(t.Context(), p.source, vm.Status().Revision); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		out := p.step()
		task := out["task"].(map[string]any)
		a, _ := out["action"].(map[string]any)
		if task["reason"] != "deadline" || task["arrivalHoldReady"] == true || a["mode"] != "release" || a["token"] != grant.Token {
			t.Fatal("deadline failed to disarm the verified hold", out)
		}
	})
}

func TestGoToReplansAfterBoundStartChanges(t *testing.T) {
	for _, source := range []string{"world", "client"} {
		t.Run(source, func(t *testing.T) {
			p := prepareGoTo(t, 15)
			first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			if len(p.f.packets) != 0 {
				t.Fatal("planning the original leg wrote movement", p.f.packets)
			}
			if source == "world" {
				p.f.world.Self.X += 2
				p.f.world.Self.PositionRevision++
			} else {
				// Settle a different leg through the current lease while the
				// policy still holds the original plan.
				state := p.native(map[string]any{
					"capability": "travel_to", "token": p.s.interactionToken, "mapId": first.MapId,
					"x": first.Start.X + 2, "y": first.Start.Y, "z": first.Start.Z, "arrivalDistance": 0.5,
				}).(*actionsv1.State)
				if state.Reason != "exploration_within_distance" || state.Moving || state.MotionUnconfirmed ||
					!state.GetPosition().GetEstimated() || countPackets(p.f, opcode.MSGMoveStop) != 1 {
					t.Fatal("intervening movement did not reach a written STOP", state)
				}
			}
			packetsBeforeDecision := len(p.f.packets)
			out := p.step()
			if out["task"].(map[string]any)["phase"] != "destination_position_changed_replan" || out["action"] != nil || len(p.f.packets) != packetsBeforeDecision {
				t.Fatal("stale leg authorized motion", out, p.methods)
			}
			p.dispatch("instance_entry_status")
			second := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			if (second.ServerPositionRevision != first.ServerPositionRevision) != (source == "world") ||
				second.Start.Revision == first.Start.Revision || second.Start.X == first.Start.X {
				t.Fatal("plan retained the obsolete source", first, second)
			}
		})
	}
}

func TestGoToUnknownTravelRetainsCustodyWithoutReplaying(t *testing.T) {
	for _, outcome := range []behavior.ActionOutcome{behavior.ActionUnknown, behavior.ActionSettledUnverified} {
		t.Run(string(outcome), func(t *testing.T) {
			p := prepareGoTo(t, 15)
			p.dispatch("plan_route_leg")
			action := p.action("travel_to")
			originalID := p.reserve()
			// This retained fixture models a lost native reply, not proof of
			// travel or arrival. The original receipt must remain unchanged.
			p.receipt(originalID, action, nil, true)
			p.step()
			original := p.currentTask()
			history, uncertain := original["history"], original["uncertain"]
			lease := p.s.interactionToken
			reload := func() {
				t.Helper()
				if _, err := p.vm.Reload(t.Context(), p.source, p.vm.Status().Revision); err != nil {
					t.Fatal(err)
				}
			}
			reload()
			p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
			stop := p.action("stop_movement")
			requestID := p.decision.Output["actionRequestId"]
			if requestID != "trip-1:cleanup-stop" || stop["sessionId"] != p.s.sessionID ||
				stop["selfGuid"] != strconv.FormatUint(p.s.selfGUID, 10) || stop["targetGuid"] != stop["selfGuid"] ||
				stop["visitId"] != strconv.FormatUint(p.f.world.VisitRevision, 10) || stop["rangeYards"] != float64(0) {
				t.Fatal("cancel did not select a distinct bound self STOP", p.decision.Output)
			}
			stopID := p.reserve()
			if stopID == originalID {
				t.Fatal("cleanup reused the original travel reservation")
			}
			packets, methods := len(p.f.packets), len(p.methods)
			reload()
			if out := p.step(); out["action"] != nil {
				t.Fatal("committed STOP was replayed before its reply", out)
			}
			// Match the normal STOP receipt surface: no returned State and no
			// effect proof. Neither UNKNOWN nor known-unwritten can release it.
			payload := map[string]any{"capability": "stop_movement", "policy_request_id": requestID,
				"self_guid": stop["selfGuid"], "target_guid": stop["targetGuid"], "visit_id": stop["visitId"],
				"sequence_id": "0", "phase": "transport_unconfirmed_no_retry", "transport_written": false, "effect_observed": false}
			if _, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
				SessionID: p.s.sessionID, ActionID: stopID, Outcome: outcome, Payload: payload}}); err != nil {
				t.Fatal(err)
			}
			reload()
			for range 3 {
				out := p.step()
				task := p.currentTask()
				cleanup := task["travelCleanup"].(map[string]any)
				archived := cleanup["original"].(map[string]any)
				receipt := cleanup["receipt"].(map[string]any)
				status := out["task"].(map[string]any)
				if out["action"] != nil || status["phase"] != "destination_cleanup_needs_reconciliation" ||
					status["goalStatus"] != "blocked" || status["uncertain"] != true || p.s.interactionToken != lease ||
					!reflect.DeepEqual(task["history"], history) || !reflect.DeepEqual(task["uncertain"], uncertain) ||
					!reflect.DeepEqual(archived["history"], history) || !reflect.DeepEqual(archived["uncertain"], uncertain) ||
					cleanup["requestId"] != requestID || cleanup["entered"] != true || cleanup["proof"] != nil ||
					receipt["action_id"] != strconv.FormatUint(stopID, 10) || receipt["outcome"] != string(outcome) ||
					len(p.f.packets) != packets || len(p.methods) != methods {
					t.Fatal("cleanup replayed travel/STOP, lost custody, or invented settlement", out, task)
				}
			}
			state, err := p.vm.State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wantPending := 0
			if outcome == behavior.ActionUnknown {
				wantPending = 1
			}
			if len(state.Pending) != wantPending {
				t.Fatal("cleanup rewrote its UNKNOWN reservation", state.Pending)
			}
		})
	}
}

func TestGoToCompletionUsesCurrentObservationAndHonorsCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(strconv.FormatBool(cancel), func(t *testing.T) {
			p := newInstanceEntryPolicyFixture(t)
			p.command(goToCommand(p, 0))
			p.dispatch("instance_entry_status")
			if phase := p.step()["task"].(map[string]any)["phase"]; phase != "settled_at_destination" {
				t.Fatal(phase)
			}
			w := p.f.world.Self
			w.X += .25
			w.PositionRevision++
			if cancel {
				p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
			}
			task := p.step()["task"].(map[string]any)
			if cancel {
				if task["phase"] != "canceled" || task["reason"] != "canceled" || task["position"] != nil {
					t.Fatal("cancellation reported an arrival", task)
				}
			} else {
				result := task["position"].(map[string]any)
				if task["reason"] != "destination_observed" || float32(result["x"].(float64)) != w.X ||
					result["worldPositionRevision"] != strconv.FormatUint(w.PositionRevision, 10) {
					t.Fatal("completion used a stale pose", task)
				}
			}
			if len(p.f.packets) != 0 {
				t.Fatal("settled task wrote gameplay", p.f.packets)
			}
		})
	}
}

func TestGoToRequiresExactVisitAndFiniteCoordinates(t *testing.T) {
	for _, bad := range []string{"other map", "missing coordinate", "other visit", "zero radius"} {
		t.Run(bad, func(t *testing.T) {
			p := newInstanceEntryPolicyFixture(t)
			cmd := goToCommand(p, 10)
			switch bad {
			case "other map":
				cmd["mapId"] = p.f.world.Self.MapId + 1
			case "missing coordinate":
				delete(cmd, "z")
			case "other visit":
				cmd["visitId"] = "99"
			case "zero radius":
				cmd["arrivalDistance"] = 0
			}
			p.command(cmd)
			out := p.step()
			if out["action"] != nil || out["task"].(map[string]any)["phase"] != "invalid_go_to_intent" || p.currentTask() != nil {
				t.Fatal("invalid request took custody", out)
			}
		})
	}
}

func TestGoToRefusesNoProgressAndReleasesItsLease(t *testing.T) {
	p := prepareGoTo(t, 2.5)
	p.s.planLegPath = func(_ context.Context, _ string, _ uint32, from, _ position) ([]position, error) {
		end := from
		end.x += .25
		return denseRouteLeg(from, end), nil
	}
	p.dispatch("plan_route_leg")
	if out := p.step(); out["action"] != nil || out["task"].(map[string]any)["phase"] != "refused_destination_leg" {
		t.Fatal("a no-progress leg authorized writing", out)
	}
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	if out := p.step(); out["task"].(map[string]any)["phase"] != "blocked" || out["task"].(map[string]any)["reason"] != "destination_leg_no_progress" ||
		p.s.interactionToken != "" || p.currentTask() != nil || len(p.f.packets) != 0 {
		t.Fatal("task looped or retained its lease after a known refusal", out)
	}
}

func TestGoToExactReplacementRefusalRetiresOnlyOldToken(t *testing.T) {
	p := prepareGoTo(t, 12)
	old := p.s.interactionToken
	visit := p.f.world.VisitRevision
	if _, err := p.s.ReleaseInteraction(t.Context(), &actionsv1.InteractionRelease{
		SessionId: p.s.sessionID, SelfGuid: p.s.selfGUID, VisitId: visit, Owner: "exploration", Token: old,
	}); err != nil {
		t.Fatal(err)
	}
	lease, err := p.s.AcquireIdleInteraction(t.Context(), &actionsv1.IdleInteractionRequest{
		SessionId: p.s.sessionID, SelfGuid: p.s.selfGUID, VisitId: visit, Owner: "exploration", LeaseMs: 30000,
	})
	if err != nil || lease.Token == old {
		t.Fatal("fixture did not change the exact token", err)
	}
	p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
	p.dispatch("instance_entry_status")
	action := p.action("release_interaction")
	id := p.reserve()
	request := &actionsv1.InteractionRelease{}
	instanceEntryPolicyDecode(t, action, request, "sessionId", "selfGuid", "visitId", "owner", "token")
	_, err = p.s.ReleaseInteraction(t.Context(), request)
	if request.Token != old || status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "interaction lease does not match" {
		t.Fatal("native call did not refuse the stale token", err)
	}
	if _, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: p.s.sessionID, ActionID: id, Outcome: behavior.ActionNotDispatched,
		Payload: map[string]any{"capability": "release_interaction", "phase": "admission_rejected",
			"transport_written": false, "self_guid": action["selfGuid"], "visit_id": action["visitId"],
			"grpc_status": status.Code(err).String(), "grpc_message": status.Convert(err).Message()},
	}}); err != nil {
		t.Fatal(err)
	}
	if out := p.step(); out["task"].(map[string]any)["reason"] != "canceled" || out["action"] != nil ||
		p.currentTask() != nil || p.s.interactionToken != lease.Token || len(p.f.packets) != 0 {
		t.Fatal("canceled task retried cleanup or touched the new token", out)
	}
}

func TestGoToContinuesAfterKnownStoppedLeaseExpiry(t *testing.T) {
	p := prepareGoTo(t, 16)
	first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	old := p.s.interactionToken
	goalX := p.currentTask()["routeGoal"].(map[string]any)["x"]
	p.s.interactionUntil = p.s.now().Add(1200 * time.Millisecond)
	stopped := p.dispatch("travel_to").(*actionsv1.State)
	if stopped.Reason != "exploration_lease_changed_or_expiring" || stopped.MotionUnconfirmed || stopped.Moving || stopped.Traveling ||
		!stopped.GetPosition().GetKnown() || !stopped.GetPosition().GetEstimated() || stopped.Position.X <= first.Start.X || stopped.Position.X >= first.Endpoint.X ||
		countPackets(p.f, opcode.MSGMoveStartForward) != 1 || countPackets(p.f, opcode.MSGMoveStop) != 1 {
		t.Fatal("fixture did not make positively stopped partial progress", stopped, p.f.packets)
	}
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	out := p.step()
	if p.currentTask() == nil || out["task"].(map[string]any)["phase"] == "complete" {
		t.Fatal("finite lease expiry retired the explicit destination", out)
	}
	p.dispatch("instance_entry_status")
	p.dispatch("acquire_idle_interaction")
	if p.s.interactionToken == "" || p.s.interactionToken == old {
		t.Fatal("old lease was reused", p.s.interactionToken)
	}
	next := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	if next.Start.X != stopped.Position.X || next.Start.Revision == first.Start.Revision || p.currentTask()["routeGoal"].(map[string]any)["x"] != goalX {
		t.Fatal("destination or stopped source was lost", first, next, stopped.Position)
	}
	p.dispatch("travel_to")
	p.dispatch("instance_entry_status")
	p.dispatch("plan_route_leg")
	p.dispatch("travel_to")
	p.dispatch("instance_entry_status")
	if phase := p.step()["task"].(map[string]any)["phase"]; phase != "settled_at_destination" {
		t.Fatal(phase)
	}
	p.dispatch("release_interaction")
	if out = p.step(); out["task"].(map[string]any)["reason"] != "destination_at_client_estimate" || p.currentTask() != nil {
		t.Fatal(out)
	}
}

func TestGoToKeepsDestinationOnlyAcrossObservedCombatInterruption(t *testing.T) {
	for _, tc := range []string{"combat", "inflight_combat", "postreceipt_combat", "other_unsafe_flag", "unrelated_later_combat", "canceled_during_combat", "died_and_revived"} {
		t.Run(tc, func(t *testing.T) {
			p := prepareGoTo(t, 16)
			first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			oldToken := p.s.interactionToken
			flag := uint32(0x00080000)
			otherUnsafe := tc == "other_unsafe_flag" || tc == "unrelated_later_combat"
			if otherUnsafe {
				flag = 0x4
			}
			p.s.approachDelay = func(ctx context.Context, d time.Duration) error {
				p.advance(d)
				if countPackets(p.f, opcode.MSGMoveHeartbeat) == 1 {
					p.f.world.Self.UnitFlags |= flag
				}
				return ctx.Err()
			}
			a := p.action("travel_to")
			id := p.reserve()
			if otherUnsafe {
				p.f.world.Self.UnitFlags |= flag // Retract admission while the body is already stopped.
			}
			stopped := p.native(a).(*actionsv1.State)
			if stopped.Reason != "exploration_character_unsafe_or_in_combat" || stopped.MotionUnconfirmed || stopped.Moving || stopped.Traveling ||
				!otherUnsafe && (stopped.Position.GetX() <= first.Start.X || countPackets(p.f, opcode.MSGMoveStartForward) != 1 || countPackets(p.f, opcode.MSGMoveStop) != 1) {
				t.Fatal("missing original settled mid-leg refusal", stopped, p.f.packets)
			}
			if tc == "inflight_combat" {
				p.observe() // The encounter arrives while the Go call still owns its original receipt.
				p.f.world.Self.UnitFlags &^= flag
			}
			p.receipt(id, a, stopped, false)
			switch tc {
			case "postreceipt_combat":
				p.observe() // A complete fight can be observed between policy decisions.
				p.f.world.Self.UnitFlags &^= flag
			case "unrelated_later_combat":
				p.observe() // A separate fight cannot relabel this earlier noncombat refusal.
				p.f.world.Self.UnitFlags = 0x00080000
			}
			p.dispatch("instance_entry_status")
			p.dispatch("release_interaction")
			if tc == "canceled_during_combat" {
				p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
			}
			if tc == "died_and_revived" {
				self := p.f.world.Self
				health := self.Health
				self.Health, self.Alive, self.UnitFlags = 0, false, 0
				p.observe()
				self.Health, self.Alive = health, true
			}
			if otherUnsafe || tc == "canceled_during_combat" || tc == "died_and_revived" {
				phase, reason := "blocked", stopped.Reason
				if tc == "canceled_during_combat" {
					phase, reason = "canceled", "canceled"
				} else if tc == "died_and_revived" {
					reason = "dead"
				}
				result := p.step()["task"].(map[string]any)
				if result["phase"] != phase || result["reason"] != reason || result["position"] != nil || p.currentTask() != nil || p.s.interactionToken != "" {
					t.Fatal("destination retired with a false outcome", result, p.currentTask())
				}
				return
			}
			if tc == "combat" {
				before, err := p.vm.State(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.vm.Reload(t.Context(), p.source, before.Status.Revision); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					out := p.step()
					if out["task"].(map[string]any)["phase"] != "paused_for_combat" || p.s.interactionToken != "" || out["action"] != nil {
						t.Fatal("confirmed combat did not keep the destination paused after lease cleanup", out["task"], out["action"])
					}
				}
				p.f.world.Self.UnitFlags &^= flag
				p.f.world.Self.UnitFlagsKnown = false
				if out := p.step(); out["task"].(map[string]any)["phase"] != "paused_for_combat" || out["action"] != nil {
					t.Fatal("missing own combat evidence released the pause", out["task"], out["action"])
				}
				p.f.world.Self.UnitFlagsKnown = true
			}
			p.dispatch("instance_entry_status")
			p.dispatch("acquire_idle_interaction")
			next := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			interruption, _ := p.currentTask()["lastTravelInterruption"].(map[string]any)
			op, _ := interruption["operation"].(map[string]any)
			receipt, _ := interruption["receipt"].(map[string]any)
			if op["token"] != oldToken || receipt["action_id"] != strconv.FormatUint(id, 10) || p.s.interactionToken == oldToken ||
				next.Start.X != stopped.Position.X || next.Start.Revision != stopped.Position.Revision || countPackets(p.f, opcode.MSGMoveStartForward) != 1 {
				t.Fatal("new leg lost its fresh origin or reused the interrupted receipt", next, op, receipt["action_id"])
			}
		})
	}
}

func TestGoToResumesFromStoppedPoseAfterUnsentExpiringHeartbeat(t *testing.T) {
	p := prepareGoTo(t, 16)
	first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	oldToken := p.s.interactionToken
	p.s.approachDelay = func(ctx context.Context, d time.Duration) error {
		p.advance(d)
		if countPackets(p.f, opcode.MSGMoveHeartbeat) == 1 {
			// The next checkpoint passes the loop's lease check, then clock/World
			// time crosses the margin before its actual HEARTBEAT write.
			p.f.onClock = func() {
				p.f.onClock = nil
				p.advance(p.s.interactionUntil.Sub(p.s.now()) - 900*time.Millisecond)
			}
		}
		return ctx.Err()
	}
	stopped := p.dispatch("travel_to").(*actionsv1.State)
	failure := stopped.GetLastTransportFailure()
	if failure.GetOpcode() != opcode.MSGMoveHeartbeat || failure.Sequence == 0 || failure.OutcomeUnknown ||
		failure.Error != "rpc error: code = PermissionDenied desc = idle motion before write: lease_expiring" ||
		stopped.Moving || stopped.Traveling || stopped.MotionUnconfirmed || !stopped.GetPosition().GetEstimated() ||
		stopped.Position.X <= first.Start.X || stopped.Position.X >= first.Endpoint.X ||
		countPackets(p.f, opcode.MSGMoveStartForward) != 1 || countPackets(p.f, opcode.MSGMoveHeartbeat) != 1 || countPackets(p.f, opcode.MSGMoveStop) != 1 {
		t.Fatal("missing exact refused heartbeat and written stopped progress", stopped.Reason, failure, stopped.Position, p.f.packets)
	}
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	out := p.step()
	if p.currentTask() == nil || out["task"].(map[string]any)["phase"] == "complete" {
		t.Fatal("refused heartbeat retired the destination after a written STOP", out["task"])
	}
	p.dispatch("instance_entry_status")
	p.dispatch("acquire_idle_interaction")
	next := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
	if p.s.interactionToken == "" || p.s.interactionToken == oldToken || next.Start.X != stopped.Position.X ||
		next.Start.Revision != stopped.Position.Revision || countPackets(p.f, opcode.MSGMoveStartForward) != 1 {
		t.Fatal("new leg did not replan from the stopped position under new custody", first, stopped.Position, next)
	}
}

func TestGoToRefusalCannotBorrowAnOlderLeaseFailure(t *testing.T) {
	p := prepareGoTo(t, 16)
	p.dispatch("plan_route_leg")
	// Successful writes retain the last error. Make this error visible in the
	// first leg and the status used to plan the second leg.
	p.s.state.LastTransportFailure = &actionsv1.TransportFailure{Sequence: 1, Opcode: opcode.MSGMoveHeartbeat,
		Error: "rpc error: code = PermissionDenied desc = idle motion before write: lease_expiring"}
	p.dispatch("travel_to")
	p.dispatch("instance_entry_status")
	p.dispatch("plan_route_leg")
	action := p.action("travel_to")
	id := p.reserve()
	result := p.native(action).(*actionsv1.State)
	if result.GetLastTransportFailure().GetSequence() != 1 || result.Moving || result.MotionUnconfirmed {
		t.Fatal("fixture did not retain the historical error on the later settled leg", result)
	}
	// A generic refused result without a *new* matching failure cannot use
	// that retained diagnostic, even alongside a genuinely advanced position.
	result.Reason = "exploration_movement_not_dispatched"
	p.receipt(id, action, result, false)
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	if out := p.step(); out["task"].(map[string]any)["phase"] != "blocked" || out["task"].(map[string]any)["reason"] != result.Reason || p.currentTask() != nil || p.s.interactionToken != "" {
		t.Fatal("old lease failure authorized a new route", out["task"], p.methods)
	}
}

func TestGoToUnavailablePhysicalScopeReportsBlocked(t *testing.T) {
	p := prepareGoTo(t, 16)
	p.dispatch("plan_route_leg")
	p.s.session = &constructorDiagnosticSession{sessionAPI: p.s.session, failReport: func() bool { return true }}
	result := p.dispatch("travel_to").(*actionsv1.State)
	if result.Reason != "exploration_idle_scope_unavailable" || result.MotionUnconfirmed || len(p.f.packets) != 0 {
		t.Fatal("expected a definite no-write scope refusal", result)
	}
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	task := p.step()["task"].(map[string]any)
	if task["phase"] != "blocked" || task["reason"] != result.Reason || task["position"] != nil || p.currentTask() != nil || p.s.interactionToken != "" {
		t.Fatal("unavailable physical scope claimed arrival or retained custody", task)
	}
}

// The real Core reports both scopes at its final pre-write reservation. Model
// one intervening, parsed body update for which the original own-frame report
// remains available. The next STOP must use the newer observed scope.
type goToMotionUpdate struct {
	sessionAPI
	f       *fakeSession
	current *modv1.TransportScope
}

func (c *goToMotionUpdate) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if c.current == nil && r.Opcode == opcode.MSGMoveHeartbeat && countPackets(c.f, r.Opcode) == 1 {
		prior := r.GetTransportScope()
		c.current = clonePortalScope(prior)
		c.current.MotionRevision++
		c.f.world.SelfMotionAuthority.TransportScope = clonePortalScope(c.current)
		tuple := func(s *modv1.TransportScope) string {
			return fmt.Sprintf("{present:true,connection_present:true,self:%d,map:%d,bound:true,visit:%d,motion:%d,spline_active:false,spline_revision:%d}", s.SelfGuid, s.MapId, s.VisitRevision, s.MotionRevision, s.SplineRevision)
		}
		return nil, modcb.PacketNotDispatchedError("body input transport scope is absent or no longer current; reason=scope_mismatch scope_equal=false connection_same=true body_input=false route_body_input=false diff=motion_revision requested=" + tuple(prior) + " current=" + tuple(c.current))
	}
	if c.current != nil && r.Opcode == opcode.MSGMoveStop {
		c.f.portalCoreScope = clonePortalScope(c.current)
	}
	return c.sessionAPI.SendPacket(ctx, r, opts...)
}

func TestGoToReplansOnlyAfterSameBodyMotionRevisionRefusal(t *testing.T) {
	for _, tc := range []string{"advanced", "multiple_differences", "wrong_body", "changed_core_visit", "no_written_progress"} {
		t.Run(tc, func(t *testing.T) {
			p := prepareGoTo(t, 16)
			first := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			old := p.s.interactionToken
			p.s.session = &goToMotionUpdate{sessionAPI: p.s.session, f: p.f}
			action := p.action("travel_to")
			id := p.reserve()
			stopped := p.native(action).(*actionsv1.State)
			f := stopped.GetLastTransportFailure()
			if stopped.Reason != "exploration_movement_not_dispatched" || f.GetOpcode() != opcode.MSGMoveHeartbeat || f.OutcomeUnknown ||
				stopped.Moving || stopped.Traveling || stopped.MotionUnconfirmed || !stopped.Position.GetEstimated() || stopped.Position.X <= first.Start.X ||
				countPackets(p.f, opcode.MSGMoveHeartbeat) != 1 || countPackets(p.f, opcode.MSGMoveStop) != 1 {
				t.Fatal("expected one known-unsent heartbeat and a written same-body STOP", stopped.Reason, f, stopped.Position)
			}
			// Hold every other fact fixed so a receipt for another physical
			// origin, or a STOP without displacement, cannot authorize a leg.
			switch tc {
			case "multiple_differences":
				f.Error = strings.Replace(f.Error, "diff=motion_revision ", "diff=motion_revision,world_transfer ", 1)
			case "wrong_body":
				f.Error = strings.ReplaceAll(f.Error, fmt.Sprintf("self:%d,", p.s.selfGUID), "self:999,")
			case "changed_core_visit":
				f.Error = strings.Replace(f.Error, fmt.Sprintf("visit:%d,", p.f.portalCoreScope.VisitRevision), "visit:999,", 1)
			case "no_written_progress":
				stopped.Position.X, stopped.Position.Y, stopped.Position.Z = first.Start.X, first.Start.Y, first.Start.Z
			}
			p.receipt(id, action, stopped, false)
			p.dispatch("instance_entry_status")
			p.dispatch("release_interaction")
			out := p.step()
			if tc != "advanced" {
				if out["task"].(map[string]any)["reason"] != stopped.Reason || p.currentTask() != nil {
					t.Fatal("invalid scope or displacement authorized a new leg", out["task"])
				}
				return
			}
			if p.currentTask() == nil {
				t.Fatal("same-body motion-only refusal retired the destination after its STOP", out["task"])
			}
			p.dispatch("instance_entry_status")
			p.dispatch("acquire_idle_interaction")
			next := p.dispatch("plan_route_leg").(*actionsv1.RouteLeg)
			if p.s.interactionToken == old || next.Start.Revision != stopped.Position.Revision || next.Start.X != stopped.Position.X ||
				countPackets(p.f, opcode.MSGMoveStartForward) != 1 {
				t.Fatal("expected fresh custody and a plan from the last written position", next, stopped.Position)
			}
		})
	}
}

func TestGoToLeaseProgressWithUnsettledReceiptDoesNotReacquire(t *testing.T) {
	for _, field := range []string{"moving", "traveling"} {
		t.Run(field, func(t *testing.T) {
			p := prepareGoTo(t, 16)
			p.dispatch("plan_route_leg")
			old := p.s.interactionToken
			p.s.interactionUntil = p.s.now().Add(1200 * time.Millisecond)
			action := p.action("travel_to")
			id := p.reserve()
			result := p.native(action).(*actionsv1.State)
			if result.Reason != "exploration_lease_changed_or_expiring" || !result.GetPosition().GetEstimated() {
				t.Fatal("fixture did not produce written lease progress", result)
			}
			if field == "moving" {
				result.Moving = true
			} else {
				result.Traveling = true
			}
			p.receipt(id, action, result, false)
			writes := len(p.f.packets)
			for range 3 {
				out := p.step()
				if out["action"] != nil || out["task"].(map[string]any)["phase"] != "reconcile_travel_to" ||
					p.s.interactionToken != old || len(p.f.packets) != writes || p.currentTask()["uncertain"] == nil || p.currentTask()["stoppedLeaseProgress"] != nil {
					t.Fatal("unsettled result authorized cleanup or fresh acquisition", out, p.currentTask(), p.methods)
				}
			}
		})
	}
}

// An unconfirmed travel receipt is archived with the task. Its result can be
// the whole actions status, so the archive keeps only the fields read later
// and the checkpoint stays inside its value budget.
func TestGoToArchivedTravelReceiptKeepsAReadableSummary(t *testing.T) {
	p := prepareGoToWith(t, 5, nil)
	p.dispatch("plan_route_leg")
	a := p.action("travel_to")
	state := p.native(a).(*actionsv1.State)
	state.Moving = true
	p.receipt(p.reserve(), a, state, false)
	if phase := p.step()["task"].(map[string]any)["phase"]; phase != "reconcile_travel_to" {
		t.Fatal(phase)
	}
	task := p.taskState()["current"].(map[string]any)
	var last any
	switch history := task["history"].(type) {
	case []any:
		last = history[len(history)-1]
	case map[string]any:
		last = history[strconv.Itoa(len(history))]
	}
	receipt := last.(map[string]any)["receipt"].(map[string]any)
	payload := receipt["payload"].(map[string]any)
	result := payload["result"].(map[string]any)
	if task["uncertain"] == nil || payload["reconciliationRequired"] != true || result["slimmed"] != true ||
		result["moving"] != true || result["position"] != nil || receipt["action_id"] == nil {
		t.Fatal("archived travel receipt lost its identity or kept the whole status", receipt)
	}
}

// A route refusal keeps the planner's own diagnostic, so the caller can see
// why the destination was refused, e.g. a visible clearance region.
func TestGoToNavigationRefusalReportsTheRoutePlannersReason(t *testing.T) {
	p := prepareGoTo(t, 16)
	p.dispatch("plan_route_leg")
	action := p.action("travel_to")
	id := p.reserve()
	result := p.native(action).(*actionsv1.State)
	result.Moving, result.Traveling, result.MotionUnconfirmed = false, false, false
	result.Reason, result.NavReason = "exploration_navigation_unavailable", "ground route enters a visible clearance region"
	p.receipt(id, action, result, false)
	p.dispatch("instance_entry_status")
	p.dispatch("release_interaction")
	task := p.step()["task"].(map[string]any)
	if task["phase"] != "blocked" || task["reason"] != result.Reason || task["navReason"] != result.NavReason {
		t.Fatal("the route planner's reason was not reported", task)
	}
}

// Joel, 15 Dec: companions never stop. DMW 23:10: a boss script's canceled
// walk had an unknown travel_to reply and waited in
// destination_cleanup_needs_reconciliation for good, holding the clear plan.
// Once the cleanup STOP is entered and the body is observed standing for
// canceled_walk_still_ms, the canceled walk closes. The unknown travel stays
// in its history, the host keeps its reservation, and nothing is resent.
func TestGoToCanceledUnknownTravelClosesOnceTheBodyIsStill(t *testing.T) {
	p := prepareGoTo(t, 15)
	// No wait in the test: the policy's frame clock is real time.
	if source := strings.Replace(p.source, "canceled_walk_still_ms=3000", "canceled_walk_still_ms=0", 1); source != p.source {
		if _, err := p.vm.Reload(t.Context(), source, p.vm.Status().Revision); err != nil {
			t.Fatal(err)
		}
		p.source = source
	}
	p.dispatch("plan_route_leg")
	action := p.action("travel_to")
	originalID := p.reserve()
	p.receipt(originalID, action, nil, true)
	p.step()
	uncertain := p.currentTask()["uncertain"]
	p.command(map[string]any{"task": "cancel_task", "id": "trip-1"})
	stop := p.action("stop_movement")
	requestID := p.decision.Output["actionRequestId"]
	stopID := p.reserve()
	payload := map[string]any{"capability": "stop_movement", "policy_request_id": requestID,
		"self_guid": stop["selfGuid"], "target_guid": stop["targetGuid"], "visit_id": stop["visitId"],
		"sequence_id": "0", "phase": "transport_unconfirmed_no_retry", "transport_written": false, "effect_observed": false}
	if _, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: p.s.sessionID, ActionID: stopID, Outcome: behavior.ActionUnknown, Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	packets := len(p.f.packets)
	closed := false
	var last map[string]any
	for range 6 {
		out := p.step()
		last = out
		if out["action"] != nil {
			t.Fatal("the closing walk sent an action", out)
		}
		task := p.currentTask()
		if task == nil || task["id"] != "trip-1" {
			closed = true
			break
		}
		if status, _ := out["task"].(map[string]any); status["phase"] == "canceled_walk_closed_body_still" {
			kept := false
			for _, h := range task["history"].([]any) {
				if m, _ := h.(map[string]any); m["reconciled"] == "canceled_walk_closed_body_still" && reflect.DeepEqual(m["operation"], uncertain) {
					kept = true
				}
			}
			if !kept || task["uncertain"] != nil {
				t.Fatal("closed without keeping the unknown travel in its history", task)
			}
			closed = true
			break
		}
	}
	if !closed {
		t.Fatal("the canceled walk still waits on its unknown travel", last)
	}
	if len(p.f.packets) != packets {
		t.Fatal("closing the walk wrote packets")
	}
}
