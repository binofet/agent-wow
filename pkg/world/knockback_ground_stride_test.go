package world

import (
	"context"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	actions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Pass the actual Actions callback metadata across the same RPC boundary as
// the normal native writer. The socket, World parser and Actions are real.
type groundStrideClient struct{ *bodyContinuitySession }

func (c groundStrideClient) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	ctx = metadata.NewIncomingContext(ctx, md)
	ctx = modsession.WithWriteOrigin(ctx, modsession.WriteOrigin{SessionID: "ground-stride", Module: "buddy-actions", Writer: "module"})
	_, _, err := c.e.writeContext(ctx, r.Opcode, r.Payload, r.TransportScope)
	return &emptypb.Empty{}, err
}

func TestCopiedNativeFormationKnockbackDuringFirstGroundStride(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_POOL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_POOL_TEST_DATA_DIR to the extracted client navigation")
	}
	c, socket := newBodyContinuitySession(t)
	c.e.s.started = c.started.Add(-time.Second) // same client clock returned by the fixture
	a := actions.NewService(groundStrideClient{c}, 99, "ground-stride")
	a.SetNavigationDataDir(dir)
	ctx := context.Background()
	// Load the installed tile before starting the ordinary foreground follow
	// controller. Place both observed bodies on the returned actual floor.
	path, err := buddynav.PlanMapContext(ctx, dir, 0, buddynav.Point{X: -5421.91, Y: -2920.91, Z: 347.645}, buddynav.Point{X: -5424.85, Y: -2929.87, Z: 347.645})
	if err != nil || len(path) < 2 {
		t.Fatal(err)
	}
	from, to := path[0], path[len(path)-1]
	for _, frame := range []struct {
		op   uint16
		wire []byte
	}{
		{opcode.SMSGLoginVerifyWorld, positionBody(0, from.X, from.Y, from.Z, 1)},
		{opcode.SMSGUpdateObject, bodyPlayerCreate(99, from.X, from.Y, from.Z, 1)},
		{opcode.SMSGUpdateObject, bodyPlayerCreate(3, to.X, to.Y, to.Z, 1)},
	} {
		_, p := c.observe(frame.op, frame.wire)
		if _, err := a.OnPacket(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Follow(ctx, &actionsv1.ToggleRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(socket.opcodes) == 0 && time.Now().Before(deadline) {
		a.Tick(ctx)
		if len(socket.opcodes) == 0 {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if !slices.Equal(socket.opcodes, []uint32{opcode.MSGMoveStartForward}) {
		state, _ := a.Status(ctx, &emptypb.Empty{})
		t.Fatalf("expected native formation START: %v, state %v", socket.opcodes, state)
	}
	first := c.e.lastWrittenPose
	start, ok := movementinfo.OwnFrame(first.packet.GetPayload(), 99)
	if !ok || start.Flags != 1 {
		t.Fatal("incomplete actual START", first.packet)
	}
	read := first.at.Add(178 * time.Millisecond)
	time.Sleep(time.Until(read))
	_, why := c.e.impulseOrigin(read)
	order := knockbackToWorldAt(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 37, 1, 0, 9, -4), read)
	k, _ := movementinfo.DecodeKnockback(order.Payload)
	launch, ok := k.ReadAcknowledgement(c.e.s.readKnockback(order, false).GetPayload())
	if !ok || !slices.Equal(socket.opcodes, []uint32{opcode.MSGMoveStartForward, opcode.CMSGMoveKnockBackAck}) {
		t.Fatalf("missing original impulse ACK between written START and next heartbeat: writes %v, reason %s", socket.opcodes, why)
	}
	dx, dy, dz := float64(launch.X-start.X), float64(launch.Y-start.Y), float64(launch.Z-start.Z)
	if math.Abs(math.Hypot(math.Hypot(dx, dy), dz)-7*.178) > .012 ||
		dx*math.Cos(float64(start.Orientation))+dy*math.Sin(float64(start.Orientation)) < 1.20 {
		t.Fatal("ACK did not locate running body on the entered ground segment", start, launch)
	}
}
