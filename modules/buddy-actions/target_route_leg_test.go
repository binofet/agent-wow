package buddyactions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Only the original Lua approach may advance a leg. Its requested range and
// sight must hold at arrival, including for an observed resurrection target.
func TestObservedCorpseApproachContinuesAcrossLongRoute(t *testing.T) {
	for _, mode := range []string{"arrival", "corpse removed before heartbeat", "unknown at start", "exact NPC lookup", "Blackrock Depths mesh"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, ctx, advance := targetMovementFixture(t)
			corpse := &worldv1.CorpseState{Guid: 0xf101000000000001, OwnerGuid: 5, Present: true, MapKnown: true, PositionKnown: true, X: 160}
			f.world.PlayerCorpses = []*worldv1.CorpseState{corpse}
			request.TargetGuid, request.RangeYards, request.RequireLos = corpse.Guid, 30, true
			if mode == "exact NPC lookup" {
				request.TargetGuid = enemyGUID
				f.world.RequestedCreature = nil
				f.lookupCreatures = map[uint64]*worldv1.CreatureState{enemyGUID: {Guid: enemyGUID, Present: true, MapKnown: true, PositionKnown: true, X: corpse.X}}
			}
			s.crowdControlSight = func(_ context.Context, _ string, _ uint32, from, to position) (bool, error) {
				return from.x >= 140 && from.y <= 20, nil
			}
			const high = 80
			s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				path := followDetour(from, goal, high)
				if len(path) > 241 {
					return nil, errors.New("navigation route exceeds 240 yards")
				}
				return path, nil
			}
			planner := func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				if goal.x != corpse.X || goal.y != corpse.Y {
					t.Fatalf("the corridor selected a different destination: %+v", goal)
				}
				path := followDetour(from, goal, high)
				return path[:min(len(path), 151)], nil
			}
			if mode == "Blackrock Depths mesh" {
				dir := os.Getenv("BUDDY_NAV_SURFACE_TEST_DATA_DIR")
				if dir == "" {
					t.Skip("requires copied Blackrock Depths client navigation data")
				}
				if _, err := os.Stat(filepath.Join(dir, "mmaps", "2303132.mmtile")); errors.Is(err, os.ErrNotExist) {
					t.Skip("the supplied navigation data has no Blackrock Depths tile")
				} else if err != nil {
					t.Fatal(err)
				}
				// Chosen client-mesh polygon centres, not recorded player positions.
				f.world.Self.X, f.world.Self.Y, f.world.Self.Z = 459.733, -2.067, -70.089
				corpse.X, corpse.Y, corpse.Z = 331.2, -122.4, -70.223
				f.world.Self.MapId, f.world.Owner.MapId, corpse.MapId, s.encounterVisit.mapID = 230, 230, 230, 230
				s.navDataDir, s.crowdControlSight = dir, nil
				s.planMapPath, planner = planMapNavigation, planLegNavigation
			}
			legs := 0
			s.planLegPath = func(ctx context.Context, dir string, mapID uint32, from, goal position) ([]position, error) {
				legs++
				return planner(ctx, dir, mapID, from, goal)
			}
			if mode == "unknown at start" {
				s.state.MotionUnconfirmed = true
				if _, err := s.ApproachTarget(ctx, request); err == nil || !s.state.MotionUnconfirmed || len(f.packets) != 0 || legs != 0 {
					t.Fatalf("unconfirmed movement allowed a leg: %v, %v", err, f.packets)
				}
				return
			}
			first, err := s.ApproachTarget(ctx, request)
			if err != nil || !first.GetMoving() || first.GetTargetMovement().GetReady() || legs != 1 ||
				countPackets(f, opcode.MSGMoveStartForward) != 1 || !s.targetMovement.nav.intermediateLeg {
				t.Fatalf("first long-corridor step: %v, phase %s, nav %s, legs %d", err, first.GetTargetMovement().GetPhase(), first.GetNavReason(), legs)
			}
			if mode == "exact NPC lookup" {
				if len(f.lookups) != 2 || f.lookups[0] != enemyGUID || f.lookups[1] != enemyGUID {
					t.Fatal("expected the same exact NPC in admission and the final movement read", f.lookups)
				}
				return
			}
			if mode == "corpse removed before heartbeat" {
				f.onClock = func() { f.world.PlayerCorpses = nil }
				advance(200 * time.Millisecond)
				result, err := s.ApproachTarget(ctx, request)
				if err != nil || result.GetMoving() || result.GetTargetMovement().GetReady() || countPackets(f, opcode.MSGMoveHeartbeat) != 0 || countPackets(f, opcode.MSGMoveStop) != 1 {
					t.Fatalf("departed target retained movement: %v, %+v", err, result)
				}
				return
			}
			var walked float64
			for range 300 {
				advance(200 * time.Millisecond)
				if _, err := s.RenewPolicyEncounterLease(ctx, wrapperspb.UInt64(request.VisitId)); err != nil {
					t.Fatal(err)
				}
				before := s.pos
				result, err := s.ApproachTarget(ctx, request)
				if err != nil || distance(before, s.pos) > 1.42 {
					t.Fatalf("invalid ordinary step: %+v -> %+v, %v", before, s.pos, err)
				}
				walked += distance(before, s.pos)
				if result.GetTargetMovement().GetReady() {
					end := position{x: corpse.X, y: corpse.Y, z: corpse.Z}
					if result.Moving || result.TargetMovement.Phase != "in_position" || distance(s.pos, end) > 30 ||
						!s.crowdControlLineOfSightLocked(ctx, s.pos, end) || walked <= 240 || countPackets(f, opcode.MSGMoveStop) < 2 || countPackets(f, opcode.MSGMoveHeartbeat) == 0 {
						t.Fatalf("false arrival: %+v, %+v", s.pos, result.TargetMovement)
					}
					t.Logf("%.2f yd walked, %d corridor legs, %d START/%d heartbeats/%d STOP, %.2f yd from observed corpse", walked, legs,
						countPackets(f, opcode.MSGMoveStartForward), countPackets(f, opcode.MSGMoveHeartbeat), countPackets(f, opcode.MSGMoveStop), distance(s.pos, end))
					return
				}
			}
			t.Fatalf("lost original goal after intermediate leg: %+v, %+v", s.pos, s.targetMovementSnapshotLocked())
		})
	}
}

// A ranged band, minimum range or rear request is still an approach. A target
// beyond one ordinary route is reached by verified long legs first; the band
// is solved once one route reaches it. "Too far" is never a refusal.
func TestConstrainedApproachToFarTargetAdvancesByLongLeg(t *testing.T) {
	for _, mode := range []string{"min_range_band", "behind"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, ctx, advance := targetMovementFixture(t)
			corpse := &worldv1.CorpseState{Guid: 0xf101000000000001, OwnerGuid: 5, Present: true, MapKnown: true, PositionKnown: true, X: 400}
			f.world.PlayerCorpses = []*worldv1.CorpseState{corpse}
			request.TargetGuid, request.RangeYards = corpse.Guid, 30
			if mode == "behind" {
				request.RangeYards, request.Behind = 3, true
			} else {
				request.MinRangeYards = 8
			}
			s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				path := followDetour(from, goal, 0)
				if len(path) > 241 {
					return nil, errors.New("navigation route exceeds 240 yards")
				}
				return path, nil
			}
			legs := 0
			s.planLegPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				legs++
				if distance(goal, position{x: corpse.X, y: corpse.Y}) > float64(request.RangeYards) {
					t.Fatalf("transit leg aimed away from the observed target: %+v", goal)
				}
				path := followDetour(from, goal, 0)
				return path[:min(len(path), 151)], nil
			}
			first, err := s.ApproachTarget(ctx, request)
			if err != nil || !first.GetMoving() || first.GetTargetMovement().GetReady() || legs != 1 ||
				countPackets(f, opcode.MSGMoveStartForward) != 1 || !s.targetMovement.nav.intermediateLeg {
				t.Fatalf("far constrained approach refused instead of travelling: %v, phase %s, nav %s, legs %d",
					err, first.GetTargetMovement().GetPhase(), first.GetNavReason(), legs)
			}
			// Once one route reaches the target, the original constraints
			// are solved again: no melee walk-in, no frontal sap position.
			end := position{x: corpse.X, y: corpse.Y, z: corpse.Z}
			for range 600 {
				advance(200 * time.Millisecond)
				if _, err := s.RenewPolicyEncounterLease(ctx, wrapperspb.UInt64(request.VisitId)); err != nil {
					t.Fatal(err)
				}
				result, err := s.ApproachTarget(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				if result.GetTargetMovement().GetReady() {
					d := distance(s.pos, end)
					if d > float64(request.RangeYards) || d < float64(request.MinRangeYards) || request.Behind && !targetMovementBehind(s.pos, end) {
						t.Fatalf("transit ended without the requested constraints: %.2f yd, pos %+v", d, s.pos)
					}
					return
				}
			}
			t.Fatalf("far constrained approach never reached its band: %+v, %+v", s.pos, s.targetMovementSnapshotLocked())
		})
	}
}

// Transit legs keep the request's own clearances, and a timed-out planner is
// reported as a timeout rather than as missing geometry.
func TestFarApproachTransitKeepsClearanceAndReportsTimeout(t *testing.T) {
	for _, mode := range []string{"hazard_on_leg", "planner_timeout"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, ctx, _ := targetMovementFixture(t)
			corpse := &worldv1.CorpseState{Guid: 0xf101000000000001, OwnerGuid: 5, Present: true, MapKnown: true, PositionKnown: true, X: 400}
			f.world.PlayerCorpses = []*worldv1.CorpseState{corpse}
			request.TargetGuid, request.RangeYards = corpse.Guid, 30
			s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				path := followDetour(from, goal, 0)
				if len(path) > 241 {
					return nil, errors.New("navigation route exceeds 240 yards")
				}
				return path, nil
			}
			s.planLegPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				if mode == "planner_timeout" {
					return nil, context.DeadlineExceeded
				}
				path := followDetour(from, goal, 0)
				return path[:min(len(path), 151)], nil
			}
			if mode == "hazard_on_leg" {
				hazard := &worldv1.CorpseState{Guid: 0xf101000000000002, OwnerGuid: 6, Present: true, MapKnown: true, PositionKnown: true, X: 60}
				f.world.PlayerCorpses = append(f.world.PlayerCorpses, hazard)
				request.ClearanceTargetGuids, request.ClearanceYards, request.MinRangeYards = []uint64{hazard.Guid}, 10, 8
			}
			got, err := s.ApproachTarget(ctx, request)
			want := map[string]string{"hazard_on_leg": "follow_navigation_unavailable", "planner_timeout": "follow_navigation_timeout"}[mode]
			if err != nil || got.GetMoving() || countPackets(f, opcode.MSGMoveStartForward) != 0 || got.GetTargetMovement().GetPhase() != want {
				t.Fatalf("transit leg ignored its constraint or misreported the planner: %v, phase %s, nav %s",
					err, got.GetTargetMovement().GetPhase(), got.GetNavReason())
			}
		})
	}
}

// Independent review reproduction: the route to the target exceeds one
// ordinary route, but the route to the plain goal does not. Transit must not
// walk that complete plain route past a hazard or to the target's front.
func TestTransitNeverWalksAPlainRoutePastConstraints(t *testing.T) {
	for _, mode := range []string{"clearance", "behind"} {
		t.Run(mode, func(t *testing.T) {
			s, f, request, ctx, advance := targetMovementFixture(t)
			x := float32(250)
			if mode == "behind" {
				x = 200
			}
			corpse := &worldv1.CorpseState{Guid: 0xf101000000000001, OwnerGuid: 5, Present: true, MapKnown: true, PositionKnown: true, X: x, Orientation: 3.14159}
			f.world.PlayerCorpses = []*worldv1.CorpseState{corpse}
			request.TargetGuid, request.RangeYards = corpse.Guid, 30
			var hazard position
			if mode == "behind" {
				request.RangeYards, request.Behind = 3, true
			} else {
				h := &worldv1.CorpseState{Guid: 0xf101000000000002, OwnerGuid: 6, Present: true, MapKnown: true, PositionKnown: true, X: 225}
				f.world.PlayerCorpses = append(f.world.PlayerCorpses, h)
				hazard = position{x: h.X}
				request.ClearanceTargetGuids, request.ClearanceYards, request.MinRangeYards = []uint64{h.Guid}, 10, 8
			}
			s.planMapPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				// Straight corridors: a route can pass beside the hazard.
				path := denseRouteLeg(from, goal)
				if len(path) > 241 || mode == "behind" && distance(goal, position{x: x}) < .5 {
					return nil, errors.New("navigation route exceeds 240 yards")
				}
				return path, nil
			}
			s.planLegPath = func(_ context.Context, _ string, _ uint32, from, goal position) ([]position, error) {
				path := followDetour(from, goal, 0)
				return path[:min(len(path), 151)], nil
			}
			end := position{x: x, o: 3.14159}
			start := s.pos
			for range 400 {
				result, err := s.ApproachTarget(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				if result.GetTargetMovement().GetReady() {
					d := distance(s.pos, end)
					if d > float64(request.RangeYards) || d < float64(request.MinRangeYards) || request.Behind && !targetMovementBehind(s.pos, end) {
						t.Fatalf("arrived outside the requested constraints: %.2f yd, %+v", d, s.pos)
					}
					return
				}
				if mode == "clearance" && distance(s.pos, hazard) < 10 {
					t.Fatalf("walked inside the requested clearance: %+v", s.pos)
				}
				// The target faces -x: its front half is x < end.x.
				if mode == "behind" && distance(s.pos, end) < 3.5 && s.pos.x < end.x-.5 {
					t.Fatalf("walked into the target's front: %+v", s.pos)
				}
				if nav := s.targetMovement.nav; s.targetMovement.transitActive && len(nav.path) > 0 && !nav.intermediateLeg &&
					distance(nav.arrival, end) < approachTransitYards-.5 {
					t.Fatalf("transit adopted a complete plain route: %+v", nav.arrival)
				}
				advance(200 * time.Millisecond)
				if _, err := s.RenewPolicyEncounterLease(ctx, wrapperspb.UInt64(request.VisitId)); err != nil {
					t.Fatal(err)
				}
			}
			// "Too far" is never the end state: it must have reached its band.
			t.Fatalf("never reached the requested position: moved %.2f yd, at %+v, phase %s",
				distance(start, s.pos), s.pos, s.targetMovement.view.Phase)
		})
	}
}
