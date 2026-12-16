package buddyactions

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc/metadata"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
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

// Grommash, review of 950: one press's confirmed offer must not retire the
// death binding while an earlier press on the same death is still open, the
// same rule the rejection path already keeps. A second open press inside its
// own window makes the offer log ambiguous (nothing is confirmed); the case
// that reaches the delete is an earlier press whose effect window closed
// without any result.
func TestConfirmedOfferKeepsTheBindingForAnotherOpenPressOnTheDeath(t *testing.T) {
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	learnSpells(s, 2006)
	press := func(token string) *supportAttempt {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2006, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "resurrect", func(op *supportAttempt) { op.owner = ownerGUID; op.resurrectionEffect = 18 }); err != nil {
			t.Fatal(err)
		}
		return s.supportOp
	}
	goFor := func() {
		p := smiteEvent(true, s.castCount, ownerGUID)
		_, _, _, off, _ := castEvent(p)
		binary.LittleEndian.PutUint32(p[off-4:], 2006)
		s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
	}
	first := press("a")
	advance(15 * time.Second) // no GO, no rejection: its window (3 s + 10 s cast) closes unresolved
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellStart, Payload: healReceiptCast(false, s.castCount+7, 9)})
	if !first.effectDeadlineClosed {
		t.Fatalf("first press's window still open: %+v", &first.view)
	}
	second := press("b")
	goFor()
	if second == first || !s.resurrectionBindings[ownerGUID] || first.view.ServerFailureKnown || first.view.EffectObserved {
		t.Fatalf("setup: first %+v", &first.view)
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpelllogexecute, Payload: resurrectionExecute(s.selfGUID, 2006, 18, ownerGUID)})
	if !second.view.EffectObserved || second.view.Phase != "confirmed_resurrection_offer_effect" {
		t.Fatalf("second press's offer not confirmed: %+v", &second.view)
	}
	if !s.resurrectionBindings[ownerGUID] {
		t.Fatal("the second press's offer retired the binding while the first press is unresolved")
	}
	// With no other open press, the confirmed offer retires it as before.
	s2, f2, _ := rig(t)
	s2.sessionID = f2.party.SessionId
	learnSpells(s2, 2006)
	s = s2
	press("c")
	goFor()
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpelllogexecute, Payload: resurrectionExecute(s.selfGUID, 2006, 18, ownerGUID)})
	if s.resurrectionBindings[ownerGUID] {
		t.Fatal("a lone confirmed offer kept the binding")
	}
}
