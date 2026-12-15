package buddyactions

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Attackable is true for neutral quest mobs and for friendly NPCs alike.
// The FactionTemplate.dbc rows tell them apart. These rows are copied
// from the Wrath client's FactionTemplate.dbc: 1 Human and 2 Orc players,
// 32 a Northshire wolf, 7 Defias Thug, 11 a Stormwind guard, 35 the White
// Stallion and 14 a hostile monster.
func TestEncounterCreatureFactionTemplateFriendlyToSelf(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "dbc"), 0700); err != nil {
		t.Fatal(err)
	}
	rows := [][14]uint32{
		{1, 1, 72, 3, 2, 12},
		{2, 2, 72, 5, 4, 10},
		{32, 29, 16, 0, 0, 0, 28},
		{7, 7},
		{11, 72, 2081, 3, 2, 12},
		{35, 31, 0, 0, 1, 0, 0, 0, 0, 0, 31},
		{14, 14, 0, 8, 0, 1},
	}
	raw := []byte("WDBC")
	for _, n := range []uint32{uint32(len(rows)), 14, 56, 1} {
		raw = binary.LittleEndian.AppendUint32(raw, n)
	}
	for _, row := range rows {
		for _, n := range row {
			raw = binary.LittleEndian.AppendUint32(raw, n)
		}
	}
	raw = append(raw, 0)
	if err := os.WriteFile(filepath.Join(root, "dbc", "FactionTemplate.dbc"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	type want struct {
		friendly, hostile bool
	}
	for _, c := range []struct {
		self uint32
		npc  map[uint32]want
	}{
		{1, map[uint32]want{32: {}, 7: {}, 11: {friendly: true}, 35: {friendly: true}, 14: {hostile: true}, 1: {friendly: true}}},
		{2, map[uint32]want{32: {}, 7: {}, 11: {hostile: true}, 35: {friendly: true}, 14: {hostile: true}}},
	} {
		s, f, _ := rig(t)
		s.sessionID = f.party.SessionId
		s.navDataDir = root
		f.world.VisitRevision = 1
		f.world.Self.FactionTemplate = c.self
		encounterTestPacket(t, s, opcode.SMSGLoginVerifyWorld, make([]byte, 20))
		var creatures []*worldv1.CreatureState
		guids := map[uint32]uint64{}
		for template := range c.npc {
			guid := sheepTarget + uint64(template)
			guids[template] = guid
			creatures = append(creatures, &worldv1.CreatureState{Guid: guid, Entry: uint32((guid >> 24) & 0xffffff), Present: true,
				MapKnown: true, PositionKnown: true, X: 5, Y: 2, Z: 4, AliveKnown: true, Alive: true, HealthKnown: true, Health: 10, MaxHealth: 10,
				FactionTemplateKnown: true, FactionTemplate: template})
		}
		// A template missing from the DBC carries neither relation.
		creatures = append(creatures, &worldv1.CreatureState{Guid: sheepTarget + 999, Entry: uint32(((sheepTarget + 999) >> 24) & 0xffffff), Present: true,
			MapKnown: true, PositionKnown: true, X: 5, Y: 2, Z: 4, AliveKnown: true, Alive: true, HealthKnown: true, Health: 10, MaxHealth: 10,
			FactionTemplateKnown: true, FactionTemplate: 999})
		f.world.NearbyCreatures = creatures
		targets := encounterTestRead(t, s, f).Targets
		for template, w := range c.npc {
			got := targets[encounterGUID(guids[template])]
			if got == nil || got.FactionTemplateFriendlyToSelf == nil || got.FactionTemplateHostileToSelf == nil {
				t.Fatalf("self %d npc %d: relation missing: %v", c.self, template, got)
			}
			if *got.FactionTemplateFriendlyToSelf != w.friendly || *got.FactionTemplateHostileToSelf != w.hostile {
				t.Fatalf("self %d npc %d: friendly=%v hostile=%v, want %+v", c.self, template, *got.FactionTemplateFriendlyToSelf, *got.FactionTemplateHostileToSelf, w)
			}
		}
		if unknown := targets[encounterGUID(sheepTarget+999)]; unknown == nil || unknown.FactionTemplateFriendlyToSelf != nil || unknown.FactionTemplateHostileToSelf != nil {
			t.Fatalf("self %d: unknown template carried a relation: %v", c.self, unknown)
		}
	}
}
