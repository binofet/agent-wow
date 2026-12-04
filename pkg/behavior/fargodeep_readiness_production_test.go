package behavior

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/behaviors"
)

func fargodeepBuiltinRuntimeCLI(t *testing.T, source string, frame map[string]any) (map[string]any, error) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := disposalCheckoutIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	binary := os.Getenv("BUDDY_LUAPOLICY_TEST_BINARY")
	if binary == "" {
		binary = filepath.Join("data", "bin", "luapolicy")
	}
	if !filepath.IsAbs(binary) {
		binary = filepath.Join(root, binary)
	}
	before, err := os.Stat(binary)
	if err != nil || !before.Mode().IsRegular() {
		t.Fatal("a regular current-head luapolicy binary is required", binary, err)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateDisposalProduct(info, identity); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(frame)
	if err != nil || len(input) > MaxJSONBytes || len(source) == 0 || len(source) > DefaultSourceBytes {
		t.Fatal("starter source or frame exceeds the default bounds", len(source), len(input), err)
	}
	path := filepath.Join(t.TempDir(), "starter.lua")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), disposalProcessLimit)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "-mode", "evaluate-runtime", "-source", path,
		"-execution-ms", strconv.FormatInt(DefaultSessionExecutionLimit.Milliseconds(), 10))
	command.Dir, command.Stdin, command.WaitDelay = root, bytes.NewReader(input), time.Second
	out, diagnostic := &disposalBoundedOutput{limit: MaxJSONBytes + 1}, &disposalBoundedOutput{limit: 8192}
	command.Stdout, command.Stderr = out, diagnostic
	runErr := command.Run()
	processErr := ctx.Err()
	after, statErr := os.Stat(binary)
	current, identityErr := disposalCheckoutIdentity(root)
	if statErr != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) ||
		identityErr != nil || current != identity {
		t.Fatal("starter evaluator artifact or source checkout changed during evaluation", statErr, identityErr)
	}
	if runErr != nil || processErr != nil || out.exceeded || diagnostic.exceeded || diagnostic.Len() != 0 {
		t.Fatal("starter builtin Runtime evaluation failed", runErr, processErr, diagnostic.String())
	}
	return decodeDisposalProduct(out.Bytes())
}

func TestFargodeepReadinessBuiltinRuntime(t *testing.T) {
	source := behaviors.StarterSpellSource
	const threshold = "M.fargodeep_pull={minimum_health=95"
	if strings.Count(source, threshold) != 1 {
		t.Fatal("actual shared Fargodeep tuning is missing or ambiguous")
	}
	edited := strings.Replace(source, threshold, "M.fargodeep_pull={minimum_health=94", 1)
	for _, test := range []struct {
		name, source, want         string
		health, mana, base, energy uint32
		baseKnown                  bool
	}{
		{"full", source, "ready", 100, 128, 0, 128, false},
		{"health refusal", source, "wait", 94, 128, 0, 128, false},
		{"edited health", edited, "ready", 94, 128, 0, 128, false},
		{"fallback mana refusal", source, "wait", 100, 57, 0, 128, false},
		{"fallback mana boundary", source, "ready", 100, 58, 0, 128, false},
		{"base mana refusal", source, "wait", 100, 45, 102, 128, true},
		{"base mana boundary", source, "ready", 100, 46, 102, 128, true},
		{"energy refusal", source, "wait", 100, 128, 0, 89, false},
		{"energy boundary", source, "ready", 100, 128, 0, 90, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			players := map[string]any{}
			for _, member := range []struct {
				guid             string
				class, powerType uint32
			}{{"1", 5, 0}, {"4", 8, 0}, {"5", 4, 3}} {
				power, health, base, known := uint32(128), uint32(100), uint32(0), false
				if member.guid == "1" {
					power, health, base, known = test.mana, test.health, test.base, test.baseKnown
				}
				if member.guid == "5" {
					power = test.energy
				}
				players[member.guid] = map[string]any{"guid": member.guid, "classKnown": true, "classId": member.class,
					"healthKnown": true, "health": health, "maxHealth": uint32(100), "powerKnown": true, "powerType": member.powerType,
					"power": power, "maxPower": uint32(128), "baseManaKnown": known, "baseMana": base}
			}
			frame := map[string]any{"sessionId": "fargodeep-default", "selfGuid": "5", "autoAttackKnown": true, "selection": "fargodeep_pull_readiness",
				"observation": map[string]any{"sessionId": "fargodeep-default", "selfGuid": "5", "visitId": "19", "worldObservationRevision": "7", "players": players},
				"mission":     map[string]any{"partySessionId": "actual-party-body", "targetGuid": "17379390974694817793", "engagerGuid": "5"}}
			evaluate := fargodeepBuiltinRuntimeCLI
			if test.source != behaviors.StarterSpellSource {
				// The edited source retains the default authored execution budget.
				evaluate = evaluateDisposalProduction
			}
			out, err := evaluate(t, test.source, frame)
			want := map[string]any{"kind": test.want, "spellId": float64(0), "selection": "fargodeep_pull_readiness", "standYards": 3.5}
			if err != nil || !reflect.DeepEqual(out, want) {
				t.Fatal("starter builtin Runtime readiness result", out, want, err)
			}
		})
	}
}
