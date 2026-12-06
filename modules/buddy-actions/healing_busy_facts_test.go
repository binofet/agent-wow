package buddyactions

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestBusyHealingCustodyRetainsFactualPatientsAndRanksWithoutCastReadiness(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	s.applySpellbookLocked(map[uint32]bool{2050: true})
	f.world.Owner.Health = 20
	if _, err := s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "loot", LeaseMs: 15000}); err != nil {
		t.Fatal(err)
	}
	view, err := s.HealingOptions(context.Background(), &emptypb.Empty{})
	if err != nil || view.Caster.Ready || view.Reason != "healing_caster_busy" || len(view.Patients) != 1 || len(view.Spells) != 1 || view.Patients[0].Guid != ownerGUID {
		t.Fatal("custody erased raw triage facts or invented readiness", view, err)
	}
	request := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: ownerGUID, SpellId: 2050}
	assertTypedPressAndServerRejection(t, s, f, request.SpellId, func() (*actionsv1.State, error) { return s.CastHeal(context.Background(), request) })
	if s.state.InteractionOwner != "loot" {
		t.Fatal("spell press stole the unrelated lease", s.stateLocked())
	}
}
