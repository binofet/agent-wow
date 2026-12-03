package world

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSessionVisualEventsCapturesSelfPacketsInRealmOrder(t *testing.T) {
	emote := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 0}, 99)
	channelStart := []byte{1, 99, 52, 1, 0, 0, 0xe8, 3, 0, 0}
	channelUpdate := []byte{1, 99, 0, 0, 0, 0}
	spellStart := []byte{1, 99, 1, 99, 1, 2, 8, 0, 0, 2, 8, 0, 0, 0xdc, 5, 0, 0, 2, 0, 0, 0, 1, 99, 25, 0, 0, 0}
	spellGo := []byte{1, 99, 1, 99, 1, 2, 8, 0, 0, 0, 9, 0, 0, 12, 0, 0, 0, 1, 99, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 1, 99, 25, 0, 0, 0}
	want := []visualEvent{
		{1, opcode.SMSGEmote, emote},
		{2, opcode.SMSGSpellStart, spellStart},
		{3, opcode.SMSGSpellGo, spellGo},
		{4, opcode.MSGChannelStart, channelStart},
		{5, opcode.MSGChannelUpdate, channelUpdate},
	}
	delivered := make(chan struct{})
	s := startTestSession(t, quietTimings(), func(p *testPeer) {
		p.login()
		p.send(opcode.SMSGMessagechat, []byte("ordinary chat payload"))
		p.send(opcode.SMSGEmote, binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 0}, 100))
		for _, event := range want {
			p.send(event.Opcode, event.Payload)
		}
		p.sync(6) // The response proves the owner processed the preceding packets.
		close(delivered)
		p.closed()
	})
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("world peer did not finish sending")
	}
	ctx := context.Background()
	baseline, err := s.InvokeJSON(ctx, "session.visual_events", json.RawMessage(`{}`))
	if err != nil || string(baseline) != `{"characterGuid":"99","nextSequence":5,"truncated":false,"events":[]}` {
		t.Fatalf("baseline: %s, %v", baseline, err)
	}
	data, err := s.InvokeJSON(ctx, "session.visual_events", json.RawMessage(`{"afterSequence":0}`))
	if err != nil {
		t.Fatal(err)
	}
	var got visualEventBatch
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.CharacterGUID != 99 || got.NextSequence != 5 || got.Truncated || len(got.Events) != len(want) {
		t.Fatalf("unexpected batch: %+v", got)
	}
	for i, event := range got.Events {
		if event.Sequence != want[i].Sequence || event.Opcode != want[i].Opcode || !bytes.Equal(event.Payload, want[i].Payload) {
			t.Fatalf("event %d: %+v, want %+v", i, event, want[i])
		}
	}
}

func TestSessionVisualEventsBoundsHistoryAndOwnsPayload(t *testing.T) {
	s := &Session{state: State{Status: InWorld, Character: Character{GUID: 99}}}
	body := binary.LittleEndian.AppendUint64(make([]byte, 4), 99)
	for id := uint32(1); id <= visualEventCapacity+2; id++ {
		binary.LittleEndian.PutUint32(body, id)
		s.observeVisualEvent(packet{opcode: opcode.SMSGEmote, body: body}, 99)
	}
	clear(body)
	after := uint64(1)
	batch, err := s.visualEventSnapshot(&after, false)
	if err != nil || !batch.Truncated || len(batch.Events) != visualEventCapacity || batch.NextSequence != visualEventCapacity+2 {
		t.Fatalf("bounded batch: %+v, %v", batch, err)
	}
	for i, event := range batch.Events {
		want := uint64(i + 3)
		if event.Sequence != want || binary.LittleEndian.Uint32(event.Payload) != uint32(want) {
			t.Fatalf("event %d: %+v, wanted sequence and payload ID %d", i, event, want)
		}
	}
	after = batch.NextSequence - 2
	batch, err = s.visualEventSnapshot(&after, false)
	if err != nil || batch.Truncated || len(batch.Events) != 2 || batch.Events[0].Sequence != after+1 {
		t.Fatalf("incremental batch: %+v, %v", batch, err)
	}
	for _, params := range []string{`{"afterSequence":67}`, `{"afterSequence":-1}`, `{"extra":0}`, `[]`, `{} {}`} {
		if _, err := s.InvokeJSON(context.Background(), "session.visual_events", json.RawMessage(params)); status.Code(err) != codes.InvalidArgument {
			t.Errorf("params %s: expected invalid argument, got %v", params, err)
		}
	}
	s.state.Status = Closed
	if _, err := s.InvokeJSON(context.Background(), "session.visual_events", nil); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("ended session: expected failed precondition, got %v", err)
	}
}

func TestVisualSpellRejectsPrivateAndMalformedShapes(t *testing.T) {
	groundProjectile := []byte{1, 99, 1, 99, 1, 2, 8, 0, 0, 0x20, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0x40, 0, 0, 0, 0, 0}
	groundProjectile = append(groundProjectile, make([]byte, 20)...)
	if !validVisualEvent(opcode.SMSGSpellGo, groundProjectile, 99) {
		t.Fatal("valid ground spell with projectile visual was excluded")
	}
	for i := range groundProjectile {
		if validVisualEvent(opcode.SMSGSpellGo, groundProjectile[:i], 99) {
			t.Errorf("truncation accepted at length %d", i)
		}
	}
	for _, tc := range []struct {
		name  string
		index int
		value byte
	}{
		{"item caster", 1, 100},
		{"other caster", 3, 100},
		{"unknown cast flag", 12, 0x80},
		{"target string", 20, 0x20},
		{"nonzero ground suffix", len(groundProjectile) - 1, 1},
	} {
		body := bytes.Clone(groundProjectile)
		body[tc.index] = tc.value
		if validVisualEvent(opcode.SMSGSpellGo, body, 99) {
			t.Errorf("accepted %s", tc.name)
		}
	}
	if validVisualEvent(opcode.SMSGSpellGo, append(groundProjectile, 0), 99) {
		t.Error("accepted an overlong spell")
	}
	if validVisualEvent(opcode.MSGChannelUpdate, []byte{1, 100, 0, 0, 0, 0}, 99) {
		t.Error("accepted another caster's channel")
	}
}
