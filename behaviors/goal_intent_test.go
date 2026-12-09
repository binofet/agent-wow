package behaviors

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Exercise the actual goal monitor with explicit child views. The harness does
// not execute or repair the forwarded child; it counts deliveries so a planning
// notification cannot accidentally become a second gameplay command.
type goalNoticeRig struct {
	t      *testing.T
	vm     *behavior.Session
	source string
}

func newGoalNoticeRig(t *testing.T) *goalNoticeRig {
	r := newGoalNoticeRigWithBootstrap(t, "")
	r.observe(nil)
	r.command(map[string]any{"task": "goal_intent", "id": "purpose", "purpose": "Keep the same child playing", "originalRequestRef": "fixture:owner", "originalRequestSHA256": strings.Repeat("a", 64)})
	return r
}

func newGoalNoticeRigWithBootstrap(t *testing.T, bootstrap string) *goalNoticeRig {
	t.Helper()
	module, err := os.ReadFile("goal-intent.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local goal=(function()\n" + string(module) + `
end)()
local observed,child,forwards,last_forward
forwards=0
` + bootstrap + `
function on_event(event)
    -- Reproduce an already-retained native event without making its ordering
    -- depend on when this test's outer fixture delivery was enqueued.
    if event.kind=="fixture_retained_goal_event" then event=event.value end
    if event.kind=="encounter_observation" then observed=event.value;child=event.value.child end
    local _,forward=goal.on_event(event)
    if forward then forwards=forwards+1;last_forward=forward.value end
    return true
end
function decide(frame)
    local out={task=child,leadObjective=child,forwardCount=forwards,lastForward=last_forward,deathRecovery=observed and observed.fixtureDeathRecovery}
    goal.decorate(frame,observed,out)
    if (frame.input or {}).fixtureOriginalAction then
        out.action={capability="go_to",requestId="original-motion",sessionId="notice-session",selfGuid="91",visitId="7"}
    end
    return out
end
function export_state() return {version=1,data={goal=goal.export_state(),child=child,forwards=forwards,lastForward=last_forward}} end
function import_state(saved)
    if not goal.import_state(saved.data.goal) then return false end
    child,forwards,last_forward=saved.data.child,saved.data.forwards,saved.data.lastForward
    observed=nil
    return true
end
return {on_event=on_event,decide=decide,export_state=export_state,import_state=import_state}
`
	vm, err := behavior.NewSessionWithOptions(context.Background(), "notice-session", source, behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	r := &goalNoticeRig{t: t, vm: vm, source: source}
	return r
}

func (r *goalNoticeRig) command(v map[string]any) uint64 {
	r.t.Helper()
	v["sessionId"], v["selfGuid"] = "notice-session", "91"
	if v["task"] != "goal_intent" {
		v["goalId"], v["originalRequestRef"] = "purpose", "fixture:owner"
	}
	sequence, err := r.vm.Enqueue(behavior.Event{Kind: "command", Value: v})
	if err != nil {
		r.t.Fatal(err)
	}
	return sequence
}

func (r *goalNoticeRig) observe(child map[string]any) map[string]any {
	r.t.Helper()
	return r.observeBody(child, "notice-session")
}

func (r *goalNoticeRig) observeBody(child map[string]any, sid string) map[string]any {
	r.t.Helper()
	return r.observeFull(map[string]any{"sessionId": sid, "selfGuid": "91", "visitId": "7", "mapId": 429, "child": child})
}

func (r *goalNoticeRig) observeFull(value map[string]any) map[string]any {
	r.t.Helper()
	sequence, err := r.vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: value})
	if err != nil {
		r.t.Fatal(err)
	}
	d, err := r.vm.Decide(context.Background(), map[string]any{"kind": "encounter", "observationSequence": strconv.FormatUint(sequence, 10)})
	if err != nil {
		r.t.Fatal(err)
	}
	return d.Output
}

func noticeGoal(out map[string]any) map[string]any { return out["goalIntent"].(map[string]any) }
func noticePlanner(out map[string]any) string {
	p, _ := noticeGoal(out)["plannerRequest"].(map[string]any)
	id, _ := p["id"].(string)
	return id
}

func (r *goalNoticeRig) blockedChild() (map[string]any, map[string]any) {
	r.t.Helper()
	p := noticePlanner(r.observe(nil))
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": p,
		"command": map[string]any{"task": "go_to", "id": "original-child", "mapId": 429, "x": 1, "y": 2, "z": 3}})
	child := map[string]any{"id": "original-child", "kind": "go_to", "phase": "blocked", "uncertain": true,
		"originalOperation": map[string]any{"requestId": "original-motion", "outcome": "unknown"}}
	return child, r.observe(child)
}

func TestGoalIntentNewContinueRearmsBlockedNoticeOnce(t *testing.T) {
	for _, next := range []string{"blocked", "traveling_verified_destination_leg"} {
		t.Run(next, func(t *testing.T) {
			r := newGoalNoticeRig(t)
			child, blocked := r.blockedChild()
			prior := noticePlanner(blocked)
			before := noticeGoal(blocked)["child"].(map[string]any)
			id, sequence := before["id"], before["commandSequence"]
			r.command(map[string]any{"task": "goal_plan", "plannerRequestId": prior, "continueChild": true})
			if next != "blocked" {
				child["phase"] = next
				if out := r.observe(child); noticePlanner(out) != "" {
					t.Fatal("ordinary child status created an extra planning request", out)
				}
			}
			child["phase"] = "blocked"
			out := r.observe(child)
			fresh := noticePlanner(out)
			if fresh == "" || fresh == prior {
				t.Fatal("new explicit continuation left the same blocked child silent", out)
			}
			current := noticeGoal(out)["child"].(map[string]any)
			if current["id"] != id || current["commandSequence"] != sequence || out["forwardCount"] != float64(1) || !reflect.DeepEqual(out["task"], child) {
				t.Fatal("notification changed or replayed the original child/UNKNOWN", out)
			}
			// Repeated views and a duplicate consumed planner ID cannot re-arm it.
			r.command(map[string]any{"task": "goal_plan", "plannerRequestId": prior, "continueChild": true})
			if again := r.observe(child); noticePlanner(again) != fresh || again["forwardCount"] != float64(1) {
				t.Fatal("duplicate continuation/observation minted another request", again)
			}
		})
	}
}

func TestGoalIntentNoticeWaitUnknownReloadStopAndBodyStayClosed(t *testing.T) {
	for _, mode := range []string{"wait", "unknown", "missing", "reload", "stop", "body"} {
		t.Run(mode, func(t *testing.T) {
			r := newGoalNoticeRig(t)
			child, out := r.blockedChild()
			prior := noticePlanner(out)
			switch mode {
			case "wait":
				child["phase"] = "waiting_for_travel_to"
			case "unknown":
				child["phase"] = "reconcile_travel_to"
			case "missing":
				child = nil
			case "reload":
				if _, err := r.vm.Reload(context.Background(), r.source+"\n-- exact same monitor semantics", r.vm.Status().Revision); err != nil {
					t.Fatal(err)
				}
			case "stop":
				r.command(map[string]any{"task": "goal_stop"})
			case "body":
				out = r.observeBody(child, "replacement-session")
			}
			out = r.observe(child)
			if mode == "stop" || mode == "body" {
				want := "cancelled"
				if mode == "body" {
					want = "body_changed"
				}
				if noticeGoal(out)["phase"] != want || noticePlanner(out) != "" {
					t.Fatal("stopped/replaced goal resumed planning", out)
				}
			} else if noticePlanner(out) != prior || out["forwardCount"] != float64(1) {
				t.Fatal("unresolved view or reload alone re-armed planning", out)
			}
		})
	}
}

func retainedGoalFeedbackRig(t *testing.T) (*goalNoticeRig, map[string]any) {
	t.Helper()
	// Mechanical projection of the retained checkpoint: the child and planner
	// serial are unchanged, but the old caller used a different counter domain.
	r := newGoalNoticeRigWithBootstrap(t, `
assert(goal.import_state({version=1,sequence="92471",goal={id="purpose",
 originalRequestRef="fixture:owner",originalRequestSHA256="`+strings.Repeat("a", 64)+`",
 purpose="Keep the same child playing",sessionId="notice-session",selfGuid="91",visitId="7",
 serial=20,phase="playing",feedback={id="retained-feedback",sequence="81400"},
 lastPlannerRequest={id="goal:purpose:20",reason="external_owner_feedback"},
 child={id="retained-child-022",kind="objective",commandSequence="76683"}}}))
forwards=1
`)
	child := map[string]any{"id": "retained-child-022", "phase": "waiting_for_ranged_lane",
		"originalOperation": map[string]any{"requestId": "original-motion", "outcome": "unknown"}}
	return r, child
}

func TestGoalFeedbackLegacyCounterAcceptsFreshNativeCommandWithoutReplayingChild(t *testing.T) {
	r, child := retainedGoalFeedbackRig(t)
	before := r.observe(child)
	if noticePlanner(before) != "" {
		t.Fatal("retained child unexpectedly requested a new plan", before)
	}
	decision, err := r.vm.Decide(context.Background(), map[string]any{"fixtureOriginalAction": true})
	if err != nil {
		t.Fatal(err)
	}
	originalID, err := r.vm.ReserveAction(decision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
		SessionID: "notice-session", ActionID: originalID, Outcome: behavior.ActionUnknown,
		Payload: map[string]any{"requestId": "original-motion"}}}); err != nil {
		t.Fatal(err)
	}
	r.observe(child)
	prior, err := r.vm.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// An exact legacy duplicate is still a duplicate, not another planner turn.
	r.command(map[string]any{"task": "goal_feedback", "feedbackId": "retained-feedback", "feedbackSequence": "81400"})
	if out := r.observe(child); noticePlanner(out) != "" {
		t.Fatal("legacy duplicate reopened planning", out)
	}
	sequence := r.command(map[string]any{"task": "goal_feedback", "feedbackId": "new-owner-input", "feedbackSequence": "173"})
	out := r.observe(child)
	feedback := noticeGoal(out)["feedback"].(map[string]any)
	if noticePlanner(out) != "goal:purpose:21" || feedback["id"] != "new-owner-input" || feedback["sequence"] != "173" || feedback["commandSequence"] != strconv.FormatUint(sequence, 10) {
		t.Fatal("new owner feedback was vetoed by the unrelated legacy counter", out)
	}
	if !reflect.DeepEqual(noticeGoal(out)["child"], noticeGoal(before)["child"]) || !reflect.DeepEqual(out["task"], child) || out["forwardCount"] != float64(1) {
		t.Fatal("feedback changed or replayed the retained child", out)
	}
	if _, err := r.vm.Reload(context.Background(), r.source+"\n-- retain native feedback ordering", r.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	out = r.observe(child)
	if noticePlanner(out) != "goal:purpose:21" || !reflect.DeepEqual(noticeGoal(out)["feedback"], feedback) {
		t.Fatal("reload lost accepted feedback identity/order", out)
	}
	after, err := r.vm.State(context.Background())
	if err != nil || !reflect.DeepEqual(prior.Pending, after.Pending) || len(after.Pending) != 1 || after.Pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("feedback/reload rewrote the original UNKNOWN reservation", after.Pending, err)
	}
	if _, err := r.vm.ReserveAction(decision); !errors.Is(err, behavior.ErrFenced) {
		t.Fatal("feedback allowed replay of the original decision", err)
	}
}

func TestGoalFeedbackOrdersNativeEventsAndKeepsExactDuplicatesIdempotent(t *testing.T) {
	r, child := retainedGoalFeedbackRig(t)
	r.observe(child)
	r.command(map[string]any{"task": "goal_feedback", "feedbackId": "new-owner-input", "feedbackSequence": "173"})
	first := r.observe(child)
	duplicateSequence := r.command(map[string]any{"task": "goal_feedback", "feedbackId": "new-owner-input", "feedbackSequence": "173"})
	out := r.observe(child)
	if noticePlanner(out) != noticePlanner(first) || noticeGoal(out)["feedback"].(map[string]any)["commandSequence"] != strconv.FormatUint(duplicateSequence, 10) {
		t.Fatal("duplicate minted a request or lost the native ordering watermark", out)
	}
	for _, test := range []struct{ name, sequence, sid string }{
		{"older", "1", "notice-session"},
		{"equal", strconv.FormatUint(duplicateSequence, 10), "notice-session"},
		{"invalid", "0", "notice-session"},
		{"other_body", "18446744073709551615", "other-session"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Deliver the exact retained native envelope, including its original
			// sequence. A large caller counter cannot make an old event newer.
			_, err := r.vm.Enqueue(behavior.Event{Kind: "fixture_retained_goal_event", Value: map[string]any{
				"kind": "command", "sequence": test.sequence, "value": map[string]any{
					"task": "goal_feedback", "goalId": "purpose", "originalRequestRef": "fixture:owner",
					"sessionId": test.sid, "selfGuid": "91", "feedbackId": "stale-input", "feedbackSequence": "18446744073709551615"}}})
			if err != nil {
				t.Fatal(err)
			}
			if again := r.observe(child); noticePlanner(again) != noticePlanner(out) || !reflect.DeepEqual(noticeGoal(again)["feedback"], noticeGoal(out)["feedback"]) || again["forwardCount"] != float64(1) {
				t.Fatal("stale or foreign feedback changed the current request", again)
			}
		})
	}
	r.command(map[string]any{"task": "goal_feedback", "feedbackId": "later-distinct-input", "feedbackSequence": "1"})
	if later := r.observe(child); noticePlanner(later) != "goal:purpose:22" || later["forwardCount"] != float64(1) {
		t.Fatal("a distinct later native input was blocked by caller counter order", later)
	}
}

// A ghost whose corpse route is repeatedly refused wakes the captain's planner
// once per death, without replaying or replacing the retained child.
func TestGoalIntentCorpseRouteUnavailableWakesPlannerOncePerDeath(t *testing.T) {
	r := newGoalNoticeRig(t)
	p := noticePlanner(r.observe(nil))
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": p,
		"command": map[string]any{"task": "go_to", "id": "original-child", "mapId": 429, "x": 1, "y": 2, "z": 3}})
	child := map[string]any{"id": "original-child", "kind": "go_to", "phase": "traveling_verified_destination_leg"}
	if out := r.observe(child); noticePlanner(out) != "" {
		t.Fatal("ordinary play requested planning", out)
	}
	dead := func(epoch string) map[string]any {
		return r.observeFull(map[string]any{"sessionId": "notice-session", "selfGuid": "91", "visitId": "7", "mapId": 429, "child": child,
			"fixtureDeathRecovery": map[string]any{"phase": "corpse_route_unavailable", "deathEpoch": epoch, "refusals": 3, "reason": "verified corpse route unavailable"}})
	}
	out := dead("4")
	first := noticePlanner(out)
	plan, _ := noticeGoal(out)["plannerRequest"].(map[string]any)
	if first == "" || plan["reason"] != "self_corpse_route_unavailable" || out["forwardCount"] != float64(1) {
		t.Fatal("blocked corpse route did not wake the planner", out)
	}
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": first, "continueChild": true})
	if again := dead("4"); noticePlanner(again) != "" {
		t.Fatal("same death minted another planning request", again)
	}
	// The notice survives an export/import reload of the same goal.
	if _, err := r.vm.Reload(context.Background(), r.source, r.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if again := dead("4"); noticePlanner(again) != "" {
		t.Fatal("reload re-armed the same death", again)
	}
	if next := dead("5"); noticePlanner(next) == "" || next["forwardCount"] != float64(1) {
		t.Fatal("new death did not notify or replayed the child", next)
	}
}

func wipeObservation(child map[string]any, epoch string, leaderAlive, memberAlive bool, x, y float64) map[string]any {
	body := func(guid string, alive bool) map[string]any {
		return map[string]any{"guid": guid, "present": true, "aliveKnown": true, "alive": alive, "mapKnown": true, "mapId": 429,
			"positionKnown": true, "x": x, "y": y, "z": -5.0, "combatKnown": true}
	}
	v := map[string]any{"sessionId": "notice-session", "selfGuid": "91", "visitId": "7", "mapId": 429, "child": child,
		"players": map[string]any{"91": body("91", leaderAlive), "92": body("92", memberAlive)},
		"party": map[string]any{"group": map[string]any{"known": true, "inGroup": true, "leaderGuid": "91",
			"members": []any{map[string]any{"guid": "91", "online": true}, map[string]any{"guid": "92", "online": true}}}}}
	if epoch != "" {
		v["recovery"] = map[string]any{"deathEpoch": epoch, "active": !leaderAlive}
	}
	return v
}

func TestGoalWalksBackToTheLastClearedPointAfterAWipe(t *testing.T) {
	r := newGoalNoticeRig(t)
	// Out of combat at the frontier: remembered. An older, already-recovered
	// death seen for the first time has no earlier point to return to.
	r.observeFull(wipeObservation(nil, "1", true, true, 100, 550))
	out := r.observeFull(wipeObservation(nil, "1", true, true, 102, 551))
	if noticeGoal(out)["phase"] != "planning" || out["forwardCount"] != float64(0) {
		t.Fatal("living play must not start a return", out)
	}
	// The wipe, then the party stands again at the entrance one by one.
	r.observeFull(wipeObservation(nil, "2", false, false, 102, 551))
	out = r.observeFull(wipeObservation(nil, "2", true, false, 0, 0))
	if out["forwardCount"] != float64(0) {
		t.Fatal("the leader must not walk back alone while a member is still dead", out)
	}
	if _, err := r.vm.Reload(context.Background(), r.source+"\n-- same goal after a reload", r.vm.Status().Revision); err != nil {
		t.Fatal("pending return must survive a reload", err)
	}
	out = r.observeFull(wipeObservation(nil, "2", true, true, 0, 0))
	g := noticeGoal(out)
	forward, _ := out["lastForward"].(map[string]any)
	if out["forwardCount"] != float64(1) || forward["task"] != "go_to" || forward["id"] != "wipe-return-2-1" ||
		forward["x"] != float64(102) || forward["y"] != float64(551) || forward["mapId"] != float64(429) ||
		g["phase"] != "awaiting_child_observation" || g["plannerRequest"] != nil {
		t.Fatal("recovered party must walk back to the last cleared point", out)
	}
	// The go_to task accepts arrival radii of 0.5-3 yards; anything larger is
	// rejected as invalid_go_to_intent and the party never walks back.
	if d, ok := forward["arrivalDistance"].(float64); !ok || d < 0.5 || d > 3 {
		t.Fatal("wipe return must request an arrival radius the go_to task accepts", forward)
	}
	out = r.observeFull(wipeObservation(map[string]any{"id": "wipe-return-2-1", "phase": "travelling"}, "2", true, true, 50, 300))
	if noticeGoal(out)["phase"] != "playing" || out["forwardCount"] != float64(1) {
		t.Fatal("the return is one child, and the walk is not progress to remember", out)
	}
	out = r.observeFull(wipeObservation(map[string]any{"id": "wipe-return-2-1", "phase": "complete"}, "2", true, true, 101, 550))
	p, _ := noticeGoal(out)["plannerRequest"].(map[string]any)
	if p["reason"] != "wipe_return_arrived" {
		t.Fatal("arrival asks for the next plan from the frontier", out)
	}
	// A death revived where it happened needs no walk.
	r.observeFull(wipeObservation(nil, "3", false, true, 101, 550))
	out = r.observeFull(wipeObservation(nil, "3", true, true, 104, 552))
	if out["forwardCount"] != float64(1) {
		t.Fatal("a nearby revival must not start a return", out)
	}
}

func TestGoalWakesThePlannerOnceForAnUnknownChildResult(t *testing.T) {
	r := newGoalNoticeRig(t)
	p := noticePlanner(r.observe(nil))
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": p,
		"command": map[string]any{"task": "go_to", "id": "probe", "mapId": 429, "x": -40, "y": 286, "z": -6.94}})
	if noticeGoal(r.observe(map[string]any{"id": "probe", "kind": "go_to", "phase": "travelling"}))["phase"] != "playing" {
		t.Fatal("child not observed")
	}
	// The travel reply is UNKNOWN. The child keeps it and never replays it;
	// the planner is told once so the party is not left standing.
	unknown := map[string]any{"id": "probe", "kind": "go_to", "phase": "reconcile_travel_to", "uncertain": true}
	out := r.observe(unknown)
	first, _ := noticeGoal(out)["plannerRequest"].(map[string]any)
	if first["reason"] != "child_result_unknown" || out["forwardCount"] != float64(1) {
		t.Fatal("an unknown child result must wake the planner without a replay", out)
	}
	if again := noticePlanner(r.observe(unknown)); again != first["id"] {
		t.Fatal("the same unknown result is reported once", again)
	}
}

func TestGoalPlanWithAStaleVisitIsRefusedWithItsReason(t *testing.T) {
	r := newGoalNoticeRig(t)
	p := noticePlanner(r.observe(nil))
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": p,
		"command": map[string]any{"task": "lead_objective", "id": "court", "visitId": "1", "mapId": 429}})
	out := r.observe(nil)
	g := noticeGoal(out)
	request, _ := g["plannerRequest"].(map[string]any)
	rejected, _ := g["lastRejectedChild"].(map[string]any)
	if request["reason"] != "goal_plan_refused_visit_mismatch" || request["id"] == p || out["forwardCount"] != float64(0) ||
		rejected["id"] != "court" || rejected["reason"] != "visit_mismatch" || rejected["currentVisitId"] != "7" {
		t.Fatal("a refused plan must be reported with its reason and the current visit", out)
	}
	if _, err := r.vm.Reload(context.Background(), r.source+"\n-- reload", r.vm.Status().Revision); err != nil {
		t.Fatal("the refusal must survive a reload", err)
	}
}

// Joel: after a wipe the party walks back and resumes the pull it was doing,
// automatically, instead of waiting at the frontier for a new plan.
func TestGoalResumesTheInterruptedPullAfterAWipeReturn(t *testing.T) {
	r := newGoalNoticeRig(t)
	r.observeFull(wipeObservation(nil, "1", true, true, 100, 550))
	p := noticePlanner(r.observeFull(wipeObservation(nil, "1", true, true, 102, 551)))
	r.command(map[string]any{"task": "goal_plan", "plannerRequestId": p,
		"command": map[string]any{"task": "lead_objective", "id": "pull-guardians", "targetGuid": "17379391154675516065", "visitId": "7"}})
	pull := map[string]any{"id": "pull-guardians", "phase": "engaging"}
	if out := r.observeFull(wipeObservation(pull, "1", true, true, 102, 551)); noticeGoal(out)["phase"] != "playing" {
		t.Fatal("pull not observed", out)
	}
	// The pull wipes the party; they revive at the entrance and walk back.
	r.observeFull(wipeObservation(pull, "2", false, false, 110, 560))
	out := r.observeFull(wipeObservation(nil, "2", true, true, 0, 0))
	if fwd, _ := out["lastForward"].(map[string]any); fwd["task"] != "go_to" || fwd["id"] != "wipe-return-2-1" {
		t.Fatal("return walk not started", out)
	}
	if _, err := r.vm.Reload(context.Background(), r.source+"\n-- reload mid-return", r.vm.Status().Revision); err != nil {
		t.Fatal("pending resume must survive a reload", err)
	}
	out = r.observeFull(wipeObservation(map[string]any{"id": "wipe-return-2-1", "phase": "complete"}, "2", true, true, 102, 551))
	if noticePlanner(out) != "" {
		t.Fatal("arrival with an interrupted pull must not wait for the planner", out)
	}
	out = r.observeFull(wipeObservation(map[string]any{"id": "wipe-return-2-1", "phase": "complete"}, "2", true, true, 102, 551))
	fwd, _ := out["lastForward"].(map[string]any)
	if fwd["task"] != "lead_objective" || fwd["id"] != "resume-2-2" || fwd["targetGuid"] != "17379391154675516065" ||
		fwd["visitId"] != "7" || noticePlanner(out) != "" {
		t.Fatal("the interrupted pull must resume by itself", out)
	}
	if out = r.observeFull(wipeObservation(map[string]any{"id": "resume-2-2", "phase": "engaging"}, "2", true, true, 102, 551)); noticeGoal(out)["phase"] != "playing" {
		t.Fatal("resumed pull not tracked as the child", out)
	}
}

// A tank that dies alone and is revived where it fell is not a wipe: the
// party must not be walked back or the finished pull re-issued.
func TestGoalLoneDeathRevivedAwayFromTheAnchorIsNotAWipe(t *testing.T) {
	r := newGoalNoticeRig(t)
	r.observeFull(wipeObservation(nil, "1", true, true, 100, 550))
	r.observeFull(wipeObservation(nil, "1", true, true, 102, 551))
	// The leader dies 40 yards into the room; the member lives.
	r.observeFull(wipeObservation(nil, "2", false, true, 140, 560))
	out := r.observeFull(wipeObservation(nil, "2", true, true, 140, 560))
	for i := 0; i < 3; i++ {
		out = r.observeFull(wipeObservation(nil, "2", true, true, 140, 560))
	}
	if out["forwardCount"] != float64(0) {
		t.Fatal("a lone death revived in place started a wipe return", out)
	}
	g := noticeGoal(out)
	if g["wipeReturn"] != nil || g["wipePending"] != nil || g["wipeResume"] != nil {
		t.Fatal("lone death left wipe state behind", g)
	}
}

// Joel's usual wipe: the healer dies first and releases to the graveyard
// outside, leaving the observation, before the leader dies.
func TestGoalWipeCountsMembersWhoReleasedOutOfView(t *testing.T) {
	r := newGoalNoticeRig(t)
	r.observeFull(wipeObservation(nil, "1", true, true, 100, 550))
	r.observeFull(wipeObservation(nil, "1", true, true, 102, 551))
	r.observeFull(wipeObservation(nil, "1", true, false, 110, 555)) // the member falls
	gone := wipeObservation(nil, "1", true, false, 110, 555)
	delete(gone["players"].(map[string]any), "92") // released: no longer in view
	r.observeFull(gone)
	dead := wipeObservation(nil, "2", false, false, 110, 555)
	delete(dead["players"].(map[string]any), "92")
	r.observeFull(dead)
	// Everyone revived at the entrance: the party walks back.
	out := r.observeFull(wipeObservation(nil, "2", true, true, 0, 0))
	forward, _ := out["lastForward"].(map[string]any)
	if out["forwardCount"] != float64(1) || forward["id"] != "wipe-return-2-1" {
		t.Fatal("a wipe whose member released out of view was not recognized", out)
	}
}
