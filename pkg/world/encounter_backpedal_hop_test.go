package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW run 3b, 15 Dec 2026: a backpedal return step refused by local physics
// was retried as a hop that kept landing="backpedal". The harness (and the
// policy's own body-input check) refuse a jump with a backpedal landing, so
// every such hop was rejected at admission and the pull ended as
// return_step_refused. The hop must be an input the harness accepts.
func TestRangedPullBackpedalHopIsAnAcceptedBodyInput(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), pullBackObservation()
	o.Players["4"].PositionRevision = 11
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "bow", "spellId": 3018, "targetGuid": fallbackGUID(fallbackNPC),
		"backpedal": true, "anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0,
			"positionRevision": "11", "x": 10, "y": 10, "z": 10}})
	o.Players["4"].X, o.Players["4"].PositionRevision = 15, 12
	rangedShotReceipt(t, p, rangedPullCast(t, p, o), behavior.ActionSettledUnverified, true)
	d := pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "release", "spell:ranged:bow", "")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
	p.decide(observeSparseEncounter(t, p, o))
	d = pullAction(t, p, o, "movement_owner")
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:bow", "return-token")
	o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:bow", RemainingMs: 3000}
	prepareRangedRoute(t, p, o, straightRangedRoute(o, 10))
	d = pullAction(t, p, o, "move_body")
	a := d.Output["action"].(map[string]any)
	if a["landing"] != "backpedal" || a["jump"] != false {
		t.Fatal("fixture lacks a backpedal return step", a)
	}
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionNotDispatched, Payload: map[string]any{"capability": "move_body", "self_guid": "4", "visit_id": "1",
			"sequence_id": a["sequenceId"], "policy_request_id": d.Output["actionRequestId"], "phase": "local_physics_refused", "transport_written": false}}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		a, _ = d.Output["action"].(map[string]any)
		switch a["capability"] {
		case "instance_entry_status":
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			continue
		case "plan_route_leg":
			rangedReadReceipt(t, p, d, rangedLegReply(o, straightRangedRoute(o, 10)), behavior.ActionConfirmed)
			continue
		case "move_body":
		default:
			t.Fatal("refused step ended the return instead of hopping", d.Output)
		}
		break
	}
	if a["capability"] != "move_body" || a["jump"] != true {
		t.Fatal("refused backpedal step was not retried as a hop", d.Output)
	}
	if a["landing"] == "backpedal" || a["landing"] == "follow_water" {
		t.Fatal("hop kept a landing mode the harness refuses with a jump", a)
	}
}
