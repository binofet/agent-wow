package world

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// beginWaitTaskWith is beginWaitTask on a policy source edited by edit.
func beginWaitTaskWith(t *testing.T, edit func(string) string, value map[string]any) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
	t.Helper()
	host, err := behavior.NewSession(context.Background(), fallbackSession, edit(withClassModules(readEncounterBundle(t))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	p, obs := &fallbackPolicyTest{t: t, host: host}, waitTaskObservation()
	waitTaskCommand(t, p, value)
	d := p.decide(observeSparseEncounter(t, p, obs))
	a, _ := d.Output["action"].(map[string]any)
	if a == nil || a["capability"] != "movement_owner" || a["mode"] != "acquire" {
		t.Fatal("wait task did not acquire movement ownership", d.Output)
	}
	owner, _ := a["owner"].(string)
	settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", owner, "exact-token")
	obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: owner, RemainingMs: 3000, Revision: 1}
	p.decide(observeSparseEncounter(t, p, obs))
	return p, obs
}

func holdReason(t *testing.T, p *fallbackPolicyTest, obs *actionsv1.EncounterObservationResponse) string {
	t.Helper()
	task, _ := p.decide(observeSparseEncounter(t, p, obs)).Output["task"].(map[string]any)
	r, _ := task["reason"].(string)
	return r
}

func noEdit(s string) string { return s }

// Grommash, review of 931 (A): a tank fighting out of the party's reach
// without a root (feared, stunned, knocked away, or whose walks home failed)
// left the healer holding while he died. The owner observed in combat beyond
// responseYards for hold_escape_ms ends the hold; at once below the health
// floor; fear and stun count as a root.
func TestHoldEndsWhenTheOwnerFightsOutOfReach(t *testing.T) {
	engage := func(obs *actionsv1.EncounterObservationResponse) {
		addFallbackTarget(obs, fallbackNPC, 3, 500)
		npc := obs.Targets[fallbackGUID(fallbackNPC)]
		npc.X, npc.Y, npc.Z = 60, 10, 10
		obs.Players["3"].X = 55 // 45 yd from the hold anchor at (10,10)
	}
	t.Run("bounded", func(t *testing.T) {
		p, obs := beginWaitTaskWith(t, func(s string) string { return strings.Replace(s, "hold_escape_ms=7000,", "hold_escape_ms=40,", 1) },
			map[string]any{"task": "wait_for_pull", "id": "pull-1"})
		engage(obs)
		if r := holdReason(t, p, obs); r != "" {
			t.Fatalf("want the hold kept before the bound: %s", r)
		}
		time.Sleep(60 * time.Millisecond)
		if r := holdReason(t, p, obs); r != "owner_out_of_reach_join" {
			t.Fatalf("want the hold ended at the bound: %q", r)
		}
	})
	t.Run("closing", func(t *testing.T) {
		p, obs := beginWaitTaskWith(t, func(s string) string { return strings.Replace(s, "hold_escape_ms=7000,", "hold_escape_ms=40,", 1) },
			map[string]any{"task": "wait_for_pull", "id": "pull-1"})
		engage(obs)
		for i := 0; i < 4; i++ { // walking the pull home, 3 yd nearer each look
			obs.Players["3"].X -= 3
			time.Sleep(20 * time.Millisecond)
			if r := holdReason(t, p, obs); r != "" {
				t.Fatalf("want the hold kept while the owner closes on the anchor: %s", r)
			}
		}
	})
	t.Run("low", func(t *testing.T) {
		p, obs := beginWaitTaskWith(t, noEdit, map[string]any{"task": "wait_for_pull", "id": "pull-1"})
		engage(obs)
		o := obs.Players["3"]
		o.HealthKnown, o.Health, o.MaxHealth = true, 30, 100
		if r := holdReason(t, p, obs); r != "owner_out_of_reach_join" {
			t.Fatalf("want the hold ended at once for an owner below the floor: %q", r)
		}
	})
	t.Run("feared", func(t *testing.T) {
		p, obs := beginWaitTaskWith(t, noEdit, map[string]any{"task": "wait_for_pull", "id": "pull-1"})
		engage(obs)
		obs.Support = &actionsv1.EncounterSupport{PlayerAuras: []*actionsv1.PlayerAuras{{TargetGuid: 3, Complete: true,
			Auras: []*actionsv1.ObservedAura{{Slot: 8, SpellId: 5782, Negative: true, MetadataKnown: true, Revision: 1, AuraTypes: []uint32{7}}}}}}
		if r := holdReason(t, p, obs); r != "owner_rooted_join" {
			t.Fatalf("want a feared owner to end the hold like a root: %q", r)
		}
	})
}

// Grommash, review of 931 (B): a leader who relogs, crashes or drops
// mid-pull may never send the done/abort. A signal hold ends at its
// deadline (signal hold_ms after it starts) or when the leader is observed
// offline or out of the group. An owner's own wait_for_pull stays untimed.
func TestSignalHoldEndsWhenTheLeaderIsGone(t *testing.T) {
	signal := func(obs *actionsv1.EncounterObservationResponse) {
		obs.Party.Messages = []*actionsv1.PartyAddonMessage{{SenderGuid: fallbackLeader, Sequence: 1, Body: "pull|p1|" + fallbackGUID(fallbackNPC) + "|30"}}
		withFields(obs)
	}
	start := func(t *testing.T, edit func(string) string) (*fallbackPolicyTest, *actionsv1.EncounterObservationResponse) {
		host, err := behavior.NewSession(context.Background(), fallbackSession, edit(withClassModules(readEncounterBundle(t))))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(host.Close)
		p, obs := &fallbackPolicyTest{t: t, host: host}, waitTaskObservation()
		p.decide(observeSparseEncounter(t, p, obs)) // the clock is read once
		signal(obs)
		d := p.decide(observeSparseEncounter(t, p, obs))
		a, _ := d.Output["action"].(map[string]any)
		if a == nil || a["owner"] != "task:sig:p1" {
			t.Fatal("leader pull did not start the hold", d.Output)
		}
		settleWaitOwnership(t, p, d, behavior.ActionConfirmed, "acquire", "task:sig:p1", "tok")
		obs.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "task:sig:p1", RemainingMs: 3000, Revision: 1}
		p.decide(observeSparseEncounter(t, p, obs))
		return p, obs
	}
	t.Run("deadline", func(t *testing.T) {
		p, obs := start(t, func(s string) string { return strings.Replace(s, "hold_ms=90000}", "hold_ms=40}", 1) })
		time.Sleep(60 * time.Millisecond)
		if r := holdReason(t, p, obs); r != "deadline" {
			t.Fatalf("want the signal hold ended at its deadline: %q", r)
		}
	})
	t.Run("offline", func(t *testing.T) {
		p, obs := start(t, noEdit)
		for _, m := range obs.Party.Group.Members {
			if m.Guid == fallbackLeader {
				m.Online = false
			}
		}
		if r := holdReason(t, p, obs); r != "owner_offline" {
			t.Fatalf("want the signal hold ended when the leader goes offline: %q", r)
		}
	})
	t.Run("left", func(t *testing.T) {
		p, obs := start(t, noEdit)
		var kept []*partyv1.Member
		for _, m := range obs.Party.Group.Members {
			if m.Guid != fallbackLeader {
				kept = append(kept, m)
			}
		}
		obs.Party.Group.Members = kept
		if r := holdReason(t, p, obs); r != "owner_left_group" {
			t.Fatalf("want the signal hold ended when the leader leaves the group: %q", r)
		}
	})
	t.Run("owner hold untimed", func(t *testing.T) {
		p, obs := beginWaitTaskWith(t, func(s string) string { return strings.Replace(s, "hold_ms=90000}", "hold_ms=40}", 1) },
			map[string]any{"task": "wait_for_pull", "id": "pull-1"})
		time.Sleep(60 * time.Millisecond)
		if r := holdReason(t, p, obs); r != "" {
			t.Fatalf("want the owner's own hold untimed: %q", r)
		}
	})
}
