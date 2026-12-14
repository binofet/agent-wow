package modrt

import (
	"context"
	"encoding/binary"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	buddyactions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Attached Lua's production dispatcher, the installed descriptors, the real
// native Actions service and its scoped callback all participate in this test.
func TestAttachedLuaSummoningUsesTheSelectedBodyAndActualOffer(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	const requestID = "summon-fixture/selected-action"
	policy := strings.Replace(idleInteractionPolicy, "action=frame.input.request", "action=frame.input.request, actionRequestId=frame.input.requestId", 1)
	p, err := m.StartPolicyWithOptions(context.Background(), policy, behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	scope := &modv1.TransportScope{ConnectionId: "summoning-fixture", SelfGuid: 22, VisitBound: true, VisitRevision: 9, MotionRevision: 21}
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGNewWorld, Payload: make([]byte, 20), TransportScope: scope})
	cb.world.VisitRevision = 2
	cb.party = &partyv1.StateResponse{SessionId: friendlyEncounterSession, Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: 77, Members: []*partyv1.Member{{Guid: 22, Online: true, Self: true}, {Guid: 42, Online: true}}}}
	var writes []uint32
	m.session.SendScopedPacket = func(ctx context.Context, code uint32, body []byte, scope *modv1.TransportScope) error {
		origin := modsession.WriteOriginFromContext(ctx)
		if origin.Writer != "lua" || origin.SessionID != friendlyEncounterSession || origin.Module != actionsModule || origin.ActionID == "" ||
			scope.GetConnectionId() != "summoning-fixture" || scope.VisitRevision != 9 {
			t.Fatal("physical write lost provenance", origin, scope)
		}
		writes = append(writes, code)
		return nil
	}
	step := func(capability string, fields map[string]any, written bool) {
		t.Helper()
		fields["capability"], fields["sessionId"], fields["selfGuid"], fields["visitId"] = capability, friendlyEncounterSession, "22", "2"
		ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 2, sequence: "observed"})
		_, receipt, err := p.Step(ctx, map[string]any{"request": fields, "requestId": requestID}, nil)
		if err != nil || receipt == nil || receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["transport_written"] != written || receipt.Payload["effect_observed"] != false || receipt.Payload["policy_request_id"] != requestID {
			t.Fatalf("%s: %#v %v", capability, receipt, err)
		}
	}
	// A resolve-stage refusal must also return the selected opaque request ID.
	_, refused, err := p.Step(context.Background(), map[string]any{"requestId": requestID,
		"request": map[string]any{"capability": "respond_to_summon", "sessionId": friendlyEncounterSession, "selfGuid": "22", "visitId": "2"}}, nil)
	if err == nil || refused == nil || !refused.NeverDispatched || refused.Outcome != behavior.ActionNotDispatched ||
		refused.Payload["policy_request_id"] != requestID || len(writes) != 0 {
		t.Fatal("unentered action lost receipt correlation", refused, err, writes)
	}
	step("select_target", map[string]any{"expectedGroupGuid": "77", "targetGuid": "42"}, true)
	// Ordinary selection is echoed separately by World before opening the stone.
	cb.world.Self.TargetKnown, cb.world.Self.TargetGuid = true, 42
	obj := &worldv1.GameObjectState{Guid: uint64(0xf110)<<48 | 194097<<24 | 3, Entry: 194097, CreatedByKnown: true, CreatedByGuid: 22,
		Present: true, MapKnown: true, TypeKnown: true, GameObjectType: 23, FlagsKnown: true, PositionKnown: true}
	cb.world.RequestedGameObjects, cb.world.SummoningObjects = []*worldv1.GameObjectState{obj}, []*worldv1.GameObjectState{obj}
	state, err := native.EncounterObservation(context.Background(), nil)
	if err != nil || state.GetSummoning().GetVisitId() != 2 || len(state.GetSummoningObjects()) != 1 {
		t.Fatal("missing Lua encounter facts", state, err)
	}
	use := map[string]any{"objectGuid": strconv.FormatUint(obj.Guid, 10), "expectedGroupGuid": "77", "expectedUseRevision": "0", "expectedCreatorGuid": "22", "selectedMemberGuid": "42"}
	step("use_summoning_object", use, true)
	step("use_summoning_object", use, false)
	offer := binary.LittleEndian.AppendUint64(nil, 42)
	offer = binary.LittleEndian.AppendUint32(offer, 27)
	offer = binary.LittleEndian.AppendUint32(offer, 90_000)
	received := proto.Clone(scope).(*modv1.TransportScope)
	received.SummonOfferSequence = 6
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSummonRequest, Payload: offer, TransportScope: received})
	response := map[string]any{"summonerGuid": "42", "offerSequence": "6", "accept": true}
	step("respond_to_summon", response, true)
	step("respond_to_summon", response, false)
	if len(writes) != 3 || writes[0] != opcode.CMSGSetSelection || writes[1] != opcode.CMSGGameobjUse || writes[2] != opcode.CMSGSummonResponse {
		t.Fatal("wrong or replayed normal game packets", writes)
	}
	r, _ := native.ObserveSummoning(context.Background(), nil)
	if r.GetOffer().GetSequence() != 6 || r.Offer.Pending || !r.Offer.TransportWritten || r.LastUse.Request.ObjectGuid != obj.Guid {
		t.Fatal(r)
	}
}

func TestGroupSummoningFullEncounterBundle(t *testing.T) {
	ctx := context.Background()
	source := followFallbackBundle(t)
	const caster, one, two, recipient = 11, 12, 13, 14
	roster := &partyv1.Group{Known: true, InGroup: true, GroupGuid: 80, LeaderGuid: caster}
	for _, g := range []uint64{caster, one, two, recipient, 15} {
		roster.Members = append(roster.Members, &partyv1.Member{Guid: g, Online: true})
	}
	type actor struct {
		vm        *behavior.Session
		o         *actionsv1.EncounterObservationResponse
		native    *buddyactions.Service
		inventory string
		deferred  bool
		actionID  uint64
		requestID string
	}
	actors := map[uint64]*actor{}
	makePlayer := func(g uint64) *actionsv1.EncounterPlayer {
		return &actionsv1.EncounterPlayer{Guid: g, Present: true, MapKnown: true, MapId: proto.Uint32(0),
			AliveKnown: true, Alive: proto.Bool(true), CombatKnown: true, MovementKnown: true, PositionKnown: true,
			PositionAgeKnown: true, PositionRevision: 1, HealthKnown: true, Health: 100, MaxHealth: 100}
	}
	for _, g := range []uint64{caster, one, two, recipient} {
		sid := "summon-fake-" + strconv.FormatUint(g, 10)
		session, err := behavior.NewSessionWithOptions(ctx, sid, source, behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		o := &actionsv1.EncounterObservationResponse{SessionId: sid, SelfGuid: g, VisitId: 1, MapId: proto.Uint32(0), HostOwned: proto.Bool(true),
			WorldObservationRevision: 1, SpellbookKnown: true, Players: map[string]*actionsv1.EncounterPlayer{},
			Party:     &actionsv1.EncounterParty{Group: proto.Clone(roster).(*partyv1.Group), Revision: 1},
			Summoning: &actionsv1.SummoningObservation{SessionId: sid, SelfGuid: g, VisitId: 1}}
		cb := &friendlyEncounterCallback{world: &worldv1.SnapshotResponse{VisitRevision: 1, Self: &worldv1.PlayerState{
			Guid: g, Present: true, AliveKnown: true, Alive: true, HealthKnown: true, Health: 100, MaxHealth: 100, MapKnown: true,
			PositionKnown: true, PositionRevision: 1, UnitFlagsKnown: true, MovementFlagsKnown: true}}, party: &partyv1.StateResponse{SessionId: sid, Group: roster}}
		native := buddyactions.NewService(cb, g, sid)
		follow, err := native.Follow(ctx, &actionsv1.ToggleRequest{Enabled: true})
		if err != nil || !follow.GetFollowing() {
			t.Fatal("ordinary follow was not active", follow, err)
		}
		o.Navigation = &actionsv1.NavigationObservation{Following: true, MovementOwner: follow.MovementOwner}
		if g == recipient {
			o.Players["14"] = makePlayer(g)
			o.Players["14"].X = 140
			// A living recipient can also be a healer with a dead party member
			// on another floor. The routine corpse approach competes with the
			// ritual's finite hold and the exact offer response throughout.
			dead := makePlayer(15)
			dead.Alive, dead.Health, dead.Z = proto.Bool(false), 0, 46
			o.Players["15"] = dead
			o.NearbyCreaturesComplete = true
			o.Support = &actionsv1.EncounterSupport{Resurrections: []*actionsv1.ResurrectionOption{
				{PatientGuid: 15, CastTargetGuid: 15, SpellId: 2006, CanApproach: true, RangeYards: 30},
			}}
		} else {
			for _, peer := range []uint64{caster, one, two} {
				o.Players[strconv.FormatUint(peer, 10)] = makePlayer(peer)
			}
		}
		if g == caster {
			o.Spells = map[string]*actionsv1.EncounterSpell{"698": {Known: true, Ready: true, MetadataKnown: true, Capability: "generic"}}
			o.Players["14"] = makePlayer(recipient)
			o.Players["14"].X = 140 // Visible to the caster from elsewhere in the same instance.
		}
		actors[g] = &actor{vm: session, o: o, native: native}
	}
	enqueue := func(a *actor, kind string, value map[string]any) string {
		t.Helper()
		s, err := a.vm.Enqueue(behavior.Event{Kind: kind, Value: value})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatUint(s, 10)
	}
	deliver := func(a *actor, outcome behavior.ActionOutcome, written bool) {
		t.Helper()
		r := &behavior.ActionReceipt{SessionID: a.o.SessionId, ActionID: a.actionID, Outcome: outcome,
			Payload: map[string]any{"policy_request_id": a.requestID, "transport_written": written}}
		if _, err := a.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: r}); err != nil {
			t.Fatal(err)
		}
	}
	step := func(g uint64, cmd map[string]any, capability, phase string) map[string]any {
		t.Helper()
		a := actors[g]
		sequence := enqueue(a, "encounter_observation", thermapluggPolicyJSON(t, a.o))
		if cmd != nil {
			cmd = maps.Clone(cmd)
			cmd["sessionId"], cmd["selfGuid"], cmd["visitId"] = a.o.SessionId, strconv.FormatUint(g, 10), strconv.FormatUint(a.o.VisitId, 10)
			enqueue(a, "command", cmd)
		}
		out, err := a.vm.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": sequence, "observationSequences": map[string]any{"inventory": a.inventory}})
		if err != nil {
			t.Fatal(err)
		}
		action, _ := out.Output["action"].(map[string]any)
		task, _ := out.Output["task"].(map[string]any)
		if capability != "" && action["capability"] != capability || capability == "" && action != nil || phase != "" && task["phase"] != phase {
			t.Fatalf("body %d, expected action %q phase %q: got action %v task %v", g, capability, phase, action, task)
		}
		if action != nil {
			a.requestID, _ = out.Output["actionRequestId"].(string)
			a.actionID, err = a.vm.ReserveAction(out)
			if err != nil {
				t.Fatal(err)
			}
			if capability == "movement_owner" {
				mode, owner := action["mode"].(string), action["owner"].(string)
				token, _ := action["token"].(string)
				receipt := map[string]any{"mode": mode, "owner": owner, "capability": capability}
				if owner != "task:explicit" {
					t.Fatal("foreign movement owner", action)
				}
				if mode == "release" {
					state, err := a.native.ReleaseMovement(ctx, &actionsv1.MovementOwnerRelease{SessionId: a.o.SessionId, SelfGuid: g, Owner: owner, Token: token})
					if status.Code(err) == codes.FailedPrecondition {
						// The native lease is finite on the wall clock (lease_ms, 3 s) and
						// this test does not renew it, so on a slow runner it has already
						// expired by itself. That is the same end state as a release: read it.
						state, err = a.native.Status(ctx, nil)
					}
					if err != nil || state.GetMovementOwner().GetActive() || !state.GetFollowing() {
						t.Fatal("release lost native follow intent", state, err)
					}
					a.o.Navigation.MovementOwner = state.MovementOwner
				} else {
					lease, err := a.native.AcquireMovement(ctx, &actionsv1.MovementOwnerRequest{SessionId: a.o.SessionId, SelfGuid: g,
						Owner: owner, Token: token, LeaseMs: uint32(action["leaseMs"].(float64))})
					if err != nil || lease.GetToken() == "" || !lease.GetState().GetMovementOwner().GetActive() {
						t.Fatal("ritual did not acquire finite native ownership", lease, err)
					}
					a.native.Tick(ctx)
					state, err := a.native.Status(ctx, nil)
					if err != nil || state.Moving || !state.Following || state.Reason != "finite_movement_owner_active" {
						t.Fatal("native follow moved the staged body", state, err)
					}
					a.o.Navigation.MovementOwner = state.MovementOwner
					receipt["result"] = map[string]any{"token": lease.Token}
				}
				if _, err := a.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: a.o.SessionId, ActionID: a.actionID, Outcome: behavior.ActionConfirmed, Payload: receipt}}); err != nil {
					t.Fatal(err)
				}
				return action
			}
			if a.requestID == "" && capability != "approach_target" {
				t.Fatal("unbound proposed summon stage", err, out.Output)
			}
			if !a.deferred {
				deliver(a, behavior.ActionSettledUnverified, true)
			}
		}
		return action
	}
	plan := map[string]any{"task": "party_summon", "id": "explicit", "groupGuid": "80", "warlockGuid": "11", "helperOneGuid": "12", "helperTwoGuid": "13", "recipientGuid": "14"}
	step(caster, nil, "", "")
	duplicate := maps.Clone(plan)
	duplicate["helperTwoGuid"] = "12"
	step(caster, duplicate, "", "invalid_party_summon_intent")
	// The standing follow goal would place a helper outside the five-yard ritual reach.
	for _, g := range []uint64{caster, one, two, recipient} {
		step(g, plan, "movement_owner", "acquiring_movement_ownership")
	}
	actors[one].o.Players["12"].X = 5.94
	a := step(one, nil, "approach_target", "approaching_warlock")
	if a["targetGuid"] != "11" || a["rangeYards"].(float64) > 5 {
		t.Fatal("helper did not approach the observed caster within ritual range", a)
	}
	actors[caster].o.Players["12"].X = 5.94
	step(caster, nil, "", "waiting_for_two_helpers")
	actors[one].o.Players["12"].X, actors[caster].o.Players["12"].X = 3, 3
	actors[caster].o.Navigation.MovementOwner.RemainingMs = 1000
	step(caster, nil, "movement_owner", "renewing_movement_ownership")
	step(caster, nil, "", "waiting_for_ritual_and_shard")
	stock := &inventoryv1.State{SessionId: actors[caster].o.SessionId, SelfGuid: caster, InventoryKnown: true, InventoryRevision: 1,
		InventoryBags: []*worldv1.InventoryBag{{ContentsKnown: true, Slots: []*worldv1.BackpackSlot{{ItemGuid: 443, Entry: 6265, MetadataKnown: true, StackCount: 1}}}}}
	actors[caster].inventory = enqueue(actors[caster], "inventory_observation", thermapluggPolicyJSON(t, stock))
	actors[caster].o.Party.Group.Members[3].Online = false
	step(caster, nil, "", "waiting_for_online_group")
	actors[caster].o.Party.Group.Members[3].Online = true
	actors[caster].o.Players["12"].InCombat = true
	step(caster, nil, "", "waiting_for_two_helpers")
	actors[caster].o.Players["12"].InCombat = false
	actors[caster].deferred = true
	if a := step(caster, nil, "cast_spell", "casting_ritual"); a["spellId"] != float64(698) {
		t.Fatal(a)
	}
	casting := actors[caster]
	cast := *casting // A lease renewal gets a separate action ID from the still-entered spell.
	deliver(&cast, behavior.ActionTransportAccepted, true)
	casting.o.Navigation.MovementOwner.RemainingMs = 1000
	renew := step(caster, nil, "movement_owner", "renewing_pending_cast_movement")
	if renew["mode"] != "renew" || renew["token"] == "" {
		t.Fatal("cast selected an operation other than renewing the held token", renew)
	}
	step(caster, nil, "", "waiting_for_cast_receipt")
	_, pending := casting.vm.Inspect()
	if len(pending) != 1 || pending[0].ActionID != cast.actionID || pending[0].Outcome != behavior.ActionTransportAccepted {
		t.Fatal("renewal changed the entered cast", pending)
	}
	deliver(&cast, behavior.ActionUnknown, true)
	casting.o.Navigation.MovementOwner.RemainingMs = 1000
	step(caster, nil, "", "waiting_for_cast_receipt")
	// If the native token is already gone, acquisition could write a STOP.
	// The original cast must settle before a new token can be requested.
	stopped, err := casting.native.ReleaseMovement(ctx, &actionsv1.MovementOwnerRelease{
		SessionId: casting.o.SessionId, SelfGuid: caster, Owner: "task:explicit", Token: renew["token"].(string),
	})
	if err != nil || stopped.GetMovementOwner().GetActive() {
		t.Fatal("clear fixture lease", stopped, err)
	}
	casting.o.Navigation.MovementOwner = stopped.MovementOwner
	step(caster, nil, "", "waiting_for_cast_receipt")
	deliver(&cast, behavior.ActionSettledUnverified, true)
	casting.deferred = false
	step(caster, nil, "movement_owner", "acquiring_movement_ownership")
	step(caster, nil, "", "awaiting_warlock_portal")
	object := func(entry, kind uint32) *worldv1.GameObjectState {
		return &worldv1.GameObjectState{Guid: thermapluggPolicyGUID(entry, 1), Entry: entry, Present: true, MapKnown: true, PositionKnown: true,
			TypeKnown: true, GameObjectType: kind, FlagsKnown: true, CreatedByKnown: true, CreatedByGuid: caster}
	}
	ritual, stone, channel := object(194108, 18), object(194097, 23), object(179944, 18)
	ritual.X = -3 // Helper one is three yards from the caster but six from the actual object.
	for _, g := range []uint64{one, two} {
		actors[g].o.SummoningObjects = []*worldv1.GameObjectState{ritual}
		if g == one {
			helper := actors[one].o
			if a := step(one, nil, "approach_target", "approaching_warlock"); a["rangeYards"] != float64(2) {
				t.Fatal("helper ignored the measured object offset", a)
			}
			helper.Players["12"].Moving = true
			helper.TargetMovement = &actionsv1.TargetMovementState{TargetGuid: caster, VisitId: 1, RangeYards: 2}
			if a := step(one, nil, "approach_target", "approaching_warlock"); a["rangeYards"] != float64(2) {
				t.Fatal("moving helper reopened the outer radius", a)
			}
			helper.Players["12"].Moving, helper.Players["12"].X = false, 1.5
		}
		a := step(g, nil, "use_summoning_object", "using_assist")
		if a["objectGuid"] != strconv.FormatUint(ritual.Guid, 10) || a["selectedMemberGuid"] != nil {
			t.Fatal(a)
		}
		step(g, nil, "", "awaiting_warlock_portal")
	}
	for _, g := range []uint64{caster, one, two} {
		actors[g].o.SummoningObjects = []*worldv1.GameObjectState{stone}
	}
	if a := step(caster, nil, "select_target", "selecting_recipient"); a["targetGuid"] != "14" {
		t.Fatal(a)
	}
	step(caster, nil, "", "awaiting_selected_recipient")
	actors[caster].o.Players["11"].SelectedTargetGuid = proto.Uint64(recipient)
	a = step(caster, nil, "use_summoning_object", "using_stone")
	if a["selectedMemberGuid"] != "14" || a["objectGuid"] != strconv.FormatUint(stone.Guid, 10) {
		t.Fatal(a)
	}
	for _, g := range []uint64{caster, one, two} {
		actors[g].o.SummoningObjects = append(actors[g].o.SummoningObjects, channel)
	}
	step(one, nil, "", "awaiting_selected_recipient")
	channel.CreatorSelectedTargetGuid = proto.Uint64(recipient)
	actors[one].deferred = true
	step(one, nil, "use_summoning_object", "using_channel")
	deliver(actors[one], behavior.ActionUnknown, false)
	step(one, map[string]any{"task": "cancel_task", "id": "explicit"}, "", "releasing_movement_ownership")
	helper := actors[one]
	if _, err := helper.vm.Reload(ctx, source, helper.vm.Status().Revision); err != nil {
		t.Fatal("canceled ritual and original unknown channel must survive reload", err)
	}
	step(one, nil, "", "releasing_movement_ownership")
	deliver(helper, behavior.ActionSettledUnverified, true)
	step(one, nil, "movement_owner", "releasing_movement_ownership")
	step(one, nil, "", "canceled")
	step(two, nil, "", "awaiting_observed_regroup")
	offer := &actionsv1.SummonOffer{VisitId: 1, Sequence: 7, SummonerGuid: caster, Pending: true, TimeoutMs: 90000}
	actors[recipient].o.Summoning.Offer = offer
	step(recipient, nil, "", "awaiting_recipient_decision")
	choice := map[string]any{"task": "summon_decision", "id": "explicit", "offerSequence": "6", "summonerGuid": "11", "accept": true}
	step(recipient, choice, "", "awaiting_recipient_decision")
	choice["offerSequence"] = "7"
	actors[recipient].o.Players["14"].InCombat = true
	actors[recipient].o.Support.CasterInCombat = true
	step(recipient, choice, "", "waiting_for_safe_stationary_body")
	offer.Sequence = 8
	actors[recipient].o.Players["14"].InCombat = false
	actors[recipient].o.Support.CasterInCombat = false
	step(recipient, nil, "", "awaiting_recipient_decision")
	choice["offerSequence"] = "8"
	choice["accept"] = false
	actors[recipient].deferred = true
	a = step(recipient, choice, "respond_to_summon", "responding_to_observed_offer")
	if a["accept"] != false || a["offerSequence"] != "8" {
		t.Fatal(a)
	}
	// B replaced A after Decide but before the socket admitted the decline.
	offer.Sequence = 9
	step(recipient, nil, "", "waiting_for_response_receipt")
	deliver(actors[recipient], behavior.ActionNotDispatched, false)
	step(recipient, choice, "", "awaiting_recipient_decision")
	choice["offerSequence"] = "9"
	choice["accept"] = true
	actors[recipient].o.Players["14"].PositionEstimated = true
	step(recipient, choice, "respond_to_summon", "responding_to_observed_offer")
	deliver(actors[recipient], behavior.ActionUnknown, false)
	step(recipient, choice, "", "waiting_for_response_receipt")
	deliver(actors[recipient], behavior.ActionSettledUnverified, true)
	offer.Pending = false
	offer.TransportWritten = true
	offer.RequestedAccept = proto.Bool(true)
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["11"] = makePlayer(caster)
	// A stopped peer's position age is time since its last movement packet.
	actors[recipient].o.Players["11"].PositionAgeMs = 40_000
	actors[recipient].o.Players["14"].PositionEstimated = false
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["14"].X = 0
	step(recipient, nil, "", "awaiting_observed_regroup")
	// The first server update at the recipient's prior written XYZ does not
	// establish displacement even if the caster is now beside it.
	actors[recipient].o.Players["11"].X, actors[recipient].o.Players["14"].X = 140, 140
	actors[recipient].o.Players["14"].PositionRevision++
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["11"].X, actors[recipient].o.Players["14"].X = 0, 0
	actors[recipient].o.Players["14"].PositionRevision++
	actors[recipient].o.Players["14"].PositionAgeMs = 15_000
	actors[recipient].o.Players["14"].PositionEstimated = true
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["14"].PositionEstimated = false
	actors[recipient].o.Players["11"].Moving = true
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["11"].Moving = false
	actors[recipient].o.Players["11"].PositionInferred = true
	step(recipient, nil, "", "awaiting_observed_regroup")
	actors[recipient].o.Players["11"].PositionInferred = false
	step(recipient, nil, "movement_owner", "releasing_movement_ownership")
	if a := step(recipient, nil, "approach_target", "regroup_observed"); a["targetGuid"] != "15" || a["requireLos"] != true {
		t.Fatal("released task did not return the next ordinary range/LOS check to resurrection", a)
	}
	for _, g := range []uint64{caster, two} {
		o := actors[g].o
		if g == two {
			o.Players["14"] = makePlayer(recipient) // First local observation on this helper.
		}
		o.Players["14"].X = 0
		o.Players["14"].PositionAgeMs = 15_000
		o.Players["11"].PositionAgeMs = 40_000
		o.Players["11"].PositionEstimated = g == caster // Actions' own written, revision-bound pose.
		o.Players["14"].MapId = proto.Uint32(1)
		step(g, nil, "", "awaiting_observed_regroup")
		o.Players["14"].MapId = proto.Uint32(0)
		if g == caster {
			step(g, nil, "", "awaiting_observed_regroup") // Earlier visible row still has its old revision.
			o.Players["14"].PositionRevision++
		}
		o.Players["11"].X, o.Players["14"].X = 30, 30 // The pair is together, away from the ritual.
		o.Players["12"].X = 30
		step(g, nil, "", "awaiting_observed_regroup")
		o.Players["11"].X, o.Players["14"].X = 0, 0
		o.Players["12"].X = 0
		expected := "regroup_observed"
		if g == two {
			// Reload the original active task shape with its real token and
			// portal. This schema had no pre-arrival position for a peer.
			oldCheckpoint := "local b=(function()\n" + source + `
end)()
local export=b.export_state
b.export_state=function()
    local saved=export()
    local t=saved.data.tasks.data.current
    if t then t.mapId,t.recipientAbsent,t.recipientBaseline,t.stoneOrigin=nil,nil,nil,nil end
    return saved
end
return b`
			for _, policy := range []string{oldCheckpoint, source} {
				if _, err := actors[g].vm.Reload(ctx, policy, actors[g].vm.Status().Revision); err != nil {
					t.Fatal("reload active portal task", err)
				}
			}
			expected = "regroup_present"
		}
		step(g, nil, "movement_owner", "releasing_movement_ownership")
		step(g, nil, "", expected)
	}
	walk := map[string]any{"task": "move_body", "id": "after-regroup", "bearingRadians": .4, "durationMs": 250, "landing": "ground_or_water"}
	// A live wait can return just its status while its movement owner is unavailable.
	actors[two].o.MeleeKnown = true
	actors[two].o.Navigation.BodyMovementSupported = true
	actors[two].o.Navigation.MovementOwner = nil
	step(two, map[string]any{"task": "wait_for_pull", "id": "live-wait", "ownerGuid": "11"}, "", "movement_owner_unavailable")
	step(two, walk, "", "movement_owner_unavailable")

	// Reload the real completed task. Its displayed phase is still the ritual's
	// observed outcome. Its original finite owner and operations are gone.
	after := actors[caster]
	after.o.MeleeKnown = true
	after.o.Navigation.BodyMovementSupported = true
	after.deferred = true
	if _, err := after.vm.Reload(ctx, source+"\n-- after observed regroup", after.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	if action := step(caster, walk, "move_body", "regroup_observed"); action["landing"] != "ground_or_water" || after.requestID != "move_body:after-regroup" {
		t.Fatal("completed ritual changed the new directed request", action, after.requestID)
	}
	deliver(after, behavior.ActionUnknown, false)
	if _, err := after.vm.Reload(ctx, source+"\n-- after uncertain movement", after.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	step(caster, walk, "", "regroup_observed")
	state, err := after.vm.State(ctx)
	if err != nil || len(state.Pending) != 1 || state.Pending[0].ActionID != after.actionID || state.Pending[0].Outcome != behavior.ActionUnknown {
		t.Fatal("completed display lost the new movement's original uncertain action", state.Pending, err)
	}
}
