package world

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestScopedItemUseDrainsVisitChangeBeforeSocket(t *testing.T) {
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
		body := []byte{255, 28, 1, 0xdd, 0x2f, 0, 0, 0x11, 0, 0, 0, 0, 0, 0, 0x40, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0xc9, 1, 0xc2, 0x10, 0xf1}
		_, _, err := e.writeContext(context.Background(), opcode.CMSGUseItem, body, requested)
		if transfer {
			if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
				t.Fatal("transferred body wrote", conn.writes, err)
			}
		} else if err != nil || conn.writes != 1 {
			t.Fatal("current visit did not write", conn.writes, err)
		}
	}
}
