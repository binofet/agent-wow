package world

import (
	"encoding/json"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// At the public 256-point limit and on a shortened walk, check through
// the selected sample. An earlier point can be within .05 yd of it.
func TestLeaderPlanWatchesWholeAdvanceRoute(t *testing.T) {
	for _, through := range []int{256, 201} {
		t.Run(fallbackGUID(uint64(through)), func(t *testing.T) {
			p, o, d := advancePlan(t, 220, nil)
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
			d = tick()
			points := make([][3]float32, 256)
			for i := range points {
				points[i] = [3]float32{10 + float32(i)*100/float32(through-1), 10, 10}
			}
			points[through-2][0] = 109.975
			r := rangedLegReply(o, points)
			r["goalReached"], r["guidanceStatus"] = false, "partial_corridor"
			rangedReadReceipt(t, p, d, r, behavior.ActionConfirmed)
			if pl := planOf(t, tick().Output); pl["phase"] != "advancing_anchor" || pl["advanceTo"].(map[string]any)["x"] != 110. {
				t.Fatal("wrong endpoint", pl["phase"], pl["advanceTo"])
			}
			// The new level-60 mob's 31 yd clearance includes x=110,
			// but neither x=109.975 nor anything earlier.
			checkAdvanceTail(t, p, o, tick, rangedRouteSource(t, ""), through, [3]float32{30, 10, 10}, [3]float32{140.99, 10, 10})
		})
	}
}

func checkAdvanceTail(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, tick func() behavior.Decision, src string, through int, mid, hazard [3]float32) {
	t.Helper()
	if _, err := p.host.Reload(t.Context(), src+"\n-- mid-advance", p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	st, err := p.host.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tasks := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
	plan := tasks["plan"].(map[string]any)
	route := plan["advanceRoute"].([]any)
	child := plan["child"]
	wire, err := json.Marshal(st.Checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	points, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("retained %d points, route %d bytes, checkpoint %d bytes", len(route), len(points), len(wire))
	self := o.Players["4"]
	self.X, self.Y, self.Z = mid[0], mid[1], mid[2]
	self.PositionRevision++
	self.WrittenPositionRevision++
	d := tick()
	if a, _ := d.Output["action"].(map[string]any); a["capability"] != "instance_entry_status" {
		t.Fatal("walk not active", a)
	}
	rangedReadReceipt(t, p, d, rangedStatusReply(o), behavior.ActionConfirmed)
	// First seen after selection and after the walk has started.
	const newcomer = uint64(0xf130002c37000009)
	addFallbackTarget(o, newcomer, 0, 1000)
	n := o.Targets[fallbackGUID(newcomer)]
	n.X, n.Y, n.Z = hazard[0], hazard[1], hazard[2]
	n.FactionTemplateHostileToSelf = proto.Bool(true)
	n.LevelKnown, n.Level = true, proto.Uint32(60)
	started := time.Now()
	out := tick().Output
	t.Logf("late hazard decision including observation %s", time.Since(started))
	pl := planOf(t, out)
	if !planHistoryHas(pl, "advance_blocked_mid_walk", "") || !planHistoryHas(pl, "advance_stopped_mid_walk", "") || pl["advanceTo"] != nil {
		t.Fatalf("missed tail hazard, watched %d/%d points, phase %v", len(route), through, pl["phase"])
	}
	if len(route) != through {
		t.Fatalf("watched %d points, want %d", len(route), through)
	}
	st, err = p.host.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	last := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)["last"].(map[string]any)
	if last["id"] != child || last["reason"] != "canceled" {
		t.Fatal("wrong child result", last["id"], last["reason"])
	}
	if a, _ := out["action"].(map[string]any); a["capability"] == "travel_to" {
		t.Fatal("continued into new blocker", a)
	}
}

// c1512 had 33 targets and 293 remembered samples across ten patrols.
// Exercise selection and the next observation at the 256-point limit.
// Only the route's middle bend can be close to the unseen patrol.
func TestLeaderPlanFullAdvanceWithPatrolHistory(t *testing.T) {
	for _, tc := range []string{"clear until a late blocker", "sample beside bend"} {
		t.Run(tc, func(t *testing.T) {
			o := leaderPlanObservation()
			o.Players["3"].X = 12
			o.Targets[fallbackGUID(fallbackNPC)].X = 220
			for i := 0; i < 32; i++ {
				g := fallbackNPC + uint64(100+i)
				addFallbackTarget(o, g, 0, 1000)
				n := o.Targets[fallbackGUID(g)]
				n.X, n.Y, n.Z = 100+float32(i), 170, 10
				n.FactionTemplateHostileToSelf = proto.Bool(true)
			}
			seed := newRangedRoutePolicy(t, "")
			seed.decide(observeSparseEncounter(t, seed, o))
			st, err := seed.host.State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tasks := st.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			rows := map[string]any{}
			for i := 0; i < 10; i++ {
				samples := make([]any, 29)
				if i < 3 {
					samples = append(samples, nil)
				}
				for j := range samples {
					samples[j] = map[string]any{"x": float64(5 * j), "y": float64(120 + i*5), "z": 10.}
				}
				if i == 0 && tc == "sample beside bend" {
					samples[20] = map[string]any{"x": 37.5, "y": 76., "z": 10.}
				}
				rows[fallbackGUID(fallbackNPC+uint64(200+i))] = map[string]any{"level": 60., "samples": samples}
			}
			tasks["patrols"].(map[string]any)["creatures"] = rows
			src := rangedRouteSource(t, "")
			host, err := behavior.NewSessionWithOptions(t.Context(), fallbackSession, src, behavior.SessionOptions{
				ExecutionLimit: raceBudgetFactor * behavior.DefaultSessionExecutionLimit,
				Restore:        &behavior.SessionRestore{Checkpoint: st.Checkpoint, FromSessionID: fallbackSession},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(host.Close)
			p := &fallbackPolicyTest{t: t, host: host}
			tick := func() behavior.Decision { return p.decide(observeSparseEncounter(t, p, o)) }
			tick()
			waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "busy", "spellId": 3018, "areaYards": 20, "maxAdvances": 2})
			rangedReadReceipt(t, p, tick(), rangedStatusReply(o), behavior.ActionConfirmed)
			points := make([][3]float32, 256)
			for i := range points {
				f := float32(i) / 255
				points[i] = [3]float32{10 + 55*f, 10 + 68*min(f, 1-f), 10}
			}
			r := rangedLegReply(o, points)
			r["goalReached"], r["guidanceStatus"] = false, "partial_corridor"
			rangedReadReceipt(t, p, tick(), r, behavior.ActionConfirmed)
			pl := planOf(t, tick().Output)
			q, _ := pl["advanceTo"].(map[string]any)
			if pl["phase"] != "advancing_anchor" || q == nil || len(pl["patrols"].([]any)) != 10 {
				t.Fatal("missing patrol history or advance", pl["phase"])
			}
			if tc == "sample beside bend" {
				if q["x"].(float64) >= 37.5 || q["y"].(float64) < 40 {
					t.Fatal("missed patrol on inside bend", q)
				}
				return
			}
			checkAdvanceTail(t, p, o, tick, src, 256, points[64], [3]float32{95.9, 10, 10})
		})
	}
}
