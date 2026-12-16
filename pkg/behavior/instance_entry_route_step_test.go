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
		{1.3, 1.5, true}, {1.25, 1.48, true}, // 50 degrees or less, within the 2 yd waypoint spacing (3D)
		{2.0, 1.5, false},                      // over the 2 yd spacing, as before
		{0.2, 1.5, false}, {0.1, 1.5, false}, // a vertical lip, e.g. (124.1,363.2) to (124.2,363.2)
		{1.1, 1.65, false},                     // over 1.6 yd
	} {
		decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"run": c.run, "rise": c.rise})
		if err != nil || decision.Output["ok"] != c.ok {
			t.Fatalf("run %.1f rise %.1f: output %v, error %v", c.run, c.rise, decision.Output, err)
		}
	}
}
