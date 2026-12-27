package main

import (
	"encoding/binary"
	"math"
	"slices"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const followDiscontinuityInterval = 2 * snapshotInterval
const followGroundDirections uint32 = 0xff // Translation, turn and pitch flags, excluding walk mode.
const followSwimming uint32 = 0x200000
const followSwimVertical uint32 = 0x400000 | 0x800000 // Ascending and descending.

// The copied client drives its own ground animation from recorded movement.
// The capture's original server frames still own the world and modes.
type followGroundGait struct {
	character ViewCharacter
	mapID     uint32
	inVisit   bool
	self      bool

	sourceControl bool
	rooted        bool
	forcedSpline  bool
	forcedUntil   time.Duration
	knockback     bool

	anchored bool
	previous ViewPose
	lastAt   time.Duration
	lastTime uint32
	moving   bool
	placed   bool // Standing where place left it. Only a start makes it run again.
	moveID   uint32
}

func (g *followGroundGait) resetVisit(packet capturePacket) {
	g.inVisit = packet.Opcode != opcode.SMSGTransferPending
	g.self = false
	g.sourceControl = g.inVisit
	g.rooted, g.forcedSpline, g.knockback = false, false, false
	g.forcedUntil = 0
	g.anchored, g.moving, g.placed = false, false, false
	if g.inVisit {
		g.mapID = binary.LittleEndian.Uint32(packet.Payload)
	}
}

// observeServer returns true only when the capture proves the viewer's own
// living player was created. It never replaces, edits or suppresses a frame.
func (g *followGroundGait) observeServer(packet capturePacket, now time.Duration) bool {
	switch packet.Opcode {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGTransferPending, opcode.SMSGNewWorld:
		g.resetVisit(packet)
	case opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject:
		return g.observeObjects(packet)
	case opcode.SMSGClientControlUpdate:
		mover, size := capturedControl(packet.Payload)
		if mover == g.character.GUID {
			g.anchored, g.moving = false, false
			g.sourceControl = packet.Payload[size] == 1
		} else if mover == 0 {
			g.anchored = false
		}
	case opcode.SMSGDestroyObject:
		subject, _ := movementinfo.HullPacketSubject(uint32(packet.Opcode), packet.Payload)
		if subject == g.character.GUID || subject == 0 {
			g.self, g.anchored, g.moving = false, false, false
		}
	default:
		g.observeMotion(packet, now)
	}
	return false
}

func (g *followGroundGait) observeObjects(packet capturePacket) bool {
	blocks, err := movementinfo.ObjectUpdateBlocks(packet.Payload, packet.Opcode == opcode.SMSGCompressedUpdateObject)
	if err != nil {
		g.self, g.anchored, g.moving = false, false, false
		return false
	}
	created := false
	for _, block := range blocks {
		if slices.Contains(block.GUIDs, g.character.GUID) {
			g.self, g.anchored, g.moving, created = false, false, false, false
		}
		if block.GUID != g.character.GUID || block.Kind == 0 {
			continue
		}
		g.anchored, g.moving = false, false
		move, _, err := movementinfo.DecodeObjectMovementPrefix(block.Movement)
		if err != nil {
			g.self, created = false, false
			continue
		}
		if block.Kind == 2 || block.Kind == 3 {
			g.self = g.inVisit && ownLivingCreate(block)
			created = g.self
		}
		if len(move.LivingWire) != 0 {
			g.rooted = move.Living.Flags&0x800 != 0
			g.forcedSpline = move.Living.Flags&0x08000000 != 0
			g.forcedUntil = 0
		}
	}
	return created
}

func ownLivingCreate(block movementinfo.ObjectBlock) bool {
	return (block.Kind == 2 || block.Kind == 3) && block.ObjectType == 4 &&
		len(block.Movement) >= 2 && binary.LittleEndian.Uint16(block.Movement)&0x21 == 0x21
}

func capturedControl(body []byte) (uint64, int) {
	mover, size := movementinfo.CanonicalMover(body)
	if mover == 0 || len(body) != size+1 || body[size] > 1 {
		return 0, 0
	}
	return mover, size
}

func controlOffAfter(packet capturePacket, self uint64) uint64 {
	switch packet.Opcode {
	case opcode.SMSGClientControlUpdate:
		if mover, size := capturedControl(packet.Payload); mover != 0 && packet.Payload[size] == 1 {
			return mover
		}
	case opcode.MSGMoveTeleport, opcode.MSGMoveTeleportAck:
		if mover, _ := movementinfo.CanonicalMover(packet.Payload); mover == self {
			return self
		}
	}
	return 0
}

func (g *followGroundGait) observeMotion(packet capturePacket, now time.Duration) {
	op, body := packet.Opcode, packet.Payload
	subject, relevant := movementinfo.HullPacketSubject(uint32(op), body)
	if !relevant {
		switch op {
		case opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot, opcode.MSGMoveRoot, opcode.MSGMoveUnroot:
			subject, _ = movementinfo.CanonicalMover(body)
		default:
			return
		}
	}
	if subject != 0 && subject != g.character.GUID {
		return
	}
	g.anchored, g.moving = false, false
	switch op {
	case opcode.SMSGForceMoveRoot, opcode.MSGMoveRoot:
		g.rooted = true
	case opcode.SMSGForceMoveUnroot, opcode.MSGMoveUnroot:
		_, size := movementinfo.CanonicalMover(body)
		_, moveOK := movementinfo.OwnFrame(body, g.character.GUID)
		if subject == g.character.GUID && (op == opcode.SMSGForceMoveUnroot && len(body) == size+4 ||
			op == opcode.MSGMoveUnroot && moveOK) {
			g.rooted = false
		}
	case opcode.MSGMoveTeleportAck:
		_, size := movementinfo.CanonicalMover(body)
		if subject == g.character.GUID && len(body) >= size+4 {
			if info, consumed, err := movementinfo.DecodePrefix(body[size+4:]); err == nil && info.AllFinite() &&
				len(body) == size+4+consumed && movementflags.GroundCompatible(info.Flags, uint32(info.ExtraFlags)) {
				g.forcedSpline, g.knockback = false, false
				g.forcedUntil = 0
			}
		}
	case opcode.SMSGMoveKnockBack, opcode.MSGMoveKnockBack:
		g.knockback = true
	case opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport:
		g.forcedSpline, g.forcedUntil = true, 0
		mover, size := movementinfo.CanonicalMover(body)
		if op == opcode.SMSGMonsterMove && mover == g.character.GUID {
			if duration, known := finiteFollowSpline(body[size:]); known {
				g.forcedSpline = duration > 0
				g.forcedUntil = now + duration
			}
		}
	}
}

// The parts of a spline packet's flags that change its layout or its end.
const (
	splineParabolic  = 0x00000800
	splineCurve      = 0x00042000 // Flying, Catmull-Rom: every point in full.
	splineCyclic     = 0x00080000
	splineAnimation  = 0x00200000
	splineFrozen     = 0x00400000
	splineStop       = 1
	splineFaceSpot   = 2
	splineFaceTarget = 3
	splineFaceAngle  = 4
)

// finiteFollowSpline tells how long an untransported spline takes. A flight that
// arrives ends without another packet, so its own duration is the only word on
// it. A packet that does not fit the layout to its last byte has no known end,
// and neither has a circle. See AzerothCore PacketBuilder::WriteMonsterMove.
func finiteFollowSpline(body []byte) (time.Duration, bool) {
	if len(body) < 18 || body[0] > 1 || !validSplineXYZ(body[1:13]) {
		return 0, false
	}
	facing, rest := body[17], body[18:]
	take := func(size int) []byte {
		if len(rest) < size {
			rest = nil
			return make([]byte, size) // Zeroes: no duration, so no known end.
		}
		part := rest[:size]
		rest = rest[size:]
		return part
	}
	word := func() uint32 { return binary.LittleEndian.Uint32(take(4)) }
	switch facing {
	case 0:
	case splineStop:
		return 0, len(rest) == 0
	case splineFaceSpot:
		take(12)
	case splineFaceTarget:
		take(8)
	case splineFaceAngle:
		if angle := math.Float32frombits(word()); !(math.Abs(float64(angle)) <= 40000) {
			return 0, false
		}
	default:
		return 0, false
	}
	flags := word()
	if flags&(splineCyclic|splineFrozen) != 0 {
		return 0, false
	}
	if flags&splineAnimation != 0 {
		take(5)
	}
	duration := word()
	if flags&splineParabolic != 0 {
		take(8)
	}
	points := int(word())
	if points == 0 || points > len(rest) {
		return 0, false
	}
	size := 12 + 4*(points-1) // The end in full, the points between packed.
	if flags&splineCurve != 0 {
		size = 12 * points
	}
	if len(rest) != size || !validSplineXYZ(rest[:12]) {
		return 0, false
	}
	return time.Duration(duration) * time.Millisecond, duration != 0
}

func validSplineXYZ(xyz []byte) bool {
	var pose [16]byte
	copy(pose[:], xyz)
	return validPose(pose[:])
}

// A control-off or root can lack a replacement pose. Stop local prediction at
// the last recorded ground position before forwarding that authority.
func (g *followGroundGait) stopBeforeAuthority(packet capturePacket) []byte {
	if !g.inVisit || !g.self || !g.moving {
		return nil
	}
	switch packet.Opcode {
	case opcode.SMSGClientControlUpdate:
		mover, size := capturedControl(packet.Payload)
		if mover != g.character.GUID || packet.Payload[size] != 0 {
			return nil
		}
	case opcode.SMSGForceMoveRoot:
		mover, size := movementinfo.CanonicalMover(packet.Payload)
		if mover != g.character.GUID || len(packet.Payload) != size+4 {
			return nil
		}
	case opcode.MSGMoveRoot:
		if _, ok := movementinfo.OwnFrame(packet.Payload, g.character.GUID); !ok {
			return nil
		}
	default:
		return nil
	}
	return g.place(g.previous, g.lastTime)
}

func (g *followGroundGait) place(pose ViewPose, movementTime uint32) []byte {
	g.moving, g.placed = false, true
	body := liveSelfMove(g.character, pose, g.moveID, movementTime)
	g.moveID++
	return body
}

func (g *followGroundGait) relay(op uint16, body []byte, elapsed, lateness time.Duration) (uint16, []byte) {
	if !observercapture.MovementOpcode(uint32(op)) {
		return 0, nil
	}
	mover, _ := movementinfo.CanonicalMover(body)
	if mover == 0 || mover != g.character.GUID {
		return 0, nil
	}
	info, ok := movementinfo.OwnFrame(body, g.character.GUID)
	ground := ok && movementflags.GroundCompatible(info.Flags, uint32(info.ExtraFlags)) &&
		info.Flags&movementflags.PassiveModifiers == 0
	if op == opcode.MSGMoveFallLand && g.inVisit && g.self && ground {
		g.knockback = false
	}
	late := max(lateness, 0)
	now := elapsed + late
	if g.forcedSpline && g.forcedUntil != 0 && now >= g.forcedUntil {
		g.forcedSpline, g.forcedUntil = false, 0
	}
	if !g.inVisit || !g.self || !g.sourceControl || g.rooted || g.forcedSpline || g.knockback {
		return 0, nil
	}
	next := ViewPose{MapID: g.mapID, X: info.X, Y: info.Y, Z: info.Z, Orientation: info.Orientation}
	ground = ground && info.FallTime == 0 && relayGroundOpcode(op)
	swims := ok && swimCompatible(info) && movementinfo.OrdinaryFollowMovement(uint32(op))
	if !ground && !swims || liveWorldPosition(next) == nil {
		g.anchored = false
		if g.moving {
			return opcode.MSGMoveTeleportAck, g.place(g.previous, g.lastTime)
		}
		return 0, nil
	}

	previous, anchored := g.previous, g.anchored
	delta := elapsed - g.lastAt
	g.previous, g.lastAt, g.lastTime, g.anchored = next, elapsed, info.Time, true
	if anchored {
		// Discontinuities place the avatar at an observed point. A packet that is
		// only late stays the original: to place a runner stops its legs.
		// Same-position movement transitions remain original frames.
		distance := math.Hypot(math.Hypot(float64(next.X)-float64(previous.X), float64(next.Y)-float64(previous.Y)), float64(next.Z)-float64(previous.Z))
		if distance > 0 && (delta < time.Millisecond || delta > followDiscontinuityInterval || distance > maxViewerSplineDistance) {
			return opcode.MSGMoveTeleportAck, g.place(next, info.Time)
		}
	}
	g.moving = info.Flags&followGroundDirections != 0 || swims && info.Flags&followSwimVertical != 0
	if g.placed && (op == opcode.MSGMoveHeartbeat || op == opcode.MSGMoveSetFacing) {
		// The copied client moves a placed avatar along with these two, but it
		// leaves the legs standing. The packet that starts the same movement does not.
		if start := startOf(info.Flags); start != 0 {
			op = start
		}
	}
	g.placed = false
	return op, body
}

// swimCompatible accepts a swimmer that the client moves by itself. The recorded
// packet carries the depth and the pitch, so the copied client swims the same line.
func swimCompatible(info movementinfo.Info) bool {
	return info.Flags&followSwimming != 0 && info.Flags&movementflags.PassiveModifiers == 0 &&
		movementflags.GroundCompatible(info.Flags&^(followSwimming|followSwimVertical), uint32(info.ExtraFlags))
}

// startOf names the packet a client sends when it begins to move this way.
func startOf(flags uint32) uint16 {
	switch {
	case flags&0x1 != 0:
		return opcode.MSGMoveStartForward
	case flags&0x2 != 0:
		return opcode.MSGMoveStartBackward
	case flags&0x4 != 0:
		return opcode.MSGMoveStartStrafeLeft
	case flags&0x8 != 0:
		return opcode.MSGMoveStartStrafeRight
	}
	return 0
}

func relayGroundOpcode(op uint16) bool {
	switch op {
	case opcode.MSGMoveStartSwim, opcode.MSGMoveStartAscend, opcode.MSGMoveStartDescend, opcode.MSGMoveStopAscend:
		return false // Without the swimming flag these do not fit. A stopped swim is on the ground again.
	default:
		return movementinfo.OrdinaryFollowMovement(uint32(op))
	}
}
