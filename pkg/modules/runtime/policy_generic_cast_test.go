package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"

	buddyactions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/spellcast"
	"google.golang.org/protobuf/types/known/emptypb"
)

func genericRuntimeSource(spell uint32, extra string) string {
	return fmt.Sprintf(`local obs; local issued=false; local selected=%d
return {on_event=function(e)if e.kind=='encounter_observation' then obs=e.value end return true end,
 decide=function(f)if issued then return {} end issued=true
 return {encounterOwnership={visitId=obs.visitId,observationSequence=f.input.observationSequence},
 action={capability='cast_spell',sessionId=f.session_id,selfGuid='22',visitId=obs.visitId,spellId=selected%s}}end,
 export_state=function()return {version=1,data={obs=obs,issued=issued,selected=selected}}end,
 import_state=function(c)obs=c.data.obs;issued=c.data.selected==selected and c.data.issued or false;return true end}`, spell, extra)
}
func runtimeGenericGo(native *buddyactions.Service, count byte, id uint32, channel bool) {
	p := append(spellFixturePackedGUID(friendlyEncounterSelf), spellFixturePackedGUID(friendlyEncounterSelf)...)
	p = append(p, count)
	p = binary.LittleEndian.AppendUint32(p, id)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = binary.LittleEndian.AppendUint32(p, 0)
	p = append(p, 0, 0)
	p = binary.LittleEndian.AppendUint32(p, 0)
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: p})
	if channel {
		start := spellFixturePackedGUID(friendlyEncounterSelf)
		start = binary.LittleEndian.AppendUint32(start, id)
		start = binary.LittleEndian.AppendUint32(start, 8000)
		native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGChannelStart, Payload: start})
		end := append(spellFixturePackedGUID(friendlyEncounterSelf), 0, 0, 0, 0)
		native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGChannelUpdate, Payload: end})
	}
}

func TestPolicyGenericSpellLearnsAndCastsGroundImplicitAndUnknownInSameBody(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	p, err := m.StartPolicy(context.Background(), genericRuntimeSource(2120, ",targets={mask=64,destination={x=1,y=2,z=3}}"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	for i, id := range []uint32{2120, 10, 1449, 4000000000} {
		extra := ""
		if i < 2 {
			extra = ",targets={mask=64,destination={x=1,y=2,z=3}}"
		}
		if i > 0 {
			if _, err = p.Reload(context.Background(), genericRuntimeSource(id, extra)+strings.Repeat(" ", i), p.vm.Status().Revision); err != nil {
				t.Fatal(err)
			}
		}
		// New IDs arrive from real module packet ingestion after the SAME VM and
		// native service are running; no catalog reload or native restart occurs.
		learned := binary.LittleEndian.AppendUint32(nil, id)
		learned = append(learned, 0, 0)
		if _, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGLearnedSpell, Payload: learned}); err != nil {
			t.Fatal(err)
		}
		r, out := controlBreakStep(t, m, p)
		if r == nil || r.Outcome != behavior.ActionTransportAccepted || r.Payload["spell_id"] != id || len(cb.writes) != i+1 {
			t.Fatal(id, r, out, cb.writes)
		}
		wantLen := 10
		if i < 2 {
			wantLen = 23
		}
		if len(cb.writes[i].Payload) != wantLen || binary.LittleEndian.Uint32(cb.writes[i].Payload[1:]) != id {
			t.Fatal(cb.writes[i])
		}
		runtimeGenericGo(native, cb.writes[i].Payload[0], id, id == 10 || id == 4000000000)
		// Existing observation/trailer stream delivers the real terminal execution
		// receipt and clears the ledger without inventing damage/channel effects.
		_, _ = native.EncounterObservation(context.Background(), &emptypb.Empty{})
		_, _ = controlBreakStep(t, m, p)
		if p.vm.Status().Pending != 0 {
			t.Fatal("cast execution did not settle", id, p.vm.Status())
		}
	}
}

func TestPolicyGenericSpellExactCallbackTargetsAndUnknownNoReplay(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	runtimeControlBook(t, native, 1449)
	p, err := m.StartPolicy(context.Background(), genericRuntimeSource(1449, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	send := m.session.SendPacket
	m.session.SendPacket = func(ctx context.Context, code uint32, b []byte) error {
		send(ctx, code, b)
		return errors.New("actual cast transport unknown")
	}
	r, out := controlBreakStep(t, m, p)
	if r == nil || r.Outcome != behavior.ActionUnknown || len(cb.writes) != 1 {
		t.Fatal(r, out, cb.writes)
	}
	if _, err = p.Reload(context.Background(), genericRuntimeSource(1449, "")+" ", p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	r, _ = controlBreakStep(t, m, p)
	if r != nil || len(cb.writes) != 1 || p.vm.Status().Pending != 1 {
		t.Fatal("unknown write replayed", r, p.vm.Status())
	}
	// Exact byte fence rejects destination or composed-target substitution.
	request := &actionsv1.CastSpellRequest{SelfGuid: 22, SpellId: 2120, Targets: &actionsv1.SpellCastTargets{Mask: 64, Destination: &actionsv1.SpellCastLocation{X: 1, Y: 2, Z: 3}}}
	op := &policySpell{genericRequest: request, spell: 2120, origin: modsession.WriteOrigin{SessionID: "same", Module: actionsModule}, admitted: true}
	packet, e := spellcast.Encode(1, request)
	if e != nil || !op.matchesActionPacket(opcode.CMSGCastSpell, packet) {
		t.Fatal(e)
	}
	packet[len(packet)-1] ^= 1
	if op.matchesActionPacket(opcode.CMSGCastSpell, packet) {
		t.Fatal("altered target admitted")
	}
}

func TestExplicitCastTargetRefusalReturnsOriginalRequestAndReleasesMovement(t *testing.T) {
	m, native, wire := friendlyEncounterManager(t)
	runtimeControlBook(t, native, 118)
	ctx := context.Background()
	p, err := m.StartPolicy(ctx, followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	observeFriendlyEncounter(t, m, p)
	command := behavior.Event{Kind: "command", Value: map[string]any{
		"task": "cast_spell", "id": "poly-sheep", "spellId": 118,
		"targets":      map[string]any{"targetGuid": "17379390985712176566"},
		"requirements": map[string]any{"stationary": true},
	}}
	if _, err := p.Enqueue(command); err != nil {
		t.Fatal(err)
	}
	step := func() (map[string]any, *behavior.ActionReceipt, error) {
		at, sequence := observeFriendlyEncounter(t, m, p)
		return p.Step(at, map[string]any{"kind": "encounter", "observationSequence": sequence}, nil)
	}
	if out, receipt, err := step(); err != nil || receipt != nil || out["encounterOwnership"] == nil {
		t.Fatal("ordinary encounter writer did not acquire its initial lease", out, receipt, err)
	}
	if out, lease, err := step(); err != nil || lease == nil || lease.Outcome != behavior.ActionConfirmed || lease.Payload["mode"] != "acquire" {
		t.Fatal("normal stationary preparation did not acquire movement", out, lease, err)
	}
	out, denied, err := step()
	if err == nil || !strings.Contains(err.Error(), "targetGuid") || denied == nil || !denied.NeverDispatched ||
		denied.Outcome != behavior.ActionNotDispatched || denied.Payload["policy_request_id"] != "spell:cast:poly-sheep" ||
		out["actionRequestId"] != denied.Payload["policy_request_id"] || len(wire.writes) != 0 {
		t.Fatal("typed refusal did not return to its original request", out["action"], denied, err, len(wire.writes))
	}
	if out, released, err := step(); err != nil || released == nil || released.Outcome != behavior.ActionConfirmed ||
		released.Payload["mode"] != "release" || released.Payload["owner"] != "spell:poly-sheep" {
		t.Fatal("refused cast still owned movement", out, released, err)
	}
	// Redelivery of the same command cannot reacquire the grant or retry the cast.
	if _, err := p.Enqueue(command); err != nil {
		t.Fatal(err)
	}
	out, _, err = step()
	last, _ := out["spellInvocation"].(map[string]any)
	receipt, _ := last["receipt"].(map[string]any)
	targets, _ := last["targets"].(map[string]any)
	if err != nil || last["id"] != "poly-sheep" || receipt["outcome"] != "not_dispatched" ||
		receipt["admissionPhase"] != "resolve" || targets["targetGuid"] != "17379390985712176566" ||
		len(wire.writes) != 0 || p.vm.Status().Pending != 0 {
		t.Fatal("original refusal was lost or repeated", last, err, len(wire.writes), p.vm.Status().Pending)
	}
}

func TestPolicyGenericCancelWireForms(t *testing.T) {
	for _, channel := range []bool{false, true} {
		r := &actionsv1.CancelSpellRequest{SpellId: 10, Channel: channel}
		op := &policySpell{cancelRequest: r}
		body := binary.LittleEndian.AppendUint32(nil, 10)
		code := uint32(opcode.CMSGCancelChannelling)
		if !channel {
			code = opcode.CMSGCancelCast
			body = append([]byte{7}, body...)
		}
		if !op.matchesActionPacket(code, body) || op.matchesActionPacket(code, append(body, 0)) {
			t.Fatal(channel, body)
		}
		body[len(body)-1] ^= 1
		if op.matchesActionPacket(code, body) {
			t.Fatal("foreign cancel spell admitted")
		}
	}
}

func TestPolicyGenericCancelIsTerminalWhileOriginalChannelRemainsPending(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	runtimeControlBook(t, native, 10)
	source := `local obs;local issued=false
 return {on_event=function(e)if e.kind=='encounter_observation' then obs=e.value end return true end,
 decide=function(f)local a
 if f.input.cancel then a={capability='cancel_spell',sessionId=f.session_id,selfGuid='22',visitId=obs.visitId,spellId=10,channel=true,expectedOperationRevision=f.input.operation}
 elseif not issued then issued=true;a={capability='cast_spell',sessionId=f.session_id,selfGuid='22',visitId=obs.visitId,spellId=10,targets={mask=64,destination={x=1,y=2,z=3}}}end
 return {encounterOwnership={visitId=obs.visitId,observationSequence=f.input.observationSequence},action=a}end,
 export_state=function()return {version=1,data={obs=obs,issued=issued}}end,import_state=function(c)obs=c.data.obs;issued=c.data.issued;return true end}`
	p, err := m.StartPolicy(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	r, _ := controlBreakStep(t, m, p)
	if r == nil || r.Outcome != behavior.ActionTransportAccepted {
		t.Fatal(r)
	}
	start := spellFixturePackedGUID(friendlyEncounterSelf)
	start = binary.LittleEndian.AppendUint32(start, 10)
	start = binary.LittleEndian.AppendUint32(start, 8000)
	_, _ = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGChannelStart, Payload: start})
	state, _ := native.Status(context.Background(), &emptypb.Empty{})
	operation := fmt.Sprint(state.LastSpellOperation.OperationRevision)
	send := m.session.SendPacket
	m.session.SendPacket = func(ctx context.Context, code uint32, b []byte) error {
		if code == opcode.CMSGCancelChannelling {
			send(ctx, code, b)
			return errors.New("cancel transport ambiguous")
		}
		return send(ctx, code, b)
	}
	for i := 0; i < 2; i++ {
		ctx, seq := observeFriendlyEncounter(t, m, p)
		out, receipt, e := p.Step(ctx, map[string]any{"observationSequence": seq, "cancel": true, "operation": operation}, nil)
		if e != nil || receipt == nil || receipt.Outcome != behavior.ActionSettledUnverified {
			t.Fatal("cancel stranded a second pending reservation", out, receipt, e)
		}
		if len(cb.writes) != 2+i {
			t.Fatal("a distinct cancel press was suppressed", cb.writes)
		}
	}
	_, _ = controlBreakStep(t, m, p)
	if p.vm.Status().Pending != 1 {
		t.Fatal("cancel retired original channel or stranded another action", p.vm.Status())
	}
	end := append(spellFixturePackedGUID(friendlyEncounterSelf), 0, 0, 0, 0)
	_, _ = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.MSGChannelUpdate, Payload: end})
	_, _ = controlBreakStep(t, m, p)
	if p.vm.Status().Pending != 0 {
		t.Fatal("actual channel end did not retire original reservation", p.vm.Status())
	}
}
