package behavior

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/behaviors"
)

func sparsePracticeSource(t *testing.T, edit string) string {
	t.Helper()
	gathering, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "gathering.lua"))
	if err != nil {
		t.Fatal(err)
	}
	const register = "return new_registry(definitions)"
	prefix := strings.Replace(behaviors.ProfessionPolicySource, register, `
local function definition(skill)
    for _, row in ipairs(definitions) do if row.skillId == skill then return row end end
end
`+edit+"\n"+register, 1)
	if prefix == behaviors.ProfessionPolicySource {
		t.Fatal("profession source registration point missing")
	}
	return prefix + "local gathering=(function()\n" + string(gathering) + "\nend)()\nreturn {decide=gathering.practice_choice}"
}

func TestSparsePracticeRegistryKeepsExactNativeRecipes(t *testing.T) {
	for _, tc := range []struct {
		name, edit   string
		skill, spell float64
	}{
		{"default", "", 129, 3275},
		{"disable_first_aid", `definition(129).recipes["3275"].practice=false`, 185, 2538},
		{"other_known_skill", `definition(129).recipes["3275"].practice=false;definition(185).recipes["2538"].practice=false`, 356, 7620},
		{"no_authenticated_recipe", `for _,definition in ipairs(definitions) do for _,recipe in pairs(definition.recipes or {}) do recipe.practice=false end end`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewWithOptions(SessionOptions{ExecutionLimit: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Reload(sparsePracticeSource(t, tc.edit), ""); err != nil {
				t.Fatal(err)
			}
			frame := disposalArmorClone(t, sparsePracticeFrame())
			before := disposalArmorClone(t, frame)
			out, err := r.Evaluate(frame)
			if err != nil {
				t.Fatal(err)
			}
			blocked := map[string]any{"status": "blocked", "reason": "no_currently_ready_known_recipe"}
			want := blocked
			if tc.spell != 0 {
				want = map[string]any{"status": "selected", "skillId": tc.skill, "spellId": tc.spell}
			}
			if !reflect.DeepEqual(out, want) || !reflect.DeepEqual(frame, before) {
				t.Fatal(out, want)
			}
			if tc.spell != 0 {
				frame["mode"] = "validate"
				frame["selected"] = map[string]any{"skillId": tc.skill, "spellId": tc.spell}
				out, err = r.Evaluate(frame)
				want["status"] = "ready"
				if err != nil || !reflect.DeepEqual(out, want) {
					t.Fatal(out, err)
				}
				for _, field := range []string{"known", "ready", "requirementsVerified"} {
					stale := disposalArmorClone(t, frame)
					for _, raw := range stale["professionState"].(map[string]any)["recipes"].([]any) {
						row := raw.(map[string]any)
						if row["spellId"] == tc.spell {
							row[field] = false
						}
					}
					out, err := r.Evaluate(stale)
					if err != nil || !reflect.DeepEqual(out, blocked) {
						t.Fatalf("%s lost qualification for exact recipe: %v (%v)", field, out, err)
					}
				}
				frame["selected"] = map[string]any{"skillId": tc.skill + 1, "spellId": tc.spell}
				out, err = r.Evaluate(frame)
				if err != nil || !reflect.DeepEqual(out, blocked) {
					t.Fatalf("mismatched skill accepted: %v (%v)", out, err)
				}
			}
		})
	}
}

func TestSparsePracticeRegistryRejectsNoncanonicalAndDuplicateDefinitions(t *testing.T) {
	cases := []struct{ name, edit, reason string }{
		{"duplicate_skill", `definition(129).skillId=definition(185).skillId`, "unique positive profession skill required"},
		{"duplicate_key", `definition(129).key=definition(185).key`, "unique named profession required"},
		{"duplicate_spell", `definition(185).recipes["3275"]={mode="test",practice=true}`, "unique profession spell required"},
		{"bad_practice_flag", `definition(129).recipes["3275"].practice=1`, "typed profession recipe required"},
	}
	for _, key := range []string{`"03275"`, `"3275.0"`, `"3.275e3"`, `"0"`, `"-1"`, `"2147483648"`, `true`, `3275`, `3275.5`, `2147483648`} {
		edit := `definition(129).recipes={ [` + key + `]={mode="test",practice=true} }`
		cases = append(cases, struct{ name, edit, reason string }{"invalid_" + key, edit, "unique profession spell required"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewWithOptions(SessionOptions{ExecutionLimit: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Reload(sparsePracticeSource(t, tc.edit), ""); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("reload error = %v, want %q", err, tc.reason)
			}
		})
	}
}
func sparsePracticeFrame() map[string]any {
	skills, recipes := []any{}, []any{}
	for _, pair := range []struct{ skill, spell int }{{129, 3275}, {185, 2538}, {356, 7620}} {
		skills = append(skills, map[string]any{"skillId": pair.skill, "rank": 1, "maximum": 75})
		recipes = append(recipes, map[string]any{"skillId": pair.skill, "spellId": pair.spell, "known": true, "ready": true, "requirementsVerified": true})
	}
	return map[string]any{"sessionId": "practice-body", "selfGuid": "7", "mode": "choose", "requestedSkills": []any{129, 185, 356}, "attempts": []any{}, "professionState": map[string]any{"sessionId": "practice-body", "selfGuid": "7", "skillsKnown": true, "spellsKnown": true, "inventoryKnown": true, "revision": "1", "skillsRevision": "1", "inventoryRevision": "1", "backpackRevision": "1", "skills": skills, "recipes": recipes}}
}
