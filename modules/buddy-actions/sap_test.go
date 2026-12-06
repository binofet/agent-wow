package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func sapFixture(t *testing.T) (*Service, *fakeSession, *actionsv1.SapRequest) {
	t.Helper()
	s, f, _, _ := polymorphFixture(t)
	self := f.world.Self
	self.ClassId, self.PowerType, self.Power, self.ShapeshiftForm = 4, 3, 100, 30
	self.Mainhand = &worldv1.EquippedWeapon{SlotKnown: true, ItemGuid: 11, MetadataKnown: true, Entry: 1000, DurabilityKnown: true}
	s.weapons[1000] = weaponProof{entry: 1000, class: 2, subclass: 15, inventory: 13, valid: true}
	f.lookupCreatures[sheepTarget].X = 4
	s.setKnownSpell(6770, true)
	emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(1, 1, 1, 1784, 20000))
	return s, f, &actionsv1.SapRequest{SessionId: s.sessionID, SpellId: 6770, TargetGuid: sheepTarget}
}

func sapTemplateReply(entry, creatureType uint32) []byte {
	p := binary.LittleEndian.AppendUint32(nil, entry)
	p = append(p, "Creature\x00\x00\x00\x00\x00\x00"...)
	tail := make([]byte, 77)
	binary.LittleEndian.PutUint32(tail[4:], creatureType)
	return append(p, tail...)
}

func TestSapSendsWithoutCreatureTypeGateAndRequiresCorrelatedEffect(t *testing.T) {
	s, f, req := sapFixture(t)
	ctx := context.Background()
	st, err := s.Sap(ctx, req)
	if err != nil || !st.CastPending || !st.LastSpellOperation.TransportWritten || st.LastSpellOperation.Capability != "sap" || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGCastSpell {
		t.Fatal("chosen Sap was gated on target metadata", st, err, f.packets)
	}
	emitPolymorph(s, opcode.SMSGCreatureQueryResponse, sapTemplateReply(556, 7))
	emitPolymorph(s, opcode.SMSGCreatureQueryResponse, sapTemplateReply(555, 7))
	if len(f.packets) != 1 {
		t.Fatal("metadata arrival automatically repeated the press", f.packets)
	}
	write := f.packets[0]
	target, _, _ := readGUID(write.Payload[10:])
	if write.Opcode != opcode.CMSGCastSpell || binary.LittleEndian.Uint32(write.Payload[1:]) != 6770 || target != sheepTarget {
		t.Fatal(write)
	}
	goPacket := polymorphGo(s.castCount, 1, sheepTarget, true)
	binary.LittleEndian.PutUint32(goPacket[2*len(packedGUID(1))+1:], 6770)
	emitPolymorph(s, opcode.SMSGSpellGo, goPacket)
	st = state(t, s)
	if !st.CastPending || !st.LastSpellOperation.ServerCastGo || st.LastSpellOperation.EffectObserved {
		t.Fatal("GO alone settled effect", st)
	}
	aura := sheepAura(sheepTarget, 1, 6770, 20000)
	aura[len(packedGUID(sheepTarget))+5] = 0xa1 // Negative, duration, effect 0.
	emitPolymorph(s, opcode.SMSGAuraUpdate, aura)
	st = state(t, s)
	if st.CastPending || st.LastSpellOperation.Phase != "confirmed_aura" || !st.LastSpellOperation.EffectObserved {
		t.Fatal(st)
	}
	if len(st.ProtectedTargets) != 1 || st.ProtectedTargets[0].TargetGuid != sheepTarget || st.ProtectedTargets[0].Capability != "sap" {
		t.Fatal("Sap target is not protected", st.ProtectedTargets)
	}
}

func TestSapSendsLuaChoiceDespiteStealthCombatAndTypeObservations(t *testing.T) {
	for _, scenario := range []string{"stealth", "caster-combat", "target-combat", "energy", "undead"} {
		t.Run(scenario, func(t *testing.T) {
			s, f, req := sapFixture(t)
			switch scenario {
			case "stealth":
				emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(1, 1, 1, 0, 0))
			case "caster-combat":
				f.world.Self.UnitFlags = 0x80000
			case "target-combat":
				f.lookupCreatures[sheepTarget].UnitFlags = 0x80000
			case "energy":
				f.world.Self.Power = 64
			case "undead":
				s.controlTemplates = map[uint32]controlTemplate{555: {creatureType: 6}}
			}
			assertTypedPressAndServerRejection(t, s, f, req.SpellId, func() (*actionsv1.State, error) { return s.Sap(context.Background(), req) })
		})
	}
}

func TestSapUsesCompletedMovementWhenBothObservedPositionsAreInRange(t *testing.T) {
	for _, endpoint := range []float32{4.5, 6} {
		s, f, req := sapFixture(t)
		s.controlTemplates = map[uint32]controlTemplate{555: {creatureType: 7}}
		f.lookupCreatures[sheepTarget].Trajectory = &worldv1.CreatureTrajectory{
			Known: true, DurationMs: 150, AgeMs: 400, DestinationKnown: true, DestinationX: endpoint,
		}
		assertTypedPressAndServerRejection(t, s, f, req.SpellId, func() (*actionsv1.State, error) { return s.Sap(context.Background(), req) })
	}
}

func TestExactSapNeverChoosesOrPreparesLearnedStealth(t *testing.T) {
	s, f, req := sapFixture(t)
	emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(1, 1, 1, 0, 0))
	f.world.Self.ShapeshiftForm = 0
	learnSpells(s, 6770, 1784, 1785)
	s.controlTemplates = map[uint32]controlTemplate{555: {creatureType: 7}}
	assertTypedPressAndServerRejection(t, s, f, req.SpellId, func() (*actionsv1.State, error) { return s.Sap(context.Background(), req) })
	s.Tick(context.Background())
	if countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("native Tick prepared Stealth or repeated Sap", f.packets)
	}
}
