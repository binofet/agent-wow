package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestQuestionsAskedTooEarlyAreAnsweredOnceKnown(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	replies := make(chan []byte, 8)
	go func() {
		wire := worldconn.New(client)
		for {
			op, body, err := wire.ReadPacket()
			if err != nil {
				close(replies)
				return
			}
			replies <- append(binary.LittleEndian.AppendUint16(nil, uint16(op)), body...)
		}
	}()
	answer := func() []byte {
		select {
		case reply := <-replies:
			return reply
		case <-time.After(5 * time.Second):
			t.Fatal("no answer")
			return nil
		}
	}
	world := &worldWire{Conn: server, questions: &openQuestions{}}
	const pet = uint64(0xF140000007000001)
	ask := func(op uint32, body []byte) {
		world.questions.ask(op, body)
		if _, err := handleViewerRequest(world, op, body); err != nil {
			t.Fatal(err)
		}
	}
	ask(opcode.CMSGNameQuery, binary.LittleEndian.AppendUint64(nil, 7))
	ask(opcode.CMSGPetNameQuery, binary.LittleEndian.AppendUint64([]byte{7, 0, 0, 0}, pet))
	if len(world.questions.open) != 2 {
		t.Fatal("open questions", len(world.questions.open))
	}
	world.liveNames = map[uint64]ViewCharacter{7: {GUID: 7, Name: "Dorfay", Race: 2, Class: 9}}
	pets := livePets([]livePet{{GUID: pet, Entry: 1863, Name: "Helyana", Named: 0x01020304}, {GUID: 9, Entry: 1, Name: "No minion"}})
	if len(pets) != 1 {
		t.Fatal("minions", pets)
	}
	if err := world.questions.retry(world, pets); err != nil {
		t.Fatal(err)
	}
	both := append(answer(), answer()...)
	if !bytes.Contains(both, []byte("Dorfay\x00")) || !bytes.Contains(both, []byte("Helyana\x00\x04\x03\x02\x01\x00")) {
		t.Fatalf("%q", both)
	}
	// Gone from the samples: still answered. Called anew: with the newer date.
	if err := world.questions.retry(world, map[uint64]livePet{}); err != nil {
		t.Fatal(err)
	}
	ask(opcode.CMSGPetNameQuery, binary.LittleEndian.AppendUint64([]byte{7, 0, 0, 0}, pet))
	if reply := answer(); !bytes.Contains(reply, []byte("Helyana\x00\x04\x03\x02\x01\x00")) {
		t.Fatalf("gone %q", reply)
	}
	const anew = pet + 1
	ask(opcode.CMSGPetNameQuery, binary.LittleEndian.AppendUint64([]byte{7, 0, 0, 0}, anew))
	if reply := answer(); !bytes.Contains(reply, []byte("Helyana\x00")) {
		t.Fatalf("before its sample %q", reply)
	}
	if err := world.questions.retry(world, livePets([]livePet{{GUID: anew, Entry: 1863, Named: 0x01020305}})); err != nil {
		t.Fatal(err)
	}
	world.recorded.remember(opcode.SMSGPetNameQueryResponse, []byte("\x07\x00\x00\x00Helyana\x00\x04\x03\x02\x01\x00"))
	ask(opcode.CMSGPetNameQuery, binary.LittleEndian.AppendUint64([]byte{7, 0, 0, 0}, anew))
	if reply := answer(); !bytes.Contains(reply, []byte("Helyana\x00\x05\x03\x02\x01\x00")) {
		t.Fatalf("called anew %q", reply)
	}
	// Called by its kind first. Its own name comes later and takes a new date.
	const imp = uint64(0xF140000009000001)
	seen := livePets([]livePet{{GUID: imp, Entry: 416, Named: 0x10}})
	if err := world.questions.retry(world, seen); err != nil {
		t.Fatal(err)
	}
	askImp := func() []byte {
		ask(opcode.CMSGPetNameQuery, binary.LittleEndian.AppendUint64([]byte{9, 0, 0, 0}, imp))
		return answer()
	}
	if reply := askImp(); !bytes.HasSuffix(reply, []byte("Imp\x00\x10\x00\x00\x00\x00")) {
		t.Fatalf("kind %q", reply)
	}
	world.recorded.remember(opcode.SMSGPetNameQueryResponse, []byte("\x09\x00\x00\x00Zikzik\x00\x10\x00\x00\x00\x00"))
	if err := world.questions.retry(world, seen); err != nil {
		t.Fatal(err)
	}
	if update := answer(); binary.LittleEndian.Uint16(update) != opcode.SMSGUpdateObject || !bytes.HasSuffix(update, []byte{0x11, 0, 0, 0}) {
		t.Fatalf("new date %q", update)
	}
	if reply := askImp(); !bytes.HasSuffix(reply, []byte("Zikzik\x00\x11\x00\x00\x00\x00")) {
		t.Fatalf("own name %q", reply)
	}
	// The source sent the minion anew, with its old date: found on asking again.
	if reply := askImp(); !bytes.HasSuffix(reply, []byte("Zikzik\x00\x10\x00\x00\x00\x00")) {
		t.Fatalf("old date again %q", reply)
	}
	if err := world.questions.retry(world, seen); err != nil {
		t.Fatal(err)
	}
	const companion = uint64(0xF130001CE2000001) // Not in any sample.
	ask(opcode.CMSGCreatureQuery, binary.LittleEndian.AppendUint64([]byte{0xE2, 0x1C, 0, 0}, companion))
	if reply := answer(); !bytes.Contains(reply, []byte("Ancona Chicken\x00")) {
		t.Fatalf("companion %q", reply)
	}
	if len(world.questions.open) != 0 {
		t.Fatal("answered questions stay open")
	}
}
