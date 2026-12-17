package modcb

import (
	"context"
	"encoding/binary"

	"google.golang.org/grpc/metadata"
)

// Private host -> Trade binding, independent of the socket's window proof.
// The status acknowledgement prevents routing a Lua gift to an older Trade
// that would silently ignore the body, visit and party selected by Lua.
const PolicyGiftScopeKey = "agentwow-policy-gift-scope-bin"
const PolicyGiftRevisionKey = "agentwow-policy-gift-request-revision"

type PolicyGiftScope struct{ Self, Visit, Group uint64 }

func (g PolicyGiftScope) With(ctx context.Context) context.Context {
	b := binary.LittleEndian.AppendUint64(nil, g.Self)
	b = binary.LittleEndian.AppendUint64(b, g.Visit)
	b = binary.LittleEndian.AppendUint64(b, g.Group)
	return metadata.AppendToOutgoingContext(ctx, PolicyGiftScopeKey, string(b))
}

func IncomingPolicyGiftScope(ctx context.Context) (PolicyGiftScope, bool) {
	v := metadata.ValueFromIncomingContext(ctx, PolicyGiftScopeKey)
	if len(v) != 1 || len(v[0]) != 24 {
		return PolicyGiftScope{}, len(v) != 0
	}
	b := []byte(v[0])
	return PolicyGiftScope{binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:]), binary.LittleEndian.Uint64(b[16:])}, true
}
