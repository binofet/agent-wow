package buddybattleground

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	battlegroundv1 "github.com/agent-wow/agent-wow/modules/buddy-battleground/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeSession struct {
	sent []*modv1.SendPacketRequest
	err  error
}

func (f *fakeSession) SendPacket(_ context.Context, r *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	f.sent = append(f.sent, r)
	return &emptypb.Empty{}, f.err
}

// le builds a little-endian payload from typed fields, mirroring the server's
// `data << uintN(...)` sequence.
func le(fields ...any) []byte {
	var out []byte
	for _, f := range fields {
		switch v := f.(type) {
		case uint8:
			out = append(out, v)
		case uint16:
			out = binary.LittleEndian.AppendUint16(out, v)
		case uint32:
			out = binary.LittleEndian.AppendUint32(out, v)
		case int32:
			out = binary.LittleEndian.AppendUint32(out, uint32(v))
		case uint64:
			out = binary.LittleEndian.AppendUint64(out, v)
		default:
			panic("unsupported field")
		}
	}
	return out
}

// statusHeader follows BattlegroundMgr::BuildBattlegroundStatusPacket for
// Warsong Gulch (type 2), bracket 10-19, instance 7.
func statusHeader(slot, statusID uint32) []byte {
	return le(slot, uint8(0), uint8(0), uint32(2), uint16(0x1F90), uint8(10), uint8(19), uint32(7), uint8(0), statusID)
}

func newTestService(session packetSender) (*Service, *time.Time) {
	clock := time.Unix(1000, 0)
	s := NewService(session, "sid", 91)
	s.now = func() time.Time { return clock }
	return s, &clock
}

func feed(t *testing.T, s *Service, op uint32, payload []byte) *battlegroundv1.StateResponse {
	t.Helper()
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	state, err := s.State(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestStatusLifecycle(t *testing.T) {
	s, clock := newTestService(nil)
	state := feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 1), le(uint32(45000), uint32(3000))...))
	slot := state.Slots[0]
	if slot.Status != battlegroundv1.SlotStatus_WAIT_QUEUE || slot.BgTypeId != 2 || slot.MinLevel != 10 || slot.MaxLevel != 19 ||
		slot.ClientInstanceId != 7 || slot.AverageWaitMs != 45000 || slot.TimeInQueueMs != 3000 {
		t.Fatalf("queued slot = %v", slot)
	}

	state = feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 2), le(uint32(489), uint64(0), uint32(60000))...))
	*clock = clock.Add(1500 * time.Millisecond)
	state, _ = s.State(context.Background(), &emptypb.Empty{})
	slot = state.Slots[0]
	if slot.Status != battlegroundv1.SlotStatus_WAIT_JOIN || slot.MapId != 489 || slot.InviteExpiresMs != 60000 || slot.AgeMs != 1500 {
		t.Fatalf("invited slot = %v", slot)
	}

	state = feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 3), le(uint32(489), uint64(0), uint32(0), uint32(90000), uint8(1))...))
	slot = state.Slots[0]
	if slot.Status != battlegroundv1.SlotStatus_IN_PROGRESS || slot.AutoLeaveMs != 0 || slot.ElapsedMs != 90000 || !slot.AllianceTeam {
		t.Fatalf("running slot = %v", slot)
	}
	// The server signals a finished match as IN_PROGRESS with 120000 ms to auto-leave.
	state = feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 3), le(uint32(489), uint64(0), uint32(120000), uint32(900000), uint8(0))...))
	if slot = state.Slots[0]; slot.AutoLeaveMs != 120000 || slot.AllianceTeam {
		t.Fatalf("ended slot = %v", slot)
	}

	state = feed(t, s, opcode.SMSGBattlefieldStatus, le(uint32(0), uint64(0)))
	if slot = state.Slots[0]; slot.Status != battlegroundv1.SlotStatus_NONE || slot.BgTypeId != 0 || len(state.Slots) != 1 {
		t.Fatalf("empty slot = %v", state.Slots)
	}
	// A second queue slot is kept separately.
	state = feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(1, 1), le(uint32(1), uint32(2))...))
	if len(state.Slots) != 2 || state.Slots[1].QueueSlot != 1 {
		t.Fatalf("slots = %v", state.Slots)
	}
}

func TestMalformedAndUnknownPacketsAreCountedNotFatal(t *testing.T) {
	s, _ := newTestService(nil)
	queued := append(statusHeader(0, 1), le(uint32(1), uint32(2))...)
	for _, payload := range [][]byte{nil, queued[:len(queued)-1], append(queued, 0), le(uint32(0), uint64(5))} {
		feed(t, s, opcode.SMSGBattlefieldStatus, payload)
	}
	state := feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 9), 1, 2, 3))
	if state.MalformedPackets != 4 || state.IgnoredPackets != 1 || len(state.Slots) != 0 {
		t.Fatalf("malformed=%d ignored=%d slots=%v", state.MalformedPackets, state.IgnoredPackets, state.Slots)
	}
	if state = feed(t, s, opcode.SMSGGroupList, nil); state.IgnoredPackets != 2 {
		t.Fatalf("ignored=%d", state.IgnoredPackets)
	}
	// An arena scoreboard is a different layout and is ignored, not misread.
	if state = feed(t, s, opcode.MSGPVPLogData, le(uint8(1), uint32(0))); state.IgnoredPackets != 3 || state.Scoreboard != nil {
		t.Fatalf("arena scoreboard: %v", state)
	}
}

func TestScoreboardWarsongGulch(t *testing.T) {
	s, _ := newTestService(nil)
	// Battleground::BuildPvPLogDataPacket with BattlegroundWGScore objectives.
	running := le(uint8(0), uint8(0), uint32(2),
		uint64(91), uint32(3), uint32(7), uint32(2), uint32(40), uint32(15000), uint32(200), uint32(2), uint32(1), uint32(0),
		uint64(205), uint32(0), uint32(1), uint32(4), uint32(0), uint32(900), uint32(22000), uint32(2), uint32(0), uint32(2))
	state := feed(t, s, opcode.MSGPVPLogData, running)
	board := state.Scoreboard
	if !board.Known || board.Ended || len(board.Players) != 2 {
		t.Fatalf("board = %v", board)
	}
	p := board.Players[0]
	if p.Guid != 91 || p.KillingBlows != 3 || p.HonorableKills != 7 || p.Deaths != 2 || p.BonusHonor != 40 ||
		p.DamageDone != 15000 || p.HealingDone != 200 || len(p.Objectives) != 2 || p.Objectives[0] != 1 || p.Objectives[1] != 0 {
		t.Fatalf("player = %v", p)
	}
	if q := board.Players[1]; q.HealingDone != 22000 || q.Objectives[1] != 2 {
		t.Fatalf("player = %v", q)
	}
	ended := le(uint8(0), uint8(1), uint8(1), uint32(0))
	if board = feed(t, s, opcode.MSGPVPLogData, ended).Scoreboard; !board.Ended || board.Winner != 1 || len(board.Players) != 0 {
		t.Fatalf("ended board = %v", board)
	}
	// Truncated rows and absurd counts leave the last good scoreboard in place.
	for _, bad := range [][]byte{running[:len(running)-4], le(uint8(0), uint8(0), uint32(81)), le(uint8(0), uint8(2), uint32(0))} {
		if state = feed(t, s, opcode.MSGPVPLogData, bad); !state.Scoreboard.Ended {
			t.Fatalf("bad packet replaced scoreboard: %x", bad)
		}
	}
	if state.MalformedPackets != 3 {
		t.Fatalf("malformed=%d", state.MalformedPackets)
	}
}

func TestWorldStates(t *testing.T) {
	s, _ := newTestService(nil)
	// An update before any init is still kept: the id/value pair is a fact.
	state := feed(t, s, opcode.SMSGUpdateWorldState, le(int32(1581), int32(1)))
	if state.WorldStates.Known || state.WorldStates.Values[1581] != 1 {
		t.Fatalf("early update = %v", state.WorldStates)
	}
	// WorldStatePackets.cpp: map, zone, area, u16 count, pairs. WSG ids: 1581/1582
	// captures, 2338/2339 flag state, 4248 minutes remaining.
	init := le(int32(489), int32(3277), int32(0), uint16(4), int32(1581), int32(0), int32(1582), int32(2), int32(2339), int32(1), int32(4248), int32(25))
	state = feed(t, s, opcode.SMSGInitWorldStates, init)
	ws := state.WorldStates
	if !ws.Known || ws.MapId != 489 || ws.ZoneId != 3277 || len(ws.Values) != 4 || ws.Values[1582] != 2 || ws.Values[4248] != 25 {
		t.Fatalf("init = %v", ws)
	}
	state = feed(t, s, opcode.SMSGUpdateWorldState, le(int32(2339), int32(2)))
	state = feed(t, s, opcode.SMSGUpdateWorldState, le(int32(9999), int32(-1)))
	if ws = state.WorldStates; ws.Values[2339] != 2 || ws.Values[9999] != -1 || len(ws.Values) != 5 {
		t.Fatalf("updates = %v", ws)
	}
	// Count that disagrees with the payload length is rejected whole.
	bad := append([]byte(nil), init...)
	bad[12] = 5
	if state = feed(t, s, opcode.SMSGInitWorldStates, bad); state.MalformedPackets != 1 || len(state.WorldStates.Values) != 5 {
		t.Fatalf("bad init applied: %v", state)
	}
	// A zone change replaces the previous zone's values.
	state = feed(t, s, opcode.SMSGInitWorldStates, le(int32(1), int32(1637), int32(0), uint16(0)))
	if ws = state.WorldStates; ws.MapId != 1 || len(ws.Values) != 0 {
		t.Fatalf("replaced = %v", ws)
	}
}

func TestJoinResultSpiritTimeAndHonor(t *testing.T) {
	s, _ := newTestService(nil)
	state := feed(t, s, opcode.SMSGGroupJoinedBattleground, le(int32(-2)))
	if r := state.LastJoinResult; !r.Known || r.Result != -2 {
		t.Fatalf("join result = %v", r)
	}
	if state = feed(t, s, opcode.SMSGGroupJoinedBattleground, le(int32(-9), uint64(0))); state.LastJoinResult.Result != -9 {
		t.Fatalf("join result with guid = %v", state.LastJoinResult)
	}
	guide := uint64(0xF130003345000123)
	state = feed(t, s, opcode.SMSGAreaSpiritHealerTime, le(guide, uint32(17500)))
	if sp := state.SpiritHealer; !sp.Known || sp.GuideGuid != guide || sp.NextResurrectMs != 17500 {
		t.Fatalf("spirit = %v", sp)
	}
	for i := 0; i < maxHonorCredits+3; i++ {
		state = feed(t, s, opcode.SMSGPVPCredit, le(uint32(10), uint64(200+i), uint32(5)))
	}
	if len(state.HonorCredits) != maxHonorCredits || state.HonorTotal != uint64(10*(maxHonorCredits+3)) ||
		state.HonorCredits[0].Sequence != 4 || state.HonorCredits[0].VictimGuid != 203 {
		t.Fatalf("credits = %d total=%d first=%v", len(state.HonorCredits), state.HonorTotal, state.HonorCredits[0])
	}
}

func TestPressesEncodeAzerothCoreLayouts(t *testing.T) {
	session := &fakeSession{}
	s, _ := newTestService(session)
	ctx := context.Background()
	guide := uint64(0xF130003345000123)
	calls := []struct {
		name   string
		run    func() (*battlegroundv1.ActionResponse, error)
		opcode uint32
		hex    string
	}{
		// HandleBattlemasterJoinOpcode: u64 guid, u32 bgTypeId, u32 instanceId, u8 joinAsGroup.
		{"join own guid", func() (*battlegroundv1.ActionResponse, error) {
			return s.QueueJoin(ctx, &battlegroundv1.QueueJoinRequest{SessionId: "sid", OperationId: "a", BgTypeId: 2})
		}, opcode.CMSGBattlemasterJoin, "5b00000000000000" + "02000000" + "00000000" + "00"},
		{"join group at battlemaster", func() (*battlegroundv1.ActionResponse, error) {
			return s.QueueJoin(ctx, &battlegroundv1.QueueJoinRequest{SessionId: "sid", BgTypeId: 2, InstanceId: 3, AsGroup: true, BattlemasterGuid: guide})
		}, opcode.CMSGBattlemasterJoin, "23010045330030f1" + "02000000" + "03000000" + "01"},
		// HandleBattleFieldPortOpcode: u8 arenaType, u8, u32 bgTypeId, u16 0x1F90, u8 action.
		{"enter", func() (*battlegroundv1.ActionResponse, error) {
			return s.Port(ctx, &battlegroundv1.PortRequest{SessionId: "sid", BgTypeId: 2, Enter: true})
		}, opcode.CMSGBattlefieldPort, "0000" + "02000000" + "901f" + "01"},
		{"leave queue", func() (*battlegroundv1.ActionResponse, error) {
			return s.Port(ctx, &battlegroundv1.PortRequest{SessionId: "sid", BgTypeId: 2})
		}, opcode.CMSGBattlefieldPort, "0000" + "02000000" + "901f" + "00"},
		{"leave battleground", func() (*battlegroundv1.ActionResponse, error) {
			return s.Leave(ctx, &battlegroundv1.LeaveRequest{SessionId: "sid", BgTypeId: 2})
		}, opcode.CMSGLeaveBattlefield, "0000" + "02000000" + "901f"},
		{"scoreboard", func() (*battlegroundv1.ActionResponse, error) {
			return s.RequestScoreboard(ctx, &battlegroundv1.ScoreboardRequest{SessionId: "sid"})
		}, opcode.MSGPVPLogData, ""},
		{"spirit queue", func() (*battlegroundv1.ActionResponse, error) {
			return s.SpiritHealerQueue(ctx, &battlegroundv1.SpiritHealerRequest{SessionId: "sid", GuideGuid: guide})
		}, opcode.CMSGAreaSpiritHealerQueue, "23010045330030f1"},
		{"spirit query", func() (*battlegroundv1.ActionResponse, error) {
			return s.SpiritHealerQuery(ctx, &battlegroundv1.SpiritHealerRequest{SessionId: "sid", GuideGuid: guide})
		}, opcode.CMSGAreaSpiritHealerQuery, "23010045330030f1"},
	}
	for i, call := range calls {
		response, err := call.run()
		if err != nil || !response.TransportWritten || response.AttemptSequence != uint64(i+1) {
			t.Fatalf("%s: response=%v err=%v", call.name, response, err)
		}
		sent := session.sent[i]
		if sent.Opcode != call.opcode || hex.EncodeToString(sent.Payload) != call.hex {
			t.Fatalf("%s: opcode=%#x payload=%x", call.name, sent.Opcode, sent.Payload)
		}
	}
}

// AGENTS.md: a repeated press is a new operation, and no state of the queue or
// of an earlier uncertain press may suppress it.
func TestRepeatedPressesAreNeverSuppressed(t *testing.T) {
	session := &fakeSession{}
	s, _ := newTestService(session)
	ctx := context.Background()
	join := &battlegroundv1.QueueJoinRequest{SessionId: "sid", OperationId: "q1", BgTypeId: 2}
	// Already queued, by the server's own word.
	feed(t, s, opcode.SMSGBattlefieldStatus, append(statusHeader(0, 1), le(uint32(1), uint32(2))...))
	if _, err := s.QueueJoin(ctx, join); err != nil {
		t.Fatal(err)
	}
	session.err = errors.New("callback lost")
	if _, err := s.QueueJoin(ctx, join); err == nil {
		t.Fatal("a failed callback must be reported")
	}
	session.err = nil
	join.OperationId = "q3"
	if _, err := s.QueueJoin(ctx, join); err != nil {
		t.Fatal(err)
	}
	// Entering with no invitation observed is still transmitted.
	if _, err := s.Port(ctx, &battlegroundv1.PortRequest{SessionId: "sid", OperationId: "p1", BgTypeId: 2, Enter: true}); err != nil {
		t.Fatal(err)
	}
	if len(session.sent) != 4 {
		t.Fatalf("sent %d packets, want 4", len(session.sent))
	}
	state, _ := s.State(ctx, &emptypb.Empty{})
	got := ""
	for _, a := range state.Attempts {
		got += a.OperationId + ":" + a.Transport + " "
	}
	if got != "q1:WRITTEN q1:UNKNOWN q3:WRITTEN p1:WRITTEN " || state.Attempts[1].Error == "" {
		t.Fatalf("attempts = %q", got)
	}
}

func TestPressRequiresThisSessionAndShape(t *testing.T) {
	session := &fakeSession{}
	s, _ := newTestService(session)
	ctx := context.Background()
	bad := []func() error{
		func() error {
			_, err := s.QueueJoin(ctx, &battlegroundv1.QueueJoinRequest{SessionId: "other", BgTypeId: 2})
			return err
		},
		func() error { _, err := s.QueueJoin(ctx, &battlegroundv1.QueueJoinRequest{BgTypeId: 2}); return err },
		func() error {
			_, err := s.QueueJoin(ctx, &battlegroundv1.QueueJoinRequest{SessionId: "sid"})
			return err
		},
		func() error {
			_, err := s.Port(ctx, &battlegroundv1.PortRequest{SessionId: "sid", BgTypeId: 2, ArenaType: 256})
			return err
		},
		func() error {
			_, err := s.SpiritHealerQueue(ctx, &battlegroundv1.SpiritHealerRequest{SessionId: "sid"})
			return err
		},
		func() error { _, err := s.Leave(ctx, nil); return err },
	}
	for i, call := range bad {
		if call() == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
	if len(session.sent) != 0 {
		t.Fatalf("sent %d packets for invalid requests", len(session.sent))
	}
	unattached, _ := newTestService(nil)
	if _, err := unattached.RequestScoreboard(ctx, &battlegroundv1.ScoreboardRequest{SessionId: "sid"}); err == nil {
		t.Fatal("missing session callback must be reported")
	}
}
