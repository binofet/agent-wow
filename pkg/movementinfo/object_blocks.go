package movementinfo

import (
	"encoding/binary"
	"math/bits"
)

// ObjectBlock describes one complete Wrath object-update record. Wire,
// Movement, Masks, and Values reference the decoded packet and are read-only.
// ObjectType is known on an object-create record only.
type ObjectBlock struct {
	Kind       byte
	GUID       uint64
	ObjectType byte
	Wire       []byte
	Movement   []byte
	Masks      []byte
	Values     []byte
	GUIDs      []uint64
}

// ObjectUpdateBlocks decodes the complete record boundaries without applying
// any state. It returns no partial packet on malformed input.
func ObjectUpdateBlocks(wire []byte, compressed bool) ([]ObjectBlock, error) {
	data, err := ObjectUpdatePayload(wire, compressed)
	if err != nil {
		return nil, err
	}
	c := reader{b: data}
	const maxBlocks = 4096
	count := c.u32()
	if count > maxBlocks || int(count) > len(data)-c.off {
		return nil, errObjectUpdate
	}
	blocks := make([]ObjectBlock, 0, count)
	for range count {
		start := c.off
		block := ObjectBlock{Kind: c.u8()}
		switch block.Kind {
		case 0, 1, 2, 3:
			block.GUID = c.guid()
			if block.GUID == 0 || c.short {
				return nil, errObjectUpdate
			}
			if block.Kind >= 2 {
				block.ObjectType = c.u8()
				if block.ObjectType > 7 || c.short {
					return nil, errObjectUpdate
				}
			}
			if block.Kind != 0 {
				_, consumed, err := DecodeObjectMovementPrefix(data[c.off:])
				if err != nil {
					return nil, err
				}
				block.Movement = c.take(consumed)
			}
			if block.Kind != 1 {
				maskCount := int(c.u8())
				block.Masks = c.take(maskCount * 4)
				words := 0
				for masks := block.Masks; len(masks) != 0; masks = masks[4:] {
					words += bits.OnesCount32(binary.LittleEndian.Uint32(masks))
				}
				block.Values = c.take(words * 4)
			}
		case 4, 5:
			length := c.u32()
			if length > maxBlocks || c.short || int(length) > len(data)-c.off {
				return nil, errObjectUpdate
			}
			block.GUIDs = make([]uint64, 0, length)
			for range length {
				guid := c.guid()
				if guid == 0 || c.short {
					return nil, errObjectUpdate
				}
				block.GUIDs = append(block.GUIDs, guid)
			}
		default:
			return nil, errObjectUpdate
		}
		if c.short {
			return nil, errObjectUpdate
		}
		block.Wire = data[start:c.off]
		blocks = append(blocks, block)
	}
	if c.off != len(data) {
		return nil, errObjectUpdate
	}
	return blocks, nil
}
