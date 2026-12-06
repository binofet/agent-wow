package buddyworld

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func livingPositionFixture(t *testing.T) observations {
	t.Helper()
	s := NewIndependentService(91).state
	fields := map[int]uint32{unitHealth: 1, unitMaxHealth: 100, playerFlags: 17,
		unitDynamicFlags: 0, unitNPCFlags: 0, unitBytes1: 0, unitFlags: 8, 0x41: math.Float32bits(.5)}
	if _, err := parsePacket(opcode.SMSGUpdateObject, createFixture(91, fields), &s, time.Now()); err != nil {
		t.Fatal(err)
	}
	return s
}

func livingPositionBatch(t *testing.T, s observations, blocks ...[]byte) observations {
	t.Helper()
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(blocks)))
	for _, block := range blocks {
		b = append(b, block[4:]...)
	}
	next := s.clone()
	if _, err := parsePacket(opcode.SMSGUpdateObject, b, &next, time.Now()); err != nil {
		t.Fatal(err)
	}
	return next
}

func livingPositionRevival() []byte {
	// The actual own91 batch's indices, with synthetic fixture vital values:
	// health, power4, stand state, dynamic flags, NPC flags and player flags.
	return deltaFixture(91, map[int]uint32{unitHealth: 50, unitPower1 + 3: 0,
		unitBytes1: 0, unitDynamicFlags: 0, unitNPCFlags: 0, playerFlags: 1})
}

func TestLivingPositionClassifiesCompletePublicRevivalBatch(t *testing.T) {
	s := livingPositionBatch(t, livingPositionFixture(t), livingPositionRevival())
	if got := s.livingPositionClass(); got != modcb.BodyUpdateLivingState {
		t.Fatal("known non-displacing living batch missing protocol classification", got, s.bodyInputBarrier)
	}
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField {
		t.Fatal("life proof rewrote the original gameplay barrier", s.bodyInputBarrier)
	}
}

func TestLivingPositionCompleteBatchPoisonSurvivesEitherOrder(t *testing.T) {
	for _, kind := range []string{"unchanged_geometry", "unchanged_control", "unknown_field", "unknown_subject", "self_create", "changed_stand", "changed_npc_flags", "identity"} {
		for _, first := range []bool{true, false} {
			t.Run(kind+map[bool]string{true: "_before", false: "_after"}[first], func(t *testing.T) {
				s := livingPositionFixture(t)
				var extra []byte
				switch kind {
				case "unchanged_geometry":
					extra = deltaFixture(91, map[int]uint32{0x41: math.Float32bits(.5)})
				case "unchanged_control":
					extra = deltaFixture(91, map[int]uint32{unitFlags: 8})
				case "unknown_field":
					extra = deltaFixture(91, map[int]uint32{0x100: 0})
				case "unknown_subject":
					extra = deltaFixture(0, map[int]uint32{unitPower1: 0})
				case "self_create":
					extra = createFixture(91, map[int]uint32{unitHealth: 50, unitMaxHealth: 100})
				case "changed_stand":
					extra = deltaFixture(91, map[int]uint32{unitBytes1: 1})
				case "changed_npc_flags":
					extra = deltaFixture(91, map[int]uint32{unitNPCFlags: 1})
				case "identity":
					extra = deltaFixture(91, map[int]uint32{0: 91})
				}
				blocks := [][]byte{livingPositionRevival(), extra}
				if first {
					blocks[0], blocks[1] = blocks[1], blocks[0]
				}
				s = livingPositionBatch(t, s, blocks...)
				if got := s.livingPositionClass(); got != "" {
					t.Fatal("mixed batch gained living position credit", got, s.bodyInputFields)
				}
			})
		}
	}
}

func TestLivingPositionRejectsIntermediateDeathAndIncompleteLife(t *testing.T) {
	for _, kind := range []string{"zero_then_restore", "ghost_then_restore", "dead_then_restore", "unknown_prior", "unknown_final_dead_mask", "unrelated_player_bit", "unrelated_dynamic_bit", "final_zero", "over_max", "not_self", "no_actual_life_change"} {
		t.Run(kind, func(t *testing.T) {
			s := livingPositionFixture(t)
			blocks := [][]byte{livingPositionRevival()}
			switch kind {
			case "zero_then_restore":
				blocks = append([][]byte{deltaFixture(91, map[int]uint32{unitHealth: 0})}, blocks...)
			case "ghost_then_restore":
				blocks = append(blocks, deltaFixture(91, map[int]uint32{playerFlags: 17}), livingPositionRevival())
			case "dead_then_restore":
				blocks = append(blocks, deltaFixture(91, map[int]uint32{unitDynamicFlags: 0x20}), livingPositionRevival())
			case "unknown_prior":
				s.players[0].known[playerFlags] = false
			case "unknown_final_dead_mask":
				s.players[0].known[unitDynamicFlags] = false
				blocks = [][]byte{deltaFixture(91, map[int]uint32{unitHealth: 50, playerFlags: 1})}
			case "unrelated_player_bit":
				blocks = [][]byte{deltaFixture(91, map[int]uint32{unitHealth: 50, playerFlags: 3})}
			case "unrelated_dynamic_bit":
				blocks = append(blocks, deltaFixture(91, map[int]uint32{unitDynamicFlags: 1}))
			case "final_zero":
				blocks = append(blocks, deltaFixture(91, map[int]uint32{unitHealth: 0}))
			case "over_max":
				blocks = append(blocks, deltaFixture(91, map[int]uint32{unitHealth: 101}))
			case "not_self":
				s.players[0].isSelf = false
			case "no_actual_life_change":
				blocks = [][]byte{deltaFixture(91, map[int]uint32{unitHealth: 50})}
			}
			s = livingPositionBatch(t, s, blocks...)
			if got := s.livingPositionClass(); got != "" {
				t.Fatal("incomplete/reversed life update gained position credit", got)
			}
		})
	}
}
