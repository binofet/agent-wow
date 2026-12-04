package buddyactions

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Models the actual callback distinction: strict current report is stale,
// settled source requires a STOP, and the self-body reader can independently
// certify the unchanged last written frame across classified updates.
type idleGroundStopSession struct {
	sessionAPI
	f          *fakeSession
	prior      *modv1.WorldPacket
	deny       bool
	reads      int
	changeLast bool
}

func (c *idleGroundStopSession) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if r.Module == "session" && !proto.Equal(c.f.ownMovementReport.GetTransportScope(), c.f.portalCoreScope) {
		switch r.Method {
		case modcb.OwnMovementReportMethod:
			return nil, status.Error(codes.FailedPrecondition, "current own movement report unavailable")
		case modcb.SettledBodyInputReportMethod:
			return nil, status.Error(codes.PermissionDenied, "body input report: settled_stop_unavailable")
		case modcb.SelfBodyInputReportMethod:
			c.reads++
			if c.deny {
				return nil, status.Error(codes.PermissionDenied, "body input report: own_motion_or_control")
			}
			p := proto.Clone(c.prior).(*modv1.WorldPacket)
			if c.changeLast && c.reads > 1 {
				p.Payload = append([]byte(nil), p.Payload...)
				p.Payload[len(p.Payload)-1] ^= 1
			}
			a, _ := anypb.New(p)
			return &modv1.InvokeModuleResponse{Result: a}, nil
		}
	}
	return c.sessionAPI.InvokeModule(ctx, r, opts...)
}

func TestNewGroundTripWritesItsOwnStopFromCertifiedPriorFrame(t *testing.T) {
	for _, mode := range []string{"known prior", "elapsed 200", "elapsed 850", "expired stop", "unknown", "control", "changed pose", "changed receipt", "wrong visit", "falling"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, ctx, advance := idleBodyFixture(t, true)
			s.refreshPositionLocked(f.world)
			s.posEstimated = true
			old := clonePortalScope(f.portalCoreScope)
			flags := uint32(1)
			p := s.pos
			switch mode {
			case "unknown":
				s.state.MotionUnconfirmed = true
			case "changed pose":
				p.x++
			case "wrong visit":
				old.VisitRevision++
			case "falling":
				flags = 0x1000
			}
			elapsed := time.Duration(0)
			if mode == "elapsed 200" {
				elapsed = 200 * time.Millisecond
			}
			if mode == "elapsed 850" {
				elapsed = 850 * time.Millisecond
			}
			prior := &modv1.WorldPacket{Opcode: opcode.MSGMoveHeartbeat, Payload: bodyMovementPacket(s.selfGUID, 12, p, flags, elapsed, 0, 0, 0, false, false), TransportScope: old}
			f.ownMovementReport = prior
			f.portalCoreScope.MotionRevision++
			f.world.SelfMotionAuthority.TransportScope = clonePortalScope(f.portalCoreScope)
			c := &idleGroundStopSession{sessionAPI: s.session, f: f, prior: prior, deny: mode == "control", changeLast: mode == "changed receipt"}
			s.session = c
			b, err := s.newBodyMotionScopeLocked(ctx, r.IdleToken, f.world, false, "ground_travel", nil)
			if mode != "known prior" && mode != "elapsed 200" && mode != "elapsed 850" && mode != "expired stop" {
				if err == nil {
					t.Fatal("unsafe prior admitted", mode, b)
				}
				if len(f.packets) != 0 {
					t.Fatal("refusal wrote", f.packets)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !b.cleanupOnly || len(f.packets) != 0 || c.reads < 2 {
				t.Fatal("prior was treated as already stopped", b, c.reads)
			}
			if mode == "expired stop" {
				advance(30 * time.Second)
				if s.movementLocked(context.WithValue(ctx, idleMotionScopeKey{}, b), opcode.MSGMoveStop, s.pos, false) || len(f.packets) != 0 {
					t.Fatal("new request gained owed-cleanup expiry exemption", s.stateLocked(), f.packets)
				}
				return
			}
			if !s.movementLocked(context.WithValue(ctx, idleMotionScopeKey{}, b), opcode.MSGMoveStop, s.pos, false) {
				t.Fatal(s.stateLocked())
			}
			if countPackets(f, opcode.MSGMoveStop) != 1 || s.state.MotionUnconfirmed || s.state.Moving {
				t.Fatal("no new physical STOP", s.stateLocked(), f.packets)
			}
			fresh, err := s.newBodyMotionScopeLocked(ctx, r.IdleToken, f.world, false, "ground_travel", nil)
			if err != nil || fresh.cleanupOnly {
				t.Fatal("fresh trip still blocked", fresh, err)
			}
			if !s.movementLocked(context.WithValue(ctx, idleMotionScopeKey{}, fresh), opcode.MSGMoveStartForward, s.pos, true) || countPackets(f, opcode.MSGMoveStartForward) != 1 {
				t.Fatal("fresh trip did not start", s.stateLocked(), f.packets)
			}
		})
	}
}

func TestTravelToEstablishesNewStopBeforeUsingStaleIdlePose(t *testing.T) {
	s, f, r, ctx, _ := idleBodyFixture(t, true)
	s.SetNavigationDataDir("/fixture/client-data")
	s.refreshPositionLocked(f.world)
	s.posEstimated = true
	prior := &modv1.WorldPacket{Opcode: opcode.MSGMoveHeartbeat, Payload: bodyMovementPacket(s.selfGUID, 12, s.pos, 1, 0, 0, 0, 0, false, false), TransportScope: clonePortalScope(f.portalCoreScope)}
	f.ownMovementReport = prior
	f.portalCoreScope.MotionRevision++
	f.world.SelfMotionAuthority.TransportScope = clonePortalScope(f.portalCoreScope)
	s.session = &idleGroundStopSession{sessionAPI: s.session, f: f, prior: prior}
	historical := &actionsv1.TransportFailure{Sequence: 7, Opcode: opcode.MSGMoveHeartbeat, Error: "known prior no-write"}
	s.state.LastTransportFailure = historical
	out, err := s.TravelTo(ctx, &actionsv1.TravelToRequest{Token: r.IdleToken, MapId: s.posMap, X: s.pos.x, Y: s.pos.y, Z: s.pos.z})
	if err != nil || out.Reason != "exploration_within_distance" || out.MotionUnconfirmed || out.Moving || countPackets(f, opcode.MSGMoveStop) != 1 || len(f.packets) != 1 || s.state.LastTransportFailure != historical {
		t.Fatal("new travel did not establish its own STOP or rewrote history", out, err, f.packets)
	}
}
