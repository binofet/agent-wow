package buddyinventory

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Group::SendLootRollWon uses the rolled item GUID and winning player's GUID.
// Group::SendLootAllPassed places the random property before the suffix.
func outcomePacket(won bool, guid, winner uint64) (uint32, []byte) {
	body := binary.LittleEndian.AppendUint64(nil, guid)
	body = binary.LittleEndian.AppendUint32(body, 2)
	body = binary.LittleEndian.AppendUint32(body, rollTestEntry)
	if !won {
		body = binary.LittleEndian.AppendUint32(body, 23)
		return opcode.SMSGLootAllPassed, binary.LittleEndian.AppendUint32(body, 17)
	}
	body = binary.LittleEndian.AppendUint32(body, 17)
	body = binary.LittleEndian.AppendUint32(body, 23)
	body = binary.LittleEndian.AppendUint64(body, winner)
	return opcode.SMSGLootRollWon, append(body, 97, 3)
}

func TestObservedGroupRollResultClosesOnlyItsOffer(t *testing.T) {
	service, fixture, _ := newRollTest(t)
	request := addRollTest(t, service, rollTestGUID, 15)
	other := addRollTest(t, service, rollTestGUID+1, 15)
	op, body := outcomePacket(true, request.RollGuid, 4)
	rollTestPacket(t, service, op, body)
	if _, err := service.Roll(context.Background(), request); err == nil || len(rollTestWrites(fixture)) != 0 {
		t.Fatal("a new vote was admitted after the realm already named the winner", err, rollTestWrites(fixture))
	}
	if _, err := service.Roll(context.Background(), other); err != nil || len(rollTestWrites(fixture)) != 1 {
		t.Fatal("a separate current roll could not receive its single vote", err, rollTestWrites(fixture))
	}
}

func TestGroupRollResultsRetainTheRealmOutcomeAndSeparateOwnVote(t *testing.T) {
	service, fixture, advance := newRollTest(t)
	request := addRollTest(t, service, rollTestGUID, 15)
	if _, err := service.Roll(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	get := func() []*inventoryv1.ObservedRollResult {
		t.Helper()
		result, err := service.RollResults(context.Background(), &emptypb.Empty{})
		if err != nil || result.SessionId != "body" || result.SelfGuid != 6 {
			t.Fatalf("unbound roll result %v: %v", result, err)
		}
		return result.Results
	}
	op, won := outcomePacket(true, rollTestGUID, 4)
	wrong := append([]byte(nil), won...)
	wrong[16]++
	for _, invalid := range [][]byte{won[:33], append(append([]byte(nil), won...), 0), wrong} {
		rollTestPacket(t, service, op, invalid)
	}
	if results := get(); len(results) != 0 {
		t.Fatal("incomplete or mismatched result accepted", results)
	}
	rollTestPacket(t, service, op, won)
	rollTestPacket(t, service, op, won)
	results := get()
	if len(results) != 1 || results[0].RollGuid != request.RollGuid || results[0].OfferRevision != request.ExpectedOfferRevision ||
		results[0].VisitId != 1 || results[0].MapId != 389 || results[0].LootSlot != 2 || results[0].ItemEntry != rollTestEntry ||
		results[0].WinnerGuid != 4 || results[0].RollNumber != 97 || results[0].WinningChoice != "disenchant" ||
		results[0].AllPassed || results[0].Conflicting {
		t.Fatal("incorrect winning result", results)
	}
	if r := receiptRollTest(t, readRollTest(t, service), request.RequestId); !r.TransportWritten || r.ServerVoteObserved {
		t.Fatal("another player's win changed the evidence for our own vote", r)
	}
	rollTestPacket(t, service, opcode.SMSGLootRoll, rollTestEcho(6, rollTestEntry, 17, 23, 0, 0, 0))
	if r := receiptRollTest(t, readRollTest(t, service), request.RequestId); !r.ServerVoteObserved {
		t.Fatal("the actual later own vote echo was lost", r)
	}

	second := addRollTest(t, service, rollTestGUID+1, 15)
	third := addRollTest(t, service, rollTestGUID+2, 15)
	advance(61 * time.Second)
	op, all := outcomePacket(false, second.RollGuid, 0)
	rollTestPacket(t, service, op, all)
	results = get()
	if len(results) != 2 || results[1].RollGuid != second.RollGuid || !results[1].AllPassed || results[1].WinnerGuid != 0 || results[1].WinningChoice != "" {
		t.Fatal("the actual all-passed result after the vote deadline was lost", results)
	}
	// A contradictory authoritative result never silently changes the first winner.
	op, conflicting := outcomePacket(true, request.RollGuid, 5)
	rollTestPacket(t, service, op, conflicting)
	rollTestPacket(t, service, opcode.SMSGNewWorld, rollTestEntryPacket())
	op, stale := outcomePacket(true, third.RollGuid, 4)
	rollTestPacket(t, service, op, stale)
	results = get()
	if len(results) != 2 || !results[0].Conflicting || results[0].WinnerGuid != 4 || !results[1].AllPassed || len(rollTestWrites(fixture)) != 1 {
		t.Fatal("a replacement or cross-visit result changed custody", results, rollTestWrites(fixture))
	}
}
