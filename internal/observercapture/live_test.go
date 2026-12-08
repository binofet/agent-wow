package observercapture

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestLiveServerOpcodeScope(t *testing.T) {
	for _, op := range []uint16{
		opcode.SMSGLoginVerifyWorld, opcode.SMSGUpdateObject, opcode.SMSGTimeSyncReq,
		opcode.SMSGInitialSpells, opcode.SMSGActionButtons, opcode.SMSGGroupList, opcode.SMSGPartyMemberStatsFull,
		opcode.SMSGSpellnonmeleedamagelog, opcode.SMSGSpellheallog, opcode.SMSGPeriodicauralog,
		opcode.SMSGSpelllogmiss, opcode.SMSGSpelldamageshield, opcode.SMSGUpdateInstanceEncounterUnit,
	} {
		if !LiveServerOpcode(op) {
			t.Errorf("missing live opcode %#x", op)
		}
	}
	for _, op := range []uint16{
		opcode.SMSGMessagechat, opcode.SMSGGMMessagechat, opcode.SMSGAuthResponse,
		opcode.SMSGAddonInfo, opcode.SMSGAccountDataTimes, opcode.SMSGTradeStatus, opcode.SMSGTradeStatusExtended,
	} {
		if LiveServerOpcode(op) {
			t.Errorf("unexpected live opcode %#x", op)
		}
	}
	for _, family := range movementinfo.RateFamilies() {
		if !LiveServerOpcode(family.Order) || !LiveServerOpcode(family.Spline) || !LiveServerOpcode(family.Observer) || LiveServerOpcode(family.Ack) {
			t.Errorf("incorrect live direction for rate family %d", family.Type)
		}
	}
	if ServerOpcode(opcode.SMSGSpellheallog) || ServerOpcode(opcode.SMSGGroupList) {
		t.Fatal("live additions changed the legacy recorder allowlist")
	}
}

func TestLiveRecorderBudgetFailurePublishesTerminalWhileOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.ndjson")
	r, err := CreateLive(path, 99, "Mira", "aw-fixture", &SyntheticSelection{
		Race: 1, Class: 4, Gender: 1, Level: 50, ZoneID: 12,
		CustomizationKnown: true, HairColor: 3, MapID: 1, X: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := false
	t.Cleanup(func() {
		if !finished {
			_ = r.Finish(false)
		}
	})
	r.Server(opcode.SMSGActionButtons, []byte{3}) // pre-entry rows are excluded
	r.ClientMovement(opcode.MSGMoveHeartbeat, []byte{1, 99, 0})
	entry := make([]byte, 20)
	r.Server(opcode.SMSGLoginVerifyWorld, entry)
	entry[0] = 7 // queued bytes belong to the recorder
	r.ClientMovement(opcode.MSGMoveHeartbeat, []byte{1, 42, 0})
	r.ClientMovement(opcode.MSGMoveHeartbeat, []byte{1, 99, 0})
	// A full segment cannot rotate once the whole capture budget is spent.
	r.bytes, r.retired = maxCaptureBytes, DefaultLiveTotalBytes
	r.Server(opcode.SMSGEmote, []byte{1})
	r.Server(opcode.SMSGEmote, []byte{2})

	var lines [][]byte
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasSuffix(data, []byte("{\"complete\":false}\n")) {
			lines = bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("budget failure did not publish a terminal row before Finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(lines) != 4 {
		t.Fatalf("got %d rows before Finish", len(lines))
	}
	var meta header
	if err := json.Unmarshal(lines[0], &meta); err != nil || meta.Format != LiveFormat || meta.Source != LiveSource || meta.SessionID != "aw-fixture" ||
		meta.StartedAt == nil || meta.StartedAt.IsZero() || meta.Selection == nil || meta.Selection.MapID != 0 || meta.Selection.X != 0 || meta.Selection.HairColor != 3 {
		t.Fatalf("unexpected live header: %+v (%v)", meta, err)
	}
	var first, moved packet
	if err := json.Unmarshal(lines[1], &first); err != nil || first.Opcode != opcode.SMSGLoginVerifyWorld || first.Sequence != 1 || first.AtUS == nil || *first.AtUS != 0 ||
		!bytes.Equal(first.Payload, make([]byte, 20)) {
		t.Fatalf("unexpected login frame: %+v (%v)", first, err)
	}
	if err := json.Unmarshal(lines[2], &moved); err != nil || moved.Direction != "client" || moved.Sequence != 2 || moved.AtUS == nil || *moved.AtUS < *first.AtUS ||
		!bytes.Equal(moved.Payload, []byte{1, 99, 0}) {
		t.Fatalf("unexpected movement frame: %+v (%v)", moved, err)
	}
	err = r.Finish(true)
	finished = true
	if err == nil {
		t.Fatal("budget overflow was reported as successful")
	}
}

func TestLiveRecorderQueueOverflowKeepsContiguousPrefix(t *testing.T) {
	// Delay the worker deterministically until the owner has attempted to
	// enqueue a second frame in the already full queue.
	r := &Recorder{live: true, packets: make(chan packet, 1), result: make(chan error, 1)}
	r.Server(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	r.Server(opcode.SMSGEmote, []byte{1})
	r.Server(opcode.SMSGEmote, []byte{2})
	path := filepath.Join(t.TempDir(), "prefix.ndjson")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := r.write(file); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Count(data, []byte{'\n'}) != 2 || !bytes.Contains(data, []byte(`"sequence":1`)) ||
		!bytes.HasSuffix(data, []byte("{\"complete\":false}\n")) {
		t.Fatalf("unexpected overflow prefix: %s (%v)", data, err)
	}
}
