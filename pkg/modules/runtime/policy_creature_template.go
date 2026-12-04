package modrt

import (
	"context"
	"math"
	"math/bits"
	"strconv"
	"sync/atomic"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// World identifies the visible spawn, the socket holds its physical visit,
// and Actions already consumes the ordinary asynchronous static template.
func (p *SessionPolicy) resolveCreatureTemplateQuery(action map[string]any) (PolicyDispatch, error) {
	sid, _ := action["sessionId"].(string)
	self, _ := action["selfGuid"].(string)
	body, bodyOK := instanceEntryUint64(self, false)
	visit, visitOK := instanceEntryUint64(action["visitId"], false)
	_, seqOK := instanceEntryUint64(action["observationSequence"], false)
	target, targetOK := instanceEntryUint64(action["targetGuid"], false)
	entry := creaturequery.EntryForGUID(target)
	if !bodyOK || !visitOK || !targetOK || !seqOK || entry == 0 ||
		action["entry"] != float64(entry) || !p.instanceEntryIdentity(sid, self, body) {
		return PolicyDispatch{}, status.Error(codes.InvalidArgument, "current body, visit, observation and matching creature GUID/entry required")
	}
	m := p.manager
	inst, md, err := m.lookup("buddy-world", "snapshot", true)
	if err != nil {
		return PolicyDispatch{}, err
	}
	if md.Path() != worldv1.BuddyWorld_Snapshot_FullMethodName || !observedRequestMatches(md.Descriptor().Input(), &worldv1.SnapshotRequest{}) ||
		md.Descriptor().Output().FullName() != (&worldv1.SnapshotResponse{}).ProtoReflect().Descriptor().FullName() || m.session.SendScopedPacket == nil {
		return PolicyDispatch{}, status.Error(codes.FailedPrecondition, "typed World snapshot and scoped creature query transport required")
	}
	return PolicyDispatch{Module: actionsModule, Send: func(ctx context.Context) (behavior.ActionOutcome, map[string]any) {
		result := map[string]any{"capability": "query_creature_template", "target_guid": action["targetGuid"],
			"entry": entry, "phase": "not_dispatched", "transport_written": false, "effect_observed": false}
		current, ok := ctx.Value(policyEncounterVisitKey{}).(policyEncounterObservation)
		origin := modsession.WriteOriginFromContext(ctx)
		if !ok || current.visit != visit || current.sequence != action["observationSequence"] || origin.Writer != "lua" ||
			origin.Module != actionsModule || origin.SessionID != sid || origin.ActionID == "" || !p.instanceEntryIdentity(sid, self, body) {
			return behavior.ActionNotDispatched, result
		}
		w := new(worldv1.SnapshotResponse)
		if err := m.invoke(ctx, internalCall, "session-policy", "buddy-world", inst, md, &worldv1.SnapshotRequest{CreatureGuid: target}, w); err != nil {
			return behavior.ActionNotDispatched, policyDispatchError(result, err)
		}
		scope, packets := creatureQueryVisit(w, body, visit)
		if scope == nil {
			result["phase"] = "creature_source_unavailable"
			return behavior.ActionNotDispatched, result
		}
		result["worldObservationRevision"] = strconv.FormatUint(w.ObservedPackets, 10)
		npc := w.GetRequestedCreature()
		if npc == nil {
			result["phase"] = "creature_not_observed"
			return behavior.ActionNotDispatched, result
		}
		if npc.GetGuid() != target || npc.GetEntry() != entry || !npc.GetPresent() || !npc.GetMapKnown() || npc.GetMapId() != scope.GetMapId() {
			result["phase"] = "creature_source_unavailable"
			return behavior.ActionNotDispatched, result
		}
		var superseded atomic.Bool
		ctx = modsession.WithCreatureTemplateSource(ctx, func(selected uint64) bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			if selected != target || !m.currentRouteSessionLocked(sid, body) {
				return false
			}
			if m.worldPackets != packets {
				superseded.Store(true)
				return false
			}
			return true
		})
		err := m.session.SendScopedPacket(ctx, opcode.CMSGCreatureQuery, creaturequery.Request(entry, target), scope)
		if modcb.PacketWasNotDispatched(err) {
			// Only an actually unwritten stale visibility check can be
			// reconsidered by Lua from a newer observed World revision.
			result["retryFreshObservation"] = superseded.Load()
			return behavior.ActionNotDispatched, policyDispatchError(result, err)
		}
		if err != nil {
			result["phase"], result["reconciliationRequired"] = "write_outcome_unknown", true
			return behavior.ActionSettledUnverified, policyDispatchError(result, err)
		}
		result["phase"], result["transport_written"] = "awaiting_template_response", true
		return behavior.ActionSettledUnverified, result
	}}, nil
}

func creatureQueryVisit(w *worldv1.SnapshotResponse, body, visit uint64) (*modv1.TransportScope, uint64) {
	self, authority := w.GetSelf(), w.GetSelfMotionAuthority()
	scope := authority.GetTransportScope()
	if w.GetVisitRevision() != visit || self.GetGuid() != body || !self.GetPresent() || !self.GetMapKnown() ||
		authority.GetSelfGuid() != body || authority.GetVisitRevision() != visit || !scope.GetVisitBound() ||
		scope.GetConnectionId() == "" || scope.GetSelfGuid() != body || scope.GetMapId() != self.GetMapId() || scope.GetVisitRevision() == 0 {
		return nil, 0
	}
	count, overflow := bits.Add64(w.ObservedPackets, w.IgnoredPackets, 0)
	count, overflow2 := bits.Add64(count, w.MalformedPackets, 0)
	if overflow != 0 || overflow2 != 0 || count == 0 || count == math.MaxUint64 {
		return nil, 0
	}
	return scope, count
}
