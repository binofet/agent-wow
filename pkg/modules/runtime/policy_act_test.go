package modrt

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/policyact"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
)

const policyActLua = `local s={n=0};return {
 on_event=function(e) if e.kind=="encounter_observation" then s.obs=e.value end; return true end,
 decide=function(f) s.n=s.n+1
  local o=s.obs
  if s.n==2 then return {action={capability="cast_spell",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,spellId=133,
     targets={mask=2,objectGuid="17379391032182243329"}}} end
  if s.n==3 then return {action={capability="approach_target",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,targetGuid="17379391032182243329",rangeYards=28}} end
  if s.n>=5 then return {followFormation={leaderGuid="3"}} end
  return {} end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`

// policyActRig is a body with one creature in view, recording on, and a
// policy server attached in the given mode.
func policyActRig(t *testing.T, mode string, deadline time.Duration, policy policyact.Policy) (*SessionPolicy, string, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/synthetic/act"
	m.session.Identity = modsession.Identity{CharacterGUID: 4}
	conn, err := grpc.NewClient("passthrough:///act", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		if method == actionsv1.BuddyActions_EncounterObservation_FullMethodName {
			mergeLivenessReply(reply, &actionsv1.EncounterObservationResponse{SessionId: "act", SelfGuid: 4, VisitId: 7, HostRequested: proto.Bool(true),
				MapId: proto.Uint32(429), SpellbookKnown: true, NearbyCreaturesComplete: true,
				Players: map[string]*actionsv1.EncounterPlayer{
					"4": {Guid: 4, Present: true, HealthKnown: true, Health: 900, MaxHealth: 1000, PositionKnown: true, X: 10, Y: 20, Z: 3},
					"3": {Guid: 3, Present: true, PositionKnown: true, X: 13, Y: 24, Z: 3},
				},
				Targets: map[string]*actionsv1.EncounterCreature{
					"c": {Guid: 17379391032182243329, Entry: 2604, Present: true, HealthKnown: true, Health: 50, MaxHealth: 80, PositionKnown: true, X: 10, Y: 50, Z: 3, Attackable: true},
				},
				Spells:     map[string]*actionsv1.EncounterSpell{"133": {Known: true, Ready: true}, "116": {Known: true}},
				Navigation: &actionsv1.NavigationObservation{OwnerGuid: 3},
			})
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range m.instances {
		inst.healthy, inst.conn = true, conn
	}
	address := "unix:" + filepath.Join(t.TempDir(), "act.sock")
	listener, err := policyact.Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = policyact.Serve(listener, policy) }()
	root := t.TempDir()
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})
	m.SetPolicyAct(PolicyActOptions{Address: address, Mode: mode, Deadline: deadline})
	p, err := m.StartPolicy(ctx, policyActLua)
	if err != nil {
		t.Fatal(err)
	}
	if p.acting == nil || p.acting.mode != mode {
		t.Fatal("policy socket not attached", p.acting)
	}
	for limit := time.Now().Add(5 * time.Second); p.acting.client.Source() == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("policy never became ready")
		}
	}
	return p, root, func() { listener.Close(); conn.Close(); m.cancel(); cancel() }
}

func rowsAndShadows(t *testing.T, root string) (rows, shadows []map[string]any) {
	t.Helper()
	episodes, err := policyrecord.Episodes(root)
	if err != nil || len(episodes) != 1 {
		t.Fatal(episodes, err)
	}
	if _, err = policyrecord.ReadEpisode(episodes[0], func(_ int, record map[string]any) error {
		switch record["t"] {
		case "row":
			rows = append(rows, record)
		case "shadow":
			shadows = append(shadows, record)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rows, shadows
}

func button(record map[string]any) string {
	act, _ := record["act"].(map[string]any)
	kind, _ := act["button"].(map[string]any)["kind"].(string)
	return kind
}

// In shadow mode the network sees every tick's observation and its action is
// recorded beside Lua's, but nothing it says reaches the game: the rows are
// exactly what Lua alone produces.
func TestPolicyActShadowRecordsTheNetworkAndChangesNothing(t *testing.T) {
	slot := 2
	p, root, stop := policyActRig(t, policyact.ModeShadow, 0, policyact.Policy{Source: "nn:test", New: func(hello policyact.Hello) func(policyact.Obs) *policyrecord.Action {
		if hello.Mode != policyact.ModeShadow || hello.BodyGUID != "4" || hello.TickMs != 250 {
			t.Errorf("hello %+v", hello)
		}
		return func(o policyact.Obs) *policyrecord.Action {
			if o.Obs == nil || len(o.Obs.Units) != 2 || len(o.Obs.Spells) != 2 || o.Episode == "" {
				t.Errorf("observation %+v", o)
			}
			return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &slot}}
		}
	}})
	defer stop()
	feeds := []policyFeed{{phase: "encounter", method: encounterObservationMethod}}
	for i := 0; i < 5; i++ {
		_ = p.stepObservation(context.Background(), "act", feeds)
	}
	for limit := time.Now().Add(5 * time.Second); p.acting.unawaited.Load() < 5; time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("shadow replies never arrived", p.acting.unawaited.Load())
		}
	}
	p.close()
	rows, shadows := rowsAndShadows(t, root)
	if len(rows) != 5 || len(shadows) != 5 {
		t.Fatalf("rows %d shadows %d", len(rows), len(shadows))
	}
	got := ""
	for _, row := range rows {
		if !strings.HasPrefix(row["source"].(string), "lua:") {
			t.Fatalf("a shadow network became a row's source: %v", row["source"])
		}
		got += button(row) + " "
	}
	if got != "none spell none none none " {
		t.Fatal("rows under a shadow network:", got)
	}
	for _, shadow := range shadows {
		if shadow["source"] != "nn:test" || shadow["status"] != "answered" || button(shadow) != "attack" || shadow["latency_ms"] == nil {
			t.Fatalf("shadow %v", shadow)
		}
	}
	report, err := policyrecord.Validate(root)
	if err != nil || len(report.Problems) != 0 || report.Shadow["nn:test answered"] != 5 || report.ShadowCompared != 5 || report.ShadowAgreeButton != 0 {
		t.Fatal(report, err)
	}
	var text strings.Builder
	report.Print(&text)
	if !strings.Contains(text.String(), "shadow actions joined to a row 5: same button 0.0%") {
		t.Fatal(text.String())
	}
}

// In control mode a usable answer inside the deadline replaces Lua's action
// for that tick. Every other case (abstain, an action that cannot be carried
// out, a missed deadline) leaves the Lua decision in force, and each tick's
// row says which policy acted while a shadow record keeps the other one.
func TestPolicyActControlFallsBackToLua(t *testing.T) {
	creature, free := 2, 99
	var asked atomic.Uint64
	p, root, stop := policyActRig(t, policyact.ModeControl, 60*time.Millisecond, policyact.Policy{Source: "nn:test", New: func(policyact.Hello) func(policyact.Obs) *policyrecord.Action {
		return func(policyact.Obs) *policyrecord.Action {
			none := policyrecord.Action{Button: policyrecord.Button{Kind: "none"}, Target: policyrecord.Target{Kind: "keep"}}
			switch asked.Add(1) {
			case 1:
				return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &creature}}
			case 2: // the same press Lua makes this tick, named by spell only
				return &policyrecord.Action{Button: policyrecord.Button{Kind: "spell", ID: 133}, Target: policyrecord.Target{Kind: "unit", Slot: &creature}}
			case 3:
				return nil
			case 4:
				return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &free}}
			case 5:
				time.Sleep(300 * time.Millisecond)
				return &none
			}
			none.Move.Intent = &policyrecord.Intent{Kind: "hold"}
			return &none
		}
	}})
	defer stop()
	feeds := []policyFeed{{phase: "encounter", method: encounterObservationMethod}}
	for i := 0; i < 6; i++ {
		started := time.Now()
		_ = p.stepObservation(context.Background(), "act", feeds)
		if i == 4 && time.Since(started) > 250*time.Millisecond {
			t.Fatal("a slow network held the tick past its deadline:", time.Since(started))
		}
		if i == 4 {
			// Let the late answer arrive before the next tick is asked.
			for limit := time.Now().Add(5 * time.Second); p.acting.unawaited.Load() < 1; time.Sleep(time.Millisecond) {
				if time.Now().After(limit) {
					t.Fatal("late reply never arrived")
				}
			}
		}
	}
	p.close()
	rows, shadows := rowsAndShadows(t, root)
	if len(rows) != 6 {
		t.Fatalf("rows %d", len(rows))
	}
	type tick struct{ source, button, intent, shadow, shadowButton string }
	want := []tick{
		{"nn", "attack", "keep", "superseded", "none"},  // network acts; Lua wanted nothing
		{"nn", "spell", "keep", "superseded", "spell"},  // both press the same spell
		{"lua", "none", "to_unit", "abstained", ""},     // network abstains: Lua's approach is sent
		{"lua", "none", "keep", "unmappable", "attack"}, // a free unit slot is never guessed
		{"lua", "none", "follow", "timeout", ""},        // deadline missed: Lua's follow stands
		{"nn", "none", "hold", "superseded", "none"},    // network steers: Lua's follow is not renewed
	}
	byTick := map[any][]map[string]any{}
	for _, shadow := range shadows {
		byTick[shadow["tick"]] = append(byTick[shadow["tick"]], shadow)
	}
	for i, row := range rows {
		source, _, _ := strings.Cut(row["source"].(string), ":")
		move, _ := row["act"].(map[string]any)["move"].(map[string]any)
		intent, _ := move["intent"].(map[string]any)["kind"].(string)
		mine := byTick[row["tick"]]
		if len(mine) == 0 {
			t.Fatalf("tick %d has no shadow record", i+1)
		}
		got := tick{source, button(row), intent, mine[0]["status"].(string), ""}
		if mine[0]["act"] != nil {
			got.shadowButton = button(mine[0])
		}
		if got != want[i] {
			t.Errorf("tick %d: %+v, want %+v", i+1, got, want[i])
		}
		if source == "nn" != strings.HasPrefix(mine[0]["source"].(string), "lua:") {
			t.Errorf("tick %d: row by %v, shadow by %v", i+1, row["source"], mine[0]["source"])
		}
	}
	// The answer that missed its deadline is kept as late and was not sent.
	if late := byTick[rows[4]["tick"]]; len(late) != 2 || late[1]["status"] != "late" || late[1]["source"] != "nn:test" {
		t.Fatalf("late answer %v", late)
	}
	// While the network steers, the standing follow output is not renewed.
	if standing := rows[5]["act"].(map[string]any)["move"].(map[string]any)["standing"]; standing != nil {
		t.Fatalf("Lua's follow output survived a network movement action: %v", standing)
	}
	report, err := policyrecord.Validate(root)
	if err != nil || len(report.Problems) != 0 || report.BySource["nn"] != 3 || report.BySource["lua"] != 3 || report.ShadowAgreeAction < 2 {
		t.Fatal(report, err)
	}
}

// The socket needs recording: a network that sees or moves a body is always
// recorded. Without it the policy runs as plain Lua.
func TestPolicyActNeedsRecording(t *testing.T) {
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/synthetic/act"
	m.session.Identity = modsession.Identity{CharacterGUID: 4}
	for _, inst := range m.instances {
		inst.healthy = true
	}
	defer m.cancel()
	m.SetPolicyAct(PolicyActOptions{Address: "unix:" + filepath.Join(t.TempDir(), "none.sock"), Mode: policyact.ModeControl})
	p, err := m.StartPolicy(context.Background(), policyActLua)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if p.acting != nil {
		t.Fatal("a policy socket was attached without recording")
	}
}
