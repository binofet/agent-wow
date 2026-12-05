package modcb

import (
	"context"
	"encoding/binary"
	"math"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

const partyGiftKey = "agentwow-party-gift-bin"

// World counts inventory, positions and roster changes. Windows counts both
// status and extended terms, including malformed packets, in receive order.
type PartyGiftWindow struct{ World, Windows, Group, Partner uint64 }

func (g PartyGiftWindow) With(ctx context.Context) context.Context {
	b := binary.LittleEndian.AppendUint64(nil, g.World)
	b = binary.LittleEndian.AppendUint64(b, g.Windows)
	b = binary.LittleEndian.AppendUint64(b, g.Group)
	b = binary.LittleEndian.AppendUint64(b, g.Partner)
	return metadata.AppendToOutgoingContext(ctx, partyGiftKey, string(b))
}

func IncomingPartyGift(ctx context.Context) (PartyGiftWindow, bool, bool) {
	v := metadata.ValueFromIncomingContext(ctx, partyGiftKey)
	if len(v) != 1 || len(v[0]) != 32 {
		return PartyGiftWindow{}, false, len(v) != 0
	}
	b := []byte(v[0])
	g := PartyGiftWindow{binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:]), binary.LittleEndian.Uint64(b[16:]), binary.LittleEndian.Uint64(b[24:])}
	return g, g.World != 0 && g.World != math.MaxUint64 && g.Windows != math.MaxUint64 && g.Group != 0 && g.Partner != 0 && g.Partner>>48 == 0, true
}

func PartyGiftEvent(op uint32) bool {
	return op == opcode.SMSGTradeStatus || op == opcode.SMSGTradeStatusExtended
}

func (g PartyGiftWindow) Allows(op uint32, p []byte) bool {
	switch op {
	case opcode.CMSGInitiateTrade:
		return len(p) == 8 && binary.LittleEndian.Uint64(p) == g.Partner
	case opcode.CMSGBeginTrade, opcode.CMSGAcceptTrade, opcode.CMSGCancelTrade:
		return len(p) == 0
	case opcode.CMSGSetTradeItem:
		return len(p) == 3 && p[0] == 0 && (p[1] == 255 && p[2] >= 23 && p[2] < 39 || p[1] >= 19 && p[1] <= 22 && p[2] < 36)
	}
	return false
}
