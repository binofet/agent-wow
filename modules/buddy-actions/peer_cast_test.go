package buddyactions

import (
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"testing"
	"time"
)

func TestPeerCastLifecycle(t *testing.T) {
	now := time.Unix(1, 0)
	s := &Service{selfGUID: 5, now: func() time.Time { return now }, encounterVisit: encounterVisit{bound: true, revision: 1, mapID: 489}}
	w := &worldv1.SnapshotResponse{VisitRevision: 1, Self: &worldv1.PlayerState{Guid: 5, Present: true, MapKnown: true, MapId: 489}}
	peer := &actionsv1.EncounterPlayer{Guid: 7, Present: true, MapKnown: true, MapId: proto.Uint32(489), AliveKnown: true, Alive: proto.Bool(true)}
	out := &actionsv1.EncounterObservationResponse{HostilePlayers: map[string]*actionsv1.EncounterPlayer{"7": peer}}
	start := func() { s.observePeerCastLocked(opcode.SMSGSpellStart, ownCastStart(7, 3, 133, 1500, 5)) }
	check := func(want bool) {
		t.Helper()
		peer.Casting = nil
		s.projectPeerCastsLocked(w, out)
		if (peer.Casting != nil) != want {
			t.Fatalf("casting %v want %v", peer.Casting, want)
		}
	}
	s.observePeerCastLocked(opcode.SMSGSpellStart, ownCastStart(5, 3, 133, 1500, 7))
	s.observePeerCastLocked(opcode.SMSGSpellStart, ownCastStart(7, 3, 133, 1500, 5)[:15])
	check(false)
	start()
	now = now.Add(200 * time.Millisecond)
	check(true)
	if peer.Casting.SpellId != 133 || peer.Casting.TargetGuid != 5 || peer.Casting.GetRemainingMs() != 1300 || s.ownCast.spell != 0 || len(s.peerCasts) != 1 {
		t.Fatal(peer.Casting)
	}
	s.observePeerCastLocked(opcode.SMSGSpellGo, ownCastGo(7, 4, 133))
	s.observePeerCastLocked(opcode.SMSGSpellFailure, ownCastFailure(7, 3, 134, 1))
	check(true)
	s.observePeerCastLocked(opcode.SMSGSpellGo, ownCastGo(7, 3, 133))
	check(false)
	out.Players = out.HostilePlayers
	out.HostilePlayers = nil
	start()
	check(true)
	s.observePeerCastLocked(opcode.SMSGSpellFailedOther, ownCastFailure(7, 3, 133, 1))
	check(false)
	start()
	peer.Present = false
	check(false)
	peer.Present = true
	check(false)
	start()
	peer.Alive = proto.Bool(false)
	check(false)
	peer.Alive = proto.Bool(true)
	check(false)
	start()
	now = now.Add(1500 * time.Millisecond)
	check(false)
	start()
	w.VisitRevision++
	check(false)
	start()
	s.observeEncounterVisitLocked(opcode.SMSGTransferPending, make([]byte, 4))
	check(false)
}
