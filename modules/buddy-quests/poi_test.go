package buddyquests

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	questsv1 "github.com/agent-wow/agent-wow/modules/buddy-quests/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type poiFixtureBlock struct {
	id, mapID, area, floor, priority, flags uint32
	objective                               int32
	points                                  [][2]int32
}

type poiFixtureQuest struct {
	id     uint32
	blocks []poiFixtureBlock
}

// Mirrors HandleQuestPOIQuery's writer field for field.
func poiFixture(quests ...poiFixtureQuest) []byte {
	u := binary.LittleEndian.AppendUint32
	p := u(nil, uint32(len(quests)))
	for _, q := range quests {
		p = u(u(p, q.id), uint32(len(q.blocks)))
		for _, b := range q.blocks {
			p = u(u(u(u(u(u(u(p, b.id), uint32(b.objective)), b.mapID), b.area), b.floor), b.priority), b.flags)
			p = u(p, uint32(len(b.points)))
			for _, pt := range b.points {
				p = u(u(p, uint32(pt[0])), uint32(pt[1]))
			}
		}
	}
	return p
}

func goldshireWolves() poiFixtureQuest {
	return poiFixtureQuest{id: 33, blocks: []poiFixtureBlock{
		{id: 0, objective: 0, mapID: 0, area: 30, floor: 0, priority: 0, flags: 3, points: [][2]int32{{-9150, -130}, {-9050, -100}, {-9100, 20}}},
		{id: 1, objective: -1, mapID: 0, area: 30, floor: 0, priority: 0, flags: 1, points: [][2]int32{{-8902, -162}}},
	}}
}

func TestDecodeQuestPOIExactLayout(t *testing.T) {
	quests, err := decodeQuestPOI(poiFixture(goldshireWolves(), poiFixtureQuest{id: 783}))
	if err != nil || len(quests) != 2 {
		t.Fatal(quests, err)
	}
	q := quests[0]
	if q.QuestId != 33 || !q.Known || q.BlockCount != 2 || q.BlocksTruncated || len(q.Blocks) != 2 {
		t.Fatal(q)
	}
	b := q.Blocks[0]
	if b.Id != 0 || b.ObjectiveIndex != 0 || b.MapId != 0 || b.AreaId != 30 || b.Flags != 3 || b.PointCount != 3 || b.PointsTruncated || len(b.Points) != 3 || b.Points[0].X != -9150 || b.Points[0].Y != -130 || b.Points[2].Y != 20 {
		t.Fatal(b)
	}
	if turnIn := q.Blocks[1]; turnIn.ObjectiveIndex != -1 || turnIn.Flags != 1 || len(turnIn.Points) != 1 || turnIn.Points[0].X != -8902 {
		t.Fatal("turn-in block", turnIn)
	}
	// Quests without quest_poi rows (or not in the quest log) are sent with a
	// zero block count: known and empty.
	if z := quests[1]; z.QuestId != 783 || !z.Known || z.BlockCount != 0 || len(z.Blocks) != 0 {
		t.Fatal("zero-block quest", z)
	}
	if quests, err := decodeQuestPOI(poiFixture()); err != nil || len(quests) != 0 {
		t.Fatal("empty response", quests, err)
	}
	// Every field is read at its exact offset.
	one := poiFixture(poiFixtureQuest{id: 0x01020304, blocks: []poiFixtureBlock{{id: 5, objective: 2, mapID: 571, area: 488, floor: 1, priority: 7, flags: 9, points: [][2]int32{{1, -2}}}}})
	if want := []byte{1, 0, 0, 0, 4, 3, 2, 1, 1, 0, 0, 0, 5, 0, 0, 0, 2, 0, 0, 0, 0x3b, 2, 0, 0, 0xe8, 1, 0, 0, 1, 0, 0, 0, 7, 0, 0, 0, 9, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0xfe, 0xff, 0xff, 0xff}; !bytes.Equal(one, want) {
		t.Fatalf("fixture bytes % x", one)
	}
	got, err := decodeQuestPOI(one)
	if err != nil || got[0].QuestId != 0x01020304 {
		t.Fatal(got, err)
	}
	if b := got[0].Blocks[0]; b.Id != 5 || b.ObjectiveIndex != 2 || b.MapId != 571 || b.AreaId != 488 || b.Floor != 1 || b.Priority != 7 || b.Flags != 9 || b.Points[0].X != 1 || b.Points[0].Y != -2 {
		t.Fatal(b)
	}
	valid := poiFixture(goldshireWolves())
	for name, payload := range map[string][]byte{
		"empty":            nil,
		"short_count":      {1, 0, 0},
		"count_high":       append(binary.LittleEndian.AppendUint32(nil, 2), valid[4:]...),
		"count_low":        append(binary.LittleEndian.AppendUint32(nil, 0), valid[4:]...),
		"tail":             append(append([]byte(nil), valid...), 0),
		"cut":              valid[:len(valid)-1],
		"zero_quest":       poiFixture(poiFixtureQuest{id: 0}),
		"duplicate_quest":  poiFixture(poiFixtureQuest{id: 7}, poiFixtureQuest{id: 7}),
		"block_count_high": binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 1), 7), 1),
		"huge_count":       binary.LittleEndian.AppendUint32(nil, 0xffffffff),
	} {
		if _, err := decodeQuestPOI(payload); err == nil {
			t.Error(name, "accepted malformed frame")
		}
	}
	// Oversized quests are kept to the bounds and marked truncated.
	big := poiFixtureQuest{id: 9}
	for i := 0; i < maxPOIBlocksPerQuest+2; i++ {
		big.blocks = append(big.blocks, poiFixtureBlock{id: uint32(i), objective: int32(i)})
	}
	for i := 0; i < maxPOIPointsPerBlock+3; i++ {
		big.blocks[0].points = append(big.blocks[0].points, [2]int32{int32(i), int32(-i)})
	}
	got, err = decodeQuestPOI(poiFixture(big))
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if q := got[0]; !q.BlocksTruncated || q.BlockCount != maxPOIBlocksPerQuest+2 || len(q.Blocks) != maxPOIBlocksPerQuest || q.Blocks[maxPOIBlocksPerQuest-1].Id != maxPOIBlocksPerQuest-1 {
		t.Fatal("blocks not bounded", q.BlockCount, len(q.Blocks), q.BlocksTruncated)
	}
	if b := got[0].Blocks[0]; !b.PointsTruncated || b.PointCount != maxPOIPointsPerBlock+3 || len(b.Points) != maxPOIPointsPerBlock || b.Points[maxPOIPointsPerBlock-1].X != maxPOIPointsPerBlock-1 {
		t.Fatal("points not bounded", b.PointCount, len(b.Points), b.PointsTruncated)
	}
	if b := got[0].Blocks[1]; b.PointsTruncated || b.PointCount != 0 {
		t.Fatal(b)
	}
}

func poiRead(t *testing.T, s *Service, ids ...uint32) *questsv1.QuestPoiResponse {
	t.Helper()
	out, err := s.QuestPoi(context.Background(), &questsv1.QuestPoiRequest{QuestIds: ids})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestQueryQuestPOIPressWritesCMSGAndCachesServerReply(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	// Gameplay state is not Go's to veto.
	f.actions.Moving, f.actions.CastPending = true, true
	s.state.ActionInFlight = true
	if st := snapshot(t, s).QuestPoi; st == nil || st.KnownQuests != 0 || st.LastQuery != nil {
		t.Fatal("fresh state claims POI", st)
	}
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error {
		// The server answers in unordered_set order, not request order.
		packet(t, s, opcode.SMSGQuestPoiQueryResponse, poiFixture(poiFixtureQuest{id: 783}, goldshireWolves()))
		return nil
	}
	r := &questsv1.QueryQuestPoiRequest{SessionId: "body-one", RequestId: "poi-1", QuestIds: []uint32{33, 783}}
	out, err := s.QueryQuestPoi(context.Background(), r)
	if err != nil || !out.TransportWritten || !out.ServerResponseReceived {
		t.Fatal(out, err)
	}
	want := []byte{2, 0, 0, 0, 33, 0, 0, 0, 0x0f, 3, 0, 0}
	if len(f.packets) != 1 || f.packets[0].Opcode != 0x1e3 || !bytes.Equal(f.packets[0].Payload, want) {
		t.Fatal("query wire", f.packets)
	}
	if f.acquired != 0 {
		t.Fatal("query acquired an interaction lease")
	}
	if rc := out.Receipt; rc.RequestId != "poi-1" || rc.Sequence != 1 || len(rc.QuestIds) != 2 || !rc.TransportWritten || rc.WriteUnconfirmed || !rc.ResponseReceived {
		t.Fatal(rc)
	}
	st := snapshot(t, s)
	if p := st.QuestPoi; p.KnownQuests != 2 || p.Responses != 1 || p.ReceivedUnixMs == 0 || p.Revision == 0 || p.LastQuery.GetRequestId() != "poi-1" {
		t.Fatal(p)
	}
	got := poiRead(t, s, 783, 34, 33)
	if got.SessionId != "body-one" || len(got.Quests) != 3 || got.Summary.KnownQuests != 2 {
		t.Fatal(got)
	}
	if q := got.Quests[0]; q.QuestId != 783 || !q.Known || len(q.Blocks) != 0 || q.ReceivedUnixMs == 0 {
		t.Fatal("known empty", q)
	}
	if q := got.Quests[1]; q.QuestId != 34 || q.Known || len(q.Blocks) != 0 {
		t.Fatal("unknown", q)
	}
	if q := got.Quests[2]; q.QuestId != 33 || !q.Known || len(q.Blocks) != 2 || q.Blocks[1].ObjectiveIndex != -1 || len(q.Blocks[0].Points) != 3 {
		t.Fatal("known blocks", q)
	}
	// A read returns a copy; the cache is not mutated through it.
	got.Quests[2].Blocks = nil
	if again := poiRead(t, s, 33); len(again.Quests[0].Blocks) != 2 {
		t.Fatal("read aliased the cache")
	}
	// The same request_id is the same press.
	f.onSend = nil
	if again, err := s.QueryQuestPoi(context.Background(), r); err != nil || again.Receipt.Sequence != 1 || len(f.packets) != 1 {
		t.Fatal("replayed request wrote again", again, err)
	}
	// A new press is a new operation, even for already cached quests.
	if next, err := s.QueryQuestPoi(context.Background(), &questsv1.QueryQuestPoiRequest{SessionId: "body-one", RequestId: "poi-2", QuestIds: []uint32{33}}); err != nil || next.Receipt.Sequence != 2 || next.ServerResponseReceived || len(f.packets) != 2 {
		t.Fatal(next, err)
	}
	// A response for a different quest set does not attach to the press.
	packet(t, s, opcode.SMSGQuestPoiQueryResponse, poiFixture(poiFixtureQuest{id: 34}))
	if q := snapshot(t, s).QuestPoi; q.LastQuery.ResponseReceived || q.KnownQuests != 3 {
		t.Fatal(q)
	}
	// A later reply replaces that quest's entry.
	packet(t, s, opcode.SMSGQuestPoiQueryResponse, poiFixture(poiFixtureQuest{id: 33}))
	if got := poiRead(t, s, 33); !got.Quests[0].Known || len(got.Quests[0].Blocks) != 0 || !got.Summary.LastQuery.ResponseReceived {
		t.Fatal(got)
	}
	before := snapshot(t, s).QuestPoi
	packet(t, s, opcode.SMSGQuestPoiQueryResponse, poiFixture(goldshireWolves())[:20])
	if st := snapshot(t, s); st.MalformedPackets != 1 || st.QuestPoi.Revision != before.Revision || st.QuestPoi.Responses != before.Responses {
		t.Fatal("malformed response changed the cache", st)
	}
	if got := poiRead(t, s, 33); len(got.Quests[0].Blocks) != 0 {
		t.Fatal("malformed response partially applied", got)
	}
}

func TestQuestPOICacheIsBounded(t *testing.T) {
	s := NewService(fixture(), "body-one", 1)
	for id := uint32(1); id <= maxPOIQuestsCached+5; id++ {
		packet(t, s, opcode.SMSGQuestPoiQueryResponse, poiFixture(poiFixtureQuest{id: id}))
	}
	st := snapshot(t, s).QuestPoi
	if st.KnownQuests != maxPOIQuestsCached || st.EvictedQuests != 5 || st.Responses != maxPOIQuestsCached+5 {
		t.Fatal(st)
	}
	if got := poiRead(t, s, 1, 5, 6, maxPOIQuestsCached+5); got.Quests[0].Known || got.Quests[1].Known || !got.Quests[2].Known || !got.Quests[3].Known {
		t.Fatal("least recently answered quests were not the ones evicted", got)
	}
}

func TestQueryQuestPOIRefusesOnlyIdentityAndBounds(t *testing.T) {
	f := fixture()
	s := NewService(f, "body-one", 1)
	many := make([]uint32, maxPOIQueryQuests+1)
	for i := range many {
		many[i] = uint32(i + 1)
	}
	for _, r := range []*questsv1.QueryQuestPoiRequest{nil,
		{SessionId: "body-one", QuestIds: []uint32{33}},
		{SessionId: "body-one", RequestId: "bad id", QuestIds: []uint32{33}},
		{SessionId: "body-one", RequestId: "q"},
		{SessionId: "body-one", RequestId: "q", QuestIds: many},
		{SessionId: "body-one", RequestId: "q", QuestIds: []uint32{33, 0}},
		{SessionId: "body-one", RequestId: "q", QuestIds: []uint32{33, 33}},
	} {
		if _, err := s.QueryQuestPoi(context.Background(), r); status.Code(err) != codes.InvalidArgument {
			t.Fatal(r, err)
		}
	}
	if _, err := s.QueryQuestPoi(context.Background(), &questsv1.QueryQuestPoiRequest{SessionId: "replaced", RequestId: "q", QuestIds: []uint32{33}}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal(err)
	}
	if len(f.packets) != 0 {
		t.Fatal("refused press wrote", f.packets)
	}
	// Exactly the server's cap is a valid press.
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error { return nil }
	if out, err := s.QueryQuestPoi(context.Background(), &questsv1.QueryQuestPoiRequest{SessionId: "body-one", RequestId: "cap", QuestIds: many[:maxPOIQueryQuests]}); err != nil || !out.TransportWritten || len(f.packets) != 1 || len(f.packets[0].Payload) != 4+4*maxPOIQueryQuests {
		t.Fatal(out, err)
	}
	for _, ids := range [][]uint32{nil, many, {0}, {7, 7}} {
		if _, err := s.QuestPoi(context.Background(), &questsv1.QuestPoiRequest{QuestIds: ids}); status.Code(err) != codes.InvalidArgument {
			t.Fatal(ids, err)
		}
	}
	f.onSend = func(context.Context, *modv1.SendPacketRequest) error { return errors.New("socket gone") }
	if _, err := s.QueryQuestPoi(context.Background(), &questsv1.QueryQuestPoiRequest{SessionId: "body-one", RequestId: "q-1", QuestIds: []uint32{33}}); err == nil {
		t.Fatal("write error hidden")
	}
	if q := snapshot(t, s).QuestPoi.LastQuery; q.TransportWritten || !q.WriteUnconfirmed || q.Failure != "query_write_outcome_unconfirmed" {
		t.Fatal(q)
	}
}
