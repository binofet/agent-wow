package world

import (
	"context"
	"strings"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"google.golang.org/protobuf/proto"
)

// Exercise the real ladder press and capture both sides of the admission
// receipt. A completed relog starts another session with an empty ledger.
func TestClearAreaResumesOwnLadderRelog(t *testing.T) {
	ctx := context.Background()
	src := strings.NewReplacer("ladder_start_ms=30000", "ladder_start_ms=0", "ladder_relog_ms=300000", "ladder_relog_ms=0",
		`local ladder_rungs={"retry","flank","intercept","step","relog"}`, `local ladder_rungs={"relog"}`).Replace(rangedRouteSource(t, ""))
	const fn = "local function decide(frame)\n"
	src = strings.Replace(src, fn, fn+`    frame.clock.monotonicMs=frame.input.poseTestMs or frame.clock.monotonicMs
    if frame.input.trimPending and #frame.pending==2 then frame.pending[2]=nil;frame.pending_truncated=true end
`, 1)
	old, err := behavior.NewSession(ctx, fallbackSession, src)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	p, o := &fallbackPolicyTest{t: t, host: old}, leaderPlanObservation()
	o.MapId = proto.Uint32(429)
	o.Players["3"].X = 12
	for _, q := range o.Players {
		q.MapId = o.MapId
		q.CombatKnown = true
	}
	o.Targets[fallbackGUID(fallbackNPC)].MapId = o.MapId
	p.decide(observeSparseEncounter(t, p, o))
	waitTaskCommand(t, p, map[string]any{"task": "clear_area", "id": "clear-old", "spellId": 3018, "areaYards": 50, "maxPulls": 40, "maxAdvances": 20, "markIcon": 0, "settleMs": 0, "excludeEntries": []any{777}})
	var d behavior.Decision
	for i := 0; i < 4; i++ {
		d = p.decide(observeSparseEncounter(t, p, o))
		if d.Output["action"] != nil {
			break
		}
	}
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "self_relog" || a["reason"] != "never_stop_ladder" {
		t.Fatalf("expected the last rung: %v, task=%v", a, d.Output["task"])
	}
	id, err := old.ReserveAction(d)
	if err != nil {
		t.Fatal(err)
	}
	capture := func() map[string]any {
		c, err := old.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		plan := c.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)["plan"].(map[string]any)
		plan["pulls"], plan["advances"] = float64(9), float64(10)
		return c.Checkpoint
	}
	pending := capture()
	const relog = "relog-1797536621000-1"
	if _, err := old.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: fallbackSession, ActionID: id, Outcome: behavior.ActionSettledUnverified,
		Payload: map[string]any{"capability": "self_relog", "policy_request_id": d.Output["actionRequestId"], "phase": "relog_requested", "reason": "never_stop_ladder", "relogId": relog}}}); err != nil {
		t.Fatal(err)
	}
	if err := old.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	admitted := capture()
	waitTaskCommand(t, p, map[string]any{"task": "wait_here", "id": "owner-hold"})
	if err := old.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	replaced := capture()
	waitTaskCommand(t, p, map[string]any{"task": "cancel_task", "id": "owner-hold"})
	waitTaskCommand(t, p, map[string]any{"task": "cancel_plan", "id": "clear-old"})
	if err := old.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	cancelled := capture()
	for _, tc := range []string{
		"captured reservation", "admission applied", "new session pending", "retained history", "same visit number",
		"missing event", "legacy host", "wrong request", "wrong reason", "wrong relog", "unknown relog", "other active", "truncated", "manual",
		"failed", "unconfirmed logout", "no restore", "other session", "other body", "other map", "other leader", "other group",
		"death", "gm hold", "active recovery", "cancel before capture", "hold before capture", "cancel", "replacement", "replaced visit", "unrelated cancel",
		"witness", "cancel during witness", "owner regain", "frozen", "witness still inferred", "uncertain step",
		"native step", "native prefix", "native witness", "native witness patrol", "missing dispatch",
		"missing position", "missing movement", "missing movement inferred", "changing gaps", "cancel while missing",
		"expired ability anchor", "expired ability witness", "expired ability step", "expired ability owner floor",
		"expired ability reserved move", "expired ability unknown move", "expired ability accepted move",
		"expired ability hidden move", "expired ability hidden unknown",
	} {
		t.Run(tc, func(t *testing.T) {
			checkpoint := pending
			row := map[string]any{"actionId": fallbackGUID(id), "outcome": "reserved", "capability": "self_relog", "transport_written": false}
			abandoned := []any{row}
			switch tc {
			case "hold before capture":
				checkpoint = replaced
				abandoned = []any{}
			case "cancel before capture":
				checkpoint = cancelled
				abandoned = []any{}
			case "retained history":
				abandoned = append(abandoned, map[string]any{"actionId": "71", "capability": "travel_to", "outcome": "unknown", "transport_written": "unknown"})
			case "admission applied", "wrong relog":
				checkpoint = admitted
				abandoned = []any{}
			case "other active":
				abandoned = append(abandoned, map[string]any{"actionId": "70", "capability": "travel_to", "outcome": "transport_accepted"})
			case "unknown relog":
				row["outcome"] = "unknown"
			}
			const nextID = "next-session"
			next, err := behavior.NewSessionWithOptions(ctx, nextID, src, behavior.SessionOptions{Restore: &behavior.SessionRestore{Checkpoint: checkpoint, FromSessionID: fallbackSession}})
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			q := &fallbackPolicyTest{t: t, host: next}
			ob := proto.Clone(o).(*actionsv1.EncounterObservationResponse)
			ob.SessionId = nextID
			ob.VisitId++
			ob.Players["4"].X = 14
			e := map[string]any{"relogId": relog, "outcome": "completed", "phase": "policy_restored", "reason": "never_stop_ladder", "stateRestored": true, "requestedBy": "lua", "policyCommandsCommitted": true,
				"logoutConfirmed": true, "requestActionId": fallbackGUID(id), "previousSessionId": fallbackSession, "abandonedActions": abandoned, "abandonedActionsTotal": float64(len(abandoned)), "abandonedActionsTruncated": false}
			switch tc {
			case "legacy host":
				delete(e, "policyCommandsCommitted")
			case "same visit number":
				ob.VisitId = o.VisitId
			case "wrong reason":
				e["reason"] = "unroutable_to_leader"
			case "wrong relog":
				e["relogId"] = "another"
			case "other body":
				ob.SelfGuid = 3
				ob.Party.Group.LeaderGuid = 3
			case "no restore":
				e["stateRestored"] = false
			case "active recovery":
				ob.Recovery = &actionsv1.RecoveryState{Active: true}
			case "truncated":
				e["abandonedActionsTruncated"] = true
			case "wrong request":
				e["requestActionId"] = "100"
			case "manual":
				e["requestedBy"] = "rpc"
			case "failed":
				e["outcome"] = "failed"
			case "unconfirmed logout":
				e["logoutConfirmed"] = false
			case "other session":
				e["previousSessionId"] = "other"
			case "other map":
				ob.MapId = proto.Uint32(189)
			case "other leader":
				ob.Party.Group.LeaderGuid = 3
			case "other group":
				ob.Party.Group.GroupGuid++
			case "death":
				ob.Players["4"].Alive = proto.Bool(false)
			case "gm hold":
				ob.Interaction = &actionsv1.InteractionObservation{Owner: "recovery"}
			}
			if tc != "missing event" {
				if _, err := next.Enqueue(behavior.Event{Kind: "self_relog", Value: e}); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "cancel" {
				waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "clear-old"})
			}
			if tc == "replacement" {
				waitTaskCommand(t, q, map[string]any{"task": "wait_here", "id": "owner-hold"})
			}
			data := func() map[string]any {
				s, err := next.State(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return s.Checkpoint["data"].(map[string]any)["tasks"].(map[string]any)["data"].(map[string]any)
			}
			if kind, ok := strings.CutPrefix(tc, "expired ability "); ok {
				checkClearRelogExpiry(t, kind, q, ob, data)
				return
			}
			var latest behavior.Decision
			tick := func() {
				t.Helper()
				latest = q.decide(observeSparseEncounter(t, q, ob))
				if a, _ := latest.Output["action"].(map[string]any); a["capability"] == "self_relog" || a["capability"] == "travel_to" {
					t.Fatal("replayed the old relog", a)
				}
			}
			ok := tc == "captured reservation" || tc == "admission applied" || tc == "new session pending" || tc == "retained history" || tc == "same visit number" || tc == "unrelated cancel"
			if tc == "owner regain" {
				waitTaskCommand(t, q, map[string]any{"task": "regain_floor", "id": "owner-witness", "witness": true})
			}
			at := func(ms int) map[string]any {
				t.Helper()
				if ms == 61000 {
					if _, err := next.Reload(ctx, src+"\n-- waiting for pose", next.Status().Revision); err != nil {
						t.Fatal(err)
					}
				}
				seq := observeSparseEncounter(t, q, ob)
				d, err := next.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": seq, "poseTestMs": float64(ms)})
				if err != nil {
					t.Fatal(err)
				}
				return d.Output
			}
			switch tc {
			case "missing position", "missing movement", "missing movement inferred", "changing gaps", "cancel while missing":
				me := ob.Players["4"]
				me.PositionKnown = tc != "missing position" && tc != "changing gaps"
				me.MovementKnown = !me.PositionKnown
				me.PositionInferred = tc == "missing movement inferred"
				for _, ms := range []int{1000, 60999, 61000, 121000} {
					if tc == "changing gaps" && ms == 60999 {
						me.PositionKnown, me.MovementKnown = true, false
					}
					out := at(ms)
					s := data()
					if out["action"] != nil || s["plan"] != nil || s["clearResume"] == nil || s["current"] != nil || s["next"] != nil {
						t.Fatal("missing observations must not authorize a pose press or lose the goal", out["action"], out["task"])
					}
					task, _ := out["task"].(map[string]any)
					fault, _ := task["poseFault"].(map[string]any)
					if ms < 61000 {
						if fault != nil || s["poseFault"] != nil {
							t.Fatal("early pose diagnostic", task)
						}
						continue
					}
					reason := "movement_unknown"
					if !me.PositionKnown {
						reason = "position_unknown"
					}
					log, _ := s["poseFault"].(map[string]any)
					if task["id"] != "c-"+relog || fault["reason"] != reason || fault["elapsedMs"] != float64(60000) ||
						fault["positionKnown"] != me.PositionKnown || fault["movementKnown"] != me.MovementKnown ||
						fault["actionId"] != nil || fault["positionRevision"] != nil || log["count"] != float64(1) {
						t.Fatal("missing, repeated or fabricated pose diagnostic", task)
					}
				}
				if tc == "cancel while missing" {
					waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "clear-old"})
				}
				me.PositionKnown, me.MovementKnown, me.PositionInferred = true, true, false
				me.X, me.PositionRevision = 15, me.PositionRevision+1
				out := at(121001)
				s := data()
				if tc == "cancel while missing" {
					if s["plan"] != nil || s["clearResume"] != nil || out["action"] != nil {
						t.Fatal("resumed a canceled wait", out["action"], out["task"])
					}
					return
				}
				plan, _ := s["plan"].(map[string]any)
				anchor, _ := plan["anchor"].(map[string]any)
				if plan["goalId"] != "clear-old" || anchor["x"] != float64(15) || s["clearResume"] != nil {
					t.Fatal("no fresh clear from the first real anchor", plan)
				}
				return
			}
			// Plain body input settles its ledger row even when the native
			// phase says the write is unconfirmed. There is no reconciliation flag.
			var phase string
			switch tc {
			case "native step", "native prefix":
				phase = "transport_unconfirmed_no_retry"
			case "native witness", "native witness patrol":
				phase = "witness_pose_unconfirmed_no_retry"
			case "missing dispatch":
				phase = "dispatch_unconfirmed_no_retry"
			}
			if tc == "witness" || tc == "cancel during witness" || tc == "frozen" || tc == "witness still inferred" || tc == "uncertain step" || phase != "" {
				me := ob.Players["4"]
				me.GroundRunSpeed = proto.Float32(7)
				me.PositionInferred = tc == "witness" || tc == "cancel during witness" || tc == "witness still inferred" || phase == "witness_pose_unconfirmed_no_retry"
				var actionID uint64
				me.Moving, me.PositionAgeMs = !me.PositionInferred, 9000
				press := func(witness bool, outcome behavior.ActionOutcome) {
					t.Helper()
					for i := 0; i < 6; i++ {
						tick()
						a, _ := latest.Output["action"].(map[string]any)
						if a == nil {
							continue
						}
						if a["capability"] != "move_body" || (a["witnessPose"] == true) != witness ||
							!witness && a["respectCreatureClearances"] != true {
							t.Fatal("unexpected pose recovery", a)
						}
						op, err := next.ReserveAction(latest)
						if err != nil {
							t.Fatal(err)
						}
						req := latest.Output["actionRequestId"]
						tick()
						if latest.Output["action"] != nil || next.Status().PendingActive != 1 || data()["plan"] != nil {
							t.Fatal("lost pose reservation", latest.Output["action"])
						}
						if tc == "cancel during witness" {
							waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "clear-old"})
						}
						actionID = op
						payload := map[string]any{"capability": "move_body", "policy_request_id": req,
							"self_guid": a["selfGuid"], "visit_id": a["visitId"], "sequence_id": a["sequenceId"],
							"transport_written": outcome == behavior.ActionSettledUnverified, "effect_observed": false}
						if phase != "" {
							payload["phase"], payload["transport_written"] = phase, tc == "native prefix"
						}
						if _, err := next.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
							SessionID: nextID, ActionID: op, Outcome: outcome, Payload: payload}}); err != nil {
							t.Fatal(err)
						}
						return
					}
					t.Fatalf("no recovery press, witness=%t, task=%v", witness, latest.Output["task"])
				}
				if me.PositionInferred || phase != "" {
					press(me.PositionInferred, behavior.ActionSettledUnverified)
				}
				if tc == "uncertain step" || phase != "" {
					retained := 0
					if phase == "" {
						press(false, behavior.ActionUnknown)
						retained = 1
					}
					for _, ms := range []int{1000, 60999, 61000, 121000} {
						out := at(ms)
						if out["action"] != nil || data()["plan"] != nil {
							t.Fatal("replayed uncertain recovery", out["action"])
						}
						_, rows := next.Inspect()
						if len(rows) != retained || retained == 1 && (rows[0].Outcome != behavior.ActionUnknown || rows[0].ActionID != actionID) {
							t.Fatal("wrong ledger after recovery", rows)
						}
						if me.PositionInferred {
							attempt, _ := data()["witnessTry"].(map[string]any)
							if attempt["outcome"] != "unknown" {
								t.Fatal("uncertain witness eligible for retry", attempt)
							}
						}
						task, _ := out["task"].(map[string]any)
						fault, _ := task["poseFault"].(map[string]any)
						if ms < 61000 {
							if fault != nil {
								t.Fatal("early pose fault", fault)
							}
						} else if fault["reason"] != "floor_outcome_unknown" || fault["elapsedMs"] != float64(60000) || fault["actionId"] != fallbackGUID(actionID) ||
							phase != "" && fault["phase"] != phase ||
							fault["positionRevision"] != fallbackGUID(me.PositionRevision) || data()["poseFault"].(map[string]any)["count"] != float64(1) {
							t.Fatal("missing or repeated 60s diagnostic", task)
						}
					}
					// Cross the proactive witness retry threshold on this same pose.
					for i := 1; i <= 21; i++ {
						if a := at(121000 + i)["action"]; a != nil {
							t.Fatal("repeated unconfirmed press", a)
						}
					}
					// A stopped, non-inferred observation can now form an anchor,
					// but the same revision cannot resolve an uncertain press.
					me.Moving, me.PositionInferred = false, false
					out := at(121022)
					if out["action"] != nil || data()["plan"] != nil {
						t.Fatal("unchanged revision released uncertain recovery", out["action"])
					}
					if tc == "native witness" {
						// An unengaged enemy is in reach. The proximity policy
						// must see the retired witness too, without a fake ledger row.
						proximity, _ := out["proximity"].(map[string]any)
						if proximity["phase"] != "awaiting_pose_evidence" || proximity["actionId"] != fallbackGUID(actionID) {
							t.Fatal("automatic step lost the uncertain witness", proximity)
						}
					}
					if tc == "native witness patrol" {
						// The same observed loop that makes a free leader evade
						// must not install an internal go_to over the waiting goal.
						ob.Targets[fallbackGUID(fallbackNPC)].X = 110
						c := addPatrol(ob, 30, 70)
						c.MapId = ob.MapId
						for i, y := range append(patrolLoop(), 40, 30, 20) {
							c.Y = y
							out = at(121023 + i)
							task, _ := out["task"].(map[string]any)
							if task["kind"] == "go_to" || out["action"] != nil {
								t.Fatal("automatic evasion took over an unresolved pose", task, out["action"])
							}
						}
						checkWait := func() {
							t.Helper()
							s := data()
							r, _ := s["clearResume"].(map[string]any)
							u, _ := r["uncertainPose"].(map[string]any)
							if s["evaded"] != nil || r["goalId"] != "clear-old" || u["actionId"] != fallbackGUID(actionID) ||
								u["revision"] != fallbackGUID(me.PositionRevision) || u["phase"] != phase {
								t.Fatal("lost the waiting clear or its original witness", s["evaded"], u)
							}
						}
						checkWait()
						// A real attack on the leader still gets a response.
						c.X, c.Y, c.Engaged, c.MeleeReady = me.X+2, me.Y, true, true
						me.InCombat = true
						key := fallbackGUID(clearPatrolNPC)
						ob.Engagement = map[string]*actionsv1.EncounterEngagement{key: {VictimGuid: fallbackSelf}}
						out = at(121200)
						a, _ := out["action"].(map[string]any)
						t.Logf("response to the engaged patrol: %v", a["capability"])
						if a["targetGuid"] != key || a["capability"] != "offense" && a["capability"] != "melee_start" {
							t.Fatal("waiting clear suppressed defense", a, out["focusGuid"], out["task"])
						}
						checkWait()
						waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "clear-old"})
						me.InCombat, c.Engaged, c.Alive = false, false, proto.Bool(false)
						delete(ob.Engagement, key)
						me.PositionRevision++
						at(121201)
						if s := data(); s["clearResume"] != nil || s["plan"] != nil {
							t.Fatal("ignored the owner's cancellation after a patrol", s["plan"])
						}
						return
					}
					me.PositionRevision++
					at(121023)
					if plan, _ := data()["plan"].(map[string]any); plan["goalId"] != "clear-old" || next.Status().Pending != retained || next.Status().PendingActive != 0 {
						t.Fatal("fresh anchor did not release wait with original ledger intact", plan)
					}
					return
				}
				if tc == "frozen" || tc == "witness still inferred" {
					press(false, behavior.ActionSettledUnverified)
				}
				me.Moving, me.PositionInferred = false, false
				me.PositionRevision++
				tick()
				ok = tc != "cancel during witness"
			}
			if ok || tc == "replaced visit" {
				ob.Party.Group.Known = false
				tick()
				if plan, _ := data()["plan"].(map[string]any); plan["sessionId"] == nextID {
					t.Fatal("started before leadership observed")
				}
				switch tc {
				case "replaced visit":
					ob.VisitId++
				case "unrelated cancel":
					waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "another-plan"})
				}
				ob.Party.Group.Known = true
				if tc == "new session pending" {
					substitute, err := next.AdmitSubstitute(latest, map[string]any{"action": map[string]any{"capability": "instance_entry_status"}})
					if err != nil {
						t.Fatal(err)
					}
					active, err := next.ReserveAction(substitute)
					if err != nil {
						t.Fatal(err)
					}
					tick()
					if data()["plan"] != nil || next.Status().PendingActive != 1 {
						t.Fatal("resumed over active operation")
					}
					if _, err := next.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: nextID, ActionID: active, Outcome: behavior.ActionFailed, Payload: map[string]any{"capability": "instance_entry_status"}}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			tick()
			if !ok {
				if tc == "replaced visit" && (data()["plan"] != nil || latest.Output["action"] != nil) {
					t.Fatal("resumed on a replacement visit", latest.Output["action"])
				}
				ob = proto.Clone(o).(*actionsv1.EncounterObservationResponse)
				ob.SessionId = nextID
				ob.VisitId++
				tick()
				if s := data(); s["plan"] != nil || s["clearResume"] != nil {
					t.Fatalf("stale clear survived %s: %v", tc, s["plan"])
				}
				return
			}
			s := data()
			plan, _ := s["plan"].(map[string]any)
			anchor, _ := plan["anchor"].(map[string]any)
			if plan["kind"] != "clear_area" || plan["id"] != "c-"+relog || plan["goalId"] != "clear-old" || plan["resumedFrom"] != "clear-old" ||
				!planHistoryHas(plan, "clear_resumed", "") || plan["sessionId"] != nextID || plan["visitId"] != fallbackGUID(ob.VisitId) || anchor["x"] != float64(14) ||
				plan["pulls"] != float64(9) || plan["advances"] != float64(10) || plan["maxPulls"] != float64(40) || plan["maxAdvances"] != float64(20) ||
				plan["spellId"] != float64(3018) || plan["icon"] != float64(0) || plan["exclude"].([]any)[0] != float64(777) || s["clearResume"] != nil || s["current"] != nil || s["next"] != nil || next.Status().Pending != 0 {
				t.Fatalf("want one fresh goal at the new anchor with remaining budgets: %v, last=%v", plan, s["lastPlan"])
			}
			if tc == "captured reservation" {
				a, _ := latest.Output["action"].(map[string]any)
				body, _ := a["body"].(string)
				if a["capability"] != "send_party_message" || a["sessionId"] != nextID || !strings.HasPrefix(body, "pull|c-"+relog+"-1|") || latest.Output["actionRequestId"] != "plan:c-"+relog+":1" {
					t.Fatal("expected a fresh pull announcement", a)
				}
				settle := func() {
					t.Helper()
					op, err := next.ReserveAction(latest)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := next.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
						SessionID: nextID, ActionID: op, Outcome: behavior.ActionSettledUnverified,
						Payload: map[string]any{"capability": a["capability"], "policy_request_id": latest.Output["actionRequestId"], "transport_written": true}}}); err != nil {
						t.Fatal(err)
					}
				}
				settle()
				waitTaskCommand(t, q, map[string]any{"task": "cancel_plan", "id": "clear-old"})
				tick()
				abort, _ := latest.Output["action"].(map[string]any)
				if abort["body"] != "abort|c-"+relog+"-1" {
					t.Fatal("missing abort for the new pull", abort)
				}
				settle()
				tick()
				if data()["plan"] != nil || data()["lastPlan"].(map[string]any)["result"] != "canceled" {
					t.Fatal("the original owner could not cancel the resumed clear")
				}
			}
		})
	}
}

// A genuine defensive press in the new session can outlive its stun. Its
// retained receipt cannot be mistaken for a fresh move or for a spell GO.
func checkClearRelogExpiry(t *testing.T, kind string, q *fallbackPolicyTest, ob *actionsv1.EncounterObservationResponse, data func() map[string]any) {
	t.Helper()
	host := q.host
	at := func(ms int) behavior.Decision {
		t.Helper()
		seq := observeSparseEncounter(t, q, ob)
		d, err := host.Decide(t.Context(), map[string]any{"kind": "encounter", "observationSequence": seq,
			"poseTestMs": float64(ms), "trimPending": strings.HasPrefix(kind, "hidden")})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	settle := func(id uint64, outcome behavior.ActionOutcome, payload map[string]any) {
		t.Helper()
		if _, err := host.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: ob.SessionId, ActionID: id, Outcome: outcome, Payload: payload}}); err != nil {
			t.Fatal(err)
		}
	}
	ob.Party.Group.Known = false
	selfControlAura(ob, 853, 12, 20000)
	pvpTrinket(ob, true)
	d := at(500)
	a, _ := d.Output["action"].(map[string]any)
	if a["capability"] != "fear_break" || a["spellId"] != float64(42292) {
		t.Fatal("expected the defensive trinket", a, d.Output["task"])
	}
	id, err := host.ReserveButtonPress(d)
	if err != nil {
		t.Fatal(err)
	}
	settle(id, behavior.ActionTransportAccepted, map[string]any{"capability": "fear_break", "self_guid": "4", "transport_written": true})
	ob.Support = nil
	d = at(1000) // first sight of the accepted row
	if kind == "owner floor" {
		// A superseding owner task cannot borrow the clear's exception.
		waitTaskCommand(t, q, map[string]any{"task": "regain_floor", "id": "owner-floor", "witness": true})
		ob.Party.Group.Known = true
		out := at(7000).Output
		s := data()
		c, _ := s["current"].(map[string]any)
		if s["clearResume"] != nil || c["id"] != "owner-floor" || out["action"] != nil {
			t.Fatal("owner floor task borrowed the clear's expiry", out["task"], out["action"])
		}
		return
	}
	me := ob.Players["4"]
	blocked := kind != "anchor" && kind != "step" && kind != "witness"
	if blocked {
		// A second real reservation tests both full and trimmed projections.
		sub, err := host.AdmitSubstitute(d, map[string]any{"action": map[string]any{"capability": "move_body", "selfGuid": "4",
			"sessionId": ob.SessionId, "visitId": fallbackGUID(ob.VisitId), "durationMs": float64(200)}})
		if err != nil {
			t.Fatal(err)
		}
		op, err := host.ReserveAction(sub)
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case "unknown move", "hidden unknown":
			settle(op, behavior.ActionUnknown, map[string]any{"capability": "move_body"})
		case "accepted move":
			settle(op, behavior.ActionTransportAccepted, map[string]any{"capability": "move_body", "transport_written": true})
		}
		at(1100)
	}
	ob.Party.Group.Known = kind != "witness"
	me.PositionInferred = kind == "witness"
	if kind == "step" {
		me.Moving, me.PositionAgeMs, me.GroundRunSpeed = true, 9000, proto.Float32(7)
	}
	checkHeld := func(ms int) {
		t.Helper()
		d := at(ms)
		if s := data(); d.Output["action"] != nil || s["plan"] != nil || s["clearResume"] == nil {
			t.Fatal("released before the complete expiry proof", ms, d.Output["action"], d.Output["task"])
		}
	}
	checkHeld(6999)
	if blocked {
		checkHeld(7000)
		me.PositionInferred = true
		checkHeld(31000)
		if rows := host.Outstanding(); len(rows) != 2 || rows[0].ActionID != id || rows[0].Outcome != behavior.ActionTransportAccepted {
			t.Fatal("changed original custody", rows)
		}
		return
	}
	if kind == "witness" {
		checkHeld(7000) // the expiry alone cannot establish leadership
		ob.Party.Group.Known = true
	}
	d = at(7000)
	rows, _ := d.Output["retainedUnknownActions"].([]any)
	if len(rows) != 1 {
		t.Fatal("missing expired ability", rows)
	}
	row := rows[0].(map[string]any)
	if row["action_id"] != fallbackGUID(id) || row["custody"] != "expired_unverified" || row["acceptedAgeMs"] != float64(6000) {
		t.Fatal("incorrect expiry evidence", row)
	}
	if kind != "anchor" {
		a, _ = d.Output["action"].(map[string]any)
		if a["capability"] != "move_body" || (a["witnessPose"] == true) != (kind == "witness") || kind == "step" && a["respectCreatureClearances"] != true {
			t.Fatal("pose child still waiting after expiry", a, d.Output["task"])
		}
		op, err := host.ReserveAction(d)
		if err != nil || op == id {
			t.Fatal("missing distinct pose operation", op, err)
		}
		checkHeld(7001)
		settle(op, behavior.ActionSettledUnverified, map[string]any{"capability": "move_body", "policy_request_id": d.Output["actionRequestId"], "transport_written": true})
		if kind == "step" {
			me.X++
			me.GroundRunSpeed = nil
		}
		me.Moving, me.PositionInferred = false, false
		me.PositionRevision++
		for ms := 7002; ms < 7007; ms++ {
			d = at(ms)
			if d.Output["action"] != nil || data()["plan"] != nil {
				break
			}
		}
	}
	plan, _ := data()["plan"].(map[string]any)
	a, _ = d.Output["action"].(map[string]any)
	if plan["goalId"] != "clear-old" || a["capability"] != "send_party_message" || a["sessionId"] != ob.SessionId {
		t.Fatal("expired ability still stranded the restored clear", a, d.Output["task"])
	}
	signal, err := host.ReserveAction(d)
	if err != nil || signal == id {
		t.Fatal("the new pull needs its own reservation", signal, err)
	}
	settle(signal, behavior.ActionSettledUnverified, map[string]any{"capability": "send_party_message",
		"policy_request_id": d.Output["actionRequestId"], "transport_written": true})
	if err := host.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if orig := host.Outstanding(); len(orig) != 1 || orig[0].ActionID != id || orig[0].Outcome != behavior.ActionTransportAccepted || orig[0].Action["capability"] != "fear_break" {
		t.Fatal("changed expired ability custody", orig)
	}
}
