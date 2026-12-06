package buddyinventory

import (
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/gamecatalog"
	"google.golang.org/protobuf/types/known/structpb"
	"strconv"
)

func gearReferences(w *worldv1.SnapshotResponse, templates map[string]*inventoryv1.GearTemplate, offers []*inventoryv1.RollOffer) *inventoryv1.GearReferences {
	build, index, scope, available := gamecatalog.EnchantmentReferenceInfo()
	out := &inventoryv1.GearReferences{Available: available, Build: build, IndexSha256: index, Scope: scope,
		Enchantments: map[string]*structpb.Struct{}, RandomProperties: map[string]*structpb.Struct{}, RandomSuffixes: map[string]*structpb.Struct{}, Gems: map[string]*structpb.Struct{}, Conditions: map[string]*structpb.Struct{}}
	if !available {
		return out
	}
	count := 0
	var add func(string, uint32)
	add = func(table string, id uint32) {
		if id == 0 {
			return
		}
		var dest map[string]*structpb.Struct
		switch table {
		case "SpellItemEnchantment":
			dest = out.Enchantments
		case "ItemRandomProperties":
			dest = out.RandomProperties
		case "ItemRandomSuffix":
			dest = out.RandomSuffixes
		case "GemProperties":
			dest = out.Gems
		case "SpellItemEnchantmentCondition":
			dest = out.Conditions
		default:
			return
		}
		key := strconv.FormatUint(uint64(id), 10)
		if dest[key] != nil {
			return
		}
		if count >= 512 {
			out.Truncated = true
			return
		}
		raw, known := gamecatalog.LookupEnhancementReference(table, id)
		if !known {
			return
		}
		row, err := structpb.NewStruct(raw)
		if err != nil {
			return
		}
		dest[key] = row
		count++
		if ids, ok := raw["enchantmentIds"].([]any); ok {
			for _, v := range ids {
				if n, ok := v.(float64); ok && n > 0 {
					add("SpellItemEnchantment", uint32(n))
				}
			}
		}
		for field, target := range map[string]string{"enchantmentId": "SpellItemEnchantment", "conditionId": "SpellItemEnchantmentCondition"} {
			if n, ok := raw[field].(float64); ok && n > 0 {
				add(target, uint32(n))
			}
		}
	}
	property := func(id int32) {
		if id < 0 {
			add("ItemRandomSuffix", uint32(-int64(id)))
		} else if id > 0 {
			add("ItemRandomProperties", uint32(id))
		}
	}
	instance := func(detail *worldv1.ItemEnhancementState) {
		if detail == nil {
			return
		}
		if detail.RandomPropertyIdKnown {
			property(detail.RandomPropertyId)
		}
		for _, e := range detail.Enchantments {
			if e != nil && e.Slot < 12 && detail.IdKnownMask&(1<<e.Slot) != 0 {
				add("SpellItemEnchantment", e.Id)
			}
		}
	}
	if w != nil {
		for _, e := range w.SelfEquipment {
			if e != nil {
				instance(e.EnhancementDetails)
			}
		}
		for _, b := range w.InventoryBags {
			for _, e := range b.GetSlots() {
				if e != nil {
					instance(e.EnhancementDetails)
				}
			}
		}
	}
	for _, offer := range offers {
		if offer != nil {
			property(int32(offer.RandomProperty))
		}
	}
	for _, t := range templates {
		if p := t.GetQueryProperties(); p.GetKnown() {
			add("SpellItemEnchantment", p.SocketBonus)
			add("GemProperties", p.GemProperties)
		}
	}
	return out
}
