package modcb

import (
	"context"
	"encoding/binary"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
	"math"
)

const OwnedKeyGuardMethod = "owned_key_item_guard"

const ownedKeyItemKey = "agentwow-owned-key-item-bin"

func WithOwnedKeyItem(ctx context.Context, world uint64) context.Context {
	return metadata.AppendToOutgoingContext(ctx, ownedKeyItemKey, string(binary.LittleEndian.AppendUint64(nil, world)))
}
func IncomingOwnedKeyItem(ctx context.Context) (uint64, bool, bool) {
	v := metadata.ValueFromIncomingContext(ctx, ownedKeyItemKey)
	if len(v) != 1 || len(v[0]) != 8 {
		return 0, false, len(v) > 0
	}
	n := binary.LittleEndian.Uint64([]byte(v[0]))
	return n, n > 0 && n != math.MaxUint64, true
}
func KeyringItemInput(op uint32, p []byte) bool {
	return op == opcode.CMSGUseItem && len(p) >= 2 && p[0] == 255 && p[1] >= 86 && p[1] < 118
}
func ValidOwnedKeyItem(op uint32, p []byte) bool {
	if !KeyringItemInput(op, p) || len(p) < 25 || binary.LittleEndian.Uint32(p[3:]) == 0 || binary.LittleEndian.Uint64(p[7:])>>48 != 0x4000 || binary.LittleEndian.Uint32(p[15:]) != 0 || p[19] != 0 || binary.LittleEndian.Uint32(p[20:]) != 0x800 {
		return false
	}
	guid, n := movementinfo.CanonicalMover(p[24:])
	return n > 0 && 24+n == len(p) && guid>>48 == 0xf110 && guid&0xffffff != 0
}
