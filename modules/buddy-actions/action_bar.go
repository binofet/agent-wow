package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"sort"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The 3.3.5 client has 144 action-bar slots. Each packed value carries the
// action ID in its low 24 bits and the button type in the high byte.
const (
	actionBarSlots      = 144
	actionBarSpell      = 0
	actionBarEquipSet   = 0x20
	actionBarMacro      = 0x40
	actionBarClickMacro = 0x41
	actionBarItem       = 0x80
	actionBarActionMax  = 1<<24 - 1
	maxActionBarWrites  = actionBarSlots
	// maxActionBarLog bounds the write log kept between realm tables.
	maxActionBarLog = 4 * actionBarSlots
)

// actionBarObservation is the realm's last table plus every write this session
// sent since. AzerothCore applies a valid CMSG_SET_ACTION_BUTTON silently and
// drops an invalid one silently, so a write is never reported as placed.
type actionBarObservation struct {
	observed bool
	slots    [actionBarSlots]uint32
	writes   []*actionsv1.ActionBarWrite
}

var errMalformedActionButtons = errors.New("malformed action buttons")

// decodeActionButtons reads SMSG_ACTION_BUTTONS: a state byte, then (except
// for the clear state 2) one packed uint32 per slot.
func decodeActionButtons(p []byte) (slots [actionBarSlots]uint32, err error) {
	if len(p) < 1 {
		return slots, errMalformedActionButtons
	}
	if p[0] == 2 {
		if len(p) != 1 {
			return slots, errMalformedActionButtons
		}
		return slots, nil
	}
	if p[0] > 2 || len(p) != 1+4*actionBarSlots {
		return slots, errMalformedActionButtons
	}
	for i := range slots {
		slots[i] = binary.LittleEndian.Uint32(p[1+4*i:])
	}
	return slots, nil
}

func (s *Service) observeActionButtonsLocked(p []byte) bool {
	slots, err := decodeActionButtons(p)
	if err != nil {
		return false
	}
	// A fresh realm table is the outcome of every earlier write.
	s.actionBar = actionBarObservation{observed: true, slots: slots}
	return true
}

func validActionBarButton(b *actionsv1.ActionBarButton) bool {
	if b == nil || b.Slot >= actionBarSlots || b.Action > actionBarActionMax {
		return false
	}
	switch b.Type {
	case actionBarSpell:
		return true // action 0 clears the slot
	case actionBarEquipSet, actionBarMacro, actionBarClickMacro, actionBarItem:
		return b.Action != 0
	}
	return false
}

func (s *Service) actionBarStateLocked() *actionsv1.ActionBarState {
	out := &actionsv1.ActionBarState{SessionId: s.sessionID, SelfGuid: s.selfGUID, Observed: s.actionBar.observed}
	for slot, packed := range s.actionBar.slots {
		if packed != 0 {
			out.Buttons = append(out.Buttons, &actionsv1.ActionBarButton{Slot: uint32(slot), Action: packed & actionBarActionMax, Type: packed >> 24})
		}
	}
	for _, w := range s.actionBar.writes {
		out.Writes = append(out.Writes, proto.Clone(w).(*actionsv1.ActionBarWrite))
	}
	return out
}

// ActionBar reports the current body's observed action-bar slots.
func (s *Service) ActionBar(_ context.Context, r *actionsv1.ActionBarRequest) (*actionsv1.ActionBarState, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 {
		return nil, status.Error(codes.InvalidArgument, "current session and exact body required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current connected body required")
	}
	return s.actionBarStateLocked(), nil
}

// SetActionButtons places or clears the caller's slots with one ordinary client
// write each, in slot order. The caller chooses every slot and action; the realm
// validates them. A write that may have reached the realm is never replayed:
// the first not-written outcome ends the batch and is reported as such.
func (s *Service) SetActionButtons(ctx context.Context, r *actionsv1.SetActionButtonsRequest) (*actionsv1.ActionBarState, error) {
	if r.GetSessionId() == "" || r.GetSelfGuid() == 0 || len(r.GetButtons()) == 0 || len(r.GetButtons()) > maxActionBarWrites {
		return nil, status.Error(codes.InvalidArgument, "current session, exact body and 1-144 buttons required")
	}
	seen := make(map[uint32]bool, len(r.Buttons))
	buttons := make([]*actionsv1.ActionBarButton, 0, len(r.Buttons))
	for _, b := range r.Buttons {
		if !validActionBarButton(b) || seen[b.Slot] {
			return nil, status.Error(codes.InvalidArgument, "distinct slots 0-143 with a spell, macro or item action (spell 0 clears) required")
		}
		seen[b.Slot] = true
		buttons = append(buttons, b)
	}
	sort.Slice(buttons, func(i, j int) bool { return buttons[i].Slot < buttons[j].Slot })
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.session == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID {
		return nil, status.Error(codes.FailedPrecondition, "current connected body required")
	}
	for _, b := range buttons {
		payload := append([]byte{byte(b.Slot)}, binary.LittleEndian.AppendUint32(nil, b.Type<<24|b.Action)...)
		w := &actionsv1.ActionBarWrite{Slot: b.Slot, Action: b.Action, Type: b.Type, Outcome: "written"}
		if err := s.sendPacketLocked(ctx, opcode.CMSGSetActionButton, payload); err != nil {
			w.Outcome, w.Detail = "unknown", err.Error()
			if modcb.PacketWasNotDispatched(err) {
				w.Outcome = "not_dispatched"
			}
		}
		s.recordActionBarWriteLocked(w)
		if w.Outcome != "written" {
			break
		}
	}
	return s.actionBarStateLocked(), nil
}

// recordActionBarWriteLocked appends to the log kept until the next realm
// table. When the log is full, the oldest sent write is dropped first; an
// uncertain write is kept as long as possible.
func (s *Service) recordActionBarWriteLocked(w *actionsv1.ActionBarWrite) {
	log := append(s.actionBar.writes, w)
	if len(log) > maxActionBarLog {
		drop := 0
		for i, row := range log {
			if row.Outcome == "written" {
				drop = i
				break
			}
		}
		log = append(log[:drop], log[drop+1:]...)
	}
	s.actionBar.writes = log
}
