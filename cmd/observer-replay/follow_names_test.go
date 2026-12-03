package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// Wrath two-player group lists include only the peer in the member array.
const followDuoRoster = "00000000010000000000501f07000000010000004a6f656c00030000000000000001000000030000000000000003000000000000000002000000"
const followLeftRoster = "10000000010000000000501f08000000000000000000000000000000"

func TestFollowRosterAnswersWaitingStockNameQueries(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	wire := &worldWire{Conn: server, followNames: &followRosterNames{self: ViewCharacter{GUID: 2, Name: "Arlen"}}}
	viewer := worldconn.New(client)
	request := func(guid uint64) error {
		_, err := handleViewerRequest(wire, opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, guid))
		return err
	}
	read := func(op uint16, want []byte) {
		t.Helper()
		_ = client.SetReadDeadline(time.Now().Add(time.Second))
		gotOp, got, err := viewer.ReadPacket()
		if err != nil || gotOp != op || !bytes.Equal(got, want) {
			t.Fatalf("viewer got %#04x %x (%v), want %#04x %x", gotOp, got, err, op, want)
		}
	}
	finish := func(done <-chan error) {
		t.Helper()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	write := func(op uint16, body []byte) <-chan error {
		done := make(chan error, 1)
		go func() { done <- wire.writeCapturedFrame(context.Background(), op, body) }()
		return done
	}
	if err := request(3); err != nil {
		t.Fatal(err)
	}
	if err := request(4); err != nil {
		t.Fatal(err)
	}
	roster, _ := hex.DecodeString(followDuoRoster)
	wait := write(opcode.SMSGGroupList, roster)
	read(opcode.SMSGGroupList, roster)
	finish(wait)
	if _, waiting := wire.followNames.pending[3]; !waiting {
		t.Fatal("a name without observed portrait metadata answered the viewer")
	}
	character := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Gender: 1, Class: 5}
	unit := liveSceneUnit{character: character, player: true, scale: 1}
	create := unit.create(0)
	wait = write(opcode.SMSGUpdateObject, create)
	read(opcode.SMSGUpdateObject, create)
	read(opcode.SMSGNameQueryResponse, append(packedGUID(3), "\x00Joel\x00\x00\x01\x01\x05\x00"...))
	finish(wait)
	if _, waiting := wire.followNames.pending[4]; !waiting {
		t.Fatal("unknown GUID was discarded or answered using invented metadata")
	}

	for _, recorded := range [][]byte{
		append(packedGUID(3), 1),
		append(packedGUID(3), "\x00Joel\x00\x00\x01\x00\x01\x00"...),
	} {
		wire.recorded.remember(opcode.SMSGNameQueryResponse, recorded)
		done := make(chan error, 1)
		go func() { done <- request(3) }()
		want := recorded
		if len(recorded) == len(packedGUID(3))+1 {
			want = viewerNameResponse(character)
		}
		read(opcode.SMSGNameQueryResponse, want)
		finish(done)
	}

	left, _ := hex.DecodeString(followLeftRoster)
	wait = write(opcode.SMSGGroupList, left)
	read(opcode.SMSGGroupList, left)
	finish(wait)
	if len(wire.followNames.members) != 0 || len(wire.followNames.pending) != 0 {
		t.Fatal("leaving the group retained roster fallback names or outstanding requests")
	}
}

func TestFollowRosterUsesPreviouslyObservedPlayersAndRejectsInvalidPortraits(t *testing.T) {
	wire := &worldWire{followNames: &followRosterNames{self: ViewCharacter{GUID: 2, Name: "Arlen"}}}
	query := binary.LittleEndian.AppendUint64(nil, 3)
	if err := wire.followNameQuery(query); err != nil {
		t.Fatal(err)
	}
	roster, _ := hex.DecodeString(followDuoRoster)
	for _, character := range []ViewCharacter{
		{GUID: 3, Race: 1, Class: 0},
		{GUID: 3, Race: 9, Class: 5, DisplayID: 49},
		{GUID: 3, Race: 1, Class: 10},
	} {
		unit := liveSceneUnit{character: character, player: true, scale: 1}
		wire.observeFollowPlayers(opcode.SMSGUpdateObject, unit.create(0))
		if ready := wire.observeFollowRoster(opcode.SMSGGroupList, roster); len(ready) != 0 {
			t.Fatalf("invalid portrait fields released a name query: %+v", character)
		}
	}
	unit := liveSceneUnit{character: ViewCharacter{GUID: 3, Race: 1, Class: 5}, player: true, scale: 1}
	wire.observeFollowPlayers(opcode.SMSGUpdateObject, unit.create(0))
	if ready := wire.observeFollowRoster(opcode.SMSGGroupList, roster); len(ready) != 1 || ready[0] != 3 {
		t.Fatalf("roster did not resolve the earlier observed player identity: %v", ready)
	}
}

func TestFollowRosterScopeAndPendingBound(t *testing.T) {
	wire := &worldWire{followNames: &followRosterNames{self: ViewCharacter{GUID: 2, Name: "Arlen"}}}
	roster, _ := hex.DecodeString(followDuoRoster)
	wire.observeFollowRoster(opcode.SMSGGroupList, roster)
	wire.setFollowPartyNames(wire.followNames.self, livePartyNames{}, nil)
	if got := wire.followNames.members[3].Name; got != "Joel" {
		t.Fatalf("quiet party-chat sideband changed the raw roster name to %q", got)
	}
	for guid := uint64(5); guid <= 5+maxPendingFollowNames; guid++ {
		if err := wire.followNameQuery(binary.LittleEndian.AppendUint64(nil, guid)); err != nil {
			t.Fatal(err)
		}
	}
	if len(wire.followNames.pending) != maxPendingFollowNames {
		t.Fatal("unresolved query queue is not bounded")
	}
	wire.rememberFollowName(viewerNameResponse(ViewCharacter{GUID: 5, Name: "Mira"}))
	if _, waiting := wire.followNames.pending[5]; waiting {
		t.Fatal("an original positive reply did not retire a queued query")
	}
	if err := wire.followNameQuery(binary.LittleEndian.AppendUint64(nil, 5+maxPendingFollowNames)); err != nil {
		t.Fatal(err)
	}
	if _, waiting := wire.followNames.pending[5+maxPendingFollowNames]; !waiting {
		t.Fatal("a new query could not use a slot freed by the original reply")
	}
	secondGroup := bytes.Clone(roster)
	secondGroup[4] = 2
	copy(secondGroup[20:], "Rook")
	if got := wire.observeFollowRoster(opcode.SMSGGroupList, secondGroup); len(got) != 0 || len(wire.followNames.pending) != 0 || wire.followNames.members[3].Name != "Rook" {
		t.Fatal("group replacement retained old pending name queries or stale names")
	}
	wire.observeFollowRoster(opcode.SMSGGroupDestroyed, nil)
	if len(wire.followNames.members) != 0 || wire.followNames.group != 0 {
		t.Fatal("destruction retained the old roster")
	}
	wire.observeFollowRoster(opcode.SMSGGroupList, roster)
	wire.observeFollowRoster(opcode.SMSGGroupList, roster[:10])
	if len(wire.followNames.members) != 0 || wire.followNames.group != 0 {
		t.Fatal("invalid group list retained the old roster")
	}
}
