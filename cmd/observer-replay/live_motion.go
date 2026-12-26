package main

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	// A larger jump between adjacent 250 ms observations is a correction or
	// discontinuity for this ground viewer. Snap it rather than drawing a path
	// through unobserved terrain.
	maxViewerSplineDistance = 5
	// A flight master's mount makes 32 yards a second, 8 between two samples.
	// One sample can be missed, so up to twice that is still flight, not a jump.
	maxViewerFlightDistance = 16
	viewerSplineMillis      = uint32(snapshotInterval / time.Millisecond)
)

// livePoseUpdate uses the client's server-driven spline path for a turn or
// ordinary movement. The fallback keeps large corrections exact. The caller
// owns the spline ID separately from the forced-movement acknowledgement order.
func livePoseUpdate(character ViewCharacter, previous, next ViewPose, splineID, order, at uint32) (uint16, []byte) {
	if previous.MapID != next.MapID || previous == next {
		return 0, nil
	}
	dx, dy, dz := float64(next.X)-float64(previous.X), float64(next.Y)-float64(previous.Y), float64(next.Z)-float64(previous.Z)
	if dx*dx+dy*dy+dz*dz > maxViewerFlightDistance*maxViewerFlightDistance {
		return opcode.MSGMoveTeleportAck, liveSelfMove(character, next, order, at)
	}
	return opcode.SMSGMonsterMove, liveFacingSpline(character, previous, next, splineID)
}

// liveFacingSpline mirrors the ordinary Wrath server movement packet for a
// two-point linear path with explicit final facing. An in-place turn is the
// same packet, with a duplicate endpoint and a one-millisecond duration.
// The pose is already in WoW world coordinates and requires no axis rotation.
// See AzerothCore MovementPacketBuilder::WriteCommonMonsterMovePart,
// WriteLinearPath, and Unit::SetFacingTo.
func liveFacingSpline(character ViewCharacter, start, destination ViewPose, splineID uint32) []byte {
	if !validViewerCharacter(character) {
		return nil
	}
	return liveFacingSplineGUID(character.GUID, start, destination, splineID)
}

func liveFacingSplineGUID(guid uint64, start, destination ViewPose, splineID uint32) []byte {
	return liveFacingSplineDuration(guid, start, destination, splineID, viewerSplineMillis)
}

func liveFacingSplineDuration(guid uint64, start, destination ViewPose, splineID, duration uint32) []byte {
	first, last := liveWorldPosition(start), liveWorldPosition(destination)
	if first == nil || last == nil || start.MapID != destination.MapID || guid == 0 {
		return nil
	}
	angle := math.Mod(float64(destination.Orientation), 2*math.Pi)
	if angle < 0 {
		angle += 2 * math.Pi
	}
	packet := liveSplinePrefix(guid, first[4:16], splineID)
	packet = append(packet, 4) // explicit final facing angle
	packet = binary.LittleEndian.AppendUint32(packet, math.Float32bits(float32(angle)))
	packet = binary.LittleEndian.AppendUint32(packet, 0) // linear, ordinary ground spline
	if start.X == destination.X && start.Y == destination.Y && start.Z == destination.Z {
		duration = 1
	}
	packet = binary.LittleEndian.AppendUint32(packet, duration)
	packet = binary.LittleEndian.AppendUint32(packet, 1) // a single destination, no packed intermediate nodes
	return append(packet, last[4:16]...)
}

func liveSplinePrefix(guid uint64, xyz []byte, splineID uint32) []byte {
	packet := append(packedGUID(guid), 0) // no extra-movement toggle
	packet = append(packet, xyz...)
	return binary.LittleEndian.AppendUint32(packet, splineID)
}
