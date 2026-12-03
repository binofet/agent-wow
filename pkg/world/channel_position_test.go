package world

import (
	"context"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"strings"
	"testing"
)

func TestChannelCompletionRetainsOnlyNewSettledSource(t *testing.T) {
	for _, adverse := range []string{"", "active", "nonzero_object", "root", "control", "moving", "gap"} {
		t.Run(adverse, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, adverse == "moving")
			ctx := modsession.WithSettledBodySource(context.Background())
			// Actual complete values parser sees all three channel fields, without
			// exposing the channel object identifier across the module boundary.
			start := [][]byte{bodyValuesBlock(99, 0x14, 123), bodyValuesBlock(99, 0x16, 32783)}
			start = append(start, bodyValuesBlock(99, 0x15, 0))
			if adverse == "nonzero_object" {
				start = append(start, bodyValuesBlock(99, 0x15, 1))
			}
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, start...))
			if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why == "" {
				t.Fatal("active channel admitted movement", why)
			}
			if adverse != "active" {
				end := [][]byte{bodyValuesBlock(99, 0x14, 0), bodyValuesBlock(99, 0x16, 0)}
				switch adverse {
				case "root":
					end = append(end, bodyValuesBlock(99, 0x3b, 0x40000))
				case "control":
					c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
				case "gap":
					c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 100)))
				}
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, end...))
			}
			p, why := c.e.s.bodyInputReport(ctx, "")
			if adverse == "" {
				if p == nil || why != "" {
					t.Fatal("complete idle channel lost actual stopped source", why)
				}
			} else if p != nil || why == "" {
				t.Fatal("adverse channel fact admitted new movement", adverse, why)
			}
			_, strict := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), strings.Repeat("a", 64))
			if strict == "" {
				t.Fatal("channel completion revived old attempt")
			}
			if len(conn.frames) != 1 {
				t.Fatal("factual read wrote packets", len(conn.frames))
			}
			if adverse == "active" && why != "own_channel_active" {
				t.Fatal("lost active channel", why)
			}
			if adverse == "" {
				original, err := modcb.ReadSettledBodySource(context.Background(), c, "new-selection", 99)
				if err != nil || original.Opcode != opcode.MSGMoveStop {
					t.Fatal("normal reflected new-source read", err)
				}
				fresh := modsession.WithBodyInput(modsession.WithWriteOrigin(context.Background(), modsession.WriteOrigin{MovementAttempt: strings.Repeat("b", 64)}))
				next, ok := movementinfo.OwnFrame(original.Payload, 99)
				if !ok {
					t.Fatal("lost exact source")
				}
				next.Time++
				next.Flags |= 1
				start, err := movementinfo.MoverFrame(99, next)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err := c.e.writeContext(fresh, opcode.MSGMoveStartForward, start, c.e.transport.snapshot()); err != nil {
					t.Fatal("fresh selection physical START", err)
				}
				if len(conn.frames) != 2 {
					t.Fatal("new selection did not write exactly once")
				}
			}

		})
	}
}

func TestDelayedChannelClearCannotDisplaceNewerActiveOrUnknownUpdate(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 1), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, 32783)))
	_, idle := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 0), bodyValuesBlock(99, 0x16, 0)))
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 2), bodyValuesBlock(99, 0x16, 32783)))
	c.e.s.recordParsedBodyUpdate(idle.TransportScope, modcb.BodyUpdateChannelIdle)
	ctx := modsession.WithSettledBodySource(context.Background())
	if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why != modcb.BodyUpdateChannelActive {
		t.Fatal("delayed clear displaced newer active channel", why)
	}
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 0), bodyValuesBlock(99, 0x16, 0)))
	// A queued but unclassified object update is not a channel-idle receipt.
	c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x3b, 0x40000)))
	c.e.s.recordParsedBodyUpdate(idle.TransportScope, modcb.BodyUpdateChannelIdle)
	if p, why := c.e.s.bodyInputReport(ctx, ""); p != nil || why == "" {
		t.Fatal("old clear filled a new unclassified revision", why)
	}
	if len(conn.frames) != 1 {
		t.Fatal("classification wrote transport")
	}
}

func TestChannelActiveAllowsNewerActualPoseForProtocolAck(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 123), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, 32783)))
	current := movementinfo.Info{Time: 150, X: -21, Y: 34, Z: 9, Orientation: .75}
	wire, err := movementinfo.MoverFrame(99, current)
	if err != nil {
		t.Fatal(err)
	}
	c.observe(opcode.MSGMoveHeartbeat, wire)
	if p, info, _ := c.e.rateBodySourceReason(); p == nil || info.X != current.X {
		t.Fatal("fresh own body was not usable before rate")
	}
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 51, 6.25))
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != 2 || len(c.e.rates.pending) != 0 {
		t.Fatalf("confirmed current stationary source stranded ACK: %v %s writes=%d", err, c.e.rateAckDiagnostic(), len(conn.frames))
	}
	checkRateTestACK(t, conn.frames[1], 51, 6.25, current)
}

func TestActiveChannelStillBlocksEqualRevisionNewGameplay(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x14, 123), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, 32783)))
	// An independent operator's actual stationary STOP is a new physical
	// report; it does not itself prove that the channel has completed.
	ctx := modsession.WithBodyInput(context.Background())
	if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStop, scopedBodyPacket(t, opcode.MSGMoveStop), c.e.transport.snapshot()); err != nil {
		t.Fatal(err)
	}
	scope := c.e.transport.snapshot()
	if p, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(ctx), ""); p != nil || why != modcb.BodyUpdateChannelActive {
		t.Fatal("equal-revision source bypassed active channel", why)
	}
	c.e.s.mu.RLock()
	why, _ := c.e.s.bodyProofLocked(modsession.WithSettledBodySource(ctx), scope, scope)
	c.e.s.mu.RUnlock()
	if why != modcb.BodyUpdateChannelActive || len(conn.frames) != 2 {
		t.Fatal("final gameplay proof lost channel guard", why)
	}
}

func TestMixedChannelTransitionStillRequiresNewPhysicalStop(t *testing.T) {
	for _, endsActive := range []bool{false, true} {
		name := "mixed_clear"
		if endsActive {
			name = "mixed_start"
		}
		t.Run(name, func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			rows := func(active bool) [][]byte {
				var object, spell uint32
				if active {
					object = 123
					spell = 32783
				}
				return [][]byte{bodyValuesBlock(99, 0x14, object), bodyValuesBlock(99, 0x15, 0), bodyValuesBlock(99, 0x16, spell)}
			}
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, rows(!endsActive)...))
			mixed := append(rows(endsActive), bodyValuesBlock(99, 0x3b, 0x40000), bodyValuesBlock(99, 0x3b, 0))
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, mixed...))
			origin := modsession.WithSettledBodySource(context.Background())
			if p, _ := c.e.s.bodyInputReport(origin, ""); p != nil {
				t.Fatal("old written body passed a genuine mixed barrier")
			}
			ctx := modsession.WithBodyInput(context.Background())
			if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStop, scopedBodyPacket(t, opcode.MSGMoveStop), c.e.transport.snapshot()); err != nil {
				t.Fatal(err)
			}
			p, why := c.e.s.bodyInputReport(origin, "")
			if (p == nil) != endsActive || len(conn.frames) != 2 {
				t.Fatalf("fresh physical STOP and complete channel state disagree: active=%v return=%v reason=%s", endsActive, p != nil, why)
			}
		})
	}
}
