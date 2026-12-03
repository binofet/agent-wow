package world

import (
	"bytes"
	"math/bits"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// ROOT can immediately follow an UPDATE, before any gameplay subscriber runs.
// This classifier can only withdraw the existing ground image. A complete
// standalone own movement, actual client write or absolute world entry supplies
// its replacement. Other subjects never supply an origin for this body.
func (m *movementControl) objectUpdate(op uint16, body []byte, self uint64) {
	var own controlObjectBody
	m.info, _, _ = scanControlObjectUpdate(op, body, self, m.info, &own)
	if own.seen {
		m.objectCanFlyImage(own.wire)
	}
}

// The same complete record walk identifies a pending passenger transfer's
// visibility updates. Its second result excludes every record for the mover.
type controlObjectBody struct {
	seen bool
	wire []byte
}

func scanControlObjectUpdate(op uint16, body []byte, self uint64, current []byte, candidate ...*controlObjectBody) ([]byte, bool, *[9]float32) {
	own := controlObjectBody{}
	ownCanonical := true
	defer func() {
		if len(candidate) == 1 {
			*candidate[0] = own
		}
	}()
	data, err := movementinfo.ObjectUpdatePayload(body, op == opcode.SMSGCompressedUpdateObject)
	if err != nil {
		own = controlObjectBody{seen: true}
		return nil, false, nil
	}
	c := teleportCursor{body: data}
	count := c.u32()
	if count > 4096 {
		own = controlObjectBody{seen: true}
		return nil, false, nil
	}
	foreign := true
	var rates *[9]float32
	for range count {
		kind := c.take(1)
		if kind == nil {
			break
		}
		switch kind[0] {
		case 0, 1, 2, 3:
			off := c.offset
			guid := c.guid()
			if guid == self {
				canonical, n := movementinfo.CanonicalMover(c.body[off:])
				if canonical != guid || n != c.offset-off {
					ownCanonical = false
				}
			}
			if guid == 0 {
				c.bad = true
				break
			}
			if guid == self {
				foreign = false
			}
			if kind[0] >= 2 {
				t := c.take(1)
				if t == nil || t[0] > 7 || guid == self && t[0] != 4 {
					c.bad = true
					break
				}
			}
			if kind[0] != 0 {
				movement, n, err := movementinfo.DecodeObjectMovementPrefix(c.body[c.offset:])
				if err != nil {
					c.bad = true
					break
				}
				c.take(n)
				if guid == self {
					own.seen = true
					own.wire = append([]byte(nil), movement.LivingWire...)
					rates = nil
					if movement.Flags&0x20 != 0 {
						rates = &movement.Speeds
					}
					// Exclude the independent client timestamps. A complete
					// stationary ground image can corroborate the old source,
					// but this packet never establishes a new ROOT origin.
					raw := movement.LivingWire
					if !plainMovementInfo(current) || !plainMovementInfo(raw) || movement.Living.Flags&0x1ff != 0 ||
						!bytes.Equal(raw[:6], current[:6]) || !bytes.Equal(raw[10:], current[10:]) {
						current = nil
					}
				}
			}
			if kind[0] != 1 {
				maskCount := c.take(1)
				if maskCount == nil {
					break
				}
				words := 0
				for range maskCount[0] {
					words += bits.OnesCount32(c.u32())
				}
				c.take(words * 4)
			}
		case 4, 5:
			n := c.u32()
			if n > 4096 {
				c.bad = true
				break
			}
			for range n {
				guid := c.guid()
				if guid == 0 {
					c.bad = true
					break
				}
				if guid == self {
					foreign = false
					if kind[0] == 4 {
						own = controlObjectBody{seen: true}
						current = nil
						rates = nil
					}
				}
			}
		default:
			c.bad = true
		}
		if c.bad {
			break
		}
	}
	if !c.complete() {
		own = controlObjectBody{seen: true}
		return nil, false, nil
	}
	if !ownCanonical {
		own = controlObjectBody{seen: true}
	}
	return current, foreign, rates
}

func (m *movementControl) objectCanFlyImage(raw []byte) {
	if len(m.canFlyInfo) > 0 {
		a, _, e1 := movementinfo.DecodePrefix(m.canFlyInfo)
		b, _, e2 := movementinfo.DecodePrefix(raw)
		a.Time, b.Time = 0, 0
		if e1 != nil || e2 != nil || a != b {
			m.canFlyInfo = nil
			return
		}
	} else if m.canFlyPrimed || m.canFlyWrote {
		return
	}
	m.canFlyPrimed = true
	m.setCanFlyImage(raw)
}
