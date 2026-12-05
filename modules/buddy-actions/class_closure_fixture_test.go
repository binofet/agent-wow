package buddyactions

import (
	classassets "github.com/agent-wow/agent-wow/behaviors"
	"strings"
	"testing"
)

// withClassModules explicitly supplies the canonical dependency closure to isolated policy fixtures.
func withClassModules(source string) string {
	if strings.HasPrefix(source, "local class_modules={}") {
		return source
	}
	return classassets.ClassPolicySource + source
}

func editClassLeafSource(t *testing.T, source, name, old, replacement string) string {
	t.Helper()
	marker := `class_modules["` + name + `"]=(function()`
	start := strings.Index(source, marker)
	if start < 0 {
		t.Fatal("canonical class leaf missing", name)
	}
	end := strings.Index(source[start:], "\nend)()")
	if end < 0 {
		t.Fatal("canonical class leaf unclosed", name)
	}
	end += start
	leaf := source[start:end]
	if strings.Count(leaf, old) != 1 {
		t.Fatal("actual class tuning missing or ambiguous", name)
	}
	return source[:start] + strings.Replace(leaf, old, replacement, 1) + source[end:]
}
