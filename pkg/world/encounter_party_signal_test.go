package world

import (
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

func signalAction(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) map[string]any {
	t.Helper()
	withFields(obs)
	a, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["action"].(map[string]any)
	return a
}

// The module splits each received body on '|'; mirror it for fixtures.
func withFields(obs *actionsv1.EncounterObservationResponse) {
	for _, m := range obs.Party.Messages {
		m.Fields = strings.Split(m.Body, "|")
	}
}

// The leader's pull message becomes this follower's own wait_for_pull, and the
// leader's done message cancels exactly that hold.
func TestLeaderPullMessageStartsAndEndsTheFollowersOwnHold(t *testing.T) {
	p, obs := newFallbackPolicyTest(t, ""), waitTaskObservation()
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{
		{SenderGuid: 17, Sequence: 1, Body: "pull|p1|" + fallbackGUID(fallbackNPC) + "|30"}, // not the leader
		{SenderGuid: fallbackLeader, Sequence: 2, Body: "pull|old|" + fallbackGUID(fallbackNPC), AgeMs: 15000},
	}
	if a := signalAction(t, p, obs); a != nil && a["capability"] == "movement_owner" {
		t.Fatalf("held on a stranger's or stale message: %+v", a)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 3, Body: "pull|p1|" + fallbackGUID(fallbackNPC) + "|30"})
	withFields(obs)
	decision := p.decide(observeSparseEncounter(t, p, obs))
	a, _ := decision.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "movement_owner" || a["mode"] != "acquire" || a["owner"] != "task:sig:p1" {
		t.Fatalf("leader pull did not start the hold: %+v", decision.Output)
	}
	settleWaitOwnership(t, p, decision, behavior.ActionConfirmed, "acquire", "task:sig:p1", "tok")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:sig:p1", RemainingMs: 3000, Revision: 1}
	// Seeing the same message again does not restart anything.
	p.decide(observeSparseEncounter(t, p, obs))

	// The module restarted: its sequence numbers begin again below the cursor.
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "done|p1"}}
	a = signalAction(t, p, obs)
	if a == nil || a["capability"] != "movement_owner" || a["mode"] != "release" || a["owner"] != "task:sig:p1" {
		t.Fatalf("leader done after a module restart did not release the hold: %+v", a)
	}
}

func TestLeaderPullMessageNeverReplacesTheOwnersTask(t *testing.T) {
	p, obs := beginWaitTask(t) // the owner's own wait_for_pull "pull-1"
	obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "pull|p2|" + fallbackGUID(fallbackNPC)}}
	withFields(obs)
	out := p.decide(observeSparseEncounter(t, p, obs)).Output
	if task, _ := out["task"].(map[string]any); task == nil || task["id"] != "pull-1" {
		t.Fatalf("owner task was replaced by a party signal: %+v", out)
	}
	obs.Party.Messages = append(obs.Party.Messages, &actionsv1.PartyAddonMessage{SenderGuid: fallbackLeader, Sequence: 2, Body: "done|pull-1"})
	withFields(obs)
	out = p.decide(observeSparseEncounter(t, p, obs)).Output
	if task, _ := out["task"].(map[string]any); task == nil || task["id"] != "pull-1" || task["reason"] != nil {
		t.Fatalf("party signal cancelled the owner's task: %+v", out)
	}
}
