package modrt

import (
	"context"
	"encoding/json"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"testing"
)

func TestSelectionCommandCapabilityRequiresActualScopedHost(t *testing.T) {
	for _, mode := range []string{"legacy", "declared_without_writer", "supported"} {
		t.Run(mode, func(t *testing.T) {
			m := catalogManager(t, 87, "aw-87")
			m.session.SelectedCommandScopeSupported = mode != "legacy"
			if mode == "supported" {
				m.session.SendScopedPacket = func(context.Context, uint32, []byte, *modv1.TransportScope) error { return nil }
			}
			raw, err := m.InvokeJSON(context.Background(), "session.describe", json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var out SessionCatalog
			if err = json.Unmarshal(raw, &out); err != nil || out.SelectedCommandScopeSupported != (mode == "supported") {
				t.Fatal(string(raw), err)
			}
		})
	}
}
