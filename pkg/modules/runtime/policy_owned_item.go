package modrt

import (
	"context"
	"encoding/json"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"strconv"
)

func (p *SessionPolicy) resolveOwnedItemObject(a map[string]any, capability string) (PolicyDispatch, error) {
	sid, _ := a["sessionId"].(string)
	self, _ := a["selfGuid"].(string)
	visitText, _ := a["visitId"].(string)
	guid, e := strconv.ParseUint(self, 10, 64)
	visit, vErr := strconv.ParseUint(visitText, 10, 64)
	if e != nil || vErr != nil || guid == 0 || visit == 0 || self != p.body || sid != p.vm.Status().SessionID || visitText != strconv.FormatUint(visit, 10) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current owned-item body and visit required")
	}
	prepare := func(module, method, path string, q, r proto.Message) (func(context.Context, proto.Message) error, error) {
		inst, md, err := p.manager.lookup(module, method, true)
		if err != nil {
			return nil, err
		}
		if md.Path() != path || !observedRequestMatches(md.Descriptor().Input(), q) || !instanceEntryDescriptorMatches(md.Descriptor().Output(), r.ProtoReflect().Descriptor(), map[protoreflect.FullName]bool{}) {
			return nil, status.Error(codes.FailedPrecondition, "installed owned-item contract incompatible")
		}
		q = proto.Clone(q)
		return func(ctx context.Context, result proto.Message) error {
			return p.manager.invoke(ctx, publicCall, "lua", module, inst, md, q, result)
		}, nil
	}

	allowed := map[string]bool{"capability": true, "sessionId": true, "selfGuid": true, "visitId": true}
	if capability == "owned_item_observation" {
		allowed["objectEntry"] = true
	} else if capability == "use_item_on_object" {
		for _, name := range []string{"requestId", "source", "expectedInventoryRevision", "spellId", "objectGuid", "objectEntry", "expectedObjectPositionRevision", "interactionToken"} {
			allowed[name] = true
		}
	} else {
		allowed["requestId"] = true
	}
	for name := range a {
		if !allowed[name] {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "unexpected owned-item action field")
		}
	}
	module := "buddy-world"
	if capability != "owned_item_observation" {
		module = "buddy-quest-items"
	}
	var request *qv1.UseItemOnObjectRequest
	var receiptRequest *qv1.ItemOnObjectReceiptRequest
	var entry uint32
	if capability == "owned_item_observation" {
		value, ok := a["objectEntry"].(float64)
		if !ok || value <= 0 || value > 0xffffff || value != float64(uint32(value)) {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "exact observed object entry required")
		}
		entry = uint32(value)
	} else if capability == "use_item_on_object" {
		params := map[string]any{"sessionId": sid, "selfGuid": self, "visitRevision": visitText}
		for _, k := range []string{"requestId", "source", "expectedInventoryRevision", "spellId", "objectGuid", "objectEntry", "expectedObjectPositionRevision", "interactionToken"} {
			params[k] = a[k]
		}
		raw, err := json.Marshal(params)
		request = &qv1.UseItemOnObjectRequest{}
		if err != nil || protojson.Unmarshal(raw, request) != nil || request.Source == nil || request.Source.Bag != 255 || request.Source.ItemGuid == 0 || request.Source.Count == 0 || request.RequestId == "" || request.InteractionToken == "" {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "exact selected keyring item and observed object required")
		}
	} else {
		id, _ := a["requestId"].(string)
		if id == "" {
			return PolicyDispatch{}, status.Error(codes.InvalidArgument, "original item request required")
		}
		receiptRequest = &qv1.ItemOnObjectReceiptRequest{SessionId: sid, SelfGuid: guid, RequestId: id}
	}
	var call, readKeys func(context.Context, proto.Message) error
	var prepareErr error
	if capability == "owned_item_observation" {
		call, prepareErr = prepare("buddy-world", "snapshot", worldv1.BuddyWorld_Snapshot_FullMethodName, &worldv1.SnapshotRequest{GameObjectEntry: entry}, &worldv1.SnapshotResponse{})
		if prepareErr == nil {
			readKeys, prepareErr = prepare("buddy-world", "own_keyring", worldv1.OwnKeyring_Read_FullMethodName, &worldv1.OwnKeyringRequest{SelfGuid: guid, VisitRevision: visit}, &worldv1.OwnKeyringResponse{})
		}
	} else if request != nil {
		call, prepareErr = prepare(module, "use_item_on_object", qv1.BuddyQuestItems_UseItemOnObject_FullMethodName, request, &qv1.ItemOnObjectReceipt{})
	} else {
		call, prepareErr = prepare(module, "item_on_object_receipt", qv1.BuddyQuestItems_ItemOnObjectReceipt_FullMethodName, receiptRequest, &qv1.ItemOnObjectReceipt{})
	}
	if prepareErr != nil {
		return PolicyDispatch{}, prepareErr
	}
	return PolicyDispatch{Module: module, Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
		payload := map[string]any{"capability": capability, "transport_written": false, "effect_observed": false}
		current, ok := ctx.Value(policyEncounterVisitKey{}).(policyEncounterObservation)
		origin := modsession.WriteOriginFromContext(ctx)
		if !ok || current.visit != visit || !p.instanceEntryIdentity(sid, self, guid) || origin.Writer != "lua" || origin.Module != module || origin.ActionID == "" {
			payload["error"] = "owned-item action lost its current body/visit"
			return behavior.ActionNotDispatched, payload
		}
		encode := func(v proto.Message) map[string]any {
			raw, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(v)
			if err != nil {
				return nil
			}
			var out map[string]any
			if json.Unmarshal(raw, &out) != nil {
				return nil
			}
			return out
		}
		if capability == "owned_item_observation" {
			w := &worldv1.SnapshotResponse{}
			keys := &worldv1.OwnKeyringResponse{}
			err := call(ctx, w)
			if err == nil {
				err = readKeys(ctx, keys)
			}
			if err != nil || w.GetSelf().GetGuid() != guid || w.VisitRevision != visit || keys.SelfGuid != guid || keys.VisitRevision != visit || keys.InventoryRevision != w.InventoryRevision || keys.WorldPacketCount != w.ObservedPackets+w.IgnoredPackets+w.MalformedPackets {
				payload["error"] = "current matching own keyring and object observation unavailable"
				return behavior.ActionNotDispatched, payload
			}
			// Return only this capability's bounded object/keyring proof, not
			// unrelated own quest, equipment, skills or discovery arrays.
			view := &worldv1.SnapshotResponse{Self: &worldv1.PlayerState{Guid: guid, Present: w.GetSelf().GetPresent(), MapKnown: w.GetSelf().GetMapKnown(), MapId: w.GetSelf().GetMapId()}, VisitRevision: w.VisitRevision, RequestedGameObjects: w.RequestedGameObjects, ObservedPackets: w.ObservedPackets, IgnoredPackets: w.IgnoredPackets, MalformedPackets: w.MalformedPackets}
			payload["result"] = map[string]any{"world": encode(view), "keyring": encode(keys)}
			return behavior.ActionConfirmed, payload
		}
		result := &qv1.ItemOnObjectReceipt{}

		if err := call(ctx, result); err != nil {
			payload["error"] = err.Error()
			if request != nil {
				payload["reconciliationRequired"] = true
				return behavior.ActionSettledUnverified, payload
			}
			return behavior.ActionNotDispatched, payload
		}
		if !proto.Equal(result.Request, request) && request != nil || result.GetRequest().GetSessionId() != sid || result.GetRequest().GetSelfGuid() != guid || result.GetRequest().GetVisitRevision() != visit || receiptRequest != nil && result.GetRequest().GetRequestId() != receiptRequest.RequestId {
			payload["error"] = "item reply lost its exact request"
			payload["reconciliationRequired"] = true
			return behavior.ActionSettledUnverified, payload
		}
		payload["result"] = encode(result)
		payload["transport_written"] = result.TransportWritten
		payload["phase"] = result.Phase
		if result.WriteUnconfirmed {
			return behavior.ActionUnknown, payload
		}
		if result.Phase == "not_dispatched" {
			return behavior.ActionNotDispatched, payload
		}
		if request == nil {
			return behavior.ActionConfirmed, payload
		}
		return behavior.ActionSettledUnverified, payload
	}}, nil
}
