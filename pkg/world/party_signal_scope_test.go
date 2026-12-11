package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A Lua party signal (raid mark or PARTY addon message) is admitted under the
// caller's current visit scope and refused once that visit changes.
func TestScopedPartySignalWritesOnlyInTheCurrentVisit(t *testing.T) {
	chat := append(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 2), 0xffffffff), []byte("WBPARTY1\tpull|p1|5\x00")...)
	mark := binary.LittleEndian.AppendUint64([]byte{7}, 0xf130002c37000001)
	for _, c := range []struct {
		code    uint32
		payload []byte
	}{{opcode.CMSGMessagechat, chat}, {opcode.MSGRaidTargetUpdate, mark}} {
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
			_, _, err := e.writeContext(context.Background(), c.code, c.payload, requested)
			if transfer {
				if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
					t.Fatalf("opcode %#x wrote after the visit changed: writes=%d err=%v", c.code, conn.writes, err)
				}
			} else if err != nil || conn.writes != 1 {
				t.Fatalf("opcode %#x did not write in the current visit: writes=%d err=%v", c.code, conn.writes, err)
			}
		}
	}
}
