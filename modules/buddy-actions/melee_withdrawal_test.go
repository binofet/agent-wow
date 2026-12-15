package buddyactions

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func withdrawalContext(visit uint64) context.Context {
	ctx := modcb.WithPolicyEncounterAccess(modcb.WithPolicySpell(context.Background(), strings.Repeat("b", 64)), testEncounterKey, visit)
	md, _ := metadata.FromOutgoingContext(ctx)
	return metadata.NewIncomingContext(context.Background(), md)
}

type refuseWithdrawal struct{ sessionAPI }

func (r refuseWithdrawal) SendPacket(ctx context.Context, packet *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	if packet.Opcode == opcode.CMSGAttackstop {
		return nil, modcb.PacketNotDispatchedError("test physical admission rejected before write")
	}
	return r.sessionAPI.SendPacket(ctx, packet, opts...)
}

func TestWithdrawingExactMissingMeleeVictim(t *testing.T) {
	for _, mode := range []string{"ordered", "ambiguous", "unsent", "older revision", "different target", "other visit", "other body", "changed Core visit", "unbound World scope", "movement lease", "new swing"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, _ := followAfterUnknownSwing(t)
			old := state(t, s).GetLastMeleeOperation()
			if !old.TransportWritten || old.OperationRevision == 0 {
				t.Fatal("written START missing its identity", old)
			}
			originalCreature := f.world.RequestedCreature
			f.lookupCreatures = map[uint64]*worldv1.CreatureState{}
			f.world.RequestedCreature = nil
			ctx := withdrawalContext(r.VisitId)
			r.Stop, r.ExpectedStartRevision = true, old.OperationRevision
			switch mode {
			case "older revision":
				r.ExpectedStartRevision++
			case "different target":
				r.TargetGuid++
			case "other visit":
				r.VisitId++
			case "changed Core visit":
				f.world.SelfMotionAuthority.TransportScope.VisitRevision++
			case "unbound World scope":
				f.world.SelfMotionAuthority.VisitRevision++
			case "other body":
				r.SelfGuid++
			case "movement lease":
				s.movementOwner = movementOwner{owner: "task:other", token: "other", until: s.now().Add(time.Minute)}
			case "unsent":
				s.session = refuseWithdrawal{s.session}
			case "ambiguous":
				f.failSend, f.failSendOpcode = true, opcode.CMSGAttackstop
			}
			out, err := s.Melee(ctx, r)
			switch mode {
			case "ordered", "ambiguous", "new swing":
				if err != nil || countPackets(f, opcode.CMSGAttackstop) != 1 || len(f.packets[len(f.packets)-1].Payload) != 0 {
					t.Fatal("expected one ordinary empty STOP", err, f.packets)
				}
			default:
				if err == nil || countPackets(f, opcode.CMSGAttackstop) != 0 || !state(t, s).AutoAttackRequested || !proto.Equal(old, state(t, s).LastMeleeOperation) {
					t.Fatal("refusal changed original custody", err, state(t, s))
				}
				if mode == "unsent" && (!modcb.PacketWasNotDispatched(err) || state(t, s).GetLastMeleeWithdrawal().GetPhase() != "not_dispatched") {
					t.Fatal("known unsent STOP lost", err)
				}
				return
			}
			rec := out.LastMeleeWithdrawal
			if !proto.Equal(old, out.LastMeleeOperation) || !proto.Equal(old, rec.GetStart()) || rec.GetServerStopObserved() || rec.StopTransportUnknown != (mode == "ambiguous") || rec.StopWritten != (mode != "ambiguous") {
				t.Fatal("original START and withdrawal incorrectly joined", old, rec, out.LastMeleeOperation)
			}
			if _, err = s.Melee(ctx, r); err == nil || countPackets(f, opcode.CMSGAttackstop) != 1 {
				t.Fatal("duplicate withdrawal", err)
			}
			if mode == "new swing" {
				r.Stop, r.ExpectedStartRevision = false, 0
				f.lookupCreatures[r.TargetGuid] = originalCreature
				// A new START press for the withdrawn victim is Lua's to make. It
				// gets its own identity; a late realm START for that victim stays
				// with the withdrawal and is not guessed onto this press.
				again, err := s.Melee(ctx, r)
				if err != nil || again.LastMeleeOperation.OperationRevision == old.OperationRevision || countPackets(f, opcode.CMSGAttackswing) != 2 {
					t.Fatal("a new same-target START press was refused or reused the old identity", err, again)
				}
				other := proto.Clone(originalCreature).(*worldv1.CreatureState)
				other.Guid++
				f.lookupCreatures[other.Guid] = other
				r.TargetGuid = other.Guid
				if _, err = s.Melee(ctx, r); err != nil {
					t.Fatal("new target START", err)
				}
				deliverMeleeReceipt(t, s, opcode.SMSGAttackstop, meleeReceiptStop(s.selfGUID, old.TargetGuid, 0))
				next := state(t, s)
				if !next.LastMeleeWithdrawal.ServerStopObserved || !next.AutoAttackRequested || next.LastMeleeOperation.TargetGuid != other.Guid || next.LastMeleeOperation.OperationRevision == old.OperationRevision {
					t.Fatal("old realm STOP replaced the new request", next)
				}
				acknowledgeExactMeleeStart(t, s, other.Guid)
				r.Stop, r.ExpectedStartRevision = true, old.OperationRevision
				if _, err = s.Melee(ctx, r); err == nil || countPackets(f, opcode.CMSGAttackstop) != 1 || !state(t, s).AutoAttacking {
					t.Fatal("prior revision withdrew a newer active swing", err)
				}
				return
			}
			lease := &actionsv1.IdleInteractionRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: r.VisitId, Owner: "exploration", LeaseMs: 30000}
			travel, err := s.AcquireIdleInteraction(context.Background(), lease)
			if mode == "ordered" {
				if err != nil || travel.GetToken() == "" || out.AutoAttacking || out.AutoAttackRequested || out.AutoAttackUnconfirmed {
					t.Fatal("definite own withdrawal did not free ordinary travel", err, out.GetReason())
				}
				if _, err = s.ReleaseInteraction(context.Background(), &actionsv1.InteractionRelease{Owner: "exploration", Token: travel.Token}); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !out.AutoAttackUnconfirmed {
				t.Fatal("ambiguous STOP admitted travel", out)
			}
			acknowledgeExactMeleeStart(t, s, r.TargetGuid)
			if later := state(t, s); !later.AutoAttacking || !later.AutoAttackUnconfirmed || !proto.Equal(old, later.LastMeleeOperation) {
				t.Fatal("late real START lacked custody", later)
			}
			if _, err = s.Melee(ctx, r); err == nil || countPackets(f, opcode.CMSGAttackstop) != 1 {
				t.Fatal("replayed after late START", err)
			}
			deliverMeleeReceipt(t, s, opcode.SMSGAttackstop, meleeReceiptStop(s.selfGUID, r.TargetGuid+100, 0))
			if unrelated := state(t, s); !unrelated.AutoAttacking || !unrelated.AutoAttackUnconfirmed || unrelated.AutoAttackTargetGuid != r.TargetGuid || unrelated.LastMeleeWithdrawal.ServerStopObserved {
				t.Fatal("unrelated STOP released the late own swing", unrelated)
			}
			deliverMeleeReceipt(t, s, opcode.SMSGAttackstop, meleeReceiptStop(s.selfGUID, r.TargetGuid, 0))
			ended := state(t, s)
			if !ended.LastMeleeWithdrawal.ServerStopObserved || ended.LastMeleeWithdrawal.StopTransportUnknown != (mode == "ambiguous") || ended.AutoAttackRequested || ended.AutoAttackUnconfirmed || ended.AutoAttacking || !proto.Equal(old, ended.LastMeleeOperation) {
				t.Fatal("wrong final realm evidence", ended)
			}
		})
	}
}

func TestGoToWithdrawsPreviouslyWrittenMeleeRequestBeforeTravel(t *testing.T) {
	for _, outcome := range []string{"written", "refused before dispatch", "uncertain write"} {
		t.Run(outcome, func(t *testing.T) { checkTravelWithdrawal(t, outcome) })
	}
}

func checkTravelWithdrawal(t *testing.T, outcome string) {
	t.Helper()
	p := newInstanceEntryPolicyFixture(t)
	s, f := p.s, p.f
	learnSpells(s, autoAttack)
	self := f.world.Self
	f.world.RequestedCreature = &worldv1.CreatureState{Guid: enemyGUID, Present: true, MapKnown: true, MapId: self.MapId, PositionKnown: true, X: self.X + 2, Y: self.Y, Z: self.Z, AliveKnown: true, Alive: true, HealthKnown: true, Health: 10, MaxHealth: 10, UnitFlagsKnown: true}
	start := &actionsv1.MeleeRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: f.world.VisitRevision, TargetGuid: enemyGUID}
	ctx := withdrawalContext(start.VisitId)
	if _, err := s.Melee(ctx, start); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		p.advance(500 * time.Millisecond)
		if _, err := s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, start.VisitId), wrapperspb.UInt64(start.VisitId)); err != nil {
			t.Fatal(err)
		}
	}
	f.world.RequestedCreature = nil
	old := state(t, s).LastMeleeOperation
	p.command(goToCommand(p, 12))
	p.dispatch("instance_entry_status")
	a := p.action("melee_stop")
	if p.decision.Output["actionRequestId"] != "trip-1:withdraw:"+fmt.Sprint(old.OperationRevision) || a["expectedStartRevision"] != fmt.Sprint(old.OperationRevision) || a["targetGuid"] != fmt.Sprint(enemyGUID) {
		t.Fatal("uncorrelated travel withdrawal", a)
	}
	id := p.reserve()
	if outcome == "refused before dispatch" {
		before := map[string]any{"capability": "melee_stop", "policy_request_id": p.decision.Output["actionRequestId"], "admissionRejected": true, "transport_written": false, "error": "incompatible action descriptor"}
		_, err := p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: s.sessionID, ActionID: id, Outcome: behavior.ActionNotDispatched, NeverDispatched: true, Payload: before}})
		if err != nil {
			t.Fatal(err)
		}
		result := p.step()["task"].(map[string]any)
		if result["reason"] != "incompatible action descriptor" || p.currentTask() != nil || countPackets(f, opcode.CMSGAttackstop) != 0 || !state(t, s).AutoAttackRequested {
			t.Fatal("rejected withdrawal lost identity or allowed travel", result)
		}
		return
	}
	if outcome == "uncertain write" {
		f.failSend, f.failSendOpcode = true, opcode.CMSGAttackstop
	}
	stop := &actionsv1.MeleeRequest{Stop: true}
	instanceEntryPolicyDecode(t, a, stop, "sessionId", "selfGuid", "visitId", "targetGuid", "expectedStartRevision")
	stop.Stop = true
	written, err := s.Melee(ctx, stop)
	if outcome == "uncertain write" {
		if err != nil || !written.GetLastMeleeWithdrawal().GetStopTransportUnknown() {
			t.Fatal("unknown STOP result", written, err)
		}
		fault := map[string]any{"capability": "melee_stop", "self_guid": a["selfGuid"], "visit_id": a["visitId"], "target_guid": a["targetGuid"], "enabled": false, "expected_start_revision": a["expectedStartRevision"], "phase": "transport_unconfirmed_no_retry", "transport_written": false, "effect_observed": false}
		if _, err = p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: s.sessionID, ActionID: id, Outcome: behavior.ActionUnknown, Payload: fault}}); err != nil {
			t.Fatal(err)
		}
		p.step()
		if _, err = p.vm.Reload(t.Context(), p.source, p.vm.Status().Revision); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			out := p.step()
			if out["action"] != nil || p.currentTask()["uncertain"] == nil || p.s.interactionToken != "" || countPackets(f, opcode.CMSGAttackstop) != 1 {
				t.Fatal("unknown withdrawal crossed reload or opened travel", out["task"])
			}
		}
		return
	}
	if err != nil || !written.GetLastMeleeWithdrawal().GetStopWritten() {
		t.Fatal("real typed stop", err, written)
	}
	body := map[string]any{"capability": "melee_stop", "self_guid": a["selfGuid"], "visit_id": a["visitId"], "target_guid": a["targetGuid"], "enabled": false, "expected_start_revision": a["expectedStartRevision"], "phase": "client_withdrawal_written", "transport_written": true, "effect_observed": false}
	if _, err = p.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: s.sessionID, ActionID: id, Outcome: behavior.ActionSettledUnverified, Payload: body}}); err != nil {
		t.Fatal(err)
	}
	p.dispatch("instance_entry_status")
	lease := p.dispatch("acquire_idle_interaction").(*actionsv1.InteractionLease)
	if lease.GetToken() == "" || !proto.Equal(old, state(t, s).LastMeleeOperation) || countPackets(f, opcode.CMSGAttackstop) != 1 || countPackets(f, opcode.CMSGAttackswing) != 1 {
		t.Fatal("destination did not acquire after one bound STOP", lease)
	}
}

// A START whose one write returned an uncertain transport result may or may
// not have reached the realm. Lua may withdraw it with a distinct STOP press
// naming its revision (AGENTS.md: an earlier UNKNOWN never vetoes a new
// press). The START itself is never replayed and keeps its original receipt;
// the withdrawal reports the STOP's own outcome.
func TestUncertainStartTransportCanBeWithdrawnByADistinctStop(t *testing.T) {
	for _, mode := range []string{"before expiry", "after expiry", "older revision", "stop also uncertain"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, ctx, advance := leasedMeleeFixture(t)
			seedSyntheticPortalWorldScope(f, 9)
			f.failSend, f.failSendOpcode = true, opcode.CMSGAttackswing
			start, err := s.Melee(ctx, r)
			if err != nil || start.LastMeleeOperation.TransportWritten || !start.AutoAttackUnconfirmed || start.LastMeleeOperation.OperationRevision == 0 {
				t.Fatal("expected a genuinely uncertain first write", start, err)
			}
			f.failSend = false
			if mode != "before expiry" {
				for i := 0; i < 8; i++ {
					advance(500 * time.Millisecond)
					if _, err = s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, r.VisitId), wrapperspb.UInt64(r.VisitId)); err != nil {
						t.Fatal(err)
					}
				}
			}
			original := state(t, s).LastMeleeOperation
			swings := countPackets(f, opcode.CMSGAttackswing)
			r.Stop, r.ExpectedStartRevision = true, original.OperationRevision
			switch mode {
			case "older revision":
				r.ExpectedStartRevision++
			case "stop also uncertain":
				f.failSend, f.failSendOpcode = true, opcode.CMSGAttackstop
			}
			out, err := s.Melee(ctx, r)
			if countPackets(f, opcode.CMSGAttackswing) != swings {
				t.Fatal("the uncertain START was replayed", f.packets)
			}
			if mode == "older revision" {
				if err == nil || countPackets(f, opcode.CMSGAttackstop) != 0 || !proto.Equal(original, state(t, s).LastMeleeOperation) || state(t, s).LastMeleeWithdrawal != nil {
					t.Fatal("a STOP naming another START was written", err, state(t, s))
				}
				return
			}
			if err != nil || countPackets(f, opcode.CMSGAttackstop) != 1 || len(f.packets[len(f.packets)-1].Payload) != 0 {
				t.Fatal("expected one ordinary empty STOP", err, f.packets)
			}
			w := out.LastMeleeWithdrawal
			if w == nil || !proto.Equal(w.Start, original) || w.Start.TransportWritten {
				t.Fatal("the withdrawal lost the START's original uncertain receipt", w, original)
			}
			if !proto.Equal(original, out.LastMeleeOperation) {
				t.Fatal("the withdrawal rewrote the START's receipt", out.LastMeleeOperation, original)
			}
			if mode == "stop also uncertain" {
				if w.StopWritten || !w.StopTransportUnknown || w.Phase != "withdrawal_transport_unknown_no_retry" {
					t.Fatal("an uncertain STOP was reported as written", w)
				}
			} else if !w.StopWritten || w.StopTransportUnknown || w.Phase != "client_withdrawal_written" || out.AutoAttackRequested {
				t.Fatal("a written STOP was not reported factually", w, out)
			}
			if _, err = s.Melee(ctx, r); err == nil || countPackets(f, opcode.CMSGAttackstop) != 1 {
				t.Fatal("the same withdrawal was written twice", err, f.packets)
			}
		})
	}
}

func TestOldWithdrawalCannotStopLaterStartOnSameCreature(t *testing.T) {
	s, f, r, advance := followAfterUnknownSwing(t)
	ctx := withdrawalContext(r.VisitId)
	ask := proto.Clone(r).(*actionsv1.MeleeRequest)
	ask.Stop, ask.ExpectedStartRevision = true, state(t, s).LastMeleeOperation.OperationRevision
	if _, err := s.Melee(ctx, ask); err != nil {
		t.Fatal(err)
	}
	deliverMeleeReceipt(t, s, opcode.SMSGAttackstop, meleeReceiptStop(s.selfGUID, r.TargetGuid, 0))
	next, err := s.Melee(ctx, r)
	if err != nil || next.GetLastMeleeOperation().GetOperationRevision() == ask.ExpectedStartRevision {
		t.Fatal("fresh same-target START lacked a new identity", err, next)
	}
	for range 8 {
		advance(500 * time.Millisecond)
		if _, err = s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, r.VisitId), wrapperspb.UInt64(r.VisitId)); err != nil {
			t.Fatal(err)
		}
	}
	current := state(t, s).LastMeleeOperation
	if current.Phase != "outcome_unconfirmed_no_retry" || !current.TransportWritten {
		t.Fatal("fixture must reach second unacknowledged START", current)
	}
	if _, err = s.Melee(ctx, ask); err == nil || countPackets(f, opcode.CMSGAttackstop) != 1 || !proto.Equal(current, state(t, s).LastMeleeOperation) || !state(t, s).AutoAttackRequested {
		t.Fatal("older request withdrew the newer same-target swing", err)
	}
	ask.ExpectedStartRevision = current.OperationRevision
	if out, err := s.Melee(ctx, ask); err != nil || !out.GetLastMeleeWithdrawal().GetStopWritten() || countPackets(f, opcode.CMSGAttackstop) != 2 {
		t.Fatal("current exact request", err, out)
	}
}
