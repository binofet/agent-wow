package modrt

import (
	"context"
	"encoding/json"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/dynamicpb"
)

// Lua selects the exact carried oil, stone or poison and the exact equipped
// target plus its observed previous enchantment. Native Inventory owns the
// fresh gates, weapon compatibility, the finite interaction lease, idempotency
// and the observed enchantment replacement proof. The RPC is admitted into the
// module operation queue, so this bridge keeps the intent bounded and leaves
// completion to the inventory observation feed.
func (p *SessionPolicy) resolveItemEnhancement(action map[string]any) (PolicyDispatch, error) {
	if action["sessionId"] != p.vm.Status().SessionID || action["selfGuid"] != p.body {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current enhancement body required")
	}
	keys := []string{"sessionId", "selfGuid", "visitRevision", "requestId", "expectedRevision", "expectedInventoryRevision",
		"source", "spellId", "expectedEquipmentRevision", "equipmentSlot", "equippedItemGuid", "equippedEntry", "expectedEnchantmentId"}
	params := map[string]any{}
	for _, key := range keys {
		if value, ok := action[key]; ok {
			params[key] = value
		}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return PolicyDispatch{}, err
	}
	value := &inventoryv1.ApplyItemEnhancementRequest{}
	if err = protojson.Unmarshal(raw, value); err != nil || value.Source == nil || value.Source.ItemGuid == 0 || value.Source.StackCount == 0 ||
		value.SpellId == 0 || value.RequestId == "" || value.VisitRevision == 0 || value.ExpectedRevision == 0 || value.ExpectedInventoryRevision == 0 ||
		value.ExpectedEquipmentRevision == 0 || value.EquipmentSlot >= 19 || value.EquippedEntry == 0 || value.EquippedItemGuid == 0 || value.ExpectedEnchantmentId == nil {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "exact carried enhancement source, equipped target, previous enchantment and revisions required")
	}
	inst, method, err := p.manager.lookup("buddy-inventory", "apply_item_enhancement", true)
	if err != nil {
		return PolicyDispatch{}, err
	}
	req := dynamicpb.NewMessage(method.Descriptor().Input())
	if err = protojson.Unmarshal(raw, req); err != nil {
		return PolicyDispatch{}, err
	}
	requestID := value.RequestId
	return PolicyDispatch{Module: "buddy-inventory", Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
		payload := map[string]any{"capability": "apply_item_enhancement", "requestId": requestID, "reconciliationRequired": true}
		origin := modsession.WriteOriginFromContext(ctx)
		if origin.Writer != "lua" || origin.Module != "buddy-inventory" || origin.ActionID == "" {
			return behavior.ActionNotDispatched, payload
		}
		result := dynamicpb.NewMessage(method.Descriptor().Output())
		if err := p.manager.invoke(ctx, publicCall, "lua", "buddy-inventory", inst, method, req, result); err != nil {
			// An RPC error alone cannot prove that Inventory never reserved or sent.
			payload["error"] = err.Error()
			return behavior.ActionSettledUnverified, payload
		}
		encoded, err := protojson.Marshal(result)
		var view map[string]any
		if err == nil && json.Unmarshal(encoded, &view) == nil {
			// Keep the action journal bounded; full owned item and equipment facts
			// remain in the normal inventory observation feed.
			resultView := map[string]any{}
			for _, key := range []string{"sessionId", "selfGuid", "revision", "active", "operation"} {
				if v, ok := view[key]; ok {
					resultView[key] = v
				}
			}
			payload["result"] = resultView
		}
		return behavior.ActionSettledUnverified, payload
	}}, nil
}
