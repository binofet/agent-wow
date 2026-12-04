package world

import (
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

// Verified ROOT/UNROOT and WATER_WALK observer broadcasts contain a packed mover and a complete
// MovementInfo, not the counter carried by a controlled force-root order.
func controlBroadcastMover(op uint16, body []byte) (uint64, bool) {
	if op != opcode.MSGMoveRoot && op != opcode.MSGMoveUnroot && op != opcode.MSGMoveWaterWalk {
		return 0, false
	}
	guid, n := movementinfo.CanonicalMover(body)
	if n == 0 {
		return 0, false
	}
	_, complete := movementinfo.OwnFrame(body, guid)
	return guid, complete
}

func socketBodyUpdateProducer(op uint16, body []byte, self uint64) bodyUpdateProducer {
	p := bodyUpdateProducer{opcode: uint32(op), class: "motion"}
	guid, n := movementinfo.CanonicalMover(body)
	switch op {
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
	case opcode.MSGMoveRoot, opcode.MSGMoveUnroot, opcode.MSGMoveWaterWalk:
		p.class = "root"
		if op == opcode.MSGMoveWaterWalk {
			p.class = "capability"
		}
		if mover, complete := controlBroadcastMover(op, body); complete {
			p.subjectKnown, p.sameSelf = true, mover == self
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
