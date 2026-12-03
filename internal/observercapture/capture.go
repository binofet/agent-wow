// Package observercapture records world packets for local spectator playback.
package observercapture

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const format = "warcraft-buddy-packets-v1"
const maxCaptureBytes = 64 << 20

type character struct {
	GUID uint64 `json:"guid,string"`
	Name string `json:"name"`
}

type header struct {
	Format    string    `json:"format"`
	Character character `json:"character"`
}

type packet struct {
	AtMS      int64  `json:"atMs"`
	Direction string `json:"direction"`
	Opcode    uint32 `json:"opcode"`
	Payload   []byte `json:"payload"`
}

// Recorder accepts packets from a single session owner. Packet handling never
// waits for disk I/O. Overflow ends the recording at a contiguous prefix.
type Recorder struct {
	started  time.Time
	packets  chan packet
	result   chan error
	bytes    int
	failure  error
	complete bool
}

func Create(path string, guid uint64, name string) (*Recorder, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(file).Encode(header{Format: format, Character: character{GUID: guid, Name: name}}); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	r := &Recorder{started: time.Now(), packets: make(chan packet, 256), result: make(chan error, 1)}
	go func() {
		r.result <- errors.Join(r.write(file), file.Close())
	}()
	return r, nil
}

func (r *Recorder) Server(op uint16, body []byte) {
	if r != nil && ServerOpcode(op) {
		r.record("server", uint32(op), body)
	}
}

func (r *Recorder) ClientMovement(op uint32, body []byte) {
	if r != nil && MovementOpcode(op) {
		r.record("client", op, body)
	}
}

// ServerOpcode reports whether a world packet is part of a spectator capture.
func ServerOpcode(op uint16) bool {
	if MovementOpcode(uint32(op)) {
		return true
	}
	switch op {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGNewWorld, opcode.SMSGTransferPending,
		opcode.SMSGLoginSettimespeed, opcode.SMSGFeatureSystemStatus, opcode.SMSGTutorialFlags,
		opcode.SMSGInitWorldStates, opcode.SMSGUpdateWorldState, opcode.SMSGSetPhaseShift,
		opcode.SMSGUpdateObject, opcode.SMSGCompressedUpdateObject, opcode.SMSGDestroyObject,
		opcode.SMSGMonsterMove, opcode.SMSGMonsterMoveTransport, opcode.SMSGGameobjectDespawnAnim,
		opcode.SMSGNameQueryResponse, opcode.SMSGCreatureQueryResponse, opcode.SMSGGameobjectQueryResponse,
		opcode.SMSGItemQuerySingleResponse, opcode.SMSGEmote, opcode.SMSGStandstateUpdate,
		opcode.SMSGAttackstart, opcode.SMSGAttackstop, opcode.SMSGAttackerstateupdate,
		opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGPlaySpellVisual,
		opcode.MSGChannelStart, opcode.MSGChannelUpdate,
		opcode.SMSGAuraUpdate, opcode.SMSGAuraUpdateAll, opcode.SMSGPowerUpdate,
		opcode.SMSGForceMoveRoot, opcode.SMSGForceMoveUnroot, opcode.SMSGForceRunSpeedChange,
		opcode.SMSGForceWalkSpeedChange, opcode.SMSGMoveKnockBack, opcode.MSGMoveTeleport,
		opcode.MSGMoveTeleportAck, opcode.MSGMoveKnockBack, opcode.MSGMoveRoot, opcode.MSGMoveUnroot,
		opcode.SMSGClientControlUpdate:
		return true
	default:
		return false
	}
}

// MovementOpcode reports whether an outgoing packet describes ordinary movement.
func MovementOpcode(op uint32) bool {
	switch op {
	case opcode.MSGMoveStartForward, opcode.MSGMoveStartBackward, opcode.MSGMoveStop,
		opcode.MSGMoveStartStrafeLeft, opcode.MSGMoveStartStrafeRight, opcode.MSGMoveStopStrafe,
		opcode.MSGMoveStartTurnLeft, opcode.MSGMoveStartTurnRight, opcode.MSGMoveStopTurn,
		opcode.MSGMoveStartPitchUp, opcode.MSGMoveStartPitchDown, opcode.MSGMoveStopPitch,
		opcode.MSGMoveJump, opcode.MSGMoveFallLand, opcode.MSGMoveSetRunMode, opcode.MSGMoveSetWalkMode,
		opcode.MSGMoveStartSwim, opcode.MSGMoveStopSwim, opcode.MSGMoveStartAscend, opcode.MSGMoveStopAscend,
		opcode.MSGMoveStartDescend, opcode.MSGMoveSetFacing, opcode.MSGMoveSetPitch, opcode.MSGMoveHeartbeat:
		return true
	default:
		return false
	}
}

func (r *Recorder) record(direction string, op uint32, body []byte) {
	if r.failure != nil {
		return
	}
	// Include base64 expansion and the packet's JSON fields in the budget.
	size := (len(body)+2)/3*4 + 100
	if r.bytes+size > maxCaptureBytes {
		r.failure = errors.New("spectator capture reached its 64 MiB limit")
		return
	}
	if len(r.packets) == cap(r.packets) {
		r.failure = errors.New("spectator capture could not keep up with world packets")
		return
	}
	r.packets <- packet{
		AtMS: time.Since(r.started).Milliseconds(), Direction: direction, Opcode: op,
		Payload: append(make([]byte, 0, len(body)), body...),
	}
	r.bytes += size
}

// Finish drains the recording after the session has stopped processing packets.
func (r *Recorder) Finish(complete bool) error {
	r.complete = complete && r.failure == nil
	close(r.packets)
	return errors.Join(r.failure, <-r.result)
}

func (r *Recorder) write(file *os.File) error {
	buf := bufio.NewWriterSize(file, 64<<10)
	enc := json.NewEncoder(buf)
	for packet := range r.packets {
		if err := enc.Encode(packet); err != nil {
			return err
		}
	}
	if r.complete {
		if err := enc.Encode(map[string]bool{"complete": true}); err != nil {
			return err
		}
	}
	return buf.Flush()
}
