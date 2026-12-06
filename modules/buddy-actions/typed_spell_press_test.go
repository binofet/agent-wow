package buddyactions

import (
	"context"
	"encoding/binary"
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
