package world

import (
	"context"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const fallingFlag = 0x1000

type ownJumpTailKey struct{}

// ownJumpTail reports whether a frame only completes the jump this client
// already launched and wrote for the current body: a later falling sample
// with the same launch, the landing of that jump, or the STOP written at that
// landing. A realm speed order governs input after it. It cannot alter a
// launched jump, and a real client keeps falling and lands while the order
// is outstanding. Holding these frames for the order instead left the body in
// the air with an order that its airborne frame cannot answer (jump_present):
// knockbacks were withheld, its position was lost, and only a reconnect
// recovered it (live DMW 2026-12-15 20:23).
//
// The rate order is then answered from the landed frame, exactly as a
// committed knockback landing is completed before its order's ACK.
func (e *engine) ownJumpTail(op uint32, body []byte) bool {
	last := e.lastWrittenPose.packet
	scope := e.transport.scope
	if last == nil || !sameBodyScope(last.GetTransportScope(), scope) {
		return false
	}
	prev, ok := movementinfo.OwnFrame(last.Payload, scope.GetSelfGuid())
	next, nextOK := movementinfo.OwnFrame(body, scope.GetSelfGuid())
	if !ok || !nextOK || !prev.AllFinite() || !next.AllFinite() || prev.TransportPresent || next.TransportPresent ||
		prev.ExtraFlags != 0 || next.ExtraFlags != 0 || next.PitchPresent || next.SplineElevationPresent {
		return false
	}
	switch last.Opcode {
	case opcode.MSGMoveJump, opcode.MSGMoveHeartbeat:
		if !prev.JumpPresent || prev.Flags&fallingFlag == 0 {
			return false
		}
		switch op {
		case opcode.MSGMoveHeartbeat:
			return next.Flags == prev.Flags && next.JumpPresent && next.Jump == prev.Jump && next.FallTime >= prev.FallTime
		case opcode.MSGMoveFallLand:
			return next.Flags == prev.Flags&^fallingFlag && !next.JumpPresent && next.FallTime >= prev.FallTime
		}
	case opcode.MSGMoveFallLand:
		return op == opcode.MSGMoveStop && prev.Flags&fallingFlag == 0 && next.Flags&0xff == 0 && next.Flags&fallingFlag == 0 &&
			!next.JumpPresent && next.X == prev.X && next.Y == prev.Y && next.Z == prev.Z
	}
	return false
}

func withOwnJumpTail(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownJumpTailKey{}, true)
}

func isOwnJumpTail(ctx context.Context) bool {
	tail, _ := ctx.Value(ownJumpTailKey{}).(bool)
	return tail
}
