package world

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddyidentity"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/partystats"
	"google.golang.org/protobuf/proto"
)

// This is transport-owner state, not a trajectory cache or completion timer.
// General barriers are deliberately conservative; only World can qualify its
// complete parser's current spline against the separately retained source.
type transportScopeState struct {
	creatureQueries                    map[uint32]struct{} // unresolved creature template reads in this physical visit
	meleeStart                         modsession.MeleeStart
	guildSetup                         modcb.GuildSetupReads
	taxiMenu                           naturalTaxiMenu
	uncertainTaxiMotion                *modv1.TransportScope
	summon                             pendingSummon
	selectionAttempted, selectionKnown bool
	selectedGUID                       uint64
	scope                              *modv1.TransportScope
	visit                              uint64
	attemptedVisit, attemptedID        uint64
	exhausted                          bool
	lastHeader                         [32]byte
	lastHeaderKnown                    bool
	lastHeaderVisit                    uint64
	currentHeader                      [32]byte
	currentHeaderKnown                 bool
	consumed                           map[[32]byte]struct{}
	consumedVisit                      uint64
	transfer                           worldTransferState
	completionAttempt                  *modv1.TransportScope
	completionReport                   *modv1.TransportScope
	areaTriggerAttempts                map[areaTriggerAttempt]struct{}
}

func newTransportScope(self uint64) (*modv1.TransportScope, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return &modv1.TransportScope{ConnectionId: hex.EncodeToString(nonce[:]), SelfGuid: self}, nil
}

func (t *transportScopeState) snapshot() *modv1.TransportScope {
	return cloneTransportScope(t.scope)
}

func cloneTransportScope(scope *modv1.TransportScope) *modv1.TransportScope {
	if scope == nil {
		return nil
	}
	return proto.Clone(scope).(*modv1.TransportScope)
}

func (t *transportScopeState) advance(revision *uint64) bool {
	if t.exhausted || *revision == math.MaxUint64 {
		t.exhausted = true
		t.scope.VisitBound, t.scope.SplineActive = false, false
		t.scope.VisitRevision = 0
		return false
	}
	(*revision)++
	return true
}

func (t *transportScopeState) clearSpline() {
	t.scope.SplineActive, t.scope.SplineIdKnown = false, false
	t.scope.SplineId, t.scope.SplineSourceOpcode = 0, 0
	t.scope.SplineSourceRevision = 0
	t.currentHeaderKnown = false
}

func (t *transportScopeState) boundary() {
	t.creatureQueries = nil
	t.meleeStart = modsession.MeleeStart{}
	t.summon.caster = 0
	t.selectionAttempted = false
	t.scope.VisitBound, t.scope.VisitRevision = false, 0
	t.clearSpline()
	t.advance(&t.scope.SplineRevision)
}

// These packet families can carry or invalidate own movement, including modes
// the core does not understand. Updates are not decoded twice: their barrier
// reaches World, whose whole-packet parser must prove the source still current.
func transportMotionBarrier(op uint32) bool {
	switch op {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld, opcode.SMSGTransferPending,
		opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject, opcode.SMSGDestroyObject, opcode.SMSGCompressedMoves,
		opcode.SMSGClientControlUpdate, opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport,
		opcode.SMSGFlightSplineSync:
		return true
	}
	name := opcode.WorldName(op)
	return strings.HasPrefix(name, "MSG_MOVE_") || strings.HasPrefix(name, "SMSG_MOVE_") ||
		strings.HasPrefix(name, "SMSG_FORCE_") || strings.HasPrefix(name, "SMSG_SPLINE_")
}

// Filter only GUID prefixes already established by the existing World/core
// decoders. Unknown layouts still impose a conservative barrier.
func transportClearlyForeign(op uint16, body []byte, self uint64) bool {
	if class, mover, complete := controlBroadcast(op, body); class != "" {
		return complete && self != 0 && mover != self
	}
	if op == opcode.SMSGDestroyObject {
		if len(body) < 8 {
			return false
		}
		c := teleportCursor{body: body}
		low, high := c.u32(), c.u32()
		guid := uint64(low) | uint64(high)<<32
		return guid != 0 && guid != self
	}
	if order, known := movementinfo.ReadWaterWalkOrder(uint32(op), body); known {
		return order.GUID != self
	}
	if order, known := movementinfo.ReadCanFlyOrder(uint32(op), body); known {
		return order.GUID != self
	}
	switch op {
	case opcode.MSGMoveTimeSkipped, opcode.SMSGMoveSetCollisionHgt, opcode.MSGMoveSetCollisionHgt:
		mover, known := measuredMover(op, body)
		return known && self != 0 && mover != self
	case opcode.SMSGSplineMoveRoot, opcode.SMSGSplineMoveUnroot,
		opcode.SMSGSplineMoveFeatherFall, opcode.SMSGSplineMoveNormalFall,
		opcode.SMSGSplineMoveSetHover, opcode.SMSGSplineMoveUnsetHover,
		opcode.SMSGSplineMoveWaterWalk, opcode.SMSGSplineMoveLandWalk,
		opcode.SMSGSplineMoveStartSwim, opcode.SMSGSplineMoveStopSwim,
		opcode.SMSGSplineMoveSetRunMode, opcode.SMSGSplineMoveSetWalkMode,
		opcode.SMSGSplineMoveSetFlying, opcode.SMSGSplineMoveUnsetFlying,
		opcode.SMSGSplineMoveGravityDisable, opcode.SMSGSplineMoveGravityEnable:
		guid, n := movementinfo.CanonicalMover(body)
		return guid != 0 && guid != self && n == len(body)
	case opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport, opcode.SMSGClientControlUpdate,
		opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot,
		opcode.SMSGMoveKnockBack, opcode.MSGMoveKnockBack, opcode.MSGMoveTeleportAck,
		opcode.MSGMoveStartForward, opcode.MSGMoveStartBackward, opcode.MSGMoveStop,
		opcode.MSGMoveStartStrafeLeft, opcode.MSGMoveStartStrafeRight, opcode.MSGMoveStopStrafe,
		opcode.MSGMoveJump, opcode.MSGMoveStartTurnLeft, opcode.MSGMoveStartTurnRight, opcode.MSGMoveStopTurn,
		opcode.MSGMoveStartPitchUp, opcode.MSGMoveStartPitchDown, opcode.MSGMoveStopPitch,
		opcode.MSGMoveSetRunMode, opcode.MSGMoveSetWalkMode, opcode.MSGMoveTeleport,
		opcode.MSGMoveFallLand, opcode.MSGMoveStartSwim, opcode.MSGMoveStopSwim,
		opcode.MSGMoveSetFacing, opcode.MSGMoveSetPitch, opcode.MSGMoveHeartbeat,
		opcode.MSGMoveStartAscend, opcode.MSGMoveStopAscend, opcode.MSGMoveStartDescend:
		c := teleportCursor{body: body}
		guid := c.guid()
		return !c.bad && guid != 0 && guid != self
	}
	if _, ok := movementinfo.RateFamilyFor(uint32(op)); ok {
		m, valid := movementinfo.ReadMovementRate(uint32(op), body)
		return valid && m.GUID != self
	}
	return false
}

func scopeWorldEntry(body []byte) (uint32, bool) {
	c := teleportCursor{body: body}
	mapID := c.u32()
	for n := 0; n < 4; n++ {
		f := math.Float32frombits(c.u32())
		// Match World's existing visit acceptance, without changing the stricter
		// coordinate predicate used by the legacy teleport ACK implementation.
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) || math.Abs(float64(f)) >= 1e6 {
			return 0, false
		}
	}
	return mapID, c.complete()
}

func (t *transportScopeState) observe(op uint16, body []byte) {
	if op == opcode.SMSGCreatureQueryResponse && len(t.creatureQueries) != 0 {
		t.observeCreatureQueryReply(body)
	}
	t.guildSetup.Observe(uint32(op), body)
	t.observeMeleeStart(op, body)
	if op == opcode.SMSGSummonRequest || op == opcode.SMSGSummonCancel {
		t.observeSummon(op, body)
		return
	}
	// Ordinary forward input can stand the player up. A different or
	// incomplete stand state can invalidate an in-flight normal body frame.
	if op == opcode.SMSGStandstateUpdate && t.scope != nil {
		if len(body) != 1 || body[0] != 0 {
			t.advance(&t.scope.MotionRevision)
		}
		return
	}
	t.observeTransferBefore(op, body)
	if t.scope == nil || !transportMotionBarrier(uint32(op)) || transportClearlyForeign(op, body, t.scope.SelfGuid) {
		return
	}
	defer t.observeTransferAfter(op, body)
	if !t.advance(&t.scope.MotionRevision) {
		return
	}
	switch op {
	case opcode.SMSGTransferPending:
		// Even a malformed potential transfer cannot authorize the old map.
		t.boundary()
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld:
		t.boundary()
		mapID, valid := scopeWorldEntry(body)
		if !valid || !t.advance(&t.visit) || t.exhausted {
			return
		}
		t.scope.VisitBound, t.scope.VisitRevision, t.scope.MapId = true, t.visit, mapID
		t.consumed, t.consumedVisit = nil, t.visit
		t.lastHeaderKnown = false
	case opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport:
		t.observeSplineHeader(op, body)
	}
}

// Only this small standalone header is decoded here. World independently
// validates the complete packet before it can present the matching source.
func (t *transportScopeState) observeSplineHeader(op uint16, body []byte) {
	c := teleportCursor{body: body}
	mover := c.guid()
	if !c.bad && mover != 0 && mover != t.scope.SelfGuid {
		return
	}
	t.clearSpline()
	t.scope.SplineSourceOpcode, t.scope.SplineSourceRevision = uint32(op), t.scope.MotionRevision
	if op == opcode.SMSGMonsterMoveTransport {
		c.guid()
		c.take(1) // signed seat belongs to the complete World observation
	}
	toggle := c.take(1)
	for n := 0; n < 3; n++ {
		f := math.Float32frombits(c.u32())
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) || math.Abs(float64(f)) >= 1e6 {
			c.bad = true
		}
	}
	id := c.u32()
	kind := c.take(1)
	if c.bad || len(toggle) != 1 || toggle[0] > 1 || len(kind) != 1 || kind[0] > 4 {
		return
	}
	if mover != t.scope.SelfGuid {
		return
	}
	digest := transportSplineDigest(op, body)
	if !t.lastHeaderKnown || t.lastHeaderVisit != t.scope.VisitRevision || digest != t.lastHeader {
		if !t.advance(&t.scope.SplineRevision) {
			return
		}
		t.lastHeader, t.lastHeaderKnown, t.lastHeaderVisit = digest, true, t.scope.VisitRevision
	}
	t.currentHeader, t.currentHeaderKnown = digest, true
	t.scope.SplineIdKnown, t.scope.SplineId = true, id
	t.scope.SplineActive = t.scope.VisitBound && kind[0] != 1
}

func transportSplineDigest(op uint16, body []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{byte(op), byte(op >> 8)})
	h.Write(body)
	var digest [32]byte
	h.Sum(digest[:0])
	return digest
}

func (t *transportScopeState) sent(op uint32) {
	if op == opcode.CMSGMoveSplineDone {
		// Its attempt is already consumed. Reporting completion is neither a
		// new motion source nor an observation that the server actually arrived.
		if sameTransferSource(t.completionAttempt, t.scope) {
			t.completionReport = transferSource(t.completionAttempt)
		}
		return
	}
	if t.scope == nil || !outboundTransportMotion(op) {
		return
	}
	t.advance(&t.scope.MotionRevision)
	// Keep the latest observed header as history; a local control/movement
	// write cannot prove that this header still authorizes completion.
	t.scope.SplineActive = false
	if op != opcode.MSGMoveWorldportAck {
		t.supersedePendingTransfer("outbound_motion_superseded_transfer")
	}
}

func outboundTransportMotion(op uint32) bool {
	if op == opcode.CMSGMoveWaterWalkAck {
		return true
	}
	switch op {
	case opcode.CMSGSetActiveMover, opcode.CMSGSetVehicleRecIDAck, opcode.CMSGDismissControlledVehicle,
		opcode.CMSGRequestVehicleExit, opcode.CMSGRequestVehiclePrevSeat, opcode.CMSGRequestVehicleNextSeat,
		opcode.CMSGRequestVehicleSwitchSeat, opcode.CMSGChangeSeatsOnControlledVehicle, opcode.CMSGPlayerVehicleEnter,
		opcode.CMSGActivatetaxi, opcode.CMSGActivatetaxiexpress:
		return true
	}
	name := opcode.WorldName(op)
	return transportMotionBarrier(op) || strings.HasPrefix(name, "CMSG_MOVE_") || strings.HasPrefix(name, "CMSG_FORCE_")
}

// reserve is called only on the owner loop, immediately before transport.
// Its attempt key is independent of the general barrier: fetching a fresh
// scope after the write can never make the same spline replayable.
func (t *transportScopeState) reserve(op uint32, payload []byte, requested *modv1.TransportScope) error {
	if requested.GetExpectedSelectionGuid() != 0 {
		wanted := requested.ExpectedSelectionGuid
		if op != opcode.CMSGMessagechat || wanted>>48 != 0 || t.exhausted || !sameTransferVisit(t.scope, requested) ||
			!t.selectionAttempted || !t.selectionKnown || t.selectedGUID != wanted {
			return modcb.PacketNotDispatchedError("the selected player command input changed")
		}
		return nil
	}
	if op == opcode.CMSGSummonResponse {
		return t.reserveSummonResponse(payload, requested)
	}
	if requested != nil {
		switch op {
		case opcode.CMSGGuildInfo, opcode.CMSGGuildQuery, opcode.CMSGGuildRoster, opcode.MSGGuildPermissions,
			opcode.CMSGGuildBankerActivate, opcode.CMSGGuildRank, opcode.CMSGGuildBankBuyTab:
			if t.exhausted || !sameTransferVisit(t.scope, requested) {
				return modcb.PacketNotDispatchedError("the selected guild operation's body or visit changed")
			}
			return nil
		}
	}
	if requested != nil && op == opcode.CMSGAttackstop {
		// A self STOP has no target bytes. Keep its body/visit proof through
		// the final read drain even when another motion revision intervenes.
		if len(payload) != 0 || t.exhausted || !sameTransferVisit(t.scope, requested) {
			return modcb.PacketNotDispatchedError("the selected melee withdrawal's body or visit changed")
		}
		return nil
	}
	if requested != nil && (op == opcode.CMSGUseItem || op == opcode.CMSGSocketGems) {
		// Item ownership and its selected target are checked by the caller and realm.
		// The socket owns the final connection/body/visit boundary.
		if t.exhausted || !sameTransferVisit(t.scope, requested) {
			return modcb.PacketNotDispatchedError("the selected item-use visit changed")
		}
		return nil
	}
	if requested != nil && (op == opcode.CMSGPetAction || op == opcode.CMSGPetSpellAutocast) {
		// A pet-bar press: command, reaction, spell or autocast toggle. It
		// carries no body motion; the module checked the pet and the realm
		// decides the press. The socket owns the final visit boundary.
		if t.exhausted || !sameTransferVisit(t.scope, requested) {
			return modcb.PacketNotDispatchedError("the pet owner's visit changed")
		}
		return nil
	}
	if requested != nil && (op == opcode.CMSGMessagechat || op == opcode.MSGRaidTargetUpdate) {
		// A Lua party signal: one PARTY addon message or one raid mark. It
		// carries no body motion; the module checked its group and target, and
		// the socket owns the final connection/body/visit boundary.
		if t.exhausted || !sameTransferVisit(t.scope, requested) {
			return modcb.PacketNotDispatchedError("the signalling character's visit changed")
		}
		return nil
	}
	if requested != nil && (op == opcode.CMSGSetSelection || op == opcode.CMSGGameobjUse) {
		if t.exhausted || !sameTransferVisit(t.scope, requested) {
			return modcb.PacketNotDispatchedError("the selected character visit changed")
		}
		if wanted := requested.MeetingStoneTargetGuid; wanted != 0 && (op != opcode.CMSGGameobjUse ||
			t.selectionAttempted && (!t.selectionKnown || t.selectedGUID != wanted)) {
			return modcb.PacketNotDispatchedError("a newer or uncertain UI selection prevents this meeting-stone use")
		}
		if op == opcode.CMSGGameobjUse {
			return nil
		}
	}
	if op == opcode.CMSGSetSelection {
		t.selectionAttempted, t.selectionKnown = true, false
		return nil
	}
	if op == opcode.MSGMoveStop && requested != nil {
		return t.reserveMovementStop(payload, requested, nil, false, false)
	}
	if requested != nil && bodyMovementScopeOpcode(op) {
		return t.reserveBodyMovement(op, payload, requested, false)
	}
	if op == opcode.CMSGAreatrigger && requested != nil {
		return t.reserveAreaTrigger(payload, requested)
	}
	if op != opcode.CMSGMoveSplineDone {
		if requested != nil {
			return modcb.PacketNotDispatchedError("transport scope is only supported for spline completion, area triggers or normal body movement")
		}
		return nil
	}
	current := t.scope
	if requested == nil || current == nil || t.exhausted || current.ConnectionId == "" || current.SelfGuid == 0 ||
		!current.VisitBound || current.VisitRevision == 0 || !current.SplineActive || !current.SplineIdKnown || current.SplineRevision == 0 ||
		current.SplineSourceRevision == 0 || !t.currentHeaderKnown || !proto.Equal(requested, current) {
		return modcb.PacketNotDispatchedError("spline completion transport scope is absent or no longer current")
	}
	if t.attemptedVisit == current.VisitRevision && t.attemptedID == current.SplineRevision {
		return modcb.PacketNotDispatchedError("this spline already has a completion attempt")
	}
	if t.consumedVisit != current.VisitRevision {
		t.consumed, t.consumedVisit = nil, current.VisitRevision
	}
	if _, consumed := t.consumed[t.currentHeader]; consumed {
		return modcb.PacketNotDispatchedError("this exact spline source already has a completion attempt")
	}
	c := teleportCursor{body: payload}
	if c.guid() != current.SelfGuid || c.bad {
		return modcb.PacketNotDispatchedError("spline completion mover does not match this body")
	}
	info, consumed, err := movementinfo.DecodePrefix(payload[c.offset:])
	if err != nil || !info.AllFinite() {
		return modcb.PacketNotDispatchedError("spline completion MovementInfo is incomplete or nonfinite")
	}
	c.offset += consumed
	id := c.u32()
	if !c.complete() || id != current.SplineId {
		return modcb.PacketNotDispatchedError("spline completion counter or packet boundary does not match")
	}
	t.attemptedVisit, t.attemptedID = current.VisitRevision, current.SplineRevision
	if t.consumed == nil {
		t.consumed = make(map[[32]byte]struct{})
	}
	t.consumed[t.currentHeader] = struct{}{}
	t.completionAttempt = transferSource(current)
	return nil
}

// TransportScope is an immutable snapshot of facts accepted by the owner loop.
// Reading it does not reserve an attempt or grant permission to invent an ACK.
func (s *Session) TransportScope() *modv1.TransportScope {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.transportScopeSnapshot == nil {
		return nil
	}
	out := proto.Clone(s.transportScopeSnapshot).(*modv1.TransportScope)
	if s.state.Status == Closed || s.state.Status == Failed || s.state.Status == LoggingOut {
		out.VisitBound, out.SplineActive = false, false
	}
	return out
}

func (e *engine) publishTransportScope() {
	if e.s == nil {
		return
	}
	e.s.mu.Lock()
	if e.s.transportScopeSnapshot.GetMotionRevision() != e.transport.scope.GetMotionRevision() {
		e.s.bodyUpdates.signal()
	}
	e.s.transportScopeSnapshot = e.transport.snapshot()
	// A released latch no longer fences gameplay; its order stays queued.
	e.s.bodyUpdates.ratePending = len(e.rates.pending) != 0 && !e.latches.rate.released
	e.s.bodyUpdates.canFlyPending = len(e.canFly.pending) != 0 && !e.latches.canFly.released
	e.s.bodyUpdates.waterWalkPending = len(e.waterWalk.pending) != 0 && !e.latches.waterWalk.released
	report := e.publishedOwnMovementReport()
	if e.s.ownMovementReportSnapshot != report {
		e.s.bodyUpdates.ownHarmless, e.s.bodyUpdates.lastObject, e.s.bodyUpdates.settledChannel = 0, 0, 0
		e.s.bodyUpdates.settledStun, e.s.bodyUpdates.rootPosition, e.s.bodyUpdates.rootPositionRevision, e.s.bodyUpdates.settledPosture = 0, 0, 0, 0
		e.s.bodyUpdates.settledWaterWalk = 0
	}
	e.s.ownMovementReportSnapshot = report
	e.s.ownMovementAttemptSnapshot = e.ownMovementAttempt
	e.s.mu.Unlock()
}

func (e *engine) observeTransportScope(op uint16, body []byte) {
	if e.s == nil {
		return
	}
	before := e.transport.scope.GetMotionRevision()
	// A keyed standalone packet can supersede a freshly selected follow
	// destination even though it cannot change the controlled player's body.
	// Use the same companion identity that the production World module selects.
	self := e.transport.scope.GetSelfGuid()
	ownerChange := self != 0 && transportClearlyForeign(op, body, self) && !transportClearlyForeign(op, body, buddyidentity.CompanionOwnerGUID)
	partyChange := op == opcode.SMSGGroupDestroyed || op == opcode.SMSGGroupList || op == opcode.SMSGGroupUninvite
	if op == opcode.SMSGPartyMemberStats || op == opcode.SMSGPartyMemberStatsFull {
		member, complete := partystats.Decode(uint32(op), body)
		partyChange = (member.GUID == buddyidentity.CompanionOwnerGUID || member.GUID == 0 && !complete) && (!complete || member.LocationUpdate())
	}
	ownerChange = ownerChange || self != 0 && self != buddyidentity.CompanionOwnerGUID && partyChange
	order, capKnown := movementinfo.ReadCanFlyOrder(uint32(op), body)
	noopClear := capKnown && !order.Enable && order.GUID == self && e.canFly.accepted(order)
	waterOrder, waterKnown := movementinfo.ReadWaterWalkOrder(uint32(op), body)
	waterNoop := waterKnown && waterOrder.GUID == self && e.waterWalk.accepted(waterOrder) && !e.waterWalk.receiving
	if capKnown {
		ownerChange = false
	}
	if !noopClear && !waterNoop {
		e.transport.observe(op, body)
	}
	if k := e.impulse; k != nil && k.lastScope != nil && !sameTransferVisit(k.lastScope, e.transport.scope) {
		// The old physical visit is gone, not landed. Retain its actual ACK and
		// absence of a landing; it cannot own a later body's protocol or input.
		k.finished, k.next = true, nil
	}
	e.canFly.enterVisit(e.transport.scope)
	e.waterWalk.enterVisit(e.transport.scope)
	e.rates.enterVisit(e.transport.scope)
	rateOrderKnown := false
	if order, valid := readMovementOrder(op, body); valid && order.GUID == self && e.transport.scope.GetVisitBound() {
		rateOrderKnown = e.rates.receive(order, e.transport.scope.MotionRevision)
	}
	e.taxiBody.observe(op, body)
	if ownerChange {
		e.transport.advance(&e.transport.scope.MotionRevision)
	}
	objectUpdate := op == opcode.SMSGUpdateObject || op == opcode.SMSGCompressedUpdateObject
	e.s.observeRouteHullPacket(op, body, e.transport.scope)
	if objectUpdate {
		e.s.mu.Lock()
		e.s.bodyUpdates.pending = e.transport.scope.GetMotionRevision()
		e.s.mu.Unlock()
	}
	e.publishTransportScope()
	if e.transport.scope.GetMotionRevision() != before && !objectUpdate {
		reason := "own_motion_or_control"
		var positions []movementinfo.FollowPosition
		if ownerChange {
			reason = modcb.BodyUpdateOwnerMovement
			if op == opcode.SMSGDestroyObject || partyChange {
				reason = modcb.BodyUpdateOwnerLifecycle
			} else if movementinfo.OrdinaryFollowMovement(uint32(op)) {
				if i, complete := movementinfo.OwnFrame(body, buddyidentity.CompanionOwnerGUID); complete {
					if p, ordinary := i.FollowPosition(); ordinary {
						reason, positions = modcb.BodyUpdateOwnerTravel, []movementinfo.FollowPosition{p}
					}
				}
			}
		} else if waterKnown && waterOrder.GUID == self && e.waterWalk.receiving && len(e.waterWalk.pending) > 0 && e.waterWalk.pending[len(e.waterWalk.pending)-1].unchanged {
			reason = waterWalkUnchanged
		} else if rateOrderKnown {
			// The decoded order contains no position. The pending ACK gate
			// remains in force until its actual socket result is known.
			reason = modcb.BodyUpdateHarmless
		} else if op == opcode.SMSGStandstateUpdate {
			if len(body) == 1 && body[0] >= 1 && body[0] <= 6 {
				reason = modcb.BodyUpdatePosture
			} else {
				reason = "own_restricted_stand_state"
			}
		}
		e.s.recordSocketBodyUpdate(e.transport.scope, reason, op, body, positions...)
	}
}

func (e *engine) publishObserved(op uint16, body []byte, received time.Time) error {
	if observed, ok := e.s.modules.(interface {
		PublishObserved(uint16, []byte, *modv1.TransportScope) error
	}); ok {
		scope := e.transport.snapshot()
		e.transport.taxiMenu.markReply(op, body, scope, received)
		if op == opcode.SMSGSummonRequest && scope != nil && e.transport.summon.caster != 0 {
			scope.SummonOfferSequence = e.transport.summon.sequence
		}
		return observed.PublishObserved(op, body, scope)
	}
	return e.s.modules.Publish(op, body)
}
