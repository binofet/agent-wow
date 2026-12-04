package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestPickLockBindsLearnedSpellAndLootWindowToExactObservedChest(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = "rook-lockpicking"
	ctx := context.Background()
	learnSpells(s, pickLockSpell)
	f.world.Self.ClassKnown, f.world.Self.ClassId = true, 4
	f.world.VisitRevision = 9
	p := f.world.Self
	s.encounterVisit = encounterVisit{revision: f.world.VisitRevision, mapID: p.MapId, bound: true}
	chest := &worldv1.GameObjectState{
		Guid: uint64(0xf110)<<48 | uint64(75295)<<24 | 1, Entry: 75295,
		Present: true, TypeKnown: true, GameObjectType: 3,
		MapKnown: true, MapId: p.MapId, PositionKnown: true,
		X: p.X + 2, Y: p.Y, Z: p.Z, FlagsKnown: true, Flags: 2, StateKnown: true, State: 1,
	}
	f.world.QuestObjects = []*worldv1.GameObjectState{chest}
	f.world.SelfSkillsKnown = true
	f.world.SelfSkills = []*worldv1.SkillState{{SkillId: lockpickingSkill, Value: 0}}
	req := &actionsv1.PickLockRequest{SessionId: s.sessionID, TargetGuid: chest.Guid}
	if _, err := s.PickLock(ctx, req); err == nil || countPackets(f, opcode.CMSGCastSpell) != 0 {
		t.Fatal("unqualified rogue sent a cast")
	}
	f.world.SelfSkills[0].Value = 1
	s.state.CastPending = true
	if _, err := s.PickLock(ctx, req); err == nil || len(f.packets) != 0 {
		t.Fatal("Pick Lock interrupted another prepared action", err, f.packets)
	}
	s.state.CastPending = false
	result, err := s.PickLock(ctx, req)
	receipt := result.GetLastSpellOperation()
	if err != nil || !receipt.GetTransportWritten() || receipt.GetVisitId() != f.world.VisitRevision || receipt.GetOperationRevision() == 0 {
		t.Fatal("qualified rogue could not send Pick Lock", result, err)
	}
	packet := f.packets[len(f.packets)-1]
	if packet.Opcode != opcode.CMSGCastSpell || binary.LittleEndian.Uint32(packet.Payload[6:]) != 0x800 {
		t.Fatal("expected gameobject spell target", packet)
	}
	body := make([]byte, 14)
	body[8] = 6
	binary.LittleEndian.PutUint64(body, chest.Guid+1)
	_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGLootResponse, Payload: body})
	if s.supportOp.view.EffectObserved {
		t.Fatal("unrelated loot response confirmed the chest")
	}
	binary.LittleEndian.PutUint64(body, chest.Guid)
	_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGLootResponse, Payload: body})
	if s.supportOp.view.Phase != "confirmed_loot_window" || s.state.CastPending {
		t.Fatal("chest was not confirmed by its matching response", s.supportOp.view.Phase)
	}
	late, err := s.Status(ctx, &emptypb.Empty{})
	if err != nil || late.GetLastSpellOperation().GetOperationRevision() != receipt.OperationRevision ||
		late.GetLastSpellOperation().GetVisitId() != receipt.VisitId || !late.GetLastSpellOperation().GetEffectObserved() {
		t.Fatal("read-only public status lost the exact acknowledged receipt", late, err)
	}

	priorRevision := receipt.OperationRevision
	for _, tc := range []struct {
		name     string
		serverGo bool
		transfer bool
	}{
		{"same visit after spell go", true, false},
		{"world transfer while cast pending", false, true},
		{"world transfer between spell go and loot", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt, err := s.PickLock(ctx, req)
			op := attempt.GetLastSpellOperation()
			if err != nil || op.GetOperationRevision() <= priorRevision || op.GetVisitId() != f.world.VisitRevision {
				t.Fatal("new cast reused old receipt identity", attempt, err)
			}
			priorRevision = op.OperationRevision
			if tc.serverGo {
				event := genericGo(s, pickLockSpell, nil)
				event = binary.LittleEndian.AppendUint32(event[:len(event)-4], 0x800)
				event = append(event, packedGUID(chest.Guid)...)
				_, err = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: event})
				if err != nil || s.state.CastPending || s.supportOp.view.Phase != "server_cast_go_effect_unverified" {
					t.Fatal("spell GO lost open loot receipt", s.supportOp.view.Phase, err)
				}
			}
			if tc.transfer {
				world := make([]byte, 20)
				binary.LittleEndian.PutUint32(world, p.MapId)
				if _, err := s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: world}); err != nil {
					t.Fatal(err)
				}
				f.world.VisitRevision++
			}
			_, _ = s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGLootResponse, Payload: body})
			view, err := s.Status(ctx, &emptypb.Empty{})
			latest := view.GetLastSpellOperation()
			want := "confirmed_loot_window"
			if tc.transfer {
				want = "world_transfer_outcome_unconfirmed"
			}
			if err != nil || view.GetCastPending() || latest.GetPhase() != want || latest.GetEffectObserved() == tc.transfer ||
				latest.GetOperationRevision() != op.OperationRevision || latest.GetVisitId() != op.VisitId {
				t.Fatal("matching loot showed the wrong visit effect", latest, err)
			}
		})
	}

	snapshotReads := 0
	s.session = &thermapluggTestSession{fakeSession: f, onSnapshot: func() {
		snapshotReads++
		if snapshotReads == 2 {
			f.world.VisitRevision++
		}
	}}
	casts := countPackets(f, opcode.CMSGCastSpell)
	if _, err := s.PickLock(ctx, req); err == nil || snapshotReads < 2 || countPackets(f, opcode.CMSGCastSpell) != casts {
		t.Fatal("expected visit replacement during native checks to reject without a cast", snapshotReads, err)
	}
}
