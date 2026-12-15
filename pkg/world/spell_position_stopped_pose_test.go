package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// DMW run 3b, 15 Dec 2026, 05:01: after any walk the body's own pose is the
// one this client wrote (positionEstimated), and it stays so while the body
// stands still. A positioned spell press then waited at
// positioning_target_facts_unavailable until positioning_timeout and the
// tank's pull shot was never prepared. A stopped body's own written pose is
// accepted, and the request reports that it used it.
func TestPositionedSpellUsesAStoppedBodysOwnWrittenPose(t *testing.T) {
	p, o := newRangedRoutePolicy(t, "local encounter_intent={role='tank'}\n"), pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	self.HealthKnown, self.Health, self.MaxHealth = true, 1000, 1000
	self.Orientation = 3.1 // Facing away from the target.
	self.PositionEstimated = true
	self.MovementKnown, self.Moving = true, false
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	o.Targets[fallbackGUID(fallbackNPC)].X = 30
	p.decide(observeRanged(t, p, o, true))
	waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "pos1", "spellId": 3018,
		"targets":      map[string]any{"mask": 2, "objectGuid": fallbackGUID(fallbackNPC)},
		"requirements": map[string]any{"stationary": true, "position": map[string]any{"minRangeYards": 5, "maxRangeYards": 25}}})
	var seen []any
	for i := 0; i < 12; i++ {
		d := p.decide(observeRanged(t, p, o, true))
		a, _ := d.Output["action"].(map[string]any)
		si, _ := d.Output["spellInvocation"].(map[string]any)
		seen = append(seen, a["capability"], si["phase"])
		switch a["capability"] {
		case "movement_owner":
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, a["mode"].(string), a["owner"].(string), "tok")
			if a["mode"] == "acquire" {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: a["owner"].(string), RemainingMs: 3000}
			} else {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			}
		case "approach_target", "cast_spell":
			if si["ownPoseEstimated"] != true {
				t.Fatalf("the request does not report the estimated own pose: %+v", si)
			}
			if a["capability"] == "approach_target" {
				settleApproach(t, p, d)
				expectApproachNotStopped(t, p, o)
			}
			return
		}
		if si["phase"] == "positioning_target_facts_unavailable" {
			t.Fatalf("a stopped body's own pose was refused: %v", seen)
		}
	}
	t.Fatalf("no positioning step: %v", seen)
}

func settleApproach(t *testing.T, p *fallbackPolicyTest, d behavior.Decision) {
	t.Helper()
	id, err := p.host.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id,
		Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "approach_target", "policy_request_id": d.Output["actionRequestId"]}}}); err != nil {
		t.Fatal(err)
	}
}

// DMW run 3b, 15 Dec 2026, 05:16: the stationary-cast hold was taken before
// positioning, and it stopped the body (stop_movement) after every approach
// step, so the tank never reached range or facing. While the body walks
// into position, the press waits instead of stopping it.
func expectApproachNotStopped(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse) {
	t.Helper()
	self := o.Players["4"]
	self.Moving, self.X = true, self.X+1
	for i := 0; i < 4; i++ {
		d := p.decide(observeRanged(t, p, o, true))
		if a, _ := d.Output["action"].(map[string]any); a["capability"] == "stop_movement" || a["capability"] == "movement_owner" {
			t.Fatalf("the press interrupted its own approach: %+v", d.Output)
		}
	}
}

// DMW run 3b, 15 Dec 2026, 05:28: the tank walked into range of the patrol
// in short steps and reached in_position, and the positioning limit, counted
// from the first step, cancelled the shot on the very next decision. The limit
// bounds getting into position; it does not cancel a press already in
// position. Here the limit is 0, so only a body already in position can cast.
func TestPositionedSpellInPositionIsNotTimedOut(t *testing.T) {
	src := strings.Replace(rangedRouteSource(t, "local encounter_intent={role='tank'}\n"), "position_ms=8000", "position_ms=0", 1)
	host, err := behavior.NewSession(context.Background(), fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, o := &fallbackPolicyTest{t: t, host: host}, pullBackObservation()
	self := o.Players["4"]
	self.ClassKnown, self.ClassId = true, 1
	self.PositionRevision = 11
	self.GroundRunSpeed = proto.Float32(7)
	self.HealthKnown, self.Health, self.MaxHealth = true, 1000, 1000
	self.PositionEstimated = true
	self.MovementKnown, self.Moving = true, false
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	o.Spells["3018"] = &actionsv1.EncounterSpell{Known: true, Ready: true, Available: true, MetadataKnown: true, MinRange: 5, MaxRange: 30}
	target := o.Targets[fallbackGUID(fallbackNPC)]
	target.X, target.Y = self.X+20, self.Y
	self.Orientation = 0 // Facing the target, 20 yards away: already in position.
	o.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: fallbackNPC, VisitId: 1, RangeYards: 25, MinRangeYards: 5, RequireLos: true, Ready: true, Phase: "in_position"}
	p.decide(observeRanged(t, p, o, true))
	waitTaskCommand(t, p, map[string]any{"task": "cast_spell", "id": "pos2", "spellId": 3018,
		"targets":      map[string]any{"mask": 2, "objectGuid": fallbackGUID(fallbackNPC)},
		"requirements": map[string]any{"stationary": true, "position": map[string]any{"minRangeYards": 5, "maxRangeYards": 25}}})
	var seen []any
	for i := 0; i < 12; i++ {
		d := p.decide(observeRanged(t, p, o, true))
		a, _ := d.Output["action"].(map[string]any)
		si, _ := d.Output["spellInvocation"].(map[string]any)
		seen = append(seen, a["capability"], si["phase"])
		switch a["capability"] {
		case "movement_owner":
			settleWaitOwnership(t, p, d, behavior.ActionConfirmed, a["mode"].(string), a["owner"].(string), "tok")
			if a["mode"] == "acquire" {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: a["owner"].(string), RemainingMs: 3000}
			} else {
				o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{}
			}
		case "cast_spell":
			return
		case "approach_target":
			t.Fatalf("an in-position body was walked: %v", seen)
		}
		if si["phase"] == "positioning_timeout" {
			t.Fatalf("an in-position press timed out: %v", seen)
		}
	}
	t.Fatalf("no cast: %v", seen)
}
