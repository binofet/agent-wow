package buddyworld

import (
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"testing"
)

func TestChannelPositionRequiresCompleteIdleAndExclusiveFields(t *testing.T) {
	for _, tc := range []string{"idle", "active", "unknown_low", "unknown_high", "unknown_spell", "mixed", "overflow", "movement", "create", "unbound"} {
		t.Run(tc, func(t *testing.T) {
			s := observations{bodyInputBarrier: modcb.BodyUpdateSelfField, bodyInputFields: []string{"0x0014", "0x0016=0x0000800f>0x00000000"}}
			p := &s.players[0]
			for _, i := range []int{unitChannelObject, unitChannelObject + 1, unitChannelSpell} {
				p.known[i] = true
			}
			switch tc {
			case "active":
				p.fields[unitChannelObject+1] = 1
			case "unknown_low":
				p.known[unitChannelObject] = false
			case "unknown_high":
				p.known[unitChannelObject+1] = false
			case "unknown_spell":
				p.known[unitChannelSpell] = false
			case "mixed":
				s.bodyInputFields = append(s.bodyInputFields, "0x003b")
			case "overflow":
				s.bodyInputFields = append(s.bodyInputFields, "more")
			case "movement":
				p.receivedMovement = true
			case "create":
				p.receivedOwnCreate = true
			case "unbound":
				s.bodyInputBarrier = modcb.BodyUpdateUnbound
			}
			want := ""
			if tc == "idle" {
				want = modcb.BodyUpdateChannelIdle
			}
			if tc == "active" {
				want = modcb.BodyUpdateChannelActive
			}
			if got := s.channelPositionClass(); got != want {
				t.Fatal(got, want)
			}
		})
	}
}
