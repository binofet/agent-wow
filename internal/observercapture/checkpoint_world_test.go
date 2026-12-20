package observercapture

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func worldRow(n uint64, code uint32, body []byte) packet {
	return packet{Direction: "server", Opcode: code, Payload: body, Sequence: n}
}

func worldSection(t *testing.T) *worldCheckpoint {
	t.Helper()
	w := &worldCheckpoint{session: "fixture", self: 7}
	entry := make([]byte, 20)
	binary.LittleEndian.PutUint32(entry, 489)
	init := append(bytes.Clone(entry[:12]), 1, 0, 45, 6, 0, 0, 1, 0, 0, 0)
	for _, p := range []packet{
		worldRow(1, opcode.SMSGLoginVerifyWorld, entry),
		worldRow(2, opcode.SMSGInitWorldStates, init),
		worldRow(3, opcode.SMSGUpdateObject, syntheticTestSelfCreate(7)),
	} {
		if err := w.apply("fixture", 7, p, 100); err != nil {
			t.Fatal(err)
		}
		clear(p.Payload)
	}
	return w
}

func TestCheckpointWorldFold(t *testing.T) {
	w := worldSection(t)
	before, err := w.cut()
	if err != nil {
		t.Fatal(err)
	}
	// Mixed compressed batch. Update a new field, then explicitly clear it,
	// and add an object whose lower GUID must not change create order.
	update := []byte{3, 0, 0, 0, 0, 1, 7, 1, 8, 0, 0, 0, 99, 0, 0, 0,
		0, 1, 7, 1, 8, 0, 0, 0, 0, 0, 0, 0,
		2, 1, 3, 5, 0, 0, 1, 1, 0, 0, 0, 3, 0, 0, 0}
	z := bytes.NewBuffer(binary.LittleEndian.AppendUint32(nil, uint32(len(update))))
	zw := zlib.NewWriter(z)
	if _, err := zw.Write(update); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []packet{
		worldRow(4, opcode.SMSGCompressedUpdateObject, z.Bytes()),
		worldRow(5, opcode.SMSGUpdateWorldState, []byte{45, 6, 0, 0, 2, 0, 0, 0}),
		worldRow(6, opcode.SMSGGroupDestroyed, nil),
	} {
		if err := w.apply("fixture", 7, p, 9000); err != nil {
			t.Fatal(err)
		}
	}
	c, err := w.cut()
	if err != nil || c.session != "fixture" || c.self != 7 || c.visit != 1 || c.mapID != 489 || c.sequence != 6 || c.atUS != 9000 || len(c.creates) != 2 || c.states[18] != 2 {
		t.Fatal("incorrect cut", err)
	}
	if before.sequence != 3 || before.states[18] != 1 || !bytes.Equal(before.creates[0], syntheticTestSelfCreate(7)) {
		t.Fatal("mutated prior cut")
	}
	blocks, err := movementinfo.ObjectUpdateBlocks(c.creates[0], false)
	if err != nil || len(blocks) != 1 || blocks[0].GUID != 7 || blocks[0].Masks[0] != 15 || len(blocks[0].Values) != 16 || binary.LittleEndian.Uint32(blocks[0].Values[12:]) != 0 {
		t.Fatal("lost sparse zero field or identity")
	}
	if err := w.apply("fixture", 7, worldRow(7, opcode.SMSGDestroyObject, []byte{3, 0, 0, 0, 0, 0, 0, 0, 0}), 9000); err != nil {
		t.Fatal(err)
	}
	after, err := w.cut()
	if err != nil || len(after.creates) != 1 || len(c.creates) != 2 {
		t.Fatal("object withdrawal failed")
	}
}

func TestCheckpointWorldInvalidation(t *testing.T) {
	for name, p := range map[string]packet{
		"repeat":                   worldRow(3, opcode.SMSGGroupDestroyed, nil),
		"gap":                      worldRow(5, opcode.SMSGGroupDestroyed, nil),
		"private":                  worldRow(4, opcode.SMSGMessagechat, nil),
		"wrong map":                worldRow(4, opcode.SMSGInitWorldStates, make([]byte, 14)),
		"truncated":                worldRow(4, opcode.SMSGUpdateObject, syntheticTestSelfCreate(7)[:30]),
		"orphan after valid block": worldRow(4, opcode.SMSGUpdateObject, []byte{2, 0, 0, 0, 0, 1, 7, 1, 8, 0, 0, 0, 1, 0, 0, 0, 0, 1, 9, 0}),
		"foreign self":             worldRow(4, opcode.SMSGUpdateObject, syntheticTestSelfCreate(9)),
	} {
		t.Run(name, func(t *testing.T) {
			w := worldSection(t)
			if w.apply("fixture", 7, p, 100) == nil {
				t.Fatal("accepted invalid event")
			}
			if _, err := w.cut(); err == nil {
				t.Fatal("stale cut available")
			}
			if w.apply("fixture", 7, worldRow(4, opcode.SMSGGroupDestroyed, nil), 101) == nil {
				t.Fatal("recovered invalid prefix")
			}
		})
	}
	for _, tc := range []struct {
		session string
		self    uint64
		at      int64
	}{{"other", 7, 100}, {"fixture", 8, 100}, {"fixture", 7, 99}} {
		w := worldSection(t)
		if w.apply(tc.session, tc.self, worldRow(4, opcode.SMSGGroupDestroyed, nil), tc.at) == nil {
			t.Fatal("identity or clock changed")
		}
	}
}

func TestCheckpointWorldWithdrawal(t *testing.T) {
	w := worldSection(t)
	removed := syntheticTestSelfCreate(7)
	removed[0] = 2
	removed = append(removed, 4, 1, 0, 0, 0, 1, 7)
	for _, p := range []packet{
		worldRow(4, opcode.SMSGUpdateObject, removed),
		worldRow(5, opcode.SMSGTransferPending, []byte{1, 0, 0, 0}),
		worldRow(6, opcode.SMSGNewWorld, make([]byte, 20)),
		worldRow(7, opcode.SMSGUpdateObject, syntheticTestSelfCreate(7)),
	} {
		if err := w.apply("fixture", 7, p, 100); err != nil {
			t.Fatal(err)
		}
		if _, err := w.cut(); err == nil {
			t.Fatal("released incomplete visit")
		}
	}
	if err := w.apply("fixture", 7, worldRow(8, opcode.SMSGInitWorldStates, make([]byte, 14)), 101); err != nil {
		t.Fatal(err)
	}
	if c, err := w.cut(); err != nil || c.visit != 6 || c.mapID != 0 || len(c.states) != 14 {
		t.Fatal("stale visit", err)
	}
}
