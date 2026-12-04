package world

import (
	"context"
	"math"
	"strings"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestControlBroadcastForeignAttributionKeepsRequiredRateAck(t *testing.T) {
	for _, op := range []uint16{opcode.MSGMoveRoot, opcode.MSGMoveUnroot, opcode.MSGMoveWaterWalk, opcode.MSGMoveHover,
		opcode.MSGMoveFeatherFall, opcode.MSGMoveUpdateCanFly, opcode.MSGMoveGravityChng} {
		for _, kind := range []string{"foreign", "self", "truncated", "trailing", "noncanonical", "nonfinite", "force layout"} {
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
				} else if op == opcode.MSGMoveUpdateCanFly {
					other.Flags = movementinfo.CanFlyFlag
				}
				if kind == "nonfinite" {
					other.X = float32(math.NaN())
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
						class := "capability"
						if op == opcode.MSGMoveRoot || op == opcode.MSGMoveUnroot {
							class = "root"
						}
						if !p.subjectKnown || !p.sameSelf || p.class != class || p.controlKnown {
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

func TestFlagBroadcastChecksBothPackedGUIDsOnTransport(t *testing.T) {
	info := movementinfo.Info{Flags: 0x200, TransportPresent: true, Transport: movementinfo.Transport{GUID: 8}}
	wire, err := movementinfo.MoverFrame(5, info)
	if err != nil {
		t.Fatal(err)
	}
	op := uint16(opcode.MSGMoveUpdateCanFly)
	if !transportClearlyForeign(op, wire, 99) || transportClearlyForeign(op, wire, 0) || socketBodyUpdateProducer(op, wire, 0).subjectKnown {
		t.Fatal("a complete transport frame requires a known receiving body for comparison")
	}
	// The packed transport GUID follows the flags, time and four coordinates.
	const transportOffset = 2 + 4 + 2 + 4 + 16
	if wire[transportOffset] != 1 || wire[transportOffset+1] != 8 {
		t.Fatal("unexpected transport GUID")
	}
	invalid := append([]byte(nil), wire[:transportOffset]...)
	invalid = append(invalid, 3, 8, 0)
	invalid = append(invalid, wire[transportOffset+2:]...)
	if transportClearlyForeign(op, invalid, 99) || socketBodyUpdateProducer(op, invalid, 99).subjectKnown {
		t.Fatal("a noncanonical nested transport GUID removed the movement barrier")
	}
}

func TestFlagBroadcastAtFinalDrainAdmitsOnlyCurrentRouteStart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		op        uint16
		guid      uint64
		wantWrite bool
	}{
		{"visible peer can fly", opcode.MSGMoveUpdateCanFly, 8, true},
		{"own can fly", opcode.MSGMoveUpdateCanFly, 99, false},
		{"unknown mover", opcode.MSGMoveUpdateCanFly, 0, false},
		{"unclassified update", opcode.MSGMoveUpdateCanTransitionBetweenSwimAndFly, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			prior := proto.Clone(c.e.ownMovementReport)
			scope := c.e.transport.snapshot()
			peer := pos
			peer.X, peer.Flags = 75, movementinfo.CanFlyFlag
			report, err := movementinfo.MoverFrame(tc.guid, peer)
			if err != nil || tc.guid != 0 && len(report) != 32 {
				t.Fatal("invalid observer movement frame", len(report), err)
			}
			c.e.beforeScopedWrite = func() error {
				c.e.beforeScopedWrite = nil
				return canFlyPacket(t, c, tc.op, report)
			}
			pos.Flags = 1
			start, err := movementinfo.MoverFrame(99, pos)
			if err != nil {
				t.Fatal(err)
			}
			ctx := modsession.WithRouteBodyInput(context.Background(), false)
			_, wrote, err := c.e.writeContext(ctx, opcode.MSGMoveStartForward, start, scope)
			if tc.wantWrite {
				if err != nil || !wrote || len(conn.opcodes) != 2 || conn.opcodes[1] != opcode.MSGMoveStartForward {
					t.Fatal("peer broadcast stranded current START", err, wrote, conn.opcodes)
				}
				got, ok := movementinfo.OwnFrame(conn.frames[1], 99)
				if !ok || got != pos {
					t.Fatal("peer's position or flags reached own START", got)
				}
			} else if !modcb.PacketWasNotDispatched(err) || wrote || len(conn.opcodes) != 1 || !proto.Equal(prior, c.e.ownMovementReport) {
				t.Fatal("unresolved broadcast permitted START or replaced its prior receipt", err, wrote, conn.opcodes)
			}
		})
	}
}
