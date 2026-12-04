package world

import (
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"testing"
	"time"
)

func TestClippedKnockbackRetainsPhysicalCustody(t *testing.T) {
	for _, mode := range []string{"partial_hop", "partial_land", "control", "transfer", "wrong_endpoint"} {
		t.Run(mode, func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.e.s.started = time.Now()
			knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 5, 15, 3, 1))
			knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 1))
			order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 7, 1, 0, 10, -8))
			ack := proto.Clone(c.e.s.knockbackReports.ack)
			k := c.e.impulse
			if k == nil {
				t.Fatal("missing actual launch")
			}
			stop := 100 * time.Millisecond
			k.horizontalStop = &stop
			q := k.point(800 * time.Millisecond)
			k.horizontalStop = nil
			if mode == "wrong_endpoint" {
				q.X += 2
			}
			frame, err := movementinfo.MeasuredKnockbackContact(99, movementinfo.Info{Time: 800, X: q.X, Y: q.Y, Z: q.Z, Orientation: k.launch.Orientation}, true, 100)
			if err != nil {
				t.Fatal(err)
			}
			c.e.s.acceptKnockbackContact(order, frame)
			c.e.startKnockbackPlan()
			if mode == "wrong_endpoint" {
				if k.contact != nil || conn.writes != 1 {
					t.Fatal("unmeasured clipped endpoint accepted")
				}
				return
			}
			if k.contact == nil {
				t.Fatal("valid clipped contact refused")
			}
			if mode == "control" {
				knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			}
			if mode == "transfer" {
				knockbackToWorld(t, c, opcode.SMSGNewWorld, positionBody(429, 55, 15, 3, 1))
			}
			if mode == "partial_hop" || mode == "partial_land" {
				conn.fail = true
			}
			age := 200 * time.Millisecond
			if mode == "partial_land" {
				age = time.Second
			}
			k.start = time.Now().Add(-age)
			err = c.e.advanceKnockback()
			if (mode == "partial_hop" || mode == "partial_land") && err == nil {
				t.Fatal("partial physical write became known")
			}
			if c.e.s.readKnockback(order, true) != nil {
				t.Fatal("uncertain or displaced contact published")
			}
			if mode != "partial_hop" && mode != "partial_land" && !proto.Equal(c.e.s.knockbackReports.ack, ack) {
				t.Fatal("original actual ACK lost")
			}
			if conn.opcodes[0] != opcode.CMSGMoveKnockBackAck || !k.finished {
				t.Fatal("original ACK or terminal custody lost", conn.opcodes)
			}
		})
	}
}
