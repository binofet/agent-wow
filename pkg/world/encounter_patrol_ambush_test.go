package world

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

// The Dire Maul entrance tactic: hold in the cubby until one chosen patrol
// member walks into range of the firing point while its companions are far
// away, then run the ordinary ranged pull back to the cubby anchor.
func TestRangedPullAmbushWaitsForThePatrolInRangeAndAwayFromItsCompanions(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X = 50 // 36 yards from the firing point at (14,10,10)
	const companion = 9001
	addFallbackTarget(o, companion, 0, 1000)
	pair := o.Targets[fallbackGUID(companion)]
	pair.X, pair.Y, pair.Z = 20, 10, 10
	p.decide(observeSparseEncounter(t, p, o)) // Own stopped anchor witness.
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "avoidGuids": []any{fallbackGUID(companion)}, "avoidYards": 30}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_position") // No fresh position is not "in range".
	patrol.Present = false               // Out of view on its loop: keep waiting.
	phase("waiting_for_patrol_position")
	patrol.Present = true
	patrol.PositionAgeMs, pair.PositionAgeMs = proto.Uint64(400), proto.Uint64(400)
	self.HealthKnown, self.Health, self.MaxHealth = true, 500, 1000
	phase("waiting_for_party_ready") // Never fire for a party that is still recovering.
	self.Health = 1000
	phase("waiting_for_patrol_in_range")
	patrol.X = 30 // 16 yards out, but its companion is 6 yards from the firing point.
	phase("waiting_for_patrol_separation")
	// The held ambush survives a policy reload with its own state.
	if _, err := p.host.Reload(context.Background(), rangedRouteSource(t, "local encounter_intent={role='tank'}\n")+"\n-- ambush reload", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	phase("waiting_for_patrol_separation")
	pair.X = 80
	d := pullAction(t, p, o, "movement_owner")
	if a := d.Output["action"].(map[string]any); a["owner"] != "task:ambush" || a["mode"] != "acquire" {
		t.Fatal("fired ambush did not start the ordinary outbound pull", d.Output)
	}
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("ambush did not record its firing", d.Output)
	}
}

// A patroller already past its closest approach walks out of spell range
// while the tank walks to the firing point: closing ambushes fire only on a
// fresh reading nearer than the previous one.
func TestRangedPullClosingAmbushFiresOnlyWhileThePatrolApproaches(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 30, proto.Uint64(400) // 16 yards from the firing point.
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_closing") // One reading has no direction.
	patrol.X = 33
	phase("waiting_for_patrol_closing") // In range but walking away.
	phase("waiting_for_patrol_closing") // A repeated reading is not an approach.
	patrol.PositionAgeMs = proto.Uint64(9000)
	phase("waiting_for_patrol_position") // Sparse updates leave gaps between readings...
	patrol.X, patrol.PositionAgeMs = 31, proto.Uint64(400)
	d := pullAction(t, p, o, "movement_owner") // ...but the next nearer reading is an approach.
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("approaching patrol did not fire after a stale reading", d.Output)
	}
}

func TestRangedPullClosingAmbushForgetsDirectionOutOfView(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["355"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MaxRange: 30}
	patrol := o.Targets[fallbackGUID(fallbackNPC)]
	patrol.X, patrol.PositionAgeMs = 33, proto.Uint64(400)
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
		"anchor":      map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
		"firingPoint": map[string]any{"x": 14, "y": 10, "z": 10},
		"ambush":      map[string]any{"triggerYards": 25, "closing": true}})
	phase := func(want string) {
		t.Helper()
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		task, _ := out["task"].(map[string]any)
		if task["phase"] != want || out["action"] != nil {
			t.Fatal("ambush phase", want, out)
		}
	}
	phase("waiting_for_patrol_closing")
	patrol.Present = false
	phase("waiting_for_patrol_position")
	patrol.Present, patrol.X = true, 31
	phase("waiting_for_patrol_closing") // Out of view resets the direction.
	patrol.X = 29
	d := pullAction(t, p, o, "movement_owner")
	if ambush := d.Output["task"].(map[string]any)["ambush"].(map[string]any); ambush["fired"] != true {
		t.Fatal("approaching patrol did not fire the ambush", d.Output)
	}
}

func TestRangedPullAmbushRejectsMalformedRequests(t *testing.T) {
	for _, ambush := range []map[string]any{
		{"triggerYards": 0},
		{"triggerYards": 25, "avoidGuids": []any{fallbackGUID(fallbackNPC)}, "avoidYards": 30}, // Avoiding the target itself.
		{"triggerYards": 25, "avoidGuids": []any{"9001"}},                                      // No avoid distance.
		{"triggerYards": 25, "closing": "yes"},
	} {
		p, o := newRangedRoutePolicy(t, ""), pullBackObservation()
		o.Players["4"].PositionRevision = 11
		o.Navigation.BodyMovementSupported = true
		p.decide(observeSparseEncounter(t, p, o))
		waitTaskCommand(t, p, map[string]any{"task": "ranged_pull", "id": "ambush", "targetGuid": fallbackGUID(fallbackNPC), "spellId": 355,
			"anchor": map[string]any{"sessionId": fallbackSession, "selfGuid": "4", "visitId": "1", "mapId": 0, "positionRevision": "11", "x": 10, "y": 10, "z": 10},
			"ambush": ambush})
		if task, _ := p.decide(observeSparseEncounter(t, p, o)).Output["task"].(map[string]any); task != nil && task["id"] == "ambush" && task["phase"] != "rejected" {
			t.Fatal("accepted malformed ambush", ambush, task)
		}
	}
}
