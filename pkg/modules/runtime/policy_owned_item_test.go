package modrt

import (
	"context"
	qv1 "github.com/agent-wow/agent-wow/modules/buddy-quest-items/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ownedKeyTestRegistry(t *testing.T) *moddisc.Registry {
	t.Helper()
	root := t.TempDir()
	for _, module := range []string{"buddy-world", "buddy-actions", "buddy-party", "buddy-quest-items"} {
		dir := filepath.Join(root, module)
		if e := os.Mkdir(dir, 0700); e != nil {
			t.Fatal(e)
		}
		for _, name := range []string{"module.yaml", "module.pb", "compose.yaml"} {
			b, e := os.ReadFile(filepath.Join("..", "..", "..", "modules", module, name))
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(dir, name), b, 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
	registry, e := moddisc.Load(root)
	if e != nil {
		t.Fatal(e)
	}
	return registry
}
func TestPolicyOwnedKeyTypedRoutesRetainOriginalRequestAndUnknown(t *testing.T) {
	registry := ownedKeyTestRegistry(t)
	m := New(registry, nil, nil)
	defer m.cancel()
	m.started = true
	m.dir = "/synthetic/owned-key-policy"
	m.session.Identity = modsession.Identity{CharacterGUID: 22}
	calls := 0
	unknown := false
	conn, e := grpc.NewClient("passthrough:///owned-key-boundary", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(ctx context.Context, method string, in, out any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		calls++
		switch method {
		case worldv1.BuddyWorld_Snapshot_FullMethodName:
			proto.Merge(out.(proto.Message), &worldv1.SnapshotResponse{Self: &worldv1.PlayerState{Guid: 22}, VisitRevision: 1, InventoryRevision: 9, ObservedPackets: 12})
		case worldv1.OwnKeyring_Read_FullMethodName:
			proto.Merge(out.(proto.Message), &worldv1.OwnKeyringResponse{SelfGuid: 22, VisitRevision: 1, InventoryRevision: 9, WorldPacketCount: 12, Known: true})
		case qv1.BuddyQuestItems_UseItemOnObject_FullMethodName:
			q := in.(*qv1.UseItemOnObjectRequest)
			if q.Source.Bag != 255 || q.Source.Slot != 6 || q.Source.Entry != 18249 || q.SpellId != 3366 || q.InteractionToken != "exact_idle" {
				t.Fatal("typed key source changed", q)
			}
			proto.Merge(out.(proto.Message), &qv1.ItemOnObjectReceipt{Request: proto.Clone(q).(*qv1.UseItemOnObjectRequest), Phase: "written_awaiting_realm", TransportAttempted: true, TransportWritten: !unknown, WriteUnconfirmed: unknown})
		default:
			t.Fatal("unexpected key method", method)
		}
		return nil
	}))
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	for _, i := range m.instances {
		i.healthy = true
		i.conn = conn
	}
	source := `return {on_event=function()return true end,decide=function(f)if #f.pending>0 then return {} end return {action=f.input.action} end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`
	p, e := m.StartPolicyWithOptions(context.Background(), source, behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 1, sequence: "1"})
	a := map[string]any{"capability": "owned_item_observation", "sessionId": "owned-key-policy", "selfGuid": "22", "visitId": "1", "objectEntry": float64(177221)}
	_, r, e := p.Step(ctx, map[string]any{"action": a}, nil)
	if e != nil || r == nil || r.Outcome != behavior.ActionConfirmed || calls != 2 {
		t.Fatal("actual typed observation failed", r, e, calls)
	}
	a = map[string]any{"capability": "use_item_on_object", "sessionId": "owned-key-policy", "selfGuid": "22", "visitId": "1", "requestId": "key_one", "source": map[string]any{"bag": float64(255), "slot": float64(6), "entry": float64(18249), "count": float64(1), "itemGuid": "4611686018427387921"}, "expectedInventoryRevision": "9", "spellId": float64(3366), "objectGuid": "17370386736042999809", "objectEntry": float64(177221), "expectedObjectPositionRevision": "7", "interactionToken": "exact_idle"}
	unknown = true
	_, r, e = p.Step(ctx, map[string]any{"action": a}, nil)
	if e != nil || r == nil || r.Outcome != behavior.ActionUnknown || calls != 3 {
		t.Fatal("uncertain typed use lost custody", r, e, calls)
	}
	if _, e = p.Reload(ctx, source, p.vm.Status().Revision); e != nil {
		t.Fatal(e)
	}
	_, r, e = p.Step(ctx, map[string]any{"action": a}, nil)
	if e != nil || r != nil || calls != 3 {
		t.Fatal("unknown key use replayed", r, e, calls)
	}
}
