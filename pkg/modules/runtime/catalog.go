package modrt

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strconv"

	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SessionCatalog binds immutable public contracts to this actual ready body.
// The embedded Revision deliberately excludes the body identity.
type SessionCatalog struct {
	SessionID     string `json:"sessionId"`
	CharacterGUID string `json:"characterGuid"`
	moddisc.Catalog
	HostMethods                   []HostMethod `json:"hostMethods"`
	SelectedCommandScopeSupported bool         `json:"selectedCommandScopeSupported,omitempty"`
	// SelfRelogSupported reports that a Lua action {capability="self_relog",
	// sessionId, selfGuid, reason} reaches a host that can relog this body.
	SelfRelogSupported bool `json:"selfRelogSupported,omitempty"`
}

func (m *Manager) describe(params json.RawMessage) (json.RawMessage, error) {
	fault := func(code int, err error) (json.RawMessage, error) {
		return nil, &CallError{Code: code, Module: "session", Method: "describe", Err: err}
	}
	params = bytes.TrimSpace(params)
	if len(params) != 0 && !bytes.Equal(params, []byte("null")) {
		var fields map[string]json.RawMessage
		if json.Unmarshal(params, &fields) != nil || fields == nil || len(fields) != 0 {
			return fault(-32602, status.Error(codes.InvalidArgument, "session.describe takes an empty object"))
		}
	}
	catalog, _, err := m.observedSession()
	if err != nil {
		return fault(-32000, err)
	}
	return json.Marshal(catalog)
}

// observedSessionStateLocked verifies the live owned-session preconditions that
// both observedSession and observedSessionIdentity share. The caller must hold
// m.mu; invocationAllowed is a pure field read and does not re-acquire it.
func (m *Manager) observedSessionStateLocked() error {
	if !m.started || m.closing || m.preparing || m.prepared || m.err != nil || m.session.Identity.CharacterGUID == 0 {
		return status.Error(codes.FailedPrecondition, "live owned session catalog unavailable")
	}
	for _, inst := range m.instances {
		if !m.invocationAllowed(inst, true) {
			return status.Error(codes.FailedPrecondition, "module invocation unavailable in current session state")
		}
	}
	// The session identity is available only after the directory is published.
	if m.dir == "" {
		return status.Error(codes.FailedPrecondition, "live owned session catalog unavailable")
	}
	return nil
}

func (m *Manager) observedSession() (SessionCatalog, PolicyObserver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.observedSessionStateLocked(); err != nil {
		return SessionCatalog{}, nil, err
	}
	return SessionCatalog{SessionID: filepath.Base(m.dir), CharacterGUID: strconv.FormatUint(m.session.Identity.CharacterGUID, 10), Catalog: m.registry.Catalog(), HostMethods: hostMethods(m.selfRelog != nil), SelectedCommandScopeSupported: m.session.SelectedCommandScopeSupported && m.session.SendScopedPacket != nil, SelfRelogSupported: m.selfRelog != nil}, m.policyObserver, nil
}

// observedSessionIdentity runs exactly the same live-session checks as
// observedSession and returns the session identity and policy observer, WITHOUT
// rebuilding the module catalog or host-method schemas. The catalog is static
// after startup, so rebuilding it only to read SessionID/CharacterGUID is pure
// waste on hot paths (decorateGearState runs it after every GetState). Use this
// only for callers that read SessionID and CharacterGUID or forward the
// observer; the Catalog, HostMethods and SelectedCommandScopeSupported fields of
// the returned SessionCatalog are empty. Callers that serialize or project the
// catalog (session.describe, session.attach, policy feed setup) must keep using
// observedSession.
func (m *Manager) observedSessionIdentity() (SessionCatalog, PolicyObserver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.observedSessionStateLocked(); err != nil {
		return SessionCatalog{}, nil, err
	}
	return SessionCatalog{SessionID: filepath.Base(m.dir), CharacterGUID: strconv.FormatUint(m.session.Identity.CharacterGUID, 10)}, m.policyObserver, nil
}
