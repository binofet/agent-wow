package behaviors

import (
	"context"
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
	t.Helper()
	module, err := os.ReadFile("goal-intent.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local goal=(function()\n" + string(module) + `
end)()
local observed,child,forwards,last_forward
forwards=0
function on_event(event)
    if event.kind=="encounter_observation" then observed=event.value;child=event.value.child end
    local _,forward=goal.on_event(event)
    if forward then forwards=forwards+1;last_forward=forward.value end
    return true
end
function decide(frame)
    local out={task=child,forwardCount=forwards,lastForward=last_forward}
    goal.decorate(frame,observed,out)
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
	r.observe(nil)
	r.command(map[string]any{"task": "goal_intent", "id": "purpose", "purpose": "Keep the same child playing", "originalRequestRef": "fixture:owner", "originalRequestSHA256": strings.Repeat("a", 64)})
	return r
}

func (r *goalNoticeRig) command(v map[string]any) {
	r.t.Helper()
	v["sessionId"], v["selfGuid"] = "notice-session", "91"
	if v["task"] != "goal_intent" {
		v["goalId"], v["originalRequestRef"] = "purpose", "fixture:owner"
	}
	if _, err := r.vm.Enqueue(behavior.Event{Kind: "command", Value: v}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *goalNoticeRig) observe(child map[string]any) map[string]any {
	r.t.Helper()
	return r.observeBody(child, "notice-session")
}

func (r *goalNoticeRig) observeBody(child map[string]any, sid string) map[string]any {
	r.t.Helper()
	sequence, err := r.vm.Enqueue(behavior.Event{Kind: "encounter_observation", Value: map[string]any{
		"sessionId": sid, "selfGuid": "91", "visitId": "7", "mapId": 429, "child": child,
	}})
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
