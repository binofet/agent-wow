package buddyactions

import (
	"context"
	"errors"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// bindingRefusal is a gRPC refusal whose wire status stays exactly the
// refusal text (policies match it); the failed binding travels in process
// to State.last_movement_refusal only.
type bindingRefusal struct {
	st      *status.Status
	binding string
}

func (e bindingRefusal) Error() string              { return e.st.Err().Error() }
func (e bindingRefusal) GRPCStatus() *status.Status { return e.st }

// processStart anchors the monotonic milliseconds reported in State.
var processStart = time.Now()

// Anchored on first use so an injected service clock advances it too; with
// the real clock it is the process's own monotonic uptime.
func (s *Service) monotonicMsLocked() uint64 {
	now := s.now()
	if s.monotonicAnchor.IsZero() {
		s.monotonicAnchor, s.monotonicAnchorMs = now, uint64(max(time.Since(processStart).Milliseconds(), 0))
	}
	return s.monotonicAnchorMs + uint64(max(now.Sub(s.monotonicAnchor).Milliseconds(), 0))
}

// noteMovementCall records the outcome of one movement RPC for
// State.last_movement_refusal. Observation only: nothing is admitted,
// retried or refused because of it. Context cancellation is the caller's,
// not a refusal.
func (s *Service) noteMovementCall(ctx context.Context, method string, err error) {
	if err != nil && ctx.Err() != nil {
		// A cancel can surface as another code (a failed snapshot read
		// reports FailedPrecondition); the caller left, nothing refused it.
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.monotonicMsLocked()
	if err == nil {
		s.lastMovementAccepted = now
		return
	}
	st := status.Convert(err)
	switch st.Code() {
	case codes.OK, codes.Canceled, codes.DeadlineExceeded:
		return
	}
	reason, binding := st.Message(), ""
	var b bindingRefusal
	if errors.As(err, &b) {
		binding = b.binding
	}
	r := s.lastMovementRefusal
	if r != nil && r.Method == method && r.Code == st.Code().String() && r.Reason == reason && r.Binding == binding {
		r.LastSeenMonotonicMs = now
		r.Count++
		return
	}
	s.lastMovementRefusal = &actionsv1.MovementRefusal{Method: method, Code: st.Code().String(), Reason: reason, Binding: binding,
		FirstSeenMonotonicMs: now, LastSeenMonotonicMs: now, Count: 1}
}

func (s *Service) movementRefusalStateLocked(out *actionsv1.State) {
	if s.lastMovementRefusal != nil {
		out.LastMovementRefusal = proto.Clone(s.lastMovementRefusal).(*actionsv1.MovementRefusal)
	}
	out.LastMovementAcceptedMonotonicMs = s.lastMovementAccepted
}
