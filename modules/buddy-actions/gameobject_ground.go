package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/channelstate"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The internal geometry read retains the original executor's item choice,
// ownership, template and exactly-once write; this read cannot open a door.
func (s *Service) inspectGameObjectGround(ctx context.Context, r *actionsv1.GameObjectGroundRequest) (*actionsv1.GameObjectGroundResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inspectGameObjectGroundLocked(ctx, r)
}
func (s *Service) inspectGameObjectGroundLocked(ctx context.Context, r *actionsv1.GameObjectGroundRequest) (*actionsv1.GameObjectGroundResponse, error) {
	if r == nil || r.SessionId == "" || r.SelfGuid == 0 || r.VisitId == 0 || r.Token == "" || r.ObjectEntry == 0 || r.ObjectGuid>>48 != 0xf110 || uint32(r.ObjectGuid>>24&0xffffff) != r.ObjectEntry || r.ExpectedPositionRevision == 0 {
		return nil, status.Error(codes.InvalidArgument, "exact body, visit, owned idle lease and observed object required")
	}
	r = proto.Clone(r).(*actionsv1.GameObjectGroundRequest)
	idle := &actionsv1.IdleInteractionRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, VisitId: r.VisitId, Owner: "exploration", Token: r.Token}
	if reason := s.idleInteractionGuardLocked(ctx, idle, s.now()); reason != "" {
		return nil, status.Error(codes.FailedPrecondition, reason)
	}
	stop, err := modcb.ReadSettledBodySource(ctx, s.session, r.SessionId, r.SelfGuid)
	if err != nil && status.Code(err) != codes.FailedPrecondition {
		return nil, err
	}
	read := func() (*worldv1.SnapshotResponse, position, *worldv1.GameObjectState, *modv1.TransportScope, error) {
		w, e := s.readWorldSnapshotRequest(ctx, &worldv1.SnapshotRequest{GameObjectEntry: r.ObjectEntry})
		if e != nil {
			return nil, position{}, nil, nil, e
		}
		fail := func() (*worldv1.SnapshotResponse, position, *worldv1.GameObjectState, *modv1.TransportScope, error) {
			return nil, position{}, nil, nil, status.Error(codes.FailedPrecondition, "current stationary body and observed reachable object required")
		}
		me := w.GetSelf()
		if !s.matchesCurrentEncounterVisitLocked(w) || w.VisitRevision != r.VisitId || safeQuestCharacterFlags(w, r.SelfGuid, movementflags.GroundCompatible, s.groundTravelUnitFlags(me)) != "" || !channelstate.Idle(me) || !me.HealthKnown || me.Health == 0 || me.MaxHealth == 0 || me.Health > me.MaxHealth || me.PositionRevision == 0 || me.PositionInferred || me.MovementFlags&0xff != 0 {
			return fail()
		}
		pos := playerPosition(me)
		var scope *modv1.TransportScope
		if stop != nil {
			i, ok := movementinfo.OwnFrame(stop.Payload, r.SelfGuid)
			if !ok || stop.Opcode != opcode.MSGMoveStop || !samePortalCoreVisit(stop.TransportScope, portalObservedWorldScope(w, r.SelfGuid)) || !movementflags.GroundCompatible(i.Flags, uint32(i.ExtraFlags)) || i.Flags&0xff != 0 || i.TransportPresent {
				return fail()
			}
			pos = position{i.X, i.Y, i.Z, i.Orientation}
			scope = stop.TransportScope
			if s.posKnown && (s.posMap != me.MapId || s.positionRevision != me.PositionRevision || s.pos != pos) {
				return fail()
			}
		} else {
			scope = s.receivedInteractionGround(r.SelfGuid, r.VisitId, w)
		}
		if scope == nil || !finite(pos) {
			return fail()
		}
		var object *worldv1.GameObjectState
		for _, g := range w.RequestedGameObjects {
			if g.GetGuid() == r.ObjectGuid {
				if object != nil {
					return fail()
				}
				object = g
			}
		}
		if object == nil || !object.Present || !object.TypeKnown || object.GameObjectType != 0 || !object.MapKnown || object.MapId != me.MapId || object.Entry != r.ObjectEntry || !object.PositionKnown || object.PositionRevision != r.ExpectedPositionRevision || !object.FlagsKnown || object.Flags&(1|0x10) != 0 || !object.StateKnown || object.State != 1 || !finite(position{object.X, object.Y, object.Z, 0}) || distance(pos, position{object.X, object.Y, object.Z, 0}) > 5 {
			return fail()
		}
		return w, pos, object, scope, nil
	}
	w, pos, obj, scope, err := read()
	if err != nil {
		return nil, err
	}
	clear, err := s.staticLineOfSightLocked(ctx, w.Self.MapId, pos, position{obj.X, obj.Y, obj.Z, 0})
	if err != nil || !clear {
		return nil, status.Error(codes.FailedPrecondition, "verified object line of sight required")
	}
	final, current, object, source, err := read()
	if err != nil {
		return nil, err
	}
	if current != pos || !sameGameObjectGroundFacts(obj, object) || !proto.Equal(scope, source) || flightpathWorldPacketCount(final) == 0 {
		return nil, status.Error(codes.FailedPrecondition, "object or body changed during sight check")
	}
	if reason := s.idleInteractionGuardLocked(ctx, idle, s.now()); reason != "" {
		return nil, status.Error(codes.FailedPrecondition, reason)
	}
	return &actionsv1.GameObjectGroundResponse{SourceScope: proto.Clone(source).(*modv1.TransportScope), Object: proto.Clone(object).(*worldv1.GameObjectState), WorldPacketCount: flightpathWorldPacketCount(final)}, nil
}

// GuardItem is called only through Runtime's authenticated QuestItems bridge.
// Item/template/receipt custody stays with that original executor. Its one
// prevalidated frame is sent under this exact idle lease, never selected here.
func (s *Service) GuardItem(ctx context.Context, q *actionsv1.GameObjectItemGuardRequest) (*actionsv1.GameObjectItemGuardResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	noWrite := func(reason string) (*actionsv1.GameObjectItemGuardResponse, error) {
		return &actionsv1.GameObjectItemGuardResponse{NotDispatched: true, Reason: reason}, nil
	}
	if q == nil || q.Ground == nil || !s.trustedEncounterHostLocked(ctx) || modcb.IncomingPolicyEncounterVisit(ctx) != q.Ground.VisitId || !modcb.ValidOwnedKeyItem(opcode.CMSGUseItem, q.Payload) {
		return noWrite("authenticated original item guard required")
	}
	q = proto.Clone(q).(*actionsv1.GameObjectItemGuardRequest)
	target, _ := movementinfo.CanonicalMover(q.Payload[24:])
	if target != q.Ground.ObjectGuid {
		return noWrite("guarded item target changed")
	}
	proof, err := s.inspectGameObjectGroundLocked(ctx, q.Ground)
	if err != nil {
		return noWrite(err.Error())
	}
	if proof.WorldPacketCount != q.ExpectedWorldPacketCount {
		return noWrite("item or object changed before its guarded write")
	}
	if err := ctx.Err(); err != nil {
		return noWrite(err.Error())
	}
	call, cancel := context.WithDeadline(ctx, s.interactionUntil)
	defer cancel()
	if err := call.Err(); err != nil {
		return noWrite("owned item lease expired before write")
	}
	err = s.sendPacketLocked(modcb.WithOwnedKeyItem(call, proof.WorldPacketCount), opcode.CMSGUseItem, q.Payload, proof.SourceScope)
	out := &actionsv1.GameObjectItemGuardResponse{SourceScope: proof.SourceScope}
	if err == nil {
		out.TransportWritten = true
	} else if modcb.PacketWasNotDispatched(err) {
		out.NotDispatched = true
		out.Reason = err.Error()
	} else {
		out.WriteUnconfirmed = true
		out.Reason = "guarded item transport outcome unknown; do not replay"
	}
	return out, nil
}

// Snapshot ages advance with the read clock, without a new object observation.
// Retain every observed field (including revisions and unknown fields) while
// comparing the two snapshots used to bind the same sight query.
func sameGameObjectGroundFacts(a, b *worldv1.GameObjectState) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	a = proto.Clone(a).(*worldv1.GameObjectState)
	b = proto.Clone(b).(*worldv1.GameObjectState)
	a.PositionAgeMs, a.ObservationAgeMs = 0, 0
	b.PositionAgeMs, b.ObservationAgeMs = 0, 0
	return proto.Equal(a, b)
}
