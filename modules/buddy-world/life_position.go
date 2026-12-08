package buddyworld

import modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"

// This proof covers the complete object batch, independently of the bounded
// diagnostic field vector. It describes position continuity for a protocol ACK,
// never continuity of an old gameplay input through death or resurrection.
type livingPositionUpdate struct {
	seen, changed, poisoned         bool
	ghostCleared, animationGrounded bool
	// poisoned covers the complete batch. Each life direction additionally
	// rejects field values that are only outside its own transition.
	revivalPoisoned, deathPoisoned bool
	died                           bool
}

func (s *observations) recordLivingPositionField(p *observed, field int, value uint32) {
	u := &s.livingPosition
	u.seen = true
	if !p.isSelf || p.guid == 0 {
		u.poisoned = true
		return
	}
	s.recordDeathPositionField(p, field, value)
	switch field {
	case unitHealth, unitMaxHealth, unitDynamicFlags, playerFlags, unitBytes1, unitNPCFlags:
		if !p.known[field] {
			u.revivalPoisoned = true
			return
		}
		old := p.fields[field]
		switch field {
		case unitHealth, unitMaxHealth:
			if old != 0 && value == 0 {
				u.revivalPoisoned = true
			}
			u.changed = u.changed || old == 0 && value != 0
		case unitDynamicFlags, playerFlags:
			mask := uint32(0x20) // DEAD
			if field == playerFlags {
				mask = 0x10 // GHOST
			}
			if (old^value)&^mask != 0 || old&mask == 0 && value&mask != 0 {
				u.revivalPoisoned = true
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
					u.revivalPoisoned = true
				}
			}
		default:
			// Revival batches can repeat public stand/NPC metadata. Even an
			// otherwise harmless change is outside this narrow life proof.
			if old != value {
				u.revivalPoisoned = true
			}
		}
	default:
		// Public resource values do not move the body. AzerothCore
		// Player::ResurrectPlayer(_, true) also applies Resurrection Sickness
		// (15007) in the same tick, so the revival batch carries the derived
		// stats, armor, attack power and player combat fields. Those are
		// ordinary values that raise no movement barrier on their own, even
		// with an unknown prior. Every movement constraint (geometry, control,
		// identity, display, mount, form, channel), even unchanged, and any
		// field outside the decoded layout poisons the whole batch.
		resource := field >= unitPower1 && field < unitPower1+7 || field >= unitMaxPower1 && field < unitMaxPower1+7
		if resource && !p.known[field] || !resource && !bodyInputOrdinaryField(field) {
			u.revivalPoisoned = true
		}
	}
}

// unobservedBody knows no field, so bodyInputValueUnchanged accepts a field
// only when it imposes no movement constraint at all.
var unobservedBody observed

func bodyInputOrdinaryField(field int) bool {
	return bodyInputValueUnchanged(&unobservedBody, field, 0)
}

func (s *observations) livingPositionClass() string {
	p, u := &s.players[0], s.livingPosition
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField || !u.seen || !u.changed || u.poisoned || u.revivalPoisoned ||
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

// AzerothCore Unit::setDeathState(JustDied) sets health and power to zero and
// clears combat/aura state; Player::KillPlayer roots the body where it stands.
// None of these values moves the measured point. This proof covers only that
// life-to-death value transition for a protocol rate ACK. It never continues
// an old gameplay input, and any other restricted change poisons the batch.
func (s *observations) recordDeathPositionField(p *observed, field int, value uint32) {
	u := &s.livingPosition
	switch field {
	case unitHealth, unitMaxHealth, unitDynamicFlags, unitBytes1, playerFlags:
		if !p.known[field] {
			u.deathPoisoned = true
			return
		}
		old := p.fields[field]
		switch field {
		case unitHealth:
			u.died = u.died || old != 0 && value == 0
		case unitDynamicFlags:
			if old&0x20 != 0 && value&0x20 == 0 { // DEAD cleared
				u.deathPoisoned = true
			}
		case unitBytes1:
			// Only the stand state (byte0, e.g. UNIT_STAND_STATE_DEAD) may change.
			if old&^0xff != value&^0xff {
				u.deathPoisoned = true
			}
		case playerFlags:
			if (old^value)&0x10 != 0 { // GHOST: release is a separate visit
				u.deathPoisoned = true
			}
		}
	default:
		if !bodyInputValueUnchanged(p, field, value) {
			u.deathPoisoned = true
		}
	}
}

func (s *observations) deathPositionClass() string {
	p, u := &s.players[0], s.livingPosition
	if s.bodyInputBarrier != modcb.BodyUpdateSelfField || !u.seen || !u.died || u.poisoned || u.deathPoisoned || !p.isSelf || p.guid == 0 ||
		p.receivedMovement || p.receivedPosition || p.receivedSpline || p.receivedOwnCreate || p.receivedMotionInvalid ||
		!p.known[unitHealth] || p.fields[unitHealth] != 0 {
		return ""
	}
	return modcb.BodyUpdateDeathState
}
