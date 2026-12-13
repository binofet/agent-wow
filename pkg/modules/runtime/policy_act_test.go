package modrt

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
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
	return policyActRigSource(t, policyActLua, mode, deadline, policy)
}

func policyActRigSource(t *testing.T, source, mode string, deadline time.Duration, policy policyact.Policy, observe ...func(*actionsv1.EncounterObservationResponse)) (*SessionPolicy, string, func()) {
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
			observed := &actionsv1.EncounterObservationResponse{SessionId: "act", SelfGuid: 4, VisitId: 7, HostRequested: proto.Bool(true),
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
			}
			for _, change := range observe {
				change(observed)
			}
			mergeLivenessReply(reply, observed)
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
	p, err := m.StartPolicy(ctx, source)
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

// What Lua is told when its decision was replaced. Lua's books are the
// harness's ledger: the pending list in its decision frame and the receipt
// events it is sent. Both describe the action that was actually sent, so a
// policy that advances its state from receipts, as the session contract asks,
// stays correct. A policy that assumes its own proposal was sent does not;
// that limit is asserted here so it cannot change unnoticed.
func TestPolicyActControlTellsLuaWhatWasSent(t *testing.T) {
	creature := 2
	source := `local s={n=0,receipts={}};return {
 on_event=function(e)
  if e.kind=="encounter_observation" then s.obs=e.value end
  if e.receipt then s.receipts[#s.receipts+1]={id=e.receipt.action_id,outcome=e.receipt.outcome,kind=e.kind,payload=e.receipt.payload} end
  return true end,
 decide=function(f) s.n=s.n+1
  local o=s.obs
  local out={internalState={n=s.n,receipts=s.receipts,pending=f.pending}}
  if s.n==1 then out.actionRequestId="lua-cast-1"; out.action={capability="cast_spell",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,spellId=133,
     targets={mask=2,objectGuid="17379391032182243329"}} end
  if s.n==2 then out.action={capability="approach_target",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId,targetGuid="17379391032182243329",rangeYards=28} end
  if s.n==4 then out.actionRequestId="lua-lease-4"; out.action={capability="movement_owner",mode="acquire",owner="test",sessionId=o.sessionId,selfGuid=o.selfGuid,visitId=o.visitId} end
  return out end,
 export_state=function()return {version=1,data=s}end,import_state=function(c)s=c.data;return true end}`
	var asked atomic.Uint64
	p, root, stop := policyActRigSource(t, source, policyact.ModeControl, 2*time.Second, policyact.Policy{Source: "nn:test", New: func(policyact.Hello) func(policyact.Obs) *policyrecord.Action {
		return func(policyact.Obs) *policyrecord.Action {
			switch asked.Add(1) {
			case 1, 3, 4: // replace Lua's cast; act when Lua proposed nothing; answer while Lua takes a lease
				return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &creature}}
			case 2: // do nothing where Lua wanted to approach
				return &policyrecord.Action{Button: policyrecord.Button{Kind: "none"}, Target: policyrecord.Target{Kind: "keep"}}
			}
			return nil
		}
	}})
	defer stop()
	var sent []string
	resolve := func(action map[string]any) (PolicyDispatch, error) {
		capability, _ := action["capability"].(string)
		return PolicyDispatch{Module: actionsModule, Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			sent = append(sent, capability)
			return behavior.ActionConfirmed, map[string]any{"phase": "synthetic_confirmed"}
		}}, nil
	}
	ctx := context.Background()
	for cycle := uint64(1); cycle <= 5; cycle++ {
		observed, err := p.manager.readPolicyObservation(ctx, "act", encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		p.beginTick("act", 7)
		sequence, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: observed})
		if err != nil {
			t.Fatal(err)
		}
		text := strconv.FormatUint(sequence, 10)
		tick := context.WithValue(ctx, policyTickKey{}, &policyTick{cycle: cycle, sessionID: "act", visit: 7, observation: observed, sequences: map[string]any{"encounter": text}})
		tick = context.WithValue(tick, policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: text})
		if _, _, err = p.step(tick, map[string]any{"kind": "encounter", "observationSequence": text}, resolve, false); err != nil {
			t.Fatal(cycle, err)
		}
	}
	p.close()
	// The network's two presses reached Send: Lua's cast and approach were
	// never written, and the network could act on a tick where Lua proposed
	// nothing. Lua's movement lease is outside what an attached policy can
	// express, so it went ahead and the network's answer was set aside.
	if len(sent) != 3 || sent[0] != "melee_start" || sent[1] != "melee_start" || sent[2] != "movement_owner" {
		t.Fatal("sent", sent)
	}
	rows, shadows := rowsAndShadows(t, root)
	if len(rows) != 5 {
		t.Fatal("rows", len(rows))
	}
	// Lua's own view at its last decision: five receipts.
	state := rows[4]["state"].(map[string]any)
	receipts, _ := state["receipts"].([]any)
	type receipt struct{ outcome, capability, phase, request string }
	got := map[string]receipt{}
	for _, entry := range receipts {
		r := entry.(map[string]any)
		payload, _ := r["payload"].(map[string]any)
		capability, _ := payload["capability"].(string)
		phase, _ := payload["admissionPhase"].(string)
		request, _ := payload["policy_request_id"].(string)
		got[r["id"].(string)] = receipt{r["outcome"].(string), capability, phase, request}
		if phase != "" && (payload["transport_written"] != false || payload["supersededBy"] != "nn:test") {
			t.Fatalf("superseded receipt %v", payload)
		}
	}
	want := map[string]receipt{
		// Lua's cast: told it was not sent, under the request ID Lua gave it.
		"1": {"not_dispatched", "cast_spell", "superseded_by_attached_policy", "lua-cast-1"},
		// The attack sent in its place does not carry Lua's request ID.
		"2": {"confirmed", "", "", ""},
		// Lua's approach, replaced by nothing.
		"3": {"not_dispatched", "approach_target", "superseded_by_attached_policy", ""},
		// The attack on a tick Lua proposed nothing.
		"4": {"confirmed", "", "", ""},
		// Lua's own lease, sent as Lua asked.
		"5": {"confirmed", "", "", "lua-lease-4"},
	}
	if len(got) != len(want) {
		t.Fatalf("receipts %v", got)
	}
	for id, expected := range want {
		if got[id] != expected {
			t.Errorf("receipt %s: %+v, want %+v", id, got[id], expected)
		}
	}
	// Nothing stays reserved in Lua's ledger.
	if pending := p.vm.Status().Pending; pending != 0 {
		t.Fatal("pending after the run", pending)
	}
	// The record: rows carry the sent action's ledger ID, and the superseded
	// proposal's ID sits on its shadow record so its outcome still joins.
	if rows[0]["action_id"] != "2" || rows[1]["action_id"] != nil || rows[2]["action_id"] != "4" || button(rows[1]) != "none" {
		t.Fatalf("row action ids %v %v %v", rows[0]["action_id"], rows[1]["action_id"], rows[2]["action_id"])
	}
	superseded := map[any]any{}
	for _, shadow := range shadows {
		if shadow["status"] == "superseded" {
			superseded[shadow["tick"]] = shadow["action_id"]
		}
	}
	if superseded[rows[0]["tick"]] != "1" || superseded[rows[1]["tick"]] != "3" || superseded[rows[2]["tick"]] != nil {
		t.Fatalf("superseded ids %v", superseded)
	}
	// The lease tick is Lua's row, with the network's unused answer beside it.
	if source, _ := rows[3]["source"].(string); !strings.HasPrefix(source, "lua:") || rows[3]["action_id"] != "5" {
		t.Fatalf("lease row %v %v", rows[3]["source"], rows[3]["action_id"])
	}
	yielded := false
	for _, shadow := range shadows {
		if shadow["tick"] == rows[3]["tick"] && shadow["status"] == "yielded" && shadow["source"] == "nn:test" {
			yielded = true
		}
	}
	if !yielded {
		t.Fatal("no yielded shadow for the lease tick", shadows)
	}
	report, err := policyrecord.Validate(root)
	if err != nil || len(report.Problems) != 0 || report.Outcomes["accepted"] != 3 {
		t.Fatal(report.Problems, report.Outcomes, err)
	}
}

// The control-mode Lua session proposes no presses, so the attached policy
// never replaces one of its proposals; it decides, tick by tick, whether the
// attached policy may act at all. This runs the real bundle through the Lua
// host: the attached policy attacks on every tick it is asked.
func TestControlSessionLetsTheAttachedPolicyActAndHoldsItOnOwnerWord(t *testing.T) {
	allowRealBundleExecution(t)
	bundle, err := exec.Command("python3", "-B", filepath.Join("..", "..", "..", "dev", "encounter-bundle"), "--control").Output()
	if err != nil {
		t.Fatal(err)
	}
	creature := 2
	var dead, recovering atomic.Bool
	alive, notAlive := true, false
	p, root, stop := policyActRigSource(t, string(bundle), policyact.ModeControl, 2*time.Second, policyact.Policy{Source: "nn:test", New: func(policyact.Hello) func(policyact.Obs) *policyrecord.Action {
		return func(policyact.Obs) *policyrecord.Action {
			return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &creature}}
		}
	}}, func(observed *actionsv1.EncounterObservationResponse) {
		self := observed.Players["4"]
		self.AliveKnown, self.Alive = true, &alive
		self.MapKnown, self.MapId, self.MovementKnown = true, proto.Uint32(429), true
		// The owner stands 40 yards off and the body is asked to follow.
		observed.Navigation = &actionsv1.NavigationObservation{OwnerGuid: 3, Following: true, FollowFormationSupported: true,
			GroundNavigationConfigured: true, FollowRevision: 1, FollowOwner: &actionsv1.EncounterPlayer{Guid: 3, Present: true,
				AliveKnown: true, Alive: &alive, PositionKnown: true, X: 10, Y: 60, Z: 3, MapKnown: true, MapId: proto.Uint32(429), MovementKnown: true, PositionRevision: 5}}
		if dead.Load() {
			self.Alive = &notAlive
		}
		if recovering.Load() {
			observed.Interaction = &actionsv1.InteractionObservation{Owner: "recovery", Token: "t"}
		}
	})
	defer stop()
	var sent []string
	resolve := func(action map[string]any) (PolicyDispatch, error) {
		capability, _ := action["capability"].(string)
		return PolicyDispatch{Module: actionsModule, Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			sent = append(sent, capability)
			return behavior.ActionConfirmed, map[string]any{"phase": "synthetic_confirmed"}
		}}, nil
	}
	ctx := context.Background()
	cycle := uint64(0)
	tick := func() {
		t.Helper()
		cycle++
		observed, err := p.manager.readPolicyObservation(ctx, "act", encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		p.beginTick("act", 7)
		sequence, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: observed})
		if err != nil {
			t.Fatal(err)
		}
		text := strconv.FormatUint(sequence, 10)
		at := context.WithValue(ctx, policyTickKey{}, &policyTick{cycle: cycle, sessionID: "act", visit: 7, observation: observed, sequences: map[string]any{"encounter": text}})
		at = context.WithValue(at, policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: text})
		if _, _, err = p.step(at, map[string]any{"kind": "encounter", "observationSequence": text}, resolve, false); err != nil {
			t.Fatal(cycle, err)
		}
	}
	command := func(mode string) {
		t.Helper()
		if _, err := p.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "attached_policy", "mode": mode}}); err != nil {
			t.Fatal(err)
		}
	}
	tick() // 1 run: the attached policy acts
	tick() // 2
	command("hold")
	tick() // 3 held by the owner
	command("sideways")
	tick() // 4 an unknown mode changes nothing: still held
	command("run")
	tick() // 5 acts again
	dead.Store(true)
	tick() // 6 a dead body is not pressed on
	dead.Store(false)
	recovering.Store(true)
	tick() // 7 an operator recovery hold
	recovering.Store(false)
	command("stop")
	tick() // 8 stopped
	// A reload keeps the owner's word.
	state, err := p.vm.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := state.Checkpoint["data"].(map[string]any)
	if control, _ := data["control"].(map[string]any); control["mode"] != "stop" {
		t.Fatalf("exported state %v", state.Checkpoint)
	}
	p.close()

	if len(sent) != 3 {
		t.Fatal("sent", sent)
	}
	for _, capability := range sent {
		if capability != "melee_start" {
			t.Fatal("sent", sent)
		}
	}
	rows, shadows := rowsAndShadows(t, root)
	if len(rows) != 8 {
		t.Fatal("rows", len(rows))
	}
	status, reason := map[any]string{}, map[any]string{}
	for _, shadow := range shadows {
		// A used answer always leaves Lua's side as a "superseded" shadow;
		// only one with a ledger ID means a Lua proposal was closed unsent.
		if shadow["action_id"] != nil {
			t.Fatal("the control session had a proposal replaced", shadow)
		}
		status[shadow["tick"]], _ = shadow["status"].(string)
		reason[shadow["tick"]], _ = shadow["reason"].(string)
	}
	want := []struct{ source, status, reason string }{
		{"nn:", "superseded", ""}, {"nn:", "superseded", ""}, {"lua:", "held", "owner_hold"}, {"lua:", "held", "owner_hold"},
		{"nn:", "superseded", ""}, {"lua:", "held", "dead"}, {"lua:", "held", "operator_recovery"}, {"lua:", "held", "owner_stop"},
	}
	for i, expected := range want {
		source, _ := rows[i]["source"].(string)
		if !strings.HasPrefix(source, expected.source) || status[rows[i]["tick"]] != expected.status || reason[rows[i]["tick"]] != expected.reason {
			t.Errorf("tick %d: source %q shadow %q reason %q, want %+v", i+1, source, status[rows[i]["tick"]], reason[rows[i]["tick"]], expected)
		}
	}
	// Following is this session's: it stands while the attached policy
	// presses and while the owner holds it, and not for a dead, recovering
	// or stopped body.
	for i, row := range rows {
		act, _ := row["act"].(map[string]any)
		move, _ := act["move"].(map[string]any)
		standing, _ := move["standing"].([]any)
		following := len(standing) == 1 && standing[0] == "follow_formation"
		if following != (i < 5) {
			t.Errorf("tick %d: standing %v", i+1, move["standing"])
		}
	}
	// Nothing Lua proposed was ever reported unsent, and nothing is pending.
	if report, err := policyrecord.Validate(root); err != nil || len(report.Problems) != 0 || report.Outcomes["accepted"] != 3 || report.Outcomes["not_sent"] != 0 {
		t.Fatal(report.Problems, report.Outcomes, err)
	}
}
