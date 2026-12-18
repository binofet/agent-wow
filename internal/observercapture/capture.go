// Package observercapture records world packets for local spectator playback.
package observercapture

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const format = "warcraft-buddy-packets-v1"
const maxCaptureBytes = 64 << 20

type character struct {
	GUID uint64 `json:"guid,string"`
	Name string `json:"name"`
}

type header struct {
	Format    string              `json:"format"`
	Source    string              `json:"source,omitempty"`
	Character character           `json:"character"`
	Selection *SyntheticSelection `json:"selection,omitempty"`
	Revision  string              `json:"revision,omitempty"`
	SessionID string              `json:"sessionId,omitempty"`
	StartedAt *time.Time          `json:"startedAt,omitempty"`
	// Segment numbers a live continuation file. The first file omits it.
	Segment int `json:"segment,omitempty"`
}

type packet struct {
	AtMS      int64  `json:"atMs"`
	Direction string `json:"direction"`
	Opcode    uint32 `json:"opcode"`
	Payload   []byte `json:"payload"`
	Sequence  uint64 `json:"sequence,omitempty"`
	AtUS      *int64 `json:"atUs,omitempty"`
	// rotate is a writer instruction, never an encoded row.
	rotate *segmentStart
}

// segmentStart asks the disk worker to continue a live capture in a new file.
type segmentStart struct {
	segment  int
	path     string
	preamble []byte
}

// Recorder accepts packets from a single session owner. Packet handling never
// waits for disk I/O. Overflow ends the recording at a contiguous prefix.
type Recorder struct {
	started   time.Time
	packets   chan packet
	result    chan error
	bytes     int
	failure   error
	complete  bool
	synthetic bool
	live      bool
	liveDone  chan struct{}
	guid      uint64
	sequence  uint64
	// Live segment state, owned by the session goroutine.
	path         string
	metadata     header
	limits       LiveLimits
	segment      int
	retired      int64     // Budgeted bytes of finished segments.
	segmentStart time.Time // Wall time recorded in the current segment header.
	segmentMono  time.Time // Monotonic reading taken with segmentStart.
}

func Create(path string, guid uint64, name string) (*Recorder, error) {
	return create(path, header{Format: format, Character: character{GUID: guid, Name: name}})
}

func create(path string, metadata header) (*Recorder, error) {
	return createWithLimits(path, metadata, LiveLimits{})
}

func createWithLimits(path string, metadata header, limits LiveLimits) (*Recorder, error) {
	preamble, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	live := metadata.Format == LiveFormat
	if live {
		minimum := len(preamble) + 1 + liveTerminalReserve
		if minimum > limits.segmentBytes() || int64(minimum) > limits.totalBytes() {
			return nil, errors.New("live spectator capture cannot fit header and terminal within byte limit")
		}
	}
	file, err := openCaptureFile(path, preamble, live)
	if err != nil {
		return nil, err
	}
	r := &Recorder{
		started: time.Now(), packets: make(chan packet, 256), result: make(chan error, 1),
		synthetic: metadata.Format == SyntheticFormat, live: live, guid: metadata.Character.GUID,
	}
	if r.synthetic {
		r.bytes = len(preamble) + 1 + len("{\"complete\":true}\n")
	}
	if r.live {
		r.bytes = len(preamble) + 1 + liveTerminalReserve
		r.liveDone = make(chan struct{})
		r.path, r.metadata, r.limits = path, metadata, limits
		r.segmentStart, r.segmentMono = *metadata.StartedAt, r.started
	}
	go func() {
		err := r.write(file)
		if r.liveDone != nil {
			close(r.liveDone)
		}
		r.result <- err
	}()
	return r, nil
}

// openCaptureFile creates a new private capture file and writes its header.
// A live file holds its writer lock from creation until the writer closes it.
func openCaptureFile(path string, preamble []byte, live bool) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if live {
		if err := holdLiveFile(file); err != nil {
			return nil, errors.Join(err, file.Close())
		}
	}
	if _, err := file.Write(append(preamble, '\n')); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (r *Recorder) Server(op uint16, body []byte) {
	if r == nil || r.synthetic {
		return
	}
	if r.live {
		r.liveServer(op, body)
	} else if ServerOpcode(op) {
		r.record("server", uint32(op), body)
	}
}

func (r *Recorder) ClientMovement(op uint32, body []byte) {
	if r == nil || r.synthetic || !MovementOpcode(op) {
		return
	}
	if r.live {
		mover, prefix := movementinfo.CanonicalMover(body)
		if r.sequence == 0 || mover != r.guid || prefix == len(body) {
			return
		}
	}
	r.record("client", op, body)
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
	if r.synthetic || r.live {
		size += 50 // Sequence and microsecond timestamp.
	}
	if r.live && r.sequence != 0 &&
		(r.bytes+size > r.limits.segmentBytes() || time.Since(r.started) > maxLiveSegmentDuration) {
		if !r.rotate(size) {
			return
		}
	}
	if !r.live && r.bytes+size > maxCaptureBytes {
		r.fail(errors.New("spectator capture reached its 64 MiB limit"))
		return
	}
	if r.live && (r.bytes+size > r.limits.segmentBytes() || r.retired+int64(r.bytes+size) > r.limits.totalBytes()) {
		r.fail(r.limitError())
		return
	}
	if len(r.packets) == cap(r.packets) {
		r.fail(errors.New("spectator capture could not keep up with world packets"))
		return
	}
	elapsed := time.Since(r.started)
	if r.live && r.sequence == 0 {
		// Segment 0 rows count from the first packet. Later segment headers
		// are segmentStart+(now-segmentMono), so re-anchor the monotonic side
		// too; otherwise the follower's timeline jumps once at the first
		// rotation by the world-login time.
		r.started, elapsed = time.Now(), 0
		r.segmentMono = r.started
	}
	if r.synthetic && elapsed > maxSyntheticDuration {
		r.failure = errors.New("synthetic spectator capture reached its 24 hour limit")
		return
	}
	if r.live && elapsed > maxSyntheticDuration {
		r.fail(errors.New("live spectator capture reached its 24 hour limit"))
		return
	}
	row := packet{
		AtMS: elapsed.Milliseconds(), Direction: direction, Opcode: op,
		Payload: append(make([]byte, 0, len(body)), body...),
	}
	if r.synthetic || r.live {
		atUS := elapsed.Microseconds()
		r.sequence++
		row.AtUS, row.Sequence = &atUS, r.sequence
	}
	r.packets <- row
	r.bytes += size
}

func (r *Recorder) fail(err error) {
	r.failure = err
	if r.live {
		// The capture owner stops admitting rows immediately. The disk worker
		// drains the accepted prefix and makes the terminal state visible.
		close(r.packets)
	}
}

// Finish drains the recording after the session has stopped processing packets.
func (r *Recorder) Finish(complete bool) error {
	if r.live && r.failure != nil {
		return errors.Join(r.failure, <-r.result)
	}
	if r.live && r.sequence == 0 {
		r.fail(errors.New("live spectator capture has no initial world entry"))
		return errors.Join(r.failure, <-r.result)
	}
	if r.synthetic && r.sequence < 2 && !errors.Is(r.failure, errSyntheticBootstrap) {
		r.failure = errors.Join(r.failure, errSyntheticBootstrap)
	}
	r.complete = complete && r.failure == nil
	close(r.packets)
	return errors.Join(r.failure, <-r.result)
}

func (r *Recorder) write(file *os.File) (err error) {
	defer func() { err = errors.Join(err, file.Close()) }()
	buf := bufio.NewWriterSize(file, 64<<10)
	enc := json.NewEncoder(buf)
	var flush <-chan time.Time
	if r.live {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		flush = ticker.C
	}
	for {
		select {
		case packet, ok := <-r.packets:
			if ok && packet.rotate != nil {
				next, err := r.continueSegment(enc, buf, packet.rotate)
				if err != nil {
					return err
				}
				if err := file.Close(); err != nil {
					_ = next.Close()
					return err
				}
				file = next
				buf.Reset(file)
				continue
			}
			if !ok {
				if r.complete || r.live {
					if err := enc.Encode(map[string]bool{"complete": r.complete}); err != nil {
						return err
					}
				}
				return buf.Flush()
			}
			if err := enc.Encode(packet); err != nil {
				return err
			}
		case <-flush:
			if err := buf.Flush(); err != nil {
				return err
			}
		}
	}
}
