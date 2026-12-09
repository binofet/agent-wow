package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

type fakeFeedRPC struct {
	mu      sync.Mutex
	calls   map[string]int
	methods map[string]func(params map[string]any) (any, int)
}

func (f *fakeFeedRPC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string
		Params map[string]any
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.calls[req.Method]++
	handler := f.methods[req.Method]
	f.mu.Unlock()
	reply := map[string]any{"jsonrpc": "2.0", "id": 1}
	if handler == nil {
		reply["error"] = map[string]any{"code": -32601}
	} else if result, code := handler(req.Params); code != 0 {
		reply["error"] = map[string]any{"code": code}
	} else {
		reply["result"] = result
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func feedTestBuddy(t *testing.T, rpc *fakeFeedRPC) *liveBuddy {
	server := httptest.NewServer(rpc)
	t.Cleanup(server.Close)
	return &liveBuddy{url: server.URL, client: server.Client(), session: "s1",
		character: ViewCharacter{GUID: 91, Name: "Eviljoel"}}
}

func feedPartyState(map[string]any) (any, int) {
	return map[string]any{"sessionId": "s1", "group": map[string]any{"known": true, "inGroup": true,
		"members": []any{map[string]any{"guid": "92", "name": "Evilarlen"}, map[string]any{"guid": "94", "name": "Evilrook"}}}}, 0
}

func readFeedLines(t *testing.T, viewer *worldconn.Conn, conn net.Conn, n int) []string {
	t.Helper()
	var lines []string
	for len(lines) < n {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		op, body, err := viewer.ReadPacket()
		if err != nil {
			t.Fatalf("after %q: %v", lines, err)
		}
		if op != opcode.SMSGMessagechat || len(body) < 30 || body[0] != chatSystem {
			t.Fatalf("feed wrote %#x %x", op, body)
		}
		size := binary.LittleEndian.Uint32(body[25:])
		if int(size)+30 != len(body) || body[29+size-1] != 0 {
			t.Fatalf("malformed system line %x", body)
		}
		lines = append(lines, string(body[29:29+size-1]))
	}
	return lines
}

func TestEventFeedRendersChatAndEveryLootEventFromTheTail(t *testing.T) {
	var mu sync.Mutex
	chat := []map[string]any{{"sequence": "1", "text": "old system line"}}
	loot := []map[string]any{{"sequence": "1", "kind": "money", "moneyCopper": 5}}
	rpc := &fakeFeedRPC{calls: map[string]int{}, methods: map[string]func(map[string]any) (any, int){
		"buddy-party.state": feedPartyState,
		"buddy-chat.poll": func(p map[string]any) (any, int) {
			mu.Lock()
			defer mu.Unlock()
			after := p["afterSequence"].(string)
			var out []map[string]any
			next := after
			for _, m := range chat {
				if m["sequence"].(string) > after {
					out = append(out, m)
					next = m["sequence"].(string)
				}
			}
			return map[string]any{"messages": out, "nextSequence": next, "latestSequence": chat[len(chat)-1]["sequence"], "sessionId": "chat"}, 0
		},
		"buddy-inventory.loot_events": func(p map[string]any) (any, int) {
			mu.Lock()
			defer mu.Unlock()
			if s, ok := p["sessionId"]; ok && s != "inv" {
				return nil, -32000
			}
			after := p["afterSequence"].(string)
			var out []map[string]any
			next := after
			for _, e := range loot {
				if e["sequence"].(string) > after {
					out = append(out, e)
					next = e["sequence"].(string)
				}
			}
			return map[string]any{"sessionId": "inv", "events": out, "nextSequence": next, "latestSequence": loot[len(loot)-1]["sequence"]}, 0
		},
	}}
	buddy := feedTestBuddy(t, rpc)
	server, client := net.Pipe()
	defer client.Close()
	world := &worldWire{Conn: server}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- buddy.sendEventFeed(ctx, world, true) }()
	time.Sleep(700 * time.Millisecond) // first poll binds both cursors at the tail
	mu.Lock()
	chat = append(chat,
		map[string]any{"sequence": "2", "channel": "PARTY", "senderGuid": "92", "text": "shown by the party sideband"},
		map[string]any{"sequence": "3", "channel": "WHISPER", "senderGuid": "95", "text": "come here\x07"},
		map[string]any{"sequence": "4", "text": "All your items repaired."},
	)
	item := map[string]any{"itemEntry": 18352, "itemTemplateKnown": true, "itemName": "Petrified Bark Shield", "itemQuality": 3}
	with := func(fields map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range item {
			out[k] = v
		}
		for k, v := range fields {
			out[k] = v
		}
		return out
	}
	loot = append(loot,
		with(map[string]any{"sequence": "2", "kind": "roll_started", "offeredMask": 7, "countdownMs": 60000}),
		with(map[string]any{"sequence": "3", "kind": "roll_selected", "playerGuid": "92", "choice": "need"}),
		with(map[string]any{"sequence": "4", "kind": "roll_selected", "playerGuid": "94", "choice": "pass"}),
		with(map[string]any{"sequence": "5", "kind": "roll_rolled", "playerGuid": "92", "choice": "need", "rollNumber": 57}),
		with(map[string]any{"sequence": "6", "kind": "roll_won", "playerGuid": "92", "choice": "need", "rollNumber": 57}),
		with(map[string]any{"sequence": "7", "kind": "roll_all_passed"}),
		with(map[string]any{"sequence": "8", "kind": "item_received", "playerGuid": "91", "itemCount": 2}),
		map[string]any{"sequence": "9", "kind": "money", "moneyCopper": 12345, "moneyShared": true},
	)
	mu.Unlock()
	viewer := worldconn.New(client)
	lines := readFeedLines(t, viewer, client, 10)
	cancel()
	server.Close()
	<-done
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"|Hplayer:Player 95|h[Player 95]|h whispers Eviljoel: come here ",
		"All your items repaired.",
		"Loot roll started: |cff0070dd|Hitem:18352:0:0:0:0:0:0:0:0:0|h[Petrified Bark Shield]|h|r (Pass/Need/Greed, 60s)",
		"[Evilarlen]|h has selected Need for: ",
		"[Evilrook]|h passed on: ",
		"Need Roll - 57 for |cff0070dd|Hitem:18352",
		"[Evilarlen]|h won: |cff0070dd|Hitem:18352:0:0:0:0:0:0:0:0:0|h[Petrified Bark Shield]|h|r (Need 57)",
		"Everyone passed on: ",
		"You receive loot: |cff0070dd|Hitem:18352:0:0:0:0:0:0:0:0:0|h[Petrified Bark Shield]|h|rx2.",
		"Your share of the loot is 1 Gold, 23 Silver, 45 Copper.",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	for _, unwanted := range []string{"old system line", "shown by the party sideband", "You loot 5 Copper"} {
		if strings.Contains(all, unwanted) {
			t.Errorf("feed replayed %q", unwanted)
		}
	}
}

func TestEventFeedFallsBackToOlderRollAndLootObservations(t *testing.T) {
	var mu sync.Mutex
	offers := []any{}
	results := []any{}
	receipts := []any{}
	money, recent := "100", []any{map[string]any{"itemId": 1, "count": 1}}
	rpc := &fakeFeedRPC{calls: map[string]int{}, methods: map[string]func(map[string]any) (any, int){
		"buddy-party.state": feedPartyState,
		"buddy-chat.poll": func(map[string]any) (any, int) {
			return map[string]any{"nextSequence": "0", "latestSequence": "0", "sessionId": "chat"}, 0
		},
		"buddy-inventory.rolls": func(map[string]any) (any, int) {
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"offers": offers, "receipts": receipts,
				"metadata": []any{map[string]any{"itemId": 17414, "name": "Gloves", "quality": 2}}}, 0
		},
		"buddy-inventory.roll_results": func(map[string]any) (any, int) {
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"results": results}, 0
		},
		"buddy-loot.state": func(map[string]any) (any, int) {
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"moneyAwardedNotified": money, "recentItems": recent}, 0
		},
	}}
	buddy := feedTestBuddy(t, rpc)
	server, client := net.Pipe()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- buddy.sendEventFeed(ctx, &worldWire{Conn: server}, false) }()
	time.Sleep(700 * time.Millisecond)
	mu.Lock()
	offers = []any{map[string]any{"rollGuid": "7", "itemEntry": 17414, "itemCount": 1, "remainingMs": "59000", "offeredMask": 7}}
	receipts = []any{map[string]any{"requestId": "a", "rollGuid": "7", "choice": "greed", "serverVoteObserved": true}}
	results = []any{map[string]any{"rollGuid": "7", "itemEntry": 17414, "allPassed": true}}
	money = "350"
	recent = []any{map[string]any{"itemId": 1, "count": 1}, map[string]any{"itemId": 17414, "count": 1}}
	mu.Unlock()
	lines := readFeedLines(t, worldconn.New(client), client, 5)
	cancel()
	server.Close()
	<-done
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"Loot roll started: |cff1eff00|Hitem:17414:0:0:0:0:0:0:0:0:0|h[Gloves]|h|r (Pass/Need/Greed, 59s)",
		"Eviljoel has selected Greed for: ",
		"Everyone passed on: |cff1eff00|Hitem:17414",
		"You loot 2 Silver, 50 Copper",
		"You receive loot: |cff1eff00|Hitem:17414",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	if rpc.calls["buddy-inventory.loot_events"] != 1 {
		t.Fatal("missing loot_events was probed more than once", rpc.calls)
	}
	for method := range rpc.calls {
		if !strings.HasPrefix(method, "buddy-") || strings.Contains(method, ".roll\"") || method == "buddy-inventory.roll" {
			t.Fatal("feed called a non-observation method", method)
		}
	}
}

func TestNewRecentItemsAndSystemChatLayout(t *testing.T) {
	if got := newRecentItems([]string{"a", "b", "c"}, []string{"b", "c", "d", "e"}); len(got) != 2 || got[0] != 2 {
		t.Fatal(got)
	}
	if got := newRecentItems([]string{"a"}, []string{"a"}); len(got) != 0 {
		t.Fatal(got)
	}
	body := systemChat("hi")
	want := []byte{0, 0, 0, 0, 0}
	want = append(want, make([]byte, 20)...)
	want = append(binary.LittleEndian.AppendUint32(want, 3), 'h', 'i', 0, 0)
	if !bytes.Equal(body, want) {
		t.Fatalf("%x", body)
	}
}
