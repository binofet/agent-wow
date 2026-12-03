package main

import (
	"bytes"
	"encoding/json"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestObservedGearAndPackedEnchantsInSelfAndSceneWire(t *testing.T) {
	c := observedGearCharacter(t)
	pose := ViewPose{MapID: 429, X: 1}
	for _, fields := range []map[int]uint32{
		readViewTestFields(t, liveSelfCreate(c, pose, 0)[80:]),
		readViewTestFields(t, liveSelfValues(c)[5+len(packedGUID(c.GUID)):]),
		readViewTestFields(t, (liveSceneUnit{pose: pose, character: c, player: true, scale: 1}).create(0)[8+len(packedGUID(c.GUID))+30+36:]),
	} {
		for index, want := range map[int]uint32{0x139: 19019, 0x13a: 18548588, 0x11b: 0, 0x11c: 0, 0x13c: 0, 0x96: 3072} {
			if got, ok := fields[index]; !ok || got != want {
				t.Fatalf("wire field%x=%d known%v want%d", index, got, ok, want)
			}
		}
		if _, ok := fields[0x13b]; ok {
			t.Fatal("unknown entry invented for independently known enchant")
		}
	}
	empty := uint32(0)
	c = withObservedVisibleItems(c, &liveAppearance{VisibleItems: []liveVisibleItem{{Slot: 15, EntryID: &empty, PackedEnchantment: &empty}}})
	fields := readViewTestFields(t, liveSelfValues(c)[5+len(packedGUID(c.GUID)):])
	if got, ok := fields[0x139]; !ok || got != 0 {
		t.Fatal("entry clear lost")
	}
	if got, ok := fields[0x13a]; !ok || got != 0 {
		t.Fatal("enchant clear lost")
	}
}

func TestLiveSelfPublicVisibleFieldsOverrideLegacyEquipment(t *testing.T) {
	b := &liveBuddy{url: "http://127.0.0.1/rpc", session: "current", character: ViewCharacter{GUID: 1, Name: "Arlen"}}
	b.client = &http.Client{Transport: namesRoundTrip(func(r *http.Request) (*http.Response, error) {
		var request struct{ Method string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		result := `{"sessionId":"current","characterGuid":"1"}`
		if request.Method == "buddy-world.snapshot" {
			result = `{"self":{"guid":"1","present":true,"mapKnown":true,"mapId":429,"positionKnown":true,"x":1,"raceId":1,"classId":5,"appearance":{"genderKnown":true,"playerFlags":3072,"visibleItems":[{"slot":15,"entryId":0,"packedEnchantment":18548588}]}},"selfEquipment":[{"slot":15,"slotKnown":true,"metadataKnown":true,"itemGuid":"900","entry":19019}]}`
		} else if request.Method != "session.describe" {
			t.Fatalf("unexpected RPC %s", request.Method)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":` + result + `}`)), Header: make(http.Header)}, nil
	})}
	frame, err := b.sample(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !frame.actor.VisibleItemsKnown[15] || frame.actor.VisibleItems[15] != 0 || !frame.actor.VisibleEnchantmentsKnown[15] || frame.actor.VisibleEnchantments[15] != 18548588 || !frame.actor.PlayerFlagsKnown || frame.actor.PlayerFlags != 3072 {
		t.Fatal("public words lost to legacy entry fallback", frame.actor)
	}
}

func TestLiveNearbyGearDeltaSendsValuesOnSameIdentity(t *testing.T) {
	old := liveSceneUnit{pose: ViewPose{MapID: 429, X: 1}, character: observedGearCharacter(t), player: true, scale: 1}
	next := old
	next.character.VisibleItems[15] = 0
	next.character.VisibleEnchantments[15] = 0
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	done := make(chan error, 1)
	go func() {
		done <- sendLiveScene(&worldWire{Conn: server}, map[uint64]liveSceneUnit{3: old}, map[uint64]liveSceneUnit{3: next}, &liveSequence{started: time.Now()})
	}()
	op, body, err := worldconn.New(client).ReadPacket()
	if err != nil || op != opcode.SMSGUpdateObject || body[4] != 0 || !bytes.Equal(body[5:7], packedGUID(3)) {
		t.Fatalf("gear delta changed identity/create: %x %x %v", op, body, err)
	}
	fields := readViewTestFields(t, body[7:])
	if value, known := fields[0x139]; !known || value != 0 {
		t.Fatal("item clear missing")
	}
	if value, known := fields[0x13a]; !known || value != 0 {
		t.Fatal("enchant clear missing")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
