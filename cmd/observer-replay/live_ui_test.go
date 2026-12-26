package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"

	buddyparty "github.com/agent-wow/agent-wow/modules/buddy-party"
	"github.com/agent-wow/agent-wow/pkg/auraupdate"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/partystats"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

type sentPacket struct {
	op   uint16
	body []byte
}

func sentPackets(t *testing.T, send func(*worldWire) error) []sentPacket {
	t.Helper()
	server, client := net.Pipe()
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	done := make(chan error, 1)
	go func() {
		err := send(&worldWire{Conn: server})
		_ = server.Close()
		done <- err
	}()
	wire := worldconn.New(client)
	var sent []sentPacket
	for {
		op, body, err := wire.ReadPacket()
		if err != nil {
			break
		}
		sent = append(sent, sentPacket{uint16(op), bytes.Clone(body)})
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return sent
}

func uiFixture(t *testing.T) liveSnapshot {
	t.Helper()
	var s liveSnapshot
	err := json.Unmarshal([]byte(`{"self":{"guid":"1",
		"auras":[[0,25,60,1,6673,1,120000,90000,500],[1,137,60,3,772,17379390962022744065,0,0,0]],
		"actionButtons":[[72,0,78],[0,0,6603],[11,128,13446]],
		"knownSpells":[6603,78,78],"shapeshiftForm":17,
		"group":{"inGroup":true,"raid":true,"subgroup":1,"leaderGuid":"7","lootMethod":3,"members":[
			{"guid":"7","name":"Leadera","raceId":1,"classId":1,"online":true,"subgroup":0,"flags":1,"level":60,"health":0,"maxHealth":5000,"powerType":1,"power":10,"maxPower":100},
			{"guid":"8","name":"Offlina","raceId":7,"classId":8,"gender":1,"online":false,"subgroup":1}]}}}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLiveSceneOwnInterfaceAtEntry(t *testing.T) {
	ui := uiFixture(t).ownInterface(1)
	sent := sentPackets(t, func(w *worldWire) error {
		if err := ui.sendBeforeSelf(w); err != nil {
			return err
		}
		return ui.sendGroup(w, nil, &liveSequence{})
	})
	want := []uint16{opcode.SMSGInitialSpells, opcode.SMSGActionButtons, opcode.SMSGNameQueryResponse, opcode.SMSGNameQueryResponse,
		opcode.SMSGGroupList, opcode.SMSGPartyMemberStats, opcode.SMSGPartyMemberStats}
	if len(sent) != len(want) {
		t.Fatalf("entry packets %+v", sent)
	}
	for i := range want {
		if sent[i].op != want[i] {
			t.Fatalf("entry packets %+v", sent)
		}
	}
	// Names come before the group list, or the client's frames say "Unknown".
	if !bytes.Contains(sent[2].body, []byte("Leadera\x00")) || !bytes.Contains(sent[3].body, []byte("Offlina\x00")) {
		t.Fatalf("member names %q %q", sent[2].body, sent[3].body)
	}
	sent = append(sent[:2], sent[4:]...)
	if want := []byte{0, 2, 0, 78, 0, 0, 0, 0, 0, 0xcb, 0x19, 0, 0, 0, 0, 0, 0}; !bytes.Equal(sent[0].body, want) {
		t.Fatalf("spellbook %x", sent[0].body)
	}
	bars := sent[1].body
	button := func(slot int) uint32 { return binary.LittleEndian.Uint32(bars[1+4*slot:]) }
	if len(bars) != 577 || bars[0] != 0 || button(0) != 6603 || button(11) != 0x80000000|13446 || button(72) != 78 || button(1) != 0 {
		t.Fatalf("bars %x", bars)
	}
	group, err := buddyparty.DecodeGroupList(sent[2].body, 1, "Maldan")
	if err != nil || group.TypeFlags != 2 || group.LeaderGuid != 7 || len(group.Members) != 3 || group.Members[0].Subgroup != 1 ||
		group.Members[1].Name != "Leadera" || !group.Members[1].Online || group.Members[2].Online || group.Members[2].Subgroup != 1 {
		t.Fatalf("group %+v %v", group, err)
	}
	dead, ok := partystats.Decode(opcode.SMSGPartyMemberStats, sent[3].body)
	if !ok || dead.GUID != 7 || dead.Status != 5 || dead.MaxHealth != 5000 || dead.Health != 0 {
		t.Fatalf("member stats %+v %v", dead, ok)
	}
	offline, ok := partystats.Decode(opcode.SMSGPartyMemberStats, sent[4].body)
	if !ok || offline.GUID != 8 || offline.Status != 0 || offline.Flags != 1 {
		t.Fatalf("offline stats %+v %v", offline, ok)
	}
}

func TestLiveSceneAurasOnTheWire(t *testing.T) {
	ui := uiFixture(t).ownInterface(1)
	guid, slots, err := auraupdate.Decode(auraList(1, ui.auras), true)
	if err != nil || guid != 1 || len(slots) != 2 {
		t.Fatalf("aura list %+v %v", slots, err)
	}
	shout, rend := slots[0], slots[1]
	if shout.SpellID != 6673 || shout.CasterGUID != 1 || !shout.Positive() || shout.HasDuration() {
		t.Fatalf("shout %+v", shout)
	}
	if rend.SpellID != 772 || rend.CasterGUID != 17379390962022744065 || !rend.Negative() || rend.StacksOrCharges != 3 {
		t.Fatalf("rend %+v", rend)
	}
	timed := liveAuraRow{4, 0x31, 60, 1, 1244, 9, 120000, 90000, 500}
	later := timed
	later[auraLeftMS] = 80000
	renewed := timed
	renewed[auraExpiresMS] = 700
	changes := func(previous, next []liveAuraRow) []sentPacket {
		return sentPackets(t, func(w *worldWire) error { return sendAuraChanges(w, 1, previous, next) })
	}
	if sent := changes([]liveAuraRow{timed}, []liveAuraRow{later}); len(sent) != 0 {
		t.Fatal("passing time resent an aura", sent)
	}
	sent := changes([]liveAuraRow{timed, ui.auras[0]}, []liveAuraRow{renewed})
	if len(sent) != 2 {
		t.Fatal("expected one removal and one renewal", sent)
	}
	if _, gone, err := auraupdate.Decode(sent[0].body, false); err != nil || gone[0].Index != 0 || gone[0].SpellID != 0 {
		t.Fatal("removal", gone, err)
	}
	if _, kept, err := auraupdate.Decode(sent[1].body, false); err != nil || kept[0].Index != 4 || kept[0].RemainingMS != 90000 || kept[0].MaxDurationMS != 120000 {
		t.Fatal("renewal", kept, err)
	}
}

func TestLiveSceneUnitAurasFollowEveryCreate(t *testing.T) {
	before := sceneFixture(t)
	u := before[4]
	u.auras = []liveAuraRow{{0, 0x11, 60, 1, 1459, 4, 0, 0, 0}}
	with := map[uint64]liveSceneUnit{4: u}
	sequence := liveSequence{started: time.Now()}
	ops := func(previous, next map[uint64]liveSceneUnit) (ops []uint16) {
		for _, p := range sentPackets(t, func(w *worldWire) error { return sendLiveScene(w, previous, next, &sequence) }) {
			ops = append(ops, p.op)
		}
		return ops
	}
	if got := ops(nil, with); len(got) != 2 || got[0] != opcode.SMSGUpdateObject || got[1] != opcode.SMSGAuraUpdateAll {
		t.Fatalf("create %x", got)
	}
	far := u
	far.pose.X += 500
	if got := ops(with, map[uint64]liveSceneUnit{4: far}); len(got) != 3 || got[2] != opcode.SMSGAuraUpdateAll {
		t.Fatalf("recreate %x", got)
	}
	bare := u
	bare.auras = nil
	if got := ops(with, map[uint64]liveSceneUnit{4: bare}); len(got) != 1 || got[0] != opcode.SMSGAuraUpdate {
		t.Fatalf("fade %x", got)
	}
}

func TestLiveSceneOwnInterfaceChanges(t *testing.T) {
	previous := uiFixture(t).ownInterface(1)
	send := func(next *liveInterface) (ops []uint16) {
		for _, p := range sentPackets(t, func(w *worldWire) error { return next.sendChanges(w, 1, previous, &liveSequence{}) }) {
			ops = append(ops, p.op)
		}
		return ops
	}
	same := uiFixture(t).ownInterface(1)
	if got := send(&same); len(got) != 0 {
		t.Fatalf("unchanged interface resent %x", got)
	}
	// Parts that were not observed this time are neither cleared nor forgotten.
	missing := liveInterface{auras: previous.auras}
	if got := send(&missing); len(got) != 0 || missing.buttons == nil || missing.spells == nil || missing.group == nil || missing.form == nil {
		t.Fatalf("missing parts %x %+v", got, missing)
	}
	s := uiFixture(t)
	form := uint8(18)
	s.Self.ShapeshiftForm = &form
	s.Self.KnownSpells = []uint32{78, 100}
	s.Self.ActionButtons = s.Self.ActionButtons[:1]
	s.Self.Group.Members[0].Health = 4000
	next := s.ownInterface(1)
	want := []uint16{opcode.SMSGRemovedSpell, opcode.SMSGLearnedSpell, opcode.SMSGActionButtons, opcode.SMSGUpdateObject, opcode.SMSGPartyMemberStats}
	got := send(&next)
	if len(got) != len(want) {
		t.Fatalf("changes %x want %x", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("changes %x want %x", got, want)
		}
	}
	if fields := readViewTestFields(t, formValues(1, form)[5+len(packedGUID(1)):]); fields[0x7a] != 18<<24 {
		t.Fatal("form", fields)
	}
	left := uiFixture(t)
	left.Self.Group = &liveGroup{}
	alone := left.ownInterface(1)
	packets := sentPackets(t, func(w *worldWire) error { return alone.sendChanges(w, 1, previous, &liveSequence{}) })
	if len(packets) != 1 || packets[0].op != opcode.SMSGGroupList {
		t.Fatal("leaving a group", packets)
	}
	if group, err := buddyparty.DecodeGroupList(packets[0].body, 1, "Maldan"); err != nil || group.InGroup {
		t.Fatal("left group", group, err)
	}
}

// A character drinks sitting down, and gets up again.
func TestLiveSceneSelfStandState(t *testing.T) {
	const sneaks = 0x20000
	at := func(bytes1 uint32) *uint32 { return &bytes1 }
	for _, test := range []struct {
		name         string
		before, next *uint32
		field        bool
		state        int // -1: no message of its own.
	}{
		{"enters standing", nil, at(0), false, -1},
		{"enters sitting", nil, at(1), true, 1},
		{"sits down", at(0), at(1), true, 1},
		{"stays seated", at(1), at(1), false, -1},
		{"not observed", at(1), nil, false, -1},
		{"gets up", at(1), at(0), true, 0},
		{"sneaks", at(0), at(sneaks), true, -1},
		{"unknown state", at(0), at(200), true, -1},
	} {
		sent := sentPackets(t, func(w *worldWire) error {
			return liveInterface{stand: test.next}.sendStand(w, 1, test.before)
		})
		if test.field {
			if len(sent) == 0 || sent[0].op != opcode.SMSGUpdateObject ||
				readViewTestFields(t, sent[0].body[5+len(packedGUID(1)):])[0x4a] != *test.next {
				t.Fatalf("%s: %+v", test.name, sent)
			}
			sent = sent[1:]
		}
		if test.state >= 0 {
			if len(sent) != 1 || sent[0].op != opcode.SMSGStandstateUpdate || !bytes.Equal(sent[0].body, []byte{byte(test.state)}) {
				t.Fatalf("%s: %+v", test.name, sent)
			}
			sent = nil
		}
		if len(sent) != 0 {
			t.Fatalf("%s: %+v", test.name, sent)
		}
	}
	var s liveSnapshot
	if err := json.Unmarshal([]byte(`{"self":{"guid":"1","unitBytes1":1}}`), &s); err != nil {
		t.Fatal(err)
	}
	previous := s.ownInterface(1)
	var missing liveInterface
	sent := sentPackets(t, func(w *worldWire) error { return missing.sendChanges(w, 1, previous, &liveSequence{}) })
	if len(sent) != 0 || missing.stand == nil || *missing.stand != 1 {
		t.Fatalf("forgot the seat: %+v %+v", sent, missing)
	}
}

func TestLiveSceneAnswersNamesOfGroupMembersOutOfView(t *testing.T) {
	near := ViewCharacter{GUID: 7, Name: "Leadera", Race: 1, Class: 1}
	names := map[uint64]ViewCharacter{7: near}
	uiFixture(t).ownInterface(1).group.addNames(names)
	if len(names) != 2 || names[7] != near || names[8].Name != "Offlina" || names[8].Race != 7 {
		t.Fatalf("names %+v", names)
	}
	query := func(names map[uint64]ViewCharacter) []sentPacket {
		return sentPackets(t, func(w *worldWire) error {
			w.liveNames = names
			return w.liveNameQuery(binary.LittleEndian.AppendUint64(nil, 8))
		})
	}
	if sent := query(names); len(sent) != 1 || !bytes.Contains(sent[0].body, []byte("Offlina\x00")) {
		t.Fatalf("answer %+v", sent)
	}
	// A changed race or class refreshes the same name.
	before := liveFrame{publicNames: names}
	after := liveFrame{publicNames: map[uint64]ViewCharacter{7: near, 8: {GUID: 8, Name: "Offlina", Race: 1, Class: 5}}}
	sent := sentPackets(t, func(w *worldWire) error { return w.replacePublicNames(before, after) })
	if len(sent) != 1 || !bytes.Equal(sent[0].body, viewerNameResponse(after.publicNames[8])) {
		t.Fatalf("refresh %+v", sent)
	}
}

func TestLiveSceneRejectsUnusableGroups(t *testing.T) {
	for name, change := range map[string]func(*liveGroup){
		"unknown leader": func(g *liveGroup) { g.LeaderGUID = 99 },
		"repeated":       func(g *liveGroup) { g.Members[1].GUID = 7 },
		"unnamed":        func(g *liveGroup) { g.Members[1].Name = "" },
		"no race":        func(g *liveGroup) { g.Members[1].Race = 0 },
		"no such race":   func(g *liveGroup) { g.Members[1].Race = 9 },
		"no class":       func(g *liveGroup) { g.Members[1].Class = 0 },
		"empty":          func(g *liveGroup) { g.Members = nil; g.LeaderGUID = 1 },
	} {
		s := uiFixture(t)
		change(s.Self.Group)
		if s.ownInterface(1).group != nil {
			t.Error("accepted group:", name)
		}
	}
}
