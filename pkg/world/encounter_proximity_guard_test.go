package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
)

// Joel, DMW 15 Dec: "They have to learn proximity as a core function of their
// survival ... drinking, fighting." A body with no task of its own that stands
// within reach of an unengaged enemy steps out of that reach.
func TestBodyStepsOutOfAnUnengagedEnemysReach(t *testing.T) {
	p, o := proximitySetup(t)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 20, 10, 10
	var out map[string]any
	for i := 0; i < 3; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		t.Logf("tick %d proximity=%+v action=%+v", i, out["proximity"], out["action"])
		if a, _ := out["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
			break
		}
	}
	view, _ := out["proximity"].(map[string]any)
	a, _ := out["action"].(map[string]any)
	if view == nil || view["phase"] != "in_reach" || a == nil || a["capability"] != "move_body" {
		t.Fatalf("want a step out of the enemy's reach: proximity=%+v action=%+v", view, a)
	}
	g, _ := view["goal"].(map[string]any)
	x, _ := g["x"].(float64)
	y, _ := g["y"].(float64)
	if (x-20)*(x-20)+(y-10)*(y-10) <= 24*24 {
		t.Fatalf("want a goal outside the enemy's 24 yd reach: %+v", g)
	}
}

func proximitySetup(t *testing.T) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Players["4"].GroundRunSpeed = proto.Float32(7)
	o.Navigation.BodyMovementSupported, o.Navigation.CreatureClearancesSupported = true, true
	return p, o
}

func proximityTicks(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, n int) (map[string]any, map[string]any) {
	t.Helper()
	var out map[string]any
	for i := 0; i < n; i++ {
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if a, _ := out["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
			break
		}
	}
	view, _ := out["proximity"].(map[string]any)
	return out, view
}

// Safe where it stands: no step, and the enemy far away changes nothing.
func TestBodyOutOfReachStaysPut(t *testing.T) {
	p, o := proximitySetup(t)
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 80, 10, 10
	out, view := proximityTicks(t, p, o, 3)
	if a, _ := out["action"].(map[string]any); a != nil && a["capability"] == "move_body" {
		t.Fatalf("a body out of every reach must not step: %+v %+v", view, a)
	}
}

// Joel, DMW 15 Dec: "They aren't letting me pull things back into the cubby
// because they attack too fast." A follower holds its attack on an enemy that
// is attacking the owner until that enemy reaches the owner.
func TestFollowerHoldsFireWhileTheOwnersPullIsOnItsWay(t *testing.T) {
	p, o := proximitySetup(t)
	o.Party.Group.LeaderGuid = 3
	o.Navigation.OwnerGuid = 3
	o.Players["3"].X, o.Players["3"].Y, o.Players["3"].Z = 12, 10, 10
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 40, 10, 10
	npc.Engaged = true
	npc.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: 3, VictimKnown: true, VictimGuid: 3}
	// Running in toward the owner.
	npc.Trajectory = &worldv1.CreatureTrajectory{Known: true, DestinationKnown: true, DestinationX: 14, DestinationY: 10, DestinationZ: 10, DurationMs: 4000, AgeMs: 500}
	held := false
	for i := 0; i < 6 && !held; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		view, _ := out["proximity"].(map[string]any)
		t.Logf("tick %d proximity=%+v action=%+v", i, view, out["action"])
		if view != nil && view["phase"] == "holding_for_pull" {
			if out["action"] != nil {
				t.Fatalf("a held attack sends nothing: %+v", out["action"])
			}
			held = true
		}
	}
	if !held {
		t.Fatal("want the attack held while the pull is 28 yd from the owner")
	}
}

// Joel, DMW 15 Dec: "Tank rooted and someone pulls aggro? GO TO THE TANK."
// With the owner rooted and an enemy on another party member, every follower
// converges on the owner so he can taunt it off.
func TestFollowersConvergeOnARootedOwnerWhenAnEnemyIsLoose(t *testing.T) {
	p, o := proximitySetup(t)
	o.Party.Group.LeaderGuid = 3
	o.Navigation.OwnerGuid = 3
	o.Players["3"].X, o.Players["3"].Y, o.Players["3"].Z = 30, 10, 10
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 11, 10, 10
	npc.Engaged = true
	npc.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: fallbackSelf, VictimKnown: true, VictimGuid: fallbackSelf}
	o.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: 3, Auras: []*actionsv1.ObservedAura{
		{Slot: 0, SpellId: 28858, Revision: 1, Negative: true, MetadataKnown: true, AuraTypes: []uint32{26}}}}}}
	out, view := proximityTicks(t, p, o, 4)
	a, _ := out["action"].(map[string]any)
	if view == nil || view["phase"] != "converging_on_rooted_owner" || a == nil || a["capability"] != "move_body" {
		t.Fatalf("want a move to the rooted owner: proximity=%+v action=%+v", view, a)
	}
	g, _ := view["goal"].(map[string]any)
	if x, _ := g["x"].(float64); x < 25 {
		t.Fatalf("want the goal beside the owner at (30,10): %+v", g)
	}
}

// Review 853: the tank repositioning mid-fight does not stop the followers'
// damage. With the owner moving while he tanks an enemy in melee (not one
// seen running in), the follower keeps attacking.
func TestFollowerKeepsAttackingWhileTheOwnerRepositionsInMelee(t *testing.T) {
	p, o := proximitySetup(t)
	o.Party.Group.LeaderGuid = 3
	o.Navigation.OwnerGuid = 3
	owner := o.Players["3"]
	owner.X, owner.Y, owner.Z = 14, 10, 10
	owner.MovementKnown, owner.Moving = true, true
	npc := o.Targets[fallbackGUID(fallbackNPC)]
	npc.X, npc.Y, npc.Z = 16, 10, 10
	npc.Engaged = true
	npc.AttackObservation = &actionsv1.EncounterAttackObservation{TargetKnown: true, TargetGuid: 3, VictimKnown: true, VictimGuid: 3}
	attacked := false
	for i := 0; i < 6 && !attacked; i++ {
		out := p.decide(observeSparseEncounter(t, p, o)).Output
		view, _ := out["proximity"].(map[string]any)
		if view != nil && view["phase"] == "holding_for_pull" {
			t.Fatalf("a fight in melee is not a pull to hold for: %+v", view)
		}
		if a, _ := out["action"].(map[string]any); a != nil && a["targetGuid"] == fallbackGUID(fallbackNPC) {
			attacked = true
		}
	}
	if !attacked {
		t.Fatal("want the follower attacking the enemy its owner tanks")
	}
}
