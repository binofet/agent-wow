package modrt

import (
	"bytes"
	"context"
	"encoding/binary"
	"strconv"
	"testing"

	buddyworld "github.com/agent-wow/agent-wow/modules/buddy-world"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestPolicyQueriesOneVisibleCreatureAndConsumesTheRealTemplate(t *testing.T) {
	const target = uint64(0xf130002cc3000003)
	const entry = uint32(11459)
	m, actions, callback := friendlyEncounterManager(t)
	w := buddyworld.NewIndependentService(friendlyEncounterSelf)
	scope := instanceEntryScope() // World visit 1 and physical visit 9.
	ctx := context.Background()
	deliver := func(op uint16, data []byte) {
		t.Helper()
		if err := m.PublishObserved(op, data, scope); err != nil {
			t.Fatal(err)
		}
		if _, err := w.OnPacket(ctx, m.nextPacket(m.instances["buddy-world"])); err != nil {
			t.Fatal(err)
		}
	}
	deliver(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	blocks := binary.LittleEndian.AppendUint32(nil, 2)
	blocks = append(blocks, encounterUnitUpdate(friendlyEncounterSelf, true, 4, 0, map[int]uint32{0x17: 1 | (9 << 8), 0x18: 100, 0x20: 100})...)
	blocks = append(blocks, encounterUnitUpdate(target, true, 3, 9, map[int]uint32{3: entry, 0x18: 100, 0x20: 100})...)
	deliver(opcode.SMSGUpdateObject, blocks)
	var err error
	callback.world, err = w.Snapshot(ctx, &worldv1.SnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	worldReads := 0
	differentVisit := false
	conn, err := grpc.NewClient("passthrough:///creature-template-world", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, result any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
			lookup, ok := req.(*worldv1.SnapshotRequest)
			if !ok || method != worldv1.BuddyWorld_Snapshot_FullMethodName || lookup.CreatureGuid != target {
				t.Fatalf("different World lookup %s %+v", method, req)
			}
			worldReads++
			view, err := w.Snapshot(ctx, lookup)
			if differentVisit {
				view.VisitRevision++
			}
			proto.Merge(result.(proto.Message), view)
			return err
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	m.instances["buddy-world"].conn = conn
	writes := 0
	params := instanceEntryAction("query_creature_template")
	params["targetGuid"], params["entry"] = strconv.FormatUint(target, 10), float64(entry)
	policy, err := m.StartPolicy(ctx, idleInteractionPolicy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	step := func() *behavior.ActionReceipt {
		t.Helper()
		current, seq := observeFriendlyEncounter(t, m, policy)
		params["observationSequence"] = seq
		_, receipt, err := policy.Step(current, map[string]any{"request": params}, nil)
		if err != nil || receipt == nil {
			t.Fatal("current policy query", receipt, err)
		}
		return receipt
	}
	remove := false
	m.session.SendScopedPacket = func(ctx context.Context, op uint32, data []byte, bound *modv1.TransportScope) error {
		if op != opcode.CMSGCreatureQuery || !bytes.Equal(data, creaturequery.Request(entry, target)) || !proto.Equal(bound, scope) ||
			modsession.WriteOriginFromContext(ctx).Writer != "lua" || modsession.CreatureTemplateSourceCurrent(ctx, target+1) {
			t.Fatal("wrong payload, visitor or visibility witness", op, data, bound)
		}
		if remove {
			deliver(opcode.SMSGDestroyObject, append(binary.LittleEndian.AppendUint64(nil, target), 0))
		}
		if !modsession.CreatureTemplateSourceCurrent(ctx, target) {
			return modcb.PacketNotDispatchedError("creature left before send")
		}
		writes++
		return nil
	}
	before, err := actions.EncounterObservation(ctx, &emptypb.Empty{})
	if err != nil || len(before.GetCreatureTemplates()) != 0 {
		t.Fatal("template appeared before the receiving client's reply", err, before.GetCreatureTemplates())
	}
	receipt := step()
	if writes != 1 || receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["transport_written"] != true || receipt.Payload["effect_observed"] != false {
		t.Fatal("normal query did not enter its original transport", receipt, writes)
	}
	reply := binary.LittleEndian.AppendUint32(nil, entry)
	reply = append(reply, "Elemental\x00\x00\x00\x00\x00\x00"...)
	tail := make([]byte, 77)
	binary.LittleEndian.PutUint32(tail[4:], 4)
	if _, err := actions.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGCreatureQueryResponse, Payload: append(reply, tail...), TransportScope: scope}); err != nil {
		t.Fatal(err)
	}
	after, err := actions.EncounterObservation(ctx, &emptypb.Empty{})
	if err != nil || after.GetCreatureTemplates()["11459"].GetCreatureType() != 4 || after.GetTargets()[params["targetGuid"].(string)].GetTemplateEntry() != entry {
		t.Fatal("receiving native observation lacked the actual typed spawn", err, after.GetCreatureTemplates())
	}
	remove = true
	receipt = step()
	if writes != 1 || receipt.Outcome != behavior.ActionNotDispatched || receipt.Payload["retryFreshObservation"] != true {
		t.Fatal("later disappearance was allowed through the observed packet fence", receipt, writes)
	}
	receipt = step()
	if writes != 1 || worldReads != 3 || receipt.Outcome != behavior.ActionNotDispatched || receipt.Payload["phase"] != "creature_not_observed" {
		t.Fatal("absent creature was queried", receipt, writes, worldReads)
	}
	differentVisit = true
	receipt = step()
	if writes != 1 || worldReads != 4 || receipt.Outcome != behavior.ActionNotDispatched ||
		receipt.Payload["phase"] != "creature_source_unavailable" || receipt.Payload["retryFreshObservation"] == true {
		t.Fatal("a replaced visit was treated as an absent creature on the current visit", receipt)
	}
}
