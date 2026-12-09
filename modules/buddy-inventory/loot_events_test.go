package buddyinventory

import (
	"context"
	"encoding/binary"
	"testing"

	inventoryv1 "github.com/agent-wow/agent-wow/modules/buddy-inventory/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func lootRollPacket(voter uint64, number, kind, autoPass byte) []byte {
	body := binary.LittleEndian.AppendUint64(nil, 0)
	body = binary.LittleEndian.AppendUint32(body, 2)
	body = binary.LittleEndian.AppendUint64(body, voter)
	body = binary.LittleEndian.AppendUint32(body, rollTestEntry)
	body = binary.LittleEndian.AppendUint32(body, 17)
	body = binary.LittleEndian.AppendUint32(body, 23)
	return append(body, number, kind, autoPass)
}

func itemPushPacket(player uint64, entry, count uint32) []byte {
	body := binary.LittleEndian.AppendUint64(nil, player)
	body = binary.LittleEndian.AppendUint32(body, 0) // looted
	body = binary.LittleEndian.AppendUint32(body, 0) // not created
	body = binary.LittleEndian.AppendUint32(body, 1) // show in chat
	body = append(body, 255)
	body = binary.LittleEndian.AppendUint32(body, 23) // slot
	body = binary.LittleEndian.AppendUint32(body, entry)
	body = binary.LittleEndian.AppendUint32(body, 0)
	body = binary.LittleEndian.AppendUint32(body, 0)
	body = binary.LittleEndian.AppendUint32(body, count)
	return binary.LittleEndian.AppendUint32(body, count)
}

func TestLootEventsRecordEveryMemberRollWinnerItemAndMoney(t *testing.T) {
	service := NewService(nil, "body", 6)
	ctx := context.Background()
	start := binary.LittleEndian.AppendUint64(nil, rollTestGUID)
	for _, word := range []uint32{429, 2, rollTestEntry, 17, 23, 1, 60000} {
		start = binary.LittleEndian.AppendUint32(start, word)
	}
	start = append(start, 15)
	won, wonBody := outcomePacket(true, rollTestGUID, 4)
	passed, passedBody := outcomePacket(false, rollTestGUID+1, 0)
	packets := []struct {
		code uint32
		body []byte
	}{
		{opcode.SMSGLootStartRoll, start},
		{opcode.SMSGLootRoll, lootRollPacket(6, 128, 0, 0)},
		{opcode.SMSGLootRoll, lootRollPacket(4, 0, 0, 0)},
		{opcode.SMSGLootRoll, lootRollPacket(5, 128, 2, 1)},
		{opcode.SMSGLootRoll, lootRollPacket(4, 97, 1, 0)},
		{won, wonBody},
		{passed, passedBody},
		{opcode.SMSGItemPushResult, itemPushPacket(4, rollTestEntry, 1)},
		{opcode.SMSGLootMoneyNotify, []byte{0x39, 0x30, 0, 0, 0}},
		{opcode.SMSGLootRoll, []byte{1, 2, 3}}, // malformed: counted, not recorded
	}
	for _, p := range packets {
		if _, err := service.OnPacket(ctx, &modv1.WorldPacket{Opcode: p.code, Payload: p.body}); err != nil {
			t.Fatal(err)
		}
	}
	feed, err := service.LootEvents(ctx, &inventoryv1.LootEventsRequest{SessionId: "body"})
	if err != nil || feed.LatestSequence != 9 || feed.MalformedPackets != 1 || len(feed.Events) != 9 || feed.SelfGuid != 6 {
		t.Fatalf("feed %v: %v", feed, err)
	}
	want := []struct {
		kind, choice string
		player       uint64
		number       uint32
	}{
		{"roll_started", "", 0, 0}, {"roll_selected", "pass", 6, 0}, {"roll_selected", "need", 4, 0},
		{"roll_selected", "greed", 5, 0}, {"roll_rolled", "need", 4, 97}, {"roll_won", "disenchant", 4, 97},
		{"roll_all_passed", "", 0, 0}, {"item_received", "", 4, 0}, {"money", "", 6, 0},
	}
	for i, w := range want {
		e := feed.Events[i]
		if e.Sequence != uint64(i+1) || e.Kind != w.kind || e.Choice != w.choice || e.PlayerGuid != w.player || e.RollNumber != w.number {
			t.Fatalf("event %d = %v, want %+v", i, e, w)
		}
	}
	if s := feed.Events[0]; s.RollGuid != rollTestGUID || s.MapId != 429 || s.ItemEntry != rollTestEntry || s.CountdownMs != 60000 || s.OfferedMask != 15 {
		t.Fatal("roll start fields", s)
	}
	if !feed.Events[3].AutoPass || feed.Events[7].ItemCount != 1 || feed.Events[8].MoneyCopper != 12345 || !feed.Events[8].MoneyShared {
		t.Fatal("auto-pass, item count or money share lost", feed.Events)
	}
	next, err := service.LootEvents(ctx, &inventoryv1.LootEventsRequest{AfterSequence: 7, Limit: 1})
	if err != nil || len(next.Events) != 1 || next.NextSequence != 8 || next.Events[0].Kind != "item_received" {
		t.Fatal("cursor read", next, err)
	}
	if _, err := service.LootEvents(ctx, &inventoryv1.LootEventsRequest{SessionId: "other"}); err == nil {
		t.Fatal("a different module session accepted the cursor")
	}
	if _, err := service.LootEvents(ctx, &inventoryv1.LootEventsRequest{AfterSequence: 10}); err == nil {
		t.Fatal("a future cursor was accepted")
	}
}

func TestLootEventsReportCursorLossAfterOverflow(t *testing.T) {
	service := NewService(nil, "body", 6)
	for i := 0; i < lootEventCapacity+3; i++ {
		_, _ = service.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGLootMoneyNotify, Payload: []byte{1, 0, 0, 0, 1}})
	}
	feed, err := service.LootEvents(context.Background(), &inventoryv1.LootEventsRequest{Limit: 256})
	if err != nil || !feed.CursorLost || feed.OldestSequence != 4 || feed.Events[0].Sequence != 4 || feed.Events[0].MoneyShared {
		t.Fatal("overflow", err, feed.CursorLost, feed.OldestSequence)
	}
}
