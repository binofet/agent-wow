package world

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"google.golang.org/protobuf/proto"
)

type rateTestConn struct {
	*scopeWriteConn
	frames [][]byte
}

func (c *rateTestConn) Write(p []byte) (int, error) {
	c.frames = append(c.frames, bytes.Clone(p[6:]))
	return c.scopeWriteConn.Write(p)
}

func rateTestOrder(guid uint64, op uint16, counter uint32, value float32) []byte {
	b := binary.LittleEndian.AppendUint32(scopePackedGUID(guid), counter)
	if op == opcode.SMSGForceRunSpeedChange {
		b = append(b, 0)
	}
	return binary.LittleEndian.AppendUint32(b, math.Float32bits(value))
}

func rateTestSession(t *testing.T, moving bool) (*bodyContinuitySession, *rateTestConn, movementinfo.Info) {
	t.Helper()
	c, conn := newBodyContinuitySession(t)
	trace := &rateTestConn{scopeWriteConn: conn}
	c.e.s.conn = worldconn.New(trace)
	c.e.s.started = time.Now().Add(-time.Second)
	c.observe(opcode.SMSGLoginVerifyWorld, positionBody(429, -136.845, -493.702, -32.216, 0))
	c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, -136.845, -493.702, -32.216, 0))
	pos := movementinfo.Info{Time: 100, X: -73.781136, Y: -421.81818, Z: -4.218778, Orientation: 1.3323001}
	op := uint32(opcode.MSGMoveStop)
	if moving {
		pos.Flags = 1
		op = opcode.MSGMoveHeartbeat
	}
	wire, _ := movementinfo.MoverFrame(99, pos)
	ctx := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("a", 64)}))
	if _, _, err := c.e.writeContext(ctx, op, wire, c.e.transport.snapshot()); err != nil {
		t.Fatal(err)
	}
	return c, trace, pos
}

func checkRateTestACK(t *testing.T, wire []byte, counter uint32, v float32, pos movementinfo.Info) {
	t.Helper()
	c := teleportCursor{body: wire}
	if c.guid() != 99 || c.u32() != counter {
		t.Fatal("wrong ACK identity or counter")
	}
	i, n, err := movementinfo.DecodePrefix(wire[c.offset:])
	c.take(n)
	if err != nil || c.u32() != math.Float32bits(v) || !c.complete() || i.Time == pos.Time {
		t.Fatal("invalid ACK or stale clock", i, err)
	}
	pos.Time = i.Time
	if i != pos {
		t.Fatal("ACK substituted coordinates or mode", i, pos)
	}
}

func TestRealmMovementRatesRetainTheMeasuredBody(t *testing.T) {
	for _, rate := range movementinfo.RateFamilies() {
		for _, moving := range []bool{false, true} {
			label := "/stopped"
			if moving {
				label = "/moving"
			}
			t.Run(opcode.WorldName(uint32(rate.Order))+label, func(t *testing.T) {
				c, conn, pos := rateTestSession(t, moving)
				prior := c.e.s.OwnMovementReport()
				wire := rateTestOrder(99, rate.Order, 17, 5.75)
				c.observe(rate.Order, wire)
				receipt := modsession.WithSettledBodySource(context.Background())
				if moving {
					receipt = modsession.WithSelfBodyInput(context.Background())
				}
				if p, _ := c.e.s.bodyInputReport(receipt, ""); p != nil {
					t.Fatal("unacknowledged speed order released input")
				}
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || conn.opcodes[1] != uint32(rate.Ack) {
					t.Fatal("missing physical ACK", err, conn.opcodes)
				}
				checkRateTestACK(t, conn.frames[1], 17, 5.75, pos)
				proved, why := c.e.s.bodyInputReport(receipt, "")
				if !proto.Equal(proved, prior) || why != "" {
					t.Fatal("lost original body receipt after ACK", why)
				}
				if !moving {
					got, err := modcb.ReadSettledBodySource(context.Background(), c, "rate-receipt", 99)
					if err != nil || !proto.Equal(got, prior) {
						t.Fatal("new trip lost its original stopped source", err)
					}
				}
				c.observe(rate.Order, wire)
				if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 {
					t.Fatal("replayed realm order", err, conn.opcodes)
				}
				ctx := modsession.WithBodyInput(context.Background())
				newOp := uint32(opcode.MSGMoveStartForward)
				pos.Flags = 1
				if moving {
					newOp = opcode.MSGMoveStop
					pos.Flags = 0
				}
				next, _ := movementinfo.MoverFrame(99, pos)
				if _, _, err := c.e.writeContext(ctx, newOp, next, c.e.transport.snapshot()); err != nil || len(conn.frames) != 3 {
					t.Fatal("could not resume ordinary movement or finish owed STOP", err)
				}
			})
		}
	}
}

func TestRealmRateAppliesOnlyToTheMeasuredMode(t *testing.T) {
	for _, tc := range []struct {
		name           string
		order          uint16
		value          float32
		op             uint32
		flags          uint32
		stale, allowed bool
	}{
		{"dry after swim change", opcode.SMSGForceSwimSpeedChange, 6, opcode.MSGMoveHeartbeat, 1, true, true},
		{"old run selection", opcode.SMSGForceRunSpeedChange, 5, opcode.MSGMoveHeartbeat, 1, true, false},
		{"new run selection", opcode.SMSGForceRunSpeedChange, 5, opcode.MSGMoveHeartbeat, 1, false, true},
		{"zero run rate", opcode.SMSGForceRunSpeedChange, 0, opcode.MSGMoveHeartbeat, 1, false, false},
		{"owed stop at zero", opcode.SMSGForceRunSpeedChange, 0, opcode.MSGMoveStop, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, conn, info := rateTestSession(t, true)
			selected := c.e.transport.snapshot()
			c.observe(tc.order, rateTestOrder(99, tc.order, 37, tc.value))
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 {
				t.Fatal("rate wasn't acknowledged", err)
			}
			if !tc.stale {
				selected = c.e.transport.snapshot()
			}
			info.Flags = tc.flags
			body, _ := movementinfo.MoverFrame(99, info)
			_, _, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), tc.op, body, selected)
			if tc.allowed && (err != nil || len(conn.frames) != 3) ||
				!tc.allowed && (!modcb.PacketWasNotDispatched(err) || len(conn.frames) != 2) {
				t.Fatal("unexpected movement custody", err, conn.opcodes)
			}
		})
	}
}

func TestRealmRateLaterLivingUpdateCanRestoreZero(t *testing.T) {
	c, conn, info := rateTestSession(t, false)
	run := uint16(opcode.SMSGForceRunSpeedChange)
	c.observe(run, rateTestOrder(99, run, 11, 0))
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	info.Flags = 1
	canRun := func() bool { return c.e.rates.permitsInput(info, c.e.transport.scope) }
	if canRun() {
		t.Fatal("zero accepted")
	}
	for _, tc := range []struct {
		name    string
		payload []byte
		allowed bool
	}{
		{"foreign", bodyPlayerCreate(23, 12, 3, 4, 0), false},
		{"malformed", append(bodyPlayerCreate(99, 12, 3, 4, 0), 0), false},
		{"current living create", bodyPlayerCreate(99, 12, 3, 4, 0), true},
	} {
		if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGUpdateObject, body: tc.payload}); err != nil {
			t.Fatal(err)
		}
		if canRun() != tc.allowed || len(conn.frames) != 2 {
			t.Fatal(tc.name, canRun(), conn.opcodes)
		}
	}
}

func worldRateRoutes(t *testing.T) *moddisc.Definition {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "buddy-world")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"module.yaml", "module.pb", "compose.yaml"} {
		wire, err := os.ReadFile(filepath.Join("../../modules/buddy-world", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), wire, 0600); err != nil {
			t.Fatal(err)
		}
	}
	registry, err := moddisc.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	world, found := registry.Lookup("buddy-world")
	if !found {
		t.Fatal("public World absent")
	}
	return world
}

func TestRealmRateWorldManifestAndObservedValues(t *testing.T) {
	routes := worldRateRoutes(t)
	c, conn, pos := rateTestSession(t, false)
	ctx := context.Background()
	raw, _ := c.w.Snapshot(ctx, nil)
	if len(raw.GetSelf().GetMovementRates()) != 9 {
		t.Fatal("living update omitted rates", raw.Self.MovementRates)
	}
	for _, family := range movementinfo.RateFamilies() {
		method, ok := routes.Packet(family.Order)
		if !ok || method.Path() != "/warcraftbuddy.world.v1.BuddyWorld/OnPacket" {
			t.Fatal("unroutable World rate", family.Order)
		}
		rate := float32(family.Type) // includes an explicitly known zero
		c.observe(family.Order, rateTestOrder(99, family.Order, uint32(family.Type), rate))
		actual, _ := c.w.Snapshot(ctx, nil)
		row := actual.Self.GetMovementRates()[family.Type]
		if row.MoveType != uint32(family.Type) || row.SourceOpcode != uint32(family.Order) || row.OrderCounter == nil ||
			*row.OrderCounter != uint32(family.Type) || row.Rate != rate ||
			actual.Self.PositionRevision != raw.Self.PositionRevision || actual.Self.X != raw.Self.X ||
			actual.SelfMotionAuthority.GetTransportScope().GetMotionRevision() != c.e.transport.scope.MotionRevision {
			t.Fatal("World did not commit the exact rate/source independently of pose", row)
		}
	}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 10 {
		t.Fatal("wrong physical queue", err, conn.opcodes)
	}
	for n, family := range movementinfo.RateFamilies() {
		if conn.opcodes[n+1] != uint32(family.Ack) {
			t.Fatal("out of order ACK", conn.opcodes)
		}
		checkRateTestACK(t, conn.frames[n+1], uint32(n), float32(n), pos)
	}
	// An older counter cannot replace current speed. A malformed foreign
	// subject cannot withdraw ours; an incomplete own order must.
	rate := uint16(opcode.SMSGForceSwimSpeedChange)
	c.observe(rate, rateTestOrder(99, rate, 1, 99))
	bad := append(rateTestOrder(23, rate, 10, 8), 0)
	c.observe(rate, bad)
	now, _ := c.w.Snapshot(ctx, nil)
	if len(now.Self.MovementRates) != 9 || now.Self.MovementRates[3].Rate != 3 {
		t.Fatal("old or foreign rate replaced the current fact")
	}
	c.observe(rate, append(rateTestOrder(99, rate, 10, 8), 0))
	now, _ = c.w.Snapshot(ctx, nil)
	if len(now.Self.MovementRates) != 8 {
		t.Fatal("malformed own rate stayed certain", now.Self.MovementRates)
	}
	c.observe(opcode.SMSGNewWorld, positionBody(429, 1, 2, 3, 0))
	now, _ = c.w.Snapshot(ctx, nil)
	if len(now.Self.MovementRates) != 0 {
		t.Fatal("rate leaked across visit")
	}
}

// Drive the actual reader, owner loop and socket as an ordinary scoped mover.
// Two distinct controller orders and a retransmission cannot manufacture a
// second gameplay operation or cause the older login location to reappear.
func TestRealmRateOwnerLoopAnswersOnceAndResumesGround(t *testing.T) {
	current := movementinfo.Info{Time: 40000123, X: -73.781136, Y: -421.81818, Z: -4.218778, Orientation: 1.3323}
	original, _ := movementinfo.MoverFrame(99, current)
	ready := make(chan struct{})
	s := startTestSession(t, quietTimings(), func(p *testPeer) {
		p.login()
		if got := p.expect(opcode.MSGMoveStop); !bytes.Equal(got, original) {
			t.Error("unexpected original STOP")
		}
		first := rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25)
		p.send(opcode.SMSGForceSwimSpeedChange, first)
		checkRateTestACK(t, p.expect(opcode.CMSGForceSwimSpeedChangeAck), 31, 6.25, current)
		p.send(opcode.SMSGForceSwimSpeedChange, first)
		p.send(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 32, 7.0))
		checkRateTestACK(t, p.expect(opcode.CMSGForceRunSpeedChangeAck), 32, 7.0, current)
		p.send(opcode.SMSGForceSwimSpeedChange, first)
		p.sync(9)
		close(ready)
		p.expect(opcode.MSGMoveStartForward)
		p.closed()
	})
	ctx := modsession.WithBodyInput(context.Background())
	if err := s.SendScopedPacket(ctx, opcode.MSGMoveStop, original, s.TransportScope()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("realm orders did not receive their ACKs")
	}
	report, why := s.bodyInputReport(modsession.WithSettledBodySource(ctx), "")
	if report == nil || why != "" || !bytes.Equal(report.Payload, original) {
		t.Fatal("original gameplay receipt lost", why)
	}
	current.Flags = 1
	next, _ := movementinfo.MoverFrame(99, current)
	if err := s.SendScopedPacket(ctx, opcode.MSGMoveStartForward, next, s.TransportScope()); err != nil {
		t.Fatal(err)
	}
}

func TestRealmMovementRateSourceAndUncertainWrite(t *testing.T) {
	for _, which := range []string{"new correction", "pending then correction", "replacement visit", "partial", "final correction", "unsafe self control", "foreign", "malformed"} {
		t.Run(which, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			wire := rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25)
			if which == "foreign" {
				wire = rateTestOrder(88, opcode.SMSGForceSwimSpeedChange, 31, 6.25)
			}
			if which == "malformed" {
				wire = append(wire, 0)
			}
			if which == "pending then correction" {
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			}
			if which == "new correction" {
				c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
			}
			c.observe(opcode.SMSGForceSwimSpeedChange, wire)
			if which == "replacement visit" {
				c.observe(opcode.SMSGNewWorld, positionBody(429, 101, 104, 3, 0))
			}
			if which == "unsafe self control" {
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			}
			if which == "partial" {
				conn.fail = true
			}
			if which == "final correction" {
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
					return nil
				}
			}
			err := c.e.flushMovementRates()
			switch which {
			case "partial":
				if err == nil || !c.e.rates.entered || len(conn.frames) != 2 {
					t.Fatal("ambiguous ACK lost custody", err, conn.opcodes)
				}
				conn.fail = false
				c.observe(opcode.SMSGForceSwimSpeedChange, wire)
				if err = c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 {
					t.Fatal("partial ACK replayed", err)
				}
			case "new correction", "pending then correction", "final correction":
				if which != "new correction" {
					if err != nil || len(conn.frames) != 1 {
						t.Fatal("stale pose reached socket", err)
					}
					if which == "pending then correction" {
						c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
					}
					err = c.e.flushMovementRates()
				}
				pos.X, pos.Y, pos.Z, pos.Orientation = 13, 17, 19, .75
				if err != nil || len(conn.frames) != 2 {
					t.Fatal("fresh actual correction did not resolve pending order", err, conn.opcodes)
				}
				checkRateTestACK(t, conn.frames[1], 31, 6.25, pos)
			default:
				if err != nil || len(conn.frames) != 1 {
					t.Fatal("wrong authority reached socket", err, conn.opcodes)
				}
				if which == "malformed" || which == "unsafe self control" {
					if p, _ := c.e.s.bodyInputReport(modsession.WithSettledBodySource(context.Background()), ""); p != nil {
						t.Fatal("lost self/malformed barrier")
					}
				}
			}
		})
	}
}

func TestMovementRateForeignWireFamilies(t *testing.T) {
	const other = uint64(0xf130001234560078)
	for _, op := range []uint16{opcode.SMSGSplineMoveRoot, opcode.SMSGSplineMoveUnroot,
		opcode.SMSGSplineMoveFeatherFall, opcode.SMSGSplineMoveNormalFall, opcode.SMSGSplineMoveSetHover, opcode.SMSGSplineMoveUnsetHover,
		opcode.SMSGSplineMoveWaterWalk, opcode.SMSGSplineMoveLandWalk, opcode.SMSGSplineMoveStartSwim, opcode.SMSGSplineMoveStopSwim,
		opcode.SMSGSplineMoveSetRunMode, opcode.SMSGSplineMoveSetWalkMode, opcode.SMSGSplineMoveSetFlying, opcode.SMSGSplineMoveUnsetFlying,
		opcode.SMSGSplineMoveGravityDisable, opcode.SMSGSplineMoveGravityEnable} {
		body := scopePackedGUID(other)
		if !transportClearlyForeign(op, body, 99) || transportClearlyForeign(op, body, other) ||
			transportClearlyForeign(op, body[:len(body)-1], 99) || transportClearlyForeign(op, append(bytes.Clone(body), 0), 99) ||
			transportClearlyForeign(op, []byte{3, 1, 0}, 99) {
			t.Fatal("invalid standalone spline attribution", opcode.WorldName(uint32(op)))
		}
	}
	for _, r := range movementinfo.RateFamilies() {
		move, _ := movementinfo.MoverFrame(other, movementinfo.Info{X: 4})
		for _, v := range []struct {
			op   uint16
			body []byte
		}{
			{r.Order, rateTestOrder(other, r.Order, 9, 7)},
			{r.Spline, binary.LittleEndian.AppendUint32(scopePackedGUID(other), math.Float32bits(7))},
			{r.Observer, binary.LittleEndian.AppendUint32(move, math.Float32bits(7))},
		} {
			if !transportClearlyForeign(v.op, v.body, 99) || transportClearlyForeign(v.op, v.body, other) || transportClearlyForeign(v.op, v.body[:len(v.body)-1], 99) || transportClearlyForeign(v.op, append(bytes.Clone(v.body), 0), 99) {
				t.Fatal("invalid foreign attribution", opcode.WorldName(uint32(v.op)))
			}
			bad := bytes.Clone(v.body)
			binary.LittleEndian.PutUint32(bad[len(bad)-4:], math.Float32bits(float32(math.NaN())))
			if transportClearlyForeign(v.op, bad, 99) {
				t.Fatal("nonfinite rate admitted", v.op)
			}
		}
	}
	// An outside caller cannot manufacture a protocol ACK.
	c, _, _ := rateTestSession(t, false)
	if err := c.e.s.SendPacket(context.Background(), opcode.CMSGForceSwimSpeedChangeAck, nil); err == nil {
		t.Fatal("module could send a realm speed ACK")
	}
	if _, _, err := c.e.writeContext(context.Background(), opcode.CMSGForceSwimSpeedChangeAck, nil); !modcb.PacketWasNotDispatched(err) {
		t.Fatal("unbound physical ACK", err)
	}
}

func TestRealmRateDuringCommittedImpulseKeepsItsMeasuredContact(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	c.e.s.started = time.Now()
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(349, 55, 15, 3, 1))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 1))
	order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 0, 1, 0, 10, -8))
	k := c.e.impulse
	if k == nil {
		t.Fatal("missing real impulse")
	}
	const end = 800 * time.Millisecond
	pt := k.point(end)
	info := movementinfo.Info{Time: 800, X: pt.X, Y: pt.Y, Z: pt.Z, Orientation: k.launch.Orientation}
	wire, _ := movementinfo.MoverFrame(99, info)
	c.e.s.acceptKnockbackContact(order, wire)
	c.e.startKnockbackPlan()
	if k.contact == nil {
		t.Fatal("invalid contact")
	}
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 5, 5.5))
	if err := c.e.flushMovementRates(); err != nil || len(conn.opcodes) != 1 {
		t.Fatal("rate moved airborne body", err, conn.opcodes)
	}
	k.start = time.Now().Add(-end)
	if err := c.e.advanceKnockback(); err != nil || len(conn.opcodes) != 2 || conn.opcodes[1] != opcode.MSGMoveFallLand {
		t.Fatal("lost committed landing", err, conn.opcodes)
	}
	if err := c.e.flushMovementRates(); err != nil || len(conn.opcodes) != 3 || conn.opcodes[2] != opcode.CMSGForceSwimSpeedChangeAck {
		t.Fatal("missing post-landing rate acknowledgement", err, conn.opcodes)
	}
}

func TestRealmRateAtTaxiBoundaryRequiresCurrentReleasedRawBody(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	fare := binary.LittleEndian.AppendUint64(nil, flightmasterTestGUID)
	fare = binary.LittleEndian.AppendUint32(fare, 6)
	fare = binary.LittleEndian.AppendUint32(fare, 8)
	if err := c.e.write(opcode.CMSGActivatetaxi, fare); err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.SMSGActivatetaxireply, []byte{0, 0, 0, 0})
	c.observe(opcode.SMSGNewWorld, positionBody(0, 12, 21, 31, 1))
	rate := uint16(opcode.SMSGForceSwimSpeedChange)
	c.observe(rate, rateTestOrder(99, rate, 34, 6))
	before := len(conn.frames)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before {
		t.Fatal("reused departure or world-entry position", err)
	}
	c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 22, 35, .25))
	source := c.e.s.parsedOwnPose
	info, ok := movementinfo.OwnFrame(source.GetPayload(), 99)
	if !ok || info.X != 13 || c.e.s.taxiBodyOrigin == nil {
		t.Fatal("World did not actually provide the new body and its ground origin")
	}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != before+1 || conn.opcodes[before] != opcode.CMSGForceSwimSpeedChangeAck {
		t.Fatal("actual released receiving body did not acknowledge", err, conn.opcodes)
	}
	checkRateTestACK(t, conn.frames[before], 34, 6, info)
}

func TestRealmRateAcknowledgesObservedGroundedLandingWithElapsedFallTime(t *testing.T) {
	c, conn, pos := rateTestSession(t, false)
	pos.FallTime = 850
	wire, err := movementinfo.MoverFrame(99, pos)
	if err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.MSGMoveFallLand, wire)
	if p := c.e.s.parsedOwnPose; p == nil || !bytes.Equal(p.Payload, wire) {
		t.Fatal("missing actual parsed landing")
	}
	prior := c.e.s.OwnMovementReport()
	for n := uint32(1); n <= 300; n++ {
		c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, n, 7))
		if err := c.e.flushMovementRates(); err != nil {
			t.Fatalf("grounded landing required another gameplay move to acknowledge order %d: pending=%d writes=%d err=%v", n, len(c.e.rates.pending), len(conn.frames), err)
		}
		if len(conn.frames) == int(n)+1 {
			checkRateTestACK(t, conn.frames[n], n, 7, pos)
		}
	}
	if len(c.e.rates.pending) != 0 || len(conn.frames) != 301 {
		t.Fatal("orders remained pending without gameplay input", len(c.e.rates.pending), len(conn.frames))
	}
	if !proto.Equal(prior, c.e.s.OwnMovementReport()) {
		t.Fatal("protocol acknowledgement replaced gameplay receipt")
	}
}

func TestRealmRateElapsedFallTimeDoesNotAdmitAirborneOrUnsupportedMode(t *testing.T) {
	for _, flags := range []uint32{0x1000, 0x2000, 0x800, 0x02000000} {
		t.Run(opcode.WorldName(flags), func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			pos.FallTime = 850
			pos.Flags = flags
			pos.JumpPresent = flags&0x1000 != 0
			pos.PitchPresent = flags&0x02000000 != 0
			wire, err := movementinfo.MoverFrame(99, pos)
			if err != nil {
				t.Fatal(err)
			}
			c.observe(opcode.MSGMoveFallLand, wire)
			c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 1, 7))
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 || len(c.e.rates.pending) != 1 {
				t.Fatal("unsupported body admitted", flags, err, conn.opcodes)
			}
		})
	}
}

func TestRealmRateOverflowReportsOnlyBoundedEligibilityReason(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*bodyContinuitySession)
	}{
		{"ready", "ready", func(c *bodyContinuitySession) {}},
		{"unavailable", "scoped_write_unavailable", func(c *bodyContinuitySession) { c.e.phase = Closed }},
		{"visit", "visit_unbound", func(c *bodyContinuitySession) { c.e.transport.scope.VisitBound = false }},
		{"spline", "spline_active", func(c *bodyContinuitySession) { c.e.transport.scope.SplineActive = true }},
		{"impulse", "impulse_unfinished", func(c *bodyContinuitySession) { c.e.impulse = &knockbackMotion{} }},
		{"absent", "own_source_absent", func(c *bodyContinuitySession) { c.e.lastWrittenPose = writtenPose{}; c.e.s.parsedOwnPose = nil }},
		{"mismatch", "own_source_scope_mismatch", func(c *bodyContinuitySession) { c.e.transport.scope.MapId++ }},
		{"parse", "own_frame_parse_failed", func(c *bodyContinuitySession) { c.e.lastWrittenPose.packet.Payload = []byte{0} }},
		{"proof", "pose_proof_own_motion_or_control producer_op=0x159 producer=control same_self=true enabled=0", func(c *bodyContinuitySession) { c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			tc.change(c)
			prior := c.e.s.OwnMovementReport()
			c.e.rates.overflow = true
			c.e.rates.pending = make([]movementinfo.RatePacket, 256)
			err := c.e.flushMovementRates()
			want := "too many unacknowledged realm movement rate orders: pending=256 ack_entered=false source=" + tc.want
			if err == nil || err.Error() != want {
				t.Fatalf("wrong bounded diagnostic: %v want %s", err, want)
			}
			if len(conn.frames) != 1 || !proto.Equal(prior, c.e.s.OwnMovementReport()) || len(c.e.rates.pending) != 256 {
				t.Fatal("diagnostic changed packet or custody")
			}
		})
	}
	for _, reason := range []string{"private-packet-secret", modcb.BodyUpdateSelfField + " f_0016=private-value"} {
		got := ratePoseReasonLabel(reason)
		if strings.Contains(got, "private") || strings.Contains(got, "=") || len(got) > 64 {
			t.Fatal("unsafe reason detail", got)
		}
	}
}

func TestRealmRateMovementRefusalRetainsBoundedCurrentAckReason(t *testing.T) {
	c, conn, pos := rateTestSession(t, false)
	c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 1, 7))
	prior := c.e.s.OwnMovementReport()
	c.e.beforeScopedWrite = func() error {
		c.e.beforeScopedWrite = nil
		c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
		return nil
	}
	pos.Flags = 1
	wire, err := movementinfo.MoverFrame(99, pos)
	if err != nil {
		t.Fatal(err)
	}
	outcome, entered, err := c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, c.e.transport.snapshot())
	if !modcb.PacketWasNotDispatched(err) || entered || outcome != "" || !strings.Contains(err.Error(), "pending=1 ack_entered=false source=pose_proof_own_motion_or_control producer_op=0x159 producer=control same_self=true enabled=0") {
		t.Fatal("ordinary refusal lost current bounded eligibility", outcome, entered, err)
	}
	if len(conn.frames) != 1 || len(c.e.rates.pending) != 1 || !proto.Equal(prior, c.e.s.OwnMovementReport()) {
		t.Fatal("refusal changed original write or pending custody")
	}
	// Only a genuinely later parsed own pose resolves the earlier control barrier.
	c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != 0 {
		t.Fatal("fresh actual body did not answer rate order", err, conn.opcodes)
	}
	pos.X, pos.Y, pos.Z, pos.Orientation = 13, 17, 19, .75
	wire, err = movementinfo.MoverFrame(99, pos)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.e.writeContext(modsession.WithBodyInput(context.Background()), opcode.MSGMoveStartForward, wire, c.e.transport.snapshot()); err != nil || len(conn.frames) != 3 {
		t.Fatal("new validated movement did not enter", err, conn.opcodes)
	}
}

func TestRealmRateAcknowledgesStationaryParsedPoseThroughPostureUpdate(t *testing.T) {
	for stand := byte(1); stand <= 6; stand++ {
		t.Run(fmt.Sprint(stand), func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
			source := c.e.s.parsedOwnPose
			before, info := c.e.rateBodySource()
			if before != source || source.Opcode != 0 || info.Flags != 0 {
				t.Fatal("fixture did not select actual stationary parsed body")
			}
			prior := c.e.ownMovementReport
			c.observe(opcode.SMSGStandstateUpdate, []byte{stand})
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != 0 {
				t.Fatal("non-displacing posture stranded measured stationary ACK", err, c.e.rateAckDiagnostic(), conn.opcodes)
			}
			checkRateTestACK(t, conn.frames[1], 31, 6.25, info)
			if !proto.Equal(prior, c.e.ownMovementReport) || c.e.s.parsedOwnPose != source {
				t.Fatal("protocol ACK fabricated or replaced body source")
			}
			if got, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); got != nil {
				t.Fatal("protocol ACK granted old gameplay input", got)
			}
		})
	}
}

func TestRealmRateStationaryPostureDoesNotEraseOtherBodyBarriers(t *testing.T) {
	for _, mode := range []string{"control_loss", "own_lifecycle", "moving", "gap", "dead_posture", "unknown_posture", "malformed_posture"} {
		t.Run(mode, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 13, 17, 19, .75))
			stand := []byte{1}
			switch mode {
			case "control_loss":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "own_lifecycle":
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0), bodyValuesBlock(99, 0x18, 100)))
			case "moving":
				wire, err := movementinfo.MoverFrame(99, movementinfo.Info{Flags: 1, Time: 3, X: 13, Y: 17, Z: 19})
				if err != nil {
					t.Fatal(err)
				}
				c.observe(opcode.MSGMoveHeartbeat, wire)
			case "gap":
				c.e.transport.advance(&c.e.transport.scope.MotionRevision)
				c.e.publishTransportScope()
			case "dead_posture":
				stand = []byte{7}
			case "unknown_posture":
				stand = []byte{255}
			case "malformed_posture":
				stand = []byte{1, 0}
			}
			c.observe(opcode.SMSGStandstateUpdate, stand)
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 1 || len(c.e.rates.pending) != 1 || c.e.rates.entered {
				t.Fatal("posture erased a required body barrier", mode, err, conn.opcodes)
			}
		})
	}
}
