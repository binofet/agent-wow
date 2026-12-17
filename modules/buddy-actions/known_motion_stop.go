package buddyactions

import (
	"context"
	"encoding/binary"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcatalog"
)

// knownMotionStop records that MotionUnconfirmed was raised while every
// movement frame's outcome was known: earlier frames were written and the
// next one was refused before the socket. The realm then holds the last
// written pose, which it never echoes back to its own client, so waiting for a
// fresh pose cannot settle it. Only one fresh STOP at that pose is owed.
//
// The record is bound to the exact transport sequence and pose revisions. Any
// later body-input send attempt, written pose or authoritative correction
// invalidates it, so it can never authorize a STOP over an UNKNOWN movement
// write. Pose-neutral presses (a spell cast, cancel cast, attack swing or stop)
// (other than a spell that moves the caster) write no movement frame, so a tank that keeps pressing in melee still owes
// and settles the same STOP (live DMW 17 Dec 02:03:43: a Sunder Armor press
// after the refused frame left the body waiting forever).
type knownMotionStop struct {
	valid                    bool
	session                  string
	transport, neutral       uint64
	posRevision, rawRevision uint64
}

// poseNeutralSend is a closed list: every other opcode counts as body input.
// A spell cast counts as neutral only when the spell catalog knows the spell
// and neither it nor a spell it triggers has an effect that moves the caster
// (Charge, Intercept, Intervene, Blink, Disengage, a jump or a teleport). An
// unknown spell or an unreadable payload counts as body input.
func poseNeutralSend(op uint32, payload []byte) bool {
	switch op {
	case opcode.CMSGCancelCast, opcode.CMSGAttackswing, opcode.CMSGAttackstop:
		return true
	case opcode.CMSGCastSpell:
		// CMSG_CAST_SPELL: uint8 cast count, uint32 spell ID, ...
		if len(payload) < 5 {
			return false
		}
		return !spellMayMoveCaster(binary.LittleEndian.Uint32(payload[1:5]), 0)
	}
	return false
}

// casterMovementEffects are the SpellEffects kinds that can move the caster's
// own body server-side.
var casterMovementEffects = map[uint32]bool{
	5:   true, // TELEPORT_UNITS
	29:  true, // LEAP (Blink)
	41:  true, // JUMP
	42:  true, // JUMP_DEST
	43:  true, // TELEPORT_UNITS_FACE_CASTER
	96:  true, // CHARGE (Charge, Intercept, Intervene)
	98:  true, // KNOCK_BACK
	120: true, // TELEPORT_GRAVEYARD
	124: true, // PULL_TOWARDS
	138: true, // LEAP_BACK (Disengage)
	144: true, // KNOCK_BACK_DEST
	145: true, // PULL_TOWARDS_DEST
	149: true, // CHARGE_DEST
}

func spellMayMoveCaster(id uint32, depth int) bool {
	spell, ok := spellcatalog.Default().Lookup(id)
	if !ok || depth > 2 {
		return true
	}
	for _, effect := range spell.Effects {
		if casterMovementEffects[effect.Kind] || effect.Trigger != 0 && effect.Trigger != id && spellMayMoveCaster(effect.Trigger, depth+1) {
			return true
		}
	}
	return false
}

func (s *Service) notePoseNeutralSendLocked(op uint32, payload []byte) {
	if poseNeutralSend(op, payload) {
		s.poseNeutralSends++
	}
}

// selfAliveForStopLocked reads a fresh snapshot: the early settle writes a STOP
// only for the living own body.
func (s *Service) selfAliveForStopLocked(ctx context.Context) bool {
	w, err := s.snapshot(ctx)
	self := w.GetSelf()
	return err == nil && self.GetGuid() == s.selfGUID && self.GetPresent() && self.GetAliveKnown() && self.GetAlive()
}

func (s *Service) markKnownMotionStopLocked() {
	s.knownMotionStop = knownMotionStop{valid: true, session: s.sessionID, transport: s.transportSequence, neutral: s.poseNeutralSends, posRevision: s.posRevision, rawRevision: s.positionRevision}
}

func (s *Service) knownMotionStopCurrentLocked() bool {
	k := s.knownMotionStop
	// Every send since the record was a pose-neutral press.
	sinceSends, sinceNeutral := s.transportSequence-k.transport, s.poseNeutralSends-k.neutral
	return k.valid && k.session == s.sessionID && sinceSends == sinceNeutral && k.posRevision == s.posRevision && k.rawRevision == s.positionRevision &&
		s.posKnown && s.state.Moving && !s.bodyMoving && !s.closed &&
		!s.clientControlLost && !s.clientControlRestoring && !s.recovery.state.Active
}

// Write the owed STOP through the ordinary writer, which takes a fresh World
// read, rebases to any correction and revalidates the body before the packet.
// The refused frame itself is never replayed. The outcome is reported: a
// written STOP settles the motion; a typed refusal keeps the owed STOP; an
// ambiguous send stays UNKNOWN and waits for observations like any other.
func (s *Service) settleKnownMotionStopLocked(ctx context.Context) {
	s.knownMotionStop = knownMotionStop{}
	before := s.transportSequence
	s.state.MotionUnconfirmed = false
	if s.stopLocked(ctx) {
		s.state.Reason = "unsent_body_frame_stop_written"
		return
	}
	unknown := s.state.MotionUnconfirmed
	s.state.MotionUnconfirmed, s.state.Moving = true, true
	failure := s.state.LastTransportFailure
	if !unknown && (s.transportSequence == before || failure != nil && failure.Sequence == s.transportSequence && !failure.OutcomeUnknown) {
		s.markKnownMotionStopLocked()
		s.state.Reason = "unsent_body_frame_stop_not_dispatched"
	}
}
