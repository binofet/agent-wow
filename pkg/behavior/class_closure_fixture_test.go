package behavior

import (
	classassets "github.com/agent-wow/agent-wow/behaviors"
	"strings"
)

// withClassModules explicitly supplies the canonical dependency closure to isolated policy fixtures.
func withClassModules(source string) string {
	if strings.HasPrefix(source, "local class_modules={}") {
		return source
	}
	return classassets.ClassPolicySource + source
}
