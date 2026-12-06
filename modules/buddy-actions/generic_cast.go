package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"time"
)

const genericCastCapability = "cast_spell"

// CastSpell is the normal spell-button transport. It does not interpret spell
// effects, select targets or pre-judge the server's gameplay requirements.
func (s *Service) CastSpell(ctx context.Context, r *actionsv1.CastSpellRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.castPressLocked(ctx, r, genericCastCapability, nil)
}

// Generic START/GO correlation establishes execution only, never an effect.
// Area spells may hit zero/many units and normalize their explicit targets.
func (s *Service) genericCastEventLocked(op *supportAttempt, code uint32, p []byte, off int) error {
	source, _, err := readGUID(p)
	expectedSource := s.selfGUID
	if op.breakItem != 0 {
		expectedSource = op.breakItem
	}
	if err != nil || source != expectedSource {
		return errors.New("generic cast source mismatch")
	}
	if op.view.Capability != genericCastCapability && op.view.TargetGuid != 0 && !validCastTargetBody(p, off, code == opcode.SMSGSpellGo, op.view.TargetGuid, op.view.Capability == selfCastCapability || op.view.Capability == fearBreakCapability || s.implicitSelfSpellLocked(op.view.SpellId, op.view.TargetGuid)) {
		return errors.New("unmatched typed cast target body")
	}
	pos := off + 8
	if pos > len(p) {
		return errors.New("truncated generic cast event")
	}
	if code == opcode.SMSGSpellGo {
		if pos == len(p) {
			return errors.New("missing spell hit list")
		}
		n := int(p[pos])
		pos++
		if n > (len(p)-pos)/8 {
			return errors.New("truncated hit list")
		}
		pos += n * 8
		if pos == len(p) {
			return errors.New("missing miss list")
		}
		n = int(p[pos])
		pos++
		for range n {
			if len(p)-pos < 9 {
				return errors.New("truncated miss list")
			}
			reason := p[pos+8]
			pos += 9
			if reason == 11 {
				if pos == len(p) {
					return errors.New("truncated reflect")
				}
				pos++
			}
		}
	}
	if _, err := spellcast.TargetPrefixLen(p[pos:]); err != nil {
		return err
	}
	if code == opcode.SMSGSpellStart {
		duration := binary.LittleEndian.Uint32(p[off+4:])
		if !op.effectDeadlineClosed {
			op.until = s.now().Add(time.Duration(duration)*time.Millisecond + 3*time.Second)
		}
		op.view.ServerCastStart = true
		if s.supportOp == op {
			s.castUntil = op.until
		}
		return nil
	}
	if op.effectDeadlineClosed {
		// A newly counted GO can open a fresh AURA window. Never carry cached
		// pre-GO aura candidates into this new window or reopen uncounted logs.
		op.auraUntil = s.now().Add(3 * time.Second)
		op.controlAura = observedBuffAura{}
		op.selfAura = observedBuffAura{}
		if op.buffProjection != nil {
			op.buffProjection.view.AuraConfirmed = false
			op.buffProjection.baseline = s.buffAuraRevision
		}
	}
	op.view.ServerCastGo = true
	if op.selfChannel || op.genericChannelUnknown {
		op.view.Phase = "waiting_channel_observation"
		return nil
	}
	op.view.Phase = "server_cast_go_effect_unverified"
	if s.supportOp == op {
		s.state.CastPending = false
		s.pendingSpell = 0
		s.pendingTarget = 0
	}
	return nil
}
