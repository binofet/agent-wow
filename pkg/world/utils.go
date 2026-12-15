package world

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// LevelPacketTrace is below Debug: one line per world packet is too much for
// an ordinary debug log (tens a second per companion), so most packets are
// written only when a client's log level is set this low.
const LevelPacketTrace = slog.LevelDebug - 4

// Session lifecycle packets stay at Debug: they are rare, and tools read
// them from the log (dev/buddy confirms a normal logout by the
// SMSG_LOGOUT_COMPLETE line).
var lifecyclePackets = map[uint32]bool{
	opcode.CMSGPlayerLogin: true, opcode.SMSGLoginVerifyWorld: true, opcode.SMSGCharacterLoginFailed: true,
	opcode.CMSGLogoutRequest: true, opcode.SMSGLogoutResponse: true, opcode.SMSGLogoutComplete: true,
	opcode.SMSGLogoutCancelAck: true, opcode.SMSGTransferPending: true, opcode.SMSGNewWorld: true,
}

func logPacket(logger *slog.Logger, direction string, op uint32, size int) {
	level := LevelPacketTrace
	if lifecyclePackets[op] {
		level = slog.LevelDebug
	}
	if !logger.Enabled(context.Background(), level) {
		return
	}
	logger.Log(context.Background(), level, "world packet", "direction", direction, "opcode", fmt.Sprintf("0x%03x", op), "opcode_label", opcode.WorldName(op), "bytes", size)
}
