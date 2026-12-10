package world

import (
	"bytes"
	"encoding/binary"
	"errors"
	"time"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The core handles connection lifecycle and server-commanded movement ACKs.
// Gameplay payloads are still routed unchanged to registered modules.
func (e *engine) handlePacket(p packet) (bool, error) {
	op, body := p.opcode, p.body
	rootImpulse := e.knockbackRootSource(op, body, p.receivedAt)
	e.observeKnockbackRecoveryFacts(op, body)
	beforeBody := e.transport.scope.GetMotionRevision()
	if err := e.receiveWaterWalk(op, body); err != nil {
		return false, err
	}
	if err := e.receiveCanFlyClear(op, body); err != nil {
		return false, err
	}
	if op == opcode.SMSGMoveKnockBack && !transportClearlyForeign(op, body, e.transport.scope.GetSelfGuid()) {
		e.movement.canFlyInfo = nil
		return false, e.knockbackOrder(body, p.receivedAt)
	}
	e.observeTransportScope(op, body)
	if e.s != nil {
		var clock uint32
		if op == opcode.SMSGLoginVerifyWorld || op == opcode.SMSGNewWorld || op == opcode.MSGMoveTeleportAck {
			clock = e.timestamp()
		}
		if (op == opcode.SMSGUpdateObject || op == opcode.SMSGCompressedUpdateObject) && len(e.rates.current) != 0 {
			var rates *[9]float32
			var own controlObjectBody
			e.movement.info, _, rates = scanControlObjectUpdate(op, body, e.s.state.Character.GUID, e.movement.info, &own)
			if own.seen {
				e.movement.objectCanFlyImage(own.wire)
			}
			if rates != nil {
				e.rates.observeLiving(*rates, e.transport.scope.MotionRevision)
			}
		} else {
			e.movement.observed(op, body, e.s.state.Character.GUID, clock)
		}
	}
	e.observeCanFlyImage(op, body, beforeBody)
	switch op {
	case opcode.SMSGLoginVerifyWorld:
		if len(body) != 20 {
			return false, errors.New("invalid login verification length")
		}
		e.verified = true
		e.checkReady()
	case opcode.SMSGTimeSyncReq:
		if len(body) != 4 {
			return false, errors.New("invalid time-sync request")
		}
		response := binary.LittleEndian.AppendUint32(nil, binary.LittleEndian.Uint32(body))
		response = binary.LittleEndian.AppendUint32(response, e.timestamp())
		if err := e.write(opcode.CMSGTimeSyncResp, response); err != nil {
			return false, err
		}
		e.synced = true
		e.checkReady()
	case opcode.MSGMoveTeleportAck, opcode.SMSGNewWorld:
		if replyOp, reply, valid := teleportAcknowledgement(op, body, e.s.state.Character.GUID, e.timestamp()); valid {
			if op == opcode.SMSGNewWorld {
				return false, e.writeWorldportAcknowledgement(replyOp, reply)
			}
			if err := e.write(replyOp, reply); err != nil {
				return false, err
			}
			e.acknowledgedPlacement(body, reply)
			return false, nil
		}
		if op == opcode.SMSGNewWorld {
			e.transport.worldportAckUnavailable()
			e.publishTransportScope()
		}
	case opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot:
		incomingControl := e.noteRootControl(op, body)
		if rootImpulse != nil && incomingControl != nil {
			rootImpulse.root = &knockbackRootControl{op: op, body: append([]byte(nil), body...), scope: incomingControl, at: p.receivedAt}
			if rootImpulse.finished {
				rootImpulse.root.landing = rootImpulse.landed
			}
			return false, e.writeKnockbackRoot(rootImpulse)
		}
		if replyOp, reply, info, valid := e.movement.acknowledgement(op, body, e.s.state.Character.GUID, e.timestamp()); valid {
			if err := e.write(replyOp, reply); err != nil {
				return false, err
			}
			e.movement.info = info
			if op == opcode.SMSGForceMoveUnroot && incomingControl != nil {
				// The realm applies this ACK's frame as the current body
				// (HandleMoveRootAck -> ProcessMovementInfo). Retain the exact
				// written UNROOT ACK as the source for speed orders held while
				// rooted; otherwise they wait for a fresh pose that no movement
				// write can produce until they are acknowledged.
				e.rates.modePose = &modv1.WorldPacket{Opcode: replyOp, Payload: bytes.Clone(reply), TransportScope: e.transport.snapshot()}
			}
			e.rootControlWritten(op, incomingControl, info)
			e.canFlyRootWritten(incomingControl, info)
		}

	case opcode.SMSGPong:
		if len(body) != 4 {
			return false, errors.New("invalid pong")
		}
		sequence := binary.LittleEndian.Uint32(body)
		if sent, ok := e.pings[sequence]; ok {
			if time.Since(sent) >= e.timing.pong {
				delete(e.pings, sequence)
				return false, nil
			}
			e.latency = uint32(time.Since(sent) / time.Millisecond)
			for id, at := range e.pings {
				if !at.After(sent) {
					delete(e.pings, id)
				}
			}
			e.pongTimer.Reset(e.timing.pong)
		}
	case opcode.SMSGCharacterLoginFailed:
		if len(body) != 1 {
			return false, errors.New("invalid login rejection")
		}
		return false, &LoginError{Code: body[0]}
	case opcode.SMSGLogoutResponse:
		if len(body) != 5 || body[4] > 1 {
			return false, errors.New("invalid logout response")
		}
		reason := binary.LittleEndian.Uint32(body)
		if reason != 0 && e.logout != nil {
			op := e.logout
			e.logout = nil
			e.logoutTimer.Stop()
			e.logoutDeadline = nil
			e.s.modules.Resume()
			e.publish()
			op.err = &LogoutError{Reason: reason}
			close(op.done)
		}
	case opcode.SMSGLogoutComplete:
		if len(body) != 0 {
			return false, errors.New("invalid logout completion")
		}
		return true, nil
	case opcode.SMSGWardenData:
		reply, err := e.s.conn.WardenResponse(body)
		if err != nil {
			return false, err
		}
		if reply != nil {
			return false, e.write(opcode.CMSGWardenData, reply)
		}
	}
	return false, nil
}
