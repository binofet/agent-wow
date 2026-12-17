package modrt

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	buddytrade "github.com/agent-wow/agent-wow/modules/buddy-trade"
	tradev1 "github.com/agent-wow/agent-wow/modules/buddy-trade/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Only World, Actions and the socket are fixtures. Lua, session dispatch,
// module descriptors, gRPC and the receiving Trade service are production code.
type policyGiftBody struct {
	group            uint64
	attempts         []uint32
	failure          error
	mode             string
	beforeWrite      func()
	grants, releases []string
	worlds           int
}

func (b *policyGiftBody) SendPacket(_ context.Context, r *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	b.attempts = append(b.attempts, r.Opcode)
	if b.beforeWrite != nil {
		b.beforeWrite()
	}
	return &emptypb.Empty{}, b.failure
}
func (b *policyGiftBody) InvokeModule(_ context.Context, r *modv1.InvokeModuleRequest, _ ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	var v proto.Message
	switch r.Module + "." + r.Method {
	case "buddy-world.snapshot":
		b.worlds++
		me := &worldv1.PlayerState{Guid: 6, Present: true, MapKnown: true, Alive: true, AliveKnown: true, PositionKnown: true, PositionRevision: 1, MovementFlagsKnown: true, UnitFlagsKnown: true}
		other := proto.Clone(me).(*worldv1.PlayerState)
		other.Guid = 42
		scope := &modv1.TransportScope{VisitBound: true, SelfGuid: 6, ConnectionId: "fixture", MotionRevision: 3, VisitRevision: 5}
		w := &worldv1.SnapshotResponse{VisitRevision: 7, ObservedPackets: 11, Self: me, NearbyPlayers: []*worldv1.PlayerState{other},
			SelfMotionAuthority: &worldv1.OwnMotionAuthority{SelfGuid: 6, VisitRevision: 7, TransportScope: scope}, BackpackKnown: true, BackpackRevision: 12}
		for i := uint32(0); i < 16; i++ {
			w.Backpack = append(w.Backpack, &worldv1.BackpackSlot{Slot: i})
		}
		w.Backpack[0] = &worldv1.BackpackSlot{MetadataKnown: true, ItemGuid: 0x4000000000000001, Entry: 2136, StackCount: 8}
		v = w
	case "buddy-actions.encounter_observation":
		p := func(g uint64) *actionsv1.EncounterPlayer {
			return &actionsv1.EncounterPlayer{Guid: g, Present: true, MapKnown: true, MapId: proto.Uint32(0), Alive: proto.Bool(true), AliveKnown: true, PositionKnown: true, PositionAgeKnown: true, PositionRevision: 1, MovementKnown: true, CombatKnown: true}
		}
		v = &actionsv1.EncounterObservationResponse{SessionId: "local", SelfGuid: 6, VisitId: 7, MapId: proto.Uint32(0), WorldObservationRevision: 11, Navigation: &actionsv1.NavigationObservation{},
			Players: map[string]*actionsv1.EncounterPlayer{"6": p(6), "42": p(42)}, Party: &actionsv1.EncounterParty{Group: &partyv1.Group{Known: true, InGroup: true, GroupGuid: b.group,
				Members: []*partyv1.Member{{Guid: 6, Self: true, Online: true}, {Guid: 42, Online: true}}}}}
	case "buddy-actions.acquire_interaction":
		a := new(actionsv1.InteractionRequest)
		if err := r.Request.UnmarshalTo(a); err != nil {
			return nil, err
		}
		b.grants = append(b.grants, a.Token)
		if b.mode == "missing token" {
			v = &actionsv1.InteractionLease{}
			break
		}
		if b.mode == "acquire unknown" {
			return nil, errors.New("lost acquire reply")
		}
		lease := &actionsv1.InteractionLease{Token: "trade-only", State: &actionsv1.State{InteractionOwner: "trade", InteractionLeaseRemainingMs: 30000}}
		if a.Token != "" {
			switch b.mode {
			case "lease cast", "release unknown":
				lease.State.CastPending = true
			case "lease replaced":
				lease.Token = "replacement"
			}
		}
		v = lease
	case "buddy-actions.release_interaction":
		a := new(actionsv1.InteractionRelease)
		if err := r.Request.UnmarshalTo(a); err != nil {
			return nil, err
		}
		b.releases = append(b.releases, a.Token)
		if b.mode == "release unknown" {
			return nil, errors.New("lost release reply")
		}
		v = &actionsv1.State{}
	default:
		return nil, fmt.Errorf("unexpected %s.%s", r.Module, r.Method)
	}
	value, err := anypb.New(v)
	return &modv1.InvokeModuleResponse{Result: value}, err
}

func TestPolicyWaterGiftSession(t *testing.T) {
	reg, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"arm", "donate", "unknown", "prewrite", "changed party", "changed source", "changed visit", "changed session", "malformed source", "old module", "changed sequence",
		"status unavailable", "preflight unavailable", "lease cast", "lease replaced", "release unknown", "acquire unknown", "missing token", "ordinary unavailable", "unknown then close", "written then foreign invite", "lost gift reply"} {
		t.Run(mode, func(t *testing.T) {
			m := New(reg, nil, nil)
			m.started, m.dir = true, "/private/local"
			m.session.Identity = modsession.Identity{CharacterGUID: 6}
			for _, inst := range m.instances {
				inst.healthy = true
			}
			body := &policyGiftBody{group: 900, mode: mode}
			service := buddytrade.NewService(body, "local", 6)
			scope := &modv1.TransportScope{VisitBound: true, SelfGuid: 6, ConnectionId: "fixture", MotionRevision: 3, VisitRevision: 5}
			inject := func(code uint32, peer uint64) {
				wire := binary.LittleEndian.AppendUint32(nil, code)
				if code == 1 {
					wire = binary.LittleEndian.AppendUint64(wire, peer)
				}
				if code == 2 {
					wire = binary.LittleEndian.AppendUint32(wire, 0)
				}
				_, _ = service.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGTradeStatus, Payload: wire, TransportScope: scope})
			}
			reads, mutations := 0, 0
			listener := bufconn.Listen(64 << 10)
			server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				switch info.FullMethod {
				case tradev1.BuddyTrade_GetState_FullMethodName:
					reads++
					if mode == "old module" {
						// A same-descriptor, older service ignores private
						// scope and runs its normal item-query side effects.
						return service.GetState(context.Background(), &emptypb.Empty{})
					}
					if mode == "ordinary unavailable" || mode == "status unavailable" && reads == 1 || mode == "preflight unavailable" && reads == 2 {
						return nil, status.Error(codes.Unavailable, "transient GetState failure")
					}
				case tradev1.BuddyTrade_WaterGift_FullMethodName:
					mutations++
					if mode == "lost gift reply" {
						// Drop the service's headers, trailer and reply only
						// after a real delivery on the original input.
						md, _ := metadata.FromIncomingContext(ctx)
						ctx = metadata.NewIncomingContext(context.Background(), md)
					}
					result, err := handler(ctx, req)
					if err == nil && mode == "unknown then close" {
						// Select the actual state after a close overwrites
						// Reason, retaining the original dispatch trailer.
						inject(3, 0)
						return service.GetState(ctx, &emptypb.Empty{})
					}
					if mode == "lost gift reply" {
						return nil, status.Error(codes.Unknown, "lost reply after entry")
					}
					return result, err
				}
				return handler(ctx, req)
			}))
			tradev1.RegisterBuddyTradeServer(server, service)
			healthServer := health.NewServer()
			if mode != "old module" {
				healthServer.SetServingStatus(modcb.PolicyGiftService, grpc_health_v1.HealthCheckResponse_SERVING)
			}
			grpc_health_v1.RegisterHealthServer(server, healthServer)
			go server.Serve(listener)
			conn, err := grpc.NewClient("passthrough:///gift", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
			if err != nil {
				t.Fatal(err)
			}
			m.instances[policyTradeModule].conn = conn
			defer func() { m.cancel(); conn.Close(); server.Stop(); listener.Close() }()
			if mode == "ordinary unavailable" {
				inst, method, err := m.lookup(policyTradeModule, "state", true)
				if err != nil {
					t.Fatal(err)
				}
				err = m.invoke(context.Background(), publicCall, "ordinary", policyTradeModule, inst, method, &emptypb.Empty{}, new(tradev1.State))
				if status.Code(err) != codes.Unavailable || m.Err() == nil {
					t.Fatal("ordinary invocation lost its health semantics", err, m.Err())
				}
				return
			}
			source := strings.Replace(idleInteractionPolicy, "action=frame.input.request", "action=frame.input.request,actionRequestId=frame.input.requestId", 1)
			p, err := m.StartPolicyWithOptions(context.Background(), source, behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			ctx := context.WithValue(context.Background(), policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: "8", group: 900})
			step := func(id string, a map[string]any) *behavior.ActionReceipt {
				t.Helper()
				_, r, e := p.Step(ctx, map[string]any{"request": a, "requestId": id}, nil)
				if r == nil || r.Payload["policy_request_id"] != id || e != nil && r.Outcome != behavior.ActionNotDispatched {
					t.Fatal(r, e)
				}
				return r
			}
			a := map[string]any{"capability": "water_gift_status", "sessionId": "local", "selfGuid": "6", "visitId": "7", "observationSequence": "8", "expectedGroupGuid": "900"}
			read := maps.Clone(a)
			nextRead := func(r *behavior.ActionReceipt) {
				t.Helper()
				if m.Err() != nil || r.Outcome != behavior.ActionNotDispatched || r.Payload["transport_written"] != false || mutations != 0 || len(body.attempts) != 0 {
					t.Fatal("read failure killed the session or sent", m.Err(), r, mutations, body.attempts)
				}
				read["observationSequence"] = "9"
				ctx = context.WithValue(ctx, policyEncounterVisitKey{}, policyEncounterObservation{visit: 7, sequence: "9", group: 900})
				if r := step("fresh-observation", read); r.Outcome != behavior.ActionConfirmed || m.Err() != nil || mutations != 0 {
					t.Fatal("next tick failed", r, m.Err())
				}
			}
			r := step("read", read)
			if mode == "status unavailable" {
				nextRead(r)
				return
			}
			if mode == "old module" {
				if r.Outcome != behavior.ActionNotDispatched {
					t.Fatal("assumed a scoped read on an old Trade", r)
				}
			} else if r.Outcome != behavior.ActionConfirmed || r.Payload["trade"].(map[string]any)["backpackRevision"] != "12" || len(body.attempts) != 0 {
				t.Fatal("status wrote or missed the current stack", r, body.attempts)
			}
			a["capability"], a["partnerGuid"], a["revision"], a["itemEntry"], a["itemCount"] = "water_gift", "42", "0", float64(2136), float64(8)
			if mode != "arm" {
				a["expectedItemGuid"], a["backpackRevision"], a["backpackSlot"] = "4611686018427387905", "12", float64(0)
			}
			switch mode {
			case "written then foreign invite":
				body.beforeWrite = func() { inject(1, 43) }
			case "unknown", "unknown then close":
				body.failure = errors.New("socket reply lost")
			case "prewrite":
				body.failure = modcb.PacketNotDispatchedError("window advanced")
			case "changed party":
				body.group++
			case "changed source":
				a["itemCount"] = float64(7)
			case "changed visit":
				a["visitId"] = "8"
			case "changed sequence":
				a["observationSequence"] = "7"
			case "changed session":
				a["sessionId"] = "other"
			case "malformed source":
				a["inventoryRevision"] = "92"
			}
			r = step("transfer", a)
			fact, _ := r.Payload["trade"].(map[string]any)
			if r.Payload["effect_observed"] == true {
				t.Fatal("invented transfer", r)
			}
			switch mode {
			case "preflight unavailable":
				nextRead(r)
			case "old module":
				if r.Outcome != behavior.ActionNotDispatched || reads != 0 || mutations != 0 || body.worlds != 0 || len(body.attempts) != 0 {
					t.Fatal("old Trade touched", reads, mutations, body.worlds, body.attempts)
				}
			case "lease cast", "lease replaced", "release unknown", "acquire unknown", "missing token":
				if r.Outcome != behavior.ActionNotDispatched || r.Payload["transport_written"] != false || len(body.attempts) != 0 || r.Payload["reservation"] != "not_reserved" {
					t.Fatal("pre-reservation failure confused with gift write", r)
				}
				if mode == "acquire unknown" || mode == "missing token" {
					if len(body.grants) != 1 || len(body.releases) != 0 {
						t.Fatal("guessed a missing grant", body.grants, body.releases)
					}
				} else if len(body.grants) != 2 || body.grants[0] != "" || body.grants[1] != "trade-only" || len(body.releases) != 1 || body.releases[0] != "trade-only" {
					t.Fatal("wrong token cleanup", body.grants, body.releases)
				}
				if r.Payload["leaseOutcomeUnknown"] != (mode == "release unknown" || mode == "acquire unknown" || mode == "missing token") {
					t.Fatal("lease uncertainty lost", r)
				}
				if v := step("still-free", read).Payload["trade"].(map[string]any); v["revision"] != "0" || v["giftRequestRevision"] != nil {
					t.Fatal("refusal started a gift", v)
				}
			case "unknown then close", "written then foreign invite", "lost gift reply":
				if len(body.attempts) != 1 || r.Outcome != behavior.ActionUnknown || r.Payload["reconciliationRequired"] != true {
					t.Fatal("lost unknown", r, body.attempts)
				}
				if mode == "written then foreign invite" {
					if r.Payload["transport_written"] != true || fact["phase"] != "GIFT_UNCONFIRMED" {
						t.Fatal("lost actual initiation", r)
					}
				} else if r.Payload["transport_written"] != nil {
					t.Fatal("ambiguous write incorrectly classified", r)
				}
				if mode == "unknown then close" && (fact["reason"] != "server_closed_or_rejected_trade" || fact["giftUnconfirmed"] != true) {
					t.Fatal("lost ambiguous initiation on close", fact)
				}
				if _, _, err := p.Step(ctx, nil, nil); err != nil || len(p.vm.Outstanding()) != 1 || len(body.attempts) != 1 {
					t.Fatal("unsettled gift replayed or lost", p.vm.Outstanding(), err)
				}
				if mode == "unknown then close" {
					next := step("read-after-close", read).Payload["trade"].(map[string]any)
					if next["giftRequestRevision"] != "0" || next["giftUnconfirmed"] != true || len(body.attempts) != 1 {
						t.Fatal("later close hid uncertainty", next)
					}
				}
			case "arm":
				if r.Outcome != behavior.ActionSettledUnverified || fact["phase"] != "IDLE" || fact["waterGiftArmed"] != true || fact["partnerGuid"] != "42" || fact["completedTrades"] != "0" || r.Payload["transport_written"] != false || len(body.attempts) != 0 {
					t.Fatal("arm claimed a write or completion", r, body.attempts)
				}
				observed := step("verify", read)
				if view, _ := observed.Payload["trade"].(map[string]any); view["giftRequestRevision"] != "0" || view["waterGiftArmed"] != true || len(body.attempts) != 0 {
					t.Fatal("lost revision-zero reservation", observed)
				}
			case "donate", "unknown", "prewrite":
				if len(body.attempts) != 1 || body.attempts[0] != opcode.CMSGInitiateTrade {
					t.Fatal("expected one initiate", r, body.attempts)
				}
				if mode == "unknown" {
					if r.Outcome != behavior.ActionUnknown || r.Payload["reconciliationRequired"] != true || r.Payload["transport_written"] != nil {
						t.Fatal("lost uncertainty", r)
					}
					if _, _, err := p.Step(ctx, nil, nil); err != nil || len(p.vm.Outstanding()) != 1 || len(body.attempts) != 1 {
						t.Fatal("unknown replayed or erased", p.vm.Outstanding(), err)
					}
				} else if r.Outcome != behavior.ActionSettledUnverified || fact["phase"] != "REQUESTED" || r.Payload["transport_written"] != (mode == "donate") {
					t.Fatal("initiation invented certainty", r)
				}
				if mode == "donate" {
					// Simulate the public OPEN, partner accept and COMPLETE
					// callbacks. Trade alone emits the offer and acceptance.
					inject(2, 0)
					service.Tick(ctx)
					inject(4, 0)
					service.Tick(ctx)
					accepted := step("accepted", read).Payload["trade"].(map[string]any)
					if accepted["phase"] != "ACCEPT_SENT" || accepted["completedTrades"] != "0" {
						t.Fatal("accept reported a transfer", accepted)
					}
					inject(8, 0)
					completed := step("completed", read).Payload["trade"].(map[string]any)
					if completed["phase"] != "COMPLETE" || completed["completedTrades"] != "1" || completed["giftRequestRevision"] != "0" ||
						completed["giftTransportWrites"] != "3" || len(body.attempts) != 3 || body.attempts[1] != opcode.CMSGSetTradeItem || body.attempts[2] != opcode.CMSGAcceptTrade {
						t.Fatal("wrong completion proof", completed, body.attempts)
					}
					// A later reservation with the same partner and terms
					// carries its own request revision.
					for _, key := range []string{"expectedItemGuid", "backpackRevision", "backpackSlot"} {
						delete(a, key)
					}
					a["revision"] = completed["revision"]
					if r := step("new-reservation", a); r.Outcome != behavior.ActionSettledUnverified {
						t.Fatal(r)
					}
					next := step("next", read).Payload["trade"].(map[string]any)
					if next["giftRequestRevision"] != completed["revision"] || next["waterGiftArmed"] != true || len(body.attempts) != 3 {
						t.Fatal("same peer reused a receipt", next)
					}
				}
			default:
				if r.Outcome != behavior.ActionNotDispatched || len(body.attempts) != 0 {
					t.Fatal("bad binding dispatched", r, body.attempts)
				}
			}
		})
	}
}

// Exercise two independent sandboxed host VMs and their actual reservation
// ledgers. Only the observed party body crosses between them. The Lua fixture
// in dev/test_party_water.lua drives the complete exchange and bag changes.
func TestPolicyWaterGiftBundledSessions(t *testing.T) {
	ctx := context.Background()
	bundle := followFallbackBundle(t)
	type actor struct {
		vm             *behavior.Session
		obs, inv, book map[string]any
		sid            string
	}
	newActor := func(self, peer string) *actor {
		t.Helper()
		source := "local encounter_intent={partyWater={peerGuid='" + peer + "',itemEntry=2136,maxCount=20}}\n" + bundle
		sid := "point-actor-" + self
		if self == "22" {
			sid = friendlyEncounterSession
		}
		vm, err := behavior.NewSessionWithOptions(ctx, sid, source, behavior.SessionOptions{ExecutionLimit: realBundleExecutionLimit})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { vm.Close() })
		o := pointActorObservation(self)
		o["sessionId"] = sid
		o["targets"], o["engagement"], o["spells"], o["spellbookRevision"] = map[string]any{}, map[string]any{}, map[string]any{}, "3"
		group := o["party"].(map[string]any)["group"].(map[string]any)
		group["leaderGuid"] = "22"
		group["members"] = []any{map[string]any{"guid": self, "self": true, "online": true}, map[string]any{"guid": peer, "online": true}}
		for id, class := range map[string]int{"22": 8, "42": 5} {
			row := pointActorObservation(id)["players"].(map[string]any)[id].(map[string]any)
			row["classKnown"], row["classId"], row["levelKnown"], row["level"] = true, class, true, 30
			row["positionAgeKnown"], row["powerKnown"], row["powerType"], row["power"], row["maxPower"] = true, true, 0, 1500, 1500
			o["players"].(map[string]any)[id] = row
		}
		// The host emits proto3 scalar zeroes, but an absent optional drink
		// count must stay unknown. Real empty bag rows have no item GUID.
		guid, _ := strconv.ParseUint(self, 10, 64)
		v := &inventoryv1.State{SessionId: sid, SelfGuid: guid, WorldVisitRevision: 1, InventoryRevision: 1, InventoryKnown: true}
		for i := uint32(0); i < 5; i++ {
			bag := &worldv1.InventoryBag{Bag: i, ContentsKnown: true, SlotKnown: true}
			if i == 0 {
				bag.SlotCount = 16
				for j := uint32(0); j < 16; j++ {
					bag.Slots = append(bag.Slots, &worldv1.BackpackSlot{Slot: j})
				}
			}
			v.InventoryBags = append(v.InventoryBags, bag)
		}
		inv, err := observationValue(v.ProtoReflect(), nil)
		if err != nil || inv["manaDrinkCount"] != nil {
			t.Fatal("unknown drink count became a zero", err)
		}
		v.ManaDrinkCount = proto.Uint32(0)
		inv, err = observationValue(v.ProtoReflect(), nil)
		if err != nil || inv["manaDrinkCount"] != float64(0) {
			t.Fatal("observed zero drink count lost", err)
		}
		return &actor{vm: vm, sid: sid, obs: o, inv: inv}
	}
	mage, recipient := newActor("22", "42"), newActor("42", "22")

	// Exactly the same reflected read, descriptor and session as the
	// optional toolkit=buddy-actions.spell_toolkit observation binding.
	m, native, cb := friendlyEncounterManager(t)
	cb.world.Self.ClassId = 8
	learned := binary.LittleEndian.AppendUint32([]byte{0, 1, 0}, 5506)
	if _, err := native.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGInitialSpells, Payload: append(learned, 0, 0, 0, 0)}); err != nil {
		t.Fatal(err)
	}
	catalog, _, err := m.observedSession()
	if err != nil {
		t.Fatal(err)
	}
	feed, err := catalog.Catalog.ForMethod("buddy-actions.spell_toolkit")
	if err != nil || feed.Methods[0].Effect != moddisc.EffectRead {
		t.Fatal("toolkit is not a reflected read", err)
	}
	mage.book, err = m.readPolicyObservation(ctx, mage.sid, "buddy-actions.spell_toolkit")
	if err != nil {
		t.Fatal(err)
	}
	spells := mage.book["spells"].([]any)
	if len(spells) != 1 || spells[0].(map[string]any)["createdItemEntry"] != float64(2136) || spells[0].(map[string]any)["powerType"] != float64(0) {
		t.Fatal("learned spell toolkit facts", spells)
	}
	mage.obs["spellbookRevision"] = mage.book["spellbookRevision"]
	tick := func(b *actor, want string) map[string]any {
		t.Helper()
		seq := map[string]any{}
		for _, feed := range []string{"inventory", "toolkit", "encounter"} {
			value := map[string]map[string]any{"inventory": b.inv, "toolkit": b.book, "encounter": b.obs}[feed]
			if value == nil {
				continue
			}
			id, err := b.vm.Enqueue(behavior.Event{Kind: feed + "_observation", Value: value})
			if err != nil {
				t.Fatal(err)
			}
			seq[feed] = fmt.Sprint(id)
		}
		d, err := b.vm.Decide(ctx, map[string]any{"kind": "encounter", "observationSequence": seq["encounter"], "observationSequences": seq})
		if err != nil {
			t.Fatal(err)
		}
		a, _ := d.Output["action"].(map[string]any)
		if want == "" && a == nil {
			return nil
		}
		if a["capability"] != want || a["sessionId"] != b.sid {
			t.Fatalf("wanted %s on %s, got %v, progress %v, cadence %v", want, b.sid, a, d.Output["partyWater"], d.Output["decideCadence"])
		}
		var id uint64
		if want == "create_item" {
			id, err = b.vm.ReserveButtonPress(d)
		} else {
			id, err = b.vm.ReserveAction(d)
		}
		if err != nil {
			t.Fatal(err)
		}
		payload := map[string]any{"capability": want, "policy_request_id": policyActionRequestID(d)}
		outcome := behavior.ActionConfirmed
		switch want {
		case "water_gift_status":
			payload["trade"] = policyGiftView(&tradev1.State{SessionId: b.sid, Phase: "IDLE", GiftTransportWrites: proto.Uint64(0)})
		case "send_party_message":
			outcome, payload["transport_written"] = behavior.ActionSettledUnverified, true
		case "create_item":
			outcome = behavior.ActionUnknown
		}
		_, err = b.vm.Enqueue(behavior.Event{Kind: "action_result", Receipt: &behavior.ActionReceipt{SessionID: b.sid, ActionID: id, Outcome: outcome, Payload: payload}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	deliver := func(from, to *actor, seq string) {
		t.Helper()
		msg := tick(from, "send_party_message")["body"].(string)
		sender, _ := strconv.ParseUint(from.obs["selfGuid"].(string), 10, 64)
		sequence, _ := strconv.ParseUint(seq, 10, 64)
		note := &actionsv1.PartyAddonMessage{Sequence: sequence, SenderGuid: sender, Body: msg, Fields: strings.Split(msg, "|")}
		v, err := observationValue(note.ProtoReflect(), nil)
		if err != nil || v["ageMs"] != float64(0) {
			t.Fatal("fresh zero-age signal lost", err)
		}
		to.obs["party"].(map[string]any)["messages"] = []any{v}
	}
	// The recipient requested before the mage's very first quiet frame.
	delete(recipient.inv, "manaDrinkCount")
	tick(recipient, "")
	recipient.inv["manaDrinkCount"] = float64(0)
	tick(recipient, "water_gift_status")
	deliver(recipient, mage, "1")
	deliver(mage, recipient, "1")
	deliver(recipient, mage, "2")
	tick(mage, "water_gift_status")
	if cast := tick(mage, "create_item"); cast["spellId"] != float64(5506) || cast["targetGuid"] != "22" {
		t.Fatal("wrong conjure", cast)
	}
	tick(mage, "")
	tick(recipient, "")
	if len(mage.vm.Outstanding()) != 1 || mage.vm.Outstanding()[0].Outcome != behavior.ActionUnknown || len(recipient.vm.Outstanding()) != 0 {
		t.Fatal("unknown was replayed, dropped or shared")
	}
}
