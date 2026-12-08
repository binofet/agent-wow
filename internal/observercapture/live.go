package observercapture

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const (
	LiveFormat = "warcraft-buddy-live-packets-v3"
	LiveSource = "observed-world"
)

// LiveActive reports whether the live recorder has entered the world and still accepts frames.
// Only the session owner calls it, as with Server and ClientMovement.
func (r *Recorder) LiveActive() bool {
	if r == nil || !r.live || r.sequence == 0 || r.failure != nil {
		return false
	}
	select {
	case <-r.liveDone:
		return false
	default:
		return true
	}
}

// CreateLive opens a private feed for exactly one selected world session. The
// selected character's actual position comes from the first world entry packet.
func CreateLive(path string, guid uint64, name, sessionID string, selection *SyntheticSelection) (*Recorder, error) {
	return CreateLiveWithLimits(path, guid, name, sessionID, selection, LiveLimits{})
}

// CreateLiveWithLimits is CreateLive with explicit disk bounds. When a segment
// fills, the capture continues in LiveSegmentPath(path, n+1); the old segment
// ends with {"complete":false,"continuation":n+1}. Reaching the total bound
// ends the capture as incomplete.
func CreateLiveWithLimits(path string, guid uint64, name, sessionID string, selection *SyntheticSelection, limits LiveLimits) (*Recorder, error) {
	if limits.SegmentBytes < 0 || limits.SegmentBytes > MaxLiveSegmentBytes || limits.TotalBytes < 0 {
		return nil, errors.New("invalid live spectator capture limits")
	}
	if !validCaptureCharacter(guid, name) || sessionID == "" || strings.TrimSpace(sessionID) != sessionID {
		return nil, errors.New("invalid live spectator capture identity")
	}
	if selection != nil {
		metadata := *selection
		if metadata.Race == 0 || metadata.Class == 0 || metadata.Gender > 1 {
			return nil, errors.New("invalid live spectator capture character selection")
		}
		metadata.MapID = 0
		metadata.X, metadata.Y, metadata.Z, metadata.Orientation = 0, 0, 0, 0
		selection = &metadata
	}
	started := time.Now().UTC()
	return createWithLimits(path, header{
		Format: LiveFormat, Source: LiveSource, Character: character{GUID: guid, Name: name},
		SessionID: sessionID, StartedAt: &started, Selection: selection,
	}, limits)
}

// LiveServerOpcode admits the selected client's scene and combat packets for
// local playback. Raw chat, protocol credentials, and gameplay requests stay out.
func LiveServerOpcode(op uint16) bool {
	if ServerOpcode(op) {
		return true
	}
	if family, ok := movementinfo.RateFamilyFor(uint32(op)); ok {
		return op != family.Ack
	}
	switch op {
	case opcode.SMSGTimeSyncReq, opcode.SMSGActionButtons, opcode.SMSGInitialSpells,
		opcode.SMSGLearnedSpell, opcode.SMSGRemovedSpell, opcode.SMSGSpellCooldown,
		opcode.SMSGCooldownEvent, opcode.SMSGClearCooldown,
		opcode.SMSGGroupList, opcode.SMSGGroupDestroyed, opcode.SMSGPartyMemberStats,
		opcode.SMSGPartyMemberStatsFull, opcode.MSGRaidTargetUpdate,
		opcode.SMSGSpellnonmeleedamagelog, opcode.SMSGSpellheallog, opcode.SMSGPeriodicauralog,
		opcode.SMSGSpelllogmiss, opcode.SMSGSpelldamageshield, opcode.SMSGEnvironmentalDamageLog,
		opcode.SMSGSpellenergizelog, opcode.SMSGSpelllogexecute, opcode.SMSGSpellbreaklog,
		opcode.SMSGSpelldispellog, opcode.SMSGSpellsteallog, opcode.SMSGDispelFailed,
		opcode.SMSGSpellordamageImmune, opcode.SMSGPartykilllog, opcode.SMSGHealthUpdate,
		opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther, opcode.SMSGSpellDelayed,
		opcode.SMSGUpdateInstanceEncounterUnit, opcode.SMSGPlaySpellImpact,
		opcode.SMSGPlayMusic, opcode.SMSGPlaySound, opcode.SMSGPlayObjectSound:
		return true
	default:
		return false
	}
}

func (r *Recorder) liveServer(op uint16, body []byte) {
	if r.failure != nil || !LiveServerOpcode(op) || r.sequence == 0 && op != opcode.SMSGLoginVerifyWorld {
		return
	}
	if len(body) > worldconn.MaxPacketSize-2 {
		r.fail(errors.New("live spectator packet exceeds the supported size"))
		return
	}
	if op == opcode.SMSGLoginVerifyWorld && r.sequence != 0 ||
		(op == opcode.SMSGLoginVerifyWorld || op == opcode.SMSGNewWorld) && !validWorldEntry(body) {
		r.fail(errors.New("invalid live spectator world entry"))
		return
	}
	r.record("server", uint32(op), body)
}

const (
	// MaxLiveSegmentBytes bounds each live capture file so a follower can
	// validate one segment at a time.
	MaxLiveSegmentBytes = maxCaptureBytes
	// DefaultLiveTotalBytes bounds all segments of one live capture.
	DefaultLiveTotalBytes int64 = 1 << 30
	// A segment rotates before its local timeline nears the follower's 24 hour bound.
	maxLiveSegmentDuration = 23 * time.Hour
	// Reserve room in every segment for its terminal or continuation record.
	liveTerminalReserve = 64
)

// LiveLimits bounds the disk use of one live capture. Zero values select the
// defaults: 64 MiB segments and 1 GiB for the whole capture.
type LiveLimits struct {
	SegmentBytes int
	TotalBytes   int64
}

func (l LiveLimits) segmentBytes() int {
	if l.SegmentBytes <= 0 || l.SegmentBytes > MaxLiveSegmentBytes {
		return MaxLiveSegmentBytes
	}
	return l.SegmentBytes
}

func (l LiveLimits) totalBytes() int64 {
	if l.TotalBytes <= 0 {
		return DefaultLiveTotalBytes
	}
	return l.TotalBytes
}

// LiveSegmentPath names segment n of the live capture first written at path.
// Segment 0 is path itself; continuation segments append ".<n>".
func LiveSegmentPath(path string, segment int) string {
	if segment == 0 {
		return path
	}
	return fmt.Sprintf("%s.%d", path, segment)
}

// rotate schedules a continuation segment. The session goroutine only decides
// and budgets; the disk worker creates the file and links the segments.
func (r *Recorder) rotate(size int) bool {
	next := r.segment + 1
	now := time.Now()
	start := r.segmentStart.Add(now.Sub(r.segmentMono)).UTC()
	metadata := r.metadata
	metadata.StartedAt, metadata.Segment = &start, next
	preamble, err := json.Marshal(metadata)
	if err != nil {
		r.fail(err)
		return false
	}
	retired := r.retired + int64(r.bytes)
	bytes := len(preamble) + 1 + liveTerminalReserve
	if bytes+size > r.limits.segmentBytes() || retired+int64(bytes+size) > r.limits.totalBytes() {
		r.fail(r.limitError())
		return false
	}
	if len(r.packets) == cap(r.packets) {
		r.fail(errors.New("spectator capture could not keep up with world packets"))
		return false
	}
	r.packets <- packet{rotate: &segmentStart{segment: next, path: LiveSegmentPath(r.path, next), preamble: preamble}}
	r.segment, r.retired, r.bytes = next, retired, bytes
	r.started, r.segmentStart, r.segmentMono = now, start, now
	return true
}

func (r *Recorder) limitError() error {
	return fmt.Errorf("live spectator capture reached its %d byte total limit after %d segments of at most %d bytes",
		r.limits.totalBytes(), r.segment+1, r.limits.segmentBytes())
}

// continueSegment creates the next segment before linking the current one to
// it, so a follower that reads the link always finds a held continuation file.
func (r *Recorder) continueSegment(enc *json.Encoder, buf *bufio.Writer, next *segmentStart) (*os.File, error) {
	file, err := openCaptureFile(next.path, next.preamble, true)
	if err != nil {
		// The current segment ends without a link, as any other incomplete capture.
		return nil, errors.Join(fmt.Errorf("open live spectator capture segment %d: %w", next.segment, err),
			enc.Encode(map[string]bool{"complete": false}), buf.Flush())
	}
	if err := errors.Join(enc.Encode(liveContinuation{Complete: false, Continuation: next.segment}), buf.Flush()); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

type liveContinuation struct {
	Complete     bool `json:"complete"`
	Continuation int  `json:"continuation"`
}
