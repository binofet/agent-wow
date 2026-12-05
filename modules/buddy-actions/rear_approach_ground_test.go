package buddyactions

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
)

func TestRearApproachRecoversAcrossMeasuredLedge(t *testing.T) {
	dir := os.Getenv("BUDDY_NAV_MAP_TEST_DATA_DIR")
	if dir == "" {
		t.Skip("set BUDDY_NAV_MAP_TEST_DATA_DIR to copied client geometry including map 109")
	}
	if _, err := os.Stat(filepath.Join(dir, "mmaps", "109.mmap")); os.IsNotExist(err) {
		t.Skip("map 109 is absent from this copied asset set")
	}
	s, f, melee, advance := exactMeleeFixture(t)
	me, enemy := f.world.Self, f.world.RequestedCreature
	me.MapId, me.X, me.Y, me.Z = 109, -481.9539, 50.687534, -172.93097
	enemy.MapId, enemy.X, enemy.Y, enemy.Z = 109, -463.4592, 43.398148, -173.45097
	me.Orientation = float32(math.Atan2(float64(enemy.Y-me.Y), float64(enemy.X-me.X)))
	me.ClassId, me.UnitFlags = 4, 0x80000
	enemy.UnitFlags, enemy.DynamicFlagsKnown = 0x80000, true
	enemy.AttackVictimGuid, enemy.TargetKnown, enemy.TargetGuid = s.selfGUID, true, s.selfGUID
	f.world.NearbyCreatures = []*worldv1.CreatureState{enemy}
	f.world.GroundEffectsSupported, f.world.ObservedPackets = true, 1
	s.navDataDir, s.planMapPath = dir, planMapNavigation
	s.bodyMotionWait = func(_ context.Context, d time.Duration) error { advance(d); return nil }
	activateEncounterWriter(t, s, f)
	auth := modcb.WithPolicyEncounterAccess(modcb.WithPolicySpell(context.Background(), testEncounterKey), testEncounterKey, 1)
	md, _ := metadata.FromOutgoingContext(auth)
	ctx := metadata.NewIncomingContext(context.Background(), md)

	// The adjacent heading descends into the lower room. The same actuator
	// must refuse it before writing even when the caller explicitly asks.
	initial := len(f.packets)
	deep, err := s.MoveBody(ctx, &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1,
		SequenceId: 1, Jump: true, BearingRadians: math.Pi / 4})
	if err != nil || deep.GetBodyMovement().GetPhase() != "local_physics_refused" || deep.GetBodyMovement().GetTransportWritten() || len(f.packets) != initial {
		t.Fatalf("deep fall: %v %v, %d packets", err, deep.GetBodyMovement(), len(f.packets)-initial)
	}

	source, err := exec.Command("python3", filepath.Join("..", "..", "dev", "encounter-bundle")).Output()
	if err != nil {
		t.Fatal(err)
	}
	vm, err := behavior.NewSession(ctx, s.sessionID, withClassModules(string(source)))
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	driver := &combatExecutionFixture{t: t, s: s, f: f, vm: vm, ctx: ctx, advance: advance}
	var refused, approached, ready bool
	var probes int
	var finalRange float32
	for turn := 0; turn < 50; turn++ {
		d := driver.decide()
		a, _ := d.Output["action"].(map[string]any)
		if a == nil {
			ready = s.targetMovement.view.Ready && s.targetMovement.view.Phase == "in_position"
			if ready {
				break
			}
			t.Fatalf("turn %d nonmoving policy output %+v", turn, d.Output)
		}
		if a["sessionId"] != s.sessionID || a["selfGuid"] != encounterGUID(s.selfGUID) || a["visitId"] != "1" {
			t.Fatal("foreign action", a)
		}
		id, err := vm.ReserveAction(d)
		if err != nil {
			t.Fatal(err)
		}
		receipt := map[string]any{"capability": a["capability"], "target_guid": a["targetGuid"]}
		outcome := behavior.ActionSettledUnverified
		switch a["capability"] {
		case "melee_start":
			if turn != 0 || a["targetGuid"] != encounterGUID(enemy.Guid) {
				t.Fatal("unexpected attack", turn, a)
			}
			st, err := s.Melee(ctx, melee)
			if err != nil || !st.GetLastMeleeOperation().GetTransportWritten() {
				t.Fatal(err, st.GetLastMeleeOperation())
			}
			acknowledgeExactMeleeStart(t, s, enemy.Guid)
			if !s.state.AutoAttacking || s.autoTarget != enemy.Guid {
				t.Fatal("original attack start unconfirmed")
			}
			outcome = behavior.ActionConfirmed
		case "approach_target":
			if a["targetGuid"] != encounterGUID(enemy.Guid) || a["behind"] != true || a["requireLos"] != true {
				t.Fatal("wrong chase", a)
			}
			finalRange = float32(a["rangeYards"].(float64))
			st, err := s.ApproachTarget(ctx, &actionsv1.ApproachTargetRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
				VisitId: 1, TargetGuid: enemy.Guid, RangeYards: finalRange, Behind: true, RequireLos: true})
			if err != nil {
				t.Fatal(err)
			}
			phase := st.GetTargetMovement().GetPhase()
			refused = refused || phase == "positioning_route_unavailable"
			approached = approached || probes > 0 && phase == "approaching"
			receipt["phase"] = phase
		case "move_body":
			seq, err := strconv.ParseUint(a["sequenceId"].(string), 10, 64)
			if err != nil || !refused || a["observationSequence"] != a["sequenceId"] {
				t.Fatal("unbound recovery", a)
			}
			before := len(f.packets)
			probes++
			st, err := s.MoveBody(ctx, &actionsv1.BodyMovementRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, VisitId: 1,
				SequenceId: seq, Jump: a["jump"] == true, BearingRadians: float32(a["bearingRadians"].(float64)), DurationMs: uint32(a["durationMs"].(float64))})
			if err != nil || st.GetMotionUnconfirmed() {
				t.Fatal(err, st.GetBodyMovement())
			}
			body := st.GetBodyMovement()
			switch body.GetPhase() {
			case "local_physics_refused":
				if body.TransportWritten || len(f.packets) != before {
					t.Fatal("refused input moved", body)
				}
				outcome = behavior.ActionNotDispatched
			case "body_input_written":
				if !body.TransportWritten || len(f.packets) == before {
					t.Fatal("missing movement", body)
				}
			default:
				t.Fatal("unsettled body input", body)
			}
			receipt["sequence_id"], receipt["phase"] = a["sequenceId"], body.Phase
			t.Logf("input %s at %+v", body.Phase, s.pos)
		default:
			t.Fatal("unexpected action", a)
		}
		if _, err = vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{
			SessionID: s.sessionID, ActionID: id, Outcome: outcome, Payload: receipt}}); err != nil {
			t.Fatal(err)
		}
		advance(200 * time.Millisecond)
	}
	target, known := targetMovementPosition(f.world, enemy.Guid, 109)
	if !ready || !refused || !approached || !known || !targetMovementBehind(s.pos, target) || distance(s.pos, target) > float64(finalRange) ||
		s.state.Moving || s.state.MotionUnconfirmed || !s.state.AutoAttacking || s.autoTarget != enemy.Guid ||
		countPackets(f, opcode.CMSGAttackswing) != 1 || countPackets(f, opcode.CMSGAttackstop) != 0 || countPackets(f, opcode.MSGMoveJump) == 0 || countPackets(f, opcode.MSGMoveStop) == 0 {
		t.Fatalf("grounded melee ready=%t refusal=%t approached=%t probes=%d final=%+v range=%.2f target=%v", ready, refused, approached, probes, s.pos, distance(s.pos, target), s.targetMovement.view.Phase)
	}
	var landed bool
	for _, frame := range f.packets {
		if frame.Opcode == opcode.MSGMoveFallLand {
			p, ok := movementinfo.OwnFrame(frame.Payload, s.selfGUID)
			landed = ok && !p.JumpPresent && p.Z < me.Z && p.Z > me.Z-2
		}
	}
	if !landed {
		t.Fatal("missing lower dry landing")
	}
	// Reaching the flank alone never credits damage. Only a subsequent ordinary
	// own swing packet from the fixture peer supplies the combat receipt.
	if s.state.MeleeDamageEvents != 0 {
		t.Fatal("approach invented damage")
	}
	deliverMeleeReceipt(t, s, opcode.SMSGAttackerstateupdate, meleeDamageFixture(s.selfGUID, enemy.Guid, 7, 0))
	if s.state.MeleeDamageEvents != 1 || s.state.MeleeDamageTotal != 7 {
		t.Fatal("missing peer swing receipt")
	}
	t.Logf("ordinary rear approach settled %.2f yd from target, with the original swing active", distance(s.pos, target))
}
