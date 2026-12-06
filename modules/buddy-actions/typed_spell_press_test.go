package buddyactions

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

type typedPressCase struct {
	name   string
	spell  uint32
	target uint64
	invoke func(context.Context, *Service) (*actionsv1.State, error)
}

func typedPressCases() []typedPressCase {
	const enemy = uint64(0xf130000001000001)
	const chest = uint64(0xf110000001000001)
	return []typedPressCase{
		{"heal", 2050, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CastHeal(c, &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, TargetGuid: 1})
		}},
		{"cleanse", 528, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CastCleanse(c, &actionsv1.CastCleanseRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 528, TargetGuid: 1})
		}},
		{"offense", 133, enemy, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CastOffense(c, &actionsv1.CastOffenseRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 133, TargetGuid: enemy})
		}},
		{"self", 12051, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CastSelf(c, &actionsv1.CastSelfRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 12051})
		}},
		{"buff", 1459, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CastBuff(c, &actionsv1.CastBuffRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 1459, TargetGuid: 1})
		}},
		{"polymorph", 118, enemy, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.Polymorph(c, &actionsv1.PolymorphRequest{SessionId: s.sessionID, SpellId: 118, TargetGuid: enemy})
		}},
		{"sap", 6770, enemy, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.Sap(c, &actionsv1.SapRequest{SessionId: s.sessionID, SpellId: 6770, TargetGuid: enemy})
		}},
		{"create", 5504, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.CreateItem(c, &actionsv1.CreateItemRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 5504})
		}},
		{"resurrect", 2006, 3, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.ResurrectOnce(c, &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2006, TargetGuid: 3})
		}},
		{"interrupt", 2139, enemy, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.InterruptCast(c, &actionsv1.InterruptCastRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2139, TargetGuid: enemy})
		}},
		{"control_break", 7744, 1, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.BreakControl(c, &actionsv1.BreakControlRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 7744})
		}},
		{"pick_lock", 1804, chest, func(c context.Context, s *Service) (*actionsv1.State, error) {
			return s.PickLock(c, &actionsv1.PickLockRequest{SessionId: s.sessionID, TargetGuid: chest})
		}},
	}
}

func blockedPressRig(t *testing.T) (*Service, *fakeSession) {
	t.Helper()
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	// These are exactly the observations a Lua policy may choose to press
	// through. None grants Go permission to suppress the chosen button.
	s.state.CastPending, s.state.Moving, s.state.MotionUnconfirmed = true, true, true
	s.state.AutoAttackUnconfirmed, s.bodyMoving, s.clientControlLost = true, true, true
	s.state.InteractionOwner = "loot"
	s.interactionUntil = s.now().Add(time.Minute)
	s.nextHeal, s.nextAssist = s.now().Add(time.Minute), s.now().Add(time.Minute)
	f.world.Self.PositionKnown, f.world.Self.MovementFlagsKnown = false, false
	f.world.Self.Power = 0
	f.world.Self.ChannelSpellId = 12051
	f.failSnapshot = true // The actuator must not need a World read to permit a press.
	return s, f
}

func TestEveryTypedSpellPressTransmitsDespiteGameplayReadiness(t *testing.T) {
	for _, test := range typedPressCases() {
		t.Run(test.name, func(t *testing.T) {
			s, f := blockedPressRig(t)
			for press := 0; press < 2; press++ {
				ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat(string(rune('a'+press)), 64)))
				out, err := test.invoke(ctx, s)
				if err != nil || out == nil || countPackets(f, opcode.CMSGCastSpell) != press+1 || len(f.packets) != press+1 {
					t.Fatal("Go vetoed/coalesced the distinct chosen press", press, out, err, f.packets)
				}
				packet := f.packets[press]
				if len(packet.Payload) < 10 || binary.LittleEndian.Uint32(packet.Payload[1:]) != test.spell || packet.Payload[0] != byte(press+1) {
					t.Fatal("wrong spell/count packet", packet)
				}
				target, _, targetError := readGUID(packet.Payload[10:])
				if targetError != nil || target != test.target {
					t.Fatal("actuator substituted the Lua-selected target", test.target, target, targetError, packet)
				}
				if !s.state.MotionUnconfirmed || !s.state.Moving || s.state.InteractionOwner != "loot" {
					t.Fatal("press falsely reconciled unrelated custody", s.stateLocked())
				}
			}
		})
	}
}

func TestDistinctTypedPressKeepsEarlierUnknownOperation(t *testing.T) {
	for _, test := range typedPressCases() {
		t.Run(test.name, func(t *testing.T) {
			s, f := blockedPressRig(t)
			f.failSend = true
			first, err := test.invoke(context.Background(), s)
			if err != nil || first == nil || len(f.packets) != 1 {
				t.Fatal("first press missing factual result", first, err)
			}
			before := first.GetLastSpellOperation()
			if before == nil || before.GetOperationRevision() == 0 || before.GetPhase() != "transport_unconfirmed_no_retry" {
				t.Fatal("first UNKNOWN lost", first)
			}
			f.failSend = false
			second, err := test.invoke(context.Background(), s)
			if err != nil || second == nil || len(f.packets) != 2 || second.GetLastSpellOperation().GetOperationRevision() == before.GetOperationRevision() {
				t.Fatal("new intentional press blocked or reused original identity", second, err, f.packets)
			}
			// The new public list is checked through protobuf reflection so this
			// same causal test can also run on the pre-change schema.
			field := second.ProtoReflect().Descriptor().Fields().ByName("spell_presses")
			if field == nil {
				t.Fatal("no per-press public custody list")
			}
			found := false
			rows := second.ProtoReflect().Get(field).List()
			for i := 0; i < rows.Len(); i++ {
				op := rows.Get(i).Message().Interface().(*actionsv1.SpellOperation)
				if op.OperationRevision == before.OperationRevision {
					found = true
					if op.Phase != "transport_unconfirmed_no_retry" || op.TransportWritten || op.ServerCastGo {
						t.Fatal("earlier UNKNOWN overwritten by later press", op)
					}
				}
			}
			if !found {
				t.Fatal("earlier UNKNOWN disappeared", second)
			}
			// The realm may reject the new press. Its count must not make
			// the earlier ambiguous transport look rejected or successful.
			failure := []byte{2}
			failure = binary.LittleEndian.AppendUint32(failure, test.spell)
			failure = append(failure, 9)
			if _, err = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
				t.Fatal(err)
			}
			current := s.stateLocked()
			rows = current.ProtoReflect().Get(field).List()
			oldFound, newFound := false, false
			for i := 0; i < rows.Len(); i++ {
				op := rows.Get(i).Message().Interface().(*actionsv1.SpellOperation)
				if op.OperationRevision == before.OperationRevision {
					oldFound = true
					if op.Phase != "transport_unconfirmed_no_retry" || op.ServerCastGo || op.EffectObserved {
						t.Fatal("new rejection rewrote earlier UNKNOWN", op)
					}
				}
				if op.OperationRevision == second.GetLastSpellOperation().OperationRevision {
					newFound = true
					if op.Phase != "server_rejected_no_replay" || op.ServerCastGo || op.EffectObserved {
						t.Fatal("new press did not retain actual server rejection", op)
					}
				}
			}
			if !oldFound || !newFound || len(f.packets) != 2 {
				t.Fatal("server result lost a press or caused automatic retry", current, f.packets)
			}
		})
	}
}

func TestTypedSpellPressKeepsExplicitStopAndBodyBinding(t *testing.T) {
	s, f := blockedPressRig(t)
	s.closed = true
	if _, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, TargetGuid: 1}); err == nil || len(f.packets) != 0 {
		t.Fatal("closed owner session accepted a press", err)
	}
	s.closed = false
	if _, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{SessionId: "replaced", SelfGuid: s.selfGUID, SpellId: 2050, TargetGuid: 1}); err == nil || len(f.packets) != 0 {
		t.Fatal("foreign session accepted", err)
	}
	if _, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: 99, SpellId: 2050, TargetGuid: 1}); err == nil || len(f.packets) != 0 {
		t.Fatal("foreign body accepted", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.CastHeal(ctx, &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, TargetGuid: 1}); err == nil || len(f.packets) != 0 {
		t.Fatal("canceled press was sent", err)
	}
}

func TestTypedPressCounterWrapTransmitsAndRetainsUnknownCustody(t *testing.T) {
	s, f := blockedPressRig(t)
	request := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, TargetGuid: 1}
	// The first write has an uncertain transport result. A subsequent intentional
	// press must remain possible even after the native byte counter wraps.
	f.failSend = true
	first, err := s.CastHeal(context.Background(), request)
	if err != nil || first.GetLastSpellOperation().GetPhase() != "transport_unconfirmed_no_retry" {
		t.Fatal("missing original uncertain write", first, err)
	}
	original := s.castPresses[0]
	originalRevision := original.view.OperationRevision
	f.failSend = false
	for i := 1; i < 300; i++ {
		out, err := s.CastHeal(context.Background(), request)
		if err != nil || out == nil || len(f.packets) != i+1 || len(s.castPresses) != i+1 {
			t.Fatal("distinct press suppressed", i, out, err, len(f.packets), len(s.castPresses))
		}
		packet := f.packets[i]
		if packet.Opcode != opcode.CMSGCastSpell || packet.Payload[0] != byte(i+1) || binary.LittleEndian.Uint32(packet.Payload[1:]) != request.SpellId {
			t.Fatal("counter wrap changed chosen button or packet", i, packet)
		}
	}
	wrapped := s.castPresses[256]
	if len(f.packets) != 300 || original.view.OperationRevision != originalRevision || original.view.Phase != "transport_unconfirmed_no_retry" || original.view.TransportWritten || !original.view.CorrelationAmbiguous || !wrapped.view.CorrelationAmbiguous {
		t.Fatal("wrapped count overwrote original custody or concealed ambiguity", original.view.String(), wrapped.view.String(), len(f.packets))
	}
	// Count1 can refer to either generation. A real parser must report the
	// ambiguity instead of assigning a rejection to one of those presses.
	failure := binary.LittleEndian.AppendUint32([]byte{1}, request.SpellId)
	failure = append(failure, 9)
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
		t.Fatal(err)
	}
	out := s.stateLocked()
	if out.GetSpellPressAmbiguousResults() != 1 || !out.GetSpellPressesTruncated() || len(out.GetSpellPresses()) != 64 || len(s.castPresses) != 300 || original.view.Phase != "transport_unconfirmed_no_retry" || original.view.ServerFailureKnown || wrapped.view.ServerFailureKnown || len(f.packets) != 300 {
		t.Fatal("ambiguous result falsely settled or replayed a press", out, original.view.String(), wrapped.view.String())
	}
}

func TestResurrectionPressUsesExplicitCorpseTargetAndKeepsPatient(t *testing.T) {
	for _, corpse := range []uint64{0, 0xf101000000000007} {
		t.Run(fmt.Sprintf("target-%x", corpse), func(t *testing.T) {
			s, f := blockedPressRig(t)
			request := &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2006, TargetGuid: 3, CastTargetGuid: corpse}
			out, err := s.ResurrectOnce(context.Background(), request)
			if err != nil || out == nil || len(f.packets) != 1 {
				t.Fatal("resurrection press was suppressed", out, err, f.packets)
			}
			wantTarget, wantMask := corpse, uint32(0x8000)
			if corpse == 0 {
				wantTarget, wantMask = request.TargetGuid, 2
			}
			payload := f.packets[0].Payload
			actualTarget, _, parseError := readGUID(payload[10:])
			if parseError != nil || binary.LittleEndian.Uint32(payload[6:]) != wantMask || actualTarget != wantTarget || s.castPresses[0].owner != request.TargetGuid || out.GetLastSpellOperation().GetTargetGuid() != wantTarget {
				t.Fatal("patient receipt and Lua's exact wire target conflated", out, f.packets, parseError)
			}
		})
	}
}

// Exercise the actual native writer and server parser rather than replacing
// obsolete gameplay permission tests with a successful no-op expectation.
func assertTypedPressAndServerRejection(t *testing.T, s *Service, f *fakeSession, spell uint32, press func() (*actionsv1.State, error)) {
	t.Helper()
	before := len(f.packets)
	out, err := press()
	if err != nil || out == nil || len(f.packets) != before+1 {
		t.Fatal("Lua-selected press was not physically transmitted", out, err, f.packets)
	}
	packet := f.packets[before]
	offset := 1
	if packet.Opcode == opcode.CMSGUseItem {
		offset = 3
	} else if packet.Opcode != opcode.CMSGCastSpell {
		t.Fatal("unexpected press opcode", packet)
	}
	if binary.LittleEndian.Uint32(packet.Payload[offset:]) != spell {
		t.Fatal("wrong selected spell", packet)
	}
	revision := out.GetLastSpellOperation().GetOperationRevision()
	failure := binary.LittleEndian.AppendUint32([]byte{s.castCount}, spell)
	failure = append(failure, 9)
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
		t.Fatal(err)
	}
	out = s.stateLocked()
	op := out.GetLastSpellOperation()
	if op.GetOperationRevision() != revision || !op.GetServerFailureKnown() || op.GetServerFailure() != 9 || (op.GetPhase() != "server_rejected_no_replay" && op.GetPhase() != "observed_control_clear_effect_unverified") || op.GetEffectObserved() || len(f.packets) != before+1 {
		t.Fatal("actual rejection was lost or automatically replayed", out, f.packets)
	}
}
