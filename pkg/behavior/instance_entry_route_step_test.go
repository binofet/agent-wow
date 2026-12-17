package behavior

import (
	"context"
	"testing"
)

// Gazlowe's DMW deep dive (15 Dec, defect 9: 63 route_waypoints_malformed):
// route_leg refused any rise over 1 yd between waypoints while it accepted
// drops up to 1.6 yd. A rise up to 1.6 yd is accepted on a slope of at most
// 50 degrees (rise <= 1.19 x run); a vertical lip is still refused (886 review).
func TestRouteLegAcceptsGoValidatedRises(t *testing.T) {
	const body = `
    local e=encounter_instance_entry
    local rise,run=input.rise,input.run
    local pts={{x=0,y=0,z=0},{x=run,y=0,z=rise},{x=run+1,y=0,z=rise}}
    local r={sessionId="s",selfGuid="1",mapId=429,visitId="9",serverPositionRevision="5",
        start={known=true,mapKnown=true,mapId=429,revision="12",x=0,y=0,z=0},
        endpoint={known=true,mapKnown=true,mapId=429,x=run+1,y=0,z=rise},
        plannedPoints=pts,pointCount=#pts,pathLength=math.sqrt(run*run+rise*rise)+1,guidanceStatus="complete_corridor"}
    local leg,why=e.route_leg({kind="clear_area",sessionId="s",selfGuid="1",visitId="9",mapId=429},{expectedPositionRevision="12"},r,true)
    return {ok=leg~=nil,why=why}
`
	for _, c := range []struct {
		run, rise float64
		ok        bool
	}{
		{1.0, 1.0, true}, {0.1, 1.0, true}, // up to 1 yd, any slope
		{0.06, 1.116, true}, {0.06, 1.2, true}, // the DMW hollow rim the tank walked, up to 1.2 yd at any slope
		{0.06, 1.25, false},
		{1.3, 1.5, true}, {1.25, 1.48, true}, // 50 degrees or less, within the 2 yd waypoint spacing (3D)
		{2.0, 1.5, false},                    // over the 2 yd spacing, as before
		{0.2, 1.5, false}, {0.1, 1.5, false}, // a vertical lip, e.g. (124.1,363.2) to (124.2,363.2)
		{1.1, 1.65, false}, // over 1.6 yd
	} {
		decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"run": c.run, "rise": c.rise})
		if err != nil || decision.Output["ok"] != c.ok {
			t.Fatalf("run %.1f rise %.1f: output %v, error %v", c.run, c.rise, decision.Output, err)
		}
	}
}

// Replay of the tank's live plan_route_leg reply (DMW 16 Dec, seq 15789):
// points 69-74 cross the hollow's rim, a 1.116 yd rise over 0.06 yd that
// the tank's body walked. Every clear_area plan ended
// route_waypoints_malformed at gather on it.
func TestRouteLegAcceptsTheHollowRimTheTankWalked(t *testing.T) {
	const body = `
    local e=encounter_instance_entry
    local pts={{x=-1.623,y=783.513,z=-33.062},{x=-1.507,y=783.479,z=-33.062},{x=-1.449,y=783.462,z=-33.062},
        {x=-1.391,y=783.445,z=-31.946},{x=-0.928,y=783.308,z=-31.849},{x=0,y=783.034,z=-31.653}}
    local len=0
    for i=2,#pts do local a,b=pts[i-1],pts[i];len=len+math.sqrt((b.x-a.x)^2+(b.y-a.y)^2+(b.z-a.z)^2) end
    local r={sessionId="s",selfGuid="1",mapId=429,visitId="9",serverPositionRevision="5",
        start={known=true,mapKnown=true,mapId=429,revision="12",x=pts[1].x,y=pts[1].y,z=pts[1].z},
        endpoint={known=true,mapKnown=true,mapId=429,x=pts[#pts].x,y=pts[#pts].y,z=pts[#pts].z},
        plannedPoints=pts,pointCount=#pts,pathLength=len,guidanceStatus="complete_corridor"}
    local leg,why=e.route_leg({kind="clear_area",sessionId="s",selfGuid="1",visitId="9",mapId=429},{expectedPositionRevision="12"},r,true)
    return {ok=leg~=nil,why=why}
`
	decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{})
	if err != nil || decision.Output["ok"] != true {
		t.Fatalf("output %v, error %v", decision.Output, err)
	}
}
