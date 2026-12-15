package world

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// LevelPacketTrace is below Debug: one line per world packet is too much for
// an ordinary debug log (tens a second per companion), so it is written only
// when a client's log level is set this low.
const LevelPacketTrace = slog.LevelDebug - 4

func logPacket(logger *slog.Logger, direction string, op uint32, size int) {
	if !logger.Enabled(context.Background(), LevelPacketTrace) {
		return
	}
	logger.Log(context.Background(), LevelPacketTrace, "world packet", "direction", direction, "opcode", fmt.Sprintf("0x%03x", op), "opcode_label", opcode.WorldName(op), "bytes", size)
}
