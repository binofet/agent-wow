package behavior

import (
	"context"
	"testing"
)

// Gazlowe's DMW deep dive (15 Dec, defect 9: 63 route_waypoints_malformed):
// Go's own validated routes include a 1.5 yd rise between waypoints, at
// (124.2, 363.2), but route_leg refused any rise over 1 yd while it accepted
// drops up to 1.6 yd. A rise is accepted to the same 1.6 yd bound.
func TestRouteLegAcceptsGoValidatedRises(t *testing.T) {
	const body = `
    local e=encounter_instance_entry
    local rise=input.rise
    local pts={{x=0,y=0,z=0},{x=1,y=0,z=rise},{x=2,y=0,z=rise}}
    local r={sessionId="s",selfGuid="1",mapId=429,visitId="9",serverPositionRevision="5",
        start={known=true,mapKnown=true,mapId=429,revision="12",x=0,y=0,z=0},
        endpoint={known=true,mapKnown=true,mapId=429,x=2,y=0,z=rise},
        plannedPoints=pts,pointCount=#pts,pathLength=math.sqrt(1+rise*rise)+1,guidanceStatus="complete_corridor"}
    local leg,why=e.route_leg({kind="clear_area",sessionId="s",selfGuid="1",visitId="9",mapId=429},{expectedPositionRevision="12"},r,true)
    return {ok=leg~=nil,why=why}
`
	for _, c := range []struct {
		rise float64
		ok   bool
	}{{1.0, true}, {1.5, true}, {1.6, true}, {2.0, false}} {
		decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"rise": c.rise})
		if err != nil || decision.Output["ok"] != c.ok {
			t.Fatalf("rise %.1f: output %v, error %v", c.rise, decision.Output, err)
		}
	}
}
