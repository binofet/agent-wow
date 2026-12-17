// Package modsession defines the identity and callbacks supplied by a gameplay session.
package modsession

import (
	"context"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

// Session supplies character identity, packet transport, and the shared monotonic
// clock. Both callbacks are required and must support concurrent calls.
type Session struct {
	Identity   Identity
	SendPacket func(context.Context, uint32, []byte) error
	Clock      func() uint32
	// Optional transport-owned fencing for new typed native mechanics. Legacy
	// hosts leave these disabled; a scoped call must never fall back to SendPacket.
	SelectedCommandScopeSupported bool
	SendScopedPacket              func(context.Context, uint32, []byte, *modv1.TransportScope) error
	TransportScope                func() *modv1.TransportScope
	// OwnMovementReport returns the exact known written normal-movement packet
	// only while its original scope remains current. It is not a server pose.
	OwnMovementReport    func() *modv1.WorldPacket
	OwnMovementAttempt   func(string) *modv1.WorldPacket
	BodyInputReport      func(context.Context, string) (*modv1.WorldPacket, string)
	ParsedBodyUpdate     func(*modv1.TransportScope, string, ...movementinfo.FollowPosition)
	ParsedRouteHulls     func(*modv1.TransportScope, []string)
	ParsedOwnPose        func(*modv1.TransportScope, []byte)
	ObservedPlacement    func(*modv1.WorldPacket)
	ParsedTaxiBodyOrigin func(*modv1.TransportScope, []byte)
	KnockbackReport      func(*modv1.WorldPacket, bool) *modv1.WorldPacket
	MeasuredKnockback    func(*modv1.WorldPacket, []byte)
	// MovementHealth is a read-only diagnostic snapshot of the own movement
	// state; it never answers, releases or changes any order or frame.
	MovementHealth func() MovementHealth
}

// HeldOrder and MovementHealth are defined beside their private callback.
type (
	HeldOrder      = modcb.HeldOrder
	MovementHealth = modcb.MovementHealth
)
