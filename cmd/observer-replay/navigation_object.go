package main

import (
	"encoding/binary"
	"math"
)

// navigationObjectUpdate anchors a visual model on the private navigation realm.
// It is a nonselectable generic game object with no owner or transport.
func navigationObjectUpdate(guid uint64, displayID uint32, pose ViewPose) []byte {
	const guidComponentMask = 0x00ffffff
	entry := uint32(guid>>24) & guidComponentMask
	counter := uint32(guid) & guidComponentMask
	position := liveWorldPosition(pose)
	if guid>>48 != 0xf110 || entry == 0 || counter == 0 || displayID == 0 || position == nil {
		return nil
	}
	xyz, orientation := position[4:16], position[16:20]

	packet := binary.LittleEndian.AppendUint32(nil, 1)
	packet = append(packet, 2) // CREATE_OBJECT for an unowned generic object
	packet = append(packet, packedGUID(guid)...)
	packet = append(packet, 5)                                // TYPEID_GAMEOBJECT
	packet = binary.LittleEndian.AppendUint16(packet, 0x0350) // low GUID, stationary, position, rotation
	packet = append(packet, 0)                                // empty packed transport GUID
	packet = append(packet, xyz...)
	packet = append(packet, xyz...) // position fallback when no transport is present
	packet = append(packet, orientation...)
	packet = binary.LittleEndian.AppendUint32(packet, 0) // transport orientation
	packet = binary.LittleEndian.AppendUint32(packet, counter)
	// The client infers a positive W. A yaw-only quaternion stores its signed
	// Z in the lowest 21 bits, with X and Y zero.
	z, w := math.Sincos(float64(pose.Orientation) / 2)
	if w < 0 {
		z = -z
	}
	rotation := uint64(int64(z*(1<<20))) & 0x1fffff
	packet = binary.LittleEndian.AppendUint64(packet, rotation)

	return appendViewFields(packet, []viewUpdateField{
		{0x00, uint32(guid)}, {0x01, uint32(guid >> 32)},
		{0x02, 0x21},                // TYPEMASK_OBJECT | TYPEMASK_GAMEOBJECT
		{0x03, entry},               // OBJECT_FIELD_ENTRY
		{0x04, math.Float32bits(1)}, // OBJECT_FIELD_SCALE_X
		{0x08, displayID},           // GAMEOBJECT_DISPLAYID
		{0x09, 0x10},                // GO_FLAG_NOT_SELECTABLE
		{0x0d, math.Float32bits(1)}, // GAMEOBJECT_PARENTROTATION W (identity)
		{0x11, 0x00000501},          // GO_STATE_READY and GAMEOBJECT_TYPE_GENERIC
	})
}
