package modrt

import (
	"path/filepath"
	"testing"

	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// liveCatalogManager builds a Manager whose live owned session passes the
// observedSession preconditions, without the gRPC inventory peer the gear
// fixture needs. observedSession/observedSessionIdentity only read session
// state, the instance health flags and the registry, so this is enough.
func liveCatalogManager(t testing.TB) *Manager {
	t.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, "/private/catalog-body"
	m.session.Identity = modsession.Identity{CharacterGUID: 42}
	for _, instance := range m.instances {
		instance.healthy = true
	}
	return m
}

// TestObservedSessionIdentityEqualsObservedSession pins the contract that the
// identity-only path returns exactly the session identity and observer of the
// full path, and that it deliberately leaves the catalog-bearing fields empty.
func TestObservedSessionIdentityEqualsObservedSession(t *testing.T) {
	m := liveCatalogManager(t)

	full, fullObserver, err := m.observedSession()
	if err != nil {
		t.Fatalf("observedSession: %v", err)
	}
	identity, idObserver, err := m.observedSessionIdentity()
	if err != nil {
		t.Fatalf("observedSessionIdentity: %v", err)
	}

	if full.SessionID != identity.SessionID {
		t.Fatalf("SessionID: full=%q identity=%q", full.SessionID, identity.SessionID)
	}
	if full.CharacterGUID != identity.CharacterGUID {
		t.Fatalf("CharacterGUID: full=%q identity=%q", full.CharacterGUID, identity.CharacterGUID)
	}
	if full.SessionID != "catalog-body" || full.CharacterGUID != "42" {
		t.Fatalf("unexpected identity: %q/%q", full.SessionID, full.CharacterGUID)
	}
	if (fullObserver == nil) != (idObserver == nil) {
		t.Fatalf("observer presence differs: full=%v identity=%v", fullObserver != nil, idObserver != nil)
	}

	// The full path populates the catalog and host-method schema; the
	// identity-only path must leave them empty (that is the whole saving).
	if full.Catalog.Revision == "" {
		t.Fatal("full catalog revision is empty")
	}
	if len(full.Methods) == 0 {
		t.Fatal("full catalog has no methods")
	}
	if len(full.HostMethods) == 0 {
		t.Fatal("full host methods are empty")
	}
	if identity.Catalog.Revision != "" {
		t.Fatalf("identity catalog should be empty, got revision %q", identity.Catalog.Revision)
	}
	if len(identity.Methods) != 0 {
		t.Fatalf("identity catalog should have no methods, got %d", len(identity.Methods))
	}
	if len(identity.HostMethods) != 0 {
		t.Fatalf("identity host methods should be empty, got %d", len(identity.HostMethods))
	}
	if identity.SelectedCommandScopeSupported {
		t.Fatal("identity SelectedCommandScopeSupported should be false")
	}
}

// TestObservedSessionIdentityErrorsMatchObservedSession pins that the
// identity-only path returns the same FailedPrecondition errors as the full
// path when the live session preconditions are not met. It must not silently
// succeed or return a different error.
func TestObservedSessionIdentityErrorsMatchObservedSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(*Manager)
	}{
		{"not started", func(m *Manager) { m.started = false }},
		{"closing", func(m *Manager) { m.closing = true }},
		{"prepared", func(m *Manager) { m.prepared = true }},
		{"manager error", func(m *Manager) { m.err = status.Error(codes.Internal, "boom") }},
		{"no character", func(m *Manager) { m.session.Identity.CharacterGUID = 0 }},
		{"no dir", func(m *Manager) { m.dir = "" }},
		{"instance unhealthy", func(m *Manager) {
			for _, instance := range m.instances {
				instance.healthy = false
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := liveCatalogManager(t)
			tc.mark(m)

			_, _, fullErr := m.observedSession()
			_, _, idErr := m.observedSessionIdentity()

			if fullErr == nil || idErr == nil {
				t.Fatalf("expected FailedPrecondition: full=%v identity=%v", fullErr, idErr)
			}
			if status.Code(fullErr) != codes.FailedPrecondition {
				t.Fatalf("full error code: got %v want FailedPrecondition", status.Code(fullErr))
			}
			if status.Code(idErr) != codes.FailedPrecondition {
				t.Fatalf("identity error code: got %v want FailedPrecondition", status.Code(idErr))
			}
			if fullErr.Error() != idErr.Error() {
				t.Fatalf("error mismatch: full=%q identity=%q", fullErr.Error(), idErr.Error())
			}
		})
	}
}

// BenchmarkObservedSession measures the full path (catalog rebuild + host-method
// schema) against the identity-only path. The difference is the cost this change
// removes from every hot-path identity check.
func BenchmarkObservedSession(b *testing.B) {
	m := liveCatalogManager(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := m.observedSession(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkObservedSessionIdentity(b *testing.B) {
	m := liveCatalogManager(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := m.observedSessionIdentity(); err != nil {
			b.Fatal(err)
		}
	}
}
