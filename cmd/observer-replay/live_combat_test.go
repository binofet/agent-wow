package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

type combatPacket struct {
	op   uint32
	body []byte
}

// playCombat returns exactly what one play call writes to the client.
func playCombat(t *testing.T, p *liveCombatPlayback, frame liveFrame, now time.Time) []combatPacket {
	t.Helper()
	server, client := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		done <- p.play(&worldWire{Conn: server}, frame, 7000, now)
		server.Close()
	}()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	wire := worldconn.New(client)
	var packets []combatPacket
	for {
		op, body, err := wire.ReadPacket()
		if err != nil {
			break
		}
		packets = append(packets, combatPacket{uint32(op), body})
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return packets
}

func combatFixture(t *testing.T, raw string) liveCombatFeed {
	t.Helper()
	var feed liveCombatFeed
	if err := json.Unmarshal([]byte(raw), &feed); err != nil {
		t.Fatal(err)
	}
	return feed
}

func combatWords(body []byte, words ...uint32) []byte {
	for _, word := range words {
		body = binary.LittleEndian.AppendUint32(body, word)
	}
	return body
}

func expectCombat(t *testing.T, got []combatPacket, want ...combatPacket) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d packets, want %d: %x", len(got), len(want), got)
	}
	for i := range want {
		if got[i].op != want[i].op || !bytes.Equal(got[i].body, want[i].body) {
			t.Fatalf("packet %d: got %#x %x, want %#x %x", i, got[i].op, got[i].body, want[i].op, want[i].body)
		}
	}
}

// spellDamageLog spells out the server's 32 bytes after target and caster:
// school, absorb, resist, physical, unused, blocked, hit info and debug.
func spellDamageLog(guids []byte, spell, amount, overkill uint32) []byte {
	body := append(combatWords(guids, spell, amount, overkill), 1)
	body = append(combatWords(body, 0, 0), 0, 0)
	return append(combatWords(body, 0, 0), 0)
}

// A tick arrives without a launch. Its amount counts like any other.
func TestObservationCombatSpellAmounts(t *testing.T) {
	frame := liveFrame{actor: ViewCharacter{GUID: 1}, scene: map[uint64]liveSceneUnit{2: {}}}
	p := newLiveCombatPlayback(liveCombatFeed{})
	defer p.timer.Stop()
	now := time.Now()
	p.add(combatFixture(t, `{"nextSequence":6,"events":[
 {"sequence":1,"atMs":100,"kind":"hit","source":"2","target":"1","spell":980,"amount":300,"over":20},
 {"sequence":2,"atMs":110,"kind":"heal","source":"1","target":"2","spell":139,"amount":400,"over":50},
 {"sequence":3,"atMs":120,"kind":"heal","source":"1","target":"9","spell":139,"amount":400},
 {"sequence":4,"atMs":130,"kind":"hit","source":"9","target":"1","spell":980,"amount":300},
 {"sequence":5,"atMs":140,"kind":"hit","source":"2","target":"1","spell":980,"amount":0},
 {"sequence":6,"atMs":150,"kind":"heal","source":"1","target":"2","spell":0,"amount":7}]}`), now)
	heal := append(combatWords([]byte{1, 2, 1, 1}, 139, 400, 50, 0), 0, 0)
	expectCombat(t, playCombat(t, p, frame, now.Add(time.Minute)),
		combatPacket{opcode.SMSGSpellnonmeleedamagelog, spellDamageLog([]byte{1, 1, 1, 2}, 980, 300, 20)},
		combatPacket{opcode.SMSGSpellheallog, heal})
}

// A direct heal shows its cast landing on its target, then its amount.
func TestObservationCombatHealLandsOnItsTarget(t *testing.T) {
	frame := liveFrame{actor: ViewCharacter{GUID: 1}, scene: map[uint64]liveSceneUnit{2: {}}}
	p := newLiveCombatPlayback(liveCombatFeed{})
	defer p.timer.Stop()
	now := time.Now()
	p.add(combatFixture(t, `{"nextSequence":2,"events":[
 {"sequence":1,"atMs":100,"kind":"go","source":"1","spell":2061,"castId":9},
 {"sequence":2,"atMs":100,"kind":"heal","source":"1","target":"2","spell":2061,"amount":900,"over":100}]}`), now)
	launch := append(combatWords([]byte{1, 1, 1, 1, 9}, 2061, 0x100, 7000), 1)
	launch = combatWords(append(combatWords(launch, 2, 0), 0), 0)
	heal := append(combatWords([]byte{1, 2, 1, 1}, 2061, 900, 100, 0), 0, 0)
	expectCombat(t, playCombat(t, p, frame, now.Add(time.Minute)),
		combatPacket{opcode.SMSGSpellGo, launch},
		combatPacket{opcode.SMSGSpellheallog, heal})
}

func TestObservationCombatPlaysCastsAndSwingsOnTime(t *testing.T) {
	frame := liveFrame{actor: ViewCharacter{GUID: 1}, scene: map[uint64]liveSceneUnit{2: {}, 3: {}}}
	p := newLiveCombatPlayback(liveCombatFeed{NextSequence: 10})
	defer p.timer.Stop()
	base := time.Now()
	feed := combatFixture(t, `{"nextSequence":17,"events":[
 {"sequence":10,"atMs":900,"kind":"start","source":"1","spell":5,"castId":1},
 {"sequence":11,"atMs":1000,"kind":"start","source":"1","spell":133,"castId":9,"castTimeMs":200},
 {"sequence":12,"atMs":1200,"kind":"go","source":"1","spell":133,"castId":9},
 {"sequence":13,"atMs":1200,"kind":"hit","source":"1","target":"2","spell":133,"amount":70},
 {"sequence":14,"atMs":1210,"kind":"hit","source":"1","target":"3","spell":133,"amount":0},
 {"sequence":15,"atMs":1210,"kind":"hit","source":"2","target":"1","spell":133,"amount":9},
 {"sequence":16,"atMs":1230,"kind":"melee","source":"2","target":"1","amount":12,"over":4},
 {"sequence":17,"atMs":1240,"kind":"melee","source":"1","target":"2"}]}`)
	// This read is current, so the producer clock's zero is base-1240 ms.
	p.add(feed, base)
	p.add(feed, base) // Another read of the same history adds nothing.
	at := func(ms int) time.Time {
		return base.Add(time.Duration(ms-1240)*time.Millisecond + liveCombatDelay)
	}

	expectCombat(t, playCombat(t, p, frame, at(999)))
	self := []byte{1, 1, 1, 1}
	expectCombat(t, playCombat(t, p, frame, at(1000)),
		combatPacket{opcode.SMSGSpellStart, combatWords(append(bytes.Clone(self), 9), 133, 0x2, 200, 0)})
	expectCombat(t, playCombat(t, p, frame, at(1199)))
	launch := append(combatWords(append(bytes.Clone(self), 9), 133, 0x100, 7000), 2)
	launch = combatWords(append(combatWords(launch, 2, 0, 3, 0), 0), 0)
	expectCombat(t, playCombat(t, p, frame, at(1200)),
		combatPacket{opcode.SMSGSpellGo, launch},
		combatPacket{opcode.SMSGSpellnonmeleedamagelog, spellDamageLog([]byte{1, 2, 1, 1}, 133, 70, 0)})

	landed := append(combatWords([]byte{2, 0, 0, 0, 1, 2, 1, 1}, 12, 4), 1)
	landed = combatWords(append(combatWords(landed, 1, 0x41400000, 12), 1), 0, 0)
	unknown := append(combatWords([]byte{0, 0, 0, 0, 1, 1, 1, 2}, 0, 0), 1)
	unknown = combatWords(append(combatWords(unknown, 1, 0, 0), 0), 0, 0)
	expectCombat(t, playCombat(t, p, frame, at(5000)),
		combatPacket{opcode.SMSGSpellnonmeleedamagelog, spellDamageLog([]byte{1, 1, 1, 2}, 133, 9, 0)},
		combatPacket{opcode.SMSGAttackerstateupdate, landed},
		combatPacket{opcode.SMSGAttackerstateupdate, unknown})
	p.add(feed, base.Add(time.Second))
	expectCombat(t, playCombat(t, p, frame, at(9000)))
}

func TestObservationCombatStopsAShownCastOnce(t *testing.T) {
	frame := liveFrame{actor: ViewCharacter{GUID: 1}, scene: map[uint64]liveSceneUnit{2: {}}}
	p := newLiveCombatPlayback(liveCombatFeed{})
	defer p.timer.Stop()
	now := time.Now()
	p.add(combatFixture(t, `{"nextSequence":6,"events":[
 {"sequence":1,"atMs":100,"kind":"fail","source":"1","spell":78,"castId":3},
 {"sequence":2,"atMs":100,"kind":"start","source":"2","spell":116,"castId":4,"castTimeMs":2500},
 {"sequence":3,"atMs":200,"kind":"fail","source":"2","spell":116,"castId":4},
 {"sequence":4,"atMs":200,"kind":"fail","source":"2","spell":116,"castId":4},
 {"sequence":5,"atMs":200,"kind":"start","source":"9","spell":116,"castId":4},
 {"sequence":6,"atMs":200,"kind":"melee","source":"2","target":"9","amount":5}]}`), now)
	failed := append(combatWords([]byte{1, 2, 4}, 116), 0)
	expectCombat(t, playCombat(t, p, frame, now.Add(time.Minute)),
		combatPacket{opcode.SMSGSpellStart, combatWords([]byte{1, 2, 1, 2, 4}, 116, 0x2, 2500, 0)},
		combatPacket{opcode.SMSGSpellFailure, failed},
		combatPacket{opcode.SMSGSpellFailedOther, failed})
}

func TestObservationCombatNewMapDropsWaitingEvents(t *testing.T) {
	frame := liveFrame{actor: ViewCharacter{GUID: 1}}
	p := newLiveCombatPlayback(liveCombatFeed{})
	defer p.timer.Stop()
	now := time.Now()
	feed := combatFixture(t, `{"nextSequence":1,"events":[{"sequence":1,"atMs":100,"kind":"start","source":"1","spell":5}]}`)
	p.add(feed, now)
	p.reset(feed)
	p.add(feed, now)
	expectCombat(t, playCombat(t, p, frame, now.Add(time.Minute)))
}

func TestObservationNearbyChannelStartsAndStops(t *testing.T) {
	var unit liveObservedUnit
	raw := `{"guid":"4","present":true,"mapKnown":true,"mapId":489,"positionKnown":true,"raceId":7,"classId":9,
 "appearance":{"genderKnown":true,"displayId":1563},
 "channelSpellKnown":true,"channelSpellId":15407,"channelObjectGuid":"17379390962022744065"}`
	if err := json.Unmarshal([]byte(raw), &unit); err != nil {
		t.Fatal(err)
	}
	fields := func() map[uint32]uint32 {
		result := make(map[uint32]uint32)
		for _, field := range (liveSnapshot{NearbyPlayers: []liveObservedUnit{unit}}).scene(489, 1)[4].fields() {
			result[uint32(field.index)] = field.value
		}
		return result
	}
	object := uint64(17379390962022744065)
	if got := fields(); got[0x16] != 15407 || got[0x14] != uint32(object) || got[0x15] != uint32(object>>32) {
		t.Fatal("lost observed channel", got)
	}
	unit.ChannelSpellID, unit.ChannelObjectGUID = 0, 0
	if spell, known := fields()[0x16]; !known || spell != 0 {
		t.Fatal("channel stop not sent")
	}
	unit.ChannelSpellKnown = false
	if _, known := fields()[0x16]; known {
		t.Fatal("invented channel state")
	}
}
