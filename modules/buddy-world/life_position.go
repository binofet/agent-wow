package buddyworld

import modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"

// This proof covers the complete object batch, independently of the bounded
// diagnostic field vector. It describes position continuity for a protocol ACK,
// never continuity of an old gameplay input through death or resurrection.
type livingPositionUpdate struct {
	seen, changed, poisoned         bool
	ghostCleared, animationGrounded bool
}

func (s *observations) recordLivingPositionField(p *observed, field int, value uint32) {
	u := &s.livingPosition
	u.seen = true
	if !p.isSelf || p.guid == 0 {
		u.poisoned = true
		return
	}
	switch field {
	case unitHealth, unitMaxHealth, unitDynamicFlags, playerFlags, unitBytes1, unitNPCFlags:
		if !p.known[field] {
			u.poisoned = true
			return
		}
		old := p.fields[field]
		switch field {
		case unitHealth, unitMaxHealth:
			if old != 0 && value == 0 {
				u.poisoned = true
			}
			u.changed = u.changed || old == 0 && value != 0
		case unitDynamicFlags, playerFlags:
			mask := uint32(0x20) // DEAD
			if field == playerFlags {
				mask = 0x10 // GHOST
			}
			if (old^value)&^mask != 0 || old&mask == 0 && value&mask != 0 {
				u.poisoned = true
			}
			u.changed = u.changed || old&mask != 0 && value&mask == 0
			if field == playerFlags && old&mask != 0 && value&mask == 0 {
				u.ghostCleared = true
			}
		case unitBytes1:
			// AzerothCore Player::BuildPlayerRepop sets animation byte3 to
			// ALWAYS_STAND(1); ResurrectPlayer restores GROUND(0). This exact
			// change does not move the measured point. It is only a candidate
			// until this complete batch also explicitly clears known GHOST.
			if old != value {
				if old>>24 == 1 && value>>24 == 0 && old&0xffffff == value&0xffffff {
					u.animationGrounded = true
				} else {
					u.poisoned = true
				}
			}
		default:
			// Revival batches can repeat public stand/NPC metadata. Even an
			// otherwise harmless change is outside this narrow life proof.
			if old != value {
				u.poisoned = true
			}
		}
	default:
		// Public resource values do not move the body. Everything else,
		// including unchanged geometry/control and unknown fields, poisons
		// the whole batch rather than disappearing from diagnostics.
		resource := field >= unitPower1 && field < unitPower1+7 || field >= unitMaxPower1 && field < unitMaxPower1+7
		if !resource || !p.known[field] {
			u.poisoned = true
		}
	}
}

func (s *observations) livingPositionClass() string {
	p, u := &s.players[0], s.livingPosition
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField || !u.seen || !u.changed || u.poisoned ||
		u.animationGrounded && !u.ghostCleared || !p.isSelf || p.guid == 0 ||
		p.receivedMovement || p.receivedPosition || p.receivedSpline || p.receivedOwnCreate || p.receivedMotionInvalid ||
		!p.known[unitDynamicFlags] || p.fields[unitDynamicFlags]&0x20 != 0 {
		return ""
	}
	if _, known, alive := p.life(); !known || !alive {
		return ""
	}
	return modcb.BodyUpdateLivingState
}
