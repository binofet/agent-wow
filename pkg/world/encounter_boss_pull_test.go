package world

import (
	"context"
	"os"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Illyanna and Ferra in Dire Maul West needed an operator script: sheep the
// add, wait for it to land, then engage the boss. The leader's
// boss_pull plan does that in Lua: it orders the control by party message,
// waits for the observed aura, then gives the forced engage order.
func TestBossPullOrdersControlThenEngages(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 11488
	boss.X, boss.Y = o.Players["4"].X+25, o.Players["4"].Y
	add := proto.Clone(boss).(*actionsv1.EncounterCreature)
	add.Entry, add.Y = 14308, boss.Y+3
	addGUID := fallbackGUID(fallbackNPC + 1)
	o.Targets[addGUID] = add
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "boss_pull", "id": "bp", "entry": 11488,
		"control": map[string]any{"entry": 14308, "technique": "polymorph"}})
	d := p.decide(observeSparseEncounter(t, p, o))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "send_party_message" || a["body"] != "cc|bp|"+addGUID+"|polymorph" {
		t.Fatalf("want the control order first: %+v", d.Output)
	}
	settleSignal(t, p, d, behavior.ActionConfirmed)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if planOf(t, out)["phase"] != "waiting_for_control" {
		t.Fatalf("engaged before the control landed: %+v", out)
	}
	o.ProtectedAuras = []*actionsv1.ProtectedTarget{{TargetGuid: fallbackNPC + 1, CasterGuid: 17, Capability: "polymorph"}}
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if e, _ := out["engageIntent"].(map[string]any); e == nil || e["id"] != "bp" || e["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("want the boss engaged by the plan: %+v", out)
	}
}

// A follower whose class has the ordered technique takes the leader's order as
// an explicit control request; the leader's done message withdraws it.
func TestFollowerTakesTheLeadersControlOrder(t *testing.T) {
	// A priest hears the same order and does not walk at the add.
	priest, heard := newFallbackPolicyTest(t, ""), waitTaskObservation()
	heard.Players["4"].ClassKnown, heard.Players["4"].ClassId = true, 5
	heard.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "cc|bp|" + fallbackGUID(fallbackNPC) + "|polymorph"}}
	withFields(heard)
	if c, _ := priest.decide(observeSparseEncounter(t, priest, heard)).Output["controlStatus"].(map[string]any); c != nil && c["requestId"] == "sig:bp" {
		t.Fatalf("a class without the technique took the order: %+v", c)
	}
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	obs.Players["4"].ClassKnown, obs.Players["4"].ClassId = true, 8
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "cc|bp|" + fallbackGUID(fallbackNPC) + "|polymorph"}}
	withFields(obs)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	c, _ := out["controlStatus"].(map[string]any)
	if c == nil || c["requestId"] != "sig:bp" || c["technique"] != "polymorph" || c["targetGuid"] != fallbackGUID(fallbackNPC) {
		t.Fatalf("the control order was not taken: %+v", out)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "done|bp"})
	withFields(obs)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if c, _ := out["controlStatus"].(map[string]any); c != nil && c["requestId"] == "sig:bp" {
		t.Fatalf("the control order outlived the leader's done: %+v", out)
	}
}

// Live, a boss pull on a patroller ended unengaged and left the tank chasing
// it across the instance. Cancelling the plan withdraws its engage order.
func TestBossPullCancelWithdrawsItsEngage(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 11488
	boss.X, boss.Y = o.Players["4"].X+25, o.Players["4"].Y
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "boss_pull", "id": "bp", "entry": 11488})
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if e, _ := out["engageIntent"].(map[string]any); e == nil || e["active"] != true {
		t.Fatalf("want the boss engaged: %+v", out)
	}
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "bp"})
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	if e, _ := out["engageIntent"].(map[string]any); e != nil && e["active"] == true {
		t.Fatalf("the engage order outlived the cancelled plan: %+v", e)
	}
}

// A forced pull walks the tank to its target; the target's own pack must not
// make that approach impossible, while every other pack keeps its region.
// DMW 16 Dec 00:38: the packmates stood 12-20 yd from the target with 21-22 yd
// clearances (Go's navmesh replay), and the approach was refused.
func TestForcedPullReleasesOnlyTheTargetsOwnPackFromClearance(t *testing.T) {
	module, err := os.ReadFile("../../behaviors/movement-points.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := `local points=(function()
` + string(module) + `
end)()
return {on_event=function()return true end,
decide=function()
    -- Boundaries (Grommash, 896): 22.5 yd flat and 5.5 yd of height are kept;
    -- a near creature whose small region does not reach the melee ring is kept.
    local obs={targets={boss={x=0,y=0,z=0},mate={x=10,y=5,z=0},mate18={x=18,y=0,z=1},mate20={x=0,y=-20,z=-2},
      other={x=40,y=0,z=0},above={x=0,y=0,z=20},aboveNear={x=12,y=0,z=30},
      flat225={x=22.5,y=0,z=0},up55={x=10,y=0,z=5.5},up45={x=10,y=0,z=4.5},small={x=15,y=0,z=0}}}
    return {kept=points.release_pull_pack({boss=19,mate=19,mate18=22,mate20=21,other=19,above=19,aboveNear=22,
      flat225=22,up55=22,up45=22,small=8},obs,"boss")}
end,
export_state=function()return {version=1,data={}} end,import_state=function()return true end}`
	h, err := behavior.NewSession(context.Background(), fallbackSession, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	p := &fallbackPolicyTest{t: t, host: h}
	kept, _ := p.decide(observeSparseEncounter(t, p, leaderPlanObservation())).Output["kept"].(map[string]any)
	if len(kept) != 6 || kept["other"] != float64(19) || kept["above"] != float64(19) || kept["aboveNear"] != float64(22) ||
		kept["flat225"] != float64(22) || kept["up55"] != float64(22) || kept["small"] != float64(8) {
		t.Fatalf("want the boss and its mate released and the others kept: %+v", kept)
	}
}

// A leader who dies in the boss fight and is resurrected in place must not
// walk back at the boss on the old forced order.
func TestBossPullEndsItsEngageWhenTheLeaderDies(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 11488
	boss.X = o.Players["4"].X + 25
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "boss_pull", "id": "bp", "entry": 11488})
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["4"].Alive = proto.Bool(false)
	p.decide(observeSparseEncounter(t, p, o))
	o.Players["4"].Alive = proto.Bool(true)
	out := p.decide(observeSparseEncounter(t, p, o)).Output
	if e, _ := out["engageIntent"].(map[string]any); e != nil && e["active"] == true {
		t.Fatalf("the engage order outlived the leader's death: %+v", e)
	}
}
