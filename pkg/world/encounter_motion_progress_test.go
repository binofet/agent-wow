package world

import (
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Inject only time. Use normal decisions, reservations, outcomes and new
// observations. This does not depend on a dungeon, role or travel command.
func TestMotionProgressAcrossRefusals(t *testing.T) {
	const key = "local function decide(frame)\n"
	src := strings.Replace(readEncounterBundle(t), key, key+"    frame.clock.monotonicMs=frame.input.progressClock\n", 1)
	host, err := behavior.NewSessionWithOptions(t.Context(), fallbackSession, withClassModules(src), behavior.SessionOptions{ExecutionLimit: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, leaderPlanObservation()
	me := o.Players["4"]
	me.MovementKnown = false
	me.PositionEstimated = true
	o.Navigation.MotionUnconfirmed = true
	seen := map[string]bool{}
	tick := func(ms int, stop bool) behavior.Decision {
		t.Helper()
		seq := observeSparseEncounter(t, p, o)
		d, err := host.Decide(t.Context(), map[string]any{"kind": "encounter", "observationSequence": seq, "progressClock": float64(ms)})
		if err != nil {
			t.Fatal(err)
		}
		a, _ := d.Output["action"].(map[string]any)
		if (a["capability"] == "stop_movement") != stop {
			t.Fatalf("at %dms expected stop=%v, got %v task=%v", ms, stop, a, d.Output["task"])
		}
		if stop {
			id, _ := d.Output["actionRequestId"].(string)
			if id == "" || seen[id] || a["targetGuid"] != "4" || a["observationSequence"] != seq {
				t.Fatalf("unbound or repeated press %v %s", a, id)
			}
			seen[id] = true
		}
		return d
	}
	tick(0, false)
	me.X += 2
	tick(5000, false) // progress resets the deadline
	tick(9999, false)
	d := tick(10000, true)
	id, err := host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	tick(17000, false) // no second stop during an active call
	settleReservedSignal(t, p, d, id, behavior.ActionNotDispatched)
	tick(17001, false)
	settleSignal(t, p, tick(22001, true), behavior.ActionNotDispatched)
	settleSignal(t, p, tick(27001, true), behavior.ActionNotDispatched)
	tick(32001, false) // after the burst, back off without abandoning the walk
	settleSignal(t, p, tick(47001, true), behavior.ActionSettledUnverified)
	o.Navigation.MotionUnconfirmed = false
	me.MovementKnown = true
	tick(48000, false)
	tick(78000, false)
	// No borrowed deadline across a new visit, foreign ownership or death.
	o.Navigation.MotionUnconfirmed = true
	me.MovementKnown = false
	tick(80000, false)
	o.VisitId++
	tick(86000, false)
	me.PositionInferred = true
	tick(92000, false)
	me.PositionInferred = false
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true}
	tick(98000, false)
	o.Navigation.MovementOwner = nil
	o.Navigation.MovingSurface = &actionsv1.MovingSurfaceObservation{SelfAttachmentKnown: true, SelfTransportGuid: 32}
	tick(104000, false)
	o.Navigation.MovingSurface = nil
	me.Moving, me.MovementKnown = true, true
	tick(110000, false)
	me.Moving, me.MovementKnown = false, false
	me.Alive = proto.Bool(false)
	tick(116000, false)
	me.Alive = proto.Bool(true)
	tick(122000, false)
	// Two fresh observations behind the same occupant are still not ours.
	me.MovementKnown = true
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true}
	tick(128000, false)
	tick(134000, false)
	o.Navigation.MovementOwner = nil
	o.Navigation.MovingSurface = &actionsv1.MovingSurfaceObservation{SelfAttachmentKnown: true, SelfTransportGuid: 32}
	tick(140000, false)
	tick(146000, false)
	o.Navigation.MovingSurface = nil
	me.MovementKnown = false
	o.Interaction = &actionsv1.InteractionObservation{Owner: "recovery"}
	o.Recovery = &actionsv1.RecoveryState{MotionPending: true, Reason: "unrelated"}
	tick(152000, false)
	tick(158000, false)
	o.Recovery.Reason = "waiting_for_owned_stop"
	tick(164000, false)
	settleSignal(t, p, tick(169000, true), behavior.ActionNotDispatched)
	me.Alive = proto.Bool(false)
	tick(176000, false)
	tick(182000, false)
	me.Alive = proto.Bool(true)
	tick(188000, false)
	tick(193000, true)
}
