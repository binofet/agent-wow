package buddyactions

import (
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"testing"
	"time"
)

func TestCastPressFullCrowdControlSnapshotMatchesNonLastRow(t *testing.T) {
	for _, beforeGO := range []bool{false, true} {
		s, _, _, _ := polymorphFixture(t)
		s.mu.Lock()
		_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 118, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: sheepTarget}}, "polymorph", nil)
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		full := sheepAura(sheepTarget, s.selfGUID, 118, 20000)
		full[len(packedGUID(sheepTarget))+5] = 0xa1
		extra := buffAura(sheepTarget, 9, 9, 17, 10000)
		full = append(full, extra[len(packedGUID(sheepTarget)):]...)
		if beforeGO {
			emitPolymorph(s, opcode.SMSGAuraUpdateAll, full)
		}
		emitPolymorph(s, opcode.SMSGSpellGo, polymorphGo(s.castCount, s.selfGUID, sheepTarget, true))
		if !beforeGO {
			emitPolymorph(s, opcode.SMSGAuraUpdateAll, full)
		}
		if !s.supportOp.view.EffectObserved || s.state.CastPending || s.supportOp.controlAura.spell != 118 {
			t.Fatal("full snapshot lost uniquely owned non-last aura", beforeGO, &s.supportOp.view, s.supportOp.controlAura)
		}
	}
}
func TestCastPressDeadlineKeepsExactLaterCountedFacts(t *testing.T) {
	for _, code := range []uint32{opcode.SMSGCastFailed, opcode.SMSGSpellStart, opcode.SMSGSpellGo} {
		s, f, advance := genericCastRig(t)
		f.failSend = true
		if _, err := s.CastSpell(context.Background(), genericRequest(s, 133)); err != nil {
			t.Fatal(err)
		}
		op := s.supportOp
		advance(op.until.Sub(s.now()) + time.Millisecond)
		s.stateLocked()
		var p *modv1.WorldPacket
		if code == opcode.SMSGCastFailed {
			p = healingRejectionPacket(code, s.selfGUID, op.count, 133)
		} else {
			data := genericGo(s, 133, nil)
			if code == opcode.SMSGSpellStart {
				_, _, _, off, _ := castEvent(data)
				data = append(append([]byte(nil), data[:off+8]...), data[off+10:]...)
			}
			p = &modv1.WorldPacket{Opcode: code, Payload: data}
		}
		s.OnPacket(context.Background(), p)
		if !op.view.TransportOutcomeUnknown || code == opcode.SMSGCastFailed && !op.view.ServerFailureKnown || code == opcode.SMSGSpellStart && !op.view.ServerCastStart || code == opcode.SMSGSpellGo && !op.view.ServerCastGo || op.view.EffectObserved {
			t.Fatal("deadline discarded exact later server fact", code, &op.view)
		}
	}
}
func TestCastPressCounterReuseAfter300DefinitiveRejections(t *testing.T) {
	s, f, _ := genericCastRig(t)
	for i := 0; i < 300; i++ {
		out, err := s.CastSpell(context.Background(), genericRequest(s, 133))
		if err != nil {
			t.Fatal(i, err)
		}
		if out.LastSpellOperation.CorrelationAmbiguous {
			t.Fatal("terminal history caused permanent counter ambiguity", i, out.LastSpellOperation)
		}
		s.OnPacket(context.Background(), healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 133))
		if !s.supportOp.view.ServerFailureKnown || s.supportOp.view.ServerFailure != 47 {
			t.Fatal("new exact server rejection was not recorded", i, &s.supportOp.view)
		}
	}
	if len(f.packets) != 300 || len(s.castPresses) != 300 {
		t.Fatal("presses were suppressed or history discarded", len(f.packets), len(s.castPresses))
	}
}
func TestCastPressCounterReuseKeeps300UnresolvedUnknownsAmbiguous(t *testing.T) {
	s, f, _ := genericCastRig(t)
	f.failSend = true
	for i := 0; i < 300; i++ {
		if _, err := s.CastSpell(context.Background(), genericRequest(s, 133)); err != nil {
			t.Fatal(err)
		}
	}
	old := s.castPresses[43]
	before := proto.Clone(&old.view)
	s.OnPacket(context.Background(), healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 133))
	if len(f.packets) != 300 || len(s.castPresses) != 300 || !s.supportOp.view.CorrelationAmbiguous || s.supportOp.view.ServerFailureKnown || !proto.Equal(before, &old.view) {
		t.Fatal("ambiguous byte wrap guessed an older UNKNOWN", &s.supportOp.view)
	}
}
func TestCastPressReceiptCannotCrossActualBodyOrVisitReplacement(t *testing.T) {
	for _, replace := range []string{"session", "self", "visit"} {
		s, f, _ := genericCastRig(t)
		f.failSend = true
		s.CastSpell(context.Background(), genericRequest(s, 133))
		op := s.supportOp
		before := proto.Clone(&op.view)
		p := genericGo(s, 133, nil)
		switch replace {
		case "session":
			s.sessionID = "replacement"
		case "self":
			s.selfGUID++
		case "visit":
			v := binary.LittleEndian.AppendUint32(nil, f.world.Self.MapId)
			v = append(v, make([]byte, 16)...)
			s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: v})
			before = proto.Clone(&op.view)
		}
		s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
		if op.view.ServerCastGo || op.view.EffectObserved || !proto.Equal(before, &op.view) {
			t.Fatal("replacement acquired an older receipt", replace, &op.view)
		}
	}
}

func TestCastPressLateGORequiresSubsequentFreshOwnAura(t *testing.T) {
	s, f, advance := genericCastRig(t)
	s.applySpellbookLocked(map[uint32]bool{1784: true})
	f.failSend = true
	s.mu.Lock()
	_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 1784, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: s.selfGUID}}, "stealth", nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	op := s.supportOp
	goPacket := creationGo(s, 1784)
	advance(6 * time.Second)
	s.stateLocked()
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: buffAura(s.selfGUID, s.selfGUID, 2, 1784, 20000)})
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goPacket})
	if !op.view.ServerCastGo || op.view.EffectObserved || !op.view.TransportOutcomeUnknown {
		t.Fatal("late GO reused old cached aura or lost execution/UNKNOWN", &op.view)
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: buffAura(s.selfGUID, s.selfGUID, 2, 1784, 20000)})
	if !op.view.EffectObserved || !op.view.TransportOutcomeUnknown || op.view.Phase != "confirmed_aura" {
		t.Fatal("fresh post-GO own aura did not confirm separately from UNKNOWN", &op.view)
	}
}
func TestCastPressHealLogRequiresActualGOHit(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	learn(s)
	s.mu.Lock()
	_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2050, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "heal", nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	start := healReceiptCast(false, s.castCount, ownerGUID)
	_, _, _, off, _ := castEvent(start)
	miss := append(append([]byte(nil), start[:off+8]...), 0, 1)
	miss = binary.LittleEndian.AppendUint64(miss, ownerGUID)
	miss = append(miss, 1)
	miss = append(miss, start[off+8:]...)
	deliverHealReceiptPacket(t, s, opcode.SMSGSpellGo, miss)
	deliverHealReceiptPacket(t, s, opcode.SMSGSpellheallog, healReceiptLog(ownerGUID, s.selfGUID, 2050, 40, 0, 0))
	if !s.supportOp.view.ServerCastGo || s.supportOp.view.EffectObserved {
		t.Fatal("MISS became an attributed direct heal", &s.supportOp.view)
	}
}

func TestCastPressRejectedResurrectionRetiresOnlyItsDerivedPatientBinding(t *testing.T) {
	for _, oldUnknown := range []bool{false, true} {
		s, f, _ := genericCastRig(t)
		press := func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 2006, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: ownerGUID}}, "resurrect", func(op *supportAttempt) { op.owner = ownerGUID; op.resurrectionEffect = 18 })
			if err != nil {
				t.Fatal(err)
			}
		}
		if oldUnknown {
			f.failSend = true
			press()
			f.failSend = false
		}
		press()
		s.OnPacket(context.Background(), healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 2006))
		if s.resurrectionBindings[ownerGUID] != oldUnknown {
			t.Fatal("rejection retained own binding or erased older UNKNOWN", oldUnknown, s.resurrectionBindings)
		}
	}
}

func TestCastPressReopenedCCAuraWindowActuallyExpires(t *testing.T) {
	s, _, advance, _ := polymorphFixture(t)
	s.mu.Lock()
	_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 118, Targets: &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: sheepTarget}}, "polymorph", nil)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	op := s.supportOp
	advance(5 * time.Second)
	s.stateLocked()
	emitPolymorph(s, opcode.SMSGSpellGo, polymorphGo(s.castCount, s.selfGUID, sheepTarget, true))
	if !s.state.CastPending || op.view.Phase != "waiting_control_aura" || !op.view.ServerCastGo {
		t.Fatal("late GO did not open factual aura window", &op.view)
	}
	advance(4 * time.Second)
	s.stateLocked()
	if s.state.CastPending || op.view.Phase != "outcome_unconfirmed_no_retry" || !op.view.ServerCastGo || op.view.EffectObserved {
		t.Fatal("expired independent aura window left sticky pending or lost GO", &op.view)
	}
}
func TestCastPressExactResurrectionExecuteOutweighsMissingPatientHit(t *testing.T) {
	const patient, corpse = uint64(31), uint64(0xf1010000000008ac)
	s, _, _ := genericCastRig(t)
	s.mu.Lock()
	_, err := s.castPressLocked(context.Background(), &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, SpellId: 10324, Targets: &actionsv1.SpellCastTargets{Mask: 0x8000, ObjectGuid: corpse}}, "resurrect", func(op *supportAttempt) { op.owner = patient; op.resurrectionEffect = 113 })
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	header := smiteEvent(false, s.castCount, corpse)
	_, _, _, off, _ := castEvent(header)
	binary.LittleEndian.PutUint32(header[off-4:], 10324)
	goPacket := append(append([]byte(nil), header[:off+8]...), 0, 0)
	goPacket = binary.LittleEndian.AppendUint32(goPacket, 0x8000)
	goPacket = append(goPacket, packedGUID(corpse)...)
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goPacket})
	op := s.supportOp
	if !op.view.ServerCastGo || op.view.EffectObserved {
		t.Fatal("GO alone became offer", &op.view)
	}
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpelllogexecute, Payload: resurrectionExecute(s.selfGUID, 10324, 113, patient)})
	if !op.view.EffectObserved || op.view.Phase != "confirmed_resurrection_offer_effect" || s.state.CastPending {
		t.Fatal("exact offer execution was hidden behind absent GO hit", &op.view)
	}
}
