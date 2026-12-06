package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestProtectedAuraDoesNotUndoLuaPressButExplicitCancelStillWrites(t *testing.T) {
	for _, scenario := range []string{"written", "transport unconfirmed"} {
		t.Run(scenario, func(t *testing.T) {
			s, f, request, _ := exactOffenseFixture(t)
			ctx := context.Background()
			s.castCount = 9 // The cancel counter is independent of the normal cast counter.
			if _, err := s.CastOffense(ctx, request); err != nil {
				t.Fatal(err)
			}
			if got := state(t, s); !got.CastPending || got.LastCastTargetGuid != enemyGUID || lastCast(f) != smite {
				t.Fatal("expected pending Smite", got)
			}
			castCount := s.castCount
			emitPolymorph(s, opcode.SMSGSpellStart, smiteEvent(false, castCount, enemyGUID))
			emitPolymorph(s, opcode.SMSGAuraUpdate, sheepAura(enemyGUID+1, 9, 118, 20000))
			s.Tick(ctx)
			if countPackets(f, opcode.CMSGCancelCast) != 0 {
				t.Fatal("a different target's aura canceled this cast")
			}
			emitPolymorph(s, opcode.SMSGAuraUpdate, sheepAura(enemyGUID, 9, 118, 20000))
			f.failSend = scenario == "transport unconfirmed"
			s.Tick(ctx)
			f.failSend = false
			s.Tick(ctx)
			s.Tick(ctx)
			if countPackets(f, opcode.CMSGCancelCast) != 0 || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("Go silently undid a Lua-selected press after observing CC", f.packets)
			}
			if len(state(t, s).ProtectedTargets) != 2 {
				t.Fatal("removing native veto hid factual CC observations", state(t, s))
			}
			original := s.supportOp
			f.failSend = scenario == "transport unconfirmed"
			canceled, err := s.CancelSpell(ctx, &actionsv1.CancelSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: smite, ExpectedOperationRevision: original.view.OperationRevision})
			f.failSend = false
			if err != nil || countPackets(f, opcode.CMSGCancelCast) != 1 || canceled.GetLastSpellOperation().GetCapability() != "cancel_spell" || canceled.GetLastSpellOperation().GetTransportWritten() == (scenario == "transport unconfirmed") {
				t.Fatal("explicit Lua cancellation was suppressed or misreported", canceled, err, f.packets)
			}
			s.Tick(ctx)
			if countPackets(f, opcode.CMSGCancelCast) != 1 {
				t.Fatal("explicit cancellation was automatically replayed", f.packets)
			}
			last := f.packets[len(f.packets)-1]
			if last.Opcode != opcode.CMSGCancelCast || !bytes.Equal(last.Payload, []byte{1, 0x49, 0x02, 0x00, 0x00}) {
				t.Fatal("wrong cancel opcode, counter, or spell ID", last)
			}
			if got := state(t, s); !got.CastPending || got.ServerAssistGo != 0 || s.castCount != castCount {
				t.Fatal("cancel transport cannot settle the spell or change its cast counter", got)
			}
			failure := func(count byte) {
				body := binary.LittleEndian.AppendUint32([]byte{count}, smite)
				emitPolymorph(s, opcode.SMSGCastFailed, append(body, 40)) // SPELL_FAILED_INTERRUPTED
			}
			failure(castCount + 1)
			if !state(t, s).CastPending {
				t.Fatal("unrelated cast failure settled the pending spell")
			}
			failure(castCount)
			if got := state(t, s); got.CastPending || got.LastCastFailure != 40 || got.ServerAssistGo != 0 {
				t.Fatal("expected the matching server interruption to settle the pending spell", got)
			}
		})
	}
}

func TestProtectedTargetDoesNotCancelDamageAfterServerSpellGo(t *testing.T) {
	s, f, request, _ := exactOffenseFixture(t)
	ctx := context.Background()
	if _, err := s.CastOffense(ctx, request); err != nil {
		t.Fatal(err)
	}
	emitPolymorph(s, opcode.SMSGSpellGo, smiteEvent(true, s.castCount, enemyGUID))
	emitPolymorph(s, opcode.SMSGAuraUpdate, sheepAura(enemyGUID, 9, 118, 20000))
	s.Tick(ctx)
	if got := state(t, s); !got.CastPending || got.ServerAssistGo != 1 || !got.LastSpellOperation.ServerCastGo || got.LastSpellOperation.EffectObserved || countPackets(f, opcode.CMSGCancelCast) != 0 {
		t.Fatal("a dispatched spell cannot be recalled after server SPELL_GO", got, f.packets)
	}
}
