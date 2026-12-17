package buddyactions

import (
	"context"
	"testing"
)

// DMW 16 Dec 14:17: Arlen's World self row still held her 09:37 login pose
// (revision 6): the realm never echoes a client's own movement, so only
// realm-supplied positions change that row. After a control loss that moved
// nothing, control return discarded her own written pose and adopted that row,
// 400 yd from her body. Follow formation then paused
// (formation_owner_outside_supported_range); a nearer stale row would have
// sent her next heartbeat from the wrong origin, which the realm adopts
// uncorrected. Control return now keeps the own written pose unless the realm
// supplied a new one (a changed World revision or map), as every other
// refresh does.
func TestControlReturnKeepsTheOwnWrittenPoseUnlessTheRealmMovedTheBody(t *testing.T) {
	for _, realmMoved := range []bool{false, true} {
		name := map[bool]string{false: "realm_did_not_move", true: "realm_moved"}[realmMoved]
		t.Run(name, func(t *testing.T) {
			s, f, _, _, _ := targetMovementFixture(t)
			s.Tick(context.Background())
			s.mu.Lock()
			if !s.posKnown {
				s.mu.Unlock()
				t.Fatal("fixture position not known")
			}
			written := s.pos
			written.x, written.y = written.x+40, written.y+25 // the body walked there by its own writes
			s.pos, s.posEstimated = written, true
			stale := playerPosition(f.world.Self)
			s.mu.Unlock()

			sendClientControl(s, s.selfGUID, 0)
			if realmMoved {
				// A fear spline settled by World: a new realm-supplied pose.
				f.world.Self.X, f.world.Self.Y = f.world.Self.X-12, f.world.Self.Y+7
				f.world.Self.PositionRevision++
			}
			sendClientControl(s, s.selfGUID, 1)
			s.Tick(context.Background())

			s.mu.Lock()
			defer s.mu.Unlock()
			if s.clientControlRestoring {
				t.Fatalf("control restore did not complete: %s", s.state.Reason)
			}
			if realmMoved {
				if want := playerPosition(f.world.Self); distance(s.pos, want) > .01 {
					t.Fatalf("realm-supplied pose not adopted: have %+v want %+v", s.pos, want)
				}
				return
			}
			if distance(s.pos, written) > .01 {
				t.Fatalf("control return replaced the own written pose %+v with %+v (stale World row %+v)", written, s.pos, stale)
			}
		})
	}
}
