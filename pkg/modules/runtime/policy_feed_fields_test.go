package modrt

import (
	"context"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
)

// The policy reports what of the encounter observation it was handed.
const feedFieldsPolicy = `local s={}
return {
 on_event=function(e)
  if e.kind=="encounter_observation" then
   local o=e.value
   local spell=o.spells and o.spells["10"]
   s.spellKeys=0
   if spell then for _ in pairs(spell) do s.spellKeys=s.spellKeys+1 end end
   s.spellReady=spell and spell.ready
   s.spellName=spell and spell.name
   s.templates=o.creatureTemplates~=nil
   s.party=o.party
   s.fields=o.observationFields
   s.session=o.sessionId
  end
  if e.kind=="declare" then s.observe=e.value.observe end
  return true end,
 decide=function(f)return {observe=s.observe,spellKeys=s.spellKeys,spellReady=s.spellReady,spellName=s.spellName,
  templates=s.templates,party=s.party,fields=s.fields,session=s.session,feeds=f.input.observationFeeds}end,
 export_state=function()return {version=1,data={}}end,
 import_state=function(c)return true end}`

func fieldsEncounter() *actionsv1.EncounterObservationResponse {
	return &actionsv1.EncounterObservationResponse{SessionId: "rates", SelfGuid: 4, VisitId: 1, HostRequested: proto.Bool(true),
		Spells: map[string]*actionsv1.EncounterSpell{
			"10":  {Known: true, Ready: true, Name: "Blizzard", Rank: 1, Level: 20, CastTimeMs: 8000, Capability: "generic"},
			"116": {Known: true, Name: "Frostbolt", Rank: 1},
		},
		CreatureTemplates: map[string]*actionsv1.EncounterCreatureTemplate{"11459": {Entry: 11459, Name: "Ironbark Protector"}},
		Party:             &actionsv1.EncounterParty{Revision: 7},
	}
}

// A policy's declared fields reach Lua; the host keeps the whole observation;
// undeclared sections and identity are delivered whole; a new policy revision
// gets every field again.
func TestPolicyFieldsLeaveOutWhatThePolicyDoesNotRead(t *testing.T) {
	r := newFeedRateRigWith(t, feedFieldsPolicy, fieldsEncounter())
	r.tick()
	whole := r.decision()
	if whole["spellKeys"] == float64(0) || whole["spellName"] != "Blizzard" || whole["templates"] != true || whole["fields"] != nil {
		t.Fatal("an undeclared policy did not get the whole observation", whole)
	}
	full := whole["spellKeys"].(float64)
	r.declare(map[string]any{"encounter": map[string]any{"fields": map[string]any{
		"spells":            map[string]any{"each": []any{"known", "ready"}},
		"creatureTemplates": false,
		"sessionId":         false,
	}}})
	r.tick() // the declaration is made by this tick's decision
	r.tick()
	out := r.decision()
	if out["spellKeys"] != float64(2) || out["spellReady"] != true || out["spellName"] != nil || out["templates"] != false {
		t.Fatal("declared fields were not applied", out)
	}
	if out["session"] != "rates" || out["party"] == nil {
		t.Fatal("identity or an undeclared section was removed", out)
	}
	fields, _ := out["fields"].(map[string]any)
	if fields["spells"] != "each" || fields["creatureTemplates"] != "omitted" || len(fields) != 2 {
		t.Fatal("observationFields does not name what was left out", out["fields"])
	}
	problems, _ := out["feeds"].(map[string]any)["declarationProblems"].(map[string]any)
	if problems["encounter.fields"] != "sessionId: an identity field is always delivered" {
		t.Fatal("refusing an identity field is not reported", out["feeds"])
	}
	if health := r.p.observationHealth.Load(); health.Error != "" {
		t.Fatal("the cycle failed", health.Error)
	}

	// A present observe table without fields returns the whole observation.
	r.declare(map[string]any{})
	r.tick()
	r.tick()
	if out := r.decision(); out["spellKeys"] != full || out["templates"] != true || out["fields"] != nil {
		t.Fatal("observe = {} did not return the whole observation", out)
	}
}

func TestPolicyFieldsDoNotOutliveTheirPolicySource(t *testing.T) {
	r := newFeedRateRigWith(t, feedFieldsPolicy, fieldsEncounter())
	r.declare(map[string]any{"encounter": map[string]any{"fields": map[string]any{"spells": false}}})
	r.tick()
	r.tick()
	if out := r.decision(); out["spellKeys"] != float64(0) {
		t.Fatal("spells were not left out", out)
	}
	r.p.feedRates.mu.Lock()
	r.p.feedRates.revision = "an older source"
	r.p.feedRates.mu.Unlock()
	r.tick()
	if out := r.decision(); out["spellName"] != "Blizzard" {
		t.Fatal("another revision's fields were applied", out)
	}
}

func TestPolicyFieldDeclarationProblems(t *testing.T) {
	for _, c := range []struct {
		spec any
		want string
	}{
		{"spells", "fields must be a table keyed by section; delivering every field"},
		{map[string]any{"spells": map[string]any{"keep": []any{"a"}, "each": []any{"b"}}}, "spells: give exactly one of keep or each; delivering it whole"},
		{map[string]any{"spells": map[string]any{"each": []any{1.0}}}, "spells: every key must be a nonempty name; delivering it whole"},
		{map[string]any{"spells": 3.0}, "spells: must be false or a table with keep or each; delivering it whole"},
	} {
		parsed, problems := parsePolicyFields(c.spec)
		if parsed != nil || len(problems) != 1 || problems[0] != c.want {
			t.Fatalf("%v: got %v %v", c.spec, parsed, problems)
		}
	}
	// true is the default; an empty Lua table keeps nothing.
	parsed, problems := parsePolicyFields(map[string]any{"spells": true, "party": map[string]any{"keep": []any{}}})
	if len(problems) != 0 || len(parsed) != 1 || parsed["party"].mode != "keep" || len(parsed["party"].keys) != 0 {
		t.Fatal("true or an empty keep list was misread", parsed, problems)
	}
	observed := map[string]any{"party": map[string]any{"revision": "7"}, "targets": []any{map[string]any{"guid": "9", "name": "x"}}}
	out := policyFeedFields{"party": {mode: "keep", keys: map[string]bool{}}, "targets": {mode: "each", keys: map[string]bool{"guid": true}}}.filtered(observed)
	if len(out["party"].(map[string]any)) != 0 || len(out["targets"].([]any)[0].(map[string]any)) != 1 ||
		len(observed["party"].(map[string]any)) != 1 || len(observed["targets"].([]any)[0].(map[string]any)) != 2 {
		t.Fatal("filtering a list of records or keep, or leaving the read observation whole, failed", out, observed)
	}
}

// A policy that declared a decision interval is skipped until the interval
// passes, and woken at once by a relevant packet or a queued event.
func TestIdlePolicySkipsTicksUntilWoken(t *testing.T) {
	r := newFeedRateRigWith(t, feedFieldsPolicy, fieldsEncounter())
	if r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("a policy that declared nothing was skipped")
	}
	r.declare(map[string]any{"encounter": map[string]any{"everyMs": 60000}})
	r.tick()
	r.p.wakeSeen.Store(r.m.policyWakes.Load())
	r.tick() // decided with the interval in force
	if !r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("an idle policy inside its interval was not skipped")
	}
	if feeds, _ := r.decision()["feeds"].(map[string]any); feeds["encounter"].(map[string]any)["everyMs"] != float64(10000) {
		t.Fatal("the idle interval is not shown, or not clamped", feeds)
	}
	r.m.noteWakePacket(opcode.SMSGUpdateObject)
	r.m.noteWakePacket(opcode.SMSGMonsterMove)
	if !r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("a movement or object update woke the policy")
	}
	r.m.noteWakePacket(opcode.SMSGAttackstart)
	if r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("an attack did not wake the policy")
	}
	r.p.wakeSeen.Store(r.m.policyWakes.Load()) // what runObservation does when the cycle starts
	r.tick()
	if !r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("the policy stayed awake after deciding")
	}
	if _, err := r.p.Enqueue(behavior.Event{Kind: "command", Value: map[string]any{"task": "x"}}); err != nil {
		t.Fatal(err)
	}
	if r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("a queued command did not wake the policy")
	}
	r.tick()
	if r.p.idleSkip("encounter", time.Now().Add(11*time.Second)) {
		t.Fatal("the policy was skipped after its interval passed")
	}
	r.declare(map[string]any{})
	r.tick()
	r.tick()
	if r.p.idleSkip("encounter", time.Now()) {
		t.Fatal("observe = {} did not return the decision feed to every tick")
	}
}

// The observation loop itself skips an idle policy's ticks and decides on the
// tick after a waking packet.
func TestIdlePolicyLoopDecidesOnlyWhenWoken(t *testing.T) {
	r := newFeedRateRigWith(t, feedFieldsPolicy, fieldsEncounter())
	r.feeds = r.feeds[len(r.feeds)-1:]
	r.declare(map[string]any{"encounter": map[string]any{"everyMs": 10000}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.p.runObservation(ctx, "rates", r.feeds) }()
	defer func() { cancel(); <-done }()
	reads := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.reads["encounter"]
	}
	// The first cycle drains the declaration and decides; the interval counts
	// from that delivery.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if health := r.p.observationHealth.Load(); health != nil && health.Phase == "decision_committed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	settled := reads()
	if settled != 1 {
		t.Fatal("the first cycle did not run once", settled)
	}
	time.Sleep(1200 * time.Millisecond)
	if idle := reads(); idle != settled {
		t.Fatalf("an idle policy was read %d times in 1.2 s", idle-settled)
	}
	before := reads()
	r.m.noteWakePacket(opcode.SMSGSpellnonmeleedamagelog)
	deadline = time.Now().Add(time.Second)
	for reads() == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if reads() == before {
		t.Fatal("a damage packet did not wake the idle policy within a second")
	}
}
