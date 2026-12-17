package buddyactions

import (
	"bytes"
	"context"
	"time"
)

const (
	unitFlagsForcedMovement = 0x00400000 | 0x00800000 // confused, fleeing
	spellFailedConfused     = 26
	spellFailedFleeing      = 34
)

// The server takes our movement away during fear and restores it when the
// effect ends. Drop the old local route without sending a conflicting STOP.
func (s *Service) clientControlPacketLocked(payload []byte) bool {
	guid, n, err := readGUID(payload)
	if err != nil || guid == 0 || len(payload) != n+1 || payload[n] > 1 || !bytes.Equal(payload[:n], packedGUID(guid)) {
		return false
	}
	if guid != s.selfGUID {
		return true
	}
	if payload[n] == 0 {
		if !s.clientControlLost {
			s.settleControlMeleeStopLocked()
		}
		s.clientControlLost, s.clientControlRestoring = true, false
		s.state.Moving = false
		s.followNav.Reset()
		s.swimFollow = swimFollowRoute{}
		s.meleeNav.Reset()
	} else {
		s.encounterSwing.controlStopUntil = time.Time{}
		if s.clientControlLost {
			s.clientControlLost, s.clientControlRestoring = false, true
		}
	}
	return true
}

func (s *Service) controlRecoveryLocked(ctx context.Context) bool {
	if s.clientControlLost {
		s.state.Reason = "movement_control_with_server"
		return true
	}
	if !s.clientControlRestoring {
		return false
	}
	w, err := s.snapshot(ctx)
	self := w.GetSelf()
	if err != nil || self.GetGuid() != s.selfGUID || !self.GetPresent() || !self.GetMapKnown() ||
		!self.GetPositionKnown() || !finite(playerPosition(self)) || !self.GetUnitFlagsKnown() ||
		self.GetUnitFlags()&unitFlagsForcedMovement != 0 || !self.GetMovementFlagsKnown() ||
		!swimFollowCompatible(self.GetMovementFlags(), self.GetExtraMovementFlags()) ||
		self.GetMovementFlags()&0xff != 0 {
		s.state.Reason = "waiting_for_position_after_control_loss"
		return true
	}
	s.clientControlRestoring = false
	// The realm moved the body only if World received a new own position
	// (a settled fear spline, a teleport): refreshPositionLocked adopts a
	// changed World revision or map. Otherwise the realm still holds this
	// client's last written heartbeat, and World's unchanged self row can be
	// hours older (the realm never echoes own movement): adopting it would
	// send the next write from the wrong origin, which the realm adopts
	// uncorrected (DMW 16 Dec 14:17, Arlen 400 yd off her body).
	s.refreshPositionLocked(w)
	s.state.MotionUnconfirmed = false
	return false
}
