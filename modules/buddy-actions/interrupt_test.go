package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestInterruptOptionAfterSettledApproach(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		spell, class, powerType uint32
		enemyX, approachRange   float32
	}{
		{"Kick", 1766, 4, 3, 8, 4.5},
		{"Counterspell", 2139, 8, 0, 34, 29.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, approach, ctx, advance := targetMovementFixture(t)
			self := f.world.Self
			self.ClassId, self.PowerType, self.Power = tc.class, tc.powerType, 1000
			self.UnitFlags = 0x80000
			learnSpells(s, tc.spell)
			enemy := encounterTestCreature(approach.TargetGuid, self.MapId)
			enemy.X, enemy.UnitFlags = tc.enemyX, 0x80000
			f.world.NearbyCreatures = []*worldv1.CreatureState{enemy}
			f.world.RequestedCreature = enemy
			f.lookupCreatures = map[uint64]*worldv1.CreatureState{enemy.Guid: enemy}
			approach.RangeYards = tc.approachRange
			for step := 0; step < 16; step++ {
				if _, err := s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, 1), wrapperspb.UInt64(1)); err != nil {
					t.Fatal(err)
				}
				st, err := s.ApproachTarget(ctx, approach)
				if err != nil {
					t.Fatal(err)
				}
				if st.GetTargetMovement().GetReady() {
					break
				}
				advance(200 * time.Millisecond)
			}
			if countPackets(f, opcode.MSGMoveStartForward) != 1 || countPackets(f, opcode.MSGMoveStop) != 1 ||
				!s.posEstimated || s.state.Moving || s.pos.x <= 0 || self.X != 0 {
				t.Fatalf("approach did not settle independently of the raw origin: current %v, raw %v", s.pos.x, self.X)
			}

			enemy.ActiveCast = &worldv1.CreatureCast{SpellId: 13952, Revision: 9, RemainingMs: 1600}
			getOption := func() *actionsv1.InterruptOption {
				t.Helper()
				view, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
				if err != nil {
					t.Fatal(err)
				}
				options := view.GetSupport().GetInterrupts()
				if len(options) != 1 || options[0].TargetGuid != enemy.Guid || options[0].SpellId != tc.spell ||
					options[0].CastRevision != 9 || !options[0].Healing {
					t.Fatalf("expected one option for the observed heal: %v", options)
				}
				return options[0]
			}
			cast := &actionsv1.InterruptCastRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
				TargetGuid: enemy.Guid, SpellId: tc.spell, CastRevision: 9}
			// The settled caster is near the spline's start. Its received
			// endpoint has moved out of interrupt range.
			enemy.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 200, AgeMs: 200,
				DestinationKnown: true, DestinationX: -tc.approachRange}
			if getOption().Ready {
				t.Fatal("the enemy spline endpoint is out of range from the current body")
			}
			if _, err := s.InterruptCast(ctx, cast); status.Code(err) != codes.FailedPrecondition || countPackets(f, opcode.CMSGCastSpell) != 0 {
				t.Fatalf("out-of-range enemy accepted: %v", err)
			}
			enemy.Trajectory = nil
			ready := getOption().Ready
			if _, err := s.InterruptCast(ctx, cast); err != nil || countPackets(f, opcode.CMSGCastSpell) != 1 || lastCast(f) != tc.spell {
				t.Fatalf("exact native interrupt did not enter: %v", err)
			}
			if !ready {
				t.Fatalf("cast entered from x=%.2f but option reported out of range from raw x=%.2f", s.pos.x, self.X)
			}
		})
	}
}

func TestInterruptOptionDiscardsSupersededCasterPosition(t *testing.T) {
	s, f, _, _ := supportPolicyInterruptRig(t)
	activateEncounterWriter(t, s, f)
	s.refreshPositionLocked(f.world)
	f.world.Self.PositionRevision++
	f.world.Self.X = 50
	view, err := s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if err != nil || len(view.GetSupport().GetInterrupts()) != 1 || view.Support.Interrupts[0].Ready {
		t.Fatal("superseded caster position marked the interrupt ready", view.GetSupport(), err)
	}
	s.state.MotionUnconfirmed = true
	view, err = s.EncounterObservation(context.Background(), &emptypb.Empty{})
	if err != nil || len(view.GetSupport().GetInterrupts()) != 0 {
		t.Fatal("uncertain motion exposed an interrupt option", view.GetSupport(), err)
	}
}

func TestExactKickIgnoresDamageGCDAndDoesNotReplayRejectedCast(t *testing.T) {
	s, f, enemy, _ := supportPolicyInterruptRig(t)
	s.nextAssist = s.now().Add(time.Second) // Kick is mechanically off the damage GCD.
	req := &actionsv1.InterruptCastRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: enemy.Guid, SpellId: 1766, CastRevision: 7}
	result, err := s.InterruptCast(context.Background(), req)
	if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGCastSpell || binary.LittleEndian.Uint32(f.packets[0].Payload[1:]) != 1766 || result.LastCastTargetGuid != enemy.Guid {
		t.Fatal("exact learned Kick unavailable while damage GCD is active", result, err, f.packets)
	}
	p := []byte{s.castCount}
	p = binary.LittleEndian.AppendUint32(p, 1766)
	p = append(p, 47)
	s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: p})
	if s.failedAssistTarget != 0 || s.failedAssistCastTarget != 0 {
		t.Fatal("failed interrupt blocked ordinary damage")
	}
	if _, err = s.InterruptCast(context.Background(), req); status.Code(err) != codes.FailedPrecondition || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("replayed exact enemy cast", err, f.packets)
	}
}

func TestExactInterruptRejectsDistantEndedStaleOrUnlearnedWithoutSubstitution(t *testing.T) {
	for name, change := range map[string]func(*worldv1.CreatureState, *actionsv1.InterruptCastRequest){
		"distant":        func(c *worldv1.CreatureState, r *actionsv1.InterruptCastRequest) { c.X = 30 },
		"ended":          func(c *worldv1.CreatureState, r *actionsv1.InterruptCastRequest) { c.ActiveCast.RemainingMs = 0 },
		"stale revision": func(c *worldv1.CreatureState, r *actionsv1.InterruptCastRequest) { r.CastRevision = 6 },
		"unlearned":      func(c *worldv1.CreatureState, r *actionsv1.InterruptCastRequest) { r.SpellId = 2139 },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, enemy, _ := supportPolicyInterruptRig(t)
			req := &actionsv1.InterruptCastRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: enemy.Guid, SpellId: 1766, CastRevision: 7}
			change(enemy, req)
			if _, err := s.InterruptCast(context.Background(), req); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
				t.Fatal("exact interrupt substituted an invalid choice", err, f.packets)
			}
		})
	}
}

func TestNativeTickDoesNotSelectInterruptEnemyOrRank(t *testing.T) {
	for _, mode := range []string{"idle", "following", "interaction_emergency", "expired_host_lease"} {
		t.Run(mode, func(t *testing.T) {
			s, f, enemy, advance := supportPolicyInterruptRig(t)
			f.world.Owner.Alive, f.world.Owner.Health = true, 100
			enemy.AttackVictimKnown, enemy.AttackVictimGuid = true, s.selfGUID
			enemy.X = 3
			switch mode {
			case "following":
				toggle(t, s, true)
			case "interaction_emergency":
				if _, err := s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "trade", LeaseMs: 30000}); err != nil {
					t.Fatal(err)
				}
			case "expired_host_lease":
				activateEncounterWriter(t, s, f)
				advance(encounterLeaseDuration)
			}
			for i := 0; i < 3; i++ {
				s.Tick(context.Background())
				advance(100 * time.Millisecond)
			}
			for _, packet := range f.packets {
				if packet.Opcode == opcode.CMSGCastSpell && binary.LittleEndian.Uint32(packet.Payload[1:]) == 1766 {
					t.Fatal("native scheduler independently selected Kick", s.stateLocked(), f.packets)
				}
			}
			w, _ := s.snapshot(context.Background())
			view := s.encounterSupportLocked(context.Background(), w, s.onlineHealingGroup(f.party.Group))
			if mode == "interaction_emergency" {
				if s.state.InteractionOwner != "trade" || len(view.Interrupts) != 0 {
					t.Fatal("native defense stole custody or claimed cast readiness", view, s.stateLocked())
				}
				if _, err := s.ReleaseInteraction(context.Background(), &actionsv1.InteractionRelease{Owner: "trade", Token: s.interactionToken}); err != nil {
					t.Fatal(err)
				}
				w, _ = s.snapshot(context.Background())
				view = s.encounterSupportLocked(context.Background(), w, s.onlineHealingGroup(f.party.Group))
			}
			if len(view.Interrupts) != 1 || !view.Interrupts[0].Ready || view.Interrupts[0].SpellId != 1766 || view.Interrupts[0].CastRevision != 7 {
				t.Fatal("removing native selection hid the exact learned interrupt", view)
			}
		})
	}
}
