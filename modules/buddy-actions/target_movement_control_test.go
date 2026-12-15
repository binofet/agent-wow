package buddyactions

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Live 14 Dec: the tank held a clear_area anchor movement owner in combat when
// SMSG_CLIENT_CONTROL_UPDATE withdrew its movement for 8 s. Every Lua approach
// in that window was a known no-write, but its reply could not say why. The
// reply now names the server-held body, and the next press after control
// returns moves the body again. Nothing in Go withholds that later press.
func TestApproachUnderServerHeldControlNamesTheFactAndResumesAfterRestore(t *testing.T) {
	s, f, r, ctx, _ := targetMovementFixture(t)
	if _, err := s.AcquireMovement(context.Background(), &actionsv1.MovementOwnerRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, Owner: "task:clear_area", LeaseMs: 5000}); err != nil {
		t.Fatal(err)
	}
	sendClientControl(s, s.selfGUID, 0)
	written := len(f.packets)
	for range 3 { // distinct Lua presses, each with its own explicit result
		_, err := s.ApproachTarget(ctx, r)
		if status.Code(err) != codes.FailedPrecondition || !strings.HasSuffix(status.Convert(err).Message(), ": client_control_lost") {
			t.Fatalf("approach under server-held control: %v", err)
		}
	}
	if len(f.packets) != written {
		t.Fatalf("a movement packet was written while the server held the body: %+v", f.packets[written:])
	}
	sendClientControl(s, s.selfGUID, 1)
	if _, err := s.ApproachTarget(ctx, r); status.Code(err) != codes.FailedPrecondition || !strings.HasSuffix(status.Convert(err).Message(), ": client_control_restoring") {
		t.Fatalf("approach before the restored position was read: %v", err)
	}
	s.Tick(context.Background()) // reads the restored position
	st, err := s.ApproachTarget(ctx, r)
	if err != nil || st.TransportWrites == 0 || len(f.packets) == written {
		t.Fatalf("approach after control returned: %v, %v", st, err)
	}
}
