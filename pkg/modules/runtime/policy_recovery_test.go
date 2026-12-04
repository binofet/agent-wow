package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func recoveryRuntimeSource(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "behaviors", "death-recovery.lua"))
	if err != nil {
		t.Fatal(err)
	}
	return "local r=(function()\n" + string(source) + "\nend)();local obs,seq\nreturn {on_event=function(e)r.on_event(e);if e.kind=='encounter_observation' then obs=e.value;seq=e.sequence end return true end,decide=function(f)return r.decide(f,obs,seq)end,export_state=r.export_state,import_state=r.import_state}"
}
func TestPolicyDeathRecoveryRealNativePacketsReloadAndUnknownCustody(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	cb.world.Self.Alive = false
	cb.world.Self.Health = 0
	if _, err := native.Recovery(context.Background(), &actionsv1.ToggleRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	source := recoveryRuntimeSource(t)
	policy, err := m.StartPolicy(context.Background(), withClassModules(source))
	if err != nil {
		t.Fatal(err)
	}
	defer policy.close()
	step := func() (*behavior.ActionReceipt, map[string]any) {
		t.Helper()
		view, err := m.readPolicyObservation(context.Background(), friendlyEncounterSession, encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		seq, err := policy.Enqueue(behavior.Event{Kind: "encounter_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		out, receipt, err := policy.Step(context.Background(), map[string]any{"observationSequence": strconv.FormatUint(seq, 10)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return receipt, out
	}
	receipt, out := step()
	if receipt == nil || receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["transport_written"] != true || receipt.Payload["effect_observed"] != false || len(cb.writes) != 1 || cb.writes[0].Opcode != opcode.CMSGRepopRequest || len(cb.writes[0].Payload) != 1 || cb.writes[0].Payload[0] != 0 {
		t.Fatal(out, receipt, cb.writes)
	}
	if receipt, _ := step(); receipt != nil || policy.vm.Status().Pending != 0 {
		t.Fatal("release blocked unrelated global actions", policy.vm.Status())
	}
	if _, err := policy.vm.Reload(context.Background(), withClassModules(source+"\n-- same body edit"), policy.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if receipt, _ := step(); receipt != nil || len(cb.writes) != 1 {
		t.Fatal("release replayed through reload", receipt, cb.writes)
	}
	cb.world.Self.Health = 1
	cb.world.Self.PlayerFlags = 0x10
	cb.world.Self.PositionRevision++
	// Actual callback entered but its outcome is unknown. The native per-death
	// query reservation survives while the global Lua spell ledger stays clear.
	send := m.session.SendPacket
	m.session.SendPacket = func(ctx context.Context, code uint32, p []byte) error {
		send(ctx, code, p)
		return errors.New("unknown socket result")
	}
	receipt, out = step()
	if receipt == nil || receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["phase"] != "transport_unconfirmed_no_retry" || len(cb.writes) != 2 || cb.writes[1].Opcode != opcode.MSGCorpseQuery || len(cb.writes[1].Payload) != 0 {
		t.Fatal(out, receipt, cb.writes, policy.vm.Status())
	}
	if _, err := policy.vm.Reload(context.Background(), withClassModules(source+"\n-- unknown query retained"), policy.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if receipt, _ := step(); receipt != nil || len(cb.writes) != 2 || policy.vm.Status().Pending != 0 {
		t.Fatal("unknown corpse query replayed", receipt, cb.writes)
	}
	state, _ := native.Status(context.Background(), &emptypb.Empty{})
	if state.Recovery == nil || !state.Recovery.CorpseQueryPending || state.Recovery.CorpseQueryKnown {
		t.Fatal("write invented corpse result", state)
	}
	cb.world.Self.Alive = true
	cb.world.Self.Health = 100
	cb.world.Self.PlayerFlags = 0
	step()
	m.session.SendPacket = send
	cb.world.Self.Alive = false
	cb.world.Self.Health = 0
	receipt, _ = step()
	if receipt == nil || len(cb.writes) != 3 || cb.writes[2].Opcode != opcode.CMSGRepopRequest {
		t.Fatal("new actual death remained bound to old query", receipt, cb.writes)
	}
}
func TestPolicyDeathRecoveryPacketFenceAndEpochValidation(t *testing.T) {
	for _, query := range []bool{false, true} {
		op := &policySpell{recovery: &policyRecovery{self: 22, epoch: 1, query: query}}
		code, body := uint32(opcode.CMSGRepopRequest), []byte{0}
		if query {
			code, body = opcode.MSGCorpseQuery, nil
		}
		if !op.matchesActionPacket(code, body) || op.matchesActionPacket(code, append(body, 1)) || op.matchesActionPacket(opcode.CMSGReclaimCorpse, body) {
			t.Fatal("death action packet fence lost", query)
		}
	}
	m, _, _ := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), withClassModules(`return {decide=function()return {}end,on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	for _, action := range []map[string]any{{"sessionId": "foreign", "selfGuid": "22", "deathEpoch": "1"}, {"sessionId": friendlyEncounterSession, "selfGuid": "23", "deathEpoch": "1"}, {"sessionId": friendlyEncounterSession, "selfGuid": "22", "deathEpoch": "01"}} {
		if _, err := p.resolveDeathAction(action, "release_spirit"); err == nil {
			t.Fatal("foreign/noncanonical action admitted", action)
		}
	}
}

func TestPolicyDeathRecoveryDefiniteCoreRefusalAllowsSameDeathFreshRetry(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	cb.world.Self.Alive = false
	cb.world.Self.Health = 0
	if _, err := native.Recovery(context.Background(), &actionsv1.ToggleRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	policy, err := m.StartPolicy(context.Background(), withClassModules(recoveryRuntimeSource(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer policy.close()
	step := func() *behavior.ActionReceipt {
		t.Helper()
		view, err := m.readPolicyObservation(context.Background(), friendlyEncounterSession, encounterObservationMethod)
		if err != nil {
			t.Fatal(err)
		}
		seq, err := policy.Enqueue(behavior.Event{Kind: "encounter_observation", Value: view})
		if err != nil {
			t.Fatal(err)
		}
		_, r, err := policy.Step(context.Background(), map[string]any{"observationSequence": strconv.FormatUint(seq, 10)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, query := range []bool{false, true} {
		if query {
			cb.world.Self.Health = 1
			cb.world.Self.PlayerFlags = 0x10
			cb.world.Self.PositionRevision++
		}
		cb.reject = true
		r := step()
		state, err := native.Status(context.Background(), &emptypb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		if r == nil || r.Outcome != behavior.ActionNotDispatched || state.Recovery.ReleaseAttempted && !query || state.Recovery.CorpseQueryPending || state.LastTransportFailure == nil || state.LastTransportFailure.OutcomeUnknown {
			t.Fatal("definite core no-write poisoned the death", query, r, state)
		}
		before := len(cb.writes)
		cb.reject = false
		r = step()
		want := uint32(opcode.CMSGRepopRequest)
		if query {
			want = opcode.MSGCorpseQuery
		}
		if r == nil || r.Outcome != behavior.ActionSettledUnverified || len(cb.writes) != before+1 || cb.writes[before].Opcode != want {
			t.Fatal("same death fresh retry not dispatched", query, r, cb.writes)
		}
	}
}

func TestPolicyGhostRecoveryRealReclaimAndUnknownOutcomeWaitForActualLife(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(strconv.FormatBool(unknown), func(t *testing.T) {
			m, native, cb := friendlyEncounterManager(t)
			self := cb.world.Self
			self.Alive = false
			self.Health = 1
			self.PlayerFlags = 0x10
			self.PositionRevision = 2
			self.MovementFlags = 0x10000000
			self.SpeedsKnown = true
			self.RunSpeed = 8.75
			corpse := uint64(0xf101000000000001)
			cb.world.OwnCorpse = &worldv1.CorpseState{Guid: corpse, OwnerGuid: self.Guid, Present: true, MapKnown: true, PositionKnown: true, PositionRevision: 1, X: 10, FlagsKnown: true}
			source := recoveryRuntimeSource(t)
			p, err := m.StartPolicy(context.Background(), withClassModules(source))
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			step := func() *behavior.ActionReceipt {
				t.Helper()
				view, err := m.readPolicyObservation(context.Background(), friendlyEncounterSession, encounterObservationMethod)
				if err != nil {
					t.Fatal(err)
				}
				seq, err := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: view})
				if err != nil {
					t.Fatal(err)
				}
				_, r, err := p.Step(context.Background(), map[string]any{"observationSequence": strconv.FormatUint(seq, 10)}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			r := step()
			if r == nil || len(cb.writes) != 1 || cb.writes[0].Opcode != opcode.MSGCorpseQuery {
				t.Fatal("default Lua did not query released ghost", r, cb.writes)
			}
			payload := binary.LittleEndian.AppendUint32([]byte{1}, 0)
			for _, v := range []float32{10, 0, 0} {
				payload = binary.LittleEndian.AppendUint32(payload, math.Float32bits(v))
			}
			payload = append(payload, make([]byte, 8)...)
			if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGCorpseQuery, Payload: payload}); err != nil {
				t.Fatal(err)
			}
			native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCorpseReclaimDelay, Payload: make([]byte, 4)})
			send := m.session.SendPacket
			if unknown {
				m.session.SendPacket = func(ctx context.Context, code uint32, payload []byte) error {
					err := send(ctx, code, payload)
					if code == opcode.CMSGReclaimCorpse {
						return errors.New("actual reclaim write result unknown")
					}
					return err
				}
			}
			r = step()
			if r == nil || r.Outcome != behavior.ActionSettledUnverified || len(cb.writes) != 2 || cb.writes[1].Opcode != opcode.CMSGReclaimCorpse || len(cb.writes[1].Payload) != 8 || binary.LittleEndian.Uint64(cb.writes[1].Payload) != corpse || r.Payload["effect_observed"] != false {
				t.Fatal("exact typed reclaim did not reach real native wire", r, cb.writes)
			}
			if _, err = p.vm.Reload(context.Background(), withClassModules(source+"\n-- same-session death tuning"), p.vm.Status().Revision); err != nil {
				t.Fatal(err)
			}
			if r = step(); r != nil || len(cb.writes) != 2 || p.vm.Status().Pending != 0 {
				t.Fatal("unconfirmed reclaim replayed or globally blocked", r, p.vm.Status(), cb.writes)
			}
			state, _ := native.Status(context.Background(), &emptypb.Empty{})
			if state.Recovery.AliveObserved || !state.Recovery.ReclaimAttempted || state.Recovery.ReclaimWritten == unknown {
				t.Fatal("transport invented resurrection or lost uncertainty", state)
			}
			self.Alive = true
			self.Health = 100
			self.PlayerFlags = 0
			self.MovementFlags = 0
			self.PositionRevision++
			step()
			state, _ = native.Status(context.Background(), &emptypb.Empty{})
			if !state.Recovery.AliveObserved {
				t.Fatal("actual life not observed", state)
			}
		})
	}
}

func TestPolicyGhostApproachAndStopRouteToActualNativeDescriptor(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	self := cb.world.Self
	self.Alive = false
	self.Health = 1
	self.PlayerFlags = 0x10
	self.PositionRevision = 2
	self.MovementFlags = 0x10000000
	self.SpeedsKnown = true
	self.RunSpeed = 8.75
	p, err := m.StartPolicy(context.Background(), withClassModules(recoveryRuntimeSource(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	step := func() *behavior.ActionReceipt {
		t.Helper()
		v, e := m.readPolicyObservation(context.Background(), friendlyEncounterSession, encounterObservationMethod)
		if e != nil {
			t.Fatal(e)
		}
		seq, e := p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: v})
		if e != nil {
			t.Fatal(e)
		}
		_, r, e := p.Step(context.Background(), map[string]any{"observationSequence": strconv.FormatUint(seq, 10)}, nil)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	if r := step(); r == nil || len(cb.writes) != 1 || cb.writes[0].Opcode != opcode.MSGCorpseQuery {
		t.Fatal(r, cb.writes)
	}
	payload := binary.LittleEndian.AppendUint32([]byte{1}, 0)
	for _, v := range []float32{10, 0, 0} {
		payload = binary.LittleEndian.AppendUint32(payload, math.Float32bits(v))
	}
	payload = append(payload, make([]byte, 8)...)
	if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGCorpseQuery, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	action := func(capability string) string {
		return `return {on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end,decide=function(f)return {action={capability="` + capability + `",sessionId=f.session_id,selfGuid="22",deathEpoch="1",expectedPositionRevision="2",corpseQueryRevision="1",rangeYards=5}}end}`
	}
	if _, err = p.Reload(context.Background(), withClassModules(action("approach_corpse")), p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	r := step()
	// No private client assets are used. A real native geometry precondition is
	// the expected result, and is distinct from a missing/unimplemented RPC.
	if r == nil || r.Outcome != behavior.ActionNotDispatched || r.Payload["grpc_status"] != "FailedPrecondition" || r.Payload["grpc_message"] != "verified corpse route unavailable" || len(cb.writes) != 1 {
		t.Fatal("approach alias/descriptor did not reach native executor", r, cb.writes)
	}
	if _, err = p.Reload(context.Background(), withClassModules(action("stop_corpse")), p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	r = step()
	if r == nil || r.Outcome != behavior.ActionSettledUnverified || r.Payload["native_phase"] != "stopped" || r.Payload["effect_observed"] != false || len(cb.writes) != 1 {
		t.Fatal("stop mode did not route through exact native method", r, cb.writes)
	}
}

func TestPolicyDeathDungeonEntryUsesExistingTypedRouteAndExactPacketFence(t *testing.T) {
	m, _, cb := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), withClassModules(`return {decide=function()return {}end,on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	action := map[string]any{"sessionId": friendlyEncounterSession, "selfGuid": "22", "deathEpoch": "1", "expectedPositionRevision": "1", "corpseQueryRevision": "1", "rangeYards": .25, "triggerId": float64(123)}
	d, err := p.resolveDeathAction(action, "enter_corpse_instance")
	if err != nil || d.Send == nil {
		t.Fatal(d, err)
	}
	d.Send(context.Background()) // The actual live-body native guard refuses this synthetic living actor.
	if len(cb.writes) != 0 {
		t.Fatal("typed resolution bypassed native ghost guard", cb.writes)
	}
	delete(action, "triggerId")
	if _, err = p.resolveDeathAction(action, "enter_corpse_instance"); err == nil {
		t.Fatal("missing entrance accepted")
	}
	op := &policySpell{capability: "enter_corpse_instance", recovery: &policyRecovery{self: 22, epoch: 1, trigger: 123}, movement: &policyMovement{self: 22}}
	if !op.matchesActionPacket(opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 123)) || op.matchesActionPacket(opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 124)) || op.matchesActionPacket(opcode.CMSGReclaimCorpse, make([]byte, 8)) {
		t.Fatal("exact dungeon trigger fence lost")
	}
}

func corpseEntryPolicyAction() map[string]any {
	return map[string]any{"capability": "enter_corpse_instance", "sessionId": friendlyEncounterSession, "selfGuid": "22", "deathEpoch": "1", "expectedPositionRevision": "7", "corpseQueryRevision": "1", "rangeYards": .25, "triggerId": float64(123)}
}
func TestPolicyDeathDungeonEntryRealManagerScopedStopTriggerAndDistinctReceipt(t *testing.T) {
	x := newInstanceEntryFixture(t)
	var token string
	x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
		q := &actionsv1.CorpseApproachRequest{}
		raw, marshalErr := proto.Marshal(request)
		decodeErr := proto.Unmarshal(raw, q)
		if marshalErr != nil || decodeErr != nil || request.ProtoReflect().Descriptor().FullName() != q.ProtoReflect().Descriptor().FullName() || method != actionsv1.BuddyActions_ApproachCorpse_FullMethodName || !q.EnterInstance || q.TriggerId != 123 || q.DeathEpoch != 1 || q.CorpseQueryRevision != 1 {
			t.Fatal("wrong typed native request", method, request)
		}
		incoming := instanceEntryIncoming(ctx)
		token, _ = modcb.IncomingPolicySpell(incoming)
		writer := x.m.moduleScopedPacketWriter(friendlyEncounterSession, actionsModule)
		if err := writer(incoming, opcode.MSGMoveStop, policyMovementPacket(22), instanceEntryScope()); err != nil {
			t.Fatal("real Manager rejected scoped recovery STOP", err)
		}
		if err := writer(incoming, opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 123), instanceEntryScope()); err != nil {
			t.Fatal("real Manager rejected scoped recovery trigger", err)
		}
		if err := writer(incoming, opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 123), instanceEntryScope()); !modcb.PacketWasNotDispatched(err) {
			t.Fatal("duplicate scoped trigger admitted", err)
		}
		for _, code := range []uint32{opcode.MSGMoveStop, opcode.CMSGAreatrigger} {
			body := policyMovementPacket(22)
			if code == opcode.CMSGAreatrigger {
				body = binary.LittleEndian.AppendUint32(nil, 123)
			}
			if err := x.m.modulePacketWriter(friendlyEncounterSession, actionsModule)(incoming, code, body); !modcb.PacketWasNotDispatched(err) {
				t.Fatal("unscoped recovery callback admitted", err)
			}
		}
		proto.Merge(result, &actionsv1.State{Recovery: &actionsv1.RecoveryState{Phase: "corpse_entry_requested", CorpseEntryAttempted: true, CorpseEntryWritten: true}})
		return nil
	}
	receipt := x.step(t, corpseEntryPolicyAction())
	if receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["capability"] != "enter_corpse_instance" || receipt.Payload["native_phase"] != "corpse_entry_requested" || receipt.Payload["effect_observed"] != false || len(x.callback.writes) != 2 || x.callback.writes[0].Opcode != opcode.MSGMoveStop || x.callback.writes[1].Opcode != opcode.CMSGAreatrigger {
		t.Fatal("wrong real transport or recovery receipt", receipt, x.callback.writes)
	}
	if err := x.m.writePolicyInstanceEntryScoped(context.Background(), token, friendlyEncounterSession, actionsModule, opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 123), instanceEntryScope()); !modcb.PacketWasNotDispatched(err) {
		t.Fatal("retired recovery dispatch wrote again", err)
	}
}
func TestPolicyDeathDungeonEntryRealManagerRejectsUnscopedWrongOrUnstopped(t *testing.T) {
	for _, mode := range []string{"no_stop", "wrong_trigger", "foreign_body", "foreign_connection", "foreign_visit", "foreign_map", "older_motion", "unscoped"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			wantWrites := 0
			x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
				incoming := instanceEntryIncoming(ctx)
				writer := x.m.moduleScopedPacketWriter(friendlyEncounterSession, actionsModule)
				scope := instanceEntryScope()
				body := binary.LittleEndian.AppendUint32(nil, 123)
				if mode != "no_stop" && mode != "unscoped" {
					if err := writer(incoming, opcode.MSGMoveStop, policyMovementPacket(22), scope); err != nil {
						t.Fatal(err)
					}
					wantWrites = 1
				}
				switch mode {
				case "wrong_trigger":
					body = binary.LittleEndian.AppendUint32(nil, 124)
				case "foreign_body":
					scope.SelfGuid = 23
				case "foreign_connection":
					scope.ConnectionId = "other"
				case "foreign_visit":
					scope.VisitRevision++
				case "foreign_map":
					scope.MapId++
				case "older_motion":
					scope.MotionRevision--
				}
				var err error
				if mode == "unscoped" {
					err = x.m.modulePacketWriter(friendlyEncounterSession, actionsModule)(incoming, opcode.CMSGAreatrigger, body)
				} else {
					err = writer(incoming, opcode.CMSGAreatrigger, body, scope)
				}
				if !modcb.PacketWasNotDispatched(err) {
					t.Fatal("unsafe real Manager callback admitted", mode, err)
				}
				return status.Error(codes.FailedPrecondition, "synthetic native refusal after rejected callback")
			}
			x.step(t, corpseEntryPolicyAction())
			if len(x.callback.writes) != wantWrites {
				t.Fatal("rejected callback reached transport", mode, x.callback.writes)
			}
		})
	}
}

func corpseEntryLuaObservation(motionUnknown bool) map[string]any {
	return map[string]any{"sessionId": friendlyEncounterSession, "selfGuid": "22", "players": map[string]any{"22": map[string]any{"present": true, "aliveKnown": true, "alive": false, "healthKnown": true, "health": float64(1), "mapKnown": true, "mapId": float64(0), "positionKnown": true, "positionRevision": "7", "x": float64(0), "y": float64(0), "z": float64(0)}}, "navigation": map[string]any{"motionUnconfirmed": motionUnknown}, "recovery": map[string]any{"deathEpoch": "1", "ghostObserved": true, "ghostMovementSupported": true, "corpseQueryKnown": true, "corpseFound": true, "corpseMapId": float64(1), "corpseQueryRevision": "1", "corpseLocation": map[string]any{"known": true, "mapKnown": true, "mapId": float64(0)}, "corpseEntrances": []any{map[string]any{"triggerId": float64(123), "sourceMapId": float64(0), "destinationMapId": float64(1), "referenceOnly": true}}}}
}
func TestPolicyDeathDungeonEntryRealManagerLuaRetriesOnlyUnenteredTrigger(t *testing.T) {
	for _, mode := range []string{"stop_only", "trigger_not_dispatched", "trigger_unknown"} {
		t.Run(mode, func(t *testing.T) {
			x := newInstanceEntryFixture(t)
			if _, err := x.p.vm.Reload(context.Background(), withClassModules(recoveryRuntimeSource(t)), x.p.vm.Status().Revision); err != nil {
				t.Fatal(err)
			}
			entered := 0
			originalSend := x.m.session.SendScopedPacket
			x.m.session.SendScopedPacket = func(ctx context.Context, code uint32, body []byte, scope *modv1.TransportScope) error {
				if entered == 1 && code == opcode.CMSGAreatrigger {
					if mode == "trigger_not_dispatched" {
						return modcb.PacketNotDispatchedError("synthetic exact pre-write refusal")
					}
					if mode == "trigger_unknown" {
						originalSend(ctx, code, body, scope)
						return status.Error(codes.Unknown, "synthetic ambiguous trigger")
					}
				}
				return originalSend(ctx, code, body, scope)
			}
			x.handle = func(ctx context.Context, method string, request, result proto.Message) error {
				entered++
				incoming := instanceEntryIncoming(ctx)
				writer := x.m.moduleScopedPacketWriter(friendlyEncounterSession, actionsModule)
				if err := writer(incoming, opcode.MSGMoveStop, policyMovementPacket(22), instanceEntryScope()); err != nil {
					t.Fatal(err)
				}
				if entered == 1 && mode == "stop_only" {
					return status.Error(codes.FailedPrecondition, "synthetic source refetch refused before trigger")
				}
				err := writer(incoming, opcode.CMSGAreatrigger, binary.LittleEndian.AppendUint32(nil, 123), instanceEntryScope())
				if err != nil {
					return err
				}
				proto.Merge(result, &actionsv1.State{Recovery: &actionsv1.RecoveryState{Phase: "corpse_entry_requested", CorpseEntryAttempted: true, CorpseEntryWritten: true}})
				return nil
			}
			step := func(motion bool) *behavior.ActionReceipt {
				t.Helper()
				seq, err := x.p.Enqueue(behavior.Event{Kind: "encounter_observation", Value: corpseEntryLuaObservation(motion)})
				if err != nil {
					t.Fatal(err)
				}
				_, receipt, err := x.p.Step(context.Background(), map[string]any{"observationSequence": strconv.FormatUint(seq, 10)}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return receipt
			}
			first := step(false)
			if first == nil || first.Payload["entry_stop_written"] != true || first.Payload["effect_observed"] != false {
				t.Fatal("STOP outcome lost", first)
			}
			if mode == "trigger_unknown" {
				if first.Payload["entry_trigger_unknown"] != true || first.Payload["entry_trigger_not_dispatched"] != false {
					t.Fatal("uncertain trigger became no-write", first)
				}
				if next := step(false); next != nil || entered != 1 {
					t.Fatal("real Lua replayed ambiguous trigger", next, entered)
				}
			} else {
				if first.Payload["entry_trigger_not_dispatched"] != true || first.Payload["entry_trigger_written"] != false {
					t.Fatal("STOP-only became entered trigger", first)
				}
				if next := step(true); next != nil || entered != 1 {
					t.Fatal("Lua retried before motion reconciled", next, entered)
				}
				next := step(false)
				if next == nil || entered != 2 || next.Payload["entry_trigger_written"] != true {
					t.Fatal("fresh safe Lua did not retry positively unentered trigger", next, entered)
				}
			}
		})
	}
}
