package buddyactions

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The twelve centers and levels are received historical party-visible facts.
// The test start, living intended target, and level-45 body are chosen inputs.
// The recorded body and selected target were dead in that observation.
func TestApproachAroundObservedSunkenTemplePack(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_MAP_TEST_DATA_DIR to copied map 109 and client DBC data")
	}
	if _, err := os.Stat(filepath.Join(dir, "mmaps", "109.mmap")); os.IsNotExist(err) {
		t.Skip("copied client map 109 absent")
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "dbc", "FactionTemplate.dbc")); os.IsNotExist(err) {
		t.Skip("copied client FactionTemplate.dbc absent")
	} else if err != nil {
		t.Fatal(err)
	}
	s, f, r, ctx, advance := targetMovementFixture(t)
	me, target := f.world.Self, f.world.RequestedCreature
	me.MapId, me.X, me.Y, me.Z = 109, -503, -62, -89.40524
	me.FactionTemplate, me.Level, me.LevelKnown = 1, 45, true
	target.MapId, target.X, target.Y, target.Z = 109, -444.25175, -64.09815, -90.82748
	target.AliveKnown, target.Alive, target.FactionTemplateKnown, target.FactionTemplate = true, true, true, 37
	s.navDataDir, s.planMapPath, s.encounterVisit.mapID = dir, planMapNavigation, 109
	s.state.AutoAttacking, s.state.AutoAttackTargetGuid, s.autoTarget = true, target.Guid, target.Guid
	r.RangeYards, r.RequireLos = 3.5, true
	radii := map[uint64]float32{target.Guid: 45} // Only the exact requested target is exempt.
	var regions []buddynav.GroundClearance
	for _, row := range []struct {
		guid         uint64
		entry, level uint32
		x, y, z      float32
	}{
		{17379391050321231957, 5263, 46, -463.11893, -82.032104, -90.82747},
		{17379391050455449661, 5271, 48, -463.01263, -81.94049, -90.82747},
		{17379391050455449662, 5271, 49, -463.37436, -82.03883, -90.82747},
		{17379391050455449665, 5271, 48, -504.1545, -88.25562, -90.82755},
		{17379391050455449668, 5271, 48, -446.73196, -109.72578, -90.8275},
		{17379391050455449669, 5271, 49, -504.14117, -87.4368, -90.82755},
		{17379391050455449676, 5271, 48, -462.24683, -82.18979, -90.82747},
		{17379391050455449677, 5271, 48, -462.68695, -82.07467, -90.82747},
		{17379391050455449682, 5271, 48, -447.06372, -110.135864, -90.8275},
		{17379391057820647480, 5710, 50, -425.894, -86.0747, -88.224},
		{17379391057837424712, 5711, 49, -425.694, -93.5241, -88.224},
		{17379391101676290420, 8324, 48, -463.96823, -81.79525, -90.82747},
	} {
		npc := &worldv1.CreatureState{Guid: row.guid, Entry: row.entry, Level: row.level, LevelKnown: true,
			MapId: 109, MapKnown: true, Present: true, PositionKnown: true, AliveKnown: true, Alive: true,
			FactionTemplateKnown: true, FactionTemplate: 37, UnitFlagsKnown: true, DynamicFlagsKnown: true, HealthKnown: true, Health: 100, MaxHealth: 100,
			X: row.x, Y: row.y, Z: row.z, PositionRevision: 1}
		f.world.NearbyCreatures = append(f.world.NearbyCreatures, npc)
		radius := float32(20 + int(row.level) - 45)
		radii[npc.Guid] = radius
		regions = append(regions, buddynav.GroundClearance{Center: buddynav.Point{X: row.x, Y: row.y, Z: row.z}, Radius: radius})
	}
	input := &actionsv1.MovementPointsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, MapId: 109, VisitId: 1, CreatureClearances: radii}
	if _, err := s.SetMovementPoints(ctx, input); err != nil {
		t.Fatal(err)
	}
	initial := playerPosition(me)
	goal := targetMovementGoal(initial, position{target.X, target.Y, target.Z, target.Orientation}, float64(r.RangeYards), false, true)
	ordinary, err := s.mapNavigationPath(ctx, dir, 109, initial, goal)
	if err != nil || len(ordinary) < 2 {
		t.Fatal("ordinary Detour route", err)
	}
	if _, err = routeAroundCreatures(ctx, dir, 109, ordinary, regions, false); err == nil {
		t.Fatal("control crossed the field without detecting the stock route's exposure")
	}
	var final *actionsv1.State
	for i := 0; i < 100; i++ {
		if _, err = s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, 1), wrapperspb.UInt64(1)); err != nil {
			t.Fatal(err)
		}
		final, err = s.ApproachTarget(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if final.GetTargetMovement().GetReady() {
			break
		}
		if final.GetTargetMovement().GetPhase() != "approaching" {
			t.Fatalf("step %d phase %s: %s", i, final.GetTargetMovement().GetPhase(), final.NavReason)
		}
		advance(200 * time.Millisecond)
	}
	if !final.GetTargetMovement().GetReady() || !s.state.AutoAttacking || s.state.MotionUnconfirmed || s.state.Moving ||
		countPackets(f, opcode.MSGMoveStartForward) != 1 || countPackets(f, opcode.MSGMoveStop) != 1 || countPackets(f, opcode.CMSGAttackstop) != 0 {
		t.Fatalf("approach did not settle in range with the original attack: %+v", final.TargetMovement)
	}
	path := []position{initial}
	var length float64
	nearest := math.Inf(1)
	for _, packet := range f.packets {
		if packet.Opcode != opcode.MSGMoveHeartbeat {
			continue
		}
		sample, ok := movementinfo.OwnFrame(packet.Payload, s.selfGUID)
		if !ok || sample.JumpPresent || sample.Flags != 1 {
			t.Fatal("non-ground frame", sample)
		}
		from := path[len(path)-1]
		next := position{sample.X, sample.Y, sample.Z, sample.Orientation}
		length += distance(from, next)
		for _, region := range regions {
			nearest = min(nearest, segmentDistance(from, next, surfacePosition(region.Center, 0))-float64(region.Radius))
		}
		path = append(path, next)
	}
	if nearest < 0 {
		t.Fatalf("an emitted physical chord entered a hostile radius by %.3f yd", -nearest)
	}
	if _, err := routeAroundCreatures(ctx, dir, 109, path, regions, false); err != nil {
		t.Fatal(err)
	}
	t.Logf("actual ordinary packet path %.2f yd, %d heartbeats, 1 STOP, minimum all-creature clearance %.3f yd, terminal range %.2f yd", length, len(path)-1, nearest, distance(s.pos, position{target.X, target.Y, target.Z, 0}))
	// Put the intended living target on the edge of the same field, facing
	// out. Every rear point is exposed. An ordinary front/side point is not.
	target.X, target.Y, target.Orientation = -465, -57.4, 1.2
	r.Behind = true
	rejected, err := s.ApproachTarget(ctx, r)
	if err != nil || rejected.GetTargetMovement().GetPhase() != "rear_route_blocked_by_creature_clearance" || countPackets(f, opcode.MSGMoveStartForward) != 1 {
		t.Fatalf("strict flank phase %s, writes %d: %v", rejected.GetTargetMovement().GetPhase(), len(f.packets), err)
	}
	r.Behind = false // The editable melee policy can relax only its own preference.
	for i := 0; i < 60; i++ {
		if _, err = s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, 1), wrapperspb.UInt64(1)); err != nil {
			t.Fatal(err)
		}
		final, err = s.ApproachTarget(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if final.GetTargetMovement().GetReady() {
			break
		}
		if final.GetTargetMovement().GetPhase() != "approaching" {
			t.Fatalf("front/side step %d: %s %s", i, final.GetTargetMovement().GetPhase(), final.NavReason)
		}
		advance(200 * time.Millisecond)
	}
	frontTarget := position{target.X, target.Y, target.Z, target.Orientation}
	if !final.GetTargetMovement().GetReady() || targetMovementBehind(s.pos, frontTarget) || !s.state.AutoAttacking || countPackets(f, opcode.MSGMoveStop) != 2 {
		t.Fatal("available front/side melee did not settle", s.pos, final.TargetMovement)
	}
	t.Logf("strict rear declined, existing swing preserved at a safe front/side position %.2f yd from target", distance(s.pos, frontTarget))
	// A current observation changes inside GetClock, after planning and
	// before the first START. The new exposure cannot send one extra frame.
	target.X, target.Y = s.pos.x-10, s.pos.y+2
	originalStarts := countPackets(f, opcode.MSGMoveStartForward)
	f.onClock = func() {
		f.onClock = nil
		mob := f.world.NearbyCreatures[0]
		heading := math.Atan2(float64(target.Y-s.pos.y), float64(target.X-s.pos.x))
		mob.X, mob.Y, mob.Z = s.pos.x+float32(math.Cos(heading)), s.pos.y+float32(math.Sin(heading)), s.pos.z
		mob.PositionRevision++
	}
	blocked, err := s.ApproachTarget(ctx, r)
	if err != nil || f.onClock != nil || countPackets(f, opcode.MSGMoveStartForward) != originalStarts || blocked.MotionUnconfirmed || s.state.Moving {
		t.Fatalf("newly observed mob admitted movement or corrupted original STOP: %s %s %v", blocked.GetReason(), blocked.GetTargetMovement().GetPhase(), err)
	}

}

func TestRecoveryInputRechecksRiskAfterStartWithoutInterruptingGravity(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_MAP_TEST_DATA_DIR to copied map 109 and client DBC data")
	}
	for _, mode := range []string{"ground stop", "unknown stop", "already jumping"} {
		t.Run(mode, func(t *testing.T) {
			s, f, r, ctx, _ := idleBodyFixture(t, false)
			self := f.world.Self
			self.MapId, self.X, self.Y, self.Z, self.FactionTemplate = 109, -463, -82, -90.82747, 1
			s.encounterVisit.mapID, s.navDataDir, s.bodyMotionPlan = 109, dir, nil
			mob := &worldv1.CreatureState{Guid: enemyGUID, Present: true, AliveKnown: true, Alive: true, MapKnown: true, MapId: 109, PositionKnown: true, X: self.X + 45, Y: self.Y, Z: self.Z, FactionTemplateKnown: true, FactionTemplate: 37}
			f.world.NearbyCreatures = []*worldv1.CreatureState{mob}
			r.RespectCreatureClearances, r.Jump, r.DurationMs = true, mode == "already jumping", 200
			if _, err := s.SetMovementPoints(ctx, &actionsv1.MovementPointsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, MapId: 109, VisitId: 1, CreatureClearances: map[uint64]float32{enemyGUID: 20}}); err != nil {
				t.Fatal(err)
			}
			if len(s.routeClearances(ctx, f.world)) != 1 {
				t.Fatal("actual hostile body relation unavailable")
			}
			after := uint32(opcode.MSGMoveStartForward)
			if r.Jump {
				after = opcode.MSGMoveJump
			}
			changed := false
			f.onClock = func() {
				if countPackets(f, after) == 0 {
					return
				}
				f.onClock = nil
				changed = true
				mob.X = self.X + 2
				mob.PositionRevision++
				if mode == "unknown stop" {
					f.failSend, f.failSendOpcode = true, opcode.MSGMoveStop
				}
			}
			out, err := s.MoveBody(ctx, r)
			if err != nil || !changed || countPackets(f, opcode.MSGMoveStartForward) != 1 || countPackets(f, opcode.MSGMoveStop) != 1 || !out.GetBodyMovement().GetTransportWritten() {
				t.Fatalf("%s: %v %+v; frames %d", mode, err, out.GetBodyMovement(), len(f.packets))
			}
			switch mode {
			case "already jumping":
				if countPackets(f, opcode.MSGMoveFallLand) != 1 || out.MotionUnconfirmed || out.GetBodyMovement().GetPhase() != "body_input_written" {
					t.Fatal("committed jump lost its grounded landing", out.BodyMovement)
				}
			case "ground stop":
				if countPackets(f, opcode.MSGMoveHeartbeat) != 0 || out.MotionUnconfirmed || out.Moving || out.GetBodyMovement().GetPhase() != "creature_clearance_stopped" {
					t.Fatal("walk advanced past the updated mob or its known STOP was lost", out.BodyMovement)
				}
			case "unknown stop":
				n := len(f.packets)
				if !out.MotionUnconfirmed || out.GetBodyMovement().GetPhase() != "transport_unconfirmed_no_retry" {
					t.Fatal("ambiguous STOP receipt overwritten", out.BodyMovement)
				}
				_, _ = s.MoveBody(ctx, r)
				if len(f.packets) != n {
					t.Fatal("uncertain STOP replayed")
				}
			}
		})
	}
}
