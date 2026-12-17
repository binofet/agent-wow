package world

import (
	"context"
	"errors"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// A policy swap after Decide but before ReserveAction fences even the rejection
// record. The plan is in the checkpoint, but no reply can ever be delivered.
func TestLeaderPlanInterruptedAdvanceRead(t *testing.T) {
	ctx := context.Background()
	const fn = "local function decide(frame)\n"
	src := strings.Replace(rangedRouteSource(t, ""), fn, fn+"    frame.clock.monotonicMs=frame.input.testMs or 14000\n", 1)
	for _, tc := range []struct{ name, capability string }{
		{"lost position", "instance_entry_status"},
		{"lost route", "plan_route_leg"},
		{"second interruption", "instance_entry_status"},
		{"cancel", "instance_entry_status"},
		{"reserved", "instance_entry_status"},
		{"party write", "send_party_message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p *fallbackPolicyTest
			var d behavior.Decision
			var o *actionsv1.EncounterObservationResponse
			if tc.capability == "send_party_message" {
				p, o = newRangedRoutePolicy(t, ""), leaderPlanObservation()
				p.decide(observeSparseEncounter(t, p, o))
				o.Players["3"].X = 12
				waitTaskCommand(t, p, map[string]any{"task": "party_pull", "id": "one", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 3018, "settleMs": 0, "markIcon": 0})
				d = p.decide(observeSparseEncounter(t, p, o))
			} else {
				p, o, d = advancePlan(t, 110, nil)
				if tc.capability == "plan_route_leg" {
					rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
					d = p.decide(observeSparseEncounter(t, p, o))
				}
			}
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] != tc.capability {
				t.Fatalf("want %s, got %v", tc.capability, a)
			}
			var reserved uint64
			if tc.name == "reserved" {
				var err error
				if reserved, err = p.host.ReserveAction(d); err != nil {
					t.Fatal(err)
				}
			}
			reload := func(d behavior.Decision, text string) {
				t.Helper()
				if _, err := p.host.Reload(ctx, text, p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if _, err := p.host.ReserveAction(d); !errors.Is(err, behavior.ErrFenced) {
					t.Fatal("old reservation", err)
				}
				if _, err := p.host.RejectAction(d); !errors.Is(err, behavior.ErrFenced) {
					t.Fatal("old rejection", err)
				}
			}
			tick := func(ms int) behavior.Decision {
				t.Helper()
				seq := observeSparseEncounter(t, p, o)
				out, err := p.host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": seq, "testMs": float64(ms)})
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			wait := func(ms int) {
				t.Helper()
				out := tick(ms).Output
				pl := planOf(t, out)
				if out["action"] != nil || pl["phase"] != "waiting_for_signal_receipt" {
					t.Fatalf("lost custody at %d ms: %v, %v", ms, pl["phase"], out["action"])
				}
			}
			reload(d, src)
			wait(10000)
			wait(12999)
			if tc.name == "party write" || tc.name == "reserved" {
				wait(403000)
				if tc.name == "reserved" {
					if p.host.Status().PendingActive != 1 {
						t.Fatal("lost pending read")
					}
					settleReservedSignal(t, p, d, reserved, behavior.ActionUnknown)
					plan := planOf(t, tick(403001).Output)
					_, rows := p.host.Inspect()
					if len(rows) != 1 || rows[0].ActionID != reserved || rows[0].Outcome != behavior.ActionUnknown ||
						planHistoryHas(plan, "advance_read_unanswered", "") || !planHistoryHas(plan, "advance_skipped", "") {
						t.Fatal("UNKNOWN lost or replayed", rows, plan)
					}
				}
				return
			}
			if p.host.Status().Pending != 0 {
				t.Fatal("expected no reservation")
			}
			if tc.name == "cancel" {
				waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "adv"})
				out := tick(13000).Output
				if out["action"] != nil || planOf(t, out)["result"] != "canceled" {
					t.Fatal("did not honor cancellation", planOf(t, out))
				}
				return
			}
			retry := tick(13000)
			fresh, _ := retry.Output["action"].(map[string]any)
			pl := planOf(t, retry.Output)
			if fresh["capability"] != "instance_entry_status" || retry.Output["actionRequestId"] == nil ||
				retry.Output["actionRequestId"] == d.Output["actionRequestId"] || !planHistoryHas(pl, "advance_read_unanswered", "") {
				later := tick(403000).Output
				t.Fatalf("no fresh position read after 3s: phase=%v, at 393s phase=%v action=%v pending=%d", pl["phase"], planOf(t, later)["phase"], later["action"], p.host.Status().Pending)
			}
			if tc.name == "second interruption" {
				reload(retry, src+"\n-- second swap")
				wait(13001)
				out := tick(16001).Output
				pl = planOf(t, out)
				if out["action"] != nil || pl["stage"] != "gather" || !planHistoryHas(pl, "advance_skipped", "advance_read_unanswered") {
					t.Fatal("unbounded retry", pl)
				}
				return
			}
			pl = settleAdvanceRoute(t, p, o, retry, [3]float64{10, 10, 10}, [3]float64{110, 10, 10})
			if pl["phase"] != "advancing_anchor" || pl["advances"] != float64(0) {
				t.Fatal("expected a checked walk, no claimed arrival", pl)
			}
		})
	}
}
