package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const testPartyGUID = 0x1f5000000000000a

func liveChatRoster(t *testing.T) livePartyNames {
	t.Helper()
	var party livePartyNames
	raw := fmt.Sprintf(`{"sessionId":"current","group":{"known":true,"inGroup":true,"groupGuid":"%d","serverCounter":12,"members":[{"guid":"1","name":"Arlen"},{"guid":"3","name":"Joel"},{"guid":"4","name":"Nixwick","subgroup":1}]}}`, testPartyGUID)
	if err := json.Unmarshal([]byte(raw), &party); err != nil {
		t.Fatal(err)
	}
	return party
}

func liveTestChat(channel byte, language uint32, sender uint64, text string) []byte {
	body := binary.LittleEndian.AppendUint32([]byte{channel}, language)
	body = binary.LittleEndian.AppendUint64(body, sender)
	body = binary.LittleEndian.AppendUint32(body, 0)
	body = binary.LittleEndian.AppendUint64(body, 0)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(text)+1))
	body = append(body, text...)
	return append(body, 0, 0)
}

func TestLivePartyChatCurrentScopeAndWire(t *testing.T) {
	party := liveChatRoster(t)
	scope := &livePartyScope{GroupGUID: testPartyGUID, Epoch: 1, ServerCounter: 12}
	for _, test := range []struct {
		name  string
		scope livePartyScope
	}{
		{"unknown epoch", livePartyScope{GroupGUID: testPartyGUID, ServerCounter: 12}},
		{"other group", livePartyScope{GroupGUID: testPartyGUID + 1, Epoch: 1, ServerCounter: 12}},
		{"changed roster", livePartyScope{GroupGUID: testPartyGUID, Epoch: 1, ServerCounter: 13}},
		{"other subgroup", livePartyScope{GroupGUID: testPartyGUID, Epoch: 1, ServerCounter: 12, Subgroup: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if members := test.scope.senders(party, "current", 1); members != nil {
				t.Fatalf("stale scope produced senders: %v", members)
			}
		})
	}
	if scope.senders(party, "replacement", 1) != nil {
		t.Fatal("accepted a replaced source session")
	}
	senders := scope.senders(party, "current", 1)
	if len(senders) != 2 {
		t.Fatalf("incorrect subgroup: %v", senders)
	}

	line := liveTestChat(2, 7, 3, "Ready for the next pull.")
	leader := liveTestChat(51, 7, 1, "Ready for the next pull.")
	batch := liveVisualBatch{PartyChat: true, Events: []liveVisualEvent{
		{1, opcode.SMSGMessagechat, liveTestChat(7, 7, 3, "private")},
		{2, opcode.SMSGMessagechat, liveTestChat(2, 0xffffffff, 3, "addon")},
		{3, opcode.SMSGMessagechat, liveTestChat(2, 7, 4, "outside subgroup")},
		{4, opcode.SMSGMessagechat, liveTestChat(2, 7, 99, "not a member")},
		{5, opcode.SMSGMessagechat, []byte{2}},
		{6, opcode.SMSGMessagechat, line},
		{7, opcode.SMSGMessagechat, line},
		{8, opcode.SMSGMessagechat, leader},
	}}
	if err := batch.send(&worldWire{}, nil, false); err != nil {
		t.Fatalf("sent chat with no current membership: %v", err)
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	done := make(chan error, 1)
	world := &worldWire{Conn: server}
	go func() {
		done <- batch.send(world, senders, false)
		_ = server.Close()
	}()
	wire := worldconn.New(client)
	universalLine := liveTestChat(2, 0, 3, "Ready for the next pull.")
	universalLeader := liveTestChat(51, 0, 1, "Ready for the next pull.")
	for _, expected := range [][]byte{universalLine, universalLine, universalLeader} {
		kind, body, err := wire.ReadPacket()
		if err != nil || kind != opcode.SMSGMessagechat || !bytes.Equal(body, expected) {
			t.Fatalf("stock party chat: opcode=%x body=%x error=%v", kind, body, err)
		}
	}
	if _, _, err := wire.ReadPacket(); err != io.EOF {
		t.Fatalf("extra chat packet or read failure: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLivePartyChatCrossesMapWithoutPreviousMapVisuals(t *testing.T) {
	party := liveChatRoster(t)
	scope := &livePartyScope{GroupGUID: testPartyGUID, Epoch: 1, ServerCounter: 12}
	line := liveTestChat(2, 7, 3, "Meet at the entrance.")
	batch := liveVisualBatch{PartyChat: true, Events: []liveVisualEvent{
		{11, opcode.SMSGEmote, make([]byte, 12)},
		{12, opcode.SMSGMessagechat, line},
	}}
	if !batch.hasPartyChat() {
		t.Fatal("transfer batch lost its chat")
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	done := make(chan error, 1)
	go func() {
		done <- batch.send(&worldWire{Conn: server}, scope.senders(party, "current", 1), true)
		_ = server.Close()
	}()
	wire := worldconn.New(client)
	kind, body, err := wire.ReadPacket()
	if err != nil || kind != opcode.SMSGMessagechat || !bytes.Equal(body, liveTestChat(2, 0, 3, "Meet at the entrance.")) {
		t.Fatalf("transfer party chat: opcode=%x body=%x error=%v", kind, body, err)
	}
	if _, _, err := wire.ReadPacket(); err != io.EOF {
		t.Fatalf("prior-map visual leaked or read failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLivePartyChatRequiresCurrentCoreEpochDespiteStalePartyRoster(t *testing.T) {
	group := liveChatRoster(t)
	epoch := uint64(3)
	identity := "current"
	events := liveVisualBatch{CharacterGUID: "1", NextSequence: 21, PartyChat: true,
		Party: &livePartyScope{GroupGUID: testPartyGUID, Epoch: 2, ServerCounter: 12}}
	var requests []string
	b := &liveBuddy{session: identity, url: "http://127.0.0.1/rpc", character: ViewCharacter{GUID: 1}}
	b.client = &http.Client{Transport: namesRoundTrip(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Method string
			Params liveVisualRequest
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		requests = append(requests, req.Method)
		var result string
		switch req.Method {
		case "session.visual_events":
			if !req.Params.IncludePartyChat || req.Params.AfterSequence != nil {
				t.Fatal("verification must request metadata only")
			}
			result = fmt.Sprintf(`{"characterGuid":"1","partyChat":true,"nextSequence":22,"party":{"groupGuid":"%d","epoch":%d,"serverCounter":12,"subgroup":0}}`, testPartyGUID, epoch)
		case "session.describe":
			result = fmt.Sprintf(`{"sessionId":%q,"characterGuid":"1"}`, identity)
		default:
			t.Fatalf("unexpected request: %s", req.Method)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":` + result + `}`))}, nil
	})}
	ctx := context.Background()
	members, err := b.authorizePartyChat(ctx, events, group)
	if err != nil || len(members) != 0 || len(requests) != 1 {
		t.Fatalf("stale module roster overrode Core: %v, %v, %v", members, err, requests)
	}
	epoch = 2
	if members, err = b.authorizePartyChat(ctx, events, group); err != nil || len(members) != 2 {
		t.Fatalf("current core and roster rejected: %v, %v", members, err)
	}
	identity = "other"
	if members, err = b.authorizePartyChat(ctx, events, group); err != errBuddySessionChanged || len(members) != 0 {
		t.Fatalf("replacement accepted at final check: %v, %v", members, err)
	}
}

func TestLivePartyCursorStartsAtTailAndDropsOldEpoch(t *testing.T) {
	var requests []liveVisualRequest
	var next uint64 = 10
	var sequence uint64
	var epoch uint64 = 2
	b := &liveBuddy{
		url: "http://127.0.0.1/rpc", character: ViewCharacter{GUID: 1}, partyChat: true,
		client: &http.Client{Transport: namesRoundTrip(func(r *http.Request) (*http.Response, error) {
			var req struct{ Params liveVisualRequest }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				return nil, err
			}
			requests = append(requests, req.Params)
			response := liveVisualBatch{CharacterGUID: "1", PartyChat: true, NextSequence: next,
				Party: &livePartyScope{GroupGUID: testPartyGUID, Epoch: epoch}}
			if sequence != 0 {
				response.Events = []liveVisualEvent{{Sequence: sequence}}
			}
			raw, err := json.Marshal(response)
			if err != nil {
				return nil, err
			}
			body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":` + string(raw) + `}`)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
		})},
	}
	ctx := context.Background()
	cursor := b.openVisualEvents(ctx)
	if !cursor.partyChat || cursor.after != 10 || !requests[0].IncludePartyChat || requests[0].AfterSequence != nil {
		t.Fatal("party cursor did not negotiate at the tail")
	}
	next, sequence = 11, 11
	if !cursor.commit(cursor.poll(ctx, b)) || *requests[1].AfterSequence != 10 {
		t.Fatal("current party batch was not committed")
	}
	if batch := cursor.poll(ctx, b); batch.CharacterGUID != "" {
		t.Fatal("accepted repeated sequence")
	}
	next, sequence, epoch = 12, 12, 3
	if cursor.commit(cursor.poll(ctx, b)) || cursor.after != 12 {
		t.Fatal("new epoch did not start at its tail")
	}
	next, sequence = 13, 13
	if !cursor.commit(cursor.poll(ctx, b)) {
		t.Fatal("subsequent new-epoch line was not admitted")
	}
}

func TestLivePartyCursorRetriesTransientNegotiation(t *testing.T) {
	const legacy = `{"jsonrpc":"2.0","id":1,"result":{"characterGuid":"1","nextSequence":10}}`
	const party = `{"jsonrpc":"2.0","id":1,"result":{"characterGuid":"1","nextSequence":20,"partyChat":true}}`
	for _, test := range []struct {
		name      string
		firstCode int
		retry     bool
	}{
		{"source briefly unavailable", -32000, true},
		{"older visual API", -32602, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			b := &liveBuddy{
				url: "http://127.0.0.1/rpc", character: ViewCharacter{GUID: 1}, partyChat: true,
				client: &http.Client{Transport: namesRoundTrip(func(r *http.Request) (*http.Response, error) {
					calls++
					var req struct{ Params liveVisualRequest }
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						return nil, err
					}
					var reply string
					switch calls {
					case 1:
						if !req.Params.IncludePartyChat || req.Params.AfterSequence != nil {
							t.Fatal("negotiation did not ask for the party tail")
						}
						reply = fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"error":{"code":%d}}`, test.firstCode)
					case 2:
						if req.Params.IncludePartyChat {
							t.Fatal("fallback requested chat")
						}
						reply = legacy
					case 3:
						if !test.retry || !req.Params.IncludePartyChat || req.Params.AfterSequence != nil {
							t.Fatal("invalid negotiation retry")
						}
						reply = party
					default:
						t.Fatal("unexpected extra request")
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(reply))}, nil
				})},
			}
			ctx := context.Background()
			cursor := b.openVisualEvents(ctx)
			if !cursor.enabled || cursor.partyChat || cursor.after != 10 || (!cursor.partyRetryAt.IsZero()) != test.retry {
				t.Fatalf("incorrect visuals-only fallback: %+v", cursor)
			}
			if test.retry {
				cursor.negotiatePartyChat(ctx, b)
				if !cursor.partyChat || !cursor.partyRetryAt.IsZero() || cursor.after != 20 {
					t.Fatalf("retry did not switch to the new party tail: %+v", cursor)
				}
			}
		})
	}
}

func TestLivePartyChatNameUsesCurrentRosterForUnseenSender(t *testing.T) {
	b := &liveBuddy{session: "current"}
	party := liveChatRoster(t)
	scope := &livePartyScope{GroupGUID: testPartyGUID, Epoch: 1, ServerCounter: 12}
	frame := liveFrame{actor: ViewCharacter{GUID: 1, Name: "Arlen", Race: 1, Class: 5}}
	world := &worldWire{}
	b.publishNames(world, frame, party, scope.senders(party, b.session, 1))
	if name := world.liveNames[3]; name.Name != "Joel" || name.Race != 0 || name.Class != 0 {
		t.Fatalf("missing scoped party name or invented appearance: %+v", name)
	}
	b.publishNames(world, frame, party, nil)
	if _, ok := world.liveNames[3]; ok {
		t.Fatal("party-only name escaped its current roster scope")
	}
}
