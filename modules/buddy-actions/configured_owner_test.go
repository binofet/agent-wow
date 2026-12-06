package buddyactions

import (
	"context"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func configuredOwnerRig(t *testing.T) (*Service, *fakeSession, *actionsv1.FollowFormationRequest, context.Context) {
	t.Helper()
	base, f, _ := formationRig(t, 92, 5)
	s, err := NewServiceWithOwner(f, 92, 91, f.party.SessionId)
	if err != nil {
		t.Fatal(err)
	}
	s.now, s.planPath, s.planMapPath = base.now, base.planPath, base.planMapPath
	s.SetNavigationDataDir("/client/navigation")
	f.world.Owner.Guid = 91
	f.world.Owner.Health = f.world.Owner.MaxHealth
	f.world.Owner.X += 30
	activateEncounterWriter(t, s, f)
	toggle(t, s, true)
	o := f.world.Owner
	r := &actionsv1.FollowFormationRequest{SessionId: s.sessionID, SelfGuid: 92, VisitId: 1, FollowRevision: s.followRevision,
		OwnerGuid: 91, OwnerPositionRevision: o.PositionRevision, X: o.X - 4, Y: o.Y + 2, Z: o.Z,
		Orientation: o.Orientation, StartDistance: 1.9, StopDistance: .85, Ready: true}
	return s, f, r, encounterHostContext(testEncounterKey, 1)
}

func TestConfiguredOwnerFormationRejectsHumanAndMixedWorldBindings(t *testing.T) {
	for _, mode := range []string{"owner91", "request3", "world3", "wrong-body", "wrong-visit", "owner-absent"} {
		t.Run(mode, func(t *testing.T) {
			s, f, req, ctx := configuredOwnerRig(t)
			if s.independent || s.ownerGUID != 91 || s.selfGUID != 92 {
				t.Fatal("configured follow identity did not enable its own transport")
			}
			switch mode {
			case "request3":
				req.OwnerGuid = 3
			case "world3":
				f.world.Owner.Guid = 3
			case "wrong-body":
				req.SelfGuid = 1
			case "wrong-visit":
				req.VisitId++
			case "owner-absent":
				f.world.Owner.Present = false
			}
			_, err := s.SetFollowFormation(ctx, req)
			if mode == "owner91" {
				if err != nil || s.followGoal.owner != 91 || !s.currentFollowFormationGoalLocked(s.followGoal, f.world) {
					t.Fatal("exact owner91 goal refused", err, s.followGoal)
				}
				if got := s.safeFollowPlayers(f.world, 92, true); got != "" {
					t.Fatal("configured owner failed shared physical checks", got)
				}
				if observedHealingPlayer(f.world, 91) != f.world.Owner || observedHealingPlayer(f.world, 3) != nil {
					t.Fatal("healing lookup retained human3 special case")
				}
				if len(f.packets) != 0 {
					t.Fatal("formation admission wrote gameplay")
				}
				s.Tick(context.Background())
				if !s.state.Moving || countPackets(f, opcode.MSGMoveStartForward) != 1 {
					t.Fatal("owner91 goal failed the final physical follow guards", s.stateLocked())
				}
			} else if status.Code(err) != codes.FailedPrecondition || s.followGoal.target.Valid {
				t.Fatal("foreign body/visit/owner admitted", mode, err)
			}
			if mode != "owner91" && len(f.packets) != 0 {
				t.Fatal("identity/goal admission wrote gameplay", f.packets)
			}
		})
	}
}

func TestConfiguredOwnerIsolationAndSwimTrailIdentity(t *testing.T) {
	s, f, _, _ := configuredOwnerRig(t)
	legacy := NewService(f, 1)
	independent := NewIndependentService(f, 91)
	if legacy.ownerGUID != 3 || independent.ownerGUID != 0 || !independent.independent || s.ownerGUID != 91 {
		t.Fatal("per-service owner binding leaked")
	}
	for _, owner := range []uint64{0, 92, 1 << 48, 1 << 32} {
		if _, err := NewServiceWithOwner(f, 92, owner); err == nil {
			t.Fatal("invalid configured owner accepted", owner)
		}
	}
	w := proto.Clone(f.world).(*worldv1.SnapshotResponse)
	w.Owner.MovementFlags = swimMovementFlag
	w.Owner.PositionAgeMs = 0
	w.Owner.Guid = 3
	var trail swimTrail
	trail.observe(w, 92, 91)
	if len(trail.points) != 0 {
		t.Fatal("human swim route entered owner91 trail")
	}
	w.Owner.Guid = 91
	trail.observe(w, 92, 91)
	if len(trail.points) != 1 {
		t.Fatal("configured owner swim observation was discarded")
	}
	f.world.Owner.Guid = 3
	if _, err := s.readWorldSnapshot(context.Background()); err == nil {
		t.Fatal("mixed World owner accepted")
	}
	if w, err := independent.readWorldSnapshot(context.Background()); err != nil || w.Owner != nil {
		t.Fatal("independent mode recovered owner authority", w, err)
	}
}
