package behavior

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lua "github.com/yuin/gopher-lua"
)

// A host frame can contain a full policy checkpoint or input plus a bounded
// 256-row reservation ledger. Ordinary Lua inputs and outputs retain their
// original JSON and node bounds.
const maxSessionFrameBytes = DefaultSessionValueBytes + maxPendingActions*512

// Keep just the last accepted session's immutable bytecode. Each load still
// creates its own Lua state, runs the chunk and validates every callback.
var lastSessionChunk atomic.Pointer[policy]

// sessionVM owns a Lua state and its persistent policy closures.
type sessionVM struct {
	mu             sync.Mutex
	state          *lua.LState
	compiled       *policy
	callbacks      map[string]*lua.LFunction
	exports        map[string]bool // immutable load-time Lua function facts, retained after close
	executionLimit time.Duration
	valueBytes     int
}

func newSessionVM(parent context.Context, source string, executionLimit time.Duration) (*sessionVM, error) {
	return newSessionVMWithValues(parent, source, executionLimit, DefaultSessionValueBytes, DefaultSourceBytes)
}

func newSessionVMWithValues(parent context.Context, source string, executionLimit time.Duration, valueBytes, sourceBytes int) (*sessionVM, error) {
	if len(source) == 0 || len(source) > sourceBytes {
		return nil, fmt.Errorf("policy source must contain 1..%d bytes (configured source budget)", sourceBytes)
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}

	state := newVM()
	vm := &sessionVM{state: state, callbacks: make(map[string]*lua.LFunction, 4), executionLimit: executionLimit, valueBytes: valueBytes}
	if err := vm.load(parent, source); err != nil {
		vm.close()
		return nil, fmt.Errorf("load session policy: %w", err)
	}
	return vm, nil
}

func (v *sessionVM) load(parent context.Context, source string) error {
	if err := parent.Err(); err != nil {
		return err
	}
	state := v.state
	revision := sourceRevision(source)
	compiled := lastSessionChunk.Load()
	var chunk *lua.LFunction
	var err error
	if compiled != nil && compiled.revision == revision {
		chunk = state.NewFunctionFromProto(compiled.proto)
	} else {
		chunk, err = state.Load(strings.NewReader(source), "session policy")
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if err != nil {
		return err
	}

	top := state.GetTop()
	defer state.SetTop(top)
	err = v.run(parent, max(v.executionLimit, SessionLoadLimit), chunk)
	if err != nil {
		return err
	}
	callbacks, ok := state.Get(-1).(*lua.LTable)
	if !ok {
		return errors.New("session policy chunk must return a table")
	}
	for _, name := range []string{"decide", "on_event", "export_state", "import_state"} {
		callback, ok := callbacks.RawGetString(name).(*lua.LFunction)
		if !ok || callback.IsG {
			return fmt.Errorf("session policy must define %s as a Lua function", name)
		}
		v.callbacks[name] = callback
	}
	v.exports = make(map[string]bool)
	callbacks.ForEach(func(key, value lua.LValue) {
		name, named := key.(lua.LString)
		callback, function := value.(*lua.LFunction)
		if named && function && !callback.IsG {
			v.exports[string(name)] = true
		}
	})
	v.compiled = &policy{revision: revision, proto: chunk.Proto}
	return parent.Err()
}

// callerErr classifies the caller's context. Its own deadline (for example the
// host's observation step on a starved machine) expiring before a callback
// finished is the same wall-time exhaustion as the callback's budget, not a
// Lua error, so it takes the same bounded recovery paths instead of fencing
// the policy until a manual reload (K15, live 14 Dec). An explicit
// cancellation (owner stop, logout, replacement) stays terminal.
func callerErr(parent context.Context, limit time.Duration) error {
	err := parent.Err()
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (caller deadline before the %s budget): %w", ErrExecutionBudget, limit, err)
	}
	return err
}

// execute applies the watchdog to bytecode only. Input and output conversion
// run under the caller's context in the owning load/call operation.
func (v *sessionVM) execute(parent context.Context, fn *lua.LFunction, args ...lua.LValue) error {
	return v.run(parent, v.executionLimit, fn, args...)
}

// run calls fn under a wall-clock limit. Callbacks get the execution limit;
// running a chunk's top level at load gets SessionLoadLimit.
func (v *sessionVM) run(parent context.Context, limit time.Duration, fn *lua.LFunction, args ...lua.LValue) error {
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	v.state.SetContext(ctx)
	defer v.state.RemoveContext()
	err := v.state.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}, args...)
	if perr := callerErr(parent, limit); perr != nil {
		return perr
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%w (%s configured): %w", ErrExecutionBudget, limit, ctx.Err())
	}
	return err
}

func (v *sessionVM) close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.state != nil {
		v.state.Close()
		v.state, v.callbacks, v.compiled = nil, nil, nil
	}
}

func (v *sessionVM) decide(ctx context.Context, frame map[string]any) (map[string]any, error) {
	return v.object(ctx, "decide", frame)
}

func (v *sessionVM) onEvent(ctx context.Context, event map[string]any) error {
	return v.call(ctx, "on_event", requireSessionSuccess, event)
}

func (v *sessionVM) exportState(ctx context.Context) (map[string]any, error) {
	state, err := v.object(ctx, "export_state")
	if err != nil {
		return nil, err
	}
	if err := validateSessionState(state); err != nil {
		return nil, fmt.Errorf("export_state: %w", err)
	}
	return state, nil
}

func (v *sessionVM) importState(ctx context.Context, state map[string]any) error {
	envelope := map[string]any{"version": state["version"], "data": state["data"]}
	if err := validateSessionState(envelope); err != nil {
		return fmt.Errorf("import_state: %w", err)
	}
	return v.call(ctx, "import_state", requireSessionSuccess, state)
}

func validateSessionState(state map[string]any) error {
	version, err := toLua(nil, state["version"], &budget{})
	n, numeric := version.(lua.LNumber)
	data, object := state["data"].(map[string]any)
	if err != nil || len(state) != 2 || !numeric || n <= 0 || math.Trunc(float64(n)) != float64(n) || !object || data == nil {
		return errors.New("policy state must contain exactly a positive integer version and a data object")
	}
	return nil
}

func requireSessionSuccess(_ context.Context, value lua.LValue) error {
	if value != lua.LTrue {
		return errors.New("callback must return true")
	}
	return nil
}

func (v *sessionVM) object(ctx context.Context, name string, args ...map[string]any) (map[string]any, error) {
	var result map[string]any
	err := v.call(ctx, name, func(ctx context.Context, value lua.LValue) error {
		detached, err := fromLua(value, &budget{ctx: ctx, byteLimit: v.valueBytes, nodeLimit: sessionValueNodes(v.valueBytes)}, make(map[*lua.LTable]bool), 0)
		if err != nil {
			return err
		}
		var ok bool
		result, ok = detached.(map[string]any)
		if !ok {
			return errors.New("callback must return an object")
		}
		return boundedJSONSize(result, v.valueBytes)
	}, args...)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (v *sessionVM) call(parent context.Context, name string, check func(context.Context, lua.LValue) error, args ...map[string]any) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	// A caller deadline that expires before the callback even starts, or while
	// its input is converted, is the same starvation as one during the
	// callback (K15). Returned bare, it faulted the VM with no recovery path:
	// Joel's tank stopped deciding at event 391 on 15 Dec until a restart.
	if err := callerErr(parent, v.executionLimit); err != nil {
		if errors.Is(err, ErrExecutionBudget) {
			return fmt.Errorf("%s: %w", name, err)
		}
		return err
	}
	state := v.state
	if state == nil {
		return errors.New("session policy VM is closed")
	}

	top := state.GetTop()
	defer state.SetTop(top)

	byteLimit, nodeLimit := v.valueBytes, sessionValueNodes(v.valueBytes)
	if name == "import_state" || name == "decide" {
		byteLimit, nodeLimit = v.valueBytes+maxPendingActions*512, sessionValueNodes(v.valueBytes)+maxPendingActions*8
	}
	inputs := make([]lua.LValue, 0, len(args))
	for _, arg := range args {
		value, err := toLua(state, arg, &budget{nodeLimit: nodeLimit, byteLimit: byteLimit, ctx: parent})
		if err != nil {
			if perr := callerErr(parent, v.executionLimit); perr != nil {
				err = perr
			}
			return fmt.Errorf("%s input: %w", name, err)
		}
		if err := boundedJSONSize(arg, byteLimit); err != nil {
			return fmt.Errorf("%s input: %w", name, err)
		}
		inputs = append(inputs, value)
	}
	if err := callerErr(parent, v.executionLimit); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	// Start the watchdog only after serialization and VM admission. Host work
	// remains bounded by the caller context and the existing data-size limits.
	err := v.execute(parent, v.callbacks[name], inputs...)
	if err == nil {
		err = check(parent, state.Get(-1))
	}
	if perr := callerErr(parent, v.executionLimit); perr != nil {
		if errors.Is(perr, ErrExecutionBudget) {
			return fmt.Errorf("%s: %w", name, perr)
		}
		return perr
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
