package buddyactions

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

func TestCorpseEntryAfterAnUnconfirmedLivingTransfer(t *testing.T) {
	// The living trigger in visit 1 was never correlated. The ghost is back on
	// the same exterior map in visit 3 with a separate, current corpse query.
	for _, mode := range []string{"written", "unknown", "same visit", "foreign connection", "old motion", "no source", "foreign session", "pending follow", "changed before trigger"} {
		t.Run(mode, func(t *testing.T) {
			s, f, v := corpseEntranceRig(t)
			f.world.VisitRevision = 3
			s.encounterVisit.revision = 3
			s.encounterVisit.bound = true
			seedSyntheticPortalWorldScope(f, 11)
			f.world.SelfMotionAuthority.TransportScope.MotionRevision = 3
			f.portalCoreScope.MotionRevision = 3
			source := clonePortalScope(f.portalCoreScope)
			source.VisitRevision, source.MotionRevision = 9, 1
			op := &actionsv1.AreaTriggerOperation{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1, TriggerId: v.ID, DestinationMapId: v.DestinationMap,
				Phase: "source_visit_ended_transfer_unconfirmed", Pending: true, TransportWritten: mode != "unknown", TransportUnknown: mode == "unknown", SourceScope: source}
			s.areaTrigger.operation = op
			switch mode {
			case "same visit":
				op.VisitId = 3
			case "foreign connection":
				source.ConnectionId = "former"
			case "old motion":
				source.MotionRevision = 3
			case "no source":
				op.SourceScope = nil
			case "foreign session":
				op.SessionId = "former"
			case "pending follow":
				s.followPortal.notified = true
			case "changed before trigger":
				f.onClock = func() { s.areaTrigger.operation = &actionsv1.AreaTriggerOperation{Pending: true, VisitId: 3} }
			}
			before := proto.Clone(op)
			q := corpseEntranceRequest(s, f, v)
			got, err := s.ApproachCorpse(context.Background(), q)
			if mode == "written" || mode == "unknown" {
				if err != nil || !got.GetRecovery().GetCorpseEntryWritten() || countOpcode(f, opcode.CMSGAreatrigger) != 1 || countOpcode(f, opcode.MSGMoveStop) != 1 {
					t.Fatalf("fresh death entry blocked: %v, packets %v", err, len(f.packets))
				}
				q.ExpectedPositionRevision = f.world.Self.PositionRevision
				s.ApproachCorpse(context.Background(), q)
				if countOpcode(f, opcode.CMSGAreatrigger) != 1 {
					t.Fatal("repeated entry")
				}
			} else if err == nil || countOpcode(f, opcode.CMSGAreatrigger) != 0 {
				t.Fatal("unproven departure authorized a new trigger", err)
			}
			if !proto.Equal(before, op) || mode != "changed before trigger" && s.areaTrigger.operation != op {
				t.Fatal("original living transfer lost or promoted")
			}
		})
	}
}
