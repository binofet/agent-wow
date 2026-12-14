package behavior

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	lua "github.com/yuin/gopher-lua"
)

// lastStandaloneChunk is the most recently compiled standalone source.
var lastStandaloneChunk atomic.Pointer[policy]

// EvaluateSourceContext performs one stateless evaluation. Compilation remains
// source-bounded; the existing cumulative execution budget covers the complete
// fresh chunk initialization and decide call. There is no candidate publication,
// validation execution, retry or last-good source to fall back to.
func EvaluateSourceContext(ctx context.Context, source string, input map[string]any, options SessionOptions) (map[string]any, error) {
	r, err := NewWithOptions(options)
	if err != nil {
		return nil, err
	}
	limit, _ := SourceLimit(r.sourceBytes)
	if len(source) == 0 || len(source) > limit {
		return nil, fmt.Errorf("policy source must contain 1..%d bytes (configured source budget)", limit)
	}
	byteLimit, inputNodes, outputNodes := r.valueBudget()
	if _, err := toLua(nil, input, &budget{ctx: ctx, byteLimit: byteLimit, nodeLimit: inputNodes}); err != nil {
		return nil, fmt.Errorf("invalid behavior input: %w", err)
	}
	if err := boundedJSONSize(input, byteLimit); err != nil {
		return nil, fmt.Errorf("invalid behavior input: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	L := newVM()
	defer L.Close()
	// A long-lived bridge (luapolicy serve) evaluates the same source every
	// tick. Reuse its compiled code, as sessions do; the sandbox, the
	// initialization and the decision are still fresh for every call.
	revision := sourceRevision(source)
	var fn *lua.LFunction
	if compiled := lastStandaloneChunk.Load(); compiled != nil && compiled.revision == revision {
		fn = L.NewFunctionFromProto(compiled.proto)
	} else {
		fn, err = L.Load(strings.NewReader(source), "policy")
		if err != nil {
			return nil, fmt.Errorf("invalid behavior policy: %w", err)
		}
		lastStandaloneChunk.Store(&policy{revision: revision, proto: fn.Proto})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Load only compiled this chunk. Its sandbox is still fresh for the one
	// budgeted initialization and decision.
	return evaluateInVM(ctx, L, func() *lua.LFunction { return fn },
		input, byteLimit, inputNodes, outputNodes, r.evaluationBudget())
}
