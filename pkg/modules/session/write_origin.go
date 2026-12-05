package modsession

import (
	"context"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

// WriteOrigin associates a transport attempt with a runtime dispatch. The
// runtime sets these values from its own action and writer state. They are
// diagnostic metadata, never authority to send a packet.
type WriteOrigin struct {
	MovementAttempt string `json:"movementAttempt,omitempty"`
	SessionID       string `json:"sessionId,omitempty"`
	Module          string `json:"module,omitempty"`
	Writer          string `json:"writer,omitempty"`
	Generation      uint64 `json:"generation,string"`
	PolicyRevision  string `json:"policyRevision,omitempty"`
	ActionID        string `json:"actionId,omitempty"`
}

type writeOriginKey struct{}

// WithWriteOrigin attaches trusted in-process dispatch metadata. RPC clients
// cannot set this context value through request fields or gRPC metadata.
func WithWriteOrigin(ctx context.Context, origin WriteOrigin) context.Context {
	return context.WithValue(ctx, writeOriginKey{}, origin)
}

// WriteOriginFromContext returns a zero value when the write is unattributed.
func WriteOriginFromContext(ctx context.Context) WriteOrigin {
	origin, _ := ctx.Value(writeOriginKey{}).(WriteOrigin)
	return origin
}

// Only Runtime's authenticated measured body-input callback marks a write for
// complete-World-parser continuity. This marker grants no write by itself.
type bodyInputKey struct{}
type selfBodyInputKey struct{}

// Independent forward input and an already committed fall have no remaining
// destination dependency. Physical changes to this body still fence them.
func WithSelfBodyInput(ctx context.Context) context.Context {
	return context.WithValue(WithBodyInput(ctx), selfBodyInputKey{}, true)
}
func IsSelfBodyInput(ctx context.Context) bool {
	self, _ := ctx.Value(selfBodyInputKey{}).(bool)
	return self
}

func WithBodyInput(ctx context.Context) context.Context {
	return context.WithValue(ctx, bodyInputKey{}, true)
}
func IsBodyInput(ctx context.Context) bool { yes, _ := ctx.Value(bodyInputKey{}).(bool); return yes }

type routeBodyInputKey struct{}
type followPositionKey struct{}

// Only a normal scoped follow callback can supply its selected destination.
func WithFollowPosition(ctx context.Context, p movementinfo.FollowPosition) context.Context {
	return context.WithValue(ctx, followPositionKey{}, p)
}

func FollowPosition(ctx context.Context) (movementinfo.FollowPosition, bool) {
	p, ok := ctx.Value(followPositionKey{}).(movementinfo.FollowPosition)
	return p, ok && IsRouteBodyInput(ctx) && !IsSelfBodyInput(ctx) && p.Valid()
}

// Only the authenticated native route callback enables full surface travel.
func WithRouteBodyInput(ctx context.Context, followsOwner bool) context.Context {
	if followsOwner {
		ctx = WithBodyInput(ctx)
	} else {
		ctx = WithSelfBodyInput(ctx)
	}
	return context.WithValue(ctx, routeBodyInputKey{}, true)
}
func IsRouteBodyInput(ctx context.Context) bool {
	route, _ := ctx.Value(routeBodyInputKey{}).(bool)
	return route
}

type routeHullKey struct{}

func WithRouteHull(ctx context.Context, h modcb.RouteHull) context.Context {
	return context.WithValue(ctx, routeHullKey{}, h)
}

func RouteHull(ctx context.Context) (modcb.RouteHull, bool) {
	h, ok := ctx.Value(routeHullKey{}).(modcb.RouteHull)
	return h, ok
}

type settledBodySourceKey struct{}

func WithSettledBodySource(ctx context.Context) context.Context {
	return context.WithValue(ctx, settledBodySourceKey{}, true)
}
func IsSettledBodySource(ctx context.Context) bool {
	enabled, _ := ctx.Value(settledBodySourceKey{}).(bool)
	return enabled
}

type flightpathWorldCheckKey struct{}

// The Runtime binds the count from World to this session's ordered input.
// Only its in-process writer can supply the final socket check.
func WithFlightpathWorldCheck(ctx context.Context, current func() bool) context.Context {
	return context.WithValue(ctx, flightpathWorldCheckKey{}, current)
}

// A tagged approach uses the exact NPC/party observation after body continuity
// has handled unrelated earlier packets. Other routes have no such dependency.
func FlightpathObservationChanged(ctx context.Context) bool {
	current, supplied := ctx.Value(flightpathWorldCheckKey{}).(func() bool)
	return supplied && (current == nil || !current())
}

func FlightpathWorldCurrent(ctx context.Context) bool {
	current, ok := ctx.Value(flightpathWorldCheckKey{}).(func() bool)
	return ok && current != nil && current()
}

type partyGiftCheckKey struct{}

// Installed by the authenticated Trade callback. Evaluated after the physical
// socket drain, when both subscribers must still have the selected observations.
func WithPartyGiftCheck(ctx context.Context, current func() bool) context.Context {
	return context.WithValue(ctx, partyGiftCheckKey{}, current)
}
func PartyGiftCurrent(ctx context.Context) bool {
	current, ok := ctx.Value(partyGiftCheckKey{}).(func() bool)
	return ok && current != nil && current()
}

// Only the Actions callback re-enters the physical writer while its native
// trade interaction is held. A scope or module-provided header cannot set this.
type tradeLeaseGuardKey struct{}

func WithTradeLeaseGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, tradeLeaseGuardKey{}, true)
}
func HasTradeLeaseGuard(ctx context.Context) bool {
	held, _ := ctx.Value(tradeLeaseGuardKey{}).(bool)
	return held
}

// MeleeStart identifies one Lua-selected START on the ordered physical writer.
// It is kept out of the public trace and has no effect on ordinary ACKed STOPs.
type MeleeStart struct{ Revision, TargetGUID uint64 }
type meleeStartKey struct{}

func WithMeleeStart(ctx context.Context, start MeleeStart) context.Context {
	return context.WithValue(ctx, meleeStartKey{}, start)
}
func MeleeStartFromContext(ctx context.Context) MeleeStart {
	start, _ := ctx.Value(meleeStartKey{}).(MeleeStart)
	return start
}

type creatureTemplateSourceKey struct{}

// WithCreatureTemplateSource binds one selected creature to the current World
// snapshot. Only the in-process policy adapter can supply this final read check.
func WithCreatureTemplateSource(ctx context.Context, current func(uint64) bool) context.Context {
	return context.WithValue(ctx, creatureTemplateSourceKey{}, current)
}

func CreatureTemplateSourceCurrent(ctx context.Context, guid uint64) bool {
	current, _ := ctx.Value(creatureTemplateSourceKey{}).(func(uint64) bool)
	return current != nil && current(guid)
}

// Only the authenticated Actions callback can carry an item frame while its
// native interaction mutex and original lease deadline remain held.
type ownedKeyGuardKey struct{}

func WithOwnedKeyGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownedKeyGuardKey{}, true)
}
func HasOwnedKeyGuard(ctx context.Context) bool {
	v, _ := ctx.Value(ownedKeyGuardKey{}).(bool)
	return v
}
