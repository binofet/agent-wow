package world

import (
	"fmt"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Illyanna and Ferra in Dire Maul West needed an operator script: sheep the
// add, wait for it to land, then engage the boss and walk at her. The leader's
// boss_pull plan does that in Lua: it orders the control by party message,
// waits for the observed aura, then engages and walks.
func TestBossPullOrdersControlThenEngagesAndWalks(t *testing.T) {
	p, o := newRangedRoutePolicy(t, ""), leaderPlanObservation()
	boss := o.Targets[fallbackGUID(fallbackNPC)]
	boss.Entry = 11488
	boss.X, boss.Y = o.Players["4"].X+25, o.Players["4"].Y
	add := proto.Clone(boss).(*actionsv1.EncounterCreature)
	add.Entry, add.Y = 14308, boss.Y+3
	addGUID := fallbackGUID(fallbackNPC + 1)
	o.Targets[addGUID] = add
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "boss_pull", "id": "bp", "entry": 11488, "stopYards": 5,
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
	out = p.decide(observeSparseEncounter(t, p, o)).Output
	task, _ := out["task"].(map[string]any)
	if task == nil || task["kind"] != "go_to" || !strings.HasPrefix(fmt.Sprint(task["id"]), "bp-b") {
		t.Fatalf("want the walk at the boss after control: %+v", out)
	}
	dest, _ := task["destination"].(map[string]any)
	if dest == nil || dest["x"].(float64) < float64(boss.X)-5.5 || dest["x"].(float64) > float64(boss.X)-4.5 {
		t.Fatalf("want a stop five yards short of the boss: %+v", task)
	}
}

// A follower whose class has the ordered technique takes the leader's order as
// an explicit control request; the leader's done message withdraws it.
func TestFollowerTakesTheLeadersControlOrder(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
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
