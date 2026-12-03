package modcb

import (
	"context"
	"encoding/binary"
	"math"

	"github.com/agent-wow/agent-wow/pkg/gossip"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

const gossipWindowKey = "agentwow-gossip-window-bin"

// Two independently ordered subscribers: the World snapshot supplies body and
// NPC facts, while Actions consumes the realm's gossip UI stream.
func WithGossipWindow(ctx context.Context, world, menus uint64) context.Context {
	b := binary.LittleEndian.AppendUint64(nil, world)
	b = binary.LittleEndian.AppendUint64(b, menus)
	return metadata.AppendToOutgoingContext(ctx, gossipWindowKey, string(b))
}
func IncomingGossipWindow(ctx context.Context) (world, menus uint64, valid, supplied bool) {
	v := metadata.ValueFromIncomingContext(ctx, gossipWindowKey)
	if len(v) != 1 || len(v[0]) != 16 {
		return 0, 0, false, len(v) > 0
	}
	b := []byte(v[0])
	world = binary.LittleEndian.Uint64(b)
	menus = binary.LittleEndian.Uint64(b[8:])
	return world, menus, world != 0 && world != math.MaxUint64 && menus != math.MaxUint64, true
}

func GossipInput(op uint32) bool {
	return op == opcode.CMSGGossipHello || op == opcode.CMSGGossipSelectOption
}

func GossipMenuEvent(op uint32) bool {
	switch op {
	case opcode.SMSGGossipMessage, opcode.SMSGGossipComplete, opcode.SMSGQuestgiverQuestList,
		opcode.SMSGQuestgiverQuestDetails, opcode.SMSGQuestgiverRequestItems, opcode.SMSGQuestgiverOfferReward:
		return true
	}
	return false
}

func ValidGossipInput(op uint32, p []byte) bool {
	if len(p) < 8 || !flightmasterGUID(binary.LittleEndian.Uint64(p)) {
		return false
	}
	if op == opcode.CMSGGossipHello {
		return len(p) == 8
	}
	if op != opcode.CMSGGossipSelectOption || len(p) < 16 {
		return false
	}
	return len(p) == 16 || p[len(p)-1] == 0 && gossip.ValidText(string(p[16:len(p)-1]), 255)
}
