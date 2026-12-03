package movementinfo

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// Unit.h SetSpeed2Opc_table and WorldSession::HandleForceSpeedChangeAck
// define one controller order, NPC broadcast, observer broadcast and ACK
// for each rate in build 12340.
type RateFamily struct {
	Type                         uint8 // build-12340 UnitMoveType
	Order, Spline, Observer, Ack uint16
}

var rateFamilies = [...]RateFamily{
	{0, opcode.SMSGForceWalkSpeedChange, opcode.SMSGSplineSetWalkSpeed, opcode.MSGMoveSetWalkSpeed, opcode.CMSGForceWalkSpeedChangeAck},
	{1, opcode.SMSGForceRunSpeedChange, opcode.SMSGSplineSetRunSpeed, opcode.MSGMoveSetRunSpeed, opcode.CMSGForceRunSpeedChangeAck},
	{2, opcode.SMSGForceRunBackSpeedChange, opcode.SMSGSplineSetRunBackSpeed, opcode.MSGMoveSetRunBackSpeed, opcode.CMSGForceRunBackSpeedChangeAck},
	{3, opcode.SMSGForceSwimSpeedChange, opcode.SMSGSplineSetSwimSpeed, opcode.MSGMoveSetSwimSpeed, opcode.CMSGForceSwimSpeedChangeAck},
	{4, opcode.SMSGForceSwimBackSpeedChange, opcode.SMSGSplineSetSwimBackSpeed, opcode.MSGMoveSetSwimBackSpeed, opcode.CMSGForceSwimBackSpeedChangeAck},
	{5, opcode.SMSGForceTurnRateChange, opcode.SMSGSplineSetTurnRate, opcode.MSGMoveSetTurnRate, opcode.CMSGForceTurnRateChangeAck},
	{6, opcode.SMSGForceFlightSpeedChange, opcode.SMSGSplineSetFlightSpeed, opcode.MSGMoveSetFlightSpeed, opcode.CMSGForceFlightSpeedChangeAck},
	{7, opcode.SMSGForceFlightBackSpeedChange, opcode.SMSGSplineSetFlightBackSpeed, opcode.MSGMoveSetFlightBackSpeed, opcode.CMSGForceFlightBackSpeedChangeAck},
	{8, opcode.SMSGForcePitchRateChange, opcode.SMSGSplineSetPitchRate, opcode.MSGMoveSetPitchRate, opcode.CMSGForcePitchRateChangeAck},
}

var rateByOpcode = func() map[uint32]RateFamily {
	families := make(map[uint32]RateFamily, 4*len(rateFamilies))
	for _, family := range rateFamilies {
		for _, op := range [...]uint16{family.Order, family.Spline, family.Observer, family.Ack} {
			families[uint32(op)] = family
		}
	}
	return families
}()

func RateFamilyFor(op uint32) (RateFamily, bool) {
	family, ok := rateByOpcode[op]
	return family, ok
}

// RateFamilies returns the nine speeds/turn rates in the living update array's order.
func RateFamilies() [9]RateFamily { return rateFamilies }

type RatePacket struct {
	Family             RateFamily
	GUID               uint64
	GUIDSize           int
	Counter, ValueBits uint32
}

// CanonicalMover returns the nonzero packed mover and byte length. A set
// mask bit must encode a nonzero byte of that mover.
func CanonicalMover(body []byte) (uint64, int) {
	c := reader{b: body}
	guid := c.guid()
	if guid == 0 || c.short || bytes.IndexByte(body[1:c.off], 0) >= 0 {
		return 0, 0
	}
	return guid, c.off
}

// ReadMovementRate requires the entire packet, including the extra run-order
// byte or the observer's complete MovementInfo. ACKs use a different layout.
func ReadMovementRate(op uint32, body []byte) (RatePacket, bool) {
	family, known := RateFamilyFor(op)
	if !known {
		return RatePacket{}, false
	}
	guid, size := CanonicalMover(body)
	if guid == 0 {
		return RatePacket{}, false
	}
	order := RatePacket{Family: family, GUID: guid, GUIDSize: size}
	c := reader{b: body, off: size}
	switch uint16(op) {
	case family.Order:
		order.Counter = c.u32()
		if uint16(op) == opcode.SMSGForceRunSpeedChange && c.u8() != 0 {
			return RatePacket{}, false
		}
	case family.Observer:
		info, n, err := DecodePrefix(body[c.off:])
		if err != nil || !info.AllFinite() {
			return RatePacket{}, false
		}
		c.take(n)
	case family.Spline:
	default:
		return RatePacket{}, false
	}
	order.ValueBits = c.u32()
	speed := float64(math.Float32frombits(order.ValueBits))
	return order, !c.short && c.off == len(body) && speed >= 0 && !math.IsInf(speed, 0)
}

func (r RatePacket) Acknowledgement(info Info, clock uint32) ([]byte, error) {
	info.Time = clock
	wire, err := Encode(info)
	if err != nil {
		return nil, err
	}
	body := binary.LittleEndian.AppendUint32(appendGUID(nil, r.GUID), r.Counter)
	body = append(body, wire...)
	return binary.LittleEndian.AppendUint32(body, r.ValueBits), nil
}
