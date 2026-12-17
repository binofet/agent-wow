package cmd

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/modules/runtime"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/world"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"github.com/agent-wow/agent-wow/pkg/worldrpc"
)

const relogGUID = 9007199254740993

// relogTestPolicy counts its decisions in its checkpoint, proposes a self
// relog when told to, and reports the last self_relog event it received.
const relogTestPolicy = `local count, relog, want, probe = 0, nil, nil, false
return {
 on_event=function(e)
  if e.kind=="self_relog" then relog=e.value end
  if e.kind=="want_relog" then want=e.value.reason end
  if e.kind=="want_probe" then probe=true end
  return true end,
 decide=function(frame)
  count = count + 1
  if probe then probe = false return {count=count, action={capability="probe", sessionId=frame.session_id}} end
  if want then local reason = want; want = nil
   return {count=count, action={capability="self_relog", sessionId=frame.session_id, selfGuid=frame.input.selfGuid, reason=reason}} end
  return {count=count, relog=relog, pending=frame.pending_total}
 end,
 export_state=function() return {version=1, data={count=count}} end,
 import_state=function(s) if s.version ~= 1 or type(s.data) ~= "table" then return false end count = s.data.count return true end}`

// relogWorld is a fake world server. Every entry is a new connection whose
// peer answers CMSG_PLAYER_LOGIN and handles CMSG_LOGOUT_REQUEST by mode.
type relogWorld struct {
	t       *testing.T
	mu      sync.Mutex
	logins  []uint64 // GUID of every CMSG_PLAYER_LOGIN, in connection order
	logouts []string // what each logout request was answered with
	modes   []string // per connection: complete (default), refuse or hold
	release chan struct{}
	hosts   chan *modrt.SessionPolicy
	logger  *slog.Logger
	journal lockedBuffer
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newRelogWorld(t *testing.T, modes ...string) *relogWorld {
	return &relogWorld{t: t, modes: modes, release: make(chan struct{}), hosts: make(chan *modrt.SessionPolicy, 4), logger: slog.New(slog.DiscardHandler)}
}

func (w *relogWorld) send(conn net.Conn, op uint16, body []byte) error {
	size := len(body) + 2
	_, err := conn.Write(append([]byte{byte(size >> 8), byte(size), byte(op), byte(op >> 8)}, body...))
	return err
}

func (w *relogWorld) serve(conn net.Conn, mode string) {
	defer conn.Close()
	for {
		var header [6]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			return
		}
		body := make([]byte, int(binary.BigEndian.Uint16(header[:2]))-4)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		switch binary.LittleEndian.Uint32(header[2:]) {
		case opcode.CMSGPlayerLogin:
			w.mu.Lock()
			w.logins = append(w.logins, binary.LittleEndian.Uint64(body))
			w.mu.Unlock()
			position := binary.LittleEndian.AppendUint32(nil, 0)
			for range 4 {
				position = binary.LittleEndian.AppendUint32(position, 0)
			}
			if w.send(conn, opcode.SMSGLoginVerifyWorld, position) != nil || w.send(conn, opcode.SMSGTimeSyncReq, binary.LittleEndian.AppendUint32(nil, 1)) != nil {
				return
			}
		case opcode.CMSGLogoutRequest:
			w.mu.Lock()
			w.logouts = append(w.logouts, mode)
			w.mu.Unlock()
			if mode == "refuse" {
				_ = w.send(conn, opcode.SMSGLogoutResponse, []byte{1, 0, 0, 0, 0})
				continue
			}
			if mode == "hold" {
				<-w.release
			}
			if w.send(conn, opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 1}) != nil || w.send(conn, opcode.SMSGLogoutComplete, nil) != nil {
				return
			}
		}
	}
}

// enter is the fake char play: a new connection, a new module runtime and
// world.Enter, as startCharacterPlay does after listing the characters.
func (w *relogWorld) enter(ctx context.Context) (relogBody, error) {
	w.mu.Lock()
	index := len(w.logins)
	mode := "complete"
	if index < len(w.modes) {
		mode = w.modes[index]
	}
	w.mu.Unlock()
	left, right := net.Pipe()
	go w.serve(right, mode)
	runtime := modrt.New(nil, nil, w.logger)
	entered, err := world.Enter(ctx, worldconn.New(left), world.Realm{ID: 7, Name: "Test"}, world.Character{GUID: relogGUID, Name: "Mira"}, w.logger,
		world.Options{Modules: runtime, EntryTimeout: 2 * time.Second})
	if err != nil {
		return relogBody{}, errors.Join(err, runtime.Close())
	}
	return relogBody{session: entered, runtime: runtime}, nil
}

func (w *relogWorld) attach(ctx context.Context, next relogRuntime, capture modrt.PolicyCapture, restore bool) error {
	options := capture.Options
	if restore {
		options.Restore = &behavior.SessionRestore{Checkpoint: capture.Checkpoint, FromSessionID: capture.SessionID}
	}
	host, err := next.(*modrt.Manager).StartPolicyWithOptions(ctx, capture.Source, options)
	if err == nil {
		w.hosts <- host
	}
	return err
}

func (w *relogWorld) counts() ([]uint64, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]uint64(nil), w.logins...), append([]string(nil), w.logouts...)
}

func decideRelog(t *testing.T, host *modrt.SessionPolicy, reason string) *behavior.ActionReceipt {
	t.Helper()
	if _, err := host.Enqueue(behavior.Event{Kind: "want_relog", Value: map[string]any{"reason": reason}}); err != nil {
		t.Fatal(err)
	}
	_, receipt, err := host.Step(context.Background(), map[string]any{"selfGuid": "9007199254740993"}, nil)
	if err != nil || receipt == nil {
		t.Fatal(receipt, err)
	}
	return receipt
}

func postParams(t *testing.T, url, method, params string) []byte {
	t.Helper()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(url, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func startRelogPlay(t *testing.T, w *relogWorld) (*relogSession, *modrt.SessionPolicy, string, chan error) {
	t.Helper()
	first, err := w.enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	served := newRelogSession(first, relogHooks{enter: func(ctx context.Context, _ bool) (relogBody, error) { return w.enter(ctx) }, attach: w.attach},
		slog.New(slog.NewTextHandler(&w.journal, nil)))
	t.Cleanup(func() { _ = served.Close() })
	host, err := first.runtime.(*modrt.Manager).StartPolicy(context.Background(), relogTestPolicy)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := worldrpc.Listen(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	out := readyWriter{make(chan []byte, 1)}
	exited := make(chan error, 1)
	go func() {
		exited <- servePlay(context.Background(), listener, served, slog.New(slog.NewTextHandler(out, nil)), 0)
	}()
	return served, host, readyURL(t, out.messages), exited
}

func waitHost(t *testing.T, w *relogWorld) *modrt.SessionPolicy {
	t.Helper()
	select {
	case host := <-w.hosts:
		return host
	case <-time.After(5 * time.Second):
		t.Fatal("policy was not restored")
		return nil
	}
}

// A self relog logs out normally, waits for SMSG_LOGOUT_COMPLETE, logs the
// same GUID in on a new connection, and restores the same Lua with its
// state, behind the same RPC listener. A press while it runs is answered.
func TestSelfRelogLogsOutReentersAndRestoresThePolicy(t *testing.T) {
	w := newRelogWorld(t, "hold")
	served, host, url, exited := startRelogPlay(t, w)
	if _, _, err := host.Step(context.Background(), map[string]any{"selfGuid": "9007199254740993"}, nil); err != nil {
		t.Fatal(err)
	}
	// An action whose write outcome is UNKNOWN, reserved before the relog.
	var probeSends sync.Mutex
	sends := 0
	probe := func(action map[string]any) (modrt.PolicyDispatch, error) {
		if action["capability"] != "probe" {
			return modrt.PolicyDispatch{}, errors.New("unexpected action")
		}
		return modrt.PolicyDispatch{Module: "probe", Send: func(context.Context) (behavior.ActionOutcome, map[string]any) {
			probeSends.Lock()
			sends++
			probeSends.Unlock()
			return behavior.ActionUnknown, map[string]any{"capability": "probe"}
		}}, nil
	}
	if _, err := host.Enqueue(behavior.Event{Kind: "want_probe"}); err != nil {
		t.Fatal(err)
	}
	_, unknown, err := host.Step(context.Background(), map[string]any{"selfGuid": "9007199254740993"}, probe)
	if err != nil || unknown == nil || unknown.Outcome != behavior.ActionUnknown {
		t.Fatal(unknown, err)
	}
	unknownID := strconv.FormatUint(unknown.ActionID, 10)
	receipt := decideRelog(t, host, "no route after three candidates")
	if receipt.Outcome != behavior.ActionSettledUnverified || receipt.Payload["phase"] != modrt.SelfRelogRequested {
		t.Fatalf("admission: %+v", receipt)
	}
	relogID := receipt.Payload["relogId"]
	// Exactly one relog: the RPC and a second Lua press both hear in-progress.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, logouts := w.counts(); len(logouts) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no logout request was sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if body := postParams(t, url, "session.relog", `{"reason":"operator"}`); !bytes.Contains(body, []byte(`"status":"relog_in_progress"`)) ||
		!bytes.Contains(body, []byte(relogID.(string))) {
		t.Fatal(string(body))
	}
	if admission := served.request(currentRuntime(served), modrt.SelfRelogRequest{Reason: "again"}, "lua"); admission.Status != modrt.SelfRelogInProgress {
		t.Fatalf("second request during logout: %+v", admission)
	}
	if logins, _ := w.counts(); len(logins) != 1 {
		t.Fatal("re-entered before the logout completed", logins)
	}
	served.mu.Lock()
	relogDone := served.relogDone
	served.mu.Unlock()
	close(w.release)

	restored := waitHost(t, w)
	out, _, err := restored.Step(context.Background(), map[string]any{"selfGuid": "9007199254740993"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	relog, _ := out["relog"].(map[string]any)
	if out["count"] != float64(4) {
		t.Fatalf("state was not restored (count %v)", out["count"])
	}
	if relog["relogId"] != relogID || relog["outcome"] != "completed" || relog["phase"] != "policy_restored" ||
		relog["logoutConfirmed"] != true || relog["stateRestored"] != true || relog["policyCommandsCommitted"] != true || relog["reason"] != "no route after three candidates" {
		t.Fatalf("relog event: %v", relog)
	}
	abandoned, _ := relog["abandonedActions"].([]any)
	var row map[string]any
	for _, entry := range abandoned {
		if entry.(map[string]any)["actionId"] == unknownID {
			row = entry.(map[string]any)
		}
	}
	if row == nil || relog["abandonedActionsTruncated"] != false || relog["abandonedActionsTotal"] != float64(len(abandoned)) || relog["relogCount"] != float64(1) {
		t.Fatalf("abandoned UNKNOWN not reported: %v", relog)
	}
	if row["outcome"] != "unknown" || row["capability"] != "probe" || row["transport_written"] != "unknown" {
		t.Fatalf("abandoned UNKNOWN action: %v", row)
	}
	if journal := w.journal.String(); !strings.Contains(journal, "phase=logout_confirmed") ||
		!strings.Contains(journal, `\"actionId\":\"`+unknownID+`\"`) {
		t.Fatal("the journal does not list the abandoned UNKNOWN", journal)
	}
	// History only: the new session holds no reservation and sent nothing for it.
	if out["pending"] != "0" {
		t.Fatal("the old reservation was re-reserved", out["pending"])
	}
	probeSends.Lock()
	if sends != 1 {
		t.Fatal("the UNKNOWN action was dispatched again", sends)
	}
	probeSends.Unlock()
	phases := relog["phases"].([]any)
	if len(phases) != 4 || phases[0] != "requested" || phases[1] != "logout_confirmed" || phases[2] != "reentered" || phases[3] != "policy_restored" {
		t.Fatal("phases", phases)
	}
	logins, logouts := w.counts()
	if len(logins) != 2 || logins[0] != relogGUID || logins[1] != relogGUID || len(logouts) != 1 {
		t.Fatal("expected one confirmed logout and two logins of the same GUID", logins, logouts)
	}
	// The attach hook publishes the new host before returning to the
	// relog goroutine that commits the final RPC status.
	select {
	case <-relogDone:
	case <-time.After(5 * time.Second):
		t.Fatal("relog did not finish after policy attachment")
	}
	if body := postParams(t, url, "session.relog_status", `{}`); !bytes.Contains(body, []byte(`"outcome":"completed"`)) || !bytes.Contains(body, []byte(`"inFlight":null`)) {
		t.Fatal(string(body))
	}
	// The same listener serves the new session; an explicit logout ends it
	// as before, with no further relog.
	if body := postParams(t, url, "session.logout", `null`); !bytes.Contains(body, []byte(`"result":{"status":"closed"}`)) {
		t.Fatal(string(body))
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("explicit logout did not end the command")
	}
	if logins, logouts := w.counts(); len(logins) != 2 || len(logouts) != 2 {
		t.Fatal("explicit logout started another login", logins, logouts)
	}
}

// A refused logout leaves the character in the world: the same session and
// policy keep running, and Lua receives the failure.
func TestSelfRelogRefusedLogoutKeepsTheSessionAndReportsFailure(t *testing.T) {
	w := newRelogWorld(t, "refuse")
	served, host, url, exited := startRelogPlay(t, w)
	receipt := decideRelog(t, host, "frozen")
	if receipt.Payload["phase"] != modrt.SelfRelogRequested {
		t.Fatalf("admission: %+v", receipt)
	}
	var relog map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for relog == nil {
		out, _, err := host.Step(context.Background(), map[string]any{"selfGuid": "9007199254740993"}, nil)
		if err != nil && time.Now().After(deadline) {
			t.Fatal(err)
		}
		relog, _ = out["relog"].(map[string]any)
		if time.Now().After(deadline) {
			t.Fatal("the policy never heard the relog failed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if relog["outcome"] != "failed" || !strings.HasPrefix(relog["phase"].(string), "failed:logout:") || relog["logoutConfirmed"] != false ||
		relog["actionsRetained"] != true || relog["abandonedActions"] != nil || relog["relogCount"] != float64(0) {
		t.Fatalf("failure event: %v", relog)
	}
	select {
	case <-served.Done():
		t.Fatal("a refused relog ended the session")
	default:
	}
	if served.Snapshot().Status != world.InWorld {
		t.Fatal("session left the world", served.Snapshot().Status)
	}
	if logins, _ := w.counts(); len(logins) != 1 {
		t.Fatal("a refused logout re-entered", logins)
	}
	// The controller keeps running and a new relog can be requested.
	if body := postParams(t, url, "session.relog_status", `{}`); !bytes.Contains(body, []byte(`"outcome":"failed"`)) {
		t.Fatal(string(body))
	}
	if admission := served.request(currentRuntime(served), modrt.SelfRelogRequest{Reason: "retry"}, "lua"); admission.Status != modrt.SelfRelogRequested {
		t.Fatalf("relog not admitted after a failure: %+v", admission)
	}
	_ = served.Close()
	<-exited
}

type fakeRelogRuntime struct {
	mu      sync.Mutex
	handler modrt.SelfRelogHandler
	events  []map[string]any
	fenced  bool
}

func (r *fakeRelogRuntime) SetSelfRelogHandler(handler modrt.SelfRelogHandler) {
	r.mu.Lock()
	r.handler = handler
	r.mu.Unlock()
}
func (r *fakeRelogRuntime) BeginPolicyRelog(context.Context) (modrt.PolicyCapture, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fenced = true
	return modrt.PolicyCapture{SessionID: "aw-1", Source: "src", Checkpoint: map[string]any{"version": 1}}, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.fenced = false
	}, nil
}
func (r *fakeRelogRuntime) SetPolicyStartEvent(kind string, value map[string]any) {
	_ = r.EnqueuePolicyEvent(kind, value)
}

func (r *fakeRelogRuntime) EnqueuePolicyEvent(kind string, value map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fenced {
		return errors.New("old policy still fenced")
	}
	r.events = append(r.events, value)
	return nil
}
func (r *fakeRelogRuntime) last() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) == 0 {
		return nil
	}
	return r.events[len(r.events)-1]
}

func waitEvent(t *testing.T, runtime *fakeRelogRuntime) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.last() == nil {
		if time.Now().After(deadline) {
			t.Fatal("no relog event")
		}
		time.Sleep(time.Millisecond)
	}
	return runtime.last()
}

// A logout the server never confirms, while the session is still alive,
// reports failure and keeps that session. An explicit logout afterwards
// still wins and no relog is admitted after it.
func TestSelfRelogTimedOutLogoutKeepsTheSession(t *testing.T) {
	s := newFakePlaySession()
	s.logout = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	runtime := &fakeRelogRuntime{}
	entered := 0
	served := newRelogSession(relogBody{session: s, runtime: runtime}, relogHooks{
		enter: func(context.Context, bool) (relogBody, error) {
			entered++
			return relogBody{}, errors.New("unexpected")
		},
		attach: func(context.Context, relogRuntime, modrt.PolicyCapture, bool) error { return nil },
	}, slog.New(slog.DiscardHandler))
	served.logoutTimeout = 20 * time.Millisecond
	if admission := runtime.handler(modrt.SelfRelogRequest{Reason: "stuck", SessionID: "aw-1"}); admission.Status != modrt.SelfRelogRequested {
		t.Fatal(admission)
	}
	event := waitEvent(t, runtime)
	if event["outcome"] != "failed" || !strings.HasPrefix(event["phase"].(string), "failed:logout:") || event["previousSessionId"] != "aw-1" {
		t.Fatal(event)
	}
	select {
	case <-served.Done():
		t.Fatal("timed-out relog ended the session")
	default:
	}
	if entered != 0 {
		t.Fatal("re-entered without a logout")
	}
	s.logout = nil
	if err := served.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-served.Done()
	if admission := runtime.handler(modrt.SelfRelogRequest{Reason: "after logout"}); admission.Status != modrt.SelfRelogRefused {
		t.Fatal("a relog overrode an explicit logout", admission)
	}
	if entered != 0 {
		t.Fatal("explicit logout re-entered")
	}
}

// When the body is logged out and cannot come back in this process, the
// command ends with the distinct relog exit code for an external restart.
func TestSelfRelogReentryFailureExitsWithRelogCode(t *testing.T) {
	s := newFakePlaySession()
	runtime := &fakeRelogRuntime{}
	attempts := 0
	reauth := 0
	served := newRelogSession(relogBody{session: s, runtime: runtime}, relogHooks{
		enter: func(_ context.Context, fresh bool) (relogBody, error) {
			attempts++
			if fresh {
				reauth++
			}
			return relogBody{}, errors.New("world refused the session key")
		},
		attach: func(context.Context, relogRuntime, modrt.PolicyCapture, bool) error { return nil },
	}, slog.New(slog.DiscardHandler))
	served.entryAttempts, served.entryBackoff = 3, time.Millisecond
	if admission := runtime.handler(modrt.SelfRelogRequest{Reason: "stuck"}); admission.Status != modrt.SelfRelogRequested {
		t.Fatal(admission)
	}
	select {
	case <-served.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("failed re-entry did not end the command")
	}
	var coded *exitCodeError
	if !errors.As(served.Err(), &coded) || coded.code != relogExitCode {
		t.Fatal("exit status", served.Err())
	}
	if attempts != 3 || reauth != 2 {
		t.Fatal("attempts", attempts, "re-authenticated", reauth)
	}
	var status map[string]map[string]any
	body, _ := served.InvokeJSON(context.Background(), "session.relog_status", nil)
	if err := json.Unmarshal(body, &status); err != nil || status["last"]["outcome"] != "failed" || !strings.HasPrefix(status["last"]["phase"].(string), "failed:reenter:") {
		t.Fatal(string(body), err)
	}
}

func currentRuntime(served *relogSession) relogRuntime {
	served.mu.Lock()
	defer served.mu.Unlock()
	return served.body.runtime
}

// A policy that refuses its own checkpoint is started fresh; when it cannot
// be attached at all, the new session is logged out and the command ends
// with the relog exit code instead of leaving a body in the world unattended.
func TestSelfRelogPolicyRestoreFallbackAndFailure(t *testing.T) {
	s := newFakePlaySession()
	runtime := &fakeRelogRuntime{}
	next := newFakePlaySession()
	loggedOut := make(chan struct{})
	next.logout = func(context.Context) error { close(loggedOut); return next.Close() }
	var restores []bool
	served := newRelogSession(relogBody{session: s, runtime: runtime}, relogHooks{
		enter: func(context.Context, bool) (relogBody, error) {
			return relogBody{session: next, runtime: &fakeRelogRuntime{}}, nil
		},
		attach: func(_ context.Context, runtime relogRuntime, capture modrt.PolicyCapture, restore bool) error {
			if event := runtime.(*fakeRelogRuntime).last(); event["policyCommandsCommitted"] != restore {
				t.Errorf("incorrect command handoff evidence for restore=%v: %v", restore, event)
			}
			restores = append(restores, restore)
			if restore {
				return errors.Join(behavior.ErrRestoreRefused, errors.New("version 2"))
			}
			return errors.New("decision feed unavailable")
		},
	}, slog.New(slog.DiscardHandler))
	served.attachAttempts = 2
	if admission := runtime.handler(modrt.SelfRelogRequest{Reason: "stuck"}); admission.Status != modrt.SelfRelogRequested {
		t.Fatal(admission)
	}
	select {
	case <-served.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("failed restore did not end the command")
	}
	var coded *exitCodeError
	if !errors.As(served.Err(), &coded) || coded.code != relogExitCode {
		t.Fatal("exit status", served.Err())
	}
	select {
	case <-loggedOut:
	default:
		t.Fatal("the policy-less body was not logged out")
	}
	if len(restores) != 2 || !restores[0] || restores[1] {
		t.Fatal("expected a restored attempt, then a fresh one", restores)
	}
}
