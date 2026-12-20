package main

import (
	"os"
	"testing"
)

func TestOwnerRelease(t *testing.T) {
	a := approvedParty{"123", []string{"1", "2", "3", "4", "5"}}
	p := partyProof{"fresh", "session", "123", "2", []string{"2", "3", "4", "5", "1"}}
	valid := func(p partyProof) bool { return a.matches(p, "fresh", "session", "2") }
	if !valid(p) {
		t.Fatal("same roster rejected")
	}
	for _, change := range []func(*partyProof){
		func(p *partyProof) { p.Challenge = "old" },
		func(p *partyProof) { p.Session = "old" },
		func(p *partyProof) { p.Leader = "3" },
		func(p *partyProof) { p.Group = "456" },
		func(p *partyProof) { p.Members = []string{"1", "2", "3", "4", "4"} },
		func(p *partyProof) { p.Members = []string{"1", "2", "3", "4", "6"} },
	} {
		bad := p
		change(&bad)
		if valid(bad) {
			t.Fatal("invalid succession accepted")
		}
	}
	t.Chdir(t.TempDir())
	withdraw, err := publishOwner([]byte("first"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publishOwner([]byte("second")); err == nil {
		t.Fatal("replaced active release")
	}
	if err := os.Rename(ownerFile, "previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("previous", ownerFile); err != nil {
		t.Fatal(err)
	}
	withdraw()
	if _, err := os.Readlink(ownerFile); err != nil {
		t.Fatal("removed foreign entry")
	}
	if err := os.Remove(ownerFile); err != nil {
		t.Fatal(err)
	}
	withdraw, err = publishOwner([]byte("next"))
	if err != nil {
		t.Fatal(err)
	}
	in, err := newObservationInput(1, "session", 2)
	if err != nil {
		t.Fatal(err)
	}
	in.onEnd = withdraw
	in.end("identity")
	if _, err := os.Lstat(ownerFile); !os.IsNotExist(err) {
		t.Fatal("release survived loss")
	}
}
