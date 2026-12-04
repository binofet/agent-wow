package world

import (
	"context"
	"strings"
	"testing"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestControlBroadcastForeignAttributionKeepsRequiredRateAck(t *testing.T) {
	for _, op := range []uint16{opcode.MSGMoveRoot, opcode.MSGMoveUnroot, opcode.MSGMoveWaterWalk} {
		for _, kind := range []string{"foreign", "self", "truncated", "trailing", "noncanonical", "force layout"} {
			t.Run(opcode.WorldName(uint32(op))+"/"+kind, func(t *testing.T) {
				c, conn, pos := rateTestSession(t, false)
				prior := proto.Clone(c.e.ownMovementReport)
				scope := c.e.transport.snapshot()
				guid := uint64(42)
				if kind == "self" {
					guid = 99
				}
				other := pos
				if op == opcode.MSGMoveRoot {
					other.Flags = 0x800
				} else if op == opcode.MSGMoveWaterWalk {
					other.Flags = 0x10000000
				}
				body, err := movementinfo.MoverFrame(guid, other)
				if err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "truncated":
					body = body[:len(body)-1]
				case "trailing":
					body = append(body, 0)
				case "noncanonical":
					body = append([]byte{3, 42, 0}, body[2:]...)
				case "force layout":
					body = canFlyOrder(42, 17)
				}
				if err := canFlyPacket(t, c, op, body); err != nil {
					t.Fatal(err)
				}
				if kind == "foreign" && !proto.Equal(scope, c.e.transport.snapshot()) {
					t.Fatal("foreign full broadcast revoked own scope")
				}
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 18, 7))
				if err := c.e.flushMovementRates(); err != nil {
					t.Fatal(err)
				}
				if kind == "foreign" {
					if len(conn.frames) != 2 || conn.opcodes[1] != opcode.CMSGForceRunSpeedChangeAck {
						t.Fatal("foreign broadcast stranded own ACK", conn.opcodes, c.e.rateAckDiagnostic())
					}
					checkRateTestACK(t, conn.frames[1], 18, 7, pos)
				} else {
					if len(conn.frames) != 1 || len(c.e.rates.pending) != 1 {
						t.Fatal("unsafe broadcast gained pose authority", conn.opcodes)
					}
					_, why := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
					if !strings.Contains(why, "own_motion_or_control") {
						t.Fatal("lost own barrier", why)
					}
					p := socketBodyUpdateProducer(op, body, 99)
					if kind == "self" {
						class := "root"
						if op == opcode.MSGMoveWaterWalk {
							class = "capability"
						}
						if !p.subjectKnown || !p.sameSelf || p.class != class {
							t.Fatal("self attribution absent", p)
						}
					} else if p.subjectKnown {
						t.Fatal("malformed input attributed", p)
					}
				}
				if !proto.Equal(prior, c.e.ownMovementReport) {
					t.Fatal("broadcast replaced original gameplay receipt")
				}
			})
		}
	}
}
