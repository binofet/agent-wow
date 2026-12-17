package modrt

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	battlegroundv1 "github.com/agent-wow/agent-wow/modules/buddy-battleground/api"
	moddisc "github.com/agent-wow/agent-wow/pkg/modules/discovery"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// These tests cover the policy-less external recorder: a body whose decisions
// are made out of process (dev/task-runtime) but whose observations and action
// calls must still land in a training episode. Recording is passive throughout:
// no call is changed, delayed or refused, and no observation is read twice.

const externalCreature = uint64(17379391032182243329)

// externalQueueJoinParams is a battleground queue press carrying the runner's
// own operation id, the way dev/task-runtime presses a WSG queue button.
const externalQueueJoinParams = `{"sessionId":"record","operationId":"wsg-op-1","bgTypeId":2}`

// externalObservation is the encounter feed answer the fake module returns: one
// self, one party member and one creature, mirroring the liveness fixture.
func externalObservation() *actionsv1.EncounterObservationResponse {
	return &actionsv1.EncounterObservationResponse{
		SessionId: "record", SelfGuid: 4, VisitId: 7, HostRequested: proto.Bool(true),
		MapId: proto.Uint32(429), SpellbookKnown: true, NearbyCreaturesComplete: true,
		Players: map[string]*actionsv1.EncounterPlayer{
			"4": {Guid: 4, Present: true, AliveKnown: true, Alive: proto.Bool(true), HealthKnown: true, Health: 900, MaxHealth: 1000, PositionKnown: true, X: 10, Y: 20, Z: 3, ClassKnown: true, ClassId: 8},
			"3": {Guid: 3, Present: true, PositionKnown: true, X: 13, Y: 24, Z: 3},
		},
		Targets: map[string]*actionsv1.EncounterCreature{
			"c": {Guid: externalCreature, Entry: 2604, Present: true, AliveKnown: true, Alive: proto.Bool(true), HealthKnown: true, Health: 50, MaxHealth: 80, PositionKnown: true, X: 10, Y: 50, Z: 3, Attackable: true},
		},
		Spells:     map[string]*actionsv1.EncounterSpell{"133": {Known: true, Ready: true, MetadataKnown: true, CastTimeMs: 1500, MaxRange: 30}, "116": {Known: true}},
		Navigation: &actionsv1.NavigationObservation{OwnerGuid: 3},
	}
}

// newExternalManager builds a manager with a fake module backend and no attached
// policy — the shape of a policy-less body driven over JSON-RPC. queueJoinErr,
// when set, makes the fake battleground queue answer with that error instead of
// a written press. The caller enables recording with SetPolicyRecord; the second
// return value is the recording root.
func newExternalManager(t *testing.T, queueJoinErr error) (*Manager, string) {
	t.Helper()
	registry, err := moddisc.Load(filepath.Join("..", "..", "..", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(registry, nil, nil)
	m.started, m.dir = true, filepath.Join(t.TempDir(), "record")
	m.session.Identity = modsession.Identity{CharacterGUID: 4}
	for _, inst := range m.instances {
		inst.healthy = true
	}
	conn, err := grpc.NewClient("passthrough:///record", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(func(_ context.Context, method string, _, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
		switch method {
		case actionsv1.BuddyActions_EncounterObservation_FullMethodName:
			mergeLivenessReply(reply, externalObservation())
		case battlegroundv1.BuddyBattleground_QueueJoin_FullMethodName:
			if queueJoinErr != nil {
				return queueJoinErr
			}
			mergeLivenessReply(reply, &battlegroundv1.ActionResponse{TransportWritten: true, AttemptSequence: 1})
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	t.Cleanup(func() { m.cancel() })
	for _, inst := range m.instances {
		inst.conn = conn
	}
	return m, t.TempDir()
}

// Test 1. No policy attached, recording on: scripted external reads and action
// calls produce an episode that policyrec validate accepts, with rows marked
// external, no action on any row, and a host record carrying the operation id
// and the call's result.
func TestPolicyRecordExternalReadsAndActionsProduceValidEpisode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m, root := newExternalManager(t, nil)
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})

	// The runner reads the encounter feed, then presses a battleground queue
	// button carrying its own operation id.
	if _, err := m.InvokeJSON(ctx, encounterObservationMethod, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.InvokeJSON(ctx, "buddy-battleground.queue_join", json.RawMessage(externalQueueJoinParams)); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	report, err := policyrecord.Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	report.Print(&text)
	t.Log(text.String())
	if report.Episodes != 1 || report.Rows < 1 || report.BySource["external"] < 1 {
		t.Fatalf("episodes=%d rows=%d sources=%v", report.Episodes, report.Rows, report.BySource)
	}
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %v", report.Problems)
	}
	// No row carries an action: the decision was made out of process.
	if report.Presses != 0 || report.Buttons["none"] < 1 {
		t.Fatalf("presses=%d buttons=%v", report.Presses, report.Buttons)
	}
	if report.HostCalls["buddy-battleground.queue_join"] != 1 {
		t.Fatalf("host calls=%v", report.HostCalls)
	}

	// The row is external with no action; the host record carries the caller's
	// operation id and the call's result body.
	episodes, _ := policyrecord.Episodes(root)
	var sawRow, sawHost bool
	if _, err = policyrecord.ReadEpisode(episodes[0], func(_ int, record map[string]any) error {
		switch record["t"] {
		case "row":
			sawRow = true
			if source, _ := record["source"].(string); source != "external" {
				t.Errorf("row source %v", record["source"])
			}
			if record["action_id"] != nil {
				t.Errorf("row carries action_id %v", record["action_id"])
			}
			act, _ := record["act"].(map[string]any)
			if button, _ := act["button"].(map[string]any); button["kind"] != "none" {
				t.Errorf("row button %v", act["button"])
			}
		case "host":
			if method, _ := record["method"].(string); method == "buddy-battleground.queue_join" {
				sawHost = true
				if record["operation_id"] != "wsg-op-1" {
					t.Errorf("host operation_id %v", record["operation_id"])
				}
				result, _ := record["result"].(map[string]any)
				if result == nil || result["transportWritten"] != true {
					t.Errorf("host result %v", record["result"])
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sawRow || !sawHost {
		t.Fatalf("sawRow=%v sawHost=%v", sawRow, sawHost)
	}
}

// Test 2. An action call's return value and error are byte-identical with
// recording on and off. Recording is passive: it reads the answer the call
// already produced and never changes it.
func TestPolicyRecordExternalActionCallUnchangedByRecording(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Success path: the same press returns identical bytes with recording off,
	// then on.
	m, root := newExternalManager(t, nil)
	params := json.RawMessage(externalQueueJoinParams)
	offResult, offErr := m.InvokeJSON(ctx, "buddy-battleground.queue_join", params)
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})
	onResult, onErr := m.InvokeJSON(ctx, "buddy-battleground.queue_join", params)
	if offErr != nil || onErr != nil {
		t.Fatalf("queue_join errors: off=%v on=%v", offErr, onErr)
	}
	if !bytes.Equal(offResult, onResult) {
		t.Fatalf("return value changed with recording:\noff=%s\non=%s", offResult, onResult)
	}
	_ = m.Close()

	// Error path: a failing press reports the identical error with recording off
	// and on. codes.Internal is used deliberately: the manager only fails a
	// module on codes.Unavailable, so both calls see a healthy module and the
	// comparison isolates recording from module lifecycle.
	em, eroot := newExternalManager(t, status.Error(codes.Internal, "synthetic queue failure"))
	errParams := json.RawMessage(`{"sessionId":"record","operationId":"err-op","bgTypeId":2}`)
	_, errOff := em.InvokeJSON(ctx, "buddy-battleground.queue_join", errParams)
	em.SetPolicyRecord(policyrecord.Options{Root: eroot, Raw: true})
	_, errOn := em.InvokeJSON(ctx, "buddy-battleground.queue_join", errParams)
	if errOff == nil || errOn == nil {
		t.Fatalf("expected queue_join to fail: off=%v on=%v", errOff, errOn)
	}
	if errOff.Error() != errOn.Error() {
		t.Fatalf("error changed with recording:\noff=%q\non=%q", errOff.Error(), errOn.Error())
	}
	_ = em.Close()
}

// Test 3. Reads faster than the 250ms interval give at most one row per tick.
// A burst of encounter reads yields a single external row.
func TestPolicyRecordExternalRateLimitsRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m, root := newExternalManager(t, nil)
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})
	for i := 0; i < 10; i++ {
		if _, err := m.InvokeJSON(ctx, encounterObservationMethod, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := policyrecord.Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	if report.Rows != 1 || report.BySource["external"] != 1 {
		t.Fatalf("burst of 10 reads produced rows=%d sources=%v, want exactly 1 external row", report.Rows, report.BySource)
	}
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %v", report.Problems)
	}
}

// Test 4. A full recorder queue drops records and never blocks a call. With a
// one-slot queue, a burst of external action calls must all complete; the
// drop-the-record-never-block mechanism itself is covered by
// TestFullQueueDropsAndRecordsAGap in pkg/policyrecord.
func TestPolicyRecordExternalFullQueueDropsAndNeverBlocks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, root := newExternalManager(t, nil)
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true, Queue: 1})

	// Open the episode with one observation read.
	if _, err := m.InvokeJSON(ctx, encounterObservationMethod, nil); err != nil {
		t.Fatal(err)
	}
	// Hammer it with action calls; none may block even when the queue is full.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			_, _ = m.InvokeJSON(ctx, "buddy-battleground.queue_join", json.RawMessage(externalQueueJoinParams))
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("external action calls blocked on a full recorder queue")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	// The episode must still be readable. Dropped records surface as gaps, which
	// Validate tolerates; a fatal error here would mean the recorder corrupted.
	if _, err := policyrecord.Validate(root); err != nil {
		t.Fatal(err)
	}
}

// Test 5. The Python reader dev/policy_train/rows.py reads the episode; rows
// with no action count as no-press rows.
func TestPolicyRecordExternalPythonReaderNoPressRows(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m, root := newExternalManager(t, nil)
	m.SetPolicyRecord(policyrecord.Options{Root: root, Raw: true})
	if _, err := m.InvokeJSON(ctx, encounterObservationMethod, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.InvokeJSON(ctx, "buddy-battleground.queue_join", json.RawMessage(externalQueueJoinParams)); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	policyTrainDir, err := filepath.Abs(filepath.Join("..", "..", "..", "dev", "policy_train"))
	if err != nil {
		t.Fatal(err)
	}
	script := `
import sys, json
sys.path.insert(0, sys.argv[1])
import rows
all_rows = list(rows.rows(sys.argv[2]))
external = [r for r in all_rows if str(r.get("source", "")).startswith("external")]
no_press = [r for r in external if rows.button_label(r.get("act")) == "none"]
print(json.dumps({"total": len(all_rows), "external": len(external), "no_press": len(no_press)}))
`
	cmd := exec.Command("python3", "-B", "-c", script, policyTrainDir, root)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("python rows reader: %v\noutput: %s", err, output)
	}
	var result struct {
		Total    int `json:"total"`
		External int `json:"external"`
		NoPress  int `json:"no_press"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("parse python output %q: %v", output, err)
	}
	if result.External < 1 {
		t.Fatalf("python reader saw no external rows: %v", result)
	}
	if result.NoPress != result.External {
		t.Fatalf("external rows that are not no-press: %v", result)
	}
}
