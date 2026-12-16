package buddyactions

import (
	"encoding/binary"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
)

// Lua sees the row-14 facts in its encounter observation, and an unavailable
// snapshot reads as unknown, never as a healthy body.
func TestEncounterObservationCarriesOwnMovementHealth(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	const mapID = uint32(429)
	entry := make([]byte, 20)
	binary.LittleEndian.PutUint32(entry, mapID)
	f.world.Self.MapId, f.world.Owner.MapId, f.world.VisitRevision = mapID, mapID, 1
	f.world.Self.MovementFlagsKnown, f.world.Self.MovementFlags = true, 0x1001
	encounterTestPacket(t, s, opcode.SMSGLoginVerifyWorld, entry)
	out := encounterTestRead(t, s, f)
	if out.GetReason() != "" {
		t.Fatal("fixture visit unbound:", out.GetReason())
	}
	h := out.GetSelfMovementHealth()
	if h == nil || h.Known || !h.ServerFlagsKnown || h.ServerFlags != 0x1001 {
		t.Fatalf("unavailable snapshot must read unknown with the realm flags: %+v", h)
	}
	f.mu.Lock()
	f.movementHealth = &modcb.MovementHealth{Known: true, Orders: []modcb.HeldOrder{{Kind: "movement_rate", Pending: 14, HeldMs: 5000, Released: true}},
		AckSource: "jump_present", AckReleases: 1, OwnFlagsKnown: true, OwnFlags: 0x1001, OwnFrameSource: "written", OwnFalling: true, OwnFallingMs: 270000}
	f.mu.Unlock()
	h = encounterTestRead(t, s, f).GetSelfMovementHealth()
	if !h.Known || len(h.HeldOrders) != 1 || h.HeldOrders[0].Pending != 14 || !h.HeldOrders[0].Released || h.HeldOrders[0].HeldMs != 5000 ||
		h.AckSource != "jump_present" || h.AckReleases != 1 || !h.OwnFalling || h.OwnFallingMs != 270000 || h.OwnFlags != 0x1001 || h.ServerFlags != 0x1001 {
		t.Fatalf("health lost in the observation: %+v", h)
	}
}
