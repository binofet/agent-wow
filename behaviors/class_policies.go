package behaviors

import (
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

//go:embed classes/*.lua class-registry.lua
var classPolicyFiles embed.FS

// ClassPolicySource packages the same editable class modules as the host.
// The registry and all gameplay choices are Lua; filenames only order sources.
var ClassPolicySource = func() string {
	var out strings.Builder
	out.WriteString("local class_modules={}\n")
	paths, err := fs.Glob(classPolicyFiles, "classes/*.lua")
	if err != nil {
		panic(err)
	}
	for _, path := range paths {
		source, err := classPolicyFiles.ReadFile(path)
		if err != nil {
			panic(err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".lua")
		if name == "" || strings.IndexFunc(name, func(r rune) bool { return r < 'a' || r > 'z' }) >= 0 {
			continue
		}
		fmt.Fprintf(&out, "class_modules[%q]=(function()\n%s\nend)()\n", name, source)
	}
	registry, err := classPolicyFiles.ReadFile("class-registry.lua")
	if err != nil {
		panic(err)
	}
	fmt.Fprintf(&out, "local encounter_classes=(function()\n%s\nend)()\n", registry)
	return out.String()
}()
