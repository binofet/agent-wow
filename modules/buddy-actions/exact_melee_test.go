package buddyactions

import (
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func exactMeleeFixture(t *testing.T) (*Service, *fakeSession, *actionsv1.MeleeRequest, func(time.Duration)) {
	t.Helper()
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	learnSpells(s, autoAttack)
	self := f.world.Self
	self.ChannelObjectKnown, self.ChannelSpellKnown = true, true
	self.BaseAttackTimeKnown, self.BaseAttackTimeMs = true, 2000
	self.CombatReachKnown, self.CombatReach = true, 1.5
	self.Mainhand = &worldv1.EquippedWeapon{
		SlotKnown: true, ItemGuid: 0x4000000000000042, MetadataKnown: true, Entry: 2092,
		DurabilityKnown: true, Durability: 10, MaxDurability: 10,
	}
	s.weaponQueries[2092] = true
	encounterTestPacket(t, s, opcode.SMSGItemQuerySingleResponse, weaponQueryFixture(2092, 15, 13))
	f.world.RequestedCreature = &worldv1.CreatureState{
		Guid: enemyGUID, Present: true, MapKnown: true, PositionKnown: true, X: 4.5,
		HealthKnown: true, Health: 50, MaxHealth: 100, AliveKnown: true, Alive: true, UnitFlagsKnown: true,
		AttackVictimKnown: true, AttackVictimGuid: ownerGUID, CombatReachKnown: true, CombatReach: 1.5,
	}
	encounterTestPacket(t, s, opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	f.world.VisitRevision = 1
	return s, f, &actionsv1.MeleeRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: enemyGUID, VisitId: 1}, advance
}

func exactMeleeContext() context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("a", 64)))
}

func acknowledgeExactMeleeStart(t *testing.T, s *Service, target uint64) {
	t.Helper()
	p := binary.LittleEndian.AppendUint64(nil, s.selfGUID)
	encounterTestPacket(t, s, opcode.SMSGAttackstart, binary.LittleEndian.AppendUint64(p, target))
}

func TestExactMeleeStartsOnceAndStopsAcknowledgedOwnTargetAfterLoss(t *testing.T) {
	s, f, request, _ := exactMeleeFixture(t)
	ctx := exactMeleeContext()
	st, err := s.Melee(ctx, request)
	op := st.GetLastMeleeOperation()
	if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing ||
		len(f.packets[0].Payload) != 8 || binary.LittleEndian.Uint64(f.packets[0].Payload) != enemyGUID ||
		!st.GetAutoAttackRequested() || st.GetAutoAttacking() || !op.GetEnabled() || op.GetVisitId() != request.VisitId ||
		!op.GetTransportWritten() || op.GetPhase() != "waiting_server" {
		t.Fatalf("start = %v, %v, packets %v", st, err, f.packets)
	}
	request.Stop = true
	// A STOP before the realm acknowledged any swing is written and withdraws
	// the request: the realm answers a STOP only when it had a victim.
	st, err = s.Melee(ctx, request)
	if err != nil || len(f.packets) != 2 || f.packets[1].Opcode != opcode.CMSGAttackstop || st.AutoAttackRequested || st.AutoAttackUnconfirmed ||
		st.LastMeleeOperation.Phase != "outcome_unconfirmed_no_retry" || st.MeleePresses[0].Phase != "waiting_server" {
		t.Fatal("a STOP before acknowledgement was refused or waits for an answer that cannot come", err, st, f.packets)
	}
	// A late realm START still settles the START press's own receipt.
	acknowledgeExactMeleeStart(t, s, enemyGUID)
	if st := s.stateLocked(); !st.AutoAttacking || st.MeleePresses[0].Phase != "confirmed_attack_start" {
		t.Fatal("late START lost its own receipt", st)
	}
	f.world.RequestedCreature = nil
	request.TargetGuid++
	if _, err := s.Melee(ctx, request); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 2 {
		t.Fatal("an unrelated GUID stopped the acknowledged attack", err, f.packets)
	}
	request.TargetGuid = enemyGUID
	st, err = s.Melee(ctx, request)
	op = st.GetLastMeleeOperation()
	if err != nil || len(f.packets) != 3 || f.packets[2].Opcode != opcode.CMSGAttackstop || len(f.packets[2].Payload) != 0 ||
		!st.GetAutoAttacking() || !st.GetAutoAttackUnconfirmed() || op.GetEnabled() || op.GetTargetGuid() != enemyGUID ||
		!op.GetTransportWritten() || op.GetPhase() != "waiting_server" || len(f.lookups) != 1 {
		t.Fatalf("exact stop = %v, %v, packets %v; lookups %v", st, err, f.packets, f.lookups)
	}
}

func TestExactMeleeStartRejectsUnqualifiedRequestWithoutWrites(t *testing.T) {
	for _, name := range []string{
		"malformed token", "wrong visit", "wrong body", "unlearned", "control lost", "dead caster", "mounted caster", "dead target", "wrong target map", "protected",
	} {
		t.Run(name, func(t *testing.T) {
			s, f, request, _ := exactMeleeFixture(t)
			ctx := exactMeleeContext()
			self, target := f.world.Self, f.world.RequestedCreature
			want := codes.FailedPrecondition
			switch name {
			case "malformed token":
				ctx, want = metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("z", 64))), codes.PermissionDenied
			case "wrong visit":
				f.world.VisitRevision++
			case "wrong body":
				request.SelfGuid++
			case "unlearned":
				learnSpells(s, smite)
			case "control lost":
				s.clientControlLost = true
			case "dead caster":
				self.Alive, self.Health = false, 0
			case "mounted caster":
				self.UnitFlags |= 0x08000000
			case "dead target":
				target.Alive, target.Health = false, 0
			case "wrong target map":
				target.MapId++
			case "protected":
				encounterTestPacket(t, s, opcode.SMSGAuraUpdate, sheepAura(enemyGUID, 9, 118, 20000))
			}
			if _, err := s.Melee(ctx, request); status.Code(err) != want || len(f.packets) != 0 {
				t.Fatalf("unqualified start: %v, packets %v", err, f.packets)
			}
		})
	}
}

func TestExactMeleeStopRequiresItsOwnVisitAndDoesNotRetry(t *testing.T) {
	t.Run("stale own ACK after transfer", func(t *testing.T) {
		s, f, request, _ := exactMeleeFixture(t)
		acknowledgeExactMeleeStart(t, s, enemyGUID)
		encounterTestPacket(t, s, opcode.SMSGNewWorld, make([]byte, 20))
		f.world.VisitRevision, request.VisitId, request.Stop = 2, 2, true
		// The old visit's acknowledgement is gone; the STOP is written and does
		// not wait for an answer the realm has no reason to send.
		st, err := s.Melee(exactMeleeContext(), request)
		if err != nil || len(f.packets) != 1 || st.AutoAttackUnconfirmed || st.LastMeleeOperation.Phase != "outcome_unconfirmed_no_retry" {
			t.Fatal("a current STOP after transfer", err, st, f.packets)
		}
	})
	for _, stop := range []bool{false, true} {
		name := "start"
		if stop {
			name = "stop"
		}
		t.Run("ambiguous "+name, func(t *testing.T) {
			s, f, request, advance := exactMeleeFixture(t)
			if stop {
				acknowledgeExactMeleeStart(t, s, enemyGUID)
			}
			request.Stop, f.failSend = stop, true
			st, err := s.Melee(exactMeleeContext(), request)
			op := st.GetLastMeleeOperation()
			if err != nil || len(f.packets) != 1 || op.GetTransportWritten() || op.GetPhase() != "transport_unconfirmed_no_retry" || !st.GetAutoAttackUnconfirmed() {
				t.Fatalf("ambiguous %s repeated or was confirmed: %v, %v, packets %v", name, st, err, f.packets)
			}
			advance(3 * time.Second)
			// Go never replays the uncertain press. A new Lua press is written
			// once with its own identity; the first keeps its receipt.
			f.failSend = false
			again, err := s.Melee(exactMeleeContext(), request)
			if err != nil || len(f.packets) != 2 || again.LastMeleeOperation.OperationRevision == op.OperationRevision {
				t.Fatalf("a new %s press after an uncertain one: %v, %v", name, err, f.packets)
			}
			first := again.MeleePresses[len(again.MeleePresses)-2]
			if first.OperationRevision != op.OperationRevision || first.TransportWritten || first.Phase != "outcome_unconfirmed_no_retry" {
				t.Fatalf("the uncertain %s lost its own receipt: %v", name, first)
			}
		})
	}
}

func TestExactMeleeStartsWhileCasterAndTargetMoveWithoutStoppingEither(t *testing.T) {
	for _, age := range []uint64{500, 1500} {
		t.Run(encounterGUID(age), func(t *testing.T) {
			s, f, request, _ := exactMeleeFixture(t)
			s.state.Moving = true
			f.world.Self.MovementFlags = 1
			target := f.world.RequestedCreature
			target.X = 3
			target.MovementFlags = 0x08000001
			target.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 1000, AgeMs: age, DestinationKnown: true, DestinationX: 4}
			out, err := s.Melee(exactMeleeContext(), request)
			if err != nil || !out.GetMoving() || !out.GetAutoAttackRequested() || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing || !out.GetLastMeleeOperation().GetTransportWritten() {
				t.Fatalf("ordinary movement prevented exact swing: %+v %v %v", out, err, f.packets)
			}
		})
	}
}

func TestExactMeleeStartDoesNotConfuseAttackAdmissionWithHitGeometry(t *testing.T) {
	for _, mode := range []string{"out of range", "behind caster", "unknown pose", "unknown weapon", "unarmed", "unknown stance", "animal form", "pacified and disarmed", "unknown attack time", "cyclic", "transport", "unknown endpoint", "nonfinite endpoint", "self falling", "self swimming", "traveling"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, _ := exactMeleeFixture(t)
			self, target := f.world.Self, f.world.RequestedCreature
			target.MovementFlags = 0x08000001
			target.Trajectory = &worldv1.CreatureTrajectory{Known: true, DurationMs: 1000, AgeMs: 500, DestinationKnown: true, DestinationX: 3}
			switch mode {
			case "out of range":
				target.X = 100
			case "behind caster":
				target.X = -3
			case "unknown pose":
				self.PositionKnown, target.PositionKnown = false, false
			case "unknown weapon":
				self.Mainhand.DurabilityKnown = false
			case "unarmed":
				self.Mainhand = nil
			case "unknown stance":
				self.ShapeshiftFormKnown = false
			case "animal form":
				self.ShapeshiftForm = 1
			case "pacified and disarmed":
				self.UnitFlags |= 0x20000 | 0x200000
			case "unknown attack time":
				self.BaseAttackTimeKnown = false
			case "cyclic":
				target.Trajectory.Cyclic = true
			case "transport":
				target.Trajectory.TransportRelative = true
			case "unknown endpoint":
				target.Trajectory.DestinationKnown = false
			case "nonfinite endpoint":
				target.Trajectory.DestinationX = float32(math.Inf(1))
			case "self falling":
				self.MovementFlags = 0x2000
			case "self swimming":
				self.MovementFlags = 0x200000
			case "traveling":
				s.state.Traveling = true
			}
			out, err := s.Melee(exactMeleeContext(), request)
			if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing || !out.GetLastMeleeOperation().GetTransportWritten() || out.GetLastMeleeOperation().GetPhase() != "waiting_server" || out.GetAutoAttacking() {
				t.Fatalf("attack admission invented hit readiness or confirmation: %v %v %v", out, err, f.packets)
			}
		})
	}
}

func TestEncounterMeleeReadinessMeansAttackStartNotHitReadiness(t *testing.T) {
	s, f, request, _ := exactMeleeFixture(t)
	target := f.world.RequestedCreature
	target.X = -100
	target.DynamicFlagsKnown = true
	f.world.NearbyCreatures = []*worldv1.CreatureState{target}
	s.state.Moving = true
	f.world.Self.MovementFlags = 1
	view := encounterTestRead(t, s, f).Targets[encounterGUID(request.TargetGuid)]
	if view == nil || !view.MeleeReady || view.X != -100 {
		t.Fatal("attack-start readiness improperly depends on facing or range, or geometry was lost", view)
	}
	s.clientControlLost = true
	view = encounterTestRead(t, s, f).Targets[encounterGUID(request.TargetGuid)]
	if view == nil || view.MeleeReady {
		t.Fatal("actual control loss admitted an attack start", view)
	}
}

// Live 13 Dec: Warsong Gulch Lua runners (dev/task-runtime) could not start
// auto-attack on players because Melee required the attached host's token.
func TestExactMeleeStartsForAnExternalLuaRunnerWithoutToken(t *testing.T) {
	s, f, request, _ := exactMeleeFixture(t)
	st, err := s.Melee(context.Background(), request)
	op := st.GetLastMeleeOperation()
	if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing ||
		binary.LittleEndian.Uint64(f.packets[0].Payload) != enemyGUID || !op.GetTransportWritten() || op.GetPhase() != "waiting_server" {
		t.Fatalf("untokened start = %v, %v, packets %v", st, err, f.packets)
	}
	acknowledgeExactMeleeStart(t, s, enemyGUID)
	request.Stop = true
	if st, err = s.Melee(context.Background(), request); err != nil || len(f.packets) != 2 || f.packets[1].Opcode != opcode.CMSGAttackstop {
		t.Fatalf("untokened stop = %v, %v, packets %v", st, err, f.packets)
	}
}

// Live 14 Dec, match 6: on an encounter-host profile every untokened runner
// press was refused "active Lua owner for the current encounter required".
func TestExactMeleeExternalRunnerOnEncounterHostProfile(t *testing.T) {
	s, f, request, _ := exactMeleeFixture(t)
	if err := s.UseHostEncounterWriter(testEncounterKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Melee(encounterHostContext(strings.Repeat("c", 64), request.VisitId), request); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
		t.Fatal("a caller claiming the host encounter with a wrong key was admitted", err, f.packets)
	}
	st, err := s.Melee(context.Background(), request)
	if err != nil || len(f.packets) != 1 || f.packets[0].Opcode != opcode.CMSGAttackswing || !st.GetLastMeleeOperation().GetTransportWritten() {
		t.Fatalf("external runner start on host profile = %v, %v, packets %v", st, err, f.packets)
	}
}
