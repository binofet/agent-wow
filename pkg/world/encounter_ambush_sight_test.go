package world

import (
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// Grommash, review of 925: the closing ambush fired on distance and
// closing alone, so cover between the firing point and the patroller still
// drew SPELL_FAILED_LINE_OF_SIGHT (47) on the Ironbark pulls. Before the
// press it reads line of sight from the firing point (eye height) to the hit
// point, holds while that is blocked, and fires once it is clear.
func TestClosingAmbushFiresOnlyWithSightOfTheHitPoint(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 40, proto.Uint64(400)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
	p.decide(observeSparseEncounter(t, p, o)) // First reading: no direction yet.
	patrol.X = 30                             // Closing, 16 yd from the firing point.
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "line_of_sight" {
		t.Fatalf("want a line of sight read before the press: %+v", d.Output)
	}
	pair := a["pairs"].([]any)[0].(map[string]any)
	if from := pair["from"].(map[string]any); from["x"] != float64(14) {
		t.Fatalf("want sight read from the firing point: %+v", pair)
	}
	settleSight(t, p, d, func(int) bool { return true }) // Behind cover.
	patrol.X = 29
	d = p.decide(observeSparseEncounter(t, p, o))
	task, _ := d.Output["task"].(map[string]any)
	if ambush, _ := task["ambush"].(map[string]any); ambush["fired"] == true || task["phase"] != "waiting_for_patrol_in_sight" {
		t.Fatalf("want the shot held while the hit point is out of sight: %+v", d.Output)
	}
	if a, _ := d.Output["action"].(map[string]any); a != nil {
		t.Fatalf("no press while out of sight: %+v", a)
	}
	// The reading ages out (ambush_sight_ms); the next one is clear and the
	// ambush fires.
	time.Sleep(1600 * time.Millisecond)
	patrol.X = 28
	d = p.decide(observeSparseEncounter(t, p, o))
	a, _ = d.Output["action"].(map[string]any)
	if a != nil && a["capability"] == "line_of_sight" {
		settleSight(t, p, d, allClear)
	}
	if a == nil || a["capability"] != "line_of_sight" {
		t.Fatalf("want a second sight read after the blocked one aged out: %+v", d.Output)
	}
	d = pullAction(t, p, o, "movement_owner")
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatalf("want the ambush fired once its hit point is in sight: %+v", d.Output)
	}
}
