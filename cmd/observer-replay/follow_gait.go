package main

import (
	"encoding/binary"
	"math"
	"slices"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const followSplineWindow = time.Duration(viewerSplineMillis) * time.Millisecond
const followGroundTranslation uint32 = 0x0f // forward, backward, and either strafe direction

// Observed gait owns only the interpolation between trusted, recorded self
// samples. The capture's original server frames still own the world and modes.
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
	activeTo time.Duration
	moveID   uint32
	splineID uint32
}

func (g *followGroundGait) resetVisit(packet capturePacket) {
	g.inVisit = packet.Opcode != opcode.SMSGTransferPending
	g.self = false
	g.sourceControl = g.inVisit
	g.rooted, g.forcedSpline, g.knockback = false, false, false
	g.forcedUntil, g.activeTo = 0, 0
	g.anchored = false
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
			g.anchored = false
			g.sourceControl = packet.Payload[size] == 1
		} else if mover == 0 {
			g.anchored = false
		}
	case opcode.SMSGDestroyObject:
		subject, _ := movementinfo.HullPacketSubject(uint32(packet.Opcode), packet.Payload)
		if subject == g.character.GUID || subject == 0 {
			g.self, g.anchored = false, false
		}
	default:
		g.observeMotion(packet, now)
	}
	return false
}

func (g *followGroundGait) observeObjects(packet capturePacket) bool {
	blocks, err := movementinfo.ObjectUpdateBlocks(packet.Payload, packet.Opcode == opcode.SMSGCompressedUpdateObject)
	if err != nil {
		g.self, g.anchored = false, false
		return false
	}
	created := false
	for _, block := range blocks {
		if slices.Contains(block.GUIDs, g.character.GUID) {
			g.self, g.anchored, created = false, false, false
		}
		if block.GUID != g.character.GUID || block.Kind == 0 {
			continue
		}
		g.anchored = false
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
	g.anchored = false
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
				g.forcedUntil, g.activeTo = 0, 0
			}
		}
	case opcode.SMSGMoveKnockBack, opcode.MSGMoveKnockBack:
		g.knockback = true
		g.activeTo = 0
	case opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport:
		g.forcedSpline, g.forcedUntil, g.activeTo = true, 0, 0
		mover, size := movementinfo.CanonicalMover(body)
		if op == opcode.SMSGMonsterMove && mover == g.character.GUID {
			if duration, known := finiteFollowSpline(body[size:]); known {
				g.forcedSpline = duration > 0
				g.forcedUntil = now + duration
			}
		}
	}
}

// Recognize only the complete, untransported stop and the ordinary linear
// single-endpoint layouts emitted by the maintained spline writer. Packed
// paths, transport, and other spline flags have no guessed expiry.
func finiteFollowSpline(body []byte) (time.Duration, bool) {
	if len(body) < 18 || body[0] > 1 || !validSplineXYZ(body[1:13]) {
		return 0, false
	}
	flagsAt := 18
	switch body[17] {
	case 0:
	case 1:
		return 0, len(body) == flagsAt
	case 4:
		flagsAt += 4
		if len(body) < flagsAt {
			return 0, false
		}
		angle := math.Float32frombits(binary.LittleEndian.Uint32(body[18:22]))
		if !(math.Abs(float64(angle)) <= 40000) {
			return 0, false
		}
	default:
		return 0, false
	}
	if len(body) != flagsAt+24 || binary.LittleEndian.Uint32(body[flagsAt:]) != 0 ||
		binary.LittleEndian.Uint32(body[flagsAt+8:]) != 1 || !validSplineXYZ(body[flagsAt+12:]) {
		return 0, false
	}
	duration := binary.LittleEndian.Uint32(body[flagsAt+4:])
	return time.Duration(duration) * time.Millisecond, duration != 0
}

func validSplineXYZ(xyz []byte) bool {
	var pose [16]byte
	copy(pose[:], xyz)
	return validPose(pose[:])
}

// A control-off or ground root may carry no replacement pose. Stop the
// local interpolation at its last recorded endpoint before replaying the
// original order. There is no extrapolation beyond that observed point.
func (g *followGroundGait) stopBeforeAuthority(packet capturePacket, now time.Duration) []byte {
	if !g.inVisit || !g.self || now >= g.activeTo {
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
	pose := liveWorldPosition(g.previous)
	g.activeTo = 0
	return append(liveSplinePrefix(g.character.GUID, pose[4:16], g.splineID), 1)
}

func (g *followGroundGait) project(op uint16, body []byte, elapsed, lateness time.Duration) (uint16, []byte) {
	info, ok := movementinfo.OwnFrame(body, g.character.GUID)
	ground := ok && movementflags.GroundCompatible(info.Flags, uint32(info.ExtraFlags)) &&
		info.Flags&movementflags.PassiveModifiers == 0
	if op == opcode.MSGMoveFallLand {
		if g.inVisit && g.self && ground {
			g.knockback = false
		}
		g.anchored = false
		return 0, nil
	}
	now := elapsed + max(lateness, 0)
	if g.forcedSpline && g.forcedUntil != 0 && now >= g.forcedUntil {
		g.forcedSpline, g.forcedUntil = false, 0
	}
	if !g.inVisit || !g.self || !g.sourceControl || g.rooted || g.forcedSpline || g.knockback {
		return 0, nil
	}
	if !ground || info.FallTime != 0 || !movementinfo.OrdinaryFollowMovement(uint32(op)) {
		g.anchored = false
		return 0, nil
	}
	next := ViewPose{MapID: g.mapID, X: info.X, Y: info.Y, Z: info.Z, Orientation: info.Orientation}
	if liveWorldPosition(next) == nil {
		g.anchored = false
		return 0, nil
	}
	previous, anchored := g.previous, g.anchored
	delta := elapsed - g.lastAt
	g.previous, g.lastAt, g.anchored = next, elapsed, true
	active := now < g.activeTo
	stop := op == opcode.MSGMoveStop || op == opcode.MSGMoveStopStrafe && info.Flags&followGroundTranslation == 0
	if anchored && previous == next && !(active && stop) {
		return 0, nil
	}
	// A delayed sample or a sample still overlapping a previous local spline
	// proves its own endpoint only. An explicit stop also cuts a live spline.
	duration := delta - max(lateness, 0)
	if !anchored || active || stop || duration < time.Millisecond || delta > 2*followSplineWindow ||
		math.Hypot(math.Hypot(float64(next.X-previous.X), float64(next.Y-previous.Y)), float64(next.Z-previous.Z)) > maxViewerSplineDistance {
		g.activeTo = 0
		body := liveSelfMove(g.character, next, g.moveID, uint32(elapsed.Milliseconds()))
		g.moveID++
		return opcode.MSGMoveTeleportAck, body
	}
	millis := uint32(duration.Milliseconds())
	if next.X == previous.X && next.Y == previous.Y && next.Z == previous.Z {
		millis = 1 // Native in-place facing packet has no translational duration.
	}
	g.activeTo = now + time.Duration(millis)*time.Millisecond
	g.splineID++
	return opcode.SMSGMonsterMove, liveFacingSplineDuration(g.character.GUID, previous, next, g.splineID, millis)
}
