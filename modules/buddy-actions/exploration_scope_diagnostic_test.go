package buddyactions

import (
	"context"
	"errors"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type constructorDiagnosticSession struct {
	sessionAPI
	failReport     func() bool
	beforeSnapshot func()
}

func (c *constructorDiagnosticSession) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, opts ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	if r.Module == "session" && c.failReport != nil && c.failReport() && (r.Method == modcb.OwnMovementReportMethod || r.Method == modcb.SelfBodyInputReportMethod || r.Method == modcb.SettledBodyInputReportMethod) {
		return nil, status.Error(codes.Unavailable, "fixture_original_body_proof_unavailable")
	}
	if r.Module == "buddy-world" && c.beforeSnapshot != nil {
		c.beforeSnapshot()
	}
	return c.sessionAPI.InvokeModule(ctx, r, opts...)
}

func TestExplorationScopeConstructorRetainsOriginalRefusalWithoutPacketAttempt(t *testing.T) {
	for _, mode := range []string{"ground", "destination"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, ctx, _ := idleBodyFixture(t, true)
			s.SetNavigationDataDir("/fixture/client-data")
			fail := mode == "ground"
			s.session = &constructorDiagnosticSession{sessionAPI: s.session, failReport: func() bool { return fail }}
			s.refreshPositionLocked(f.world)
			to := s.pos
			to.x += 8
			if mode == "destination" {
				s.planMapPath = func(context.Context, string, uint32, position, position) ([]position, error) {
					return nil, errors.New("fixture mixed corridor")
				}
				s.planSwimPath = func(_ context.Context, _ string, _ uint32, a, b buddynav.Point) ([]buddynav.SwimPoint, error) {
					fail = true
					mid := a
					mid.X = (a.X + b.X) / 2
					return []buddynav.SwimPoint{{Point: a}, {Point: mid, Swimming: true}, {Point: b}}, nil
				}
			}
			prior := &actionsv1.TransportFailure{Sequence: 777, Opcode: 238, Error: "original unrelated receipt"}
			s.state.LastTransportFailure = prior
			out, err := s.TravelTo(ctx, &actionsv1.TravelToRequest{Token: r.IdleToken, MapId: f.world.Self.MapId, X: to.x, Y: to.y, Z: to.z})
			if err != nil || out.Reason != "exploration_idle_scope_unavailable" || !strings.Contains(out.NavReason, "fixture_original_body_proof_unavailable") ||
				out.MotionUnconfirmed || out.Moving || len(f.packets) != 0 || s.state.TransportWrites != 0 || s.state.LastTransportFailure != prior || s.interactionToken != r.IdleToken {
				t.Fatal("constructor refusal lost its diagnostic or changed packet custody", mode, out, err, f.packets)
			}
		})
	}
}

func TestIdleScopeConstructorReportsExistingFinalCustodyFailure(t *testing.T) {
	s, f, r, ctx, _ := idleBodyFixture(t, true)
	s.refreshPositionLocked(f.world)
	s.session = &constructorDiagnosticSession{sessionAPI: s.session, beforeSnapshot: func() { s.clientControlLost = true }}
	scope, err := s.newIdleMotionScopeLocked(ctx, r.IdleToken, f.world, false)
	if scope != nil || !modcb.PacketWasNotDispatched(err) || !strings.Contains(err.Error(), "control_changed") || len(f.packets) != 0 || s.state.MotionUnconfirmed {
		t.Fatal("final current guard lost its precise no-write refusal", scope, err, f.packets)
	}
}
