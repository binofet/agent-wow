package world

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	actions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func placedBody(t *testing.T, guid byte, count uint32, x, y, z float32) []byte {
	t.Helper()
	info, err := movementinfo.Encode(movementinfo.Info{X: x, Y: y, Z: z, Time: 3801, Orientation: 1})
	if err != nil {
		t.Fatal(err)
	}
	return append(binary.LittleEndian.AppendUint32([]byte{1, guid}, count), info...)
}

func deliverPlacementWorld(t *testing.T, c *bodyContinuitySession, order *modv1.WorldPacket) bool {
	t.Helper()
	stream := &bodyUpdateTrailer{}
	if _, err := c.w.OnPacket(grpc.NewContextWithServerTransportStream(context.Background(), stream), order); err != nil {
		t.Fatal(err)
	}
	if rows := stream.md.Get(modcb.KnockbackPoseTrailer); len(rows) == 1 {
		c.e.s.recordOwnPose(order.TransportScope, []byte(rows[0]))
	}
	if rows := stream.md.Get(modcb.StandingPlacementTrailer); len(rows) == 1 && rows[0] == "1" {
		c.e.s.confirmPlacement(order)
		return true
	}
	return false
}

func TestNearPlacementRequiresCurrentReceivedBodyAndWrittenFallingFrame(t *testing.T) {
	for _, mode := range []string{"dry", "no_world", "no_geometry", "foreign_mover", "dead", "lost_control", "replaced_at_final_read", "partial_fall", "previous_impulse", "knockback_before_first_fall", "hull_visible", "new_visit", "midfall_control", "malformed_mode", "wall_measurement"} {
		t.Run(mode, func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.e.s.started = time.Now()
			knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 3, 4, 20, 1))
			knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 3, 4, 20, 1))
			if mode == "dead" {
				knockbackToWorld(t, c, opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0)))
			}
			if mode == "lost_control" {
				knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			}
			var prior *modv1.WorldPacket
			if mode == "previous_impulse" {
				prior = knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 1, 1, 0, 3, -6))
				if c.e.s.readKnockback(prior, false) == nil {
					t.Fatal("missing prior physical ACK")
				}
			}
			guid := byte(99)
			if mode == "foreign_mover" {
				guid = 5
			}
			body := placedBody(t, guid, 42, 3, 4, 50)
			if mode == "malformed_mode" {
				body[6] = 1
			}
			if _, err := c.e.handlePacket(packet{opcode: opcode.MSGMoveTeleportAck, body: body}); err != nil {
				t.Fatal(err)
			}
			order := &modv1.WorldPacket{Opcode: opcode.MSGMoveTeleportAck, Payload: body, TransportScope: c.e.transport.snapshot()}
			if mode == "foreign_mover" {
				if c.e.pendingPlacement != nil || conn.writes != 0 {
					t.Fatal("foreign body started movement")
				}
				return
			}
			if mode == "previous_impulse" && (c.e.s.readKnockback(prior, false) == nil || c.e.s.readKnockback(prior, true) != nil || c.e.impulse != nil && !c.e.impulse.finished) {
				t.Fatal("supersession lost prior ACK or credited a landing")
			}
			if mode == "malformed_mode" {
				if c.e.pendingPlacement != nil || conn.writes != 1 || conn.opcodes[0] != opcode.MSGMoveTeleportAck {
					t.Fatal("non-standing placement changed normal ACK or started a fall", conn.opcodes)
				}
				return
			}
			if mode == "hull_visible" {
				c.e.s.routeHulls.visible = map[uint64]modcb.RouteHull{17: {GUID: 17}}
			}
			start := c.e.pendingPlacement
			if start == nil || c.e.s.readKnockback(order, false).GetOpcode() != opcode.MSGMoveTeleportAck {
				t.Fatal("missing original near placement ACK")
			}
			const flight = 500 * time.Millisecond
			q := start.point(flight)
			contact, _ := movementinfo.MoverFrame(99, movementinfo.Info{Time: 500, X: q.X, Y: q.Y, Z: q.Z, Orientation: start.launch.Orientation})
			if mode == "wall_measurement" {
				var err error
				contact, err = movementinfo.MeasuredSlidingKnockbackContact(99, movementinfo.Info{Time: 500, X: q.X, Y: q.Y, Z: q.Z, Orientation: start.launch.Orientation}, movementinfo.KnockbackImpact{AtMs: 50, NormalX: 1, RestartFall: true})
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode != "no_geometry" {
				c.e.s.acceptKnockbackContact(order, contact)
			}
			if mode != "no_world" {
				deliverPlacementWorld(t, c, order)
			}
			before := conn.writes
			c.e.startKnockbackPlan()
			if mode == "wall_measurement" || mode == "no_geometry" || mode == "no_world" || mode == "dead" || mode == "lost_control" || mode == "hull_visible" {
				if c.e.impulse != nil || c.e.s.readKnockback(order, true) != nil || conn.writes != before {
					t.Fatal("unproved source started a fall")
				}
				return
			}
			if c.e.impulse != start || start.contact == nil {
				t.Fatal("valid flight did not acquire current body")
			}
			if mode == "knockback_before_first_fall" {
				// A new actual order can still start from the received placement before the first gravity frame is written.
				replacement := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 44, 1, 0, 3, -6))
				if c.e.s.readKnockback(replacement, false).GetOpcode() != opcode.CMSGMoveKnockBackAck || c.e.s.readKnockback(order, true) != nil {
					t.Fatal("new realm impulse failed to use actual placed body", conn.opcodes)
				}
				return
			}
			if mode == "replaced_at_final_read" {
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					_, err := c.e.handlePacket(packet{opcode: opcode.MSGMoveTeleportAck, body: placedBody(t, 99, 43, 7, 8, 10)})
					return err
				}
			}
			if mode == "partial_fall" {
				conn.fail = true
			}
			// A delayed measurement or first scheduling tick must still begin at
			// the received XYZ; a stationary teleport ACK is not an airborne write.
			start.start = time.Now().Add(-2 * time.Second)
			err := c.e.advanceKnockback()
			if mode == "replaced_at_final_read" {
				if err != nil || conn.writes != before+1 || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveTeleportAck || c.e.s.readKnockback(order, true) != nil {
					t.Fatal("old fall survived newer real placement", err, conn.opcodes)
				}
				return
			}
			if mode == "partial_fall" {
				if err == nil || !start.finished || c.e.s.readKnockback(order, true) != nil || c.e.s.readKnockback(order, false).GetOpcode() != opcode.MSGMoveTeleportAck {
					t.Fatal("partial fall must retain the known placement ACK without a landing", err)
				}
				writes := conn.writes
				c.e.startKnockbackPlan()
				if err := c.e.advanceKnockback(); err != nil || conn.writes != writes {
					t.Fatal("partial fall repeated the original movement", err)
				}
				return
			}
			first, ok := movementinfo.OwnFrame(c.e.ownMovementReport.GetPayload(), 99)
			if err != nil || !ok || first.Z != 50 || first.FallTime != 0 || !first.JumpPresent || first.Jump.XYSpeed != 0 || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveHeartbeat {
				t.Fatal("missing first actual falling frame", err, first, conn.opcodes)
			}
			if mode == "new_visit" || mode == "midfall_control" {
				if mode == "new_visit" {
					knockbackToWorld(t, c, opcode.SMSGNewWorld, positionBody(1, 3, 4, 10, 1))
				} else {
					knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
				}
				writes := conn.writes
				start.start = time.Now().Add(-flight)
				if err = c.e.advanceKnockback(); err != nil || conn.writes != writes || c.e.s.readKnockback(order, true) != nil {
					t.Fatal("new visit or control loss credited a landing", err, conn.opcodes)
				}
				return
			}
			start.start = time.Now().Add(-flight)
			if err = c.e.advanceKnockback(); err != nil {
				t.Fatal(err)
			}
			landed := c.e.s.readKnockback(order, true)
			i, ok := movementinfo.OwnFrame(landed.GetPayload(), 99)
			if !ok || landed.Opcode != opcode.MSGMoveFallLand || i.FallTime != 500 || i.Time != first.Time+500 || i.Z != q.Z || i.X != 3 || i.Y != 4 {
				t.Fatal("missing measured contact", landed)
			}
		})
	}
}

func TestCopiedUnsupportedNearPlacementRunsGravityInCombat(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_POOL_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_POOL_TEST_DATA_DIR to extracted client geometry")
	}
	c, conn := newBodyContinuitySession(t)
	e := c.e
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, -56, 759, -29.88, 0))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, -56, 759, -29.88, 0))
	knockbackToWorld(t, c, opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0x80008)))
	a := actions.NewService(knockbackTestClient{c, false}, 99)
	a.SetNavigationDataDir(dir)
	c.w.ConfigureSession(knockbackTestClient{c, true})
	rt := &scopeObservedRuntime{observedRuntime: newObserved(), facts: make(chan *modv1.WorldPacket, 8)}
	e.s.modules, e.s.ctx, e.s.started = rt, context.Background(), time.Now()
	e.s.abort, e.s.startLogin, e.s.writes = make(chan struct{}), make(chan struct{}), make(chan writeRequest)
	e.s.knockbackReady = make(chan struct{}, 1)
	e.s.loginStarted.Store(true)
	in := make(chan packet, 8)
	done := make(chan error, 1)
	go func() { done <- e.loop(in) }()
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
	wire := placedBody(t, 99, 14, -39.39, 812.47, -11.64)
	in <- packet{opcode: opcode.MSGMoveTeleportAck, body: wire, receivedAt: time.Now()}
	var order *modv1.WorldPacket
	select {
	case order = <-rt.facts:
	case <-time.After(time.Second):
		t.Fatal("no received placement")
	}
	ack := e.s.readKnockback(order, false)
	placement, _ := movementinfo.ReadStandingPlacement(wire)
	if ack.GetOpcode() != opcode.MSGMoveTeleportAck || !placement.AcknowledgedBy(ack.GetPayload()) {
		t.Fatal("original ACK missing")
	}
	stream := &bodyUpdateTrailer{}
	if _, err := a.OnPacket(grpc.NewContextWithServerTransportStream(context.Background(), stream), order); err != nil {
		t.Fatal(err)
	}
	rows := stream.md.Get(modcb.KnockbackContactTrailer)
	if len(rows) != 1 {
		t.Fatal("no trusted geometry")
	}
	contact, clip, ok := movementinfo.ReadMeasuredKnockbackContact([]byte(rows[0]), 99)
	if !ok || clip != nil || contact.Time != 1363 || math.Abs(float64(contact.Z)+29.535835) > .01 {
		t.Fatal("wrong physical floor", contact)
	}
	e.s.acceptKnockbackContact(order, []byte(rows[0]))
	if !deliverPlacementWorld(t, c, order) {
		t.Fatal("missing live standing body on exact order")
	}
	before, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || before.Self.Z != placement.Position.Z || before.Self.PositionInferred || !before.Self.Alive {
		t.Fatal("missing initial received body", err)
	}
	var land *modv1.WorldPacket
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		land = e.s.readKnockback(order, true)
		if land != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	i, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || land.Opcode != opcode.MSGMoveFallLand || i.X != placement.Position.X || i.Y != placement.Position.Y || i.Z != contact.Z || i.FallTime != contact.Time {
		t.Fatal("missing actual physical flight/landing", land)
	}
	after, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || after.Self.Z != i.Z || !after.Self.PositionInferred || !proto.Equal(before.SelfMovementFacts.Info, after.SelfMovementFacts.Info) || before.SelfMovementFacts.Revision != after.SelfMovementFacts.Revision {
		t.Fatal("landing replaced realm receipt or failed to publish client position", after.Self, err)
	}
	state, err := a.Status(context.Background(), &emptypb.Empty{})
	if err != nil || state.GetPosition().GetZ() != contact.Z || !state.GetPosition().GetEstimated() {
		t.Fatal("Actions did not observe its actual written position", err, state.GetPosition())
	}
	stop()
	if conn.opcodes[0] != opcode.MSGMoveTeleportAck || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveFallLand || slices.Contains(conn.opcodes, opcode.CMSGMoveKnockBackAck) || len(conn.opcodes) < 4 || time.Since(e.s.started) < time.Duration(contact.Time)*time.Millisecond {
		t.Fatal("incorrect physical order or clock", conn.opcodes)
	}
}
