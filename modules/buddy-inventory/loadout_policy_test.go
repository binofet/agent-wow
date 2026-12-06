package buddyinventory

import (
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestEncounterLoadoutRetainsAndVerifiesCompoundSwaps(t *testing.T) {
	ctx := context.Background()
	bundle, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, capability := range []string{"equip_bag", "equip_gear"} {
		t.Run(capability, func(t *testing.T) {
			var s *Service
			var f *fakeInventory
			var request proto.Message
			var expectedSlot uint32
			if capability == "equip_bag" {
				s, f, _ = filledBagFixture(t)
				w := f.w
				w.Self.ClassKnown, w.Self.ClassId = true, 9
				w.Self.RaceKnown, w.Self.RaceId = true, 1
				w.Self.LevelKnown, w.Self.Level = true, 60
				w.SelfEquipmentKnown, w.SelfEquipmentRevision = true, 1
				for i := uint32(0); i < 19; i++ {
					w.SelfEquipment = append(w.SelfEquipment, &worldv1.EquipmentSlotState{Slot: i, SlotKnown: true})
				}
				w.InventoryBags[0].Slots[1].EnhancementsKnown = true
				// The other three bag slots already hold twenty-slot bags.
				for i := 2; i <= 4; i++ {
					bag := w.InventoryBags[i]
					bag.ContainerGuid, bag.Entry, bag.MetadataKnown, bag.SlotCount = bagGUID+uint64(100+i), 41599, true, 20
					for j := uint32(0); j < 20; j++ {
						bag.Slots = append(bag.Slots, carriedSlot(uint32(i), j, 0, 0, 0))
					}
				}
				req := &inventoryv1.EquipRequest{}
				request, expectedSlot = req, 19
				f.afterSend = func(*modv1.SendPacketRequest) {
					f.mu.Lock()
					defer f.mu.Unlock()
					publishBagSwap(w, req.Source, 20)
				}
			} else {
				s, f, _ = compoundFixture(t)
				f.w.InventoryBags[0].Slots[1] = carriedSlot(0, 1, 0, 0, 0)
				f.w.Self.ClassId, f.w.Self.Level = 9, 60
				f.w.SelfEquipment[16].EnhancementsKnown = true
				old := s.metadata[2092]
				old.damages[0].minimum, old.damages[0].maximum = 1, 2
				s.metadata[2092] = old
				req := &inventoryv1.EquipGearRequest{}
				request, expectedSlot = req, 15
				f.afterSend = func(*modv1.SendPacketRequest) {
					f.mu.Lock()
					defer f.mu.Unlock()
					publishStaffSwap(f.w, req, 4)
				}
			}
			host, err := behavior.NewSession(ctx, "body", string(bundle))
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			observe := func(state *inventoryv1.State) map[string]any {
				t.Helper()
				if _, err := host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: gearTestValue(t, state)}); err != nil {
					t.Fatal(err)
				}
				encounter := map[string]any{"sessionId": "body", "selfGuid": "6", "mapId": 389, "visitId": "1", "worldObservationRevision": "1", "hostOwned": true,
					"players": map[string]any{"6": map[string]any{"guid": "6", "present": true, "aliveKnown": true, "alive": true, "combatKnown": true, "inCombat": false, "movementKnown": true, "moving": false}}}
				seq, err := host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: encounter})
				if err != nil {
					t.Fatal(err)
				}
				d, err := host.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": strconv.FormatUint(seq, 10)})
				if err != nil {
					t.Fatal(err)
				}
				return d.Output
			}
			before := stateInventory(t, s)
			first := observe(before)
			action, _ := first["action"].(map[string]any)
			if action["capability"] != capability || action["equipmentSlot"] != float64(expectedSlot) {
				t.Fatal("wrong selected placement", first)
			}
			if capability == "equip_bag" && action["expectedContainerGuid"] != strconv.FormatUint(wornBagGUID, 10) ||
				capability == "equip_gear" && action["expectedOffhandItemGuid"] != strconv.FormatUint(otherHandGUID, 10) {
				t.Fatal("lost displacement identity", action)
			}
			if _, err = host.Reload(ctx, string(bundle)+"\n-- same body", host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if out := observe(before); out["action"] != nil || out["equipment"].(map[string]any)["phase"] != "awaiting_equipment_receipt" {
				t.Fatal("reserved action re-entered", out)
			}
			payload, err := json.Marshal(action)
			if err != nil {
				t.Fatal(err)
			}
			if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(payload, request); err != nil {
				t.Fatal(err)
			}
			switch req := request.(type) {
			case *inventoryv1.EquipRequest:
				_, err = s.Equip(ctx, req)
			case *inventoryv1.EquipGearRequest:
				_, err = s.EquipGear(ctx, req)
			}
			if err != nil {
				t.Fatal(err)
			}
			after := waitInventory(t, s)
			if after.Operation.Status != "CONFIRMED" || len(f.packets) != 1 {
				t.Fatal(after.Operation, f.packets)
			}
			wrong := proto.Clone(after).(*inventoryv1.State)
			if capability == "equip_bag" {
				wrong.InventoryBags[1].ContainerGuid = wornBagGUID
			} else {
				wrong.Operation.StowedOffhand = nil
			}
			if out := observe(wrong); out["action"] != nil || out["equipment"].(map[string]any)["phase"] != "equipment_swap_not_observed" {
				t.Fatal("partial proof accepted", out)
			}
			if out := observe(after); out["action"] != nil || out["equipment"].(map[string]any)["phase"] != "equipment_confirmed" {
				t.Fatal(out)
			}
		})
	}
}
