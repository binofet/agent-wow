package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// World, Dec 18. Two Lesser Heals reached GO without an effective heal
// log. Three distinct rejections separate the older GO from the last press.
func idleAfterHealFixture(t *testing.T, observeGo, ambiguous bool) (*Service, *fakeSession, *actionsv1.IdleInteractionRequest, func(time.Duration)) {
	t.Helper()
	s, f, advance, r := idleInteractionRig(t)
	r.Owner = "exploration"
	learn(s)
	s.castCount = 49
	for count := byte(50); count <= 54; count++ {
		f.failSend, f.failSendOpcode = count == 54 && ambiguous, opcode.CMSGCastSpell
		cast, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{
			SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: healReceiptSpell, TargetGuid: ownerGUID,
		})
		if err != nil || !cast.GetCastPending() || cast.GetLastSpellOperation().GetCastCount() != uint32(count) {
			t.Fatal("missing distinct heal", count, err)
		}
		if count > 50 && count < 54 {
			fail := healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, count, healReceiptSpell)
			deliverHealReceiptPacket(t, s, fail.Opcode, fail.Payload)
			continue
		}
		deliverHealReceiptPacket(t, s, opcode.SMSGSpellStart, healReceiptCast(false, count, ownerGUID))
		if count == 50 || observeGo {
			deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, healReceiptCast(true, count, ownerGUID))
		}
	}
	return s, f, r, advance
}

func TestIdleExplorationAfterDirectHealPreservesAllOutcomes(t *testing.T) {
	s, f, r, advance := idleAfterHealFixture(t, true, false)
	advance(3 * time.Minute)
	before := state(t, s)
	op := before.LastSpellOperation
	if before.CastPending || len(before.SpellPresses) != 5 || !proto.Equal(op, before.SpellPresses[4]) ||
		!op.TransportWritten || !op.ServerCastStart || !op.ServerCastGo || op.EffectObserved ||
		op.VisitId != r.VisitId || op.Phase != "outcome_unconfirmed_no_retry" {
		t.Fatal("expected an expired effect window after a counted heal GO", op)
	}
	for i, press := range before.SpellPresses {
		if press.CastCount != uint32(50+i) || press.Capability != "heal" || press.TargetGuid != ownerGUID ||
			press.SpellId != healReceiptSpell || press.EffectObserved ||
			(i == 0 && press.Phase != "server_cast_go_effect_unverified") ||
			(i > 0 && i < 4 && press.Phase != "server_rejected_no_replay") {
			t.Fatal("unexpected earlier receipt", i, press)
		}
	}
	ctx := context.Background()
	lease, err := s.AcquireIdleInteraction(ctx, r)
	if err != nil || lease.GetToken() == "" {
		t.Fatal("unconfirmed effect after direct heal GO blocked idle exploration", err)
	}
	r.Token = lease.Token
	if renewed, err := s.AcquireIdleInteraction(ctx, r); err != nil || renewed.GetToken() != lease.Token {
		t.Fatal("could not renew the same lease", err)
	}
	after, err := s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{SessionId: r.SessionId, SelfGuid: r.SelfGuid, VisitId: r.VisitId, Owner: r.Owner, Token: r.Token})
	if err != nil || !proto.Equal(op, after.GetLastSpellOperation()) || len(after.SpellPresses) != 5 ||
		countPackets(f, opcode.CMSGCastSpell) != 5 || countPackets(f, opcode.CMSGCancelCast) != 0 {
		t.Fatal("lease changed the heal history or issued spell traffic", err)
	}
	for i, press := range after.SpellPresses {
		if !proto.Equal(press, before.SpellPresses[i]) {
			t.Fatal("lease changed press", i, press)
		}
	}
}

func TestIdleExplorationAfterDirectHealRequiresKnownLaunchAndIdleBody(t *testing.T) {
	for _, fault := range []string{
		"effect pending", "no GO", "ambiguous write", "ambiguous count", "no count", "later cast",
		"unbound visit", "wrong body", "no target hit", "not direct", "other support", "other owner",
		"channel started", "channel unknown", "current channel", "cast still active", "moving", "combat",
	} {
		t.Run(fault, func(t *testing.T) {
			s, f, r, advance := idleAfterHealFixture(t, fault != "no GO", fault == "ambiguous write")
			if fault != "effect pending" {
				advance(time.Minute)
			}
			state(t, s)
			op := s.supportOp
			switch fault {
			case "ambiguous count":
				op.view.CorrelationAmbiguous = true
			case "no count":
				op.view.CastCountKnown = false
			case "later cast":
				s.castCount++
			case "unbound visit":
				op.view.VisitId = 0
			case "wrong body":
				op.lifecycleSelf++
			case "no target hit":
				op.effectTargetHit = false
			case "not direct":
				op.effectLogEligible = false
			case "other support":
				op.view.Capability = "cleanse"
			case "other owner":
				r.Owner = "trade"
			case "channel started":
				op.view.ChannelStarted = true
			case "channel unknown":
				f.world.Self.ChannelObjectKnown = false
			case "current channel":
				f.world.Self.ChannelSpellId = 10
			case "cast still active":
				s.castUntil = s.now().Add(time.Second)
			case "moving":
				f.world.Self.MovementFlags = 1
			case "combat":
				f.world.Self.UnitFlags |= 0x80000
			}
			before, writes := proto.Clone(&op.view), len(f.packets)
			if lease, err := s.AcquireIdleInteraction(context.Background(), r); err == nil || lease != nil ||
				len(f.packets) != writes || s.interactionToken != "" || !proto.Equal(before, &op.view) {
				t.Fatal("unexpected admission, write or receipt change", err)
			}
		})
	}
}
