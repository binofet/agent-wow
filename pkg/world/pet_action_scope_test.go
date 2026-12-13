package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Every scoped pet-bar press was refused before reaching the socket: Nixwick's
// Imp never received an attack command or an autocast toggle in Dire Maul West.
func TestScopedPetPressReachesTheSocketOnTheCurrentVisit(t *testing.T) {
	pet := binary.LittleEndian.AppendUint64(nil, 0xF140000000000002)
	for name, press := range map[string]struct {
		op   uint32
		body []byte
	}{
		"autocast Blood Pact on": {opcode.CMSGPetSpellAutocast, append(binary.LittleEndian.AppendUint32(append([]byte(nil), pet...), 11767), 1)},
		"attack command":         {opcode.CMSGPetAction, binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint32(append([]byte(nil), pet...), 2|0x07<<24), 0xF130000000000009)},
	} {
		for _, transfer := range []bool{false, true} {
			conn := &scopeWriteConn{}
			e := scopeEngine(t, conn)
			requested := e.transport.snapshot()
			e.beforeScopedWrite = func() error {
				if transfer {
					e.transport.observe(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, requested.MapId))
				}
				return nil
			}
			_, _, err := e.writeContext(context.Background(), press.op, press.body, requested)
			if transfer {
				if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
					t.Fatal(name, "transferred body wrote", conn.writes, err)
				}
			} else if err != nil || conn.writes != 1 {
				t.Fatal(name, "current visit did not write", conn.writes, err)
			}
		}
	}
}
