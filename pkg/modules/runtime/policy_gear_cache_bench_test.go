package modrt

import (
	"context"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"google.golang.org/protobuf/proto"
)

// BenchmarkDecorateGearStateRepeatCall measures decorateGearState on repeated
// GetState decorations whose undecorated state and published evaluator are
// unchanged - the resting poll pattern of a live companion. Each iteration
// hands the decorator a fresh copy of the pristine state, exactly as the
// module response does, and the real encounter bundle supplies gear_evaluation.
func BenchmarkDecorateGearStateRepeatCall(b *testing.B) {
	m, peer := gearInputManager(b)
	host, err := m.StartPolicy(context.Background(), followFallbackBundle(b))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(host.close)
	peer.mu.Lock()
	undecorated := proto.Clone(peer.state).(*inventoryv1.State)
	peer.mu.Unlock()
	inst := m.instances["buddy-inventory"]
	ctx := context.Background()

	// Sanity: the fixture must actually produce a decorated state, so the loop
	// measures decoration rather than a silent no-op early return. This first
	// decoration is outside the timed region; the loop measures repeat calls.
	sanity := proto.Clone(undecorated).(*inventoryv1.State)
	m.decorateGearState(ctx, inst, sanity)
	if sanity.GetGearContext().GetPolicyRevision() == "" {
		b.Fatal("fixture did not produce a decorated gear state")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result := proto.Clone(undecorated).(*inventoryv1.State)
		m.decorateGearState(ctx, inst, result)
	}
}
