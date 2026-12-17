package servedcheck

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

type recorder struct {
	testing.TB
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, format)
}

func (r *recorder) Helper() {}

type probeService interface{}

func handler(answer func() error) grpc.MethodHandler {
	return func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		if err := dec(new(emptypb.Empty)); err != nil {
			return nil, err
		}
		return nil, answer()
	}
}

func desc() *grpc.ServiceDesc {
	return &grpc.ServiceDesc{ServiceName: "test.v1.Probe", HandlerType: (*probeService)(nil), Methods: []grpc.MethodDesc{
		{MethodName: "Real", Handler: handler(func() error { return status.Error(codes.FailedPrecondition, "not ready") })},
		{MethodName: "Panics", Handler: handler(func() error { panic("nil state") })},
		{MethodName: "Blocks", Handler: handler(func() error { select {} })},
		{MethodName: "Stub", Handler: handler(func() error { return status.Error(codes.Unimplemented, "method Stub not implemented") })},
	}}
}

func manifest(t *testing.T, rpc ...string) string {
	path := filepath.Join(t.TempDir(), "module.yaml")
	if err := os.WriteFile(path, []byte("rpc:\n  "+strings.Join(rpc, "\n  ")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImplementedMethodsPassHoweverTheyFail(t *testing.T) {
	r := &recorder{TB: t}
	Check(r, manifest(t, "real: /test.v1.Probe/Real", "panics: /test.v1.Probe/Panics", "blocks: /test.v1.Probe/Blocks"), Served{desc(), func() any { return struct{}{} }})
	if len(r.errors) != 0 {
		t.Fatal(r.errors)
	}
}

func TestStubMissingMethodAndMissingServiceFail(t *testing.T) {
	r := &recorder{TB: t}
	Check(r, manifest(t, "stub: /test.v1.Probe/Stub", "gone: /test.v1.Probe/Gone", "other: /test.v1.Other/Real"), Served{desc(), func() any { return struct{}{} }})
	if len(r.errors) != 3 {
		t.Fatalf("want 3 failures, got %q", r.errors)
	}
}
