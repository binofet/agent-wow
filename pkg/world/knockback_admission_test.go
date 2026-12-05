package world

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	actions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
)

func TestKnockbackAdmissionLogsOnlyBoundedReasonForOwnUnwrittenOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		ack    bool
	}{
		{"received_stationary", "", true},
		{"missing_sources", "origin_unproven written=absent received=absent", false},
		{"root_after_received", "origin_unproven written=absent received=own_motion_or_control producer_op=0x0e8 producer=root same_self=true enabled=unknown", false},
		{"active_impulse_unmeasured", "prior_impulse_contact_unavailable", false},
		{"rate_entered", "rate_ack_entered", false},
		{"malformed", "invalid_order", false},
		{"foreign", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, conn := newBodyContinuitySession(t)
			knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(349, 1, 2, 3, 0))
			if tc.name != "missing_sources" {
				knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 1, 2, 3, 0))
			}
			order := impulseOrder(99, 21, 1, 0, 9, -4)
			switch tc.name {
			case "root_after_received":
				knockbackToWorld(t, c, opcode.SMSGForceMoveRoot, []byte{1, 99, 1, 0, 0, 0})
			case "active_impulse_unmeasured":
				knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, order)
				if c.e.impulse == nil || c.e.impulse.contact != nil {
					t.Fatal("first own order requires a written ACK and pending contact")
				}
			case "rate_entered":
				c.e.rates.entered = true
			case "malformed":
				order = order[:len(order)-1]
			case "foreign":
				order = impulseOrder(77, 21, 1, 0, 9, -4)
			}
			var output bytes.Buffer
			c.e.s.logger = slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
			start := len(conn.opcodes)
			if _, err := c.e.handlePacket(packet{opcode: opcode.SMSGMoveKnockBack, body: order, receivedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(conn.opcodes[start:], uint32(opcode.CMSGMoveKnockBackAck)) != tc.ack {
				t.Fatalf("unexpected physical ACK disposition, writes %v", conn.opcodes[start:])
			}
			seen := 0
			for _, line := range bytes.FieldsFunc(output.Bytes(), func(r rune) bool { return r == '\n' }) {
				var row map[string]any
				if err := json.Unmarshal(line, &row); err != nil {
					t.Fatal(err)
				}
				if row["msg"] == "knockback ACK withheld" {
					seen++
					if len(row) != 4 || row["reason"] != tc.reason {
						t.Fatalf("unexpected refusal diagnostic %v", row)
					}
				}
			}
			if (tc.reason != "" && seen != 1) || (tc.reason == "" && seen != 0) {
				t.Fatalf("expected reason %q, got %d refusal records", tc.reason, seen)
			}
		})
	}
}

func TestAcknowledgedImpulseWithoutGeometryLogsOnePrivateDataFreeRefusal(t *testing.T) {
	c, conn := newBodyContinuitySession(t)
	a := actions.NewService(knockbackTestClient{c, false}, 99)
	a.SetNavigationDataDir(filepath.Join(t.TempDir(), "fixture-private-asset-directory"))
	knockbackToWorld(t, c, opcode.SMSGLoginVerifyWorld, positionBody(349, 1, 2, 3, 0))
	knockbackToWorld(t, c, opcode.SMSGUpdateObject, bodyPlayerCreate(99, 1, 2, 3, 0))
	p := knockbackToWorld(t, c, opcode.SMSGMoveKnockBack, impulseOrder(99, 21, 1, 0, 9, -4))
	if c.e.s.readKnockback(p, false) == nil {
		t.Fatal("actual launch ACK required")
	}
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(old) })
	trailer := &bodyUpdateTrailer{}
	ctx := grpc.NewContextWithServerTransportStream(context.Background(), trailer)
	if _, err := a.OnPacket(ctx, p); err != nil {
		t.Fatal(err)
	}
	if len(trailer.md.Get(modcb.KnockbackContactTrailer)) != 0 || !slices.Equal(conn.opcodes, []uint32{opcode.CMSGMoveKnockBackAck}) {
		t.Fatalf("unmeasured contact or additional writes: %v %v", trailer.md, conn.opcodes)
	}
	if !strings.HasSuffix(output.String(), "knockback contact withheld: contact_not_measured\n") ||
		strings.Count(output.String(), "\n") != 1 || strings.Contains(output.String(), "fixture-private") {
		t.Fatalf("unexpected contact log %q", output.String())
	}
}
