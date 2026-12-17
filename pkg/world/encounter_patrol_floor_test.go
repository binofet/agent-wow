package world

import (
	"context"
	"testing"
)

// Both the leader's advance and a follower's proximity check use patrol_path_at.
// A short walked span must retain the margin when the server has already
// shown the longer patrol route. An absent pose cannot clear the old lane.
func TestPatrolZoneUsesWitnessedFloorAndRoute(t *testing.T) {
	host := urgencyModule(t, "encounter-tasks.lua", `
        local input=frame.input
        local row={samples={{x=0,y=0,z=10},{x=5,y=0,z=10},{x=10,y=0,z=10}},
            route={packets=input.packets,samples={{x=70,y=0,z=10}}}}
        local book={mapId=429,visitId="1",creatures={["7"]=row}}
        assert(module.import_state({version=1,data={retired={},patrols=book}}))
        local npc={present=true,alive=true,aliveKnown=true,positionKnown=not input.missing,
            mapKnown=true,mapId=429,x=input.x,y=0,z=10}
        local obs={mapId=429,visitId="1",targets={["7"]=npc}}
        local g=module.patrol_path_at(obs,{x=10,y=input.y,z=input.z},60)
        return {blocked=g=="7"}`)
	for _, tc := range []struct {
		name             string
		packets, x, y, z int
		missing, blocked bool
	}{
		{"one spline is a wanderer", 1, 10, 29, 10, false, false},
		{"confirmed patrol retains its margin", 2, 10, 29, 10, false, true},
		{"other floor", 2, 10, 0, 30, false, false},
		{"witnessed far away", 2, 90, 0, 10, false, false},
		{"no witnessed pose", 2, 90, 0, 10, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := host.Decide(context.Background(), map[string]any{"packets": tc.packets, "x": tc.x, "y": tc.y, "z": tc.z, "missing": tc.missing})
			if err != nil {
				t.Fatal(err)
			}
			if d.Output["blocked"] != tc.blocked {
				t.Fatalf("want blocked=%v, got %v", tc.blocked, d.Output)
			}
		})
	}
}
