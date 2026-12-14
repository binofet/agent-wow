package behavior

import (
	"context"
	"testing"
)

// Reusing a source's compiled code never carries Lua state between calls and
// never answers with an older source.
func TestStandaloneReuseIsFreshAndFollowsTheSource(t *testing.T) {
	counting := `local n = 0
return {decide=function(f) n = n + 1 return {source="a", n=n} end}`
	other := `return {decide=function(f) return {source="b"} end}`
	evaluate := func(source string) map[string]any {
		t.Helper()
		out, err := EvaluateSourceContext(context.Background(), source, map[string]any{}, SessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, step := range []struct {
		source, want string
	}{{counting, "a"}, {counting, "a"}, {other, "b"}, {counting, "a"}} {
		out := evaluate(step.source)
		if out["source"] != step.want || (step.want == "a" && out["n"] != float64(1)) {
			t.Fatalf("got %v, want a fresh %s", out, step.want)
		}
	}
	if _, err := EvaluateSourceContext(context.Background(), "return {", map[string]any{}, SessionOptions{}); err == nil {
		t.Fatal("a broken source must still fail to compile")
	}
	if out := evaluate(counting); out["n"] != float64(1) {
		t.Fatal(out)
	}
}
