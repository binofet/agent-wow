package buddyinventory

import (
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestGearReferencesPreserveInstanceAndOnlyRelevantRawDefinitions(t *testing.T) {
	w, _, _ := placementWorld(t)
	detail := &worldv1.ItemEnhancementState{IdKnownMask: 4095, DurationKnownMask: 4095, ChargesKnownMask: 4095, PropertySeedKnown: true, PropertySeed: 12345, RandomPropertyIdKnown: true, RandomPropertyId: -10, Enchantments: []*worldv1.ItemEnchantmentSlot{{Slot: 7, Id: 2804}, {Slot: 8, Id: 2805}, {Slot: 0, Id: ^uint32(0)}}}
	before := proto.Clone(detail)
	w.SelfEquipment[0].EnhancementDetails = detail
	refs := gearReferences(w, map[string]*inventoryv1.GearTemplate{"50130": {QueryProperties: &inventoryv1.GearQueryProperties{Known: true, GemProperties: 1001}}}, []*inventoryv1.RollOffer{{RandomProperty: 100}})
	if !refs.Available || refs.Build != 12340 || refs.IndexSha256 == "" || refs.Truncated || refs.RandomSuffixes["10"] == nil || refs.RandomProperties["100"] == nil || refs.Gems["1001"] == nil || refs.Enchantments["2804"] == nil || refs.Enchantments["2805"] == nil || refs.Enchantments["3292"] == nil {
		t.Fatal("relevant dependency closure missing", refs)
	}
	if refs.Enchantments["4294967295"] != nil || refs.RandomSuffixes["11"] != nil {
		t.Fatal("unknown or unrelated reference inferred", refs)
	}
	suffix := refs.RandomSuffixes["10"].AsMap()
	if values := suffix["allocationPct"].([]any); values[0] != float64(6666) || values[1] != float64(6666) {
		t.Fatal("raw suffix allocation changed", suffix)
	}
	if !proto.Equal(detail, before) {
		t.Fatal("raw definitions changed observed instance seed/enchantments")
	}
	refs.RandomSuffixes["10"].Fields["id"] = nil
	if again := gearReferences(w, nil, nil); again.RandomSuffixes["10"].GetFields()["id"].GetNumberValue() != 10 {
		t.Fatal("returned reference aliases global data")
	}
}
func TestGearContextContainsEquippedContainerTemplateAndOwnSkillProof(t *testing.T) {
	s, f := fixtureGear(t, false)
	const bag = uint32(50131)
	f.w.InventoryBags[1] = &worldv1.InventoryBag{Bag: 1, ContainerGuid: 0x4000000000003131, Entry: bag, SlotKnown: true, ContentsKnown: true, MetadataKnown: true, SlotCount: 1, Slots: []*worldv1.BackpackSlot{{Bag: 1, Slot: 0}}}
	s.metadata[bag] = itemMetadata{known: true, entry: bag, class: 1, inventoryType: 18, containerSlots: 1}
	state := stateInventory(t, s)
	if state.GearContext.Templates["50131"] == nil || !state.GearContext.SkillsKnown || !state.GearContext.SkillsComplete || state.GearContext.SkillsRevision != f.w.SelfSkillsRevision || len(state.GearContext.Skills) == 0 {
		t.Fatal("container or recipient skill facts absent", state.GearContext)
	}
}
