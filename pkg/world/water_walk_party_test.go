package world

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestWaterWalkMeasuredTeleportBodySurvivesPartyMetadata(t *testing.T) {
	for _, op := range []uint16{opcode.SMSGGroupList, opcode.SMSGGroupDestroyed, opcode.SMSGGroupUninvite} {
		t.Run(opcode.WorldName(uint32(op)), func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			// Decoded own92 capture semantics: teleport counter23 at
			//08:41:37.889521 followed by GROUP_LIST at08:41:38.516376.
			// Actor99 and later mode counter34 are synthetic test bindings;
			// the recorder omitted the original water-mode order and ACK.
			pos := movementinfo.Info{Time: 1103501931, X: -3831.0034, Y: 1250.0199, Z: 160.26349, Orientation: .46038944}
			wire, err := movementinfo.Encode(pos)
			if err != nil {
				t.Fatal(err)
			}
			teleport := binary.LittleEndian.AppendUint32(scopePackedGUID(99), 23)
			teleport = append(teleport, wire...)
			if err := canFlyPacket(t, c, opcode.MSGMoveTeleportAck, teleport); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.e.waterWalkImage(); !ok {
				t.Fatal("received plain own teleport did not qualify the fixture")
			}
			prior := proto.Clone(c.e.s.OwnMovementReport())
			before := c.e.transport.scope.MotionRevision
			// These party metadata opcodes contain no own MovementInfo. Their
			// payload is irrelevant to this Core receive-side classification.
			if err := canFlyPacket(t, c, op, nil); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.e.waterWalkImage(); !ok {
				t.Fatal("party metadata discarded a measured protocol ACK body")
			}
			if c.e.transport.scope.MotionRevision <= before {
				t.Fatal("party change stopped invalidating the normal input scope")
			}
			if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 34)); err != nil {
				t.Fatal(err)
			}
			written := len(conn.frames)
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != written+1 || conn.opcodes[len(conn.opcodes)-1] != opcode.CMSGMoveWaterWalkAck {
				t.Fatal("original mode order remained stranded", err, conn.opcodes)
			}
			ack := conn.frames[len(conn.frames)-1]
			_, prefix := movementinfo.CanonicalMover(ack)
			info, valid := movementinfo.ReadWaterWalkAcknowledgement(ack, 99)
			if !valid || binary.LittleEndian.Uint32(ack[prefix:]) != 34 || info.X != pos.X || info.Y != pos.Y || info.Z != pos.Z || info.Flags != pos.Flags {
				t.Fatal("ACK invented a body or changed the received order")
			}
			if !proto.Equal(prior, c.e.s.OwnMovementReport()) {
				t.Fatal("protocol acknowledgement replaced the gameplay receipt")
			}
		})
	}
}

func TestPartyMetadataCannotRestoreWithdrawnOrUnsafeModeBody(t *testing.T) {
	for _, cause := range []string{"own-object", "control", "root", "flight", "swimming", "visit"} {
		t.Run(cause, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 17)); err != nil {
				t.Fatal(err)
			}
			receive := func(op uint16, wire []byte) {
				t.Helper()
				if err := canFlyPacket(t, c, op, wire); err != nil {
					t.Fatal(err)
				}
			}
			switch cause {
			case "own-object":
				receive(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 20, 30, 40, 0))
			case "control":
				receive(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
			case "root":
				if err := canFlyPacket(t, c, opcode.SMSGForceMoveRoot, canFlyOrder(99, 18)); err != nil {
					t.Fatal(err)
				}
			case "flight":
				receive(opcode.SMSGMoveSetCanFly, canFlyOrder(99, 18))
			case "swimming":
				pos.Flags = movementinfo.SwimmingFlag
				wire, _ := movementinfo.MoverFrame(99, pos)
				receive(opcode.MSGMoveStartSwim, wire)
			case "visit":
				receive(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, 1))
			}
			prior := append([]byte(nil), c.e.movement.canFlyInfo...)
			written := len(conn.frames)
			if err := canFlyPacket(t, c, opcode.SMSGGroupList, nil); err != nil {
				t.Fatal(err)
			}
			if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != written || !bytes.Equal(prior, c.e.movement.canFlyInfo) {
				t.Fatal("party metadata restored or replaced unsafe own-body evidence", cause, err)
			}
			if _, ok := c.e.waterWalkImage(); ok {
				t.Fatal("unsafe body became ACK-eligible", cause)
			}
		})
	}
}

func TestPartyMetadataCannotReplayEnteredWaterWalkAcknowledgement(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	if err := canFlyPacket(t, c, opcode.SMSGMoveLandWalk, canFlyOrder(99, 17)); err != nil {
		t.Fatal(err)
	}
	conn.fail = true
	if err := c.e.flushMovementRates(); err == nil || !c.e.waterWalk.entered || len(c.e.waterWalk.pending) != 1 {
		t.Fatal("fixture did not retain its original entered ACK")
	}
	conn.fail = false
	written := len(conn.frames)
	if err := canFlyPacket(t, c, opcode.SMSGGroupList, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != written || !c.e.waterWalk.entered || len(c.e.waterWalk.pending) != 1 {
		t.Fatal("party change replayed or cleared the original uncertain ACK", err)
	}
}
