package buddyactions

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/agent-wow/agent-wow/behaviors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"strings"
	"testing"
	"time"
)

func TestFreshAuthoredBehaviorUsesSessionBudgetWithoutBuiltinFallthrough(t *testing.T) {
	ctx := context.Background()
	t.Run("canonical_public_nil_constructor", func(t *testing.T) {
		s, f, _ := rig(t)
		s.behavior = nil
		accepted, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, Source: behaviors.StarterSpellSource})
		if err != nil || accepted.Revision == "" || s.behavior == nil {
			t.Fatal("real fresh canonical reload failed", accepted, err)
		}
		result, err := s.behavior.Evaluate(map[string]any{"selection": "practice_profile", "self": map[string]any{"classKnown": true, "classId": 9}, "knownFamilies": []any{686}})
		if err != nil || result["available"] != true || result["scenario"] != "coldridge" || len(f.packets) != 0 {
			t.Fatal("canonical authored query failed or wrote", result, err, f.packets)
		}
	})
	for _, phase := range []string{"init", "decide"} {
		t.Run(phase, func(t *testing.T) {
			s, f, advance := thermapluggRig(t)
			s.behavior = nil
			f.objects[142211].State = 0
			if !s.thermapluggButtonsTickLocked(ctx, f.world) || len(f.packets) != 1 {
				t.Fatal("missing original physical use", f.packets)
			}
			attempt := s.thermaplugg.attempt
			before := *attempt
			memory, _ := json.Marshal(s.thermaplugg.memory)
			source := `return {decide=function(input)while true do end end}`
			if phase == "init" {
				source = `while true do end;return {decide=function(input)return {}end}`
			}
			_, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, Source: source})
			if s.behavior == nil {
				t.Fatal("initial authored attempt lost its runtime")
			}
			runtime := s.behavior
			if phase == "init" {
				if err == nil {
					t.Fatal("initial runaway was accepted")
				}
				// Failed initialization does not publish runtime status. The same
				// retained object must still enforce its configured load watchdog.
				if _, loadErr := runtime.Reload(source, ""); loadErr == nil || !strings.Contains(loadErr.Error(), "50ms configured") {
					t.Fatal("wrong initial watchdog", loadErr)
				}
				if s.thermapluggButtonsTickLocked(ctx, f.world) {
					t.Fatal("invalid first authored source fell through to builtin")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if s.thermapluggButtonsTickLocked(ctx, f.world) || !strings.Contains(s.starterSpells.lastError, "50ms configured") {
					t.Fatal("wrong authored decision watchdog", s.starterSpells.lastError)
				}
			}
			afterMemory, _ := json.Marshal(s.thermaplugg.memory)
			if len(f.packets) != 1 || s.thermaplugg.attempt != attempt || *attempt != before || !bytes.Equal(memory, afterMemory) {
				t.Fatal("authored failure changed original uncertain use", f.packets, attempt)
			}
			// CAS rejects a stale correction without replacing the attempted runtime.
			revision := runtime.Status().Revision
			if _, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, ExpectedRevision: "stale", Source: `return {decide=function(input)return {}end}`}); err == nil || s.behavior != runtime {
				t.Fatal("stale CAS accepted")
			}
			if _, err := s.ReloadBehavior(ctx, &actionsv1.BehaviorReloadRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, ExpectedRevision: revision, UseBuiltin: true}); err != nil || s.behavior != nil {
				t.Fatal("explicit builtin rollback failed", err)
			}
			advance(time.Second)
		})
	}
	if behavior.EvaluationLimit != 5*time.Millisecond {
		t.Fatal("standalone default changed")
	}
}
