package world

import (
	"context"
	"encoding/binary"
	"math"
	"testing"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func measuredGhostRateBody(t *testing.T, moving bool) (*bodyContinuitySession, *rateTestConn, movementinfo.Info) {
	t.Helper()
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t,
		bodyValuesBlock(99, 0x18, 1), bodyValuesBlock(99, 0x52, 0), bodyValuesBlock(99, 0x96, 17)))
	// Retained own91: teleport44, then PLAYER_FLAGS17→1, then swim-rate49.
	// Actor99/map429 and health1→50/max100 are synthetic fixture bindings.
	pos := movementinfo.Info{Time: 1111544501, X: -3831.0034, Y: 1250.0199, Z: 160.26349, Orientation: 1.5298331}
	if moving {
		pos.Flags = 1
	}
	wire, err := movementinfo.Encode(pos)
	if err != nil {
		t.Fatal(err)
	}
	teleport := append(binary.LittleEndian.AppendUint32(scopePackedGUID(99), 44), wire...)
	if err = canFlyPacket(t, c, opcode.MSGMoveTeleportAck, teleport); err != nil {
		t.Fatal(err)
	}
	if _, _, before := c.e.rateBodySourceReason(); before != "ready" {
		t.Fatal("measured fixture unavailable before life delta", before)
	}
	return c, conn, pos
}

func observedRateRevival(t *testing.T, c *bodyContinuitySession) {
	t.Helper()
	c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t,
		bodyValuesBlock(99, 0x18, 50), bodyValuesBlock(99, 0x1c, 0), bodyValuesBlock(99, 0x4a, 0),
		bodyValuesBlock(99, 0x4f, 0), bodyValuesBlock(99, 0x52, 0), bodyValuesBlock(99, 0x96, 1)))
	snapshot, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || !snapshot.Self.GetAlive() || !snapshot.Self.GetAliveKnown() {
		t.Fatal("current living state not observed", err)
	}
}

func TestRateACKAfterMeasuredGhostPoseThenObservedRevival(t *testing.T) {
	c, conn, pos := measuredGhostRateBody(t, false)
	source := c.e.s.parsedOwnPose
	original := proto.Clone(source)
	prior := proto.Clone(c.e.ownMovementReport)
	observedRateRevival(t, c)
	count := len(conn.frames)
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 49, 5.6666665))
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(c.e.rates.pending) != 0 || len(conn.frames) != count+1 {
		t.Fatal("living non-displacing revival stranded measured protocol pose", c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[count], 49, 5.6666665, pos)
	if source != c.e.s.parsedOwnPose || !proto.Equal(source, original) || !proto.Equal(prior, c.e.ownMovementReport) {
		t.Fatal("rate proof refreshed or replaced original pose/input")
	}
	current := c.e.transport.snapshot()
	if c.e.s.bodyUpdates.receivedCoverage.covers(source.TransportScope, current) || c.e.s.bodyUpdates.impulseCoverage.covers(source.TransportScope, current) {
		t.Fatal("rate-only life proof leaked into general/impulse coverage")
	}
	if report, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); report != nil {
		t.Fatal("rate ACK authorized old gameplay input", report)
	}
}

func TestLivingRateACKRetainsOtherBarriersAndEnteredCustody(t *testing.T) {
	for _, kind := range []string{"control_loss", "geometry", "root", "self_lifecycle", "missing_object", "new_visit", "different_body", "moving_original", "entered_unknown"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, _ := measuredGhostRateBody(t, kind == "moving_original")
			observedRateRevival(t, c)
			switch kind {
			case "control_loss":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "geometry":
				c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x41, math.Float32bits(2))))
			case "root":
				c.observe(opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 45))
			case "self_lifecycle":
				c.observe(opcode.SMSGDestroyObject, binary.LittleEndian.AppendUint64(nil, 99))
			case "missing_object":
				c.e.observeTransportScope(opcode.SMSGUpdateObject, nil)
			case "new_visit":
				c.observe(opcode.SMSGNewWorld, positionBody(1, 10, 20, 30, 0))
			case "different_body":
				c.e.s.state.Character.GUID = 100
			}
			count := len(conn.frames)
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 49, 5.6666665))
			pending := c.e.rates.pending[0]
			if kind == "entered_unknown" {
				c.e.rates.entered = true
			}
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			if len(conn.frames) != count || len(c.e.rates.pending) != 1 || c.e.rates.pending[0] != pending || c.e.rates.entered != (kind == "entered_unknown") {
				t.Fatal("unsafe/unknown barrier lost original rate custody", c.e.rateAckDiagnostic(), conn.opcodes)
			}
		})
	}
}

func TestLivingRateDuplicateCannotCoverMissingRevision(t *testing.T) {
	c, conn, _ := measuredGhostRateBody(t, false)
	observedRateRevival(t, c)
	scope := c.e.transport.snapshot()
	marker := c.e.s.bodyUpdates.rateLivingRevision
	c.e.observeTransportScope(opcode.SMSGUpdateObject, nil)
	for _, older := range []*modv1.TransportScope{scope, c.e.s.parsedOwnPose.TransportScope} {
		c.e.s.recordParsedBodyUpdate(older, modcb.BodyUpdateLivingState)
	}
	if c.e.s.bodyUpdates.rateLivingRevision != marker {
		t.Fatal("duplicate/older callback moved life marker")
	}
	count := len(conn.frames)
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 49, 5.6666665))
	if err := c.e.flushMovementRates(); err != nil {
		t.Fatal(err)
	}
	if len(conn.frames) != count || len(c.e.rates.pending) != 1 {
		t.Fatal("duplicate life callback covered missing observation", c.e.rateAckDiagnostic())
	}
}

func TestLivingRateLateObjectCallbackRetainsStrictGameplayBarrier(t *testing.T) {
	c, conn, pos := measuredGhostRateBody(t, false)
	count := len(conn.frames)
	wire := compressedBodyUpdates(t, bodyValuesBlock(99, 0x18, 50), bodyValuesBlock(99, 0x96, 1))
	c.e.observeTransportScope(opcode.SMSGCompressedUpdateObject, wire)
	object := &modv1.WorldPacket{Opcode: opcode.SMSGCompressedUpdateObject, Payload: wire, TransportScope: c.e.transport.snapshot()}
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 49, 5.6666665))
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != count {
		t.Fatal("missing World callback guessed a living body", err, c.e.rateAckDiagnostic())
	}
	c.deliver(object)
	if err := c.e.flushMovementRates(); err != nil || len(conn.frames) != count+1 || len(c.e.rates.pending) != 0 {
		t.Fatal("late complete living callback stranded rate ACK", err, c.e.rateAckDiagnostic())
	}
	checkRateTestACK(t, conn.frames[count], 49, 5.6666665, pos)
	if report, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); report != nil {
		t.Fatal("out-of-order rate-only receipt granted gameplay input", report)
	}
}

func TestLivingRateMountCompositionNeverGrantsOldGameplaySource(t *testing.T) {
	for _, order := range []string{"mount_then_life", "life_then_mount", "same_batch"} {
		t.Run(order, func(t *testing.T) {
			c, conn, pos := rateTestSession(t, false)
			c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, bodyValuesBlock(99, 0x96, 17)))
			wire, _ := movementinfo.MoverFrame(99, pos)
			ctx := modsession.WithBodyInput(context.Background())
			if _, _, err := c.e.writeContext(ctx, opcode.MSGMoveStop, wire, c.e.transport.snapshot()); err != nil {
				t.Fatal(err)
			}
			original := c.e.s.OwnMovementReport()
			mount := [][]byte{bodyValuesBlock(99, 0x3b, 8|movementflags.Mounted), bodyValuesBlock(99, 0x45, 0x38f7)}
			life := bodyValuesBlock(99, 0x96, 1)
			if order == "same_batch" {
				class, _ := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, append(mount, life)...))
				if class != modcb.BodyUpdateSelfField {
					t.Fatal("mixed mount/life batch became a pure proof", class)
				}
			} else {
				blocks, classes := [][][]byte{mount, {life}}, []string{modcb.BodyUpdateMountState, modcb.BodyUpdateLivingState}
				if order == "life_then_mount" {
					blocks[0], blocks[1], classes[0], classes[1] = blocks[1], blocks[0], classes[1], classes[0]
				}
				for i, block := range blocks {
					if class, _ := c.observe(opcode.SMSGCompressedUpdateObject, compressedBodyUpdates(t, block...)); class != classes[i] {
						t.Fatal("fixture did not produce independent proofs", class, classes[i])
					}
				}
			}
			current := c.e.transport.snapshot()
			if c.e.s.bodyUpdates.mountPositionCovered(original.TransportScope, current, true) {
				t.Fatal("life credit leaked into legacy generic mount proof")
			}
			if report, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(ctx), ""); report != nil {
				t.Fatalf("mount/life composition authorized old gameplay STOP: %s", why)
			}
			count := len(conn.frames)
			c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 49, 5.6666665))
			if err := c.e.flushMovementRates(); err != nil {
				t.Fatal(err)
			}
			wantFrames, wantPending := count+1, 0
			if order == "same_batch" {
				wantFrames, wantPending = count, 1
			}
			if len(conn.frames) != wantFrames || len(c.e.rates.pending) != wantPending {
				t.Fatal("protocol-only mount/life coverage has wrong admission", c.e.rateAckDiagnostic())
			}
			if !proto.Equal(original, c.e.ownMovementReport) {
				t.Fatal("protocol proof changed the original gameplay receipt")
			}
			if report, why := c.e.s.bodyInputReport(modsession.WithSettledBodySource(ctx), ""); report != nil {
				t.Fatalf("protocol ACK authorized old gameplay STOP: %s", why)
			}
		})
	}
}
