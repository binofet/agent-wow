package world

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func recoveryLanding(t *testing.T, c *bodyContinuitySession, k *knockbackMotion) (movementinfo.Info, bool) {
	t.Helper()
	land := c.e.s.readKnockback(k.source, true)
	if land == nil {
		return movementinfo.Info{}, false
	}
	i, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || land.GetOpcode() != opcode.MSGMoveFallLand {
		t.Fatal("recovered terminal frame is not a physical LAND", land.GetOpcode())
	}
	return i, true
}

// A refused measured frame used to finish the flight with no terminal frame,
// leaving the realm body falling for the rest of the session.
func TestStalledKnockbackLandsAtMeasuredContact(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 2)
	c.e.observeTransportScope(opcode.SMSGUpdateObject, []byte{0})
	k.start = time.Now().Add(-327 * time.Millisecond)
	if err := c.e.advanceKnockback(); err != nil || !k.finished || k.landed != nil {
		t.Fatal("expected the refused continuation to end without LAND", err)
	}
	before := conn.writes
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before {
		t.Fatal("recovered before the measured flight could have landed", err, conn.opcodes)
	}
	k.start = time.Now().Add(-3 * time.Second)
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before+1 {
		t.Fatal("stalled flight was not landed", err, conn.opcodes)
	}
	i, ok := recoveryLanding(t, c, k)
	if !ok || i.X != k.contact.X || i.Y != k.contact.Y || i.Z != k.contact.Z || i.Flags != 0 || i.JumpPresent {
		t.Fatal("recovery did not land on the measured contact", i)
	}
	if i.FallTime < 2900 {
		t.Fatal("recovery dropped the elapsed fall time", i.FallTime)
	}
	if c.e.ownMovementReport == nil || c.e.ownMovementReport.GetOpcode() != opcode.MSGMoveFallLand {
		t.Fatal("recovered LAND is not the body's own movement report")
	}
	before = conn.writes
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before {
		t.Fatal("recovery wrote a second terminal frame", err, conn.opcodes)
	}
}

func TestStalledKnockbackWithoutContactLandsAtLaunchGround(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 0)
	// The geometry reader never answered: no contact, no scheduled frame.
	k.contact, k.next = nil, nil
	before := conn.writes
	k.start = time.Now().Add(-2 * time.Second)
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before {
		t.Fatal("unmeasured flight recovered before its bound", err, conn.opcodes)
	}
	k.start = time.Now().Add(-5 * time.Second)
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before+1 {
		t.Fatal("unmeasured flight was never landed", err, conn.opcodes)
	}
	i, ok := recoveryLanding(t, c, k)
	if !ok || i.X != k.launch.X || i.Y != k.launch.Y || i.Z != k.launch.Z || i.Flags != 0 || i.JumpPresent {
		t.Fatal("unmeasured recovery left the proven launch ground", i)
	}
}

func TestStalledKnockbackCarriesRootAndWaitsForControl(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 2)
	k.contact = nil // a held ROOT keeps the flight unable to advance
	knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8))
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
	k.next = nil
	k.start = time.Now().Add(-5 * time.Second)
	before := conn.writes
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before || k.recoverAt == nil {
		t.Fatal("recovery wrote while the realm held client control", err, conn.opcodes)
	}
	knockbackToWorld(t, c, opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 1))
	if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before+1 {
		t.Fatal("restored control did not land the stalled flight", err, conn.opcodes)
	}
	if i, ok := recoveryLanding(t, c, k); !ok || i.Flags != 0x800 {
		t.Fatal("recovered LAND lost the ordered ROOT mode", i)
	}
}

func TestStalledKnockbackRecoveryRefusals(t *testing.T) {
	for _, change := range []string{"visit", "landed"} {
		t.Run(change, func(t *testing.T) {
			c, conn, k := measuredPostureFlight(t, 2)
			switch change {
			case "visit":
				c.e.observeTransportScope(opcode.SMSGNewWorld, positionBody(429, 1, 2, 3, 0))
				k.finished, k.next = true, nil
			case "landed":
				k.start = time.Now().Add(-3 * time.Second)
				if err := c.e.advanceKnockback(); err != nil || k.landed == nil {
					t.Fatal("ordinary landing failed", err)
				}
			}
			k.start = time.Now().Add(-5 * time.Second)
			before := conn.writes
			if err := c.e.recoverStalledKnockback(); err != nil || conn.writes != before {
				t.Fatal("recovery wrote for a body it must not move", err, conn.opcodes)
			}
		})
	}
}
