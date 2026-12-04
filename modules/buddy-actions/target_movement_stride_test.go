package buddyactions

import (
	"context"
	"strconv"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestPullBackAdvancesGroundRouteBetweenLuaDecisions(t *testing.T) {
	const rank = `{"id":10149,"family":133,"rank":1,"level":1,"name":"Fixture ranged spell","timingKnown":true,"rangeKnown":true,"itemClass":-1,"maxHostile":35,"cost":10,"castMs":3000,"gcdMs":1500,"effects":[{"kind":2,"a":6,"points":40}]}`
	for _, gap := range []time.Duration{200 * time.Millisecond, time.Second} {
		t.Run(gap.String(), func(t *testing.T) {
			x := newCombatExecutionFixture(t, rank, 10149)
			s, f := x.s, x.f
			npc := f.world.RequestedCreature
			npc.X, npc.AttackVictimKnown, npc.AttackVictimGuid, npc.TargetKnown, npc.TargetGuid, npc.UnitFlags = 36, false, 0, false, 0, 0
			f.world.Self.UnitFlags = 0
			f.world.Owner.Health = f.world.Owner.MaxHealth
			f.party.Group.GroupGuid, f.party.Group.LeaderGuid = 7, 3
			toggle(t, s, true)
			s.bodyMotionWait = func(_ context.Context, d time.Duration) error { x.advance(d); return nil }
			x.decide()
			target := encounterGUID(npc.Guid)
			_, err := x.vm.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "pull_back", "id": "spaced", "targetGuid": target, "tankGuid": "3", "spellId": 10149, "deadlineMonotonicMs": 999999999999}})
			if err != nil {
				t.Fatal(err)
			}
			var phases []any
			var approachHeartbeats int
			for range 24 {
				d := x.decide()
				task, _ := d.Output["task"].(map[string]any)
				phases = append(phases, task["phase"])
				a, _ := d.Output["action"].(map[string]any)
				if a == nil {
					x.advance(200 * time.Millisecond)
					s.Tick(context.Background())
					continue
				}
				id, err := x.vm.ReserveAction(d)
				if err != nil {
					t.Fatal(err)
				}
				payload := map[string]any{"capability": a["capability"], "policy_request_id": d.Output["actionRequestId"]}
				outcome := behavior.ActionConfirmed
				switch a["capability"] {
				case "movement_owner":
					payload["mode"], payload["owner"] = a["mode"], a["owner"]
					if a["mode"] == "release" {
						r := new(actionsv1.MovementOwnerRelease)
						instanceEntryPolicyDecode(t, a, r, "sessionId", "selfGuid", "owner", "token")
						result, err := s.ReleaseMovement(x.ctx, r)
						if err != nil {
							t.Fatal(err)
						}
						payload["result"] = instanceEntryPolicyJSON(t, result)
					} else {
						r := new(actionsv1.MovementOwnerRequest)
						instanceEntryPolicyDecode(t, a, r, "sessionId", "selfGuid", "owner", "token", "leaseMs")
						result, err := s.AcquireMovement(x.ctx, r)
						if err != nil {
							t.Fatal(err)
						}
						payload["result"] = instanceEntryPolicyJSON(t, result)
					}
				case "approach_target":
					r := new(actionsv1.ApproachTargetRequest)
					instanceEntryPolicyDecode(t, a, r, "sessionId", "selfGuid", "visitId", "targetGuid", "rangeYards", "requireLos")
					if r.RangeYards != 33 || !r.RequireLos || r.TargetGuid != npc.Guid {
						t.Fatal("wrong pull constraints", r)
					}
					before := len(f.packets)
					_, err := s.ApproachTarget(x.ctx, r)
					if err != nil {
						t.Fatal(err)
					}
					for _, packet := range f.packets[before:] {
						if packet.Opcode != opcode.MSGMoveHeartbeat {
							continue
						}
						frame, ok := movementinfo.OwnFrame(packet.Payload, s.selfGUID)
						if !ok || frame.X <= 0 {
							t.Fatal("wrong physical approach heartbeat", frame)
						}
						approachHeartbeats++
					}
					outcome = behavior.ActionSettledUnverified
					payload["self_guid"], payload["target_guid"], payload["visit_id"] = encounterGUID(s.selfGUID), target, strconv.FormatUint(r.VisitId, 10)
					payload["transport_written"] = len(f.packets) > before
					if len(f.packets) > before {
						payload["phase"] = "transport_written"
					} else {
						payload["phase"] = "dispatch_unconfirmed_no_retry"
					}
				case "cast_spell":
					if a["spellId"] != float64(10149) || a["targets"].(map[string]any)["objectGuid"] != target || !s.stateLocked().GetTargetMovement().GetReady() ||
						s.state.Moving || s.state.MotionUnconfirmed || !s.state.Following || distance(s.pos, position{x: npc.X}) > 33 {
						t.Fatal("cast before genuine native range/LOS and stop", a, s.pos)
					}
					if approachHeartbeats < 2 {
						t.Fatal("missing physical heartbeats from the selected approaches", approachHeartbeats)
					}
					return
				default:
					t.Fatalf("unexpected action %v in %v", a["capability"], phases)
				}
				_, err = x.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: s.sessionID, ActionID: id, Outcome: outcome, Payload: payload}})
				if err != nil {
					t.Fatal(err)
				}
				// Keep ticking the native body, while Lua gets no new positioning
				// decision and the original target deadline can genuinely expire.
				for elapsed := time.Duration(0); elapsed < gap; elapsed += 200 * time.Millisecond {
					x.advance(200 * time.Millisecond)
					s.Tick(context.Background())
				}
			}
			t.Fatalf("pull did not reach the spell child: X=%.2f START=%d HB=%d STOP=%d phases=%v", s.pos.x, countPackets(f, opcode.MSGMoveStartForward), countPackets(f, opcode.MSGMoveHeartbeat), countPackets(f, opcode.MSGMoveStop), phases)
		})
	}
}

func TestOwnedTargetStrideFencesCompetingAndUncertainMotion(t *testing.T) {
	for _, kind := range []string{"expiry", "writer revoked", "target moved", "final clock slowdown", "owner replaced", "same target replaced", "pending cast", "visit", "unknown heartbeat", "unknown stop"} {
		t.Run(kind, func(t *testing.T) {
			s, f, r, ctx, advance := targetMovementFixture(t)
			lease := acquireMovementForTest(t, s, 3000)
			s.bodyMotionWait = func(_ context.Context, d time.Duration) error {
				advance(d)
				switch kind {
				case "expiry":
					advance(4 * time.Second)
				case "writer revoked":
					s.hostEncounterEpoch++
					s.hostEncounterUntil = time.Time{}
				case "target moved":
					f.world.RequestedCreature.X += 5
				case "final clock slowdown":
					f.onClock = func() { f.onClock = nil; f.world.Self.RunSpeed = 1 }
				case "owner replaced":
					_, err := s.ReleaseMovement(ctx, &actionsv1.MovementOwnerRelease{SessionId: s.sessionID, SelfGuid: s.selfGUID, Owner: lease.GetState().GetMovementOwner().GetOwner(), Token: lease.Token})
					if err != nil {
						t.Fatal(err)
					}
					acquireMovementForTest(t, s, 3000)
				case "same target replaced":
					// A fresh same-target request can keep the original forward input
					// while a different Lua action owns its next physical step.
					advance(-d)
					if _, e := s.ApproachTarget(ctx, r); e != nil {
						t.Fatal(e)
					}
					advance(d)
				case "unknown stop":
					f.onClock = func() { f.onClock = func() { f.onClock = nil; f.failSend = true } }
				case "pending cast":
					s.state.CastPending = true
				case "visit":
					f.world.VisitRevision++
				case "unknown heartbeat":
					f.failSend = true
				}
				return nil
			}
			_, err := s.ApproachTarget(ctx, r)
			if countPackets(f, opcode.MSGMoveStartForward) != 1 || kind != "unknown stop" && s.pos.x != 0 {
				t.Fatal("original START or position changed", s.pos)
			}
			hb, stop := countPackets(f, opcode.MSGMoveHeartbeat), countPackets(f, opcode.MSGMoveStop)
			if kind == "unknown heartbeat" {
				if hb != 1 || stop != 0 || status.Code(err) != codes.Unknown || !s.state.MotionUnconfirmed {
					t.Fatal("ambiguous frame replayed or cleared", hb, stop, err, s.state.MotionUnconfirmed)
				}
				return
			}
			if kind == "unknown stop" {
				if hb != 1 || stop != 1 || s.pos.x <= 0 || status.Code(err) != codes.Unknown || !s.state.MotionUnconfirmed {
					t.Fatal("prior physical heartbeat or uncertain STOP lost", hb, stop, err, s.pos)
				}
				return
			}
			if hb != 0 {
				t.Fatal("revoked stride wrote a heartbeat", hb)
			}
			if kind == "owner replaced" || kind == "same target replaced" || kind == "visit" {
				if stop != 0 {
					t.Fatal("old input stopped replacement", stop)
				}
			} else if stop != 1 || s.state.MotionUnconfirmed {
				t.Fatal("missing exact original cleanup", stop, s.state.MotionUnconfirmed)
			}
		})
	}
}

func TestOwnedTargetStrideRevalidatesBeforeItsFirstWrite(t *testing.T) {
	s, f, r, ctx, advance := targetMovementFixture(t)
	acquireMovementForTest(t, s, 500)
	f.onClock = func() { f.onClock = nil; advance(510 * time.Millisecond) }
	out, err := s.ApproachTarget(ctx, r)
	if err != nil || out.GetMoving() || out.GetTargetMovement().GetReady() || countPackets(f, opcode.MSGMoveStartForward) != 0 || countPackets(f, opcode.MSGMoveHeartbeat) != 0 {
		t.Fatal("expired owner entered physical positioning", err, out)
	}
}
