package behaviors

import (
	"embed"
	"strings"
)

//go:embed professions/*.lua
var professionFiles embed.FS

// ProfessionPolicySource composes the same maintained definitions as the
// editable encounter bundle for standalone Lua consumers.
var ProfessionPolicySource = professionPolicySource()

func professionPolicySource() string {
	entries, err := professionFiles.ReadDir("professions")
	if err != nil {
		panic(err)
	}
	read := func(name string) string {
		source, err := professionFiles.ReadFile("professions/" + name + ".lua")
		if err != nil {
			panic(err)
		}
		return "(function()\n" + string(source) + "\nend)()"
	}
	var definitions []string
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".lua")
		switch name {
		case "registry", "training", "lockpicking":
			continue
		}
		definitions = append(definitions, read(name))
	}
	return "local encounter_professions=(function()\nlocal definitions={\n" +
		strings.Join(definitions, ",\n") + "\n}\nlocal new_registry=" + read("registry") +
		"\nreturn new_registry(definitions)\nend)()\n" +
		"encounter_professions.training=" + read("training") + "(encounter_professions)\n" +
		"encounter_professions.lockpicking=" + read("lockpicking") + "\n"
}
