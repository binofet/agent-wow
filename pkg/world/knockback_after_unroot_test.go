package world

import (
	"slices"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// DMW run 3 (15 Dec): the tank was rooted for 15 s, unrooted, and knocked back
// 1.5 s later before writing any other movement. The written UNROOT ACK is the
// realm's current body (HandleMoveRootAck -> ProcessMovementInfo), but the
// knockback origin ignored it, withheld the ACK ("origin_unproven ...
// producer=root") and left the body airborne with no landing for 63 s; every
// approach_target came back unsupported_movement_state until the wipe.
func TestKnockbackAfterUnrootLaunchesFromTheWrittenUnrootAck(t *testing.T) {
	for _, moving := range []bool{false, true} {
		t.Run(map[bool]string{false: "stopped", true: "moving"}[moving], func(t *testing.T) {
			c, conn, pos := rateTestSession(t, moving)
			if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 17)); err != nil {
				t.Fatal(err)
			}
			if err := canFlyPacket(t, c, opcode.SMSGForceMoveUnroot, canFlyOrder(99, 18)); err != nil {
				t.Fatal(err)
			}
			n := len(conn.opcodes)
			if conn.opcodes[n-1] != opcode.CMSGForceMoveUnrootAck {
				t.Fatal("unroot not acknowledged", conn.opcodes)
			}
			unroot, ok := movementinfo.ReadRootAcknowledgement(conn.frames[n-1], 99)
			if !ok {
				t.Fatal("unroot ACK frame unreadable")
			}
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGMoveKnockBack, body: impulseOrder(99, 19, 1, 0, 9, -4), receivedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			i := slices.Index(conn.opcodes[n:], uint32(opcode.CMSGMoveKnockBackAck))
			if i < 0 {
				t.Fatal("knockback after an acknowledged unroot was not acknowledged", conn.opcodes[n:])
			}
			k, err := movementinfo.DecodeKnockback(impulseOrder(99, 19, 1, 0, 9, -4))
			if err != nil {
				t.Fatal(err)
			}
			launch, ok := k.ReadAcknowledgement(conn.frames[n+i])
			if !ok {
				t.Fatal("knockback ACK unreadable")
			}
			// The launch starts at the point the realm accepted with the
			// unroot, not at an invented pose.
			if launch.X != unroot.X || launch.Y != unroot.Y || launch.Z != unroot.Z || launch.X != pos.X || launch.Flags&0x800 != 0 {
				t.Fatal("launch not from the unroot ACK", launch, unroot)
			}
		})
	}
}
