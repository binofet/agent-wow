package main

import "testing"

// A rotating source may show any of its configured characters and nothing
// else; an ordinary source still needs its own character.
func TestRotatingSourceAcceptsOnlyItsCharacters(t *testing.T) {
	p := &Publisher{cfg: Config{Rotations: map[string][]string{"pvp": {"Grukmar", "Faelorn"}}}}
	for _, c := range []struct {
		source, character string
		ok                bool
	}{
		{"pvp", "Grukmar", true}, {"pvp", "faelorn", true}, {"PVP", "Grukmar", true},
		{"pvp", "Eviljoel", false}, {"pvp", "", false}, {"pvp", "pvp", true},
		{"Hollin", "Hollin", true}, {"Hollin", "Grukmar", false},
	} {
		if got := p.showsSource(c.source, c.character); got != c.ok {
			t.Errorf("showsSource(%q, %q) = %v, want %v", c.source, c.character, got, c.ok)
		}
	}
	var r rotationFlag
	if err := r.Set("pvp=Grukmar, Faelorn,"); err != nil || len(r["pvp"]) != 2 {
		t.Fatal(r, err)
	}
	for _, bad := range []string{"pvp", "=Grukmar", "pvp=", "pvp= , "} {
		if err := r.Set(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
