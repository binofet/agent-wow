package world

import (
	"context"
	"math"
	"testing"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

func TestKnockbackGroundSegmentSocketCustody(t *testing.T) {
	const delay = 178 * time.Millisecond
	for _, tc := range []struct {
		name string
		ack  bool
	}{
		{"running_uphill", true}, {"client_clock_wrap", true}, {"forward_heartbeat", true}, {"other_body_moves", true},
		{"unmarked_start", false}, {"untrusted_source", false}, {"duplicate_witness", false},
		{"stale_write_clock", false}, {"future_write_clock", false}, {"order_before_write", false},
		{"visit_mismatch_at_write", false}, {"scope_barrier_before_write", false}, {"root_order_before_write", false},
		{"turn_before_order", false}, {"wrong_bearing", false}, {"unsupported_swim", false},
		{"end_of_tick", true}, {"delayed_tick", true}, {"last_admitted_tick", true}, {"late_order", false},
		{"rate_changed", false}, {"active_control_loss", false},
		{"new_visit", false}, {"partial_replacement", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, sock := newBodyContinuitySession(t)
			e := c.e
			e.s.started = time.Now().Add(-time.Second)
			if tc.name == "client_clock_wrap" {
				e.s.started = time.Now().Add(-(time.Duration(math.MaxUint32) - 60) * time.Millisecond)
			}
			c.observe(opcode.SMSGLoginVerifyWorld, positionBody(429, 4, 7, 10, 1))
			c.observe(opcode.SMSGUpdateObject, bodyPlayerCreate(99, 4, 7, 10, 1))
			from := movementinfo.Info{X: 4, Y: 7, Z: 10, Orientation: math.Pi / 2, Time: e.timestamp(), Flags: 1}
			g := movementinfo.GroundStride{End: movementinfo.FollowPosition{4, 8.12, 10.84}, Speed: 7}
			scope := e.transport.snapshot()
			code := uint32(opcode.MSGMoveStartForward)
			origin := modsession.WriteOrigin{SessionID: "measured-ground", Module: "buddy-actions", Writer: "module"}
			age := delay
			slopeY, slopeZ := .8, .6
			switch tc.name {
			case "forward_heartbeat":
				code = opcode.MSGMoveHeartbeat
			case "untrusted_source":
				origin.Module = "other-module"
			case "visit_mismatch_at_write":
				scope.VisitRevision++
			case "scope_barrier_before_write":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "root_order_before_write":
				packet := movementOrder(20)
				c.observe(opcode.SMSGForceMoveRoot, packet)
				e.noteRootControl(opcode.SMSGForceMoveRoot, packet)
				scope = e.transport.snapshot()
			case "order_before_write":
				age = -time.Millisecond
			case "stale_write_clock":
				from.Time -= 90
			case "future_write_clock":
				from.Time += 100
			case "turn_before_order":
				g.End = movementinfo.FollowPosition{4, 7.4, 10.3}
			case "wrong_bearing":
				from.Orientation = 0
			case "unsupported_swim":
				from.Flags |= movementinfo.SwimmingFlag
				from.PitchPresent = true
			case "end_of_tick":
				age = 200 * time.Millisecond
			case "delayed_tick", "last_admitted_tick", "late_order":
				slopeY, slopeZ = 1, 0
				g.End = movementinfo.FollowPosition{4, 11.2, 10}
				age = 300 * time.Millisecond
				if tc.name == "last_admitted_tick" {
					age = 600 * time.Millisecond
				}
				if tc.name == "late_order" {
					age = 601 * time.Millisecond
				}
			}
			call := context.Background()
			if tc.name != "unmarked_start" {
				call = modcb.WithGroundStride(call, scope, g)
			}
			if tc.name == "duplicate_witness" {
				call = modcb.WithGroundStride(call, scope, g)
			}
			md, _ := metadata.FromOutgoingContext(call)
			call = modsession.WithWriteOrigin(metadata.NewIncomingContext(context.Background(), md), origin)
			frame, err := movementinfo.MoverFrame(99, from)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = e.writeContext(call, code, frame); err != nil {
				t.Fatal(err)
			}
			read := e.lastWrittenPose.at.Add(age)
			switch tc.name {
			case "other_body_moves":
				peer, _ := movementinfo.MoverFrame(23, from)
				c.observe(opcode.MSGMoveHeartbeat, peer)
			case "rate_changed":
				c.observe(opcode.SMSGForceRunSpeedChange, rateTestOrder(99, opcode.SMSGForceRunSpeedChange, 1, 4))
			case "active_control_loss":
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
			case "new_visit":
				c.observe(opcode.SMSGLoginVerifyWorld, positionBody(429, 25, 31, 4, 0))
			case "partial_replacement":
				sock.fail = true
				if _, _, err = e.writeContext(call, opcode.MSGMoveHeartbeat, frame); err == nil {
					t.Fatal("missing partial transport error")
				}
				sock.fail = false
			}
			before := sock.writes
			order := impulseOrder(99, 41, .6, -.8, 9, -4)
			if err := e.knockbackOrder(order, read); err != nil {
				t.Fatal(err)
			}
			writes := sock.writes - before
			if (e.impulse != nil) != tc.ack || tc.ack && writes != 1 || !tc.ack && writes != 0 {
				t.Fatalf("wrong physical disposition: %v, opcode history %v", tc.ack, sock.opcodes)
			}
			if !tc.ack {
				return
			}
			got := e.impulse.launch
			dist := 7 * age.Seconds()
			if got.X != 4 || math.Abs(float64(got.Y)-(7+dist*slopeY)) > .00001 || math.Abs(float64(got.Z)-(10+dist*slopeZ)) > .00001 || got.Orientation != from.Orientation {
				t.Fatal("wrong ground launch point", got)
			}
		})
	}
}
