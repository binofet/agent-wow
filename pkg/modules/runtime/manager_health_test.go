package modrt

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func TestPollHealthConfirmsOnlyLocalTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		checks  []string
		wantErr string
	}{
		{"transient", []string{"timeout", "serving"}, ""},
		{"sustained", []string{"timeout", "timeout"}, "DeadlineExceeded"},
		{"unhealthy on confirmation", []string{"timeout", "unhealthy"}, "not SERVING"},
		{"explicit unhealthy", []string{"unhealthy"}, "not SERVING"},
		{"transport failure", []string{"unavailable"}, "Unavailable"},
		{"early remote deadline", []string{"remote"}, "DeadlineExceeded"},
		{"stop at deadline", []string{"stop"}, ""},
		{"stop during confirmation", []string{"timeout", "cancel"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := New(nil, nil, nil)
				defer m.Stop()
				calls := 0
				conn, err := grpc.NewClient("passthrough:///health", grpc.WithTransportCredentials(insecure.NewCredentials()),
					grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
						if method != grpc_health_v1.Health_Check_FullMethodName || req.(*grpc_health_v1.HealthCheckRequest).GetService() != "" || calls >= len(tc.checks) {
							t.Errorf("unexpected call %d to %s", calls+1, method)
							return status.Error(codes.Internal, "unexpected call")
						}
						if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != m.timeHealth {
							t.Error("poll did not get a fresh bounded context")
						}
						check := tc.checks[calls]
						calls++
						switch check {
						case "timeout", "stop":
							<-ctx.Done()
							if check == "stop" {
								m.Stop()
							}
							return status.FromContextError(ctx.Err()).Err()
						case "remote":
							return status.Error(codes.DeadlineExceeded, "remote deadline")
						case "cancel":
							m.Stop()
							return status.FromContextError(ctx.Err()).Err()
						case "unavailable":
							return status.Error(codes.Unavailable, "transport failure")
						case "unhealthy":
							reply.(*grpc_health_v1.HealthCheckResponse).Status = grpc_health_v1.HealthCheckResponse_NOT_SERVING
						case "serving":
							reply.(*grpc_health_v1.HealthCheckResponse).Status = grpc_health_v1.HealthCheckResponse_SERVING
						}
						return nil
					}))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				go m.pollHealth("worker", &instance{conn: conn})
				// Advance the fake clock through one poll and its deadlines.
				time.Sleep(m.healthInterval)
				for _, check := range tc.checks {
					if check == "timeout" || check == "stop" {
						time.Sleep(m.timeHealth)
					}
				}
				synctest.Wait()
				if calls != len(tc.checks) {
					t.Fatalf("got %d calls, want %v", calls, tc.checks)
				}
				if tc.wantErr == "" {
					if err := m.Err(); err != nil {
						t.Fatal(err)
					}
				} else if err := m.Err(); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want failure containing %q", err, tc.wantErr)
				}
			})
		})
	}
}
