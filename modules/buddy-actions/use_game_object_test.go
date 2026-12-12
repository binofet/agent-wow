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

func TestUseGameObjectWritesEveryPressAndNeverJudgesTheWorld(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	const flag = uint64(0xf110<<48 | 179830<<24 | 7)
	request := &actionsv1.UseGameObjectRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, ObjectGuid: flag, RequestId: "press-1"}
	// Nothing about the object is observed, the body may be moving or casting: the press is still sent.
	for i, id := range []string{"press-1", "press-2", "press-3"} {
		request.RequestId = id
		out, err := s.UseGameObject(context.Background(), request)
		if err != nil || out.Transport != "WRITTEN" || out.RequestId != id || out.ObjectGuid != flag || len(f.packets) != i+1 {
			t.Fatalf("press %d = %v, %v, packets %v", i, out, err, f.packets)
		}
	}
	for _, p := range f.packets {
		if p.Opcode != opcode.CMSGGameobjUse || len(p.Payload) != 8 || binary.LittleEndian.Uint64(p.Payload) != flag {
			t.Fatalf("packet = %v", p)
		}
	}
}

func TestUseGameObjectReportsUnknownWriteAndRefusesOnlyMalformedOrForeignRequests(t *testing.T) {
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	const object = uint64(0xf110<<48 | 179785<<24 | 3)
	good := func() *actionsv1.UseGameObjectRequest {
		return &actionsv1.UseGameObjectRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, ObjectGuid: object, RequestId: "r"}
	}
	for name, change := range map[string]func(*actionsv1.UseGameObjectRequest){
		"no request id": func(r *actionsv1.UseGameObjectRequest) { r.RequestId = "" },
		"creature guid": func(r *actionsv1.UseGameObjectRequest) { r.ObjectGuid = 0xf130<<48 | 5<<24 | 1 },
		"player guid":   func(r *actionsv1.UseGameObjectRequest) { r.ObjectGuid = 42 },
	} {
		r := good()
		change(r)
		if _, err := s.UseGameObject(context.Background(), r); status.Code(err) != codes.InvalidArgument || len(f.packets) != 0 {
			t.Fatalf("%s = %v, packets %v", name, err, f.packets)
		}
	}
	foreign := good()
	foreign.SessionId = "another-session"
	if _, err := s.UseGameObject(context.Background(), foreign); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
		t.Fatalf("foreign session = %v", err)
	}
	f.failSend = true
	out, err := s.UseGameObject(context.Background(), good())
	if err != nil || out.Transport != "UNKNOWN" || out.Error == "" {
		t.Fatalf("uncertain write = %v, %v", out, err)
	}
}
