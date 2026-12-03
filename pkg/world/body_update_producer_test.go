package world

import (
	"context"
	"fmt"
	"strings"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestBodyProofProducerIsRetainedByActualReportAndAckRefusal(t *testing.T) {
	for _, enabled := range []byte{0, 1} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			c, conn, _ := rateTestSession(t, false)
			c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, enabled})
			if enabled == 0 {
				c.observe(opcode.SMSGClientControlUpdate, []byte{1, 88, 1})
			}
			_, why := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
			want := fmt.Sprintf("own_motion_or_control producer_op=0x159 producer=control same_self=true enabled=%d", enabled)
			if why != want {
				t.Fatal("lost exact scoped producer", why, want)
			}
			_, err := modcb.ReadBodyInputReport(context.Background(), c, "current-body", 99, "", true)
			if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), want) {
				t.Fatal("actual read path lost producer", err)
			}
			if len(why) > 160 || strings.Contains(why, c.e.transport.scope.ConnectionId) || len(conn.frames) != 1 {
				t.Fatal("producer leaked identity or changed transport", why)
			}
			c.observe(opcode.SMSGNewWorld, positionBody(349, 1, 2, 3, .5))
			_, why = c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
			if strings.Contains(why, "producer_") {
				t.Fatal("producer crossed the old body/visit", why)
			}
		})
	}
}

func TestBodyProofProducerDoesNotInventUnknownControlFields(t *testing.T) {
	c, _, _ := rateTestSession(t, false)
	c.e.observeTransportScope(opcode.SMSGClientControlUpdate, []byte{1, 99, 1, 0})
	_, why := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
	if why != "own_motion_or_control producer_op=0x159 producer=control same_self=unknown enabled=unknown" {
		t.Fatal("malformed message supplied control facts", why)
	}
	secret := "not-a-public-class"
	got := (bodyUpdateProducer{opcode: 0xffffffff, class: secret}).diagnostic()
	if strings.Contains(got, secret) || len(got) > 128 || !strings.Contains(got, "producer_op=unknown") {
		t.Fatal("unbounded producer", got)
	}
}

func TestBodyProofProducerPendingAckKeepsItsPrimaryRefusalAndReportBarrier(t *testing.T) {
	c, conn, _ := rateTestSession(t, false)
	c.observe(opcode.SMSGClientControlUpdate, []byte{1, 99, 0})
	c.observe(opcode.SMSGForceSwimSpeedChange, rateTestOrder(99, opcode.SMSGForceSwimSpeedChange, 31, 6.25))
	_, why := c.e.s.bodyInputReport(modsession.WithSelfBodyInput(context.Background()), "")
	want := "own_movement_rate_ack_pending report_pose=own_motion_or_control producer_op=0x159 producer=control same_self=true enabled=0"
	if why != want || len(conn.frames) != 1 || len(c.e.rates.pending) != 1 {
		t.Fatal("pending ACK hid its original report barrier or changed custody", why, conn.opcodes)
	}
	_, err := modcb.ReadBodyInputReport(context.Background(), c, "current-body", 99, "", true)
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), want) {
		t.Fatal("actual pending-report callback lost bounded cause", err)
	}
}
