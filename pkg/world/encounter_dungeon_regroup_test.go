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
	for _, mode := range []string{"release", "missing", "foreign", "live rescuer", "expired", "other map", "old ticket", "lost leader", "unknown request", "unknown reply", "old visit", "new death", "pending offer", "no owner", "cancel", "independent", "not requested", "recovery off", "released", "follower changed", "earlier order", "owner restored", "unverified motion", "short order", "leader restored", "mismatched guid", "contradicted life", "dead with HP", "bad epoch", "bad visit", "bad responder visit", "lost fight", "unsent order", "held order", "fight before reports", "revival before reports", "new casualty", "fighting beside patient"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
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
			run["regroup"], run["regroupSince"], run["phase"], run["returns"] = true, float64(-65000), "regroup_stalled", float64(1)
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
			request := send(l, tick(l), outcome, 1)
			if !strings.HasPrefix(request.Body, "regroup_check|") {
				t.Fatal(request)
			}
			var healer actor
			for _, id := range []uint64{3, 5, 6, 7} {
				if id == 5 && mode == "missing" {
					continue
				}
				member := makeActor(id)
				if id == 3 {
					healer = member
				}
				if id == 6 && mode == "release" {
					seedUncertainApproaches(t, member.p, member.o, src)
				}
				if mode == "live rescuer" && id == 5 {
					member.o.Players["5"].ClassId = 2
				}
				member.o.Party.Messages = []*actionsv1.PartyAddonMessage{request}
				outcome = behavior.ActionSettledUnverified
				if id == 3 && mode == "unknown reply" {
					outcome = behavior.ActionUnknown
				}
				d := tick(member)
				if id == 6 && mode == "release" {
					holds, _ := d.Output["retainedUnknownActions"].([]any)
					if len(holds) != 80 || len(member.p.host.Outstanding()) != 80 {
						t.Fatal("lost movement receipts", len(holds))
					}
				}
				answer := send(member, d, outcome, id)
				if id == 6 && mode == "release" && len(member.p.host.Outstanding()) != 80 {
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
