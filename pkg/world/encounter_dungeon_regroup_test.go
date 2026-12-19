package world

import (
	"context"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// A leader and warlock are back at the entrance. The other three still see
// only one another. The leader's roster says online, never who died.
func TestDungeonRegroupFromSeparateSightings(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"gather", "gather moving", "gather inferred peer", "gather written", "gather estimated", "gather wrong member", "gather held", "gather fight", "gather removed", "gather two missing", "gather stale", "gather seen", "gather other class", "gather old visit", "gather dead", "home", "home absent patient", "home combat", "home leader moved", "home missing", "home held", "release", "missing", "foreign", "live rescuer", "expired", "other map", "old ticket", "lost leader", "unknown request", "unknown reply", "old visit", "new death", "pending offer", "no owner", "cancel", "independent", "not requested", "recovery off", "released", "follower changed", "earlier order", "owner restored", "unverified motion", "short order", "leader restored", "mismatched guid", "contradicted life", "dead with HP", "bad epoch", "bad visit", "bad responder visit", "lost fight", "unsent order", "held order", "fight before reports", "revival before reports", "new casualty", "fighting beside patient"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			gather := strings.HasPrefix(mode, "gather")
			home := strings.HasPrefix(mode, "home") || gather
			type actor struct {
				p *fallbackPolicyTest
				o *actionsv1.EncounterObservationResponse
			}
			makeActor := func(id uint64) actor {
				p, o := dungeonFixture(t, src)
				group := o.Party.Group
				group.Members = nil
				o.Players = map[string]*actionsv1.EncounterPlayer{}
				for j, class := range []uint32{5, 1, 8, 4, 9} {
					guid := uint64(3 + j)
					group.Members = append(group.Members, &partyv1.Member{Guid: guid, Self: id == guid, Online: true})
					q := fallbackPlayer(guid)
					q.ClassKnown, q.ClassId, q.MapId, q.CombatKnown = true, class, o.MapId, true
					q.MovementKnown, q.PositionKnown, q.PositionRevision = true, true, 10
					q.HealthKnown, q.Health, q.MaxHealth = true, 2000, 2000
					q.X, q.Y, q.Z = 10, 10, 10
					if guid == 3 {
						q.Alive = proto.Bool(false)
						q.Health = 0
					}
					q.Present = (id == 4 || id == 7) == (guid == 4 || guid == 7)
					o.Players[fallbackGUID(guid)] = q
				}
				o.SelfGuid = id
				o.HostRequested, o.HostOwned = proto.Bool(true), proto.Bool(id != 3)
				o.Navigation.OwnerGuid = 4
				o.Recovery = &actionsv1.RecoveryState{Enabled: true, DeathEpoch: 1, AliveObserved: id != 3}
				if id == 4 || id == 7 {
					o.VisitId = 3
				}
				if home {
					o.Navigation.BodyMovementSupported = true
					o.HostOwned = proto.Bool(true)
					if id == 3 {
						o.VisitId = 3
						o.Recovery.AliveObserved = true
					}
					o.Players["3"].Alive, o.Players["3"].Health = proto.Bool(true), 2000
					for g, player := range o.Players {
						other := g == "5" || g == "6"
						if gather {
							other = g == "3"
							player.Present = (id == 3) == other
							if other {
								player.X = 350
							}
							continue
						}
						player.Present = (id == 5 || id == 6) == other
						if other {
							player.X = 350
						}
					}
				}
				if gather {
					if id == 4 {
						// A survivor after a normal relog has no death epoch.
						o.Recovery.DeathEpoch, o.Recovery.AliveObserved = 0, false
					}
					if mode == "gather two missing" && id == 4 {
						o.Players["5"].Present = false
					}
					if mode == "gather other class" && id == 3 {
						o.Players["3"].ClassId = 9
					}
					if mode == "gather written" || mode == "gather estimated" {
						o.Players["4"].PositionEstimated = true
						if mode == "gather written" {
							o.Players["4"].WrittenPositionRevision = 550
						}
					}
				}
				o.Targets = nil
				return actor{p, o}
			}
			tick := func(r actor) behavior.Decision { withFields(r.o); return r.p.decide(r.p.observe(r.o)) }
			send := func(r actor, d behavior.Decision, outcome behavior.ActionOutcome, seq uint64) *actionsv1.PartyAddonMessage {
				t.Helper()
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != "send_party_message" || a["selfGuid"] != fallbackGUID(r.o.SelfGuid) || a["visitId"] != fallbackGUID(r.o.VisitId) || a["expectedGroupGuid"] != "7" {
					t.Fatal("no exact signal", r.o.SelfGuid, a, d.Output["deathRecovery"])
				}
				settleSignal(t, r.p, d, outcome)
				if err := r.p.host.Drain(ctx); err != nil {
					t.Fatal(err)
				}
				return &actionsv1.PartyAddonMessage{SenderGuid: r.o.SelfGuid, Sequence: seq, Body: a["body"].(string)}
			}
			l := makeActor(4)
			// Restore the post-return state without advancing a timer or opening a new child.
			l.o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Owner: "fixture", Active: true}
			tick(l)
			waitTaskCommand(t, l.p, dungeonOrder())
			tick(l)
			snapshot, err := l.p.host.State(ctx)
			if err != nil {
				t.Fatal(err)
			}
			goal := snapshot.Checkpoint["data"].(map[string]any)["goalIntent"].(map[string]any)["goal"].(map[string]any)
			run := goal["instance"].(map[string]any)
			if !gather {
				run["regroup"], run["regroupSince"], run["phase"], run["returns"] = true, float64(-65000), "regroup_stalled", float64(1)
				if home {
					run["order"] = map[string]any{"patient": "3", "attempts": float64(1), "id": "previous", "outcome": "held"}
				}
			}
			restored, err := behavior.NewSessionWithOptions(ctx, fallbackSession, src, behavior.SessionOptions{ExecutionLimit: time.Second, Restore: &behavior.SessionRestore{Checkpoint: snapshot.Checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			l.p.host = restored
			l.o.Navigation.MovementOwner = nil
			outcome := behavior.ActionSettledUnverified
			if mode == "unknown request" {
				outcome = behavior.ActionUnknown
			}
			if mode == "home absent patient" {
				l.o.Players["3"].Present = false
				if a, _ := tick(l).Output["action"].(map[string]any); a["capability"] == "send_party_message" {
					t.Fatal("absent patient", a)
				}
				return
			}
			first := tick(l)
			if gather {
				for i := 0; i < 4 && first.Output["action"] == nil; i++ {
					first = tick(l)
				}
				if mode == "gather two missing" || mode == "gather estimated" {
					if first.Output["action"] != nil {
						t.Fatal("unsupported question", first.Output["action"])
					}
					return
				}
			}
			request := send(l, first, outcome, 1)
			if !strings.HasPrefix(request.Body, "regroup_check|") {
				t.Fatal(request)
			}
			var healer actor
			survivors := map[uint64]actor{}
			for _, id := range []uint64{3, 5, 6, 7} {
				if id == 5 && (mode == "missing" || mode == "home missing") {
					continue
				}
				member := makeActor(id)
				survivors[id] = member
				if id == 3 {
					healer = member
				}
				if id == 6 && (mode == "release" || mode == "home") {
					seedUncertainApproaches(t, member.p, member.o, src)
				}
				if mode == "live rescuer" && id == 5 {
					member.o.Players["5"].ClassId = 2
				}
				member.o.Party.Messages = []*actionsv1.PartyAddonMessage{request}
				outcome = behavior.ActionSettledUnverified
				if id == 3 && (mode == "unknown reply" || mode == "gather held") {
					outcome = behavior.ActionUnknown
				}
				d := tick(member)
				if id == 6 && (mode == "release" || mode == "home") {
					holds, _ := d.Output["retainedUnknownActions"].([]any)
					if len(holds) != 80 || len(member.p.host.Outstanding()) != 80 {
						t.Fatal("lost movement receipts", len(holds))
					}
				}
				answer := send(member, d, outcome, id)
				if id == 6 && (mode == "release" || mode == "home") && len(member.p.host.Outstanding()) != 80 {
					t.Fatal("consumed old movement")
				}
				if next, _ := tick(member).Output["action"].(map[string]any); next["capability"] == "send_party_message" {
					t.Fatal("duplicate report")
				}
				if id == 3 {
					switch mode {
					case "bad epoch":
						answer.Body = strings.TrimSuffix(answer.Body, "|1") + "|-3"
					case "bad visit":
						answer.Body = strings.Replace(answer.Body, "|1|5|1", "|x|5|1", 1)
					}
				}
				if id == 6 {
					switch mode {
					case "bad responder visit":
						answer.Body = strings.Replace(answer.Body, "|1|4|0", "|18446744073709551616|4|0", 1)
					case "foreign":
						answer.SenderGuid = 8
					case "expired":
						answer.AgeMs = 12000
					case "other map":
						answer.Body = strings.Replace(answer.Body, "|429|", "|1|", 1)
					case "old ticket":
						answer.Body = strings.Replace(answer.Body, "regroup_state|", "regroup_state|old", 1)
					}
				}
				l.o.Party.Messages = append(l.o.Party.Messages, answer)
			}
			switch mode {
			case "leader restored", "lost fight", "contradicted life", "fight before reports", "revival before reports":
				replies := l.o.Party.Messages
				if strings.HasSuffix(mode, "before reports") {
					l.o.Party.Messages = nil
				}
				l.o.Players["7"].InCombat = mode == "fight before reports"
				l.o.HostOwned = proto.Bool(mode != "leader restored")
				l.o.Players["4"].InCombat = mode == "lost fight"
				if mode == "contradicted life" || mode == "revival before reports" {
					h := l.o.Players["3"]
					h.Present, h.Alive, h.Health = true, proto.Bool(true), 100
				}
				if a, _ := tick(l).Output["action"].(map[string]any); a["capability"] == "send_party_message" {
					t.Fatal("known conflict", a)
				}
				l.o.HostOwned = proto.Bool(true)
				l.o.Players["4"].InCombat = false
				l.o.Players["7"].InCombat = false
				l.o.Party.Messages = replies
				l.o.Players["3"].Present = false
				if _, err := l.p.host.Reload(ctx, src+"\n-- conflict", l.p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
			case "mismatched guid":
				l.o.Players["3"].Present = true
				l.o.Players["3"].Guid = 6
			case "dead with HP":
				l.o.Players["3"].Present = true
				l.o.Players["3"].Health = 12
			}
			if home {
				if gather {
					switch mode {
					case "gather inferred peer":
						l.o.Players["6"].PositionInferred = true
					case "gather moving":
						l.o.Players["4"].Moving = true
					case "gather fight":
						l.o.Players["7"].InCombat = true
					case "gather removed":
						l.o.Party.Group.Members = l.o.Party.Group.Members[:4]
					case "gather seen":
						l.o.Players["3"].Present = true
					case "gather stale":
						l.o.Party.Messages[0].AgeMs = 12000
					case "gather dead":
						l.o.Party.Messages[0].Body = strings.TrimSuffix(l.o.Party.Messages[0].Body, "|0") + "|1"
					}
					d := tick(l)
					if mode != "gather" && mode != "gather written" && mode != "gather held" && mode != "gather old visit" && mode != "gather wrong member" {
						if a, _ := d.Output["action"].(map[string]any); a["capability"] == "send_party_message" && strings.HasPrefix(a["body"].(string), "regroup_") {
							t.Fatal("stale", a)
						}
						return
					}
					msg := send(l, d, behavior.ActionSettledUnverified, 21)
					if !strings.HasPrefix(msg.Body, "regroup_healer|") || !strings.HasSuffix(msg.Body, "|3|10|10|10|3|3") {
						t.Fatal(msg.Body)
					}
					if mode == "gather wrong member" {
						msg.Body = strings.Replace(msg.Body, "|3|10|10|10|3|3", "|5|10|10|10|3|3", 1)
					}
					if mode == "gather old visit" {
						msg.Body = strings.TrimSuffix(msg.Body, "|3") + "|2"
					}
					for id, actor := range survivors {
						actor.o.Party.Messages = []*actionsv1.PartyAddonMessage{msg}
						n := tick(actor)
						a, _ := n.Output["action"].(map[string]any)
						want := id == 3 && (mode == "gather" || mode == "gather written")
						if (a["capability"] == "instance_entry_status") != want {
							t.Fatal("wrong recipient", id, a, n.Output["task"])
						}
					}
					return
				}
				if mode == "home combat" {
					l.o.Players["7"].InCombat = true
				}
				if mode == "home leader moved" {
					l.o.Players["4"].Moving = true
				}
				d := tick(l)
				if mode != "home" && mode != "home held" {
					if a, _ := d.Output["action"].(map[string]any); a["capability"] == "send_party_message" {
						t.Fatal("invalid invitation", a)
					}
					return
				}
				if mode == "home held" {
					outcome = behavior.ActionUnknown
				}
				msg := send(l, d, outcome, 21)
				if !strings.HasPrefix(msg.Body, "regroup_home|") || !strings.HasSuffix(msg.Body, "|3|10|10|10|5|1|6|1") {
					t.Fatal("wrong invitation", msg.Body)
				}
				if _, err := l.p.host.Reload(ctx, src+"\n-- home", l.p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				if a, _ := tick(l).Output["action"].(map[string]any); a["capability"] == "send_party_message" {
					t.Fatal("duplicate", a)
				}
				if mode == "home held" {
					return
				}
				for _, id := range []uint64{3, 5, 6, 7} {
					actor := survivors[id]
					actor.o.Party.Messages = []*actionsv1.PartyAddonMessage{msg}
					n := tick(actor)
					a, _ := n.Output["action"].(map[string]any)
					if (a["capability"] == "instance_entry_status") != (id == 5 || id == 6) {
						t.Fatal("invitation effect", id, a, n.Output["task"])
					}
				}
				return
			}
			if mode == "lost leader" {
				l.o.Party.Group.LeaderGuid = 7
			}
			if mode == "no owner" {
				l.o.HostOwned = proto.Bool(false)
			}
			if mode == "cancel" {
				waitTaskCommand(t, l.p, ownerGoalCommand("goal_stop"))
			}
			d := tick(l)
			a, _ := d.Output["action"].(map[string]any)
			switch mode {
			case "release", "old visit", "new death", "pending offer", "unknown reply", "unsent order", "held order", "independent", "not requested", "recovery off", "released", "follower changed", "earlier order", "owner restored", "unverified motion", "short order", "new casualty", "fighting beside patient":
			default:
				if a["capability"] == "send_party_message" {
					t.Fatal("unverified order", a)
				}
				return
			}
			if mode == "unsent order" || mode == "held order" {
				result := behavior.ActionUnknown
				if mode == "unsent order" {
					result = behavior.ActionNotDispatched
				}
				send(l, d, result, 15)
				if a, _ := tick(l).Output["action"].(map[string]any); a["capability"] == "send_party_message" {
					t.Fatal("instant replay", a)
				}
				// Simulate the later clock without touching the goal's idle timer.
				snapshot, err := l.p.host.State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				q := snapshot.Checkpoint["data"].(map[string]any)["deathRecovery"].(map[string]any)["exchange"].(map[string]any)
				q["at"], q["untilMs"] = float64(-35000), float64(-25000)
				resumed, err := behavior.NewSessionWithOptions(ctx, fallbackSession, src, behavior.SessionOptions{ExecutionLimit: time.Second, Restore: &behavior.SessionRestore{Checkpoint: snapshot.Checkpoint, FromSessionID: fallbackSession}})
				if err != nil {
					t.Fatal(err)
				}
				defer resumed.Close()
				l.p.host = resumed
				a, _ := tick(l).Output["action"].(map[string]any)
				if mode == "held order" {
					if a["capability"] == "send_party_message" {
						t.Fatal("retried UNKNOWN", a)
					}
				} else if body, _ := a["body"].(string); !strings.HasPrefix(body, "regroup_check|") || body == request.Body {
					t.Fatal("wanted new evidence after confirmed non-dispatch", a)
				}
				return
			}
			order := send(l, d, behavior.ActionSettledUnverified, 15)
			if !strings.HasPrefix(order.Body, "regroup_release|") || !strings.HasSuffix(order.Body, "|3|429|7|1|1") {
				t.Fatal(order)
			}
			if a, _ := tick(l).Output["action"].(map[string]any); a["capability"] == "send_party_message" {
				t.Fatal("duplicate order")
			}
			if _, err := healer.p.host.Reload(ctx, src+"\n-- patient", healer.p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			healer.o.Party.Messages = []*actionsv1.PartyAddonMessage{order}
			switch mode {
			case "new casualty":
				h := healer.o.Players["5"]
				h.Alive, h.Health = proto.Bool(false), 0
			case "fighting beside patient":
				healer.o.Players["5"].InCombat = true
			case "owner restored":
				healer.o.Navigation.OwnerGuid = 6
				healer.o.Party.Messages = nil
				tick(healer)
				healer.o.Navigation.OwnerGuid = 4
				healer.o.Party.Messages = []*actionsv1.PartyAddonMessage{order}
			case "unverified motion":
				healer.o.Navigation.MotionUnconfirmed = true
			case "recovery off":
				healer.o.Recovery.Enabled = false
			case "not requested":
				healer.o.HostRequested = proto.Bool(false)
			case "independent":
				healer.o.Navigation.Independent = true
			case "follower changed":
				healer.o.Navigation.OwnerGuid = 6
			case "released":
				healer.o.Recovery.ReleaseWritten = true
			case "earlier order":
				order.AgeMs = 2500
			case "short order":
				order.Body = strings.Join(strings.Split(order.Body, "|")[:5], "|")
			case "old visit":
				healer.o.VisitId++
			case "new death":
				healer.o.Recovery.DeathEpoch++
			case "pending offer":
				healer.o.Recovery.ResurrectionOffer = &actionsv1.ResurrectionOffer{CasterGuid: 5, Revision: 1, DeathEpoch: 1}
			}
			release, _ := tick(healer).Output["action"].(map[string]any)
			if (release["capability"] == "release_spirit") != (mode == "release") {
				t.Fatal("wrong patient response", release)
			}
		})
	}
}

// Seed real one-use decisions and retain their identities across an actual
// session reload into the unmodified bundle. No movement is executed.
func seedUncertainApproaches(t *testing.T, p *fallbackPolicyTest, o *actionsv1.EncounterObservationResponse, src string) {
	t.Helper()
	ctx := context.Background()
	const entry = "local function decide(frame)"
	seed := strings.Replace(src, entry, entry+`
    if frame.input.kind=="approach_fixture" then
        return {action={capability="approach_target",sessionId=frame.session_id,selfGuid="`+fallbackGUID(o.SelfGuid)+`",visitId="`+fallbackGUID(o.VisitId)+`"}}
    end`, 1)
	if _, err := p.host.Reload(ctx, seed, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
	for range 80 {
		d, err := p.host.Decide(ctx, map[string]any{"kind": "approach_fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id, err := p.host.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: o.SessionId, ActionID: id, Outcome: behavior.ActionUnknown, Payload: map[string]any{"capability": "approach_target"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.host.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.host.Reload(ctx, src, p.host.Status().Revision); err != nil {
		t.Fatal(err)
	}
}

// When the owner has left sight, a last-seen follow refresh is a separate
// proposal. A refused refresh must not swallow an unrelated party report.
func TestDungeonReportStandsAloneWhenFollowingLastSeen(t *testing.T) {
	src := dungeonSource(t)
	for _, class := range []uint32{8, 4} {
		t.Run(fallbackGUID(uint64(class)), func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			self, owner := o.Players["4"], o.Players["3"]
			self.ClassKnown, self.ClassId = true, class
			self.CombatKnown, self.InCombat = true, false
			self.HealthKnown, self.Health, self.MaxHealth = true, 1600, 2000
			self.PositionKnown, self.MovementKnown, self.PositionRevision = true, true, 11
			o.HostRequested, o.HostOwned = proto.Bool(true), proto.Bool(true)
			o.Party.Group.LeaderGuid = 3
			o.Navigation.OwnerGuid = 3
			o.Navigation.FollowFormationSupported, o.Navigation.GroundNavigationConfigured = true, true
			o.Navigation.FollowRevision = 12
			o.Navigation.Following = true
			o.Recovery = &actionsv1.RecoveryState{Enabled: true}
			o.Targets = nil
			owner.PositionKnown, owner.PositionRevision, owner.X = true, 17, self.X+15
			owner.ClassKnown, owner.ClassId = true, 1
			owner.HealthKnown, owner.Health = true, 1200
			o.Navigation.FollowOwner = owner
			tick := func() behavior.Decision { withFields(o); return p.decide(p.observe(o)) }
			if class == 4 {
				seedUncertainApproaches(t, p, o, src)
			}
			tick()
			owner.Present = false
			checkFollow := func(d behavior.Decision) {
				f, _ := d.Output["followFormation"].(map[string]any)
				if f["phase"] != "following_last_seen_position" {
					t.Fatal("expected ordinary follow", f, d.Output["phase"], d.Output["action"])
				}
			}
			checkFollow(tick())
			o.Party.Messages = []*actionsv1.PartyAddonMessage{{Sequence: 17, SenderGuid: 3, Body: "regroup_check|r17-200-1|429|7"}}
			d := tick()
			a, _ := d.Output["action"].(map[string]any)
			if a["capability"] != "send_party_message" || a["body"] != "regroup_state|r17-200-1|429|7|1|"+fallbackGUID(uint64(class))+"|0" || d.Output["encounterOwnership"] == nil {
				t.Fatal("missing owned report", a, d.Output["deathRecovery"], d.Output["phase"], o.Party.Group)
			}
			if d.Output["followFormation"] != nil {
				t.Fatal("stale follow blocks report", d.Output["followFormation"])
			}
			settleSignal(t, p, d, behavior.ActionSettledUnverified)
			if _, err := p.host.Reload(context.Background(), src+"\n-- after report", p.host.Status().Revision); err != nil {
				t.Fatal(err)
			}
			next := tick()
			checkFollow(next)
			if next.Output["action"] != nil {
				t.Fatal("repeated report", next.Output["action"])
			}
			if class == 4 && len(p.host.Outstanding()) != 80 {
				t.Fatal("lost unrelated UNKNOWNs")
			}
		})
	}
}

// Only a renewed, answered party request authorizes one verified leg.
// The normal go_to adapter must still own cleanup and never relog.
func TestDungeonReturningMemberVerifiesOneLeg(t *testing.T) {
	src := dungeonSource(t)
	for _, mode := range []string{"walk", "short unknown", "delayed", "arrived", "cancel owned", "cancel foreign", "cancel trade", "cancel movement owner", "stopped short", "retained", "foreign interaction", "replaced lease", "missing lease", "dead health", "self class", "patient class", "peer health", "ghost", "stale", "foreign", "wrong visit", "unknown report", "interrupted", "leader lost", "new authority", "late threat", "unwalked", "unverified points", "nonprogress", "combat", "canceled", "no answer", "another visit", "unknown travel", "owner present"} {
		t.Run(mode, func(t *testing.T) {
			p, o := dungeonFixture(t, src)
			self, owner := o.Players["4"], o.Players["3"]
			self.ClassKnown, self.ClassId = true, 8
			self.CombatKnown, self.InCombat = true, false
			self.HealthKnown, self.Health, self.MaxHealth = true, 1600, 2000
			self.PositionKnown, self.MovementKnown, self.PositionRevision = true, true, 11
			self.X, self.Y, self.Z = 10, 10, 10
			o.HostRequested, o.HostOwned = proto.Bool(true), proto.Bool(true)
			o.Party.Group.LeaderGuid = 3
			o.Navigation.OwnerGuid = 3
			o.Navigation.FollowFormationSupported, o.Navigation.GroundNavigationConfigured = true, true
			o.Navigation.BodyMovementSupported = true
			o.Navigation.FollowRevision = 12
			o.Navigation.Following = true
			o.Recovery = &actionsv1.RecoveryState{Enabled: true}
			danger := o.Targets[fallbackGUID(fallbackNPC)]
			o.Targets = nil
			owner.PositionKnown, owner.PositionRevision, owner.X = true, 17, self.X+15
			owner.ClassKnown, owner.ClassId = true, 1
			owner.HealthKnown, owner.Health = true, 1200
			o.Navigation.FollowOwner = owner
			o.Party.Group.Members = append(o.Party.Group.Members, &partyv1.Member{Guid: 5, Online: true})
			tick := func() behavior.Decision { withFields(o); return p.decide(p.observe(o)) }
			require := func(cap string) behavior.Decision {
				t.Helper()
				d := tick()
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] != cap || d.Output["followFormation"] != nil {
					t.Fatalf("wanted %s got %v phase=%v task=%v follow=%v", cap, a, d.Output["phase"], d.Output["task"], d.Output["followFormation"])
				}
				return d
			}
			if mode == "retained" {
				seedUncertainApproaches(t, p, o, src)
			}
			tick()
			owner.Present = false
			o.Party.Messages = []*actionsv1.PartyAddonMessage{{Sequence: 17, SenderGuid: 3, Body: "regroup_check|r17-200-1|429|7"}}
			if mode != "no answer" {
				d := require("send_party_message")
				result := behavior.ActionSettledUnverified
				if mode == "unknown report" {
					result = behavior.ActionUnknown
				}
				settleSignal(t, p, d, result)
				tick()
			}
			m := &actionsv1.PartyAddonMessage{Sequence: 22, SenderGuid: 3, Body: "regroup_home|r17-200-1|429|7|5|350|10|10|4|1"}
			switch mode {
			case "stale":
				m.AgeMs = 10001
			case "wrong visit":
				m.Body = strings.TrimSuffix(m.Body, "1") + "2"
			case "foreign":
				m.SenderGuid = 5
			case "owner present":
				owner.Present = true
			}
			o.Party.Messages = []*actionsv1.PartyAddonMessage{m}
			switch mode {
			case "stale", "foreign", "wrong visit", "unknown report", "no answer", "owner present":
				d := tick()
				a, _ := d.Output["action"].(map[string]any)
				if a["capability"] == "instance_entry_status" || a["capability"] == "travel_to" {
					t.Fatal("unsafe admission", a)
				}
				return
			}
			settle := func(d behavior.Decision, result map[string]any) {
				t.Helper()
				if mode != "delayed" {
					rangedReadReceipt(t, p, d, result, behavior.ActionConfirmed)
					return
				}
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				cap := d.Output["action"].(map[string]any)["capability"]
				if cap == "acquire_idle_interaction" {
					o.Interaction = &actionsv1.InteractionObservation{Owner: "exploration", Token: "my-lease"}
				}
				if n := tick(); n.Output["action"] != nil {
					t.Fatal("acted during reservation", n.Output["action"])
				}
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": cap, "policy_request_id": d.Output["actionRequestId"], "transport_written": false, "result": result}}})
				if err != nil {
					t.Fatal(err)
				}
			}
			d := require("instance_entry_status")
			settle(d, rangedStatusReply(o))
			d = require("acquire_idle_interaction")
			st := rangedStatusReply(o)
			st["interactionOwner"] = "exploration"
			st["interactionLeaseRemainingMs"] = "30000"
			settle(d, map[string]any{"token": "my-lease", "state": st})
			o.Interaction = &actionsv1.InteractionObservation{Owner: "exploration", Token: "my-lease"}
			d = require("plan_route_leg")
			var pts [][3]float32
			for i := 0; i <= 150; i++ {
				x := float32(i)
				if mode == "nonprogress" {
					x = -x
				}
				pts = append(pts, [3]float32{10 + x, 10, 10})
			}
			if mode == "short unknown" {
				pts = pts[:3]
			}
			route := rangedLegReply(o, pts)
			route["goalReached"], route["guidanceStatus"] = false, "complete_corridor"
			if mode == "unwalked" {
				route["unwalkedEdge"] = map[string]any{}
			}
			if mode == "unverified points" {
				delete(route, "plannedPoints")
			}
			if mode == "interrupted" {
				id, err := p.host.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				o.Navigation.OwnerGuid = 5
				p.observe(o)
				o.Navigation.OwnerGuid = 3
				_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "plan_route_leg", "policy_request_id": d.Output["actionRequestId"], "transport_written": false, "result": route}}})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				settle(d, route)
			}
			switch mode {
			case "foreign interaction":
				o.Interaction.Owner = "trade"
			case "replaced lease":
				o.Interaction.Token = "foreign"
			case "missing lease":
				o.Interaction = nil
			case "dead health":
				self.Health = 0
			case "self class":
				self.ClassId = 4
			case "peer health", "patient class":
				peer := fallbackPlayer(5)
				peer.MapId, peer.CombatKnown, peer.HealthKnown, peer.Health = o.MapId, true, true, 0
				peer.ClassKnown, peer.ClassId = true, 5
				if mode == "patient class" {
					peer.Health = 2000
					peer.ClassId = 4
				}
				o.Players["5"] = peer
			case "ghost":
				o.Recovery.GhostObserved = true
			case "leader lost":
				o.Party.Group.LeaderGuid = 5
			case "new authority":
				o.Navigation.FollowRevision++
			case "combat":
				self.InCombat = true
			case "canceled":
				waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "sig:r17-200-1"})
			case "another visit":
				o.VisitId++
			case "late threat":
				danger.X, danger.Y, danger.Z = 152, 10, 10
				o.Targets = map[string]*actionsv1.EncounterCreature{fallbackGUID(fallbackNPC): danger}
			}
			switch mode {
			case "walk", "short unknown", "delayed", "arrived", "cancel owned", "cancel foreign", "cancel trade", "cancel movement owner", "stopped short", "retained", "unknown travel":
				d = require("travel_to")
				a := d.Output["action"].(map[string]any)
				want := float64(42)
				if mode == "short unknown" {
					want = 12
				}
				if a["x"] != want || a["arrivalDistance"] != 0.5 {
					t.Fatal("went past verified leg", a)
				}
				if mode == "retained" && len(p.host.Outstanding()) != 80 {
					t.Fatal("lost approach custody")
				}
				outcome := behavior.ActionConfirmed
				if mode == "unknown travel" || mode == "short unknown" || strings.HasPrefix(mode, "cancel ") {
					outcome = behavior.ActionUnknown
				}
				st["reason"] = "exploration_within_distance"
				if mode == "arrived" || mode == "stopped short" {
					self.X, self.PositionEstimated, self.WrittenPositionRevision = 42, true, 110
					if mode == "stopped short" {
						self.X = 40
						st["reason"] = "exploration_lease_changed_or_expiring"
					}
					st["moving"], st["traveling"] = false, false
					st["position"] = rangedStatusReply(o)["position"]
					st["position"].(map[string]any)["estimated"] = true
				}
				rangedReadReceipt(t, p, d, st, outcome)
			}
			if mode == "short unknown" {
				if _, err := p.host.Reload(context.Background(), src+"\n-- short", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				for range 4 {
					n := tick()
					task, _ := n.Output["task"].(map[string]any)
					if n.Output["action"] != nil || task["phase"] != "reconcile_travel_to" {
						t.Fatal("unchanged source credited", task, n.Output["action"])
					}
				}
				return
			}
			if strings.HasPrefix(mode, "cancel ") {
				self.Moving = true
				switch mode {
				case "cancel foreign":
					o.Interaction.Token = "other"
				case "cancel trade":
					o.Interaction.Owner = "trade"
				case "cancel movement owner":
					o.Navigation.MovementOwner = &actionsv1.MovementOwnerState{Active: true, Owner: "other"}
				case "cancel owned":
					waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "sig:r17-200-1"})
				}
				if _, err := p.host.Reload(context.Background(), src+"\n-- replaced", p.host.Status().Revision); err != nil {
					t.Fatal(err)
				}
				a, _ := tick().Output["action"].(map[string]any)
				if (a["capability"] == "stop_movement") != (mode == "cancel owned") {
					t.Fatal("wrong custody", a)
				}
				return
			}
			if mode == "arrived" || mode == "stopped short" {
				released := false
				for range 10 {
					decision := tick()
					a, _ := decision.Output["action"].(map[string]any)
					switch a["capability"] {
					case "instance_entry_status":
						rangedReadReceipt(t, p, decision, st, behavior.ActionConfirmed)
					case "release_interaction":
						if released {
							t.Fatal("two releases")
						}
						id, err := p.host.ReserveAction(decision)
						if err != nil {
							t.Fatal(err)
						}
						_, err = p.host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionConfirmed, Payload: map[string]any{"capability": "release_interaction", "phase": "interaction_released", "transport_written": false}}})
						if err != nil {
							t.Fatal(err)
						}
						o.Interaction = nil
						st["interactionOwner"] = ""
						released = true
						if _, err := p.host.Reload(context.Background(), src+"\n-- stopped", p.host.Status().Revision); err != nil {
							t.Fatal(err)
						}
					case nil:
					default:
						t.Fatal("spent leg restarted", a)
					}
					if f, _ := decision.Output["followFormation"].(map[string]any); f["phase"] == "following_last_seen_position" {
						t.Error("backtracked to superseded sighting", f["x"])
					}
				}
				if !released {
					t.Fatal("old leg not closed")
				}
				owner.Present, owner.PositionRevision, owner.X = true, 18, self.X+8
				tick()
				owner.Present = false
				next := tick()
				if f, _ := next.Output["followFormation"].(map[string]any); f["phase"] != "following_last_seen_position" || f["x"] != float64(owner.X) {
					t.Fatal("lost reacquired owner", f)
				}
				return
			}
			for range 4 {
				decision := tick()
				out := decision.Output
				a, _ := out["action"].(map[string]any)
				switch a["capability"] {
				case "travel_to", "plan_route_leg", "self_relog":
					t.Fatal("new or unsafe leg", a)
				case "instance_entry_status":
					rangedReadReceipt(t, p, decision, st, behavior.ActionConfirmed)
				}
			}
		})
	}
}
