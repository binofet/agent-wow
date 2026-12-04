package world

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func measuredPostureFlight(t *testing.T, hops int) (*bodyContinuitySession, *scopeWriteConn, *knockbackMotion) {
	t.Helper()
	c, conn := newBodyContinuitySession(t)
	c.e.s.started = time.Now()
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 40.536129, 217.852371, -4.9858036, 0))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 40.536129, 217.852371, -4.9858036, 0))
	order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 7, -.9355096221, -.3533011079, 12.5, -18.20000076))
	k := c.e.impulse
	if k == nil || conn.writes != 1 {
		t.Fatal("no actual received order ACK")
	}
	// Independently measured dry contact for this retained public launch vector.
	contact, err := movementinfo.MoverFrame(99, movementinfo.Info{Time: 1887, X: 18.471111, Y: 209.51938, Z: -4.985802, Orientation: k.launch.Orientation})
	if err != nil {
		t.Fatal(err)
	}
	c.e.s.acceptKnockbackContact(order, contact)
	c.e.startKnockbackPlan()
	if k.contact == nil {
		t.Fatal("actual measured contact was not bound")
	}
	for n := 0; n < hops; n++ {
		k.start = time.Now().Add(-time.Duration(27+100*n) * time.Millisecond)
		if err := c.e.advanceKnockback(); err != nil || k.finished {
			t.Fatal("original airborne continuation failed", err, conn.opcodes)
		}
	}
	return c, conn, k
}

func TestMeasuredKnockbackPostureKeepsGravityAndOldInputRevoked(t *testing.T) {
	for state := byte(1); state <= 6; state++ {
		t.Run(fmt.Sprint(state), func(t *testing.T) {
			c, conn, k := measuredPostureFlight(t, 11)
			prior := proto.Clone(c.e.ownMovementReport)
			before := c.e.transport.snapshot()
			c.observe(opcode.SMSGStandstateUpdate, []byte{state})
			if reason := c.e.s.bodyProof(modsession.WithSelfBodyInput(context.Background()), before, c.e.transport.snapshot()); reason == "" {
				t.Fatal("posture revived prior voluntary input")
			}
			k.start = time.Now().Add(-1127 * time.Millisecond)
			if err := c.e.advanceKnockback(); err != nil || k.finished || conn.writes != 13 {
				t.Fatal("known nonspatial posture ended actual measured flight", err, conn.opcodes)
			}
			if proto.Equal(prior, c.e.ownMovementReport) {
				t.Fatal("next actual airborne frame absent")
			}
			k.start = time.Now().Add(-2 * time.Second)
			if err := c.e.advanceKnockback(); err != nil || !k.finished || conn.opcodes[len(conn.opcodes)-1] != opcode.MSGMoveFallLand {
				t.Fatal("no actual measured landing", err, conn.opcodes)
			}
			land := c.e.s.readKnockback(k.source, true)
			info, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
			if !ok || info.FallTime != 1887 || info.X != k.contact.X || info.Y != k.contact.Y || info.Z != k.contact.Z {
				t.Fatal("contact or elapsed flight invented", land, info)
			}
		})
	}
}

func TestMeasuredKnockbackPostureCannotHideUnknownOrDisplacement(t *testing.T) {
	for _, kind := range []string{"invalid", "control", "own_life", "unclassified", "new_visit", "partial", "control_then_posture", "own_life_then_posture", "unclassified_then_posture"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, k := measuredPostureFlight(t, 11)
			state := byte(1)
			if kind == "invalid" {
				state = 7
			}
			c.observe(opcode.SMSGStandstateUpdate, []byte{state})
			switch kind {
			case "control", "control_then_posture":
				c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			case "own_life", "own_life_then_posture":
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 0)))
			case "unclassified", "unclassified_then_posture":
				c.e.observeTransportScope(opcode.SMSGUpdateObject, []byte{0})
			case "new_visit":
				c.observe(opcode.SMSGNewWorld, positionBody(429, 10, 20, 30, 0))
			case "partial":
				conn.fail = true
			}
			if strings.HasSuffix(kind, "_then_posture") {
				c.observe(opcode.SMSGStandstateUpdate, []byte{1})
			}
			written := conn.writes
			k.start = time.Now().Add(-1127 * time.Millisecond)
			err := c.e.advanceKnockback()
			if kind == "partial" {
				if err == nil || modcb.PacketWasNotDispatched(err) {
					t.Fatal("partial continuation became known", err)
				}
			} else if err != nil || conn.writes != written {
				t.Fatal("unsafe continuation wrote", kind, err, conn.opcodes)
			}
			if !k.finished || c.e.s.readKnockback(k.source, true) != nil {
				t.Fatal("unconfirmed landing became known", kind)
			}
		})
	}
}

func TestMeasuredKnockbackPostureBeforeFirstHeartbeat(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 0)
	c.observe(opcode.SMSGStandstateUpdate, []byte{1})
	k.start = time.Now().Add(-27 * time.Millisecond)
	if err := c.e.advanceKnockback(); err != nil || k.finished || conn.writes != 2 {
		t.Fatal("posture stranded acknowledged measured first hop", err, conn.opcodes)
	}
}

// Retained from the independent c86151ac physical counterexample.
func TestMeasuredPostureRetainsPhysicalImpulseOwnership(t *testing.T) {
	for _, posture := range []bool{false, true} {
		label := "unchanged"
		if posture {
			label = "posture"
		}
		t.Run(label, func(t *testing.T) {
			c, conn, k := measuredPostureFlight(t, 11)
			if posture {
				c.observe(opcode.SMSGStandstateUpdate, []byte{4})
			}
			// A real new ground selection uses the most recent scope, not the
			// pre-posture scope of the last airborne packet.
			before := conn.writes
			frame, ok := movementinfo.OwnFrame(c.e.ownMovementReport.Payload, 99)
			if !ok {
				t.Fatal("missing actual flight pose")
			}
			ground := movementinfo.Info{Flags: 1, Time: frame.Time + 1, X: frame.X, Y: frame.Y, Z: frame.Z, Orientation: frame.Orientation}
			wire, err := movementinfo.MoverFrame(99, ground)
			if err != nil {
				t.Fatal(err)
			}
			ctx := modsession.WithBodyInput(context.Background())
			_, entered, err := c.e.writeContext(ctx, opcode.MSGMoveStartForward, wire, c.e.transport.snapshot())
			if !modcb.PacketWasNotDispatched(err) || entered || conn.writes != before {
				t.Fatalf("voluntary START overtook acknowledged measured impulse: entered=%v err=%v changes=%d opcodes=%v", entered, err, conn.writes-before, conn.opcodes)
			}
			k.start = time.Now().Add(-2100 * time.Millisecond)
			if err = c.e.advanceKnockback(); err != nil || conn.writes != before+1 || c.e.s.readKnockback(k.source, true) == nil {
				t.Fatal("did not keep actual impulse through its own landing", err, conn.opcodes)
			}
		})
	}
}
