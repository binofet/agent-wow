package movementinfo

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"
)

func TestObjectUpdateBlocksPreserveMixedRecordBoundaries(t *testing.T) {
	playerGUID := uint64(7)
	privateItemGUID := uint64(0x4000000000000008)
	player := appendGUID([]byte{3}, playerGUID)
	player = append(player, 4)
	player = binary.LittleEndian.AppendUint16(player, 0x31)
	// Empty MovementInfo, nine zero speeds, and the SELF low GUID field.
	player = append(player, make([]byte, 30+36+4)...)
	player = append(player, 1)
	player = binary.LittleEndian.AppendUint32(player, 1)
	player = binary.LittleEndian.AppendUint32(player, uint32(playerGUID))

	item := appendGUID([]byte{0}, privateItemGUID)
	item = append(item, 1)
	item = binary.LittleEndian.AppendUint32(item, 1)
	item = binary.LittleEndian.AppendUint32(item, 0xdeadbeef)

	list := binary.LittleEndian.AppendUint32([]byte{4}, 2)
	list = appendGUID(list, privateItemGUID)
	list = appendGUID(list, playerGUID)

	payload := binary.LittleEndian.AppendUint32(nil, 3)
	payload = append(append(append(payload, player...), item...), list...)
	compressed := bytes.NewBuffer(binary.LittleEndian.AppendUint32(nil, uint32(len(payload))))
	zipped := zlib.NewWriter(compressed)
	if _, err := zipped.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		wire       []byte
		compressed bool
	}{{payload, false}, {compressed.Bytes(), true}} {
		blocks, err := ObjectUpdateBlocks(fixture.wire, fixture.compressed)
		if err != nil || len(blocks) != 3 {
			t.Fatalf("mixed batch decode: %d records, %v", len(blocks), err)
		}
		for i, want := range [][]byte{player, item, list} {
			if !bytes.Equal(blocks[i].Wire, want) {
				t.Fatalf("record %d span changed", i)
			}
		}
		if blocks[0].ObjectType != 4 || blocks[0].GUID != playerGUID || len(blocks[0].Movement) != 72 ||
			binary.LittleEndian.Uint32(blocks[1].Values) != 0xdeadbeef || blocks[1].GUID != privateItemGUID ||
			len(blocks[2].GUIDs) != 2 || blocks[2].GUIDs[0] != privateItemGUID || blocks[2].GUIDs[1] != playerGUID {
			t.Fatal("mixed record identity or boundaries changed")
		}
	}
	for length := range len(payload) {
		if blocks, err := ObjectUpdateBlocks(payload[:length], false); blocks != nil || err == nil {
			t.Fatalf("accepted truncated object update at %d", length)
		}
	}
	if blocks, err := ObjectUpdateBlocks(append(bytes.Clone(payload), 0xff), false); blocks != nil || err == nil {
		t.Fatal("accepted trailing bytes")
	}
}
