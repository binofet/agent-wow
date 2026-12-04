package modrt

import (
	"context"
	"encoding/binary"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/anypb"
	"strings"
	"testing"
)

func TestOwnedKeyGuardIsPrivateAndAuthenticatesOnlyCurrentItemExecutor(t *testing.T) {
	m, _, cb := friendlyEncounterManager(t)
	r := ownedKeyTestRegistry(t)
	m.registry = r
	d, _ := r.Lookup("buddy-quest-items")
	m.instances["buddy-quest-items"] = &instance{definition: d, healthy: true}
	if _, _, e := m.lookup(actionsModule, modcb.OwnedKeyGuardMethod, true); status.Code(e) != codes.NotFound {
		t.Fatal("private guard exposed as public RPC", e)
	}
	p := make([]byte, 24)
	p[0], p[1] = 255, 92
	binary.LittleEndian.PutUint32(p[3:], 3366)
	binary.LittleEndian.PutUint64(p[7:], 0x4000000000000011)
	binary.LittleEndian.PutUint32(p[20:], 0x800)
	p = spellcast.AppendPackedGUID(p, uint64(0xf110)<<48|177221<<24|1)
	q := &actionsv1.GameObjectItemGuardRequest{Ground: &actionsv1.GameObjectGroundRequest{SessionId: friendlyEncounterSession, SelfGuid: 22, VisitId: 1, Token: "not_owned", ObjectGuid: uint64(0xf110)<<48 | 177221<<24 | 1, ObjectEntry: 177221, ExpectedPositionRevision: 7}, ExpectedWorldPacketCount: 12, Payload: p}
	body, e := anypb.New(q)
	if e != nil {
		t.Fatal(e)
	}
	request := &modv1.InvokeModuleRequest{Module: actionsModule, Method: modcb.OwnedKeyGuardMethod, Request: body}
	for _, caller := range []string{"lua", actionsModule, "buddy-world"} {
		if _, e = m.invokeModule(context.Background(), caller, request); status.Code(e) != codes.PermissionDenied {
			t.Fatal("wrong caller reached guarded writer", caller, e)
		}
	}
	response, e := m.invokeModule(context.Background(), "buddy-quest-items", request)
	if e != nil {
		t.Fatal(e)
	}
	result := &actionsv1.GameObjectItemGuardResponse{}
	if e = response.Result.UnmarshalTo(result); e != nil || !result.NotDispatched || strings.Contains(result.Reason, "authenticated original item guard") || len(cb.writes) != 0 {
		t.Fatal("internal callback lost native authentication or wrote without lease", result, e, cb.writes)
	}
	m.instances["buddy-quest-items"].healthy = false
	if _, e = m.invokeModule(context.Background(), "buddy-quest-items", request); status.Code(e) != codes.PermissionDenied {
		t.Fatal("inactive caller retained guard authority", e)
	}
}
