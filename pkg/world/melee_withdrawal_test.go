package world

import (
	"context"
	"encoding/binary"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestMeleeWithdrawalChecksPhysicalVisitAtFinalWrite(t *testing.T) {
	for _, tc := range []string{"unchanged", "later motion", "transfer", "different body", "different connection", "nonempty", "missing original", "own newer victim", "foreign attack", "own damage", "foreign damage", "malformed attacker", "new same-victim START", "ambiguous new START"} {
		t.Run(tc, func(t *testing.T) {
			conn := &scopeWriteConn{}
			e := scopeEngine(t, conn)
			old := modsession.MeleeStart{Revision: 731, TargetGUID: 0xf1300000010000a1}
			ctx := modsession.WithMeleeStart(context.Background(), old)
			swing := binary.LittleEndian.AppendUint64(nil, old.TargetGUID)
			if tc != "missing original" {
				if _, _, err := e.writeContext(ctx, opcode.CMSGAttackswing, swing); err != nil {
					t.Fatal("original physical START", err)
				}
			}
			scope := e.transport.snapshot()
			var body []byte
			switch tc {
			case "transfer":
				e.beforeScopedWrite = func() error { e.transport.observe(opcode.SMSGTransferPending, []byte{1, 0, 0, 0}); return nil }
			case "later motion":
				e.beforeScopedWrite = func() error { e.transport.scope.MotionRevision++; return nil }
			case "different body":
				scope.SelfGuid++
			case "different connection":
				scope.ConnectionId += "replaced"
			case "nonempty":
				body = []byte{1}
			case "own newer victim", "foreign attack", "own damage", "foreign damage", "malformed attacker":
				actor := scope.SelfGuid
				if tc == "foreign attack" || tc == "foreign damage" {
					actor++
				}
				in := packet{opcode: opcode.SMSGAttackstart, body: binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, actor), old.TargetGUID+1)}
				if tc == "own damage" || tc == "foreign damage" {
					in.opcode = opcode.SMSGAttackerstateupdate
					in.body = append([]byte{0, 0, 0, 0}, scopePackedGUID(actor)...)
					in.body = append(in.body, scopePackedGUID(old.TargetGUID+1)...)
				}
				if tc == "malformed attacker" {
					in.body = []byte{1}
				}
				e.beforeScopedWrite = func() error { _, err := e.handlePacket(in); return err }
			case "new same-victim START", "ambiguous new START":
				e.beforeScopedWrite = func() error {
					e.beforeScopedWrite = nil
					replacement := modsession.WithMeleeStart(context.Background(), modsession.MeleeStart{Revision: old.Revision + 1, TargetGUID: old.TargetGUID})
					conn.fail = tc == "ambiguous new START"
					_, _, err := e.writeContext(replacement, opcode.CMSGAttackswing, swing)
					if conn.fail != (err != nil) {
						t.Fatal("unexpected replacement write", err)
					}
					conn.fail = false
					return nil
				}
			}
			_, entered, err := e.writeContext(ctx, opcode.CMSGAttackstop, body, scope)
			stops := 0
			for _, op := range conn.opcodes {
				if op == opcode.CMSGAttackstop {
					stops++
				}
			}
			switch tc {
			case "unchanged", "later motion", "foreign attack", "foreign damage":
				if err != nil || !entered || stops != 1 {
					t.Fatal("current own STOP", err, conn.opcodes)
				}
			default:
				if !modcb.PacketWasNotDispatched(err) || entered || stops != 0 {
					t.Fatal("superseded own STOP entered", err, conn.opcodes)
				}
			}
		})
	}
}
