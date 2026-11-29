package buddyactions

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestRearApproachTraversesGroundBetweenFloors(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_MAP_TEST_DATA_DIR to copied client geometry including map 109")
	}
	if _, err := os.Stat(filepath.Join(dir, "mmaps", "109.mmap")); os.IsNotExist(err) {
		t.Skip("map 109 absent")
	} else if err != nil {
		t.Fatal(err)
	}
	s, f, req, ctx, advance := targetMovementFixture(t)
	me, mob := f.world.Self, f.world.RequestedCreature
	me.MapId, me.X, me.Y, me.Z = 109, -436.12137, 59.719887, -174.11572
	mob.MapId, mob.X, mob.Y, mob.Z = 109, -459.93317, 93.093994, -189.15894
	s.encounterVisit.mapID = me.MapId
	s.navDataDir, s.planMapPath = dir, planMapNavigation
	req.RangeYards, req.Behind, req.RequireLos = 3.5, true, true
	s.state.AutoAttacking, s.state.AutoAttackTargetGuid, s.autoTarget = true, mob.Guid, mob.Guid
	original := playerPosition(me)
	var current position
	var ready bool
	var length float64
	var firstPlan, slowest time.Duration
	for i := 0; i < 150; i++ {
		if _, err := s.RenewPolicyEncounterLease(encounterHostContext(testEncounterKey, 1), wrapperspb.UInt64(1)); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		st, err := s.ApproachTarget(ctx, req)
		elapsed := time.Since(began)
		if i == 0 {
			firstPlan = elapsed
		}
		slowest = max(slowest, elapsed)
		if err != nil {
			t.Fatal(err)
		}
		m := st.GetTargetMovement()
		if m.GetPhase() == "in_position" && m.GetReady() {
			ready = true
			break
		}
		if m.GetPhase() != "approaching" {
			t.Fatalf("ground step %d refused with %s: %s", i, m.GetPhase(), st.GetNavReason())
		}
		if i > 0 {
			length += distance(s.pos, current)
		}
		current = s.pos
		advance(200 * time.Millisecond)
	}
	enemy, known := targetMovementPosition(f.world, mob.Guid, 109)
	if !ready || !known || s.state.Moving || s.state.MotionUnconfirmed || !s.state.AutoAttacking || s.autoTarget != mob.Guid ||
		!targetMovementBehind(s.pos, enemy) || distance(s.pos, enemy) > float64(req.RangeYards) || s.pos.z >= original.z ||
		countPackets(f, opcode.MSGMoveStartForward) != 1 || countPackets(f, opcode.MSGMoveStop) != 1 || countPackets(f, opcode.CMSGAttackstop) != 0 {
		t.Fatalf("ground approach ready=%t length %.2f pose%+v target%+v state=%s", ready, length, s.pos, enemy, s.targetMovement.view.Phase)
	}
	prev := buddynav.Point{X: original.x, Y: original.y, Z: original.z}
	for _, p := range f.packets {
		if p.Opcode == opcode.MSGMoveJump || p.Opcode == opcode.MSGMoveFallLand {
			t.Fatal("dry corridor used an airborne input")
		}
		if p.Opcode == opcode.MSGMoveHeartbeat {
			sample, ok := movementinfo.OwnFrame(p.Payload, s.selfGUID)
			if !ok || sample.JumpPresent || sample.Flags != 1 {
				t.Fatal("invalid ordinary ground heartbeat", sample)
			}
			next := buddynav.Point{X: sample.X, Y: sample.Y, Z: sample.Z}
			bearing := math.Atan2(float64(next.Y-prev.Y), float64(next.X-prev.X))
			// A centerline-only route clips the stone at the left shoulder.
			// Check the actual writer's chords against the copied collision.
			for _, side := range []float64{-.25, 0, .25} {
				for _, height := range []float32{.9, 1.7} {
					dx, dy := float32(-math.Sin(bearing)*side), float32(math.Cos(bearing)*side)
					a := buddynav.Point{X: prev.X + dx, Y: prev.Y + dy, Z: prev.Z + height}
					b := buddynav.Point{X: next.X + dx, Y: next.Y + dy, Z: next.Z + height}
					if visible, err := buddynav.LineOfSightContext(ctx, dir, me.MapId, a, b); err != nil || !visible {
						t.Fatalf("body clipped static geometry between written frames %v and %v: %v", prev, next, err)
					}
				}
			}
			prev = next
		}
	}
	t.Logf("grounded %.2f yd in %d heartbeats, final range %.2f yd, %d STOP, first plan %v, slowest call %v", length, countPackets(f, opcode.MSGMoveHeartbeat), distance(s.pos, enemy), countPackets(f, opcode.MSGMoveStop), firstPlan, slowest)
}
