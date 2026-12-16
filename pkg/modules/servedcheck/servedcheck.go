// Package servedcheck proves that a module process actually serves every RPC
// its manifest advertises. A registered gRPC method whose Service never
// overrides the generated Unimplemented stub still passes descriptor and
// registration checks, then answers every live call with Unimplemented.
package servedcheck

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Served pairs one generated service descriptor with a constructor for the
// value the module's main registers for it. Every probe gets its own fresh
// value, so concurrent probes never share state (and never race under -race).
type Served struct {
	Desc *grpc.ServiceDesc
	New  func() any
}

// callBound is how long one probe may run. The generated stub answers at once,
// so a call still running after it is the module's own code.
const callBound = 2 * time.Second

// Check reads the manifest at path and calls every rpc it lists once, through
// the generated handler, with an empty request on a fresh value from New. A
// real method may fail any way it likes (precondition, nil state, even a
// panic or a block); only Unimplemented, a missing method or a missing
// service fails the test. A method that deliberately answers Unimplemented
// also fails: the manifest must not advertise what the module refuses to
// serve.
func Check(t testing.TB, manifest string, served ...Served) {
	t.Helper()
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		RPC map[string]string `yaml:"rpc"`
	}
	if err := yaml.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.RPC) == 0 {
		t.Fatalf("%s lists no rpc", manifest)
	}
	aliases := make([]string, 0, len(m.RPC))
	for alias := range m.RPC {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	type result struct {
		alias, path string
		err         error
	}
	results := make(chan result, len(aliases))
	pending := 0
	for _, alias := range aliases {
		path := m.RPC[alias]
		handler, newImpl, err := lookup(path, served)
		if err != nil {
			t.Errorf("manifest rpc %s: %v", alias, err)
			continue
		}
		pending++
		go func() {
			results <- result{alias, path, probe(handler, newImpl())}
		}()
	}
	deadline := time.After(callBound)
	for ; pending > 0; pending-- {
		select {
		case r := <-results:
			if status.Code(r.err) == codes.Unimplemented {
				t.Errorf("manifest rpc %s (%s) answers Unimplemented: the Service does not override the generated stub", r.alias, r.path)
			}
		case <-deadline:
			// Every remaining call is blocked inside module code, so each one
			// is implemented. Leave them; the test process ends soon.
			return
		}
	}
}

func lookup(path string, served []Served) (grpc.MethodHandler, func() any, error) {
	service, method, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok || !strings.HasPrefix(path, "/") || method == "" {
		return nil, nil, fmt.Errorf("malformed method path %q", path)
	}
	for _, s := range served {
		if s.Desc.ServiceName != service {
			continue
		}
		for _, m := range s.Desc.Methods {
			if m.MethodName == method {
				return m.Handler, s.New, nil
			}
		}
		return nil, nil, fmt.Errorf("%s is not in the generated %s service", path, service)
	}
	return nil, nil, fmt.Errorf("service %s is not registered by this module", service)
}

func probe(handler grpc.MethodHandler, impl any) (err error) {
	defer func() {
		if recover() != nil {
			err = nil // the module's own code ran
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), callBound)
	defer cancel()
	_, err = handler(impl, ctx, func(any) error { return nil }, nil)
	return err
}
