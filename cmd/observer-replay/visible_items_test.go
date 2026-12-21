package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"time"

	buddytrade "github.com/agent-wow/agent-wow/modules/buddy-trade"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestVisibleEquipmentTemplates(t *testing.T) {
	rows, err := equipmentTemplates()
	if err != nil || len(rows) != 30570 {
		t.Fatalf("templates %d: %v", len(rows), err)
	}
	for id, body := range rows {
		// Check full framing independently of trade eligibility. 29 pinned
		// rows (including scaling heirlooms) have 1..0 base damage, which
		// the trade comparison decoder deliberately rejects.
		nameEnd := bytes.IndexByte(body[16:], 0) + 16
		if nameEnd <= 16 || nameEnd+92 > len(body) || binary.LittleEndian.Uint32(body) != id {
			t.Fatalf("template header %d", id)
		}
		fields := body[nameEnd+4:]
		count := binary.LittleEndian.Uint32(fields[84:])
		// 22 prefix words, stats, scaling, damage, armor through range,
		// five spell records, bonding, description and 29 trailing words.
		description := 88 + int(count)*8 + 8 + 24 + 40 + 120 + 4
		if count > 10 || description+1+29*4 > len(fields) || binary.LittleEndian.Uint32(fields[24:]) == 0 || bytes.IndexByte(fields[description:], 0) != len(fields)-description-1-29*4 {
			t.Fatalf("template layout %d", id)
		}
	}
	item, err := buddytrade.DecodeItemTemplateQuery(rows[19019])
	if err != nil || len(item.Stats) != 2 || item.Stats[0].Value != 5 || item.Stats[1].Value != 8 || item.DelayMs != 1900 || item.Damages[0].Maximum != 115 || item.RawTemplateFacts.MaxDurability != 125 {
		t.Fatal("Thunderfury template fields changed")
	}
}

type equipmentSink struct {
	net.Conn
	out bytes.Buffer
}

func (s *equipmentSink) Write(b []byte) (int, error)      { return s.out.Write(b) }
func (s *equipmentSink) SetWriteDeadline(time.Time) error { return nil }

func TestVisibleEquipmentRequests(t *testing.T) {
	sink := new(equipmentSink)
	w := &worldWire{Conn: sink}
	request := func(body []byte) []byte {
		t.Helper()
		sink.out.Reset()
		done, err := handleViewerRequest(w, opcode.CMSGItemQuerySingle, body)
		if done || err != nil {
			t.Fatalf("done %t error %v", done, err)
		}
		b := sink.out.Bytes()
		if len(b) == 0 {
			return nil
		}
		if len(b) < 8 || int(binary.BigEndian.Uint16(b))+2 != len(b) || binary.LittleEndian.Uint16(b[2:]) != opcode.SMSGItemQuerySingleResponse {
			t.Fatal("bad response framing")
		}
		return b[4:]
	}
	word := func(id uint32) []byte { return binary.LittleEndian.AppendUint32(nil, id) }
	check := func(id, display, inventory uint32, name string) {
		t.Helper()
		body := request(word(id))
		item, err := buddytrade.DecodeItemTemplateQuery(body)
		if err != nil || item.ItemId != id || item.InventoryType != inventory || item.Name != name || binary.LittleEndian.Uint32(body[20+len(name):]) != display {
			t.Fatalf("wrong visible template %d: %v", id, err)
		}
	}
	f := liveFrame{actor: observedGearCharacter(t), pose: ViewPose{MapID: 429, X: 1}, scene: map[uint64]liveSceneUnit{3: {player: true, character: ViewCharacter{GUID: 3, VisibleItems: [19]uint32{85}}}}}
	b := liveBuddy{observationOnly: true}
	if err := b.createSelf(w, f, &liveSequence{started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	check(19019, 30606, 13, "Thunderfury, Blessed Blade of the Windseeker")
	check(85, 16883, 5, "Dirty Leather Vest")
	for _, bad := range [][]byte{nil, word(0), word(2092), word(85 | recordedQueryMissing), word(85)[:3], append(word(85), 0)} {
		if request(bad) != nil {
			t.Fatal("answered invalid or invisible query")
		}
	}
	f.actor.VisibleItems[15] = 2092
	f.scene = nil
	w.equipment.replace(f)
	check(2092, 6442, 13, "Worn Dagger")
	if request(word(19019)) != nil || request(word(85)) != nil {
		t.Fatal("stale player or item")
	}
	f.actor.VisibleItems[15] = 0
	w.equipment.replace(f)
	if request(word(2092)) != nil {
		t.Fatal("clear ignored")
	}
	const unknown = 0x71234567
	f.actor.VisibleItems[15] = unknown
	w.equipment.replace(f)
	if !bytes.Equal(request(word(unknown)), word(unknown|recordedQueryMissing)) {
		t.Fatal("missing template response")
	}
	w.equipment.replace(liveFrame{actor: ViewCharacter{GUID: 99}})
	if request(word(unknown)) != nil {
		t.Fatal("stale identity")
	}
}

func TestPeerTemplatesBeforeLateCreate(t *testing.T) {
	sink := &equipmentSink{}
	w := &worldWire{Conn: sink}
	c := ViewCharacter{GUID: 3, VisibleItems: [19]uint32{4: 85, 6: 85}}
	w.equipment.replace(liveFrame{scene: map[uint64]liveSceneUnit{3: {player: true, character: c}}})
	c.VisibleItems[7] = 2092 // absent from the visible frame
	if err := w.sendPeerEquipment(c, ViewCharacter{}); err != nil {
		t.Fatal(err)
	}
	b := sink.out.Bytes()
	if len(b) < 8 || int(binary.BigEndian.Uint16(b))+2 != len(b) || binary.LittleEndian.Uint16(b[2:]) != opcode.SMSGItemQuerySingleResponse || binary.LittleEndian.Uint32(b[4:]) != 85 {
		t.Fatal("expected only the current visible template once")
	}
	sink.out.Reset()
	if err := w.sendPeerEquipment(c, c); err != nil || sink.out.Len() != 0 {
		t.Fatal("unchanged equipment sent again")
	}
}

// Peers created before the avatar's aura list render without body armor.
func TestVisibleEquipmentSelfAurasBeforePeers(t *testing.T) {
	sink := &equipmentSink{}
	w := &worldWire{Conn: sink}
	peer := ViewCharacter{GUID: 181, Race: 2, Class: 1, DisplayID: 51, VisibleItems: [19]uint32{4: 10399, 6: 10410}}
	frame := liveFrame{
		actor: observedGearCharacter(t), pose: ViewPose{MapID: 489, X: 1},
		scene: map[uint64]liveSceneUnit{181: {pose: ViewPose{MapID: 489, X: 2}, player: true, character: peer, scale: 1}},
	}
	b := liveBuddy{observationOnly: true}
	if err := b.createSelf(w, frame, &liveSequence{started: time.Now()}); err != nil {
		t.Fatal(err)
	}
	self := packedGUID(frame.actor.GUID)
	var ops []uint16
	auras, firstPeer := -1, -1
	for raw := sink.out.Bytes(); len(raw) != 0; {
		if len(raw) < 4 || int(binary.BigEndian.Uint16(raw))+2 > len(raw) {
			t.Fatal("bad packet framing")
		}
		size := int(binary.BigEndian.Uint16(raw)) + 2
		op, body := binary.LittleEndian.Uint16(raw[2:]), raw[4:size]
		if op == opcode.SMSGAuraUpdateAll {
			if auras >= 0 || !bytes.Equal(body, self) {
				t.Fatalf("expected one empty avatar aura list, got %x", body)
			}
			auras = len(ops)
		}
		if op == opcode.SMSGUpdateObject && len(ops) != 0 && firstPeer < 0 {
			firstPeer = len(ops)
		}
		ops = append(ops, op)
		raw = raw[size:]
	}
	if len(ops) == 0 || ops[0] != opcode.SMSGUpdateObject || auras != 1 || firstPeer < auras {
		t.Fatalf("aura list must follow the avatar and precede peers: %#x", ops)
	}
}
