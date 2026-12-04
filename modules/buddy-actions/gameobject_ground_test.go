package buddyactions

import (
	"context"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestObservedDoorGroundUsesSettledBodyAndRechecksSight(t *testing.T) {
	for _, change := range []string{"current", "wrong token", "wrong visit", "out of range", "non door", "unknown flags", "already open", "not selectable", "no sight", "changed during sight", "missing body", "moving body"} {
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
			x.s.crowdControlSight = func(context.Context, string, uint32, position, position) (bool, error) {
				if change == "changed during sight" {
					object.PositionRevision++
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
			v, e := x.s.Inspect(ctx, r)
			if len(x.f.packets) != before {
				t.Fatal("inspection wrote physical packet")
			}
			if change == "current" {
				if e != nil || v.WorldPacketCount == 0 || !proto.Equal(v.SourceScope, x.f.ownMovementReport.TransportScope) || v.Object.Guid != object.Guid {
					t.Fatal(v, e)
				}
			} else if e == nil {
				t.Fatal("unsafe object proof admitted", change, v)
			}
		})
	}
}
