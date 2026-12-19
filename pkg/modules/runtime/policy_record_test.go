package modrt

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

// The recorder sits at the one point where the harness builds the observation
// and receives the policy's action. Every tick becomes a row whether the
// policy pressed, moved, did nothing or returned something Go cannot encode,
// and recording changes no decision or outcome.
func TestPolicyRecordWritesAlignedRowsForEveryTick(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/synthetic/record"
	m.session.Identity = modsession.Identity{CharacterGUID: 4}
	for _, inst := range m.instances {
		inst.healthy = true
	}
	defer m.cancel()
	const creature = uint64(17379391032182243329)
	alive, selfAlive := true, true
	conn, err := grpc.NewClient("passthrough:///record", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		if method == actionsv1.BuddyActions_EncounterObservation_FullMethodName {
			mergeLivenessReply(reply, &actionsv1.EncounterObservationResponse{SessionId: "record", SelfGuid: 4, VisitId: 7, HostRequested: proto.Bool(true),
				MapId: proto.Uint32(429), SpellbookKnown: true, NearbyCreaturesComplete: true,
				Players: map[string]*actionsv1.EncounterPlayer{
					"4": {Guid: 4, Present: true, AliveKnown: true, Alive: proto.Bool(selfAlive), HealthKnown: true, Health: 900, MaxHealth: 1000, PositionKnown: true, X: 10, Y: 20, Z: 3, ClassKnown: true, ClassId: 8},
					"3": {Guid: 3, Present: true, PositionKnown: true, X: 13, Y: 24, Z: 3},
				},
				Targets: map[string]*actionsv1.EncounterCreature{
					"c": {Guid: creature, Entry: 2604, Present: true, AliveKnown: true, Alive: &alive, HealthKnown: true, Health: 50, MaxHealth: 80, PositionKnown: true, X: 10, Y: 50, Z: 3, Attackable: true},
				},
				Spells:     map[string]*actionsv1.EncounterSpell{"133": {Known: true, Ready: true, MetadataKnown: true, CastTimeMs: 1500, MaxRange: 30}, "116": {Known: true}},
				Navigation: &actionsv1.NavigationObservation{OwnerGuid: 3},
			})
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, inst := range m.instances {
		inst.conn = conn
	}
	// The body's own last written movement packet: running forward.
	moving, err := movementinfo.MoverFrame(4, movementinfo.Info{Flags: 1, X: 10, Y: 20, Z: 3, Orientation: 1})
	if err != nil {
		t.Fatal(err)
	}
	m.session.OwnMovementReport = func() *modv1.WorldPacket {
		return &modv1.WorldPacket{Opcode: uint32(opcode.MSGMoveStartForward), Payload: moving}
	}
	root := t.TempDir()
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})
	p, err := m.StartPolicy(ctx, `local s={n=0};return {
 on_event=function(e) if e.kind=="encounter_observation" then s.obs=e.value end; return true end,
 decide=function(f) s.n=s.n+1
  local o=s.obs
  if s.n==2 then return {action={capability="cast_spell",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,spellId=133,
     targets={mask=2,objectGuid="17379391032182243329"}},internalState={phase="opening"}} end
  if s.n==3 then return {action={capability="approach_target",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,targetGuid="17379391032182243329",rangeYards=28}} end
  if s.n==4 then return {action={capability="not_a_capability"}} end
  if s.n==5 then return {followFormation={leaderGuid="3"}} end
  return {} end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	feeds := []policyFeed{{phase: "encounter", method: encounterObservationMethod}}
	// A received failure between decisions is independent of any policy press.
	m.PublishObserved(opcode.SMSGCastFailed, []byte{0, 133, 0, 0, 0, 19}, &modv1.TransportScope{SelfGuid: 4, VisitRevision: 7, VisitBound: true})
	for i := 0; i < 5; i++ {
		// A refused or failed action still completes its tick.
		_ = p.stepObservation(ctx, "record", feeds)
		if i == 0 {
			// Another actor on the RPC port moves the body and reads its status.
			if _, err = m.InvokeJSON(ctx, "buddy-actions.follow", json.RawMessage(`{"enabled":true}`)); err != nil {
				t.Fatal(err)
			}
			if _, err = m.InvokeJSON(ctx, "buddy-actions.status", nil); err != nil {
				t.Fatal(err)
			}
		}
		if i == 2 {
			selfAlive = false // the body is seen dead from the fourth tick
		}
	}
	p.close()

	report, err := policyrecord.Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	report.Print(&text)
	t.Log(text.String())
	if report.Rows != 5 || report.BySource["lua"] != 5 || report.Episodes != 1 || len(report.Problems) != 0 || report.Truncated != 0 {
		t.Fatalf("rows=%d sources=%v episodes=%d problems=%v truncated=%d", report.Rows, report.BySource, report.Episodes, report.Problems, report.Truncated)
	}
	if report.Buttons["spell"] != 1 || report.Buttons["none"] != 3 || report.Buttons["aux:not_a_capability"] != 1 ||
		report.Intents["to_unit"] != 1 || report.Targets["unit"] != 1 {
		t.Fatalf("buttons=%v intents=%v targets=%v", report.Buttons, report.Intents, report.Targets)
	}
	// The uncodable action was never written, and says so; nothing is silent.
	// (This synthetic manager has no spell bridge, so the two encodable actions
	// report not_sent with that reason too; a live body writes them.)
	if report.NotSent["not_a_capability"] != 1 || report.Unsettled != 0 || report.Presses != 3 {
		t.Fatalf("not_sent=%v unsettled=%d outcomes=%v", report.NotSent, report.Unsettled, report.Outcomes)
	}
	if report.Coverage["self.hp"] != 5 || report.Coverage["self.pos"] != 5 || report.Coverage["self.casting"] != 0 || report.Events["encounter_observation"] != 5 {
		t.Fatalf("coverage=%v events=%v", report.Coverage, report.Events)
	}

	// Exact own movement keys on every row, the other actor's mutation (not
	// its read), the standing follow output and the body's death.
	if report.Coverage["self.keys"] != 5 || len(report.HostCalls) != 1 || report.HostCalls["buddy-actions.follow"] != 1 ||
		report.Intents["follow"] != 1 || report.Intents["standing:follow_formation"] != 1 || report.Signals["death"] != 1 {
		t.Fatalf("keys=%d host=%v intents=%v signals=%v", report.Coverage["self.keys"], report.HostCalls, report.Intents, report.Signals)
	}

	// The spell press row carries the slot of spell 133, the creature's unit
	// slot, the policy's internal-state blob and the exact Lua action.
	episodes, _ := policyrecord.Episodes(root)
	combatRows, intervals := 0, 0
	defer func() {
		if combatRows != 1 || intervals != 4 {
			t.Errorf("combat records %d intervals %d", combatRows, intervals)
		}
	}()
	var press map[string]any
	var raw map[string]any
	if _, err = policyrecord.ReadEpisode(episodes[0], func(_ int, record map[string]any) error {
		if record["t"] == "combat" {
			combatRows++
			if record["kind"] != "cast_failure" || record["source_slot"] != float64(0) || record["result"] != float64(19) || record["raw_payload"] != nil {
				t.Fatal(record)
			}
		}
		if record["t"] == "row" && record["interval"] != nil {
			intervals++
		}
		if record["t"] == "row" && record["action_id"] != nil && press == nil {
			press = record
			keys := record["obs"].(map[string]any)["self"].(map[string]any)["keys"].(map[string]any)
			calls, _ := record["host_calls"].([]any)
			if keys["fwd"] != float64(1) || len(calls) != 1 || calls[0] != "buddy-actions.follow" {
				t.Fatalf("second row keys %v host calls %v", keys, calls)
			}
		}
		if record["t"] == "event" && record["kind"] == "encounter_observation" {
			raw, _ = record["value"].(map[string]any)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	act := press["act"].(map[string]any)
	button, target := act["button"].(map[string]any), act["target"].(map[string]any)
	units := press["obs"].(map[string]any)["units"].([]any)
	if button["kind"] != "spell" || button["id"] != float64(133) || button["slot"] != float64(1) || target["kind"] != "unit" || target["slot"] != float64(2) ||
		len(units) != 2 || units[0].(map[string]any)["is_owner"] != true || units[1].(map[string]any)["dist"] != float64(30) ||
		press["state"].(map[string]any)["phase"] != "opening" || act["raw"].(map[string]any)["capability"] != "cast_spell" ||
		!strings.HasPrefix(press["source"].(string), "lua:") {
		t.Fatalf("press row %v", press)
	}
	// Later raw observations are stored as deltas and read back complete.
	if raw["visitId"] != "7" || raw["players"] == nil || raw["spells"] == nil {
		t.Fatalf("expanded raw observation %v", raw)
	}
}

// The geometry-only decision made while a dispatch is in flight is a second
// decide inside one tick. It is kept as an advisory record, never as a row.
func TestPolicyRecordKeepsAdvisoryDecision(t *testing.T) {
	r := newMovementPointsRig(t, movementPointsTestSource)
	root := t.TempDir()
	r.host.startRecording(&policyrecord.Options{Root: root, Raw: true})
	r.host.beginTick("points", 1)
	r.host.dispatchDone = make(chan struct{})
	r.host.dispatchAwaiting.Store(1)
	if err := r.host.stepMovementPointsObservation(context.Background(), "points"); err != nil {
		t.Fatal(err)
	}
	r.host.dispatchAwaiting.Store(0)
	r.host.dispatchDone = nil
	r.host.stopRecording()

	episodes, err := policyrecord.Episodes(root)
	if err != nil || len(episodes) != 1 {
		t.Fatal(episodes, err)
	}
	var advisory map[string]any
	rows := 0
	if _, err = policyrecord.ReadEpisode(episodes[0], func(_ int, record map[string]any) error {
		switch record["t"] {
		case "advisory":
			advisory = record
		case "row":
			rows++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	keys, _ := advisory["keys"].([]any)
	output, _ := advisory["output"].(map[string]any)
	if advisory == nil || advisory["kind"] != "movement_points" || len(keys) == 0 || output["movementPoints"] == nil || rows != 0 {
		t.Fatalf("advisory %v rows %d", advisory, rows)
	}
	report, err := policyrecord.Validate(root)
	if err != nil || len(report.Problems) != 0 {
		t.Fatal(report, err)
	}
}
