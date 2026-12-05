package world

import (
	"bytes"
	"context"
	"math"
	"os"
	"testing"
	"time"

	actions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestCopiedWallImpulseRunsActualOwnerClockToRealFloor(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_POOL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_POOL_TEST_DATA_DIR to copied client geometry")
	}
	c, conn := newBodyContinuitySession(t)
	e := c.e
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 37.30794906616211, 194.79364013671875, -3.474928855895996, 1.0694634914398193))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 37.30794906616211, 194.79364013671875, -3.474928855895996, 1.0694634914398193))
	before, _ := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	originalRealmFacts := proto.Clone(before.SelfMovementFacts.Info)
	a := actions.NewService(knockbackTestClient{c, false}, 99)
	a.SetNavigationDataDir(dir)
	c.w.ConfigureSession(knockbackTestClient{c, true})
	rt := &scopeObservedRuntime{observedRuntime: newObserved(), facts: make(chan *modv1.WorldPacket, 8)}
	e.s.modules, e.s.ctx, e.s.started = rt, context.Background(), time.Now()
	e.s.abort, e.s.startLogin, e.s.writes = make(chan struct{}), make(chan struct{}), make(chan writeRequest)
	e.s.knockbackReady = make(chan struct{}, 1)
	e.s.loginStarted.Store(true)
	incoming := make(chan packet, 8)
	done := make(chan error, 1)
	go func() { done <- e.loop(incoming) }()
	stopped := false
	stop := func() {
		if !stopped {
			close(e.s.abort)
			<-done
			e.pongTimer.Stop()
			stopped = true
		}
	}
	t.Cleanup(stop)
	incoming <- packet{opcode: opcode.SMSGMoveKnockBack, body: impulseOrder(99, 7, -.4805968403816223, -.8769416213035583, 12.5, -20.399999618530273), receivedAt: time.Now()}
	var order *modv1.WorldPacket
	select {
	case order = <-rt.facts:
	case <-time.After(time.Second):
		t.Fatal("actual incoming order not published")
	}
	c.deliver(order)
	ack := e.s.readKnockback(order, false)
	if ack == nil {
		t.Fatal("required ACK absent")
	}
	originalACK := bytes.Clone(ack.Payload)
	stream := &bodyUpdateTrailer{}
	if _, err := a.OnPacket(grpc.NewContextWithServerTransportStream(context.Background(), stream), order); err != nil {
		t.Fatal(err)
	}
	rows := stream.md.Get(modcb.KnockbackContactTrailer)
	if len(rows) != 1 {
		t.Fatal("native geometry did not emit a measured contact", stream.md)
	}
	contact, stopTime, impact, ok := movementinfo.ReadKnockbackMeasurement([]byte(rows[0]), 99)
	if !ok || stopTime != nil || impact == nil || impact.RestartFall || impact.AtMs < 900 || impact.AtMs > 1100 || contact.Time < 2000 || contact.Time > 2200 || contact.Z > 0 {
		t.Fatal("wall became a landing or lost its measured phase", contact, impact)
	}
	e.s.acceptKnockbackContact(order, []byte(rows[0]))
	var land *modv1.WorldPacket
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		land = e.s.readKnockback(order, true)
		if land != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	info, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || land.Opcode != opcode.MSGMoveFallLand || info.FallTime != contact.Time || info.X != contact.X || info.Y != contact.Y || info.Z != contact.Z {
		t.Fatal("no actual floor/elapsed landing", land, info, contact)
	}
	if time.Since(e.s.started) < time.Duration(contact.Time)*time.Millisecond {
		t.Fatal("landing clock was accelerated")
	}
	after, _ := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if !after.Self.PositionKnown || !after.Self.PositionInferred || after.Self.Z != contact.Z || !proto.Equal(originalRealmFacts, after.SelfMovementFacts.Info) {
		t.Fatal("landing invented realm pose or did not restore client position", after.Self)
	}
	state, err := a.Status(context.Background(), &emptypb.Empty{})
	if err != nil || !state.GetPosition().GetKnown() || state.Position.Z != contact.Z {
		t.Fatal("native Actions cannot use its measured landing", state, err)
	}
	next := info
	next.Flags, next.FallTime, next.Time = 1, 0, e.s.Clock()
	wire, _ := movementinfo.MoverFrame(99, next)
	if err = e.s.SendScopedPacket(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, land.TransportScope); err != nil {
		t.Fatal("new scoped ability after real landing", err)
	}
	stop()
	if !bytes.Equal(originalACK, e.s.knockbackReports.ack.Payload) {
		t.Fatal("original ACK changed")
	}
	ackCount := 0
	for _, op := range conn.opcodes {
		if op == opcode.CMSGMoveKnockBackAck {
			ackCount++
		}
	}
	if ackCount != 1 || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveStartForward {
		t.Fatal("ACK replay or missing new input", conn.opcodes)
	}
	if math.Abs(float64(contact.Z)+3.474928855895996) > .05 {
		t.Fatal("wall intersection was reported as ground", contact)
	}
}
