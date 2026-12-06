package world

import (
	"bytes"
	"context"
	"fmt"

	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// This is a bounded producer classification, not a packet or identity record.
type bodyUpdateProducer struct {
	opcode                 uint32
	class                  string
	subjectKnown, sameSelf bool
	controlKnown, enabled  bool
}

// HandleMoveRootAck and HandleMoveFlagChangeOpcode broadcast a packed mover
// and one complete movement frame. The incoming ACK counter and isApplied
// field are absent. A flag broadcast can describe either mode.
func controlBroadcast(op uint16, body []byte) (class string, mover uint64, complete bool) {
	switch op {
	case opcode.MSGMoveRoot, opcode.MSGMoveUnroot:
		class = "root"
	case opcode.MSGMoveHover, opcode.MSGMoveFeatherFall, opcode.MSGMoveWaterWalk, opcode.MSGMoveUpdateCanFly, opcode.MSGMoveGravityChng:
		class = "capability"
	default:
		return "", 0, false
	}
	mover, complete = canonicalBroadcastMover(body)
	return class, mover, complete
}

func canonicalBroadcastMover(body []byte) (uint64, bool) {
	mover, n := movementinfo.CanonicalMover(body)
	info, complete := movementinfo.OwnFrame(body, mover)
	if complete && info.TransportPresent {
		// A received transport GUID is packed canonically too. OwnFrame also
		// serves callers that tolerate redundant bytes in that nested GUID.
		wire, err := movementinfo.Encode(info)
		complete = err == nil && bytes.Equal(wire, body[n:])
	}
	return mover, complete
}

func socketBodyUpdateProducer(op uint16, body []byte, self uint64) bodyUpdateProducer {
	p := bodyUpdateProducer{opcode: uint32(op), class: "motion"}
	if class, mover, complete := controlBroadcast(op, body); class != "" {
		p.class = class
		if complete && self != 0 {
			p.subjectKnown, p.sameSelf = true, mover == self
		}
		return p
	}
	guid, n := movementinfo.CanonicalMover(body)
	switch op {
	case opcode.MSGMoveTimeSkipped, opcode.SMSGMoveSetCollisionHgt, opcode.MSGMoveSetCollisionHgt:
		if mover, valid := measuredMover(op, body); valid && self != 0 {
			p.subjectKnown, p.sameSelf = true, mover == self
		}
	case opcode.SMSGMoveWaterWalk, opcode.SMSGMoveLandWalk:
		p.class = "capability"
		if o, ok := movementinfo.ReadWaterWalkOrder(uint32(op), body); ok {
			p.subjectKnown, p.sameSelf, p.controlKnown, p.enabled = true, o.GUID == self, true, o.Enable
		}
	case opcode.SMSGMoveSetCanFly, opcode.SMSGMoveUnsetCanFly:
		p.class = "capability"
		if o, ok := movementinfo.ReadCanFlyOrder(uint32(op), body); ok {
			p.subjectKnown, p.sameSelf, p.controlKnown, p.enabled = true, o.GUID == self, true, o.Enable
		}
	case opcode.SMSGClientControlUpdate:
		p.class = "control"
		if n != 0 && len(body) == n+1 && body[n] <= 1 {
			p.subjectKnown, p.sameSelf, p.controlKnown, p.enabled = true, guid == self, true, body[n] == 1
		}
	case opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot:
		p.class = "root"
		if n != 0 && len(body) == n+4 {
			p.subjectKnown, p.sameSelf = true, guid == self
		}
	default:
		if family, known := movementinfo.RateFamilyFor(uint32(op)); known && op == family.Order {
			p.class = "rate"
			if order, valid := movementinfo.ReadMovementRate(uint32(op), body); valid {
				p.subjectKnown, p.sameSelf = true, order.GUID == self
			}
		} else if movementinfo.OrdinaryFollowMovement(uint32(op)) && guid != 0 {
			p.class = "movement"
			if _, valid := movementinfo.OwnFrame(body, guid); valid {
				p.subjectKnown, p.sameSelf = true, guid == self
			}
		}
	}
	return p
}

func (p bodyUpdateProducer) diagnostic() string {
	op := "unknown"
	if p.opcode != 0 && p.opcode <= 0xffff {
		op = fmt.Sprintf("0x%03x", p.opcode)
	}
	class := "unknown"
	switch p.class {
	case "capability", "control", "root", "rate", "movement", "motion", "object":
		class = p.class
	}
	same := "unknown"
	if p.subjectKnown {
		same = fmt.Sprint(p.sameSelf)
	}
	enabled := "unknown"
	if p.controlKnown {
		enabled = "0"
		if p.enabled {
			enabled = "1"
		}
	}
	return fmt.Sprintf(" producer_op=%s producer=%s same_self=%s enabled=%s", op, class, same, enabled)
}

func (u *parsedBodyUpdates) proofRange(ctx context.Context, before *modv1.TransportScope) *bodyUpdateRange {
	r := &u.follow
	if modsession.IsSettledBodySource(ctx) {
		r = &u.settled
	} else if modsession.IsSelfBodyInput(ctx) {
		r = &u.self
	} else if anchor, ok := modsession.FollowPosition(ctx); ok && u.ownerStayedNear(before.MotionRevision, anchor) {
		r = &u.self
	}
	return r
}

func (s *Session) bodyProofProducerDiagnosticLocked(ctx context.Context, before, current *modv1.TransportScope, reason string) string {
	if reason != "own_motion_or_control" || !sameBodyScope(before, current) || !sameBodyScope(s.bodyUpdates.scope, current) {
		return ""
	}
	r := s.bodyUpdates.proofRange(ctx, before)
	if r.reason != reason || r.barrier <= before.MotionRevision {
		return ""
	}
	return r.producer.diagnostic()
}

func (s *Session) recordSocketBodyUpdate(scope *modv1.TransportScope, result string, op uint16, body []byte, positions ...movementinfo.FollowPosition) {
	s.recordBodyUpdateProduced(scope, result, false, socketBodyUpdateProducer(op, body, scope.GetSelfGuid()), positions...)
}
