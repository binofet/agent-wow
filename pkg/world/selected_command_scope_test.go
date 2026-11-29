package world

import (
	"context"
	"encoding/binary"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"testing"
)

func TestSelectedPlayerCommandUsesExactOrderedSelection(t *testing.T) {
	for _, mode := range []string{"written", "absent", "different", "uncertain", "after_clock_selection", "transfer", "foreign_body", "foreign_connection", "wrong_opcode", "not_player"} {
		t.Run(mode, func(t *testing.T) {
			conn := &scopeWriteConn{}
			e := scopeEngine(t, conn)
			ctx := context.Background()
			scope := e.transport.snapshot()
			scope.ExpectedSelectionGuid = 3
			if mode != "absent" {
				conn.fail = mode == "uncertain"
				_, _, err := e.writeContext(ctx, opcode.CMSGSetSelection, binary.LittleEndian.AppendUint64(nil, 3))
				if (err != nil) != (mode == "uncertain") {
					t.Fatal(err)
				}
				conn.fail = false
			}
			if mode == "different" {
				_, _, _ = e.writeContext(ctx, opcode.CMSGSetSelection, binary.LittleEndian.AppendUint64(nil, 4))
			}
			if mode == "after_clock_selection" {
				e.beforeScopedWrite = func() error { e.transport.selectionKnown = true; e.transport.selectedGUID = 4; return nil }
			}
			if mode == "transfer" {
				e.beforeScopedWrite = func() error {
					e.transport.observe(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, scope.MapId))
					return nil
				}
			}
			if mode == "foreign_body" {
				scope.SelfGuid++
			}
			if mode == "foreign_connection" {
				scope.ConnectionId += "-other"
			}
			if mode == "not_player" {
				scope.ExpectedSelectionGuid = 0xf130000000000001
			}
			code := uint32(opcode.CMSGMessagechat)
			if mode == "wrong_opcode" {
				code = opcode.CMSGAttackstop
			}
			before := conn.writes
			payload := binary.LittleEndian.AppendUint32(nil, 1)
			payload = binary.LittleEndian.AppendUint32(payload, 7)
			payload = append(payload, []byte(".setskill 186 230 300\x00")...)
			_, _, err := e.writeContext(ctx, code, payload, scope)
			if mode == "written" {
				if err != nil || conn.writes != before+1 {
					t.Fatal(conn.writes, err)
				}
			} else if !modcb.PacketWasNotDispatched(err) || conn.writes != before {
				t.Fatal("changed selection reached socket", conn.writes, err)
			}
		})
	}
}
