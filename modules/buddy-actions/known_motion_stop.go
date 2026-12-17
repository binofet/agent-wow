package buddyactions

import (
	"context"

	"github.com/agent-wow/agent-wow/pkg/opcode"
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
// write no movement frame, so a tank that keeps pressing in melee still owes
// and settles the same STOP (live DMW 17 Dec 02:03:43: a Sunder Armor press
// after the refused frame left the body waiting forever).
type knownMotionStop struct {
	valid                    bool
	session                  string
	transport, neutral       uint64
	posRevision, rawRevision uint64
}

// poseNeutralOpcode is a closed list: every other opcode counts as body input.
func poseNeutralOpcode(op uint32) bool {
	switch op {
	case opcode.CMSGCastSpell, opcode.CMSGCancelCast, opcode.CMSGAttackswing, opcode.CMSGAttackstop:
		return true
	}
	return false
}

func (s *Service) notePoseNeutralSendLocked(op uint32) {
	if poseNeutralOpcode(op) {
		s.poseNeutralSends++
	}
}

func (s *Service) markKnownMotionStopLocked() {
	s.knownMotionStop = knownMotionStop{valid: true, session: s.sessionID, transport: s.transportSequence, neutral: s.poseNeutralSends, posRevision: s.posRevision, rawRevision: s.positionRevision}
}

func (s *Service) knownMotionStopCurrentLocked() bool {
	k := s.knownMotionStop
	// Every send since the record was a pose-neutral press.
	sinceSends, sinceNeutral := s.transportSequence-k.transport, s.poseNeutralSends-k.neutral
	return k.valid && k.session == s.sessionID && sinceSends == sinceNeutral && k.posRevision == s.posRevision && k.rawRevision == s.positionRevision &&
		s.posKnown && s.state.Moving && !s.bodyMoving && !s.closed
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
