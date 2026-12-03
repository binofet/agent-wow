package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func partyNamesFixture(t *testing.T) livePartyNames {
	t.Helper()
	var party livePartyNames
	if err := json.Unmarshal([]byte(`{"sessionId":"current","group":{"known":true,"inGroup":true,"members":[{"guid":"3","name":"Joel"},{"guid":"4","name":"Nixwick"},{"guid":"99","name":"Absent"},{"guid":"17379390962022744065","name":"Wrongkind"}]}}`), &party); err != nil {
		t.Fatal(err)
	}
	return party
}

func TestLivePartyNamesMatchObservedBodiesAndRemoval(t *testing.T) {
	b := &liveBuddy{session: "current"}
	frame := liveFrame{actor: ViewCharacter{GUID: 1, Name: "Arlen", Race: 1, Class: 5}, scene: sceneFixture(t)}
	world := &worldWire{}
	party := partyNamesFixture(t)
	b.publishNames(world, frame, party, nil)
	if len(world.liveNames) != 3 || world.liveNames[3].Name != "Joel" || world.liveNames[4].Name != "Nixwick" {
		t.Fatal("observed roster not joined", world.liveNames)
	}
	if c := world.liveNames[3]; c.Race != 1 || c.Gender != 1 || c.Class != 1 {
		t.Fatal("name lost observed appearance", c)
	}
	for _, id := range []uint64{0, 99, 17379390962022744065} {
		if err := world.liveNameQuery(binary.LittleEndian.AppendUint64(nil, id)); err != nil {
			t.Fatal(err)
		} // no connection: any accidental write fails
	}
	if err := world.liveNameQuery([]byte{3}); err != nil {
		t.Fatal(err)
	}
	delete(frame.scene, 3)
	b.publishNames(world, frame, party, nil)
	if _, ok := world.liveNames[3]; ok {
		t.Fatal("removed body retained name")
	}
	party.SessionID = "replacement"
	b.publishNames(world, frame, party, nil)
	if len(world.liveNames) != 1 || world.liveNames[1].Name != "Arlen" {
		t.Fatal("foreign roster leaked names")
	}
	party = partyNamesFixture(t)
	party.Group.InGroup = false
	b.publishNames(world, frame, party, nil)
	if len(world.liveNames) != 1 {
		t.Fatal("departed roster retained names")
	}
	party = partyNamesFixture(t)
	party.Group.Members[1].Name = "Bad\x00Name"
	b.publishNames(world, frame, party, nil)
	if len(world.liveNames) != 1 {
		t.Fatal("invalid name admitted")
	}
	frame.scene = nil
	party = partyNamesFixture(t)
	b.publishNames(world, frame, party, nil)
	if len(world.liveNames) != 1 {
		t.Fatal("other-map bodies retained names")
	}
}

func TestLivePartyNameQueryWireAndConcurrentRefresh(t *testing.T) {
	b := &liveBuddy{session: "current"}
	frame := liveFrame{actor: ViewCharacter{GUID: 1, Name: "Arlen", Race: 1, Class: 5}, scene: sceneFixture(t)}
	party := partyNamesFixture(t)
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	world := &worldWire{Conn: server}
	b.publishNames(world, frame, party, nil)
	const count = 100
	done := make(chan error, 1)
	go func() {
		for range count {
			if _, err := handleViewerRequest(world, opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, 3)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	refreshed := make(chan struct{})
	go func() {
		for range count {
			b.publishNames(world, frame, party, nil)
		}
		close(refreshed)
	}()
	wire := worldconn.New(client)
	expected := append(packedGUID(3), 0)
	expected = append(expected, "Joel"...)
	expected = append(expected, 0, 0, 1, 1, 1, 0)
	for range count {
		op, body, err := wire.ReadPacket()
		if err != nil || op != opcode.SMSGNameQueryResponse || !bytes.Equal(body, expected) {
			t.Fatalf("name packet %x %x %v", op, body, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-refreshed
}

type namesRoundTrip func(*http.Request) (*http.Response, error)

func (f namesRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLivePartyNamesWaitForSourceSessionGuard(t *testing.T) {
	var methods []string
	b := &liveBuddy{url: "http://127.0.0.1/rpc", session: "current", character: ViewCharacter{GUID: 1, Name: "Arlen"}}
	b.client = &http.Client{Transport: namesRoundTrip(func(r *http.Request) (*http.Response, error) {
		var req struct{ Method string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		methods = append(methods, req.Method)
		var result string
		switch req.Method {
		case "session.visual_events":
			result = `{}`
		case "buddy-party.state":
			result = `{"sessionId":"current","group":{"known":true,"inGroup":true,"members":[{"guid":"3","name":"Joel"}]}}`
		case "buddy-world.snapshot":
			result = `{"self":{"guid":"1"}}`
		case "session.describe":
			result = `{"sessionId":"replacement","characterGuid":"1"}`
		default:
			t.Fatalf("unexpected write/read %s", req.Method)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":` + result + `}`)), Header: make(http.Header)}, nil
	})}
	world := &worldWire{}
	if err := b.send(context.Background(), world); !errors.Is(err, errBuddySessionChanged) {
		t.Fatalf("session guard %v", err)
	}
	if len(world.liveNames) != 0 {
		t.Fatal("published names before guard")
	}
	if strings.Join(methods, ",") != "session.visual_events,buddy-party.state,buddy-world.snapshot,session.describe" {
		t.Fatal("unexpected observation/guard order", methods)
	}
}
