package world

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A Debug log keeps the rare session lifecycle packets (dev/buddy confirms a
// normal logout by SMSG_LOGOUT_COMPLETE) and drops the steady per-packet
// stream; the trace level still has every packet.
func TestPacketLogKeepsLifecycleAtDebugAndTracesTheRest(t *testing.T) {
	for _, c := range []struct {
		level    slog.Level
		movement bool
	}{{slog.LevelDebug, false}, {LevelPacketTrace, true}} {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: c.level}))
		logPacket(logger, "read", opcode.SMSGLogoutComplete, 0)
		logPacket(logger, "read", opcode.SMSGMonsterMove, 40)
		if !strings.Contains(logs.String(), "opcode_label=SMSG_LOGOUT_COMPLETE bytes=0") {
			t.Fatalf("level %v: lifecycle packet missing: %s", c.level, logs.String())
		}
		if got := strings.Contains(logs.String(), "SMSG_MONSTER_MOVE"); got != c.movement {
			t.Fatalf("level %v: movement packet logged=%v, want %v", c.level, got, c.movement)
		}
	}
}
