package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestScopedGemSocketDrainsTransferBeforePhysicalWrite(t *testing.T) {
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
		body := binary.LittleEndian.AppendUint64(nil, 0x400000000000aa00)
		for _, id := range []uint64{0x400000000000bb00, 0x400000000000bb01, 0x400000000000bb02} {
			body = binary.LittleEndian.AppendUint64(body, id)
		}
		_, _, err := e.writeContext(context.Background(), opcode.CMSGSocketGems, body, requested)
		if transfer {
			if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
				t.Fatal("old visit wrote", conn.writes, err)
			}
		} else if err != nil || conn.writes != 1 {
			t.Fatal("current socket did not write", conn.writes, err)
		}
	}
}
