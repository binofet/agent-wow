package modrt

import (
	"context"
	"encoding/json"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"os"
	"testing"
)

func (p *gearInputPeer) Equip(_ context.Context, r *inventoryv1.EquipRequest) (*inventoryv1.State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bagWrites = append(p.bagWrites, proto.Clone(r).(*inventoryv1.EquipRequest))
	return proto.Clone(p.state).(*inventoryv1.State), nil
}

func TestSessionLuaSendsTypedOccupiedBagAndCompoundHandBindings(t *testing.T) {
	for _, tc := range []struct{ capability, params string }{
		{"equip_bag", "equipmentSlot=22,expectedContainerGuid='4611686018427387971'"},
		{"equip_gear", "equipmentSlot=15,expectedEquipmentRevision=3,expectedEquippedItemGuid='4611686018427387971',expectedOffhandItemGuid='4611686018427387972'"},
	} {
		t.Run(tc.capability, func(t *testing.T) {
			m, peer := gearInputManager(t)
			source := "return {on_event=function() end,export_state=function() return {version=1,data={}} end,import_state=function() end,decide=function(f) return {action={capability='" + tc.capability + "',sessionId=f.session_id,selfGuid='6',requestId='explicit-equip',expectedRevision=1,expectedInventoryRevision=2,source={bag=0,slot=5,itemGuid='4611686018427387970',entry=50101,stackCount=1}," + tc.params + "}} end}"
			host, err := m.StartPolicyWithOptions(context.Background(), source, behavior.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, receipt, err := host.Step(context.Background(), map[string]any{"kind": "tick"}, nil)
			if err != nil || receipt == nil {
				t.Fatal(receipt, err)
			}
			if tc.capability == "equip_bag" {
				if len(peer.bagWrites) != 1 || peer.bagWrites[0].GetExpectedContainerGuid() != 4611686018427387971 || peer.bagWrites[0].EquipmentSlot != 22 || peer.bagWrites[0].Source.Slot != 5 {
					t.Fatal(receipt, peer.bagWrites)
				}
			} else if len(peer.writes) != 1 || peer.writes[0].GetExpectedOffhandItemGuid() != 4611686018427387972 || peer.writes[0].ExpectedEquippedItemGuid != 4611686018427387971 {
				t.Fatal(receipt, peer.writes)
			}
		})
	}
}

func TestActorEquipmentUsesAcceptedLuaAndExactNativeRequest(t *testing.T) {
	for _, leader := range []string{"0", "1"} {
		t.Run("leader-"+leader, func(t *testing.T) {
			m, peer := gearInputManager(t)
			peer.state.Items[0].GearFacts.HasEnhancements = false
			gear, err := os.ReadFile("../../../behaviors/gear.lua")
			if err != nil {
				t.Fatal(err)
			}
			auto, err := os.ReadFile("../../../behaviors/auto-equipment.lua")
			if err != nil {
				t.Fatal(err)
			}
			source := "local gear=(function()\n" + string(gear) + "\nend)()\nlocal auto=(function()\n" + string(auto) + "\nend)()\n" + `
return {on_event=auto.on_event,export_state=auto.export_state,import_state=auto.import_state,
decide=function(f) local out=auto.decide(f,{sessionId=f.session_id,selfGuid="6",party={leaderGuid="` + leader + `"},players={["6"]={present=true,aliveKnown=true,alive=true,combatKnown=true,inCombat=false,movementKnown=true,moving=false}}},#f.pending==0,gear);auto.commit(out.action);return out end}`
			host, err := m.StartPolicyWithOptions(context.Background(), withClassModules(source), behavior.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := protojson.Marshal(peer.state)
			var view map[string]any
			json.Unmarshal(raw, &view)
			if _, err = host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view}); err != nil {
				t.Fatal(err)
			}
			out, receipt, err := host.Step(context.Background(), map[string]any{"kind": "tick"}, nil)
			if err != nil || receipt == nil || len(peer.writes) != 1 {
				t.Fatal(out, receipt, err, peer.writes)
			}
			req := peer.writes[0]
			if req.Source.ItemGuid != peer.state.Items[0].Item.ItemGuid || req.EquipmentSlot != 6 || req.ExpectedEquippedItemGuid != peer.state.Equipment[6].ItemGuid || req.RequireConservativeUpgrade {
				t.Fatal(req)
			}
			// The RPC response contains no correlated operation: never infer a failed
			// send or retry an uncertain request, including through source checkpoint.
			if _, err = host.Reload(context.Background(), withClassModules(source+"\n-- accepted edit"), host.vm.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if _, err = host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if _, _, err = host.Step(context.Background(), map[string]any{"kind": "tick"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			if len(peer.writes) != 1 {
				t.Fatal("uncertain equipment repeated", peer.writes)
			}
			// Only the matching terminal native operation plus actual equipment
			// and displaced-item observations can release this Lua attempt.
			peer.state.Operation = &inventoryv1.Operation{Kind: "equip_gear", RequestId: req.RequestId, Status: "CONFIRMED", LeaseReleased: true, InventoryConfirmed: true, EquipmentConfirmed: true, ObservedInventoryRevision: 3, ObservedEquipmentRevision: 4}
			peer.state.InventoryRevision = 3
			peer.state.EquipmentRevision = 4
			peer.state.Equipment[6].ItemGuid = req.Source.ItemGuid
			peer.state.InventoryBags = nil
			raw, _ = protojson.Marshal(peer.state)
			json.Unmarshal(raw, &view)
			host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
			out, _, err = host.Step(context.Background(), map[string]any{"kind": "tick"}, nil)
			if err != nil || out["phase"] != "equipment_swap_not_observed" {
				t.Fatal(out, err)
			}
			// Deliberately incomplete swap proof remains blocked, never a retry.
			if len(peer.writes) != 1 {
				t.Fatal(peer.writes)
			}

			peer.state.Equipment[6].Entry = req.Source.Entry
			peer.state.InventoryBags = []*worldv1.InventoryBag{{Bag: req.Source.Bag, Slots: []*worldv1.BackpackSlot{{Slot: req.Source.Slot, ItemGuid: req.ExpectedEquippedItemGuid, Entry: 99, StackCount: 1, MetadataKnown: true}}}}
			peer.state.Items = nil
			raw, _ = protojson.Marshal(peer.state)
			view = nil
			json.Unmarshal(raw, &view)
			host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
			out, _, err = host.Step(context.Background(), map[string]any{"kind": "tick"}, nil)
			if err != nil || out["phase"] != "equipment_confirmed" || len(peer.writes) != 1 {
				t.Fatal(out, err, peer.writes)
			}
		})
	}
}

func TestActorEquipmentWaitsForActiveUnknownAndLegalDestination(t *testing.T) {
	for _, mode := range []string{"active", "closing", "unknown", "illegal", "enhanced", "busy-policy"} {
		t.Run(mode, func(t *testing.T) {
			m, peer := gearInputManager(t)
			peer.state.Items[0].GearFacts.HasEnhancements = false
			switch mode {
			case "active":
				peer.state.Active = true
			case "closing":
				peer.state.Closing = true
			case "unknown":
				peer.state.Operation = &inventoryv1.Operation{Kind: "equip_gear", Status: "OUTCOME_UNCONFIRMED", RequestId: "old"}
			case "illegal":
				peer.state.Items[0].GearFacts.Destinations[0].Eligible = false
			case "enhanced":
				peer.state.Items[0].GearFacts.HasEnhancements = true
			}
			gear, _ := os.ReadFile("../../../behaviors/gear.lua")
			auto, _ := os.ReadFile("../../../behaviors/auto-equipment.lua")
			source := "local gear=(function()\n" + string(gear) + "\nend)()\nlocal auto=(function()\n" + string(auto) + "\nend)()\n" + `
return {on_event=auto.on_event,export_state=auto.export_state,import_state=auto.import_state,
decide=function(f)local out=auto.decide(f,{sessionId=f.session_id,selfGuid="6",players={["6"]={present=true,aliveKnown=true,alive=true,combatKnown=true,inCombat=false,movementKnown=true,moving=false}}},f.input.available,gear);auto.commit(out.action);return out end}`
			host, err := m.StartPolicyWithOptions(context.Background(), withClassModules(source), behavior.SessionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			before := proto.Clone(peer.state)
			raw, _ := protojson.Marshal(peer.state)
			var view map[string]any
			json.Unmarshal(raw, &view)
			host.Enqueue(behavior.Event{Kind: "inventory_observation", Value: view})
			out, receipt, err := host.Step(context.Background(), map[string]any{"available": mode != "busy-policy"}, nil)
			if err != nil || receipt != nil || out["action"] != nil || len(peer.writes) != 0 || !proto.Equal(before, peer.state) {
				t.Fatal(out, receipt, err, peer.writes)
			}
		})
	}
}
