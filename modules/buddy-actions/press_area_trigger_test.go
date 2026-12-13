package buddyactions

import (
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestPressAreaTriggerWritesEveryPressWithoutCatalogOrPositionJudgement(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID, f.plainAreaTrigger = f.party.SessionId, true
	// 3646 is not in the portal reference catalog and no position is observed: the press is still sent.
	request := &actionsv1.PressAreaTriggerRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TriggerId: 3646}
	for i, id := range []string{"capture-1", "capture-2"} {
		request.RequestId = id
		out, err := s.PressAreaTrigger(context.Background(), request)
		if err != nil || out.Transport != "WRITTEN" || out.RequestId != id || out.TriggerId != 3646 || len(f.packets) != i+1 {
			t.Fatalf("press %d = %v, %v, packets %v", i, out, err, f.packets)
		}
		p := f.packets[i]
		if p.Opcode != opcode.CMSGAreatrigger || len(p.Payload) != 4 || binary.LittleEndian.Uint32(p.Payload) != 3646 || p.TransportScope != nil {
			t.Fatalf("packet = %v", p)
		}
	}
	// It keeps no portal custody: the retained instance-portal operation is untouched.
	if op, err := s.AreaTriggerObservation(context.Background(), nil); err != nil || op.GetTransportWritten() || op.GetTriggerId() != 0 {
		t.Fatalf("portal operation changed: %v, %v", op, err)
	}
}

func TestPressAreaTriggerReportsUnknownWriteAndRefusesOnlyMalformedOrForeignRequests(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID, f.plainAreaTrigger = f.party.SessionId, true
	good := func() *actionsv1.PressAreaTriggerRequest {
		return &actionsv1.PressAreaTriggerRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, TriggerId: 3647, RequestId: "r"}
	}
	for name, change := range map[string]func(*actionsv1.PressAreaTriggerRequest){
		"no request id": func(r *actionsv1.PressAreaTriggerRequest) { r.RequestId = "" },
		"zero trigger":  func(r *actionsv1.PressAreaTriggerRequest) { r.TriggerId = 0 },
	} {
		r := good()
		change(r)
		if _, err := s.PressAreaTrigger(context.Background(), r); status.Code(err) != codes.InvalidArgument || len(f.packets) != 0 {
			t.Fatalf("%s = %v, packets %v", name, err, f.packets)
		}
	}
	foreign := good()
	foreign.SelfGuid++
	if _, err := s.PressAreaTrigger(context.Background(), foreign); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
		t.Fatalf("foreign body = %v", err)
	}
	f.failSend = true
	out, err := s.PressAreaTrigger(context.Background(), good())
	if err != nil || out.Transport != "UNKNOWN" || out.Error == "" {
		t.Fatalf("uncertain write = %v, %v", out, err)
	}
}
