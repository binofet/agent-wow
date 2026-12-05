package buddyactions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/behaviors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Semantic fixtures need a healthy evaluator so they can isolate admission,
// source ownership and receipts from machine load. These helpers do not prove
// production performance or change any production constructor/default budget.
func newStarterSemanticRuntime(t *testing.T) *behavior.Runtime {
	t.Helper()
	runtime, err := behavior.NewWithOptions(behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return runtime // Empty active source: callers retain the real load/CAS path.
}

func useStarterSemanticPolicy(t *testing.T, s *Service) {
	t.Helper()
	runtime := newStarterSemanticRuntime(t)
	if _, err := runtime.Reload(withClassModules(behaviors.StarterSpellSource), ""); err != nil {
		t.Fatal(err)
	}
	s.starterSpells.runtime = runtime
}

func reloadStarterSemanticBehavior(t *testing.T, s *Service, ctx context.Context, request *actionsv1.BehaviorReloadRequest) (*actionsv1.BehaviorStatus, error) {
	t.Helper()
	if s.behavior == nil && request != nil && !request.UseBuiltin {
		s.behavior = newStarterSemanticRuntime(t)
	}
	// Do not load source or emulate body/revision checks here. The actual public
	// entry point owns request identity, CAS and builtin rollback; ctx is forwarded unchanged.
	return s.ReloadBehavior(ctx, request)
}

func TestStarterNativeProductionWatchdogRejectsRestoredAuthoredFallback(t *testing.T) {
	ctx := context.Background()
	s, fake, _ := practiceRig(t, 4)
	sid, self, until := s.sessionID, s.selfGUID, s.practiceUntil
	questGoal := s.practiceQuestGoal
	target := fake.world.NearbyCreatures[0]
	target.UnitFlagsKnown, target.DynamicFlagsKnown = true, true
	point, known, _ := creaturePosition(target)
	if !known || !s.refreshPositionLocked(fake.world) {
		t.Fatal("fixture lacks fresh observed caster and target poses")
	}
	if behavior.EvaluationLimit != 5*time.Millisecond {
		t.Fatal("production watchdog contract changed", behavior.EvaluationLimit)
	}
	// Deliberately override the healthy semantic fixture. This one contract
	// test uses the real default constructor and its actual 5ms watchdog.
	authored := behavior.New()
	s.behavior = authored
	const sourceA = `return {decide=function(input)return {kind="cast",spellId=1752}end}`
	acceptedA, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{
		SessionId: sid, SelfGuid: self, Source: sourceA})
	if err != nil || acceptedA == nil || acceptedA.Revision == "" || s.behavior != authored {
		t.Fatal("actual public reload did not accept source A", acceptedA, err)
	}
	working := s.starterWeaponDecisionLocked(ctx, fake.world, target, point)
	good := authored.Status()
	if !working.valid || working.kind != "cast" || working.spell.ID != 1752 ||
		good.Revision != acceptedA.Revision || good.LastGoodRevision != acceptedA.Revision || good.Failures != 0 ||
		len(fake.packets) != 0 || s.state.AssistAttempts != 0 {
		t.Fatal("fresh native read did not record working A without gameplay writes", working, good, fake.packets)
	}
	const sourceB = `return {decide=function(input)while true do end end}`
	acceptedB, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{
		SessionId: sid, SelfGuid: self, ExpectedRevision: acceptedA.Revision, Source: sourceB})
	if err != nil || acceptedB == nil || acceptedB.Revision == "" || acceptedB.Revision == acceptedA.Revision || s.behavior != authored {
		t.Fatal("actual public CAS did not accept source B", acceptedB, err)
	}
	for tick := 0; tick < 2; tick++ {
		s.Tick(ctx)
		status := authored.Status()
		if status.Revision != acceptedB.Revision || status.LastGoodRevision != acceptedA.Revision ||
			status.QuarantinedRevision != "" || status.Failures != good.Failures || status.LastError != "" ||
			s.starterSpells.failedAuthored != nil || s.starterSpells.revision != acceptedB.Revision ||
			s.starterSpells.authoredFailedRevision != "" || s.starterSpells.authoredError != "" ||
			!strings.Contains(s.starterSpells.lastError, "(5ms configured)") ||
			!strings.Contains(s.starterSpells.lastError, "context deadline exceeded") {
			t.Fatal("native watchdog failure restored offense authority or lost the attempted source", tick, status, s.starterSpells)
		}
		if s.sessionID != sid || s.selfGUID != self || fake.world.Self.Guid != self || !s.state.Practicing ||
			s.practiceUntil != until || s.practiceQuestGoal != questGoal ||
			countPackets(fake, opcode.CMSGCastSpell) != 0 || countPackets(fake, opcode.CMSGAttackswing) != 0 ||
			s.state.CastPending || s.pendingSpell != 0 || s.pendingTarget != 0 || s.state.AssistAttempts != 0 ||
			s.state.ServerAssistGo != 0 || s.state.AssistDamageEvents != 0 || s.starterSpells.uncertainStrike != nil {
			t.Fatal("failed current source wrote offense, invented effects or canceled Practice intent", tick, s.stateLocked(), fake.packets)
		}
	}
	// Practice may already have entered its existing pull stage before asking
	// for a rank. That intent is not a cast, damage or realm-success receipt.
	failedTarget, failedPulls, failedStarted := s.practiceTarget, s.state.PracticePulls, s.practicePullStarted
	const sourceC = `return {decide=function(input)return {kind="wait",spellId=0}end}`
	acceptedC, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{
		SessionId: sid, SelfGuid: self, ExpectedRevision: acceptedB.Revision, Source: sourceC})
	if err != nil || acceptedC == nil || acceptedC.Revision == acceptedA.Revision || acceptedC.Revision == acceptedB.Revision ||
		s.behavior != authored || s.starterSpells.failedAuthored != nil || s.starterSpells.authoredError != "" ||
		s.starterSpells.authoredFailedRevision != "" {
		t.Fatal("explicit corrective CAS did not release only the source failure fence", acceptedC, err, s.starterSpells)
	}
	corrected := s.starterWeaponDecisionLocked(ctx, fake.world, target, point)
	if !corrected.valid || corrected.kind != "wait" || corrected.spell.ID != 0 || s.starterSpells.revision != acceptedC.Revision {
		t.Fatal("same body did not read the accepted corrective wait source", corrected, s.starterSpells)
	}
	s.Tick(ctx)
	if !s.state.Practicing || s.practiceUntil != until || s.practiceQuestGoal != questGoal || s.practicePullStarted != failedStarted ||
		s.practiceTarget != failedTarget || s.state.PracticePulls != failedPulls ||
		countPackets(fake, opcode.CMSGCastSpell) != 0 || countPackets(fake, opcode.CMSGAttackswing) != 0 ||
		s.state.CastPending || s.pendingSpell != 0 || s.pendingTarget != 0 || s.state.AssistAttempts != 0 ||
		s.state.ServerAssistGo != 0 || s.state.AssistDamageEvents != 0 || s.starterSpells.uncertainStrike != nil {
		t.Fatal("corrective source changed gameplay intent or invented an offensive effect", s.stateLocked(), fake.packets)
	}
}

func TestStarterBuiltinWatchdogRetainsPendingUseAndMemory(t *testing.T) {
	for _, phase := range []string{"init", "decide", "caller"} {
		t.Run(phase, func(t *testing.T) {
			s, f, advance := thermapluggRig(t)
			s.starterSpells.runtime = nil // Actual lazy production constructor.
			f.objects[142211].State = 0
			if !s.thermapluggButtonsTickLocked(context.Background(), f.world) || len(f.packets) != 1 {
				t.Fatal("bounded built-in failed", s.starterSpells.lastError, f.packets)
			}
			a := s.thermaplugg.attempt
			if a == nil || !a.pending {
				t.Fatal("missing physical receipt", a)
			}
			before := *a
			memory, _ := json.Marshal(s.thermaplugg.memory)
			runtime := s.starterSpells.runtime
			source := `return {decide=function(input)while true do end end}`
			if phase == "init" {
				source = `while true do end;return {decide=function(input)return {}end}`
			}
			_, err := runtime.Reload(source, runtime.Status().Revision)
			if phase == "init" {
				if !errors.Is(err, behavior.ErrExecutionBudget) || !strings.Contains(err.Error(), "(50ms configured)") {
					t.Fatal("built-in initialization escaped its standard watchdog", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				ctx := context.Background()
				if phase == "caller" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 10*time.Millisecond)
					defer cancel()
				}
				if s.thermapluggButtonsTickLocked(ctx, f.world) {
					t.Fatal("runaway returned an admitted decision")
				}
				if phase == "decide" && !strings.Contains(s.starterSpells.lastError, "(50ms configured)") {
					t.Fatal("wrong built-in decision watchdog", s.starterSpells.lastError)
				}
				if phase == "caller" && (ctx.Err() == nil || !strings.Contains(s.starterSpells.lastError, "context deadline exceeded")) {
					t.Fatal("caller deadline lost", ctx.Err(), s.starterSpells.lastError)
				}
			}
			afterMemory, _ := json.Marshal(s.thermaplugg.memory)
			if len(f.packets) != 1 || s.thermaplugg.attempt != a || *a != before || !bytes.Equal(memory, afterMemory) {
				t.Fatal("budget failure changed a receipt, memory, or write", a, f.packets, string(afterMemory))
			}
			// The same body can recover through explicit accepted source only.
			if _, err := runtime.Reload(behaviors.StarterSpellSource, runtime.Status().Revision); err != nil {
				t.Fatal(err)
			}
			advance(time.Second)
			f.objects[142211].State = 1
			if !s.thermapluggButtonsTickLocked(context.Background(), f.world) || a.pending || !a.written || len(f.packets) != 1 {
				t.Fatal("explicit recovery lost original use custody", a, f.packets, s.starterSpells.lastError)
			}
		})
	}
}
