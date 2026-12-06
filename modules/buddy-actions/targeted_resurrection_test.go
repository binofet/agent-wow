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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestTargetedResurrectionCastsLearnedRedemptionOnExactAllianceNonpartyTarget(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(*Service, *fakeSession, *worldv1.PlayerState, *actionsv1.ResurrectOnceRequest)
		target uint64
	}{
		{name: "alliance player", target: 7},
		{name: "alliance corpse only", target: 0xf10100000000003a, change: func(_ *Service, f *fakeSession, p *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) {
			f.world.NearbyPlayers = nil
			f.world.PlayerCorpses = []*worldv1.CorpseState{{Guid: 0xf10100000000003a, OwnerGuid: p.Guid, Present: true, MapKnown: true, PositionKnown: true, X: p.X, FlagsKnown: true, RaceKnown: true, RaceId: p.RaceId}}
		}},
		{name: "opposite faction", change: func(_ *Service, _ *fakeSession, p *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) {
			p.RaceId = 5
		}},
		{name: "unknown faction", change: func(_ *Service, _ *fakeSession, p *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) {
			p.RaceKnown = false
		}},
		{name: "alive", change: func(_ *Service, _ *fakeSession, p *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) {
			p.Alive, p.Health = true, 100
		}},
		{name: "out of range", change: func(_ *Service, _ *fakeSession, p *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) { p.X = 40 }},
		{name: "caster combat", change: func(_ *Service, f *fakeSession, _ *worldv1.PlayerState, _ *actionsv1.ResurrectOnceRequest) {
			f.world.Self.UnitFlags |= 0x80000
		}},
		{name: "unlearned rank", change: func(_ *Service, _ *fakeSession, _ *worldv1.PlayerState, r *actionsv1.ResurrectOnceRequest) {
			r.SpellId = 10322
		}},
		{name: "wrong session body", change: func(_ *Service, _ *fakeSession, _ *worldv1.PlayerState, r *actionsv1.ResurrectOnceRequest) {
			r.SelfGuid = 4
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, advance := rig(t)
			s.sessionID = "actions-test-body"
			f.world.Self.ClassId, f.world.Self.RaceKnown, f.world.Self.RaceId = 2, true, 1
			f.world.Self.BaseManaKnown, f.world.Self.BaseMana = true, 100
			p := proto.Clone(f.world.Owner).(*worldv1.PlayerState)
			p.Guid, p.RaceKnown, p.RaceId, p.Alive, p.Health = 7, true, 7, false, 0
			f.world.NearbyPlayers = []*worldv1.PlayerState{p}
			learnSpells(s, 7328)
			req := &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: 1, TargetGuid: p.Guid, SpellId: 7328}
			if tc.change != nil {
				tc.change(s, f, p, req)
			}
			toolkit, err := s.SpellToolkit(ctx, &emptypb.Empty{})
			if err != nil || !toolkit.GetTargetedResurrectionSupported() {
				t.Fatal("installed capability was not advertised", toolkit, err)
			}
			if tc.target != 0 && tc.target != p.Guid {
				req.CastTargetGuid = tc.target
			}
			if tc.name == "wrong session body" {
				if _, err := s.ResurrectOnce(ctx, req); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
					t.Fatal("foreign body accepted a press", err)
				}
				return
			}
			if tc.target == 0 {
				assertTypedPressAndServerRejection(t, s, f, req.SpellId, func() (*actionsv1.State, error) { return s.ResurrectOnce(ctx, req) })
				return
			}
			st, err := s.ResurrectOnce(ctx, req)
			op := st.GetLastSpellOperation()
			if err != nil || len(f.packets) != 1 || lastCast(f) != 7328 || op.GetTargetGuid() != tc.target || !op.GetTransportWritten() || op.GetEffectObserved() {
				t.Fatal("expected exactly one Redemption write", st, err, f.packets)
			}
			write := f.packets[0]
			target, _, _ := readGUID(write.Payload[10:])
			mask := binary.LittleEndian.Uint32(write.Payload[6:])
			if target != tc.target || (mask == 0x8000) != (tc.target != p.Guid) {
				t.Fatal("incorrect wire target", write)
			}
			advance(20 * time.Second)
			if next, err := s.ResurrectOnce(ctx, req); err != nil || countPackets(f, opcode.CMSGCastSpell) != 2 || next.GetLastSpellOperation().GetOperationRevision() == op.OperationRevision || op.GetEffectObserved() {
				t.Fatal("distinct press suppressed or old custody overwritten", next, err, f.packets)
			}
		})
	}
}

func resurrectionExecute(caster uint64, rank, effect uint32, patient uint64) []byte {
	p := binary.LittleEndian.AppendUint32(packedGUID(caster), rank)
	p = binary.LittleEndian.AppendUint32(p, 1)
	p = binary.LittleEndian.AppendUint32(p, effect)
	p = binary.LittleEndian.AppendUint32(p, 1)
	return append(p, packedGUID(patient)...)
}

func TestCorpseRedemptionSeparatesPatientHitOfferEffectAndLaterLife(t *testing.T) {
	const patient, corpse = uint64(31), uint64(0xf1010000000008ac)
	for _, tc := range []struct {
		name       string
		hits       []uint64
		missed     bool
		patientHit bool
		logged     bool
	}{
		{name: "zero hits"}, {name: "patient missed", missed: true},
		{name: "other hit", hits: []uint64{77}},
		{name: "explicit corpse only", hits: []uint64{corpse}},
		{name: "patient hit", hits: []uint64{patient}, patientHit: true},
		{name: "patient among hits", hits: []uint64{77, patient}, patientHit: true},
		{name: "patient hit and offer effect", hits: []uint64{patient}, patientHit: true, logged: true},
		{name: "far player effect with no listed hit", logged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := resRig(t)
			f.world.Self.MapId, f.world.Self.ClassId, f.world.Self.Level = 349, 2, 40
			f.world.Owner = nil
			f.world.PlayerCorpses = []*worldv1.CorpseState{{Guid: corpse, OwnerGuid: patient, Present: true, MapKnown: true,
				MapId: 349, PositionKnown: true, X: f.world.Self.X + 2, Y: f.world.Self.Y, Z: f.world.Self.Z,
				FlagsKnown: true, RaceKnown: true, RaceId: 1}}
			learnSpells(s, 10324)
			req := &actionsv1.ResurrectOnceRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: patient, SpellId: 10324, CastTargetGuid: corpse}
			if _, err := s.ResurrectOnce(context.Background(), req); err != nil {
				t.Fatal(err)
			}

			header := smiteEvent(false, s.castCount, corpse)
			_, _, _, off, _ := castEvent(header)
			binary.LittleEndian.PutUint32(header[off-4:], req.SpellId)
			goPacket := append(header[:off+8], byte(len(tc.hits)))
			for _, hit := range tc.hits {
				goPacket = binary.LittleEndian.AppendUint64(goPacket, hit)
			}
			if tc.missed {
				goPacket = append(goPacket, 1)
				goPacket = binary.LittleEndian.AppendUint64(goPacket, patient)
				goPacket = append(goPacket, 7) // SPELL_MISS_IMMUNE
			} else {
				goPacket = append(goPacket, 0)
			}
			goPacket = binary.LittleEndian.AppendUint32(goPacket, 0x8000)
			goPacket = append(goPacket, packedGUID(corpse)...)
			s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goPacket})
			op := state(t, s).GetLastSpellOperation()
			phase := "waiting_resurrection_effect_without_patient_hit"
			if tc.patientHit {
				phase = "waiting_resurrection_effect"
			}
			if !op.GetServerCastGo() || op.GetEffectObserved() || op.GetPhase() != phase || s.supportOp.owner != patient {
				t.Fatal("GO lost target facts or retired this death", op)
			}

			if tc.logged {
				log := resurrectionExecute(s.selfGUID, req.SpellId, 113, patient)
				s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpelllogexecute, Payload: log})
				op = state(t, s).GetLastSpellOperation()
				if !op.GetEffectObserved() || op.GetPhase() != "confirmed_resurrection_offer_effect" || s.supportOp.owner != patient {
					t.Fatal("offer execution lost or represented as revival", op)
				}
			}
			f.world.NearbyPlayers = []*worldv1.PlayerState{{Guid: patient, MapId: 349, MapKnown: true, Present: true,
				AliveKnown: true, Alive: true, HealthKnown: true, Health: 100, MaxHealth: 100}}
			op = state(t, s).GetLastSpellOperation()
			if op.GetEffectObserved() != tc.logged || s.resurrectionBindings[patient] || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("later life misattributed or cast replayed", op)
			}
		})
	}
}

func TestResurrectionExecuteRequiresExactCurrentRankEffectPatientAndCast(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{"none", "before GO", "other caster", "other rank", "other effect", "other patient", "extra victim",
		"extra effect", "truncated", "trailing", "deadline", "world transfer", "prior visit GO", "logout", "duplicate GO"} {
		t.Run(change, func(t *testing.T) {
			s, f, advance := resRig(t)
			if _, err := requestResurrection(s); err != nil {
				t.Fatal(err)
			}
			on := func(code uint32, p []byte) { s.OnPacket(ctx, &modv1.WorldPacket{Opcode: code, Payload: p}) }
			goEvent := smiteEvent(true, s.castCount, 3)
			_, _, _, off, _ := castEvent(goEvent)
			binary.LittleEndian.PutUint32(goEvent[off-4:], 2006)
			execute := resurrectionExecute(s.selfGUID, 2006, 113, 3)
			if change == "prior visit GO" {
				on(opcode.SMSGTransferPending, make([]byte, 4))
			}
			if change != "before GO" {
				on(opcode.SMSGSpellGo, goEvent)
			}
			switch change {
			case "other caster":
				execute = resurrectionExecute(77, 2006, 113, 3)
			case "other rank":
				execute = resurrectionExecute(s.selfGUID, 2010, 113, 3)
			case "other effect":
				execute = resurrectionExecute(s.selfGUID, 2006, 18, 3)
			case "other patient":
				execute = resurrectionExecute(s.selfGUID, 2006, 113, 77)
			case "extra victim":
				binary.LittleEndian.PutUint32(execute[len(packedGUID(s.selfGUID))+12:], 2)
				execute = append(execute, packedGUID(77)...)
			case "extra effect":
				binary.LittleEndian.PutUint32(execute[len(packedGUID(s.selfGUID))+4:], 2)
			case "truncated":
				execute = execute[:len(execute)-1]
			case "trailing":
				execute = append(execute, 0)
			case "deadline":
				advance(20 * time.Second)
			case "world transfer":
				on(opcode.SMSGTransferPending, make([]byte, 4))
			case "logout":
				s.BeforeLogout(ctx, nil)
			case "duplicate GO":
				on(opcode.SMSGSpellGo, goEvent)
			}
			on(opcode.SMSGSpelllogexecute, execute)
			want := change == "none" || change == "duplicate GO"
			if s.supportOp.view.EffectObserved != want || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("unexpected resurrection effect or replay", &s.supportOp.view, f.packets)
			}
		})
	}
}

func TestExplicitNonpartyResurrectionOfferRequiresExactCasterAndConsumesOnce(t *testing.T) {
	ctx := context.Background()
	s, f, _ := rig(t)
	s.sessionID = "actions-test-body"
	f.world.Self.Alive, f.world.Self.Health = false, 0
	req := &actionsv1.AcceptResurrectionRequest{SessionId: s.sessionID, SelfGuid: 1, CasterGuid: 7}
	if _, err := s.AcceptResurrection(ctx, req); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("accepted without a server offer", err)
	}
	p := binary.LittleEndian.AppendUint64(nil, 7)
	p = binary.LittleEndian.AppendUint32(p, 1)
	p = append(p, 0, 0, 0)
	s.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGResurrectRequest, Payload: p})
	s.Tick(ctx)
	if countPackets(f, opcode.CMSGResurrectResponse) != 0 {
		t.Fatal("unsolicited nonparty offer auto-accepted")
	}
	req.CasterGuid = 8
	if _, err := s.AcceptResurrection(ctx, req); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("accepted offer from a different caster", err)
	}
	req.CasterGuid = 7
	st, err := s.AcceptResurrection(ctx, req)
	if err != nil || st.GetReason() != "resurrection_accepted_waiting_for_alive_observation" || countPackets(f, opcode.CMSGResurrectResponse) != 1 {
		t.Fatal("expected one server response", st, err, f.packets)
	}
	write := f.packets[len(f.packets)-1]
	if write.Opcode != opcode.CMSGResurrectResponse || binary.LittleEndian.Uint64(write.Payload) != 7 || write.Payload[8] != 1 {
		t.Fatal("incorrect response to server offer", write)
	}
	if _, err := s.AcceptResurrection(ctx, req); status.Code(err) != codes.FailedPrecondition || countPackets(f, opcode.CMSGResurrectResponse) != 1 {
		t.Fatal("response was replayed", err, f.packets)
	}
}
