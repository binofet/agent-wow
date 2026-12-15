package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestOwnDeathRetiresMeleeHoldWithoutConfirmingOldStop(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		name := "typed stop in same visit"
		if legacy {
			name = "legacy stop followed by new visit"
		}
		t.Run(name, func(t *testing.T) {
			s, f, req, advance := exactMeleeFixture(t)
			ctx := exactMeleeContext()
			acknowledgeExactMeleeStart(t, s, req.TargetGuid)
			f.failSend, f.failSendOpcode = true, opcode.CMSGAttackstop
			if legacy {
				if _, err := s.AcquireInteraction(ctx, &actionsv1.InteractionRequest{Owner: "exploration"}); err == nil {
					t.Fatal("idle interaction acquired before the outstanding attack stopped")
				}
			} else {
				req.Stop = true
				if _, err := s.Melee(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			f.failSend = false
			advance(meleeReceiptLimit + time.Second)
			s.Tick(ctx)
			before := state(t, s)
			if !before.AutoAttackUnconfirmed || !before.AutoAttacking || countPackets(f, opcode.CMSGAttackstop) != 1 ||
				legacy && !before.GetLastTransportFailure().GetOutcomeUnknown() ||
				!legacy && before.GetLastMeleeOperation().GetPhase() != "outcome_unconfirmed_no_retry" {
				t.Fatal("original physical STOP must remain unconfirmed while the caster lives", before, f.packets)
			}

			p := f.world.Self
			p.Alive, p.Health = false, 0
			receiveResurrectionOffer(t, s, 3)
			offer := observedOfferRequest(t, s)
			if _, err := s.AcceptResurrection(ctx, offer); err != nil {
				t.Fatal(err)
			}
			if legacy {
				recoveryObserve(t, s, opcode.SMSGTransferPending, make([]byte, 4))
				recoveryObserve(t, s, opcode.SMSGNewWorld, make([]byte, 20))
				f.world.VisitRevision++
			}
			p.Alive, p.Health = true, p.MaxHealth
			p.PositionRevision++
			toggle(t, s, true)
			advance(200 * time.Millisecond)
			s.Tick(context.Background())
			after := state(t, s)
			if !after.GetRecovery().GetAliveObserved() || after.AutoAttackUnconfirmed || after.AutoAttacking || !after.Moving ||
				countPackets(f, opcode.MSGMoveStartForward) != 1 || countPackets(f, opcode.CMSGAttackstop) != 1 ||
				countPackets(f, opcode.CMSGAttackswing) != 0 || countPackets(f, opcode.CMSGResurrectResponse) != 1 ||
				!proto.Equal(before.LastMeleeOperation, after.LastMeleeOperation) || !proto.Equal(before.LastTransportFailure, after.LastTransportFailure) {
				t.Fatalf("follow after resurrection: moving=%t attack=%t unconfirmed=%t phase=%s reason=%s starts=%d attack stops=%d", after.Moving, after.AutoAttacking, after.AutoAttackUnconfirmed, after.GetRecovery().GetPhase(), after.Reason, countPackets(f, opcode.MSGMoveStartForward), countPackets(f, opcode.CMSGAttackstop))
			}
			toggle(t, s, false)
			idle, err := s.AcquireIdleInteraction(ctx, &actionsv1.IdleInteractionRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: f.world.VisitRevision, Owner: "exploration"})
			if err != nil || idle.GetToken() == "" || countPackets(f, opcode.CMSGAttackstop) != 1 {
				t.Fatal("stationary revived body could not acquire an idle lease", err)
			}
		})
	}
}

func TestExactMeleeStopCannotReopenAttackRetiredByItsWorldRead(t *testing.T) {
	s, f, req, _ := exactMeleeFixture(t)
	ctx := exactMeleeContext()
	if _, err := s.Melee(ctx, req); err != nil {
		t.Fatal(err)
	}
	acknowledgeExactMeleeStart(t, s, req.TargetGuid)
	f.world.Self.Alive, f.world.Self.Health = false, 0
	req.Stop = true
	// The World read retired the swing; the STOP press is still written, has
	// nothing to wait for, and leaves the START's confirmed receipt intact.
	st, err := s.Melee(ctx, req)
	if err != nil || countPackets(f, opcode.CMSGAttackstop) != 1 || st.AutoAttackUnconfirmed || st.AutoAttacking ||
		len(st.MeleePresses) != 2 || st.MeleePresses[0].Phase != "confirmed_attack_start" {
		t.Fatal("a STOP whose own World read observed death must preserve the prior START receipt", err, st)
	}
}

func TestBlockedMeleeTickRequiresCurrentOwnDeath(t *testing.T) {
	s, f, req, ctx, _ := leasedMeleeFixture(t)
	if _, err := s.Melee(ctx, req); err != nil {
		t.Fatal(err)
	}
	acknowledgeExactMeleeStart(t, s, req.TargetGuid)
	req.Stop = true
	f.failSend, f.failSendOpcode = true, opcode.CMSGAttackstop
	if _, err := s.Melee(ctx, req); err != nil {
		t.Fatal(err)
	}
	f.failSend = false
	dead := proto.Clone(f.world.Self).(*worldv1.PlayerState)
	dead.Alive, dead.Health = false, 0
	for _, change := range []func(*worldv1.PlayerState){
		func(p *worldv1.PlayerState) { p.Guid++ },
		func(p *worldv1.PlayerState) { p.MapId++ },
		func(p *worldv1.PlayerState) { p.HealthKnown = false },
		func(p *worldv1.PlayerState) { p.Health, p.DynamicFlags = 1, 0x20 }, // Feign Death
		func(p *worldv1.PlayerState) { f.world.VisitRevision++ },
	} {
		f.world.Self = proto.Clone(dead).(*worldv1.PlayerState)
		change(f.world.Self)
		s.Tick(ctx)
		f.world.VisitRevision = req.VisitId
		if !s.state.AutoAttackUnconfirmed || s.encounterSwing.target != req.TargetGuid || s.pendingMeleeOperationLocked() == nil {
			t.Fatal("an unqualified body observation retired the pending melee STOP", f.world.Self, s.stateLocked())
		}
	}
	// A released ghost can have positive health. Tick must see this transition
	// even when its melee guard would otherwise return before polling World.
	f.world.Self = dead
	ghostAt(f, 0)
	s.Tick(ctx)
	if s.state.AutoAttackUnconfirmed || s.encounterSwing.target != 0 || s.meleeOp.view.Phase != "outcome_unconfirmed_no_retry" ||
		s.meleeOp.view.TransportWritten || countPackets(f, opcode.CMSGAttackstop) != 1 || countPackets(f, opcode.CMSGAttackswing) != 1 {
		t.Fatal("observed ghost must retire the swing and retain its original unknown STOP", s.stateLocked(), f.packets)
	}
}
