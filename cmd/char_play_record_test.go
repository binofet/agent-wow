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
