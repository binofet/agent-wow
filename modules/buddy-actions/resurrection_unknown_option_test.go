package buddyactions

import (
	"context"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc/metadata"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// DMW 16 Dec 16:20-16:31: Arlen's Resurrection on the dead tank was accepted
// by transport, then neither the offer effect nor a rejection came back. The
// death binding then dropped the tank from obs.support.resurrections for good,
// so Lua never saw the option again and could not press again: a Go veto. An
// unresolved press keeps its binding (it still correlates a late offer log
// with that press) but the option stays published; Lua decides whether to
// press again.
func TestUnresolvedResurrectionKeepsThePatientsOptionPublished(t *testing.T) {
	s, f, advance := resRig(t)
	learnSpells(s, 2006)
	s.sessionID = f.party.SessionId
	f.world.Self.RaceKnown, f.world.Self.RaceId = true, 1
	f.world.Owner.RaceKnown, f.world.Owner.RaceId = true, 1
	f.world.Owner.PlayerFlags = ghostFlag
	const corpse = uint64(0xf10100000000003a)
	f.world.PlayerCorpses = []*worldv1.CorpseState{{Guid: corpse, OwnerGuid: 3, Present: true, MapKnown: true, PositionKnown: true, X: 10, FlagsKnown: true, RaceKnown: true, RaceId: 1}}
	options := func() []*actionsv1.ResurrectionOption {
		w, _ := s.snapshot(context.Background())
		return s.encounterSupportLocked(context.Background(), w, s.onlineHealingGroup(f.party.Group)).Resurrections
	}
	first := options()
	if len(first) != 1 || first[0].PatientGuid != 3 {
		t.Fatal("dead patient not offered", first)
	}
	if _, err := s.ResurrectOnce(supportPolicyContext(), &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: 3, SpellId: 2006, CastTargetGuid: corpse}); err != nil {
		t.Fatal(err)
	}
	if countPackets(f, opcode.CMSGCastSpell) != 1 || !s.resurrectionBindings[3] {
		t.Fatal("press not written or not bound")
	}
	// While the press itself is in flight no option is offered (the caster is
	// casting); the death binding outlives that window and must not hide it.
	for _, wait := range []time.Duration{15 * time.Second, 60 * time.Second} {
		advance(wait)
		s.Tick(context.Background())
		if got := options(); len(got) != 1 || got[0].PatientGuid != 3 || got[0].CastTargetGuid != corpse {
			t.Fatalf("after %v with no offer and no rejection the patient's option is hidden: %v", wait, got)
		}
	}
	if countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("Go replayed the unresolved press", f.packets)
	}
	// Lua may press again: a distinct new operation.
	ctx := modcb.WithPolicySpell(context.Background(), strings.Repeat("b", 64))
	md, _ := metadata.FromOutgoingContext(ctx)
	if _, err := s.ResurrectOnce(metadata.NewIncomingContext(context.Background(), md), &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: 3, SpellId: 2006, CastTargetGuid: corpse}); err != nil {
		t.Fatal("second press refused", err)
	}
	if countPackets(f, opcode.CMSGCastSpell) != 2 {
		t.Fatal("second press not written", f.packets)
	}
}
