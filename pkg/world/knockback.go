package world

import (
	"context"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// Only the connection owner can write an ACK or advance the clocked impulse.
// Geometry belongs to the installed Actions module. World consumes the final
// successful contact since the realm broadcasts the ACK to other players.
type knockbackFrameKey struct{}
type writtenPose struct {
	packet           *modv1.WorldPacket
	at               time.Time
	actionsHeartbeat bool
	groundStride     *movementinfo.GroundStride
}

// The body simulation samples ground and liquid at 50 ms intervals. Only a
// forward checkpoint within one such step can locate an ordinary moving launch.
const knockbackGroundSampleAge = 50 * time.Millisecond

// Only the authenticated Actions callback can supply the next straight piece
// of its admitted route. Check its World source before the physical write
// advances the scope. Without a witness ordinary movement still works.
func (e *engine) groundStrideForWrite(ctx context.Context, op uint32, payload []byte) *movementinfo.GroundStride {
	if op != opcode.MSGMoveStartForward && op != opcode.MSGMoveHeartbeat {
		return nil
	}
	origin := modsession.WriteOriginFromContext(ctx)
	if origin.Module != "buddy-actions" || origin.SessionID == "" || (origin.Writer != "module" && origin.Writer != "lua") {
		return nil
	}
	g, before, ok := modcb.IncomingGroundStride(ctx)
	current := e.transport.scope
	if !ok || e.taxiBody.active() || e.transport.exhausted || current.GetSplineActive() || before.GetMotionRevision() == 0 {
		return nil
	}
	frame, ok := movementinfo.OwnFrame(payload, current.GetSelfGuid())
	if !ok {
		return nil
	}
	if _, valid := g.At(frame, 0); !valid {
		return nil
	}
	e.s.mu.RLock()
	reason, _ := e.s.poseProofLocked(modsession.WithSelfBodyInput(ctx), before, current)
	controlClear := e.s.bodyUpdates.stationaryControlClear(current)
	e.s.mu.RUnlock()
	if reason != "" || !controlClear {
		return nil
	}
	if run, exists := e.rates.current[opcode.SMSGForceRunSpeedChange]; exists && (run.revision > before.MotionRevision || run.rate != g.Speed) {
		return nil
	}
	return &g
}

type knockbackMotion struct {
	source         *modv1.WorldPacket
	launch         movementinfo.Info
	start          time.Time
	ackAt          time.Time
	receivedAt     time.Time
	lastScope      *modv1.TransportScope
	contact        *movementinfo.Info
	next           <-chan time.Time
	finished       bool
	firstFallFrame bool
	horizontalStop *time.Duration
	impact         *movementinfo.KnockbackImpact
	root           *knockbackRootControl
	rooted         bool
	lastAge        time.Duration
	landed         *modv1.WorldPacket
	// Recovery for a flight that can no longer land by itself.
	recoverAt   <-chan time.Time
	rootOrdered bool
}

// All fields are protected by the Session mutex. A new received order
// replaces the prior object even when the realm legitimately reuses counter 0.
type knockbackReports struct {
	order, ack, land  *modv1.WorldPacket
	contact           *movementinfo.Info
	horizontalStop    *uint32
	impact            *movementinfo.KnockbackImpact
	observedPlacement bool
}

func (s *Session) recordOwnPose(scope *modv1.TransportScope, wire []byte) {
	if len(wire) > 128 || scope == nil {
		return
	}
	if _, ok := movementinfo.OwnFrame(wire, scope.SelfGuid); !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.transportScopeSnapshot
	if !sameBodyScope(scope, cur) || scope.MotionRevision == 0 || scope.MotionRevision > cur.MotionRevision {
		return
	}
	if r := s.parsedOwnPose; r != nil && sameBodyScope(r.TransportScope, scope) && r.TransportScope.MotionRevision >= scope.MotionRevision {
		return
	}
	s.parsedOwnPose = &modv1.WorldPacket{TransportScope: cloneTransportScope(scope), Payload: append([]byte(nil), wire...)}
	if s.bodyUpdates.ratePending {
		s.bodyUpdates.signal()
	}
}

func (s *Session) readKnockback(p *modv1.WorldPacket, landing bool) *modv1.WorldPacket {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.motionReports(p)
	if r.order == nil || !proto.Equal(p, r.order) || s.state.Status != InWorld || s.state.Character.GUID != p.TransportScope.SelfGuid || !sameBodyScope(p.TransportScope, s.transportScopeSnapshot) {
		return nil
	}
	out := r.ack
	if landing {
		out = r.land
		if out == nil {
			return nil
		}
		reason, _ := s.bodyProofLocked(modsession.WithSelfBodyInput(context.Background()), out.TransportScope, s.transportScopeSnapshot)
		if reason != "" {
			return nil
		}
	}
	if out == nil {
		// A stalled-fall report has a landing and no ACK.
		return nil
	}
	return proto.Clone(out).(*modv1.WorldPacket)
}

func (s *Session) acceptKnockbackContact(order *modv1.WorldPacket, data []byte) {
	if len(data) > movementinfo.MaxMeasuredKnockbackContact || order.GetTransportScope() == nil {
		return
	}
	i, stop, impact, ok := movementinfo.ReadKnockbackMeasurement(data, order.TransportScope.SelfGuid)
	if !ok || i.Time == 0 || i.ExtraFlags != 0 || i.FallTime != 0 || !(i.Flags == 0 || i.BodyWaterEntry(false)) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.motionReports(order)
	if r.order == nil || !proto.Equal(r.order, order) || r.contact != nil || r.land != nil {
		return
	}
	r.contact = &i
	r.horizontalStop = stop
	r.impact = impact
	select {
	case s.knockbackReady <- struct{}{}:
	default:
	}
}

func (k *knockbackMotion) airborne(age time.Duration) movementinfo.Info {
	i := k.launch
	// Ordered world X and Y occupy the two historical jump direction words.
	flight := buddynav.KnockbackFlight{Start: buddynav.Point{X: i.X, Y: i.Y, Z: i.Z},
		Bearing: math.Atan2(float64(i.Jump.CosAngle), float64(i.Jump.SinAngle)),
		Speed:   float64(i.Jump.XYSpeed), Vertical: -float64(i.Jump.Velocity)}
	phaseAge := age
	if impact := k.impact; impact != nil && age >= time.Duration(impact.AtMs)*time.Millisecond {
		phaseAge -= time.Duration(impact.AtMs) * time.Millisecond
		flight = flight.Slide(*impact)
		i.Jump.XYSpeed = float32(flight.Speed)
		if flight.Speed > 0 {
			i.Jump.SinAngle, i.Jump.CosAngle = float32(math.Cos(flight.Bearing)), float32(math.Sin(flight.Bearing))
		}
		if impact.RestartFall {
			i.Jump.Velocity = 0
			i.Flags |= 0x2000 // FALLING_FAR
		}
	}
	point := flight.Point(phaseAge)
	i.FallTime = uint32((phaseAge + flight.FallAge).Milliseconds())
	if k.horizontalStop != nil && age >= *k.horizontalStop {
		clipped := flight.Point(*k.horizontalStop)
		point.X, point.Y = clipped.X, clipped.Y
		i.Jump.XYSpeed = 0
	}
	i.X, i.Y, i.Z = point.X, point.Y, point.Z
	return i
}

func (k *knockbackMotion) point(age time.Duration) buddynav.Point {
	i := k.airborne(age)
	return buddynav.Point{X: i.X, Y: i.Y, Z: i.Z}
}

func (e *engine) impulseOrigin(receivedAt time.Time) (movementinfo.Info, string) {
	ctx := modsession.WithSelfBodyInput(context.Background())
	current := e.transport.scope
	// Give the ordered World parser its existing bounded window to commit a
	// just-received CREATE/correction or classify intervening object updates.
	if current != nil && current.MotionRevision > 1 {
		before := cloneTransportScope(current)
		before.MotionRevision--
		e.s.waitBodyProof(ctx, before, current, time.Now().Add(bodyUpdateWait))
	}
	last := e.lastWrittenPose
	if !receivedAt.IsZero() && last.at.After(receivedAt) {
		// The reader had this order before the owner committed another move.
		return movementinfo.Info{}, "order_precedes_written_pose"
	}
	if e.rates.entered {
		return movementinfo.Info{}, "rate_ack_entered"
	}
	if e.rates.overflow {
		return movementinfo.Info{}, "rate_queue_overflow"
	}
	if k := e.impulse; k != nil && k.root == nil && e.knockbackLandingCurrent(k) && e.s.protocolKnockbackPoseCurrent(ctx, k.lastScope, current) {
		// A known mode ACK can preserve this original physical endpoint for
		// another server impulse. Its old timestamp and gameplay proof remain.
		i, _ := movementinfo.OwnFrame(k.landed.Payload, current.SelfGuid)
		i.Flags &^= 0x800
		if k.rooted {
			i.Flags |= 0x800
		}
		return i, ""
	}
	if k := e.impulse; k != nil && !k.finished && !k.firstFallFrame && e.s.protocolPoseRefusal(ctx, k.lastScope, current) == "" {
		if k.contact == nil {
			return movementinfo.Info{}, "prior_impulse_contact_unavailable"
		}
		if receivedAt.IsZero() || receivedAt.Before(k.ackAt) {
			return movementinfo.Info{}, "prior_impulse_order_time_unproven"
		}
		age := receivedAt.Sub(k.start)
		if age < 0 || age >= time.Duration(k.contact.Time)*time.Millisecond {
			return movementinfo.Info{}, "outside_prior_impulse_interval"
		}
		q := k.point(age)
		i := k.launch
		i.Flags &^= 0x800
		if k.rooted {
			i.Flags |= 0x800
		}
		i.X, i.Y, i.Z = q.X, q.Y, q.Z
		return i, ""
	}
	e.s.mu.RLock()
	raw := e.s.parsedOwnPose
	e.s.mu.RUnlock()
	poseRefusal := func(p *modv1.WorldPacket) string {
		if p == nil {
			return "absent"
		}
		return e.s.protocolPoseRefusal(ctx, p.TransportScope, current)
	}
	source := last.packet
	writtenReason := poseRefusal(source)
	if writtenReason != "" {
		source = nil
	}
	receivedReason := poseRefusal(raw)
	if receivedReason == "" && (source == nil || raw.TransportScope.MotionRevision > source.TransportScope.MotionRevision) {
		source = raw
	}
	// A written UNROOT (or other mode) ACK is the realm's current body
	// (HandleMoveRootAck -> ProcessMovementInfo). Without it a knockback that
	// follows an unroot before any other movement has no proven origin.
	mode := e.rates.modePose
	modeReason := poseRefusal(mode)
	if modeReason == "" && (source == nil || mode.TransportScope.MotionRevision > source.TransportScope.MotionRevision) {
		source = mode
	}
	if source == nil {
		return movementinfo.Info{}, "origin_unproven written=" + writtenReason + " received=" + receivedReason
	}
	i, ok := movementinfo.OwnFrame(source.Payload, current.GetSelfGuid())
	if source == mode {
		i, ok = modePoseFrame(source, current.GetSelfGuid())
	}
	if !ok {
		return movementinfo.Info{}, "own_frame_invalid"
	}
	if i.ExtraFlags != 0 {
		return movementinfo.Info{}, "extra_movement_flags"
	}
	// ROOT is a nonspatial mode on this proven source. A new server impulse
	// preserves it; this allowance does not qualify voluntary gameplay input.
	const stationary = uint32(0x100|0x800) | movementinfo.SwimmingFlag
	if i.Flags & ^stationary == 0 {
		return i, ""
	}
	if g := last.groundStride; g != nil && source == last.packet {
		if receivedAt.IsZero() || last.at.Before(e.s.started) ||
			uint32(last.at.Sub(e.s.started)/time.Millisecond)-i.Time > uint32(knockbackGroundSampleAge/time.Millisecond) {
			return movementinfo.Info{}, "ground_stride_write_clock_unproven"
		}
		if run, known := e.rates.current[opcode.SMSGForceRunSpeedChange]; known && (run.revision > source.TransportScope.MotionRevision || run.rate != g.Speed) {
			return movementinfo.Info{}, "ground_stride_run_rate_changed"
		}
		if at, ok := g.At(i, receivedAt.Sub(last.at)); ok {
			return at, ""
		}
		return movementinfo.Info{}, "order_outside_measured_ground_stride"
	}
	if source != last.packet || !last.actionsHeartbeat {
		return movementinfo.Info{}, "moving_origin_requires_written_actions_heartbeat"
	}
	if i.Flags != 1 || i.FallTime != 0 {
		return movementinfo.Info{}, "unsupported_moving_heartbeat"
	}
	if receivedAt.IsZero() || last.at.Before(e.s.started) || receivedAt.Sub(last.at) > knockbackGroundSampleAge {
		return movementinfo.Info{}, "moving_heartbeat_outside_read_window"
	}
	// Use both clocks at receipt. A delayed callback can put an old sample
	// on the socket just before the order. Unsigned subtraction retains wrap
	// and rejects future client times. The launch uses the wire XYZ unchanged.
	writeClock := uint32(last.at.Sub(e.s.started) / time.Millisecond)
	orderClock := uint32(receivedAt.Sub(e.s.started) / time.Millisecond)
	maxAge := uint32(knockbackGroundSampleAge.Milliseconds())
	if writeClock-i.Time > maxAge || orderClock-i.Time > maxAge {
		return movementinfo.Info{}, "moving_heartbeat_outside_wire_clock_window"
	}
	return i, ""
}

// Unit::KnockbackFrom / WorldSession::HandleMoveKnockBackAck use the supplied
// order counter and full MovementInfo, with the launch velocity signed down.
func (e *engine) knockbackOrder(body []byte, receivedAt time.Time) error {
	k, err := movementinfo.DecodeKnockback(body)
	var origin movementinfo.Info
	var reason string
	switch {
	case err != nil:
		reason = "invalid_order"
	case !e.scopedWriteAvailable(context.Background()):
		reason = "scoped_write_unavailable"
	case k.Mover != e.s.state.Character.GUID:
		reason = "mover_mismatch"
	default:
		origin, reason = e.impulseOrigin(receivedAt)
	}
	e.observeTransportScope(opcode.SMSGMoveKnockBack, body)
	e.impulse, e.pendingPlacement = nil, nil
	e.movement.info = nil
	e.s.mu.Lock()
	e.s.knockbackReports = knockbackReports{}
	e.s.mu.Unlock()
	if reason == "" && e.transport.reserveBodySource(e.transport.scope) != nil {
		reason = "body_source_reservation_refused"
	}
	if reason != "" {
		// One bounded diagnostic per refused order. No packet or body data.
		e.s.logger.Debug("knockback ACK withheld", "reason", reason)
		return nil
	}
	start := time.Now()
	launch := k.Launch(origin, e.timestamp())
	ack := k.Acknowledgement(launch)
	if err := e.write(opcode.CMSGMoveKnockBackAck, ack); err != nil {
		return err
	}
	scope := e.transport.snapshot()
	order := &modv1.WorldPacket{Opcode: opcode.SMSGMoveKnockBack, Payload: append([]byte(nil), body...), TransportScope: scope}
	e.impulse = &knockbackMotion{source: order, launch: launch, start: start, ackAt: e.bodyWrittenAt, receivedAt: receivedAt, lastScope: scope, rooted: launch.Flags&0x800 != 0, rootOrdered: launch.Flags&0x800 != 0}
	e.armKnockbackRecovery(e.impulse)
	e.s.mu.Lock()
	e.s.knockbackReports = knockbackReports{order: order, ack: &modv1.WorldPacket{Opcode: opcode.CMSGMoveKnockBackAck, Payload: ack, TransportScope: scope}}
	e.s.mu.Unlock()
	return nil
}

func (e *engine) startKnockbackPlan() {
	k := e.impulse
	if e.pendingPlacement != nil {
		k = e.pendingPlacement
	}
	if k == nil || k.finished || k.contact != nil {
		return
	}
	e.s.mu.RLock()
	r := *e.s.motionReports(k.source)
	e.s.mu.RUnlock()
	if r.order != k.source || r.contact == nil || k == e.pendingPlacement && !r.observedPlacement {
		return
	}
	i := r.contact
	age := time.Duration(i.Time) * time.Millisecond
	candidate := *k
	if impact := r.impact; impact != nil {
		at := time.Duration(impact.AtMs) * time.Millisecond
		j := k.launch.Jump
		intoWall := float64(j.SinAngle)*float64(impact.NormalX) + float64(j.CosAngle)*float64(impact.NormalY)
		if k.source.Opcode != opcode.SMSGMoveKnockBack || j.XYSpeed <= 0 || intoWall >= 0 || at >= age ||
			impact.RestartFall && -float64(j.Velocity) < buddynav.BodyGravity*at.Seconds() {
			return
		}
		candidate.impact = impact
	}
	if r.horizontalStop != nil {
		at := time.Duration(*r.horizontalStop) * time.Millisecond
		if k.launch.Jump.XYSpeed <= 0 || at >= age {
			return
		}
		candidate.horizontalStop = &at
	}
	q := candidate.point(age)
	inRange := buddynav.BodyFlightInRange(age, float64(k.launch.Jump.XYSpeed), -float64(k.launch.Jump.Velocity))
	if candidate.horizontalStop != nil {
		inRange = buddynav.BodyFlightInRange(age, 0, -float64(k.launch.Jump.Velocity)) && buddynav.BodyFlightInRange(*candidate.horizontalStop, float64(k.launch.Jump.XYSpeed), -float64(k.launch.Jump.Velocity))
	}
	// The module rounded first contact up to the next millisecond. Accept
	// the measured surface within that physical chord and the floor tolerance.
	tolerance := .06 + (.001 * math.Hypot(float64(k.launch.Jump.XYSpeed), math.Max(61, math.Abs(float64(k.launch.Jump.Velocity)))))
	if k.launch.Orientation != i.Orientation || !inRange ||
		math.Hypot(math.Hypot(float64(i.X-q.X), float64(i.Y-q.Y)), float64(i.Z-q.Z)) > tolerance {
		return
	}
	if k == e.pendingPlacement {
		e.pendingPlacement = nil
		if i.X != k.launch.X || i.Y != k.launch.Y || i.Z >= k.launch.Z || !e.placementBodyAvailable(k) || !e.s.protocolKnockbackPoseCurrent(modsession.WithSelfBodyInput(context.Background()), k.lastScope, e.transport.scope) {
			return
		}
		e.impulse = k
	}
	k.contact = i
	k.horizontalStop = candidate.horizontalStop
	k.impact = candidate.impact
	k.next = time.After(0)
	if k == e.impulse {
		e.armKnockbackRecovery(k)
	}
}

func (e *engine) advanceKnockback() error {
	k := e.impulse
	if k == nil || k.finished || k.contact == nil {
		return nil
	}
	k.next = nil
	if k.root != nil {
		if err := e.writeKnockbackRoot(k); err != nil {
			return err
		}
		if k.root != nil { // An unknown or changed control order is never replayed.
			return nil
		}
	}
	age := time.Since(k.start).Truncate(time.Millisecond)
	age = max(age, k.lastAge)
	end := time.Duration(k.contact.Time) * time.Millisecond
	if k.firstFallFrame {
		// A near-teleport ACK has no airborne MovementInfo. Start the clock
		// at the first physical falling frame even if geometry arrived late.
		k.launch.Time, age = e.timestamp(), 0
	}
	i := k.airborne(min(age, end))
	op := uint32(opcode.MSGMoveHeartbeat)
	final := age >= end
	if final {
		fallAge := i.FallTime
		i = *k.contact
		age = end
		op = opcode.MSGMoveFallLand
		// The realm's HandleFall consumes elapsed milliseconds even though the
		// terminal frame no longer carries FALLING or its optional jump fields.
		i.FallTime = fallAge
		if i.PitchPresent {
			i.FallTime = 0
			op = opcode.MSGMoveStartSwim
		}
	}
	i.Time = k.launch.Time + uint32(age.Milliseconds())
	i.Flags &^= 0x800
	if k.rooted {
		i.Flags &^= 0x1ff
		i.Flags |= 0x800
	}
	wire, err := movementinfo.MoverFrame(k.source.TransportScope.SelfGuid, i)
	if err != nil {
		return err
	}
	ctx := context.WithValue(modsession.WithSelfBodyInput(context.Background()), knockbackFrameKey{}, k)
	_, _, err = e.writeContext(ctx, op, wire, k.lastScope)
	if err != nil {
		k.finished = true
		if modcb.PacketWasNotDispatched(err) {
			return nil
		}
		return err
	}
	if k.firstFallFrame {
		k.firstFallFrame = false
		k.start = e.bodyWrittenAt
	}
	k.lastScope = e.transport.snapshot()
	k.lastAge = age
	if final {
		k.finished = true
		e.s.mu.Lock()
		if r := e.s.motionReports(k.source); r.order == k.source {
			r.land = &modv1.WorldPacket{Opcode: op, Payload: wire, TransportScope: k.lastScope}
			k.landed = r.land
		}
		e.s.mu.Unlock()
	} else {
		next := min(age+100*time.Millisecond, end)
		if k.horizontalStop != nil && age < *k.horizontalStop {
			next = min(next, *k.horizontalStop)
		}
		if k.impact != nil {
			at := time.Duration(k.impact.AtMs) * time.Millisecond
			if age < at {
				next = min(next, at)
			}
		}
		k.next = time.After(max(0, time.Until(k.start.Add(next))))
	}
	return nil
}

// Only the owner's current acknowledged, fully measured impulse calls this
// proof. It does not authorize voluntary input or revive a previous action.
func (s *Session) protocolKnockbackPoseCurrent(ctx context.Context, before, current *modv1.TransportScope) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	reason, _ := s.poseProofLocked(ctx, before, current)
	if reason == "" {
		return true
	}
	if reason != modcb.BodyUpdatePosture && reason != unobservedBodyUpdate {
		return false
	}
	return s.bodyUpdates.impulseCoverage.covers(before, current)
}
