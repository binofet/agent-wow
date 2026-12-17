package behavior

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestItemDisposalActualEncounterBundleUsesItsSharedGear(t *testing.T) {
	bundle, err := exec.Command("python3", "-B", filepath.Join("..", "..", "dev", "encounter-bundle")).Output()
	if err != nil {
		t.Fatal(err)
	}
	// Use the production typed-facts projector and its real native fixture.
	// The bundle, rather than the caller's input, supplies the gear functions.
	projected := disposalArmorCapture(t, disposalArmorFrame(t))
	if projected.Frame == nil {
		t.Fatal("complete native facts did not reach Lua", projected.Result)
	}
	frame := projected.Frame
	frame["gear"] = map[string]any{"compare": "caller cannot supply functions"}
	const expression = "local score=armor*armorWeight+block*blockWeight+dpsScore+capacity*capacityWeight"
	if strings.Count(string(bundle), expression) != 1 {
		t.Fatal("actual bundle must contain exactly one shared gear scorer")
	}
	// Only the full bundle's initial validation gets CI's session budget.
	// Evaluate still has 100 ms for fresh initialization and the decision.
	const semanticLimit = 100 * time.Millisecond
	loadLimit := semanticLimit
	if os.Getenv("CI") == "true" {
		configured, err := defaultSessionExecutionLimit()
		if err != nil {
			t.Fatal(err)
		}
		loadLimit = max(loadLimit, configured)
	}
	for _, tc := range []struct {
		name, source, want string
	}{
		{"bundled_shared_score", string(bundle), "eligible"},
		{"edited_shared_score", strings.Replace(string(bundle), expression, expression+"-100", 1), "keep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "local policy=(function()\n" + tc.source + "\nend)()\nreturn {decide=policy.disposal_evaluation}"
			// Evaluate the actual shared actor export with its session callback
			// profile, independently from the instrumented semantic VM.
			before := disposalArmorClone(t, frame)
			r, err := NewWithInitializationLimit(SessionOptions{ExecutionLimit: semanticLimit}, loadLimit)
			if err != nil {
				t.Fatal(err)
			}
			load(t, r, source)
			semantic := disposalArmorResult(t, r, frame, tc.want)
			production, err := evaluateClassPolicyProduction(t, source, frame)
			if err != nil || !reflect.DeepEqual(production, semantic) {
				t.Fatal("session callback classification differs", production, semantic, err)
			}
			if !reflect.DeepEqual(frame, before) {
				t.Fatal("evaluation changed the observed frame")
			}
		})
	}
}
