package world

import (
	"context"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Khadgar, DMW 17 Dec 01:52-02:03: eleven minutes with no pull. The tank
// stood off the ground mesh, so every route read, floor survey and
// clearance-checked step was refused ("start: sample is outside ground
// polygon"), plan after plan. A hand-sent jumping step toward the party put
// him back on the mesh. Here every read and step from the tank's pose is
// refused; the ladder must send that jumping step itself, toward a teammate,
// and no more than offmesh_steps (3) times at one pose.
func TestNeverStopStepsOffTheMeshTowardATeammate(t *testing.T) {
	jumps, caps, rung := offmeshRun(t, "complete recovery corridor: start: sample is outside ground polygon")
	// Grommash, review of 975: never_stop's caller reports plan.ladder.rung
	// for a started child; the off-mesh step must set it (else a fault).
	if !rung {
		t.Fatalf("want plan.ladder to report the offmesh_step rung")
	}
	if jumps == 0 {
		t.Fatalf("want a jumping off-mesh step once reads are refused from this pose: %v", caps)
	}
	if jumps > 3*3 {
		t.Fatalf("want at most offmesh_steps jumping tasks at one pose, got %d steps", jumps)
	}
}

// Grommash, review of 975: only the start-ground refusal is evidence. The
// same refusals for an off-mesh destination send no jumping step.
func TestNeverStopDoesNotJumpForADestinationRefusal(t *testing.T) {
	if jumps, caps, _ := offmeshRun(t, "complete recovery corridor: destination: sample is outside ground polygon"); jumps != 0 {
		t.Fatalf("want no off-mesh step for destination refusals, got %d: %v", jumps, caps)
	}
}

// offmeshRun refuses every read and step with errText and counts the plain
// jumping steps (no clearance route) the plan presses.
func offmeshRun(t *testing.T, errText string) (int, []any, bool) {
	t.Helper()
	src := strings.Replace(rangedRouteSource(t, ""), "local function decide(frame)",
		"local test_skew=0\nlocal function decide(frame)\ntest_skew=test_skew+4000\n"+
			"if frame.clock and frame.clock.monotonicMs then frame.clock.monotonicMs=frame.clock.monotonicMs+test_skew end", 1)
	// As in TestNeverStopStepRungDoesNotRepeatForever: the plan keeps
	// waiting instead of ending, so its ladder is what acts (live, each plan
	// ran 1.5-2 min, past ladder_start_ms).
	src = strings.Replace(src, "        if not target then plan_end(plan,reason);return end",
		"        if not target then return wait(reason) end", 1)
	src = strings.Replace(src, "history=12,", "history=400,", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y = 45, 10
	mate, self := o.Players["3"], o.Players["4"]
	mate.X, mate.Y, mate.Z = self.X, self.Y+8, self.Z // a teammate 8 yd north of the tank
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "om", "spellId": 3018, "settleMs": 0, "markIcon": 0, "maxAdvances": 0})
	refuse := func(d behavior.Decision) {
		t.Helper()
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		a := d.Output["action"].(map[string]any)
		_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionFailed,
			Payload: map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"], "transport_written": false,
				"error": errText}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	jumps, plain, rung := 0, 0, false
	_ = plain
	var caps []any
	for i := 0; i < 150; i++ {
		d := p.decide(observeSparseEncounter(t, p, o))
		if tk, _ := d.Output["task"].(map[string]any); tk != nil {
			if pl, _ := tk["plan"].(map[string]any); pl != nil {
				if l, _ := pl["ladder"].(map[string]any); l != nil && l["rung"] == "offmesh_step" {
					rung = true
				}
			}
		}
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			continue
		}
		caps = append(caps, a["capability"])
		switch a["capability"] {
		case "send_party_message", "set_raid_mark":
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
		case "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
		case "move_body":
			if a["jump"] == true && a["respectCreatureClearances"] == nil {
				jumps++
				// Toward the teammate, north (the tank faces east: bearing ~ +pi/2).
				if b, _ := a["bearingRadians"].(float64); b < 1.2 || b > 1.9 {
					t.Fatalf("want the step toward the teammate to the north: %v", a)
				}
			} else {
				plain++
			}
			refuse(d)
		default:
			refuse(d)
		}
	}
	return jumps, caps, rung
}
