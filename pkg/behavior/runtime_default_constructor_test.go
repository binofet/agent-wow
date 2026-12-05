package behavior

import (
	"testing"
	"time"
)

func TestRuntimeConstructorDefaultsMatchOrdinaryCLIOptions(t *testing.T) {
	// The ordinary CLI normalizes the default source limit and passes zero
	// execution and value overrides to NewWithOptions.
	defaultRuntime := New()
	limit, err := SourceLimit(0)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := NewWithOptions(SessionOptions{SourceBytes: limit})
	if err != nil {
		t.Fatal(err)
	}
	for name, runtime := range map[string]*Runtime{"default": defaultRuntime, "ordinary CLI": ordinary} {
		bytes, inputNodes, outputNodes := runtime.valueBudget()
		source, err := SourceLimit(runtime.sourceBytes)
		if err != nil || source != limit || runtime.evaluationBudget() != 5*time.Millisecond || runtime.initializationBudget() != 5*time.Millisecond ||
			bytes != 32*1024 || inputNodes != 4096 || outputNodes != 2048 || runtime.initializationLimit != 0 || runtime.executionLimit != 0 || runtime.valueBytes != 0 {
			t.Fatal("default constructor path changed its actual source/value/initialization/execution limits", name, source, bytes, inputNodes, outputNodes, err)
		}
		if runtime.active != nil || runtime.good != nil || runtime.Status().Revision != "" {
			t.Fatal("default constructor prepublished a policy", name)
		}
	}
}
