package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestDistinctCastPressPassesGameplayObservationsAndEarlierUnknown(t *testing.T) {
	s, f, _ := genericCastRig(t)
	f.failSend = true
	first, err := s.CastSpell(context.Background(), genericRequest(s, 133))
	if err != nil || first.GetLastSpellOperation().GetPhase() != "transport_unconfirmed_no_retry" {
		t.Fatal(first, err)
	}
	old := s.supportOp
	oldView := proto.Clone(&old.view)
	s.spellbookKnown = false
	s.knownSpells = nil
	s.nextAssist = s.now().Add(time.Hour)
	s.nextHeal = s.nextAssist
	s.state.Moving = true
	s.state.MotionUnconfirmed = true
	s.state.InteractionOwner = "trade"
	f.failSend = false
	f.failSnapshot = true
	second, err := s.CastSpell(context.Background(), genericRequest(s, 133))
	if err != nil || len(f.packets) != 2 || f.packets[1].Opcode != opcode.CMSGCastSpell || f.packets[0].Payload[0] == f.packets[1].Payload[0] {
		t.Fatal("distinct Lua press was vetoed/coalesced before transport", second, err, f.packets)
	}
	failed := []byte{f.packets[1].Payload[0]}
	failed = binary.LittleEndian.AppendUint32(failed, 133)
	failed = append(failed, 47)
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failed}); err != nil {
		t.Fatal(err)
	}
	if s.supportOp.view.Phase != "server_rejected_no_replay" || s.state.LastCastFailure != 47 || !proto.Equal(oldView, &old.view) {
		t.Fatal("new rejection changed the earlier UNKNOWN", s.supportOp, old)
	}
}
