package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

// The module tests decode complete realm packet structures. At this socket
// boundary each proof must match the bytes that actually arrived on this body.
func receivedGuildSource(e *engine, vault bool) context.Context {
	var evidence modcb.GuildSetupReads
	for _, op := range []uint16{opcode.SMSGGuildInfo, opcode.SMSGGuildQueryResponse, opcode.SMSGGuildRoster, opcode.MSGGuildPermissions, opcode.SMSGGuildBankList} {
		payload := binary.LittleEndian.AppendUint16(nil, op)
		e.transport.observe(op, payload)
		evidence.Observe(uint32(op), payload)
	}
	sum, _ := evidence.Digest(vault)
	md, _ := metadata.FromOutgoingContext(modcb.WithGuildSetup(context.Background(), sum))
	return metadata.NewIncomingContext(context.Background(), md)
}

func guildSetupPacket(op uint32) []byte {
	if op == opcode.CMSGGuildBankBuyTab {
		return append(binary.LittleEndian.AppendUint64(nil, 0xf11000005b000001), 0)
	}
	row := binary.LittleEndian.AppendUint32(nil, 1)
	row = binary.LittleEndian.AppendUint32(row, 0x43)
	row = append(row, "Members\x00"...)
	row = binary.LittleEndian.AppendUint32(row, 0)
	row = binary.LittleEndian.AppendUint32(row, 3)
	row = binary.LittleEndian.AppendUint32(row, 1)
	return append(row, make([]byte, 5*8)...)
}

func TestScopedGuildSetupAfterFinalDrain(t *testing.T) {
	for _, op := range []uint32{opcode.CMSGGuildRank, opcode.CMSGGuildBankBuyTab} {
		for _, moved := range []bool{false, true} {
			conn := &scopeWriteConn{}
			e := scopeEngine(t, conn)
			ctx := receivedGuildSource(e, op == opcode.CMSGGuildBankBuyTab)
			scope := e.transport.snapshot()
			e.beforeScopedWrite = func() error {
				if moved {
					e.transport.observe(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, scope.MapId))
				}
				return nil
			}
			_, _, err := e.writeContext(ctx, op, guildSetupPacket(op), scope)
			if moved {
				if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
					t.Fatal("changed visit admitted", op, err, conn.writes)
				}
			} else if err != nil || conn.writes != 1 {
				t.Fatal("current visit refused", op, err, conn.writes)
			}
		}
	}
}

func TestGuildSetupRejectsNewerRankInSameVisit(t *testing.T) {
	conn := &scopeWriteConn{}
	e := scopeEngine(t, conn)
	ctx := receivedGuildSource(e, false)
	scope := e.transport.snapshot()
	e.beforeScopedWrite = func() error {
		// Normal GE_RANK_UPDATED, received after the module's final read.
		e.transport.observe(opcode.SMSGGuildEvent, []byte{10, 3, '1', 0, 'M', 0, '2', 0})
		return nil
	}
	_, _, err := e.writeContext(ctx, opcode.CMSGGuildRank, guildSetupPacket(opcode.CMSGGuildRank), scope)
	if !modcb.PacketWasNotDispatched(err) || conn.writes != 0 {
		t.Fatalf("superseded guild rank entered the socket: writes=%d err=%v", conn.writes, err)
	}
}
