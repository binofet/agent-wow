package buddyworld

import (
	"math"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
)

func TestDeathPositionClassifiesStationaryDeathBatch(t *testing.T) {
	s := livingPositionFixture(t)
	s.players[0].fields[unitHealth] = 80
	// Unit::setDeathState(JustDied): health and power to zero, combat cleared,
	// stand state dead. None of these values moves the measured point.
	s = livingPositionBatch(t, s, deltaFixture(91, map[int]uint32{unitHealth: 0, unitPower1: 0, unitFlags: 8, unitBytes1: 7}))
	if got := s.deathPositionClass(); got != modcb.BodyUpdateDeathState {
		t.Fatal("stationary death batch lacked rate-only classification", got, s.bodyInputFields)
	}
	if s.livingPositionClass() != "" || s.bodyInputBarrier != modcb.BodyUpdateSelfField {
		t.Fatal("death proof changed the gameplay barrier or living proof", s.bodyInputBarrier)
	}
}

func TestDeathPositionRejectsOtherRestrictedChanges(t *testing.T) {
	for _, kind := range []string{"geometry", "mount", "stun", "ghost", "animation_tier", "revived_in_batch", "dead_cleared", "unknown_prior", "already_dead", "self_create", "unknown_subject"} {
		t.Run(kind, func(t *testing.T) {
			s := livingPositionFixture(t)
			s.players[0].fields[unitHealth] = 80
			death := map[int]uint32{unitHealth: 0}
			var extra []byte
			switch kind {
			case "geometry":
				death[0x41] = math.Float32bits(2)
			case "mount":
				death[unitMountDisplayID] = 0x38f7
			case "stun":
				death[unitFlags] = 8 | 0x40000
			case "ghost":
				death[playerFlags] = 1 // fixture is GHOST(0x10); any GHOST change is a release, not a death
			case "animation_tier":
				death[unitBytes1] = 0x01000000
			case "revived_in_batch":
				extra = deltaFixture(91, map[int]uint32{unitHealth: 40})
			case "dead_cleared":
				s.players[0].fields[unitDynamicFlags] = 0x20
				death[unitDynamicFlags] = 0
			case "unknown_prior":
				s.players[0].known[unitHealth] = false
			case "already_dead":
				s.players[0].fields[unitHealth] = 0
			case "self_create":
				extra = createFixture(91, map[int]uint32{unitHealth: 0, unitMaxHealth: 100})
			case "unknown_subject":
				extra = deltaFixture(0, map[int]uint32{unitPower1: 0})
			}
			blocks := [][]byte{deltaFixture(91, death)}
			if extra != nil {
				blocks = append(blocks, extra)
			}
			s = livingPositionBatch(t, s, blocks...)
			if got := s.deathPositionClass(); got != "" {
				t.Fatal("adverse death batch gained rate-only proof", got, s.bodyInputFields)
			}
		})
	}
}
