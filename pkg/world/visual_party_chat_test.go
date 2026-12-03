package world

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const visualTestGroupGUID = uint64(0x1f50000000000001)

func visualTestGroup(t *testing.T) []byte {
	t.Helper()
	// Group 1, server counter 7, leader Joel (3), self in subgroup 0.
	group, err := hex.DecodeString("00000000010000000000501f07000000010000004a6f656c00030000000000000001000000030000000000000003000000000000000002000000")
	if err != nil {
		t.Fatal(err)
	}
	return group
}

func visualTestChat(channel byte, sender uint64, text string) []byte {
	body := binary.LittleEndian.AppendUint64([]byte{channel, 7, 0, 0, 0}, sender)
	body = append(body, make([]byte, 12)...)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(text)+1))
	body = append(body, text...)
	return append(body, 0, 2)
}

func visualTestGMChat(body []byte) []byte {
	gm := binary.LittleEndian.AppendUint32(bytes.Clone(body[:17]), 5)
	gm = append(gm, "Joel\x00"...)
	return append(gm, body[17:]...)
}

func visualTestRead(t *testing.T, s *Session, params string) visualEventBatch {
	t.Helper()
	data, err := s.InvokeJSON(context.Background(), "session.visual_events", json.RawMessage(params))
	if err != nil {
		t.Fatal(err)
	}
	var got visualEventBatch
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func visualTestSession(t *testing.T) *Session {
	t.Helper()
	s := &Session{state: State{Status: InWorld, Character: Character{99, "Mira"}}}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.visualParty.reset()
	})
	return s
}

func TestSessionVisualPartyChatFromServerInRealmOrder(t *testing.T) {
	group := visualTestGroup(t)
	party := visualTestChat(2, 3, "Ready é")
	leader := visualTestChat(51, 3, "Pulling now")
	gmLeader := visualTestGMChat(leader)
	emote := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 0}, 99)
	before, after := make(chan struct{}), make(chan struct{})
	start := make(chan struct{})
	s := startTestSession(t, quietTimings(), func(p *testPeer) {
		p.expect(opcode.CMSGPlayerLogin)
		// A roster may arrive during initial world entry.
		p.send(opcode.SMSGGroupList, group)
		p.send(opcode.SMSGLoginVerifyWorld, positionBody(0, 1, 2, 3, 0.5))
		p.sync(5)
		p.send(opcode.SMSGMessagechat, party)
		p.send(opcode.SMSGEmote, emote)
		p.sync(6)
		close(before)
		select {
		case <-start:
		case <-time.After(time.Second):
			t.Error("viewer never opted in")
			return
		}
		p.send(opcode.SMSGMessagechat, party)
		p.send(opcode.SMSGEmote, emote)
		p.send(opcode.SMSGMessagechat, party)
		p.send(opcode.SMSGMessagechat, leader)
		p.send(opcode.SMSGGMMessagechat, gmLeader)
		p.sync(7)
		close(after)
		p.closed()
	})
	wait := func(ready <-chan struct{}) {
		t.Helper()
		select {
		case <-ready:
		case <-time.After(time.Second):
			t.Fatal("realm packets did not reach Core")
		}
	}
	wait(before)
	legacy := visualTestRead(t, s, `{"afterSequence":0}`)
	if legacy.PartyChat || legacy.Party != nil || len(legacy.Events) != 1 || legacy.Events[0].Opcode != opcode.SMSGEmote {
		t.Fatalf("legacy batch: %+v", legacy)
	}
	base := visualTestRead(t, s, `{"includePartyChat":true}`)
	if !base.PartyChat || base.CharacterGUID != 99 || base.Party == nil || *base.Party != (visualParty{GroupGUID: visualTestGroupGUID, Epoch: 1, ServerCounter: 7}) ||
		base.NextSequence != 1 || len(base.Events) != 0 {
		t.Fatalf("opt-in baseline: %+v, party %+v", base, base.Party)
	}
	backfill := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
	if len(backfill.Events) != 1 || backfill.Events[0].Opcode != opcode.SMSGEmote || backfill.Party == nil || backfill.Party.Epoch != base.Party.Epoch {
		t.Fatalf("chat received before opt-in was retained: %+v", backfill.Events)
	}
	close(start)
	wait(after)
	want := []visualEvent{
		{2, opcode.SMSGMessagechat, party}, {3, opcode.SMSGEmote, emote}, {4, opcode.SMSGMessagechat, party},
		{5, opcode.SMSGMessagechat, leader}, {6, opcode.SMSGMessagechat, leader},
	}
	const poll = `{"includePartyChat":true,"afterSequence":1}`
	for range 2 {
		got := visualTestRead(t, s, poll)
		if got.Truncated || got.NextSequence != 6 || len(got.Events) != len(want) {
			t.Fatalf("chat batch: %+v", got)
		}
		for i, event := range got.Events {
			if event.Opcode != want[i].Opcode || event.Sequence != want[i].Sequence || !bytes.Equal(event.Payload, want[i].Payload) {
				t.Fatalf("event %d: got %+v, wanted %+v", i, event, want[i])
			}
		}
	}
	last := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":6}`)
	if len(last.Events) != 0 || last.NextSequence != 6 {
		t.Fatalf("acknowledged cursor replayed events: %+v", last)
	}
	legacy = visualTestRead(t, s, `{"afterSequence":1}`)
	if legacy.PartyChat || legacy.Party != nil || legacy.Truncated || legacy.NextSequence != 2 || len(legacy.Events) != 1 || legacy.Events[0].Opcode != opcode.SMSGEmote {
		t.Fatalf("legacy cursor changed after opt-in: %+v", legacy)
	}
}

// The read log follows socket receipt and precedes delivery to the owner loop.
type visualChatReadBarrier struct {
	slog.Handler
	once     sync.Once
	opcode   uint16
	received chan struct{}
	release  chan struct{}
}

func (*visualChatReadBarrier) Enabled(context.Context, slog.Level) bool { return true }

func (h *visualChatReadBarrier) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "world packet" {
		return nil
	}
	var read, chat bool
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "direction":
			read = attr.Value.String() == "read"
		case "opcode_label":
			chat = attr.Value.String() == opcode.WorldName(uint32(h.opcode))
		}
		return true
	})
	if read && chat {
		h.once.Do(func() {
			close(h.received)
			<-h.release
		})
	}
	return nil
}

func TestSessionVisualPartyChatUsesSocketReceiptLease(t *testing.T) {
	for _, example := range []struct {
		name       string
		op         uint16
		expiredGap bool
	}{
		{"before opt-in", opcode.SMSGMessagechat, false},
		{"expired opt-in", opcode.SMSGGMMessagechat, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			group := visualTestGroup(t)
			old := visualTestChat(2, 3, "before lease")
			current := visualTestChat(2, 3, "inside lease")
			if example.op == opcode.SMSGGMMessagechat {
				old = visualTestGMChat(old)
			}
			ready, sendOld, flushed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			startSender := sync.OnceFunc(func() { close(sendOld) })
			defer startSender()
			barrier := &visualChatReadBarrier{
				Handler: slog.DiscardHandler, opcode: example.op, received: make(chan struct{}), release: make(chan struct{}),
			}
			releaseReader := sync.OnceFunc(func() { close(barrier.release) })
			defer releaseReader()
			conn := peerConnection(t, func(p *testPeer) {
				p.login()
				p.send(opcode.SMSGGroupList, group)
				p.sync(6)
				close(ready)
				<-sendOld
				p.send(example.op, old)
				p.sync(7)
				p.send(opcode.SMSGMessagechat, current)
				p.sync(8)
				close(flushed)
				p.closed()
			})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			s, err := enter(ctx, conn, Realm{1, "Test"}, Character{99, "Mira"}, slog.New(barrier), quietTimings())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-ctx.Done():
					t.Fatal("test realm did not reach the packet barrier")
				}
			}
			wait(ready)
			if example.expiredGap {
				// Install an already elapsed lease so the actual socket receipt
				// occurs during a gap without waiting for the eight-second timer.
				s.mu.Lock()
				s.renewVisualPartyChat(time.Now().Add(-visualPartyPollLifetime - time.Second))
				s.mu.Unlock()
			}
			startSender()
			wait(barrier.received)
			base := visualTestRead(t, s, `{"includePartyChat":true}`)
			wantEpoch := uint64(1)
			if example.expiredGap {
				wantEpoch = 2
			}
			if base.Party == nil || base.Party.Epoch != wantEpoch || base.NextSequence != 0 || len(base.Events) != 0 {
				t.Fatalf("unexpected baseline: %+v, party %+v", base, base.Party)
			}
			releaseReader()
			wait(flushed)
			got := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
			if got.NextSequence != 1 || len(got.Events) != 1 || !bytes.Equal(got.Events[0].Payload, current) {
				t.Fatalf("packet receipt escaped lease boundary: %+v", got)
			}
		})
	}
}

func TestSessionVisualPartyChatScopeAndMalformedInput(t *testing.T) {
	s := visualTestSession(t)
	group := visualTestGroup(t)
	party := visualTestChat(2, 3, "Hello")
	otherSubgroup := bytes.Clone(group)
	otherSubgroup[0], otherSubgroup[34] = 2, 1 // Raid roster, sender in subgroup 1.
	s.observeVisualPartyRoster(opcode.SMSGGroupList, otherSubgroup)
	base := visualTestRead(t, s, `{"includePartyChat":true}`)
	s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
	if got := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`); got.NextSequence != 0 {
		t.Fatalf("another subgroup was relayed: %+v", got)
	}
	s.observeVisualPartyRoster(opcode.SMSGGroupList, group)
	addon, flags, receiver := bytes.Clone(party), bytes.Clone(party), bytes.Clone(party)
	binary.LittleEndian.PutUint32(addon[1:], 0xffffffff)
	flags[13], receiver[17] = 1, 99
	for _, body := range [][]byte{
		visualTestChat(1, 3, "say"), visualTestChat(7, 3, "whisper"), visualTestChat(9, 3, "outbound whisper"),
		visualTestChat(2, 44, "outside roster"), visualTestChat(51, 99, "wrong leader"),
		addon, flags, receiver, party[:len(party)-1], append(bytes.Clone(party), 0),
	} {
		s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: body, receivedAt: time.Now()}, 99)
	}
	s.observeVisualEvent(packet{opcode: opcode.SMSGGMMessagechat, body: party, receivedAt: time.Now()}, 99) // GM name prefix is missing.
	if got := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`); got.NextSequence != 0 || got.Party == nil || base.Party == nil || got.Party.Epoch == base.Party.Epoch {
		t.Fatalf("invalid input advanced the cursor or kept the old subgroup scope: %+v", got)
	}
	var current visualEventBatch
	for _, cause := range []struct {
		op   uint16
		body []byte
	}{
		{opcode.SMSGGroupList, group[:12]}, // Malformed roster invalidates membership.
		{opcode.SMSGGroupSetLeader, []byte("Mira\x00")},
		{opcode.SMSGGroupUninvite, []byte{1}},
		{opcode.SMSGGroupDestroyed, nil},
	} {
		s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
		current = visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
		if current.Party == nil || len(current.Events) != 1 {
			t.Fatalf("valid party line unavailable: %+v", current)
		}
		s.observeVisualPartyRoster(cause.op, cause.body)
		s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
		gone := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
		if gone.Party != nil || len(gone.Events) != 0 || gone.NextSequence != current.NextSequence {
			t.Fatalf("old group visible after opcode %#x: %+v", cause.op, gone)
		}
		s.observeVisualPartyRoster(opcode.SMSGGroupList, group)
		joined := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
		if joined.Party == nil || joined.Party.GroupGUID != visualTestGroupGUID || joined.Party.Epoch <= current.Party.Epoch || len(joined.Events) != 0 {
			t.Fatalf("old chat visible after rejoin: %+v", joined)
		}
	}
	updated := bytes.Clone(group)
	updated[12]++ // An ordinary server counter update does not change membership.
	s.observeVisualPartyRoster(opcode.SMSGGroupList, updated)
	s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: visualTestChat(2, 99, "self echo"), receivedAt: time.Now()}, 99)
	got := visualTestRead(t, s, fmt.Sprintf(`{"includePartyChat":true,"afterSequence":%d}`, current.NextSequence))
	if got.Party == nil || got.Party.ServerCounter != 8 || got.Party.Epoch != current.Party.Epoch+1 || len(got.Events) != 1 {
		t.Fatalf("server counter update lost a current echo: %+v", got)
	}
	other := visualTestSession(t)
	newSession := visualTestRead(t, other, `{"includePartyChat":true}`)
	if !newSession.PartyChat || newSession.Party != nil || newSession.NextSequence != 0 {
		t.Fatalf("another physical session inherited party chat: %+v", newSession)
	}
}

func TestSessionVisualPartyChatOverflowExpiryAndTeardown(t *testing.T) {
	s := visualTestSession(t)
	s.observeVisualPartyRoster(opcode.SMSGGroupList, visualTestGroup(t))
	visualTestRead(t, s, `{"includePartyChat":true}`)
	party := visualTestChat(2, 3, "Hello")
	for range visualEventCapacity + 1 {
		s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
	}
	overflow := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":0}`)
	if !overflow.Truncated || len(overflow.Events) != 0 || overflow.NextSequence != visualEventCapacity+1 {
		t.Fatalf("overflow replayed stale chat: %+v", overflow)
	}
	legacy := visualTestRead(t, s, `{"afterSequence":0}`)
	if legacy.Truncated || legacy.NextSequence != 0 || len(legacy.Events) != 0 {
		t.Fatalf("party overflow affected legacy cursor: %+v", legacy)
	}
	s.mu.Lock()
	s.visualParty.deadline = time.Now().Add(-time.Second)
	s.mu.Unlock()
	s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
	expired := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":64}`)
	if expired.NextSequence != overflow.NextSequence || len(expired.Events) != 0 {
		t.Fatalf("expired opt-in exposed queued/new chat: %+v", expired)
	}
	s.observeVisualEvent(packet{opcode: opcode.SMSGMessagechat, body: party, receivedAt: time.Now()}, 99)
	scope := engine{s: s, phase: InWorld, logout: &logoutOperation{}}
	scope.publish()
	if _, err := s.InvokeJSON(context.Background(), "session.visual_events", json.RawMessage(`{"includePartyChat":true}`)); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("logout allowed visual events: %v", err)
	}
	scope.logout = nil // A rejected logout can resume with an empty chat buffer.
	scope.publish()
	resumed := visualTestRead(t, s, `{"includePartyChat":true,"afterSequence":65}`)
	if len(resumed.Events) != 0 || resumed.NextSequence != 66 {
		t.Fatalf("logout retained queued chat: %+v", resumed)
	}
}
