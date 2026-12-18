package world

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

func TestDungeonGoalCorpseReturn(t *testing.T) {
	// One pull in the first bounded child so the fixture does not depend
	// on how fast a real-time empty-search backoff expires on this host.
	src := strings.Replace(dungeonSource(t), "    local plan=state.plan\n    local top=plan_top(plan)", `    local plan=state.plan
    if plan and not state.seeded then state.seeded=true;plan.pulls=1 end
    local top=plan_top(plan)`, 1)
	for _, mode := range []string{"unknown party at death", "returned healer", "returned unknown order", "direct life", "ghost then life", "same visit rez", "early return", "reload", "late party", "dead peer", "offline peer", "unknown motion", "wrong body", "wrong map", "no death", "no ghost", "wrong query", "no query", "no write", "unknown entry", "changed death", "skipped visit", "changed group", "changed leader", "changed roster", "cancel", "owner stop", "replacement", "old sight", "contradiction"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			waitTaskCommand(t, p, dungeonOrder())
			self := o.Players["4"]
			peer := o.Players["3"]
			self.HealthKnown, self.Health, self.MaxHealth = true, 100, 100
			run := func() (map[string]any, map[string]any) {
				var seq string
				if mode == "returned unknown order" {
					seq = p.observe(o)
				} else {
					seq = observeSparseEncounter(t, p, o)
				}
				d := p.decide(seq)
				out := d.Output
				a, _ := out["action"].(map[string]any)
				switch a["capability"] {
				case "send_party_message":
					if mode == "returned unknown order" {
						settleSignal(t, p, d, behavior.ActionUnknown)
					}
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
			if mode == "unknown party at death" {
				o.Party.Group.Known = false
			}
			if mode == "returned unknown order" {
				peer.ClassKnown, peer.ClassId, peer.Alive, peer.HealthKnown = true, 5, proto.Bool(false), true
				self.ClassKnown, self.ClassId = true, 1
			}
			if mode != "no death" {
				run()
			}
			reload("dead")
			o.Party.Group.Known = true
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
			if mode == "returned healer" || mode == "returned unknown order" {
				peer.ClassKnown, peer.ClassId, peer.Alive, peer.HealthKnown = true, 5, proto.Bool(false), true
				self.ClassKnown, self.ClassId = true, 1
				d := p.decide(p.observe(o))
				a, _ := d.Output["action"].(map[string]any)
				if (a["capability"] == "send_party_message") != (mode == "returned healer") {
					t.Fatal("regroup order", a, d.Output["goalIntent"])
				}
				if mode == "returned unknown order" && len(p.host.Outstanding()) != 1 {
					t.Fatal("missing original command")
				}
				return
			}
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

func TestDungeonLeaderOrdersTheFallenHealerBeforeRelease(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"unsent", "leader offline", "expired pending", "expired", "removed", "reused sequence", "different order", "order", "first frame", "leader unknown write", "visit changed", "future death", "foreign sender", "old order", "other group", "leader changed", "resurrection offer", "live rescuer", "invisible peer", "offline", "alive healer", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			victim, lead := o.Players["3"], o.Players["4"]
			victim.ClassKnown, victim.ClassId = true, 5
			lead.ClassKnown, lead.ClassId = true, 1
			die := func(q *actionsv1.EncounterPlayer) { q.Alive, q.HealthKnown, q.Health = proto.Bool(false), true, 0 }
			o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "fixture"}
			waitTaskCommand(t, p, dungeonOrder())
			tick := func() behavior.Decision { return p.decide(p.observe(o)) }
			tick()
			o.Navigation.MovementOwner = nil
			die(lead)
			die(victim)
			o.Recovery = &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 1}
			switch mode {
			case "cancel":
				waitTaskCommand(t, p, ownerGoalCommand("goal_stop"))
			case "invisible peer":
				victim.Present = false
			case "alive healer":
				victim.Alive = proto.Bool(true)
				victim.Health = 100
			case "offline":
				o.Party.Group.Members[1].Online = false
			}
			d := tick()
			a, _ := d.Output["action"].(map[string]any)
			switch mode {
			case "cancel", "invisible peer", "alive healer", "offline":
				if a["capability"] == "send_party_message" {
					t.Fatal("unjustified order", a)
				}
				return
			}
			if a["capability"] != "send_party_message" || a["expectedGroupGuid"] != "7" {
				t.Fatal("no scoped order", a, d.Output["deathRecovery"])
			}
			body := a["body"].(string)
			if mode == "unsent" {
				settleSignal(t, p, d, behavior.ActionNotDispatched)
				fresh := tick()
				a, _ := fresh.Output["action"].(map[string]any)
				if a["capability"] != "send_party_message" || fresh.Output["actionRequestId"] == d.Output["actionRequestId"] {
					t.Fatal("no new order after known no write", a)
				}
				settleSignal(t, p, fresh, behavior.ActionNotDispatched)
				if a, _ := tick().Output["action"].(map[string]any); a["capability"] != "release_spirit" {
					t.Fatal("unbounded retries", a)
				}
				return
			}
			if mode == "leader unknown write" {
				settleSignal(t, p, d, behavior.ActionUnknown)
			} else {
				settleSignal(t, p, d, behavior.ActionSettledUnverified)
			}
			if err := p.host.Drain(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := p.host.Reload(context.Background(), src+"\n-- sent", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			follow := tick()
			b, _ := follow.Output["action"].(map[string]any)
			if b["capability"] == "send_party_message" || mode != "leader unknown write" && b["capability"] != "release_spirit" {
				t.Fatal("sent twice or leader stranded", b, follow.Output["deathRecovery"])
			}
			if mode == "leader unknown write" && len(p.host.Outstanding()) != 1 {
				t.Fatal("lost original unknown")
			}
			// Deliver the selected wire body to a second policy in the same party.
			h, q := dungeonFixture(t, src)
			q.SelfGuid = 3
			q.Party.Group.Members[0].Self = false
			q.Party.Group.Members[1].Self = true
			q.Players["3"] = proto.Clone(victim).(*actionsv1.EncounterPlayer)
			q.Players["4"] = proto.Clone(lead).(*actionsv1.EncounterPlayer)
			q.Recovery = &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 9}
			receive := func() behavior.Decision { return h.decide(h.observe(q)) }
			if mode != "first frame" {
				if a := receive().Output["action"]; a != nil {
					t.Fatal("healer did not wait", a)
				}
			}
			m := &actionsv1.PartyAddonMessage{SenderGuid: 4, Sequence: 1, Body: body}
			q.Party.Messages = []*actionsv1.PartyAddonMessage{m}
			withFields(q)
			switch mode {
			case "leader offline":
				q.Party.Group.Members[0].Online = false
			case "expired pending":
				h.observe(q)
				if err := h.host.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
				snap, err := h.host.State(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				data := snap.Checkpoint["data"].(map[string]any)
				order := data["deathRecovery"].(map[string]any)["data"].(map[string]any)["fallen"].(map[string]any)
				order["received"], order["expires"] = float64(-61000), float64(-51000)
				held, err := behavior.NewSessionWithOptions(context.Background(), fallbackSession, src, behavior.SessionOptions{
					ExecutionLimit: time.Second, Restore: &behavior.SessionRestore{Checkpoint: snap.Checkpoint, FromSessionID: fallbackSession}})
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				h.host = held
			case "expired", "removed", "reused sequence", "different order":
				// The message is observed before a decision is free to use it.
				h.observe(q)
				if err := h.host.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
				if _, err := h.host.Reload(context.Background(), src+"\n-- delayed order", h.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if mode == "expired" {
					m.AgeMs = 11000
				} else if mode == "reused sequence" {
					m.Body, m.Fields = "done|other", []string{"done", "other"}
				} else if mode == "different order" {
					m.Body, m.Fields = "release|other|3|429|7", []string{"release", "other", "3", "429", "7"}
				} else {
					q.Party.Messages = nil
				}
			case "foreign sender":
				m.SenderGuid = 7
			case "old order":
				m.AgeMs = 20000
			case "other group":
				q.Party.Group.GroupGuid++
			case "leader changed":
				q.Party.Group.LeaderGuid = 6
			case "live rescuer":
				q.Players["4"].Alive = proto.Bool(true)
				q.Players["4"].ClassId = 2
			case "resurrection offer":
				q.Recovery.ResurrectionOffer = &actionsv1.ResurrectionOffer{DeathEpoch: 9, Revision: 1, CasterGuid: 4}
			}
			d = receive()
			a, _ = d.Output["action"].(map[string]any)
			switch mode {
			case "leader offline", "expired pending", "expired", "removed", "reused sequence", "different order", "foreign sender", "old order", "other group", "leader changed", "live rescuer":
				if a["capability"] == "release_spirit" {
					t.Fatal("unsafe release", a)
				}
				return
			case "resurrection offer":
				if a["capability"] != "accept_resurrection" {
					t.Fatal("missed offered life", a)
				}
				return
			}
			if a["capability"] != "release_spirit" || a["deathEpoch"] != "9" {
				t.Fatal("no healer response", a, d.Output["deathRecovery"])
			}
			if mode == "visit changed" {
				q.VisitId++
			} else if mode == "future death" {
				q.Recovery.DeathEpoch++
			} else {
				id, err := h.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = h.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "release_spirit", "self_guid": "3", "death_epoch": "9"}}}); err != nil {
					t.Fatal(err)
				}
			}
			d = receive()
			if a, _ := d.Output["action"].(map[string]any); a["capability"] == "release_spirit" {
				t.Fatal("stale order or uncertain release replay", a)
			}
		})
	}
}
