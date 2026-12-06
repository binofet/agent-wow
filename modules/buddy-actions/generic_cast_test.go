package buddyactions

import (
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func genericCastRig(t *testing.T) (*Service, *fakeSession, func(time.Duration)) {
	s, f, advance := rig(t)
	s.sessionID = "generic-live-body"
	s.encounterVisit = encounterVisit{revision: 1, bound: true, mapID: f.world.Self.MapId}
	f.world.VisitRevision = 1
	// Spellbook baseline exists BEFORE later learned events, like a running actor.
	s.applySpellbookLocked(map[uint32]bool{133: true})
	return s, f, advance
}
func genericRequest(s *Service, id uint32) *actionsv1.CastSpellRequest {
	return &actionsv1.CastSpellRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, SpellId: id}
}
func genericGo(s *Service, id uint32, target *actionsv1.SpellCastTargets) []byte {
	p := append(packedGUID(s.selfGUID), packedGUID(s.selfGUID)...)
	p = append(p, s.castCount)
	p = binary.LittleEndian.AppendUint32(p, id)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = binary.LittleEndian.AppendUint32(p, 1)
	p = append(p, 0, 0) // zero hits, zero misses is valid for area/implicit casts
	if target != nil && target.Mask&0x40 != 0 {
		p = binary.LittleEndian.AppendUint32(p, 0x40)
		p = append(p, 0)
		p = binary.LittleEndian.AppendUint32(p, math.Float32bits(target.Destination.X))
		p = binary.LittleEndian.AppendUint32(p, math.Float32bits(target.Destination.Y))
		p = binary.LittleEndian.AppendUint32(p, math.Float32bits(target.Destination.Z))
	} else {
		p = binary.LittleEndian.AppendUint32(p, 0)
	}
	return p
}

func TestCastSpellLearnsNewGroundImplicitAndUncataloguedSpellsInRunningActor(t *testing.T) {
	s, f, _ := genericCastRig(t)
	ctx := context.Background()
	for _, id := range []uint32{2120, 10, 1449, 4000000000} {
		beforePress := len(f.packets)
		if _, err := s.CastSpell(ctx, genericRequest(s, id)); err != nil || len(f.packets) != beforePress+1 {
			t.Fatal("unlearned Lua press was vetoed", err)
		}
		reject := healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, id)
		s.OnPacket(ctx, reject)
		if !s.supportOp.view.ServerFailureKnown {
			t.Fatal("realm rejection not retained")
		}

		payload := binary.LittleEndian.AppendUint32(nil, id)
		payload = append(payload, 0, 0)
		if _, err := s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGLearnedSpell, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		r := genericRequest(s, id)
		if id == 2120 || id == 10 {
			r.Targets = &actionsv1.SpellCastTargets{Mask: 64, Destination: &actionsv1.SpellCastLocation{X: 1, Y: 2, Z: 3}}
		}
		before := len(f.packets)
		st, err := s.CastSpell(ctx, r)
		if err != nil || len(f.packets) != before+1 || !st.CastPending || !st.LastSpellOperation.TransportWritten {
			t.Fatal(id, st, err)
		}
		p := f.packets[before]
		wantLen := 10
		if r.Targets != nil {
			wantLen = 23
		}
		if p.Opcode != opcode.CMSGCastSpell || len(p.Payload) != wantLen || binary.LittleEndian.Uint32(p.Payload[1:]) != id {
			t.Fatal("wrong learned transport", p)
		}
		// Every actual learned cast is cancellable even before any server response.
		if st.LastSpellOperation.OperationRevision == 0 || st.LastSpellOperation.VisitId != 1 {
			t.Fatal("missing exact lifecycle identity", st)
		}
		if _, err = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: genericGo(s, id, r.Targets)}); err != nil {
			t.Fatal(err)
		}
		if id == 4000000000 && (!s.state.CastPending || s.supportOp.view.Phase != "waiting_channel_observation") {
			t.Fatal("missing metadata GO incorrectly established no channel", s.stateLocked())
		}
		if id == 10 || id == 4000000000 { // Known and newly observed channels keeps channel custody after GO, then observed end resolves.
			_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.MSGChannelStart, Payload: selfCastChannelPacket(s.selfGUID, id, 8000)})
			_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.MSGChannelUpdate, Payload: selfCastChannelPacket(s.selfGUID, 0)})
		}
		st = state(t, s)
		if st.CastPending || st.LastSpellOperation.EffectObserved || !st.LastSpellOperation.ServerCastGo {
			t.Fatal("GO invented effect or retained ordinary custody", id, st)
		}
	}
}

func TestCastSpellDoesNotApplySpecializedGameplayAdmission(t *testing.T) {
	s, f, _ := genericCastRig(t)
	r := genericRequest(s, 133)
	f.world.Self.Alive = false
	f.world.Self.Health = 0
	f.world.Self.Power = 0
	f.world.Self.ShapeshiftForm = 31
	f.world.Self.MovementFlags = 1
	s.state.Moving = true
	s.state.InteractionOwner = "training"
	s.interactionUntil = s.now().Add(time.Minute)
	s.nextHeal = s.now().Add(time.Minute)
	s.nextAssist = s.nextHeal
	if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 1 {
		t.Fatal("native gameplay pre-judgment", err, f.packets)
	}
	if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 2 || s.castPresses[0].count == s.castPresses[1].count {
		t.Fatal("new distinct press was vetoed", err)
	}
}

func TestCastSpellBindsTransportBodyButDoesNotGateVisitTargetsOrEarlierUnknown(t *testing.T) {
	for _, kind := range []string{"old session", "foreign self", "stale visit", "unseen unit", "unseen item"} {
		t.Run(kind, func(t *testing.T) {
			s, f, _ := genericCastRig(t)
			r := genericRequest(s, 133)
			switch kind {
			case "old session":
				r.SessionId = "old"
			case "foreign self":
				r.SelfGuid = 3
			case "stale visit":
				r.VisitId = 2
			case "unseen unit":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: 999}
			case "unseen item":
				r.Targets = &actionsv1.SpellCastTargets{Mask: 16, ItemGuid: 0x4000000000000099}
			}
			out, err := s.CastSpell(context.Background(), r)
			if kind == "old session" || kind == "foreign self" {
				if status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
					t.Fatal("transport identity not bound", out, err)
				}
				return
			}
			if err != nil || len(f.packets) != 1 || !out.LastSpellOperation.TransportWritten {
				t.Fatal("non-wire observation vetoed press", out, err)
			}
		})
	}
	s, f, _ := genericCastRig(t)
	r := genericRequest(s, 133)
	r.Targets = &actionsv1.SpellCastTargets{Mask: 2, ObjectGuid: 4}
	f.failSend = true
	first, err := s.CastSpell(context.Background(), r)
	if err != nil || !first.LastSpellOperation.TransportOutcomeUnknown {
		t.Fatal(first, err)
	}
	old := s.supportOp
	before := proto.Clone(&old.view)
	f.failSend = false
	if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 2 || old.count == s.supportOp.count {
		t.Fatal("earlier UNKNOWN vetoed new press", err)
	}
	rejected := healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, 133)
	s.OnPacket(context.Background(), rejected)
	if !proto.Equal(before, &old.view) || !s.supportOp.view.ServerFailureKnown || s.supportOp.view.EffectObserved {
		t.Fatal("new rejection settled older UNKNOWN", &old.view, &s.supportOp.view)
	}
}

func TestCastSpellArcaneExplosionWhileBodyMovingUsesNormalTransport(t *testing.T) {
	s, f, _ := genericCastRig(t)
	s.applySpellbookLocked(map[uint32]bool{1449: true})
	s.bodyMoving = true
	s.state.Moving = true
	f.world.Self.MovementFlags = 1
	st, err := s.CastSpell(context.Background(), genericRequest(s, 1449))
	if err != nil || len(f.packets) != 1 || len(f.packets[0].Payload) != 10 || !st.CastPending {
		t.Fatal(st, err, f.packets)
	}
	if !s.bodyMoving || !st.Moving {
		t.Fatal("cast altered normal movement intent", st)
	}
}

func TestCastSpellLocalOversizeFailsBeforeNativeReservation(t *testing.T) {
	s, f, _ := genericCastRig(t)
	r := genericRequest(s, 133)
	r.Targets = &actionsv1.SpellCastTargets{Mask: 0x2000, StringTarget: strings.Repeat("x", 10225)}
	if _, err := s.CastSpell(context.Background(), r); status.Code(err) != codes.InvalidArgument || len(f.packets) != 0 || s.state.CastPending || s.supportOp != nil {
		t.Fatal("oversize became unknown physical write", err, s.stateLocked(), f.packets)
	}
	r.Targets.StringTarget = r.Targets.StringTarget[:10224]
	if _, err := s.CastSpell(context.Background(), r); err != nil || len(f.packets) != 1 || len(f.packets[0].Payload) != 10235 {
		t.Fatal(err, f.packets)
	}
}
