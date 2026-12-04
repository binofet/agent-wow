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
	knockback     bool

	anchored bool
	previous ViewPose
	lastAt   time.Duration
	moveID   uint32
	splineID uint32
}

func (g *followGroundGait) resetVisit(packet capturePacket) {
	g.inVisit = packet.Opcode != opcode.SMSGTransferPending
	g.self = false
	g.sourceControl = g.inVisit
	g.rooted, g.forcedSpline, g.knockback = false, false, false
	g.anchored = false
	if g.inVisit {
		g.mapID = binary.LittleEndian.Uint32(packet.Payload)
	}
}

// observeServer returns true only when the capture proves the viewer's own
// living player was created. It never replaces, edits or suppresses a frame.
func (g *followGroundGait) observeServer(packet capturePacket) bool {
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
			if g.sourceControl {
				g.forcedSpline, g.knockback = false, false
			}
		} else if mover == 0 {
			g.anchored = false
		}
	case opcode.SMSGDestroyObject:
		subject, _ := movementinfo.HullPacketSubject(uint32(packet.Opcode), packet.Payload)
		if subject == g.character.GUID || subject == 0 {
			g.self, g.anchored = false, false
		}
	default:
		g.observeMotion(packet)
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

func (g *followGroundGait) observeMotion(packet capturePacket) {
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
			}
		}
	case opcode.SMSGMoveKnockBack, opcode.MSGMoveKnockBack:
		g.knockback = true
	case opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport:
		g.forcedSpline = true
		if op == opcode.SMSGMonsterMove {
			// The untransported stop packet has no route after its kind.
			_, size := movementinfo.CanonicalMover(body)
			payload := body[size:]
			if subject == g.character.GUID && len(payload) == 18 && payload[0] <= 1 && payload[17] == 1 {
				g.forcedSpline = false
			}
		}
	}
}

func (g *followGroundGait) project(op uint16, body []byte, elapsed, lateness time.Duration) (uint16, []byte) {
	if !g.inVisit || !g.self || !g.sourceControl || g.rooted || g.forcedSpline {
		return 0, nil
	}
	info, ok := movementinfo.OwnFrame(body, g.character.GUID)
	ground := ok && movementflags.GroundCompatible(info.Flags, uint32(info.ExtraFlags)) &&
		info.Flags&movementflags.PassiveModifiers == 0 && info.FallTime == 0
	if g.knockback {
		if op == opcode.MSGMoveFallLand && ground {
			g.knockback = false
		}
		return 0, nil
	}
	if !ground || !movementinfo.OrdinaryFollowMovement(uint32(op)) {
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
	if anchored && previous == next {
		// A finite final spline already stops at this exact endpoint.
		return 0, nil
	}
	// An isolated or delayed sample is itself a real position. It is not
	// evidence of the path or cadence between it and the previous sample.
	if !anchored || delta < time.Millisecond || delta > 2*followSplineWindow || lateness >= delta ||
		math.Hypot(math.Hypot(float64(next.X-previous.X), float64(next.Y-previous.Y)), float64(next.Z-previous.Z)) > maxViewerSplineDistance {
		body := liveSelfMove(g.character, next, g.moveID, uint32(elapsed.Milliseconds()))
		g.moveID++
		return opcode.MSGMoveTeleportAck, body
	}
	g.splineID++
	return opcode.SMSGMonsterMove, liveFacingSplineDuration(g.character.GUID, previous, next, g.splineID,
		uint32(delta.Milliseconds()))
}
