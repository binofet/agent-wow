package world

import (
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
	"time"
)

func TestPhysicalKnockbackLandingRetainsElapsedFallClock(t *testing.T) {
	c, _ := newBodyContinuitySession(t)
	c.e.s.started = time.Now()
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 5, 15, 3, 1))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 1))
	order := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 7, 1, 0, 10, -8))
	k := c.e.impulse
	if k == nil {
		t.Fatal("missing actual received impulse")
	}
	end := 250 * time.Millisecond
	q := k.point(end)
	contact, _ := movementinfo.MoverFrame(99, movementinfo.Info{Time: 250, X: q.X, Y: q.Y, Z: q.Z, Orientation: k.launch.Orientation})
	c.e.s.acceptKnockbackContact(order, contact)
	c.e.startKnockbackPlan()
	k.start = time.Now().Add(-end - time.Millisecond)
	if err := c.e.advanceKnockback(); err != nil {
		t.Fatal(err)
	}
	land := c.e.s.readKnockback(order, true)
	i, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || land.Opcode != opcode.MSGMoveFallLand || i.FallTime != 250 || i.Time != k.launch.Time+250 {
		t.Fatal("physical landing lost original elapsed fall clock", land, i)
	}
}
