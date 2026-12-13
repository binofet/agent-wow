package cmd

import "testing"

func TestPolicyRecordOptions(t *testing.T) {
	none := func(string) string { return "" }
	env := func(name string) string {
		return map[string]string{"AGENT_WOW_POLICY_RECORD": "/env/root", "AGENT_WOW_POLICY_RECORD_MAX_BYTES": "4096"}[name]
	}
	// Off unless a root is given by flag or environment.
	if got, err := policyRecordOptions("", 0, true, "stop", false, false, none); got != nil || err != nil {
		t.Fatal(got, err)
	}
	got, err := policyRecordOptions("", 0, true, "stop", false, false, env)
	if err != nil || got == nil || got.Root != "/env/root" || got.MaxBytes != 4096 || !got.Raw || got.DropOldest {
		t.Fatal(got, err)
	}
	// A flag wins over the environment, and drop-oldest reaches the recorder.
	got, err = policyRecordOptions("/flag/root", 77, false, "drop-oldest", true, true, env)
	if err != nil || got.Root != "/flag/root" || got.MaxBytes != 77 || got.Raw || !got.DropOldest {
		t.Fatal(got, err)
	}
	// An explicitly empty flag turns an environment default off.
	if got, err = policyRecordOptions("", 0, true, "stop", true, false, env); got != nil || err != nil {
		t.Fatal(got, err)
	}
	for _, bad := range []func() error{
		func() error { _, err := policyRecordOptions("/r", 0, true, "delete", true, false, none); return err },
		func() error { _, err := policyRecordOptions("/r", -1, true, "stop", true, true, none); return err },
		func() error {
			_, err := policyRecordOptions("/r", 0, true, "stop", true, false, func(string) string { return "many" })
			return err
		},
	} {
		if bad() == nil {
			t.Fatal("invalid recording options accepted")
		}
	}
}

func TestPolicyActOptions(t *testing.T) {
	none := func(string) string { return "" }
	// Off unless an address is given.
	if got, err := policyActOptions("", "shadow", 100, true, false, false, none); got != nil || err != nil {
		t.Fatal(got, err)
	}
	// Shadow is the default; control must be asked for by name.
	got, err := policyActOptions("unix:/run/act.sock", "shadow", 100, true, true, false, none)
	if err != nil || got.Mode != "shadow" || got.Address != "unix:/run/act.sock" || got.Deadline.Milliseconds() != 100 {
		t.Fatal(got, err)
	}
	env := func(name string) string {
		return map[string]string{"AGENT_WOW_POLICY_ACT": "127.0.0.1:7777", "AGENT_WOW_POLICY_ACT_MODE": "control"}[name]
	}
	if got, err = policyActOptions("", "shadow", 50, true, false, false, env); err != nil || got.Mode != "control" || got.Address != "127.0.0.1:7777" {
		t.Fatal(got, err)
	}
	// A flag wins over the environment.
	if got, err = policyActOptions("", "shadow", 50, true, false, true, env); err != nil || got.Mode != "shadow" {
		t.Fatal(got, err)
	}
	for name, bad := range map[string]func() error{
		"no recording": func() error {
			_, err := policyActOptions("unix:/a", "shadow", 100, false, true, false, none)
			return err
		},
		"mode": func() error { _, err := policyActOptions("unix:/a", "drive", 100, true, true, true, none); return err },
		"address": func() error {
			_, err := policyActOptions("somewhere", "shadow", 100, true, true, false, none)
			return err
		},
		"deadline": func() error {
			_, err := policyActOptions("unix:/a", "control", 240, true, true, true, none)
			return err
		},
	} {
		if bad() == nil {
			t.Fatal("accepted:", name)
		}
	}
}

func TestPolicyRecordCodecDefaultsToGzipAndTakesZstdByFlagOrEnvironment(t *testing.T) {
	none := func(string) string { return "" }
	zstd := func(name string) string {
		if name == "AGENT_WOW_POLICY_RECORD_CODEC" {
			return "zstd"
		}
		return ""
	}
	for _, c := range []struct {
		value string
		set   bool
		env   func(string) string
		want  string
	}{
		{"gzip", false, none, "gzip"}, {"gzip", false, zstd, "zstd"}, {"zstd", true, none, "zstd"}, {"gzip", true, zstd, "gzip"},
	} {
		if got, err := policyRecordCodec(c.value, c.set, c.env); got != c.want || err != nil {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	if _, err := policyRecordCodec("lz4", true, none); err == nil {
		t.Error("an unknown codec was accepted")
	}
	if _, err := policyRecordCodec("gzip", false, func(string) string { return "brotli" }); err == nil {
		t.Error("an unknown codec from the environment was accepted")
	}
}
