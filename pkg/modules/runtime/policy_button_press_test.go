package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestLuaDistinctSpellPressAfterUnknownReachesNativeWithoutVisitOrLease(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), `return {
 on_event=function()return true end,
 decide=function(f)if f.input.press then return {action={capability="cast_spell",sessionId=f.session_id,selfGuid="22",spellId=1449}}end;return {} end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	originalSend := m.session.SendPacket
	m.session.SendPacket = func(ctx context.Context, code uint32, b []byte) error {
		if err := originalSend(ctx, code, b); err != nil {
			return err
		}
		if len(cb.writes) == 1 {
			return errors.New("first write has an unknown outcome")
		}
		return nil
	}
	_, first, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
	if err != nil || first == nil || first.Outcome != behavior.ActionUnknown {
		t.Fatal(first, err)
	}
	_, second, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
	if err != nil || second == nil || second.Outcome != behavior.ActionTransportAccepted || second.ActionID == first.ActionID || len(cb.writes) != 2 {
		t.Fatal("new press suppressed", first, second, err, cb.writes)
	}
	failure := []byte{cb.writes[1].Payload[0]}
	failure = binary.LittleEndian.AppendUint32(failure, 1449)
	failure = append(failure, 47)
	if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
		t.Fatal(err)
	}
	// The ordinary observation RPC carries the exact native rejection token.
	if _, err = m.InvokeJSON(context.Background(), "buddy-actions.encounter_observation", nil); err != nil {
		t.Fatal(err)
	}
	if err = p.vm.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, pending := p.vm.Inspect()
	if len(pending) != 1 || pending[0].ActionID != first.ActionID || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("new rejection changed earlier UNKNOWN", pending)
	}
}

func TestLocalCastExpiryRetainsTokenForLateServerReply(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		name := "written"
		if unknown {
			name = "unknown"
		}
		t.Run(name, func(t *testing.T) {
			m, native, cb := friendlyEncounterManager(t)
			p, err := m.StartPolicy(context.Background(), `return {
 on_event=function()return true end,
 decide=function(f)if f.input.press then return {action={capability="cast_spell",sessionId=f.session_id,selfGuid="22",spellId=1449}}end;return {}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			send := m.session.SendPacket
			m.session.SendPacket = func(ctx context.Context, code uint32, body []byte) error {
				if err := send(ctx, code, body); err != nil {
					return err
				}
				if unknown && len(cb.writes) == 1 {
					return errors.New("unknown first delivery")
				}
				return nil
			}
			_, first, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
			if err != nil || first == nil {
				t.Fatal(first, err)
			}
			// Exercise the real native deadline and ordinary trailer path.
			time.Sleep(3200 * time.Millisecond)
			poll := func() {
				t.Helper()
				if _, err := m.InvokeJSON(context.Background(), "buddy-actions.encounter_observation", nil); err != nil {
					t.Fatal(err)
				}
				if err := p.vm.Drain(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			poll()
			poll() // repeated UNKNOWN observations must not delete the token
			_, pending := p.vm.Inspect()
			if len(pending) != 1 || pending[0].ActionID != first.ActionID || pending[0].Outcome != behavior.ActionUnknown {
				t.Fatal("local deadline retired unanswered press", pending)
			}
			_, second, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
			if err != nil || second == nil || second.ActionID == first.ActionID || len(cb.writes) != 2 {
				t.Fatal("old UNKNOWN vetoed new press", second, err, cb.writes)
			}
			failure := binary.LittleEndian.AppendUint32([]byte{cb.writes[0].Payload[0]}, 1449)
			failure = append(failure, 47)
			if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
				t.Fatal(err)
			}
			poll()
			_, pending = p.vm.Inspect()
			if len(pending) != 1 || pending[0].ActionID != second.ActionID || len(cb.writes) != 2 {
				t.Fatal("late exact failure lost old token or changed new press", pending, cb.writes)
			}
		})
	}
}

func TestChangedCircumstancePreservesUnknownAndLateReply(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	runtimeControlBook(t, native, 59752)
	runtimeControlFear(t, native, 7399)
	cb.world.Self.UnitFlags |= 0x800000
	p, err := m.StartPolicy(context.Background(), `return {
 on_event=function()return true end,
 decide=function(f)if f.input.press then return {action={capability="fear_break",sessionId=f.session_id,selfGuid="22",targetGuid="22",spellId=59752,auraSlot=5,auraSpellId=7399,auraRevision="1"}}end;return {}end,
 export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	send := m.session.SendPacket
	m.session.SendPacket = func(ctx context.Context, code uint32, body []byte) error {
		if err := send(ctx, code, body); err != nil {
			return err
		}
		if len(cb.writes) == 1 {
			return errors.New("unknown first delivery")
		}
		return nil
	}
	_, first, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
	if err != nil || first == nil || first.Outcome != behavior.ActionUnknown {
		t.Fatal(first, err)
	}
	// A natural/foreign removal is not a result of our unanswered press.
	runtimeControlFear(t, native, 0)
	cb.world.Self.UnitFlags &^= 0x800000
	poll := func() {
		t.Helper()
		if _, err := m.InvokeJSON(context.Background(), "buddy-actions.encounter_observation", nil); err != nil {
			t.Fatal(err)
		}
		if err := p.vm.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	poll()
	_, pending := p.vm.Inspect()
	if len(pending) != 1 || pending[0].ActionID != first.ActionID || pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("changed circumstance retired unanswered press", pending)
	}
	_, second, err := p.Step(context.Background(), map[string]any{"press": true}, nil)
	if err != nil || second == nil || len(cb.writes) != 2 {
		t.Fatal("old UNKNOWN vetoed distinct new press", second, err, cb.writes)
	}
	failure := binary.LittleEndian.AppendUint32([]byte{cb.writes[0].Payload[0]}, 59752)
	failure = append(failure, 9)
	if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: failure}); err != nil {
		t.Fatal(err)
	}
	poll()
	_, pending = p.vm.Inspect()
	if len(pending) != 1 || pending[0].ActionID != second.ActionID {
		t.Fatal("late exact failure could not join original press", pending)
	}
}

func TestEncounterDefendsWithEarlierUnknownSpell(t *testing.T) {
	for _, mode := range []string{"approach", "heal"} {
		t.Run(mode, func(t *testing.T) {
			m, native, cb := friendlyEncounterManager(t)
			runtimeControlBook(t, native, 59752, fixtureSmite, policyLesserHeal)
			cb.party = &partyv1.StateResponse{SessionId: friendlyEncounterSession, Group: &partyv1.Group{
				Known: true, InGroup: true, GroupGuid: 77, LeaderGuid: friendlyEncounterSelf,
				Members: []*partyv1.Member{{Guid: friendlyEncounterSelf, Online: true, Self: true}},
			}}
			p, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			mountEncounterStep(t, m, p)
			mountEncounterStep(t, m, p)
			runtimeControlFear(t, native, 7399)
			cb.world.Self.UnitFlags |= 0x800000
			send := m.session.SendPacket
			m.session.SendPacket = func(ctx context.Context, code uint32, body []byte) error {
				if err := send(ctx, code, body); err != nil {
					return err
				}
				if len(cb.writes) == 1 {
					return errors.New("unconfirmed fear-break delivery")
				}
				return nil
			}
			first, out := mountEncounterStep(t, m, p)
			if first == nil || first.Outcome != behavior.ActionUnknown || first.Payload["capability"] != "cast_spell" || first.Payload["spell_id"] != uint32(59752) {
				t.Fatal("canonical Lua did not enter the original press", first, out)
			}
			// A later threat needs defense even though the old press remains unanswered.
			runtimeControlFear(t, native, 0)
			cb.world.Self.UnitFlags &^= 0x800000
			cb.world.Self.UnitFlags |= 0x80000
			enemy := &worldv1.CreatureState{Guid: policyWolfGUID, Entry: 555, Present: true, MapKnown: true,
				PositionKnown: true, PositionRevision: 1, X: 45, AliveKnown: true, Alive: true,
				HealthKnown: true, Health: 100, MaxHealth: 100, UnitFlagsKnown: true, DynamicFlagsKnown: true,
				AttackVictimKnown: true, AttackVictimGuid: friendlyEncounterSelf, TargetKnown: true, TargetGuid: friendlyEncounterSelf}
			cb.world.NearbyCreatures, cb.world.RequestedCreature = []*worldv1.CreatureState{enemy}, enemy
			if mode == "heal" {
				cb.world.Self.Health = 30
			}
			second, next := mountEncounterStep(t, m, p)
			action, _ := next["action"].(map[string]any)
			if mode == "approach" && (action["capability"] != "approach_target" || action["targetGuid"] != strconv.FormatUint(policyWolfGUID, 10)) || mode == "heal" && (action["capability"] != "heal" || second == nil || second.ActionID == first.ActionID || len(cb.writes) != 2 || binary.LittleEndian.Uint32(cb.writes[1].Payload[1:]) != policyLesserHeal) {
				t.Fatal("old spell UNKNOWN blocked new defense", second, next)
			}
			_, pending := p.vm.Inspect()
			for _, row := range pending {
				if row.ActionID == first.ActionID && row.Outcome == behavior.ActionUnknown {
					return
				}
			}
			t.Fatal("defense erased the original UNKNOWN", pending)
		})
	}
}

func TestRangedMovementCustodyDoesNotEraseSelectedSpell(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "behaviors", "encounter-commands.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local commands=(function()\n" + string(raw) + `
end)(); return {
 on_event=function()return true end,export_state=function()return {version=1,data={}}end,import_state=function()return true end,
 decide=function(f)
  assert(commands.import_state({version=1,data={requests={},rangedHold=f.input.hold}}))
  local out={action=f.input.action,followFormation={position={x=1,y=0,z=0}},portalCatchup={}}
  commands.ranged_filter(f.input.obs,f,"1",out,f.input.row,{},nil,nil,nil)
  return {out=out,held=commands.export_state()}
 end}`
	for _, stance := range []string{"ended", "active"} {
		for _, capability := range []string{"heal", "offense", "cast_spell"} {
			t.Run(stance+"/"+capability, func(t *testing.T) {
				vm, err := behavior.NewSession(context.Background(), "point-actor-4", withClassModules(source))
				if err != nil {
					t.Fatal(err)
				}
				defer vm.Close()
				obs := pointActorObservation("4")
				obs["navigation"].(map[string]any)["motionUnconfirmed"] = true
				hold := map[string]any{"owner": "ranged:original", "sessionId": "point-actor-4", "selfGuid": "4", "visitId": "1", "mapId": 349, "uncertain": true, "untilUnixMs": time.Now().UnixMilli() + 10000}
				action := map[string]any{"capability": capability, "sessionId": "point-actor-4", "selfGuid": "4", "targetGuid": "4", "spellId": float64(2050)}
				input := map[string]any{"obs": obs, "hold": hold, "action": action}
				if stance == "active" {
					input["row"] = map[string]any{"id": "original", "origin": "learned_prior", "creatureEntry": float64(11459), "minRangeYards": float64(14), "maxRangeYards": float64(36), "clearanceYards": float64(2)}
				}
				decision, err := vm.Decide(context.Background(), input)
				if err != nil {
					t.Fatal(err)
				}
				out := decision.Output["out"].(map[string]any)
				got, _ := out["action"].(map[string]any)
				if got["capability"] != capability || got["targetGuid"] != "4" || out["followFormation"] != nil || out["portalCatchup"] != nil {
					t.Fatal("movement uncertainty erased a selected press or started movement", decision.Output)
				}
				retained := decision.Output["held"].(map[string]any)["data"].(map[string]any)["rangedHold"].(map[string]any)
				if retained["uncertain"] != true || retained["owner"] != hold["owner"] {
					t.Fatal("press retired uncertain movement ownership", retained)
				}
			})
		}
	}
}

func TestUnverifiedCircumstancesRequireActualSpellOutcome(t *testing.T) {
	for _, phase := range []string{"outcome_unconfirmed_no_retry", "target_lost_outcome_unconfirmed", "map_changed_outcome_unconfirmed", "world_transfer_outcome_unconfirmed", "observed_alive_without_cast_confirmation", "observed_control_clear_effect_unverified"} {
		op := &actionsv1.SpellOperation{Phase: phase, TransportWritten: true}
		if spellEffectOutcome(op) != behavior.ActionUnknown {
			t.Fatal("circumstance became a spell result", phase)
		}
		op.ServerCastGo = true
		if spellEffectOutcome(op) != behavior.ActionSettledUnverified {
			t.Fatal("actual execution was lost", phase)
		}
		op.ServerCastGo = false
		op.ServerFailureKnown = true
		if spellEffectOutcome(op) != behavior.ActionFailed {
			t.Fatal("actual server rejection was lost", phase)
		}
	}
}

func TestUnknownDismountIsNotSettledByChangedMountState(t *testing.T) {
	op := &policySpell{capability: "dismount_ground", spell: 23238, dismount: &actionsv1.DismountGroundRequest{SpellId: 23238}}
	effect := &actionsv1.SpellOperation{Capability: "dismount_ground", SpellId: 23238, Phase: "observed_ground_mount_state", TransportOutcomeUnknown: true}
	body, _ := proto.Marshal(effect)
	outcome, payload, err := op.decodeEffect(body)
	if err != nil || outcome != behavior.ActionUnknown || payload["effect_observed"] != false {
		t.Fatal("mount circumstance settled unknown command", outcome, payload, err)
	}
	effect.TransportOutcomeUnknown = false
	effect.TransportWritten = true
	effect.EffectObserved = true
	body, _ = proto.Marshal(effect)
	outcome, _, err = op.decodeEffect(body)
	if err != nil || outcome != behavior.ActionConfirmed {
		t.Fatal("actual attributed effect lost", outcome, err)
	}
}

func TestPolicySpellAnnotationsDoNotAuthorizePresses(t *testing.T) {
	m, _, _ := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), `return {on_event=function()return true end,decide=function()return {}end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	for _, capability := range []string{"cleanse", "interrupt", "fear_break", "cast_self", "create_item"} {
		action := map[string]any{"capability": capability, "sessionId": p.vm.Status().SessionID, "selfGuid": "22", "spellId": float64(7386)}
		if capability == "cleanse" || capability == "interrupt" {
			action["targetGuid"] = "23"
		}
		if _, err = p.resolveKnownSpell(action); err != nil {
			t.Fatal("missing non-wire observation vetoed press", capability, err)
		}
	}
	if _, err = p.resolveKnownSpell(map[string]any{"capability": "cancel_spell", "sessionId": p.vm.Status().SessionID, "selfGuid": "22", "spellId": float64(7386)}); err != nil {
		t.Fatal("cancel required an old operation", err)
	}
	if _, err = p.resolveKnownSpell(map[string]any{"capability": "cast_spell", "sessionId": p.vm.Status().SessionID, "selfGuid": "22", "spellId": float64(7386), "followMount": "unavailable"}); err != nil {
		t.Fatal("non-wire follow annotation vetoed cast", err)
	}
}

func TestPolicySpellBatchKeepsEachPressToken(t *testing.T) {
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicy(context.Background(), `return {on_event=function()return true end,decide=function()return {action={capability="cast_spell"}}end,export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	trailers := metadata.MD{}
	for i := 0; i < 2; i++ {
		d, err := p.vm.Decide(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		id, err := p.vm.ReserveButtonPress(d)
		if err != nil {
			t.Fatal(err)
		}
		token := strings.Repeat(string(rune('a'+i)), 64)
		op := &policySpell{vm: p.vm, token: token, capability: "cast_spell", spell: 7386, target: 3, attempted: true, origin: modsession.WriteOrigin{SessionID: "aw-4", Module: actionsModule, ActionID: strconv.FormatUint(id, 10)}}
		if m.policySpells.active == nil {
			m.policySpells.active = map[string]*policySpell{}
		}
		m.policySpells.active[token] = op
		if err = p.recordSpellTransport(op, &behavior.ActionReceipt{SessionID: "aw-4", ActionID: id, Outcome: behavior.ActionTransportAccepted}); err != nil {
			t.Fatal(err)
		}
		body, _ := proto.Marshal(&actionsv1.SpellOperation{Capability: "cast_spell", SpellId: 7386, TargetGuid: 3, Phase: "server_rejected_no_replay", ServerFailureKnown: true, ServerFailure: 47})
		trailers.Append("agentwow-policy-spell", token)
		trailers.Append("agentwow-policy-spell-receipt-bin", string(body))
	}
	if len(modcb.PolicySpellEffects(trailers)) != 2 {
		t.Fatal("bad fixture")
	}
	m.recordSpellEffect(actionsModule, trailers)
	if err = p.vm.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.vm.Status().Pending != 0 {
		t.Fatal("batch lost an operation result", p.vm.Status())
	}
}

func TestPolicySpellEffectRetainsExactFailureFacts(t *testing.T) {
	op := &policySpell{capability: "cast_spell", spell: 7386, target: 3}
	body, _ := proto.Marshal(&actionsv1.SpellOperation{Capability: "cast_spell", SpellId: 7386, TargetGuid: 3, Phase: "server_rejected_no_replay", ServerFailureKnown: true, ServerFailure: 47, CastCountKnown: true, CastCount: 2, OperationRevision: 1234, TransportOutcomeUnknown: true})
	outcome, payload, err := op.decodeEffect(body)
	if err != nil || outcome != behavior.ActionFailed || payload["server_failure_known"] != true || payload["server_failure"] != uint32(47) || payload["cast_count"] != uint32(2) || payload["operation_revision"] != "1234" || payload["transport_outcome_unknown"] != true {
		t.Fatal("native failure detail lost", outcome, payload, err)
	}
}

func TestTypedBuffTokenWaitsForActualAuraThroughNormalTrailers(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), `local issued=false;return {
 on_event=function()return true end,
 decide=function(f)if issued then return {}end;issued=true;return {action={capability="buff",sessionId=f.session_id,selfGuid="22",targetGuid="22",spellId=1243}}end,
 export_state=function()return {version=1,data={issued=issued}}end,import_state=function(c)issued=c.data.issued;return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	_, r, err := p.Step(context.Background(), nil, nil)
	if err != nil || r == nil || r.Outcome != behavior.ActionTransportAccepted || len(cb.writes) != 1 {
		t.Fatal(r, err, cb.writes)
	}
	goPacket := append(spellFixturePackedGUID(22), spellFixturePackedGUID(22)...)
	goPacket = append(goPacket, cb.writes[0].Payload[0])
	goPacket = binary.LittleEndian.AppendUint32(goPacket, 1243)
	goPacket = binary.LittleEndian.AppendUint32(goPacket, 0)
	goPacket = binary.LittleEndian.AppendUint32(goPacket, 0)
	goPacket = append(goPacket, 1)
	goPacket = binary.LittleEndian.AppendUint64(goPacket, 22)
	goPacket = append(goPacket, 0)
	goPacket = binary.LittleEndian.AppendUint32(goPacket, 2)
	goPacket = append(goPacket, spellFixturePackedGUID(22)...)
	if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goPacket}); err != nil {
		t.Fatal(err)
	}
	poll := func() {
		t.Helper()
		if _, err := m.InvokeJSON(context.Background(), "buddy-actions.encounter_observation", nil); err != nil {
			t.Fatal(err)
		}
		if err := p.vm.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	if p.vm.Status().Pending != 1 {
		t.Fatal("GO discarded the token before aura proof", p.vm.Status())
	}
	aura := append(spellFixturePackedGUID(22), 8)
	aura = binary.LittleEndian.AppendUint32(aura, 1243)
	aura = append(aura, 0x19, 30, 1)
	if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: aura}); err != nil {
		t.Fatal(err)
	}
	poll()
	if p.vm.Status().Pending != 0 || len(cb.writes) != 1 {
		t.Fatal("actual aura result lost or cast replayed", p.vm.Status(), cb.writes)
	}
}

func TestPolicyCreatedItemConsumesOnlyMatchingProvenCast(t *testing.T) {
	ctx := context.Background()
	m := catalogManager(t, 4, "aw-4")
	p, err := m.StartPolicy(ctx, `local confirmed=0
	return {on_event=function(e)
		if e.receipt and e.receipt.outcome=="confirmed" then
			local a=e.receipt.payload
			assert(a.phase=="confirmed_item" and a.capability=="create_item" and a.spell_id==10140)
			assert(a.target_guid=="4" and a.server_cast_go and a.effect_observed and not a.correlation_ambiguous)
			confirmed=confirmed+1
		end
        return true
	end,decide=function()return {action={capability="create_item",spellId=10140,targetGuid="4"},confirmed=confirmed}end,
	export_state=function()return {version=1,data={}}end,import_state=function()return true end}`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	m.policySpells.active = map[string]*policySpell{}
	reserve := func(token string, outcome behavior.ActionOutcome) uint64 {
		t.Helper()
		d, err := p.vm.Decide(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		id, err := p.vm.ReserveButtonPress(d)
		if err != nil {
			t.Fatal(err)
		}
		op := &policySpell{vm: p.vm, token: token, capability: "create_item", spell: 10140, target: 4, attempted: true,
			origin: modsession.WriteOrigin{SessionID: "aw-4", Module: actionsModule, ActionID: strconv.FormatUint(id, 10)}}
		m.policySpells.active[token] = op
		if err = p.recordSpellTransport(op, &behavior.ActionReceipt{SessionID: "aw-4", ActionID: id, Outcome: outcome}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old := reserve(strings.Repeat("a", 64), behavior.ActionUnknown)
	token := strings.Repeat("b", 64)
	current := reserve(token, behavior.ActionTransportAccepted)
	native := &actionsv1.SpellOperation{Capability: "create_item", SpellId: 10140, TargetGuid: 4, Phase: "confirmed_item",
		TransportWritten: true, ServerCastStart: true, ServerCastGo: true, EffectObserved: true, CastCount: 1, CastCountKnown: true,
		CreatedItemEntry: 8079, CreatedItemCount: 12, ItemPushObserved: true, InventoryConfirmed: true, BaselineInventoryRevision: 1, ObservedInventoryRevision: 2}
	deliver := func(token string, op *actionsv1.SpellOperation) {
		t.Helper()
		body, err := proto.Marshal(op)
		if err != nil {
			t.Fatal(err)
		}
		m.recordSpellEffect(actionsModule, metadata.Pairs("agentwow-policy-spell", token, "agentwow-policy-spell-receipt-bin", string(body)))
		if err = p.vm.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	deliver(strings.Repeat("c", 64), native)
	for _, alter := range []func(*actionsv1.SpellOperation){
		func(o *actionsv1.SpellOperation) { o.TargetGuid++ },
		func(o *actionsv1.SpellOperation) { o.SpellId++ },
		func(o *actionsv1.SpellOperation) { o.Phase = "waiting_created_item" },
		func(o *actionsv1.SpellOperation) { o.ServerCastGo = false },
		func(o *actionsv1.SpellOperation) { o.EffectObserved = false },
		func(o *actionsv1.SpellOperation) { o.CorrelationAmbiguous = true },
		func(o *actionsv1.SpellOperation) { o.ItemPushObserved = false },
		func(o *actionsv1.SpellOperation) { o.InventoryConfirmed = false },
		func(o *actionsv1.SpellOperation) { o.BaselineInventoryRevision = 0 },
		func(o *actionsv1.SpellOperation) { o.ObservedInventoryRevision = o.BaselineInventoryRevision },
		func(o *actionsv1.SpellOperation) { o.CreatedItemCount = 0 },
		func(o *actionsv1.SpellOperation) { o.CreatedItemEntry = 0 },
	} {
		bad := proto.Clone(native).(*actionsv1.SpellOperation)
		alter(bad)
		deliver(token, bad)
		if got := p.vm.Outstanding(); len(got) != 2 || got[1].ActionID != current || got[1].Outcome != behavior.ActionTransportAccepted {
			t.Fatal("settled without matching item evidence", bad, got)
		}
	}
	deliver(token, native)
	deliver(token, native) // another observation poll repeats the same result
	if got := p.vm.Outstanding(); len(got) != 1 || got[0].ActionID != old || got[0].Outcome != behavior.ActionUnknown {
		t.Fatal("created item did not settle exactly its own press", got)
	}
	if d, err := p.vm.Decide(ctx, nil); err != nil || d.Output["confirmed"] != float64(1) {
		t.Fatal("expected one Lua confirmation", d.Output, err)
	}
}
