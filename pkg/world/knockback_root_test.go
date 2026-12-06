package world

import (
	"context"
	"encoding/binary"
	"slices"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestKnockbackRootAcknowledgesAndRetainsForcedLanding(t *testing.T) {
	for _, unrootInFlight := range []bool{false, true} {
		t.Run(map[bool]string{false: "rooted_landing", true: "unroot_during_flight"}[unrootInFlight], func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			c.e.s.started = time.Now().Add(-time.Second)
			c.w.ConfigureSession(knockbackTestClient{c, true})
			knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(429, 5, 15, 3, 0))
			knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 5, 15, 3, 0))
			origin := time.Now()
			order := knockbackToWorldAt(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 7, .6, .8, 10, -6), origin)
			k := c.e.impulse
			if k == nil {
				t.Fatal("acknowledged impulse missing")
			}
			// Synthetic measured contact; the separate bounded replay uses
			// the original orders and copied geometry without exporting them.
			end := time.Second
			q := k.point(end)
			contact, _ := movementinfo.MoverFrame(99, movementinfo.Info{Time: 1000, X: q.X, Y: q.Y, Z: q.Z})
			c.e.s.acceptKnockbackContact(order, contact)
			c.e.startKnockbackPlan()
			advance := func(ms int) {
				k.start = time.Now().Add(-time.Duration(ms) * time.Millisecond)
				if err := c.e.advanceKnockback(); err != nil {
					t.Fatal(err)
				}
			}
			advance(20)
			advance(120)
			before := len(conn.opcodes)
			prior := proto.Clone(c.e.ownMovementReport)
			knockbackToWorldAt(t, c, opcode.SMSGForceMoveRoot,
				binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8), origin.Add(200064*time.Microsecond))
			if !slices.Equal(conn.opcodes[before:], []uint32{opcode.CMSGForceMoveRootAck}) {
				t.Fatal("ROOT during acknowledged flight was not acknowledged", conn.opcodes[before:])
			}
			if !proto.Equal(prior, c.e.ownMovementReport) || c.e.impulse != k || k.finished {
				t.Fatal("protocol control replaced the original gameplay/impulse source")
			}
			if report, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); report != nil {
				t.Fatal("ROOT protocol ACK granted the old gameplay frame")
			}
			advance(220)
			advance(320)
			if unrootInFlight {
				before = len(conn.opcodes)
				knockbackToWorldAt(t, c, opcode.SMSGForceMoveUnroot,
					binary.LittleEndian.AppendUint32(scopePackedGUID(99), 9), origin.Add(400064*time.Microsecond))
				if !slices.Equal(conn.opcodes[before:], []uint32{opcode.CMSGForceMoveUnrootAck}) {
					t.Fatal("UNROOT during acknowledged flight was not acknowledged", conn.opcodes[before:])
				}
			}
			advance(500)
			advance(1000)
			land := c.e.s.readKnockback(order, true)
			info, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
			if land.GetOpcode() != opcode.MSGMoveFallLand || !ok || !k.finished {
				t.Fatal("confirmed contact never reached physical LAND", conn.opcodes)
			}
			if (info.Flags&0x800 != 0) == unrootInFlight || info.JumpPresent {
				t.Fatal("landing discarded the acknowledged root mode", info)
			}
			c.e.s.started = time.Now().Add(-time.Duration(info.Time+8) * time.Millisecond)
			world, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
			if err != nil || !world.GetSelf().GetPositionKnown() {
				t.Fatal("physical LAND did not restore observed position", err)
			}
		})
	}
}

func TestKnockbackRootKeepsFinalDrainAndUnknownWriteCustody(t *testing.T) {
	for _, change := range []string{"control", "life", "unknown", "visit", "body", "partial", "harmless"} {
		for _, afterContact := range []bool{false, true} {
			name := change
			if afterContact {
				name += "/after_contact"
			}
			t.Run(name, func(t *testing.T) {
				c, conn, k := measuredPostureFlight(t, 2)
				if afterContact {
					k.start = time.Now().Add(-3 * time.Second)
					if err := c.e.advanceKnockback(); err != nil || k.landed == nil {
						t.Fatal("known contact absent", err)
					}
				}
				prior := proto.Clone(c.e.ownMovementReport)
				c.e.beforeScopedWrite = func() error {
					c.e.beforeScopedWrite = nil
					switch change {
					case "control":
						c.observe(opcode.SMSGClientControlUpdate, append(scopePackedGUID(99), 0))
					case "life":
						c.observe(opcode.SMSGUpdateObject, bodyValuesBlock(99, 0x18, 0))
					case "unknown":
						c.e.observeTransportScope(opcode.SMSGUpdateObject, []byte{0})
					case "visit":
						c.e.observeTransportScope(opcode.SMSGNewWorld, positionBody(429, 1, 2, 3, 0))
					case "body":
						c.e.s.state.Character.GUID = 100
					case "partial":
						conn.fail = true
					case "harmless":
						c.observe(opcode.SMSGStandstateUpdate, []byte{1})
					}
					return nil
				}
				before := conn.writes
				_, err := c.e.handlePacket(packet{opcode: opcode.SMSGForceMoveRoot, body: binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8), receivedAt: time.Now()})
				if !proto.Equal(prior, c.e.ownMovementReport) || c.e.impulse != k {
					t.Fatal("control replaced original input source")
				}
				if change == "harmless" {
					if err != nil || conn.writes != before+1 || k.root != nil {
						t.Fatal("positive classified drain stranded ACK", err, conn.opcodes)
					}
					c.e.s.mu.RLock()
					known := c.e.s.bodyUpdates.rootKnown && c.e.s.bodyUpdates.rootActive
					c.e.s.mu.RUnlock()
					if !known {
						t.Fatal("known ROOT mode lost after harmless final drain")
					}
					return
				}
				if change == "partial" {
					if err == nil || modcb.PacketWasNotDispatched(err) || conn.writes != before+1 || k.root == nil || !k.root.entered {
						t.Fatal("unknown ACK lost entered custody", err, conn.opcodes)
					}
				} else if err != nil || conn.writes != before || k.root == nil || k.root.entered {
					t.Fatal("changed body dispatched ACK", err, conn.opcodes)
				}
				before = conn.writes
				conn.fail = false
				if err := c.e.writeKnockbackRoot(k); err != nil || conn.writes != before {
					t.Fatal("held/unknown original ACK replayed", err, conn.opcodes)
				}
				k.start = time.Now().Add(-3 * time.Second)
				if err := c.e.advanceKnockback(); err != nil || conn.writes != before || c.e.s.readKnockback(k.source, true) != nil {
					t.Fatal("unconfirmed ROOT allowed inferred landing", err, conn.opcodes)
				}
			})
		}
	}
}

func TestKnockbackRootUnrootAfterContactKeepsOnlyForcedOrigin(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 2)
	knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8))
	k.start = time.Now().Add(-3 * time.Second)
	if err := c.e.advanceKnockback(); err != nil {
		t.Fatal(err)
	}
	land := c.e.s.readKnockback(k.source, true)
	i, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || i.Flags != 0x800 {
		t.Fatal("rooted physical contact missing")
	}
	prior := proto.Clone(c.e.ownMovementReport)
	c.e.s.started = time.Now().Add(-time.Duration(i.Time+8) * time.Millisecond)
	before := conn.writes
	knockbackToWorld(t, c, opcode.SMSGForceMoveUnroot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 9))
	if conn.writes != before+1 || !proto.Equal(prior, c.e.ownMovementReport) {
		t.Fatal("UNROOT replaced original physical source", conn.opcodes)
	}
	if p, _ := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), ""); p != nil {
		t.Fatal("protocol bridge granted old gameplay pose")
	}
	origin, reason := c.e.impulseOrigin(time.Now())
	if reason != "" || origin.Time != i.Time || origin.X != i.X || origin.Y != i.Y || origin.Z != i.Z || origin.Flags&0x800 != 0 {
		t.Fatal("forced origin changed old position/time or lost known mode", origin, reason)
	}
	before = conn.writes
	knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 10, .6, .8, 10, -6))
	if c.e.impulse == nil || c.e.impulse == k || conn.writes != before+1 || c.e.impulse.rooted {
		t.Fatal("next forced order lost original known UNROOT endpoint", conn.opcodes)
	}
}

func TestKnockbackRootBeforeGeometryRetainsOneOriginalOrder(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 0)
	contact := k.contact
	k.contact = nil
	before := conn.writes
	knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8))
	if conn.writes != before || k.root == nil || k.root.entered {
		t.Fatal("ACK guessed unmeasured geometry")
	}
	k.contact = contact
	k.start = time.Now().Add(-200 * time.Millisecond)
	if err := c.e.advanceKnockback(); err != nil || conn.writes != before+2 || conn.opcodes[before] != opcode.CMSGForceMoveRootAck {
		t.Fatal("measured geometry did not complete original queued control", err, conn.opcodes)
	}
	before = conn.writes
	knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8))
	if conn.writes != before {
		t.Fatal("duplicate ROOT replayed ACK")
	}
}

func TestKnockbackRootRequiresCanonicalCurrentOrder(t *testing.T) {
	for _, kind := range []string{"foreign", "stale_counter", "prelaunch_receive", "trailing", "noncanonical"} {
		t.Run(kind, func(t *testing.T) {
			c, conn, k := measuredPostureFlight(t, 2)
			guid, counter, at := uint64(99), uint32(8), time.Now()
			if kind == "foreign" {
				guid = 42
			}
			if kind == "stale_counter" {
				counter = 7
			}
			if kind == "prelaunch_receive" {
				at = k.receivedAt.Add(-time.Millisecond)
			}
			body := binary.LittleEndian.AppendUint32(scopePackedGUID(guid), counter)
			if kind == "trailing" {
				body = append(body, 0)
			}
			if kind == "noncanonical" {
				body = append([]byte{3, 99, 0}, body[2:]...)
			}
			before := conn.writes
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGForceMoveRoot, body: body, receivedAt: at}); err != nil || conn.writes != before {
				t.Fatal("noncurrent order was acknowledged", err, conn.opcodes)
			}
			k.start = time.Now().Add(-3 * time.Second)
			if err := c.e.advanceKnockback(); err != nil {
				t.Fatal(err)
			}
			if kind == "foreign" {
				if conn.writes != before+1 || c.e.s.readKnockback(k.source, true) == nil {
					t.Fatal("foreign ROOT stole original impulse")
				}
			} else if conn.writes != before || c.e.s.readKnockback(k.source, true) != nil {
				t.Fatal("invalid root granted continuation", conn.opcodes)
			}
		})
	}
}

func TestKnockbackRootModeSurvivesNextForcedOrder(t *testing.T) {
	c, conn, k := measuredPostureFlight(t, 2)
	knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, binary.LittleEndian.AppendUint32(scopePackedGUID(99), 8))
	before := conn.writes
	knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 9, .6, .8, 10, -6))
	next := c.e.impulse
	if next == nil || next == k || conn.writes != before+1 {
		t.Fatal("second forced order was not admitted", conn.opcodes)
	}
	if next.launch.Flags&0x800 == 0 || next.launch.Flags&0x1ff != 0 {
		t.Fatal("new forced order discarded acknowledged ROOT", next.launch.Flags)
	}
	order, err := movementinfo.DecodeKnockback(next.source.Payload)
	launch, accepted := order.ReadAcknowledgement(c.e.s.readKnockback(next.source, false).GetPayload())
	if err != nil || !accepted || launch != next.launch {
		t.Fatal("Actions cannot decode the actual rooted launch acknowledgement", err, launch)
	}
	end := 500 * time.Millisecond
	q := next.point(end)
	contact, _ := movementinfo.MoverFrame(99, movementinfo.Info{Time: 500, X: q.X, Y: q.Y, Z: q.Z, Orientation: next.launch.Orientation})
	c.e.s.acceptKnockbackContact(next.source, contact)
	c.e.startKnockbackPlan()
	next.start = time.Now().Add(-end)
	if err := c.e.advanceKnockback(); err != nil {
		t.Fatal(err)
	}
	land := c.e.s.readKnockback(next.source, true)
	i, ok := movementinfo.OwnFrame(land.GetPayload(), 99)
	if !ok || i.Flags != 0x800 {
		t.Fatal("second forced landing dropped ROOT", i)
	}
	c.w.ConfigureSession(knockbackTestClient{c, true})
	c.e.s.started = time.Now().Add(-time.Duration(i.Time+8) * time.Millisecond)
	w, err := c.w.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || !w.GetSelf().GetPositionKnown() {
		t.Fatal("second rooted forced contact stayed unknown", err)
	}
	before = conn.writes
	knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 10, .6, .8, 10, -6))
	if c.e.impulse == nil || c.e.impulse == next || conn.writes != before+1 || c.e.impulse.launch.Flags&0x800 == 0 {
		t.Fatal("new forced order refused the known rooted physical landing", conn.opcodes)
	}
}
