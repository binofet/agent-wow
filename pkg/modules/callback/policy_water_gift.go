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

// Probe the existing health service before any Trade read. Older GetState
// implementations can submit item queries even for a scoped request.
const PolicyGiftService = "agentwow.policy.water_gift.v1"
const policyGiftReceiptKey = "agentwow-policy-gift-receipt-bin"
const PolicyGiftUnknownKey = "agentwow-policy-gift-unknown"

type GiftDisposition byte

const (
	GiftNotReserved GiftDisposition = iota + 1
	GiftArmed
	GiftInitiateNotDispatched
	GiftInitiateWritten
	GiftInitiateUnknown
)

// The initial socket result belongs to one request revision. Later events
// may change a window's phase/reason independently of this result.
type PolicyGiftReceipt struct {
	Revision                    uint64
	Disposition                 GiftDisposition
	WindowUnknown, LeaseUnknown bool
}

func (r PolicyGiftReceipt) Trailer() metadata.MD {
	b := binary.LittleEndian.AppendUint64(nil, r.Revision)
	b = append(b, byte(r.Disposition), 0)
	if r.WindowUnknown {
		b[9] |= 1
	}
	if r.LeaseUnknown {
		b[9] |= 2
	}
	return metadata.Pairs(policyGiftReceiptKey, string(b))
}

func ReadPolicyGiftReceipt(trailer metadata.MD) (PolicyGiftReceipt, bool) {
	v := trailer.Get(policyGiftReceiptKey)
	if len(v) != 1 || len(v[0]) != 10 {
		return PolicyGiftReceipt{}, false
	}
	b := []byte(v[0])
	r := PolicyGiftReceipt{Revision: binary.LittleEndian.Uint64(b), Disposition: GiftDisposition(b[8]), WindowUnknown: b[9]&1 != 0, LeaseUnknown: b[9]&2 != 0}
	return r, b[9] <= 3 && r.Disposition >= GiftNotReserved && r.Disposition <= GiftInitiateUnknown &&
		(!r.LeaseUnknown || r.Disposition == GiftNotReserved) && (!r.WindowUnknown || r.Disposition != GiftNotReserved)
}
