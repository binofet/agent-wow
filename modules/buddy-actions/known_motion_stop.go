package buddyactions

import "context"

// knownMotionStop records that MotionUnconfirmed was raised while every
// movement frame's outcome was known: earlier frames were written and the
// next one was refused before the socket. The realm then holds the last
// written pose, which it never echoes back to its own client, so waiting for a
// fresh pose cannot settle it. Only one fresh STOP at that pose is owed.
//
// The record is bound to the exact transport sequence and pose revisions. Any
// later send attempt, written pose or authoritative correction invalidates it,
// so it can never authorize a STOP over an UNKNOWN write.
type knownMotionStop struct {
	valid                    bool
	session                  string
	transport                uint64
	posRevision, rawRevision uint64
}

func (s *Service) markKnownMotionStopLocked() {
	s.knownMotionStop = knownMotionStop{valid: true, session: s.sessionID, transport: s.transportSequence, posRevision: s.posRevision, rawRevision: s.positionRevision}
}

func (s *Service) knownMotionStopCurrentLocked() bool {
	k := s.knownMotionStop
	return k.valid && k.session == s.sessionID && k.transport == s.transportSequence && k.posRevision == s.posRevision && k.rawRevision == s.positionRevision &&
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
