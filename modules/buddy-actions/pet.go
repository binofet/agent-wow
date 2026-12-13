package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The owner's controlled pet. Lua decides which demon to summon and every pet
// command; this file only reads the realm's pet bar and writes the ordinary
// pet-bar packets. Layouts follow AzerothCore 3.3.5a Player::PetSpellInitialize,
// CharmInfo::BuildActionBar, PetHandler.cpp and PetPackets.cpp:
// https://github.com/azerothcore/azerothcore-wotlk/tree/master/src/server/game
const (
	petActCommand  = 0x07 // ACT_COMMAND
	petActReaction = 0x06 // ACT_REACTION
	petActEnabled  = 0xC1 // ACT_ENABLED; the realm casts for ENABLED/DISABLED/PASSIVE alike
	petBarSlots    = 10
	petMaxSpells   = 64
	// Seduction is cast by the succubus, not the player, and breaks on damage.
	petSeduction = 6358
)

type petState struct {
	known             bool
	guid              uint64
	family            uint32
	react, command    uint32
	spells            []*actionsv1.PetSpell
	revision          uint64
	barAt             time.Time
	failure           *actionsv1.PetCastFailure
	failureAt         time.Time
	feedback          uint32
	feedbackRevision  uint64
	feedbackAt        time.Time
	lastAction        *actionsv1.PetActionResponse
	actionSequence    uint64
	malformedPetFrame uint64
}

var errPetFrame = errors.New("malformed pet frame")

// parsePetSpells reads SMSG_PET_SPELLS. An 8-byte zero GUID is the realm's
// removal of the pet bar (death, dismissal or replacement).
func parsePetSpells(p []byte) (guid uint64, family, react, command uint32, spells []*actionsv1.PetSpell, err error) {
	if len(p) < 8 {
		return 0, 0, 0, 0, nil, errPetFrame
	}
	guid = binary.LittleEndian.Uint64(p)
	if guid == 0 {
		return 0, 0, 0, 0, nil, nil
	}
	// guid, uint16 family, uint32 duration, uint8 react, uint8 command, uint16 flags
	const head = 8 + 2 + 4 + 1 + 1 + 2
	if len(p) < head+4*petBarSlots+1 {
		return 0, 0, 0, 0, nil, errPetFrame
	}
	family = uint32(binary.LittleEndian.Uint16(p[8:]))
	react, command = uint32(p[14]), uint32(p[15])
	byID := map[uint32]*actionsv1.PetSpell{}
	var order []uint32
	add := func(raw uint32) {
		id, state := raw&0xffffff, raw>>24
		// Bar commands and react states are not spells.
		if id == 0 || state == petActCommand || state == petActReaction {
			return
		}
		row := byID[id]
		if row == nil {
			if len(order) >= petMaxSpells {
				return
			}
			row = &actionsv1.PetSpell{SpellId: id}
			byID[id] = row
			order = append(order, id)
		}
		row.Autocast = row.Autocast || state == petActEnabled
	}
	off := head
	for range petBarSlots {
		add(binary.LittleEndian.Uint32(p[off:]))
		off += 4
	}
	n := int(p[off])
	off++
	if len(p)-off < 4*n {
		return 0, 0, 0, 0, nil, errPetFrame
	}
	for range n {
		add(binary.LittleEndian.Uint32(p[off:]))
		off += 4
	}
	// Cooldowns: uint8 count, then spell uint32, category uint16, cooldown
	// uint32 and category cooldown uint32 each. An absent block is allowed.
	if off < len(p) {
		n = int(p[off])
		off++
		if len(p)-off < 14*n {
			return 0, 0, 0, 0, nil, errPetFrame
		}
		for range n {
			id := binary.LittleEndian.Uint32(p[off:])
			cd, catCD := binary.LittleEndian.Uint32(p[off+6:]), binary.LittleEndian.Uint32(p[off+10:])
			off += 14
			if row := byID[id]; row != nil {
				row.CooldownMsAtBar = max(cd&0x7fffffff, catCD&0x7fffffff)
			}
		}
	}
	for _, id := range order {
		spells = append(spells, byID[id])
	}
	return guid, family, react, command, spells, nil
}

// observePetPacketLocked handles the three pet-bar frames. It reports whether
// the opcode belonged to this observation.
func (s *Service) observePetPacketLocked(code uint32, p []byte, now time.Time) bool {
	pet := &s.pet
	switch code {
	case opcode.SMSGPetSpells:
		guid, family, react, command, spells, err := parsePetSpells(p)
		if err != nil {
			pet.malformedPetFrame++
			s.state.MalformedPackets++
			return true
		}
		pet.known, pet.guid, pet.family, pet.react, pet.command, pet.spells = true, guid, family, react, command, spells
		pet.barAt = now
		pet.revision++
		return true
	case opcode.SMSGPetCastFailed:
		if len(p) < 6 {
			s.state.MalformedPackets++
			return true
		}
		pet.revision++
		pet.failure = &actionsv1.PetCastFailure{SpellId: binary.LittleEndian.Uint32(p[1:]), Result: uint32(p[5]), Revision: pet.revision}
		pet.failureAt = now
		return true
	case opcode.SMSGPetActionFeedback:
		if len(p) < 1 {
			s.state.MalformedPackets++
			return true
		}
		pet.revision++
		pet.feedback, pet.feedbackRevision, pet.feedbackAt = uint32(p[0]), pet.revision, now
		return true
	}
	return false
}

// A new world entry replaces the pet; its fresh bar arrives after the entry.
func (s *Service) resetPetLocked() {
	s.pet = petState{revision: s.pet.revision + 1, actionSequence: s.pet.actionSequence}
}

func (s *Service) petObservationLocked(now time.Time) *actionsv1.PetObservation {
	pet := &s.pet
	out := &actionsv1.PetObservation{Supported: true, Known: pet.known, PetGuid: pet.guid, Family: pet.family, ReactState: pet.react,
		CommandState: pet.command, Revision: pet.revision, LastFeedback: pet.feedback, FeedbackRevision: pet.feedbackRevision}
	for _, row := range pet.spells {
		out.Spells = append(out.Spells, proto.Clone(row).(*actionsv1.PetSpell))
	}
	if pet.known {
		out.BarAgeMs = uint64(max(now.Sub(pet.barAt), 0).Milliseconds())
	}
	if pet.failure != nil {
		out.LastCastFailure = proto.Clone(pet.failure).(*actionsv1.PetCastFailure)
		out.LastCastFailure.AgeMs = uint64(max(now.Sub(pet.failureAt), 0).Milliseconds())
	}
	if pet.feedbackRevision != 0 {
		out.FeedbackAgeMs = uint64(max(now.Sub(pet.feedbackAt), 0).Milliseconds())
	}
	if pet.lastAction != nil {
		out.LastAction = proto.Clone(pet.lastAction).(*actionsv1.PetActionResponse)
	}
	return out
}

// encodePetAction builds the exact client packet for one pet-bar press. Only
// the request's shape is checked; the realm decides whether the press works.
func encodePetAction(r *actionsv1.PetActionRequest) (uint32, []byte, error) {
	if r.GetPetGuid() == 0 {
		return 0, nil, errors.New("pet GUID required")
	}
	payload := binary.LittleEndian.AppendUint64(nil, r.PetGuid)
	switch r.GetKind() {
	case "command":
		if r.Value > 2 || (r.Value == 2) != (r.TargetGuid != 0) || r.Enabled {
			return 0, nil, errors.New("command is stay 0 or follow 1 without a target, or attack 2 with one")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|petActCommand<<24)
	case "reaction":
		if r.Value > 2 || r.TargetGuid != 0 || r.Enabled {
			return 0, nil, errors.New("reaction is passive 0, defensive 1 or aggressive 2 without a target")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|petActReaction<<24)
	case "spell":
		if r.Value == 0 || r.Value > 0xffffff || r.Enabled {
			return 0, nil, errors.New("pet spell ID 1..16777215 required")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value|petActEnabled<<24)
	case "autocast":
		if r.Value == 0 || r.Value > 0xffffff || r.TargetGuid != 0 {
			return 0, nil, errors.New("autocast needs a pet spell ID and no target")
		}
		payload = binary.LittleEndian.AppendUint32(payload, r.Value)
		if r.Enabled {
			return opcode.CMSGPetSpellAutocast, append(payload, 1), nil
		}
		return opcode.CMSGPetSpellAutocast, append(payload, 0), nil
	default:
		return 0, nil, errors.New("kind is command, reaction, spell or autocast")
	}
	return opcode.CMSGPetAction, binary.LittleEndian.AppendUint64(payload, r.TargetGuid), nil
}

// PetAction writes one ordinary pet-bar button press for the currently
// observed pet in the current visit. Identity is checked; usefulness is not.
func (s *Service) PetAction(ctx context.Context, r *actionsv1.PetActionRequest) (*actionsv1.PetActionResponse, error) {
	code, payload, err := encodePetAction(r)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.GetSessionId() != s.sessionID || r.GetSelfGuid() != s.selfGUID || r.GetVisitId() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "current connected body and visit required")
	}
	if !s.pet.known || s.pet.guid == 0 || s.pet.guid != r.PetGuid {
		return nil, status.Error(codes.FailedPrecondition, "the currently observed pet required")
	}
	w, err := s.readWorldSnapshot(ctx)
	if err != nil || w.GetSelf().GetGuid() != s.selfGUID || !w.GetSelf().GetPresent() || !s.summonVisitCurrent(w, r.VisitId) {
		return nil, status.Error(codes.FailedPrecondition, "current observed visit required")
	}
	s.pet.actionSequence++
	out := &actionsv1.PetActionResponse{SessionId: r.SessionId, SelfGuid: r.SelfGuid, VisitId: r.VisitId, PetGuid: r.PetGuid,
		Kind: r.Kind, Value: r.Value, TargetGuid: r.TargetGuid, Enabled: r.Enabled, Phase: "transport_unconfirmed", Sequence: s.pet.actionSequence}
	_, err = s.session.SendPacket(modcb.ForwardPolicySpell(ctx), &modv1.SendPacketRequest{Opcode: code, Payload: payload, TransportScope: s.summoning.visitScope})
	if modcb.PacketWasNotDispatched(err) {
		return nil, err
	}
	if err == nil {
		s.state.TransportWrites++
		out.TransportWritten, out.Phase = true, "transport_written"
	}
	s.pet.lastAction = proto.Clone(out).(*actionsv1.PetActionResponse)
	return out, nil
}
