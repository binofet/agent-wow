package observercapture

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

const (
	SyntheticFormat = "warcraft-buddy-synthetic-packets-v2"
	SyntheticSource = "synthetic-viewer"

	maxSyntheticDuration = 24 * time.Hour
)

// SyntheticSelection holds the public fields used by the viewer's character list.
type SyntheticSelection struct {
	Race               uint8   `json:"race"`
	Class              uint8   `json:"class"`
	Gender             uint8   `json:"gender"`
	Level              uint8   `json:"level"`
	Skin               uint8   `json:"skin"`
	Face               uint8   `json:"face"`
	HairStyle          uint8   `json:"hairStyle"`
	HairColor          uint8   `json:"hairColor"`
	FacialHair         uint8   `json:"facialHair"`
	CustomizationKnown bool    `json:"customizationKnown"`
	ZoneID             uint32  `json:"zoneId"`
	MapID              uint32  `json:"mapId"`
	X                  float32 `json:"x"`
	Y                  float32 `json:"y"`
	Z                  float32 `json:"z"`
	Orientation        float32 `json:"orientation"`
}

// CreateSynthetic creates a recording of the public world packets actually
// written to one local synthetic spectator. The optional revision is a full Git
// object ID supplied by the caller from the public source build.
func CreateSynthetic(path string, guid uint64, name, revision string, selection SyntheticSelection) (*Recorder, error) {
	if guid == 0 || guid>>48 != 0 || name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 12 ||
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsLetter(r) }) >= 0 || selection.Race == 0 || selection.Class == 0 || selection.Gender > 1 {
		return nil, errors.New("invalid synthetic capture character selection")
	}
	for _, value := range []float32{selection.X, selection.Y, selection.Z, selection.Orientation} {
		if !validSyntheticCoordinate(value) {
			return nil, errors.New("invalid synthetic capture selection position")
		}
	}
	if revision != "" && ((len(revision) != 40 && len(revision) != 64) || strings.IndexFunc(revision, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) >= 0) {
		return nil, errors.New("synthetic capture revision must be a full hexadecimal Git object ID")
	}
	return create(path, header{
		Format: SyntheticFormat, Source: SyntheticSource, Character: character{GUID: guid, Name: name},
		Selection: &selection, Revision: revision,
	})
}

// SyntheticServerOpcode admits the public scene packet families emitted by the
// synthetic viewer. Chat, login negotiation and request replies are excluded.
func SyntheticServerOpcode(op uint16) bool {
	switch op {
	case opcode.SMSGLoginVerifyWorld, opcode.SMSGTransferPending, opcode.SMSGNewWorld,
		opcode.SMSGUpdateObject, opcode.SMSGDestroyObject, opcode.SMSGMonsterMove, opcode.MSGMoveTeleportAck,
		opcode.SMSGClientControlUpdate, opcode.SMSGTimeSyncReq, opcode.SMSGSpellStart, opcode.SMSGSpellGo,
		opcode.SMSGEmote, opcode.MSGChannelStart, opcode.MSGChannelUpdate:
		return true
	default:
		return false
	}
}

// SyntheticServer records one successfully written scene packet. Recording begins
// at the first in-world bootstrap, after the viewer has selected its character.
func (r *Recorder) SyntheticServer(op uint16, body []byte) {
	if r == nil || !r.synthetic || r.failure != nil || !SyntheticServerOpcode(op) || (r.sequence == 0 && op != opcode.SMSGLoginVerifyWorld) {
		return
	}
	if len(body) > worldconn.MaxPacketSize-2 {
		r.failure = errors.New("synthetic spectator packet exceeds the supported size")
		return
	}
	if (op == opcode.SMSGLoginVerifyWorld && r.sequence != 0) ||
		((op == opcode.SMSGLoginVerifyWorld || op == opcode.SMSGNewWorld) && !validSyntheticWorldEntry(body)) {
		r.failure = errors.New("invalid synthetic spectator world entry")
		return
	}
	r.record("server", uint32(op), body)
}

func validSyntheticWorldEntry(body []byte) bool {
	if len(body) != 20 {
		return false
	}
	for offset := 4; offset < len(body); offset += 4 {
		if !validSyntheticCoordinate(math.Float32frombits(binary.LittleEndian.Uint32(body[offset:]))) {
			return false
		}
	}
	return true
}

func validSyntheticCoordinate(value float32) bool {
	return value >= -40000 && value <= 40000
}
