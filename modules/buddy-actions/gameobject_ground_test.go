package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"testing"
	"time"
)

func TestObservedDoorGroundUsesSettledBodyAndRechecksSight(t *testing.T) {
	for _, change := range []string{"current", "advancing ages", "wrong token", "wrong visit", "out of range", "non door", "unknown flags", "already open", "not selectable", "no sight", "changed during sight", "coordinates changed during sight", "flags changed during sight", "state changed during sight", "orientation changed during sight", "missing body", "moving body"} {
		t.Run(change, func(t *testing.T) {
			x := walkedToFlightmaster(t)
			ctx := context.Background()
			if _, e := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: x.token}); e != nil {
				t.Fatal(e)
			}
			lease, e := x.s.AcquireIdleInteraction(ctx, &actionsv1.IdleInteractionRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Owner: "exploration", LeaseMs: 30000})
			if e != nil {
				t.Fatal(e)
			}
			object := &worldv1.GameObjectState{Guid: uint64(0xf110)<<48 | 177221<<24 | 1, Entry: 177221, Present: true, MapKnown: true, MapId: x.f.world.Self.MapId, PositionKnown: true, PositionRevision: 7, X: x.s.pos.x + 2, Y: x.s.pos.y, Z: x.s.pos.z, TypeKnown: true, GameObjectType: 0, FlagsKnown: true, Flags: 34, StateKnown: true, State: 1}
			x.f.world.RequestedGameObjects = []*worldv1.GameObjectState{object}
			r := &actionsv1.GameObjectGroundRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Token: lease.Token, ObjectGuid: object.Guid, ObjectEntry: object.Entry, ExpectedPositionRevision: 7}
			observedAt := time.Now().Add(-700 * time.Second)
			object.PositionAgeMs = uint64(time.Since(observedAt).Milliseconds())
			object.ObservationAgeMs = object.PositionAgeMs
			x.s.crowdControlSight = func(context.Context, string, uint32, position, position) (bool, error) {
				if change == "advancing ages" {
					time.Sleep(2 * time.Millisecond)
					object.PositionAgeMs = uint64(time.Since(observedAt).Milliseconds())
					object.ObservationAgeMs = object.PositionAgeMs
				}
				switch change {
				case "changed during sight":
					object.PositionRevision++
				case "coordinates changed during sight":
					object.X += 0.1
				case "flags changed during sight":
					object.Flags ^= 2
				case "state changed during sight":
					object.State = 0
				case "orientation changed during sight":
					object.Orientation += 0.1
				}
				return change != "no sight", nil
			}
			switch change {
			case "wrong token":
				r.Token = "foreign"
			case "wrong visit":
				r.VisitId++
			case "out of range":
				object.X += 10
			case "non door":
				object.GameObjectType = 3
			case "already open":
				object.State = 0
			case "not selectable":
				object.Flags |= 0x10
			case "unknown flags":
				object.FlagsKnown = false
			case "missing body":
				x.f.ownMovementReport = nil
			case "moving body":
				x.f.ownMovementReport.Payload = movementPacket(x.s.selfGUID, 41000, x.s.pos, true)
			}
			before := len(x.f.packets)
			v, e := x.s.inspectGameObjectGround(ctx, r)
			if len(x.f.packets) != before {
				t.Fatal("inspection wrote physical packet")
			}
			if change == "current" || change == "advancing ages" {
				if e != nil || v.WorldPacketCount == 0 || !proto.Equal(v.SourceScope, x.f.ownMovementReport.TransportScope) || v.Object.Guid != object.Guid {
					t.Fatal(v, e)
				}
			} else if e == nil {
				t.Fatal("unsafe object proof admitted", change, v)
			}
		})
	}
}

type guardedItemSession struct {
	*flightpathSession
	send func(context.Context, *modv1.SendPacketRequest) (*emptypb.Empty, error)
}

func (f *guardedItemSession) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if r.Opcode == opcode.CMSGUseItem {
		return f.send(ctx, r)
	}
	return f.flightpathSession.SendPacket(ctx, r, opts...)
}
func TestGuardedItemHoldsExactLeaseThroughWriteAndUsesItsDeadline(t *testing.T) {
	for _, mode := range []string{"current", "advancing ages", "released before guard", "concurrent release", "untrusted", "expired"} {
		t.Run(mode, func(t *testing.T) {
			x := walkedToFlightmaster(t)
			ctx := context.Background()
			if _, err := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: x.token}); err != nil {
				t.Fatal(err)
			}
			x.s.now = time.Now
			lease, err := x.s.AcquireIdleInteraction(ctx, &actionsv1.IdleInteractionRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Owner: "exploration", LeaseMs: 30000})
			if err != nil {
				t.Fatal(err)
			}
			if err = x.s.UseHostEncounterWriter(testEncounterKey); err != nil {
				t.Fatal(err)
			}
			object := &worldv1.GameObjectState{Guid: uint64(0xf110)<<48 | 177221<<24 | 1, Entry: 177221, Present: true, MapKnown: true, MapId: x.f.world.Self.MapId, PositionKnown: true, PositionRevision: 7, X: x.s.pos.x + 2, Y: x.s.pos.y, Z: x.s.pos.z, TypeKnown: true, GameObjectType: 0, FlagsKnown: true, Flags: 34, StateKnown: true, State: 1}
			x.f.world.RequestedGameObjects = []*worldv1.GameObjectState{object}
			observedAt := time.Now().Add(-700 * time.Second)
			x.s.crowdControlSight = func(context.Context, string, uint32, position, position) (bool, error) {
				if mode == "advancing ages" {
					time.Sleep(2 * time.Millisecond)
					object.PositionAgeMs = uint64(time.Since(observedAt).Milliseconds())
					object.ObservationAgeMs = object.PositionAgeMs
				}
				return true, nil
			}
			p := make([]byte, 24)
			p[0], p[1], p[2] = 255, 92, 1
			binary.LittleEndian.PutUint32(p[3:], 3366)
			binary.LittleEndian.PutUint64(p[7:], 0x4000000000000011)
			binary.LittleEndian.PutUint32(p[20:], 0x800)
			p = spellcast.AppendPackedGUID(p, object.Guid)
			q := &actionsv1.GameObjectItemGuardRequest{Ground: &actionsv1.GameObjectGroundRequest{SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1, Token: lease.Token, ObjectGuid: object.Guid, ObjectEntry: object.Entry, ExpectedPositionRevision: 7}, ExpectedWorldPacketCount: flightpathWorldPacketCount(x.f.world), Payload: p}
			released := make(chan error, 1)
			writes := 0
			x.s.session = &guardedItemSession{flightpathSession: x.client, send: func(call context.Context, r *modv1.SendPacketRequest) (*emptypb.Empty, error) {
				if x.s.mu.TryLock() {
					x.s.mu.Unlock()
					t.Fatal("guard released native lease mutex before physical write")
				}
				deadline, ok := call.Deadline()
				if !ok || deadline.After(x.s.interactionUntil) || !time.Now().Before(deadline) {
					t.Fatal("missing actual lease deadline", deadline)
				}
				if mode == "concurrent release" {
					started := make(chan struct{})
					go func() {
						close(started)
						_, e := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: lease.Token, SessionId: x.s.sessionID, SelfGuid: x.s.selfGUID, VisitId: 1})
						released <- e
					}()
					<-started
					select {
					case e := <-released:
						t.Fatal("release interleaved the guarded write", e)
					default:
					}
				}
				if !bytes.Equal(r.Payload, p) || !proto.Equal(r.TransportScope, x.f.ownMovementReport.TransportScope) {
					t.Fatal("guard changed original frame or source")
				}
				writes++
				return &emptypb.Empty{}, nil
			}}
			if mode == "released before guard" {
				if _, e := x.s.ReleaseInteraction(ctx, &actionsv1.InteractionRelease{Owner: "exploration", Token: lease.Token}); e != nil {
					t.Fatal(e)
				}
			}
			if mode == "expired" {
				x.s.interactionUntil = time.Now().Add(-time.Millisecond)
			}
			call := encounterHostContext(testEncounterKey, 1)
			if mode == "untrusted" {
				call = ctx
			}
			result, e := x.s.GuardItem(call, q)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "current" || mode == "advancing ages" || mode == "concurrent release" {
				if !result.TransportWritten || writes != 1 {
					t.Fatal(result, writes)
				}
				if mode == "concurrent release" {
					if e = <-released; e != nil {
						t.Fatal(e)
					}
				}
			} else if !result.NotDispatched || writes != 0 {
				t.Fatal("revoked or unauthenticated guard wrote", result, writes)
			}
		})
	}
}
