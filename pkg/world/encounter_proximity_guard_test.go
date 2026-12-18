package world

import (
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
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

// The rogue was already 0.23 yd from a stationary owner. A formation refresh
// moved it 4 yd into a patrol lane. The proximity escape put it back at the
// same safe spot, where the next refresh started the cycle again.
func TestIdleFollowerChecksTheActualSlot(t *testing.T) {
	for _, mode := range []string{
		"patrol", "direct", "known dead", "visit", "away", "leader moved", "already exposed", "other floor", "still safe",
		"moving leader", "owner revision mismatch", "no written pose", "combat", "motion unknown", "task", "full observations",
		"reload", "restored visit one", "restored fresh danger",
		"moving follow", "second patrol", "unknown destination", "other destination", "other motion", "movement owner", "moving far",
	} {
		t.Run(mode, func(t *testing.T) {
			p, o := stationaryBuffPolicy(t), leaderPlanObservation()
			me, owner := o.Players["4"], o.Players["3"]
			o.Party.Group.LeaderGuid = 3
			me.ClassKnown, me.ClassId = true, 4
			me.PositionEstimated, me.WrittenPositionRevision = true, 201
			me.CombatKnown, owner.CombatKnown = true, true
			me.GroundRunSpeed = proto.Float32(7)
			me.Y = 10.23
			owner.X, owner.Orientation, owner.PositionRevision = 10, 6.0177164, 27
			o.Navigation.GroundNavigationConfigured = true
			o.Navigation.FollowFormationSupported = true
			o.Navigation.FollowRevision = 1
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.X, npc.Y = 10, 73
			var second *actionsv1.EncounterCreature
			if mode == "second patrol" {
				second = proto.Clone(npc).(*actionsv1.EncounterCreature)
				second.Guid = fallbackNPC + 1
				o.Targets[fallbackGUID(fallbackNPC+1)] = second
			}
			now := 1000
			staleOwner := false
			if mode == "full observations" {
				o.Navigation.FollowRevision = 0
			}
			tick := func() map[string]any {
				now += 500
				o.Navigation.FollowOwner = proto.Clone(owner).(*actionsv1.EncounterPlayer)
				if staleOwner {
					o.Navigation.FollowOwner.PositionRevision++
				}
				o.WorldObservationRevision++
				return stationaryBuffDecision(t, p, o, mode != "full observations", now).Output
			}
			tick()
			npc.Y = 61
			if second != nil {
				second.Y = 61
			}
			if mode == "direct" {
				npc.Y = 73
			}
			out := tick()
			slot, _ := out["followFormation"].(map[string]any)
			if slot == nil || slot["phase"] != "following_formation" || slot["hold"] != false {
				t.Fatalf("normal follow unavailable: %v, proximity %v, phase %v", slot, out["proximity"], out["phase"])
			}
			npc.Y = 45
			if mode == "direct" {
				npc.Y = 36
			}
			if mode == "other floor" {
				npc.Z = 35
			}
			if mode == "still safe" {
				npc.Y = 50
			}
			if mode == "already exposed" {
				me.X = float32(slot["x"].(float64))
				me.Y = float32(slot["y"].(float64))
				me.PositionRevision++
				out = tick()
				a, _ := out["action"].(map[string]any)
				if a["capability"] != "move_body" || out["followFormation"] != nil {
					t.Fatalf("lost defensive step: %v, %v", a, out["proximity"])
				}
				return
			}
			if mode != "other floor" && mode != "still safe" {
				for i := 0; i < 4; i++ {
					out = tick()
					f, _ := out["followFormation"].(map[string]any)
					v, _ := out["proximity"].(map[string]any)
					kind := "patrol_path"
					if mode == "direct" {
						kind = "aggro"
					}
					if out["action"] != nil || f["hold"] != true || f["phase"] != "within_follow_distance" || f["x"] != float64(owner.X) || f["y"] != float64(owner.Y) ||
						v["phase"] != "unsafe_follow_slot" || v["kind"] != kind || v["sourceGuid"] != fallbackGUID(fallbackNPC) {
						t.Fatalf("unsafe formation refresh: %v, proximity %v, action %v", f, v, out["action"])
					}
				}
			}
			switch mode {
			case "moving follow", "second patrol", "unknown destination", "other destination", "other motion", "movement owner", "moving far":
				// A native formation start can cross the prior hold. The
				// next two moving samples were still 0.23 yd from the owner.
				nav := o.Navigation
				nav.Phase, nav.GoalKnown = "following_formation", true
				nav.GoalX = float32(slot["x"].(float64))
				nav.GoalY = float32(slot["y"].(float64))
				nav.GoalZ = float32(slot["z"].(float64))
				me.Moving = true
				blocker := npc
				switch mode {
				case "second patrol":
					npc.Alive = proto.Bool(false)
					second.Y = 45
					blocker = second
				case "unknown destination":
					nav.GoalKnown = false
				case "other destination":
					nav.GoalZ++
				case "other motion":
					nav.Phase = "body_input_written"
				case "movement owner":
					nav.MovementOwner.Active = true
				case "moving far":
					me.X = 1
				}
				for range 2 {
					me.WrittenPositionRevision++
					out = tick()
					f, _ := out["followFormation"].(map[string]any)
					v, _ := out["proximity"].(map[string]any)
					if mode != "moving follow" && mode != "second patrol" {
						if v["phase"] == "unsafe_follow_slot" {
							t.Fatalf("interrupted unrelated movement: %v", v)
						}
						return
					}
					if f["hold"] != true || f["phase"] != "within_follow_distance" || v["sourceGuid"] != fallbackGUID(blocker.Guid) || v["phase"] != "unsafe_follow_slot" || out["action"] != nil {
						t.Fatalf("reopened unsafe moving slot: %v, proximity %v", f, v)
					}
				}
				// No sticky hold. Re-enter even while moving after a fresh death.
				blocker.Alive = proto.Bool(false)
			case "direct", "patrol", "full observations":
				return
			case "reload", "restored visit one", "restored fresh danger":
				// A new world session can start its visit counter at one
				// again. A same-session reload must keep witnessed lanes.
				source := formationPolicySource(t)
				if mode == "reload" {
					if _, err := p.host.Reload(t.Context(), source+"\n-- refresh", p.host.Status().Revision); err != nil {
						t.Fatal(err)
					}
				} else {
					old, err := p.host.State(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					o.SessionId = "second"
					h, err := behavior.NewSessionWithOptions(t.Context(), o.SessionId, source, behavior.SessionOptions{
						Restore: &behavior.SessionRestore{Checkpoint: old.Checkpoint, FromSessionID: fallbackSession},
					})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(h.Close)
					p = &fallbackPolicyTest{t: t, host: h}
				}
				if mode == "restored fresh danger" {
					npc.Y = 36
				} else {
					delete(o.Targets, fallbackGUID(fallbackNPC))
				}
				tick()
				if mode != "restored visit one" {
					out = tick()
					v, _ := out["proximity"].(map[string]any)
					f, _ := out["followFormation"].(map[string]any)
					want := "patrol_path"
					if mode == "restored fresh danger" {
						want = "aggro"
					}
					if v["kind"] != want || f["hold"] != true {
						t.Fatalf("lost %s across %s: %v %v", want, mode, v, f)
					}
					return
				}
			case "known dead":
				npc.Alive = proto.Bool(false)
			case "visit":
				o.VisitId++
				out = tick()
				f, _ := out["followFormation"].(map[string]any)
				if f["phase"] != "formation_reaction_delay" || f["visitId"] != "2" {
					t.Fatalf("old hold crossed visit: %v", f)
				}
			case "moving leader", "owner revision mismatch", "no written pose", "combat", "motion unknown", "task":
				switch mode {
				case "moving leader":
					owner.Moving = true
				case "owner revision mismatch":
					staleOwner = true
				case "no written pose":
					me.WrittenPositionRevision = 0
				case "combat":
					me.InCombat = true
				case "motion unknown":
					o.Navigation.MotionUnconfirmed = true
				case "task":
					waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "stay"})
				}
				out = tick()
				v, _ := out["proximity"].(map[string]any)
				if v["phase"] == "unsafe_follow_slot" {
					t.Fatalf("retained idle hold with %s: %v", mode, v)
				}
				if mode == "task" {
					task, _ := out["task"].(map[string]any)
					if out["followFormation"] != nil || task["id"] != "stay" {
						t.Fatalf("task lost to formation: %v, %v", task, out["followFormation"])
					}
				}
				return
			case "away":
				me.X = 1
				me.PositionRevision++
			case "leader moved":
				owner.Y = 3
				owner.PositionRevision++
			}
			out = tick()
			f, _ := out["followFormation"].(map[string]any)
			if f["phase"] != "following_formation" || f["hold"] != false || out["action"] != nil {
				t.Fatalf("follow did not resume: %v, %v, action %v", f, out["proximity"], out["action"])
			}
		})
	}
}
