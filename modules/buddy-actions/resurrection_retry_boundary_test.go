package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestRejectedResurrectionDoesNotVetoDistinctHealingPress(t *testing.T) {
	for _, code := range []uint32{opcode.SMSGCastFailed, opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther} {
		t.Run(opcode.WorldName(code), func(t *testing.T) {
			s, f, _ := resRig(t)
			learnSpells(s, 2006, 2050)
			if _, err := requestResurrection(s); err != nil {
				t.Fatal(err)
			}
			old := s.castPresses[0]
			s.OnPacket(context.Background(), healingRejectionPacket(code, s.selfGUID, s.castCount, 2006))
			if !old.view.ServerFailureKnown || old.view.ServerFailure != 47 || old.view.EffectObserved {
				t.Fatal("resurrection rejection was not recorded", old.view.String())
			}
			f.world.Self.Health = 20
			request := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: s.selfGUID, SpellId: 2050}
			assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.CastHeal(context.Background(), request) })
			s.Tick(context.Background())
			if len(f.packets) != 2 || f.world.Self.Health != 20 {
				t.Fatal("maintenance replayed or invented healing", s.stateLocked(), f.packets)
			}
		})
	}
}

func TestResurrectionUnknownAndOfferAreRetainedAcrossDistinctPressAndLifeObservations(t *testing.T) {
	for _, phase := range []string{"offered", "unknown_transport", "timeout"} {
		t.Run(phase, func(t *testing.T) {
			s, f, advance := resRig(t)
			f.failSend = phase == "unknown_transport"
			first, err := requestResurrection(s)
			if err != nil || first == nil {
				t.Fatal(first, err)
			}
			original := s.castPresses[0]
			if phase == "offered" {
				p := smiteEvent(true, s.castCount, 3)
				_, _, _, off, _ := castEvent(p)
				p[off-4], p[off-3], p[off-2], p[off-1] = 0xd6, 0x07, 0, 0
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
			}
			advance(time.Minute)
			w, _ := s.snapshot(context.Background())
			s.encounterSupportLocked(context.Background(), w, s.onlineHealingGroup(f.party.Group))
			if len(f.packets) != 1 || original.view.EffectObserved {
				t.Fatal("read-only maintenance replayed or invented accepted resurrection", original.view.String(), f.packets)
			}
			f.failSend = false
			request := &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: 3, SpellId: 2006}
			assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.ResurrectOnce(context.Background(), request) })
			if original.view.ServerFailureKnown || original.view.EffectObserved || len(s.castPresses) != 2 {
				t.Fatal("new rejection rewrote earlier unresolved resurrection", original.view.String())
			}
			f.world.Owner.Alive, f.world.Owner.Health = true, 100
			state(t, s)
			if phase != "offered" && (original.view.ServerCastGo || original.view.EffectObserved) {
				t.Fatal("later observed life invented own cast success", original.view.String())
			}
			f.world.Owner.Alive, f.world.Owner.Health = false, 0
			if _, err := requestResurrection(s); err != nil || countPackets(f, opcode.CMSGCastSpell) != 3 {
				t.Fatal("new explicit press was permanently blacklisted", err, f.packets)
			}
		})
	}
}
