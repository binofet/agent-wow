package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// A neutral creature (e.g. a Shen'dralar Wisp) is never queued on its own, but
// joins the queue once it actually attacks the party.
func TestEncounterQueueSkipsNeutralCreaturesUntilTheyFight(t *testing.T) {
	p := newFallbackPolicyTest(t, "")
	o := fallbackObservation()
	addFallbackTarget(o, fallbackNPC, 0, 50)
	addFallbackTarget(o, fallbackNPC+1, 0, 500)
	o.Targets[fallbackGUID(fallbackNPC)].FactionTemplateHostileToSelf = proto.Bool(false)
	out := p.expectNoAction(p.observe(o))
	if q := out["queue"].([]any); len(q) != 1 || out["nextPullGuid"] != fallbackGUID(fallbackNPC+1) {
		t.Fatalf("neutral creature entered the pull queue: %+v", out)
	}
	addFallbackTarget(o, fallbackNPC, fallbackSelf, 50)
	o.Targets[fallbackGUID(fallbackNPC)].FactionTemplateHostileToSelf = proto.Bool(false)
	p.expectOffense(p.observe(o), "engaged_defense", fallbackNPC, 133)
}

// A leader's backpedal return keeps facing the pull and travels at the
// run-back rate: each return step is a bounded backpedal body step.
func TestRangedPullBackpedalReturnUsesBackpedalBodySteps(t *testing.T) {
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
	if a["landing"] != "backpedal" || a["jump"] != false || a["respectCreatureClearances"] != true || a["durationMs"].(float64) > 2500 {
		t.Fatal("backpedal return did not use a bounded backpedal body step", d.Output)
	}
}
