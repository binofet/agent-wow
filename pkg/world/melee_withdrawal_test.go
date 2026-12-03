package world

import (
	"context"
	"testing"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestMeleeWithdrawalChecksPhysicalVisitAtFinalWrite(t *testing.T) {
	for _, tc := range []string{"unchanged", "later motion", "transfer", "different body", "different connection", "nonempty"} {
		t.Run(tc, func(t *testing.T) {
			conn := &scopeWriteConn{}
			e := scopeEngine(t, conn)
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
			}
			before := conn.writes
			_, _, err := e.writeContext(context.Background(), opcode.CMSGAttackstop, body, scope)
			switch tc {
			case "unchanged", "later motion":
				if err != nil || conn.writes != before+1 {
					t.Fatal("current own STOP", err, conn.writes)
				}
			default:
				if !modcb.PacketWasNotDispatched(err) || conn.writes != before {
					t.Fatal("invalid own STOP", err, conn.writes)
				}
			}
		})
	}
}
