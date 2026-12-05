package buddyactions

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestOrdinaryLuaFollowsLastSightingThenReacquires(t *testing.T) {
	t.Run("on_foot", func(t *testing.T) { ordinaryLuaFollowsLastSighting(t, false) })
	t.Run("mounted", func(t *testing.T) { ordinaryLuaFollowsLastSighting(t, true) })
}

func ordinaryLuaFollowsLastSighting(t *testing.T, mounted bool) {
	ctx := context.Background()
	s, f, _, host, advance := startupFollowFixture(t, true)
	// Public Coldridge ground points. Supplying the copied map runs the
	// production Detour planner through the same controller and packet writer.
	start := position{x: -6240, y: 331, z: 383}
	sighting := position{x: -6287.25, y: 328.127, z: 376.722}
	self, owner := f.world.Self, f.world.Owner
	self.X, self.Y, self.Z = start.x, start.y, start.z
	owner.X, owner.Y, owner.Z = sighting.x, sighting.y, sighting.z
	self.PositionRevision++
	owner.PositionRevision++
	f.party.Group.GroupGuid, f.party.Group.LeaderGuid = 7, owner.Guid
	learn(s)
	if mounted {
		mountForTravel(t, s, self, 23229)
		mountForTravel(t, s, owner, 458)
	}
	if dir := os.Getenv("BUDDY_NAV_COLDRIDGE_TEST_DATA_DIR"); dir != "" {
		s.SetNavigationDataDir(dir)
		s.planMapPath = planMapNavigation
	}
	bundle, err := exec.Command("python3", "-B", "../../dev/encounter-bundle").Output()
	if err != nil {
		t.Fatal(err)
	}
	vm, err := behavior.NewSession(ctx, s.sessionID, withClassModules(string(bundle)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vm.Close)
	policy := &instanceEntryPolicyFixture{t: t, s: s, f: f, vm: vm}
	renew := func() *actionsv1.FollowFormationRequest {
		t.Helper()
		decision := policy.step()
		goal, ok := decision["followFormation"].(map[string]any)
		if !ok {
			t.Fatalf("ordinary Lua lost the follow destination while owner present=%v: %s, decision=%v", owner.Present, s.state.Reason, decision)
		}
		req := new(actionsv1.FollowFormationRequest)
		instanceEntryPolicyDecode(t, goal, req, "sessionId", "selfGuid", "visitId", "followRevision", "ownerGuid", "ownerPositionRevision",
			"x", "y", "z", "orientation", "startDistance", "stopDistance", "ready", "hold", "phase")
		if _, err := s.SetFollowFormation(host, req); err != nil {
			t.Fatal("native admission refused the ordinary Lua observation", req, err)
		}
		return req
	}
	// The shipped Lua uses the host's monotonic clock for its initial
	// reaction, independently of the native fixture's movement clock.
	deadline := time.Now().Add(2 * time.Second)
	for !renew().Ready && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 7; i++ {
		renew()
		s.Tick(ctx)
		advance(200 * time.Millisecond)
	}
	if s.state.Following || !s.state.Moving || countPackets(f, opcode.MSGMoveHeartbeat) == 0 {
		t.Fatal("fixture did not begin ordinary Lua-owned formation", s.state.Reason, len(f.packets))
	}
	before, first := s.pos, len(f.packets)
	owner.Present, owner.PositionKnown = false, false
	owner.X, owner.Y, owner.Z = 0, 0, 0
	for i := 0; i < 75; i++ {
		r := renew()
		if r.Phase != "following_last_seen_position" || r.OwnerPositionRevision != owner.PositionRevision || r.X != sighting.x || r.Y != sighting.y || r.Z != sighting.z {
			t.Fatal("hidden owner no longer bound to its actual prior observation", r)
		}
		s.Tick(ctx)
		advance(200 * time.Millisecond)
		if s.state.Reason == "at_last_seen_follow_position" {
			break
		}
	}
	heartbeats := 0
	for _, frame := range f.packets[first:] {
		if frame.Opcode == opcode.MSGMoveHeartbeat {
			heartbeats++
		}
	}
	if heartbeats == 0 || distance(before, s.pos) < 20 || distance(s.pos, sighting) > 1.5 || s.state.Moving ||
		s.state.MotionUnconfirmed || s.state.Reason != "at_last_seen_follow_position" || countPackets(f, opcode.MSGMoveStop) == 0 {
		t.Fatal("last witnessed route did not progress and settle", before, s.pos, heartbeats, s.state.Reason)
	}
	hiddenEnd := s.pos
	writes := len(f.packets)
	for range 2 {
		renew()
		s.Tick(ctx)
		advance(200 * time.Millisecond)
	}
	if s.state.Reason != "at_last_seen_follow_position" || len(f.packets) != writes {
		t.Fatal("waiting at the sighting issued another movement or lost its status", s.state.Reason, len(f.packets)-writes)
	}
	owner.Present, owner.PositionKnown = true, true
	owner.X, owner.Y, owner.Z = start.x, start.y, start.z
	owner.PositionRevision++
	for i := 0; i < 12; i++ {
		if r := renew(); r.Phase == "following_last_seen_position" || r.OwnerPositionRevision != owner.PositionRevision {
			t.Fatal("new visible observation did not replace the hidden destination", r)
		}
		s.Tick(ctx)
		advance(200 * time.Millisecond)
	}
	if s.state.Following || s.state.MotionUnconfirmed || distance(s.pos, start) >= distance(hiddenEnd, start)-3 {
		t.Fatal("ordinary visible formation did not resume", s.state.Reason, s.pos, hiddenEnd)
	}
	t.Logf("hidden route advanced %.2f yards over %d heartbeats, stopped %.2f yards from sighting, then moved %.2f yards toward newly visible owner",
		distance(before, hiddenEnd), heartbeats, distance(hiddenEnd, sighting), distance(hiddenEnd, start)-distance(s.pos, start))
}

func TestLuaLastSightingRequiresExactObservationThroughMovementClock(t *testing.T) {
	for _, change := range []string{"wrong point", "wrong revision", "owner returned", "host expired", "movement unknown"} {
		t.Run(change, func(t *testing.T) {
			s, f, request, host, advance := startupFollowFixture(t, true)
			owner := f.world.Owner
			if _, err := s.EncounterObservation(context.Background(), &emptypb.Empty{}); err != nil {
				t.Fatal(err)
			}
			owner.Present = false
			request.X, request.Y, request.Z = owner.X, owner.Y, owner.Z
			request.Phase = "following_last_seen_position"
			switch change {
			case "wrong point":
				request.X++
			case "wrong revision":
				request.OwnerPositionRevision++
			case "owner returned":
				f.onClock = func() { owner.Present = true }
			case "host expired":
				f.onClock = func() { advance(encounterLeaseDuration) }
			case "movement unknown":
				s.state.MotionUnconfirmed = true
			}
			_, err := s.SetFollowFormation(host, request)
			if refused := change == "wrong point" || change == "wrong revision"; (err != nil) != refused {
				t.Fatal("unexpected admission", change, err)
			}
			s.Tick(context.Background())
			if len(f.packets) != 0 || s.state.Moving {
				t.Fatal("invalid historical movement reached the writer", change, s.state.Reason, f.packets)
			}
		})
	}
}
