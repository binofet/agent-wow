package modrt

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if root := packagedPolicySpellAssets.root; root != "" {
		if err := os.RemoveAll(root); err != nil {
			code = 1
		}
	}
	os.Exit(code)
}

func TestPackagedPolicyContractsKeepManagerStateIsolated(t *testing.T) {
	r := packagedPolicySpellRegistry(t)
	first := New(r, nil, nil)
	second := New(packagedPolicySpellRegistry(t), nil, nil)
	defer first.cancel()
	defer second.cancel()
	d, ok := r.Lookup("buddy-actions")
	if !ok {
		t.Fatal("missing actual Actions")
	}
	manifest := d.Manifest()
	delete(manifest.RPC, "status")
	first.order[0] = "changed-in-first-manager"
	first.instances["buddy-actions"].definition = nil
	first.cancel()
	secondDefinition := second.instances["buddy-actions"].definition
	if secondDefinition == nil || secondDefinition.Manifest().RPC["status"] == "" || second.order[0] == "changed-in-first-manager" || second.ctx.Err() != nil {
		t.Fatal("shared immutable source contracts leaked mutable manager ownership")
	}
	catalog := r.Catalog()
	for key := range catalog.Messages {
		delete(catalog.Messages, key)
	}
	if len(packagedPolicySpellRegistry(t).Catalog().Messages) == 0 {
		t.Fatal("caller mutated later schema snapshot")
	}
	for _, name := range []string{"buddy-actions", "buddy-world", "buddy-party"} {
		def, ok := r.Lookup(name)
		if !ok {
			t.Fatal(name)
		}
		for _, file := range []string{"module.yaml", "module.pb", "compose.yaml"} {
			if _, err := os.Stat(def.Manifest().Directory + "/" + file); err != nil {
				t.Fatal("fixture assets retired before next manager", err)
			}
		}
	}
}
