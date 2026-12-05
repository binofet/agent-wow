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

// WithPeerTrade binds an ordinary player trade to the same World and window
// counters without asserting a party roster. Older Cores reject this version.
func (g PartyGiftWindow) WithPeerTrade(ctx context.Context) context.Context {
	b := []byte{1}
	b = binary.LittleEndian.AppendUint64(b, g.World)
	b = binary.LittleEndian.AppendUint64(b, g.Windows)
	b = binary.LittleEndian.AppendUint64(b, g.Partner)
	return metadata.AppendToOutgoingContext(ctx, partyGiftKey, string(b))
}

func IncomingPartyGift(ctx context.Context) (PartyGiftWindow, bool, bool) {
	v := metadata.ValueFromIncomingContext(ctx, partyGiftKey)
	if len(v) != 1 {
		return PartyGiftWindow{}, false, len(v) != 0
	}
	b := []byte(v[0])
	var g PartyGiftWindow
	switch {
	case len(b) == 32:
		g = PartyGiftWindow{binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:]), binary.LittleEndian.Uint64(b[16:]), binary.LittleEndian.Uint64(b[24:])}
		if g.Group == 0 {
			return PartyGiftWindow{}, false, true
		}
	case len(b) == 25 && b[0] == 1:
		g = PartyGiftWindow{World: binary.LittleEndian.Uint64(b[1:]), Windows: binary.LittleEndian.Uint64(b[9:]), Partner: binary.LittleEndian.Uint64(b[17:])}
	default:
		return PartyGiftWindow{}, false, true
	}
	return g, g.World != 0 && g.World != math.MaxUint64 && g.Windows != math.MaxUint64 && g.Partner != 0 && g.Partner>>48 == 0, true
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
	case opcode.CMSGSetTradeGold:
		return g.Group == 0 && len(p) == 4 && binary.LittleEndian.Uint32(p) <= math.MaxInt32
	case opcode.CMSGCastSpell:
		// The existing Pick Lock service targets the non-traded window slot.
		return g.Group == 0 && len(p) == 12 && p[0] != 0 && binary.LittleEndian.Uint32(p[1:]) == 1804 &&
			p[5] == 0 && binary.LittleEndian.Uint32(p[6:]) == 0x1000 && p[10] == 1 && p[11] == 6
	case opcode.CMSGSetTradeItem:
		return len(p) == 3 && (p[0] == 0 || g.Group == 0 && p[0] < 6) && (p[1] == 255 && p[2] >= 23 && p[2] < 39 || p[1] >= 19 && p[1] <= 22 && p[2] < 36)
	}
	return false
}
