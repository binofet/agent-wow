package observercapture

import (
	"errors"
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
	return create(path, header{
		Format: LiveFormat, Source: LiveSource, Character: character{GUID: guid, Name: name},
		SessionID: sessionID, StartedAt: &started, Selection: selection,
	})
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
