package buddyactions

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func actionButtonsPacket(state byte, slots map[int]uint32) []byte {
	p := []byte{state}
	if state == 2 {
		return p
	}
	for i := 0; i < actionBarSlots; i++ {
		p = binary.LittleEndian.AppendUint32(p, slots[i])
	}
	return p
}

func actionBarRig(t *testing.T) (*Service, *fakeSession) {
	t.Helper()
	s, f, _ := rig(t)
	s.sessionID = f.party.SessionId
	return s, f
}

func readActionBar(t *testing.T, s *Service) *actionsv1.ActionBarState {
	t.Helper()
	v, err := s.ActionBar(context.Background(), &actionsv1.ActionBarRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestActionBarObservesRealmLoginTable(t *testing.T) {
	s, _ := actionBarRig(t)
	if v := readActionBar(t, s); v.Observed || len(v.Buttons) != 0 {
		t.Fatal("unobserved bar invented slots", v)
	}
	login := actionButtonsPacket(0, map[int]uint32{0: 6603, 1: 78, 11: actionBarItem<<24 | 5512, 72: actionBarMacro<<24 | 3})
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGActionButtons, Payload: login}); err != nil {
		t.Fatal(err)
	}
	v := readActionBar(t, s)
	want := []*actionsv1.ActionBarButton{{Slot: 0, Action: 6603}, {Slot: 1, Action: 78}, {Slot: 11, Action: 5512, Type: actionBarItem}, {Slot: 72, Action: 3, Type: actionBarMacro}}
	if !v.Observed || len(v.Buttons) != len(want) {
		t.Fatal("login table not observed", v)
	}
	for i, b := range want {
		if v.Buttons[i].Slot != b.Slot || v.Buttons[i].Action != b.Action || v.Buttons[i].Type != b.Type {
			t.Fatal("slot decoded wrongly", i, v.Buttons[i], b)
		}
	}
	before := s.state.MalformedPackets
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGActionButtons, Payload: login[:100]}); err != nil {
		t.Fatal(err)
	}
	if s.state.MalformedPackets != before+1 || len(readActionBar(t, s).Buttons) != len(want) {
		t.Fatal("truncated table replaced the observed bar")
	}
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGActionButtons, Payload: actionButtonsPacket(2, nil)}); err != nil {
		t.Fatal(err)
	}
	if v := readActionBar(t, s); !v.Observed || len(v.Buttons) != 0 {
		t.Fatal("realm clear not observed", v)
	}
}

func TestSetActionButtonsWritesOrdinarySlotsInOrder(t *testing.T) {
	s, f := actionBarRig(t)
	v, err := s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
		Buttons: []*actionsv1.ActionBarButton{{Slot: 5, Action: 2457}, {Slot: 2, Action: 9, Type: actionBarMacro}, {Slot: 7}}})
	if err != nil || len(f.packets) != 3 {
		t.Fatal(v, err, f.packets)
	}
	wants := [][]byte{{2, 9, 0, 0, actionBarMacro}, {5, 0x99, 0x09, 0, 0}, {7, 0, 0, 0, 0}}
	for i, p := range f.packets {
		if p.Opcode != opcode.CMSGSetActionButton || !bytes.Equal(p.Payload, wants[i]) {
			t.Fatal("not the ordinary action-button write", i, p)
		}
	}
	if len(v.Writes) != 3 || v.Writes[0].Outcome != "written" || v.Writes[0].Slot != 2 || v.Writes[1].Action != 2457 || len(v.Buttons) != 0 {
		t.Fatal("sent writes must be reported apart from the unacknowledged realm table", v)
	}
	if _, err := s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGActionButtons, Payload: actionButtonsPacket(1, map[int]uint32{0: 6603})}); err != nil {
		t.Fatal(err)
	}
	if v := readActionBar(t, s); len(v.Buttons) != 1 || v.Buttons[0].Action != 6603 || len(v.Writes) != 0 {
		t.Fatal("a fresh realm table must supersede earlier writes", v)
	}
	if v, err := s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
		Buttons: []*actionsv1.ActionBarButton{{Slot: 3, Action: 1, Type: actionBarEquipSet}, {Slot: 4, Action: 2, Type: actionBarClickMacro}}}); err != nil || len(v.Writes) != 2 {
		t.Fatal("equipment-set and click-macro buttons are realm-valid", v, err)
	}
}

func TestSetActionButtonsNeverReplaysAnUnknownWrite(t *testing.T) {
	s, f := actionBarRig(t)
	f.failSend = true
	v, err := s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
		Buttons: []*actionsv1.ActionBarButton{{Slot: 1, Action: 78}, {Slot: 2, Action: 772}}})
	if err != nil || len(f.packets) != 1 || len(v.Writes) != 1 || v.Writes[0].Outcome != "unknown" || len(v.Buttons) != 0 {
		t.Fatal("unknown write continued or was reported placed", v, err, f.packets)
	}
	f.failSend = false
	v, err = s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
		Buttons: []*actionsv1.ActionBarButton{{Slot: 9, Action: 133}}})
	if err != nil || len(v.Writes) != 2 || v.Writes[0].Outcome != "unknown" || v.Writes[0].Slot != 1 || v.Writes[1].Outcome != "written" {
		t.Fatal("a later batch erased the earlier uncertain write", v, err)
	}
	for range maxActionBarLog {
		s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID,
			Buttons: []*actionsv1.ActionBarButton{{Slot: 9, Action: 133}}})
	}
	if v := readActionBar(t, s); len(v.Writes) != maxActionBarLog || v.Writes[0].Outcome != "unknown" {
		t.Fatal("the bounded log must drop sent writes before the uncertain one", len(v.Writes))
	}
}

func TestSetActionButtonsRejectsInvalidSlots(t *testing.T) {
	s, f := actionBarRig(t)
	for _, buttons := range [][]*actionsv1.ActionBarButton{
		nil,
		{{Slot: actionBarSlots, Action: 78}},
		{{Slot: 1, Action: 78}, {Slot: 1, Action: 772}},
		{{Slot: 1, Action: 1 << 24}},
		{{Slot: 1, Action: 78, Type: 3}},
		{{Slot: 1, Type: actionBarItem}},
	} {
		if _, err := s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: s.sessionID, SelfGuid: s.selfGUID, Buttons: buttons}); status.Code(err) != codes.InvalidArgument {
			t.Fatal("invalid buttons accepted", buttons, err)
		}
	}
	if _, err := s.SetActionButtons(context.Background(), &actionsv1.SetActionButtonsRequest{SessionId: "other", SelfGuid: s.selfGUID,
		Buttons: []*actionsv1.ActionBarButton{{Slot: 1, Action: 78}}}); status.Code(err) != codes.FailedPrecondition || len(f.packets) != 0 {
		t.Fatal("foreign session wrote", err)
	}
}
