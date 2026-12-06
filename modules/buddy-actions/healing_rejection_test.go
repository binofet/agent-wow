package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func healingRejectionPacket(op uint32, caster uint64, count byte, spell uint32) *modv1.WorldPacket {
	p := []byte{count}
	p = binary.LittleEndian.AppendUint32(p, spell)
	p = append(p, 47) // Definite server line-of-sight rejection.
	if op != opcode.SMSGCastFailed {
		p = append(packedGUID(caster), p...)
	}
	return &modv1.WorldPacket{Opcode: op, Payload: p}
}

func TestHealingRejectionAllowsLuaToSelectFreshPartyTarget(t *testing.T) {
	for _, op := range []uint32{opcode.SMSGCastFailed, opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther} {
		t.Run(opcode.WorldName(op), func(t *testing.T) {
			s, f, _ := rig(t)
			mira := triagePlayer(f, 4, 75)
			f.world.NearbyPlayers = []*worldv1.PlayerState{mira}
			triageMember(f, 4)
			f.world.Owner.Health = 20
			learn(s)
			tickLuaHealing(t, s)
			if countPackets(f, opcode.CMSGCastSpell) != 1 || healingCastTarget(f) != 3 || !s.state.CastPending {
				t.Fatal("initial actual heal missing", state(t, s))
			}
			oldCount, oldSpell := s.castCount, s.pendingSpell
			s.OnPacket(context.Background(), healingRejectionPacket(op, 1, oldCount, oldSpell))
			got := state(t, s)
			if got.CastPending || got.LastCastFailure != 47 || got.ServerCastGo != 0 || s.pendingSpell != 0 || s.pendingTarget != 0 {
				t.Fatal("definite rejection lost intent or invented success", got)
			}

			// The original target has left the current party/observation. Only the newly
			// injured, currently online companion may be selected by the next triage.
			f.party.Group.Members[1].Online = false
			f.world.Owner = nil
			mira.Health = 10

			tickLuaHealing(t, s)
			if countPackets(f, opcode.CMSGCastSpell) != 2 || healingCastTarget(f) != 4 || !s.state.CastPending || s.castCount != oldCount+1 || f.world.Self.Health != 100 || mira.Health != 10 {
				t.Fatal("fresh triage did not use current party/target", state(t, s), f.packets)
			}
		})
	}
}

func TestHealingRejectionRequiresActualPendingCastCorrelation(t *testing.T) {
	for _, mode := range []string{"count", "spell", "caster", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _ := rig(t)
			learn(s)
			tickLuaHealing(t, s)
			count, spell := s.castCount, s.pendingSpell
			next := s.nextHeal
			p := healingRejectionPacket(opcode.SMSGSpellFailure, 1, count, spell)
			switch mode {
			case "count":
				p = healingRejectionPacket(opcode.SMSGCastFailed, 1, count+1, spell)
			case "spell":
				p = healingRejectionPacket(opcode.SMSGCastFailed, 1, count, spell+1)
			case "caster":
				p = healingRejectionPacket(opcode.SMSGSpellFailure, 4, count, spell)
			case "truncated":
				p.Payload = p.Payload[:1]
			}
			s.OnPacket(context.Background(), p)
			if !s.state.CastPending || s.pendingSpell != spell || s.nextHeal != next || s.state.LastCastFailure != 0 || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("unrelated rejection consumed cast", state(t, s))
			}
			s.OnPacket(context.Background(), healingRejectionPacket(opcode.SMSGCastFailed, 1, count, spell))
			if s.state.CastPending || s.state.LastCastFailure != 47 {
				t.Fatal("matching rejection was not settled", state(t, s))
			}
		})
	}
}

func TestHealMaintenanceDoesNotReplayAndDistinctPressPreservesMotionUncertainty(t *testing.T) {
	for _, mode := range []string{"timeout", "motion"} {
		t.Run(mode, func(t *testing.T) {
			s, f, advance := startHealReceipt(t, true)
			original := s.castPresses[0]
			if mode == "motion" {
				s.state.MotionUnconfirmed = true
			}
			f.failSend = false
			advance(6 * time.Second)
			for i := 0; i < 3; i++ {
				s.Tick(context.Background())
				advance(time.Second)
			}
			if countPackets(f, opcode.CMSGCastSpell) != 1 || original.view.TransportWritten || original.view.ServerCastGo {
				t.Fatal("maintenance replayed or settled UNKNOWN", s.stateLocked(), f.packets)
			}
			request := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: ownerGUID, SpellId: healReceiptSpell}
			assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.CastHeal(context.Background(), request) })
			if original.view.ServerFailureKnown || original.view.EffectObserved || (mode == "motion" && !s.state.MotionUnconfirmed) {
				t.Fatal("new press fabricated old result or motion reconciliation", original.view.String(), s.stateLocked())
			}
		})
	}
}
