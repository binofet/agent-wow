package buddyactions

import (
	"context"
	"encoding/binary"
	"fmt"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func pressBuff(t *testing.T, s *Service, spell uint32) *actionsv1.State {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: spell, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: s.selfGUID}}, "buff", nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func TestCastPressBuffLegacyViewRequiresBothActualGOAndAura(t *testing.T) {
	for _, auraFirst := range []bool{false, true} {
		s, f, _ := buffRig(t, 5, 1243)
		out := pressBuff(t, s, 1243)
		if out.LastBuff == nil || s.buffOp == nil || out.LastBuff.SpellId != 1243 || !out.LastBuff.TransportWritten {
			t.Fatal("common typed buff lost its public legacy receipt", out)
		}
		if !auraFirst {
			s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: buffGo(s, s.selfGUID)})
			if s.buffOp.view.AuraConfirmed || s.state.BuffsConfirmed != 0 || s.supportOp.view.Phase != "waiting_buff_aura" || !s.state.CastPending {
				t.Fatal("GO invented aura")
			}
		}
		confirmBuff(t, s, auraFirst)
		s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: buffGo(s, s.selfGUID)})
		if !s.buffOp.view.ServerCastGo || !s.buffOp.view.AuraConfirmed || s.buffOp.view.Phase != "confirmed" || s.state.BuffsConfirmed != 1 || !s.supportOp.view.EffectObserved || s.state.CastPending || s.supportOp.view.Phase != "confirmed_aura" || len(buffCasts(f)) != 1 {
			t.Fatal("actual GO+aura lost from legacy/per-press receipts", s.buffOp, s.supportOp)
		}
	}
}

func TestCastPressBuffAuraCannotChooseBetweenRepeatedUnknownPresses(t *testing.T) {
	s, f, _ := buffRig(t, 5, 1243)
	f.failSend = true
	pressBuff(t, s, 1243)
	old := s.supportOp
	before := proto.Clone(&old.view)
	f.failSend = false
	pressBuff(t, s, 1243)
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: buffGo(s, s.selfGUID)})
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: buffAura(s.selfGUID, s.selfGUID, 7, 1243, 600000)})
	if s.supportOp.view.EffectObserved || old.view.EffectObserved || s.buffOp.view.AuraConfirmed || s.state.BuffsConfirmed != 0 || !proto.Equal(before, &old.view) {
		t.Fatal("countless aura was assigned to one of two presses", old, s.supportOp, s.buffOp)
	}
}
func TestCastPressHealRetainsExactGOAndEffectiveLogProjection(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	learn(s)
	s.mu.Lock()
	out, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "heal", nil)
	s.mu.Unlock()
	if err != nil || !out.CastPending {
		t.Fatal(out, err)
	}
	emit := func(op uint32, p []byte) {
		s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: p})
	}
	emit(opcode.SMSGSpellGo, healReceiptCast(true, s.castCount, 9))
	if !s.state.CastPending || s.supportOp.view.ServerCastGo {
		t.Fatal("wrong target settled exact heal")
	}
	emit(opcode.SMSGSpellStart, healReceiptCast(false, s.castCount, ownerGUID))
	emit(opcode.SMSGSpellGo, healReceiptCast(true, s.castCount, ownerGUID))
	if !s.state.CastPending || s.state.ServerCastStarts != 1 || s.state.ServerCastGo != 1 || s.supportOp.view.EffectObserved || s.supportOp.view.Phase != "waiting_heal_effect" {
		t.Fatal("lost heal counters or invented effect", &s.state, s.supportOp)
	}
	emit(opcode.SMSGSpellheallog, healReceiptLog(ownerGUID, s.selfGUID, 2050, 40, 20, 0))
	if s.state.CastPending || !s.supportOp.view.EffectObserved || s.supportOp.view.Phase != "confirmed_heal" {
		t.Fatal("lost actual direct heal effect", &s.state, s.supportOp)
	}
}

func TestCastPressResurrectionKeepsGOSeparateFromOfferEffect(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	learnSpells(s, 2006)
	s.mu.Lock()
	out, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2006, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "resurrect", func(op *supportAttempt) { op.owner = ownerGUID; op.resurrectionEffect = 18 })
	s.mu.Unlock()
	if err != nil || out.LastSpellOperation.EffectObserved {
		t.Fatal(out, err)
	}
	p := smiteEvent(true, s.castCount, ownerGUID)
	_, _, _, off, _ := castEvent(p)
	binary.LittleEndian.PutUint32(p[off-4:], 2006)
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
	if !s.supportOp.view.ServerCastGo || s.supportOp.view.EffectObserved || !s.state.CastPending || s.supportOp.view.Phase != "waiting_resurrection_effect" {
		t.Fatal("GO became resurrection effect", s.supportOp)
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpelllogexecute, Payload: resurrectionExecute(s.selfGUID, 2006, 18, ownerGUID)})
	if !s.supportOp.view.EffectObserved || s.supportOp.view.Phase != "confirmed_resurrection_offer_effect" || s.state.CastPending {
		t.Fatal("lost actual offer-effect receipt", s.supportOp)
	}
}

func TestCastPressUnknownControlRetiresOnlyFromActualAuraClear(t *testing.T) {
	s, f, _ := buffRig(t, 1, 59752)
	applyTestFear(s, 7399)
	a := s.buffAuras[s.selfGUID].slots[5]
	f.failSend = true
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("a", 64)))
	s.mu.Lock()
	out, err := s.castPressLocked(ctx, &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 59752, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: s.selfGUID}}, fearBreakCapability, func(op *supportAttempt) { op.breakAuraRevision = a.revision; op.breakAuraSlot = 5; op.breakAura = a })
	s.mu.Unlock()
	if err != nil || !out.LastSpellOperation.TransportOutcomeUnknown {
		t.Fatal(out, err)
	}
	stream := &meleeReceiptStream{}
	p := buffAura(s.selfGUID, 123, 5, 0, 0)
	s.OnPacket(grpc.NewContextWithServerTransportStream(context.Background(), stream), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: p})
	if s.supportOp.view.Phase != "observed_control_clear_effect_unverified" || s.supportOp.view.EffectObserved || !s.supportOp.view.TransportOutcomeUnknown {
		t.Fatal("actual clear invented success or erased write uncertainty", s.supportOp)
	}
	if len(modcb.PolicySpellEffects(stream.trailer)) != 1 {
		t.Fatal("actual control clear did not publish its original press receipt", stream.trailer)
	}
}

func TestDismountPressUsesCommonLedgerWithoutGameplayPermission(t *testing.T) {
	s, f, _ := genericCastRig(t)
	f.failSend = true
	first, err := s.CastSpell(context.Background(), genericRequest(s, 133))
	if err != nil || !first.LastSpellOperation.TransportOutcomeUnknown {
		t.Fatal(first, err)
	}
	old := s.supportOp
	before := proto.Clone(&old.view)
	f.failSend = false
	f.failSnapshot = true
	out, err := s.DismountGround(context.Background(), &actionsv1.DismountGroundRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID})
	if err != nil || len(f.packets) != 2 || f.packets[1].Opcode != opcode.CMSGCancelMountAura || len(f.packets[1].Payload) != 0 || out.LastSpellOperation.Capability != "dismount_ground" || !out.LastSpellOperation.TransportWritten || !proto.Equal(before, &old.view) {
		t.Fatal("explicit dismount was vetoed or changed an older UNKNOWN", out, err, f.packets)
	}
}

func TestCastPressEffectReceiptClosesOnDeadlineTransferAndPostGOFailure(t *testing.T) {
	for _, boundary := range []string{"deadline", "transfer", "post_go_failure"} {
		t.Run(boundary, func(t *testing.T) {
			s, f, advance := rig(t)
			s.sessionID = f.party.SessionId
			learn(s)
			s.mu.Lock()
			_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "heal", nil)
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, healReceiptCast(true, s.castCount, ownerGUID))
			switch boundary {
			case "deadline":
				advance(5 * time.Second)
			case "transfer":
				deliverHealReceiptPacket(t, s, opcode.SMSGTransferPending, make([]byte, 4))
			case "post_go_failure":
				p := healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 2050)
				deliverHealReceiptPacket(t, s, p.Opcode, p.Payload)
			}
			deliverHealReceiptPacket(t, s, opcode.SMSGSpellheallog, healReceiptLog(ownerGUID, s.selfGUID, 2050, 40, 20, 0))
			op := s.supportOp
			if op.view.EffectObserved || s.state.CastPending {
				t.Fatal("closed effect receipt became confirmed", &op.view)
			}
			if boundary == "post_go_failure" && (!op.view.ServerCastGo || !op.view.ServerFailureKnown || op.view.Phase != "server_cast_go_effect_unverified") {
				t.Fatal("later rejection erased actual GO", &op.view)
			}
		})
	}
}
func TestCastPressItemSourceAndImplicitSelfGOAreFactual(t *testing.T) {
	for _, item := range []bool{false, true} {
		t.Run(fmt.Sprint(item), func(t *testing.T) {
			s, _, _ := buffRig(t, 8, 12051)
			spell := uint32(12051)
			if item {
				spell = 42292
			}
			s.mu.Lock()
			req := &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: spell, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: s.selfGUID}}
			var err error
			const itemGUID = uint64(0x4000000000012345)
			if item {
				_, err = s.castItemPressLocked(context.Background(), req, fearBreakCapability, itemGUID, 13, nil)
			} else {
				_, err = s.castPressLocked(context.Background(), req, selfCastCapability, nil)
			}
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			p := creationGo(s, spell)
			if item {
				_, n, _ := readGUID(p)
				p = append(packedGUID(itemGUID), p[n:]...)
			}
			deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, p)
			if !s.supportOp.view.ServerCastGo || item && s.state.CastPending {
				t.Fatal("exact item/implicit self GO lost", &s.supportOp.view)
			}
		})
	}
}
func TestCastPressCreationPendingUntilActualNewInventory(t *testing.T) {
	s, f, _, r := itemCreationFixture(t)
	s.mu.Lock()
	_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: r.SpellId, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: s.selfGUID}}, "create_item", func(op *supportAttempt) {
		op.creation = &itemCreation{before: 3, mapID: f.world.Self.MapId}
		op.view.CreatedItemEntry = 2288
		op.view.BaselineInventoryRevision = 7
	})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, creationGo(s, r.SpellId))
	deliverHealReceiptPacket(t, s, opcode.SMSGItemPushResult, creationPush(s.selfGUID, 1, 2288, 6, 9))
	if !s.state.CastPending || s.supportOp.view.EffectObserved {
		t.Fatal("GO/push substituted for inventory proof", &s.supportOp.view)
	}
	f.world.InventoryRevision = 8
	f.world.InventoryBags[0].Slots[2].StackCount = 9
	s.observeItemCreationLocked(f.world)
	if s.state.CastPending || !s.supportOp.view.InventoryConfirmed || !s.supportOp.view.EffectObserved {
		t.Fatal("actual newer bag not projected", &s.supportOp.view)
	}
}

func TestCastPressCrowdControlKeepsGOPendingUntilOwnAura(t *testing.T) {
	for _, auraFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(auraFirst), func(t *testing.T) {
			s, _, _, _ := polymorphFixture(t)
			s.mu.Lock()
			_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 118, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: sheepTarget}}, "polymorph", nil)
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			aura := sheepAura(sheepTarget, s.selfGUID, 118, 20000)
			aura[len(packedGUID(sheepTarget))+5] = 0xa1
			if auraFirst {
				emitPolymorph(s, opcode.SMSGAuraUpdate, aura)
			}
			emitPolymorph(s, opcode.SMSGSpellGo, polymorphGo(s.castCount, s.selfGUID, sheepTarget, true))
			if !auraFirst {
				if !s.state.CastPending || s.supportOp.view.Phase != "waiting_control_aura" || s.supportOp.view.EffectObserved {
					t.Fatal("GO substituted for aura", &s.supportOp.view)
				}
				emitPolymorph(s, opcode.SMSGAuraUpdate, aura)
			}
			if s.state.CastPending || !s.supportOp.view.EffectObserved || s.supportOp.view.Phase != "confirmed_aura" {
				t.Fatal("real aura not projected", &s.supportOp.view)
			}
		})
	}
}
