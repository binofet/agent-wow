package observercapture

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

func TestSyntheticWriterPublicPayloadOrderAndLegacyIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spectator.jsonl")
	selection := SyntheticSelection{Race: 4, Class: 1, Gender: 1, Level: 60, Skin: 2, Face: 5,
		HairStyle: 3, HairColor: 1, FacialHair: 7, CustomizationKnown: true,
		ZoneID: 12, MapID: 0, X: -8703.5, Y: 12, Z: 18.5, Orientation: 1}
	revision := strings.Repeat("0a", 20)
	r, err := CreateSynthetic(path, 99, "Mira", revision, selection)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSynthetic(path, 99, "Mira", "", selection); !errors.Is(err, os.ErrExist) {
		t.Errorf("duplicate capture path: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("capture permissions: %v, %v", info, err)
	}
	r.SyntheticServer(opcode.SMSGUpdateObject, []byte("before world entry"))
	entry := make([]byte, 20)
	r.SyntheticServer(opcode.SMSGLoginVerifyWorld, entry)
	clearBody := []byte{3, 2, 9}
	r.SyntheticServer(opcode.SMSGUpdateObject, clearBody)
	clear(clearBody)
	r.Server(opcode.SMSGUpdateObject, []byte("raw-world row"))
	r.ClientMovement(opcode.MSGMoveHeartbeat, []byte("raw-client row"))
	for _, op := range []uint16{
		opcode.SMSGAuthChallenge, opcode.SMSGAuthResponse, opcode.SMSGAddonInfo, opcode.SMSGCharEnum,
		opcode.SMSGMessagechat, opcode.SMSGGMMessagechat, opcode.SMSGNameQueryResponse, opcode.SMSGItemQuerySingleResponse,
		opcode.SMSGPong, opcode.SMSGAccountDataTimes, opcode.SMSGUpdateAccountData,
		opcode.SMSGLogoutResponse, opcode.SMSGLogoutComplete,
	} {
		if SyntheticServerOpcode(op) {
			t.Errorf("unexpected synthetic opcode %#x", op)
		}
		r.SyntheticServer(op, []byte("excluded"))
	}
	outgoing := []uint16{
		opcode.SMSGClientControlUpdate, opcode.SMSGTimeSyncReq, opcode.SMSGMonsterMove, opcode.MSGMoveTeleportAck,
		opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGEmote, opcode.MSGChannelStart, opcode.MSGChannelUpdate,
		opcode.SMSGDestroyObject, opcode.SMSGTransferPending, opcode.SMSGNewWorld,
	}
	for _, op := range outgoing {
		if !SyntheticServerOpcode(op) {
			t.Errorf("missing synthetic opcode %#x", op)
		}
		r.SyntheticServer(op, entry)
	}
	if err := r.Finish(true); err != nil {
		t.Fatal(err)
	}
	rows := testCaptureRows(t, path)
	var got header
	if err := json.Unmarshal(rows[0], &got); err != nil || got.Format != SyntheticFormat || got.Source != SyntheticSource ||
		got.Character != (character{GUID: 99, Name: "Mira"}) || got.Revision != revision || got.Selection == nil || *got.Selection != selection {
		t.Fatalf("synthetic header: %s, %v", rows[0], err)
	}
	if len(rows) != len(outgoing)+4 || !bytes.Equal(rows[len(rows)-1], []byte(`{"complete":true}`)) {
		t.Fatalf("capture has %d rows or is missing its footer", len(rows))
	}
	var previousUS int64
	for index, op := range append([]uint16{opcode.SMSGLoginVerifyWorld, opcode.SMSGUpdateObject}, outgoing...) {
		var row packet
		if err := json.Unmarshal(rows[index+1], &row); err != nil || row.Sequence != uint64(index+1) || row.AtUS == nil || *row.AtUS < previousUS ||
			row.AtMS != *row.AtUS/1000 || row.Opcode != uint32(op) || row.Direction != "server" {
			t.Fatalf("row %d: %s, %v", index, rows[index+1], err)
		}
		previousUS = *row.AtUS
		if op == opcode.SMSGUpdateObject && !bytes.Equal(row.Payload, []byte{3, 2, 9}) {
			t.Fatalf("packet body was mutated: %x", row.Payload)
		}
	}

	legacyPath := filepath.Join(t.TempDir(), "raw.jsonl")
	legacy, err := Create(legacyPath, 99, "Mira")
	if err != nil {
		t.Fatal(err)
	}
	legacy.SyntheticServer(opcode.SMSGLoginVerifyWorld, nil)
	legacy.Server(opcode.SMSGTimeSyncReq, nil)
	legacy.Server(opcode.SMSGNameQueryResponse, nil)
	legacy.ClientMovement(opcode.MSGMoveHeartbeat, nil)
	if err := legacy.Finish(true); err != nil {
		t.Fatal(err)
	}
	legacyRows := testCaptureRows(t, legacyPath)
	if len(legacyRows) != 4 || string(legacyRows[0]) != `{"format":"warcraft-buddy-packets-v1","character":{"guid":"99","name":"Mira"}}` ||
		string(legacyRows[3]) != `{"complete":true}` {
		t.Fatalf("legacy capture changed: %q", legacyRows)
	}
	for index, direction := range []string{"server", "client"} {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(legacyRows[index+1], &row); err != nil || len(row) != 4 || string(row["direction"]) != `"`+direction+`"` ||
			row["atMs"] == nil || row["opcode"] == nil || string(row["payload"]) != `""` {
			t.Fatalf("legacy row changed: %s, %v", legacyRows[index+1], err)
		}
	}
}

func TestSyntheticWriterStopsAtBoundedContiguousPrefix(t *testing.T) {
	entry := make([]byte, 20)
	for _, example := range []struct {
		name         string
		breakCapture func(*Recorder)
	}{
		{"byte limit", func(r *Recorder) {
			r.bytes = maxCaptureBytes - 1
			r.SyntheticServer(opcode.SMSGUpdateObject, []byte{1})
		}},
		{"packet limit", func(r *Recorder) { r.SyntheticServer(opcode.SMSGUpdateObject, make([]byte, worldconn.MaxPacketSize-1)) }},
		{"timeline limit", func(r *Recorder) {
			r.started = time.Now().Add(-maxSyntheticDuration - time.Second)
			r.SyntheticServer(opcode.SMSGUpdateObject, []byte{1})
		}},
		{"invalid transfer", func(r *Recorder) { r.SyntheticServer(opcode.SMSGNewWorld, entry[:19]) }},
		{"duplicate bootstrap", func(r *Recorder) { r.SyntheticServer(opcode.SMSGLoginVerifyWorld, entry) }},
	} {
		t.Run(example.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "limited.jsonl")
			r, err := CreateSynthetic(path, 99, "Mira", "", SyntheticSelection{Race: 1, Class: 1})
			if err != nil {
				t.Fatal(err)
			}
			r.SyntheticServer(opcode.SMSGLoginVerifyWorld, entry)
			example.breakCapture(r)
			r.SyntheticServer(opcode.SMSGTimeSyncReq, nil)
			if err := r.Finish(true); err == nil {
				t.Fatal("capture limit did not report failure")
			}
			rows := testCaptureRows(t, path)
			var first packet
			if len(rows) != 2 || json.Unmarshal(rows[1], &first) != nil || first.Sequence != 1 || first.Opcode != uint32(opcode.SMSGLoginVerifyWorld) {
				t.Fatalf("lost the contiguous prefix or wrote a complete footer: %q", rows)
			}
		})
	}
	blocked := &Recorder{started: time.Now(), synthetic: true, packets: make(chan packet, 1)}
	blocked.SyntheticServer(opcode.SMSGLoginVerifyWorld, entry)
	blocked.SyntheticServer(opcode.SMSGTimeSyncReq, nil)
	if blocked.failure == nil || blocked.sequence != 1 || len(blocked.packets) != 1 {
		t.Fatal("full writer queue did not keep exactly the first frame")
	}
}

func TestSyntheticWriterRejectsInvalidHeaderAndMissingEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.jsonl")
	if _, err := CreateSynthetic(path, 99, "Mira", "private/source", SyntheticSelection{Race: 1, Class: 1}); err == nil {
		t.Fatal("unbounded revision label accepted")
	}
	if _, err := CreateSynthetic(path, 99, "Mira", "", SyntheticSelection{Race: 1, Class: 1, X: float32(math.NaN())}); err == nil {
		t.Fatal("non-finite position accepted")
	}
	r, err := CreateSynthetic(path, 99, "Mira", "", SyntheticSelection{Race: 1, Class: 1})
	if err != nil {
		t.Fatal(err)
	}
	r.SyntheticServer(opcode.SMSGTimeSyncReq, nil)
	if err := r.Finish(true); err == nil {
		t.Fatal("header-only capture reported completion")
	}
	rows := testCaptureRows(t, path)
	if len(rows) != 1 || bytes.Contains(rows[0], []byte(`"revision"`)) {
		t.Fatalf("unexpected header-only capture: %q", rows)
	}
}

func testCaptureRows(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
}
