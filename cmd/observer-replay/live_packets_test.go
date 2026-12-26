package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// packetSource is an observation input that also carries packets.
func packetSource(t *testing.T, starting, later string) *liveBuddy {
	t.Helper()
	return movingPacketSource(t, starting, later, 0, new(atomic.Int32))
}

// movingPacketSource puts the character that many yards further in every sample, and counts the samples.
func movingPacketSource(t *testing.T, starting, later string, step int, samples *atomic.Int32) *liveBuddy {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params struct{ Start bool }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := `{"sessionId":"take","characterGuid":"1","observationOnly":true,"packets":true}`
		switch req.Method {
		case "buddy-world.snapshot":
			result = fmt.Sprintf(`{"self":{"guid":"1","characterName":"Arlen","present":true,"mapKnown":true,"mapId":349,"positionKnown":true,
				"x":%d,"y":-458,"z":-43,"raceId":1,"classId":5,"level":40,"health":739,"maxHealth":900,
				"knownSpells":[585],"actionButtons":[[0,0,585]]}}`, 1019+step*int(samples.Add(1)-1))
		case packetsMethod:
			rows := later
			if req.Params.Start {
				rows = starting
			}
			result = `{"nowMs":5000,"rows":[` + rows + `]}`
			if !req.Params.Start {
				later = ""
			}
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":` + result + `}`))
	}))
	t.Cleanup(server.Close)
	buddy, err := openLiveBuddy(t.Context(), server.Listener.Addr().(*net.TCPAddr).Port, ViewCharacter{Name: "Arlen", GUID: 1}, "take", true)
	if err != nil {
		t.Fatal(err)
	}
	return buddy
}

func packetJSON(number, at int, op uint16, body []byte) string {
	return fmt.Sprintf(`{"n":%d,"atMs":%d,"opcode":%d,"payload":%q}`, number, at, op, base64.StdEncoding.EncodeToString(body))
}

func TestPacketFeedStartsFromThePictureAndRelaysTheServersOwnPackets(t *testing.T) {
	character := ViewCharacter{GUID: 1, Race: 1, Class: 5}
	create := liveSelfCreate(character, ViewPose{MapID: 349, X: 1019, Y: -458, Z: -43}, 0)
	shot := []byte("a cast with its target and ammunition")
	buddy := packetSource(t, packetJSON(1, 0, opcode.SMSGLoginSettimespeed, make([]byte, 12))+","+
		packetJSON(2, 0, opcode.SMSGUpdateObject, create), packetJSON(3, 5000, opcode.SMSGSpellGo, shot))
	server, client := net.Pipe()
	defer client.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- buddy.send(ctx, &worldWire{Conn: server}) }()
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	wire := worldconn.New(client)
	var seen []uint16
	for {
		op, body, err := wire.ReadPacket()
		if err != nil {
			t.Fatal(err, seen)
		}
		seen = append(seen, uint16(op))
		if uint16(op) == opcode.SMSGSpellGo {
			if string(body) != string(shot) {
				t.Fatal("the cast was changed on the way")
			}
			break
		}
	}
	cancel()
	go func() { // Let a write in flight finish.
		for {
			if _, _, err := wire.ReadPacket(); err != nil {
				return
			}
		}
	}()
	if err := <-done; err == nil {
		t.Fatal("the feed ended without a reason")
	}
	want := []uint16{opcode.SMSGLoginVerifyWorld, opcode.SMSGInitialSpells, opcode.SMSGActionButtons,
		opcode.SMSGLoginSettimespeed, opcode.SMSGUpdateObject, opcode.SMSGClientControlUpdate, opcode.SMSGTimeSyncReq}
	if len(seen) < len(want) || !slices.Equal(seen[:len(want)], want) {
		t.Fatalf("order %#x", seen)
	}
}

// midFlight is the rest of a flight: this many points ahead on a curve, and what is left of its time.
func midFlight(guid uint64, points int, left uint32) []byte {
	le := binary.LittleEndian
	packet := liveSplinePrefix(guid, liveWorldPosition(ViewPose{MapID: 349, X: 1019, Y: -458, Z: 60})[4:16], 7)
	packet = append(packet, 0)
	packet = le.AppendUint32(packet, 0x42000)
	packet = le.AppendUint32(packet, left)
	packet = le.AppendUint32(packet, uint32(points))
	for i := range points {
		packet = append(packet, liveWorldPosition(ViewPose{MapID: 349, X: 1119 + float32(i)*100, Y: -458, Z: 60})[4:16]...)
	}
	return packet
}

func TestPacketFeedLeavesAFlightJoinedMidwayToItsPath(t *testing.T) {
	character := ViewCharacter{GUID: 1, Race: 1, Class: 5}
	picture := packetJSON(1, 0, opcode.SMSGUpdateObject, liveSelfCreate(character, ViewPose{MapID: 349, X: 1019, Y: -458, Z: 60}, 0))
	flight, foreign := midFlight(1, 3, 60000), midFlight(7, 3, 60000)
	for name, test := range map[string]struct {
		starting, later string
		want            []byte
		hops            bool
	}{
		"in the picture":  {picture + "," + packetJSON(2, 0, opcode.SMSGMonsterMove, flight), "", flight, false},
		"after it":        {picture, packetJSON(2, 5000, opcode.SMSGMonsterMove, flight), flight, false},
		"somebody else's": {picture, packetJSON(2, 5000, opcode.SMSGMonsterMove, foreign), foreign, true},
	} {
		t.Run(name, func(t *testing.T) {
			var samples atomic.Int32
			buddy := movingPacketSource(t, test.starting, test.later, 8, &samples) // Yards a sample at a flight's 32 a second.
			server, client := net.Pipe()
			defer client.Close()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- buddy.send(ctx, &worldWire{Conn: server}) }()
			wire := worldconn.New(client)
			var mu sync.Mutex
			var after [][]byte // Every path and placement from the flight on.
			passed := int32(0)
			go func() {
				for {
					op, body, err := wire.ReadPacket()
					if err != nil {
						return
					}
					mu.Lock()
					if uint16(op) == opcode.SMSGMonsterMove && slices.Equal(body, test.want) && passed == 0 {
						passed = samples.Load()
					}
					if passed != 0 && (uint16(op) == opcode.SMSGMonsterMove || uint16(op) == opcode.MSGMoveTeleportAck) {
						after = append(after, slices.Clone(body))
					}
					mu.Unlock()
				}
			}()
			deadline := time.Now().Add(20 * time.Second)
			for {
				mu.Lock()
				enough := passed != 0 && samples.Load() >= passed+5
				mu.Unlock()
				if enough {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the path never came, or the samples stopped")
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			<-done
			mu.Lock()
			defer mu.Unlock()
			// One sample may have been on its way when the path went out.
			if hops := len(after) - 1; test.hops && hops < 2 || !test.hops && hops > 1 {
				t.Fatalf("%d hops after the path", hops)
			}
		})
	}
}

func TestPacketFeedRefusesSessionPacketsGapsAndTimeRunningBack(t *testing.T) {
	for name, rows := range map[string]string{
		"session":   packetJSON(1, 10, opcode.SMSGNewWorld, make([]byte, 20)),
		"gap":       packetJSON(2, 10, opcode.SMSGSpellGo, nil),
		"backwards": packetJSON(1, 10, opcode.SMSGSpellGo, nil) + "," + packetJSON(2, 9, opcode.SMSGSpellGo, nil),
		"unknown":   packetJSON(1, 10, 0xffff, nil),
	} {
		feed := livePacketFeed{buddy: packetSource(t, "", rows)}
		if _, err := feed.read(t.Context(), false); err == nil || !strings.HasPrefix(err.Error(), "live buddy feed stopped") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
