package buddyidentity

import (
	"os"
	"testing"
)

func TestConfiguredFollowOwnerPreservesIndependentOtherModules(t *testing.T) {
	for _, mode := range []string{"", "false", "true"} {
		identity, err := Parse("92", mode, "91")
		if err != nil || identity.SelfGUID != 92 || identity.OwnerGUID != 91 || identity.Independent() {
			t.Fatalf("explicit owner in mode %q: %+v %v", mode, identity, err)
		}
	}
	for _, text := range []string{"", "0", "-91", "+91", "091", " 91", "91 ", "92", "281474976710656", "4294967296", "not-a-guid"} {
		if got, err := Parse("92", "true", text); err == nil || got.OwnerGUID == 3 {
			t.Fatalf("malformed explicit owner %q fell back: %+v %v", text, got, err)
		}
	}
}

func TestOwnerEnvironmentDistinguishesUnsetFromExplicitEmpty(t *testing.T) {
	t.Setenv("AGENT_WOW_CHARACTER_GUID", "92")
	t.Setenv("BUDDY_INDEPENDENT", "true")
	t.Setenv("BUDDY_OWNER_GUID", "91")
	if got, err := FromEnvironment(); err != nil || got.OwnerGUID != 91 {
		t.Fatal(got, err)
	}
	t.Setenv("BUDDY_OWNER_GUID", "")
	if _, err := FromEnvironment(); err == nil {
		t.Fatal("explicit empty owner accepted")
	}
	if err := os.Unsetenv("BUDDY_OWNER_GUID"); err != nil {
		t.Fatal(err)
	}
	if got, err := FromEnvironment(); err != nil || !got.Independent() || got.OwnerGUID != 0 {
		t.Fatal("unset independent owner changed", got, err)
	}
	t.Setenv("BUDDY_INDEPENDENT", "false")
	if got, err := FromEnvironment(); err != nil || got.OwnerGUID != 3 {
		t.Fatal("legacy default changed", got, err)
	}
}
