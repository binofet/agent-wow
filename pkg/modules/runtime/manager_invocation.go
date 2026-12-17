package modrt

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
)

const callTimeout = 30 * time.Second

type callKind uint8

const (
	publicCall callKind = iota
	internalCall
	packetCall
	logoutCall
)

// invocationAllowed is called with mu held, both during lookup and immediately
// before forwarding. Decoding a large request must not bypass a logout gate.
func (m *Manager) invocationAllowed(inst *instance, public bool) bool {
	return !m.closing && m.err == nil && !m.prepared && !(public && m.preparing) && inst != nil && inst.healthy && !inst.prepared
}

func (m *Manager) lookup(name, alias string, public bool) (*instance, moddisc.Method, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.registry.Lookup(name)
	if !ok {
		return nil, moddisc.Method{}, status.Error(codes.NotFound, "module not found")
	}
	md, ok := d.RPC(alias)
	if !ok {
		return nil, moddisc.Method{}, status.Error(codes.NotFound, "method not found")
	}
	inst := m.instances[name]
	if !m.invocationAllowed(inst, public) {
		return nil, moddisc.Method{}, status.Error(codes.FailedPrecondition, "module invocation unavailable in current session state")
	}
	return inst, md, nil
}

func (m *Manager) InvokeJSON(ctx context.Context, full string, params json.RawMessage) (json.RawMessage, error) {
	switch full {
	case "session.describe":
		return m.describe(params)
	case "session.attach":
		return m.attach(ctx, params)
	case "session.clock":
		return m.readPolicyClock(ctx, params)
	case "session.policy_state":
		return m.readPolicyState(ctx, params)
	case "session.send_event":
		return m.sendPolicyEvent(ctx, params)
	case "session.policy_source", "session.reload_policy":
		return m.editPolicy(ctx, full, params)
	}
	return m.invokeJSON(ctx, full, params, false)
}

func (m *Manager) invokeJSON(ctx context.Context, full string, params json.RawMessage, emitDefaults bool) (json.RawMessage, error) {
	result, types, err := m.invokeMessage(ctx, full, params, emitDefaults)
	if err != nil {
		return nil, err
	}
	body, err := (protojson.MarshalOptions{Resolver: types, EmitUnpopulated: emitDefaults}).Marshal(result)
	if err != nil {
		name, alias, _ := strings.Cut(full, ".")
		return nil, &CallError{Code: -32000, Module: name, Method: alias, Err: status.Error(codes.Internal, err.Error())}
	}
	return json.RawMessage(body), nil
}

// invokeMessage is invokeJSON before the answer is written as JSON. It
// returns the module's answer and the types that resolve it.
func (m *Manager) invokeMessage(ctx context.Context, full string, params json.RawMessage, emitDefaults bool) (proto.Message, *dynamicpb.Types, error) {
	name, alias, _ := strings.Cut(full, ".")
	fault := func(code int, err error) (proto.Message, *dynamicpb.Types, error) {
		return nil, nil, &CallError{Code: code, Module: name, Method: alias, Err: err}
	}
	inst, md, err := m.lookup(name, alias, true)
	if err != nil {
		code := -32000
		if status.Code(err) == codes.NotFound {
			code = -32601
		}
		return fault(code, err)
	}
	params = bytes.TrimSpace(params)
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = []byte("{}")
	}
	if len(params) == 0 || params[0] != '{' {
		return fault(-32602, status.Error(codes.InvalidArgument, "params must be an object"))
	}
	req := newCallMessage(md.Descriptor().Input())
	if err := (protojson.UnmarshalOptions{Resolver: inst.definition.Types()}).Unmarshal(params, req); err != nil {
		return fault(-32602, status.Error(codes.InvalidArgument, err.Error()))
	}
	result := newCallMessage(md.Descriptor().Output())
	var trailers metadata.MD
	if observationRead, _ := ctx.Value(policyObservationReadKey{}).(bool); observationRead {
		// Bind the exception to this exact outer read. A nested metadata query
		// or any other method does not inherit a blanket transport exemption.
		ctx = context.WithValue(ctx, policyObservationReadKey{}, md.Path())
	}
	invokeErr := m.invoke(ctx, publicCall, "jsonrpc", name, inst, md, req, result, grpc.Trailer(&trailers))
	// Native action expiry can occur without any inbound world packet. Read
	// feeds carry the same correlated terminal receipt trailers as OnPacket.
	m.recordSpellEffect(name, trailers)
	if !emitDefaults {
		// Not the policy's own observation read: a call from another actor.
		effect := inst.definition.Manifest().ScriptAPI[alias].Effect
		m.recordHostCall(full, effect, params, invokeErr)
		// Policy-less bodies record their external reads and action calls too;
		// this is a no-op when an attached policy is recording or recording is off.
		m.recordExternalCall(full, effect, params, result, inst.definition.Types(), invokeErr)
	}
	if invokeErr != nil {
		return fault(-32000, invokeErr)
	}
	return result, inst.definition.Types(), nil
}

func (m *Manager) invokeModule(ctx context.Context, callerName string, req *modv1.InvokeModuleRequest) (*modv1.InvokeModuleResponse, error) {
	if req.GetModule() == actionsModule && req.GetMethod() == modcb.OwnedKeyGuardMethod {
		return m.invokeOwnedKeyGuard(ctx, callerName, req)
	}
	if req.GetModule() == "session" && req.GetMethod() == modcb.MovementHealthMethod {
		return m.readMovementHealth(ctx, callerName, req)
	}
	if req.GetModule() == "session" && req.GetMethod() == modcb.KnockbackReportMethod {
		return m.readKnockback(ctx, callerName, req)
	}
	if req.GetModule() == "session" && (req.GetMethod() == modcb.OwnMovementReportMethod || req.GetMethod() == modcb.BodyInputReportMethod || req.GetMethod() == modcb.SelfBodyInputReportMethod || req.GetMethod() == modcb.SettledBodyInputReportMethod) {
		return m.readOwnMovementReport(ctx, callerName, req)
	}
	if req.GetModule() == modcb.FollowPolicyModule && req.GetMethod() == modcb.FollowPolicyMethod {
		return m.readFollowDecision(ctx, callerName, req)
	}
	if req.GetModule() == modcb.StarterSpellPolicyModule && req.GetMethod() == modcb.StarterSpellPolicyMethod {
		return m.readStarterSpellDecision(ctx, callerName, req)
	}
	if req.GetModule() == modcb.DisposalPolicyModule && req.GetMethod() == modcb.DisposalPolicyMethod {
		return m.readDisposalDecision(ctx, callerName, req)
	}
	if req.GetModule() == modcb.TradeConsentPolicyModule && req.GetMethod() == modcb.TradeConsentPolicyMethod {
		return m.readTradeConsentDecision(ctx, callerName, req)
	}
	caller, ok := m.registry.Lookup(callerName)
	if !ok || !caller.Requires(req.GetModule()) {
		return nil, status.Error(codes.PermissionDenied, "target is not a directly declared dependency")
	}
	inst, md, err := m.lookup(req.GetModule(), req.GetMethod(), false)
	if err != nil {
		return nil, err
	}
	input := newCallMessage(md.Descriptor().Input())
	if req.Request == nil || !req.Request.MessageIs(input) {
		return nil, status.Error(codes.InvalidArgument, "request type does not match target method")
	}
	if err := anypb.UnmarshalTo(req.Request, input, proto.UnmarshalOptions{Resolver: inst.definition.Types()}); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if req.GetModule() == "buddy-world" && md.Path() == worldSnapshotPath && proto.Size(input) == 0 {
		m.mu.Lock()
		allowed := m.invocationAllowed(inst, false)
		m.mu.Unlock()
		if !allowed {
			return nil, status.Error(codes.FailedPrecondition, "module invocation unavailable in current session state")
		}
		return m.sharedWorldSnapshot(ctx, inst, func() (*anypb.Any, error) {
			forward := &forwardAnswer{}
			if err := m.invoke(ctx, internalCall, callerName, req.Module, inst, md, input, newCallMessage(md.Descriptor().Output()), grpc.ForceCodecV2(forward)); err != nil {
				return nil, err
			}
			if !forward.received {
				return nil, status.Error(codes.Internal, "world snapshot answer was not received")
			}
			return forward.any(anyTypeURL(md.Descriptor().Output().FullName())), nil
		})
	}
	result := newCallMessage(md.Descriptor().Output())
	var forward *forwardAnswer
	var opts []grpc.CallOption
	if !decoratesAnswer(req.GetModule(), md.Path()) {
		forward = &forwardAnswer{}
		opts = append(opts, grpc.ForceCodecV2(forward))
	}
	if err := m.invoke(ctx, internalCall, callerName, req.Module, inst, md, input, result, opts...); err != nil {
		return nil, err
	}
	if forward != nil && forward.received {
		return &modv1.InvokeModuleResponse{Result: forward.any(anyTypeURL(md.Descriptor().Output().FullName()))}, nil
	}
	packed, err := anypb.New(result)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &modv1.InvokeModuleResponse{Result: packed}, nil
}

func (m *Manager) invoke(ctx context.Context, kind callKind, caller, name string, inst *instance, md moddisc.Method, req, result proto.Message, opts ...grpc.CallOption) (err error) {
	started := time.Now()
	defer func() {
		m.logCall(caller, name, md.Path(), time.Since(started), err)
	}()
	if name == "buddy-world" && md.Path() != worldSnapshotPath {
		// Packets and calls can change what a Snapshot reports; a reply
		// fetched while one ran must not outlive it.
		defer m.worldChanged()
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	stop := context.AfterFunc(m.ctx, cancel)
	defer stop()
	m.mu.Lock()
	deadline := m.prepareDeadline
	allowed := kind != publicCall && kind != internalCall || m.invocationAllowed(inst, kind == publicCall)
	m.mu.Unlock()
	if !allowed {
		return status.Error(codes.FailedPrecondition, "module invocation unavailable in current session state")
	}
	if (kind == publicCall || kind == internalCall) && !deadline.IsZero() {
		var end context.CancelFunc
		ctx, end = context.WithDeadline(ctx, deadline)
		defer end()
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	if legacyRecoveryIntent(name, md.Path(), inst) {
		return m.queueLegacyRecoveryIntent(ctx, inst, result)
	}
	if legacyBuffEnsureRequest(name, md.Path(), inst, req) {
		return m.queueLegacyBuffEnsure(ctx, inst, result)
	}
	if name == "buddy-actions" && md.Path() == "/warcraftbuddy.actions.v1.BuddyActions/HealOnce" {
		return m.queueLegacyHeal(ctx, inst, result)
	}
	if name == "buddy-actions" && md.Path() == "/warcraftbuddy.actions.v1.BuddyActions/EngageNPC" {
		fields := req.ProtoReflect().Descriptor().Fields()
		enabled := req.ProtoReflect().Get(fields.ByName("enabled")).Bool()
		m.mu.Lock()
		attached := m.policy != nil
		m.mu.Unlock()
		if enabled || attached {
			return m.queueLegacyEngage(ctx, inst, req, result)
		}
	}
	if technique, legacy := legacyControlRequest(ctx, name, md.Path()); legacy {
		return m.queueLegacyControl(ctx, inst, req, result, technique)
	}
	if legacyResurrectionRequest(name, md.Path(), req) {
		return m.queueLegacyResurrection(ctx, inst, req, result)
	}
	if consumable, legacy := legacyConsumableRequest(name, md.Path(), req); legacy {
		return m.queueLegacyConsumable(ctx, inst, req, result, consumable)
	}
	if name == "buddy-inventory" && md.Path() == "/warcraftbuddy.inventory.v1.BuddyInventory/EquipGear" {
		var err error
		req, err = m.resolveLegacyGearComparison(ctx, inst, req)
		if err != nil {
			return err
		}
	}
	err = inst.conn.Invoke(ctx, md.Path(), req, result, opts...)
	if err == nil && decoratesAnswer(name, md.Path()) {
		m.decorateGearState(ctx, inst, result)
	}
	// Observation transport failure invalidates that domain at the pump; it
	// is not evidence that every module/body has died. Actual module health
	// and process lifecycle still own fatal-session decisions.
	observationRead, _ := ctx.Value(policyObservationReadKey{}).(string)
	if status.Code(err) == codes.Unavailable && observationRead != md.Path() {
		m.fail(name, err)
	}
	return err
}

// decoratesAnswer reports a method whose module answer the host changes after
// it arrives, so the answer must be decoded here.
func decoratesAnswer(module, path string) bool {
	return module == "buddy-inventory" && path == "/warcraftbuddy.inventory.v1.BuddyInventory/GetState"
}

// anyTypeURL is the type URL anypb.New gives a message of this type.
func anyTypeURL(name protoreflect.FullName) string {
	return "type.googleapis.com/" + string(name)
}
