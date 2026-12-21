package world

import (
	"os"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func TestWalkableStepHostileHeight(t *testing.T) {
	// Dire Maul West, 19 Dec: the first candidate and a hostile under
	// the walkway. The hostile was just 12.87 yards away on the map.
	module, err := os.ReadFile("../../behaviors/movement-points.lua")
	if err != nil {
		t.Fatal(err)
	}
	type point struct{ x, y, z float32 }
	ramp := point{27.83347, 535.6448, 28.60217}
	next := point{27.847046, 528.94556, 28.83818}
	below := point{25.337002, 548.27423, -23.305277}
	for _, tc := range []struct {
		name     string
		from, to point
		enemies  []point
		shiftY   float32
		step     bool
	}{
		{"ramp", ramp, next, []point{below}, 0, true},
		{"same floor", ramp, next, []point{{below.x, below.y, ramp.z}}, 0, false},
		// The sparse observation omits zero coordinates.
		{"missing hostile height", ramp, next, []point{{below.x, below.y, 0}}, 0, false},
		{"missing body height", point{ramp.x, ramp.y, 0}, point{next.x, next.y, 0}, []point{below}, 0, false},
		{"second threat", ramp, next, []point{below, next}, 0, false},
		// Level 59 vs 60 has a 20.5 yard clearance including body margin.
		// Both ends are clear. The closest point is between 2-yard samples.
		{"grazing interior", point{10, 10, 10}, point{40, 10, 10}, []point{{25, 30.49, 10}}, 0, false},
		{"clear interior", point{10, 10, 10}, point{40, 10, 10}, []point{{25, 30.51, 10}}, 0, true},
		{"shifted origin", point{10, 10, 10}, point{38, 10, 10}, []point{{10, 32, 10}}, 3, false},
		{"sloped interior", point{10, 10, 30}, point{40, 10, 33}, []point{{22.961, 10, 51.89}}, 0, false},
		{"descending into reach", point{10, 10, 33}, point{18, 10, 30}, []point{{18, 10, 10}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newFallbackPolicyTest(t, "local encounter_movement_points=(function()\n"+string(module)+"\nend)()\n")
			o := leaderPlanObservation()
			delete(o.Targets, fallbackGUID(fallbackNPC))
			self := o.Players["4"]
			self.GroundRunSpeed = proto.Float32(7)
			self.X, self.Y, self.Z = tc.from.x, tc.from.y, tc.from.z
			for i, enemy := range tc.enemies {
				guid := uint64(0xf130002cca000777) + uint64(i)
				addFallbackTarget(o, guid, 0, 1000)
				c := o.Targets[fallbackGUID(guid)]
				c.X, c.Y, c.Z = enemy.x, enemy.y, enemy.z
				c.FactionTemplateHostileToSelf = proto.Bool(true)
				c.LevelKnown, c.Level = true, proto.Uint32(59)
			}
			p.decide(observeSparseEncounter(t, p, o))
			waitTaskCommand(t, p, map[string]any{"task": "regain_floor", "id": "height", "walkable": map[string]any{"radius": 30}})
			d := p.decide(observeSparseEncounter(t, p, o))
			if a, _ := d.Output["action"].(map[string]any); a["capability"] != "walkable_points" {
				t.Fatalf("want walkable_points, got %v", a)
			}
			pt := map[string]any{"x": float64(tc.to.x), "y": float64(tc.to.y), "z": float64(tc.to.z)}
			settleFlightpointDecision(t, p, d, behavior.ActionConfirmed, map[string]any{"points": []any{pt}})
			self.Y += tc.shiftY
			for range 3 {
				d = p.decide(observeSparseEncounter(t, p, o))
				if d.Output["action"] != nil || taskStatus(t, d.Output)["phase"] == "complete" {
					break
				}
			}
			a, _ := d.Output["action"].(map[string]any)
			task := taskStatus(t, d.Output)
			if tc.step {
				if a["capability"] != "move_body" {
					t.Fatalf("want a step, got %v %v", a, task)
				}
			} else if task["phase"] != "complete" || task["reason"] != "no_safe_walkable_point" || task["steps"] != float64(0) {
				// Ordinary formation movement may resume on the completion tick.
				t.Fatalf("want blocked step, got %v %v", a, task)
			}
		})
	}
}
