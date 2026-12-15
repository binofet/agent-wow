package world

import "testing"

// Joel, DMW 15 Dec 16:17: with no plan running, Ironbark Protectors walked
// into the standing party and killed three. Every body now checks each
// decision whether an observed patrol is about to reach it.

func patrolEvadeSetup(t *testing.T) (*fallbackPolicyTest, map[string]any) {
	t.Helper()
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	var out map[string]any
	for _, y := range []float32{40, 30, 20} {
		c.X, c.Y = 30, y
		out = p.decide(observeSparseEncounter(t, p, o)).Output
		if task := taskStatus(t, out); task != nil && task["kind"] == "go_to" {
			return p, task
		}
	}
	return p, nil
}

// A leader with no plan, standing in the patrol's path as it approaches,
// steps out of the path away from it.
func TestLeaderWithoutAPlanStepsOutOfAnApproachingPatrolsPath(t *testing.T) {
	_, task := patrolEvadeSetup(t)
	if task == nil {
		t.Fatal("want a move out of the approaching patrol's path")
	}
	d, _ := task["destination"].(map[string]any)
	if x, _ := d["x"].(float64); x > 0 {
		t.Fatalf("want a destination west of the start (10,10), away from the path at x=30: %+v", task)
	}
}

// A follower regroups on the tank instead.
func TestFollowerRegroupsOnTheTankWhenAPatrolApproaches(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	o.Party.Group.LeaderGuid = 3
	o.Players["3"].X, o.Players["3"].Y = -15, 10
	o.Targets[fallbackGUID(fallbackNPC)].X = 110
	c := addPatrol(o, 30, 70)
	walkPatrol(t, p, o, c, 30, patrolLoop()...)
	var task map[string]any
	for _, y := range []float32{40, 30, 20} {
		c.X, c.Y = 30, y
		if task = taskStatus(t, p.decide(observeSparseEncounter(t, p, o)).Output); task != nil && task["kind"] == "go_to" {
			break
		}
	}
	d, _ := task["destination"].(map[string]any)
	if task == nil || d["x"] != float64(-15) || d["y"] != float64(10) {
		t.Fatalf("want the follower sent to the tank at (-15,10): %+v", task)
	}
}
