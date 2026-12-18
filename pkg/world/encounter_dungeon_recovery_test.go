package world

import (
	"context"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/protobuf/proto"
)

func TestDungeonGoalCorpseReturn(t *testing.T) {
	// One pull in the first bounded child so the fixture does not depend
	// on how fast a real-time empty-search backoff expires on this host.
	src := strings.Replace(dungeonSource(t), "    local plan=state.plan\n    local top=plan_top(plan)", `    local plan=state.plan
    if plan and not state.seeded then state.seeded=true;plan.pulls=1 end
    local top=plan_top(plan)`, 1)
	for _, mode := range []string{"direct life", "ghost then life", "same visit rez", "early return", "reload", "late party", "dead peer", "offline peer", "unknown motion", "wrong body", "wrong map", "no death", "no ghost", "wrong query", "no query", "no write", "unknown entry", "changed death", "skipped visit", "changed group", "changed leader", "changed roster", "cancel", "owner stop", "replacement", "old sight", "contradiction"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			waitTaskCommand(t, p, dungeonOrder())
			self := o.Players["4"]
			peer := o.Players["3"]
			self.HealthKnown, self.Health, self.MaxHealth = true, 100, 100
			run := func() (map[string]any, map[string]any) {
				d := p.decide(observeSparseEncounter(t, p, o))
				out := d.Output
				a, _ := out["action"].(map[string]any)
				switch a["capability"] {
				case "ground_layers", "line_of_sight", "instance_entry_status", "plan_route_leg":
					settleSignal(t, p, d, behavior.ActionFailed)
				}
				g := out["goalIntent"].(map[string]any)
				return g, g["instance"].(map[string]any)
			}
			reload := func(at string) {
				if mode == "reload" {
					if _, err := p.host.Reload(context.Background(), src+"\n-- "+at, p.host.Status().Revision); err != nil {
						t.Fatal(err)
					}
				}
			}
			npc := o.Targets[fallbackGUID(fallbackNPC)]
			npc.Entry, npc.Attackable = 11486, false
			g, r := run()
			if r["children"] != float64(1) {
				t.Fatal("no first child", r)
			}
			if mode != "old sight" {
				npc.Alive = proto.Bool(false)
			}
			g, _ = run()
			if g["phase"] != "playing" {
				t.Fatal("ended early", g)
			}
			delete(o.Targets, fallbackGUID(npc.Guid))
			from := o.VisitId
			rr := &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 1}
			o.Recovery = rr
			self.Alive, self.Health = proto.Bool(false), 0
			if mode != "no death" {
				run()
			}
			reload("dead")
			rr.ReleaseAttempted, rr.ReleaseWritten, rr.GhostObserved = true, true, mode != "no ghost"
			self.Health = 1
			setVisit := func(m uint32, v uint64) {
				o.MapId, o.VisitId = proto.Uint32(m), v
				self.MapId = o.MapId
				self.PositionRevision++
			}
			if mode != "same visit rez" {
				setVisit(1, from+1)
				if mode == "wrong body" {
					o.SelfGuid = 3
				}
				if mode == "late party" {
					o.Party.Group.Known = false
				}
				g, r = run()
				if mode == "wrong body" || mode == "no ghost" || mode == "no death" {
					if g["phase"] != "body_changed" {
						t.Fatal("unwitnessed release", g)
					}
					return
				}
				if g["phase"] != "playing" || r["children"] != float64(1) || g["missionCompletionVerified"] == true {
					t.Fatal("lost purpose at release", g)
				}
				reload("exterior")
				if mode == "cancel" {
					waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "dm-purpose-1", "visitId": fallbackGUID(o.VisitId)})
				}
				if mode == "owner stop" {
					v := ownerGoalCommand("goal_stop")
					v["visitId"] = fallbackGUID(o.VisitId)
					waitTaskCommand(t, p, v)
				}
				if mode == "replacement" {
					waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "owner", "visitId": fallbackGUID(o.VisitId)})
				}
				if mode != "no query" {
					rr.CorpseQueryKnown, rr.CorpseFound, rr.CorpseQueryRevision, rr.CorpseMapId = true, true, 1, 429
					rr.CorpseLocation = &actionsv1.ClientPosition{Known: true, MapKnown: true, MapId: 1}
				}
				if mode == "wrong query" {
					rr.CorpseMapId = 189
				}
				if mode == "changed group" {
					o.Party.Group.GroupGuid++
				}
				if mode == "changed leader" {
					o.Party.Group.LeaderGuid = 3
				}
				if mode == "changed roster" {
					o.Party.Group.Members[1].Guid = 9
				}
				run()
				reload("queried")
				setVisit(429, from+2)
				if mode == "wrong map" {
					setVisit(189, o.VisitId)
				}
				if mode == "skipped visit" {
					o.VisitId++
				}
				if mode == "changed death" {
					rr.DeathEpoch++
				}
				rr.CorpseEntryAttempted = mode != "no write"
				rr.CorpseEntryWritten = rr.CorpseEntryAttempted && mode != "unknown entry"
				rr.CorpseEntryUnknown = mode == "unknown entry"
				if mode == "ghost then life" {
					rr.CorpseEntryDestinationObserved = true
					rr.CorpseQueryKnown, rr.CorpseFound = false, false
					rr.CorpseLocation = nil
				}
				if mode != "early return" {
					run()
				}
				reload("back inside")
			}
			rr.AliveObserved = true
			self.Alive, self.Health = proto.Bool(true), 100
			if mode == "dead peer" {
				peer.Alive = proto.Bool(false)
			}
			if mode == "offline peer" {
				o.Party.Group.Members[1].Online = false
			}
			if mode == "unknown motion" {
				o.Navigation.MotionUnconfirmed = true
			}
			if mode == "contradiction" {
				npc.Alive = proto.Bool(true)
				o.Targets[fallbackGUID(npc.Guid)] = npc
				o.Party.Group.Known = false
			}
			g, r = run()
			switch mode {
			case "changed group", "changed leader", "changed roster", "wrong map", "wrong query", "changed death", "skipped visit", "no query", "no write", "unknown entry":
				if g["phase"] != "body_changed" || g["missionCompletionVerified"] == true || r["children"] != float64(1) {
					t.Fatal("unverified return", g)
				}
				return
			case "cancel", "owner stop", "replacement":
				if g["phase"] != "cancelled" || r["children"] != float64(1) {
					t.Fatal("ignored override", g)
				}
				return
			case "late party", "offline peer", "dead peer", "unknown motion", "contradiction":
				if r["children"] != float64(1) {
					t.Fatal("restarted without regroup", r)
				}
				o.Party.Group.Known = true
				peer.Alive = proto.Bool(true)
				o.Party.Group.Members[1].Online = true
				o.Navigation.MotionUnconfirmed = false
				delete(o.Targets, fallbackGUID(npc.Guid))
			}
			for i := 0; i < 5 && r["children"] == float64(1); i++ {
				g, r = run()
			}
			if g["phase"] != "playing" || r["children"] != float64(2) || r["currentId"] != "dm-purpose-2" || r["pulls"] != float64(1) {
				t.Fatal("no fresh child", g)
			}
			reload("regrouped")
			npc.Alive = proto.Bool(false)
			o.Targets[fallbackGUID(npc.Guid)] = npc
			next := proto.Clone(npc).(*actionsv1.EncounterCreature)
			next.Entry = 11496
			next.Guid++
			next.Alive = proto.Bool(true)
			o.Targets[fallbackGUID(next.Guid)] = next
			run()
			next.Alive = proto.Bool(false)
			for range 4 {
				g, _ = run()
			}
			want := mode != "old sight" && mode != "contradiction"
			if (g["missionCompletionVerified"] == true) != want {
				t.Fatal("bad cross-visit proof", g)
			}
		})
	}
}
