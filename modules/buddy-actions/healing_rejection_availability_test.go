package buddyactions

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestExactHealRejectionAllowsDistinctSelfPressAndReconcilesOriginalToken(t *testing.T) {
	s, f, _ := startHealReceipt(t, false)
	originalRevision := s.castPresses[0].view.OperationRevision
	deliverHealReceiptPacket(t, s, opcode.SMSGCastFailed, healingRejectionPacket(opcode.SMSGCastFailed, s.selfGUID, s.castCount, healReceiptSpell).Payload)
	originalCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("a", 64)))
	prior := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: ownerGUID, SpellId: healReceiptSpell}
	if out, err := s.CastHeal(originalCtx, prior); err != nil || len(f.packets) != 1 || out.GetLastSpellOperation().GetOperationRevision() != originalRevision || out.GetLastSpellOperation().GetPhase() != "server_rejected_no_replay" {
		t.Fatal("same operation was replayed", out, err)
	}
	changed := &actionsv1.CastHealRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: s.selfGUID, SpellId: healReceiptSpell}
	if _, err := s.CastHeal(originalCtx, changed); status.Code(err) != codes.InvalidArgument || len(f.packets) != 1 {
		t.Fatal("same operation changed its packet", err)
	}
	f.world.Self.Health = 20
	freshCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("b", 64)))
	assertTypedPressAndServerRejection(t, s, f, changed.SpellId, func() (*actionsv1.State, error) { return s.CastHeal(freshCtx, changed) })
	if f.world.Self.Health != 20 || s.castPresses[0].view.OperationRevision != originalRevision || len(s.castPresses) != 2 {
		t.Fatal("new button invented health or erased original result", s.stateLocked())
	}
}

func TestExactHealUnknownTransportKeepsCastWindowDespiteElapsedGCD(t *testing.T) {
	s, f, advance := startHealReceipt(t, true)
	s.UseHostStandingHealing()
	f.world.Self.Health = 20
	advance(2 * time.Second)
	options, err := s.HealingOptions(context.Background(), &emptypb.Empty{})
	if err != nil || options.Caster.Ready || !s.state.CastPending || s.supportOp.view.Phase != "transport_unconfirmed_no_retry" || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("an ambiguous first write was replayed or cleared by the shorter GCD", options, err, s.stateLocked())
	}
}
