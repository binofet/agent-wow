package world

import (
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestObservedNewVisitRetiresOnlyTheOldKnockbackContinuation(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	c.e.s.started = time.Now()
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 5, 15, 3, 1))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 1))
	order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 0, 1, 0, 10, -8))
	old := c.e.impulse
	ack := proto.Clone(c.e.s.knockbackReports.ack)
	if old == nil || old.finished || old.contact != nil {
		t.Fatal("expected acknowledged unresolved old flight")
	}
	knockbackToWorld(t, c, opcode.SMSGNewWorld, positionBody(429, 50, 20, 3, 1))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 50, 20, 3, 1))
	if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 18)); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushWaterWalk(); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, op := range conn.opcodes {
		if op == opcode.CMSGMoveWaterWalkAck {
			count++
		}
	}
	if count != 1 || len(c.e.waterWalk.pending) != 0 {
		t.Fatal("obsolete flight stranded a new body's mandatory ACK", conn.opcodes)
	}
	if !old.finished || c.e.s.readKnockback(order, true) != nil || !proto.Equal(ack, c.e.s.knockbackReports.ack) {
		t.Fatal("old flight was landed/replayed or original ACK changed")
	}
}
